// E2E: the phone's session page and tab bar (docs/rfc/mobile-layout.md). An
// open session takes the tab bar's room and never leaves a page without a way
// out; its header keeps ← 等你 N, the name, the state and the model, 工作台
// and ⋯, whose menu lists the controls the header hides; the menu and the
// pickers share one bottom sheet and one history entry. A desktop is as it was.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120001-2:otherproject';
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };
const now = Date.now();
const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
const RUNS = { runs: [{ run_id: 'r1', state: 'succeeded', started_at: now - 600000, duration_ms: 123000 }], stats: { count: 12, total_ms: 2400000, total_cost_usd: 4.2 } };

function sessions(patch) {
  const s = defaultSessions();
  Object.assign(s.sessions[0], { user_label: 'iso 布局', model: 'global.anthropic.claude-opus-5-6[1m]', access_profile: 'corp' }, patch);
  s.sessions[1].state = 'ready';
  return s;
}

const ask = (id) => ({ id, kind: 'question', level: 'timely', unit: 'planner:main', title: 'iso ' + id, why: '', created: new Date(now).toISOString(), state: 'open', source: 'ask:' + id, decision: { handler: 'ask', actions: ['好'] } });

// phone runs fn on a phone page (opts.ctx overrides it), then fails on any
// error the page threw.
async function phone(browser, fn, { mock: over = {}, ctx: ctxOver = {}, path = '/dashboard' } = {}) {
  const ctx = await browser.newContext(Object.assign({}, PHONE, ctxOver));
  const page = await ctx.newPage();
  const errors = [];
  // WebKit reports a request the page's reload cut off as an access control error.
  page.on('pageerror', (e) => { if (!/access control checks/.test(e.message)) errors.push(e.message); });
  const mock = await startMockServer(Object.assign({
    ws: true, sessions: sessions(), planner: { enabled: true, stopped: false, key: 'planner:main', alive: true }, plannerEvents: [],
    inbox: { open: [ask('q1'), ask('q2')], closed: [], counts: { open: 2, badge: 2 } },
    custody: { paused: false, sessions: [{ key: A, on: true, state: 'on', sent: 0, max: 8 }] },
  }, over));
  await page.route((u) => u.pathname === '/api/access-profiles', (r) => r.fulfill(json({ profiles: [{ id: 'corp', display_name: 'iso 公司档', secret_ok: true }], default: '' })));
  await page.route((u) => u.pathname === '/api/sessions/runs', (r) => r.fulfill(json(RUNS)));
  try {
    await page.goto(mock.url + path);
    await waitForWs(page, 'CONNECTED');
    await fn(page, mock);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

const send = (mock, frame) => mock.wsConnections[mock.wsConnections.length - 1].send(frame);
const bar = (page) => page.locator('.activity-bar');
const sheet = (page) => page.locator('.phone-sheet');
const row = (page, id) => page.locator('.sm-row[data-row="' + id + '"]');
const viewState = (page) => page.evaluate(() => (history.state && history.state.view) || '');

async function open(page, key = A) {
  await page.locator('.session-card[data-key="' + key + '"]').tap();
  await expect(page.locator('#main .main-header')).toBeInViewport();
  await expect(page.locator('.sidebar')).not.toBeInViewport();
}
async function openMenu(page) {
  await page.locator('.btn-session-menu').tap();
  await expect(row(page, 'remove')).toBeVisible();
}
async function onList(page) {
  await expect(page.locator('body')).toHaveClass(/mobile-list-view/);
  await expect(page.locator('.session-card').first()).toBeInViewport();
  await expect(bar(page)).toBeVisible();
}
const shot = (page, name) => page.screenshot({ path: test.info().outputPath(name + '.png') });

test('an open session has the tab bar\'s room; ← and every other view have the bar', async ({ browser }) => {
  await phone(browser, async (page) => {
    await expect(bar(page)).toBeVisible();
    await open(page);
    await expect(bar(page)).toBeHidden();
    const m = await page.evaluate(() => ({
      events: document.getElementById('events-scroll').clientHeight,
      input: document.getElementById('input-area').getBoundingClientRect().bottom,
      header: document.querySelector('.main-header').getBoundingClientRect().height,
    }));
    expect(m.events).toBeGreaterThan(700); // no safe area here: 844 less a 49px header and the composer
    expect(m.input).toBe(844);
    expect(m.header).toBeLessThanOrEqual(49);
    await page.locator('#main .btn-mobile-back').tap();
    await onList(page);
    // A view opened over the session (a notification's link).
    await open(page);
    await page.evaluate(() => { location.hash = '#planner'; });
    await expect(page.locator('#planner-main')).toBeVisible();
    await expect(bar(page)).toBeVisible();
  });
});

test('#main left without a session shows the list, never a blank page', async ({ browser }) => {
  await phone(browser, async (page) => {
    // 自动化 empties #main; 会话 is then the list.
    await open(page);
    await page.evaluate(() => { document.getElementById('abnav-cron').click(); });
    await expect(page.locator('#cron-main')).toBeVisible();
    await expect(bar(page)).toBeVisible();
    await page.locator('#abnav-chat').tap();
    await onList(page);
    // Whatever else empties it: a refused takeover.
    await open(page, B);
    await page.evaluate(() => { document.getElementById('main').innerHTML = '<div></div>'; });
    await onList(page);
  });
});

test('the session\'s node gone: the list, and the menu gone with it', async ({ browser }) => {
  const s = sessions();
  const R = 'dashboard:direct:2026-01-01-120009-9:mbp';
  s.sessions.push({ key: R, node: 'pc', state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude', user_label: 'iso MBP', workspace: '/w', last_active: now - 60000 });
  s.nodes = { local: { display_name: 'EC2', status: 'ok' }, pc: { display_name: 'MBP', status: 'ok' } };
  await phone(browser, async (page, mock) => {
    await open(page, R);
    await openMenu(page);
    send(mock, { type: 'error', node: 'pc', error: 'node disconnected' });
    await expect(sheet(page)).toHaveCount(0);
    await onList(page);
  }, { mock: { sessions: s } });
});

test('the header: three buttons of 44px, a long name cut between them, the state and the model under it', async ({ browser }) => {
  for (const ctx of [{}, { viewport: { width: 844, height: 390 } }]) {
    await phone(browser, async (page) => {
      await open(page);
      const header = page.locator('.main-header');
      for (const sel of ['.btn-mobile-back', '.btn-workbench', '.btn-session-menu']) {
        const b = await header.locator(sel).boundingBox();
        expect(b.width, sel).toBeGreaterThanOrEqual(44);
        expect(b.height, sel).toBeGreaterThanOrEqual(44);
        expect(b.x + b.width, sel).toBeLessThanOrEqual(page.viewportSize().width);
      }
      expect(await header.locator('.hdr-title-t').evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
      await expect(page.locator('#header-status')).toHaveText('空闲');
      await expect(page.locator('#header-model')).toBeVisible();
      expect(await page.locator('#header-model').evaluate((el) => el.innerText)).toBe('· opus-5.6 1m');
      for (const sel of ['.btn-rename', '#header-access-profile', '.custody-chip', '.watch-chip', '#session-runs-panel']) {
        await expect(page.locator('#main ' + sel).first(), sel).toBeHidden();
      }
      await shot(page, 'header-' + page.viewportSize().width);
    }, { ctx, mock: { sessions: sessions({ user_label: 'iso 帮我把这周合并的所有 PR 整理成一份周报，按模块分组，附上链接，再按影响面排个序，写清楚每一条的来龙去脉和回滚办法，最后发给我看一遍' }) } });
  }
});

test('the ← says how many wait on you, through a repaint of the header', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    const back = page.locator('#main .btn-mobile-back');
    await expect(back.locator('.hdr-wait')).toHaveText('2');
    await expect(back).toHaveAttribute('aria-label', '返回会话列表，等你处理 2 条');
    send(mock, { type: 'inbox_count', open: 3, badge: 3 });
    await expect(back.locator('.hdr-wait')).toHaveText('3');
    await openMenu(page);
    await row(page, 'rename').tap();
    await page.locator('.modal-overlay input').fill('iso 改名');
    await page.locator('.modal-overlay button.primary').tap();
    await expect(page.locator('.main-header .hdr-title-t')).toHaveText('iso 改名');
    await expect(back.locator('.hdr-wait')).toHaveText('3');
    send(mock, { type: 'inbox_count', open: 0, badge: 0 });
    await expect(back.locator('.hdr-wait')).toBeHidden();
    await expect(back).toHaveAttribute('aria-label', '返回会话列表');
  });
});

test('the state follows the turn with the stop button, and the model a switch', async ({ browser }) => {
  const s = sessions();
  await phone(browser, async (page, mock) => {
    await open(page);
    const status = page.locator('#header-status');
    await expect(status).toHaveText('空闲');
    // An optimistic send runs before any poll says so.
    await page.locator('#msg-input').fill('iso 跑一下');
    await page.locator('#btn-send').tap();
    await expect(page.locator('#btn-stop')).toBeVisible();
    await expect(status).toHaveText('在跑');
    s.sessions[0].model = 'global.anthropic.claude-sonnet-5-6';
    s.stats.version++;
    send(mock, { type: 'session_state', key: A, node: 'local', state: 'ready' });
    await expect(page.locator('#btn-stop')).toBeHidden();
    await expect(status).toHaveText('空闲');
    await page.evaluate(() => window.nz.test.fetchSessions());
    await expect(page.locator('#header-model')).toHaveText('· claude-sonnet-5.6');
    // A send refused: back to what it was.
    await page.locator('#msg-input').fill('iso 被拒');
    await page.locator('#btn-send').tap();
    await expect(status).toHaveText('在跑');
    const frame = mock.wsConnections.at(-1).messages.filter((m) => m.type === 'send').at(-1);
    send(mock, { type: 'send_ack', id: frame.id, key: A, status: 'error', error: 'iso boom' });
    await expect(page.locator('#btn-stop')).toBeHidden();
    await expect(status).toHaveText('空闲');
  }, { mock: { sessions: s } });
});

test('custody that stopped shows in the header, its reason in the menu', async ({ browser }) => {
  const custody = { paused: false, sessions: [{ key: A, on: true, state: 'stopped', why: 'iso 重试了 3 次还是出错', sent: 3, max: 8 }] };
  await phone(browser, async (page) => {
    await open(page);
    await expect(page.locator('#header-custody .custody-chip')).toBeVisible();
    await expect(page.locator('#header-custody .custody-chip')).toHaveText('托管已停');
    await expect(page.locator('#header-custody .watch-chip')).toBeHidden();
    await openMenu(page);
    await expect(row(page, 'custody')).toContainText('iso 重试了 3 次还是出错');
    await expect(row(page, 'custody').locator('.sm-value')).toHaveText('已停');
  }, { mock: { custody } });
});

for (const colorScheme of ['light', 'dark']) {
  test(`the ⋯ menu (${colorScheme}): the hidden controls as rows, warnings in full, a switch in place`, async ({ browser }) => {
    const s = sessions({
      effort: 'xhigh', spawn_diags: [{ key: '--effort', action: 'dropped', reason: 'iso 不支持' }],
      code_changes: [1, 2, 3, 4].map((n) => ({ identifier: String(n), repo: 'a/b', action: n === 4 ? 'merged' : 'created', url: 'https://github.com/a/b/pull/' + n })),
    });
    await phone(browser, async (page, mock) => {
      await open(page);
      await openMenu(page);
      const ids = await page.locator('.sm-row').evaluateAll((els) => els.map((e) => e.dataset.row));
      expect(ids).toEqual(['spawn-diag-tag', 'model', 'effort', 'profile', 'custody', 'watch', 'pr0', 'pr1', 'pr2', 'pr-more', 'branch', 'runs', 'rename', 'export', 'remove']);
      await expect(row(page, 'spawn-diag-tag')).toContainText('--effort (dropped): iso 不支持');
      await expect(row(page, 'effort').locator('.sm-value')).toHaveText('xhigh');
      await expect(row(page, 'profile').locator('.sm-value')).toHaveText('iso 公司档');
      await expect(row(page, 'pr0')).toHaveAttribute('href', 'https://github.com/a/b/pull/4');
      await expect(row(page, 'pr0').locator('.sm-value')).toHaveText('已合并');
      await expect(row(page, 'runs')).toContainText('12 轮');
      for (const b of await page.locator('.sm-row').all()) expect((await b.boundingBox()).height).toBeGreaterThanOrEqual(48);
      await shot(page, 'menu-' + colorScheme);
      // 托管 flips in place, the menu stays; the focus stays on it.
      await expect(row(page, 'custody')).toHaveAttribute('aria-checked', 'true');
      await row(page, 'custody').tap();
      await expect(row(page, 'custody')).toHaveAttribute('aria-checked', 'false');
      expect(mock.custodyCalls).toEqual([{ key: A, on: false }]);
      await row(page, 'watch').tap();
      await expect(row(page, 'watch')).toHaveAttribute('aria-checked', 'false');
      // The header put in anew (a rename): the menu follows the new one.
      await page.evaluate(() => { const h = document.querySelector('.main-header'); h.outerHTML = h.outerHTML; });
      await page.evaluate(() => { document.querySelector('#header-effort .effort-tag').textContent = 'low'; });
      await expect(row(page, 'effort').locator('.sm-value')).toHaveText('low');
      await page.keyboard.press('Escape');
      await expect(sheet(page)).toHaveCount(0);
      await expect.poll(() => viewState(page)).toBe('chat');
    }, { mock: { sessions: s }, ctx: { colorScheme } });
  });
}

test('运行记录 opens from the menu, and is gone once folded', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    await row(page, 'runs').tap();
    const panel = page.locator('#session-runs-panel');
    await expect(panel.locator('.srr')).toHaveCount(1);
    await expect(panel.locator('.srr')).toBeVisible();
    await expect(sheet(page)).toHaveCount(0);
    await panel.locator('summary').tap();
    await expect(panel).toBeHidden();
  });
});

