// E2E: moving on in the files view while something is still out (files_view.js).
// A batch upload stays in the directory it was dropped in, its overwrite
// included, and a slower listing or preview of what was left behind does not
// paint over what is shown now.
//
// 跑法：cd test/e2e && npx playwright test files_switch.test.js --project=desktop-chrome
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');

const json = (body, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

let mock;
test.beforeAll(async () => { mock = await startMockServer(); });
test.afterAll(async () => { await new Promise((r) => mock.server.close(r)); });

const row = (page, name) => page.locator(`#files-list .files-row[data-name="${name}"]`);
const crumbs = (page) => page.locator('#files-crumbs');

// openFiles opens the view on a tree of directories a, b and bad, each with
// one file in-<dir>.txt. hold(dir) keeps that directory's listing out until
// the function it returns is called; bad's then fails.
async function openFiles(page) {
  const gates = {};
  await page.route('**/api/projects/files/list?*', async (route) => {
    const dir = new URL(route.request().url()).searchParams.get('dir') || '';
    if (gates[dir]) await gates[dir];
    if (dir === 'bad') return route.fulfill(json({ error: 'boom' }, 500));
    return route.fulfill(json({ entries: dir ? [{ name: `in-${dir}.txt`, size: 3 }] : ['a', 'b', 'bad'].map((name) => ({ name, is_dir: true })) }));
  });
  await page.goto(mock.url + '/dashboard');
  await page.click('#abnav-files');
  await expect(row(page, 'a')).toBeVisible();
  const settle = (dir) => async (release) => {
    const done = page.waitForResponse((r) => r.url().includes('/files/list') && r.url().includes('dir=' + dir));
    release();
    await done;
    await page.waitForTimeout(200);
  };
  return (dir) => {
    let release;
    gates[dir] = new Promise((r) => { release = r; });
    return () => settle(dir)(release);
  };
}

const toRoot = (page) => crumbs(page).locator('.files-crumb').first().click();

test('the rows are Tab stops: Enter and Space open a directory, a symlink row is none', async ({ page }) => {
  await page.route('**/api/projects/files/list?*', (route) => {
    const dir = new URL(route.request().url()).searchParams.get('dir') || '';
    return route.fulfill(json({ entries: dir ? [{ name: 'in.txt', size: 3 }] : [{ name: 'ln', symlink: true }, { name: 'docs', is_dir: true }] }));
  });
  await page.goto(mock.url + '/dashboard');
  await page.click('#abnav-files');
  await expect(row(page, 'docs')).toBeVisible();
  await crumbs(page).locator('.files-crumb').last().focus();
  await page.keyboard.press('Tab');
  await expect(row(page, 'docs')).toBeFocused();
  // An Enter that ends an IME composition is not the row's.
  await row(page, 'docs').dispatchEvent('keydown', { key: 'Enter', keyCode: 229, bubbles: true });
  await expect(row(page, 'docs')).toBeVisible();
  await page.keyboard.press('Enter');
  await expect(row(page, 'in.txt')).toBeVisible();
  await page.keyboard.press('Tab');
  await expect(page.locator('#files-list .files-up')).toBeFocused();
  await page.keyboard.press('Space');
  await expect(row(page, 'docs')).toBeVisible();
});

test('a batch upload stays in its directory when the view moves to another', async ({ page }) => {
  await openFiles(page);
  await row(page, 'a').click();
  await expect(row(page, 'in-a.txt')).toBeVisible();

  const uploads = [];
  let release;
  const first = new Promise((r) => { release = r; });
  await page.route('**/api/projects/files/upload*', async (route) => {
    const body = route.request().postDataBuffer().toString('latin1');
    const field = (re) => (re.exec(body) || [])[1] || '';
    uploads.push({
      dir: field(/name="dir"\r\n\r\n([^\r]*)/), file: field(/filename="([^"]*)"/),
      overwrite: route.request().url().includes('overwrite=1'),
    });
    if (uploads.length === 1) {
      await first;
      return route.fulfill(json({ error: 'exists' }, 409));
    }
    return route.fulfill(json({ ok: true }));
  });
  const asked = [];
  page.on('dialog', (d) => { asked.push(d.message()); d.accept(); });

  await page.setInputFiles('#files-upload-input', [
    { name: 'config.yaml', mimeType: 'text/plain', buffer: Buffer.from('x') },
    { name: 'two.txt', mimeType: 'text/plain', buffer: Buffer.from('y') },
  ]);
  await expect.poll(() => uploads.length).toBe(1);
  await toRoot(page);
  await row(page, 'b').click();
  await expect(row(page, 'in-b.txt')).toBeVisible();
  release();
  await expect.poll(() => uploads.length).toBe(3);
  expect(uploads).toEqual([
    { dir: 'a', file: 'config.yaml', overwrite: false },
    { dir: 'a', file: 'config.yaml', overwrite: true },
    { dir: 'a', file: 'two.txt', overwrite: false },
  ]);
  expect(asked).toEqual(['“a/config.yaml” 已存在，覆盖？']);
  // The view stays where the user went.
  await expect(page.locator('#files-progress .files-prow')).toHaveCount(0);
  await expect(crumbs(page)).toContainText('b');
  await expect(row(page, 'in-b.txt')).toBeVisible();
});

