// E2E: the workbench (workbench.js / workbench_panes.js) — it never opens by
// itself nor collapses the session sidebar where the window has room for both
// (D91): a session's new output
// raises the "产出 N" on its 工作台 button; its 产出 · 文件 · 详情 tabs; and
// the files view's 成品库.
const { test, expect, devices } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120001-2:otherproject';
const WS = '/home/user/workspace/myproject';
const now = Date.now();
const file = (key, p, ago) => ({ key, time: new Date(now - ago).toISOString(), type: 'output', summary: p, path: p, dir: WS, root: 'session:' + key });
const pr = (key, n, ago) => ({ key, time: new Date(now - ago).toISOString(), type: 'pr_create', summary: 'gh pr create', url: 'https://github.com/acme/myproject/pull/' + n, state: 'opened' });

// routeFiles answers the file API: a listing with one folder and one file,
// and a preview of whatever path is asked for that echoes it.
async function routeFiles(page) {
  await page.route('**/api/projects/files/list?*', (route) => {
    const dir = new URL(route.request().url()).searchParams.get('dir') || '';
    route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify({ root_name: 'myproject', entries: dir ? [{ name: 'notes.txt', size: 9 }] : [{ name: 'docs', is_dir: true }, { name: 'main.go', size: 120 }] }),
    });
  });
  await page.route('**/api/projects/file?*', (route) => {
    const p = new URL(route.request().url()).searchParams.get('path');
    route.fulfill({ contentType: 'application/json', body: JSON.stringify({ content: 'content of ' + p, size: 20, mime: 'text/plain' }) });
  });
}

const drawer = (page) => page.locator('#fv-drawer');
const tab = (page, name) => page.locator(`#fv-drawer .wb-tab[data-wb-tab="${name}"]`);

test('a new output counts on the 工作台 button; the workbench never opens by itself', async ({ page }) => {
  const outputs = [file(A, 'old.md', 3600000)];
  const mock = await startMockServer({ ws: true, outputs });
  await routeFiles(page);
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click(`.session-card[data-key="${A}"]`);
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    await expect.poll(() => conn.messages.filter((m) => m.type === 'subscribe' && m.key === A).length).toBe(1);
    const btn = page.locator('.main-header .btn-workbench');
    await expect(btn).toHaveText('工作台产出 1');

    // Live events of a local session come as history frames, as the hub pushes them.
    const event = (ev) => conn.send({ type: 'history', key: A, events: [{ time: Date.now(), uuid: 'wb-' + Math.random(), ...ev }] });
    outputs.unshift(file(A, 'docs/report.md', 0));
    event({ type: 'tool_use', tool: 'Write', summary: 'docs/report.md', path: 'docs/report.md', activity: 'output' });
    await expect(btn).toHaveText('工作台产出 2');
    // One written by Bash, found at turn end.
    outputs.unshift(file(A, 'chart.png', 0));
    event({ type: 'result', summary: 'done' });
    await expect(btn).toHaveText('工作台产出 3');
    await expect(drawer(page)).not.toHaveClass(/fv-open/);

    // The button opens it, on 产出 with nothing previewed yet.
    await btn.click();
    await expect(drawer(page)).toHaveClass(/fv-open/);
    await expect(tab(page, 'outputs')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#wb-outputs .files-row')).toHaveCount(3);
    await expect(page.locator('#wb-outputs-count')).toHaveText('3');
    await page.click('#fv-btn-close');

    // Another session's button counts its own outputs.
    await page.click(`.session-card[data-key="${B}"]`);
    await expect(btn).toHaveText('工作台');
  } finally {
    // Not awaited: the page's socket keeps the server open.
    mock.server.close();
  }
});

