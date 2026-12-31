// E2E: hold-to-talk after the 30s cap (#2435 item 5).
//
// updateVoiceTimer stops the recorder at MAX_REC_SECS while the finger is
// still down. Before the fix the trailing gesture kept driving the old
// send/cancel logic: an up-swipe flagged "cancel" but the transcript was
// already in flight and still got sent, the lift hid the "正在识别" overlay,
// the 200ms timer kept re-firing the "已达最长" toast until onstop landed, and
// the auto-send replaced a typed draft hidden behind voice mode.
//
// MediaRecorder / getUserMedia are stubbed via addInitScript; the cap is
// reached by rewinding voiceRecStart and invoking updateVoiceTimer directly
// (MAX_REC_SECS is a const, and waiting 30s would exceed the suite timeout).
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { installTouch } = require('./touch');

let mock;
const SESSION = 'dashboard:direct:2026-01-01-120000-1:myproject';

test.beforeAll(async () => { mock = await startMockServer(); });
test.afterAll(async () => { await new Promise(r => mock.server.close(r)); });

const stubMedia = () => {
  const fakeStream = {
    getTracks: () => [],
    getAudioTracks: () => [{ readyState: 'live', stop() {} }],
  };
  Object.defineProperty(navigator, 'mediaDevices', {
    configurable: true,
    value: { getUserMedia: () => Promise.resolve(fakeStream) },
  });
  class FakeRecorder {
    constructor(_stream, opts) { this.state = 'inactive'; this.mimeType = (opts && opts.mimeType) || 'audio/webm'; }
    static isTypeSupported() { return true; }
    start() { this.state = 'recording'; }
    stop() {
      this.state = 'inactive';
      // Real recorders deliver dataavailable + stop asynchronously.
      setTimeout(() => {
        if (this.ondataavailable) this.ondataavailable({ data: new Blob([new Uint8Array(4096)], { type: this.mimeType }) });
        if (this.onstop) this.onstop();
      }, 30);
    }
  }
  window.MediaRecorder = FakeRecorder;
  // Count toasts by message so the test can assert the cap toast fired once.
  // Observed at the #toast DOM sink rather than by stubbing window.showToast:
  // since D3 the dashboard module calls its imported showToast binding, so a
  // window-level wrapper never intercepts. Every showToast() writes
  // textContent + re-adds the 'show' class, so class-attribute flips with a
  // non-empty text are exactly one record per call.
  window.__toasts = [];
  document.addEventListener('DOMContentLoaded', () => {
    const el = document.getElementById('toast');
    if (!el) return;
    new MutationObserver(() => {
      if (el.classList.contains('show') && el.textContent) {
        const last = window.__toasts[window.__toasts.length - 1];
        if (last !== el.textContent) window.__toasts.push(el.textContent);
      }
    }).observe(el, { attributes: true, attributeFilter: ['class'], characterData: true, subtree: true });
  });
};

async function touch(page, type, y) {
  await installTouch(page);
  return page.evaluate(({ type, y }) => {
    const nz = window.__nzTouch;
    const btn = document.getElementById('btn-hold-talk');
    const t = nz.touch(btn, 1, 100, y);
    const live = type === 'touchend' ? [] : [t];
    const ev = nz.event(type, { touches: live, changedTouches: [t], targetTouches: live });
    (type === 'touchstart' ? btn : document).dispatchEvent(ev);
  }, { type, y });
}

