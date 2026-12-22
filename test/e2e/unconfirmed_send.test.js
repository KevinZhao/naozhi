// E2E: a message sent over a socket that dies before the ack (docs/rfc/
// mobile-pwa-basics.md B5). Its text left the box, so it stays on screen as
// unconfirmed until the session's log shows it or the user takes it back;
// nothing is sent twice by itself.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const B = 'dashboard:direct:2026-01-01-120002-3:myproject';
const DESKTOP = { viewport: { width: 1280, height: 800 }, serviceWorkers: 'block' };
const OLD = { type: 'text', detail: 'iso 旧消息', time: 1000, uuid: 'uc-t1' };
const user = (detail, time) => ({ type: 'user', detail, time, uuid: 'uc-u' + time });

const lost = (page) => page.locator('#events-scroll .optimistic-msg.unconfirmed');
const users = (page) => page.locator('#events-scroll .event.user');
const boxText = (page) => page.locator('#msg-input').evaluate((el) => el.innerText.trim());
const REMOTE = 'dashboard:direct:2026-01-01-130000-9:remoteproj';
function withRemote() {
  const s = defaultSessions();
  s.sessions.push({ key: REMOTE, state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude',
    workspace: '/home/user/workspace/remoteproj', last_active: Date.now(), last_prompt: 'hi', node: 'mac', project: 'remoteproj' });
  s.nodes = { local: { display_name: 'Local', status: 'ok' }, mac: { display_name: 'Mac', status: 'ok' } };
  return s;
}
const drafts = (page) => page.evaluate(() => localStorage.getItem('nz:drafts') || '{}');
const sends = (mock) => mock.wsConnections.flatMap((c) => c.messages).filter((m) => m.type === 'send');

async function run(browser, fn, opts = {}) {
  const ctx = await browser.newContext(DESKTOP);
  const page = await ctx.newPage();
  const mock = await startMockServer({ ws: true, keyEvents: { [A]: [OLD], [B]: [OLD] }, ...opts });
  const h = {
    page, mock,
    conn: () => mock.wsConnections[mock.wsConnections.length - 1],
    // open selects key and answers its subscribe with events.
    async open(key, events = [OLD]) {
      await page.click('.session-card[data-key="' + key + '"]');
      await h.subscribed(key, events, true);
    },
    async subscribed(key, events, initial) {
      const n = h.conn().seen || 0;
      await expect.poll(() => h.conn().messages.slice(n).some((m) => m.type === 'subscribe' && m.key === key)).toBe(true);
      h.conn().seen = h.conn().messages.length;
      const node = key === REMOTE ? 'mac' : undefined;
      h.conn().send({ type: 'subscribed', key, node, state: 'ready' });
      h.conn().send({ type: 'history', key, node, initial, events });
      if (events.length) await expect(page.locator('#events-scroll')).toContainText(events[events.length - 1].detail);
    },
    async say(text) {
      const n = sends(mock).length;
      await page.locator('#msg-input').click();
      await page.keyboard.insertText(text);
      await page.keyboard.press('Enter');
      await expect.poll(() => sends(mock).length).toBe(n + 1);
      return sends(mock)[n];
    },
    // cut drops the socket and waits for the page to be on a new one.
    async cut() {
      const n = mock.wsConnections.length;
      h.conn().close();
      await expect.poll(() => mock.wsConnections.length, { timeout: 8000 }).toBe(n + 1);
      await waitForWs(page, 'CONNECTED');
    },
  };
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await fn(h);
  } finally {
    await ctx.close();
    mock.server.close();
  }
}

test('unacked when the socket goes: marked, kept through another message, gone once logged', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await h.open(A);
    await h.say('iso 丢了');
    await expect(lost(page)).toHaveCount(0);
    await h.cut();
    await expect(lost(page)).toContainText('未确认送达');
    await h.subscribed(A, [], false);
    const v = await h.say('iso 丢了没有');
    h.conn().send({ type: 'send_ack', id: v.id, key: A, status: 'accepted' });
    h.conn().send({ type: 'event', key: A, event: user('iso 丢了没有', 2000) });
    await expect(users(page)).toHaveCount(2);
    await expect(lost(page)).toHaveCount(1);
    await expect(lost(page)).toContainText('iso 丢了');
    h.conn().send({ type: 'history', key: A, events: [user('iso 丢了', 3000)] });
    await expect(lost(page)).toHaveCount(0);
    await expect(users(page)).toHaveCount(2);
    expect(sends(mock).map((m) => m.text)).toEqual(['iso 丢了', 'iso 丢了没有']);
  });
});