test('a slower listing of a directory left behind, answered or failed, does not replace the current one', async ({ page }) => {
  const hold = await openFiles(page);
  for (const slow of ['a', 'bad']) {
    const answer = hold(slow);
    await row(page, slow).click();
    await expect(crumbs(page)).toBeVisible();
    await toRoot(page);
    await row(page, 'b').click();
    await expect(row(page, 'in-b.txt')).toBeVisible();
    await answer();
    await expect(row(page, 'in-b.txt'), slow).toBeVisible();
    await expect(page.locator('#files-list .files-row[data-kind="file"]'), slow).toHaveCount(1);
    await toRoot(page);
    await expect(row(page, 'a')).toBeVisible();
  }
});

test('a slower listing of the session left behind does not show under the one selected since', async ({ page }) => {
  const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
  const B = 'dashboard:direct:2026-01-01-120001-2:otherproject';
  let list, projects;
  await page.route('**/api/projects/files/list?*', async (route) => {
    if (new URL(route.request().url()).searchParams.get('root') === 'session:' + A) await new Promise((r) => { list = r; });
    return route.fulfill(json({ entries: [{ name: list ? 'in-A.txt' : 'top.txt', size: 3 }] }));
  });
  await page.goto(mock.url + '/dashboard');
  await page.click(`.session-card[data-key="${A}"]`);
  await page.click('#abnav-files');
  await expect(row(page, 'top.txt')).toBeVisible();
  await page.click(`#files-quickjump [data-root="session:${A}"]`);
  await expect.poll(() => !!list).toBe(true);
  await page.click('#abnav-chat');
  await page.click(`.session-card[data-key="${B}"]`);
  // Back on the view, which asks for the projects before B's listing.
  await page.route('**/api/projects', async (route) => { await new Promise((r) => { projects = r; }); return route.continue(); });
  await page.click('#abnav-files');
  await expect.poll(() => !!projects).toBe(true);
  const done = page.waitForResponse((r) => r.url().includes('/files/list'));
  list();
  await done;
  await page.waitForTimeout(200);
  await expect(row(page, 'in-A.txt')).toHaveCount(0);
});

test('a slower preview that fails does not replace the file opened after it', async ({ page }) => {
  await page.route('**/api/projects/files/list?*', (route) => route.fulfill(json({ entries: [{ name: 'slow.txt', size: 3 }, { name: 'fast.txt', size: 3 }] })));
  let release;
  const gate = new Promise((r) => { release = r; });
  await page.route('**/api/projects/file?*', async (route) => {
    if (new URL(route.request().url()).searchParams.get('path') === 'slow.txt') {
      await gate;
      return route.fulfill(json({ error: 'boom' }, 500));
    }
    return route.fulfill(json({ content: 'fast body', size: 9, mime: 'text/plain' }));
  });
  await page.goto(mock.url + '/dashboard');
  await page.click('#abnav-files');
  await row(page, 'slow.txt').click();
  await expect(page.locator('#files-main-title')).toHaveText('slow.txt');
  await row(page, 'fast.txt').click();
  await expect(page.locator('#files-main-body')).toContainText('fast body');
  const done = page.waitForResponse((r) => r.url().includes('path=slow.txt'));
  release();
  await done;
  await page.waitForTimeout(200);
  await expect(page.locator('#files-main-body')).toContainText('fast body');
});