test('back closes the menu, or the picker it opened, and only that', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    await page.goBack();
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    await openMenu(page);
    await row(page, 'model').tap();
    await expect(page.locator('#tuning-manual-input')).toBeVisible();
    await expect(row(page, 'model')).toHaveCount(0);
    await page.goBack();
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    // The scrim takes the entry back too: one back is then the list.
    await openMenu(page);
    await sheet(page).tap({ position: { x: 100, y: 40 } });
    await expect(sheet(page)).toHaveCount(0);
    await expect.poll(() => viewState(page)).toBe('chat');
    await page.goBack();
    await onList(page);
  });
});

test('closed, the sheet gives the focus to ⋯ and leaves no step in the history', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await page.locator('#msg-input').tap();
    await openMenu(page);
    await page.goBack();
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('.btn-session-menu')).toBeFocused();
    // Forward again finds no sheet to show: the page steps back off it.
    await page.goForward().catch(() => {});
    await expect.poll(() => viewState(page)).toBe('chat');
    await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    await page.goBack();
    await onList(page);
  });
});

test('a dialog over the sheet takes Esc first; a session started from it drops the sheet', async ({ browser }) => {
  const s = sessions();
  s.stats.projects = [{ name: 'naozhi', path: '/w/naozhi', favorite: false, github: false, git_remote_url: '' }];
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    const palette = page.locator('.cmd-palette-overlay');
    const openPalette = () => page.evaluate(() => document.getElementById('btn-new-session').click());
    await openPalette();
    await expect(palette).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(palette).toHaveCount(0);
    await expect(sheet(page)).toHaveCount(1);
    await openPalette();
    await page.locator('.cmd-palette-item', { hasText: 'naozhi' }).first().click();
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('#header-model')).toHaveText('· 选模型');
  }, { mock: { sessions: s } });
});

