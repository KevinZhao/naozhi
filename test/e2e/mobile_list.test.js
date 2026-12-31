// E2E: the phone's session list (docs/rfc/mobile-layout.md §4 PR 2): a card is
// two lines, naming its backend and access profile only when the sessions
// differ in them; a session's row has no ×; a group's header is 36px with 44px targets. A desktop is as it was.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };
const DESKTOP = { viewport: { width: 1440, height: 900 } };
const K = (i) => 'dashboard:direct:2026-01-01-12000' + i + '-' + i + ':p';
const now = Date.now();
const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });

// fixture is three sessions of one project and one alone in another; patch
// overrides each by its number.
function fixture(patch = {}) {
  const s = defaultSessions();
  s.sessions = [1, 2, 3, 4].map((i) => Object.assign({
    key: K(i), state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude', node: 'local', access_profile: 'corp',
    user_label: 'iso 会话 ' + i, project: i < 4 ? 'alpha' : 'beta', workspace: '/w/' + (i < 4 ? 'alpha' : 'beta'), last_active: now - i * 60000,
    last_response: 'iso 跑完 ' + i,
  }, patch[i]));
  s.stats.projects = ['alpha', 'beta'].map((n) => ({ name: n, path: '/w/' + n, favorite: false, github: true, git_remote_url: 'https://github.com/a/' + n }));
  return s;
}

async function list(browser, fn, { patch, ctx = PHONE, discovered } = {}) {
  const c = await browser.newContext(ctx);
  const page = await c.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const mock = await startMockServer({ ws: true, sessions: fixture(patch) });
  await page.route((u) => u.pathname === '/api/access-profiles', (r) => r.fulfill(json({ profiles: [{ id: 'corp', display_name: 'iso 公司档', secret_ok: true }], default: '' })));
  if (discovered) await page.route((u) => u.pathname === '/api/discovered', (r) => r.fulfill(json(discovered)));
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await expect(page.locator('.session-card').first()).toBeVisible();
    await fn(page, mock);
    expect(errors).toEqual([]);
  } finally {
    await c.close();
    mock.server.close();
  }
}
const card = (page, i) => page.locator('.session-card[data-key="' + K(i) + '"]');
const mid = async (loc) => { const b = await loc.boundingBox(); return b.y + b.height / 2; };

test('a card is two lines whatever it carries', async ({ browser }) => {
  const patch = {
    2: { access_profile: '', cli_name: 'kiro', state: 'running', subagents: [{}, {}], health: { state: 'stalled', since: now - 900000 }, user_label: 'iso 一个很长的名字'.repeat(6), last_response: '很长的回复'.repeat(20) },
    3: { last_response: '' },
  };
  await list(browser, async (page) => {
    for (const i of [1, 2, 3, 4]) {
      const box = await card(page, i).boundingBox();
      expect(box.height, 'card ' + i).toBeLessThanOrEqual(63);
      const [dot, name, time] = await Promise.all(['.sc-dot', '.sc-prompt', '.sc-time'].map((s) => card(page, i).locator(s).boundingBox()));
      expect(dot.x + dot.width).toBeLessThan(name.x);
      expect(name.x + name.width).toBeLessThanOrEqual(time.x);
      expect(time.x + time.width).toBeLessThanOrEqual(box.x + box.width);
      expect(Math.abs((await mid(card(page, i).locator('.sc-dot'))) - (await mid(card(page, i).locator('.sc-prompt'))))).toBeLessThanOrEqual(2);
    }
    // The tags, the preview and the group share the second line, apart.
    const rects = await card(page, 2).evaluate((el) => ['.sc-prompt', '.sc-agents', '.sc-response'].map((s) => { const r = el.querySelector(s).getBoundingClientRect(); return [r.left, r.right, (r.top + r.bottom) / 2]; }));
    expect(rects[1][1]).toBeLessThanOrEqual(rects[2][0]);
    expect(Math.abs(rects[1][2] - rects[2][2])).toBeLessThanOrEqual(2);
    expect(rects[2][2]).toBeGreaterThan(rects[0][2] + 14);
    const group = card(page, 4).locator('.sc-group');
    await expect(group).toHaveText('beta');
    expect(Math.abs((await mid(group)) - (await mid(card(page, 4).locator('.sc-response'))))).toBeLessThanOrEqual(2);
    await page.screenshot({ path: test.info().outputPath('list.png') });
  }, { patch });
});

