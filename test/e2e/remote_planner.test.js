// E2E: the Planner of another node (docs/rfc/remote-planner.md). A primary
// whose own Planner is off shows the Planner of the node advertising one:
// the session list groups by node, that node first, its dispatched session
// in its workspace's group;
// the Planner page reads and writes the node's routes through
// /api/remote/<node>/, subscribes to the node's planner:main, and a message
// sent there is dispatched and reported on the node and shown here; the
// node's 等你 items act on the node; a node that went offline says so and
// takes no message. Desktop and phone.
//
// The page works a node's lines of work as it works this machine's (planner
// RFC D153): the left column lists the node's lines in progress and its
// 其他, a line opens on its conversation with its panel, what is said to it
// goes to the node's fronts/send, and its open items, the line itself, the
// patrol's findings and the reply box of a card are written on the node. A
// node of a version that serves no ledger shows "Planner 总览" alone.
const fs = require('fs');
const path = require('path');
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { openOther, openPanel } = require('./planner_left');
const { waitForWs } = require('./shim_wait');

const PLANNER = 'planner:main';
const NODE = 'pc';
const OLD_TASK = 'task:aaaaaaaaaaaa';
const NEW_TASK = 'task:bbbbbbbbbbbb';
const MAC_WS = '/Users/me/workspace/naozhi';
const LINE = 'readme';
const WS_ID = 'ws_naozhi01';
const FINDING = WS_ID + '/doc-stale-install';
const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();

// SHOTS, when set, is a directory the screenshots are also copied to.
const SHOTS = process.env.NAOZHI_SHOTS || '';
async function shot(page, name) {
  const file = test.info().outputPath(name + '.png');
  await page.screenshot({ path: file });
  if (SHOTS) {
    fs.mkdirSync(SHOTS, { recursive: true });
    fs.copyFileSync(file, path.join(SHOTS, name + '.png'));
  }
}

function sessions(status) {
  const s = defaultSessions();
  const remote = (key, extra) => Object.assign({
    key, node: NODE, state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude',
    workspace: MAC_WS, project: 'naozhi', last_active: now - 60000, last_prompt: 'iso remote ' + key,
  }, extra);
  s.sessions.push(
    remote(OLD_TASK, { platform: 'task', purpose: 'task', purpose_title: 'iso 整理 README', user_label: 'iso 整理 README', state: 'running', created_at: now - 90000 }),
    remote('dashboard:direct:2026-01-02-090000-1:general', { created_at: now - 80000 }),
  );
  s.nodes = {
    local: { display_name: 'EC2', status: 'ok' },
    [NODE]: { display_name: 'MBP', status: status || 'ok', caps: ['files', 'planner', 'subscribe-history'] },
  };
  return s;
}

function remote() {
  const r = {
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: { ws_naozhi01: 'naozhi' } },
    tasks: { tasks: [{ id: OLD_TASK, kind: 'session', title: 'iso 整理 README', state: 'doing', at: iso(now - 90000), created: iso(now - 90000) }] },
    inbox: {
      open: [{ id: 'in_q1', kind: 'question', level: 'timely', unit: OLD_TASK, title: 'iso 要不要顺手改 CHANGELOG？', why: '会话在问你', created: iso(now - 120000), state: 'open', source: 'health:' + OLD_TASK }],
      closed: [], counts: { open: 1, badge: 1 },
    },
    custody: { paused: false, sessions: [{ key: OLD_TASK, on: true, state: 'on', by: 'auto', sent: 0, max: 8 }] },
    events: {
      [PLANNER]: [{ type: 'text', detail: 'iso 早上好，昨天的 README 还在整理。', time: now - 50000, uuid: 'r-t0' }],
      [NEW_TASK]: [
        { type: 'user', detail: '在 naozhi 里跑一遍 go vet', time: now - 1000, uuid: 'n-u1' },
        { type: 'text', detail: 'iso go vet 没有报错。', time: now - 500, uuid: 'n-t1' },
      ],
    },
  };
  // The node's Planner takes the message, dispatches, the session reports.
  r.onSend = (body) => {
    const t = Date.now();
    const ev = r.events[PLANNER];
    ev.push({ type: 'user', detail: body.text, time: t, uuid: 'r-u1' });
    ev.push({ type: 'text', detail: '好，派一个会话去跑。\n\n```naozhi-action\n' + JSON.stringify({ type: 'dispatch', workspace: 'ws_naozhi01', title: 'iso 跑 go vet', message: '跑一遍 go vet' }) + '\n```', time: t + 1, uuid: 'r-t1' });
    ev.push({ type: 'peer_message', detail: 'iso go vet 没有报错，什么都没改。', summary: 'iso go vet 没有报错，什么都没改。', from: NEW_TASK, time: t + 2, uuid: 'r-p1' });
    ev.push({ type: 'text', detail: '「iso 跑 go vet」（`' + NEW_TASK + '`）做完了：go vet 没有报错。', time: t + 3, uuid: 'r-t2' });
    ev.push({ type: 'result', time: t + 4, uuid: 'r-r1' });
    r.tasks.tasks.push({ id: NEW_TASK, kind: 'session', title: 'iso 跑 go vet', state: 'done', by: 'planner', why: '会话汇报 go vet 通过', at: iso(t + 3), created: iso(t + 1) });
  };
  return r;
}

// withLedger gives node r its ledger of the lines of work, as a node of this
// version serves it to another's page: one line in progress with the
// dispatched session its own and an open item under it, a finding the
// patrol filed, the line's conversation and what was done for it.
function withLedger(r) {
  const member = { key: OLD_TASK, title: 'iso 整理 README', live: true, status: 'running', task: 'doing', last_active: iso(now - 60000) };
  const line = { id: LINE, name: 'iso 文档整理', state: 'README 整理中', next: '补安装步骤', sessions: [OLD_TASK], created: iso(now - 3600000), updated: iso(now - 60000), members: [member] };
  r.fronts = {
    writable: true,
    fronts: [line],
    items: [
      { id: 'i0000101', text: 'iso 补上安装步骤', from: 'report', front: LINE, source: OLD_TASK, created: iso(now - 300000) },
      { id: 'i0000102', text: 'iso 安装文档过期了', from: 'patrol', workspace: WS_ID, source: 'patrol:' + FINDING, created: iso(now - 400000) },
    ],
    findings: { [FINDING]: { kind: 'doc', size: 'S', confidence: 'high', state: 'item', impact: '照着装不上', fix: '改成现在的命令', evidence: [{ text: 'README.md:12' }] } },
    loose: [],
  };
  r.frontTalk = { [LINE]: { front: line, sessions: [member], entries: [
    { key: OLD_TASK, title: member.title, kind: 'brief', time: now - 3000000, event: { uuid: 'm-b', type: 'user', time: now - 3000000, source: 'planner', summary: 'iso 把 README 整理一遍。', detail: 'iso 把 README 整理一遍。' } },
    { key: OLD_TASK, title: member.title, kind: 'reply', time: now - 2400000, event: { uuid: 'm-r1', type: 'text', time: now - 2400000, summary: 'iso 目录理好了，安装步骤还没写。', detail: 'iso 目录理好了，安装步骤还没写。' } },
    { key: OLD_TASK, title: member.title, kind: 'note', time: now - 1800000, note: { id: 'p0123456789ab', text: 'iso 安装步骤和 CI 脚本对不上', why: 'README.md 第 12 行' } },
  ] } };
  r.frontSend = {};
  r.frontActivity = { [LINE]: [{ id: 'a1', time: iso(now - 1800000), kind: 'note', key: OLD_TASK, title: member.title, text: 'iso 安装步骤和 CI 脚本对不上', why: 'README.md 第 12 行' }] };
  return r;
}