test('a model picked before the first message is in the header and the menu', async ({ browser }) => {
  const s = sessions();
  s.stats.projects = [{ name: 'naozhi', path: '/w/naozhi', favorite: false, github: false, git_remote_url: '' }];
  await phone(browser, async (page) => {
    await page.locator('#btn-new-session').tap();
    await page.locator('.cmd-palette-item', { hasText: 'naozhi' }).first().tap();
    await expect(page.locator('#header-model')).toHaveText('· 选模型');
    await openMenu(page);
    await row(page, 'model').tap();
    await page.locator('#tuning-manual-input').fill('iso-model');
    await page.locator('#tuning-manual-input').press('Enter');
    await expect(page.locator('#header-model')).toHaveText('· iso-model');
    await openMenu(page);
    await expect(row(page, 'model').locator('.sm-value')).toHaveText('iso-model');
  }, { mock: { sessions: s } });
});

test('移除会话 from the menu: the list, 撤销, and no entry of the chat left', async ({ browser }) => {
  await phone(browser, async (page) => {
    const before = await viewState(page);
    await open(page);
    await openMenu(page);
    await row(page, 'remove').tap();
    await onList(page);
    await expect(page.locator('.session-card[data-key="' + A + '"]')).toHaveCount(0);
    await expect(page.locator('.undo-toast-btn')).toBeInViewport();
    await expect.poll(() => viewState(page)).toBe(before);
    await page.locator('.undo-toast-btn').tap();
    await expect(page.locator('.session-card[data-key="' + A + '"]')).toHaveCount(1);
  });
});

