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

// Every message sent names itself, for the gateway to say if it fails later.
const SEND_ID = expect.stringMatching(/^s[0-9a-f]{32}$/);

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
    expect(mock.frontSendCalls).toEqual([{ id: 'cost', text: '月底前把那三台测试机关掉', send_id: SEND_ID }]);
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
    // bubble stays, and a line says where it went, with the way there. The
    // gateway keeps the words with the line: they come with its news, in
    // place of the stand-in bubble.
    delete send.fail;
    send.route = 'handed';
    await input.fill('再核一遍九月的');
    await input.press('Enter');
    const handed = stream(page).locator('.tt-handed');
    await expect(handed.locator('.event.user .event-content')).toHaveText('再核一遍九月的');
    await expect(handed.locator('.tt-sys')).toContainText('这件事没有能接着聊的会话，这句话已交给 Planner 续派');
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0);
    await expect(handed).toHaveCount(1);
    expect(mock.frontSendCalls.at(-1)).toEqual({ id: 'cost', text: '再核一遍九月的', send_id: SEND_ID });
    expect(mock.plannerSendCalls).toEqual([]);
    // Another line and back: it is there, where it was said.
    await pick(page, 'dev');
    await expect(stream(page).locator('.tt-handed')).toHaveCount(0);
    await pick(page, 'cost');
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('再核一遍九月的');
    expect((await shown(page)).at(-1)).toBe('handed');
    // And after the page is loaded anew: nothing of it was the page's own
    // to remember.
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await pick(page, 'cost');
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('再核一遍九月的');
    await expect(stream(page).locator('.tt-handed .tt-sys')).toContainText('这句话已交给 Planner 续派');
    expect((await shown(page)).at(-1)).toBe('handed');
    await expect(stream(page).locator('.tt-e')).toHaveCount(11);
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
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0);
    await expect(stream(page).locator('.pl-empty')).toHaveCount(0);
    expect(mock.frontSendCalls.at(-1)).toEqual({ id: 'trip', text: '订下周三的票', send_id: SEND_ID });
    // Loaded anew, the line with no session shows what was said to it,
    // not "还没有会话".
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await pick(page, 'trip');
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('订下周三的票');
    await expect(stream(page).locator('.pl-empty')).toHaveCount(0);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a message whose first read comes with the whole page shows once: the stand-in bubble does not stay beside it', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const mock = await open(page, { frontSend: { route: 'handed' } });
  try {
    // The line's first read fails: nothing to ask the news from, so what
    // follows the send is a read of the whole conversation.
    let fail = true;
    await page.route('**/api/planner/fronts/talk*', (route) => (fail ? route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":"boom"}' }) : route.continue()));
    page.on('request', (r) => { if (r.url().includes('/api/planner/fronts/send')) fail = false; });
    await pick(page, 'cost');
    await expect(stream(page).locator('.pl-stream-fail')).toHaveText('读不到这件事的对话，稍后自动重试');
    const input = page.locator('#pl-input');
    await input.fill('九月的也一起核一遍');
    await input.press('Enter');
    // The record's own entry, and no second copy of the words.
    await expect(stream(page).locator('.tt-handed .event.user .event-content')).toHaveText('九月的也一起核一遍');
    await expect(stream(page).locator('.tt-e')).toHaveCount(10);
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0);
    await expect(stream(page).getByText('九月的也一起核一遍', { exact: true })).toHaveCount(1);
    expect(mock.frontSendCalls).toEqual([{ id: 'cost', text: '九月的也一起核一遍', send_id: SEND_ID }]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the same words said twice: the first, already shown, is not taken for the second when the line is read again', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const data = talk();
  const fronts = ledger();
  const tk = tasks();
  const mock = await open(page, { frontTalk: data, fronts, tasks: tk });
  try {
    await pick(page, 'cost');
    const input = page.locator('#pl-input');
    await input.fill('继续');
    await input.press('Enter');
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0, { timeout: 10000 });
    await expect(stream(page).locator('.event.user .event-content').last()).toHaveText('继续');
    await expect(stream(page).locator('.tt-e')).toHaveCount(10);

    // Said again, the gateway slow to take it; meanwhile a session joins
    // the line, and the whole conversation is read again.
    let release;
    await page.route('**/api/planner/fronts/send', async (route) => {
      await new Promise((r) => { release = r; });
      await route.continue();
    });
    await input.fill('继续');
    await input.press('Enter');
    await expect(stream(page).locator('.pl-pending .event-content')).toHaveText('继续');
    fronts.fronts[0].members.push(member(C, '写接口', 'idle', 50));
    fronts.fronts[0].sessions.push(C);
    data.cost.entries.push(entry(C, '写接口', 'reply', t(50), ev('c-r1', 'text', t(50), '接口写完了，等联调。')));
    tk.tasks[2].health = 'active';
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: C, state: 'running' });
    await expect(stream(page).locator('.event.text', { hasText: '接口写完了' })).toBeVisible({ timeout: 15000 });
    // The second is still on its way, and shows as such.
    await expect(stream(page).locator('.pl-pending .event-content')).toHaveText('继续');
    await expect(stream(page).locator('.event.user:not(.pl-pending)', { hasText: '继续' })).toHaveCount(1);

    release();
    await expect(stream(page).locator('.pl-pending')).toHaveCount(0, { timeout: 10000 });
    await expect(stream(page).locator('.event.user', { hasText: '继续' })).toHaveCount(2);
    expect(mock.frontSendCalls).toEqual([{ id: 'cost', text: '继续', send_id: SEND_ID }, { id: 'cost', text: '继续', send_id: SEND_ID }]);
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
    await expect.poll(() => mock.sendCalls.map((b) => JSON.parse(b))).toEqual([{ key: A, text: '口径: 按账单.', send_id: SEND_ID }]);
    expect(mock.frontSendCalls).toEqual([]);

    // The card of a session put away goes the line's way, by its key: the
    // gateway reopens it first (a session send would start a new one).
    await card('toolu_z').locator('.ask-opt', { hasText: '按台账' }).click();
    await card('toolu_z').locator('.ask-submit').click();
    await expect.poll(() => mock.frontSendCalls).toEqual([{ key: GONE, text: '口径: 按台账.', send_id: SEND_ID }]);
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
  const fronts = ledger();
  const mock = await open(page, { fronts, plannerEvents: [
    { type: 'user', detail: '<naozhi-snapshot at="x">\n</naozhi-snapshot>\n\n继续费用那件事', time: t(30), uuid: 'fc-u1' },
    { type: 'text', detail: '费用那件事在 `front:cost` 这条线上，复核金额的会话还在跑；`front:cost` 里接着说就行。另一件 `front:gone-line` 上周结束了，报销我新开了 `front:claim`。', time: t(29), uuid: 'fc-t1' },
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
    await expect(cards).toHaveCount(3);
    await expect(cards.nth(0).locator('.pl-scard-name')).toHaveText('费用跟踪');
    await expect(cards.nth(0)).toContainText('跳到这件事的对话');
    // A line the ledger as last read does not list is not said to be over:
    // it may have been made since (the Planner names a line in the reply
    // that makes it). Its card opens, reading the ledger again first.
    for (const i of [1, 2]) {
      await expect(cards.nth(i)).toBeEnabled();
      await expect(cards.nth(i)).toContainText('打开这件事');
      await expect(cards.nth(i)).not.toContainText('已结束');
    }
    // One that did end: the ledger read again still has none, and says so.
    const reads = [];
    page.on('request', (r) => { if (r.method() === 'GET' && new URL(r.url()).pathname === '/api/planner/fronts') reads.push(r.url()); });
    await cards.nth(1).click();
    await expect(page.locator('#toast')).toHaveText('这件事已经结束，或不在台账里');
    expect(reads.length).toBe(1);
    await expect(page.locator('#pl-thing')).toBeHidden();
    // One made since the page read the ledger: the click finds it, and
    // opens its conversation; its card then reads by its name.
    fronts.fronts.push({ id: 'claim', name: '报销', sessions: [], created: iso(t(1)), updated: iso(t(1)), members: [] });
    await cards.nth(2).click();
    await expect(page.locator('#pl-thing-name')).toHaveText('报销');
    await expect(row(page, 'claim')).toHaveClass(/\bsel\b/);
    await page.locator('#pl-thing-more > summary').click();
    await page.locator('#pl-thing-tools [data-action="thing-open"][data-id=""]').click();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(cards.nth(2).locator('.pl-scard-name')).toHaveText('报销');
    await expect(cards.nth(2)).toContainText('跳到这件事的对话');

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

test('the panel: its tabs beside the conversation; 产出 is the line\'s sessions\' outputs, previewed in the workbench', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.route('**/api/projects/file?*', (route) => route.fulfill({ contentType: 'application/json', body: JSON.stringify({ content: '# 十月账单复核', size: 20, mime: 'text/markdown' }) }));
  // The library's list holds every session's, newest first.
  const outputs = [
    file(B, 'reports/十月账单复核.md', 4), file(C, 'api/handler.go', 50), file(A, 'reports/十月费用分析.md', 170),
    { key: A, type: 'pr', url: 'https://github.com/example/billing-tools/pull/12', time: iso(t(175)) },
  ];
  // A title of some length, as a dispatched session's often is.
  const LONG_TITLE = '按部门汇总并出图表（第二轮，换了口径）';
  const fronts = ledger();
  fronts.fronts[0].members[0].title = LONG_TITLE;
  const mock = await open(page, { outputs, fronts, sessions: sessionsOf(listed(A, '更新并分析'), listed(B, LONG_TITLE)) });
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
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了2', '会话2', '产出3', '活动']);
    await expect(page.locator('#pl-tab-items')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#pl-panel-items .fr-item-t')).toHaveText(['复核两处对不上的金额', '问商务十一月的折扣']);
    await expect(page.locator('#pl-panel-items .fr-add input')).toBeVisible();
    await expect(page.locator('#pl-panel-sess')).toBeHidden();

    // 会话: the line's sessions with what each is doing.
    await openPanel(page, 'sess');
    await expect(page.locator('#pl-panel-sess .th-member-t')).toHaveText([LONG_TITLE, '更新并分析']);
    await expect(page.locator('#pl-panel-sess .th-member-w')).toHaveText(['在跑', '空闲']);
    await expect(page.locator('#pl-panel-items')).toBeHidden();

    // 产出: this line's sessions' only, newest first, each naming its
    // session; a PR is a link.
    await openPanel(page, 'out');
    const rows = page.locator('#pl-panel-out .files-row');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toContainText('十月账单复核.md');
    await expect(rows.nth(0).locator('.files-meta')).toContainText(LONG_TITLE);
    await expect(rows.nth(1).locator('.files-meta')).toContainText('更新并分析');
    await expect(rows.nth(2)).toHaveAttribute('href', 'https://github.com/example/billing-tools/pull/12');
    await expect(page.locator('#pl-panel-out')).not.toContainText('handler.go');
    // Each session's own list, not the library's one list of the latest of
    // every session's, which a line's older outputs fall out of.
    expect(mock.outputsCalls.filter((k) => k === '')).toEqual([]);
    expect(mock.outputsCalls).toEqual(expect.arrayContaining([A, B]));
    expect(mock.outputsCalls).not.toContain(C);
    // The session's title, however long, goes under the name: the file's
    // name keeps its room in a column this narrow.
    for (const i of [0, 2]) {
      const name = await rows.nth(i).locator('.files-name').evaluate((el) => ({ w: el.clientWidth, need: el.scrollWidth }));
      expect(name.w).toBeGreaterThanOrEqual(name.need);
    }
    await expect(rows.nth(0).locator('.files-name')).toBeVisible();

    // The tabs are one stop for Tab; the arrows move among them.
    await page.locator('#pl-tab-out').focus();
    await page.keyboard.press('ArrowLeft');
    await expect(page.locator('#pl-tab-sess')).toBeFocused();
    await expect(page.locator('#pl-tab-sess')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#pl-tab-out')).toHaveAttribute('tabindex', '-1');
    await page.keyboard.press('End');
    await expect(page.locator('#pl-tab-act')).toBeFocused();
    await expect(page.locator('#pl-panel-act')).toBeVisible();
    await page.keyboard.press('ArrowLeft');
    await expect(page.locator('#pl-tab-out')).toBeFocused();
    await expect(page.locator('#pl-panel-out')).toBeVisible();

    // A file previews in the workbench: it takes the panel's place on a
    // window not wide enough for both, and gives it back. Its other tabs
    // describe the session whose output it is, as the panel's row says.
    const drawer = page.locator('#fv-drawer');
    await expect(drawer).not.toHaveClass(/fv-open/);
    await rows.nth(0).click();
    await expect(drawer).toHaveClass(/fv-open/);
    await expect(page.locator('#fv-body')).toContainText('十月账单复核');
    await expect(panel).toBeHidden();
    // The panel's button waits: pressing it would change nothing in sight.
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'false');
    await expect(page.locator('#pl-panel-b')).toBeDisabled();
    await drawer.locator('.wb-tab[data-wb-tab="outputs"]').click();
    await expect(page.locator('#wb-outputs .files-row')).toHaveCount(1);
    await expect(page.locator('#wb-outputs')).toContainText('十月账单复核.md');
    await expect(page.locator('#wb-outputs')).not.toContainText('还没有产出');
    await page.keyboard.press('Escape');
    await expect(drawer).not.toHaveClass(/fv-open/);
    await expect(panel).toBeVisible();
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#pl-panel-b')).toBeEnabled();
    await expect(page.locator('#pl-tab-out')).toHaveAttribute('aria-selected', 'true');

    // Another line: its own; the tab chosen stays.
    await pick(page, 'dev');
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了', '会话1', '产出1', '活动']);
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

test('a window with no room for three columns: the left one yields to the panel and is back once it closes', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 853, height: 800 } });
  const page = await ctx.newPage();
  // Left open on this device, in a wider window.
  await page.addInitScript(() => localStorage.setItem('nz:plannerPanel', 'true'));
  const list = tasks();
  const fronts = ledger();
  const box = noInbox();
  const mock = await open(page, { tasks: list, fronts, inbox: box });
  const left = page.locator('#pl-left');
  try {
    await pick(page, 'cost');
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-panel')).toBeHidden();
    await expect(left).toBeVisible();
    await page.locator('#pl-panel-b').click();
    await expect(page.locator('#pl-panel')).toBeVisible();
    await expect(left).toBeHidden();
    await expect(page.locator('#pl-resizer')).toBeHidden();
    expect((await page.locator('#pl-input').boundingBox()).width).toBeGreaterThan(250);
    await page.locator('#pl-send').click({ trial: true });
    // The column away, what its sessions do is followed all the same: 停止
    // goes once none runs.
    await expect(page.locator('#pl-thing-stop')).toBeVisible();
    fronts.fronts[0].members[0].status = 'idle';
    Object.assign(list.tasks[1], { health: 'idle', live: { running: false, last_active: iso(Date.now()) } });
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: B, state: 'ready' });
    await expect(page.locator('#pl-thing-stop')).toBeHidden();
    await page.locator('#pl-panel-b').click();
    await expect(left).toBeVisible();
    // A card of it brought into view keeps it, until the panel is opened again.
    box.open.push({ id: 'in_n', kind: 'error', level: 'timely', unit: 'cron:c1', title: '备份失败', created: iso(t(1)), state: 'open', source: 'health:cron:c1' });
    box.counts = { open: 1, badge: 1 };
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', ...box.counts });
    await page.evaluate(() => { location.hash = 'planner&item=in_n'; });
    await expect(page.locator('#pl-wait .pl-card[data-id="in_n"]')).toHaveClass(/inbox-lit/);
    await page.locator('#pl-panel-b').click();
    await expect(left).toBeHidden();
    await page.locator('#pl-panel-b').click();
    // With the room for all three it stays.
    await page.locator('#pl-panel-b').click();
    await page.setViewportSize({ width: 1200, height: 800 });
    await expect(page.locator('#pl-panel')).toBeVisible();
    await expect(left).toBeVisible();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a window with no room for the workbench too: the left column yields to it and is back once it closes', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 853, height: 800 } });
  const page = await ctx.newPage();
  const box = noInbox();
  const mock = await open(page, {
    inbox: box,
    plannerEvents: Array.from({ length: 30 }, (_, i) => ({ type: 'text', detail: '早上好。'.repeat(120), time: t(400) + i, uuid: 'pl-w' + i })),
  });
  const left = page.locator('#pl-left');
  const wb = page.locator('#planner-main .pl-center > .pl-head [data-action="workbench-toggle"]');
  const centerW = async () => (await page.locator('.pl-center').boundingBox()).width;
  const gap = () => page.locator('#pl-events').evaluate((el) => Math.round(el.scrollHeight - el.scrollTop - el.clientHeight));
  try {
    await wb.click();
    await expect(page.locator('#fv-drawer')).toHaveClass(/fv-open/);
    await expect(left).toBeHidden();
    await expect(page.locator('#pl-resizer')).toBeHidden();
    expect(await centerW()).toBeGreaterThanOrEqual(420);
    await page.locator('#pl-send').click({ trial: true });
    await page.setViewportSize({ width: 1280, height: 800 });
    await expect(left).toBeVisible();
    await expect.poll(centerW).toBeGreaterThanOrEqual(420);
    await expect.poll(gap).toBeLessThanOrEqual(1);
    await page.setViewportSize({ width: 853, height: 800 });
    await expect(left).toBeHidden();
    // Still at its latest: the column ends as wide as it was.
    await expect.poll(gap).toBeLessThanOrEqual(1);
    await page.click('#fv-btn-close');
    await expect(left).toBeVisible();
    // A card of it brought into view keeps it, until the workbench is opened again.
    box.open.push({ id: 'in_n', kind: 'error', level: 'timely', unit: 'cron:c1', title: '备份失败', created: iso(t(1)), state: 'open', source: 'health:cron:c1' });
    box.counts = { open: 1, badge: 1 };
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', ...box.counts });
    await page.evaluate(() => { location.hash = 'planner&item=in_n'; });
    await expect(page.locator('#pl-wait .pl-card[data-id="in_n"]')).toHaveClass(/inbox-lit/);
    await wb.click();
    await expect(left).toBeHidden();
    await expect.poll(centerW).toBeGreaterThanOrEqual(420);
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
    await expect(page.locator('#pl-panel .pl-panel-tab')).toHaveText(['未了2', '会话2', '产出', '活动']);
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

// ---- what the page tells the gateway of a line shown ----

// A line whose two sessions both have a result not looked at; A's is far
// above the latest screen, B's at the end.
function twoNew() {
  const data = { cost: { entries: [
    entry(A, '更新并分析', 'brief', t(900), ev('n-ab', 'user', t(900), '更新十月的费用表。', { source: 'planner' })),
    entry(A, '更新并分析', 'reply', t(890), ev('n-ar', 'text', t(890), 'A 的结果：十月总费用 48,210。')),
    entry(B, '复核金额', 'brief', t(600), ev('n-bb', 'user', t(600), '复核对不上的金额。', { source: 'planner' })),
  ] } };
  for (let i = 0; i < 40; i++) {
    data.cost.entries.push(entry(B, '复核金额', i % 2 ? 'reply' : 'user', t(590 - i), ev('n-b' + i, i % 2 ? 'text' : 'user', t(590 - i), 'B 的第 ' + i + ' 句，'.repeat(12))));
  }
  data.cost.entries.push(entry(B, '复核金额', 'reply', t(3), ev('n-br', 'text', t(3), 'B 的结果：两处都对上了。')));
  const tk = { tasks: [
    session(A, '更新并分析', { state: 'done', new: true, result_at: iso(t(890)) }),
    session(B, '复核金额', { state: 'done', new: true, result_at: iso(t(3)) }),
    session(C, '写接口'),
  ] };
  const fronts = ledger();
  fronts.fronts[0].members = [member(B, '复核金额', 'new', 3), member(A, '更新并分析', 'new', 890)];
  return { frontTalk: data, tasks: tk, fronts };
}

const seenIDs = (mock) => mock.tasksSeenCalls.flatMap((c) => c.ids || []);

test('a result is looked at once it is on screen: the line opens on the earliest one not looked at, the rest follow the reader', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const mock = await open(page, twoNew());
  try {
    await expect(row(page, 'cost').locator('.th-word')).toHaveText('新结果');
    await pick(page, 'cost');
    // Opened on A's result, which the latest screen would not show; B's,
    // at the end, is off screen and stays new.
    const a = stream(page).locator('.event.text', { hasText: 'A 的结果' });
    const b = stream(page).locator('.event.text', { hasText: 'B 的结果' });
    await expect(a).toBeInViewport();
    await expect(b).not.toBeInViewport();
    await expect.poll(() => seenIDs(mock)).toEqual([A]);
    await page.waitForTimeout(1500);
    expect(seenIDs(mock)).toEqual([A]);
    // Read down to the end: B's is looked at too.
    await page.locator('#pl-thing-events').evaluate((el) => { el.scrollTop = el.scrollHeight; });
    await expect(b).toBeInViewport();
    await expect.poll(() => seenIDs(mock)).toEqual([A, B]);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a mark that fails is sent once a result, not again with every read of the tasks', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  // B's result is the conversation's last reply: on screen as the line opens.
  const tk = tasks();
  Object.assign(tk.tasks[1], { state: 'done', new: true, result_at: iso(t(3)), health: 'idle', live: undefined });
  const mock = await open(page, { tasks: tk, tasksSeenFail: true });
  try {
    await pick(page, 'cost');
    await expect.poll(() => seenIDs(mock)).toEqual([B]);
    await expect(page.locator('#toast')).toContainText('没有标为已读');
    const reads = mock.tasksReads;
    await page.waitForTimeout(4000);
    // One mark, and the list read at its own pace: the failure, which
    // leaves the result new, does not start the next mark.
    expect(seenIDs(mock)).toEqual([B]);
    expect(mock.tasksReads - reads).toBeLessThan(6);
    // Opening the line again is the user asking: the mark goes once more.
    await pick(page, 'dev');
    await pick(page, 'cost');
    await expect.poll(() => seenIDs(mock)).toEqual([B, B]);
    await page.waitForTimeout(1500);
    expect(seenIDs(mock)).toEqual([B, B]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

const custodyOn = (...keys) => ({ paused: false, sessions: keys.map((key) => ({ key, on: true, state: 'on', sent: 0, max: 8 })) });
const viewed = (mock) => {
  const v = mock.wsConnections[mock.wsConnections.length - 1].messages.filter((m) => m.type === 'viewing');
  return v.length ? v[v.length - 1].key : undefined;
};

test('a question card waiting in a line\'s conversation says you are at its session; custody\'s answer shows on the card with 撤回', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const data = talk();
  data.cost.entries.push(askEntry(A, '更新并分析', 'toolu_a', t(2), '差额按哪边记？'));
  const mock = await open(page, { frontTalk: data, custody: custodyOn(A, B) });
  try {
    await page.bringToFront();
    // On the Planner's own conversation the tab is at no session.
    await expect.poll(() => viewed(mock) || '').toBe('');
    await pick(page, 'cost');
    const card = (tuid) => stream(page).locator('.event.ask_question[data-tool-use-id="' + tuid + '"]');
    await expect(card('toolu_a')).toBeVisible();
    // A's question waits here: the gateway hears you are at A, so custody
    // holds its answer back.
    await expect.poll(() => viewed(mock), { timeout: 10000 }).toBe(A);

    // Custody answered it by the recommended option while you were away
    // (an 'answer' entry): the card says what was picked, with 撤回, and
    // the answer is no bubble of its own. Nothing waits: at no session.
    data.cost.entries.push(entry(A, '更新并分析', 'answer', now + 500, ev('a-c1', 'user', now + 500, '口径: 按账单 (Recommended).', { source: 'custody', custody_reason: '按建议执行', custody_n: 1 })));
    await expect(card('toolu_a')).toHaveClass(/ask-done/, { timeout: 10000 });
    await expect(card('toolu_a').locator('.ask-status')).toContainText('已按建议选：');
    await expect(card('toolu_a').locator('.ask-choice')).toHaveText('按账单');
    await expect(card('toolu_a').locator('.custody-undo')).toBeVisible();
    await expect(stream(page).locator('.event.user', { hasText: 'Recommended' })).toHaveCount(0);
    await expect.poll(() => viewed(mock), { timeout: 10000 }).toBe('');

    // Another session's card answered the same way keeps its own 撤回: it
    // takes back that session's answer.
    data.cost.entries.push(
      askEntry(B, '复核金额', 'toolu_b', now + 1000, '九月的要不要一起核？'),
      entry(B, '复核金额', 'answer', now + 1500, ev('b-c1', 'user', now + 1500, '口径: 按台账 (Recommended).', { source: 'custody', custody_reason: '按建议执行', custody_n: 1 })),
    );
    await expect(card('toolu_b')).toHaveClass(/ask-done/, { timeout: 10000 });
    await expect(card('toolu_b').locator('.custody-undo')).toBeVisible();
    await expect(card('toolu_a').locator('.custody-undo')).toBeVisible();
    await expect(card('toolu_b').locator('.custody-undo')).toHaveAttribute('data-key', B);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a line read again: after long out of view, and when a session joins it', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.clock.install({ time: now });
  const data = talk();
  const fronts = ledger();
  const tk = tasks();
  const mock = await open(page, { frontTalk: data, fronts, tasks: tk });
  try {
    await pick(page, 'cost');
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    // A session read over the line for a long while: no news is asked.
    await stream(page).locator('.tt-sep button').first().click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    // Meanwhile a reply landed before the mark's time, as one does that a
    // running session's in-memory record no longer holds: the news from
    // the mark on never brings it.
    data.cost.entries.push(entry(A, '更新并分析', 'reply', t(100), ev('a-old', 'text', t(100), '中间的一轮：补了九月的明细。')));
    // (The news asked as the session opened has its answer by now.)
    await page.waitForTimeout(800);
    await page.clock.fastForward('03:00');
    const before = mock.frontTalkCalls.length;
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    // Back in view: read anew (the latest page), not from the old mark.
    await expect(stream(page).locator('.event.text', { hasText: '中间的一轮' })).toBeVisible({ timeout: 10000 });
    expect(mock.frontTalkCalls.slice(before)[0]).toMatchObject({ id: 'cost', before: 0, after: null });
    await expect(stream(page).locator('.tt-e')).toHaveCount(10);

    // The Planner files session C under the line: what C said before it
    // joined shows without choosing the line again.
    fronts.fronts[0].members.push(member(C, '写接口', 'idle', 50));
    fronts.fronts[0].sessions.push(C);
    data.cost.entries.push(entry(C, '写接口', 'reply', t(50), ev('c-r1', 'text', t(50), '接口写完了，等联调。')));
    tk.tasks[2].health = 'active';
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: C, state: 'running' });
    await page.clock.fastForward(5000);
    await expect(page.locator('#pl-tab-sess .tk-n')).toHaveText('3', { timeout: 15000 });
    await expect(stream(page).locator('.event.text', { hasText: '接口写完了' })).toBeVisible({ timeout: 10000 });
    await expect(stream(page).locator('.tt-e')).toHaveCount(11);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a line that ended under an opened session: its name in the breadcrumb says so, and leaves no tick behind', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  // The ticks the page keeps, by their period: a line's news is asked by one.
  await page.addInitScript(() => {
    const live = new Map();
    const set = window.setInterval;
    const clear = window.clearInterval;
    window.setInterval = (fn, ms, ...rest) => { const id = set(fn, ms, ...rest); live.set(id, ms); return id; };
    window.clearInterval = (id) => { live.delete(id); clear(id); };
    window.__ticks = (ms) => [...live.values()].filter((x) => x === ms).length;
  });
  const ticks = () => page.evaluate(() => window.__ticks(3000));
  const fronts = ledger();
  const mock = await open(page, { fronts });
  try {
    const idle = await ticks();
    await pick(page, 'cost');
    await expect(stream(page).locator('.tt-e')).toHaveCount(9);
    expect(await ticks()).toBe(idle + 1);
    await stream(page).locator('.tt-sep button').first().click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', A);
    // The line ends (the Planner closed it); the session stays open.
    fronts.fronts = fronts.fronts.filter((f) => f.id !== 'cost');
    await page.evaluate(() => import('/static/fronts.js').then((m) => m.refreshFronts()));
    await expect(row(page, 'cost')).toHaveCount(0);
    await expect(page.locator('#pl-sess')).toBeVisible();
    // Its name still stands in the breadcrumb: clicked, it says the line
    // is over, the session stays, and nothing is asked of the gateway.
    const calls = mock.frontTalkCalls.length;
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#toast')).toContainText('这件事已经结束');
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await page.waitForTimeout(500);
    expect(mock.frontTalkCalls.length).toBe(calls);
    expect(mock.frontTalkCalls.filter((c) => !c.id)).toEqual([]);
    // No tick is left behind for a line that was not shown, and the next
    // line is asked for news by one.
    expect(await ticks()).toBe(idle);
    await pick(page, 'dev');
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
    expect(await ticks()).toBe(idle + 1);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a line renamed: the input box and an opened session\'s breadcrumb say the new name', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const fronts = ledger();
  const mock = await open(page, { fronts });
  try {
    await pick(page, 'cost');
    await expect(page.locator('#pl-input')).toHaveAttribute('placeholder', '对「费用跟踪」说…');
    fronts.fronts[0].name = '费用与预算';
    await page.evaluate(() => import('/static/fronts.js').then((m) => m.refreshFronts()));
    await expect(page.locator('#pl-thing-name')).toHaveText('费用与预算');
    await expect(page.locator('#pl-input')).toHaveAttribute('placeholder', '对「费用与预算」说…');
    await stream(page).locator('.tt-sep button').first().click();
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用与预算');
    fronts.fronts[0].name = '费用';
    await page.evaluate(() => import('/static/fronts.js').then((m) => m.refreshFronts()));
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a text the record cut short says it is only the head, with the way to its session; a Planner note\'s 没用', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const data = talk();
  const long = '第一段。' + '很长的一段话，'.repeat(280) + '...';
  data.cost.entries[0] = entry(A, '更新并分析', 'brief', t(200), ev('a-b', 'user', t(200), '更新十月的费用表。\n\n' + long, { source: 'planner' }), { cut: true });
  data.cost.entries.push(entry(B, '复核金额', 'reply', t(2), ev('b-long', 'text', t(2), long), { cut: true }));
  const mock = await open(page, { frontTalk: data, notes: { [A]: [{ id: 'n1', key: A, time: iso(t(168)), kind: 'planner', text: '这三台上周就说要关。' }] } });
  try {
    await pick(page, 'cost');
    // The reply: nothing on the page has the rest, so the line does not
    // promise it; it opens the session.
    const cut = stream(page).locator('.event.text[data-uuid="b-long"] .tt-cut');
    await expect(cut).toContainText('这段话很长，这里只有开头。');
    await expect(stream(page)).not.toContainText('全文');
    // What the Planner told the session says the same once unfolded.
    const brief = stream(page).locator('.tt-brief').first();
    await expect(brief.locator('.tt-cut')).toBeHidden();
    await brief.locator('summary').click();
    await expect(brief.locator('.tt-cut')).toContainText('这里只有开头');
    await cut.locator('button').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', B);
    await expect(page.locator('#pl-sess-raw')).toHaveAttribute('aria-pressed', 'true');
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#pl-thing')).toBeVisible();

    // 没用 on a note of the Planner's, by the note's session.
    const note = stream(page).locator('.gw-note-pl');
    await note.locator('.gw-note-btn').click();
    await expect(note).toHaveClass(/gw-note-off/);
    await expect(note.locator('.gw-note-done')).toHaveText('已标没用');
    await expect.poll(() => mock.noteUselessCalls).toEqual([{ key: A, id: 'n1' }]);
    // Kept: the mark is not taken back once the gateway has it.
    await page.waitForTimeout(500);
    await expect(note).toHaveClass(/gw-note-off/);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a line\'s header has no 要你决定 N: the Planner\'s own questions are not the line\'s', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const inbox = { open: [{ id: 'in_q', kind: 'question', level: 'timely', unit: PLANNER, title: '周报发给谁？', why: '', created: iso(t(5)), state: 'open', source: 'ask',
    decision: { options: [{ id: 'a', label: '只发给组里' }, { id: 'b', label: '抄送上级' }] } }], closed: [], counts: { open: 1, badge: 1 } };
  const mock = await open(page, { inbox });
  try {
    // The Planner's own conversation counts its question.
    await expect(page.locator('#pl-pin')).toBeVisible();
    await expect(page.locator('#pl-pin')).toContainText('决定 1');
    // A line with nothing to decide says nothing of it beside its name.
    await pick(page, 'trip');
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(page.locator('#pl-thing .pl-pin')).toHaveCount(0);
    await expect(page.locator('#pl-thing header')).not.toContainText('决定');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('another node\'s Planner naming a line: the card names that node\'s line and opens its conversation', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const NODE = 'pc';
  const sessions = sessionsOf(listed(A, '更新并分析'), listed(B, '复核金额'));
  sessions.nodes = { local: { display_name: '这台', status: 'ok' }, [NODE]: { display_name: '那台', status: 'ok', caps: ['files', 'planner', 'subscribe-history'] } };
  // That node's ledger has a line of the id this node's has too, under
  // another name, with a conversation of its own.
  const theirs = { id: 'cost', name: '那台的费用', sessions: [], members: [], created: iso(t(600)), updated: iso(t(30)) };
  const remote = { planner, tasks: { tasks: [] }, inbox: noInbox(), custody: { paused: false, sessions: [] },
    events: { [PLANNER]: [{ type: 'text', detail: '费用那件事在 `front:cost` 这条线上。', time: t(5), uuid: 'rn-t1' }] },
    fronts: { writable: true, fronts: [theirs], items: [], loose: [] },
    frontTalk: { cost: { front: theirs, sessions: [], entries: [{ key: '', kind: 'handed', time: t(20), text: '那台上说过的话' }] } } };
  const mock = await open(page, { sessions, remote: { [NODE]: remote } });
  try {
    await page.locator('#pl-host select').selectOption(NODE);
    const reply = page.locator('#pl-stream .event.text', { hasText: '费用那件事' });
    const card = reply.locator('.pl-fcard');
    await expect(card).toHaveCount(1);
    // The line is that machine's, read from its ledger: the card names it
    // as that ledger does and jumps to its conversation there.
    await expect(card).toBeEnabled();
    await expect(card.locator('.pl-scard-name')).toHaveText('那台的费用');
    await expect(card).toContainText('跳到这件事的对话');
    await card.click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(page.locator('#pl-thing-name')).toHaveText('那台的费用');
    await expect(page.locator('#pl-thing-stream')).toContainText('那台上说过的话');
    expect(mock.remoteCalls.some((c) => c.method === 'GET' && c.path === '/api/planner/fronts/talk' && c.query === 'id=cost')).toBe(true);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('phone: back to the Planner\'s conversation from a line drops the page\'s own history entries in one step', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const long = '把去年四个季度的云资源费用按部门拆开再汇总一遍';
  const fronts = ledger();
  fronts.fronts[2].name = long;
  const mock = await open(page, { fronts });
  const own = () => page.evaluate(() => (history.state && history.state.view) || '');
  try {
    const toggle = page.locator('#pl-left-toggle');
    // (a) on a line, the left block unfolded, "Planner 总览" tapped.
    await toggle.tap();
    await pick(page, 'cost');
    await expect(page.locator('#pl-thing')).toBeVisible();
    await toggle.tap();
    await pick(page, '');
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect.poll(own).not.toMatch(/^pl-/);
    // (b) a session opened over a line, the breadcrumb's "Planner" tapped.
    await toggle.tap();
    await pick(page, 'cost');
    await stream(page).locator('.tt-sep button').first().tap();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await page.locator('#pl-sess [data-action="planner-close-session"]').tap();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect.poll(own).not.toMatch(/^pl-/);
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);

    // A long name is cut in the input box's one row; the header has it.
    await toggle.tap();
    await pick(page, 'trip');
    await expect(page.locator('#pl-thing-name')).toHaveText(long);
    await expect(page.locator('#pl-input')).toHaveAttribute('placeholder', '对「把去年四个季…」说…');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a 追问 on a Planner reply closes when the page switches to another node\'s Planner', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 860 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  const NODE = 'pc';
  const sessions = sessionsOf(listed(A, '更新并分析'));
  sessions.nodes = { local: { display_name: '这台', status: 'ok' }, [NODE]: { display_name: '那台', status: 'ok', caps: ['files', 'planner', 'subscribe-history'] } };
  const remote = { planner, tasks: { tasks: [] }, inbox: noInbox(), custody: { paused: false, sessions: [] },
    events: { [PLANNER]: [{ type: 'text', detail: '那边的 Planner。', time: t(5), uuid: 'rn-t1' }] } };
  const LONG = '修复批次还在跑，' + '其中三个 PR 在等 CI，两个在等评审。'.repeat(30);
  const mock = await open(page, { sessions, remote: { [NODE]: remote }, plannerEvents: [
    { type: 'user', detail: '<naozhi-snapshot at="x">\n</naozhi-snapshot>\n\n现在都在干什么？', time: t(30), uuid: 'as-u1' },
    { type: 'text', detail: LONG, time: t(29), uuid: 'as-t1' },
    { type: 'result', time: t(28), uuid: 'as-r1' },
  ] });
  try {
    const reply = page.locator('#pl-stream .event.text').first();
    await reply.hover();
    await reply.locator('.event-ask-btn').click();
    const drawer = page.locator('#aside-drawer');
    await expect(drawer).toHaveClass(/visible/);
    await page.locator('#pl-host select').selectOption(NODE);
    await expect(drawer).not.toHaveClass(/visible/);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