// putImage pastes a PNG into the Planner box, or drops one on it.
async function putImage(page, how) {
  await page.evaluate((h) => {
    const dt = new DataTransfer();
    dt.items.add(new File([new Uint8Array([137, 80, 78, 71])], 'shot.png', { type: 'image/png' }));
    const input = document.getElementById('pl-input');
    input.focus();
    if (h === 'paste') input.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
    else document.getElementById('pl-composer').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
  }, how);
}

const VIEWPORTS = [
  { name: 'desktop', width: 1280, height: 800 },
  { name: 'phone', width: 390, height: 844, isMobile: true, hasTouch: true },
];

for (const vp of VIEWPORTS) {
  test(vp.name + ': the list groups by node, the Planner node first', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: remote() }, planner: { enabled: false } });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      const list = page.locator('#session-list');
      const nodes = list.locator('.node-header');
      await expect(nodes).toHaveCount(2);
      // The node the Planner runs on leads, tagged; this one follows.
      await expect(nodes.nth(0).locator('.sh-name')).toHaveText('MBP');
      await expect(nodes.nth(0).locator('.node-tag')).toHaveText('Planner');
      await expect(nodes.nth(1).locator('.sh-name')).toHaveText('本机 · EC2');
      await expect(nodes.nth(1).locator('.node-tag')).toHaveCount(0);
      // Under the node, its dispatched session sits in its workspace's
      // group (the remote naozhi project), marked 派出.
      // The 只看 Planner 派出 chip leads the list, above the nodes.
      await expect(list.locator(':scope > .sb-filter')).toHaveCount(1);
      const rows = await list.locator(':scope > :not(.sb-filter)').evaluateAll((els) => els.map((e) =>
        e.classList.contains('node-header') ? 'N:' + e.dataset.node
          : e.classList.contains('session-card') ? 'C:' + e.dataset.node + ':' + e.dataset.key
            : 'H:' + (e.querySelector('.sh-name')?.textContent || '')));
      const firstLocal = rows.indexOf('N:local');
      expect(rows[0]).toBe('N:' + NODE);
      expect(rows[1]).toBe('H:naozhi');
      expect(rows[2]).toBe('C:' + NODE + ':' + OLD_TASK);
      await expect(list.locator('.session-card[data-key="' + OLD_TASK + '"] .sc-origin.kind-planner')).toHaveText('派出');
      expect(rows.slice(1, firstLocal).every((r) => !r.startsWith('C:') || r.startsWith('C:' + NODE))).toBe(true);
      expect(rows.slice(firstLocal).every((r) => !r.startsWith('C:') || r.startsWith('C:local'))).toBe(true);
      await page.screenshot({ path: test.info().outputPath('remote-list-' + vp.name + '.png') });

      // Folding a node leaves its header and its count.
      await nodes.nth(0).locator('.sh-collapse').click();
      await expect(list.locator('.session-card[data-node="' + NODE + '"]')).toHaveCount(0);
      await expect(list.locator('.node-header[data-node="' + NODE + '"] .sh-count')).toHaveText('2');
      await expect(list.locator('.session-card[data-node="local"]').first()).toBeVisible();
      await page.reload();
      await waitForWs(page, 'CONNECTED');
      await expect(list.locator('.node-header')).toHaveCount(2);
      await expect(list.locator('.session-card[data-node="' + NODE + '"]')).toHaveCount(0);
      await list.locator('.node-header[data-node="' + NODE + '"] .sh-collapse').click();
      await expect(list.locator('.session-card[data-node="' + NODE + '"]')).toHaveCount(2);
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });

  test(vp.name + ': the node\'s Planner takes a message, dispatches there and reports here', async ({ browser }) => {
    test.setTimeout(60000);
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const node = withLedger(remote());
    const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false } });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('body')).toHaveClass(/nz-view-planner/);
      // The header names the node; the stream is the node's planner:main.
      await expect(page.locator('#pl-host')).toHaveText('MBP');
      const stream = page.locator('#pl-stream');
      await expect(stream).toContainText('iso 早上好');
      await expect.poll(() => mock.wsConnections.flatMap((c) => c.messages)
        .some((m) => m.type === 'subscribe' && m.key === PLANNER && m.node === NODE)).toBe(true);
      // Uploads stay here: no attachment to another node's Planner, also
      // none pasted or dropped into the box.
      await expect(page.locator('#pl-attach')).toBeDisabled();
      await expect(page.locator('#pl-input')).toBeEnabled();
      await putImage(page, 'paste');
      await putImage(page, 'drop');
      await expect(page.locator('#pl-file-preview .file-thumb')).toHaveCount(0);
      await expect(page.locator('#toast')).toHaveText('发给别的节点的消息不能带附件');
      // The badge counts the node's question; 要你处理 lists it.
      await expect(page.locator('#abnav-planner-count')).toHaveText('1');
      if (vp.isMobile) {
        // The folded block counts that node's lines of work in progress.
        await expect(page.locator('#pl-left-toggle')).toHaveText('要你处理 1 · 事 1');
        await page.click('#pl-left-toggle');
      }
      const card = page.locator('#pl-wait .pl-card[data-id="' + NODE + '|in_q1"]');
      await expect(card).toContainText('iso 要不要顺手改 CHANGELOG？');
      // The card names the node's line its session is one of.
      await expect(card.locator('.pl-kind-of')).toHaveText('iso 文档整理');
      // 进行中的事 lists the node's lines under "Planner 总览", which is
      // lit: the line's session runs, an item of it is open. The patrol's
      // item is 其他's; the session, being the line's, is not listed there.
      await expect(page.locator('#pl-front .pl-group-h')).toHaveText('进行中的事 1');
      await expect(page.locator('#pl-front .th-row .th-name')).toHaveText(['Planner 总览', 'iso 文档整理']);
      await expect(page.locator('#pl-front .th-row').first()).toHaveClass(/sel/);
      const line = page.locator('#pl-front .th-row[data-id="' + LINE + '"]');
      await expect(line.locator('.th-word')).toHaveText('在跑 1');
      await expect(line.locator('.th-left')).toHaveText('未了 1');
      await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1');
      await expect(page.locator('#pl-task .tk-card[data-id="' + OLD_TASK + '"]')).toHaveCount(0);
      // The ledger was read on the node, through the primary; this node's
      // own was not asked.
      expect(mock.remoteCalls.some((c) => c.method === 'GET' && c.path === '/api/planner/fronts')).toBe(true);
      await shot(page, 'remote-planner-left-' + vp.name);
      // Closing it closes the node's item.
      await card.locator('.pl-close').click();
      await expect.poll(() => mock.remoteCalls.filter((c) => c.method === 'POST').map((c) => [c.path, c.body]))
        .toEqual([['/api/inbox/close', { id: 'in_q1' }]]);
      if (vp.isMobile) await page.click('#pl-left-toggle');

      // A message goes to the node's Planner; its dispatch and the report come back.
      await page.fill('#pl-input', 'iso 在 naozhi 里跑一遍 go vet');
      await page.click('#pl-send');
      await expect.poll(() => mock.remoteCalls.filter((c) => c.path === '/api/planner/send').map((c) => c.body))
        .toEqual([{ text: 'iso 在 naozhi 里跑一遍 go vet' }]);
      await expect(stream.locator('.pl-act-dispatch .pl-act-h')).toHaveText('派出 · iso 跑 go vet · naozhi · 跑一遍 go vet', { timeout: 15000 });
      await expect(stream.locator('.pl-act-dispatch dd').first()).toHaveText('naozhi');
      await expect(stream).toContainText('go vet 没有报错', { timeout: 15000 });
      // The new task is the node's; opening it reads its events on the node.
      if (vp.isMobile) await page.click('#pl-left-toggle');
      const done = page.locator('#pl-task .tk-card[data-id="' + NEW_TASK + '"]');
      await expect(page.locator('#pl-other-toggle')).toContainText('已完成 1', { timeout: 15000 });
      await openOther(page, 'done');
      await expect(done).toContainText('iso 跑 go vet');
      await done.locator('.tk-open').click();
      await expect(page.locator('#pl-sess')).toHaveAttribute('data-node', NODE);
      await expect(page.locator('#pl-sess-stream')).toContainText('iso go vet 没有报错。');
      await page.screenshot({ path: test.info().outputPath('remote-task-' + vp.name + '.png') });
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

