// E2E: a line of work in the Planner page's middle column (planner RFC
// §15.24 ③, D145 / D146): one thing, one conversation.
//
// A row chosen shows the line's conversation (GET /api/planner/fronts/talk):
// its sessions' milestones merged by time, a line "会话：标题 · 时间" where it
// passes from one session to another, what the Planner told a dispatched
// session as a folded "Planner 交代" card (not your bubble), each turn's
// last reply, a report under the reply it ended, the Planner's side notes.
// The news is asked from one mark, with the gateway's hold, and a reply
// that comes late is placed by its time; the page before comes at the top.
// The input box reads "对「名字」说…" and sends to POST
// /api/planner/fronts/send: what you said shows at once; handed to the
// Planner, a line says so; refused, the words go back into the box. A
// question card answers in place, to the session that asked, and another
// session's message does not lock it. `front:<id>` in a Planner reply is a
// card that jumps to that line. Beside the conversation stands the line's
// panel (未了 / 会话 / 产出); a phone opens it over the page. The header no
// longer has 对话 | 含动态, the box no 发给, a 追问 no 转成单独聊.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openPanel } = require('./planner_left');

const PLANNER = 'planner:main';
const now = Date.now();
const M = 60000;
const iso = (ms) => new Date(ms).toISOString();
const t = (ago) => now - ago * M;
const planner = { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: {} };
const noInbox = () => ({ open: [], closed: [], counts: { open: 0, badge: 0 } });

const A = 'task:costa0000001';
const B = 'task:costb0000002';
const C = 'task:devc00000003';
const GONE = 'task:costz0000009';

const member = (key, title, status, ago, extra) => ({ key, title, live: true, status, task: status === 'waiting' ? 'waiting' : 'doing', last_active: iso(t(ago)), ...extra });
const ev = (uuid, type, time, text, extra) => ({ uuid, type, time, summary: text.slice(0, 80), detail: text, ...extra });
const entry = (key, title, kind, time, event, extra) => ({ key, title, kind, time, event, ...extra });

const BRIEF_A = '更新十月的费用表并分析环比变化。\n\n目标：\n1. 从账单导出十月各项费用\n2. 标出涨幅超过 10% 的项\n\n（网关附注：做完后用 naozhi-report 汇报）';
const REPORT = '核对完了，三项里两项一致。\n\n```naozhi-report\n{"state":"need_user","summary":"流量一项对不上，差 312.40","left":["确认流量差额的口径","把九月的明细补进表里"]}\n```';

// The ledger: 费用跟踪 has two sessions, 某项开发 one, 出差安排 none.
function ledger(writable = true) {
  return {
    writable,
    fronts: [
      { id: 'cost', name: '费用跟踪', state: '十月账单核到一半', next: '复核两处金额', sessions: [B, A], created: iso(t(3000)), updated: iso(t(10)),
        members: [member(B, '复核金额', 'running', 1), member(A, '更新并分析', 'idle', 30)] },
      { id: 'dev', name: '某项开发', sessions: [C], created: iso(t(3000)), updated: iso(t(120)), members: [member(C, '写接口', 'idle', 50)] },
      { id: 'trip', name: '出差安排', sessions: [], created: iso(t(3000)), updated: iso(t(300)), members: [] },
    ],
    items: [
      { id: 'i0000001', text: '复核两处对不上的金额', from: 'report', front: 'cost', source: A, created: iso(t(50)) },
      { id: 'i0000002', text: '问商务十一月的折扣', from: 'planner', front: 'cost', created: iso(t(40)) },
    ],
    loose: [],
  };
}

const session = (id, title, extra) => ({ id, kind: 'session', title, state: 'doing', by: 'health', health: 'idle', at: iso(t(5)), created: iso(t(180)), ...extra });
const tasks = () => ({ tasks: [
  session(A, '更新并分析'),
  session(B, '复核金额', { health: 'active', live: { running: true, activity: 'Read 账单.xlsx', last_active: iso(t(1)) } }),
  session(C, '写接口'),
] });

// The conversation of 费用跟踪 as the gateway gives it: A dispatched, asked
// about and noted; then B dispatched, reporting; then you speaking to B.
function talk() {
  return { cost: { entries: [
    entry(A, '更新并分析', 'brief', t(200), ev('a-b', 'user', t(200), BRIEF_A, { source: 'planner' })),
    entry(A, '更新并分析', 'reply', t(180), ev('a-r1', 'text', t(180), '十月总费用 **48,210**，环比 +6.2%。')),
    entry(A, '更新并分析', 'user', t(170), ev('a-u1', 'user', t(170), '那几台测试机还在吗？')),
    entry(A, '更新并分析', 'reply', t(169), ev('a-r2', 'text', t(169), '还在，三台都算进了计算实例。')),
    entry(A, '更新并分析', 'note', t(168), undefined, { note: { id: 'n1', key: A, time: iso(t(168)), kind: 'planner', text: '这三台上周就说要关。', why: '11-22 的决定' } }),
    entry(B, '复核金额', 'brief', t(60), ev('b-b', 'user', t(60), '复核十月账单里对不上的金额。', { source: 'planner' })),
    entry(B, '复核金额', 'report', t(40), ev('b-r1', 'text', t(40), REPORT), { report: { state: 'need_user', summary: '流量一项对不上，差 312.40', left: ['确认流量差额的口径', '把九月的明细补进表里'] } }),
    entry(B, '复核金额', 'user', t(5), ev('b-u1', 'user', t(5), '先按账单记')),
    entry(B, '复核金额', 'reply', t(3), ev('b-r2', 'text', t(3), '好，按账单记。')),
  ] } };
}