test('it survives a session switch and a whole repaint, and goes back into the box ahead of what is there', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await h.open(A);
    await h.say('iso 两行\n第二行');
    await h.cut();
    await h.open(B);
    await expect(lost(page)).toHaveCount(0);
    await h.open(A);
    await expect(lost(page)).toHaveCount(1);
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 后来写的');
    await lost(page).locator('button', { hasText: '放回输入框' }).click();
    await expect(lost(page)).toHaveCount(0);
    expect(await boxText(page)).toBe('iso 两行\n第二行\niso 后来写的');
    // The user has it now: a repaint does not bring the bubble back.
    await h.open(B);
    await h.open(A);
    await expect(lost(page)).toHaveCount(0);
    expect(sends(mock)).toHaveLength(1);
  });
});

test('a full page that shows it settles it, and an echo ahead of the ack does too', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.say('iso 到了的');
    await h.cut();
    await h.open(B);
    await h.open(A, [OLD, user('iso 到了的', 2000)]);
    await expect(users(page)).toHaveCount(1);
    await expect(lost(page)).toHaveCount(0);

    await h.say('iso 回显先到');
    h.conn().send({ type: 'event', key: A, event: user('iso 回显先到', 3000) });
    await expect(users(page).last()).not.toHaveClass(/optimistic-msg/);
    await h.cut();
    await page.waitForTimeout(200);
    await expect(lost(page)).toHaveCount(0);
    await expect(users(page)).toHaveCount(2);
  });
});

test('two alike sent back to back: each echo takes its own bubble', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.say('继续');
    await h.say('继续');
    h.conn().send({ type: 'event', key: A, event: user('继续', 2000) });
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(1);
    await expect(users(page)).toHaveCount(2);
    h.conn().send({ type: 'event', key: A, event: user('继续', 3000) });
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(0);
    await expect(users(page)).toHaveCount(2);
  });
});

test('a lost message sent again by hand: its one echo clears both bubbles', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.say('iso 再来');
    await h.cut();
    await h.subscribed(A, [], false);
    const again = await h.say('iso 再来');
    h.conn().send({ type: 'send_ack', id: again.id, key: A, status: 'accepted' });
    h.conn().send({ type: 'event', key: A, event: user('iso 再来', 2000) });
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(0);
    await expect(users(page)).toHaveCount(1);
  });
});

test('a page killed with it unconfirmed brings the text back with a warning; an acked one stays gone', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const ok = await h.say('iso 送到了');
    h.conn().send({ type: 'send_ack', id: ok.id, key: A, status: 'accepted' });
    await expect.poll(() => page.evaluate(() => localStorage.getItem('nz:drafts'))).toBe('{}');
    await h.say('iso 没下文');
    // No event as the page goes: the copy was stored with the send.
    await page.reload();
    await waitForWs(page, 'CONNECTED');
    await h.open(A);
    expect(await boxText(page)).toBe('iso 没下文');
    await expect(page.locator('#toast')).toContainText('可能已经发出');
  });
});

test('refused after the user moved on: the text waits in its own session', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const m = await h.say('iso 被拒');
    await h.open(B);
    h.conn().send({ type: 'send_ack', id: m.id, key: A, status: 'error', error: 'iso boom' });
    await expect(page.locator('#toast')).toContainText('iso boom');
    expect(await boxText(page)).toBe('');
    await h.open(A);
    expect(await boxText(page)).toBe('iso 被拒');
  });
});