test('a link followed with the menu open lands where it leads, the menu gone', async ({ browser }) => {
  await phone(browser, async (page) => {
    const link = (hash) => page.evaluate((h) => { location.hash = h; }, hash);
    const title = page.locator('.main-header .hdr-title-t');
    for (const [key, name] of [[B, 'review this code'], [B, 'review this code'], [A, 'iso 布局']]) {
      if (await page.locator('body.mobile-list-view').count()) await open(page);
      await openMenu(page);
      await link('#session=' + encodeURIComponent(key));
      await expect(sheet(page)).toHaveCount(0);
      await expect(title).toHaveText(name);
      await page.waitForTimeout(200); // a stray back would land by now
      await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    }
    await openMenu(page);
    await link('#planner');
    await expect(page.locator('#planner-main')).toBeVisible();
    await expect(sheet(page)).toHaveCount(0);
  });
});

test('a session gone, or a wide screen, takes the menu with it', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    await page.evaluate(() => { document.getElementById('main').innerHTML = ''; });
    await expect(sheet(page)).toHaveCount(0);
    await onList(page);
    await open(page);
    await openMenu(page);
    await page.setViewportSize({ width: 1200, height: 900 });
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('#main .main-header')).toBeVisible();
  });
});

test('a page reloaded with the menu open is one back from the list', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await expect(page.locator('#main .main-header')).toBeInViewport();
    await expect.poll(() => viewState(page)).toBe('chat');
    await page.goBack();
    await onList(page);
  });
});

test('a pick goes to the session its picker was opened for', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    await openMenu(page);
    await row(page, 'model').tap();
    const input = page.locator('#tuning-manual-input');
    await input.fill('iso-model');
    await input.press('Enter');
    await expect.poll(() => mock.overrideCalls).toEqual([{ key: A, model: 'iso-model' }]);
    await expect(sheet(page)).toHaveCount(0);
  });
});

for (const [name, ctx] of [['phone', {}], ['desktop', { viewport: { width: 1440, height: 900 }, isMobile: false, hasTouch: false }]]) {
  test(`another session opened takes the picker away with it (${name})`, async ({ browser }) => {
    await phone(browser, async (page) => {
      await page.locator('.session-card[data-key="' + A + '"]').click();
      if (name === 'phone') {
        await openMenu(page);
        await row(page, 'model').tap();
      } else {
        await page.locator('#header-model').click();
      }
      await expect(page.locator('#tuning-popover')).toBeVisible();
      await page.evaluate((k) => { location.hash = '#session=' + encodeURIComponent(k); }, B);
      await expect(page.locator('.main-header .hdr-title-t')).toHaveText('review this code');
      await expect(page.locator('#tuning-popover')).toHaveCount(0);
    }, { ctx });
  });
}

test('访问档 whose list answers after the menu closed brings no picker up', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    let answer;
    const held = new Promise((r) => { answer = r; });
    let asked = false;
    await page.route((u) => u.pathname === '/api/access-profiles', async (r) => {
      asked = true;
      await held;
      await r.fallback();
    });
    await page.evaluate(() => { const d = Date.now; Date.now = () => d() + 120000; }); // past the list's minute in cache
    await openMenu(page);
    await row(page, 'profile').tap();
    await expect.poll(() => asked).toBe(true);
    await page.goBack();
    await expect(sheet(page)).toHaveCount(0);
    // Nor does it take the place of what was opened since.
    await openMenu(page);
    await row(page, 'model').tap();
    await page.locator('#tuning-manual-input').fill('iso-half');
    answer();
    await page.waitForTimeout(300);
    await expect(page.locator('#tuning-manual-input')).toHaveValue('iso-half');
    await page.goBack();
    await expect(sheet(page)).toHaveCount(0);
    // Asked for again with the menu open, it takes the menu's place.
    await openMenu(page);
    await row(page, 'profile').tap();
    await expect(page.locator('.ap-popover')).toBeVisible();
    await expect(page.locator('.phone-sheet')).toHaveCount(1);
  });
});

