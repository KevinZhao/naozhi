// E2E: Enter in the multi-line message boxes on a phone (docs/rfc/
// mobile-pwa-basics.md B4). The on-screen keyboard has no Shift+Enter, so
// Enter breaks the line and the send button sends; a keyboard attached to the
// phone sends with Cmd/Ctrl+Enter. The desktop keys are ime_enter's.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const SESSION = 'dashboard:direct:2026-01-01-120000-1:myproject';
const PLANNER = 'planner:main';
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };
const LANDSCAPE = { width: 844, height: 390 };

async function run(browser, device, overrides, fn) {
  const ctx = await browser.newContext(device);
  const page = await ctx.newPage();
  const mock = await startMockServer(overrides);
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForSelector('.session-card');
    await fn(page, mock);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

// typeLines types two lines with Enter between them.
async function typeLines(page, selector) {
  await page.locator(selector).click();
  await typeFocused(page);
}
async function typeFocused(page) {
  await page.keyboard.type('第一行');
  await page.keyboard.press('Enter');
  await page.keyboard.type('第二行');
  // Long enough for a send that slipped through to reach the mock.
  await page.waitForTimeout(200);
}
const LINES = '第一行\n第二行';
const sentText = (mock) => mock.sendCalls.map((c) => JSON.parse(c).text);

const chat = { keyEvents: { [SESSION]: [
  { type: 'user', detail: '解释一下', time: Date.now() - 60000, uuid: 'me-u1' },
  // Over 500 characters, the length that gets 追问.
  { type: 'text', detail: '这是回答。'.repeat(120), time: Date.now() - 50000, uuid: 'me-t1' },
] } };

test('phone: Enter breaks the line in the chat box, the button sends both lines', async ({ browser }) => {
  await run(browser, PHONE, chat, async (page, mock) => {
    await page.click('.session-card[data-key="' + SESSION + '"]');
    await typeLines(page, '#msg-input');
    expect(mock.sendCalls).toEqual([]);
    await page.click('#btn-send');
    await expect.poll(() => sentText(mock)).toEqual([LINES]);
  });
});

test('phone: a two-line text keeps its lines through voice mode and a session switch in it', async ({ browser }) => {
  await run(browser, PHONE, chat, async (page) => {
    await page.click('.session-card[data-key="' + SESSION + '"]');
    await typeLines(page, '#msg-input');
    await page.click('#btn-mic');
    await expect(page.locator('#msg-input')).toBeHidden();
    await page.locator('#main .btn-mobile-back').click();
    await page.click('.session-card[data-key="dashboard:direct:2026-01-01-120002-3:myproject"]');
    await page.locator('#main .btn-mobile-back').click();
    await page.click('.session-card[data-key="' + SESSION + '"]');
    await page.click('#btn-mic');
    expect(await page.locator('#msg-input').innerText()).toBe(LINES);
  });
});

test('phone: Cmd+Enter and Ctrl+Enter send from the chat box', async ({ browser }) => {
  await run(browser, PHONE, chat, async (page, mock) => {
    await page.click('.session-card[data-key="' + SESSION + '"]');
    for (const [i, keys] of ['Meta+Enter', 'Control+Enter'].entries()) {
      await page.locator('#msg-input').click();
      await page.keyboard.type('iso ' + i);
      await page.keyboard.press(keys);
      await expect.poll(() => sentText(mock)).toHaveLength(i + 1);
    }
    expect(sentText(mock)).toEqual(['iso 0', 'iso 1']);
  });
});

test('phone: Enter breaks the line in the 追问 drawer', async ({ browser }) => {
  await run(browser, PHONE, chat, async (page, mock) => {
    await page.click('.session-card[data-key="' + SESSION + '"]');
    await page.locator('#events-scroll .event.text').last().locator('[data-action="ask-aside"]').click();
    await expect(page.locator('#ad-input')).toBeVisible();
    mock.resetCalls();
    const height = () => page.locator('#ad-input').evaluate((el) => el.offsetHeight);
    const row = await height();
    await typeLines(page, '#ad-input');
    // Both lines show.
    expect(await height()).toBeGreaterThan(row + 10);
    expect(mock.sendCalls).toEqual([]);
    await page.click('#ad-send');
    await expect.poll(() => sentText(mock)).toEqual([LINES]);
    expect(await height()).toBeLessThanOrEqual(row);
  });
});

// On its side the phone is wider than the phone layout's breakpoint.
for (const [name, size] of [['upright', PHONE.viewport], ['landscape', LANDSCAPE]]) test('phone ' + name + ': Enter breaks the line in the Planner box', async ({ browser }) => {
  await run(browser, PHONE, {
    ws: true, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
  }, async (page, mock) => {
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-input')).toBeEnabled();
    await page.locator('#pl-input').click();
    await page.setViewportSize(size);
    await typeFocused(page);
    await expect(page.locator('#pl-input')).toHaveValue(LINES);
    expect(mock.plannerSendCalls).toEqual([]);
    await page.setViewportSize(PHONE.viewport);
    await page.click('#pl-send');
    await expect.poll(() => mock.plannerSendCalls).toEqual([{ text: LINES }]);
  });
});

test('phone: no keyboard shortcuts in the new-session sheet and the quick ask', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    await expect(page.locator('#quick-ask-input')).toHaveAttribute('placeholder', '输入问题或任务');
    await page.click('#btn-new-session');
    await expect(page.locator('.cmd-palette')).toBeVisible();
    await expect(page.locator('.cmd-palette-footer')).toBeHidden();
  });
});

test('phone: Enter breaks the line in the quick ask', async ({ browser }) => {
  await run(browser, PHONE, {}, async (page) => {
    // The list covers the Home on a phone; the box is the same element.
    const ta = page.locator('#quick-ask-input');
    await ta.evaluate((el) => { el.value = '第一行'; el.focus(); });
    await page.keyboard.press('End');
    await page.keyboard.press('Enter');
    await expect(ta).toHaveValue('第一行\n');
  });
});