// A node of a version that does not serve its ledger to another's page
// (its routes answer 404 through the primary): the column is not blank for
// it. 进行中的事 is "Planner 总览" alone, the node's sessions list under
// 其他, and no card takes a typed reply.
test('a node that serves no ledger shows Planner 总览 alone, its sessions under 其他', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  const node = remote();
  node.inbox.open.push({ id: 'in_r1', kind: 'question', level: 'timely', unit: OLD_TASK, title: 'iso 用哪个标题？', why: '派出的任务在等你决定', created: iso(now - 60000), state: 'open', source: 'report:' + OLD_TASK });
  node.inbox.counts = { open: 2, badge: 2 };
  const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false } });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-host')).toHaveText('MBP');
    await expect(page.locator('#pl-wait .pl-card')).toHaveCount(2);
    await expect(page.locator('#pl-front .pl-group-h')).toHaveText('进行中的事');
    await expect(page.locator('#pl-front .th-row .th-name')).toHaveText(['Planner 总览']);
    await expect(page.locator('#pl-front .th-row')).toHaveClass(/sel/);
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 会话 1');
    // With that one row the part is no taller than it, 其他 right under.
    const part = await page.locator('.pl-g-things').boundingBox();
    const home = await page.locator('#pl-front .th-row').boundingBox();
    expect(part.y + part.height - (home.y + home.height)).toBeLessThanOrEqual(2);
    await openOther(page, 'sess');
    await expect(page.locator('#pl-task .tk-card[data-id="' + OLD_TASK + '"]')).toContainText('iso 整理 README');
    // That node takes no message to a session from this page.
    await expect(page.locator('#pl-wait .pl-reply')).toHaveCount(0);
    expect(mock.remoteCalls.filter((c) => c.method !== 'GET')).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// The node's lines of work are worked from here as this machine's are