test('the picker\'s field stays above the keyboard', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    await openMenu(page);
    await row(page, 'model').tap();
    await page.evaluate(() => {
      Object.defineProperties(window.visualViewport, { height: { configurable: true, value: 460 }, offsetTop: { configurable: true, value: 0 } });
      window.visualViewport.dispatchEvent(new Event('resize'));
    });
    await expect.poll(async () => {
      const b = await page.locator('#tuning-manual-input').boundingBox();
      return b.y >= 0 && b.y + b.height <= 460;
    }).toBe(true);
  });
});

test('the composer: the mic sits in the box\'s end, clear of the text, and switches back', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    const box = page.locator('#msg-input');
    const mic = page.locator('#btn-mic');
    const inside = async (outer) => {
      const [o, m] = await Promise.all([outer.boundingBox(), mic.boundingBox()]);
      expect(m.x).toBeGreaterThan(o.x + o.width / 2);
      expect(m.x + m.width).toBeLessThanOrEqual(o.x + o.width + 1);
      expect(o.y + o.height - (m.y + m.height)).toBeLessThanOrEqual(1);
      expect(await outer.evaluate((el) => parseFloat(getComputedStyle(el).paddingRight))).toBeGreaterThanOrEqual(m.width);
    };
    await inside(box);
    await box.fill('一行\n两行\n三行');
    await inside(box);
    await shot(page, 'composer-lines');
    await mic.tap();
    await expect(page.locator('#btn-hold-talk')).toBeVisible();
    await inside(page.locator('#btn-hold-talk'));
    await mic.tap();
    await expect(box).toBeVisible();
  }, { ctx: { permissions: [] } });
});

test('four tabs; 更多 leads to 文件, 资产 and 系统 and stays lit there', async ({ browser }) => {
  await phone(browser, async (page) => {
    await expect(page.locator('.ab-nav:visible')).toHaveCount(4);
    expect(await page.locator('.ab-nav:visible').evaluateAll((els) => els.map((e) => e.querySelector('.ab-nav-label:not(.nz-only-wide)').textContent))).toEqual(['Planner', '会话', '自动化', '更多']);
    const more = page.locator('#abnav-settings');
    for (const [view, main] of [['files', '#files-sidebar'], ['assets', '#asset-sidebar'], ['system', '#system-main']]) {
      await more.tap();
      await expect(page.locator('.settings-head h1')).toBeVisible();
      await page.locator('#settings-open-' + view).tap();
      await expect(page.locator(main)).toBeVisible();
      await expect(more).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('.ab-nav.active:visible')).toHaveCount(1);
    }
    await more.tap();
    await shot(page, 'more');
  });
});

test('a desktop is as it was: every header control in place, no menu, no phone wording', async ({ browser }) => {
  await phone(browser, async (page) => {
    await page.locator('.session-card[data-key="' + A + '"]').click();
    const header = page.locator('.main-header');
    for (const sel of ['#header-cli', '#header-model', '#header-access-profile', '.custody-chip', '.watch-chip', '.btn-rename', '.btn-workbench', '#header-runstats']) {
      await expect(header.locator(sel).first(), sel).toBeVisible();
    }
    for (const sel of ['.btn-session-menu', '#header-status', '.btn-mobile-back']) await expect(header.locator(sel)).toBeHidden();
    expect(await header.locator('.btn-workbench').evaluate((el) => el.innerText.trim())).toBe('工作台');
    expect(await header.locator('#header-model').evaluate((el) => el.innerText)).toBe('· claude-opus-5.6 1m');
    await header.locator('.hdr-title-t').click(); // no menu from it here
    await expect(sheet(page)).toHaveCount(0);
    await expect(page.locator('#session-runs-panel summary')).toBeVisible();
    await expect(page.locator('.ab-nav:visible')).toHaveCount(7);
    await expect(page.locator('#abnav-settings .ab-nav-label:visible')).toHaveText('设置');
    const order = await page.locator('.input-row > :visible').evaluateAll((els) => els.map((e) => [e.getBoundingClientRect().x, e.id || e.dataset.action]).sort((a, b) => a[0] - b[0]).map((x) => x[1]));
    expect(order.slice(0, 3)).toEqual(['file-picker', 'btn-mic', 'msg-input']);
    // The pickers hang under their chips.
    await page.locator('#header-model').click();
    const [chip, pop] = await Promise.all([page.locator('#header-model').boundingBox(), page.locator('#tuning-popover').boundingBox()]);
    expect(Math.round(pop.y - (chip.y + chip.height))).toBe(6);
    await page.keyboard.press('Escape');
    await expect(page.locator('#tuning-popover')).toHaveCount(0);
    await page.locator('#abnav-settings').click();
    await expect(page.locator('.settings-more')).toBeHidden();
    await expect(page.locator('.settings-head h1')).toHaveText(/设置/);
  }, { ctx: { viewport: { width: 1440, height: 900 }, isMobile: false, hasTouch: false } });
});

