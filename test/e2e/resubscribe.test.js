// E2E: which session (and agent) the socket streams to this tab, across quick
// switches, a late ack and a reconnect.
//
// 跑法：cd test/e2e && npx playwright test resubscribe.test.js --project=desktop-chrome
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120002-3:myproject';
const card = (page, key) => page.locator('.session-card[data-key="' + key + '"]');
const subs = (conn) => conn.messages.filter((m) => /^(un)?subscribe$/.test(m.type)).map((m) => m.type + ' ' + (m.key === A ? 'A' : 'B'));

async function run(browser, fn, overrides) {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const mock = await startMockServer({ ws: true, ...overrides });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(page, mock, () => mock.wsConnections[mock.wsConnections.length - 1]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('a quick switch: the first session is let go, its late answer does not pass for the second\'s', async ({ browser }) => {
  await run(browser, async (page, mock, conn) => {
    await card(page, A).click();
    await card(page, B).click();
    await expect.poll(() => subs(conn())).toEqual(['subscribe A', 'unsubscribe A', 'subscribe B']);
    // B's subscribe is refused after A's was answered: with B booked, its turn
    // starting would subscribe nothing.
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    conn().send({ type: 'error', key: B, error: 'session not found' });
    conn().send({ type: 'session_state', key: B, state: 'running' });
    await expect.poll(() => subs(conn()).slice(3)).toEqual(['subscribe B']);
  });
});

test('an ack after the user moved on subscribes nothing', async ({ browser }) => {
  await run(browser, async (page, mock, conn) => {
    await card(page, A).click();
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 发给 A');
    await page.keyboard.press('Enter');
    await expect.poll(() => conn().messages.filter((m) => m.type === 'send').length).toBe(1);
    const sent = conn().messages.find((m) => m.type === 'send');
    await card(page, B).click();
    conn().send({ type: 'subscribed', key: B, state: 'ready' });
    await expect.poll(() => subs(conn()).length).toBe(3);
    conn().send({ type: 'send_ack', id: sent.id, key: A, status: 'accepted' });
    // The ack is handled by the time a frame after it is.
    conn().send({ type: 'send_ack', id: 'x', key: B, status: 'busy' });
    await expect(page.locator('#toast')).toContainText('会话正忙');
    expect(subs(conn())).toEqual(['subscribe A', 'unsubscribe A', 'subscribe B']);
  });
});

test('an agent\'s transcript on screen follows it again over a new socket', async ({ browser }) => {
  await run(browser, async (page, mock, conn) => {
    const ev = (n) => ({ type: 'text', detail: 'iso agent ' + n, summary: 'iso agent ' + n, time: 1000 * n, uuid: 'ag-' + n });
    await page.route('**/api/sessions/agent_events**', (route) => route.fulfill({ json: [ev(1)] }));
    await card(page, A).click();
    await page.evaluate(async () => (await import('/static/nz_util.js')).nzViews.agent.switchTo('t1'));
    const asked = () => conn().messages.filter((m) => m.type === 'agent_subscribe').map((m) => m.key + ' ' + m.task_id);
    await expect.poll(asked).toEqual([A + ' t1']);
    const n = mock.wsConnections.length;
    conn().close();
    await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(n + 1);
    await expect.poll(asked).toEqual([A + ' t1']);
    for (const i of [1, 2]) conn().send({ type: 'agent_event', key: A, task_id: 't1', event: ev(i) });
    await expect(page.locator('#events-scroll')).toContainText('iso agent 2');
    await expect(page.locator('#events-scroll .event')).toHaveCount(2);
  });
});

// A log that filled up while the tab was away answers the catch-up with its
// 500 newest events; the ones before them are not in it, and nothing says so.
const said = (n, from = 1) => Array.from({ length: n }, (_, i) => ({ type: 'text', detail: 'iso 第 ' + (from + i) + ' 条', summary: 'iso', time: 1000 * (from + i), uuid: 'cu-' + (from + i) }));

test('back after more events than the log holds: the pane is read anew, with no hole in it', async ({ browser }) => {
  await run(browser, async (page, mock, conn) => {
    const pane = page.locator('#events-scroll');
    const asked = () => conn().messages.filter((m) => m.type === 'subscribe').map((m) => ({ after: m.after || 0, limit: m.limit || 0 }));
    const reconnect = async () => {
      const n = mock.wsConnections.length;
      conn().close();
      await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(n + 1);
      await expect.poll(() => asked().length).toBe(1);
    };
    await card(page, A).click();
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    conn().send({ type: 'history', key: A, events: said(3), initial: true, has_more: false });
    await expect(pane).toContainText('iso 第 3 条');
    // A catch-up that reaches back to the last event held is appended.
    await reconnect();
    expect(asked()).toEqual([{ after: 3000, limit: 0 }]);
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    conn().send({ type: 'history', key: A, events: said(500, 3), initial: true });
    await expect(pane).toContainText('iso 第 502 条');
    await expect(pane).toContainText('iso 第 3 条');
    expect(asked().length).toBe(1);
    // One that does not is not: an opening page is asked for and painted whole.
    await reconnect();
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    conn().send({ type: 'history', key: A, events: said(500, 600), initial: true });
    await expect.poll(asked).toEqual([{ after: 502000, limit: 0 }, { after: 0, limit: 100 }]);
    conn().send({ type: 'subscribed', key: A, state: 'ready' });
    conn().send({ type: 'history', key: A, events: said(100, 1000), initial: true, has_more: true });
    await expect(pane).toContainText('iso 第 1099 条');
    await expect(pane).not.toContainText('iso 第 502 条');
    await expect(pane.locator('#earlier-events-btn')).toBeVisible();
    // The poll while the socket is down brings nothing here.
  }, { keyEvents: { [A]: [] } });
});

test('the poll that stands in for the socket reads the pane anew too', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const events = said(3);
  const mock = await startMockServer({ keyEvents: { [A]: events } });
  try {
    await page.goto(mock.url + '/dashboard');
    await card(page, A).click();
    const pane = page.locator('#events-scroll');
    await expect(pane).toContainText('iso 第 3 条');
    events.push(...said(700, 4));
    await expect(pane).toContainText('iso 第 703 条', { timeout: 10000 });
    await expect(pane).not.toContainText('iso 第 3 条');
    await expect(pane.locator('#earlier-events-btn')).toBeVisible();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