test('accepted, then refused as its process could not start: the text comes back ahead of what is there', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const m = await h.say('iso 起不来');
    h.conn().send({ type: 'send_ack', id: m.id, key: A, status: 'accepted' });
    await expect.poll(() => drafts(page)).toBe('{}');
    await page.keyboard.insertText('iso 又写了');
    h.conn().send({ type: 'send_ack', id: m.id, key: A, status: 'error', error: 'iso max procs' });
    await expect(page.locator('#toast')).toContainText('iso max procs');
    await expect(users(page)).toHaveCount(0);
    expect(await boxText(page)).toBe('iso 起不来\niso 又写了');

    // Once the log showed it, a later failure of its turn gives nothing back.
    await page.locator('#msg-input').evaluate((el) => { el.textContent = ''; });
    const ran = await h.say('iso 跑了');
    h.conn().send({ type: 'send_ack', id: ran.id, key: A, status: 'accepted' });
    h.conn().send({ type: 'event', key: A, event: user('iso 跑了', 2000) });
    await expect(users(page)).toHaveCount(1);
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(0);
    h.conn().send({ type: 'send_ack', id: ran.id, key: A, status: 'error', error: 'iso died' });
    await expect(page.locator('#toast')).toContainText('iso died');
    expect(await boxText(page)).toBe('');
  });
});

test('a remote send cut off survives a session switch, and its retry is the same frame', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await h.open(REMOTE);
    const m = await h.say('iso 远程的');
    await h.cut();
    await expect(lost(page)).toContainText('状态未知，可重试');
    expect(await drafts(page)).toContain('iso 远程的');
    await h.open(A);
    await h.open(REMOTE);
    await lost(page).locator('button', { hasText: '重试' }).click();
    await expect.poll(() => sends(mock).length).toBe(2);
    expect(sends(mock)[1]).toEqual(m);
    h.conn().send({ type: 'send_ack', id: m.id, key: REMOTE, node: 'mac', status: 'accepted' });
    await expect(page.locator('.msg-unknown-chip')).toHaveCount(0);
    await expect.poll(() => drafts(page)).toBe('{}');
    h.conn().send({ type: 'event', key: REMOTE, node: 'mac', event: user('iso 远程的', 2000) });
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(0);
    await expect(users(page)).toHaveCount(1);
  }, { sessions: withRemote() });
});

test('sent before the history came: an older message of the same text does not settle it', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await page.click('.session-card[data-key="' + A + '"]');
    await h.say('继续');
    await h.cut();
    await expect(lost(page)).toContainText('可能已送达');
    await lost(page).locator('button').click();
    expect(await boxText(page)).toBe('继续');
  }, { keyEvents: { [A]: [user('继续', 900), OLD] } });
});

test('a new session\'s first message: still there after a switch, and taken back it carries the workspace again', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await page.click('#btn-new-session');
    await page.locator('.cmd-palette-item', { hasText: '打开自定义工作目录' }).click();
    await page.fill('#new-workspace', '/home/user/iso');
    await page.click('[data-action="session-create"]');
    const m = await h.say('iso 第一条');
    expect(m.workspace).toBe('/home/user/iso');
    await h.cut();
    await expect(lost(page)).toHaveCount(1);
    await h.open(A);
    await page.click('.session-card[data-key="' + m.key + '"]');
    await expect(lost(page)).toContainText('iso 第一条');
    await lost(page).locator('button').click();
    await page.locator('#msg-input').press('Enter');
    await expect.poll(() => sends(mock).length).toBe(2);
    expect(sends(mock)[1]).toMatchObject({ key: m.key, text: 'iso 第一条', workspace: '/home/user/iso' });
  });
});

test('an agent\'s transcript on screen takes no bubble of the session\'s', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.say('iso 主会话的');
    await page.evaluate(async () => {
      const { nzViews } = await import('/static/nz_util.js');
      nzViews.agent.activeTaskID = () => 't1';
      document.getElementById('events-scroll').textContent = 'iso agent pane';
    });
    await h.cut();
    await page.waitForTimeout(200);
    await expect(page.locator('#events-scroll')).toHaveText('iso agent pane');
  });
});