test('30s cap: trailing swipe/lift cannot cancel, hide the overlay or re-toast; draft is appended', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, hasTouch: true });
  const page = await ctx.newPage();
  await page.addInitScript(stubMedia);
  mock.resetCalls();
  // The transcription is held until the overlay checks below are done: a
  // fixed delay let it land mid-check on a loaded runner, hiding the overlay.
  let releaseTranscribe = () => {};
  const transcribeGate = new Promise((r) => { releaseTranscribe = r; });
  await page.route('**/api/transcribe', async (route) => {
    await transcribeGate;
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ text: '语音内容' }) });
  });

  await page.goto(mock.url + '/dashboard');
  await page.waitForSelector('.session-card');
  await page.click(`.session-card[data-key="${SESSION}"]`);
  await page.waitForSelector('#btn-mic');

  // Type a draft, then switch to voice mode (textarea hidden, value kept).
  await page.evaluate(() => setMsgValue(document.getElementById('msg-input'), '草稿'));
  await page.click('#btn-mic');
  await expect(page.locator('#btn-hold-talk')).toBeVisible();

  // The hidden overlay's bars are still: running, they keep every page's
  // compositor awake.
  const waving = () => page.evaluate(() => document.getAnimations().filter((a) => a.animationName === 'wave-bar').length);
  expect(await waving()).toBe(0);

  // Finger down → recording.
  await touch(page, 'touchstart', 600);
  await expect(page.locator('#voice-overlay')).toHaveClass(/show/);
  expect(await waving()).toBe(7);
  await expect.poll(() => page.evaluate(() => voiceState)).toBe('recording');

  // Hit the cap while the finger is still down: the clock reads past the cap
  // for two ticks. Before the fix the interval kept firing and every tick
  // re-toasted + hid the overlay.
  await page.evaluate(() => {
    const realNow = Date.now;
    Date.now = () => realNow() + (MAX_REC_SECS + 1) * 1000;
    try { updateVoiceTimer(); updateVoiceTimer(); } finally { Date.now = realNow; }
  });
  expect(await page.evaluate(() => voiceRecTimer)).toBeNull();
  expect(await page.evaluate(() => window.__toasts.filter(m => m.indexOf('已达最长') === 0).length)).toBe(1);

  // Recorder finalizes → "正在识别" overlay.
  await expect(page.locator('#voice-overlay')).toHaveClass(/transcribing/);
  await expect(page.locator('#voice-overlay')).toHaveClass(/show/);

  // Still holding: swipe up (the "cancel" gesture) then lift.
  await touch(page, 'touchmove', 400);
  await touch(page, 'touchend', 400);

  const cls = await page.$eval('#voice-overlay', el => el.className);
  expect(cls).toContain('show');
  expect(cls).toContain('transcribing');
  expect(cls).not.toContain('cancel');
  expect(await page.evaluate(() => voiceCancelled)).toBe(false);
  expect(await page.$eval('#btn-hold-talk', el => el.classList.contains('active'))).toBe(false);
  expect(await page.$eval('#vo-hint', el => el.textContent)).toBe('正在识别...');

  releaseTranscribe();
  // Transcription lands: exactly one send, draft + transcript, overlay gone.
  await expect.poll(() => mock.sendCalls.length, { timeout: 5000 }).toBe(1);
  expect(JSON.parse(mock.sendCalls[0]).text).toBe('草稿 语音内容');
  await expect(page.locator('#voice-overlay')).not.toHaveClass(/show/);
  expect(await page.evaluate(() => voiceState)).toBe('idle');
  expect(await page.evaluate(() => window.__toasts.filter(m => m.indexOf('已达最长') === 0).length)).toBe(1);

  await ctx.close();
});

test('normal hold: up-swipe still cancels while recording', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, hasTouch: true });
  const page = await ctx.newPage();
  await page.addInitScript(stubMedia);
  mock.resetCalls();

  await page.goto(mock.url + '/dashboard');
  await page.waitForSelector('.session-card');
  await page.click(`.session-card[data-key="${SESSION}"]`);
  await page.waitForSelector('#btn-mic');
  await page.click('#btn-mic');

  await touch(page, 'touchstart', 600);
  await expect.poll(() => page.evaluate(() => voiceState)).toBe('recording');
  await touch(page, 'touchmove', 400);
  await expect(page.locator('#voice-overlay')).toHaveClass(/cancel/);
  await touch(page, 'touchend', 400);

  await expect(page.locator('#voice-overlay')).not.toHaveClass(/show/);
  await expect.poll(() => page.evaluate(() => voiceState)).toBe('idle');
  await page.waitForTimeout(300);
  expect(mock.sendCalls.length).toBe(0);

  await ctx.close();
});

