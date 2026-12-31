// E2E: what the background did, on the Planner page (planner RFC §15.24
// 第 2 期).
//
// A line's panel has a fourth tab, 活动: what was done for the line behind
// your back, the latest first — the Planner's notes, the ledger's writes,
// questions, dispatches and reports, what custody sent for you, tasks marked
// done and put away, and the words of yours that went to the Planner. It is
// read from GET /api/planner/fronts/activity while that tab shows, and again
// when something of the line moves.
//
// The Planner's own conversation has 后台动态 in its "⋯" menu: the record of
// the back session (planner:bg), where everything you did not start runs. It
// opens in the middle column as a session opened by itself does, read-only:
// what brought each turn is a folded card, never your bubble, the replies
// carry their action blocks as cards, a turn the Planner had nothing to say
// on does not show at all, a card with nothing under it says why (处理中…,
// 没有回答), and there is no input box.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openPanel } = require('./planner_left');

const PLANNER = 'planner:main';
const BACK = 'planner:bg';
const now = Date.now();
const M = 60000;
const iso = (ms) => new Date(ms).toISOString();
const t = (ago) => now - ago * M;
const planner = { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: {} };
const noInbox = () => ({ open: [], closed: [], counts: { open: 0, badge: 0 } });

const A = 'task:costa0000001';
const B = 'task:costb0000002';

const member = (key, title, status, ago) => ({ key, title, live: true, status, task: 'doing', last_active: iso(t(ago)) });
const ledger = () => ({
  writable: true,
  fronts: [
    { id: 'cost', name: '费用跟踪', state: '十月账单核到一半', next: '复核两处金额', sessions: [B, A], created: iso(t(3000)), updated: iso(t(10)),
      members: [member(B, '复核金额', 'idle', 1), member(A, '更新并分析', 'idle', 30)] },
    { id: 'trip', name: '出差安排', sessions: [], created: iso(t(3000)), updated: iso(t(300)), members: [] },
  ],
  items: [],
  loose: [],
});
const session = (id, title) => ({ id, kind: 'session', title, state: 'doing', by: 'health', health: 'idle', at: iso(t(5)), created: iso(t(180)) });
const tasks = () => ({ tasks: [session(A, '更新并分析'), session(B, '复核金额')] });
const ev = (uuid, type, time, text, extra) => ({ uuid, type, time, summary: text.slice(0, 80), detail: text, ...extra });

// What was done for 费用跟踪, as the gateway lists it: the latest first.
const act = (id, ago, kind, text, extra) => ({ id, time: iso(t(ago)), kind, text, ...extra });
const activity = () => ({ cost: [
  act('a7', 2, 'custody', '托管替你发了一条消息（出错重试） · 第 2 次', { key: B, title: '复核金额' }),
  act('a6', 12, 'ledger', 'Planner 更新台账：现状：十月账单核到一半；下一步：复核两处金额'),
  act('a5', 35, 'ask', '提问：流量差额按哪个口径', { key: B, title: '复核金额' }),
  act('a4', 40, 'report', '会话向 Planner 汇报', { key: B, title: '复核金额' }),
  act('a3', 60, 'dispatch', 'Planner 派出了这个会话', { key: B, title: '复核金额' }),
  act('a2', 168, 'note', '这三台上周就说要关。', { key: A, title: '更新并分析', why: '11-22 的决定' }),
  act('a1', 200, 'ledger', '建了这件事「费用跟踪」'),
] });

const listed = (key, title) => ({ key, state: 'ready', platform: 'task', purpose: 'task', agent: 'general', cli_name: 'claude', cli_version: '2.1.0', node: 'local', user_label: title, purpose_title: title, last_prompt: title, workspace: '/tmp/ws', project: 'ws', last_active: now - 3 * M, health: { state: 'idle', since: now - 3 * M } });
const sessionsOf = (...list) => ({ sessions: list, stats: { total: list.length, running: 0, ready: list.length, active: list.length, uptime: '1h', backend: 'cc', max_procs: 20, default_workspace: '/tmp', agents: ['general'], projects: [], version: 1 } });

// open starts the mock and the Planner page; mock.opts is what the mock was
// given, which it reads on each request (a test changes it as it goes).
async function open(page, overrides) {
  const opts = {
    ws: true, planner, inbox: noInbox(), tasks: tasks(), fronts: ledger(), frontActivity: activity(), frontSend: {},
    sessions: sessionsOf(listed(A, '更新并分析'), listed(B, '复核金额')),
    plannerEvents: [{ type: 'text', detail: '早上好。', time: t(400), uuid: 'pl-t0' }],
    ...overrides,
  };
  const mock = Object.assign(await startMockServer(opts), { opts });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  await expect(page.locator('#pl-front .th-row[data-id="cost"]')).toHaveCount(1);
  return mock;
}

