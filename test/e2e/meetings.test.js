// Meeting recording in the dashboard (meetings.js, docs/rfc/meeting-notes.md §6–§7.1): one small
// recording chip follows meeting_state frames — a detected meeting is offered (录音 posts
// /api/meetings/start), a recording shows a dot and the time above every dialog and its 停止
// posts /api/meetings/stop, and 手动录音 posts /api/meetings/start {"manual":true}; 设置 shows the two macOS grants and brings up their prompts; the 成品库's
// "会议纪要" row opens the meetings panel, whose meeting shows its summary and transcript.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const ID = '2026-11-09-a1b2c3';
const started = () => new Date(Date.now() - 65000).toISOString();

function meetingsFixture(auth) {
  return {
    status: { available: true, auth },
    meetings: [{ id: ID, title: '客户 A 周会', app: 'Teams', started: '2026-11-09T02:00:00Z', state: 'done', seconds: 1830, audio_expires: '2026-12-09T03:00:00Z' }],
    details: {
      [ID]: {
        meeting: { id: ID, title: '客户 A 周会', app: 'Teams', started: '2026-11-09T02:00:00Z', state: 'done', seconds: 1830, engine: 'qwen3-asr-1.7b-mlx', audio_expires: '2026-12-09T03:00:00Z' },
        summary: '# 客户 A 周会 · 纪要\n\n## 结论\n上线定在下周。',
        transcript: [
          { start: 3, end: 6, speaker: '你', text: '我们先看报价。' },
          { start: 7, end: 12, speaker: '说话人 A', text: 'OK, the price looks fine.' },
        ],
        audio: ['mic', 'remote'],
      },
    },
  };
}