// toggleInputMode re-runs running_banner.js's updateSendButton. Its inline display is what hides the send button in voice
// mode: the stylesheet's `.voice-mode .btn-send{display:none}` loses to the
// inline `display:flex` the last updateSendButton left on the button.
test('voice mode hides the send button and keyboard mode brings it back', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, hasTouch: true });
  const page = await ctx.newPage();
  await page.addInitScript(stubMedia);

  await page.goto(mock.url + '/dashboard');
  await page.waitForSelector('.session-card');
  await page.click(`.session-card[data-key="${SESSION}"]`);
  await expect(page.locator('#btn-send')).toBeVisible();

  await page.click('#btn-mic');
  await expect(page.locator('#btn-hold-talk')).toBeVisible();
  await expect(page.locator('#btn-send')).toBeHidden();

  await page.click('#btn-mic');
  await expect(page.locator('#msg-input')).toBeVisible();
  await expect(page.locator('#btn-send')).toBeVisible();

  await ctx.close();
});

// recognising holds to talk to SESSION and lifts, by the mouse as the click
// that ends such a hold must not count as the tap that cancels. The
// transcription waits for the release returned.
async function recognising(browser) {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  await page.addInitScript(stubMedia);
  mock.resetCalls();
  let release = () => {};
  const gate = new Promise((r) => { release = r; });
  await page.route('**/api/transcribe', async (route) => {
    await gate;
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ text: '说给甲的话' }) }).catch(() => {});
  });
  await page.goto(mock.url + '/dashboard');
  await page.click(`.session-card[data-key="${SESSION}"]`);
  await page.waitForSelector('#btn-mic');
  await page.click('#btn-mic');
  await page.locator('#btn-hold-talk').hover();
  await page.mouse.down();
  await expect.poll(() => page.evaluate(() => voiceState)).toBe('recording');
  await page.mouse.up();
  await expect(page.locator('#voice-overlay')).toHaveClass(/transcribing/);
  await expect(page.locator('#voice-overlay')).toHaveClass(/show/);
  return { ctx, page, release };
}
const boxText = (page) => page.locator('#msg-input').evaluate((el) => el.textContent.trim());

for (const [how, cancel] of [
  ['a tap on the overlay', (page) => page.click('#voice-overlay', { position: { x: 5, y: 5 } })],
  ['Esc', (page) => page.keyboard.press('Escape')],
  ['switching to the keyboard', (page) => page.evaluate(() => document.getElementById('btn-mic').click())],
]) {
  test('while recognising, ' + how + ' cancels: nothing is sent', async ({ browser }) => {
    const { ctx, page, release } = await recognising(browser);
    await cancel(page);
    await expect(page.locator('#voice-overlay')).not.toHaveClass(/show/);
    await expect(page.locator('#toast')).toHaveText('已取消');
    release();
    await page.waitForTimeout(400);
    expect(mock.sendCalls.length).toBe(0);
    expect(await boxText(page)).toBe('');
    await expect(page.locator('#toast')).toHaveText('已取消');
    await ctx.close();
  });
}

test('a session switch while recognising: the words become the draft of the session spoken to', async ({ browser }) => {
  const OTHER = 'dashboard:direct:2026-01-01-120002-3:myproject';
  const { ctx, page, release } = await recognising(browser);
  // A notification or a link opens another session under the overlay.
  await page.evaluate((k) => selectSession(k, 'local'), OTHER);
  await page.evaluate(() => setMsgValue(document.getElementById('msg-input'), '乙的草稿'));
  release();
  await expect(page.locator('#voice-overlay')).not.toHaveClass(/show/);
  await expect(page.locator('#toast')).toHaveText(/草稿/);
  await page.waitForTimeout(300);
  expect(mock.sendCalls.length).toBe(0);
  expect(await boxText(page)).toBe('乙的草稿');
  await page.click(`.session-card[data-key="${SESSION}"]`);
  expect(await boxText(page)).toBe('说给甲的话');
  await ctx.close();
});

test('nothing in the way: what was said by the mouse is sent', async ({ browser }) => {
  const { ctx, page, release } = await recognising(browser);
  release();
  await expect.poll(() => mock.sendCalls.length).toBe(1);
  expect(JSON.parse(mock.sendCalls[0])).toMatchObject({ key: SESSION, text: '说给甲的话' });
  await ctx.close();
});