test('logged on a page further back: loading it settles the bubble', async ({ browser }) => {
  const mine = user('iso 早就到了', 2000);
  const later = { type: 'text', detail: 'iso 很长的回合', time: 5000, uuid: 'uc-t5' };
  const keyEvents = { [A]: [OLD], [B]: [OLD] };
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    await h.say('iso 早就到了');
    await h.cut();
    await h.subscribed(A, [], false);
    keyEvents[A] = [OLD, mine, later];
    await h.open(B);
    await page.click('.session-card[data-key="' + A + '"]');
    await expect.poll(() => h.conn().messages.filter((m) => m.type === 'subscribe' && m.key === A).length).toBe(2);
    h.conn().send({ type: 'history', key: A, initial: true, has_more: true, events: [later] });
    await expect(page.locator('#events-scroll')).toContainText('iso 很长的回合');
    await expect(lost(page)).toHaveCount(1);
    await page.click('#earlier-events-btn');
    await expect(lost(page)).toHaveCount(0);
    await expect(users(page)).toHaveCount(1);
  }, { keyEvents });
});

test('another tab that took the text over and sent it: this one does not bring it back', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await h.open(A);
    await h.say('iso 换个标签页发');
    await h.open(B);
    const other = await page.context().newPage();
    await other.goto(mock.url + '/dashboard');
    await waitForWs(other, 'CONNECTED');
    await other.click('.session-card[data-key="' + A + '"]');
    await expect(other.locator('#msg-input')).toHaveText('iso 换个标签页发');
    await other.locator('#msg-input').press('Enter');
    await expect.poll(() => sends(mock).length).toBe(2);
    h.conn().send({ type: 'send_ack', id: sends(mock)[1].id, key: A, status: 'accepted' });
    await expect.poll(() => drafts(page)).toBe('{}');
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 别的');
    await page.evaluate(() => window.dispatchEvent(new Event('pagehide')));
    expect(await drafts(page)).toContain('iso 别的');
    expect(await drafts(page)).not.toContain('iso 换个标签页发');
  });
});

test('another tab that never had the text: its own draft does not push it out', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page, mock } = h;
    await h.open(A);
    const other = await page.context().newPage();
    await other.goto(mock.url + '/dashboard');
    await waitForWs(other, 'CONNECTED');
    await other.click('.session-card[data-key="' + A + '"]');
    await page.locator('#msg-input').click();
    await page.keyboard.insertText('iso 本页发的');
    await page.keyboard.press('Enter');
    await expect.poll(() => sends(mock).length).toBe(1);
    await page.click('.session-card[data-key="' + B + '"]');
    await other.locator('#msg-input').click();
    await other.keyboard.insertText('iso 那页写的');
    await other.evaluate(() => window.dispatchEvent(new Event('pagehide')));
    await expect.poll(() => page.evaluate(() => { window.dispatchEvent(new Event('pagehide')); return localStorage.getItem('nz:drafts'); })).toContain('iso 本页发的\\niso 那页写的');
  });
});

test('an acked message whose echo went unseen leaves the next one alike its own', async ({ browser }) => {
  const later = { type: 'text', detail: 'iso 很长的回合', time: 5000, uuid: 'uc-t5' };
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const first = await h.say('继续');
    h.conn().send({ type: 'send_ack', id: first.id, key: A, status: 'accepted' });
    await h.open(B);
    await h.open(A, [later]);
    await h.say('继续');
    h.conn().send({ type: 'event', key: A, event: user('继续', 6000) });
    await expect(page.locator('#events-scroll .optimistic-msg')).toHaveCount(0);
    await expect(users(page)).toHaveCount(1);
  });
});

test('put back by Stop, then refused: the text is there once', async ({ browser }) => {
  await run(browser, async (h) => {
    const { page } = h;
    await h.open(A);
    const m = await h.say('iso 只一次');
    h.conn().send({ type: 'send_ack', id: m.id, key: A, status: 'accepted' });
    await page.locator('#msg-input').press('Escape');
    await page.locator('#msg-input').press('Escape');
    await expect.poll(() => boxText(page)).toBe('iso 只一次');
    h.conn().send({ type: 'send_ack', id: m.id, key: A, status: 'error', error: 'iso max procs' });
    await expect(page.locator('#toast')).toContainText('iso max procs');
    expect(await boxText(page)).toBe('iso 只一次');
  });
});