for (const [name, viewport] of [['desktop', { width: 1280, height: 800 }], ['mobile', { width: 390, height: 844 }]]) {
  test.describe(`meeting recording (${name})`, () => {
    test('the recording chip follows meeting_state and 停止 stops the recording', async ({ browser }) => {
      const mock = await startMockServer({ ws: true, meetings: meetingsFixture({ microphone: 'authorized', audio_capture: 'not_determined' }) });
      const ctx = await browser.newContext({ viewport });
      const page = await ctx.newPage();
      try {
        await page.goto(mock.url + '/dashboard');
        await waitForWs(page);
        const chip = page.locator('#rec-pill');
        const btn = chip.locator('#rec-pill-btn');
        const pop = chip.locator('#rec-pop');
        // Not granted and nothing recording: no chip.
        await expect(chip).toBeHidden();
        const conn = mock.wsConnections[mock.wsConnections.length - 1];
        const st = { available: true, auth: { microphone: 'authorized', audio_capture: 'authorized' } };
        // A meeting nothing records yet is offered once, and waits for 录音.
        conn.send({ type: 'meeting_state', state: { ...st, detected: { app: 'Teams', since: started(), title: '客户 A 周会' } } });
        await expect(chip).toHaveAttribute('data-state', 'offer');
        await expect(pop).toBeVisible();
        await expect(pop.locator('#rec-open')).toHaveText('「客户 A 周会」');
        await pop.locator('#rec-start').click();
        await expect.poll(() => mock.meetingCalls.map((c) => c.path + ' ' + JSON.stringify(c.body))).toContain('/api/meetings/start null');
        conn.send({ type: 'meeting_state', state: { ...st, recording: { id: ID, title: '客户 A 周会', app: 'Teams', started: started(), state: 'recording', seconds: 60 } } });
        // Recording: a small dot and the time, the strip gone; the chip stays above a dialog.
        await expect(chip).toHaveAttribute('data-state', 'rec');
        await expect(chip.locator('#rec-time')).toHaveText(/^01:0\d$/);
        await expect(pop).toBeHidden();
        await expect(page.locator('.rec-strip')).toHaveCount(0);
        const box = await btn.boundingBox();
        expect(box.height).toBeLessThan(48);
        await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
        await expect(page.locator('#mtg-panel')).toBeVisible();
        const onTop = await page.evaluate(() => {
          const r = document.getElementById('rec-pill-btn').getBoundingClientRect();
          return document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2)?.closest('#rec-pill') !== null;
        });
        expect(onTop).toBe(true);
        await page.keyboard.press('Escape');
        await btn.click();
        await expect(pop).toBeVisible();
        await expect(pop.locator('#rec-kind')).toHaveText('Teams 会议录音中');
        await expect(pop.locator('#rec-open')).toHaveText('客户 A 周会');
        await pop.locator('#rec-mine').click();
        await expect.poll(() => mock.meetingCalls.map((c) => c.path + ' ' + JSON.stringify(c.body))).toContain('/api/meetings/pause-mine {"paused":true}');
        await pop.locator('#rec-stop').click();
        await expect.poll(() => mock.meetingCalls.map((c) => c.path)).toContain('/api/meetings/stop');
        conn.send({ type: 'meeting_state', state: st });
        await expect(chip).not.toHaveAttribute('data-state', 'rec');
      } finally {
        await ctx.close();
        await new Promise((r) => mock.server.close(r));
      }
    });

    test('手动录音 starts a manual recording, marked as such', async ({ browser }) => {
      const fx = meetingsFixture({ microphone: 'authorized', audio_capture: 'authorized' });
      fx.meetings.unshift({ id: '2026-12-03-d4e5f6', title: '手动录音 09:40', manual: true, app: '', started: '2026-12-03T01:40:00Z', state: 'done', seconds: 600 });
      const mock = await startMockServer({ ws: true, meetings: fx });
      const ctx = await browser.newContext({ viewport });
      const page = await ctx.newPage();
      try {
        await page.goto(mock.url + '/dashboard');
        await waitForWs(page);
        const chip = page.locator('#rec-pill');
        await expect(chip).toHaveAttribute('data-state', 'idle');
        if (name === 'desktop') {
          // The faint mic in the rail opens to 手动录音.
          await chip.locator('#rec-pill-btn').click();
          await chip.locator('#rec-manual').click();
        } else {
          // A phone has no idle chip; the meetings panel starts one.
          await expect(chip).toBeHidden();
          await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
          await page.locator('#mtg-panel [data-manual]').click();
        }
        await expect.poll(() => mock.meetingCalls.map((c) => c.path + ' ' + JSON.stringify(c.body))).toContain('/api/meetings/start {"manual":true}');
        const conn = mock.wsConnections[mock.wsConnections.length - 1];
        conn.send({ type: 'meeting_state', state: { available: true, auth: { microphone: 'authorized', audio_capture: 'authorized' }, recording: { id: '2026-12-03-a1b2c3', title: '手动录音 10:00', manual: true, app: '', started: started(), state: 'recording', seconds: 60 } } });
        await expect(chip).toBeVisible();
        await expect(chip).toHaveAttribute('data-state', 'rec');
        await expect(chip.locator('#rec-pill-btn')).toHaveAttribute('aria-label', /^手动录音中 01:0\d，点开可停止$/);
        // In the list beside the meetings, marked 手动录音.
        await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
        const rows = page.locator('#mtg-panel .mtg-row');
        await expect(rows).toHaveCount(2);
        await expect(rows.nth(0).locator('.mtg-manual')).toHaveText('手动录音');
        await expect(rows.nth(1).locator('.mtg-manual')).toHaveCount(0);
      } finally {
        await ctx.close();
        await new Promise((r) => mock.server.close(r));
      }
    });

    test('设置 shows the grants and 授权 brings up the prompts', async ({ browser }) => {
      test.skip(name === 'mobile', 'the rail is desktop only; 设置 renders the same');
      const mock = await startMockServer({ meetings: meetingsFixture({ microphone: 'authorized', audio_capture: 'not_determined' }) });
      const ctx = await browser.newContext({ viewport });
      const page = await ctx.newPage();
      try {
        await page.goto(mock.url + '/dashboard');
        await page.click('#abnav-settings');
        const sec = page.locator('#settings-meeting');
        // Its buttons read as links, not as the browser's own buttons.
        await expect(sec.locator('#mtg-open-list')).toHaveCSS('border-top-width', '0px');
        await expect(sec.locator('#mtg-open-list')).toHaveCSS('background-color', 'rgba(0, 0, 0, 0)');
        await expect(sec).toBeVisible();
        await expect(sec).toContainText('麦克风已授权');
        await expect(sec).toContainText('屏幕与系统录音未授权');
        await sec.locator('#mtg-authorize').click();
        await expect.poll(() => mock.meetingCalls.map((c) => c.path)).toContain('/api/meetings/authorize');
      } finally {
        await ctx.close();
        await new Promise((r) => mock.server.close(r));
      }
    });

    test('a meeting shows its summary and transcript', async ({ browser }) => {
      const fx = meetingsFixture({ microphone: 'authorized', audio_capture: 'authorized' });
      // The Mac slept through part of it.
      const gaps = [{ at: 754, seconds: 2640 }, { at: 1200, seconds: 120 }];
      fx.meetings[0].gaps = fx.details[ID].meeting.gaps = gaps;
      const mock = await startMockServer({ meetings: fx });
      const ctx = await browser.newContext({ viewport });
      const page = await ctx.newPage();
      try {
        await page.goto(mock.url + '/dashboard');
        await page.waitForFunction(() => !!document.getElementById('rec-pill'));
        await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
        const panel = page.locator('#mtg-panel');
        await expect(panel.locator('.mtg-row')).toHaveCount(1);
        await expect(panel.locator('.mtg-row-meta')).toContainText('30:30（缺 46 分钟）');
        await panel.locator('.mtg-row').click();
        await expect(panel.locator('#mtg-h')).toHaveText('客户 A 周会');
        await expect(panel.locator('.mtg-err')).toHaveText('中间约 46 分钟没有录到（电脑睡眠或录音中断）：12:34 处缺 44 分钟，20:00 处缺 2 分钟。');
        await expect(panel.locator('.mtg-summary')).toContainText('上线定在下周');
        await expect(panel.locator('.mtg-line')).toHaveCount(2);
        await expect(panel.locator('.mtg-line').nth(1)).toContainText('说话人 A');
        await panel.locator('[data-keep="1"]').click();
        await expect.poll(() => mock.meetingCalls.map((c) => c.path + ' ' + JSON.stringify(c.body))).toContain(`/api/meetings/${ID}/keep {"keep":true}`);
      } finally {
        await ctx.close();
        await new Promise((r) => mock.server.close(r));
      }
    });
  });
}

