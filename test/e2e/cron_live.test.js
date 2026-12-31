// 定时任务抽屉的实时输出：抽屉先开着、任务后起跑。服务端的帧序是
// run_started → subscribe → subscribed(suspended)，因为 CLI 这时还没启动；进程起来
// 后只有一次 sessions_update，页面要靠它重新订阅，每一轮都是。
//
// 跑法：cd test/e2e && npx playwright test cron_live.test.js --project=desktop-chrome

const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');

const ID = 'cron-001';
const KEY = 'cron:' + ID;

async function setup(browser) {
  const job = { id: ID, schedule: '0 6 * * *', prompt: 'daily digest', work_dir: '/w/p', paused: false,
    created_at: Date.now() - 86400000, next_run: Date.now() + 3600000, recent_runs: [] };
  const mock = await startMockServer({ ws: true, cronJobs: [job] });
  const ctx = await browser.newContext({ viewport: { width: 1600, height: 900 } });
  const page = await ctx.newPage();
  await page.goto(mock.url + '/dashboard');
  await page.waitForSelector('.session-card');
  await page.click('#abnav-cron');
  await page.click(`.cj-row[data-cron-id="${ID}"] .cj-title`);
  await expect(page.locator('#cron-detail-pane')).toHaveClass(/is-open/);
  await expect.poll(() => mock.wsConnections.length).toBeGreaterThan(0);
  const conn = mock.wsConnections.at(-1);
  const subs = () => conn.messages.filter(m => m.type === 'subscribe' && m.key === KEY);
  return { mock, ctx, page, conn, subs, job };
}

const say = (time, text) => ({ type: 'text', time, uuid: 'u-' + time, summary: text, detail: text });

function start(conn, n) {
  const at = Date.now();
  conn.send({ type: 'run_started', subsystem: 'cron', owner_id: ID, run_id: 'run-' + n, started_at: at, trigger: 'manual' });
  return at;
}

async function end(page, conn, n, state = 'succeeded') {
  const refetched = page.waitForResponse(r => /\/api\/cron\?compact=1/.test(r.url()));
  conn.send({ type: 'run_ended', subsystem: 'cron', owner_id: ID, run_id: 'run-' + n, state, ended_at: Date.now() });
  await refetched;
  await expect(page.locator(`.cj-row[data-cron-id="${ID}"]`)).not.toHaveClass(/is-running/);
}

test('抽屉先开、任务后跑：进程起来后重新订阅并显示输出，订阅超时后的下一轮也一样', async ({ browser }) => {
  const { mock, ctx, page, conn, subs } = await setup(browser);
  try {
    const live = page.locator('#cron-live-events');
    const status = page.locator('#cron-live-status');

    let at = start(conn, 1);
    await expect.poll(() => subs().length).toBe(1);
    conn.send({ type: 'subscribed', key: KEY, state: 'ready', reason: 'suspended' });
    // The list changed, but the process is not up yet: a persistent session
    // answers with the last run's.
    conn.send({ type: 'sessions_update' });
    await expect.poll(() => subs().length).toBe(2);
    conn.send({ type: 'subscribed', key: KEY, state: 'dead' });
    await expect(status).toHaveText('等待事件…');
    // Now it is.
    conn.send({ type: 'sessions_update' });
    await expect.poll(() => subs().length).toBe(3);
    expect(subs()[2].after).toBe(at);
    conn.send({ type: 'subscribed', key: KEY, state: 'running' });
    conn.send({ type: 'history', key: KEY, events: [say(at + 10, 'first run line')] });
    await expect(live).toContainText('first run line');
    await expect(status).toHaveText('实时');
    // A live subscription is not made again.
    conn.send({ type: 'sessions_update' });
    conn.send({ type: 'history', key: KEY, events: [say(at + 20, 'second line')] });
    await expect(live).toContainText('second line');
    expect(subs().length).toBe(3);

    await end(page, conn, 1);
    conn.send({ type: 'session_state', key: KEY, state: 'ready', reason: 'subscription_timeout' });
    // No run under way: the list changing subscribes nothing.
    conn.send({ type: 'sessions_update' });

    at = start(conn, 2);
    await expect(status).toHaveText('等待事件…');
    expect(subs().length).toBe(3);
    conn.send({ type: 'sessions_update' });
    await expect.poll(() => subs().length).toBe(4);
    expect(subs()[3].after).toBe(at);
    conn.send({ type: 'subscribed', key: KEY, state: 'running' });
    conn.send({ type: 'history', key: KEY, events: [say(at + 10, 'second run line')] });
    await expect(live).toContainText('second run line');
    await expect(live).not.toContainText('first run line');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('一分钟内接着跑下一轮：服务端从头补发时，上一轮的输出不混进来', async ({ browser }) => {
  const { mock, ctx, page, conn, subs } = await setup(browser);
  try {
    const live = page.locator('#cron-live-events');
    const at = start(conn, 1);
    await expect.poll(() => subs().length).toBe(1);
    conn.send({ type: 'subscribed', key: KEY, state: 'running' });
    conn.send({ type: 'history', key: KEY, events: [say(at + 1, 'first run line')] });
    await expect(live).toContainText('first run line');
    await end(page, conn, 1);

    await page.waitForTimeout(20);
    const at2 = start(conn, 2);
    conn.send({ type: 'history', key: KEY, events: [say(at + 1, 'first run line'), say(at2 + 10, 'second run line')] });
    await expect(live).toContainText('second run line');
    await expect(live).not.toContainText('first run line');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('断线期间上一轮结束、下一轮起跑：重连后接上新的一轮；再断线时它结束了，就不再重新订阅', async ({ browser }) => {
  const { mock, ctx, page, conn, subs, job } = await setup(browser);
  const reconnect = async () => {
    const n = mock.wsConnections.length;
    mock.wsConnections.at(-1).close();
    await expect.poll(() => mock.wsConnections.length, { timeout: 10000 }).toBe(n + 1);
    const c = mock.wsConnections.at(-1);
    return { c, subs: () => c.messages.filter(m => m.type === 'subscribe' && m.key === KEY) };
  };
  try {
    const live = page.locator('#cron-live-events');
    const at = start(conn, 1);
    await expect.poll(() => subs().length).toBe(1);
    conn.send({ type: 'subscribed', key: KEY, state: 'running' });
    conn.send({ type: 'history', key: KEY, events: [say(at + 1, 'first run line')] });
    await expect(live).toContainText('first run line');
    // A failed run freezes its stream, which must not hold back the next one.
    await end(page, conn, 1, 'failed');

    const at2 = Date.now();
    job.current_run = { run_id: 'run-2', started_at: at2, phase: 'sending', trigger: 'scheduled' };
    let next = await reconnect();
    await expect.poll(() => next.subs().at(-1)?.after).toBe(at2);
    await expect(live).not.toContainText('first run line');
    next.c.send({ type: 'subscribed', key: KEY, state: 'running' });
    next.c.send({ type: 'history', key: KEY, events: [say(at2 + 10, 'second run line')] });
    await expect(live).toContainText('second run line');

    job.current_run = null;
    next = await reconnect();
    await expect(page.locator(`.cj-row[data-cron-id="${ID}"]`)).not.toHaveClass(/is-running/);
    const made = next.subs().length;
    if (made) next.c.send({ type: 'subscribed', key: KEY, state: 'ready', reason: 'suspended' });
    next.c.send({ type: 'sessions_update' });
    next.c.send({ type: 'sessions_update' });
    await expect(page.locator('#cron-live-status')).toHaveText('已停止');
    expect(next.subs().length).toBe(made);
    await expect(live).toContainText('second run line');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