// (D153): a line opens on its conversation, read on the node; the input box
// speaks to it through the node's fronts/send, with no attachment; a card
// whose session waits on your word takes a typed reply, sent to that
// session on the node; 活动 and 没用 on a note of the Planner's go there
// too. Nothing of it reaches this node's own routes.
for (const vp of VIEWPORTS) {
  test(vp.name + ': a node\'s line of work opens on its conversation, takes what you say and a reply to its card', async ({ browser }) => {
    test.setTimeout(60000);
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const errors = [];
    page.on('pageerror', (e) => errors.push(String(e)));
    const node = withLedger(remote());
    node.inbox.open.push({ id: 'in_r1', kind: 'question', level: 'timely', unit: OLD_TASK, title: 'iso 用哪个标题？', why: '派出的任务在等你决定', created: iso(now - 60000), state: 'open', source: 'report:' + OLD_TASK });
    node.inbox.counts = { open: 2, badge: 2 };
    // This node has a ledger and a line of its own with the same id: none
    // of what follows may touch it.
    const mock = await startMockServer({
      ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false },
      fronts: { writable: true, items: [], fronts: [{ id: LINE, name: 'iso 本机的线', sessions: [], members: [], created: iso(now - 60000), updated: iso(now - 30000) }] },
      frontTalk: {}, frontSend: {}, frontActivity: {},
    });
    const posts = (p) => mock.remoteCalls.filter((c) => c.method === 'POST' && c.path === p).map((c) => c.body);
    const unfold = async () => { if (vp.isMobile && (await page.locator('#pl-left-toggle').getAttribute('aria-expanded')) !== 'true') await page.click('#pl-left-toggle'); };
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('#pl-host')).toHaveText('MBP');
      await unfold();
      const line = page.locator('#pl-front .th-row[data-id="' + LINE + '"]');
      await expect(line.locator('.th-name')).toHaveText('iso 文档整理');

      // The reply box of the card whose session waits on your word.
      const card = page.locator('#pl-wait .pl-card[data-id="' + NODE + '|in_r1"]');
      await expect(card.locator('.pl-kind-of')).toHaveText('iso 文档整理');
      const reply = card.locator('.pl-reply input');
      await expect(reply).toBeVisible();
      await reply.fill('iso 用第二个标题');
      await reply.press('Enter');
      await expect(card.locator('.pl-replied')).toHaveText('已回复iso 用第二个标题');
      await expect.poll(() => posts('/api/planner/fronts/send')).toEqual([{ key: OLD_TASK, text: 'iso 用第二个标题' }]);

      // The line: its conversation, as the node's talk gives it.
      await line.locator('.th-main').click();
      await expect(page.locator('#pl-thing')).toBeVisible();
      await expect(page.locator('#pl-thing-name')).toHaveText('iso 文档整理');
      // The header says whose line this is: the Planner's own header, which
      // names the node, gave way to the line's.
      await expect(page.locator('#pl-host')).toBeHidden();
      await expect(page.locator('#pl-thing-host')).toBeVisible();
      await expect(page.locator('#pl-thing-host')).toHaveText('MBP');
      const stream = page.locator('#pl-thing-stream');
      await expect(stream.locator('.tt-brief .tt-brief-goal')).toHaveText('iso 把 README 整理一遍。');
      await expect(stream.locator('.event.text .event-content')).toContainText('iso 目录理好了，安装步骤还没写。');
      await expect(stream.locator('.gw-note-pl .gw-note-text')).toHaveText('iso 安装步骤和 CI 脚本对不上');
      expect(mock.remoteCalls.some((c) => c.method === 'GET' && c.path === '/api/planner/fronts/talk' && c.query === 'id=' + LINE)).toBe(true);

      // The input box speaks to the line, on the node, with no attachment.
      const input = page.locator('#pl-input');
      await expect(input).toBeEnabled();
      // A phone's box is narrow: the name is cut to it.
      await expect(input).toHaveAttribute('placeholder', vp.isMobile ? /^对「iso 文档.*」说…$/ : '对「iso 文档整理」说…');
      await expect(page.locator('#pl-target-note')).toHaveText('');
      await expect(page.locator('#pl-attach')).toBeDisabled();
      await putImage(page, 'paste');
      await expect(page.locator('#pl-file-preview .file-thumb')).toHaveCount(0);
      await expect(page.locator('#toast')).toHaveText('发给别的节点的消息不能带附件');
      await input.fill('iso 安装步骤照 CI 脚本写');
      await page.click('#pl-send');
      await expect.poll(() => posts('/api/planner/fronts/send').at(-1)).toEqual({ id: LINE, text: 'iso 安装步骤照 CI 脚本写' });
      // What was said shows as yours, once: the node's record holds it.
      await expect(stream.locator('.pl-pending')).toHaveCount(0, { timeout: 10000 });
      await expect(stream.locator('.event.user .event-content').last()).toHaveText('iso 安装步骤照 CI 脚本写');
      await expect(stream.locator('.event.user')).toHaveCount(1);
      await expect(input).toHaveValue('');
      await shot(page, 'remote-line-talk-' + vp.name);

      // 没用 on the Planner's note is marked on the node.
      await stream.locator('.gw-note-pl .gw-note-btn').click();
      await expect(stream.locator('.gw-note-pl .gw-note-done')).toHaveText('已标没用');
      await expect.poll(() => posts('/api/sessions/notes/useless')).toEqual([{ key: OLD_TASK, id: 'p0123456789ab' }]);

      // The panel: the line's open item, its session, what was done for it.
      if (vp.isMobile) {
        await page.locator('#pl-thing-more > summary').click();
        await page.locator('#pl-thing-tools [data-action="thing-panel"]').click();
      }
      await openPanel(page, 'items');
      await expect(page.locator('#pl-panel-items .fr-item-t')).toHaveText(['iso 补上安装步骤']);
      await openPanel(page, 'sess');
      await expect(page.locator('#pl-panel-sess .th-member')).toHaveCount(1);
      await openPanel(page, 'act');
      await expect(page.locator('#pl-panel-act .act-row .act-text')).toHaveText(['iso 安装步骤和 CI 脚本对不上']);
      expect(mock.remoteCalls.some((c) => c.method === 'GET' && c.path === '/api/planner/fronts/activity' && c.query === 'id=' + LINE)).toBe(true);
      await shot(page, 'remote-line-panel-' + vp.name);

      // This node's own ledger, line and sessions were asked nothing.
      expect(mock.frontSendCalls).toEqual([]);
      expect(mock.frontTalkCalls).toEqual([]);
      expect(mock.frontActivityCalls).toEqual([]);
      expect(mock.noteUselessCalls).toEqual([]);
      expect(mock.sendCalls).toEqual([]);
      expect(errors).toEqual([]);
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

// The node's ledger is edited from here: an open item added and struck, the
// line's fields saved, a finding of the patrol's turned down, the Planner's
// question about the line answered in its conversation, the line ended.
// Each is written on the node; this node's own ledger, with a line of the
// same id, is left as it was.
test('a node\'s ledger is edited from here: items, the line, a finding, a question, and its end', async ({ browser }) => {
  test.setTimeout(60000);
  const ctx = await browser.newContext({ viewport: { width: 1512, height: 900 } });
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  const node = withLedger(remote());
  node.inbox.open.push({ id: 'in_ask', kind: 'question', level: 'timely', unit: PLANNER, title: 'iso 安装步骤写给谁看？', why: 'iso 新人照着装的多', created: iso(now - 30000), state: 'open',
    source: 'ask:front:' + LINE, decision: { handler: 'ask', actions: ['新人', '老手'] } });
  node.inbox.counts = { open: 2, badge: 2 };
  const own = { writable: true, items: [], fronts: [{ id: LINE, name: 'iso 本机的线', state: '本机的现状', sessions: [], members: [], created: iso(now - 60000), updated: iso(now - 30000) }] };
  const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false }, fronts: own, frontTalk: {}, frontSend: {} });
  const posts = (p) => mock.remoteCalls.filter((c) => c.method === 'POST' && c.path === p).map((c) => c.body);
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-host')).toHaveText('MBP');
    const line = page.locator('#pl-front .th-row[data-id="' + LINE + '"]');
    await expect(line.locator('.th-name')).toHaveText('iso 文档整理');
    // The Planner's question about the line makes its row say 等你, and its
    // card names the line.
    await expect(line.locator('.th-word')).toHaveText('等你');
    const asked = page.locator('#pl-wait .pl-card[data-id="' + NODE + '|in_ask"]');
    await expect(asked.locator('.pl-kind-of')).toHaveText('iso 文档整理');

    // 未了: one added, the report's struck.
    await line.locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await openPanel(page, 'items');
    const items = page.locator('#pl-panel-items');
    await items.locator('.fr-add input').fill('iso 加一段卸载说明');
    await items.locator('.fr-add input').press('Enter');
    await expect(items.locator('.fr-item-t')).toHaveText(['iso 补上安装步骤', 'iso 加一段卸载说明']);
    await expect.poll(() => posts('/api/planner/fronts')).toEqual([{ item: { text: 'iso 加一段卸载说明', front: LINE } }]);
    await items.locator('.fr-item[data-id="i0000101"] .fr-item-x').click();
    await expect(items.locator('.fr-item-t')).toHaveText(['iso 加一段卸载说明']);
    await expect.poll(() => posts('/api/planner/fronts').at(-1)).toEqual({ item_done: 'i0000101' });

    // The question stands in the line's conversation and answers there, on
    // the node; its card leaves 要你处理 and the line no longer waits.
    const q = page.locator('#pl-thing-stream .tt-q[data-item="' + NODE + '|in_ask"]');
    await expect(q).toHaveAttribute('data-state', 'open');
    await expect(q.locator('.pl-card-acts button')).toHaveText(['新人', '老手']);
    await q.locator('.pl-card-acts button', { hasText: '新人' }).click();
    await expect.poll(() => posts('/api/inbox/decide')).toEqual([{ id: 'in_ask', action: '新人' }]);
    await expect(asked).toHaveCount(0);
    await expect(q).toHaveAttribute('data-state', 'closed');
    await expect(q.locator('.tt-q-done')).toHaveText('你选了新人');
    await expect(line.locator('.th-word')).toHaveText('在跑 1');

    // 编辑: the line's fields, saved on the node.
    await line.hover();
    await line.locator('.th-line .tk-more').click();
    await expect(line.locator('.tk-act')).toHaveText(['编辑', '结束']);
    await line.locator('[data-action="front-edit"]').click();
    const form = line.locator('.fr-edit');
    await form.locator('textarea[data-field="state"]').fill('iso 安装步骤在写');
    await form.locator('[type="submit"]').click();
    await expect(line.locator('.fr-state')).toHaveText('iso 安装步骤在写');
    await expect.poll(() => posts('/api/planner/fronts').at(-1)).toEqual({ id: LINE, state: 'iso 安装步骤在写', next: '补安装步骤', waiting: '' });
    await shot(page, 'remote-line-edit');

    // 巡查: the finding opens with what was found, and 不做 turns it down.
    await openOther(page, 'patrol');
    const finding = page.locator('#pl-items .fr-item[data-id="i0000102"]');
    await finding.locator('[data-action="front-item-more"]').click();
    await expect(finding.locator('.fr-detail-meta')).toHaveText('doc · S · 把握大');
    await expect(finding.locator('[data-action="front-item-decide"]')).toHaveText(['做', '不做', '这类别再提', '这个工作区别巡查了']);
    await finding.locator('[data-choice="skip"]').click();
    await expect(finding).toHaveCount(0);
    await expect.poll(() => posts('/api/planner/patrol/decide')).toEqual([{ ref: FINDING, choice: 'skip' }]);

    // 结束: the line leaves the column, which goes back to the Planner's
    // own conversation.
    await line.hover();
    await line.locator('[data-action="front-close"]').click();
    await expect(page.locator('#pl-front .th-row .th-name')).toHaveText(['Planner 总览']);
    await expect(page.locator('#pl-thing')).toBeHidden();
    await expect.poll(() => posts('/api/planner/fronts').at(-1)).toEqual({ id: LINE, close: true });

    // This node's own ledger was neither read into the column nor written.
    expect(mock.frontsCalls).toEqual([]);
    expect(mock.patrolCalls).toEqual([]);
    expect(mock.inboxCalls).toEqual([]);
    expect(own.fronts[0].state).toBe('本机的现状');
    expect(errors).toEqual([]);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

