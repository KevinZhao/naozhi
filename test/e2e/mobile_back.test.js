// E2E: the phone's system back closes what is on top — an image, a dialog, a
// line of work's panel — and leaves the page under it; closed any other way,
// each leaves the history as it found it.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120001-2:otherproject';
const PHONE = { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true };
const THUMB = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';
const now = Date.now();
const iso = (ago) => new Date(now - ago * 60000).toISOString();
const picture = (uuid) => ({ uuid, type: 'user', detail: 'iso 截图', time: now - 5000, images: [THUMB], image_paths: ['.naozhi/attachments/2026-01-01/a.png'] });
const line = (id, name) => ({ id, name, created: iso(3000), updated: iso(10), sessions: [], members: [] });

async function phone(browser, fn) {
  const ctx = await browser.newContext(PHONE);
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => { if (!/access control checks/.test(e.message)) errors.push(e.message); });
  const fronts = { writable: true, fronts: [line('cost', '费用跟踪')], items: [], loose: [] };
  const mock = await startMockServer({
    ws: true, planner: { enabled: true, stopped: false, key: 'planner:main', alive: true, workspaces: {} },
    plannerEvents: [picture('mb-2')], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
    fronts, frontActivity: { cost: [] },
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(page, mock, fronts);
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

const viewState = (page) => page.evaluate(() => (history.state && history.state.view) || '');
const lightbox = (page) => page.locator('.lightbox-overlay.active');
const chat = (page) => expect(page.locator('body')).toHaveClass(/mobile-chat-view/);
const list = (page) => expect(page.locator('body')).toHaveClass(/mobile-list-view/);
async function openChat(page, mock) {
  await page.locator('.session-card[data-key="' + A + '"]').tap();
  await expect(page.locator('#events-scroll')).toBeVisible();
  const send = (frame) => mock.wsConnections.at(-1).send(frame);
  send({ type: 'subscribed', key: A, state: 'ready' });
  send({ type: 'history', key: A, initial: true, events: [picture('mb-1')] });
  await expect(page.locator('#events-scroll .event-images img')).toBeVisible();
}
async function openImage(page, box = '#events-scroll') {
  await page.locator(box + ' .event-images img').first().tap();
  await expect(lightbox(page)).toBeVisible();
}
async function openRename(page) {
  await page.locator('.btn-session-menu').tap();
  await page.locator('.sm-row[data-row="rename"]').tap();
  await expect(page.locator('.prompt-overlay')).toBeVisible();
  await expect.poll(() => viewState(page)).toBe('chat');
}
async function openThing(page) {
  await page.locator('#abnav-planner').tap();
  await page.locator('#pl-left-toggle').tap();
  await page.locator('#pl-front .th-row[data-id="cost"] .th-main').tap();
  await expect(page.locator('#pl-thing')).toBeVisible();
}
async function openLinePanel(page) {
  await page.locator('#pl-thing-more > summary').tap();
  await page.locator('#pl-thing-tools [data-action="thing-panel"]').tap();
  await expect(page.locator('#pl-panel')).toBeVisible();
}

test('back closes the image over a session, not the session', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await openChat(page, mock);
    await openImage(page);
    await page.goBack();
    await expect(lightbox(page)).toHaveCount(0);
    await chat(page);
    expect(await viewState(page)).toBe('chat');
    // A forward onto its entry, the image closed, changes nothing.
    await page.goForward();
    await expect.poll(() => viewState(page)).toBe('chat');
    await chat(page);
    await page.goBack();
    await list(page);
    expect(await viewState(page)).toBe('');
  });
});

for (const how of ['Esc', 'the backdrop']) {
  test(`closed by ${how}, the image leaves no step in the history`, async ({ browser }) => {
    await phone(browser, async (page, mock) => {
      await openChat(page, mock);
      // Twice: a step left behind by each would add up.
      for (let i = 0; i < 2; i++) {
        await openImage(page);
        expect(await viewState(page)).toBe('lightbox');
        if (how === 'Esc') await page.keyboard.press('Escape');
        else await page.touchscreen.tap(20, 800);
        await expect(lightbox(page)).toHaveCount(0);
        await expect.poll(() => viewState(page)).toBe('chat');
        await chat(page);
        await page.waitForTimeout(550); // past what the overlay counts as one double tap
      }
      await page.goBack();
      await list(page);
      expect(await viewState(page)).toBe('');
    });
  });
}

test('an image open through a reload, a turn to a wide screen, or another session opened under it leaves no step', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await openChat(page, mock);
    await openImage(page);
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await chat(page); // the page comes back where it was
    await expect.poll(() => viewState(page)).toBe('chat');
    await page.goBack();
    await list(page);

    await openChat(page, mock);
    await openImage(page);
    await page.setViewportSize({ width: 1180, height: 820 });
    await page.keyboard.press('Escape');
    await expect.poll(() => viewState(page)).toBe('chat');
    await page.setViewportSize(PHONE.viewport);
    await chat(page);

    await openImage(page);
    await page.evaluate((k) => nz.test.selectSession(k, 'local'), B);
    expect(await viewState(page)).toBe('chat');
    await page.goBack();
    await expect(lightbox(page)).toHaveCount(0);
    await list(page);
  });
});

