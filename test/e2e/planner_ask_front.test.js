// E2E: the Planner's question about a line of work (planner RFC §15.24,
// D151): what waits on your word on one thing, put as one card with the
// answer the Planner would pick first and why.
//
// In 要你处理 the card names the line beside its kind, keeps its answers (it
// is not folded to "在对话底部回答" as the Planner's other questions are,
// nor repeated at the end of the Planner's own conversation), and its title
// opens the line. The line's row says 等你. The same card stands in the
// line's conversation at the time it was asked and answers there: an answer
// given in either place takes the card off 要你处理 and leaves it closed in
// the conversation, saying what you picked. One you settled yourself (you
// said what you wanted in the line's conversation, or ended the line) is
// cleared from 要你处理 with no expired card left there (D153): the line's
// conversation and its 活动 keep what was asked and why it closed.
const fs = require('fs');
const path = require('path');
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const PLANNER = 'planner:main';
const now = Date.now();
const M = 60000;
const iso = (ms) => new Date(ms).toISOString();
const t = (ago) => now - ago * M;
const planner = { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: {} };

const A = 'task:costa0000001';
const ASK = 'in_cost';
const PLAIN = 'in_plain';
const TRIP = 'in_trip';

// SHOTS, when set, is a directory the screenshots are also copied to.
const SHOTS = process.env.NAOZHI_SHOTS || '';
async function shot(page, name) {
  const file = test.info().outputPath(name + '.png');
  await page.screenshot({ path: file });
  if (SHOTS) {
    fs.mkdirSync(SHOTS, { recursive: true });
    fs.copyFileSync(file, path.join(SHOTS, name + '.png'));
  }
}

const member = (key, title, status, ago) => ({ key, title, live: true, status, task: 'doing', last_active: iso(t(ago)) });
const ev = (uuid, type, time, text, extra) => ({ uuid, type, time, summary: text.slice(0, 80), detail: text, ...extra });

// 费用跟踪 has a session, idle, and nothing in the ledger saying it waits on
// you: only the question makes its row say so. 出差安排 has no session.
function ledger() {
  return {
    writable: true,
    fronts: [
      { id: 'cost', name: '费用跟踪', state: '十月账单核完了', next: '处理多出的实例', sessions: [A], created: iso(t(3000)), updated: iso(t(10)),
        members: [member(A, '更新并分析', 'idle', 30)] },
      { id: 'trip', name: '出差安排', sessions: [], created: iso(t(3000)), updated: iso(t(300)), members: [] },
    ],
    items: [{ id: 'i0000001', text: '多出的 3 台实例等你定退不退', from: 'report', front: 'cost', source: A, created: iso(t(50)) }],
    loose: [],
  };
}

const session = (id, title, extra) => ({ id, kind: 'session', title, state: 'doing', by: 'health', health: 'idle', at: iso(t(5)), created: iso(t(180)), ...extra });
const tasks = () => ({ tasks: [session(A, '更新并分析')] });

const talk = () => ({ cost: { entries: [
  { key: A, title: '更新并分析', kind: 'brief', time: t(200), event: ev('a-b', 'user', t(200), '更新十月的费用表并分析环比变化。', { source: 'planner' }) },
  { key: A, title: '更新并分析', kind: 'reply', time: t(40), event: ev('a-r1', 'text', t(40), '十月多出 3 台实例，7 天没有流量。退不退等你定。') },
] } });

const ask = (id, source, title, actions, extra) => ({
  id, kind: 'question', level: 'timely', unit: PLANNER, title, why: 'Planner 问你', source, created: iso(t(20)), state: 'open',
  decision: { handler: 'ask', actions }, ...extra,
});