// The session list's rows of the two dispatched sessions: a question card's
// answer goes to a listed session by the session send.
const listed = (key, title) => ({ key, state: 'ready', platform: 'task', purpose: 'task', agent: 'general', cli_name: 'claude', cli_version: '2.1.0', node: 'local', user_label: title, purpose_title: title, last_prompt: title, workspace: '/tmp/ws', project: 'ws', last_active: now - 3 * M, health: { state: 'idle', since: now - 3 * M } });
const sessionsOf = (...list) => ({ sessions: list, stats: { total: list.length, running: 0, ready: list.length, active: list.length, uptime: '1h', backend: 'cc', max_procs: 20, default_workspace: '/tmp', agents: ['general'], projects: [], version: 1 } });

async function open(page, overrides) {
  const mock = await startMockServer({
    ws: true, planner, inbox: noInbox(), tasks: tasks(), fronts: ledger(), frontTalk: talk(), frontSend: {},
    sessions: sessionsOf(listed(A, '更新并分析'), listed(B, '复核金额')),
    plannerEvents: [{ type: 'text', detail: '早上好。', time: t(400), uuid: 'pl-t0' }],
    ...overrides,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  // Listed (a phone's left block is folded over it).
  await expect(page.locator('#pl-front .th-row[data-id="cost"]')).toHaveCount(1);
  return mock;
}

const row = (page, id) => page.locator('#pl-front .th-row[data-id="' + id + '"]');
const pick = (page, id) => row(page, id).locator('.th-main').click();
const stream = (page) => page.locator('#pl-thing-stream');
// What the conversation shows, top to bottom, each as a word.
const shown = (page) => stream(page).evaluate((box) => [...box.children].map((c) => (
  c.matches('.tt-sep') ? 'sep ' + c.querySelector('button').textContent
    : c.matches('.event-time-divider') ? 'time'
      : c.matches('.tt-brief') ? 'brief'
        : c.matches('.gw-note') ? 'note'
          : c.matches('.tt-handed') ? 'handed'
            : c.matches('.event.ask_question') ? 'ask'
              : c.matches('.event.user.pl-pending') ? 'pending'
                : c.matches('.event.user') ? 'you'
                  : c.matches('.event.text') ? 'reply' : c.className)));

test('a line\'s conversation: its sessions\' milestones merged by time, a line where the session changes', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const mock = await open(page);
  try {
    await pick(page, 'cost');
    // The header: the line's name, where it stands → what comes next.
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-thing-where')).toHaveText('十月账单核到一半 → 复核两处金额');
    await expect(page.locator('#pl-events')).toBeHidden();
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    // One read, the latest page, by the line's id.
    expect(mock.frontTalkCalls).toEqual([{ id: 'cost', before: 0, after: null, hold: null, limit: 100 }]);

    // In order of time: each session's run headed by its line, and a time
    // where one session's own entries are far apart.
    expect(await shown(page)).toEqual([
      'sep 更新并分析', 'brief', 'time', 'reply', 'time', 'you', 'reply', 'note',
      'sep 复核金额', 'brief', 'time', 'reply', 'time', 'you', 'reply',
    ]);
    const seps = stream(page).locator('.tt-sep');
    await expect(seps.nth(0)).toContainText('会话：更新并分析');
    await expect(seps.nth(0).locator('.tt-sep-at')).not.toBeEmpty();

    // What the Planner told a session it dispatched is a card folded to
    // its goal, never your bubble; unfolded it is the whole message, the
    // gateway's own note to the session left out.
    const brief = stream(page).locator('.tt-brief').first();
    await expect(brief.locator('.tt-brief-k')).toHaveText('Planner 交代');
    await expect(brief.locator('.tt-brief-goal')).toHaveText('更新十月的费用表并分析环比变化。');
    await expect(brief.locator('.md')).toBeHidden();
    await expect(stream(page).locator('.event.user')).toHaveCount(2);
    await expect(stream(page).locator('.event.user').nth(0)).toContainText('那几台测试机还在吗？');
    await brief.locator('summary').click();
    await expect(brief.locator('.md')).toContainText('标出涨幅超过 10% 的项');
    await expect(brief.locator('.md')).not.toContainText('网关附注');

    // Each turn's last reply in full, rendered as the session's view does.
    await expect(stream(page).locator('.event.text').nth(0).locator('strong')).toHaveText('48,210');
    // A report: the reply before its block, then the report as a card —
    // its state, its conclusion, what is left. The block itself is not shown.
    const report = stream(page).locator('.event.text', { hasText: '核对完了' });
    await expect(report).not.toContainText('naozhi-report');
    await expect(report.locator('.tt-report')).toHaveAttribute('data-state', 'need_user');
    await expect(report.locator('.tt-report-k')).toHaveText('汇报 · 要你决定');
    await expect(report.locator('.tt-report')).toContainText('流量一项对不上，差 312.40');
    await expect(report.locator('.tt-report li')).toHaveText(['确认流量差额的口径', '把九月的明细补进表里']);
    // The Planner's side note, in the note's own style, with what it goes by.
    const note = stream(page).locator('.gw-note');
    await expect(note).toHaveClass(/gw-note-pl/);
    await expect(note.locator('.gw-note-by')).toHaveText('Planner');
    await expect(note.locator('.gw-note-text')).toHaveText('这三台上周就说要关。');
    await expect(note.locator('.gw-note-why')).toContainText('依据');

    // A separator's title opens that session by itself, on its raw record,
    // under the line's name; the line's name there comes back.
    await seps.nth(0).locator('button').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', A);
    await expect(page.locator('#pl-sess-raw')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(row(page, 'cost')).toHaveClass(/\bsel\b/);
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);

    // Another line: its own conversation; one with no session yet says so.
    await pick(page, 'dev');
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
    await expect(stream(page).locator('.pl-empty')).toContainText('还没有记录');
    await pick(page, 'trip');
    await expect(stream(page).locator('.pl-empty')).toHaveText('还没有会话；在下面说一句，Planner 会接着办');
    // Planner 总览 is the Planner's own conversation again.
    await pick(page, '');
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-stream')).toContainText('早上好。');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the news is asked from one mark with the hold and placed by time; the page before comes at the top', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const data = talk();
  // 130 earlier milestones of A: more than the first page holds. B's turn
  // still runs: its last text so far is what the gateway holds for.
  const old = [];
  for (let i = 0; i < 130; i++) old.push(entry(A, '更新并分析', i % 2 ? 'reply' : 'user', t(1000 + 130 - i), ev('old-' + i, i % 2 ? 'text' : 'user', t(1000 + 130 - i), '更早的第 ' + i + ' 句')));
  data.cost.entries = old.concat(data.cost.entries);
  data.cost.hold = t(2);
  const mock = await open(page, { frontTalk: data });
  try {
    await pick(page, 'cost');
    // The first page: the latest hundred, opened at the newest.
    await expect(stream(page).locator('.tt-e')).toHaveCount(100);
    await expect(stream(page).locator('.event.text').last()).toContainText('好，按账单记。');
    await expect(stream(page).locator('.event.text').last()).toBeInViewport();
    await expect(stream(page)).not.toContainText('更早的第 0 句');

    // One mark for the whole line, not a poll per session: the mark and
    // the hold of the last answer go back.
    const mark = t(3);
    await expect.poll(() => mock.frontTalkCalls.filter((c) => c.after !== null).length, { timeout: 10000 }).toBeGreaterThan(0);
    const polls = () => mock.frontTalkCalls.filter((c) => c.after !== null);
    expect(polls()[0]).toEqual({ id: 'cost', before: 0, after: mark, hold: t(2), limit: 100 });
    // The mark's own millisecond is given again: nothing shows twice.
    await expect(stream(page).locator('.tt-e')).toHaveCount(100);

    // News: A says something (after B's last), and a reply of B written
    // before the mark whose turn ended since. The first is appended, with
    // its session's line; the late one stands where its time puts it.
    data.cost.late = [entry(B, '复核金额', 'reply', t(4), ev('b-late', 'text', t(4), '表已经更新（晚到的回复）。'))];
    data.cost.entries.push(entry(A, '更新并分析', 'reply', now + 1000, ev('a-new', 'text', now + 1000, '测试机月底前关掉。')));
    await expect(stream(page).locator('.event.text', { hasText: '测试机月底前关掉。' })).toBeVisible({ timeout: 10000 });
    const tail = (await shown(page)).slice(-6);
    expect(tail).toEqual(['time', 'you', 'reply', 'reply', 'sep 更新并分析', 'reply']);
    const texts = await stream(page).locator('.event.text').allTextContents();
    expect(texts.slice(-3).map((x) => x.trim())).toEqual(['表已经更新（晚到的回复）。', '好，按账单记。', '测试机月底前关掉。']);
    await expect(stream(page).locator('.tt-e')).toHaveCount(102);

    // Scrolled to its top, the page before comes above, the reader kept on
    // what they were reading; then nothing more is asked.
    const pane = page.locator('#pl-thing-events');
    const first = stream(page).locator('.tt-e').first();
    const was = await first.textContent();
    await pane.evaluate((el) => { el.scrollTop = 0; });
    await expect(stream(page).locator('.tt-e')).toHaveCount(141, { timeout: 10000 });
    await expect(stream(page)).toContainText('更早的第 0 句');
    await expect(stream(page).locator('.tt-e', { hasText: was }).first()).toBeInViewport();
    const olders = mock.frontTalkCalls.filter((c) => c.before > 0);
    expect(olders).toHaveLength(1);
    // One session all the way: its line stands once, at the very top.
    expect((await shown(page))[0]).toBe('sep 更新并分析');

    // Under a session opened by itself the line is not polled; back, it is
    // asked at once.
    await stream(page).locator('.tt-sep button').last().click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await page.waitForTimeout(3500);
    const n = polls().length;
    await page.waitForTimeout(3500);
    expect(polls().length).toBe(n);
    await page.locator('#pl-sess-thing').click();
    await expect.poll(() => polls().length).toBeGreaterThan(n);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('what you say to a line: sent to its session, handed to the Planner, refused', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const send = {};
  const mock = await open(page, { frontSend: send });
  try {
    await pick(page, 'cost');
    const input = page.locator('#pl-input');
    // The box speaks to the line: no "发给", no "→ 会话".
    await expect(input).toHaveAttribute('placeholder', '对「费用跟踪」说…');
    await expect(page.locator('#pl-composer select')).toHaveCount(0);
    await expect(page.locator('#pl-target')).toBeHidden();
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);

    // Sent: your bubble at once, the gateway picking the session; then the
    // record's own entry takes its place, under that session's line.
    // The first send is held at the gateway until released.
    let release;
    let held = false;
    await page.route('**/api/planner/fronts/send', async (route) => {
      if (!held) { held = true; await new Promise((r) => { release = r; }); }
      await route.continue();
    });
    await input.fill('月底前把那三台测试机关掉');
    await input.press('Enter');
    await expect(stream(page).locator('.pl-pending .event-content')).toHaveText('月底前把那三台测试机关掉');
    await expect(input).toHaveValue('');
    await expect(page.locator('#pl-target-note')).toHaveText('发送中…');
    release();
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0, { timeout: 10000 });
    await expect(stream(page).locator('.event.user .event-content').last()).toHaveText('月底前把那三台测试机关掉');
    await expect(stream(page).locator('.tt-e')).toHaveCount(10);
    expect(mock.frontSendCalls).toEqual([{ id: 'cost', text: '月底前把那三台测试机关掉' }]);
    // Not to a session by key, and not to the Planner.
    expect(mock.sendCalls).toEqual([]);
    expect(mock.plannerSendCalls).toEqual([]);

    // Refused: the bubble goes, the words are back in the box, with why.
    send.fail = { status: 409, error: 'Planner 已停用，这件事暂时没有人接' };
    await input.fill('这句发不出去');
    await input.press('Enter');
    await expect(page.locator('#toast')).toHaveText('没有发出：Planner 已停用，这件事暂时没有人接');
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0);
    await expect(input).toHaveValue('这句发不出去');
    await expect(stream(page).locator('.tt-e')).toHaveCount(10);

    // Handed to the Planner (no session of the line could take it): your
    // bubble stays, and a line says where it went, with the way there.
    delete send.fail;
    send.route = 'handed';
    await input.fill('再核一遍九月的');
    await input.press('Enter');
    const handed = stream(page).locator('.tt-handed');
    await expect(handed.locator('.event.user .event-content')).toHaveText('再核一遍九月的');
    await expect(handed.locator('.tt-sys')).toContainText('这件事没有能接着聊的会话，已交给 Planner 续派');
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0);
    expect(mock.frontSendCalls.at(-1)).toEqual({ id: 'cost', text: '再核一遍九月的' });
    expect(mock.plannerSendCalls).toEqual([]);
    // Another line and back: the page still has it, where it was said.
    await pick(page, 'dev');
    await expect(stream(page).locator('.tt-handed')).toHaveCount(0);
    await pick(page, 'cost');
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('再核一遍九月的');
    expect((await shown(page)).at(-1)).toBe('handed');
    // Its link is the Planner's own conversation.
    await stream(page).locator('.tt-handed .tt-sys button').click();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(input).toHaveAttribute('placeholder', '交代、追问…');

    // A line with no session yet: the same box, the same way.
    await pick(page, 'trip');
    await expect(input).toHaveAttribute('placeholder', '对「出差安排」说…');
    await input.fill('订下周三的票');
    await input.press('Enter');
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('订下周三的票');
    await expect(stream(page).locator('.pl-empty')).toHaveCount(0);
    expect(mock.frontSendCalls.at(-1)).toEqual({ id: 'trip', text: '订下周三的票' });
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

const question = (tuid, q) => ({ tool_use_id: tuid, items: [{ header: '口径', question: q, multi_select: false, options: [{ label: '按账单', description: '以账单为准' }, { label: '按台账', description: '以台账为准' }] }] });
const askEntry = (key, title, tuid, time, q) => entry(key, title, 'ask', time, { uuid: 'q-' + tuid, type: 'ask_question', time, summary: 'AskUserQuestion', ask_question: question(tuid, q) });

test('a question card belongs to its session: another session\'s message does not lock it, its answer goes to that session', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const data = talk();
  const fronts = ledger();
  // A third session, put away: not in the session list.
  fronts.fronts[0].members.push(member(GONE, '导出明细', 'idle', 600, { live: false, reopen: true, task: 'done' }));
  data.cost.entries.push(
    // A asked before you spoke to B, and has said nothing since.
    askEntry(A, '更新并分析', 'toolu_a', t(30), '差额按哪边记？'),
    // B asked, and you answered it there: its card is answered.
    askEntry(B, '复核金额', 'toolu_b', t(20), '九月的要不要一起核？'),
    // The session put away asked long ago and was never answered.
    askEntry(GONE, '导出明细', 'toolu_z', t(600), '导出成哪种格式？'),
  );
  const mock = await open(page, { frontTalk: data, fronts });
  try {
    await pick(page, 'cost');
    const card = (tuid) => stream(page).locator('.event.ask_question[data-tool-use-id="' + tuid + '"]');
    await expect(card('toolu_a')).toBeVisible();
    // B's card: your later message in B answered it, and it says what.
    await expect(card('toolu_b')).toHaveClass(/ask-done/);
    await expect(card('toolu_b').locator('.ask-status')).toContainText('先按账单记');
    // A's card: B's messages after it are not an answer to it.
    await expect(card('toolu_a')).not.toHaveClass(/ask-done/);
    await expect(card('toolu_a').locator('.ask-opt').first()).toBeEnabled();
    await expect(card('toolu_z')).not.toHaveClass(/ask-done/);

    // A message arriving in B while the card is on screen leaves it open.
    data.cost.entries.push(entry(B, '复核金额', 'user', now + 500, ev('b-u9', 'user', now + 500, '九月的也核')));
    await expect(stream(page).locator('.event.user', { hasText: '九月的也核' })).toBeVisible({ timeout: 10000 });
    await expect(card('toolu_a')).not.toHaveClass(/ask-done/);
    await expect(card('toolu_a').locator('.ask-opt').first()).toBeEnabled();

    // Answered in place: to A, the session that asked, as a session send.
    await card('toolu_a').locator('.ask-opt', { hasText: '按账单' }).click();
    await card('toolu_a').locator('.ask-submit').click();
    await expect(card('toolu_a')).toHaveClass(/ask-done/);
    await expect(card('toolu_a').locator('.ask-status')).toContainText('按账单');
    await expect.poll(() => mock.sendCalls.map((b) => JSON.parse(b))).toEqual([{ key: A, text: '口径: 按账单.' }]);
    expect(mock.frontSendCalls).toEqual([]);

    // The card of a session put away goes the line's way, by its key: the
    // gateway reopens it first (a session send would start a new one).
    await card('toolu_z').locator('.ask-opt', { hasText: '按台账' }).click();
    await card('toolu_z').locator('.ask-submit').click();
    await expect.poll(() => mock.frontSendCalls).toEqual([{ key: GONE, text: '口径: 按台账.' }]);
    expect(mock.sendCalls).toHaveLength(1);

    // A card still open locks once its own session gets a message.
    data.cost.entries.push(askEntry(A, '更新并分析', 'toolu_a2', now + 2000, '折扣延续吗？'));
    await expect(card('toolu_a2')).toBeVisible({ timeout: 10000 });
    await expect(card('toolu_a2')).not.toHaveClass(/ask-done/);
    data.cost.entries.push(entry(A, '更新并分析', 'user', now + 3000, ev('a-u9', 'user', now + 3000, '延续，照旧')));
    await expect(card('toolu_a2')).toHaveClass(/ask-done/, { timeout: 10000 });
    await expect(card('toolu_a2').locator('.ask-status')).toContainText('延续，照旧');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('front:<id> in a Planner reply is a card that jumps to that line; from the drawer it goes to the page', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const mock = await open(page, { plannerEvents: [
    { type: 'user', detail: '<naozhi-snapshot at="x">\n</naozhi-snapshot>\n\n继续费用那件事', time: t(30), uuid: 'fc-u1' },
    { type: 'text', detail: '费用那件事在 `front:cost` 这条线上，复核金额的会话还在跑；`front:cost` 里接着说就行。另一件 `front:gone-line` 上周结束了。', time: t(29), uuid: 'fc-t1' },
    { type: 'result', time: t(28), uuid: 'fc-r1' },
    // What you said in a line with no session to take it, as the Planner got it.
    { type: 'user', detail: '<naozhi-front-ref>{"id":"trip","name":"出差安排"}</naozhi-front-ref>\n<naozhi-snapshot at="x">\n</naozhi-snapshot>\n\n订下周三的票', time: t(20), uuid: 'fc-u2' },
    { type: 'text', detail: '好，我派一个会话去订。', time: t(19), uuid: 'fc-t2' },
    { type: 'result', time: t(18), uuid: 'fc-r2' },
  ] });
  try {
    const reply = page.locator('#pl-stream .event.text').first();
    // The text reads by the line's name, not its id; one card per line.
    await expect(reply).toContainText('费用那件事在 「费用跟踪」 这条线上');
    await expect(reply).not.toContainText('front:cost');
    const cards = reply.locator('.pl-fcard');
    await expect(cards).toHaveCount(2);
    await expect(cards.nth(0).locator('.pl-scard-name')).toHaveText('费用跟踪');
    await expect(cards.nth(0)).toContainText('跳到这件事的对话');
    // A line the ledger does not list has nowhere to go.
    await expect(cards.nth(1)).toBeDisabled();
    await expect(cards.nth(1)).toContainText('已结束');

    // Your message handed over from a line names the line, as its card;
    // neither the block nor the snapshot shows.
    const mine = page.locator('#pl-stream .event.user').nth(1);
    await expect(mine).toContainText('订下周三的票');
    await expect(mine).not.toContainText('naozhi-');
    await expect(mine.locator('.pl-handoff-l')).toHaveText('在这件事里说的');
    await expect(mine.locator('.pl-fcard .pl-scard-name')).toHaveText('出差安排');

    // The card jumps to the line's conversation.
    await cards.nth(0).click();
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    await expect(row(page, 'cost')).toHaveClass(/\bsel\b/);

    // In the Alt+P drawer (the Planner's own conversation, nothing else)
    // the card leaves for the page, on that line.
    await page.click('#abnav-chat');
    await page.keyboard.press('Alt+KeyP');
    const drawer = page.locator('#planner-drawer');
    await expect(drawer.locator('#pl-stream .pl-fcard').first()).toBeVisible();
    await expect(drawer.locator('#pl-thing')).toBeHidden();
    await drawer.locator('#pl-stream .event.user .pl-fcard').click();
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
    await expect(drawer).toBeHidden();
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(row(page, 'trip')).toHaveClass(/\bsel\b/);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

const file = (key, path, ago) => ({ key, type: 'file', path, root: 'session:' + key, time: iso(t(ago)) });

test('the panel: three tabs beside the conversation; 产出 is the line\'s sessions\' outputs, previewed in the workbench', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.route('**/api/projects/file?*', (route) => route.fulfill({ contentType: 'application/json', body: JSON.stringify({ content: '# 十月账单复核', size: 20, mime: 'text/markdown' }) }));
  const outputs = [
    file(B, 'reports/十月账单复核.md', 4), file(A, 'reports/十月费用分析.md', 170),
    { key: A, type: 'pr', url: 'https://github.com/example/billing-tools/pull/12', time: iso(t(168)) },
    file(C, 'api/handler.go', 50),
  ];
  const mock = await open(page, { outputs });
  try {
    // Planner 总览 has no panel.
    const panel = page.locator('#pl-panel');
    await expect(panel).toBeHidden();
    await pick(page, 'cost');
    // A window this wide opens it with the line, on 未了; narrow, right of
    // the conversation.
    await expect(panel).toBeVisible();
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'true');
    const box = await panel.boundingBox();
    const mid = await page.locator('#pl-center').boundingBox();
    expect(Math.round(box.width)).toBe(300);
    expect(box.x).toBeGreaterThanOrEqual(mid.x + mid.width - 1);
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了2', '会话2', '产出3']);
    await expect(page.locator('#pl-tab-items')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#pl-panel-items .fr-item-t')).toHaveText(['复核两处对不上的金额', '问商务十一月的折扣']);
    await expect(page.locator('#pl-panel-items .fr-add input')).toBeVisible();
    await expect(page.locator('#pl-panel-sess')).toBeHidden();

    // 会话: the line's sessions with what each is doing.
    await openPanel(page, 'sess');
    await expect(page.locator('#pl-panel-sess .th-member-t')).toHaveText(['复核金额', '更新并分析']);
    await expect(page.locator('#pl-panel-sess .th-member-w')).toHaveText(['在跑', '空闲']);
    await expect(page.locator('#pl-panel-items')).toBeHidden();

    // 产出: this line's sessions' only, newest first, each naming its
    // session; a PR is a link.
    await openPanel(page, 'out');
    const rows = page.locator('#pl-panel-out .files-row');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toContainText('十月账单复核.md');
    await expect(rows.nth(0).locator('.files-meta')).toContainText('复核金额');
    await expect(rows.nth(1).locator('.files-meta')).toContainText('更新并分析');
    await expect(rows.nth(2)).toHaveAttribute('href', 'https://github.com/example/billing-tools/pull/12');
    await expect(page.locator('#pl-panel-out')).not.toContainText('handler.go');
    // Read from the library's list, not once per session.
    expect(mock.outputsCalls.filter((k) => k === '').length).toBeGreaterThan(0);
    expect(mock.outputsCalls.filter((k) => k === A || k === B)).toEqual([]);

    // A file previews in the workbench, which only previews: it takes the
    // panel's place on a window not wide enough for both, and gives it back.
    const drawer = page.locator('#fv-drawer');
    await expect(drawer).not.toHaveClass(/fv-open/);
    await rows.nth(0).click();
    await expect(drawer).toHaveClass(/fv-open/);
    await expect(page.locator('#fv-body')).toContainText('十月账单复核');
    await expect(panel).toBeHidden();
    await page.keyboard.press('Escape');
    await expect(drawer).not.toHaveClass(/fv-open/);
    await expect(panel).toBeVisible();
    await expect(page.locator('#pl-tab-out')).toHaveAttribute('aria-selected', 'true');

    // Another line: its own; the tab chosen stays.
    await pick(page, 'dev');
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了', '会话1', '产出1']);
    await expect(rows).toHaveCount(1);
    await expect(rows).toContainText('handler.go');
    await pick(page, 'trip');
    await expect(page.locator('#pl-panel-out .pl-none')).toContainText('还没有产出');

    // Closed from the header (or its own ×), it stays closed for the next
    // line and through a reload: this device's choice.
    await page.locator('#pl-panel-b').click();
    await expect(panel).toBeHidden();
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'false');
    await pick(page, 'cost');
    await expect(panel).toBeHidden();
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await pick(page, 'cost');
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(panel).toBeHidden();
    await page.locator('#pl-panel-b').click();
    await expect(panel).toBeVisible();
    await panel.locator('.btn-close').click();
    await expect(panel).toBeHidden();
    // Planner 总览 again: none, whatever was chosen.
    await page.locator('#pl-panel-b').click();
    await pick(page, '');
    await expect(panel).toBeHidden();
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a window narrower than 1280 starts with the panel closed', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1200, height: 800 } });
  const page = await ctx.newPage();
  const mock = await open(page);
  try {
    await pick(page, 'cost');
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-panel')).toBeHidden();
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'false');
    await page.locator('#pl-panel-b').click();
    await expect(page.locator('#pl-panel')).toBeVisible();
    await expect(page.locator('#pl-input')).toBeInViewport();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('停止 in the header stops the session that runs; 结束 in "⋯" ends the line and goes back to the Planner', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const fronts = ledger();
  const mock = await open(page, { fronts });
  try {
    // No session of 某项开发 runs: no 停止. One of 费用跟踪 does.
    await pick(page, 'dev');
    await expect(page.locator('#pl-thing-stop')).toBeHidden();
    await pick(page, 'cost');
    const stop = page.locator('#pl-thing-stop');
    await expect(stop).toBeVisible();
    await expect(stop).toHaveAttribute('title', '停止「复核金额」正在做的事');
    // The box sends all the same while it runs.
    await expect(page.locator('#pl-input')).toBeEnabled();
    fronts.fronts[0].members[0].status = 'idle';
    await stop.click();
    await expect.poll(() => mock.taskStopCalls).toEqual([{ id: B }]);
    await expect(stop).toBeHidden();

    // The "⋯" menu: 结束 takes the line off the ledger; nothing is left to
    // speak to, so the Planner's conversation shows.
    await page.locator('#pl-thing-more > summary').click();
    await expect(page.locator('#pl-thing-tools .pl-link:visible')).toHaveText(['结束这件事', '回到 Planner 总览']);
    await page.locator('#pl-thing-tools [data-action="front-close"]').click();
    await expect.poll(() => mock.frontsCalls).toEqual([{ id: 'cost', close: true }]);
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(row(page, 'cost')).toHaveCount(0);
    await expect(row(page, '')).toHaveClass(/\bsel\b/);
    await expect(page.locator('#pl-input')).toHaveAttribute('placeholder', '交代、追问…');

    // A line that ends (the Planner closed it) while one of its sessions is
    // being read over it leaves that session open; closed, there is no
    // line to go back to.
    await pick(page, 'dev');
    await openPanel(page, 'sess');
    await page.locator('#pl-panel-sess .th-member-t').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', C);
    fronts.fronts = fronts.fronts.filter((f) => f.id !== 'dev');
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-end1' } });
    await expect(row(page, 'dev')).toHaveCount(0, { timeout: 10000 });
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', C);
    await page.click('#pl-sess .pl-crumb [data-action="planner-close-session"]');
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('phone: a line takes the screen under the folded left row; its panel opens over the page from "⋯"; back goes one step', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const mock = await open(page);
  try {
    const toggle = page.locator('#pl-left-toggle');
    await expect(toggle).toHaveText('要你处理 0 · 事 3');
    await toggle.tap();
    await pick(page, 'cost');
    // The block folds onto the line: its name, its conversation, the box.
    await expect(page.locator('#planner-main')).not.toHaveClass(/pl-left-open/);
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    await expect(page.locator('#pl-input')).toBeInViewport();
    await expect(page.locator('#pl-input')).toHaveAttribute('placeholder', '对「费用跟踪」说…');
    // Nothing runs off the screen's side.
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    // No panel beside it, and no button for one: it is in "⋯".
    const panel = page.locator('#pl-panel');
    await expect(panel).toBeHidden();
    await expect(page.locator('#pl-panel-b')).toBeHidden();
    await page.locator('#pl-thing-more > summary').tap();
    await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
    await expect(panel).toBeVisible();
    const box = await panel.boundingBox();
    expect(Math.round(box.width)).toBe(390);
    expect(box.x).toBe(0);
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了2', '会话2', '产出']);
    for (const tab of await page.locator('#pl-panel .pl-panel-tab').all()) expect((await tab.boundingBox()).height).toBeGreaterThanOrEqual(44);
    // A session opened from it shows, the panel out of its way, on its raw
    // record under the line's name.
    await page.locator('#pl-tab-sess').tap();
    await page.locator('#pl-panel-sess .th-member-t').first().tap();
    await expect(panel).toBeHidden();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', B);
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用跟踪');
    // The system back: from the session to the line, from the line to the
    // Planner's conversation, never out of the dashboard.
    await page.goBack();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    await page.goBack();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
    // The panel's own × closes it; opened again it starts closed for a line.
    await toggle.tap();
    await pick(page, 'cost');
    await expect(panel).toBeHidden();
    await page.locator('#pl-thing-more > summary').tap();
    await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
    await panel.locator('.btn-close').tap();
    await expect(panel).toBeHidden();
    await expect(page.locator('#pl-thing')).toBeVisible();
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('gone with 单独聊: no 发给 in the box, no 转成单独聊 on a 追问; an old line of one is not shown', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 860 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const LONG = '修复批次还在跑，' + '其中三个 PR 在等 CI，两个在等评审。'.repeat(30);
  const scratch = 'dashboard:scratch:2026-01-01-130000-9:myproject';
  const OLD = 'dashboard:direct:2026-11-20-090000-1:general';
  const mock = await open(page, {
    plannerEvents: [
      { type: 'user', detail: '<naozhi-snapshot at="x">\n</naozhi-snapshot>\n\n现在都在干什么？', time: t(120), uuid: 'as-u1' },
      { type: 'text', detail: LONG, time: t(119), uuid: 'as-t1' },
      { type: 'result', time: t(118), uuid: 'as-r1' },
      // The line a 单独聊 left before v0.11.
      { type: 'system', summary: '💬 ' + OLD + ' 你开了单独聊：比特币行情', time: t(100), uuid: 'as-s1' },
    ],
    keyEvents: { [scratch]: [
      { type: 'user', detail: '为什么这么慢？', time: now + 600000, uuid: 'sx-u1' },
      { type: 'text', detail: '在等 CI。', time: now + 601000, uuid: 'sx-t1' },
    ] },
  });
  try {
    // The box sends to what the middle column shows: nothing to pick.
    await expect(page.locator('#pl-composer select, #pl-to, #pl-to-wrap')).toHaveCount(0);
    await expect(page.locator('#pl-center [data-layer]')).toHaveCount(0);
    // The old line is neither a row of the timeline nor an entry of a 动态.
    await expect(page.locator('#pl-stream')).not.toContainText('单独聊');
    await expect(page.locator('#pl-stream .pl-dyn')).toHaveCount(0);

    // ↗ 追问 on a Planner reply is still there, an ordinary aside: once it
    // answered it saves as an ordinary session, as any 追问 does.
    const reply = page.locator('#pl-stream .event.text').first();
    await reply.hover();
    await reply.locator('.event-ask-btn').click();
    await expect.poll(() => mock.scratchOpenCalls.map((b) => b.source_key)).toEqual([PLANNER]);
    const drawer = page.locator('#aside-drawer');
    await expect(drawer).toHaveClass(/visible/);
    await expect(page.locator('#ad-aside')).toHaveCount(0);
    await expect(drawer).not.toContainText('单独聊');
    await page.fill('#ad-input', '为什么这么慢？');
    await page.press('#ad-input', 'Enter');
    await expect(page.locator('#ad-save')).toBeVisible();
    await page.locator('#ad-save').click();
    await expect.poll(() => mock.scratchPromoteCalls).toEqual(['scr-0001']);
    await expect(drawer).not.toHaveClass(/visible/);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
