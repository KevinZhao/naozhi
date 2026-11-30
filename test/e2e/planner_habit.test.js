// E2E: the standing task the gateway offers for a kind of thing dispatched
// three times (planner RFC §15.24, D152). The card is the gateway's own, a
// decision in 要你处理: two times to run it at, the one read off the
// dispatches put forward, and 不用. An answer goes through the inbox as any
// other, and a time picked comes back into the conversation as your own
// bubble, the question quoted over the pick, before the Planner's reply. The
// dispatch card in the conversation says which kind of thing the gateway
// counted the dispatch under.
// Desktop and phone.
const fs = require('fs');
const path = require('path');
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const PLANNER = 'planner:main';
const HABIT = 'in_habit';
const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();
const QUESTION = '「更新费用数据」这类事你让我做了 3 次，要不要定时做？';
// The topic as the Planner wrote it; the gateway counts it as cost-refresh.
const DISPATCH = { type: 'dispatch', workspace: 'iso-scratch', title: '更新费用数据', message: '更新本周的费用表', topic: 'Cost_Refresh' };
// One whose topic is no short name is counted under none.
const ONEOFF = { type: 'dispatch', workspace: 'iso-scratch', title: '查一次汇率', message: '查今天的汇率', topic: '汇率' };
// What the gateway hands the front once a time is picked (habit.handover).
const HANDOVER = '<naozhi-receipt>\n网关问用户：「『更新费用数据』这类事你让我做了 3 次，要不要定时做？」，用户的回答：每个工作日 9:00。\n' +
  '这类事是工作区 「iso-scratch」（ws_ab12cd34）里你派活时 topic 写 cost-refresh 的那些，最近几次：\n' +
  '- 11-03 09:12 「更新费用数据」（task:ab12）\n- 11-10 09:05 「更新费用数据」（task:cd34）\n- 11-17 09:20 「更新费用数据」（task:ef56）\n' +
  '现在用 routine 块把它建成例行任务：workspace 填 ws_ab12cd34，schedule 写 0 9 * * 1-5，title 写这类事的名字，prompt 按这几次交代的内容写全（记不清就先读这几个会话的摘要）。建好后告诉用户一声。\n</naozhi-receipt>';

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

function inbox() {
  const open = [{
    id: HABIT, kind: 'decision', level: 'timely', ws: 'ws_ab12cd34', title: QUESTION,
    why: '工作区 iso-scratch：11-03 09:12、11-10 09:05、11-17 09:20', source: 'habit:ws_ab12cd34:cost-refresh',
    created: iso(now - 120000), state: 'open',
    decision: { handler: 'habit', actions: ['每周二 9:00', '每个工作日 9:00', '不用'] },
  }];
  return { open, closed: [], counts: { open: 1, badge: 1 } };
}

const fence = (a) => '```naozhi-action\n' + JSON.stringify(a) + '\n```';
const events = () => [
  { type: 'text', detail: '好，我派两个会话去做。\n\n' + fence(DISPATCH) + '\n' + fence(ONEOFF), time: now - 125000, uuid: 'pl-t1' },
  { type: 'result', time: now - 124000, uuid: 'pl-r1' },
];
// The turn a time picked on an earlier card started, and the front's reply.
const picked = () => [
  { type: 'user', source: 'answer', detail: HANDOVER, time: now - 90000, uuid: 'pl-u2' },
  { type: 'text', detail: 'iso 例行任务建好了，每个工作日 9:00 跑。', time: now - 80000, uuid: 'pl-t2' },
  { type: 'result', time: now - 79000, uuid: 'pl-r2' },
];

for (const vp of [{ name: 'desktop', width: 1512, height: 900 }, { name: 'phone', width: 390, height: 844, isMobile: true, hasTouch: true }]) {
  test(vp.name + ': a kind of thing dispatched three times is offered as a standing task', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const mock = await startMockServer({
      ws: true, inbox: inbox(), plannerEvents: events().concat(picked()),
      planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('body')).toHaveClass(/nz-view-planner/);

      // The dispatch card says the kind of thing it was counted under, by
      // the name the gateway counts; one counted under none says nothing.
      const acts = page.locator('#pl-stream .pl-act-dispatch');
      await expect(acts).toHaveCount(2);
      await acts.nth(0).locator('summary').click();
      await expect(acts.nth(0).locator('dt', { hasText: '同类的事' }).locator('+ dd')).toHaveText('cost-refresh');
      await acts.nth(1).locator('summary').click();
      await expect(acts.nth(1).locator('dt', { hasText: '第一条消息' })).toHaveCount(1);
      await expect(acts.nth(1).locator('dt', { hasText: '同类的事' })).toHaveCount(0);

      // The time picked is your bubble: the gateway's question quoted over
      // the pick, none of what the gateway told the Planner beside it.
      const you = page.locator('#pl-stream .event.user:visible');
      await expect(you).toHaveCount(1);
      await expect(you.locator('blockquote')).toHaveText('『更新费用数据』这类事你让我做了 3 次，要不要定时做？');
      await expect(you).toContainText('每个工作日 9:00');
      for (const raw of ['naozhi-receipt', '网关问用户', '这类事是', 'routine', 'ws_ab12cd34', 'task:ab12']) {
        await expect(you).not.toContainText(raw);
      }
      await expect(page.locator('#pl-stream .event.text:visible').last()).toContainText('iso 例行任务建好了');

      if (vp.isMobile) await page.click('#pl-left-toggle');
      const card = page.locator('#pl-wait .pl-card[data-id="' + HABIT + '"]');
      await expect(card).toBeVisible();
      await expect(card).toHaveClass(/pl-k-decision/);
      await expect(card.locator('.pl-kind')).toHaveText('待你决定');
      await expect(card.locator('.pl-card-title')).toHaveText('「更新费用数据」这类事你让我做了 3 次，要不要定时做？');
      await expect(card.locator('.pl-card-why')).toHaveText('工作区 iso-scratch：11-03 09:12、11-10 09:05、11-17 09:20');
      await expect(card.locator('.pl-card-acts button')).toHaveText(['每周二 9:00', '每个工作日 9:00', '不用']);
      await expect(card.locator('.pl-card-acts button.pri')).toHaveText(['每周二 9:00']);
      // The whole card is on screen, its answers not cut at the column's edge.
      const box = await card.boundingBox();
      for (const b of await card.locator('.pl-card-acts button').all()) {
        const r = await b.boundingBox();
        expect(r.x).toBeGreaterThanOrEqual(box.x);
        expect(r.x + r.width).toBeLessThanOrEqual(box.x + box.width + 0.5);
      }
      await shot(page, 'habit-card-' + vp.name);

      await card.locator('.pl-card-acts button', { hasText: '每个工作日 9:00' }).click();
      await expect.poll(() => mock.inboxCalls).toEqual([{ path: '/api/inbox/decide', method: 'POST', body: { id: HABIT, action: '每个工作日 9:00' } }]);
      await expect(card).toHaveCount(0);
    } finally {
      await mock.server.close();
      await ctx.close();
    }
  });
}
