// E2E: Web Push on the page (push.js, notify.js): the settings section in each
// state, what turning it on, testing and turning it off ask of the server,
// registering again at start and after signing in, and where a clicked push
// leads. PushManager is a stub: a headless browser has no push service.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const KEY = 'BAAA' + 'A'.repeat(83);
const PUSH = { key: KEY, eligible: true };
const SESSION_KEY = 'dashboard:direct:2026-01-01-120000-1:myproject';
const WIRE = { endpoint: 'https://web.push.apple.com/abc', p256dh: 'cHVi', auth: 'YXV0aA' };
const UA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1';

// stubPush: over.permission; over.inBrowser (not opened from the home
// screen); over.wanted: turned on here before; over.subKey: a subscription is there,
// made for that key.
function stubPush(over) {
  window.__log = [];
  let permission = over.permission || 'default';
  class N { constructor(t) { window.__log.push('note ' + t); } close() {} }
  Object.defineProperty(N, 'permission', { get: () => permission });
  N.requestPermission = async () => { window.__log.push('ask'); return (permission = 'granted'); };
  window.Notification = N;
  Object.defineProperty(navigator, 'standalone', { get: () => !over.inBrowser });
  if (over.wanted && !localStorage.getItem('nz:push')) localStorage.setItem('nz:push', '"1"');
  const b64 = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const raw = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0)).buffer;
  let sub = null;
  const make = (key) => ({
    options: { applicationServerKey: key },
    toJSON: () => ({ endpoint: over.wire.endpoint, expirationTime: null, keys: { p256dh: over.wire.p256dh, auth: over.wire.auth } }),
    unsubscribe: async () => { window.__log.push('unsubscribe'); sub = null; return true; },
  });
  if (over.subKey) sub = make(raw(over.subKey));
  if (!window.PushManager) { // Playwright's WebKit on Linux has none
    window.PushManager = function () {};
    const pm = new window.PushManager();
    Object.defineProperty(ServiceWorkerRegistration.prototype, 'pushManager', { get: () => pm });
  }
  PushManager.prototype.getSubscription = async () => sub;
  PushManager.prototype.subscribe = async (o) => {
    window.__log.push('subscribe ' + o.userVisibleOnly + ' ' + b64(o.applicationServerKey.buffer) + ' ' + navigator.userActivation.isActive);
    if (over.refuse) { permission = 'denied'; throw new DOMException('denied', 'NotAllowedError'); }
    permission = 'granted';
    return (sub = sub || make(o.applicationServerKey.buffer));
  };
  window.__shown = [];
  ServiceWorkerRegistration.prototype.showNotification = async (title, o) => { window.__shown.push([title, o.tag, o.data.url]); };
  window.__badges = [];
  navigator.setAppBadge = async (n) => { window.__badges.push(n); };
  navigator.clearAppBadge = async () => { window.__badges.push(0); };
}

async function open(browser, { server = {}, stub = {}, ctx = {} }, fn) {
  const mock = await startMockServer({ push: PUSH, ws: true, ...server });
  const context = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, ...ctx });
  const page = await context.newPage();
  await page.addInitScript(stubPush, { wire: WIRE, ...stub });
  try {
    await page.goto(mock.url + '/dashboard');
    await fn(page, mock);
  } finally {
    await context.close();
    mock.server.close();
  }
}

const log = (page) => page.evaluate(() => window.__log);
const calls = (mock) => mock.pushCalls.map(([m, p]) => m + ' ' + p.replace('/api/push/', ''));

async function settings(page) {
  await page.locator('#abnav-settings').click();
  return page.locator('#settings-push');
}

