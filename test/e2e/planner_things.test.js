// E2E: the Planner page's left column in three parts (planner RFC §15.24 ③,
// D146): 要你处理, 进行中的事 — "Planner 总览" and a row per line of work,
// each with one word for where it stands — and 其他, one line until
// unfolded. A row chosen shows its conversation in the middle column
// (planner_thread.test.js has what that holds) and is lit; "Planner 总览"
// goes back. The line's sessions are a tab of its panel. A
// dispatched session's question with no answers to pick from takes a reply
// on its card, sent to that session. The session fixing a patrol finding is
// under its finding. The column does not scroll as a whole; a phone folds
// it into one row that is there with lines of work alone; the drawer shows
// the Planner's own conversation and leaves the page's choice as it was.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openOther, openPanel } = require('./planner_left');
const { openSessionCard } = require('./session_nav');

// Every message sent names itself, for the gateway to say if it fails later.
const SEND_ID = expect.stringMatching(/^s[0-9a-f]{32}$/);

const PLANNER = 'planner:main';
const now = Date.now();
const M = 60000;
const iso = (ms) => new Date(ms).toISOString();
// TASK_REFRESH_WAIT is past the page's wait after a Planner turn ends
// before it reads the tasks and the ledger again (TASK_REFRESH_MS), and the
// reads themselves.
const TASK_REFRESH_WAIT = 2500;
const planner = { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: { ws_aa11bb22: 'gateway' } };
const noInbox = () => ({ open: [], closed: [], counts: { open: 0, badge: 0 } });

const key = (n) => 'task:' + n + '000000000000'.slice(n.length);
const COST_A = key('cost1');
const COST_B = key('cost2');
const DEV_A = key('dev1');
const DEV_B = key('dev2');
const TRIP_A = key('trip1');
const TRIP_B = key('trip2');
const LOOSE = key('loose');

const member = (k, status, title, ago) => ({ key: k, title, live: true, status, task: status === 'waiting' ? 'waiting' : 'doing', last_active: iso(now - ago * M) });
const line = (id, name, extra) => ({ id, name, created: iso(now - 86400e3), updated: iso(now - 3600e3), sessions: [], members: [], ...extra });

// The ledger: six lines in the order it gives them, each standing somewhere
// else.
function ledger(writable = true) {
  const item = (n, extra) => ({ id: 'i000000' + n, text: '第 ' + n + ' 件没做完的事', from: 'report', created: iso(now - (20 - n) * M), ...extra });
  return {
    writable,
    fronts: [
      // A session waits, another has a result, another runs: 等你 wins.
      line('cost', '费用跟踪', { state: '账单核到一半', next: '复核金额', members: [member(COST_B, 'new', '复核', 2), member(COST_A, 'waiting', '更新并分析', 5), member(key('cost3'), 'running', '导出', 9)] }),
      // A result and a running one, the running one active since: 新结果
      // before 在跑.
      line('dev', '某项开发', { members: [member(DEV_B, 'running', '跑测试', 1), member(DEV_A, 'new', '写接口', 30)] }),
      // Two running.
      line('trip', '出差安排', { members: [member(TRIP_A, 'running', '订票', 1), member(TRIP_B, 'running', '订酒店', 6), member(key('trip3'), 'idle', '查签证', 60)] }),
      // The ledger says it waits on you, its session idle.
      line('docs', '文档整理', { waiting: '等你过目', members: [member(key('docs1'), 'idle', '整理', 90)] }),
      // Waiting on someone else, nothing moving: no word.
      line('weekly', '周报', { waiting: '供应商回信', members: [member(key('week1'), 'idle', '起草', 120)] }),
      // No session yet.
      line('hire', '招聘面试'),
    ],
    items: [
      item(1, { front: 'cost', source: COST_A }), item(2, { front: 'cost', from: 'planner' }), item(3, { front: 'dev', from: 'user' }),
      item(4, { front: 'cost', from: 'patrol', source: 'check:stale:x', workspace: 'ws_aa11bb22' }),
      item(5, { workspace: 'ws_aa11bb22', from: 'user' }),
    ],
    loose: [],
  };
}

const session = (id, title, extra) => ({ id, kind: 'session', title, state: 'doing', by: 'health', health: 'idle', at: iso(now - 5 * M), created: iso(now - 60 * M), ...extra });
function tasks() {
  return { tasks: [
    session(COST_A, '更新并分析', { state: 'waiting', health: 'waiting' }),
    session(COST_B, '复核', { new: true, result_at: iso(now - 2 * M) }),
    session(DEV_A, '写接口', { new: true, result_at: iso(now - 3 * M) }),
    session(DEV_B, '跑测试', { health: 'active', live: { running: true, activity: 'Bash', last_active: iso(now - M) } }),
    session(TRIP_A, '订票', { health: 'active', live: { running: true, activity: 'WebFetch', last_active: iso(now - M) } }),
    session(LOOSE, '没挂到事上的会话', { live: { running: false, reply: '整理完了', last_active: iso(now - 8 * M) } }),
    { id: 'pr_1', kind: 'promise', title: '会后把结论发给同事', state: 'doing', at: iso(now - 30 * M), created: iso(now - 90 * M) },
    session(key('old'), '做完的会话', { state: 'done', by: 'planner', why: '它汇报已完成' }),
  ] };
}

const events = (text) => [{ type: 'user', detail: '开始吧', time: now - 20 * M, uuid: 'u-' + text }, { type: 'text', detail: text, time: now - 19 * M, uuid: 't-' + text }];
const keyEvents = () => ({ [COST_A]: events('金额核对到第三页'), [COST_B]: events('复核完了，两处对不上'), [DEV_A]: events('接口写好了'), [DEV_B]: events('测试跑到一半'), [TRIP_A]: events('在查航班'), [LOOSE]: events('整理完了') });

