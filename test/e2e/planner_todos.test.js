// E2E: the promises listed under a line of work (planner RFC §15.24, phase
// 3: "你的待办挂到事下面"). A promise the gateway lists under a line shows in
// that line's panel, on 未了 after its open items — 你的待办, the things you
// are to do yourself, apart from what the Planner took on — and not in
// 其他's 你的待办与提醒, which holds only the ones on no line. The line's row
// counts the ones not done with its open items. One is ticked off and
// reopened in place, with the 任务 list's own route; a refused tick comes
// back.
const { test, expect } = require('@playwright/test');
const fs = require('fs');
const path = require('path');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openOther, openPanel } = require('./planner_left');

const PLANNER = 'planner:main';
const SHOTS = process.env.NZ_SHOTS_DIR || '';
const hour = 3600 * 1000;
const iso = (ms) => new Date(ms).toISOString();

// world is the 任务 list and the ledger of one gateway: the promises under
// the line 费用跟踪 are the same objects in both, as the gateway rows them
// from one store.
function world() {
  const now = Date.now();
  const promise = (id, title, extra) => ({ id, kind: 'promise', title, state: 'doing', at: iso(now - hour), created: iso(now - 2 * hour), ...extra });
  const bill = promise('pr_bill', '对 11 月的账单（会议「周会」）', { mine: true, state: 'remind', due: iso(now + 20 * hour), close_when: '你做完这件事' });
  const quote = promise('pr_quote', '把报价单发给对方（会议「周会」）', { mine: true, due: iso(now - 3 * hour), close_when: '你做完这件事' });
  const sent = promise('pr_sent', '确认预算表的口径', { mine: true, state: 'done', by: 'user', at: iso(now - 2 * hour) });
  const watch = promise('pr_watch', '盯着对方的回复', { close_when: '对方回复了' });
  const ticket = promise('pr_ticket', '订周三的机票', { mine: true, due: iso(now + 30 * hour) });
  const ci = promise('pr_ci', '明早提醒你看压测结果', { state: 'remind', due: iso(now + 14 * hour) });
  const old = promise('pr_old', '交上周的周报', { mine: true, state: 'done', by: 'user', at: iso(now - 5 * hour) });
  const item = (n, text) => ({ id: 'i000000' + n, text, from: 'report', front: 'cost', created: iso(now - (20 - n) * 60e3) });
  return {
    promises: { bill, quote, sent, watch, ticket, ci, old },
    tasks: { tasks: [quote, watch, ticket, bill, ci, sent, old] },
    fronts: {
      writable: true,
      fronts: [
        { id: 'cost', name: '费用跟踪', state: '11 月的账单在核对', created: iso(now - 48 * hour), updated: iso(now - hour), members: [], todos: [quote, watch, bill, sent] },
        { id: 'trip', name: '出差', created: iso(now - 48 * hour), updated: iso(now - 2 * hour), members: [], todos: [] },
      ],
      items: [item(1, '复核预留实例的金额'), item(2, '问商务折扣的生效日期')],
      loose: [],
    },
  };
}

async function open(page, w, extra = {}) {
  const mock = await startMockServer({
    ws: true,
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerEvents: [],
    inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
    tasks: w.tasks,
    fronts: w.fronts,
    ...extra,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  return mock;
}

async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, name + '.png') });
}

const row = (page, id) => page.locator('#pl-front .th-row[data-id="' + id + '"]');
const todo = (page, id) => page.locator('#pl-panel-items .fr-todo[data-id="' + id + '"]');