test('a node gone offline says so and takes no message', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  const node = Object.assign(remote(), { offline: true });
  const mock = await startMockServer({ ws: true, sessions: sessions('offline'), remote: { [NODE]: node }, planner: { enabled: false } });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await expect(page.locator('.node-header[data-node="' + NODE + '"] .node-state')).toHaveText('离线');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-status')).toHaveText('离线');
    await expect(page.locator('#pl-note')).toContainText('MBP 离线');
    await expect(page.locator('#pl-input')).toBeDisabled();
    await expect(page.locator('#pl-send')).toBeDisabled();
    await page.screenshot({ path: test.info().outputPath('remote-offline.png') });
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// The brief shown with another node's Planner is that node's: a session it
// links opens as that node's (this node may have one of the same key), and
// a line of work it links is that node's, opened from the ledger the page
// shows — not the line of the same id this node's ledger has.
test('a link in another node\'s brief goes to that node\'s session and to that node\'s line', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  const node = withLedger(remote());
  const d = new Date(now);
  node.briefs = [{
    day: d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0'), at: iso(now - 40000), sent: true, counts: { results: 2 },
    markdown: '自 11/3 08:30 以来：新结果 2\n\n### 新结果（2）\n- [「iso 文档整理」](#planner&thing=' + LINE + ') · iso 整理 README\n- [iso 整理 README](#session=' + encodeURIComponent(OLD_TASK) + ')\n',
  }];
  const mock = await startMockServer({
    ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false },
    // This node's ledger has a line of the id the other node's brief names.
    fronts: { writable: true, items: [], fronts: [{ id: LINE, name: 'iso 本机的线', sessions: [], members: [], created: iso(now - 60000), updated: iso(now - 30000) }] },
    frontTalk: {},
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const links = page.locator('#pl-stream > .pl-brief .md a.md-link');
    await expect(links).toHaveCount(2);
    await links.nth(0).click();
    await expect(page.locator('#pl-thing')).toBeVisible();
    await expect(page.locator('#pl-thing-name')).toHaveText('iso 文档整理');
    await expect(page.locator('#pl-thing-stream')).toContainText('iso 目录理好了，安装步骤还没写。');
    expect(mock.frontTalkCalls).toEqual([]);
    // Back to the brief, in the Planner's own conversation.
    await page.locator('#pl-front .th-row').first().locator('.th-main').click();
    await expect(page.locator('#pl-thing')).toBeHidden();

    await links.nth(1).click();
    await expect(page.locator('body')).not.toHaveClass(/nz-view-planner/);
    await expect(page.locator('.session-card.active')).toHaveAttribute('data-node', NODE);
    await expect(page.locator('.session-card.active')).toHaveAttribute('data-key', OLD_TASK);
    expect(ctx.pages()).toHaveLength(1);
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// Both nodes run a Planner (remote-planner.md §2: each manages its own
// node). The page opens on this node's; the header switches to the other,
// and the conversation, the message sent, 任务, 等你 and its count follow
// the Planner shown, never mixing the two; switching back returns them.
for (const vp of VIEWPORTS) {
  test(vp.name + ': with a Planner on each node the header switches between them, nothing crossing', async ({ browser }) => {
    test.setTimeout(60000);
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    const node = withLedger(remote());
    const LOCAL_TASK = 'task:cccccccccccc';
    const s = sessions();
    s.sessions.push({ key: LOCAL_TASK, node: 'local', state: 'ready', platform: 'task', agent: 'general', cli_name: 'claude', purpose: 'task', purpose_title: 'iso EC2 清日志', user_label: 'iso EC2 清日志', workspace: '/home/ec2-user/workspace/naozhi', last_active: now - 30000 });
    const mock = await startMockServer({
      ws: true, sessions: s, remote: { [NODE]: node },
      planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
      plannerEvents: [{ type: 'text', detail: 'iso 这里是 EC2 的 Planner。', time: now - 40000, uuid: 'l-t0' }],
      tasks: { tasks: [{ id: LOCAL_TASK, kind: 'session', title: 'iso EC2 清日志', state: 'doing', at: iso(now - 30000), created: iso(now - 30000) }] },
      // This node's ledger: one line of work, the dispatched session its own.
      fronts: { writable: true, items: [], fronts: [{ id: 'logs', name: 'iso 清日志', state: '在清', sessions: [LOCAL_TASK], created: iso(now - 60000), updated: iso(now - 30000),
        members: [{ key: LOCAL_TASK, title: 'iso EC2 清日志', live: true, status: 'running', task: 'doing' }] }] },
      inbox: {
        open: [
          { id: 'in_l1', kind: 'error', level: 'timely', unit: LOCAL_TASK, title: 'iso EC2 清日志 失败', why: '', created: iso(now - 60000), state: 'open', source: 'health:failed:' + LOCAL_TASK },
          { id: 'in_l2', kind: 'question', level: 'timely', unit: PLANNER, title: 'iso EC2 要重启吗？', why: 'Planner 问你', created: iso(now - 50000), state: 'open', source: 'ask:1', decision: { handler: 'ask', actions: ['重启', '不重启'] } },
        ],
        closed: [], counts: { open: 2, badge: 2 },
      },
    });
    const wsSubs = () => mock.wsConnections.flatMap((c) => c.messages).filter((m) => m.type === 'subscribe' && m.key === PLANNER);
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      // Both nodes are tagged in the list; this one (the Planner shown) leads.
      await expect(page.locator('#session-list .node-header .node-tag')).toHaveCount(2);
      await expect(page.locator('#session-list .node-header').first()).toHaveAttribute('data-node', 'local');

      await page.click('#abnav-planner');
      const pick = page.locator('#pl-host select');
      await expect(pick).toHaveValue('local');
      await expect(pick.locator('option')).toHaveText(['本机 · EC2', 'MBP']);
      const stream = page.locator('#pl-stream');
      await expect(stream).toContainText('iso 这里是 EC2 的 Planner。');
      await expect(page.locator('#abnav-planner-count')).toHaveText('2');
      const things = page.locator('#pl-front .th-row .th-name');
      if (vp.isMobile) {
        await expect(page.locator('#pl-left-toggle')).toHaveText('要你处理 2 · 事 1');
        await page.click('#pl-left-toggle');
      }
      await expect(page.locator('#pl-wait .pl-card')).toHaveCount(2);
      // This node's line of work, its session running; the session is the
      // line's, so 其他 has nothing to hold.
      await expect(page.locator('#pl-front .pl-group-h')).toHaveText('进行中的事 1');
      await expect(things).toHaveText(['Planner 总览', 'iso 清日志']);
      await expect(page.locator('#pl-front .th-row[data-id="logs"] .th-word')).toHaveText('在跑 1');
      await expect(page.locator('.pl-g-other')).toBeHidden();
      if (vp.isMobile) await page.click('#pl-left-toggle');
      await page.screenshot({ path: test.info().outputPath('switch-local-' + vp.name + '.png') });

      // To MBP's: its conversation, its subscription, its lines of work,
      // its sessions and what waits on you there alone; this node's lines
      // are not shown among them.
      await pick.selectOption(NODE);
      await expect(stream).toContainText('iso 早上好');
      await expect(stream).not.toContainText('iso 这里是 EC2 的 Planner。');
      await expect.poll(() => wsSubs().map((m) => m.node || 'local')).toEqual(['local', NODE]);
      await expect.poll(() => mock.wsConnections.flatMap((c) => c.messages).some((m) => m.type === 'unsubscribe' && m.key === PLANNER && !m.node)).toBe(true);
      await expect(page.locator('#abnav-planner-count')).toHaveText('1');
      if (vp.isMobile) {
        await expect(page.locator('#pl-left-toggle')).toHaveText('要你处理 1 · 事 1');
        await page.click('#pl-left-toggle');
      }
      await expect(page.locator('#pl-wait .pl-card')).toHaveCount(1);
      await expect(page.locator('#pl-wait .pl-card[data-id="' + NODE + '|in_q1"]')).toHaveCount(1);
      await expect(page.locator('#pl-front .pl-group-h')).toHaveText('进行中的事 1');
      await expect(things).toHaveText(['Planner 总览', 'iso 文档整理']);
      await expect(page.locator('#pl-front .th-row[data-id="logs"]')).toHaveCount(0);
      await expect(page.locator('#pl-front .th-row[data-id="' + LINE + '"] .th-word')).toHaveText('在跑 1');
      // 其他 holds MBP's patrol item; neither node's session is listed
      // there, each being its own line's.
      await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1');
      await expect(page.locator('#pl-task .tk-card')).toHaveCount(0);
      if (vp.isMobile) await page.click('#pl-left-toggle');
      await page.screenshot({ path: test.info().outputPath('switch-remote-' + vp.name + '.png') });
      await page.fill('#pl-input', 'iso 给 MBP 的话');
      await page.click('#pl-send');
      await expect.poll(() => mock.remoteCalls.filter((c) => c.path === '/api/planner/send').map((c) => c.body.text)).toEqual(['iso 给 MBP 的话']);
      expect(mock.plannerSendCalls).toEqual([]);
      await expect(stream).toContainText('go vet 没有报错', { timeout: 15000 });

      // The pick holds across a reload; switching back returns this node's.
      await page.reload();
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('#pl-host select')).toHaveValue(NODE);
      await page.locator('#pl-host select').selectOption('local');
      await expect(stream).toContainText('iso 这里是 EC2 的 Planner。');
      await expect(stream).not.toContainText('iso 早上好');
      await expect(page.locator('#abnav-planner-count')).toHaveText('2');
      // This node's lines of work are back with it, MBP's gone.
      await expect(page.locator('#pl-front .th-row .th-name')).toHaveText(['Planner 总览', 'iso 清日志']);
      await expect(page.locator('.pl-g-other')).toBeHidden();
      await page.fill('#pl-input', 'iso 给 EC2 的话');
      await page.click('#pl-send');
      await expect.poll(() => mock.plannerSendCalls.map((b) => b.text)).toEqual(['iso 给 EC2 的话']);
      expect(mock.remoteCalls.filter((c) => c.path === '/api/planner/send')).toHaveLength(1);
      // Each node's inbox was written only through its own route.
      expect(mock.remoteCalls.filter((c) => c.method !== 'GET' && c.path !== '/api/planner/send')).toEqual([]);

      // A line's header names its machine only when it is another's:
      // MBP's line says MBP, this node's says none.
      const openLine = async (id) => {
        if (vp.isMobile && (await page.locator('#pl-left-toggle').getAttribute('aria-expanded')) !== 'true') await page.click('#pl-left-toggle');
        await page.locator('#pl-front .th-row[data-id="' + id + '"] .th-main').click();
      };
      await openLine('logs');
      await expect(page.locator('#pl-thing-name')).toHaveText('iso 清日志');
      await expect(page.locator('#pl-thing-host')).toBeHidden();
      await page.screenshot({ path: test.info().outputPath('switch-local-line-' + vp.name + '.png') });
      await openLine('');
      await page.locator('#pl-host select').selectOption(NODE);
      await expect(things).toHaveText(['Planner 总览', 'iso 文档整理']);
      await openLine(LINE);
      await expect(page.locator('#pl-thing-name')).toHaveText('iso 文档整理');
      await expect(page.locator('#pl-thing-host')).toHaveText('MBP');
      await expect(page.locator('#pl-thing-host')).toBeVisible();
      await shot(page, 'switch-remote-line-' + vp.name);
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

// "收到，正在看" by the box is this node's Planner's receipt: switching the
// page to another node's Planner leaves it behind, its answer does not come
// there.
test('desktop: switching to another node\'s Planner drops the receipt of a message to this one', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  const s = defaultSessions();
  s.nodes = { local: { display_name: 'EC2', status: 'ok' }, [NODE]: { display_name: 'MBP', status: 'ok', caps: ['files', 'planner', 'subscribe-history'] } };
  const node = remote();
  const mock = await startMockServer({
    ws: true, sessions: s, remote: { [NODE]: node },
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerEvents: [{ type: 'text', detail: 'iso 本机的 Planner。', time: now - 5000, uuid: 'lc-t1' }],
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-stream')).toContainText('iso 本机的 Planner。');
    await page.fill('#pl-input', 'iso 在吗');
    await page.press('#pl-input', 'Enter');
    await expect.poll(() => mock.plannerSendCalls).toEqual([{ text: 'iso 在吗' }]);
    await expect(page.locator('#pl-target-note')).toHaveText('收到，正在看');
    await page.locator('#pl-host select').selectOption(NODE);
    await expect(page.locator('#pl-stream')).toContainText('iso 早上好');
    await expect(page.locator('#pl-input')).toBeEnabled();
    await expect(page.locator('#pl-target-note')).toHaveText('');
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// Hidden, the page still polls the node's inbox (its badge and
// notifications); the tasks and custody, which only show, wait for the page
// to be seen again.
test('a hidden page reads the node\'s inbox alone; shown again it reads the tasks and custody', async ({ page }) => {
  await page.addInitScript(() => {
    window.__hidden = false;
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => window.__hidden });
    window.__hide = (h) => { window.__hidden = h; document.dispatchEvent(new Event('visibilitychange')); };
  });
  const node = withLedger(remote());
  const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false } });
  const reads = (p) => mock.remoteCalls.filter((c) => c.method === 'GET' && c.path === p).length;
  // poll is what the page's 15 s timer runs.
  const poll = () => page.evaluate(async () => { const m = await import('/static/planner_view.js'); await m.fetchInbox(); });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-front .th-row[data-id="' + LINE + '"] .th-word')).toHaveText('在跑 1');
    await page.waitForTimeout(500);
    await page.evaluate(() => window.__hide(true));
    await page.waitForTimeout(300);
    const was = { inbox: reads('/api/inbox'), tasks: reads('/api/tasks'), custody: reads('/api/custody') };
    await poll();
    await poll();
    await page.waitForTimeout(300);
    expect({ inbox: reads('/api/inbox'), tasks: reads('/api/tasks'), custody: reads('/api/custody') }).toEqual({ ...was, inbox: was.inbox + 2 });
    await page.evaluate(() => window.__hide(false));
    await expect.poll(() => reads('/api/tasks')).toBeGreaterThan(was.tasks);
    await expect.poll(() => reads('/api/custody')).toBeGreaterThan(was.custody);
  } finally {
    mock.server.close();
  }
});

// The same with the Planner page never opened: a dispatched session's header
// went by a list read moments before the page was hidden.
test('a dispatched session\'s header is right again once the hidden page is shown', async ({ page }) => {
  await page.addInitScript(() => {
    window.__hidden = false;
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => window.__hidden });
    window.__hide = (h) => { window.__hidden = h; document.dispatchEvent(new Event('visibilitychange')); };
  });
  const node = remote();
  const mock = await startMockServer({ ws: true, sessions: sessions(), remote: { [NODE]: node }, planner: { enabled: false } });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('.session-card[data-key="' + OLD_TASK + '"]');
    const badge = page.locator('#header-task .tk-badge');
    await expect(badge).toHaveClass(/tk-b-idle/);
    await page.evaluate(() => window.__hide(true));
    Object.assign(node.tasks.tasks[0], { state: 'failed', why: 'iso 出错了' });
    await page.evaluate(async () => { const m = await import('/static/planner_view.js'); await m.fetchInbox(); });
    await page.evaluate(() => window.__hide(false));
    await expect(badge).toHaveClass(/tk-b-fail/);
  } finally {
    mock.server.close();
  }
});

