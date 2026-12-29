// E2E: what is said on the Planner page and then fails after the gateway took
// it (late_failure.js): its send_error names the send_id, and the words go
// back where they were typed — a session opened by itself, a line of work, a
// reply on a card, a question card — with why. And two messages merged into
// one turn take both their bubbles away (planner_chat.js clearPending).
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const PLANNER = 'planner:main';
const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();
const MERGED = '[以下是用户在你处理上一条消息期间追加发送的内容]\n';

async function open(page, overrides) {
  const mock = await startMockServer({
    ws: true, planner: { enabled: true, stopped: false, key: PLANNER, alive: true }, inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
    plannerEvents: [{ type: 'text', detail: '`' + A + '` 在等你。', time: now - 60000, uuid: 'p1' }],
    keyEvents: { [A]: [
      { type: 'text', detail: '登录页改好了。', time: now - 50000, uuid: 's1' },
      { type: 'ask_question', time: now - 49000, uuid: 's2', summary: '要不要发版？', ask_question: { tool_use_id: 'aq1', items: [{ header: '发版', question: '要不要发版？', options: [{ label: '发' }, { label: '先别发' }] }] } },
    ] },
    fronts: { writable: true, items: [], loose: [], fronts: [{ id: 'cost', name: '费用跟踪', sessions: [A], created: iso(now - 90000), updated: iso(now - 30000), members: [{ key: A, title: '核账单', live: true, status: 'idle', task: 'doing', last_active: iso(now - 30000) }] }] },
    frontTalk: { cost: { entries: [{ key: A, title: '核账单', kind: 'reply', time: now - 50000, event: { type: 'text', detail: '登录页改好了。', time: now - 50000, uuid: 's1' } }] } },
    ...overrides,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  await expect(page.locator('#pl-stream .event.text')).toHaveCount(1);
  const push = (msg) => mock.wsConnections[mock.wsConnections.length - 1].send(msg);
  return { mock, push };
}

// taken answers the page's sends of route as the gateway does once it took
// them, and keeps their bodies: the record never comes to hold them.
async function taken(page, route) {
  const bodies = [];
  await page.route('**' + route, (r) => {
    bodies.push(JSON.parse(r.request().postData()));
    return r.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ status: 'accepted', route: 'sent', key: A }) });
  });
  return bodies;
}

const input = (page) => page.locator('#pl-input');
const toast = (page) => page.locator('#toast');

test('a session opened by itself: the words come back, to its own draft once the box moved on', async ({ page }) => {
  const { mock, push } = await open(page);
  try {
    const sent = await taken(page, '/api/sessions/send');
    await page.locator('#pl-stream .pl-scard').first().click();
    await expect(page.locator('#pl-sess-stream .event.text')).toHaveCount(1);
    await input(page).fill('请改一下按钮');
    await input(page).press('Enter');
    const pending = page.locator('#pl-sess-stream .pl-pending');
    await expect(pending).toHaveCount(1);
    await expect.poll(() => sent.length).toBe(1);
    await expect(page.locator('#pl-send')).toBeEnabled();

    // Another tab's send on the same session is not this one's.
    push({ type: 'send_error', key: A, send_id: 'sother', error: '别人的' });
    push({ type: 'send_error', key: A, send_id: sent[0].send_id, error: '进程数已满' });
    await expect(toast(page)).toHaveText('没有发出：进程数已满');
    await expect(pending).toHaveCount(0);
    await expect(input(page)).toHaveValue('请改一下按钮');

    // Sent again, and the box is back at the Planner when it fails.
    await input(page).press('Enter');
    await expect.poll(() => sent.length).toBe(2);
    await expect(page.locator('#pl-send')).toBeEnabled();
    await page.click('.pl-crumb [data-action="planner-close-session"]');
    await input(page).fill('给 Planner 的话');
    // Whether the record holds it by now cannot be seen from here.
    push({ type: 'send_error', key: A, send_id: sent[1].send_id, error: '进程数还是满。' });
    await expect(toast(page)).toHaveText('有一条消息没有处理完：进程数还是满；原话放回了它的输入框，请先看对话再发');
    await expect(input(page)).toHaveValue('给 Planner 的话');
    await page.locator('#pl-stream .pl-scard').first().click();
    await expect(input(page)).toHaveValue('请改一下按钮');
    await expect(toast(page)).toContainText('可能已经发出，请先看对话再发');
  } finally {
    mock.server.close();
  }
});

