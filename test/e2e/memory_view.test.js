// E2E: the settings view's 懂你 section (planner RFC §15.15 ⑦, D126). Every
// project's auto-memory on a node, grouped (the Planner's own, registered
// workspaces, others, temporary ones folded), the last 7 days on top, a
// filter; an entry opens rendered, edits whole with the version it was
// opened at (a 409 loads the latest and keeps the draft, which a theme click
// does not drop either), deletes after 5 s with 撤销 (a refused delete puts
// the row back). Another node's memories are read through /api/remote and
// are read-only (decision B); a node too old to serve them says so. The 记忆
// kind of the asset browser and the Planner page link here.
const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const NODE = 'pc';
const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();
const DAY = 86400000;

function memories() {
  const styleText = '---\nname: 回复风格\ndescription: 先结论\nmetadata:\n  type: feedback\n  source: naozhi-planner\n  remembered_at: ' + iso(now - 3600000) + '\n---\n\n回复**先结论**，再细节。\n';
  const azText = '---\nname: 法兰克福可用区\ndescription: 用 euc1-az2\ntype: project\n---\n\n别用 az1，容量不够。\n';
  return {
    writable: true,
    groups: [
      { project: '-Users-me--naozhi-planner-main', label: 'Planner 自己的', kind: 'planner', workspace_id: 'global', modified: iso(now - 3600000),
        entries: [{ name: 'reply-style', title: '回复风格', type: 'feedback', description: '先结论', snippet: '回复先结论，再细节。', source: 'naozhi-planner', remembered_at: iso(now - 3600000), modified: iso(now - 3600000), size: 120, version: 'v1', indexed: true }] },
      { project: '-Users-me-workspace-naozhi', label: 'naozhi', kind: 'workspace', workspace_id: 'ws_aaaaaaaa', workspace_name: 'naozhi', modified: iso(now - 2 * DAY),
        index: { lines: 3, size: 90, modified: iso(now - 20 * DAY) }, dangling: 1,
        entries: [
          { name: 'frankfurt-az', title: '法兰克福可用区', type: 'project', description: '用 euc1-az2', snippet: '别用 az1，容量不够。', modified: iso(now - 2 * DAY), size: 80, version: 'v1', indexed: false },
          { name: 'old-thing', title: '很久以前', type: 'reference', description: '旧的', snippet: '旧', modified: iso(now - 30 * DAY), size: 20, version: 'v1', indexed: true },
        ] },
      { project: '-private-tmp-iso1', label: '-private-tmp-iso1', kind: 'temp', modified: iso(now - 40 * DAY),
        entries: [{ name: 't', title: '临时', snippet: 't', modified: iso(now - 40 * DAY), size: 2, version: 'v1', indexed: true }] },
    ],
    files: {
      '-Users-me--naozhi-planner-main/reply-style': { project: '-Users-me--naozhi-planner-main', name: 'reply-style', title: '回复风格', source: 'naozhi-planner', text: styleText, body: '回复**先结论**，再细节。\n', version: 'v1', modified: iso(now - 3600000), size: styleText.length },
      '-Users-me-workspace-naozhi/frankfurt-az': { project: '-Users-me-workspace-naozhi', name: 'frankfurt-az', title: '法兰克福可用区', text: azText, body: '别用 az1，容量不够。\n', version: 'v1', modified: iso(now - 2 * DAY), size: azText.length },
      '-Users-me-workspace-naozhi/MEMORY': { project: '-Users-me-workspace-naozhi', name: 'MEMORY', text: '- [很久以前](old-thing.md)\n', body: '- [很久以前](old-thing.md)\n', version: 'v1', modified: iso(now - 20 * DAY), size: 30 },
    },
  };
}

async function openSettings(page) {
  await page.click('#abnav-settings');
  await expect(page.locator('#settings-memory .mem-grp').first()).toBeVisible();
}

const row = (page, name) => page.locator('#settings-memory .mem-grp .mem-row[data-name="' + name + '"]');

