// E2E: a message sent over HTTP (every one with attachments, and any while the
// socket is down) that fails after its 202, told by a send_error frame naming
// its send_id: the text goes back to the session it was sent in, its own
// bubble alone goes, and the attachments, whose uploads the server took, are
// said to be gone. The bubble is there before the POST, so an echo ahead of
// the answer leaves none behind.
//
// 跑法：cd test/e2e && npx playwright test http_send.test.js --project=desktop-chrome
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120002-3:myproject';
const PNG_1X1 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=';
const OLD = { type: 'text', detail: 'iso 旧消息', time: 1000, uuid: 'hs-t1' };
const user = (detail, time) => ({ type: 'user', detail, time, uuid: 'hs-u' + time });

const boxText = (page) => page.locator('#msg-input').evaluate((el) => el.innerText.trim());
const waiting = (page) => page.locator('#events-scroll .optimistic-msg');
const users = (page) => page.locator('#events-scroll .event.user');
const toast = (page) => page.locator('#toast.show');

async function run(browser, fn, opts = {}) {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' });
  const page = await ctx.newPage();
  const keyEvents = { [A]: [OLD], [B]: [OLD] };
  const mock = await startMockServer({ ws: true, uploads: true, keyEvents, ...opts });
  const h = {
    page, mock, keyEvents,
    push: (frame) => mock.wsConnections[mock.wsConnections.length - 1].send(frame),
    async open(key) {
      await page.click('.session-card[data-key="' + key + '"]');
      if (opts.ws === false) return;
      h.push({ type: 'subscribed', key, state: 'ready' });
      h.push({ type: 'history', key, initial: true, events: [OLD] });
      await expect(page.locator('#events-scroll')).toContainText(OLD.detail);
    },
    async type(text) {
      await page.locator('#msg-input').click();
      await page.keyboard.insertText(text);
    },
    // sendFile sends text with an image and returns the request's send_id.
    async sendFile(text) {
      const n = mock.sendCalls.length;
      await page.locator('#file-input').setInputFiles({ name: 'a.png', mimeType: 'image/png', buffer: Buffer.from(PNG_1X1, 'base64') });
      await expect(page.locator('#file-preview .file-thumb.ready')).toHaveCount(1);
      await h.type(text);
      await page.keyboard.press('Enter');
      await expect.poll(() => mock.sendCalls.length).toBe(n + 1);
      return JSON.parse(mock.sendCalls[n]).send_id;
    },
    idle: () => expect.poll(() => page.evaluate(() => nz.test.sending)).toBe(false),
  };
  try {
    await page.goto(mock.url + '/dashboard');
    if (opts.ws !== false) await waitForWs(page, 'CONNECTED');
    await fn(h);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('refused after its 202: its text comes back, its bubble alone goes, the attachment is said to be gone', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.type('iso 先发的');
    await page.keyboard.press('Enter');
    await expect(waiting(page)).toHaveCount(1);
    const id = await h.sendFile('iso 带图的');
    await h.idle();
    await expect(waiting(page)).toHaveCount(2);
    expect(await boxText(page)).toBe('');
    // Another tab's failure on the same session is not this one's.
    h.push({ type: 'send_error', key: A, send_id: 'sother', error: 'iso 别人的' });
    await h.type('iso 又写了');
    h.push({ type: 'send_error', key: A, send_id: id, error: 'iso 进程数已满' });
    await expect(toast(page)).toContainText('iso 进程数已满；附件需重新添加');
    await expect(waiting(page)).toHaveCount(1);
    await expect(waiting(page)).toContainText('iso 先发的');
    expect(await boxText(page)).toBe('iso 带图的\niso 又写了');
    await expect(page.locator('#file-preview .file-thumb')).toHaveCount(0);

    // With no text there is only the attachment to tell of.
    const pic = await h.sendFile('');
    await h.idle();
    await page.locator('#msg-input').evaluate((el) => { el.textContent = ''; });
    h.push({ type: 'send_error', key: A, send_id: pic, error: 'iso 图也没发' });
    await expect(toast(page)).toContainText('iso 图也没发；附件需重新添加');
  });
});

test('refused after the user moved on: the text waits in its own session', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const id = await h.sendFile('iso 给 A 的');
    await h.idle();
    await h.open(B);
    await h.type('iso B 的草稿');
    h.push({ type: 'send_error', key: A, send_id: id, error: 'iso boom' });
    await expect(toast(page)).toContainText('iso boom');
    expect(await boxText(page)).toBe('iso B 的草稿');
    await h.open(A);
    expect(await boxText(page)).toBe('iso 给 A 的');
  });
});

// holdAnswer keeps the POST's answer back until the function returned is called.
async function holdAnswer(page) {
  let answer = null;
  await page.route('**/api/sessions/send', async (route) => {
    const res = await route.fetch();
    await new Promise((r) => { answer = r; });
    await route.fulfill({ response: res });
  });
  return async () => { await expect.poll(() => !!answer).toBe(true); answer(); };
}

test('refused ahead of the POST\'s own answer: the answer neither clears the text nor draws a bubble', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    const answer = await holdAnswer(page);
    await h.open(A);
    const id = await h.sendFile('iso 立刻被拒');
    h.push({ type: 'send_error', key: A, send_id: id, error: 'iso 起不来' });
    await expect(toast(page)).toContainText('iso 起不来；附件需重新添加');
    await answer();
    await h.idle();
    await expect(waiting(page)).toHaveCount(0);
    expect(await boxText(page)).toBe('iso 立刻被拒');
    await expect(page.locator('#file-preview .file-thumb')).toHaveCount(0);
  });
});

test('echoed ahead of the POST\'s own answer: one bubble, not two', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    const answer = await holdAnswer(page);
    await h.open(A);
    await h.sendFile('iso 回显先到');
    h.push({ type: 'event', key: A, event: user('iso 回显先到', 2000) });
    await expect(users(page)).toHaveCount(1);
    await answer();
    await h.idle();
    await expect(users(page)).toHaveCount(1);
    await expect(waiting(page)).toHaveCount(0);
  });
});

test('no socket to hear a refusal by: unconfirmed until the log shows it', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, keyEvents } = h;
    await h.open(A);
    await h.sendFile('iso 断线时发的');
    await h.idle();
    await expect(waiting(page)).toContainText('未确认送达');
    await waiting(page).locator('button').click();
    await expect(toast(page)).toContainText('附件没有放回');
    expect(await boxText(page)).toBe('iso 断线时发的');
    await expect(waiting(page)).toHaveCount(0);

    await page.locator('#msg-input').evaluate((el) => { el.textContent = ''; });
    await h.sendFile('iso 到了的');
    await expect(waiting(page)).toContainText('未确认送达');
    keyEvents[A].push(user('iso 到了的', Date.now()));
    await expect(waiting(page)).toHaveCount(0);
    await expect(users(page)).toHaveCount(1);
  }, { ws: false });
});
