// E2E: the standing task the gateway offers for a kind of thing dispatched
// three times (planner RFC §15.24, D152). The card is the gateway's own, a
// decision in 要你处理: two times to run it at, the one read off the
// dispatches put forward, and 不用. An answer goes through the inbox as any
// other. The dispatch card in the conversation says which kind of thing the
// Planner filed the dispatch under.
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
const DISPATCH = { type: 'dispatch', workspace: 'iso-scratch', title: '更新费用数据', message: '更新本周的费用表', topic: 'cost-refresh' };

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
    id: HABIT, kind: 'decision', level: 'timely', ws: 'ws_ab12cd34', title: '「更新费用数据」这类事你让我做了 3 次，要不要定时做？',
    why: '工作区 iso-scratch：11-03 09:12、11-10 09:05、11-17 09:20', source: 'habit:ws_ab12cd34:cost-refresh',
    created: iso(now - 120000), state: 'open',
    decision: { handler: 'habit', actions: ['每周二 9:00', '每个工作日 9:00', '不用'] },
  }];
  return { open, closed: [], counts: { open: 1, badge: 1 } };
}

const events = () => [
  { type: 'text', detail: '好，我派一个会话去更新。\n\n```naozhi-action\n' + JSON.stringify(DISPATCH) + '\n```', time: now - 125000, uuid: 'pl-t1' },
];

for (const vp of [{ name: 'desktop', width: 1512, height: 900 }, { name: 'phone', width: 390, height: 844, isMobile: true, hasTouch: true }]) {
  test(vp.name + ': a kind of thing dispatched three times is offered as a standing task', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const mock = await startMockServer({
      ws: true, inbox: inbox(), plannerEvents: events(),
      planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('body')).toHaveClass(/nz-view-planner/);

      // The dispatch card says the kind of thing it was filed under.
      const act = page.locator('#pl-stream .pl-act-dispatch');
      await act.locator('summary').click();
      await expect(act.locator('dt', { hasText: '同类的事' })).toHaveCount(1);
      await expect(act.locator('dt', { hasText: '同类的事' }).locator('+ dd')).toHaveText('cost-refresh');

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
