// E2E: a page that comes back (docs/rfc/mobile-pwa-basics.md B2). iOS freezes
// a home-screen app and its network moves on; the socket still reports OPEN.
// On return the page checks it, replaces a silent one and resubscribes, and a
// send or an interrupt made meanwhile waits for the verdict and goes out once.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const SESSION = 'dashboard:direct:2026-01-01-120000-1:myproject';
const RUNNING = 'dashboard:direct:2026-01-01-120001-2:otherproject';
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };

const setHidden = (page, hidden) => page.evaluate((h) => {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => h });
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (h ? 'hidden' : 'visible') });
  document.dispatchEvent(new Event('visibilitychange'));
}, hidden);

// inSession runs fn on a phone page with SESSION open and subscribed on conn.
async function inSession(browser, overrides, fn, key = SESSION, state = 'ready') {
  const ctx = await browser.newContext(PHONE);
  const page = await ctx.newPage();
  const mock = await startMockServer(Object.assign({ ws: true }, overrides));
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('.session-card[data-key="' + key + '"]');
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    await expect.poll(() => conn.messages.some((m) => m.type === 'subscribe' && m.key === key)).toBe(true);
    conn.send({ type: 'subscribed', key, state });
    conn.send({ type: 'history', key, events: [{ type: 'text', detail: 'iso 旧消息', time: 1000, uuid: 'wk-t1' }] });
    await expect(page.locator('#events-scroll')).toContainText('iso 旧消息');
    mock.resetCalls();
    await fn(page, mock, conn);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}
const sends = (conn) => conn.messages.filter((m) => m.type === 'send').map((m) => m.text);
const typeText = async (page, text) => { await page.locator('#msg-input').click(); await page.keyboard.type(text); };

test('phone: a dead socket is replaced on return and the missed messages come in', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, dead) => {
    dead.mute = true;
    await setHidden(page, true);
    await setHidden(page, false);
    await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(2);
    const conn = mock.wsConnections[1];
    await expect.poll(() => conn.messages.find((m) => m.type === 'subscribe' && m.key === SESSION)).toMatchObject({ after: 1000 });
    conn.send({ type: 'subscribed', key: SESSION, state: 'ready' });
    conn.send({ type: 'history', key: SESSION, events: [{ type: 'text', detail: 'iso 离开时到的', time: 2000, uuid: 'wk-t2' }] });
    await expect(page.locator('#events-scroll')).toContainText('iso 离开时到的');
    await expect(page.locator('#events-scroll')).toContainText('iso 旧消息');
  });
});

test('phone: a live socket is kept on return', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, conn) => {
    await setHidden(page, true);
    await setHidden(page, false);
    await expect.poll(() => conn.messages.filter((m) => m.type === 'ping').length).toBeGreaterThan(0);
    await page.waitForTimeout(4500);
    expect(mock.wsConnections.length).toBe(1);
  });
});

test('phone: a send during the check waits for it, then goes out once over a live path', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, dead) => {
    dead.mute = true;
    await setHidden(page, true);
    await setHidden(page, false);
    await typeText(page, 'iso 别丢');
    await page.click('#btn-send');
    await page.waitForTimeout(500);
    expect(sends(dead)).toEqual([]);
    expect(await page.locator('#msg-input').innerText()).toContain('iso 别丢');
    const all = () => mock.sendCalls.map((c) => JSON.parse(c).text).concat(...mock.wsConnections.map(sends));
    await expect.poll(all, { timeout: 8000 }).toEqual(['iso 别丢']);
    await page.waitForTimeout(300);
    expect(all()).toEqual(['iso 别丢']);
    expect(sends(dead)).toEqual([]);
    await expect.poll(() => page.locator('#msg-input').innerText().then((t) => t.trim())).toBe('');
  });
});

test('phone: a check that ends live sends over the same socket', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, conn) => {
    conn.mute = true;
    await setHidden(page, true);
    await setHidden(page, false);
    await typeText(page, 'iso 还活着');
    await page.click('#btn-send');
    await page.waitForTimeout(300);
    expect(sends(conn)).toEqual([]);
    conn.send({ type: 'pong' });
    await expect.poll(() => sends(conn)).toEqual(['iso 还活着']);
    expect(mock.sendCalls).toEqual([]);
    expect(mock.wsConnections.length).toBe(1);
  });
});