test('groups, the last 7 days and the filter', async ({ page }) => {
  const mock = await startMockServer({ memories: memories() });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const sec = page.locator('#settings-memory');
    await expect(sec.locator('h2')).toHaveText('懂你');
    await expect(sec.locator('.mem-ro')).toBeHidden();
    // The section sits under 主题 (the phone's 系统 row above it is hidden here).
    const order = await page.locator('#settings-main .settings-sec:visible').evaluateAll((els) => els.map((e) => e.id || e.querySelector('h2')?.textContent));
    // 通知 (push.js) comes between the two once it has asked the server.
    expect(order.filter((id) => id !== 'settings-push').slice(0, 2)).toEqual(['主题', 'settings-memory']);
    const heads = sec.locator('.mem-grp-h .mem-grp-l');
    await expect(heads).toHaveText([/^Planner 自己的 · 1 条/, /^naozhi · 2 条 · 索引 3 行/, /^-private-tmp-iso1 · 1 条/]);
    await expect(sec.locator('.mem-grp').nth(1)).toContainText('索引里 1 行指向不存在的文件');
    await expect(sec.locator('.mem-grp').nth(2)).not.toHaveAttribute('open', /.*/);
    await expect(row(page, 'frankfurt-az')).toContainText('没进索引');
    await expect(row(page, 'frankfurt-az')).toContainText('项目');
    await expect(row(page, 'reply-style')).toContainText('Planner 记的');
    await expect(row(page, 'reply-style')).toContainText('偏好');
    // 最近 7 天: the two entries written this week, newest first.
    await expect(sec.locator('.mem-recent .mem-row .mem-title')).toHaveText(['回复风格', '法兰克福可用区']);

    await sec.locator('.mem-filter').fill('az1');
    await expect(row(page, 'frankfurt-az')).toBeVisible();
    await expect(row(page, 'old-thing')).toBeHidden();
    await expect(sec.locator('.mem-grp').first()).toBeHidden();
    await sec.locator('.mem-filter').fill('');
    await expect(row(page, 'old-thing')).toBeVisible();

    // A 最近 7 天 row opens the entry where it lives.
    await sec.locator('.mem-recent .mem-row[data-name="reply-style"] .mem-row-h').click();
    await expect(row(page, 'reply-style').locator('.mem-md strong')).toHaveText('先结论');
  } finally {
    mock.server.close();
  }
});