async function open(page, overrides) {
  const mock = await startMockServer({
    ws: true, planner, inbox: noInbox(), tasks: tasks(), fronts: ledger(), keyEvents: keyEvents(),
    plannerEvents: [{ type: 'text', detail: '早上好，今天有三件事在跑。', time: now - 30 * M, uuid: 'pl-t0' }],
    ...overrides,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  return mock;
}

const rows = (page) => page.locator('#pl-front .th-row');
const row = (page, id) => page.locator('#pl-front .th-row[data-id="' + id + '"]');

test('three parts: 要你处理, 进行中的事 with Planner 总览 first, 其他 folded to one line', async ({ page }) => {
  const mock = await open(page);
  try {
    // The parts, top to bottom, each headed with its count.
    const heads = page.locator('#pl-left-body .pl-group:not([hidden]) > .pl-group-h, #pl-left-body .pl-group:not([hidden]) > div > .pl-group-h');
    await expect(heads).toHaveText(['要你处理', '进行中的事 6', '其他 巡查 1 · 未归 1 · 会话 1 · 待办 1 · 已完成 1']);
    // Nothing waits: one faint line.
    await expect(page.locator('#pl-wait .pl-none')).toHaveText('没有要你处理的');
    await expect(page.locator('#pl-wait .pl-card')).toHaveCount(0);

    // 进行中的事: the Planner's own conversation, then the lines as the
    // ledger orders them, one row each of one height.
    await expect(rows(page).locator('.th-name')).toHaveText(['Planner 总览', '费用跟踪', '某项开发', '出差安排', '文档整理', '周报', '招聘面试']);
    const heights = await rows(page).evaluateAll((els) => els.map((e) => Math.round(e.getBoundingClientRect().height)));
    expect(new Set(heights).size).toBe(1);
    expect(heights[0]).toBeLessThanOrEqual(34);
    await expect(page.locator('#pl-front .th-detail')).toHaveCount(0);

    // One word for where each stands: 等你 before 新结果 before 在跑 N,
    // none when nothing moves.
    const word = (id) => row(page, id).locator('.th-word');
    await expect(word('cost')).toHaveText('等你');
    await expect(word('dev')).toHaveText('新结果');
    await expect(word('trip')).toHaveText('在跑 2');
    await expect(word('docs')).toHaveText('等你');
    await expect(word('weekly')).toHaveCount(0);
    await expect(word('hire')).toHaveCount(0);
    for (const [id, st] of [['cost', 'wait'], ['dev', 'new'], ['trip', 'run'], ['docs', 'wait'], ['weekly', 'idle'], ['hire', 'idle']]) {
      await expect(row(page, id)).toHaveAttribute('data-status', st);
    }
    // 等你 is amber, never red; the others the running blue.
    const color = (v) => page.evaluate((name) => { const d = document.createElement('span'); d.style.color = 'var(' + name + ')'; document.body.append(d); const c = getComputedStyle(d).color; d.remove(); return c; }, v);
    expect(await word('cost').evaluate((el) => getComputedStyle(el).color)).toBe(await color('--nz-status-warn'));
    expect(await word('dev').evaluate((el) => getComputedStyle(el).color)).toBe(await color('--nz-status-new'));
    // The open items left on a line, the patrol's not among them; none, no
    // count.
    await expect(row(page, 'cost').locator('.th-left')).toHaveText('未了 2');
    await expect(row(page, 'dev').locator('.th-left')).toHaveText('未了 1');
    await expect(row(page, 'trip').locator('.th-left')).toHaveCount(0);
    // A name cut to its row is whole in the tooltip, with where it stands.
    await expect(row(page, 'cost').locator('.th-main')).toHaveAttribute('title', '费用跟踪\n账单核到一半 → 复核金额');

    // 其他 is one line; the sessions of the lines are not listed in it.
    await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'false');
    await expect(page.locator('#pl-other')).toBeHidden();
    await openOther(page, 'sess');
    await expect(page.locator('#pl-task .tk-sec-sess .tk-title')).toHaveText(['没挂到事上的会话']);
    await expect(page.locator('#pl-other .tk-sec-h, #pl-other .fr-patrol-h, #pl-other .fr-loose-h')).toHaveText(['巡查 1', '未归事项 1', '会话 1', '你的待办与提醒 1', '已完成 1']);

    // The groups the column used to have are gone.
    await expect(page.locator('#pl-left-body')).not.toContainText('工作线');
    await expect(page.locator('#pl-left-body')).not.toContainText('未归线');
    await expect(page.locator('#pl-left-body .tk-head')).toHaveText(['进行中的事 6']);
    await expect(page.locator('#pl-left-body .fr-card, #pl-left-body .tk-sec-doing, #pl-left-body .tk-sec-yours')).toHaveCount(0);
    expect(mock.frontsCalls).toEqual([]);
  } finally {
    mock.server.close();
  }
});

test('a row chosen shows in the middle column and is lit; Planner 总览 goes back', async ({ page }) => {
  const mock = await open(page);
  try {
    // What is told of a row chosen, for the middle column to take up.
    await page.evaluate(async () => {
      const { nzBus } = await import('/static/nz_util.js');
      window.__things = [];
      nzBus.addEventListener('planner:thing', (e) => window.__things.push(e.detail));
    });
    const told = () => page.evaluate(() => window.__things);
    const sel = page.locator('#pl-front .th-row.sel');
    // The Planner's own conversation to begin with.
    await expect(sel).toHaveAttribute('data-id', '');
    await expect(sel.locator('.th-main')).toHaveAttribute('aria-current', 'true');
    await expect(page.locator('#pl-stream')).toContainText('早上好，今天有三件事在跑。');

    // A line: its own conversation takes the middle column, headed by its
    // name and where it stands; no session is opened by itself.
    await row(page, 'cost').locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-thing-where')).toHaveText('账单核到一半 → 复核金额');
    await expect(page.locator('#pl-events')).toBeHidden();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(sel).toHaveCount(1);
    await expect(sel).toHaveAttribute('data-id', 'cost');
    await expect(row(page, 'cost').locator('.th-main')).toHaveAttribute('aria-current', 'true');
    await expect(row(page, 'cost').locator('.th-main')).toBeFocused();
    expect(await told()).toEqual([{ id: 'cost', name: '费用跟踪', key: '', gone: false }]);
    // Lit with the selection tokens, as every selected row is.
    const lit = await row(page, 'cost').locator('.th-line').evaluate((el) => { const s = getComputedStyle(el); return [s.backgroundColor, s.borderLeftColor]; });
    const want = await page.evaluate(() => {
      const d = document.createElement('span');
      d.style.cssText = 'background:var(--nz-selected-bg);color:var(--nz-selected-bar)';
      document.body.append(d);
      const s = getComputedStyle(d);
      const out = [s.backgroundColor, s.color];
      d.remove();
      return out;
    });
    expect(lit).toEqual(want);

    // Another line takes its place.
    await row(page, 'trip').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(sel).toHaveAttribute('data-id', 'trip');

    // Planner 总览 goes back to the Planner's conversation.
    await row(page, '').locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(sel).toHaveAttribute('data-id', '');
    expect((await told()).at(-1)).toEqual({ id: '', name: '', key: '', gone: false });

    // A line with no session yet is a line all the same: its own, empty,
    // conversation, its row lit, nothing written into the input.
    await row(page, 'hire').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('招聘面试');
    await expect(page.locator('#pl-thing-stream .pl-empty')).toHaveText('还没有会话；在下面说一句，Planner 会接着办');
    await expect(page.locator('#pl-input')).toHaveValue('');
    await expect(sel).toHaveAttribute('data-id', 'hire');
    expect((await told()).at(-1)).toEqual({ id: 'hire', name: '招聘面试', key: '', gone: false });
    expect(mock.plannerSendCalls).toEqual([]);

    // A session of the line opened by itself (where one of its items came
    // from) keeps the line lit, and the breadcrumb names the line before
    // it; "Planner" there lights Planner 总览 again.
    await row(page, 'cost').locator('.th-main').click();
    await openPanel(page, 'items');
    await page.locator('#pl-panel-items button.fr-src').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_A);
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用跟踪');
    await expect(sel).toHaveAttribute('data-id', 'cost');
    await page.click('#pl-sess .pl-crumb [data-action="planner-close-session"]');
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(sel).toHaveAttribute('data-id', '');
    // A session of no line lights no row.
    await openOther(page, 'sess');
    await page.locator('#pl-task .tk-card[data-id="' + LOOSE + '"] .tk-open').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', LOOSE);
    await expect(page.locator('#pl-sess-thing')).toBeHidden();
    await expect(sel).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

test('a row\'s word follows its sessions: a result looked at, a turn started', async ({ page }) => {
  const fronts = ledger();
  const data = tasks();
  const mock = await open(page, { fronts, tasks: data });
  try {
    const word = (id) => row(page, id).locator('.th-word');
    await expect(word('dev')).toHaveText('新结果');
    // The gateway's next word on the line once its result was looked at.
    fronts.fronts[1].members[1].status = 'idle';
    // Choosing the line shows its conversation, each turn's last reply in
    // it: that looks at the result.
    await row(page, 'dev').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
    await expect.poll(() => mock.tasksSeenCalls).toContainEqual({ ids: [DEV_A] });
    await expect(word('dev')).toHaveText('在跑 1');
    // A session of an idle line starts a turn: its frame has the tasks,
    // and then the ledger, read again.
    await expect(word('weekly')).toHaveCount(0);
    fronts.fronts[4].members[0].status = 'running';
    data.tasks.push(session(key('week1'), '起草', { health: 'active', live: { running: true, last_active: iso(Date.now()) } }));
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: key('week1'), state: 'running' });
    await expect(word('weekly')).toHaveText('在跑 1');
  } finally {
    mock.server.close();
  }
});

test('what was unfolded stays so through a repaint, and a reload starts folded again', async ({ page }) => {
  const fronts = ledger();
  const data = tasks();
  const mock = await open(page, { fronts, tasks: data });
  try {
    await openOther(page, 'sess', 'patrol');
    await row(page, 'cost').hover();
    await row(page, 'cost').locator('.tk-more').click();
    await expect(row(page, 'cost').locator('.th-detail .fr-state')).toHaveText('账单核到一半');
    const expanded = page.locator('#pl-left-body [aria-expanded="true"]');
    await expect(expanded).toHaveCount(4);

    // Everything is read again (a Planner turn ending: the tasks, the
    // ledger; a count frame: the inbox) with something new in each part.
    fronts.items.push({ id: 'i0000009', text: '又一件巡查记的事', from: 'patrol', source: 'check:dirty:y', workspace: 'ws_aa11bb22', created: iso(Date.now()) });
    data.tasks.push(session(key('loose2'), '又一个没挂到事上的会话'));
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-r1' } });
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 2 · 未归 1 · 会话 2 · 待办 1 · 已完成 1', { timeout: 10000 });
    await expect(expanded).toHaveCount(4);
    await expect(page.locator('#pl-task .tk-sec-sess .tk-card')).toHaveCount(2);
    await expect(page.locator('#pl-items .fr-patrol .fr-item')).toHaveCount(2);
    await expect(row(page, 'cost').locator('.th-detail .fr-state')).toHaveText('账单核到一半');
    // The folds left folded stay folded.
    await expect(page.locator('#pl-task .tk-sec-promise .tk-card, #pl-task .tk-sec-done .tk-card, #pl-items .fr-loose')).toHaveCount(0);

    // Reloaded: the defaults.
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'false');
    await expect(page.locator('#pl-other')).toBeHidden();
    await expect(page.locator('#pl-front .th-detail')).toHaveCount(0);
    await page.locator('#pl-other-toggle').click();
    await expect(page.locator('#pl-other [aria-expanded="true"]')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

// The question a dispatched session's report opens when it needs your word.
const ask = (unit, title, extra) => ({ id: 'in_r1', kind: 'question', level: 'timely', unit, title, why: '派出的任务在等你决定', created: iso(now - 12 * M), state: 'open', source: 'report:' + unit, ...extra });
const withAsk = (...more) => { const open = [ask(COST_A, '更新并分析 要你决定：保留哪一版'), ...more]; return { open, closed: [], counts: { open: open.length, badge: open.length } }; };

test('a dispatched session\'s question takes a reply on its card, sent to that session', async ({ page }) => {
  const box = withAsk({ id: 'in_d1', kind: 'decision', level: 'timely', unit: 'cron:nightly', title: '夜间任务要不要停', why: '连续失败', created: iso(now - 30 * M), state: 'open', source: 'cron:x', decision: { handler: 'cron', actions: ['停', '不停'] } });
  const data = tasks();
  const send = {};
  const mock = await open(page, { inbox: box, tasks: data, frontSend: send });
  try {
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 2');
    const card = page.locator('#pl-wait .pl-card[data-id="in_r1"]');
    // It names the line of work it is about beside its kind. The box under
    // it says that it waits on your word: no line repeats that, nor sends
    // you elsewhere to answer.
    await expect(card.locator('.pl-kind')).toHaveText('提问');
    await expect(card.locator('.pl-kind-of')).toHaveText('费用跟踪');
    await expect(card.locator('.pl-card-why')).toHaveCount(0);
    await expect(page.locator('#pl-wait')).not.toContainText('请在该会话里回复');
    const input = card.locator('.pl-reply input');
    await expect(input).toBeVisible();
    await expect(input).toHaveAttribute('placeholder', '回复它，回车发送');
    // A card with answers to pick keeps them, and takes no typed reply.
    await expect(page.locator('#pl-wait .pl-card[data-id="in_d1"] .pl-card-acts button')).toHaveText(['停', '不停']);
    await expect(page.locator('#pl-wait .pl-card[data-id="in_d1"] .pl-reply')).toHaveCount(0);

    // Half typed, the lists read again around it: the words and the caret
    // stay (a repaint would end an IME composition), and what came in
    // meanwhile shows once the input lets go.
    await input.click();
    await input.pressSequentially('保留第');
    box.open.push({ id: 'in_e1', kind: 'error', level: 'timely', unit: 'cron:weekly', title: '周任务失败', why: '运行失败', created: iso(Date.now()), state: 'open', source: 'health:cron:weekly' });
    box.counts = { open: 3, badge: 3 };
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', open: 3, badge: 3 });
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 3');
    await expect(input).toBeFocused();
    await expect(input).toHaveValue('保留第');
    await expect(page.locator('#pl-wait .pl-card[data-id="in_e1"]')).toHaveCount(0);
    await page.locator('#pl-wait-h').click();
    await expect(page.locator('#pl-wait .pl-card[data-id="in_e1"]')).toHaveCount(1);
    await expect(input).toHaveValue('保留第');

    // A refusal puts the words back and says why.
    send.fail = { status: 409, error: '这个会话已经不在了，消息送不到' };
    await input.fill('保留第二版');
    await input.press('Enter');
    await expect(page.locator('#toast')).toHaveText('没有发出：这个会话已经不在了，消息送不到');
    await expect(input).toHaveValue('保留第二版');
    await expect(input).toBeFocused();
    await expect(card.locator('.pl-replied')).toHaveCount(0);
    expect(mock.frontSendCalls).toEqual([{ key: COST_A, text: '保留第二版', send_id: SEND_ID }]);

    // Sent: to that session by its key, the words as typed; the card says
    // so at once and stays until the gateway closes it.
    delete send.fail;
    await card.locator('.pl-reply [type="submit"]').click();
    await expect(card.locator('.pl-replied')).toHaveText('已回复保留第二版');
    await expect(card.locator('.pl-reply')).toHaveCount(0);
    expect(mock.frontSendCalls.at(-1)).toEqual({ key: COST_A, text: '保留第二版', send_id: SEND_ID });
    expect(mock.frontSendCalls).toHaveLength(2);
    expect(mock.sendCalls).toEqual([]);
    expect(mock.plannerSendCalls).toEqual([]);
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 3');

    // The session asks again (a later report that needs you): the card
    // takes a reply again.
    data.tasks[0].report = { state: 'need_user', summary: '第二版缺一页，要不要补', at: iso(Date.now() + 1000) };
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: COST_A, state: 'ready' });
    await expect(card.locator('.pl-reply input')).toBeVisible();
    await expect(card.locator('.pl-reply input')).toHaveValue('');
    await expect(card.locator('.pl-replied')).toHaveCount(0);

    // The card's title opens the line of work it is about.
    await card.locator('button.pl-card-title').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');

    // The gateway closes the question (that session ended a turn) while a
    // reply is being typed: the card stays under the caret, and Enter says
    // the words did not go, keeping them.
    await row(page, '').locator('.th-main').click();
    const again = card.locator('.pl-reply input');
    await again.click();
    await again.pressSequentially('补上吧');
    box.open = box.open.filter((it) => it.id !== 'in_r1');
    box.counts = { open: 2, badge: 2 };
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', open: 2, badge: 2 });
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 2');
    await expect(card).toHaveCount(1);
    await again.press('Enter');
    await expect(page.locator('#toast')).toHaveText('这个提问已经关了，没有发出');
    await expect(again).toHaveValue('补上吧');
    expect(mock.frontSendCalls).toHaveLength(2);
    // Let go of, the card goes with the question.
    await page.locator('#pl-wait-h').click();
    await expect(card).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

test('no reply box where the page cannot send: a read from another machine, the 会话 sidebar; an older card loses its old hint', async ({ page }) => {
  const box = { open: [ask(LOOSE, '没挂到事上的会话 要你决定：发不发', { why: '派出的任务在等你决定，请在该会话里回复' })], closed: [], counts: { open: 1, badge: 1 } };
  let mock = await open(page, { inbox: box, fronts: ledger(false), frontSend: {} });
  try {
    const card = page.locator('#pl-wait .pl-card[data-id="in_r1"]');
    // The gateway would refuse this page's message: no box to type it in.
    await expect(card.locator('.pl-card-title')).toHaveText('没挂到事上的会话 要你决定：发不发');
    await expect(card.locator('.pl-reply')).toHaveCount(0);
    // An item opened before this sent you to the session: the card no
    // longer says so.
    await expect(card.locator('.pl-card-why')).toHaveText('派出的任务在等你决定');
    // A session of no line: the title opens the session itself.
    await card.locator('button.pl-card-title').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', LOOSE);
    expect(mock.frontSendCalls).toEqual([]);
  } finally {
    mock.server.close();
  }
  // Only a dispatched session's own question takes a typed reply: the
  // Planner's without answers, and a session waiting on a question card of
  // its own, are answered where they were asked.
  box.open.push(
    { id: 'in_p1', kind: 'question', level: 'timely', unit: PLANNER, title: '周报这周还发吗', why: 'Planner 问你', created: iso(now - 9 * M), state: 'open', source: 'ask:9' },
    { id: 'in_w1', kind: 'question', level: 'timely', unit: TRIP_A, title: '「订票」在等你回复', why: '有提问等你回答超过 10 分钟', created: iso(now - 15 * M), state: 'open', source: 'waiting:' + TRIP_A, auto_close: true },
  );
  box.counts = { open: 3, badge: 3 };
  mock = await open(page, { inbox: box, frontSend: {} });
  try {
    await expect(page.locator('#pl-wait .pl-card[data-id="in_r1"] .pl-reply input')).toBeVisible();
    await expect(page.locator('#pl-wait .pl-card')).toHaveCount(3);
    await expect(page.locator('#pl-wait .pl-card[data-id="in_p1"] .pl-reply, #pl-wait .pl-card[data-id="in_w1"] .pl-reply')).toHaveCount(0);
    await expect(page.locator('#pl-wait .pl-reply')).toHaveCount(1);
    // A card about a session of a line names the line; one of no line, and
    // the Planner's own, name none.
    await expect(page.locator('#pl-wait .pl-card[data-id="in_w1"] .pl-kind-of')).toHaveText('出差安排');
    await expect(page.locator('#pl-wait .pl-card[data-id="in_w1"] .pl-card-why')).toHaveText('有提问等你回答超过 10 分钟');
    await expect(page.locator('#pl-wait .pl-card[data-id="in_r1"] .pl-kind-of, #pl-wait .pl-card[data-id="in_p1"] .pl-kind-of')).toHaveCount(0);
    // The same card in the 会话 view's bar: its buttons work there, and it
    // offers no control that would not.
    await page.click('#abnav-chat');
    await page.click('#sw-toggle');
    const side = page.locator('#sw-wait .pl-card[data-id="in_r1"]');
    await expect(side.locator('.pl-card-title')).toHaveText('没挂到事上的会话 要你决定：发不发');
    await expect(side.locator('.pl-reply')).toHaveCount(0);
    await expect(side.locator('button.pl-card-title')).toHaveCount(0);
    await expect(side.locator('.pl-card-why')).toHaveText('派出的任务在等你决定');
  } finally {
    mock.server.close();
  }
});

// The acceptance fixture's shape: 9 lines of work, 46 items under no line
// (30 of them the patrol's), 13 tasks in progress.
function crowded(lines = 9) {
  const fronts = Array.from({ length: lines }, (_, i) => line('line-' + i, '第 ' + (i + 1) + ' 件事', {
    state: '做到一半', next: '核对后决定下一步', updated: iso(now - (i + 1) * 3600e3),
    members: [member(key('m' + i), ['waiting', 'new', 'running', 'idle'][i % 4], '会话 ' + i, i)],
  }));
  const items = [];
  for (let k = 0; k < 46; k++) items.push({ id: 'i' + String(k).padStart(7, '0'), text: '第 ' + k + ' 件没做完的事', from: k < 30 ? 'patrol' : 'report', source: k < 30 ? 'check:dirty:' + k : '', workspace: 'ws_aa11bb22', created: iso(now - k * M) });
  const list = [];
  for (let k = 0; k < 3; k++) list.push(session(key('m' + k), '会话 ' + k));
  for (let k = 0; k < 10; k++) list.push({ id: 'pr_' + k, kind: 'promise', title: '你的待办 ' + k, state: 'doing', at: iso(now - k * M), created: iso(now - 90 * M) });
  for (let k = 0; k < 3; k++) list.push(session(key('x' + k), '没挂到事上的会话 ' + k));
  for (let k = 0; k < 5; k++) list.push(session(key('d' + k), '做完的会话 ' + k, { state: 'done', by: 'planner' }));
  const open = [ask(key('m0'), '会话 0 要你决定：保留哪一版'), { id: 'in_e1', kind: 'error', level: 'timely', unit: key('x1'), title: '没挂到事上的会话 1 出错了', why: '连续 3 次没有进展', created: iso(now - 40 * M), state: 'open', source: 'health:x1' }];
  return { fronts: { writable: true, fronts, items, loose: [] }, tasks: { tasks: list }, inbox: { open, closed: [], counts: { open: 2, badge: 2 } }, frontSend: {} };
}

test('the column does not scroll as a whole; many lines scroll among themselves, the other parts kept in view', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  let mock = await open(page, crowded());
  const body = page.locator('#pl-left-body');
  const overflow = (loc) => loc.evaluate((el) => el.scrollHeight - el.clientHeight);
  try {
    await expect(rows(page)).toHaveCount(10);
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 30 · 未归 16 · 会话 3 · 待办 10 · 已完成 5');
    await expect(page.locator('#pl-wait .pl-card')).toHaveCount(2);
    // Everything in view by default: the column has nothing to scroll, nor
    // do the rows.
    expect(await overflow(body)).toBeLessThanOrEqual(0);
    expect(await overflow(page.locator('#pl-front .th-list'))).toBeLessThanOrEqual(0);
    await expect(rows(page).last()).toBeInViewport({ ratio: 1 });
    await expect(page.locator('#pl-other-toggle')).toBeInViewport({ ratio: 1 });
    await page.screenshot({ path: test.info().outputPath('left-default.png') });

    // 其他 unfolded with a long fold open: it scrolls in what is left, the
    // column still not as a whole, 要你处理 and Planner 总览 where they were.
    await openOther(page, 'patrol', 'loose', 'promise');
    await page.locator('#pl-items [data-action="front-items-more"]').first().click();
    expect(await overflow(page.locator('#pl-other'))).toBeGreaterThan(200);
    expect(await overflow(body)).toBeLessThanOrEqual(0);
    await expect(page.locator('#pl-wait-h')).toBeInViewport({ ratio: 1 });
    await expect(row(page, '')).toBeInViewport({ ratio: 1 });
    // However long the fold, 进行中的事 keeps five of its rows in view
    // under Planner 总览; the rest scroll.
    await expect(rows(page).nth(5)).toBeInViewport({ ratio: 1 });
    expect(await overflow(page.locator('#pl-front .th-list'))).toBeGreaterThan(0);
    await page.screenshot({ path: test.info().outputPath('left-other.png') });
  } finally {
    mock.server.close();
  }
  // Forty lines: the rows scroll among themselves; 要你处理 above and the
  // 其他 line below keep their place.
  mock = await open(page, crowded(40));
  try {
    await expect(rows(page)).toHaveCount(41);
    expect(await overflow(body)).toBeLessThanOrEqual(0);
    expect(await overflow(page.locator('#pl-front .th-list'))).toBeGreaterThan(300);
    await expect(page.locator('#pl-wait .pl-card').first()).toBeInViewport({ ratio: 1 });
    await expect(page.locator('#pl-other-toggle')).toBeInViewport({ ratio: 1 });
    // The last row is reached by scrolling the rows, and a repaint leaves
    // them where they were scrolled to.
    await page.locator('#pl-front .th-list').evaluate((el) => { el.scrollTop = el.scrollHeight; });
    await expect(rows(page).last()).toBeInViewport({ ratio: 0.9 });
    // Planner 总览, the way back, does not scroll away with them.
    await expect(row(page, '')).toBeInViewport({ ratio: 1 });
    await expect(row(page, 'line-0')).not.toBeInViewport();
    const at = await page.locator('#pl-front .th-list').evaluate((el) => el.scrollTop);
    expect(at).toBeGreaterThan(300);
    await rows(page).last().locator('.th-main').click();
    await expect(rows(page).last()).toHaveClass(/sel/);
    expect(await page.locator('#pl-front .th-list').evaluate((el) => el.scrollTop)).toBe(at);
    await expect(page.locator('#pl-other-toggle')).toBeInViewport({ ratio: 1 });
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('phone: the folded row is there with lines of work alone; a row chosen folds the block', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const only = ledger();
  only.items = [];
  // Nothing waits on you and no task is listed: only the ledger's lines.
  const mock = await open(page, { fronts: only, tasks: { tasks: [] } });
  try {
    const toggle = page.locator('#pl-left-toggle');
    await expect(toggle).toBeVisible();
    await expect(toggle).toHaveText('要你处理 0 · 事 6');
    await expect(page.locator('#pl-left-body')).toBeHidden();
    await expect(page.locator('#pl-stream')).toContainText('早上好');
    await page.screenshot({ path: test.info().outputPath('phone-folded.png') });

    // Unfolded it takes the conversation's place, one scroll for it all.
    await toggle.tap();
    await expect(page.locator('#planner-main')).toHaveClass(/pl-left-open/);
    await expect(page.locator('#pl-center')).toBeHidden();
    await expect(rows(page).locator('.th-name')).toHaveText(['Planner 总览', '费用跟踪', '某项开发', '出差安排', '文档整理', '周报', '招聘面试']);
    await expect(page.locator('#pl-front .th-list')).toHaveCSS('overflow-y', 'visible');
    // Nothing else to list: 其他 takes no room.
    await expect(page.locator('.pl-g-other')).toBeHidden();
    // Rows are tap-sized, their "⋯" always there.
    expect((await row(page, 'cost').locator('.th-main').boundingBox()).height).toBeGreaterThanOrEqual(40);
    await expect(row(page, 'cost').locator('.tk-more')).toHaveCSS('opacity', '1');
    await page.screenshot({ path: test.info().outputPath('phone-unfolded.png') });

    // A row chosen folds the block onto what it shows; the system back
    // returns to the Planner's conversation.
    await row(page, 'cost').locator('.th-main').tap();
    await expect(page.locator('#planner-main')).not.toHaveClass(/pl-left-open/);
    await expect(page.locator('#pl-thing')).toBeVisible();
    // The header says which line this is, the left block folded away.
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await page.goBack();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    // Planner 总览 folds it too.
    await toggle.tap();
    await row(page, '').locator('.th-main').tap();
    await expect(page.locator('#planner-main')).not.toHaveClass(/pl-left-open/);
    await expect(page.locator('#pl-stream')).toBeVisible();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the drawer shows the Planner\'s own conversation and leaves the page\'s choice as it was', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const mock = await open(page);
  try {
    await row(page, 'trip').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'trip');
    await expect(page.locator('#pl-panel')).toBeVisible();

    // From another view the drawer is the Planner's conversation, not the
    // line the page had chosen; its input sends to the Planner.
    await page.click('#abnav-chat');
    await page.keyboard.press('Alt+KeyP');
    const drawer = page.locator('#planner-drawer');
    await expect(drawer).toBeVisible();
    await expect(drawer.locator('#pl-stream')).toContainText('早上好，今天有三件事在跑。');
    await expect(drawer.locator('#pl-events')).toBeVisible();
    await expect(drawer.locator('#pl-sess')).toBeHidden();
    await expect(drawer.locator('#pl-thing')).toBeHidden();
    await expect(drawer.locator('#pl-left, .th-row, #pl-panel')).toHaveCount(0);
    await expect(page.locator('#pl-panel')).toBeHidden();
    await expect(drawer.locator('#pl-target-to')).toHaveText('');
    await expect(drawer.locator('#pl-input')).toHaveAttribute('placeholder', '交代、追问…');
    await page.keyboard.press('Escape');
    await expect(drawer).toBeHidden();

    // Back on the page: the line it had chosen, shown again.
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'trip');
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(page.locator('#pl-panel')).toBeVisible();
    // Planner 总览 chosen stays chosen across the same trip.
    await row(page, '').locator('.th-main').click();
    await page.click('#abnav-chat');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', '');
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the panel\'s 会话 lists the line\'s sessions: each opens by itself over the line, with the controls its task has', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const data = tasks();
  await page.clock.install({ time: now });
  const mock = await open(page, { tasks: data });
  try {
    // The row's own "⋯" holds the ledger's record of the line, not its
    // sessions.
    await row(page, 'cost').hover();
    await row(page, 'cost').locator('.th-line .tk-more').click();
    await expect(row(page, 'cost').locator('.th-member, .fr-item, .fr-add')).toHaveCount(0);
    await row(page, 'cost').locator('.th-main').click();
    await openPanel(page, 'sess');
    await expect(page.locator('#pl-tab-sess')).toHaveText('会话3');
    const members = page.locator('#pl-panel-sess .th-member');
    // The most recently active first, each with what it is doing.
    await expect(members.locator('.th-member-t')).toHaveText(['复核', '更新并分析', '导出']);
    await expect(members.locator('.th-member-w')).toHaveText(['新结果', '等你', '在跑']);
    await expect(members.nth(0)).toHaveAttribute('data-status', 'new');
    await expect(members.nth(0).locator('.th-member-at')).toHaveText('2 分钟前');
    // The line's conversation in view looked at its new result.
    await expect.poll(() => mock.tasksSeenCalls).toContainEqual({ ids: [COST_B] });

    // A title opens that session by itself, on its raw record: the
    // expert's view, the line still lit and named before it.
    await members.nth(0).locator('.th-member-t').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_B);
    await expect(page.locator('#pl-sess-raw')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#pl-sess-thing')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');
    // The line's name in the breadcrumb goes back to its conversation.
    await page.locator('#pl-sess-thing').click();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');

    // Its own "⋯": what its card under 其他 would offer. A session the
    // list has no row of has none.
    await expect(members.nth(2).locator('.tk-more')).toHaveCount(0);
    await members.nth(1).locator('.tk-more').click();
    await expect(members.nth(1).locator('.tk-acts .tk-act')).toHaveText(['停止', '标为进行中', '标为已完成', '原始记录']);
    await members.nth(1).locator('.tk-acts .tk-done').click();
    await expect.poll(() => mock.tasksCalls).toContainEqual({ id: COST_A, state: 'done' });
    // Its controls follow the task: done, it can be reopened.
    await expect(members.nth(1).locator('.tk-acts .tk-act')).toHaveText(['重新打开', '原始记录']);
    // A read of the lists leaves the "⋯" open.
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-m1' } });
    await page.waitForTimeout(TASK_REFRESH_WAIT);
    await expect(members.nth(1).locator('.tk-acts .tk-act')).toHaveText(['重新打开', '原始记录']);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('N 件新结果 goes to the next new result: a line\'s conversation, then a card under 其他', async ({ page }) => {
  const fronts = ledger();
  const data = tasks();
  // A result on a session of no line too, and one on a line whose word
  // (等你) is about another session.
  data.tasks.find((t) => t.id === LOOSE).new = true;
  const mock = await open(page, { fronts, tasks: data });
  try {
    const news = page.locator('#pl-news [data-action="tasks-show-new"]');
    await expect(news).toHaveText('3 件新结果');
    await expect(row(page, 'cost').locator('.th-word')).toHaveText('等你');
    // The first is on the line whose row says 等你: that line's
    // conversation opens, which looks at it.
    await news.click();
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');
    // The count is in the Planner's own header: back there, the next
    // line's.
    await row(page, '').locator('.th-main').click();
    await expect(news).toHaveText('2 件新结果');
    await news.click();
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'dev');
    await row(page, '').locator('.th-main').click();
    await expect(news).toHaveText('1 件新结果');
    expect(mock.tasksSeenCalls).toEqual([{ ids: [COST_B] }, { ids: [DEV_A] }]);
    // What is left is a card under 其他: unfolded around it, in view, lit.
    await expect(page.locator('#pl-other')).toBeHidden();
    await news.click();
    const card = page.locator('#pl-task .tk-card[data-id="' + LOOSE + '"]');
    await expect(card).toBeInViewport();
    await expect(card).toHaveClass(/inbox-lit/);
    await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'true');
  } finally {
    mock.server.close();
  }
});

// The session list's row of a dispatched session, for its header.
const listed = (k, title) => ({ key: k, state: 'ready', platform: 'task', purpose: 'task', agent: 'general', cli_name: 'claude', cli_version: '2.1.0', node: 'local', user_label: title, purpose_title: title, last_prompt: title, workspace: '/tmp/ws', project: 'ws', last_active: now - 3 * M, health: { state: 'idle', since: now - 3 * M } });
const sessionsOf = (...list) => ({ sessions: list, stats: { total: list.length, running: 0, ready: list.length, active: list.length, uptime: '1h', backend: 'cc', max_procs: 20, default_workspace: '/tmp', agents: ['general'], projects: [], version: 1 } });

for (const from of ['header', 'drawer']) {
  test('with the page never opened before, a line\'s session opens as its line from ' + (from === 'header' ? '在 Planner 中查看' : 'a report line in the drawer'), async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    const page = await ctx.newPage();
    const mock = await startMockServer({
      ws: true, planner, inbox: noInbox(), tasks: tasks(), fronts: ledger(), keyEvents: keyEvents(), sessions: sessionsOf(listed(DEV_B, '跑测试')),
      plannerEvents: [{ type: 'system', summary: '📨 ' + DEV_B + ' 汇报：进度 · 测试跑到一半', time: now - 4 * M }],
    });
    try {
      // The report line as a row of its own, not folded among the 动态.
      await page.addInitScript(() => localStorage.setItem('nz:plannerLayer', '"all"'));
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      // The Planner page has not been opened in this tab: its ledger is
      // read only as the link opens it.
      if (from === 'header') {
        await openSessionCard(page, page.locator('.session-card[data-key="' + DEV_B + '"]'));
        await page.locator('#header-task .tk-reveal').click();
      } else {
        await page.keyboard.press('Alt+KeyP');
        await page.locator('#planner-drawer .pl-report').first().click();
      }
      await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
      // The line it is one of, its row lit.
      await expect(page.locator('#pl-thing')).toBeVisible();
      await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
      await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'dev');
      await expect(page.locator('#pl-sess')).toBeHidden();
      // Not listed among 其他's sessions, before the ledger came or after.
      await openOther(page, 'sess');
      await expect(page.locator('#pl-task .tk-sec-sess .tk-title')).toHaveText(['没挂到事上的会话']);
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

// The morning brief names the line a question or a new result is about as
// a link (#planner&thing=<line id>[&at=<session key>], notify.js): it opens
// the Planner page on that line's conversation, from another view and as
// the dashboard loads; a line the ledger no longer lists is said to be
// over.
test('a link to a line opens the Planner page on that line\'s conversation', async ({ page }) => {
  const mock = await open(page);
  try {
    await page.click('#abnav-chat');
    await expect(page.locator('body')).not.toHaveClass(/nz-view-planner/);
    await page.evaluate(async () => {
      const { nzBus } = await import('/static/nz_util.js');
      window.__things = [];
      nzBus.addEventListener('planner:thing', (e) => window.__things.push(e.detail));
    });
    await page.evaluate((k) => { location.hash = 'planner&thing=cost&at=' + encodeURIComponent(k); }, COST_B);
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');
    // The session the link names is the one the line is brought to.
    expect((await page.evaluate(() => window.__things)).at(-1)).toEqual({ id: 'cost', name: '费用跟踪', key: COST_B, gone: false });
    expect(await page.evaluate(() => location.hash)).toBe('');

    // A line that is over since the brief was written.
    await page.evaluate(() => { location.hash = 'planner&thing=gone-line'; });
    await expect(page.locator('#toast')).toHaveText('这件事已经结束，或不在台账里');
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');

    // As the dashboard loads (a link opened in a tab of its own).
    await page.goto('about:blank');
    await page.goto(mock.url + '/dashboard#planner&thing=trip');
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
    await expect(page.locator('#pl-thing-name')).toHaveText('出差安排');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'trip');
  } finally {
    mock.server.close();
  }
});

// A link in a brief is followed on the page the brief is on: the renderer
// opens every link in a new tab, which for a link into the dashboard would
// load it a second time. The line a result is of, the card of a question
// the Planner asked, a session on no line; desktop and phone.
for (const vp of [{ name: 'desktop', width: 1440, height: 900 }, { name: 'phone', width: 390, height: 844, isMobile: true, hasTouch: true }]) {
  test(vp.name + ': a brief\'s links into the dashboard are followed on this page, in no new tab', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const day = new Date(now);
    const box = withAsk({ id: 'in_p1', kind: 'question', level: 'timely', unit: 'planner:bg', title: '每周一查一次费用，做成例行任务？', created: iso(now - 30 * M), state: 'open', source: 'habit:x' });
    const brief = {
      day: day.getFullYear() + '-' + String(day.getMonth() + 1).padStart(2, '0') + '-' + String(day.getDate()).padStart(2, '0'), at: iso(now - 10 * M), sent: true, counts: { waiting: 1, results: 2 },
      markdown: '自 11/3 08:30 以来：要你定 1 · 新结果 2\n\n### 要你定的（1）\n- [每周一查一次费用，做成例行任务？](#planner&item=in_p1) · 已等 30 分钟\n' +
        '\n### 新结果（2）\n- [「费用跟踪」](#planner&thing=cost&at=' + encodeURIComponent(COST_B) + ') · 复核\n- [没挂到事上的会话](#session=' + encodeURIComponent(LOOSE) + ')\n',
    };
    const mock = await open(page, { inbox: box, plannerBriefs: [brief], sessions: sessionsOf(listed(LOOSE, '没挂到事上的会话')) });
    try {
      const links = page.locator('#pl-stream > .pl-brief .md a.md-link');
      await expect(links).toHaveText(['每周一查一次费用，做成例行任务？', '「费用跟踪」', '没挂到事上的会话']);

      // The Planner's own question: its card, lit, the phone's folded left
      // block opened for it.
      await links.nth(0).click();
      await expect(page.locator('#pl-wait .pl-card[data-id="in_p1"]')).toHaveClass(/inbox-lit/);
      await expect(page.locator('#pl-wait .pl-card[data-id="in_p1"]')).toBeInViewport();
      expect(await page.evaluate(() => location.hash)).toBe('');
      expect(ctx.pages()).toHaveLength(1);
      if (vp.isMobile) await page.locator('#pl-left-toggle').click();

      // A modified click is the browser's: the link opens beside the page.
      const [tab] = await Promise.all([ctx.waitForEvent('page'), links.nth(1).click({ modifiers: ['Shift'] })]);
      await expect.poll(() => tab.url()).toContain('#planner&thing=cost');
      await tab.close();

      // A session on no line opens as a session does.
      await links.nth(2).click();
      await expect(page.locator('body')).not.toHaveClass(/nz-view-planner/);
      expect(ctx.pages()).toHaveLength(1);

      // The line a result is of: its conversation, in place of the
      // Planner's own.
      if (vp.isMobile) await page.click('[data-action="mobile-back"]');
      await page.click('#abnav-planner');
      await links.nth(1).click();
      await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪');
      await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');
      expect(await page.evaluate(() => location.hash)).toBe('');
      expect(ctx.pages()).toHaveLength(1);
      await page.screenshot({ path: test.info().outputPath('brief-link-thing-' + vp.name + '.png') });
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

test('with the page never opened before, a session that moved on since its header read it still opens as its line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  const data = tasks();
  const mock = await startMockServer({
    ws: true, planner, inbox: noInbox(), tasks: data, fronts: ledger(), keyEvents: keyEvents(), sessions: sessionsOf(listed(DEV_B, '跑测试')),
  });
  // The ledger answers slower than the tasks do (it asks every session what
  // it is doing).
  await page.route('**/api/planner/fronts', async (route) => {
    await new Promise((r) => setTimeout(r, 400));
    route.continue().catch(() => {});
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await openSessionCard(page, page.locator('.session-card[data-key="' + DEV_B + '"]'));
    await expect(page.locator('#header-task .tk-badge')).toHaveText('在跑');
    // Its turn ended since: the page's opening reads the tasks changed,
    // which reads the ledger a second time while the first is on its way.
    const t = data.tasks.find((x) => x.id === DEV_B);
    t.health = 'idle';
    t.live.running = false;
    await page.locator('#header-task .tk-reveal').click();
    await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'dev');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('the session fixing a patrol finding is under its finding, not among 其他\'s sessions', async ({ page }) => {
  const FIX = key('fix1');
  const fronts = ledger();
  fronts.items.push({ id: 'i0000007', text: '重试没有上限', from: 'patrol', source: 'patrol:dp_1', workspace: 'ws_aa11bb22', created: iso(now - 50 * M) });
  fronts.findings = { dp_1: { kind: 'bug', size: 'S', confidence: 'high', state: 'dispatched', impact: '出错时会一直重试', fix: '加一个上限', evidence: [{ text: 'retry.go:12' }] } };
  fronts.loose = [{ key: FIX, title: '给重试加上限', live: true, status: 'new', task: 'doing', finding: 'dp_1', last_active: iso(now - 6 * M) }, { key: LOOSE, title: '没挂到事上的会话', live: true, status: 'idle', task: 'doing', last_active: iso(now - 8 * M) }];
  const data = tasks();
  data.tasks.push(session(FIX, '给重试加上限', { new: true, result_at: iso(now - 6 * M) }));
  const mock = await open(page, { fronts, tasks: data, keyEvents: { ...keyEvents(), [FIX]: events('上限加好了，PR 已开') } });
  try {
    // 其他's line counts it with the patrol's, and says a result is inside.
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 2 · 未归 1 · 会话 1 · 待办 1 · 已完成 1');
    await expect(page.locator('#pl-other-sum .tk-new')).toHaveCount(1);
    await openOther(page, 'sess', 'patrol');
    await expect(page.locator('#pl-task .tk-sec-sess .tk-title')).toHaveText(['没挂到事上的会话']);
    await expect(page.locator('#pl-task .tk-card[data-id="' + FIX + '"]')).toHaveCount(0);
    // Its finding's row says what it is doing; the fold's heading has the dot.
    const item = page.locator('#pl-items .fr-item[data-id="i0000007"]');
    await expect(item.locator('.fr-word')).toHaveText('新结果');
    await expect(page.locator('#pl-items .fr-patrol-h .tk-new')).toHaveCount(1);
    await expect(page.locator('#pl-items .fr-item[data-id="i0000004"] .fr-word')).toHaveCount(0);
    // Opened, the finding lists it: its title opens the session.
    await item.locator('.fr-item-more').click();
    const m = item.locator('.th-member');
    await expect(m.locator('.th-member-t')).toHaveText('给重试加上限');
    await expect(m.locator('.th-member-w')).toHaveText('新结果');
    await m.locator('.tk-more').click();
    await expect(m.locator('.tk-acts .tk-act')).toHaveText(['停止', '标为已完成', '原始记录']);

    // N 件新结果 once the lines' are looked at: the finding, unfolded and lit.
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const news = page.locator('#pl-news [data-action="tasks-show-new"]');
    await expect(news).toHaveText('3 件新结果');
    await news.click();
    await row(page, '').locator('.th-main').click();
    await expect(news).toHaveText('2 件新结果');
    await news.click();
    await row(page, '').locator('.th-main').click();
    await expect(news).toHaveText('1 件新结果');
    await news.click();
    await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'true');
    await expect(item).toBeInViewport();
    await expect(item).toHaveClass(/inbox-lit/);
    await expect(item).toHaveClass(/fr-item-open/);
    await item.locator('.th-member-t').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', FIX);
    await expect(page.locator('#pl-sess-stream')).toContainText('上限加好了，PR 已开');
    await expect(news).toBeHidden();
  } finally {
    mock.server.close();
  }
});

test('lines with no session yet: each is its own empty conversation, and keeps what you typed for it', async ({ page }) => {
  const fronts = ledger();
  fronts.fronts.push(line('move', '迁移评估'));
  const mock = await open(page, { fronts });
  try {
    const input = page.locator('#pl-input');
    await expect(input).toHaveAttribute('placeholder', '交代、追问…');
    await row(page, 'hire').locator('.th-main').click();
    await expect(page.locator('#pl-thing-stream .pl-empty')).toHaveText('还没有会话；在下面说一句，Planner 会接着办');
    // The box speaks to the line, and starts empty: nothing is written
    // for you.
    await expect(input).toHaveAttribute('placeholder', '对「招聘面试」说…');
    await expect(input).toHaveValue('');
    await input.fill('约下周面试');
    // Another one: its own box.
    await row(page, 'move').locator('.th-main').click();
    await expect(input).toHaveAttribute('placeholder', '对「迁移评估」说…');
    await expect(input).toHaveValue('');
    // The Planner's own, and back: each kept what was typed for it.
    await row(page, '').locator('.th-main').click();
    await expect(input).toHaveAttribute('placeholder', '交代、追问…');
    await expect(input).toHaveValue('');
    await input.fill('先别动招聘的事');
    await row(page, 'hire').locator('.th-main').click();
    await expect(input).toHaveValue('约下周面试');
    await row(page, '').locator('.th-main').click();
    await expect(input).toHaveValue('先别动招聘的事');
    expect(mock.plannerSendCalls).toEqual([]);
    expect(mock.frontSendCalls).toEqual([]);
  } finally {
    mock.server.close();
  }
});

test('a failed read of the tasks says so, and leaves what the last one listed', async ({ page }) => {
  let fail = true;
  await page.route('**/api/tasks', (route) => (fail ? route.fulfill({ status: 500, body: 'boom' }) : route.continue()));
  const mock = await open(page);
  try {
    // Never read: 其他 says so rather than leaving the tasks out as none.
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 1 · 任务没读到');
    await page.locator('#pl-other-toggle').click();
    await expect(page.locator('#pl-task .pl-none')).toHaveText('任务没读到，稍后重试');
    // Read: the folds.
    fail = false;
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-f1' } });
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 1 · 会话 1 · 待办 1 · 已完成 1', { timeout: 10000 });
    await openOther(page, 'sess');
    await expect(page.locator('#pl-task .tk-sec-sess .tk-card')).toHaveCount(1);
    // A later read failing leaves them as they were.
    fail = true;
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-f2' } });
    await page.waitForTimeout(TASK_REFRESH_WAIT);
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 1 · 会话 1 · 待办 1 · 已完成 1');
    await expect(page.locator('#pl-task .tk-sec-sess .tk-card')).toHaveCount(1);
    await expect(page.locator('#pl-task [data-action="tasks-fold"]')).toHaveCount(3);
  } finally {
    mock.server.close();
  }
});

test('off the Planner page a task moving on does not read the ledger again', async ({ page }) => {
  const data = tasks();
  let reads = 0;
  await page.route('**/api/planner/fronts', (route) => { if (route.request().method() === 'GET') reads++; route.continue(); });
  const mock = await open(page, { tasks: data, sessions: sessionsOf(listed(TRIP_A, '订票')) });
  try {
    await expect(row(page, 'trip').locator('.th-word')).toHaveText('在跑 2');
    // On the page a session's turn ending reads it.
    const before = reads;
    data.tasks.find((t) => t.id === TRIP_A).live.running = false;
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: TRIP_A, state: 'ready' });
    await expect.poll(() => reads).toBe(before + 1);
    // In the 会话 view, on that session (its header reads the tasks): the
    // tasks are read, the ledger is not.
    await page.click('#abnav-chat');
    await openSessionCard(page, page.locator('.session-card[data-key="' + TRIP_A + '"]'));
    await expect(page.locator('#header-task .tk-badge')).toBeVisible();
    const off = reads;
    data.tasks.find((t) => t.id === TRIP_A).live.running = true;
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: TRIP_A, state: 'running' });
    await expect(page.locator('#header-task .tk-badge')).toHaveText('在跑');
    expect(reads).toBe(off);
    // Back on the page it is read as the page opens.
    await page.click('#abnav-planner');
    await expect.poll(() => reads).toBe(off + 1);
  } finally {
    mock.server.close();
  }
});

test('a row opens at once while the ledger is being read again; a later choice is not overtaken', async ({ page }) => {
  // hold keeps the reads of the ledger out while set.
  let hold = null;
  await page.route('**/api/planner/fronts', async (route) => { if (hold) await hold; await route.continue().catch(() => {}); });
  const fronts = ledger();
  const mock = await open(page, { fronts });
  let release;
  try {
    await expect(row(page, 'cost').locator('.th-name')).toHaveText('费用跟踪');
    hold = new Promise((r) => { release = r; });
    // A Planner turn ended: the ledger is asked for, and does not answer.
    const asked = page.waitForRequest((q) => q.url().endsWith('/api/planner/fronts'));
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'th-hold' } });
    await asked;
    await row(page, 'cost').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('费用跟踪', { timeout: 1500 });
    await row(page, '').locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeHidden({ timeout: 1500 });

    // A line the page has not read yet waits for the ledger; choosing
    // another row meanwhile is what stands.
    fronts.fronts.push(line('fresh', '刚建的事'));
    await page.evaluate(async () => { const m = await import('/static/fronts.js'); window.__late = m.openThingRead('fresh'); });
    await row(page, 'dev').locator('.th-main').click();
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发', { timeout: 1500 });
    hold = null;
    release();
    await page.evaluate(() => window.__late);
    await expect(row(page, 'fresh')).toHaveCount(1);
    await expect(page.locator('#pl-thing-name')).toHaveText('某项开发');
  } finally {
    if (release) release();
    mock.server.close();
  }
});
