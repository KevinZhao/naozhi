// E2E: the Planner's web lookup (planner RFC §15.12 ⑨, D107). The lookup
// block is one line, 查一下 · the question; the answer the gateway hands back
// (<naozhi-lookup q run state>) is not your bubble but the query card: the
// question and the answer's first sentence, the source sites as links, the
// whole answer and each fact's quote in the fold. A failed lookup says why.
// Under 对话 the answers are 动态 (§15.14 ②): one row, 网页查询 3 条; the
// cards are what 完整时间线 shows.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { fullTimeline } = require('./planner_left');

const PLANNER = 'planner:main';
const now = Date.now();
const block = (a) => '```naozhi-action\n' + JSON.stringify(a) + '\n```';
const RUN = '20261110T093000-ab12';
const BAD = '20261110T094500-cd34';
const CUT = '20261110T170049-a85a';
const result = {
  answer: 'M4 Max 的内存带宽是 546GB/s。16 核 CPU 版才有这个带宽。',
  facts: [
    { claim: 'M4 Max 内存带宽 546GB/s', url: 'https://www.apple.com/macbook-pro/specs/', quote: 'up to 546GB/s memory bandwidth' },
    { claim: '14 核版为 410GB/s', url: 'https://support.apple.com/kb/SP1', quote: '410GB/s memory bandwidth' },
  ],
  confidence: 'high',
};

test('lookup line and query card', async ({ page }) => {
  const mock = await startMockServer({
    ws: true,
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerLookups: {
      [RUN]: { id: RUN, q: 'M4 Max 内存带宽', state: 'ok', result },
      [BAD]: { id: BAD, q: 'trn3 价格', state: 'failed', error: '查询结果不合格：answer 是空的' },
      [CUT]: { id: CUT, q: 'Fable 5.2 新特性', state: 'ok', result: { answer: '新特性很多。（已截断）', facts: [], confidence: 'medium', truncated: ['answer', 'facts'] } },
    },
    plannerEvents: [
      { type: 'text', time: now - 9000, uuid: 'lk-t1', detail: '凭记忆是 546GB/s，我查一下核实。\n\n' +
        block({ type: 'lookup', q: 'M4 Max 内存带宽', why: '用户问规格' }) },
      { type: 'user', time: now - 6000, uuid: 'lk-u1', detail: '<naozhi-lookup q="M4 Max 内存带宽" run="' + RUN + '" state="ok">\n以下是……\n' +
        JSON.stringify(result) + '\n</naozhi-lookup>\n\n<naozhi-snapshot unchanged since="09:30" at="x"/>' },
      { type: 'text', time: now - 5000, uuid: 'lk-t2', detail: '核实了，是 546GB/s。' },
      { type: 'user', time: now - 3000, uuid: 'lk-u2', detail: '<naozhi-lookup q="trn3 价格" run="' + BAD + '" state="failed">\n没查成\n</naozhi-lookup>' },
      { type: 'user', time: now - 2000, uuid: 'lk-u3', detail: '<naozhi-lookup q="Fable 5.2 新特性" run="' + CUT + '" state="ok">\n注意：……网关截断了 answer、facts\n</naozhi-lookup>' },
    ],
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const stream = page.locator('#pl-stream');
    await expect(stream.locator('.pl-act-lookup')).toHaveText('查一下 · M4 Max 内存带宽');
    await expect(stream.locator('.pl-dyn-who')).toHaveText('（网页查询 3 条）');
    await expect(stream.locator('details.pl-lookup[data-run="' + RUN + '"]')).toBeHidden();
    await fullTimeline(page, true);
    await expect(stream.locator('.pl-dyn')).toHaveCount(0);
    // The answer is no bubble of yours, nor raw JSON.
    await expect(stream.locator('.event.user')).toHaveCount(0);
    await expect(stream).not.toContainText('naozhi-lookup');
    const card = stream.locator('details.pl-lookup[data-run="' + RUN + '"]');
    await expect(card.locator('summary')).toHaveText('网页查询 · M4 Max 内存带宽M4 Max 的内存带宽是 546GB/s。可信度高');
    await expect(card.locator('.pl-lookup-one')).toBeVisible();
    const src = stream.locator('.pl-lookup-src a');
    await expect(src).toHaveText(['apple.com', 'support.apple.com']);
    await expect(src.first()).toHaveAttribute('href', 'https://www.apple.com/macbook-pro/specs/');
    await expect(card.locator('.pl-lookup-quote').first()).toBeHidden();
    await card.locator('summary').click();
    await expect(card.locator('.pl-lookup-quote')).toHaveText(['up to 546GB/s memory bandwidth', '410GB/s memory bandwidth']);
    await expect(card.locator('.pl-lookup-ans')).toContainText('16 核 CPU 版');
    const failed = stream.locator('.pl-lookup-failed');
    await expect(failed).toContainText('网页查询 · trn3 价格');
    await expect(failed).toContainText('没查成：查询结果不合格');
    // What the gateway cut to the limits shows as 已截断 (planner/reader).
    await expect(stream.locator('.pl-lookup-cut')).toHaveCount(1);
    const cut = stream.locator('details.pl-lookup[data-run="' + CUT + '"] .pl-lookup-cut');
    await expect(cut).toHaveText('已截断');
    await expect(cut).toHaveAttribute('title', '超过长度上限被截断：answer、facts');
  } finally {
    mock.server.close();
  }
});

// An unfolded 动态 line stays unfolded across leaving the page; coming back
// copies its query card while the card still reads its record, and the copy
// then shows the answer too.
test('an unfolded lookup line shows its card after leaving the page and coming back', async ({ page }) => {
  const mock = await startMockServer({
    ws: true,
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerLookups: { [RUN]: { id: RUN, q: 'M4 Max 内存带宽', state: 'ok', result } },
    plannerEvents: [
      { type: 'user', time: now - 6000, uuid: 'lk-u1', detail: '<naozhi-lookup q="M4 Max 内存带宽" run="' + RUN + '" state="ok">\n以下是……\n</naozhi-lookup>' },
      { type: 'text', time: now - 5000, uuid: 'lk-t2', detail: '核实了，是 546GB/s。' },
    ],
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const stream = page.locator('#pl-stream');
    await stream.locator('.pl-dyn-h').click();
    await stream.locator('.pl-dyn-line').click();
    const copy = stream.locator('.pl-dyn-full details.pl-lookup[data-run="' + RUN + '"]');
    await expect(copy.locator('.pl-lookup-one')).toContainText('M4 Max 的内存带宽是 546GB/s。');
    await page.click('#abnav-chat');
    await page.click('#abnav-planner');
    await expect(stream.locator('.pl-dyn-full')).toHaveCount(1);
    await expect(copy.locator('.pl-lookup-one')).toContainText('M4 Max 的内存带宽是 546GB/s。');
    await expect(stream.locator('.pl-dyn-full')).not.toContainText('正在读取结果');
  } finally {
    mock.server.close();
  }
});