test('a line lists the promises under it in its panel, yours apart from the Planner\'s; 其他 holds only the ones on no line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  const w = world();
  const mock = await open(page, w);
  try {
    // The row counts what is left on the line: two open items and three
    // promises not done; the tooltip tells them apart. A line with neither
    // has no count.
    const left = row(page, 'cost').locator('.th-left');
    await expect(left).toHaveText('未了 5');
    await expect(left).toHaveAttribute('title', '2 条未了事项，2 条你的待办，1 条 Planner 答应的');
    await expect(row(page, 'trip').locator('.th-left')).toHaveCount(0);

    // 其他 counts and lists only the promises on no line; your own to-do
    // among them is marked, the Planner's reminder is not. A done one under
    // a line is not in 已完成 either.
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 待办 2 · 已完成 1');
    await openOther(page, 'promise', 'done');
    const folds = page.locator('#pl-task');
    await expect(folds.locator('.tk-sec > .tk-sec-h')).toHaveText(['你的待办与提醒 2', '已完成 1']);
    await expect(folds.locator('.tk-sec-promise .tk-title')).toHaveText(['订周三的机票', '明早提醒你看压测结果']);
    await expect(folds.locator('.tk-sec-promise .tk-card[data-id="pr_ticket"] .tk-yours')).toHaveText('你的待办');
    await expect(folds.locator('.tk-sec-promise .tk-card[data-id="pr_ci"] .tk-yours')).toHaveCount(0);
    await expect(folds.locator('.tk-sec-done .tk-title')).toHaveText(['交上周的周报']);
    await shot(page, 'left-other');

    // The line chosen: 未了 lists its open items, then 你的待办 — what is
    // yet to be done, a done one struck — and what the Planner took on.
    await row(page, 'cost').locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await openPanel(page, 'items');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了5');
    await expect(page.locator('#pl-tab-items')).toHaveAttribute('title', '2 条未了事项，2 条你的待办，1 条 Planner 答应的');
    const pane = page.locator('#pl-panel-items');
    await expect(pane.locator('.fr-item')).toHaveCount(2);
    await expect(pane.locator('.fr-todo-h')).toHaveText(['你的待办 2', 'Planner 答应的 1']);
    await expect(pane.locator('.fr-todo-mine .fr-todo-t')).toHaveText(['把报价单发给对方（会议「周会」）', '对 11 月的账单（会议「周会」）', '确认预算表的口径']);
    await expect(pane.locator('.fr-todo-planner .fr-todo-t')).toHaveText(['盯着对方的回复']);
    // Past due and not done reads as late; one to be reminded of says when.
    await expect(todo(page, 'pr_quote').locator('.fr-todo-at')).toHaveClass(/fr-todo-late/);
    await expect(todo(page, 'pr_bill').locator('.fr-todo-at')).not.toHaveClass(/fr-todo-late/);
    await expect(todo(page, 'pr_bill').locator('.fr-todo-at')).toHaveAttribute('title', /^到点提醒 /);
    await expect(todo(page, 'pr_sent')).toHaveClass(/done/);
    await expect(todo(page, 'pr_sent').locator('.fr-todo-c')).toHaveAttribute('aria-checked', 'true');
    await expect(todo(page, 'pr_sent').locator('.fr-todo-at')).toHaveText('已完成');
    // The Planner's own says its condition in the tooltip.
    await expect(todo(page, 'pr_watch').locator('.fr-todo-t')).toHaveAttribute('title', /完成条件：对方回复了/);
    // Nothing spills out of the panel.
    expect(await pane.evaluate((el) => el.scrollWidth > el.clientWidth + 1)).toBe(false);
    await shot(page, 'panel-todos');

    // Another line's panel has none of them, and says it has nothing left.
    await row(page, 'trip').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('出差');
    await expect(pane.locator('.fr-todo')).toHaveCount(0);
    await expect(pane.locator('.fr-todo-h')).toHaveCount(0);
    await expect(pane.locator('.pl-none')).toHaveText('这件事没有未了事项');
    await expect(page.locator('#pl-tab-items')).toHaveAttribute('title', '');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a to-do is ticked off and reopened in the panel; the row\'s count follows, and 其他 never lists it', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const w = world();
  const mock = await open(page, w);
  try {
    await row(page, 'cost').locator('.th-main').click();
    await openPanel(page, 'items');
    const left = row(page, 'cost').locator('.th-left');
    const box = todo(page, 'pr_quote').locator('.fr-todo-c');
    await expect(box).toHaveAttribute('aria-checked', 'false');
    await expect(box).toHaveAttribute('title', '标为已完成');
    await box.click();
    // Done at once, as yours: struck, the counts one fewer, the box (which
    // now reopens it) still holding the focus.
    await expect(todo(page, 'pr_quote')).toHaveClass(/done/);
    await expect(box).toHaveAttribute('aria-checked', 'true');
    await expect(box).toBeFocused();
    await expect(left).toHaveText('未了 4');
    await expect(left).toHaveAttribute('title', '2 条未了事项，1 条你的待办，1 条 Planner 答应的');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了4');
    await expect(page.locator('#pl-panel-items .fr-todo-h').first()).toHaveText('你的待办 1');
    await expect.poll(() => mock.tasksCalls).toEqual([{ id: 'pr_quote', state: 'done' }]);
    expect(w.promises.quote.state).toBe('done');
    // Done under its line, it is not among 其他's 已完成.
    await openOther(page, 'done');
    await expect(page.locator('#pl-task .tk-sec-done .tk-title')).toHaveText(['交上周的周报']);
    await shot(page, 'panel-todo-ticked');

    // Reopened the same way.
    await expect(box).toHaveAttribute('title', '重新打开');
    await box.click();
    await expect(todo(page, 'pr_quote')).not.toHaveClass(/done/);
    await expect(left).toHaveText('未了 5');
    await expect.poll(() => mock.tasksCalls.length).toBe(2);
    expect(mock.tasksCalls[1]).toEqual({ id: 'pr_quote', state: 'doing' });

    // The last of a line's own to do ticked: the part's heading drops its
    // count, the rows stay to be reopened.
    await todo(page, 'pr_quote').locator('.fr-todo-c').click();
    await todo(page, 'pr_bill').locator('.fr-todo-c').click();
    await expect(page.locator('#pl-panel-items .fr-todo-h').first()).toHaveText('你的待办');
    await expect(page.locator('#pl-panel-items .fr-todo-mine .fr-todo')).toHaveCount(3);
    await expect(left).toHaveText('未了 3');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a tick the gateway refuses comes back, and says why', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const w = world();
  const mock = await open(page, w, { tasksStateFail: true });
  try {
    await row(page, 'cost').locator('.th-main').click();
    await openPanel(page, 'items');
    await todo(page, 'pr_quote').locator('.fr-todo-c').click();
    await expect(page.locator('#toast')).toContainText('没有改成');
    await expect(todo(page, 'pr_quote')).not.toHaveClass(/done/);
    await expect(todo(page, 'pr_quote').locator('.fr-todo-c')).toHaveAttribute('aria-checked', 'false');
    await expect(row(page, 'cost').locator('.th-left')).toHaveText('未了 5');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a promise that comes under a line since the page opened moves from 其他 into the line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const w = world();
  const mock = await open(page, w);
  try {
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 待办 2 · 已完成 1');
    await expect(row(page, 'trip').locator('.th-left')).toHaveCount(0);
    // The Planner registered one under 出差: the 任务 list has it, and the
    // ledger lists it under the line.
    const hotel = { id: 'pr_hotel', kind: 'promise', title: '订周三的酒店', mine: true, state: 'doing', at: iso(Date.now()), created: iso(Date.now()) };
    w.tasks.tasks.push(hotel);
    w.fronts.fronts[1].todos.push(hotel);
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', count: 0 });
    await expect(row(page, 'trip').locator('.th-left')).toHaveText('未了 1');
    await expect(row(page, 'trip').locator('.th-left')).toHaveAttribute('title', '1 条你的待办');
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 待办 2 · 已完成 1');
    // A line with to-dos and no open item: its tab counts the to-do, so the
    // panel does not say the line has nothing left.
    await row(page, 'trip').locator('.th-main').click();
    await openPanel(page, 'items');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了1');
    await expect(page.locator('#pl-panel-items .fr-todo-h')).toHaveText(['你的待办 1']);
    await expect(page.locator('#pl-panel-items .pl-none')).toHaveCount(0);
    await shot(page, 'panel-todos-only');
    // The line ended: what was under it is 其他's again.
    w.fronts.fronts.pop();
    await page.evaluate(() => import('/static/fronts.js').then((m) => m.refreshFronts()));
    await expect(row(page, 'trip')).toHaveCount(0);
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 待办 3 · 已完成 1');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the first promise of an empty 任务 list, registered under a line, shows under the line at once', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const w = world();
  // Nothing in 任务 as the page opens: no session, no promise.
  w.tasks.tasks = [];
  for (const f of w.fronts.fronts) f.todos = [];
  const mock = await open(page, w);
  try {
    await expect(row(page, 'cost').locator('.th-left')).toHaveText('未了 2');
    await expect(row(page, 'trip').locator('.th-left')).toHaveCount(0);
    // A meeting's summary left a to-do under 出差.
    const hotel = { id: 'pr_hotel', kind: 'promise', title: '订周三的酒店（会议「周会」）', mine: true, state: 'doing', at: iso(Date.now()), created: iso(Date.now()) };
    w.tasks.tasks.push(hotel);
    w.fronts.fronts[1].todos.push(hotel);
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', count: 0 });
    await expect(row(page, 'trip').locator('.th-left')).toHaveText('未了 1');
    // Under its line, it is not among 其他's.
    await expect(page.locator('#pl-other-toggle')).not.toContainText('待办');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a line with only what the Planner took on says so, not 待办; the Planner\'s reply says whose a promise is and its line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const w = world();
  w.fronts.fronts[1].todos = [w.promises.ci];
  const fence = (o) => '```naozhi-action\n' + JSON.stringify(o) + '\n```';
  const now = Date.now();
  const events = [
    { type: 'user', detail: '记一下我周五前要对账，另外明早提醒我看压测结果', time: now - 60000, uuid: 'td-u1' },
    { type: 'text', detail: '记下了。\n\n' +
        fence({ type: 'promise', text: '对 11 月的账单', due: '', close_when: '', front: 'cost', todo: true }) + '\n\n' +
        fence({ type: 'promise', text: '看压测结果', due: '', close_when: '' }), time: now - 50000, uuid: 'td-t1' },
  ];
  const mock = await open(page, w, { plannerEvents: events });
  try {
    // The row's tooltip names the Planner's own apart from your to-dos.
    await expect(row(page, 'trip').locator('.th-left')).toHaveText('未了 1');
    await expect(row(page, 'trip').locator('.th-left')).toHaveAttribute('title', '1 条 Planner 答应的');
    // The blocks of the reply: your to-do, under its line by name; the
    // Planner's own promise as before.
    const acts = page.locator('#pl-stream .event.text .pl-act-promise .pl-act-h');
    await expect(acts).toHaveText(['记下你的待办 · 「费用跟踪」', '登记承诺']);
    await shot(page, 'reply-promise-cards');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('phone: the line\'s panel lists its to-dos, each box a finger wide to hit', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
  const page = await ctx.newPage();
  const w = world();
  const mock = await open(page, w);
  try {
    await page.locator('#pl-left-toggle').tap();
    await expect(row(page, 'cost').locator('.th-left')).toHaveText('未了 5');
    await row(page, 'cost').locator('.th-main').tap();
    await page.locator('#pl-thing-more > summary').tap();
    await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
    await expect(page.locator('#pl-panel')).toBeVisible();
    const pane = page.locator('#pl-panel-items');
    await expect(pane.locator('.fr-todo-h')).toHaveText(['你的待办 2', 'Planner 答应的 1']);
    expect(await pane.evaluate((el) => el.scrollWidth > el.clientWidth + 1)).toBe(false);
    const b = await todo(page, 'pr_quote').locator('.fr-todo-c').boundingBox();
    expect(b.width).toBeGreaterThanOrEqual(24);
    expect(b.height).toBeGreaterThanOrEqual(24);
    await shot(page, 'phone-panel-todos');
    await todo(page, 'pr_quote').locator('.fr-todo-c').tap();
    await expect(todo(page, 'pr_quote')).toHaveClass(/done/);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