test('edit: the version goes with the save, a 409 keeps the draft, a theme click too', async ({ page }) => {
  const data = memories();
  const mock = await startMockServer({ memories: data });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const r = row(page, 'frankfurt-az');
    await r.locator('.mem-row-h').click();
    await expect(r.locator('.mem-md')).toContainText('别用 az1');
    await r.locator('[data-mem="edit"]').click();
    const ta = r.locator('textarea.mem-edit');
    await expect(ta).toHaveValue(/别用 az1/);
    await ta.fill('---\nname: 法兰克福可用区\n---\n\n用 az3。\n');

    // A theme click repaints the settings view around the section.
    await page.locator('.settings-theme-opt').nth(1).click();
    await expect(ta).toHaveValue(/用 az3/);
    // Leaving and coming back does not re-read over the draft.
    await page.click('#abnav-chat');
    await page.click('#abnav-settings');
    await expect(r.locator('textarea.mem-edit')).toHaveValue(/用 az3/);

    // A CLI session wrote it meanwhile.
    data.files['-Users-me-workspace-naozhi/frankfurt-az'] = { ...data.files['-Users-me-workspace-naozhi/frankfurt-az'], text: '会话写的新内容\n', body: '会话写的新内容\n', version: 'v7', modified: iso(Date.now()) };
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('.mem-note')).toContainText('这条在你打开后被改过');
    await expect(r.locator('.mem-latest')).toHaveText('会话写的新内容\n');
    await expect(r.locator('textarea.mem-edit')).toHaveValue(/用 az3/);
    expect(mock.memoryCalls.map((c) => c.method + ' ' + c.version)).toEqual(['PUT v1']);

    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('.mem-note')).toHaveText('已保存');
    await expect(r.locator('.mem-md')).toContainText('用 az3。');
    expect(mock.memoryCalls.map((c) => c.method + ' ' + c.version)).toEqual(['PUT v1', 'PUT v7']);
    expect(mock.memoryCalls[1].text).toBe('---\nname: 法兰克福可用区\n---\n\n用 az3。\n');

    // MEMORY.md edits but does not delete.
    const idx = row(page, 'MEMORY');
    await idx.locator('.mem-row-h').click();
    await expect(idx.locator('[data-mem="edit"]')).toBeVisible();
    await expect(idx.locator('[data-mem="delete"]')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

test('delete: 撤销 within 5 s sends nothing; otherwise one DELETE', async ({ page }) => {
  const mock = await startMockServer({ memories: memories() });
  try {
    await page.clock.install();
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const r = row(page, 'frankfurt-az');
    await r.locator('.mem-row-h').click();
    await r.locator('[data-mem="delete"]').click();
    await expect(r).toBeHidden();
    const toast = page.locator('#mem-undo-toast');
    await expect(toast).toContainText('已删除「法兰克福可用区」');
    await toast.locator('button').click();
    await expect(r).toBeVisible();
    await page.clock.fastForward(5000);
    await page.waitForTimeout(300);
    expect(mock.memoryCalls).toEqual([]);

    await r.locator('[data-mem="delete"]').click();
    await expect(r).toBeHidden();
    await page.clock.fastForward(5000);
    await expect.poll(() => mock.memoryCalls.length).toBe(1);
    expect(mock.memoryCalls[0]).toMatchObject({ method: 'DELETE', project: '-Users-me-workspace-naozhi', name: 'frankfurt-az', version: 'v1' });
    await expect(r).toHaveCount(0);
    await expect(page.locator('#settings-memory .mem-grp').nth(1).locator('.mem-grp-l')).toHaveText(/^naozhi · 1 条/);
    await page.waitForTimeout(500);
    expect(mock.memoryCalls.length).toBe(1);
  } finally {
    mock.server.close();
  }
});

test('delete: a 409 puts the row back with the latest, and the next delete names it', async ({ page }) => {
  const data = memories();
  const mock = await startMockServer({ memories: data });
  try {
    await page.clock.install();
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const r = row(page, 'reply-style');
    await r.locator('.mem-row-h').click();
    await expect(r.locator('.mem-md')).toContainText('再细节');
    // A CLI session rewrites it after the page opened it.
    const f = data.files['-Users-me--naozhi-planner-main/reply-style'];
    f.version = 'v9';
    f.text = f.text.replace('再细节', '再给例子');
    f.body = '回复**先结论**，再给例子。\n';
    await r.locator('[data-mem="delete"]').click();
    await expect(r).toBeHidden();
    await page.clock.fastForward(5000);
    await expect.poll(() => mock.memoryCalls.length).toBe(1);
    expect(mock.memoryCalls[0].version).toBe('v1');
    await expect(r).toBeVisible();
    await expect(page.locator('#toast')).toHaveText('这条刚被改过，没有删');
    await expect(r.locator('.mem-md')).toContainText('再给例子');
    // Collapsed and opened again it is still the latest, not the cached one.
    await r.locator('.mem-row-h').click();
    await r.locator('.mem-row-h').click();
    await expect(r.locator('.mem-md')).toContainText('再给例子');
    await r.locator('[data-mem="delete"]').click();
    await page.clock.fastForward(5000);
    await expect.poll(() => mock.memoryCalls.length).toBe(2);
    expect(mock.memoryCalls[1].version).toBe('v9');
    await expect(page.locator('#settings-memory .mem-row[data-name="reply-style"]')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

// The head counts, an emptied group and 最近 7 天 follow the row at once,
// not after the 5 s and the DELETE; 撤销 and a refused delete put them back.
test('delete: the group count and an emptied group follow the hidden row; 撤销 and a refused delete restore both', async ({ page }) => {
  const data = memories();
  const mock = await startMockServer({ memories: data });
  try {
    await page.clock.install();
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const sec = page.locator('#settings-memory');
    const grp = (project) => sec.locator('.mem-grp[data-project="' + project + '"]');
    const naozhi = grp('-Users-me-workspace-naozhi');
    const planner = grp('-Users-me--naozhi-planner-main');
    const toast = page.locator('#mem-undo-toast');

    // naozhi keeps its other entry and its index: one fewer.
    const az = row(page, 'frankfurt-az');
    await az.locator('.mem-row-h').click();
    await az.locator('[data-mem="delete"]').click();
    await expect(az).toBeHidden();
    await expect(naozhi.locator('.mem-grp-l')).toHaveText(/^naozhi · 1 条 · 索引 3 行/, { timeout: 1000 });
    await toast.locator('button').click();
    await expect(az).toBeVisible();
    await expect(naozhi.locator('.mem-grp-l')).toHaveText(/^naozhi · 2 条 · 索引 3 行/);

    // The Planner's only entry: the group and its 最近 7 天 copy go too.
    const style = row(page, 'reply-style');
    await style.locator('.mem-row-h').click();
    await style.locator('[data-mem="delete"]').click();
    await expect(planner).toBeHidden({ timeout: 1000 });
    await expect(sec.locator('.mem-recent .mem-row[data-name="reply-style"]')).toBeHidden();
    await expect(sec.locator('.mem-recent')).toBeVisible();
    await toast.locator('button').click();
    await expect(planner).toBeVisible();
    await expect(planner.locator('.mem-grp-l')).toHaveText(/^Planner 自己的 · 1 条/);
    await expect(style).toBeVisible();
    expect(mock.memoryCalls).toEqual([]);

    // Refused after the 5 s: both back, and why.
    data.deleteStatus = 500;
    await style.locator('[data-mem="delete"]').click();
    await expect(planner).toBeHidden({ timeout: 1000 });
    await page.clock.fastForward(5000);
    await expect.poll(() => mock.memoryCalls.length).toBe(1);
    await expect(planner).toBeVisible();
    await expect(style).toBeVisible();
    await expect(planner.locator('.mem-grp-l')).toHaveText(/^Planner 自己的 · 1 条/);
    await expect(page.locator('#toast')).toHaveText('没删成（HTTP 500）');

    // Taken: the emptied group stays gone, the count stays down.
    delete data.deleteStatus;
    await style.locator('[data-mem="delete"]').click();
    await page.clock.fastForward(5000);
    await expect.poll(() => mock.memoryCalls.length).toBe(2);
    await expect(style).toHaveCount(0);
    await expect(planner).toBeHidden();
    await expect(sec.locator('.mem-none')).toBeHidden();
  } finally {
    mock.server.close();
  }
});

test('delete: the last entry on the node leaves the empty state at once, 撤销 takes it away', async ({ page }) => {
  const data = memories();
  data.groups = data.groups.slice(0, 1);
  const mock = await startMockServer({ memories: data });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const none = page.locator('#settings-memory .mem-none');
    await expect(none).toBeHidden();
    const style = row(page, 'reply-style');
    await style.locator('.mem-row-h').click();
    await style.locator('[data-mem="delete"]').click();
    await expect(none).toHaveText('这台机器上还没有记忆', { timeout: 1000 });
    await expect(page.locator('#settings-memory .mem-recent')).toBeHidden();
    await page.locator('#mem-undo-toast button').click();
    await expect(none).toBeHidden();
    await expect(page.locator('#settings-memory .mem-recent')).toBeVisible();
    await expect(style).toBeVisible();
  } finally {
    mock.server.close();
  }
});

test('delete: 最近 7 天 moves the next entry up and counts 还有 N 条 down at once; 撤销 puts both back', async ({ page }) => {
  const project = '-Users-me-workspace-many';
  const entries = [];
  const files = {};
  for (let i = 0; i < 12; i++) {
    const name = 'e' + i;
    const at = iso(now - (i + 1) * 60000);
    entries.push({ name, title: '条目' + i, type: 'project', snippet: name, modified: at, size: 10, version: 'v1', indexed: true });
    files[project + '/' + name] = { project, name, title: '条目' + i, text: name + '\n', body: name + '\n', version: 'v1', modified: at, size: 10 };
  }
  const mock = await startMockServer({ memories: { writable: true, groups: [{ project, label: 'many', kind: 'workspace', modified: iso(now), entries }], files } });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const recent = page.locator('#settings-memory .mem-recent');
    const titles = (from, to) => Array.from({ length: to - from }, (_, i) => '条目' + (from + i));
    await expect(recent.locator('.mem-row .mem-title')).toHaveText(titles(0, 10));
    await expect(recent.locator('.mem-more')).toHaveText('还有 2 条');

    const r = row(page, 'e0');
    await r.locator('.mem-row-h').click();
    await r.locator('[data-mem="delete"]').click();
    await expect(recent.locator('.mem-row:visible .mem-title')).toHaveText(titles(1, 11), { timeout: 1000 });
    await expect(recent.locator('.mem-more')).toHaveText('还有 1 条');

    await page.locator('#mem-undo-toast button').click();
    await expect(recent.locator('.mem-row:visible .mem-title')).toHaveText(titles(0, 10));
    await expect(recent.locator('.mem-more')).toHaveText('还有 2 条');
    expect(mock.memoryCalls).toEqual([]);
  } finally {
    mock.server.close();
  }
});

// holdPut parks the PUTs of /api/memories/file until release(), then
// answers with answer(route) (the mock by default).
async function holdPut(page, answer) {
  let release;
  const held = new Promise((r) => { release = r; });
  await page.route((url) => url.pathname === '/api/memories/file', async (route) => {
    if (route.request().method() !== 'PUT') return route.fallback();
    await held;
    if (answer) await answer(route); else await route.fallback();
  });
  return () => release();
}

test('save: the editor closes on the draft at once; the PUT confirms it, the read after it in the background', async ({ page }) => {
  const mock = await startMockServer({ memories: memories() });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    const release = await holdPut(page);
    const r = row(page, 'frankfurt-az');
    await r.locator('.mem-row-h').click();
    await r.locator('[data-mem="edit"]').click();
    await r.locator('textarea.mem-edit').fill('---\nname: 法兰克福可用区\n---\n\n用 **az3**。\n');
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('textarea.mem-edit')).toHaveCount(0, { timeout: 1000 });
    await expect(r.locator('.mem-md strong')).toHaveText('az3');
    await expect(r.locator('.mem-md')).not.toContainText('name:');
    await expect(r.locator('.mem-note')).toHaveText('保存中…');
    // No second write on the version this one replaces.
    await expect(r.locator('[data-mem="edit"]')).toHaveCount(0);
    await expect(r.locator('[data-mem="delete"]')).toHaveCount(0);
    expect(mock.memoryCalls).toEqual([]);

    release();
    await expect(r.locator('.mem-note')).toHaveText('已保存');
    await expect(r.locator('[data-mem="edit"]')).toBeVisible();
    expect(mock.memoryCalls.map((c) => c.method + ' ' + c.version)).toEqual(['PUT v1']);
    await expect(r.locator('.mem-md strong')).toHaveText('az3');
    // The next edit opens on the saved text and sends the new version.
    await r.locator('[data-mem="edit"]').click();
    await expect(r.locator('textarea.mem-edit')).toHaveValue(/用 \*\*az3\*\*/);
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('.mem-note')).toHaveText('已保存');
    expect(mock.memoryCalls.map((c) => c.method + ' ' + c.version)).toEqual(['PUT v1', 'PUT v2']);
  } finally {
    mock.server.close();
  }
});

