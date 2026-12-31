// E2E: a page the phone killed comes back where it was, with what was typed
// (docs/rfc/mobile-pwa-basics.md B3). A reload stands in for the kill: the
// page hides first, as it does when the app is left.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120002-3:myproject';
const PLANNER = 'planner:main';
// The service worker would answer WebKit's requests past page.route.
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: 'block' };
const DESKTOP = { viewport: { width: 1280, height: 800 } };
const planner = { ws: true, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } }, planner: { enabled: true, stopped: false, key: PLANNER, alive: true } };

const card = (page, key) => page.locator('.session-card[data-key="' + key + '"]');
const boxText = (page) => page.locator('#msg-input').evaluate((el) => el.innerText.trim());
const selected = (page) => page.evaluate(() => nz.test.selectedKey);
const hide = (page) => page.evaluate(() => {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
  document.dispatchEvent(new Event('visibilitychange'));
});

async function run(browser, device, overrides, fn) {
  const ctx = await browser.newContext(device);
  const page = await ctx.newPage();
  const mock = await startMockServer(overrides);
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await fn(page, mock);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}
async function comeBack(page) {
  await hide(page);
  await page.reload();
  await page.waitForSelector('.session-card', { state: 'attached' });
}

test('phone: the open session and its unsent text come back; ← goes to the list', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    await card(page, A).click();
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 没发完的话');
    await comeBack(page);
    await expect.poll(() => selected(page)).toBe(A);
    await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    expect(await boxText(page)).toBe('iso 没发完的话');
    await page.locator('#main .btn-mobile-back').click();
    await expect(page.locator('body')).toHaveClass(/mobile-list-view/);
    // Left on the list, it opens on the list; the draft waits in its session.
    await comeBack(page);
    await page.waitForTimeout(400);
    expect(await selected(page)).toBeFalsy();
    await card(page, A).click();
    expect(await boxText(page)).toBe('iso 没发完的话');
  });
});

test('phone: another view comes back; a session picked on the Planner page goes back to it', async ({ browser }) => {
  await run(browser, PHONE, planner, async (page) => {
    await page.click('#abnav-cron');
    await comeBack(page);
    await expect(page.locator('body')).toHaveClass(/nz-view-cron/);
    await page.click('#abnav-planner');
    await page.evaluate((k) => nz.test.selectSession(k, 'local'), A);
    await comeBack(page);
    await expect.poll(() => selected(page)).toBe(A);
    await page.locator('#main .btn-mobile-back').click();
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
  });
});

test('phone: a session that is gone, a link and a tap each win over the place left', async ({ browser }) => {
  let sessions = null;
  await run(browser, PHONE, {}, async (page, mock) => {
    await card(page, A).click();
    await hide(page);
    // A link.
    await page.goto(mock.url + '/dashboard?x=1#session=' + encodeURIComponent(B));
    await expect.poll(() => selected(page)).toBe(B);
    // One leading nowhere wins too.
    await hide(page);
    await page.goto(mock.url + '/dashboard?x=4#session=dashboard:direct:unlisted:x');
    await page.waitForSelector('.session-card');
    await page.waitForTimeout(300);
    expect(await selected(page)).toBeFalsy();
    await card(page, B).click();
    // A tap before the list is in.
    await hide(page);
    await page.route('**/api/sessions', async (r) => { await sessions; await r.continue(); });
    let go;
    sessions = new Promise((res) => { go = res; });
    await page.goto(mock.url + '/dashboard?x=2');
    await page.locator('#abnav-settings').click();
    await page.locator('#abnav-chat').click();
    go();
    await page.waitForSelector('.session-card');
    await page.waitForTimeout(300);
    expect(await selected(page)).toBeFalsy();
    // Gone from the list.
    await page.evaluate(() => localStorage.setItem('nz:resume', JSON.stringify({ view: 'chat', key: 'dashboard:direct:gone:x', node: 'local', at: Date.now() })));
    await page.goto(mock.url + '/dashboard?x=3');
    await page.waitForSelector('.session-card');
    await page.waitForTimeout(300);
    expect(await selected(page)).toBeFalsy();
  });
});

test('phone: hiding again before the place is entered keeps it', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    await card(page, A).click();
    await hide(page);
    await page.route('**/api/sessions', () => { /* no list yet */ });
    await page.reload();
    await page.waitForFunction(() => window.nz && window.nz.test);
    await hide(page);
    await page.unroute('**/api/sessions');
    await page.reload();
    await expect.poll(() => selected(page)).toBe(A);
  });
});