// You, the assistant, a question; then a reply 5s after the last (grouped with
// it) and one a minute later.
const TALK = [
  { type: 'user', detail: 'iso 帮我看看登录页', time: now - 90000, uuid: 'av-u1' },
  { type: 'text', detail: 'iso 登录页的按钮在窄屏上被挤到了第二行，我先量一下它的宽度，再决定改哪一处样式。'.repeat(3), time: now - 80000, uuid: 'av-t1' },
  { type: 'ask_question', time: now - 70000, uuid: 'av-q1', summary: 'iso 先改哪个？', ask_question: { tool_use_id: 'av-q', items: [{ header: '顺序', question: 'iso 先改哪个？', options: [{ label: '按钮' }, { label: '标题' }] }] } },
  { type: 'text', detail: 'iso 量完了。', time: now - 65000, uuid: 'av-t2' },
  { type: 'text', detail: 'iso 是边距的问题。', time: now - 60000, uuid: 'av-t3' },
  { type: 'text', detail: 'iso 改好了。', time: now - 1000, uuid: 'av-t4' },
];
const talk = (mock) => {
  send(mock, { type: 'subscribed', key: A, state: 'ready' });
  send(mock, { type: 'history', key: A, initial: true, events: TALK });
};
const talkEdges = (page) => page.evaluate(() => {
  const row = document.querySelector('.event[data-uuid="av-t1"]');
  const side = parseFloat(getComputedStyle(row).paddingLeft);
  const box = (id) => document.querySelector('.event[data-uuid="' + id + '"] .event-content').getBoundingClientRect();
  return { side, left: box('av-t1').left, right: box('av-t1').right, ask: box('av-q1').left, you: box('av-u1').right, width: innerWidth };
});

test('a phone\'s conversation has no avatars: the text starts at the edge, upright and on its side', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    talk(mock);
    await expect(page.locator('.event[data-uuid="av-t1"]')).toBeVisible();
    for (const size of [{ width: 390, height: 844 }, { width: 844, height: 390 }]) {
      await page.setViewportSize(size);
      await expect(page.locator('#events-scroll .event-icon:visible')).toHaveCount(0);
      const m = await talkEdges(page);
      expect(m.left).toBe(m.side);
      // On its side the line stops at the reading width views.css gives it.
      expect(m.right).toBe(Math.min(m.width - m.side, m.left + 720));
      expect(m.ask).toBe(m.side);
      expect(m.you).toBe(m.width - m.side);
      const above = (id) => page.locator('.event[data-uuid="' + id + '"]').evaluate((el) => getComputedStyle(el).marginTop);
      expect([await above('av-t3'), await above('av-t4')]).toEqual(['2px', '16px']);
      await shot(page, 'talk-' + size.width);
    }
  });
});

test('a desktop\'s conversation keeps its avatars', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await page.locator('.session-card[data-key="' + A + '"]').click();
    await expect(page.locator('#msg-input')).toBeVisible();
    talk(mock);
    for (const id of ['av-u1', 'av-t1', 'av-q1']) await expect(page.locator('.event[data-uuid="' + id + '"] .event-icon')).toBeVisible();
    await shot(page, 'talk-desktop');
  }, { ctx: { viewport: { width: 1440, height: 900 }, isMobile: false, hasTouch: false } });
});

// One bubble with each of the sizes a reply is read in, a question under it.
const READ = [
  { type: 'text', time: now - 80000, uuid: 'rd-t1', detail: '# 一级\n## 二级\n### 三级\n正文 `code` 正文\n\n' + Array.from({ length: 12 }, (_, i) => (i + 1) + '. 第几项').join('\n') + '\n\n| 列 |\n|---|\n| 值 |\n\n```css\n.a{color:red}\n```' },
  { type: 'ask_question', time: now - 70000, uuid: 'rd-q1', summary: 'iso 先改哪个？', ask_question: { tool_use_id: 'rd-q', items: [{ header: '顺序', question: 'iso 先改哪个？', options: [{ label: '按钮', description: '改动小' }, { label: '标题', description: '改动大' }] }] } },
];
const RELAY = { type: 'user', source: 'relay', time: now - 60000, uuid: 'rd-r1', detail: '<naozhi-relay at="11/7 21:28">\n用户 11/7 21:28 在 Planner 对话里说：「iso 合并」\n</naozhi-relay>\niso 用 `main` 合并' };
const sizes = async (page, mock) => {
  send(mock, { type: 'subscribed', key: A, state: 'ready' });
  send(mock, { type: 'history', key: A, initial: true, events: [...READ, RELAY, { type: 'text', time: now - 50000, uuid: 'rd-m1', detail: 'iso 见 [[feedback_iso_note]]' }] });
  await expect(page.locator('.event[data-uuid="rd-q1"]')).toBeVisible();
  return page.evaluate(() => {
    const px = (sel) => parseFloat(getComputedStyle(document.querySelector(sel)).fontSize);
    const t = '.event[data-uuid="rd-t1"] ';
    return { body: px(t + '.event-content'), h: [px(t + '.md-h1'), px(t + '.md-h2'), px(t + '.md-h3')], code: px(t + '.md-code'), pre: px(t + '.md-pre'), th: px(t + '.md-table th'), td: px(t + '.md-table td'), ask: px('.ask-q-text'), opt: px('.ask-opt-label'), desc: px('.ask-opt-desc'), input: px('#msg-input'), relay: px('.event.user.relay-msg .event-content') };
  });
};

test('a phone reads at 17px: headings over the body, code, tables and a question under it, nothing below 12', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await expect(page.locator('.session-card .sc-prompt').first()).toHaveCSS('font-size', '17px');
    await open(page);
    const m = await sizes(page, mock);
    expect(m).toEqual({ body: 17, h: [21, 19, 17], code: 14.96, pre: 14, th: 15, td: 15, ask: 16, opt: 16, desc: 14, input: 17, relay: 17 });
    await expect(page.locator('#main .md-memlink')).toBeVisible();
    const small = await page.locator('#main :visible').evaluateAll((els) => els.filter((e) => [...e.childNodes].some((n) => n.nodeType === 3 && n.data.trim()) && parseFloat(getComputedStyle(e).fontSize) < 12).map((e) => e.className + ' ' + e.textContent.trim().slice(0, 20)));
    expect(small).toEqual([]);
    // The composer is as tall as its button, and "12." is inside the screen.
    expect((await page.locator('#msg-input').boundingBox()).height).toBe(44);
    expect(await page.locator('.event-content .md-ol').evaluate((el) => el.getBoundingClientRect().left)).toBeGreaterThanOrEqual(38);
    await shot(page, 'read');
  });
});

