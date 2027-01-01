// cron 面板展示 bug 回归（fix/cron-view-display）：
//   #1 执行历史：后端每 job 只嵌 5 条 recent_runs，前端不得因 `< 10` 误判
//      "已到结尾"；首次「加载更多」必须真的请求 /api/cron/runs。
//      反过来，少于 recent_runs_cap（列表响应下发）条即是全部历史：直接
//      "已到结尾"，不再翻页请求。
//   #2 行内详情：点 .ctr-detail 内部不得把行折叠。
//   #3 时区：浏览器时区 ≠ 服务端时区时 schedule chip 带 (CST) 标注；相同则不带。
//   #6 需关注 chip：rail 红点有 N，面板内必须有可点的「需关注 N」chip。
//   #7 新建弹窗的「完成后通知我」提示列表响应下发的默认通知目标。
//   #8 编辑弹窗的自定义通知目标：两个字段一起提交，打码的 chat_id 不回写。
//
// 跑法：cd test/e2e && npx playwright test cron_view_display.test.js --project=desktop-chrome

const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');

test.beforeEach(({ }, testInfo) => {
  if (testInfo.project.name !== 'desktop-chrome') {
    testInfo.skip(true, '仅 desktop-chrome project 跑');
  }
});

// 恰好 5 条 recent_runs（== 后端 recentRunsPerJob），模拟线上 94 次运行的任务。
function fiveRuns() {
  const now = Date.now();
  const runs = [];
  for (let i = 1; i <= 5; i++) {
    runs.push({
      run_id: 'run-five' + i,
      state: 'succeeded',
      started_at: now - i * 60 * 60 * 1000,
      ended_at: now - i * 60 * 60 * 1000 + 10000,
      duration_ms: 10000,
      trigger: i === 2 ? 'catchup' : 'scheduled',
      session_id: 'sess-five' + i,
    });
  }
  return runs;
}

function jobs() {
  return [
    {
      id: 'cron-001',
      schedule: '13 6 * * *',
      prompt: 'daily digest',
      work_dir: '/home/user/workspace/myproject',
      paused: false,
      created_at: Date.now() - 86400000,
      next_run: Date.now() + 3600000,
      last_run_at: Date.now() - 3600000,
      recent_runs: fiveRuns(),
      stats: { total: 94, succeeded: 94 },
    },
    {
      id: 'cron-002',
      schedule: '0 9 * * 1-5',
      prompt: 'daily report',
      work_dir: '/home/user/workspace/otherproject',
      paused: true,
      created_at: Date.now() - 172800000,
    },
  ];
}

const SHANGHAI_META = {
  timezone: 'Asia/Shanghai',
  timezone_abbr: 'CST',
  timezone_label: 'Asia/Shanghai (UTC+08:00)',
};

async function openCronDrawer(page, url) {
  await page.goto(url + '/dashboard');
  await page.waitForSelector('.session-card');
  await page.click('#abnav-cron');
  await page.waitForSelector('.cj-row');
  await page.click('.cj-row[data-cron-id="cron-001"]');
  await page.waitForSelector('#cron-timeline-panel .ctr');
}