test('desktop: text comes back, the page opens on Home', async ({ browser }) => {
  await run(browser, DESKTOP, {}, async (page) => {
    await card(page, A).click();
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 桌面草稿');
    await comeBack(page);
    await page.waitForTimeout(300);
    expect(await selected(page)).toBeFalsy();
    await card(page, B).click();
    expect(await boxText(page)).toBe('');
    await card(page, A).click();
    expect(await boxText(page)).toBe('iso 桌面草稿');
  });
});

test('a send the page left behind comes back with a warning, a finished one does not come back', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    await card(page, A).click();
    await page.route('**/api/sessions/send', () => { /* no answer */ });
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 在路上');
    await page.click('#btn-send');
    await expect(page.locator('#btn-send')).toHaveClass(/sending/);
    await comeBack(page);
    await expect.poll(() => selected(page)).toBe(A);
    expect(await boxText(page)).toBe('iso 在路上');
    await expect(page.locator('#toast')).toContainText('可能已经发出');
    await page.unroute('**/api/sessions/send');
    await page.click('#btn-send');
    await expect.poll(() => boxText(page)).toBe('');
    // Killed with no event: the copy stored while hidden is gone too.
    await expect.poll(() => page.evaluate(() => localStorage.getItem('nz:drafts'))).toBe('{}');
  });
});

test('the Planner box: unsent text and a send left behind come back', async ({ browser }) => {
  await run(browser, PHONE, planner, async (page, mock) => {
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-input')).toBeEnabled();
    await page.fill('#pl-input', 'iso 交代一半');
    await hide(page);
    // Writing the drafts leaves the box alone.
    await expect(page.locator('#pl-input')).toHaveValue('iso 交代一半');
    await page.reload();
    await expect(page.locator('#pl-input')).toHaveValue('iso 交代一半');
    await expect(page.locator('#pl-input')).toBeEnabled();
    await page.route('**/api/planner/send', () => { /* no answer */ });
    await page.click('#pl-send');
    await expect(page.locator('#pl-input')).toHaveValue('');
    await hide(page);
    await page.reload();
    await expect(page.locator('#pl-input')).toHaveValue('iso 交代一半');
    await expect(page.locator('#toast')).toContainText('可能已经发出');
    expect(mock.plannerSendCalls).toEqual([]);
  });
});

test('the Planner of another node: its draft waits for the page to find the node', async ({ browser }) => {
  const sessions = defaultSessions();
  sessions.nodes = {
    local: { display_name: 'EC2', status: 'ok' },
    pc: { display_name: 'MBP', status: 'ok', caps: ['planner'] },
  };
  const far = { planner: { enabled: true, stopped: false, key: PLANNER, alive: true }, tasks: { tasks: [] }, inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } }, custody: { sessions: [] }, events: {} };
  await run(browser, DESKTOP, { ws: true, sessions, planner: { enabled: false }, remote: { pc: far } }, async (page) => {
    await page.evaluate((k) => localStorage.setItem('nz:drafts', JSON.stringify({ ['planner pc ' + k]: { t: 'iso 给那台机器', at: Date.now() } })), PLANNER);
    await page.reload();
    await page.waitForSelector('.session-card');
    await expect.poll(() => page.evaluate(async () => (await import('/static/planner_host.js')).plannerHost.node)).toBe('pc');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-input')).toHaveValue('iso 给那台机器');
  });
});

test('desktop: a removed session takes its draft with it, one of the same key on another node keeps its own', async ({ browser }) => {
  const sessions = defaultSessions();
  sessions.sessions.push(Object.assign({}, sessions.sessions.find((s) => s.key === A), { node: 'pc', last_prompt: 'iso far' }));
  sessions.nodes = { local: { display_name: 'EC2', status: 'ok' }, pc: { display_name: 'MBP', status: 'ok', caps: [] } };
  await run(browser, DESKTOP, { sessions }, async (page) => {
    const on = (node) => page.locator('.session-card[data-key="' + A + '"][data-node="' + node + '"]');
    const kept = () => page.evaluate(() => Object.values(JSON.parse(localStorage.getItem('nz:drafts') || '{}')).map((d) => d.t).sort());
    for (const node of ['local', 'pc']) {
      await on(node).click();
      expect(await boxText(page)).toBe('');
      await page.locator('#msg-input').click();
      await page.keyboard.insertText('iso ' + node);
    }
    await hide(page);
    expect(await kept()).toEqual(['iso local', 'iso pc']);
    await on('local').click();
    expect(await boxText(page)).toBe('iso local');
    await on('local').hover();
    await on('local').locator('.btn-dismiss').click();
    // A second dismiss commits the first at once instead of after its 撤销 window.
    await card(page, B).hover();
    await card(page, B).locator('.btn-dismiss').click();
    await expect.poll(kept).toEqual(['iso pc']);
  });
});