test('a session opened by itself: messages merged, or too long for the record, are known as logged', async ({ page }) => {
  const log = [{ type: 'text', detail: '登录页改好了。', time: now - 50000, uuid: 's1' }];
  const { mock, push } = await open(page, { keyEvents: { [A]: log } });
  try {
    const sent = await taken(page, '/api/sessions/send');
    await page.locator('#pl-stream .pl-scard').first().click();
    await expect(page.locator('#pl-sess-stream .event.text')).toHaveCount(1);
    const pending = page.locator('#pl-sess-stream .pl-pending');
    const say = async (text, n) => {
      await input(page).fill(text);
      await input(page).press('Enter');
      await expect.poll(() => sent.length).toBe(n);
      await expect(page.locator('#pl-send')).toBeEnabled();
    };
    await say('第一句甲', 1);
    await say('第二句乙', 2);
    await expect(pending).toHaveCount(2);
    log.push({ type: 'user', detail: MERGED + '\n[10:01] 第一句甲\n\n[10:02] 第二句乙\n', time: Date.now(), uuid: 'u1' });
    await expect(pending).toHaveCount(0, { timeout: 10000 });

    const long = '长'.repeat(2500);
    await say(long, 3);
    log.push({ type: 'user', detail: '长'.repeat(2000) + '...', time: Date.now(), uuid: 'u2' });
    await expect(pending).toHaveCount(0, { timeout: 10000 });
    push({ type: 'send_error', key: A, send_id: sent[2].send_id, error: 'CLI 退出了' });
    await expect(toast(page)).toHaveText('这一轮失败了：CLI 退出了');
    await expect(input(page)).toHaveValue('');

    // Another view is open: the stream is not read, so the bubble tells nothing.
    await say('再看一眼', 4);
    await page.click('#abnav-chat');
    push({ type: 'send_error', key: A, send_id: sent[3].send_id, error: 'CLI 又退出了' });
    await expect(toast(page)).toHaveText('有一条消息没有处理完：CLI 又退出了；原话放回了它的输入框，请先看对话再发');
  } finally {
    mock.server.close();
  }
});

test('a line of work: the words come back; logged already, only the turn is said to have failed', async ({ page }) => {
  const talk = { cost: { entries: [] } };
  const { mock, push } = await open(page, { frontTalk: talk });
  try {
    const sent = await taken(page, '/api/planner/fronts/send');
    await page.locator('#pl-front .th-row[data-id="cost"] .th-main').click();
    await expect(input(page)).toHaveAttribute('placeholder', '对「费用跟踪」说…');
    const pending = page.locator('#pl-thing-stream .pl-pending');
    await input(page).fill('再核一遍');
    await input(page).press('Enter');
    await expect(pending).toHaveCount(1);
    await expect.poll(() => sent.length).toBe(1);
    await expect(page.locator('#pl-send')).toBeEnabled();
    push({ type: 'send_error', key: A, send_id: sent[0].send_id, error: '进程数已满' });
    await expect(toast(page)).toHaveText('没有发出：进程数已满');
    await expect(pending).toHaveCount(0);
    await expect(input(page)).toHaveValue('再核一遍');

    await input(page).press('Enter');
    await expect.poll(() => sent.length).toBe(2);
    const at = Date.now();
    talk.cost.entries.push({ key: A, title: '核账单', kind: 'user', time: at, event: { type: 'user', detail: '再核一遍', time: at, uuid: 'u9' } });
    await expect(page.locator('#pl-thing-stream .event.user')).toHaveCount(1, { timeout: 10000 });
    await expect(pending).toHaveCount(0, { timeout: 10000 });
    push({ type: 'send_error', key: A, send_id: sent[1].send_id, error: 'CLI 退出了' });
    await expect(toast(page)).toHaveText('这一轮失败了：CLI 退出了');
    await expect(input(page)).toHaveValue('');
  } finally {
    mock.server.close();
  }
});

test('a reply on a card: back in its box, or in the session\'s once the card closed', async ({ page }) => {
  const box = { open: [{ id: 'q1', kind: 'question', level: 'timely', unit: A, title: '用哪个标题？', why: '派出的任务在等你决定', created: iso(now - 60000), state: 'open', source: 'report:' + A }], closed: [], counts: { open: 1, badge: 1 } };
  const { mock, push } = await open(page, { inbox: box });
  try {
    const sent = await taken(page, '/api/planner/fronts/send');
    const card = page.locator('#pl-wait .pl-card[data-id="q1"]');
    const reply = card.locator('.pl-reply input');
    await reply.fill('用第二个');
    await reply.press('Enter');
    await expect(card.locator('.pl-replied')).toHaveText('已回复用第二个');
    await expect.poll(() => sent.length).toBe(1);
    push({ type: 'send_error', key: A, send_id: sent[0].send_id, error: '进程数已满' });
    await expect(toast(page)).toHaveText('没有发出：进程数已满');
    await expect(card.locator('.pl-replied')).toHaveCount(0);
    await expect(reply).toHaveValue('用第二个');

    await reply.press('Enter');
    await expect.poll(() => sent.length).toBe(2);
    box.open = [];
    box.counts = { open: 0, badge: 0 };
    push({ type: 'inbox_count', open: 0, badge: 0 });
    await expect(card).toHaveCount(0);
    push({ type: 'send_error', key: A, send_id: sent[1].send_id, error: '进程数已满' });
    await expect(toast(page)).toHaveText('这条回复没有处理完：进程数已满；原话放回了这个会话的输入框，请先看对话再发');
    await page.locator('#pl-stream .pl-scard').first().click();
    await expect(input(page)).toHaveValue('用第二个');
  } finally {
    mock.server.close();
  }
});

