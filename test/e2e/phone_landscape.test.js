// E2E: a phone on its side (844x390) has the phone layout: the list and the
// chat are two screens, not a list lying over the chat (responsive.css,
// utilities.js PHONE).
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const UPRIGHT = { width: 390, height: 844 };
const SIDE = { width: 844, height: 390 };
const card = (page) => page.locator('.session-card[data-key="' + A + '"]');
// hits says what a tap on the middle of sel lands in.
const hits = (page, sel) => page.locator(sel).evaluate((el) => {
  const r = el.getBoundingClientRect();
  const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
  return el === at || el.contains(at);
});

async function run(browser, opts, fn, mockOpts) {
  const mock = await startMockServer({ ws: true, ...mockOpts });
  const ctx = await browser.newContext({ serviceWorkers: 'block', ...opts });
  const page = await ctx.newPage();
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(page);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('on its side: a session opens over the list, takes text, and the back button leaves it', async ({ browser }) => {
  await run(browser, { viewport: SIDE, isMobile: true, hasTouch: true }, async (page) => {
    await card(page).tap();
    await expect.poll(() => hits(page, '#msg-input')).toBe(true);
    await page.locator('#msg-input').tap();
    await page.keyboard.insertText('iso 横屏');
    await expect(page.locator('#msg-input')).toHaveText('iso 横屏');
    await page.screenshot({ path: test.info().outputPath('chat.png') });
    await page.locator('#main .btn-mobile-back').tap();
    await expect.poll(() => hits(page, '.session-card[data-key="' + A + '"]')).toBe(true);
    await page.screenshot({ path: test.info().outputPath('list.png') });
  });
});

test('turned with a chat open: the chat stays on screen, both ways', async ({ browser }) => {
  await run(browser, { viewport: UPRIGHT, isMobile: true, hasTouch: true }, async (page) => {
    await card(page).tap();
    for (const size of [SIDE, UPRIGHT]) {
      await page.setViewportSize(size);
      await page.waitForTimeout(400);
      expect(await hits(page, '#msg-input')).toBe(true);
    }
    await page.goBack();
    await expect.poll(() => hits(page, '.session-card[data-key="' + A + '"]')).toBe(true);
  });
});

test('a low desktop window and a tablet on its side keep the two columns', async ({ browser }) => {
  for (const opts of [{ viewport: { width: 900, height: 450 }, isMobile: false, hasTouch: false }, { viewport: { width: 1024, height: 768 }, isMobile: true, hasTouch: true }]) {
    await run(browser, opts, async (page) => {
      await card(page).click();
      expect(await hits(page, '#msg-input')).toBe(true);
      expect(await hits(page, '.session-card[data-key="' + A + '"]')).toBe(true);
    });
  }
});

// Android shrinks the page by the keyboard (interactive-widget), so a tablet on
// its side gets as low as a phone while it types.
test('a tablet on its side keeps the two columns and the Planner drawer with its keyboard up', async ({ browser }) => {
  const planner = { enabled: true, stopped: false, key: 'planner:main', alive: true };
  await run(browser, { viewport: { width: 1280, height: 700 }, isMobile: true, hasTouch: true }, async (page) => {
    await card(page).click();
    await page.keyboard.press('Alt+KeyP');
    await expect(page.locator('#planner-drawer')).toBeVisible();
    await page.locator('#pl-input').click();
    await page.setViewportSize({ width: 1280, height: 380 });
    await page.waitForTimeout(400);
    await expect(page.locator('#planner-drawer')).toBeVisible();
    await expect(page.locator('body')).not.toHaveClass(/mobile-chat-view/);
    expect(await hits(page, '.session-card[data-key="' + A + '"]')).toBe(true);
  }, { planner, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } } });
});