// twoNodes lists A here and, unless far is null, on node pc too.
function twoNodes(far = {}) {
  const sessions = defaultSessions();
  if (far) sessions.sessions.push(Object.assign({}, sessions.sessions.find((s) => s.key === A), { key: 'dashboard:direct:far:x', node: 'pc', last_prompt: 'iso far' }, far));
  sessions.nodes = { local: { display_name: 'EC2', status: 'ok' }, pc: { display_name: 'MBP', status: 'ok', caps: [] } };
  return sessions;
}

test('phone: a session never sent to, and one whose node connects late, come back too', async ({ browser }) => {
  await run(browser, PHONE, { sessions: twoNodes() }, async (page) => {
    await page.click('#btn-new-session');
    await page.locator('.cmd-palette-item', { hasText: 'myproject' }).first().click();
    await page.waitForSelector('.cmd-palette-overlay', { state: 'detached' });
    const fresh = await selected(page);
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 第一句');
    await comeBack(page);
    await expect.poll(() => selected(page)).toBe(fresh);
    expect(await boxText(page)).toBe('iso 第一句');

    await page.locator('#main .btn-mobile-back').click();
    await card(page, 'dashboard:direct:far:x').click();
    let up = false;
    await page.route('**/api/sessions', async (r) => {
      const res = await r.fetch();
      const body = await res.json();
      if (!up) body.sessions = body.sessions.filter((s) => s.node !== 'pc');
      if (up) body.stats = Object.assign({}, body.stats, { version: 99 });
      await r.fulfill({ response: res, json: body });
    });
    await comeBack(page);
    await page.waitForTimeout(300);
    expect(await selected(page)).toBeFalsy();
    up = true;
    await expect.poll(() => selected(page), { timeout: 12000 }).toBe('dashboard:direct:far:x');
  });
});

test('desktop: the new-session dialog\'s node picker does not move the open session\'s draft', async ({ browser }) => {
  await run(browser, DESKTOP, { sessions: twoNodes() }, async (page) => {
    await card(page, A).click();
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 本机的');
    await page.click('#btn-new-session');
    await page.selectOption('#new-node', 'pc');
    await hide(page);
    expect(await page.evaluate(() => Object.keys(JSON.parse(localStorage.getItem('nz:drafts'))))).toEqual(['chat ' + A + '\tlocal']);
    await page.keyboard.press('Escape');
    await card(page, B).click();
    await card(page, A).click();
    expect(await boxText(page)).toBe('iso 本机的');
  });
});

for (const broken of [false, true]) {
  test('desktop: a new version reloads a hidden tab ' + (broken ? 'only once its drafts can be stored' : 'whose drafts are stored'), async ({ browser }) => {
    await run(browser, DESKTOP, { ws: true }, async (page, mock) => {
      await waitForWs(page, 'CONNECTED');
      await card(page, A).click();
      await page.locator('#msg-input').click();
      await page.keyboard.insertText('iso 旧版本上写的');
      await card(page, B).click();
      if (broken) await page.evaluate(() => { const real = Storage.prototype.setItem; Storage.prototype.setItem = function (k, v) { if (k === 'nz:drafts') throw new Error('QuotaExceededError'); real.call(this, k, v); }; });
      // The Go server writes the page's version; the mock's page has none.
      await page.evaluate(() => { window.__old = true; document.head.insertAdjacentHTML('beforeend', '<meta name="nz-asset-version" content="older">'); });
      await hide(page);
      mock.wsConnections[mock.wsConnections.length - 1].send({ type: 'auth_ok', asset_version: 'newer' });
      if (broken) {
        await page.waitForTimeout(800);
        expect(await page.evaluate(() => window.__old)).toBe(true);
        await expect(page.locator('#asset-skew-banner')).toBeVisible();
        return;
      }
      await page.waitForFunction(() => !window.__old && window.nz && window.nz.test);
      await card(page, A).click();
      expect(await boxText(page)).toBe('iso 旧版本上写的');
    });
  });
}

test('phone: signing in again does not lose the place', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    await card(page, A).click();
    let signedOut = true;
    await page.route('**/api/sessions', (r) => (signedOut ? r.fulfill({ status: 401, body: '{}' }) : r.continue()));
    await hide(page);
    await page.reload();
    await page.locator('#token-input').click();
    await page.keyboard.type('test-token-123');
    signedOut = false;
    await page.click('[data-action="token-save"]');
    await expect.poll(() => selected(page)).toBe(A);
  });
});