test('phone: leaving again during the check sends over HTTP, never into the unchecked socket', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, dead) => {
    dead.mute = true;
    await setHidden(page, true);
    await setHidden(page, false);
    await typeText(page, 'iso 一');
    await page.click('#btn-send');
    await setHidden(page, true);
    await expect.poll(() => page.evaluate(() => document.getElementById('btn-send').classList.contains('sending'))).toBe(false);
    expect(mock.sendCalls.map((c) => JSON.parse(c).text)).toEqual(['iso 一']);
    expect(sends(dead)).toEqual([]);
    expect(await page.locator('#msg-input').innerText()).not.toContain('iso 一');
  });
});

test('phone: an interrupt during the check waits for a live path', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, dead) => {
    await expect(page.locator('#btn-stop')).toBeVisible();
    dead.mute = true;
    await setHidden(page, true);
    await setHidden(page, false);
    const posts = [];
    page.on('request', (r) => { if (r.url().endsWith('/api/sessions/interrupt')) posts.push(r.postDataJSON()); });
    await page.click('#btn-stop');
    const live = () => posts.length + mock.wsConnections.slice(1).flatMap((c) => c.messages).filter((m) => m.type === 'interrupt').length;
    await expect.poll(live, { timeout: 8000 }).toBe(1);
    await page.waitForTimeout(300);
    expect(live()).toBe(1);
    expect(dead.messages.some((m) => m.type === 'interrupt')).toBe(false);
  }, RUNNING, 'running');
});

test('phone: a POST with no answer gives the composer back with its text', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, conn) => {
    // The real 30 s would outlast the test.
    await page.evaluate(() => { const real = window.setTimeout; window.setTimeout = (fn, ms, ...a) => real(fn, ms === 30000 ? 400 : ms, ...a); });
    await page.route('**/api/sessions/send', () => { /* never answered */ });
    await page.evaluate(() => { window.wsm.disconnect(); });
    await typeText(page, 'iso 没回应');
    await page.click('#btn-send');
    await expect(page.locator('#toast')).toContainText('可能已经发出');
    expect(await page.locator('#msg-input').innerText()).toContain('iso 没回应');
    await expect(page.locator('#btn-send')).not.toHaveClass(/sending/);
  });
});

test('phone: back online, or restored from the page cache, checks the socket too', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock, dead) => {
    for (const fire of [() => window.dispatchEvent(new Event('online')), () => window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))]) {
      const n = mock.wsConnections.length;
      mock.wsConnections[n - 1].mute = true;
      await page.evaluate(fire);
      await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(n + 1);
      await waitForWs(page, 'CONNECTED');
    }
  });
});

test('phone: the retry after a POST with no answer still carries the new session\'s workspace', async ({ browser }) => {
  await inSession(browser, {}, async (page, mock) => {
    await page.locator('#main .btn-mobile-back').click();
    await page.click('#btn-new-session');
    await page.locator('.cmd-palette-item', { hasText: 'myproject' }).first().click();
    await page.waitForSelector('.cmd-palette-overlay', { state: 'detached' });
    await page.evaluate(() => { const real = window.setTimeout; window.setTimeout = (fn, ms, ...a) => real(fn, ms === 30000 ? 400 : ms, ...a); });
    const bodies = [];
    await page.route('**/api/sessions/send', async (r) => { bodies.push(r.request().postDataJSON()); if (bodies.length > 1) await r.continue(); });
    await page.evaluate(() => { window.wsm.disconnect(); });
    await typeText(page, 'iso 第一句');
    await page.click('#btn-send');
    await expect(page.locator('#toast')).toContainText('可能已经发出');
    await page.click('#btn-send');
    await expect.poll(() => bodies.length).toBe(2);
    expect(bodies[0].workspace).toBeTruthy();
    expect(bodies[1].workspace).toBe(bodies[0].workspace);
  });
});