test.describe('cron 面板展示回归', () => {
  let mock;
  test.beforeAll(async () => { mock = await startMockServer({ cronJobs: jobs(), cronListMeta: SHANGHAI_META }); });
  test.afterAll(() => mock.server.close());

  test('#1 5 条 recent_runs 不显示「已到结尾」，加载更多会请求 /api/cron/runs', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
    const page = await ctx.newPage();
    await openCronDrawer(page, mock.url);

    const rows = await page.$$('#cron-timeline-panel .ctr');
    expect(rows.length).toBe(5);
    // 运行记录里看得出哪次是失败后的自动补跑。
    await expect(page.locator('#cron-timeline-panel .ctr-trigger')).toHaveText(['按计划', '自动补跑', '按计划', '按计划', '按计划']);
    const more = page.locator('#cron-timeline-panel .ct-more-btn');
    await expect(more).toHaveCount(1);
    await expect(more).not.toHaveText('已到结尾');
    await expect(more).toHaveText('加载更多');
    await expect(more).toBeEnabled();

    const [req] = await Promise.all([
      page.waitForRequest(r => /\/api\/cron\/runs\?job_id=cron-001/.test(r.url()) && r.method() === 'GET'),
      more.click(),
    ]);
    expect(req.url()).toMatch(/before=\d+/);
    // mock 返回 next_before:0 → 这才是真正的结尾。
    await expect(page.locator('#cron-timeline-panel .ct-more-btn')).toHaveText('已到结尾');
    await ctx.close();
  });

  test('#2 点击行内详情不折叠该行', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
    const page = await ctx.newPage();
    await openCronDrawer(page, mock.url);

    await page.click('#cron-timeline-panel .ctr[data-run-id="run-five1"] .ctr-main');
    const detail = page.locator('#cron-timeline-panel .ctr[data-run-id="run-five1"] .ctr-detail');
    await expect(detail).toHaveCount(1);
    // 点详情容器本身（对应线上拖选文字）
    await detail.click({ position: { x: 20, y: 10 } });
    await page.waitForTimeout(150);
    await expect(page.locator('#cron-timeline-panel .ctr[data-run-id="run-five1"]')).toHaveClass(/is-expanded/);
    await expect(detail).toHaveCount(1);
    // 点行头才折叠（原行为保留）
    await page.click('#cron-timeline-panel .ctr[data-run-id="run-five1"] .ctr-main');
    await expect(page.locator('#cron-timeline-panel .ctr[data-run-id="run-five1"] .ctr-detail')).toHaveCount(0);
    await ctx.close();
  });

  test('#6 有需关注任务时面板出现「需关注 N」chip 且可筛选', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
    const page = await ctx.newPage();
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    await page.waitForSelector('.cj-row');
    expect(await page.$$eval('.cj-row', els => els.length)).toBe(2);

    const chip = page.locator('.cron-status-chip[data-status="attention"]');
    await expect(chip).toHaveCount(1);
    await expect(chip).toBeVisible();
    await expect(chip).toHaveText('需关注 1');
    await chip.click();
    await expect(chip).toHaveClass(/active/);
    await expect(page.locator('.cj-row')).toHaveCount(1);
    await expect(page.locator('.cj-row[data-cron-id="cron-002"]')).toHaveCount(1);
    // 回到全部
    await page.click('.cron-status-chip[data-status="all"]');
    await expect(page.locator('.cj-row')).toHaveCount(2);
    await ctx.close();
  });

  test('#3 浏览器时区 ≠ 服务端时区：schedule chip 带 (CST) 标注', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 }, timezoneId: 'UTC' });
    const page = await ctx.newPage();
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    await page.waitForSelector('.cj-row');
    const chipText = await page.$eval('.cj-row[data-cron-id="cron-001"] .cj-schedule', el => el.textContent);
    expect(chipText).toContain('06:13');
    expect(chipText).toContain('(CST)');
    // drawer 什么时候 同样标注
    await page.click('.cj-row[data-cron-id="cron-001"]');
    await page.waitForSelector('.css-when-schedule');
    expect(await page.$eval('.css-when-schedule', el => el.textContent)).toContain('(CST)');
    await ctx.close();
  });

  test('#3 浏览器时区 = 服务端时区：不加标注', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 }, timezoneId: 'Asia/Shanghai' });
    const page = await ctx.newPage();
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    await page.waitForSelector('.cj-row');
    const chipText = await page.$eval('.cj-row[data-cron-id="cron-001"] .cj-schedule', el => el.textContent);
    expect(chipText).toContain('06:13');
    expect(chipText).not.toContain('(CST)');
    await ctx.close();
  });
});

