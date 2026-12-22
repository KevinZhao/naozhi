// E2E: 已登录的设备 on the settings page (settings_devices.js), and the "stay
// signed in" choice of the login dialog.
const fs = require('fs');
const path = require('path');
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');

const ago = (h) => new Date(Date.now() - h * 3600000).toISOString();
const DEVICES = [
  { id: 'd-phone', name: 'iPhone', created: ago(100), last_seen: ago(0), remember: true, current: true },
  { id: 'd-mac', name: 'Mac · Chrome', created: ago(200), last_seen: ago(72), remember: true, current: false },
  { id: 'd-win', name: '<b>Windows</b>', created: ago(1), last_seen: ago(0.5), remember: false, current: false },
];

async function openSettings(browser, over, fn) {
  const mock = await startMockServer(over);
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  try {
    await page.goto(mock.url + '/dashboard');
    await page.locator('#abnav-settings').click();
    await fn(page, mock);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('lists the devices, this one marked, and signs one out', async ({ browser }) => {
  await openSettings(browser, { devices: DEVICES }, async (page, mock) => {
    const rows = page.locator('#settings-devices .sa-row');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toContainText('本机');
    await expect(rows.nth(1)).toContainText('3 天前用过');
    await expect(rows.nth(2)).toContainText('<b>Windows</b>');
    await rows.nth(1).getByRole('button', { name: '登出' }).click();
    await expect(rows).toHaveCount(2);
    expect(mock.deviceCalls).toEqual(['DELETE d-mac']);
  });
});

test('signing out the others and this one asks first', async ({ browser }) => {
  await openSettings(browser, { devices: DEVICES }, async (page, mock) => {
    const box = page.locator('#settings-devices');
    await box.getByRole('button', { name: '登出其他设备' }).click();
    await page.locator('.confirm-overlay').getByRole('button', { name: '取消' }).click();
    expect(mock.deviceCalls).toEqual([]);
    await box.getByRole('button', { name: '登出其他设备' }).click();
    await page.locator('.confirm-overlay .danger').click();
    await expect(box.locator('.sa-row')).toHaveCount(1);
    await expect(box.getByRole('button', { name: '登出其他设备' })).toHaveCount(0);

    await box.locator('.sa-row button').click();
    const reloaded = page.waitForEvent('load');
    await page.locator('.confirm-overlay .danger').click();
    await reloaded;
    expect(mock.deviceCalls).toEqual(['POST revoke-others', 'DELETE d-phone']);
  });
});

test('a sign-out that was not saved says so; no token configured shows no list', async ({ browser }) => {
  await openSettings(browser, { devices: DEVICES, deviceStatus: 500 }, async (page) => {
    await page.locator('#settings-devices .sa-row').nth(1).getByRole('button').click();
    await expect(page.locator('.toast', { hasText: 'iso 没能写入磁盘' })).toBeVisible();
  });
  await openSettings(browser, {}, async (page) => {
    await expect(page.locator('#settings-auth h2')).toBeVisible();
    await expect(page.locator('#settings-devices')).toBeHidden();
  });
});

test('the login dialog sends whether to stay signed in', async ({ browser }) => {
  for (const keep of [true, false]) {
    const mock = await startMockServer({ requireAuth: true, authToken: 'secret-token' });
    const page = await browser.newPage();
    try {
      await page.goto(mock.url + '/dashboard');
      await page.fill('#token-input', 'secret-token');
      await expect(page.locator('#token-remember')).toBeChecked();
      if (!keep) await page.locator('.auth-keep').click();
      await page.locator('[data-action="token-save"]').click();
      await expect(page.locator('.modal-overlay')).toHaveCount(0);
      expect(JSON.parse(mock.loginCalls[0])).toEqual({ token: 'secret-token', remember: keep });
    } finally {
      await page.close();
      mock.server.close();
    }
  }
});

// The server's own login page, shown before the dashboard: read from its Go
// source, since the mock server has no such page.
test('the login page sends the choice and comes back to the same deep link', async ({ browser }) => {
  const go = fs.readFileSync(path.join(__dirname, '../../internal/dashboard/auth/handlers.go'), 'utf8');
  const html = go.split('const loginPageHTML = `')[1].split('`')[0];
  for (const keep of [true, false]) {
    const mock = await startMockServer({});
    const page = await browser.newPage();
    try {
      const bodies = [];
      await page.route('**/dashboard', (r) => (bodies.length
        ? r.fulfill({ contentType: 'text/html', body: 'in' }) : r.fulfill({ contentType: 'text/html', body: html })));
      await page.route('**/api/auth/login', (r) => { bodies.push(r.request().postDataJSON()); return r.fulfill({ json: { status: 'ok' } }); });
      await page.goto(mock.url + '/dashboard#planner&item=in_1');
      await page.fill('#token', 'tok');
      await expect(page.locator('#remember')).toBeChecked();
      if (!keep) await page.locator('.keep').click();
      await page.getByRole('button').click();
      await expect(page.locator('body')).toHaveText('in');
      expect(bodies).toEqual([{ token: 'tok', remember: keep }]);
      expect(new URL(page.url()).hash).toBe('#planner&item=in_1');
    } finally {
      await page.close();
      mock.server.close();
    }
  }
});