test('save: a refused or conflicting save goes back to the editor with the draft, kept through a re-entry meanwhile', async ({ page }) => {
  const data = memories();
  const mock = await startMockServer({ memories: data });
  try {
    await page.goto(mock.url + '/dashboard');
    await openSettings(page);
    let status = 500;
    const release = await holdPut(page, (route) => (status ? route.fulfill({ status, contentType: 'application/json', body: '{"error":"x"}' }) : route.fallback()));
    const r = row(page, 'frankfurt-az');
    const draft = '---\nname: 法兰克福可用区\n---\n\n用 az3。\n';
    await r.locator('.mem-row-h').click();
    await r.locator('[data-mem="edit"]').click();
    await r.locator('textarea.mem-edit').fill(draft);
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('textarea.mem-edit')).toHaveCount(0, { timeout: 1000 });
    // Leaving and coming back while the PUT is out does not re-read over it.
    await page.click('#abnav-chat');
    await page.click('#abnav-settings');
    await expect(r.locator('.mem-note')).toHaveText('保存中…');

    release();
    await expect(r.locator('textarea.mem-edit')).toHaveValue(draft);
    await expect(r.locator('.mem-note')).toHaveText('没保存成（HTTP 500）');

    // Someone else wrote it: the conflict view, the draft still below.
    status = 0;
    data.files['-Users-me-workspace-naozhi/frankfurt-az'] = { ...data.files['-Users-me-workspace-naozhi/frankfurt-az'], text: '会话写的新内容\n', body: '会话写的新内容\n', version: 'v7', modified: iso(Date.now()) };
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('.mem-note')).toContainText('这条在你打开后被改过');
    await expect(r.locator('.mem-latest')).toHaveText('会话写的新内容\n');
    await expect(r.locator('textarea.mem-edit')).toHaveValue(draft);
    expect(mock.memoryCalls.map((c) => c.method + ' ' + c.version)).toEqual(['PUT v1']);
  } finally {
    mock.server.close();
  }
});