test('phone: an output only counts on the header button, which opens it full screen', async ({ browser }) => {
  const ctx = await browser.newContext({ ...devices['iPhone 13'] });
  const page = await ctx.newPage();
  const outputs = [];
  const mock = await startMockServer({ ws: true, outputs });
  await routeFiles(page);
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click(`.session-card[data-key="${A}"]`);
    await expect.poll(() => mock.outputsCalls.filter((k) => k === A).length).toBe(1);
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    outputs.unshift(file(A, 'chat.md', 0));
    conn.send({ type: 'event', key: A, event: { time: Date.now(), type: 'tool_use', tool: 'Write', summary: 'chat.md', path: 'chat.md', activity: 'output' } });
    const btn = page.locator('.main-header .btn-workbench');
    await expect(btn).toHaveText('工作台产出 1');
    await expect(btn).toBeInViewport();
    await expect(drawer(page)).not.toHaveClass(/fv-open/);
    await page.screenshot({ path: test.info().outputPath('workbench-count-mobile.png') });
    await btn.click();
    await expect(drawer(page)).toHaveClass(/fv-open/);
    const box = await drawer(page).boundingBox();
    expect(Math.round(box.width)).toBe(page.viewportSize().width);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('tabs: 产出 previews and links PRs, 文件 browses the session tree, 详情, 放大', async ({ page }) => {
  const mock = await startMockServer({
    outputs: [file(A, 'site/index.md', 60000), pr(A, 7, 120000), file(A, 'deck.pptx', 180000)],
    sessionDetails: {
      [A]: { key: A, name: 'iso-report', workspace: { id: 'w1', name: 'myproject' }, health: { id: A, state: 'stalled', since: new Date(now - 3600000).toISOString(), evidence: 'no output for 61m' } },
    },
  });
  await routeFiles(page);
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click(`.session-card[data-key="${A}"]`);
    await page.click('.main-header .btn-workbench');
    await expect(drawer(page)).toHaveClass(/fv-open/);
    // The session sidebar stays (D91 S6), and the transcript beside it keeps
    // room for its composer.
    await expect(page.locator('body')).not.toHaveClass(/sidebar-collapsed/);
    await expect(page.locator('#sidebar')).toBeVisible();
    expect((await page.locator('#main').boundingBox()).width).toBeGreaterThanOrEqual(420);
    expect((await page.locator('#msg-input').boundingBox()).width).toBeGreaterThanOrEqual(120);
    // Nothing previewed yet: it opens on 产出.
    await expect(tab(page, 'outputs')).toHaveAttribute('aria-selected', 'true');
    const rows = page.locator('#wb-outputs .files-row');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(1)).toHaveAttribute('href', 'https://github.com/acme/myproject/pull/7');
    await expect(rows.nth(1)).toHaveAttribute('target', '_blank');
    await expect(rows.nth(2)).toHaveClass(/wb-out-off/);
    // The directory under the name, only when the path has one: a file at
    // the root does not repeat its name.
    await expect(rows.nth(0).locator('.wb-out-path')).toHaveText('site');
    await expect(rows.nth(2).locator('.wb-out-path')).toHaveCount(0);
    await expect(rows.nth(2)).toHaveAttribute('title', /^deck\.pptx/);
    // From the keyboard; what the preview cannot show is no Tab stop.
    await expect(rows.nth(2)).not.toHaveAttribute('tabindex');
    await rows.nth(0).focus();
    await page.keyboard.press('Enter');
    await expect(tab(page, 'preview')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#fv-body')).toContainText('content of site/index.md');

    await tab(page, 'files').click();
    await expect(page.locator('#wb-files-crumbs')).toHaveText('会话 · myproject');
    await page.locator('#wb-files-list .files-row[data-name="docs"]').focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#wb-files-crumbs')).toContainText('docs');
    await page.locator('#wb-files-list .files-row[data-name="notes.txt"]').click();
    await expect(tab(page, 'preview')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#fv-body')).toContainText('content of docs/notes.txt');

    await tab(page, 'details').click();
    const details = page.locator('#wb-details');
    await expect(details).toContainText(A);
    await expect(details).toContainText('iso-report');
    await expect(details).toContainText('停滞');
    await expect(details).toContainText(WS);

    await page.click('#wb-btn-max');
    await expect(drawer(page)).toHaveClass(/wb-max/);
    const vw = page.viewportSize().width;
    expect(Math.round((await drawer(page).boundingBox()).width)).toBe(vw);
    await page.click('#wb-btn-max');
    await expect(drawer(page)).not.toHaveClass(/wb-max/);

    // Another session's tabs follow the selection.
    await page.locator(`.session-card[data-key="${B}"]`).click();
    await tab(page, 'outputs').click();
    await expect(page.locator('#wb-outputs')).toContainText('这个会话还没有产出');
  } finally {
    await new Promise((r) => mock.server.close(r));
  }
});

test('a window with no room for the sidebar: it folds away while the workbench is open, and comes back with the room', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 820, height: 800 } });
  const page = await ctx.newPage();
  const mock = await startMockServer({ outputs: [] });
  const sidebar = page.locator('#sidebar');
  const toggle = page.locator('.main-header .btn-workbench');
  const mainW = async () => (await page.locator('#main').boundingBox()).width;
  const resize = (width) => page.setViewportSize({ width, height: 800 });
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click(`.session-card[data-key="${A}"]`);
    await toggle.click();
    await expect(drawer(page)).toHaveClass(/fv-open/);
    await expect(sidebar).toBeHidden();
    expect(await mainW()).toBeGreaterThanOrEqual(400);
    expect((await page.locator('#msg-input').boundingBox()).width).toBeGreaterThanOrEqual(120);
    const send = await page.locator('#btn-send').boundingBox();
    expect(send.x + send.width).toBeLessThanOrEqual((await drawer(page).boundingBox()).x);
    await page.click('#fv-btn-close');
    await expect(sidebar).toBeVisible();

    // Open as the window narrows and widens: away, and back.
    await resize(1280);
    await toggle.click();
    await expect(sidebar).toBeVisible();
    await resize(900);
    await expect(sidebar).toBeHidden();
    await expect.poll(mainW).toBeGreaterThanOrEqual(420);
    await resize(1280);
    await expect(sidebar).toBeVisible();
    await expect.poll(mainW).toBeGreaterThanOrEqual(420);

    // Brought back by the user while there is no room, it stays.
    await resize(900);
    await expect(sidebar).toBeHidden();
    await page.locator('#btn-sidebar-toggle').click();
    await expect(sidebar).toBeVisible();
    await resize(880);
    await expect.poll(() => page.evaluate(() => document.getElementById('fv-drawer').getBoundingClientRect().right)).toBe(880);
    await expect(sidebar).toBeVisible();
    await page.click('#fv-btn-close');
    await expect(sidebar).toBeVisible();

    // Folded by the user, it stays folded.
    await page.locator('#resizer').hover();
    await page.locator('#btn-sidebar-toggle').click();
    await expect(sidebar).toBeHidden();
    await toggle.click();
    await resize(1280);
    await expect.poll(mainW).toBeGreaterThanOrEqual(420);
    await page.click('#fv-btn-close');
    await expect(sidebar).toBeHidden();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the workbench follows the window: a dragged width comes back, a phone\'s full screen docks, and a closed 追问 gives the sidebar back', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 800 } });
  const page = await ctx.newPage();
  const mock = await startMockServer({
    outputs: [],
    keyEvents: { [A]: [{ type: 'text', detail: '这是回答。'.repeat(120), time: now - 50000, uuid: 'wb-t1' }] },
  });
  const sidebar = page.locator('#sidebar');
  const main = page.locator('#main');
  const toggle = page.locator('.main-header .btn-workbench');
  const wbW = async () => Math.round((await drawer(page).boundingBox()).width);
  const resize = (width) => page.setViewportSize({ width, height: 800 });
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click(`.session-card[data-key="${A}"]`);
    await toggle.click();
    const seam = await page.locator('#split-resizer').boundingBox();
    await page.mouse.move(seam.x + 3, 300);
    await page.mouse.down();
    await page.mouse.move(seam.x + 103, 300);
    await page.mouse.up();
    const dragged = await wbW();
    await resize(900);
    await expect.poll(wbW).toBeLessThan(dragged);
    await resize(1600);
    await expect.poll(wbW).toBe(dragged);

    // 追问 folds the sidebar; the workbench left open has room for it.
    const reply = page.locator('#events-scroll .event.text').last();
    await reply.hover();
    await reply.locator('[data-action="ask-aside"]').click();
    await expect(sidebar).toBeHidden();
    await page.evaluate(() => import('/static/aside_drawer.js').then((m) => m.closeScratchDrawer()));
    await expect(sidebar).toBeVisible();
    await expect(drawer(page)).toHaveClass(/fv-open/);
    await page.click('#fv-btn-close');

    // Opened full screen on a phone, then turned or widened.
    await resize(700);
    await toggle.click();
    await expect.poll(wbW).toBe(700);
    await resize(900);
    await expect(sidebar).toBeHidden();
    await expect.poll(async () => {
      const m = await main.boundingBox();
      return m.width >= 420 && m.x + m.width <= (await drawer(page).boundingBox()).x + 1;
    }).toBe(true);
    await page.click('#fv-btn-close');

    // So is 追问, and the sidebar folds for it as when it opens there.
    await resize(700);
    await page.evaluate(() => import('/static/aside_drawer.js').then((m) => m.askAside([...document.querySelectorAll('#events-scroll [data-action="ask-aside"]')].pop())));
    await expect(page.locator('#aside-drawer')).toHaveClass(/visible/);
    await resize(900);
    await expect(sidebar).toBeHidden();
    await expect.poll(async () => (await main.boundingBox()).width).toBeGreaterThanOrEqual(420);
    await page.evaluate(() => import('/static/aside_drawer.js').then((m) => m.closeScratchDrawer()));
    await expect(sidebar).toBeVisible();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the conversation stays at its latest as the window narrows and widens beside the workbench', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1300, height: 800 } });
  const page = await ctx.newPage();
  const mock = await startMockServer({
    outputs: [],
    keyEvents: { [A]: Array.from({ length: 30 }, (_, i) => ({ type: 'text', detail: '这是回答。'.repeat(120), time: now - 50000 + i, uuid: 'wb-s' + i })) },
  });
  const sidebar = page.locator('#sidebar');
  const gap = () => page.evaluate(() => new Promise((done) => {
    // Two frames: the scroll the resize caused is dispatched, and answered.
    requestAnimationFrame(() => requestAnimationFrame(() => {
      const el = document.getElementById('events-scroll');
      done(Math.round(el.scrollHeight - el.scrollTop - el.clientHeight));
    }));
  }));
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click(`.session-card[data-key="${A}"]`);
    await expect(page.locator('#events-scroll .event.text')).toHaveCount(30);
    await page.locator('.main-header .btn-workbench').click();
    await expect.poll(gap).toBeLessThanOrEqual(1);
    await page.setViewportSize({ width: 900, height: 800 });
    await expect(sidebar).toBeHidden();
    await expect.poll(gap).toBeLessThanOrEqual(1);
    await page.setViewportSize({ width: 1300, height: 800 });
    await expect(sidebar).toBeVisible();
    await expect.poll(gap).toBeLessThanOrEqual(1);

    // A reader who moved up is left there.
    await page.locator('#events-scroll').hover();
    await page.mouse.wheel(0, -3000);
    await expect.poll(gap).toBeGreaterThan(1000);
    await page.setViewportSize({ width: 900, height: 800 });
    await expect(sidebar).toBeHidden();
    expect(await gap()).toBeGreaterThan(1000);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('成品库 lists every session\'s outputs by day and previews them', async ({ page }) => {
  const mock = await startMockServer({
    outputs: [file(B, 'plan.md', 60000), pr(A, 9, 120000), file(A, 'old/report.md', 3 * 86400000)],
  });
  await routeFiles(page);
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click('#abnav-files');
    await page.locator('#files-quickjump .files-qj[data-library]').click();
    await expect(page.locator('#files-crumbs')).toHaveText('成品库');
    await expect(page.locator('#files-upload-btn')).toBeHidden();
    const list = page.locator('#files-list');
    await expect(list.locator('.wb-group')).toHaveCount(2);
    await expect(list.locator('.wb-group').first()).toHaveText('今天');
    await expect(list.locator('.files-row')).toHaveCount(3);
    // Rows name the session that made them.
    await expect(list.locator('.files-row').first()).toContainText('review this code');
    await expect(list.locator('a.files-row')).toHaveAttribute('href', 'https://github.com/acme/myproject/pull/9');
    await list.locator('.files-row[data-kind="output"]').first().click();
    await expect(page.locator('#files-main-title')).toHaveText('plan.md');
    await expect(page.locator('#files-main-body')).toContainText('content of plan.md');
    expect(mock.outputsCalls).toContain('');
  } finally {
    await new Promise((r) => mock.server.close(r));
  }
});
