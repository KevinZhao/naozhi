// E2E: the Planner page's left column in three parts (planner RFC §15.24 ③,
// D146): 要你处理, 进行中的事 — "Planner 总览" and a row per line of work,
// each with one word for where it stands — and 其他, one line until
// unfolded. A row chosen shows in the middle column (for now its most
// recently active session) and is lit; "Planner 总览" goes back. A
// dispatched session's question with no answers to pick from takes a reply
// on its card, sent to that session. The column does not scroll as a whole;
// a phone folds it into one row that is there with lines of work alone; the
// drawer shows the Planner's own conversation and leaves the page's choice
// as it was.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openOther } = require('./planner_left');

const PLANNER = 'planner:main';
const now = Date.now();
const M = 60000;
const iso = (ms) => new Date(ms).toISOString();
const planner = { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: { ws_aa11bb22: 'gateway' } };
const noInbox = () => ({ open: [], closed: [], counts: { open: 0, badge: 0 } });

const key = (n) => 'task:' + n + '000000000000'.slice(n.length);
const COST_A = key('cost1');
const COST_B = key('cost2');
const DEV_A = key('dev1');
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
      // A result and a running one: 新结果 before 在跑.
      line('dev', '某项开发', { members: [member(DEV_A, 'new', '写接口', 3), member(key('dev2'), 'running', '跑测试', 4)] }),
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
    session(TRIP_A, '订票', { health: 'active', live: { running: true, activity: 'WebFetch', last_active: iso(now - M) } }),
    session(LOOSE, '没挂到事上的会话', { live: { running: false, reply: '整理完了', last_active: iso(now - 8 * M) } }),
    { id: 'pr_1', kind: 'promise', title: '会后把结论发给同事', state: 'doing', at: iso(now - 30 * M), created: iso(now - 90 * M) },
    session(key('old'), '做完的会话', { state: 'done', by: 'planner', why: '它汇报已完成' }),
  ] };
}

const events = (text) => [{ type: 'user', detail: '开始吧', time: now - 20 * M, uuid: 'u-' + text }, { type: 'text', detail: text, time: now - 19 * M, uuid: 't-' + text }];
const keyEvents = () => ({ [COST_A]: events('金额核对到第三页'), [COST_B]: events('复核完了，两处对不上'), [DEV_A]: events('接口写好了'), [TRIP_A]: events('在查航班'), [LOOSE]: events('整理完了') });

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

    // A line: its most recently active session opens in the middle column.
    await row(page, 'cost').locator('.th-main').click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_B);
    await expect(page.locator('#pl-sess-stream')).toContainText('复核完了，两处对不上');
    await expect(sel).toHaveCount(1);
    await expect(sel).toHaveAttribute('data-id', 'cost');
    await expect(row(page, 'cost').locator('.th-main')).toHaveAttribute('aria-current', 'true');
    await expect(row(page, 'cost').locator('.th-main')).toBeFocused();
    expect(await told()).toEqual([{ id: 'cost', name: '费用跟踪', key: COST_B }]);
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
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', TRIP_A);
    await expect(sel).toHaveAttribute('data-id', 'trip');

    // Planner 总览 goes back to the Planner's conversation.
    await row(page, '').locator('.th-main').click();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-events')).toBeVisible();
    await expect(sel).toHaveAttribute('data-id', '');
    expect((await told()).at(-1)).toEqual({ id: '', name: '', key: '' });

    // A line with no session yet: the Planner takes it up, on your word.
    await row(page, 'hire').locator('.th-main').click();
    await expect(page.locator('#pl-sess')).toBeHidden();
    await expect(page.locator('#pl-input')).toHaveValue('继续「招聘面试」');
    await expect(page.locator('#pl-input')).toBeFocused();
    await expect(sel).toHaveAttribute('data-id', '');
    expect((await told()).at(-1)).toEqual({ id: 'hire', name: '招聘面试', key: '' });
    expect(mock.plannerSendCalls).toEqual([]);
    await page.locator('#pl-input').fill('');

    // A line's session opened from elsewhere lights its line; the
    // breadcrumb back to the Planner lights Planner 总览 again.
    await row(page, 'cost').hover();
    await row(page, 'cost').locator('.tk-more').click();
    await row(page, 'cost').locator('button.fr-src').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_A);
    await expect(sel).toHaveAttribute('data-id', 'cost');
    await page.click('#pl-sess .pl-crumb [data-action="planner-close-session"]');
    await expect(sel).toHaveAttribute('data-id', '');
    // A session of no line lights no row.
    await openOther(page, 'sess');
    await page.locator('#pl-task .tk-card[data-id="' + LOOSE + '"] .tk-open').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', LOOSE);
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
    fronts.fronts[1].members[0].status = 'idle';
    // Choosing the line opens the session with the result: that looks at it.
    await row(page, 'dev').locator('.th-main').click();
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
    await expect(row(page, 'cost').locator('.fr-item')).toHaveCount(2);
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
    await expect(row(page, 'cost').locator('.fr-item')).toHaveCount(2);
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
    // It says who waits, not where to go and answer.
    await expect(card.locator('.pl-card-why')).toHaveText('派出的任务在等你决定');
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
    expect(mock.frontSendCalls).toEqual([{ key: COST_A, text: '保留第二版' }]);

    // Sent: to that session by its key, the words as typed; the card says
    // so at once and stays until the gateway closes it.
    delete send.fail;
    await card.locator('.pl-reply [type="submit"]').click();
    await expect(card.locator('.pl-replied')).toHaveText('已回复保留第二版');
    await expect(card.locator('.pl-reply')).toHaveCount(0);
    expect(mock.frontSendCalls.at(-1)).toEqual({ key: COST_A, text: '保留第二版' });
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

    // The card's title opens the line of work it is about, on that session.
    await card.locator('button.pl-card-title').click();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_A);
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'cost');

    // The gateway closes the question once that session ends a turn after
    // the reply: the card goes with it.
    box.open = box.open.filter((it) => it.id !== 'in_r1');
    box.counts = { open: 2, badge: 2 };
    for (const c of mock.wsConnections) c.send({ type: 'inbox_count', open: 2, badge: 2 });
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
  mock = await open(page, { inbox: box, frontSend: {} });
  try {
    await expect(page.locator('#pl-wait .pl-card[data-id="in_r1"] .pl-reply input')).toBeVisible();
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
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', COST_B);
    await page.goBack();
    await expect(page.locator('#pl-sess')).toBeHidden();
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
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', TRIP_A);
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'trip');

    // From another view the drawer is the Planner's conversation, not the
    // line the page had chosen; its input sends to the Planner.
    await page.click('#abnav-chat');
    await page.keyboard.press('Alt+KeyP');
    const drawer = page.locator('#planner-drawer');
    await expect(drawer).toBeVisible();
    await expect(drawer.locator('#pl-stream')).toContainText('早上好，今天有三件事在跑。');
    await expect(drawer.locator('#pl-events')).toBeVisible();
    await expect(drawer.locator('#pl-sess')).toBeHidden();
    await expect(drawer.locator('#pl-left, .th-row')).toHaveCount(0);
    await expect(drawer.locator('#pl-target-to')).toHaveText('');
    await page.keyboard.press('Escape');
    await expect(drawer).toBeHidden();

    // Back on the page: the line it had chosen, shown again.
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', 'trip');
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', TRIP_A);
    // Planner 总览 chosen stays chosen across the same trip.
    await row(page, '').locator('.th-main').click();
    await page.click('#abnav-chat');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-front .th-row.sel')).toHaveAttribute('data-id', '');
    await expect(page.locator('#pl-sess')).toBeHidden();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
