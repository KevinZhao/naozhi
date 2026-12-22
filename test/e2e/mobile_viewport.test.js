// E2E: the phone layout against the finger and the keyboard (docs/rfc/
// mobile-pwa-basics.md B1). A right swipe the system takes over, or a second
// finger joins, puts the chat view back; the composer keeps no second home
// indicator's room; sheets with an input stay above the keyboard. Touches are
// plain events with their touch lists set, so WebKit runs this file too.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const SESSION = 'dashboard:direct:2026-01-01-120000-1:myproject';
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };
const planner = { plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } }, planner: { enabled: true, stopped: false, key: 'planner:main', alive: true } };
const HOME_INDICATOR = 34;
const KBD_VIEW = 480;

// phone runs fn on a phone page of the mock dashboard. The browser reports no
// safe area, so the stylesheets are served with an iPhone's bottom inset.
async function phone(browser, fn, overrides) {
  const ctx = await browser.newContext(PHONE);
  const page = await ctx.newPage();
  const mock = await startMockServer(Object.assign({ ws: true }, overrides));
  await page.route(/\/static\/css\/[^/]+\.css/, async (route) => {
    const res = await route.fetch();
    const body = (await res.text()).replace(/env\(safe-area-inset-bottom\)/g, HOME_INDICATOR + 'px');
    await route.fulfill({ response: res, body });
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(page, mock);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

async function openChat(page) {
  await page.click('.session-card[data-key="' + SESSION + '"]');
  await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
}

// touch dispatches one touch event on #main, or sel in it; xs are the fingers on screen.
const touch = (page, type, xs, changedX, sel = '#main') => page.evaluate(([t, list, cx, s]) => {
  const main = document.querySelector(s);
  const at = (x, i) => ({ identifier: i, target: main, clientX: x, clientY: 400 });
  const ev = new Event(t, { bubbles: true, cancelable: true });
  Object.defineProperty(ev, 'touches', { value: list.map(at) });
  Object.defineProperty(ev, 'changedTouches', { value: [at(cx == null ? list[0] : cx, 0)] });
  main.dispatchEvent(ev);
}, [type, xs, changedX, sel]);

async function swipeTo(page, x, sel) {
  await touch(page, 'touchstart', [5], null, sel);
  for (const at of [30, 80, x]) await touch(page, 'touchmove', [at], null, sel);
}
const mainLeft = (page) => page.evaluate(() => Math.round(document.getElementById('main').getBoundingClientRect().left));

// keyboard shrinks the visual viewport as the keyboard does, top px of the
// page scrolled off above it.
const keyboard = (page, top = 0) => page.evaluate(([h, y]) => {
  Object.defineProperties(window.visualViewport, { height: { configurable: true, value: h }, offsetTop: { configurable: true, value: y } });
  window.visualViewport.dispatchEvent(new Event('resize'));
  return new Promise((done) => { requestAnimationFrame(() => requestAnimationFrame(done)); });
}, [KBD_VIEW, top]);

// inView waits for sel to lie within the visual viewport, past its slide-in.
async function inView(page, sel, top = 0) {
  await expect(page.locator(sel)).toBeVisible();
  await expect.poll(async () => {
    const b = await page.locator(sel).boundingBox();
    return b.y >= top - 1 && b.y + b.height <= top + KBD_VIEW + 1;
  }, { message: sel }).toBe(true);
}

test('phone: a swipe-back the system cancels, or a second finger joins, puts the chat back', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openChat(page);
    const atRest = async () => {
      await expect.poll(() => mainLeft(page)).toBe(0);
      expect(await page.evaluate(() => document.getElementById('main').style.opacity)).toBe('');
      await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
    };
    await swipeTo(page, 140);
    expect(await mainLeft(page)).toBeGreaterThan(100);
    await touch(page, 'touchcancel', [], 140);
    await atRest();

    await swipeTo(page, 140);
    await touch(page, 'touchstart', [140, 250]);
    await atRest();
    // The fingers' own end is not a swipe any more.
    await touch(page, 'touchend', [], 300);
    await atRest();

    await swipeTo(page, 60);
    await touch(page, 'touchend', [], 60);
    await atRest();
  });
});

test('phone: a swipe over something repainted meanwhile puts the chat back', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openChat(page);
    await swipeTo(page, 140, '#events-scroll');
    const gone = await page.evaluateHandle(() => {
      const el = document.getElementById('events-scroll');
      el.replaceWith(el.cloneNode(true));
      return el;
    });
    await gone.evaluate((el) => el.dispatchEvent(new Event('touchend', { bubbles: true })));
    await expect.poll(() => mainLeft(page)).toBe(0);
    await expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
  });
});

test('phone: a whole swipe-back still leaves the session', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openChat(page);
    await swipeTo(page, 200);
    await touch(page, 'touchend', [], 200);
    await expect(page.locator('body')).toHaveClass(/mobile-list-view/);
    await expect.poll(() => page.evaluate(() => document.getElementById('main').style.transform)).toBe('');
  });
});

test('phone: the composer keeps 12px under it, over the tab bar and over the keyboard', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openChat(page);
    const bottom = (sel) => page.locator(sel).evaluate((el) => el.getBoundingClientRect().bottom);
    const barTop = await page.locator('.activity-bar').evaluate((el) => el.getBoundingClientRect().top);
    expect(Math.abs(barTop - await bottom('#input-area .input-row') - 12)).toBeLessThanOrEqual(1);
    await keyboard(page);
    await expect.poll(async () => Math.round(KBD_VIEW - await bottom('#input-area .input-row'))).toBe(12);
  });
});

test('phone: sheets with an input end above the keyboard', async ({ browser }) => {
  await phone(browser, async (page) => {
    await page.click('#btn-new-session');
    await page.waitForSelector('.cmd-palette');
    await keyboard(page);
    await inView(page, '.cmd-palette');
    await page.locator('.cmd-palette-item', { hasText: '打开自定义工作目录' }).click();
    await inView(page, '.modal-overlay .modal');
    expect(await page.locator('.modal-overlay .modal').evaluate((el) => getComputedStyle(el).paddingBottom)).toBe('20px');
    await page.keyboard.press('Escape');
    await expect(page.locator('.modal-overlay')).toHaveCount(0);

    await page.click('#btn-history');
    await inView(page, '.history-sheet');
    // The page pushed up by the keyboard: the sheet follows what is visible.
    await keyboard(page, 60);
    await inView(page, '.history-sheet', 60);
  });
});

test('phone: the cron dialog keeps its buttons above the keyboard', async ({ browser }) => {
  await phone(browser, async (page) => {
    await page.click('#abnav-cron');
    await page.click('.cron-new-btn');
    await expect(page.locator('.cron-modal')).toBeVisible();
    await keyboard(page, 60);
    await inView(page, '.cron-modal', 60);
    await inView(page, '.cron-modal .modal-btns', 60);
    expect(await page.locator('.cron-modal .modal-btns').evaluate((el) => getComputedStyle(el).paddingBottom)).toBe('12px');
  });
});

test('phone: the Planner panel stays within what the keyboard leaves', async ({ browser }) => {
  await phone(browser, async (page) => {
    await page.click('#abnav-planner');
    // Shown by hand: only a line of work, which this mock has none of, opens it.
    await page.evaluate(() => { document.getElementById('pl-panel').hidden = false; });
    await keyboard(page, 60);
    await inView(page, '#pl-panel', 60);
    expect(await page.locator('#pl-panel').evaluate((el) => getComputedStyle(el).paddingBottom)).toBe('0px');
  }, planner);
});