function remoteSessions() {
  const s = defaultSessions();
  s.nodes = {
    local: { display_name: 'EC2', status: 'ok' },
    [NODE]: { display_name: 'MBP', status: 'ok', caps: ['planner'] },
  };
  return s;
}

test('save: switching node while the PUT is out says to wait, not to save or cancel', async ({ page }) => {
  const mock = await startMockServer({
    ws: true, sessions: remoteSessions(), memories: memories(),
    remote: { [NODE]: { planner: { enabled: true, stopped: false, key: 'planner:main', alive: true }, memories: memories() } },
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await openSettings(page);
    const pick = page.locator('#settings-memory select.mem-node');
    await expect(pick.locator('option')).toHaveText(['本机', 'MBP']);
    await pick.selectOption('local');
    await expect(row(page, 'frankfurt-az')).toBeVisible();
    const release = await holdPut(page);
    const r = row(page, 'frankfurt-az');
    await r.locator('.mem-row-h').click();
    await r.locator('[data-mem="edit"]').click();
    await r.locator('textarea.mem-edit').fill('---\nname: 法兰克福可用区\n---\n\n用 az3。\n');
    await r.locator('[data-mem="save"]').click();
    await expect(r.locator('.mem-note')).toHaveText('保存中…');
    await pick.selectOption(NODE);
    await expect(pick).toHaveValue('local');
    await expect(page.locator('#toast')).toHaveText('正在保存，稍等');
    release();
    await expect(r.locator('.mem-note')).toHaveText('已保存');
  } finally {
    mock.server.close();
  }
});

const VIEWPORTS = [
  { name: 'desktop', width: 1280, height: 800 },
  { name: 'phone', width: 390, height: 844, isMobile: true, hasTouch: true },
];

for (const vp of VIEWPORTS) {
  test(vp.name + ': another node is read through /api/remote and read-only, whatever it says', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, isMobile: !!vp.isMobile, hasTouch: !!vp.hasTouch });
    const page = await ctx.newPage();
    // writable:true as a node reached over a loopback URL answers: the
    // page stays read-only, the primary does not forward a write.
    const remote = memories();
    expect(remote.writable).toBe(true);
    const mock = await startMockServer({
      ws: true, sessions: remoteSessions(), planner: { enabled: false }, memories: { writable: true, groups: [], files: {} },
      remote: { [NODE]: { planner: { enabled: true, stopped: false, key: 'planner:main', alive: true }, memories: remote } },
    });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-settings');
      const sec = page.locator('#settings-memory');
      // The Planner page shows the node's Planner (this one's is off), so
      // the section starts there; this node stays one pick away.
      const pick = sec.locator('select.mem-node');
      await expect(pick).toBeVisible();
      await expect(pick.locator('option')).toHaveText(['本机', 'MBP']);
      await expect(pick).toHaveValue(NODE);
      await expect(sec.locator('.mem-ro')).toHaveText('只读：在那台机器本机用 localhost 打开 dashboard 才能改');
      await expect(sec.locator('.mem-intro')).toContainText('对 Planner 说"记下来"');
      const r = row(page, 'frankfurt-az');
      await r.locator('.mem-row-h').click();
      await expect(r.locator('.mem-md')).toContainText('别用 az1');
      await expect(r.locator('[data-mem="edit"]')).toHaveCount(0);
      await expect(r.locator('[data-mem="delete"]')).toHaveCount(0);
      const paths = mock.remoteCalls.filter((c) => c.node === NODE).map((c) => c.method + ' ' + c.path);
      expect(paths).toContain('GET /api/memories');
      expect(paths).toContain('GET /api/memories/file');

      await pick.selectOption('local');
      await expect(sec.locator('.mem-empty')).toHaveText('这台机器上还没有记忆');
      await expect(sec.locator('.mem-ro')).toBeHidden();
      await expect(sec.locator('.mem-intro')).toContainText('各项目会话的 auto-memory');
    } finally {
      mock.server.close();
      await ctx.close();
    }
  });
}