for (const [name, viewport] of [['portrait', { width: 390, height: 844 }], ['landscape', { width: 844, height: 390 }]]) {
  test(`every tag of a busy session is on its line (${name})`, async ({ browser }) => {
    const F = 'feishu:group:iso:general';
    const wf = [{ run_id: 'w1', name: 'iso', status: 'running', counts: { done: 3, total: 9 } }];
    const patch = {
      1: { key: F, purpose: 'task', access_profile: '', subagents: [{}, {}], workflows: wf, health: { state: 'waiting', since: now - 900000 }, purpose_title: 'iso 派出的事', project: 'a-long-project-name', workspace: '/w/a-long-project-name' },
      2: { node: 'pc', cli_name: 'kiro', last_response: '' },
    };
    await list(browser, async (page) => {
      const row = page.locator('.session-card[data-key="' + F + '"]');
      const m = await row.locator('.sc-meta').evaluate((el) => {
        const box = el.getBoundingClientRect();
        return [...el.children].filter((c) => !c.matches('.sc-dot')).map((c) => { const r = c.getBoundingClientRect(); return { c: c.getAttribute('class'), w: r.width, out: r.right > box.right + 1 }; });
      });
      expect(m.length).toBeGreaterThanOrEqual(5);
      expect((await row.locator('.sc-response').boundingBox()).width).toBeGreaterThanOrEqual(40);
      for (const t of m) expect(t, JSON.stringify(m)).toMatchObject({ out: false });
      for (const t of m) expect(t.w, t.c).toBeGreaterThan(14);
      expect((await row.boundingBox()).height).toBeLessThanOrEqual(63);
      await page.screenshot({ path: test.info().outputPath('busy-' + name + '.png') });
    }, { patch, ctx: Object.assign({}, PHONE, { viewport }) });
  });
}

test('the backend and the access profile are named only when the sessions differ in them', async ({ browser }) => {
  const chips = (page) => page.locator('.session-card .sc-access-profile-chip:visible');
  const icons = (page) => page.locator('.session-card .sc-cli-icon:visible');
  // A terminal's process has neither, and does not count.
  const discovered = [{ pid: 4242, session_id: 'iso-ext', cwd: '/w/alpha', started_at: now - 60000, last_active: now - 60000, type_label: 'CLI', cli_name: 'codex', project: 'alpha', node: '' }];
  await list(browser, async (page) => {
    await expect(page.locator('.sc-external')).toHaveCount(1);
    await expect(chips(page)).toHaveCount(0);
    await expect(icons(page)).toHaveCount(0);
  }, { discovered });
  // Nor does a session not sent yet, or another node's having none.
  await list(browser, async (page) => {
    await expect(page.locator('.session-card')).toHaveCount(4);
    await expect(chips(page)).toHaveCount(0);
  }, { patch: { 1: { access_profile: '', state: 'new' }, 2: { access_profile: '', node: 'pc' } } });
  const patch = { 1: { access_profile: '', health: { state: 'waiting', since: now - 60000 } }, 2: { cli_name: 'kiro' } };
  await list(browser, async (page) => {
    await expect(chips(page)).toHaveCount(3);
    await expect(icons(page)).toHaveCount(4);
    // Filtering the odd one in or out changes nothing on the rows left.
    await page.evaluate(async () => {
      const [{ sessionList }, m] = await Promise.all([import('/static/state.js'), import('/static/session_list.js')]);
      sessionList.onlyNeedsYou = true;
      m.renderSidebar(sessionList.lastSidebarData);
    });
    await expect(page.locator('.session-card')).toHaveCount(1);
    await expect(icons(page)).toHaveCount(1);
  }, { patch });
});

test('× is on a terminal\'s row only', async ({ browser }) => {
  const discovered = [{ pid: 4242, session_id: 'iso-ext', cwd: '/w/gamma', started_at: now - 60000, last_active: now - 60000, type_label: 'CLI', cli_name: 'claude', project: 'gamma', node: '' }];
  await list(browser, async (page) => {
    await expect(page.locator('.session-card')).toHaveCount(5);
    await expect(page.locator('.btn-dismiss:visible')).toHaveCount(1);
    const ext = page.locator('.sc-external');
    await expect(ext.locator('.btn-dismiss')).toBeVisible();
    await expect(ext.locator('.sc-type-tag')).toBeVisible();
    const [x, time] = await Promise.all([ext.locator('.btn-dismiss').boundingBox(), ext.locator('.sc-time').boundingBox()]);
    expect(time.x + time.width).toBeLessThanOrEqual(x.x + 1);
    const group = await ext.locator('.sc-group').boundingBox();
    expect(group.x + group.width).toBeLessThanOrEqual(x.x + 1);
  }, { discovered });
});