test('a desktop\'s reading sizes are as they were', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await page.locator('.session-card[data-key="' + A + '"]').click();
    await expect(page.locator('#msg-input')).toBeVisible();
    expect(await sizes(page, mock)).toEqual({ body: 15, h: [16, 15, 14], code: 13, pre: 13, th: 13, td: 14, ask: 14, opt: 14, desc: 12, input: 16, relay: 13 });
  }, { ctx: { viewport: { width: 1440, height: 900 }, isMobile: false, hasTouch: false } });
});

const F = '```';
const RICH = [
  { type: 'user', time: now - 90000, uuid: 'rh-u1', detail: 'iso 看看 `.row`' },
  { type: 'text', time: now - 80000, uuid: 'rh-t1', detail: 'iso 开头\n\n## 标题\n\n第一段。\n\n第二段。\n\n- 一\n- 二\n\n### 小节\n\n| 列 | 值 |\n|---|---|\n| a | 1 |\n| b | 2 |\n\n' + F + 'css\n.a{color:red;background:blue;border:1px solid green;margin:0 auto}\n.b{color:red}\n' + F + '\n\n' + F + 'bash\nnpx playwright test mobile_layout.test.js --workers=1 --reporter=list --retries=0\n' + F + '\n\n末段。' },
  { type: 'user', source: 'custody', time: now - 70000, uuid: 'rh-c1', detail: 'iso 继续' },
];
const rich = async (page, mock) => {
  send(mock, { type: 'subscribed', key: A, state: 'ready' });
  send(mock, { type: 'history', key: A, initial: true, events: RICH });
  await expect(page.locator('.event[data-uuid="rh-c1"]')).toBeVisible();
};

test('a phone\'s reply: a heading sits on its text, blank lines beside a block add nothing, a table is ruled by rows', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    await rich(page, mock);
    const g = await page.locator('.event[data-uuid="rh-t1"] .event-content').evaluate((el) => {
      const text = (s) => { const w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT); for (let n; (n = w.nextNode());) if (n.data.includes(s)) { const r = document.createRange(); r.selectNodeContents(n); return r.getBoundingClientRect(); } return null; };
      const box = (s) => el.querySelector(s).getBoundingClientRect();
      const td = getComputedStyle(el.querySelector('.md-table td'));
      return {
        overH2: box('.md-h2').top - text('iso 开头').bottom, underH2: text('第一段').top - box('.md-h2').bottom, paras: text('第二段').top - text('第一段').bottom,
        underH3: box('.md-table').top - box('.md-h3').bottom, tableToCode: box('.md-code-wrap').top - box('.md-table').bottom, codeToCode: el.querySelectorAll('.md-code-wrap')[1].getBoundingClientRect().top - box('.md-code-wrap').bottom,
        sides: [td.borderLeftWidth, td.borderTopWidth, td.borderBottomWidth],
      };
    });
    expect(g.underH2).toBeLessThan(g.overH2 / 2);
    expect(g.underH2).toBeLessThan(g.paras);
    expect(g.underH3).toBe(6);
    expect([g.tableToCode, g.codeToCode]).toEqual([12, 12]);
    expect(g.sides).toEqual(['0px', '0px', '1px']);
    await shot(page, 'rich');
  });
});

test('a table with a long path scrolls: the Chinese columns beside it keep a readable width', async ({ browser }) => {
  const path = '`internal/server/static/planner_chat_and_more.js`';
  const text = ['| 文件 | 问题 | 处理 |', '|---|---|---|', '| ' + path + ' | 滚动位置在重连以后会跳到最上面 | 重连以后保留原来的滚动位置 |'].join('\n');
  await phone(browser, async (page, mock) => {
    await open(page);
    send(mock, { type: 'subscribed', key: A, state: 'ready' });
    send(mock, { type: 'history', key: A, initial: true, events: [{ uuid: 'tb-1', type: 'text', time: now - 1000, detail: text }] });
    const wrap = page.locator('.event[data-uuid="tb-1"] .md-table-wrap');
    await expect(wrap).toBeVisible();
    const m = await wrap.evaluate((el) => ({ cols: [...el.querySelectorAll('tr:last-child td')].map((c) => c.getBoundingClientRect().width), scroll: el.scrollWidth - el.clientWidth }));
    expect(Math.min(...m.cols)).toBeGreaterThanOrEqual(60);
    expect(m.scroll).toBeGreaterThan(0);
    await shot(page, 'table');
  });
});