// Reads of one node's Planner still out when the page switches to another's:
// their answers are dropped, and the node now shown is read itself.
test('reads out when the page switches Planner do not land on the other node\'s', async ({ page }) => {
  const s = sessions();
  const node = remote();
  node.planner.stopped = true;
  node.briefs = [{ day: '2026-12-01', at: iso(now - 7200000), sent: true, counts: {}, markdown: 'iso MBP 的早报' }];
  node.health = { units: [{ id: 'cron:mbp', name: 'iso MBP 的定时任务', state: 'idle' }] };
  node.custody = { paused: false, sessions: [{ key: OLD_TASK, on: true, state: 'stopped', by: 'auto', sent: 8, max: 8 }] };
  const mock = await startMockServer({
    ws: true, sessions: s, remote: { [NODE]: node },
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerEvents: [{ type: 'text', detail: 'iso 本机的 Planner。', time: now - 5000, uuid: 'sw-t1' }],
    plannerBriefs: [{ day: '2026-12-02', at: iso(now - 3600000), sent: true, counts: {}, markdown: 'iso 本机的早报' }],
    custody: { paused: true, sessions: [] },
    systemHealth: { units: [{ id: 'cron:ec2', name: 'iso 本机的定时任务', state: 'idle' }] },
  });
  // held keeps this node's own reads out once set; the node's go through.
  let held = null;
  let waiting = 0;
  for (const p of ['custody', 'planner/briefs', 'planner', 'system/health']) {
    await page.route('**' + '/api/' + p, async (route) => {
      if (held && route.request().method() === 'GET' && !route.request().url().includes('/api/remote/')) { waiting++; await held; }
      await route.continue().catch(() => {});
    });
  }
  let release;
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-stream')).toContainText('iso 本机的早报');
    await page.waitForTimeout(500);
    held = new Promise((r) => { release = r; });
    // What the page's slow tick and a new socket read, asked at once.
    await page.evaluate(async () => {
      const [view, cust, cards, chat] = await Promise.all(['planner_view', 'custody', 'planner_cards', 'planner_chat'].map((m) => import('/static/' + m + '.js')));
      window.__mods = { view, cust, cards, chat };
      cust.refreshCustody();
      cards.refreshHealth(document.getElementById('pl-center'), true);
    });
    // A new socket: planner_chat.js's own read of the switch.
    const conns = mock.wsConnections.length;
    mock.wsConnections.at(-1).close();
    await expect.poll(() => mock.wsConnections.length, { timeout: 10000 }).toBeGreaterThan(conns);
    await waitForWs(page, 'CONNECTED');
    // The briefs go with the slow tick (30 s): shown again, the page asks.
    await page.click('#abnav-chat');
    await page.click('#abnav-planner');
    await expect.poll(() => waiting).toBeGreaterThanOrEqual(4);

    await page.locator('#pl-host select').selectOption(NODE);
    // The node's own, with this one's reads still out.
    const seen = () => page.evaluate((k) => ({
      paused: window.__mods.cust.custody.paused,
      state: window.__mods.cust.statusOf(k).state,
      mbp: window.__mods.cards.unitName('cron:mbp'),
      ec2: window.__mods.cards.unitName('cron:ec2'),
    }), OLD_TASK);
    // Each of the four reads is judged by itself, all before the held ones
    // time out (8 s).
    const soft = expect.configure({ soft: true });
    const SOON = { timeout: 1500 };
    const theNodes = async () => {
      await soft.poll(async () => { const { paused, state } = await seen(); return { paused, state }; }, SOON).toEqual({ paused: false, state: 'stopped' });
      await soft.poll(async () => { const { mbp, ec2 } = await seen(); return { mbp, ec2 }; }, SOON).toEqual({ mbp: 'iso MBP 的定时任务', ec2: '定时任务' });
      await soft(page.locator('#pl-stream')).toContainText('iso MBP 的早报', SOON);
      await soft(page.locator('#pl-stream')).not.toContainText('iso 本机的早报', SOON);
      // The node's Planner is stopped: its box takes nothing.
      await soft(page.locator('#pl-input')).toBeDisabled(SOON);
    };
    await theNodes();
    held = null;
    release();
    await page.waitForTimeout(800);
    await theNodes();
  } finally {
    if (release) release();
    mock.server.close();
  }
});