test('a node too old to serve 懂你 says so', async ({ page }) => {
  const mock = await startMockServer({
    ws: true, sessions: remoteSessions(), planner: { enabled: false },
    remote: { [NODE]: { planner: { enabled: true, stopped: false, key: 'planner:main', alive: true } } },
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-settings');
    await expect(page.locator('#settings-memory .mem-err')).toHaveText('那台机器的 naozhi 版本还不支持懂你，升级后可用');
  } finally {
    mock.server.close();
  }
});

test('entries: the 记下了 card, the Planner "⋯" menu and the asset browser', async ({ page }) => {
  const block = (a) => '```naozhi-action\n' + JSON.stringify(a) + '\n```';
  const mock = await startMockServer({
    ws: true,
    memories: memories(),
    planner: { enabled: true, stopped: false, key: 'planner:main', alive: true },
    plannerEvents: [{ type: 'text', time: now - 5000, uuid: 'mv-t1', detail: '好，记下了。\n\n' + block({ type: 'remember', workspace: 'global', name: 'reply-style', text: '回复先结论，再细节。' }) }],
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const card = page.locator('#pl-stream .pl-act-remember').first();
    await card.locator('summary').click();
    await card.locator('[data-action="memory-open"]').click();
    await expect(page.locator('#settings-main')).toBeVisible();
    const r = row(page, 'reply-style');
    await expect(r).toHaveClass(/mem-row-focus/);
    await expect(r.locator('.mem-md')).toContainText('再细节');

    await page.click('#abnav-planner');
    await page.locator('#pl-more > summary').click();
    await page.locator('#pl-tools [data-action="memory-open"]').click();
    await expect(page.locator('#settings-main')).toBeVisible();
    await expect(page.locator('#pl-more')).not.toHaveAttribute('open', /.*/);

    await page.click('#abnav-assets');
    await page.locator('#asset-kindtabs [data-k="memory"]').click();
    await page.locator('.asset-mem-open').click();
    await expect(page.locator('#settings-main')).toBeVisible();
    await expect(page.locator('#settings-memory .mem-grp').first()).toBeVisible();
  } finally {
    mock.server.close();
  }
});