// Three questions of the Planner's: one about 费用跟踪 with the answer it
// would pick first and why, one about 出差安排 asked later, one about no
// line.
function inbox() {
  const open = [
    ask(ASK, 'ask:front:cost', '11 月多出的 3 台实例退不退？', ['退掉', '留到月底', '先不动'], { why: '它们 7 天没有流量，退掉每月省 40%' }),
    ask(TRIP, 'ask:front:trip', '周三的航班改不改签？', ['改到周四', '不改'], { created: iso(t(8)), why: '周三下午的会改期了' }),
    ask(PLAIN, 'ask:r1', '今天发版吗？', ['发', '不发'], { created: iso(t(15)) }),
  ];
  return { open, closed: [], counts: { open: open.length, badge: open.length } };
}

async function open(page, overrides) {
  const mock = await startMockServer({
    ws: true, planner, inbox: inbox(), tasks: tasks(), fronts: ledger(), frontTalk: talk(), frontSend: {},
    plannerEvents: [{ type: 'text', detail: '早上好。', time: t(400), uuid: 'pl-t0' }],
    ...overrides,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  await expect(page.locator('#pl-front .th-row[data-id="cost"]')).toHaveCount(1);
  return mock;
}

const row = (page, id) => page.locator('#pl-front .th-row[data-id="' + id + '"]');
const card = (page, id) => page.locator('#pl-wait .pl-card[data-id="' + id + '"]');
const stream = (page) => page.locator('#pl-thing-stream');
const asked = (page, id) => stream(page).locator('.tt-q[data-item="' + id + '"]');

test('a question about a line names it in 要你处理, opens it, and answers in its conversation', async ({ page }) => {
  await page.setViewportSize({ width: 1512, height: 900 });
  const mock = await open(page);
  try {
    // 要你处理: the line beside the kind, the reason under the title, the
    // answers on the card, the one put forward first.
    const c = card(page, ASK);
    await expect(c.locator('.pl-kind')).toHaveText('提问');
    await expect(c.locator('.pl-kind-of')).toHaveText('费用跟踪');
    await expect(c.locator('.pl-card-title')).toHaveText('11 月多出的 3 台实例退不退？');
    await expect(c.locator('.pl-card-why')).toHaveText('它们 7 天没有流量，退掉每月省 40%');
    await expect(c.locator('.pl-card-acts button')).toHaveText(['退掉', '留到月底', '先不动']);
    await expect(c.locator('.pl-card-acts button').first()).toHaveClass(/\bpri\b/);
    await expect(c.locator('.pl-card-acts button.pri')).toHaveCount(1);
    await expect(c.locator('.pl-card-acts button').first()).toBeVisible();
    // Not folded to the line that points at the Planner's conversation, as
    // its question about no line is; nor repeated there.
    await expect(c).not.toHaveClass(/pl-card-mine/);
    await expect(card(page, PLAIN)).toHaveClass(/pl-card-mine/);
    await expect(page.locator('#pl-cards .pl-card')).toHaveCount(1);
    await expect(page.locator('#pl-cards .pl-card[data-id="' + PLAIN + '"]')).toHaveCount(1);
    await expect(page.locator('.pl-pin').first()).toHaveText('要你决定 1');
    // Each line asked about says 等你, whatever its sessions do.
    await expect(row(page, 'cost').locator('.th-word')).toHaveText('等你');
    await expect(row(page, 'trip').locator('.th-word')).toHaveText('等你');
    await shot(page, 'ask-front-left');

    // The title opens the line: its conversation holds the card, after the
    // reply that left the question, with the same answers.
    await c.locator('button.pl-card-title').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    const q = asked(page, ASK);
    await expect(q).toHaveAttribute('data-state', 'open');
    await expect(q.locator('.pl-kind')).toHaveText('Planner 问你');
    await expect(q.locator('.pl-card-title')).toHaveText('11 月多出的 3 台实例退不退？');
    await expect(q.locator('.pl-card-why')).toHaveText('它们 7 天没有流量，退掉每月省 40%');
    await expect(q.locator('.pl-card-acts button')).toHaveText(['退掉', '留到月底', '先不动']);
    await expect(q.locator('.pl-card-acts button').first()).toHaveClass(/\bpri\b/);
    // Only this line's question: not the other line's, not the one about none.
    await expect(stream(page).locator('.tt-q')).toHaveCount(1);
    const order = await stream(page).evaluate((box) => [...box.querySelectorAll(':scope > .tt-e')].map((e) => (e.matches('.tt-q') ? 'question' : e.matches('.tt-brief') ? 'brief' : 'reply')));
    expect(order).toEqual(['brief', 'reply', 'question']);
    await shot(page, 'ask-front-thing');

    // Answered in the conversation: the item is answered once, the card
    // leaves 要你处理, and here it stays, closed, saying what you picked.
    await q.locator('.pl-card-acts button', { hasText: '留到月底' }).click();
    await expect.poll(() => mock.inboxCalls).toEqual([{ path: '/api/inbox/decide', method: 'POST', body: { id: ASK, action: '留到月底' } }]);
    await expect(card(page, ASK)).toHaveCount(0);
    await expect(asked(page, ASK)).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, ASK).locator('.tt-q-done')).toHaveText('你选了留到月底');
    await expect(asked(page, ASK).locator('.pl-card-acts')).toHaveCount(0);
    await expect(stream(page).locator('.tt-q')).toHaveCount(1);
    // The line no longer waits on you; the other still does.
    await expect(row(page, 'cost').locator('.th-word')).toHaveCount(0);
    await expect(row(page, 'trip').locator('.th-word')).toHaveText('等你');
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 2');
    await shot(page, 'ask-front-answered');
  } finally {
    await mock.server.close();
  }
});