// A node that drops and comes back (remote-planner.md §6): what was loaded
// stays, and with it what the user was looking at and had typed; then the
// page reads what it shows anew, fills the gap and subscribes again. Away
// past the primary's grace the node is listed without its caps and its
// sessions, and the subscription was let go of with a frame naming no key.
for (const away of ['a moment', 'past the grace']) {
  test('a node back after ' + away + ' leaves the conversation open, reads anew and subscribes again', async ({ page }) => {
    test.setTimeout(60000);
    const s = sessions();
    const all = s.sessions.slice();
    const up = s.nodes[NODE];
    const node = withLedger(remote());
    node.briefs = [];
    // This card takes a typed reply.
    node.inbox.open.push({ id: 'in_r1', kind: 'question', level: 'timely', unit: OLD_TASK, title: 'iso 用哪个标题？', why: '派出的任务在等你决定', created: iso(now - 60000), state: 'open', source: 'report:' + OLD_TASK });
    const mock = await startMockServer({ ws: true, sessions: s, remote: { [NODE]: node }, planner: { enabled: false } });
    const conn = () => mock.wsConnections.at(-1);
    const subs = () => mock.wsConnections.flatMap((c) => c.messages).filter((m) => m.type === 'subscribe' && m.key === PLANNER && m.node === NODE);
    const list = () => page.evaluate(async () => { const m = await import('/static/session_list.js'); await m.fetchSessions(); });
    const drop = async () => {
      node.offline = true;
      if (away === 'a moment') s.nodes[NODE] = { ...up, status: 'error' };
      else {
        s.nodes[NODE] = { display_name: 'MBP', status: 'offline' };
        s.sessions = all.filter((x) => x.node !== NODE);
        conn().send({ type: 'error', node: NODE, error: 'node disconnected' });
      }
      await list();
    };
    const back = async () => {
      delete node.offline;
      s.nodes[NODE] = up;
      s.sessions = all;
      await list();
    };
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      await expect(page.locator('#pl-stream')).toContainText('iso 早上好');
      await expect.poll(() => subs().length).toBe(1);
      conn().send({ type: 'subscribed', key: PLANNER, node: NODE, state: 'ready' });
      await page.locator('#pl-front .th-row[data-id="' + LINE + '"] .th-main').click();
      await expect(page.locator('#pl-thing-stream')).toContainText('iso 目录理好了');
      const input = page.locator('#pl-input');
      await input.fill('iso 还没写完的话');
      const reply = page.locator('#pl-wait .pl-reply input');
      await reply.fill('iso 写到一半的回复');
      await reply.blur();

      await drop();
      await expect(page.locator('#pl-status')).toHaveText('离线');
      // What was loaded stays.
      await expect(page.locator('#pl-thing-name')).toHaveText('iso 文档整理');
      await expect(page.locator('#pl-wait .pl-card')).toHaveCount(2);
      await expect(input).toHaveValue('iso 还没写完的话');

      // Meanwhile the node went on.
      const t = Date.now();
      node.events[PLANNER].push({ type: 'text', detail: 'iso 断线时 Planner 说的话。', time: t, uuid: 'r-gap' });
      node.inbox.open.push({ id: 'in_q2', kind: 'question', level: 'timely', unit: OLD_TASK, title: 'iso 断线时问的', why: '会话在问你', created: iso(t), state: 'open', source: 'health:x' });
      node.briefs.push({ day: '2026-12-03', at: iso(t), sent: true, counts: {}, markdown: 'iso 断线时的早报' });
      node.fronts.fronts[0].state = 'iso README 写好了';
      node.tasks.tasks.push({ id: NEW_TASK, kind: 'session', title: 'iso 断线时派的', state: 'doing', at: iso(t), created: iso(t) });
      node.custody.paused = true;
      node.planner.back = 2;
      node.frontTalk[LINE].entries.push({ key: OLD_TASK, title: 'iso 整理 README', kind: 'reply', time: t, event: { uuid: 'm-gap', type: 'text', time: t, summary: 'iso 断线时会话的回复。', detail: 'iso 断线时会话的回复。' } });
      const before = subs().length;
      await back();

      // The line is still what the column shows, with what it said since;
      // the words typed are where they were, and still for the line.
      await expect(page.locator('#pl-status')).toHaveText('后台在处理 2 件');
      await expect(page.locator('#pl-thing-stream')).toContainText('iso 断线时会话的回复。', { timeout: 8000 });
      await expect(page.locator('#pl-thing-name')).toHaveText('iso 文档整理');
      await expect(page.locator('#pl-thing-where')).toContainText('iso README 写好了');
      await expect(input).toHaveValue('iso 还没写完的话');
      await expect(input).toBeEnabled();
      await expect(reply.first()).toHaveValue('iso 写到一半的回复');
      await expect(page.locator('#pl-wait .pl-card')).toHaveCount(3);
      await expect(page.locator('#pl-other-toggle')).toContainText('会话 1');
      await expect.poll(() => page.evaluate(() => window.nz.test.custody.paused)).toBe(true);
      // The Planner's own conversation under it: the gap filled, once, the
      // brief in it, and a subscription after the last event taken.
      const main = page.locator('#pl-stream');
      await expect(main.locator('.event', { hasText: 'iso 断线时 Planner 说的话。' })).toHaveCount(1);
      await expect(main.locator('.event', { hasText: 'iso 早上好' })).toHaveCount(1);
      await expect(main).toContainText('iso 断线时的早报');
      await expect.poll(() => subs().length).toBe(before + 1);
      expect(subs().at(-1).after).toBe(t);
      conn().send({ type: 'subscribed', key: PLANNER, node: NODE, state: 'ready' });
      conn().send({ type: 'event', key: PLANNER, node: NODE, event: { type: 'text', detail: 'iso 恢复后推来的。', time: t + 5, uuid: 'r-live' } });
      await expect(main).toContainText('iso 恢复后推来的。');

      await page.click('#pl-send');
      await expect.poll(() => mock.remoteCalls.filter((c) => c.method === 'POST').map((c) => [c.path, c.body]))
        .toEqual([['/api/planner/fronts/send', { id: LINE, text: 'iso 还没写完的话' }]]);
    } finally {
      mock.server.close();
    }
  });
}