test('a question card: open again when the answer did not run, not once the record holds it', async ({ page }) => {
  const log = [{ type: 'ask_question', time: now - 49000, uuid: 's2', summary: '要不要发版？', ask_question: { tool_use_id: 'aq1', items: [{ header: '发版', question: '要不要发版？', options: [{ label: '发' }, { label: '先别发' }] }] } }];
  const { mock, push } = await open(page, { keyEvents: { [A]: log } });
  try {
    const sent = await taken(page, '/api/sessions/send');
    await page.locator('#pl-stream .pl-scard').first().click();
    const card = page.locator('#pl-sess-stream .event.ask_question');
    await card.locator('.ask-opt', { hasText: '先别发' }).click();
    await card.locator('.ask-submit').click();
    await expect(card).toHaveClass(/ask-done/);
    await expect.poll(() => sent.length).toBe(1);
    push({ type: 'send_error', key: A, send_id: sent[0].send_id, error: '进程数已满' });
    await expect(toast(page)).toHaveText('回答没有发出：进程数已满');
    await expect(card).not.toHaveClass(/ask-done/);
    await expect(card.locator('.ask-status')).toHaveText('发送失败：进程数已满');
    await expect(card.locator('.ask-submit')).toBeEnabled();

    await card.locator('.ask-submit').click();
    await expect.poll(() => sent.length).toBe(2);
    log.push({ type: 'user', detail: '发版: 先别发.', time: Date.now(), uuid: 'u1' });
    await expect(page.locator('#pl-sess-stream .event.user')).toHaveCount(1, { timeout: 10000 });
    push({ type: 'send_error', key: A, send_id: sent[1].send_id, error: 'CLI 退出了' });
    await expect(toast(page)).toHaveText('这一轮失败了：CLI 退出了');
    await expect(card).toHaveClass(/ask-done/);
  } finally {
    mock.server.close();
  }
});

test('two messages merged into one turn take both bubbles away; one not in it stays', async ({ page }) => {
  const { mock, push } = await open(page);
  try {
    push({ type: 'subscribed', key: PLANNER, state: 'ready' });
    const say = async (text, n) => {
      await input(page).fill(text);
      await input(page).press('Enter');
      await expect.poll(() => mock.plannerSendCalls.length).toBe(n);
      await expect(page.locator('#pl-send')).toBeEnabled();
    };
    const pending = page.locator('#pl-stream .pl-pending .event-content');
    await say('第一句甲', 1);
    await say('第二句乙', 2);
    await say('第二句', 3);
    await expect(pending).toHaveText(['第一句甲', '第二句乙', '第二句']);
    const t = Date.now();
    push({ type: 'event', key: PLANNER, event: { type: 'user', time: t, uuid: 'm1', detail: MERGED + '\n[10:01] <naozhi-snapshot at="x">\n- a\n</naozhi-snapshot>\n\n第一句甲\n[10:02] <naozhi-snapshot unchanged since="10:01" at="x"/>\n\n第二句乙' } });
    push({ type: 'event', key: PLANNER, event: { type: 'text', time: t + 1, uuid: 'm2', detail: '都做了' } });
    await expect(page.locator('#pl-stream .event.text').last()).toHaveText(/都做了/);
    await expect(pending).toHaveText(['第二句']);
    // On its own it goes too, and one logged in other words takes the oldest.
    push({ type: 'event', key: PLANNER, event: { type: 'user', time: t + 2, uuid: 'm3', detail: '第二句' } });
    await expect(pending).toHaveCount(0);
    // Two snapshots fill the record: the second one's words are cut off it.
    await say('第三句丙', 4);
    await say('第四句丁', 5);
    const cut = MERGED + '\n[10:03] <naozhi-snapshot at="x">\n' + '- 任务\n'.repeat(240) + '</naozhi-snapshot>\n\n第三句丙\n[10:04] <naozhi-snapshot at="x">\n' + '- 任务\n'.repeat(240);
    push({ type: 'event', key: PLANNER, event: { type: 'user', time: Date.now(), uuid: 'm5', detail: cut.slice(0, 2000) + '...' } });
    await expect(pending).toHaveCount(0);
    await say('很长的一句', 6);
    push({ type: 'event', key: PLANNER, event: { type: 'user', time: Date.now(), uuid: 'm4', detail: '很长…' } });
    await expect(pending).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});