test('desktop: 交给 Planner leaves no draft behind, also with another session opened meanwhile', async ({ browser }) => {
  await run(browser, DESKTOP, planner, async (page, mock) => {
    await waitForWs(page, 'CONNECTED');
    await card(page, A).click();
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 交出去');
    let release;
    const held = new Promise((r) => { release = r; });
    await page.route('**/api/planner/send', async (r) => { await held; await r.continue(); });
    await page.click('#btn-handoff');
    await hide(page);
    const stored = () => page.evaluate(() => Object.values(JSON.parse(localStorage.getItem('nz:drafts') || '{}')).map((d) => [d.t, !!d.maybe]));
    expect(await stored()).toEqual([['iso 交出去', true]]);
    await card(page, B).click();
    release();
    await expect.poll(() => mock.plannerSendCalls.length).toBe(1);
    await expect.poll(stored).toEqual([]);
    await card(page, A).click();
    expect(await boxText(page)).toBe('');
  });
});

test('desktop: a session created on another node leaves the open one its draft and attachment', async ({ browser }) => {
  await run(browser, DESKTOP, { sessions: twoNodes(), uploads: true }, async (page) => {
    await card(page, A).click();
    await page.locator('#file-input').setInputFiles({ name: 'a.png', mimeType: 'image/png', buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64') });
    await expect(page.locator('#file-preview .file-thumb.ready')).toHaveCount(1);
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 本机的');
    await page.click('#btn-new-session');
    await page.selectOption('#new-node', 'pc');
    await page.locator('.cmd-palette-item', { hasText: '打开自定义工作目录' }).click();
    await page.fill('#new-workspace', '/home/user/iso');
    await page.click('[data-action="session-create"]');
    await expect.poll(() => selected(page)).not.toBe(A);
    expect(await boxText(page)).toBe('');
    await expect(page.locator('#file-preview .file-thumb')).toHaveCount(0);
    await card(page, A).click();
    expect(await boxText(page)).toBe('iso 本机的');
    await expect(page.locator('#file-preview .file-thumb.ready')).toHaveCount(1);
  });
});

test('desktop: a draft sent in one tab is gone from the other', async ({ browser }) => {
  await run(browser, DESKTOP, {}, async (page, mock) => {
    await card(page, A).click();
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 两个标签页');
    await hide(page);
    const other = await page.context().newPage();
    await other.goto(mock.url + '/dashboard');
    await other.waitForSelector('.session-card');
    await page.click('#btn-send');
    await expect.poll(() => mock.sendCalls.length).toBe(1);
    await expect.poll(() => page.evaluate(() => localStorage.getItem('nz:drafts'))).toBe('{}');
    await card(other, A).click();
    expect(await boxText(other)).toBe('');
  });
});

test('two tabs each with a new session not yet sent: neither takes the other\'s off this device', async ({ browser }) => {
  const s = defaultSessions();
  s.stats.projects = ['alpha', 'beta'].map((name) => ({ name, path: '/w/' + name, favorite: false, github: false, git_remote_url: '' }));
  await run(browser, DESKTOP, { sessions: s }, async (one, mock) => {
    const start = async (page, project) => {
      await page.click('#btn-new-session');
      await page.locator('.cmd-palette-item', { hasText: project }).first().click();
      await expect(page.locator('#msg-input')).toBeVisible();
      return selected(page);
    };
    const stored = (page) => page.evaluate(() => Object.keys(JSON.parse(localStorage.getItem('nz:pending_sessions') || '{}')).sort());
    const two = await one.context().newPage();
    await two.goto(mock.url + '/dashboard');
    await two.waitForSelector('.session-card');
    const a = await start(one, 'alpha');
    await one.locator('#msg-input').click();
    await one.keyboard.insertText('iso 草稿一');
    const b = await start(two, 'beta');
    expect(await stored(two)).toEqual([a, b].sort());
    // Reloaded, the first tab has both, and what was typed in its own.
    await comeBack(one);
    await expect(card(one, b)).toBeVisible();
    await card(one, a).click();
    expect(await boxText(one)).toBe('iso 草稿一');
    // The second tab removes its own: it stays removed, also as the first,
    // which still holds it, writes again; the first's is untouched.
    await card(two, b).hover();
    await card(two, b).locator('.btn-dismiss').click();
    await expect.poll(() => stored(two)).toEqual([a]);
    const c = await start(one, 'alpha');
    expect(await stored(one)).toEqual([a, c].sort());
  });
});