test('a session open when its node drops is still open once it is back, with what it said since', async ({ page }) => {
  const s = sessions();
  const node = withLedger(remote());
  node.events[OLD_TASK] = [{ type: 'text', detail: 'iso 先看目录。', time: now - 40000, uuid: 's-1' }];
  const mock = await startMockServer({ ws: true, sessions: s, remote: { [NODE]: node }, planner: { enabled: false } });
  const list = () => page.evaluate(async () => { const m = await import('/static/session_list.js'); await m.fetchSessions(); });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    await expect(page.locator('#pl-stream')).toContainText('iso 早上好');
    await page.evaluate(async (k) => { const m = await import('/static/planner_chat.js'); m.openPlannerSession(k); }, OLD_TASK);
    await expect(page.locator('#pl-sess-stream')).toContainText('iso 先看目录。');
    await page.fill('#pl-input', 'iso 写给会话的');
    node.offline = true;
    s.nodes[NODE] = { ...s.nodes[NODE], status: 'error' };
    await list();
    await expect(page.locator('#pl-status')).toHaveText('离线');
    node.events[OLD_TASK].push({ type: 'text', detail: 'iso 断线时写完了。', time: Date.now(), uuid: 's-2' });
    delete node.offline;
    s.nodes[NODE] = { ...s.nodes[NODE], status: 'ok' };
    await list();
    await expect(page.locator('#pl-sess-stream')).toContainText('iso 断线时写完了。');
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-input')).toHaveValue('iso 写给会话的');
  } finally {
    mock.server.close();
  }
});

// A node's session_state reaches only a page subscribed to that session, so
// its row follows the poll: a turn cut short leaves the last reply as it was.
test('the row of a node\'s session not open here follows its state', async ({ page }) => {
  const data = sessions();
  const mock = await startMockServer({ ws: true, sessions: data, remote: { [NODE]: remote() } });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page);
    const card = page.locator(`#session-list .session-card[data-key="${OLD_TASK}"]`);
    await expect(card).toHaveAttribute('aria-label', /在跑$/);
    const row = data.sessions.find((s) => s.key === OLD_TASK);
    for (const [state, label] of [['ready', /空闲$/], ['running', /在跑$/]]) {
      row.state = state;
      mock.wsConnections[mock.wsConnections.length - 1].send({ type: 'sessions_update' });
      await expect(card).toHaveAttribute('aria-label', label);
    }
    // A title the node gave it moves no version here either.
    row.user_label = 'renamed on the node';
    mock.wsConnections[mock.wsConnections.length - 1].send({ type: 'sessions_update' });
    await expect(card).toHaveAttribute('aria-label', /^renamed on the node/);
  } finally {
    mock.server.close();
  }
});