const pick = (page, id) => page.locator('#pl-front .th-row[data-id="' + id + '"] .th-main').click();
const rows = (page) => page.locator('#pl-panel-act .act-row');

test('活动: what was done for the line, the latest first, read while the tab shows', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const send = { route: 'handed' };
  const mock = await open(page, { frontSend: send });
  try {
    await pick(page, 'cost');
    await expect(page.locator('#pl-panel')).toBeVisible();
    // The fourth tab, with no count: it is a record, not a list to work off.
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了', '会话2', '产出', '活动']);
    // Nothing is read for it while another tab shows.
    await page.waitForTimeout(300);
    expect(mock.frontActivityCalls).toEqual([]);

    await openPanel(page, 'act');
    await expect(rows(page)).toHaveCount(7);
    expect(mock.frontActivityCalls).toEqual(['cost']);
    // Each: what kind, what was done, in the gateway's order (latest first).
    await expect(page.locator('#pl-panel-act .act-k')).toHaveText(['托管', '台账', '要你处理', '汇报', '派出', '旁注', '台账']);
    await expect(page.locator('#pl-panel-act .act-text').first()).toHaveText('托管替你发了一条消息（出错重试） · 第 2 次');
    await expect(page.locator('#pl-panel-act .act-text').last()).toHaveText('建了这件事「费用跟踪」');
    // When, short, with the whole time behind it.
    await expect(rows(page).first().locator('.act-t')).toHaveText(/^\d\d:\d\d$|昨天 \d\d:\d\d/);
    await expect(rows(page).first().locator('.act-t')).toHaveAttribute('title', /^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$/);
    // A note says what it went by; a write of the ledger is of no session.
    const note = rows(page).nth(5);
    await expect(note.locator('.act-text')).toHaveText('这三台上周就说要关。');
    await expect(note.locator('.act-why')).toHaveText('11-22 的决定');
    await expect(note.locator('.act-sess')).toHaveText('更新并分析');
    await expect(rows(page).nth(1).locator('.act-sess')).toHaveCount(0);
    await expect(rows(page).nth(1).locator('.act-why')).toHaveCount(0);
    // Nothing in the column is wider than it.
    const wide = await page.locator('#pl-panel-act').evaluate((el) => el.scrollWidth > el.clientWidth + 1);
    expect(wide).toBe(false);

    // What you say to the line that goes to the Planner is done for it
    // too: the tab reads again as the conversation takes the words.
    await page.locator('#pl-input').fill('再核一遍九月的');
    await page.locator('#pl-input').press('Enter');
    await expect(page.locator('#pl-thing-stream .tt-handed')).toHaveCount(1);
    await expect(rows(page)).toHaveCount(8, { timeout: 10000 });
    await expect(rows(page).first().locator('.act-k')).toHaveText('续派');
    await expect(rows(page).first().locator('.act-why')).toHaveText('再核一遍九月的');

    // The session of an entry opens by itself, on its raw record, under
    // the line's name; back, the tab is as it was.
    await rows(page).nth(1).locator('.act-sess').click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', B);
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-sess-raw')).toHaveAttribute('aria-pressed', 'true');
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-tab-act')).toHaveAttribute('aria-selected', 'true');
    await expect(rows(page)).toHaveCount(8);

    // A line nothing was done for says what will be listed; the tab
    // chosen stays as the line changes, and each line's is its own.
    await pick(page, 'trip');
    await expect(page.locator('#pl-panel-act .pl-none')).toContainText('后台还没有为这件事做过什么');
    await expect(rows(page)).toHaveCount(0);
    expect(mock.frontActivityCalls.at(-1)).toBe('trip');

    // A read that fails says so, with the way to read again; the tab
    // clicked again reads.
    mock.opts.frontActivityFail = 500;
    await pick(page, 'cost');
    await expect(page.locator('#pl-panel-act .pl-act-fail')).toContainText('读不到这件事的活动');
    await expect(rows(page)).toHaveCount(0);
    delete mock.opts.frontActivityFail;
    await page.locator('#pl-tab-act').click();
    await expect(rows(page)).toHaveCount(8);
    await expect(page.locator('#pl-panel-act .pl-act-fail')).toHaveCount(0);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('活动 on a phone: a tab of the panel the line\'s "⋯" opens over the page', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
  const page = await ctx.newPage();
  const mock = await open(page);
  try {
    await page.locator('#pl-left-toggle').tap();
    await page.locator('#pl-front .th-row[data-id="cost"] .th-main').tap();
    await page.locator('#pl-thing-more > summary').tap();
    await expect(page.locator('#pl-thing-tools [data-action="thing-panel"]')).toHaveText('未了 · 会话 · 产出 · 活动 ›');
    await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
    await expect(page.locator('#pl-panel')).toBeVisible();
    await page.locator('#pl-tab-act').tap();
    await expect(rows(page)).toHaveCount(7);
    // The four tabs fit the row, each a finger high.
    for (const tab of await page.locator('#pl-panel .pl-panel-tab').all()) {
      const b = await tab.boundingBox();
      expect(b.height).toBeGreaterThanOrEqual(44);
      expect(b.x + b.width).toBeLessThanOrEqual(390);
    }
    const wide = await page.locator('#pl-panel-act').evaluate((el) => el.scrollWidth > el.clientWidth + 1);
    expect(wide).toBe(false);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// The back session's record: a report's receipt and the Planner's word on
// it (with a note it wrote), a session you opened ending a turn that it had
// nothing to say on, your answer to a question of its, a turn cut off with
// no reply, a scout run.
const fence = (body) => '```naozhi-action\n' + JSON.stringify(body) + '\n```';
const backEvents = () => [
  ev('bg-u1', 'user', t(50), '<naozhi-receipt>\n' + B + '（复核金额）汇报：完成 · 两处金额已对上\n</naozhi-receipt>', { source: 'receipt' }),
  ev('bg-tool', 'tool_use', t(49.9), 'Read digest.md'),
  ev('bg-t1', 'text', t(49.8), '复核做完了，两处金额都对上了。\n\n' + fence({ type: 'note', key: B, text: '两处金额已对上，可以出表了', why: '汇报' })),
  ev('bg-r1', 'result', t(49.7), ''),
  ev('bg-u2', 'user', t(30), '<naozhi-watch>\n{"key":"' + A + '","title":"更新并分析","reply":"表更新好了"}\n</naozhi-watch>', { source: 'watch' }),
  ev('bg-t2', 'text', t(29.9), '无'),
  ev('bg-r2', 'result', t(29.8), ''),
  ev('bg-u2a', 'user', t(25), '<naozhi-receipt>\n你问用户的「流量差额按哪个口径」，用户的回答：按账单\n</naozhi-receipt>', { source: 'answer' }),
  ev('bg-t2a', 'text', t(24.9), '按账单口径记下了。'),
  ev('bg-r2a', 'result', t(24.8), ''),
  ev('bg-u2b', 'user', t(20), '<naozhi-receipt>\n' + B + '（复核金额）汇报：进度 · 在对第二处\n</naozhi-receipt>', { source: 'receipt' }),
  ev('bg-u3', 'user', t(10), '<naozhi-scout findings="1" run="r1">\n{"title":"有一封要回的邮件"}\n</naozhi-scout>', { source: 'scout' }),
  ev('bg-t3', 'text', t(9.9), '巡检有一封要回的邮件，已记到待办。'),
  ev('bg-r3', 'result', t(9.8), ''),
];

test('后台动态 in the "⋯" menu opens the back session\'s record, read-only', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const events = backEvents();
  const status = { ...planner };
  const mock = await open(page, { keyEvents: { [BACK]: events }, planner: status });
  const back = (state) => { for (const c of mock.wsConnections) c.send({ type: 'session_state', key: BACK, state }); };
  try {
    const input = page.locator('#pl-input');
    await expect(input).toHaveAttribute('placeholder', '交代、追问…');
    await page.locator('#pl-more > summary').click();
    const item = page.locator('#pl-tools [data-action="planner-back-open"]');
    await expect(item).toHaveText('后台动态 ›');
    // By the keyboard: the focus goes on to the pane that opens, at the
    // way back out of it, not to the page behind the menu that closed.
    await item.focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#pl-tools')).toBeHidden();
    await expect(page.locator('.pl-crumb [data-action="planner-close-session"]')).toBeFocused();

    // The session view of the middle column, named for what it is, with
    // the way back; nothing to type into.
    const pane = page.locator('#pl-sess');
    await expect(pane).toBeVisible();
    await expect(pane).toHaveAttribute('data-key', BACK);
    await expect(page.locator('#pl-sess-name')).toHaveText('后台动态');
    await expect(page.locator('#pl-sess-line')).toContainText('只读');
    await expect(page.locator('#pl-composer')).toBeHidden();
    await expect(page.locator('#pl-sess-stop')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeHidden();

    // What brought each turn is a folded card saying where it came from
    // and what it is about: never your bubble.
    // The turn the Planner had nothing to say on (无) does not show, its
    // card included: most of what wakes the back ends so.
    const sess = page.locator('#pl-sess-stream');
    const turns = sess.locator('.pl-back-turn:not(.pl-nothing)');
    await expect(turns).toHaveCount(4);
    await expect(sess.locator('.pl-back-turn.pl-nothing')).toHaveCount(1);
    await expect(sess.locator('.pl-back-turn.pl-nothing')).toBeHidden();
    await expect(sess.locator('.pl-back-turn.pl-nothing .tt-brief-k')).toHaveText('你开的会话');
    await expect(sess.locator('.event.user')).toHaveCount(0);
    await expect(turns.locator('.tt-brief-k')).toHaveText(['网关回执', '你的回答', '网关回执', '巡检']);
    await expect(turns.nth(0).locator('.tt-brief-goal')).toContainText('复核金额');
    // Your answer reads as the question and what you answered, not as the
    // gateway's sentence to the Planner about "用户".
    await expect(turns.nth(1).locator('.tt-brief-goal')).toHaveText('「流量差额按哪个口径」→ 按账单');
    // A card with a reply under it says no more; one that was cut off
    // with none (the next turn came) says so.
    await expect(turns.locator('.pl-back-state')).toHaveText(['', '', '没有回答', '']);
    // Folded; opened, the text as the gateway sent it.
    await expect(turns.nth(0).locator('.md')).toBeHidden();
    await turns.nth(0).locator('summary').click();
    await expect(turns.nth(0).locator('.md')).toContainText('<naozhi-receipt>');
    // Its replies, the action blocks as cards; the one that only says it
    // has nothing to say is left out, and so are the tool calls.
    const replies = sess.locator('.event.text');
    await expect(replies).toHaveCount(3);
    await expect(replies.nth(0)).toContainText('复核做完了，两处金额都对上了。');
    await expect(replies.nth(0).locator('.pl-act-note')).toContainText('两处金额已对上，可以出表了');
    await expect(replies.nth(0)).not.toContainText('naozhi-action');
    await expect(replies.nth(2)).toContainText('巡检有一封要回的邮件');
    await expect(sess.getByText('无', { exact: true })).toHaveCount(0);
    await expect(sess.locator('.event.tool_use')).toHaveCount(0);

    // A turn that comes while it is open adds to it: under way, its card
    // says so (the status tells the back has work) until a reply shows.
    status.back = 1;
    back('running');
    events.push(ev('bg-u4', 'user', Date.now(), '<naozhi-receipt>\n' + A + '（更新并分析）汇报：进度 · 表更新到十月\n</naozhi-receipt>', { source: 'receipt' }));
    await expect(turns).toHaveCount(5, { timeout: 10000 });
    await expect(turns.nth(4).locator('.pl-back-state')).toHaveText('处理中…');
    events.push(ev('bg-t4', 'text', Date.now() + 1, '更新并分析那边到十月了。'), ev('bg-r4', 'result', Date.now() + 2, ''));
    await expect(replies).toHaveCount(4);
    await expect(turns.nth(4).locator('.pl-back-state')).toHaveText('');
    // And one that ends on 无 goes once it has: card and all.
    events.push(ev('bg-u5', 'user', Date.now() + 3, '<naozhi-watch>\n{"key":"' + A + '","title":"更新并分析","reply":"又更新了一版"}\n</naozhi-watch>', { source: 'watch' }));
    await expect(turns).toHaveCount(6, { timeout: 10000 });
    await expect(turns.nth(5).locator('.pl-back-state')).toHaveText('处理中…');
    events.push(ev('bg-t5', 'text', Date.now() + 4, '无'), ev('bg-r5', 'result', Date.now() + 5, ''));
    status.back = 0;
    back('ready');
    await expect(turns).toHaveCount(5, { timeout: 10000 });
    await expect(sess.locator('.pl-back-turn.pl-nothing')).toHaveCount(2);
    await expect(sess.getByText('无', { exact: true })).toHaveCount(0);

    // 原始记录 is the record as it is: the gateway's messages, the tool
    // calls and the 无 too. Still nothing to type into.
    await page.locator('#pl-sess-raw').click();
    await expect(sess.locator('.event.user')).toHaveCount(7);
    await expect(sess.locator('.event.tool_use')).toHaveCount(1);
    await expect(sess.locator('.event.text')).toHaveCount(6);
    await expect(sess.locator('.pl-back-turn')).toHaveCount(0);
    await expect(page.locator('#pl-composer')).toBeHidden();

    // Back to the Planner's own conversation: its box is there again.
    await page.locator('.pl-crumb [data-action="planner-close-session"]').click();
    await expect(pane).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(page.locator('#pl-composer')).toBeVisible();
    await expect(input).toHaveAttribute('placeholder', '交代、追问…');
    await expect(input).toBeEnabled();
    // Nothing was sent anywhere by any of it.
    expect(mock.sendCalls).toEqual([]);
    expect(mock.plannerSendCalls).toEqual([]);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('后台动态 names the receipt of a watch turn\'s blocks as a receipt, not as a session of yours', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  // The gateway sends that receipt as a watch turn, so its entry's source
  // is the watch turn's; its text is a receipt's.
  const events = [
    ev('wr-u1', 'user', t(20), '<naozhi-watch>\n{"key":"' + A + '","reply":"表更新好了，要不要顺手把图也换了"}\n</naozhi-watch>', { source: 'watch' }),
    ev('wr-t1', 'text', t(19.9), '图也该换，派一个会话去做。'),
    ev('wr-r1', 'result', t(19.8), ''),
    ev('wr-u2', 'user', t(19), '<naozhi-receipt>\n你上一条回复里有 1 个动作块没有执行，其余的照常执行了：\n- 第 1 块（dispatch「换图」）：这一轮由用户自己开的会话一轮结束触发，只能用 note、notify、front，没有执行\n</naozhi-receipt>', { source: 'watch' }),
    ev('wr-t2', 'text', t(18.9), '改成给你留一句旁注。\n\n' + fence({ type: 'note', key: A, text: '图还是旧的，要换的话说一声', why: '它自己提的' })),
    ev('wr-r2', 'result', t(18.8), ''),
  ];
  const mock = await open(page, { keyEvents: { [BACK]: events }, planner: { ...planner } });
  try {
    await page.locator('#pl-more > summary').click();
    await page.locator('#pl-tools [data-action="planner-back-open"]').click();
    const turns = page.locator('#pl-sess-stream .pl-back-turn:not(.pl-nothing)');
    await expect(turns).toHaveCount(2);
    await expect(turns.locator('.tt-brief-k')).toHaveText(['你开的会话', '被拒的动作']);
    await expect(turns.nth(1).locator('.tt-brief-goal')).toContainText('有 1 个动作块没有执行');
    await expect(page.locator('#pl-sess-stream .event.text').nth(1).locator('.pl-act-note')).toContainText('图还是旧的');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('后台动态 with nothing to show says so: every turn answered 无, or no record yet', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const page = await ctx.newPage();
  const watch = (n, ago) => [
    ev('q-u' + n, 'user', t(ago), '<naozhi-watch>\n{"key":"' + A + '","title":"更新并分析","reply":"第 ' + n + ' 版"}\n</naozhi-watch>', { source: 'watch' }),
    ev('q-t' + n, 'text', t(ago - 0.1), '无'),
    ev('q-r' + n, 'result', t(ago - 0.2), ''),
  ];
  const events = [...watch(1, 30), ...watch(2, 20), ...watch(3, 10)];
  const mock = await open(page, { keyEvents: { [BACK]: events } });
  const openBack = async () => {
    await page.locator('#pl-more > summary').click();
    await page.locator('#pl-tools [data-action="planner-back-open"]').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', BACK);
  };
  try {
    await openBack();
    const sess = page.locator('#pl-sess-stream');
    // Three turns, each answered 无: no card stands with nothing under it,
    // and the pane says what that means and where the turns are.
    await expect(sess.locator('.pl-back-turn')).toHaveCount(3);
    await expect(sess.locator('.pl-back-turn:visible')).toHaveCount(0);
    await expect(sess.locator('.pl-back-quiet')).toContainText('后台这段时间没有要说的');
    await expect(sess.locator('.pl-back-quiet')).toContainText('原始记录');
    // One with something to say takes the line away.
    events.push(ev('q-u4', 'user', Date.now(), '<naozhi-receipt>\n' + B + '（复核金额）汇报：完成\n</naozhi-receipt>', { source: 'receipt' }),
      ev('q-t4', 'text', Date.now() + 1, '复核做完了。'), ev('q-r4', 'result', Date.now() + 2, ''));
    await expect(sess.locator('.pl-back-turn:visible')).toHaveCount(1, { timeout: 10000 });
    await expect(sess.locator('.pl-back-quiet')).toHaveCount(0);
    await page.locator('#pl-sess-raw').click();
    await expect(sess.locator('.event.user')).toHaveCount(4);
    await page.locator('.pl-crumb [data-action="planner-close-session"]').click();

    // No record to read (the back has not been started, a node not
    // upgraded): said of the back, not of a session lost from the list.
    mock.opts.eventsMissing = [BACK];
    await openBack();
    await expect(sess.locator('.pl-empty')).toContainText('后台会话还没有记录');
    await expect(sess.locator('.pl-empty')).not.toContainText('会话列表');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the "⋯" menu stays as it is while the back session works: the status is read every few seconds', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const page = await ctx.newPage();
  const status = { ...planner, back: 1 };
  let reads = 0;
  page.on('request', (r) => { if (r.method() === 'GET' && new URL(r.url()).pathname === '/api/planner') reads++; });
  const mock = await open(page, { planner: status });
  try {
    await expect(page.locator('#pl-status')).toHaveText('后台在处理 1 件');
    await page.locator('#pl-more > summary').click();
    const item = page.locator('#pl-tools [data-action="planner-back-open"]');
    await item.focus();
    await item.evaluate((el) => { window.__item = el; });
    // Several status reads later (one each 3 seconds while the back has
    // work) the button is the node it was and still holds the focus.
    const before = reads;
    await expect.poll(() => reads - before, { timeout: 15000 }).toBeGreaterThanOrEqual(2);
    expect(await page.evaluate(() => window.__item.isConnected && document.activeElement === window.__item)).toBe(true);
    // What the menu says changing is written: the count's own line, and a
    // switch whose request failed goes back to what the status says.
    status.back = 0;
    await expect(page.locator('#pl-status')).toHaveText('');
    expect(await page.evaluate(() => window.__item.isConnected)).toBe(true);
    await page.route('**/api/planner/state', (route) => route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":"boom"}' }));
    await page.locator('#pl-stop').evaluate((el) => el.click());
    await expect(page.locator('#toast')).toContainText('停用失败');
    await expect(page.locator('#pl-stop')).not.toBeChecked();
    await expect(page.locator('#pl-stop')).toBeEnabled();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('后台动态 is not offered with the Planner off, and the header says nothing of a back that is not there', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const page = await ctx.newPage();
  const mock = await startMockServer({ ws: true, planner: { enabled: false, stopped: false, key: PLANNER, alive: false, back: 2 }, inbox: noInbox(), tasks: { tasks: [] } });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-status')).toHaveText('未开启');
    await page.locator('#pl-more > summary').click();
    await expect(page.locator('#pl-tools')).toBeVisible();
    await expect(page.locator('#pl-tools [data-action="planner-back-open"]')).toHaveCount(0);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('phone: scrolled to its end, the panel shows its last row above the tab bar', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const many = Array.from({ length: 40 }, (_, i) => act('m' + i, i + 1, 'ledger', 'iso 第 ' + i + ' 条'));
  const mock = await startMockServer({ ws: true, planner, inbox: noInbox(), tasks: tasks(), fronts: ledger(), frontActivity: { cost: many }, frontSend: {}, plannerEvents: [] });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.locator('#abnav-planner').tap();
    await page.locator('#pl-left-toggle').tap();
    await page.locator('#pl-front .th-row[data-id="cost"] .th-main').tap();
    await page.locator('#pl-thing-more > summary').tap();
    await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
    await page.locator('#pl-tab-act').tap();
    const last = page.locator('#pl-panel-act').getByText('iso 第 39 条');
    await expect(last).toHaveCount(1);
    await page.locator('.pl-panel-body').evaluate((el) => { el.scrollTop = el.scrollHeight; });
    const row = await last.boundingBox();
    expect(row.y + row.height).toBeLessThanOrEqual((await page.locator('.activity-bar').boundingBox()).y);
    await page.screenshot({ path: test.info().outputPath('panel-end.png') });
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