// 行与面板外壳的各段：cronJobCardHtml 的 when 列（cronJobWhen）与子行
// （cronJobSubRowHtml），renderCronPanel 的错过横幅、隐藏的汇总 chip 与筛选栏。
test('行的 when 列与子行图标、面板的错过横幅 / 汇总 / 筛选栏按 job 状态渲染', async ({ browser }) => {
  const now = Date.now();
  const base = { work_dir: '/home/user/workspace/myproject', created_at: now - 86400000, recent_runs: [] };
  const mock = await startMockServer({
    cronJobs: [
      { ...base, id: 'cj-run', schedule: '0 6 * * *', prompt: 'running job', notify: false, fresh_context: true,
        next_run: now + 3600000, current_run: { run_id: 'run-xyz', phase: 'sending', started_at: now - 3000 } },
      { ...base, id: 'cj-paused', schedule: '0 7 * * *', prompt: 'paused job', paused: true, next_run: now + 3600000 },
      { ...base, id: 'cj-missed', schedule: '0 8 * * *', prompt: 'missed job', missed: true, missed_since: now - 7200000,
        next_run: now + 3600000, last_run_at: now - 7200000 },
      { ...base, id: 'cj-err', schedule: '0 9 * * *', prompt: 'failing job', last_error: 'boom happened', next_run: now + 3600000 },
    ],
  });
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
  const page = await ctx.newPage();
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    const row = (id) => page.locator(`.cj-row[data-cron-id="${id}"]`);
    await expect(row('cj-err')).toHaveCount(1);

    // Running: the when column is the live clock, titled with the run, and the
    // sub-row carries the non-default icons plus the inline when label.
    const runWhen = row('cj-run').locator('.cj-when');
    await expect(runWhen).toHaveClass(/running/);
    await expect(runWhen).toHaveAttribute('title', 'run_id run-xyz — phase sending');
    const runSub = row('cj-run').locator('.cj-sub');
    await expect(runSub.locator('.cj-schedule')).toHaveAttribute('data-action', 'cron-edit');
    await expect(runSub.locator('.cj-icon.notify-off')).toHaveCount(1);
    await expect(runSub.locator('.cj-icon.fresh')).toHaveCount(1);
    await expect(runSub.locator('.cj-icon.missed')).toHaveCount(0);
    await expect(runSub.locator('.cj-when-inline')).toHaveCount(1);

    // Paused: 已暂停 in both when slots, no run button.
    await expect(row('cj-paused').locator('.cj-when')).toHaveText('已暂停');
    await expect(row('cj-paused').locator('.cj-when-inline.paused')).toHaveText('已暂停');
    await expect(row('cj-paused').locator('.cj-run')).toHaveCount(0);

    // Missed: the warning icon and the last-run chip; error: the strip.
    await expect(row('cj-missed').locator('.cj-sub .cj-icon.missed')).toHaveCount(1);
    await expect(row('cj-missed').locator('.cj-sub .cj-ago')).toContainText('上次');
    await expect(row('cj-missed').locator('.cj-when')).toHaveAttribute('title', /^next run: /);
    await expect(row('cj-err').locator('.cj-error .cj-err-text')).toHaveText('boom happened');

    // Panel chrome.
    await expect(page.locator('.cron-missed-banner .cmb-text')).toContainText('有 1 个任务曾错过调度');
    await expect(page.locator('.cj-summary')).toHaveText('· 运行中 1 · 需关注 3');
    await expect(page.locator('.cron-filter-bar .cron-status-chip[data-status="attention"]')).toHaveText('需关注 3');
    await expect(page.locator('.cron-filter-bar .cron-sort-select option')).toHaveCount(4);
    await expect(page.locator('#cron-search-input')).toHaveCount(0);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('#1 少于 recent_runs_cap 条 recent_runs 即全部历史：「已到结尾」，不请求 /api/cron/runs', async ({ browser }) => {
  // No stats.total, so only the list response's recent_runs_cap (5) can tell
  // that 3 embedded runs are the whole history.
  const job = Object.assign(jobs()[0], { recent_runs: fiveRuns().slice(0, 3), stats: undefined });
  const mock = await startMockServer({ cronJobs: [job] });
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
  const page = await ctx.newPage();
  const pages = [];
  page.on('request', (r) => { if (/\/api\/cron\/runs\?job_id=/.test(r.url())) pages.push(r.url()); });
  try {
    await openCronDrawer(page, mock.url);
    await expect(page.locator('#cron-timeline-panel .ctr')).toHaveCount(3);
    await expect(page.locator('#cron-timeline-panel .ct-more-btn')).toHaveText('已到结尾');
    await expect(page.locator('#cron-timeline-panel .ct-more-btn')).toBeDisabled();
    expect(pages).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('#7 新建弹窗提示列表响应里的默认通知目标，未配置时提示去配置', async ({ browser }) => {
  for (const [meta, want] of [
    [{ notify_default: { platform: 'feishu', chat_id: 'oc_***abcd' } }, '→ feishu (oc_***abcd)'],
    [{}, /^未配置默认通知目标/],
  ]) {
    const mock = await startMockServer({ cronJobs: jobs(), cronListMeta: meta });
    const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
    const page = await ctx.newPage();
    try {
      await page.goto(mock.url + '/dashboard');
      await page.waitForSelector('.session-card');
      await page.click('#abnav-cron');
      await page.waitForSelector('.cj-row');
      await page.click('.cron-new-btn');
      await expect(page.locator('.cron-modal #cron-notify-default-hint')).toHaveText(want);
    } finally {
      await ctx.close();
      mock.server.close();
    }
  }
});

// #8：后端要求 notify_platform / notify_chat_id 同时出现，而列表里的 chat_id 是打过码的。
test('编辑自定义通知目标：只改 chat_id 两个字段都提交，只改平台要求重填，没改就不提交', async ({ browser }) => {
  const mock = await startMockServer({ cronJobs: [{
    id: 'cj-notify', schedule: '0 6 * * *', prompt: 'p1', work_dir: '/w', created_at: Date.now(), recent_runs: [],
    notify: true, notify_platform: 'feishu', notify_chat_id: 'oc_s…e123',
  }] });
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 1100 } });
  const page = await ctx.newPage();
  const patches = [];
  await page.route('**/api/cron?id=*', (route) => {
    if (route.request().method() !== 'PATCH') return route.continue();
    patches.push(route.request().postDataJSON());
    return route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' });
  });
  const edit = async (fields) => {
    await page.locator('.cj-row[data-cron-id="cj-notify"] .cj-schedule').click();
    for (const [sel, v] of Object.entries(fields)) await page.fill(sel, v);
    await page.click('[data-action="cron-edit-save"]');
  };
  try {
    await page.goto(mock.url + '/dashboard');
    await page.click('#abnav-cron');
    await edit({ '#cron-notify-chat-id': 'oc_new', '#edit-cron-prompt': 'p2' });
    await expect.poll(() => patches).toEqual([{ prompt: 'p2', notify_platform: 'feishu', notify_chat_id: 'oc_new' }]);
    await expect(page.locator('.cron-modal')).toHaveCount(0);

    await edit({ '#edit-cron-prompt': 'p3' });
    await expect.poll(() => patches.length).toBe(2);
    expect(patches[1]).toEqual({ prompt: 'p3' });
    await expect(page.locator('.cron-modal')).toHaveCount(0);

    await edit({ '#cron-notify-platform': 'slack', '#edit-cron-prompt': 'p4' });
    await expect(page.locator('#toast')).toHaveText('换平台要重新填写 chat_id');
    await expect(page.locator('#edit-cron-prompt')).toHaveValue('p4');
    expect(patches).toHaveLength(2);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('键盘：行内和抽屉里嵌套的按钮、链接按 Enter / 空格由它们自己响应', async ({ browser }) => {
  const list = jobs();
  list[0].prompt = Array.from({ length: 30 }, (_, i) => 'line ' + i).join('\n');
  const mock = await startMockServer({ cronJobs: list });
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
  const page = await ctx.newPage();
  // The result's text carries a link.
  await page.route(/\/api\/cron\/runs\/run-five1/, (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ run_id: 'run-five1', job_id: 'cron-001', state: 'succeeded', result: '[report](https://example.com/r)' }),
  }));
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    const row = page.locator('.cj-row[data-cron-id="cron-001"]');
    const pane = page.locator('#cron-detail-pane');
    for (const key of ['Enter', ' ']) {
      await row.locator('.cj-menu-btn').focus();
      await page.keyboard.press(key);
      await expect(page.locator('.cj-menu')).toHaveCount(1);
      await expect(pane).not.toHaveClass(/is-open/);
      await page.keyboard.press('Escape');
      await expect(page.locator('.cj-menu')).toHaveCount(0);
    }
    // The row itself still opens the drawer.
    await row.focus();
    await page.keyboard.press('Enter');
    await expect(pane).toHaveClass(/is-open/);

    const toggle = pane.locator('.css-prompt-toggle');
    await toggle.focus();
    await page.keyboard.press('Enter');
    await expect(toggle).toHaveText('收起');
    await expect(page.locator('.modal-overlay')).toHaveCount(0);

    await page.click('#cron-timeline-panel .ctr[data-run-id="run-five1"] .ctr-main');
    const link = page.locator('.ctr-detail a[href="https://example.com/r"]');
    await expect(link).toHaveCount(1);
    await page.evaluate(() => {
      window._linkClicks = 0;
      document.addEventListener('click', (e) => { if (e.target.closest('.ctr-detail a')) { window._linkClicks++; e.preventDefault(); } }, true);
    });
    await link.focus();
    await page.keyboard.press('Enter');
    expect(await page.evaluate(() => window._linkClicks)).toBe(1);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('列表从没加载成功时说加载失败并可重试，不说还没有定时任务', async ({ browser }) => {
  const mock = await startMockServer({ cronJobs: jobs() });
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
  const page = await ctx.newPage();
  let failing = true;
  await page.route(/\/api\/cron\?compact=1/, (route) => (failing ? route.fulfill({ status: 502, body: '' }) : route.fallback()));
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    const items = page.locator('#cron-list-items');
    await expect(items).toContainText('定时任务加载失败');
    await expect(items).not.toContainText('还没有定时任务');
    // A retry that fails too leaves the button to press again.
    await Promise.all([page.waitForResponse(/\/api\/cron\?compact=1/), items.locator('button').click()]);
    await expect(items.locator('button')).toBeEnabled();
    failing = false;
    await items.locator('button').click();
    await expect(page.locator('.cj-row')).toHaveCount(2);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// 弹窗比窗口高时自己滚：改之前没有高度上限，✕ 和保存都在屏外，滚轮也够不着。
test('窗口矮时编辑弹窗留在视口内，滚到底能点保存', async ({ browser }) => {
  const mock = await startMockServer({ cronJobs: jobs() });
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 600 } });
  const page = await ctx.newPage();
  await page.route((url) => url.pathname === '/api/cli/backends', (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ default: 'claude', detected: [], backends: [
      { id: 'claude', display_name: 'claude-code', protocol: 'stream-json', available: true, features: {} },
      { id: 'kiro', display_name: 'kiro', protocol: 'acp', available: true, features: {} },
    ] }),
  }));
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await page.click('#abnav-cron');
    await page.click('.cj-row[data-cron-id="cron-002"] .cj-schedule');
    const modal = page.locator('.modal.cron-modal');
    await expect(modal.locator('.cm-close')).toBeInViewport({ ratio: 1 });
    await modal.hover();
    await page.mouse.wheel(0, 2000);
    await expect(modal.locator('[data-action="cron-edit-save"]')).toBeInViewport({ ratio: 1 });
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