// While a meeting is being processed its audio may be all there is of it.
test('a meeting being processed offers no way to delete its audio', async ({ page }) => {
  const fx = meetingsFixture({ microphone: 'authorized', audio_capture: 'authorized' });
  const mock = await startMockServer({ meetings: fx });
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForFunction(() => !!document.getElementById('rec-pill'));
    const panel = page.locator('#mtg-panel');
    for (const [state, count] of [['recording', 0], ['processing', 0], ['done', 1], ['failed', 1]]) {
      fx.meetings[0].state = fx.details[ID].meeting.state = state;
      await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
      await panel.locator('.mtg-row').click();
      await expect(panel.locator('[data-keep]')).toHaveCount(1);
      await expect(panel.locator('[data-delaudio]'), state).toHaveCount(count);
      await panel.locator('#mtg-close').click();
    }
  } finally {
    await new Promise((r) => mock.server.close(r));
  }
});

// silentWav is half a minute of silence (8 kHz, 8 bit).
function silentWav() {
  const n = 8000 * 30;
  const b = Buffer.alloc(44 + n, 128);
  b.write('RIFF', 0); b.writeUInt32LE(36 + n, 4); b.write('WAVEfmt ', 8); b.writeUInt32LE(16, 16);
  b.writeUInt16LE(1, 20); b.writeUInt16LE(1, 22); b.writeUInt32LE(8000, 24); b.writeUInt32LE(8000, 28);
  b.writeUInt16LE(1, 32); b.writeUInt16LE(8, 34); b.write('data', 36); b.writeUInt32LE(n, 40);
  return b;
}