test('a group\'s header is 36px, each of its buttons 44px to the finger', async ({ browser }) => {
  await list(browser, async (page) => {
    const head = page.locator('.section-header:visible');
    await expect(head).toHaveCount(1);
    expect((await head.boundingBox()).height).toBe(36);
    await expect(head.locator('.sh-btn')).toHaveCount(4);
    const hits = await head.locator('.sh-btn').evaluateAll((els) => els.map((el) => {
      const r = el.getBoundingClientRect(), x = r.left + r.width / 2, y = r.top + r.height / 2;
      const at = (dx, dy) => { const t = document.elementFromPoint(x + dx, y + dy); return !!t && t.closest('.sh-btn') === el; };
      return [at(0, 0), at(-21, 0), at(21, 0), at(0, 21), at(0, -21)];
    }));
    // The first header is at the list's top edge.
    for (const h of hits) expect(h.slice(0, 4)).toEqual([true, true, true, true]);
    await head.locator('.sh-collapse').tap();
    await expect(page.locator('.session-card')).toHaveCount(1);
  });
  // Two folded groups, one under the other: each keeps its whole 36px.
  await list(browser, async (page) => {
    const head = page.locator('.section-header:visible');
    await expect(head).toHaveCount(2);
    await head.nth(0).locator('.sh-collapse').tap();
    await expect(page.locator('.session-card')).toHaveCount(2);
    const own = await head.nth(0).evaluate((el) => {
      const r = el.getBoundingClientRect(), b = el.querySelector('.sh-collapse').getBoundingClientRect();
      return document.elementFromPoint(b.left + b.width / 2, r.bottom - 2)?.closest('.section-header') === el;
    });
    expect(own).toBe(true);
  }, { patch: { 3: { project: 'beta', workspace: '/w/beta' } } });
});

test('a desktop\'s cards are as they were', async ({ browser }) => {
  await list(browser, async (page) => {
    await expect(card(page, 1).locator('.sc-response')).toHaveText('iso 跑完 1');
    await expect(card(page, 1).locator('.sc-cli-icon')).toBeVisible();
    await expect(card(page, 1).locator('.sc-access-profile-chip')).toBeVisible();
    await expect(card(page, 4).locator('.sc-group')).toBeHidden();
    await card(page, 1).hover();
    await expect(card(page, 1).locator('.btn-dismiss')).toHaveCSS('opacity', '1');
    const ys = await card(page, 1).evaluate((el) => ['.sc-prompt', '.sc-response', '.sc-meta'].map((s) => el.querySelector(s).getBoundingClientRect().top));
    expect(ys[0] < ys[1] && ys[1] < ys[2]).toBe(true);
  }, { ctx: DESKTOP });
});

test('a tablet\'s × stays on screen clear of the time: a tap on the time opens the session', async ({ browser }) => {
  for (const width of [820, 1180]) {
    await list(browser, async (page) => {
      const [time, x] = await Promise.all(['.sc-time', '.btn-dismiss'].map((s) => card(page, 2).locator(s).boundingBox()));
      await expect(card(page, 2).locator('.btn-dismiss')).toHaveCSS('opacity', '1');
      expect(time.x + time.width).toBeLessThanOrEqual(x.x);
      await page.screenshot({ path: test.info().outputPath('tablet-' + width + '.png') });
      await page.touchscreen.tap(time.x + time.width * 0.7, time.y + time.height / 2);
      await expect.poll(() => page.evaluate(() => nz.test.selectedKey)).toBe(K(2));
      await expect(page.locator('.session-card')).toHaveCount(4);
    }, { ctx: { viewport: { width, height: 1000 }, hasTouch: true, isMobile: true } });
  }
  // A phone's card has no × to make room for.
  await list(browser, async (page) => {
    await expect(card(page, 2).locator('.sc-header')).toHaveCSS('padding-right', '0px');
  });
});
