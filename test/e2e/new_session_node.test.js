// E2E: the node picker of the new-session dialogs (auth_modal.js). What is
// picked there is for the session to be created: the open session's next
// message still goes to its own node.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';

async function run(browser, fn) {
  const sessions = defaultSessions();
  sessions.nodes = { local: { display_name: 'Local', status: 'ok' }, pc: { display_name: 'PC', status: 'ok' } };
  const mock = await startMockServer({ ws: true, sessions });
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const say = async (text) => {
    const sends = () => mock.wsConnections.flatMap((c) => c.messages).filter((m) => m.type === 'send');
    const n = sends().length;
    await page.locator('#msg-input').click();
    await page.keyboard.insertText(text);
    await page.keyboard.press('Enter');
    await expect.poll(() => sends().length).toBe(n + 1);
    return sends()[n];
  };
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('.session-card[data-key="' + A + '"]');
    await fn(page, say);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('the palette dismissed after picking another node: the open session sends to its own', async ({ browser }) => {
  await run(browser, async (page, say) => {
    await page.click('#btn-new-session');
    await page.selectOption('#new-node', 'pc');
    await page.locator('#cp-input').press('Escape');
    await expect(page.locator('.cmd-palette-overlay')).toHaveCount(0);
    const m = await say('iso 还在本机');
    expect(m.key).toBe(A);
    expect(m.node).toBeUndefined();
    expect(await page.evaluate(() => localStorage.getItem('nz_selectedNode'))).not.toBe('pc');
  });
});

test('the custom-directory dialog keeps the palette\'s node, and cancelled leaves the open session its own', async ({ browser }) => {
  await run(browser, async (page, say) => {
    const custom = async () => {
      await page.click('#btn-new-session');
      await page.selectOption('#new-node', 'pc');
      await page.locator('.cmd-palette-item', { hasText: '打开自定义工作目录' }).click();
      await expect(page.locator('.modal-overlay #new-node')).toHaveValue('pc');
    };
    await custom();
    await page.click('[data-action="modal-close"]');
    expect((await say('iso 还在本机')).node).toBeUndefined();
    await custom();
    await page.fill('#new-workspace', '/home/user/iso');
    await page.click('[data-action="session-create"]');
    expect(await say('iso 去那边')).toMatchObject({ node: 'pc', workspace: '/home/user/iso' });
  });
});

test('the palette lists the picked node\'s projects, and 快速新建 goes there', async ({ browser }) => {
  await run(browser, async (page, say) => {
    await page.click('#btn-new-session');
    await expect(page.locator('.cmd-palette-item', { hasText: 'myproject' })).toHaveCount(1);
    await page.selectOption('#new-node', 'pc');
    await expect(page.locator('.cmd-palette-item', { hasText: 'myproject' })).toHaveCount(0);
    await expect(page.locator('.cmd-palette-item', { hasText: '快速新建' })).toContainText('PC');
    await page.locator('.cmd-palette-item', { hasText: '快速新建' }).click();
    expect((await say('iso 快速')).node).toBe('pc');
  });
});

test('asked for twice while its lists load, the palette opens once and works', async ({ browser }) => {
  await run(browser, async (page) => {
    // Past the 60s the page keeps the lists it read when it loaded.
    await page.evaluate(async () => {
      const { serverInfo } = await import('/static/state.js');
      serverInfo.accessProfilesFetchedAt = 0;
      serverInfo.accessProfiles = null;
    });
    let release;
    const held = new Promise((r) => { release = r; });
    let asked = 0;
    await page.route((u) => u.pathname === '/api/access-profiles', async (route) => {
      asked++;
      await held;
      await route.fulfill({ status: 200, contentType: 'application/json', body: '{"profiles":[],"default":""}' });
    });
    await page.click('#btn-new-session');
    await expect.poll(() => asked).toBe(1);
    await page.click('#btn-new-session');
    release();
    await expect(page.locator('.cmd-palette-overlay')).toHaveCount(1);
    await page.waitForTimeout(200);
    await expect(page.locator('.cmd-palette-overlay')).toHaveCount(1);
    await expect(page.locator('.cmd-palette-item', { hasText: 'myproject' })).toHaveCount(1);
    // Closed, it opens again.
    await page.locator('#cp-input').press('Escape');
    await expect(page.locator('.cmd-palette-overlay')).toHaveCount(0);
    await page.click('#btn-new-session');
    await expect(page.locator('.cmd-palette-overlay')).toHaveCount(1);
  });
});
