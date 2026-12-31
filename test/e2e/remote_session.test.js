// E2E: a session of another node. Its row in the list is what the gateway last
// read of the node, up to a round (10 s) old, so it may be behind the frames
// the node pushes, behind a takeover, and the node itself behind the gateway.
//
// 跑法：cd test/e2e && npx playwright test remote_session.test.js --project=desktop-chrome
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const R = 'dashboard:direct:2026-01-01-130000-9:remoteproj';
const LOCAL = 'dashboard:direct:2026-01-01-120000-1:myproject';
const TAKEN = 'dashboard:takeover:0123abcd:general';
const row = (over) => ({
  key: R, state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude', session_id: 'sid-r',
  workspace: '/home/user/remoteproj', last_active: Date.now() - 10000, last_prompt: 'hi', node: 'mac', project: 'remoteproj', ...over,
});
const card = (page, key) => page.locator('.session-card[data-key="' + key + '"]');
const subs = (conn) => conn.messages.filter((m) => m.type === 'subscribe');

// run opens the page with rows listed on node mac; list is the live response.
async function run(browser, rows, fn, before) {
  const list = defaultSessions();
  list.sessions.push(...rows);
  list.nodes = { local: { display_name: 'Local', status: 'ok' }, mac: { display_name: 'Mac', status: 'ok' } };
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const mock = await startMockServer({ ws: true, sessions: list });
  try {
    if (before) await before(page);
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(page, mock, () => mock.wsConnections[mock.wsConnections.length - 1], list);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

// polled has the page read the list again, and waits until it did.
async function polled(page, conn) {
  const read = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/sessions');
  conn.send({ type: 'sessions_update' });
  await (await read).finished();
  await page.evaluate(() => new Promise((r) => setTimeout(r, 50)));
}

test('the node is back after the gateway: the open session subscribes again', async ({ browser }) => {
  await run(browser, [row()], async (page, mock, conn) => {
    await card(page, R).click();
    await expect.poll(() => subs(conn()).length).toBe(1);
    conn().send({ type: 'subscribed', key: R, node: 'mac', state: 'running' });
    conn().send({ type: 'event', key: R, node: 'mac', event: { type: 'text', detail: 'iso one', summary: 'iso', time: 5000, uuid: 'u1' } });
    await expect(page.locator('#events-scroll')).toContainText('iso one');

    const n = mock.wsConnections.length;
    conn().close();
    await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(n + 1);
    await expect.poll(() => subs(conn()).length).toBe(1);
    conn().send({ type: 'error', key: R, error: 'unknown node' });
    conn().send({ type: 'sessions_update' });
    await expect.poll(() => subs(conn()).length).toBe(2);
    expect(subs(conn())[1]).toMatchObject({ key: R, node: 'mac', after: 5000 });
  });
});

test('a row older than the pushed state neither hides the stop button nor brings it back', async ({ browser }) => {
  await run(browser, [row()], async (page, mock, conn, list) => {
    const stop = page.locator('#btn-stop');
    const r = list.sessions.find((s) => s.key === R);
    await card(page, R).click();
    conn().send({ type: 'subscribed', key: R, node: 'mac', state: 'ready' });
    await expect(stop).toBeHidden();

    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'running' });
    await expect(stop).toBeVisible();
    await polled(page, conn());
    await expect(stop).toBeVisible();
    await expect(card(page, R).locator('.sc-meta .sc-dot')).toHaveClass(/dot-running/);

    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'ready' });
    await expect(stop).toBeHidden();
    r.state = 'running';
    await polled(page, conn());
    await expect(stop).toBeHidden();
  });
});

test('a turn whose end was not pushed stops showing as running', async ({ browser }) => {
  await run(browser, [row()], async (page, mock, conn) => {
    const stop = page.locator('#btn-stop');
    await card(page, R).click();
    conn().send({ type: 'subscribed', key: R, node: 'mac', state: 'ready' });
    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'running' });
    await expect(stop).toBeVisible();
    // Open: past the age a row can have, the list is right.
    await page.evaluate(() => { const now = Date.now; Date.now = () => now() + 17000; });
    await polled(page, conn());
    await expect(stop).toBeHidden();

    // Left: no push tells how the turn ends, so the list is right at once.
    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'running' });
    await expect(stop).toBeVisible();
    await card(page, LOCAL).click();
    await polled(page, conn());
    await expect(card(page, R).locator('.sc-meta .sc-dot')).not.toHaveClass(/dot-running/);
  });
});