test('turning it on subscribes from the click; test and off follow', async ({ browser }) => {
  await open(browser, {}, async (page, mock) => {
    const box = await settings(page);
    await box.getByRole('button', { name: '开启推送' }).click();
    await expect(box).toContainText('本设备已开启');
    expect((await log(page))[0]).toBe('subscribe true ' + KEY + ' true');
    expect(mock.pushCalls[0]).toEqual(['PUT', '/api/push/subscription', WIRE]);

    await box.getByRole('button', { name: '发送测试通知' }).click();
    await expect(page.locator('.toast', { hasText: '已发送' })).toBeVisible();
    await box.getByRole('button', { name: '关闭' }).click();
    await expect(box.getByRole('button', { name: '开启推送' })).toBeVisible();
    expect(await log(page)).toContain('unsubscribe');
    const seen = calls(mock);
    expect(seen).toContain('POST test');
    expect(seen.at(-1)).toBe('DELETE subscription');

    // Off stays off at the next start.
    await page.reload();
    await expect((await settings(page)).getByRole('button', { name: '开启推送' })).toBeVisible();
    expect(calls(mock)).toEqual(seen);
  });
});

test('each state says what to do', async ({ browser }) => {
  for (const [name, opts, text] of [
    ['iPhone in the browser', { stub: { inBrowser: true }, ctx: { userAgent: UA } }, '添加到主屏幕'],
    ['refused by the system', { stub: { permission: 'denied' } }, '通知被系统关闭'],
    ['not kept signed in', { server: { push: { key: KEY, eligible: false } } }, '登出后重新登录'],
    ['key unusable', { server: { push: { status: 503, error: '推送密钥文件不可用' } } }, '推送密钥文件不可用'],
  ]) {
    await open(browser, opts, async (page, mock) => {
      const box = await settings(page);
      await expect(box, name).toContainText(text);
      await expect(box.getByRole('button'), name).toHaveCount(0);
      expect(mock.pushCalls, name).toEqual([]);
    });
  }
  await open(browser, { ctx: { userAgent: UA } }, async (page) => {
    await expect((await settings(page)).getByRole('button', { name: '开启推送' })).toBeVisible();
  });
  await open(browser, { stub: { refuse: true } }, async (page) => {
    const box = await settings(page);
    await box.getByRole('button', { name: '开启推送' }).click();
    await expect(box).toContainText('通知被系统关闭');
  });
  await open(browser, { server: { pushAnswer: { status: 502, error: '服务器连不上 web.push.apple.com' } } }, async (page) => {
    const box = await settings(page);
    await box.getByRole('button', { name: '开启推送' }).click();
    await expect(page.locator('.toast', { hasText: '服务器连不上' })).toBeVisible();
    await expect(box.getByRole('button', { name: '开启推送' })).toBeEnabled();
  });
});

test('at start the subscription is registered again, made anew for another key', async ({ browser }) => {
  await open(browser, { stub: { permission: 'granted', wanted: true, subKey: KEY } }, async (page, mock) => {
    await expect.poll(() => calls(mock)).toEqual(['PUT subscription']);
    expect(await log(page)).not.toContain('unsubscribe');
  });
  await open(browser, { stub: { permission: 'granted', wanted: true, subKey: 'BBBB' + KEY.slice(4) } }, async (page, mock) => {
    await expect.poll(() => calls(mock)).toEqual(['PUT subscription']);
    expect((await log(page)).map((l) => l.split(' ')[0])).toEqual(['unsubscribe', 'subscribe']);
  });
  // Not turned on here: nothing is asked of the server.
  await open(browser, { stub: { permission: 'granted' } }, async (page, mock) => {
    await waitForWs(page);
    expect(await log(page)).toEqual([]);
    expect(mock.pushCalls).toEqual([]);
  });
});

test('signing in on the page registers it again', async ({ browser }) => {
  await open(browser, {
    server: { requireAuth: true, authToken: 'secret-token' },
    stub: { permission: 'granted', wanted: true, subKey: KEY },
  }, async (page, mock) => {
    await page.fill('#token-input', 'secret-token');
    const before = mock.pushCalls.length;
    await page.locator('[data-action="token-save"]').click();
    await expect.poll(() => mock.pushCalls.length).toBeGreaterThan(before);
  });
});