test('answered in 要你处理, the card in the line\'s conversation follows', async ({ page }) => {
  await page.setViewportSize({ width: 1512, height: 900 });
  const mock = await open(page);
  try {
    await row(page, 'trip').locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    // A line with no session yet has its question all the same.
    const q = asked(page, TRIP);
    await expect(q).toHaveAttribute('data-state', 'open');
    await expect(q.locator('.pl-card-acts button')).toHaveText(['改到周四', '不改']);
    await expect(stream(page).locator('.pl-empty')).toHaveCount(0);

    // The left column's card answers the same item.
    await card(page, TRIP).locator('.pl-card-acts button', { hasText: '不改' }).click();
    await expect.poll(() => mock.inboxCalls).toEqual([{ path: '/api/inbox/decide', method: 'POST', body: { id: TRIP, action: '不改' } }]);
    await expect(card(page, TRIP)).toHaveCount(0);
    await expect(asked(page, TRIP)).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, TRIP).locator('.tt-q-done')).toHaveText('你选了不改');
    await expect(row(page, 'trip').locator('.th-word')).toHaveCount(0);
  } finally {
    await mock.server.close();
  }
});

test('a question you settled by speaking is cleared from 要你处理; the conversation and 活动 keep it', async ({ page }) => {
  await page.setViewportSize({ width: 1512, height: 900 });
  const box = inbox();
  // The gateway answers the first as expired (you wrote to a session of the
  // line since it was asked).
  box.open[0].expire = '你已在对话里说了';
  const mock = await open(page, { inbox: box, frontActivity: { cost: [
    { id: 'n1', time: iso(t(20)), kind: 'ask', text: '提问：11 月多出的 3 台实例退不退？', why: '' },
  ] } });
  try {
    await card(page, ASK).locator('button.pl-card-title').click();
    await expect(asked(page, ASK)).toHaveAttribute('data-state', 'open');
    await asked(page, ASK).locator('.pl-card-acts button', { hasText: '退掉' }).click();
    // The answer was not sent, and the page says why.
    await expect(page.locator('#toast')).toHaveText('这条提问已过期（你已在对话里说了），回答没有送出');
    await expect(asked(page, ASK)).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, ASK).locator('.pl-card-title')).toHaveText('11 月多出的 3 台实例退不退？');
    await expect(asked(page, ASK).locator('.tt-q-done')).toHaveText('没有回答：你已在对话里说了');
    await expect(asked(page, ASK).locator('.pl-card-acts')).toHaveCount(0);
    // 要你处理 has no card left of it, open or expired: you said what you
    // wanted yourself. The line no longer waits on you; the other two
    // questions still do.
    await expect(page.locator('#pl-wait .pl-card[data-id="' + ASK + '"]')).toHaveCount(0);
    await expect(page.locator('#pl-wait .pl-card-expired')).toHaveCount(0);
    await expect(page.locator('#pl-wait-h')).toHaveText('要你处理 2');
    await expect(row(page, 'cost').locator('.th-word')).toHaveCount(0);
    await shot(page, 'ask-front-settled');
    // 活动 keeps what was asked and why it closed, the latest first.
    await page.click('#pl-tab-act');
    await expect(page.locator('#pl-panel-act .act-row .act-text')).toHaveText(['已关闭（你已在对话里说了）', '提问：11 月多出的 3 台实例退不退？']);
    await shot(page, 'ask-front-settled-activity');

    // Closed with "×" in 要你处理: the conversation's card closes too.
    await row(page, 'trip').locator('.th-main').click();
    await expect(asked(page, TRIP)).toHaveAttribute('data-state', 'open');
    await card(page, TRIP).locator('.pl-close').click();
    await expect(asked(page, TRIP)).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, TRIP).locator('.tt-q-done')).toHaveText('已关闭，没有回答');
  } finally {
    await mock.server.close();
  }
});

