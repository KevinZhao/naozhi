// E2E: a session whose newest events are all subagent progress opens on its
// conversation, not on an empty pane.
//
// 跑法：cd test/e2e && npx playwright test earlier_events.test.js --project=desktop-chrome
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';

test('a run of hidden events longer than the opening page is walked back to the conversation', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const mock = await startMockServer({ ws: true });
  const said = Array.from({ length: 20 }, (_, i) => ({ type: 'text', detail: 'iso 第 ' + (i + 1) + ' 条', summary: 'iso', uuid: 's-' + i }));
  const hidden = Array.from({ length: 908 }, (_, i) => ({ type: 'task_progress', summary: 'p', uuid: 'p-' + i }));
  const log = [...said, ...hidden].map((e, i) => ({ ...e, time: 1000 * (i + 1) }));
  let pages = 0;
  try {
    await page.route('**/api/sessions/events?**', (route) => {
      const q = new URL(route.request().url()).searchParams;
      const older = log.filter((e) => e.time < Number(q.get('before') || Infinity));
      const out = older.slice(-Number(q.get('limit') || 500));
      pages++;
      return route.fulfill({ json: out, headers: { 'X-Events-Has-More': out.length < older.length ? '1' : '0' } });
    });
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.locator('.session-card[data-key="' + A + '"]').click();
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    conn.send({ type: 'subscribed', key: A, state: 'ready' });
    conn.send({ type: 'history', key: A, events: log.slice(-500), initial: true, has_more: true });
    await expect(page.locator('#events-scroll')).toContainText('iso 第 20 条');
    await expect(page.locator('#events-scroll')).not.toContainText('仅有 agent 活动');
    // It stops at the first page with something to read.
    expect(pages).toBe(5);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});