test('a subscribed page shows this node\'s notify frames as the push would, under its tag; the badge follows the counts', async ({ browser }) => {
  for (const wanted of [true, false]) {
    await open(browser, { stub: { permission: 'granted', wanted, subKey: KEY } }, async (page, mock) => {
      await waitForWs(page);
      if (wanted) await expect.poll(() => calls(mock)).toEqual(['PUT subscription']);
      await page.evaluate(() => Object.defineProperty(document, 'hidden', { configurable: true, get: () => true }));
      const conn = mock.wsConnections.at(-1);
      conn.send({ type: 'notify', id: 'in_1', title: '本机', key: SESSION_KEY });
      conn.send({ type: 'notify', id: 'in_2', title: '另一台', key: SESSION_KEY, node: 'mac' });
      conn.send({ type: 'inbox_count', open: 4, badge: 3 });
      await expect.poll(() => page.evaluate(() => window.__badges.at(-1))).toBe(3);
      expect((await log(page)).filter((l) => l.startsWith('note')).sort()).toEqual(wanted ? ['note 另一台'] : ['note 另一台', 'note 本机']);
      const shown = await page.evaluate(() => window.__shown);
      expect(shown).toEqual(wanted ? [['本机', 'in_1', '/dashboard#session=' + encodeURIComponent(SESSION_KEY) + '&item=in_1']] : []);
      conn.send({ type: 'inbox_count', open: 0, badge: 0 });
      await expect.poll(() => page.evaluate(() => window.__badges.at(-1))).toBe(0);
    });
  }
});

test('the page answers a clicked push and opens its session', async ({ browser, browserName }) => {
  test.skip(browserName !== 'chromium', 'only Chromium lets the test into the service worker');
  await open(browser, {}, async (page) => {
    await waitForWs(page);
    await page.waitForFunction((k) => !!window.nz.test.sessionsData[window.nz.test.sid(k, 'local')], SESSION_KEY);
    const ctx = page.context();
    const sw = ctx.serviceWorkers()[0] || await ctx.waitForEvent('serviceworker');
    const answered = await sw.evaluate(async (hash) => {
      const [c] = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
      // eslint-disable-next-line no-undef
      return answers(c, hash);
    }, '#session=' + SESSION_KEY + '&item=in_1');
    expect(answered).toBe(true);
    await page.waitForFunction((k) => window.nz.test.selectedKey === k, SESSION_KEY);
  });
});

test('allowing notifications from the Planner page turns push on, and says when it did not', async ({ browser }) => {
  for (const [server, prepared, ok] of [
    [{}, true, true],
    [{}, false, true], // clicked before it was ready
    [{ pushAnswer: { status: 502, error: '服务器连不上 web.push.apple.com' } }, true, false],
    [{ push: { key: KEY, eligible: false } }, true, false],
  ]) {
    await open(browser, { server }, async (page, mock) => {
      await page.evaluate(async (prepared) => {
        const { preparePush } = await import('/static/push.js');
        if (prepared) preparePush();
        await navigator.serviceWorker.ready;
        const b = Object.assign(document.createElement('button'), { id: 'try', textContent: 'try' });
        b.style.cssText = 'position:fixed;top:0;left:0;z-index:99999';
        b.onclick = async () => (await import('/static/push.js')).allowNotifications();
        document.body.append(b);
      }, prepared);
      await page.waitForTimeout(500);
      await page.locator('#try').click();
      if (!server.push) await expect.poll(() => calls(mock)).toEqual(['PUT subscription']);
      const said = page.locator('.toast', { hasText: '页面关着时收不到通知' });
      if (ok) await expect(said).toHaveCount(0); else await expect(said).toBeVisible();
      // Allowed but not registered: the next start tries again.
      expect(await page.evaluate(() => localStorage.getItem('nz:push'))).toBe('"1"');
    });
  }
});