test('a phone\'s code: 复制 is over no code, 44px to touch, and a one-line command is all in view', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    await rich(page, mock);
    const wraps = page.locator('.event[data-uuid="rh-t1"] .md-code-wrap');
    for (const i of [0, 1]) {
      const [pre, btn] = await Promise.all([wraps.nth(i).locator('.md-pre').boundingBox(), wraps.nth(i).locator('.md-copy-btn').boundingBox()]);
      expect(btn.y + btn.height <= pre.y || btn.x >= pre.x + pre.width, 'block ' + i).toBe(true);
      expect(btn.width).toBeGreaterThanOrEqual(44);
      // 21px off its middle either way is still the button.
      expect(await wraps.nth(i).locator('.md-copy-btn').evaluate((el) => { el.scrollIntoView({ block: 'center' }); const r = el.getBoundingClientRect(); return [-21, 21].map((d) => el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2 + d))); })).toEqual([true, true]);
    }
    expect(await wraps.nth(1).locator('.md-pre').evaluate((el) => [el.scrollWidth <= el.clientWidth, el.scrollHeight <= el.clientHeight])).toEqual([true, true]);
    expect(await wraps.nth(0).locator('.md-code-actions').evaluate((el) => getComputedStyle(el, '::before').content)).toBe('"css"');
  });
});

test('a phone\'s bubbles: yours is filled, code in it still stands out, custody\'s is outlined', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    await rich(page, mock);
    const bg = (sel) => page.locator(sel).evaluate((el) => getComputedStyle(el).backgroundColor);
    const you = await bg('.event[data-uuid="rh-u1"] .event-content');
    expect(you).not.toBe('rgba(0, 0, 0, 0)');
    expect(await bg('.event[data-uuid="rh-u1"] .md-code')).not.toBe(you);
    expect(await bg('.event[data-uuid="rh-c1"] .event-content')).toBe('rgba(0, 0, 0, 0)');
    await expect(page.locator('.event[data-uuid="rh-c1"] .event-content')).toHaveCSS('border-top-style', 'dashed');
  });
});

test('a phone\'s send button is lit only with something to send', async ({ browser }) => {
  await phone(browser, async (page) => {
    await open(page);
    const lit = () => page.locator('#btn-send').evaluate((el) => getComputedStyle(el).backgroundColor === 'rgb(217, 119, 87)');
    const input = page.locator('#msg-input');
    await expect.poll(lit).toBe(false);
    await input.tap();
    await page.keyboard.type('a');
    await expect.poll(lit).toBe(true);
    // Emptied by hand it is empty: the placeholder is back, and typing goes on.
    await page.keyboard.press('Backspace');
    await expect.poll(lit).toBe(false);
    expect(await input.evaluate((el) => getComputedStyle(el, '::before').content)).toContain('发消息');
    await page.keyboard.type('bc');
    await expect(input).toHaveText('bc');
    await page.keyboard.press('Backspace');
    await page.keyboard.press('Backspace');
    await page.locator('#file-input').setInputFiles({ name: 'a.png', mimeType: 'image/png', buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64') });
    await expect.poll(lit).toBe(true);
  });
});

test('a phone\'s send button goes quiet when a composition, or a line break, is taken back', async ({ browser, browserName }) => {
  test.skip(browserName !== 'chromium', 'composes over CDP');
  await phone(browser, async (page) => {
    await open(page);
    const input = page.locator('#msg-input');
    const lit = () => page.locator('#btn-send').evaluate((el) => getComputedStyle(el).backgroundColor === 'rgb(217, 119, 87)');
    await input.tap();
    const cdp = await page.context().newCDPSession(page);
    const compose = (text) => cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length });
    await compose('ni');
    await expect.poll(lit).toBe(true);
    await compose('');
    await expect.poll(lit).toBe(false);
    await cdp.send('Input.insertText', { text: '你' });
    await expect(input).toHaveText('你');
    await page.keyboard.press('Backspace');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Backspace');
    await expect.poll(lit).toBe(false);
    await page.keyboard.type('ok');
    await expect(input).toHaveText('ok');
  });
});

test('a phone\'s bubble that is only a code block has the same room above and below it', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await open(page);
    send(mock, { type: 'subscribed', key: A, state: 'ready' });
    send(mock, { type: 'history', key: A, initial: true, events: [{ type: 'user', time: now - 90000, uuid: 'fc-u1', detail: F + '\nmake test\n' + F }] });
    const [over, under] = await page.locator('.event[data-uuid="fc-u1"] .event-content').evaluate((el) => { const o = el.getBoundingClientRect(), w = el.querySelector('.md-code-wrap').getBoundingClientRect(); return [w.top - o.top, o.bottom - w.bottom]; });
    expect(over).toBe(under);
  });
});

test('a desktop\'s replies, bubbles and send button are as they were', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await page.locator('.session-card[data-key="' + A + '"]').click();
    await expect(page.locator('#msg-input')).toBeVisible();
    await rich(page, mock);
    const t = '.event[data-uuid="rh-t1"] ';
    await expect(page.locator(t + '.md-table td').first()).toHaveCSS('border-left-width', '1px');
    await expect(page.locator(t + '.md-code-actions').first()).toHaveCSS('position', 'absolute');
    await expect(page.locator(t + '.md-h2')).toHaveCSS('margin', '8px 0px 4px');
    for (const el of await page.locator(t + '.md-blank').all()) await expect(el).toHaveCSS('display', 'block');
    await expect(page.locator('.event[data-uuid="rh-u1"] .event-content')).toHaveCSS('background-color', 'rgba(88, 166, 255, 0.1)');
    await expect(page.locator('#btn-send')).toHaveCSS('background-color', 'rgb(217, 119, 87)');
  }, { ctx: { viewport: { width: 1440, height: 900 }, isMobile: false, hasTouch: false } });
});