test('a session left and opened again does not keep the state it was left in', async ({ browser }) => {
  await run(browser, [row({ state: 'running' })], async (page, mock, conn, list) => {
    const stop = page.locator('#btn-stop');
    await card(page, R).click();
    conn().send({ type: 'subscribed', key: R, node: 'mac' });
    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'running' });
    await expect(stop).toBeVisible();
    await card(page, LOCAL).click();
    await card(page, R).click();
    // The turn ended in between; a node with another subscriber says no state.
    list.sessions.find((s) => s.key === R).state = 'ready';
    conn().send({ type: 'subscribed', key: R, node: 'mac' });
    await polled(page, conn());
    await expect(stop).toBeHidden();
  });
});

test('a queued message\'s turn, begun with no state pushed, brings the stop button back', async ({ browser }) => {
  await run(browser, [row({ state: 'running' })], async (page, mock, conn, list) => {
    const stop = page.locator('#btn-stop');
    const r = list.sessions.find((s) => s.key === R);
    const ended = Date.now() - 60000; // the node's clock, a minute behind
    await card(page, R).click();
    conn().send({ type: 'subscribed', key: R, node: 'mac' });
    conn().send({ type: 'session_state', key: R, node: 'mac', state: 'running' });
    await expect(stop).toBeVisible();
    // The list says the same after the result as before it: still running.
    r.last_active = ended - 500;
    await polled(page, conn());
    conn().send({ type: 'event', key: R, node: 'mac', event: { type: 'result', detail: 'done', time: ended, uuid: 'r1' } });
    await expect(stop).toBeHidden();
    await polled(page, conn());
    await expect(stop).toBeHidden();
    r.last_active = ended + 500;
    await polled(page, conn());
    await expect(stop).toBeVisible();
  });
});

const D = { pid: 4242, session_id: 'sid-new', cwd: '/home/user/remoteproj', proc_start_time: 1, node: 'mac', state: 'ready', cli_name: 'claude', started_at: Date.now() };
async function takeOver(page) {
  await card(page, '_discovered:4242:mac').click();
  await expect(page.locator('#msg-input')).toHaveAttribute('data-placeholder', '发消息接管这个会话…');
  await page.locator('#msg-input').click();
  await page.keyboard.type('take over text');
  await page.keyboard.press('Enter');
}
const discovered = async (page) => {
  let taken = false;
  await page.route('**/api/discovered', (route) => route.fulfill({ json: taken ? [] : [D] }));
  await page.route('**/api/discovered/takeover', (route) => { taken = true; return route.fulfill({ status: 202, json: { status: 'accepted', key: TAKEN, node: 'mac' } }); });
};
const sends = (conn) => conn.messages.filter((m) => m.type === 'send');

test('a takeover onto the key of an earlier one: the message waits for the session taken over', async ({ browser }) => {
  await run(browser, [row({ key: TAKEN, session_id: 'sid-old' })], async (page, mock, conn, list) => {
    await takeOver(page);
    await page.waitForTimeout(2500);
    expect(sends(conn())).toHaveLength(0);
    list.sessions.find((s) => s.key === TAKEN).session_id = 'sid-new';
    await expect.poll(() => sends(conn()).length, { timeout: 5000 }).toBe(1);
    expect(sends(conn())[0]).toMatchObject({ key: TAKEN, node: 'mac', text: 'take over text' });
  }, discovered);
});

test('a session taken over that the list is slow to bring is waited for', async ({ browser }) => {
  await run(browser, [], async (page, mock, conn, list) => {
    await takeOver(page);
    await page.waitForTimeout(12000);
    await expect(page.locator('#toast.show')).toHaveCount(0);
    list.sessions.push(row({ key: TAKEN, session_id: 'sid-new' }));
    await expect.poll(() => sends(conn()).length, { timeout: 5000 }).toBe(1);
    expect(sends(conn())[0]).toMatchObject({ key: TAKEN, node: 'mac', text: 'take over text' });
  }, discovered);
});