test('back closes the image over the Planner\'s conversation and stays in the dashboard', async ({ browser }) => {
  await phone(browser, async (page) => {
    await page.locator('#abnav-planner').tap();
    await openImage(page, '#pl-stream');
    await page.goBack();
    await expect(lightbox(page)).toHaveCount(0);
    expect(page.url()).toContain('/dashboard');
    await expect(page.locator('#pl-stream')).toBeVisible();
    expect(await viewState(page)).toBe('');
  });
});

test('back closes a dialog over a session as 取消 does, each time it is opened; the next back leaves the session', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await openChat(page, mock);
    for (let i = 0; i < 2; i++) {
      await openRename(page);
      await page.goBack();
      await expect(page.locator('.modal-overlay')).toHaveCount(0);
      await expect.poll(() => viewState(page)).toBe('chat');
      await chat(page);
    }
    // Closed in the page, it owes the history nothing.
    await openRename(page);
    await page.locator('.prompt-cancel').tap();
    await page.goBack();
    await list(page);
    expect(await viewState(page)).toBe('');
  });
});

test('a link followed under a dialog is not taken for a back', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await openChat(page, mock);
    await openRename(page);
    await page.evaluate((k) => { location.hash = 'session=' + encodeURIComponent(k); }, B);
    await expect.poll(() => page.evaluate(() => nz.test.selectedKey)).toBe(B);
    await chat(page);
    await page.keyboard.press('Escape');
    await page.goBack();
    await list(page);
  });
});

test('back closes a line\'s panel, then the line; closed by its × it leaves no step', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openThing(page);
    await openLinePanel(page);
    await page.goBack();
    await expect(page.locator('#pl-panel')).toBeHidden();
    await expect.poll(() => viewState(page)).toBe('pl-thing');
    await expect(page.locator('#pl-thing')).toBeVisible();
    await openLinePanel(page);
    await page.locator('#pl-panel .btn-close').tap();
    await expect(page.locator('#pl-panel')).toBeHidden();
    expect(await viewState(page)).toBe('pl-thing');
    await page.goBack();
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect(page.locator('#pl-stream')).toBeVisible();
    expect(await viewState(page)).toBe('');
  });
});

// overlay puts a dialog over the page, whichever view is under it.
const overlay = (page) => page.evaluate(() => {
  const el = document.createElement('div');
  el.className = 'modal-overlay';
  document.body.append(el);
});

test('a forward onto the entry of an image or sheet closed keeps the line or the dialog there is', async ({ browser }) => {
  await phone(browser, async (page, mock) => {
    await openThing(page);
    await page.evaluate((src) => {
      const box = document.createElement('div');
      box.className = 'event-images';
      box.innerHTML = '<img width="40" height="40" src="' + src + '" data-full="' + src + '">';
      document.getElementById('pl-thing').prepend(box);
      box.firstChild.click();
    }, THUMB);
    await expect(lightbox(page)).toBeVisible();
    await page.goBack();
    await expect(lightbox(page)).toHaveCount(0);
    await expect.poll(() => viewState(page)).toBe('pl-thing');
    await page.goForward();
    await expect.poll(() => viewState(page)).toBe('pl-thing');
    await expect(page.locator('#pl-thing')).toBeVisible();
    await page.goBack();
    await expect(page.locator('#pl-thing')).toBeHidden();
    expect(await viewState(page)).toBe('');

    await page.locator('#abnav-chat').tap();
    await openChat(page, mock);
    await openImage(page);
    await page.goBack();
    await openRename(page);
    await page.goForward();
    await expect.poll(() => viewState(page)).toBe('chat');
    await expect(page.locator('.modal-overlay')).toHaveCount(1);
    await page.goBack();
    await expect(page.locator('.modal-overlay')).toHaveCount(0);
    await expect.poll(() => viewState(page)).toBe('chat');
    await chat(page);
    await page.goBack();
    await list(page);
    expect(await viewState(page)).toBe('');
  });
});

test('a line that ends under a dialog takes its own entry back and leaves the dialog', async ({ browser }) => {
  await phone(browser, async (page, mock, fronts) => {
    await openThing(page);
    await overlay(page);
    fronts.fronts.length = 0;
    mock.wsConnections.at(-1).send({ type: 'event', key: 'planner:main', event: { type: 'result', time: Date.now(), uuid: 'mb-end' } });
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect.poll(() => viewState(page)).toBe('');
    await expect(page.locator('.modal-overlay')).toHaveCount(1);
  });
});

test('a dialog over a line\'s panel closes before it', async ({ browser }) => {
  await phone(browser, async (page) => {
    await openThing(page);
    await openLinePanel(page);
    await overlay(page);
    await page.goBack();
    await expect(page.locator('.modal-overlay')).toHaveCount(0);
    await expect.poll(() => viewState(page)).toBe('pl-thing');
    await expect(page.locator('#pl-panel')).toBeVisible();
  });
});