test('a line\'s questions the gateway closed quietly are no cards in 要你处理; the line keeps them', async ({ page }) => {
  await page.setViewportSize({ width: 1512, height: 900 });
  const box = inbox();
  const gone = (id, source, title, why, extra) => Object.assign(ask(id, source, title, ['是', '否'], { created: iso(t(1500)) }),
    { state: 'closed', closed_by: 'auto', closed_at: iso(t(21)), closed_why: why }, extra);
  // Closed quietly (the gateway's `quiet`): yesterday's question about
  // 费用跟踪, never answered, that gave way to today's; one you settled by
  // speaking in the line's conversation; one about a line that ended since.
  // A question about a session that expired as you wrote to the session is
  // not: 要你处理 goes on saying why for a while.
  box.closed = [
    gone('in_cost_old', 'ask:front:cost', '十月的账单要不要复核？', 'Planner 就这件事重新问了', { quiet: true }),
    gone('in_cost_said', 'ask:front:cost', '报表发给谁？', '你已在对话里说了', { quiet: true, created: iso(t(3000)) }),
    gone('in_over', 'ask:front:old', '旧事还要不要跟？', '这件事已经结束', { quiet: true }),
    gone('in_sess_old', 'ask:r0', '要合并吗？', '你已在会话里处理'),
  ];
  const mock = await open(page, { inbox: box });
  try {
    // 要你处理 keeps the expired question about a session for a while, and
    // one card about the line: today's.
    await expect(page.locator('#pl-wait .pl-card-expired')).toHaveCount(1);
    await expect(page.locator('#pl-wait .pl-card-expired .pl-card-title')).toHaveText('要合并吗？');
    await expect(page.locator('#pl-wait .pl-card-expired .pl-card-why')).toHaveText('你已在会话里处理，不用再回答');
    for (const id of ['in_cost_old', 'in_cost_said', 'in_over']) await expect(page.locator('#pl-wait .pl-card[data-id="' + id + '"]')).toHaveCount(0);
    await expect(card(page, ASK)).toHaveCount(1);
    await shot(page, 'ask-front-superseded-left');
    // The line's conversation has its own, each closed one saying why.
    await card(page, ASK).locator('button.pl-card-title').click();
    await expect(asked(page, 'in_cost_old')).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, 'in_cost_old').locator('.tt-q-done')).toHaveText('没有回答：Planner 就这件事重新问了');
    await expect(asked(page, 'in_cost_said').locator('.pl-card-title')).toHaveText('报表发给谁？');
    await expect(asked(page, 'in_cost_said').locator('.tt-q-done')).toHaveText('没有回答：你已在对话里说了');
    await expect(asked(page, ASK)).toHaveAttribute('data-state', 'open');
    await expect(stream(page).locator('.tt-q')).toHaveCount(3);
    await shot(page, 'ask-front-superseded-thing');
  } finally {
    await mock.server.close();
  }
});