// A closed panel leaves the page: one only hidden still counts as the dialog
// on top, which holds Tab and takes the next Esc.
test('the panel closed gives the keyboard back to the page and stops the audio', async ({ page }) => {
  const mock = await startMockServer({ meetings: meetingsFixture({ microphone: 'authorized', audio_capture: 'authorized' }) });
  await page.route('**/audio/mic', (route) => route.fulfill({ contentType: 'audio/wav', body: silentWav() }));
  try {
    await page.goto(mock.url + '/dashboard');
    await page.waitForFunction(() => !!document.getElementById('rec-pill'));
    const open = () => page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
    // keys counts what a page's own handler hears of Tab and Esc.
    await page.evaluate(() => {
      window.__keys = [];
      document.addEventListener('keydown', (e) => window.__keys.push(e.key + (e.defaultPrevented ? '!' : '')));
      const b = document.createElement('button');
      b.id = 'iso-outside';
      document.body.prepend(b);
    });
    const panel = page.locator('#mtg-panel');
    const heard = async () => {
      await page.evaluate(() => { window.__keys = []; document.getElementById('iso-outside').focus(); });
      await page.keyboard.press('Escape');
      await page.keyboard.press('Tab');
      return page.evaluate(() => window.__keys);
    };
    for (const how of ['button', 'Escape']) {
      await open();
      await expect(panel.locator('.mtg-row')).toHaveCount(1);
      await panel.locator('.mtg-row').click();
      await panel.locator('.mtg-ts').first().click();
      await page.evaluate(() => { window.__audio = document.getElementById('mtg-audio'); });
      await expect.poll(() => page.evaluate(() => window.__audio.paused)).toBe(false);
      if (how === 'button') await panel.locator('#mtg-close').click();
      else {
        // From outside the panel, as after a click that left the focus on the page.
        await page.evaluate(() => document.getElementById('iso-outside').focus());
        await page.keyboard.press('Escape');
      }
      await expect(panel).toBeHidden();
      await expect.poll(() => page.evaluate(() => window.__audio.paused)).toBe(true);
      expect(await heard()).toEqual(['Escape', 'Tab']);
    }
    // Closed while its list is being read: nothing is left to write into.
    const errors = [];
    page.on('pageerror', (e) => errors.push(String(e)));
    await page.route('**/api/meetings', async (route) => { await new Promise((r) => setTimeout(r, 200)); await route.continue(); });
    await open();
    await panel.locator('#mtg-close').click();
    await page.waitForTimeout(400);
    expect(errors).toEqual([]);
  } finally {
    await new Promise((r) => mock.server.close(r));
  }
});