test('an answer picked in the conversation before 要你处理 listed the card holds its answers at once', async ({ page }) => {
  await page.setViewportSize({ width: 1512, height: 900 });
  // The list has not caught up: it answers with nothing open.
  await page.route('**/api/inbox', (route) => route.fulfill({ json: { open: [], closed: [], counts: { open: 0, badge: 0 } } }));
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route('**/api/inbox/decide', async (route) => { await held; await route.continue(); });
  const mock = await open(page);
  try {
    await expect(card(page, ASK)).toHaveCount(0);
    await row(page, 'cost').locator('.th-main').click();
    const q = asked(page, ASK);
    await expect(q).toHaveAttribute('data-state', 'open');
    await q.locator('.pl-card-acts button', { hasText: '退掉' }).click();
    // The answer is on its way: no second one can be picked meanwhile.
    for (const b of await q.locator('.pl-card-acts button').all()) await expect(b).toBeDisabled();
    release();
    await expect(asked(page, ASK)).toHaveAttribute('data-state', 'closed');
    await expect(asked(page, ASK).locator('.tt-q-done')).toHaveText('你选了退掉');
    expect(mock.inboxCalls).toEqual([{ path: '/api/inbox/decide', method: 'POST', body: { id: ASK, action: '退掉' } }]);
    await expect(page.locator('#toast.show')).toHaveCount(0);
  } finally {
    release();
    await mock.server.close();
  }
});

test('on a phone the reason is whole in the line\'s conversation', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const box = inbox();
  const why = '这 3 台实例过去 7 天没有任何流量，上个月也只在月初跑过一次批处理；' +
    '退掉每月省 40%，要用时十分钟内能重新拉起；留到月底多花约一周的费用，先不动则下个月账单照旧。' +
    '同组另外两台有流量的不在这次范围内，预留实例的续费是另一件事，下周到期前再问。';
  box.open[0].why = why;
  const mock = await open(page, { inbox: box });
  try {
    await page.click('#pl-left-toggle');
    await card(page, ASK).locator('button.pl-card-title').click();
    const line = asked(page, ASK).locator('.pl-card-why');
    await expect(line).toHaveText(why);
    // Nothing of it is cut off: a phone has no tooltip to read the rest in.
    expect(await line.evaluate((el) => el.scrollHeight <= el.clientHeight + 1)).toBe(true);
    // The card stays inside the screen.
    expect(await asked(page, ASK).evaluate((el) => el.getBoundingClientRect().right <= window.innerWidth)).toBe(true);
    await shot(page, 'ask-front-phone-long-why');
  } finally {
    await mock.server.close();
    await ctx.close();
  }
});

test('on a phone the card keeps its answers in the unfolded left block and in the line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const page = await ctx.newPage();
  const mock = await open(page);
  try {
    await page.click('#pl-left-toggle');
    const c = card(page, ASK);
    await expect(c.locator('.pl-kind-of')).toHaveText('费用跟踪');
    await expect(c.locator('.pl-card-acts button').first()).toBeVisible();
    await shot(page, 'ask-front-phone-left');
    await c.locator('button.pl-card-title').click();
    await expect(asked(page, ASK).locator('.pl-card-acts button')).toHaveText(['退掉', '留到月底', '先不动']);
    await expect(asked(page, ASK)).toBeVisible();
    await shot(page, 'ask-front-phone-thing');
  } finally {
    await mock.server.close();
    await ctx.close();
  }
});