// An answer that comes after the user has gone elsewhere in the panel is not painted over what
// they went to. hold(match) keeps the matching requests' answers back until its release().
test.describe('late answers in the meetings panel', () => {
  const B = '2026-11-10-b2c3d4';

  async function setup(page) {
    const fx = meetingsFixture({ microphone: 'authorized', audio_capture: 'authorized' });
    const b = { ...fx.meetings[0], id: B, title: '客户 B 评审', state: 'failed' };
    fx.meetings.push(b);
    fx.details[B] = { ...fx.details[ID], meeting: { ...fx.details[ID].meeting, ...b } };
    const mock = await startMockServer({ ws: true, meetings: fx });
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page);
    await page.evaluate(async () => { const m = await import('/static/meetings.js'); m.openMeetings(); });
    const panel = page.locator('#mtg-panel');
    await expect(panel.locator('.mtg-row')).toHaveCount(2);
    return { mock, panel, row: (id) => panel.locator(`[data-open="${id}"]`), title: panel.locator('#mtg-h') };
  }

  // The page first: its WebSocket holds the server open.
  async function stop(page, mock) {
    await page.close();
    await new Promise((r) => mock.server.close(r));
  }

  async function hold(page, path, status) {
    let release;
    const gate = new Promise((r) => { release = r; });
    const held = { seen: 0, done: 0 };
    await page.route((url) => url.pathname === path, async (route) => {
      held.seen++;
      await gate;
      if (status) await route.fulfill({ status, contentType: 'application/json', body: '{"error":"late"}' });
      else await route.continue();
    });
    page.on('requestfinished', (req) => { if (new URL(req.url()).pathname === path) held.done++; });
    // Answered, and the page has had its turn to act on it.
    held.release = async () => {
      release();
      await expect.poll(() => held.done).toBe(held.seen);
      await page.waitForTimeout(150);
    };
    return held;
  }

  for (const [what, status] of [['answer', 0], ['error', 500]]) {
    test(`a meeting's late ${what} does not replace the list gone back to`, async ({ page }) => {
      const { mock, panel, row, title } = await setup(page);
      try {
        const a = await hold(page, `/api/meetings/${ID}`, status);
        await row(ID).click();
        await expect.poll(() => a.seen).toBe(1);
        await panel.locator('#mtg-back').click();
        await expect(row(B)).toBeVisible();
        await a.release();
        await expect(title).toHaveText('会议纪要');
        await expect(panel.locator('.mtg-row')).toHaveCount(2);
      } finally {
        await stop(page, mock);
      }
    });

    test(`a meeting's late ${what} does not replace the one opened after it`, async ({ page }) => {
      const { mock, panel, row, title } = await setup(page);
      try {
        const a = await hold(page, `/api/meetings/${ID}`, status);
        await row(ID).click();
        await expect.poll(() => a.seen).toBe(1);
        await panel.locator('#mtg-back').click();
        await row(B).click();
        await expect(title).toHaveText('客户 B 评审');
        await a.release();
        await expect(title).toHaveText('客户 B 评审');
        await expect(panel.locator('[data-retry]')).toHaveAttribute('data-retry', B);
      } finally {
        await stop(page, mock);
      }
    });

    test(`the list's late ${what} does not replace the meeting opened after it`, async ({ page }) => {
      const { mock, panel, row, title } = await setup(page);
      try {
        const list = await hold(page, '/api/meetings', status);
        // A meeting_state frame refreshes the list on show.
        const frame = { type: 'meeting_state', state: { available: true, auth: { microphone: 'authorized', audio_capture: 'authorized' } } };
        const conn = mock.wsConnections[mock.wsConnections.length - 1];
        conn.send(frame);
        await expect.poll(() => list.seen).toBe(1);
        await row(ID).click();
        await expect(title).toHaveText('客户 A 周会');
        await list.release();
        await expect(panel.locator('.mtg-summary')).toContainText('上线定在下周');
        await expect(panel.locator('.mtg-row')).toHaveCount(0);
      } finally {
        await stop(page, mock);
      }
    });
  }

  test('a meeting_state frame does not drop the meeting being loaded', async ({ page }) => {
    const { mock, row, title } = await setup(page);
    try {
      const a = await hold(page, `/api/meetings/${ID}`);
      await row(ID).click();
      await expect.poll(() => a.seen).toBe(1);
      const conn = mock.wsConnections[mock.wsConnections.length - 1];
      conn.send({ type: 'meeting_state', state: { available: true, auth: { microphone: 'authorized', audio_capture: 'denied' } } });
      await expect(page.locator('#rec-pill')).toBeHidden(); // the frame was taken in
      await a.release();
      await expect(title).toHaveText('客户 A 周会');
    } finally {
      await stop(page, mock);
    }
  });

  // The server decodes the audio before it answers, and giving up cancels the decoding.
  test('重新识别 waits out a slow decode, and says so in Chinese when it gives up', async ({ page }) => {
    await page.clock.install();
    const { mock, panel, row, title } = await setup(page);
    try {
      const op = await hold(page, `/api/meetings/${ID}/retranscribe`);
      await row(ID).click();
      await expect(title).toHaveText('客户 A 周会');
      const toast = page.locator('#toast');
      const again = panel.locator('[data-relang="Chinese"]');
      await again.click();
      await expect.poll(() => op.seen).toBe(1);
      await page.clock.fastForward(40000);
      await op.release();
      await expect(toast).toHaveText('正在重新识别，好了会推送');

      const late = await hold(page, `/api/meetings/${ID}/retranscribe`);
      await expect(title).toHaveText('客户 A 周会');
      await again.click();
      await expect.poll(() => late.seen).toBe(1);
      await page.clock.fastForward(55000);
      await expect(toast).toHaveText('请求超时（50 秒没有回应）');
    } finally {
      await stop(page, mock);
    }
  });

  for (const [name, button, rest] of [
    ['重新识别', '[data-relang="Chinese"]', '/retranscribe'],
    ['重试', '[data-retry]', '/retry'],
  ]) {
    test(`${name} answered after leaving the meeting does not bring it back`, async ({ page }) => {
      const { mock, panel, row, title } = await setup(page);
      try {
        const op = await hold(page, `/api/meetings/${B}${rest}`);
        await row(B).click();
        await panel.locator(button).click();
        await expect.poll(() => op.seen).toBe(1);
        await panel.locator('#mtg-back').click();
        await expect(row(ID)).toBeVisible();
        await op.release();
        await expect(title).toHaveText('会议纪要');
        await expect(panel.locator('.mtg-row')).toHaveCount(2);
      } finally {
        await stop(page, mock);
      }
    });

    test(`${name} answered on the same meeting loads it again`, async ({ page }) => {
      const { mock, panel, row, title } = await setup(page);
      try {
        await row(B).click();
        await expect(title).toHaveText('客户 B 评审');
        const again = page.waitForRequest((r) => r.method() === 'GET' && r.url().endsWith(`/api/meetings/${B}`));
        await panel.locator(button).click();
        await again;
        await expect(title).toHaveText('客户 B 评审');
      } finally {
        await stop(page, mock);
      }
    });
  }
});
