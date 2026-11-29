// E2E: the open items of the ledger on the Planner page (planner RFC
// §15.23, D143; §15.24 ③). A line's row counts the things left undone on it
// ("未了 N"); the line chosen, its panel's 未了 tab lists them, five until
// unfolded further; each says where it came from, opens its source and can
// be struck, and one more can be typed in. The items under no line (未归事项)
// and what the patrol filed, under a line or not (巡查), are two folds of
// 其他, by workspace: folded until asked for, and what was unfolded stays so
// through a repaint. A read from another machine offers neither the strike
// nor the input.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openOther, openPanel } = require('./planner_left');

const PLANNER = 'planner:main';
const WS = 'ws_ab12cd34';
const TASK = 'task:9f3c2a71d0';
const day = 24 * 3600 * 1000;
const iso = (ms) => new Date(ms).toISOString();

function ledger(writable) {
  const now = Date.now();
  const item = (n, extra) => ({ id: 'i000000' + n, text: '第 ' + n + ' 件没做完的事', from: 'report', created: iso(now - (20 - n) * 60e3), ...extra });
  return {
    writable,
    fronts: [
      { id: 'gateway-refactor', name: '网关重构', state: '迁了一半', sessions: [TASK], created: iso(now - 2 * day), updated: iso(now - 3600e3) },
      { id: 'docs', name: '文档', created: iso(now - 2 * day), updated: iso(now - 2 * 3600e3) },
    ],
    items: [
      item(1, { front: 'gateway-refactor', source: TASK, workspace: WS }),
      item(2, { front: 'gateway-refactor', source: 'https://github.com/owner/repo/pull/12' }),
      item(3, { front: 'gateway-refactor', source: '11-22 用户说', from: 'user' }),
      item(4, { front: 'gateway-refactor', from: 'planner' }),
      item(5, { front: 'gateway-refactor' }),
      item(6, { front: 'gateway-refactor' }),
      item(7, { front: 'gateway-refactor' }),
      item(8, { workspace: WS, source: '#4025', from: 'planner' }),
      item(9, { from: 'user' }),
      // The patrol's, which the ledger shows under the line.
      { ...item(1, { front: 'gateway-refactor', source: 'check:stale:feat/x', from: 'patrol', workspace: WS }), id: 'i0000010', text: '分支 feat/x 推上去 5 天没开 PR' },
    ],
  };
}

async function open(page, fronts) {
  const mock = await startMockServer({
    ws: true,
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true, workspaces: { [WS]: 'gateway' } },
    plannerEvents: [],
    fronts,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  return mock;
}

// openLine chooses a line of work and opens its panel on 未了.
async function openLine(page, id) {
  await page.locator('#pl-front .th-row[data-id="' + id + '"] .th-main').click();
  await expect(page.locator('#pl-thing')).toBeVisible();
  await openPanel(page, 'items');
}

// more opens (or closes) the "⋯" of a line's row.
async function more(row) {
  await row.hover();
  await row.locator('.th-line .tk-more').click();
}

test('a line counts its open items; its panel lists five until unfolded further, each with where it came from and its source', async ({ page }) => {
  const mock = await open(page, ledger(true));
  try {
    const group = page.locator('#pl-front');
    await expect(group.locator('.pl-group-h')).toHaveText('进行中的事 2');
    const row = group.locator('.th-row[data-id="gateway-refactor"]');
    const items = page.locator('#pl-panel-items .fr-item');
    // The row: the count alone, the patrol's item not in it. A line with
    // nothing left has no count. Its "⋯" holds the ledger's record of the
    // line, not its items.
    const left = row.locator('.th-left');
    await expect(left).toHaveText('未了 7');
    await expect(group.locator('.th-row[data-id="docs"] .th-left')).toHaveCount(0);
    await more(row);
    await expect(row.locator('.th-line .tk-more')).toHaveAttribute('aria-expanded', 'true');
    await expect(row.locator('.th-line .tk-more')).toBeFocused();
    await expect(row.locator('.th-detail .fr-state')).toHaveText('迁了一半');
    await expect(group.locator('.fr-item, .fr-add')).toHaveCount(0);
    // The line chosen: the panel beside its conversation lists them.
    await openLine(page, 'gateway-refactor');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了7');
    await expect(page.locator('#pl-tab-items')).toHaveAttribute('aria-selected', 'true');
    await expect(items).toHaveCount(5);
    await expect(items.nth(0).locator('.fr-item-t')).toHaveText('第 1 件没做完的事');
    await expect(items.nth(0).locator('.fr-from')).toHaveText('汇报');
    await expect(items.nth(1).locator('.fr-from')).toHaveText('汇报');
    await expect(items.nth(2).locator('.fr-from')).toHaveText('你');
    await expect(items.nth(3).locator('.fr-from')).toHaveText('Planner');

    // The source: a link opens in a new tab, a session in the middle
    // column, anything else is in the tooltip only.
    const link = items.nth(1).locator('a.fr-src');
    await expect(link).toHaveAttribute('href', 'https://github.com/owner/repo/pull/12');
    await expect(link).toHaveAttribute('target', '_blank');
    await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    await expect(items.nth(2).locator('.fr-src')).toHaveCount(0);
    await expect(items.nth(2).locator('.fr-item-t')).toHaveAttribute('title', '第 3 件没做完的事\n出处：11-22 用户说');
    await expect(items.nth(3).locator('.fr-src')).toHaveCount(0);

    // "另有 2 条" unfolds the rest, and folds them again; the panel closed
    // and opened keeps it.
    const rest = page.locator('#pl-panel-items [data-action="front-items-more"]');
    await expect(rest).toHaveText('另有 2 条');
    await rest.click();
    await expect(items).toHaveCount(7);
    await expect(rest).toHaveText('收起');
    await page.locator('#pl-panel-b').click();
    await expect(page.locator('#pl-panel')).toBeHidden();
    await expect(page.locator('#pl-panel-b')).toHaveAttribute('aria-pressed', 'false');
    await page.locator('#pl-panel-b').click();
    await expect(items).toHaveCount(7);
    await rest.click();
    await expect(items).toHaveCount(5);
    await expect(page.locator('#pl-panel .fr-item', { hasText: 'feat/x' })).toHaveCount(0);

    // A session that is the source opens by itself in the middle column;
    // it is the line's own, so the line's row is the one lit and the panel
    // stays.
    await items.nth(0).locator('button.fr-src').click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', TASK);
    await expect(group.locator('.th-row.sel')).toHaveAttribute('data-id', 'gateway-refactor');
    await expect(items).toHaveCount(5);
    // Another line chosen: its own items, none; the first's count stays.
    await openLine(page, 'docs');
    await expect(items).toHaveCount(0);
    await expect(page.locator('#pl-panel-items .pl-none')).toHaveText('这件事没有未了事项');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了');
    await expect(left).toHaveText('未了 7');
  } finally {
    mock.server.close();
  }
});

test('the items under no line are a fold of 其他 (未归事项); unfolded, listed by workspace, named', async ({ page }) => {
  const mock = await open(page, ledger(true));
  try {
    // 其他 counts them on its folded line, and shows nothing of them.
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 2');
    await expect(page.locator('#pl-other')).toBeHidden();
    await openOther(page);
    const group = page.locator('#pl-items');
    const head = group.locator('.fr-loose-h');
    await expect(head).toHaveText('未归事项 2');
    const blocks = group.locator('.fr-loose');
    await expect(blocks).toHaveCount(0);
    await head.locator('button').click();
    await expect(head.locator('button')).toHaveAttribute('aria-expanded', 'true');
    await expect(blocks).toHaveCount(2);
    await expect(blocks.nth(0).locator('.fr-loose-ws')).toHaveText('gateway');
    await expect(blocks.nth(0).locator('.fr-item-t')).toHaveText('第 8 件没做完的事');
    // "#4025" names no repository the page knows: not a link.
    await expect(blocks.nth(0).locator('.fr-src')).toHaveCount(0);
    await expect(blocks.nth(1).locator('.fr-loose-ws')).toHaveText('没有工作区');
    await expect(blocks.nth(1).locator('.fr-item-t')).toHaveText('第 9 件没做完的事');

    // A line closed takes its items to 未归事项: they are still left.
    const row = page.locator('#pl-front .th-row[data-id="gateway-refactor"]');
    await more(row);
    await row.locator('[data-action="front-close"]').click();
    await expect(page.locator('#pl-front .th-row .th-name')).toHaveText(['Planner 总览', '文档']);
    await expect(head).toHaveText('未归事项 9');
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 9');
    // The repaint left the folds open: the line's items are among them.
    await expect(page.locator('#pl-other')).toBeVisible();
    await expect(group.locator('.fr-loose[data-ws="' + WS + '"] .fr-item')).toHaveCount(2);
    await expect(group.locator('.fr-patrol-h')).toHaveText('巡查 1');
  } finally {
    mock.server.close();
  }
});

test('what the patrol filed is its own fold, whatever line it is under; a repaint leaves the folds as they were', async ({ page }) => {
  const fronts = ledger(true);
  const mock = await open(page, fronts);
  try {
    await openOther(page);
    const group = page.locator('#pl-items');
    const head = group.locator('.fr-patrol-h');
    await expect(head).toHaveText('巡查 1');
    await expect(head.locator('button')).toHaveAttribute('aria-expanded', 'false');
    await expect(group.locator('.fr-patrol')).toHaveCount(0);
    // Before 未归事项.
    const [loose, patrol] = await Promise.all([group.locator('.fr-loose-h').boundingBox(), head.boundingBox()]);
    expect(patrol.y).toBeLessThan(loose.y);
    await head.locator('button').click();
    const block = group.locator('.fr-patrol');
    await expect(block).toHaveCount(1);
    await expect(block.locator('.fr-patrol-ws')).toHaveText('gateway');
    await expect(block.locator('.fr-item-t')).toHaveText('分支 feat/x 推上去 5 天没开 PR');
    // The fold says whose they are: no label on each.
    await expect(block.locator('.fr-from')).toHaveCount(0);
    // Its choices are behind its "⋯", as they were; nothing is typed in here.
    await block.locator('[data-action="front-item-more"]').click();
    await expect(block.locator('[data-action="front-item-decide"]')).toHaveText(['这个工作区别巡查了']);
    await expect(block.locator('.fr-add')).toHaveCount(0);

    // The ledger moves on and is read again (as the page's tick and each
    // Planner turn do): what was unfolded stays unfolded, what was not
    // stays folded — 其他, its folds, a row's "⋯", the panel's list.
    const row = page.locator('#pl-front .th-row[data-id="gateway-refactor"]');
    await more(row);
    await openLine(page, 'gateway-refactor');
    const shown = page.locator('#pl-panel-items .fr-item');
    await expect(shown).toHaveCount(5);
    const created = new Date().toISOString();
    fronts.items.push({ id: 'i0000011', text: '2 处改动没提交', from: 'patrol', source: 'check:dirty:/srv/gateway', workspace: WS, created },
      { id: 'i0000012', text: '第 12 件没做完的事', from: 'report', front: 'gateway-refactor', created });
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'fi-r1' } });
    await expect(head).toHaveText('巡查 2', { timeout: 10000 });
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 2 · 未归 2');
    await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'true');
    await expect(row.locator('.th-left')).toHaveText('未了 8');
    await expect(row.locator('.th-line .tk-more')).toHaveAttribute('aria-expanded', 'true');
    await expect(shown).toHaveCount(5);
    await expect(page.locator('#pl-tab-items')).toHaveText('未了8');
    await expect(page.locator('#pl-panel-items [data-action="front-items-more"]')).toHaveText('另有 3 条');
    await expect(block.locator('.fr-item')).toHaveCount(2);
    await expect(block.locator('.fr-detail')).toHaveCount(1);
    await expect(group.locator('.fr-loose-h button')).toHaveAttribute('aria-expanded', 'false');
    await expect(group.locator('.fr-loose')).toHaveCount(0);
    // 其他 folded and unfolded again: its folds are as they were left.
    await page.locator('#pl-other-toggle').click();
    await expect(page.locator('#pl-other')).toBeHidden();
    await page.locator('#pl-other-toggle').click();
    await expect(block.locator('.fr-item')).toHaveCount(2);
  } finally {
    mock.server.close();
  }
});

test('an item is struck at once, and comes back when the ledger refuses', async ({ page }) => {
  const fronts = ledger(true);
  const mock = await open(page, fronts);
  try {
    const row = page.locator('#pl-front .th-row[data-id="gateway-refactor"]');
    const panel = page.locator('#pl-panel-items');
    const items = panel.locator('.fr-item');
    await openLine(page, 'gateway-refactor');
    await expect(items).toHaveCount(5);
    await items.nth(1).locator('.fr-item-x').click();
    await expect(panel.locator('.fr-item[data-id="i0000002"]')).toHaveCount(0);
    await expect(panel.locator('[data-action="front-items-more"]')).toHaveText('另有 1 条');
    // The row's count and the tab's follow.
    await expect(row.locator('.th-left')).toHaveText('未了 6');
    await expect(page.locator('#pl-tab-items')).toHaveText('未了6');
    await expect.poll(() => mock.frontsCalls).toEqual([{ item_done: 'i0000002' }]);
    expect(fronts.items.some((it) => it.id === 'i0000002')).toBe(false);

    // The ledger fails: the item is back where it stood, with why.
    fronts.itemsFail = true;
    await items.nth(0).locator('.fr-item-x').click();
    await expect(page.locator('#toast')).toContainText('没有划掉：台账写不进去');
    await expect(items.nth(0)).toHaveAttribute('data-id', 'i0000001');
    await expect(panel.locator('[data-action="front-items-more"]')).toHaveText('另有 1 条');
    expect(mock.frontsCalls[1]).toEqual({ item_done: 'i0000001' });

    // One the ledger no longer has is struck already.
    fronts.itemsFail = false;
    fronts.items = fronts.items.filter((it) => it.id !== 'i0000001');
    await items.nth(0).locator('.fr-item-x').click();
    await expect(panel.locator('.fr-item[data-id="i0000001"]')).toHaveCount(0);
    await expect(items.nth(0)).toHaveAttribute('data-id', 'i0000003');
  } finally {
    mock.server.close();
  }
});

test('an item typed under a line or a workspace is added as yours', async ({ page }) => {
  const fronts = ledger(true);
  const mock = await open(page, fronts);
  try {
    const row = page.locator('#pl-front .th-row[data-id="docs"]');
    const panel = page.locator('#pl-panel-items');
    await openLine(page, 'docs');
    const input = panel.locator('.fr-add input');
    await expect(input).toHaveAttribute('aria-label', '给「文档」加一条未了事项');
    await input.fill('  给 README 补上   安装步骤 ');
    await input.press('Enter');
    // What was typed shows in the line's list, and its row counts it.
    await expect(panel.locator('.fr-item-t')).toHaveText('给 README 补上 安装步骤');
    await expect(panel.locator('.fr-from')).toHaveText('你');
    await expect(row.locator('.th-left')).toHaveText('未了 1');
    await expect(input).toHaveValue('');
    await expect.poll(() => mock.frontsCalls).toEqual([{ item: { text: '给 README 补上 安装步骤', front: 'docs' } }]);
    // The ledger's item took the typed one's place: it can be struck.
    await expect(panel.locator('.fr-item-x')).toHaveCount(1);
    await expect(panel.locator('.fr-item')).toHaveAttribute('data-id', /^i\d{7}$/);

    // Among a workspace's loose ones, 未归事项 unfolded.
    await openOther(page, 'loose');
    const group = page.locator('#pl-items');
    const loose = group.locator('.fr-loose[data-ws="' + WS + '"]');
    await loose.locator('.fr-add input').fill('清掉旧的 worktree');
    await loose.locator('.fr-add input').press('Enter');
    await expect(loose.locator('.fr-item')).toHaveCount(2);
    await expect.poll(() => mock.frontsCalls[1]).toEqual({ item: { text: '清掉旧的 worktree', workspace: WS } });

    // The ledger fails: the item goes, the words are back in the input.
    fronts.itemsFail = true;
    await input.fill('写不进去的一条');
    await input.press('Enter');
    await expect(page.locator('#toast')).toContainText('没有记下：台账写不进去');
    await expect(panel.locator('.fr-item')).toHaveCount(1);
    await expect(input).toHaveValue('写不进去的一条');

    // Half typed among the loose ones, 未归事项 folded over it and opened
    // again: the words are still there.
    await loose.locator('.fr-add input').fill('打了一半的');
    await group.locator('.fr-loose-h button').click();
    await expect(group.locator('.fr-loose')).toHaveCount(0);
    await group.locator('.fr-loose-h button').click();
    await expect(loose.locator('.fr-add input')).toHaveValue('打了一半的');
    // Sent, and folded before the ledger refused: the words wait for the
    // input.
    await page.route(/\/api\/planner\/fronts(\?|$)/, async (route) => {
      if (route.request().method() === 'POST') await new Promise((r) => setTimeout(r, 400));
      await route.fallback();
    });
    const head = group.locator('.fr-loose-h');
    const before = await head.innerText();
    await loose.locator('.fr-add input').press('Enter');
    await expect(head).not.toHaveText(before);
    await head.locator('button').click();
    await expect(group.locator('.fr-loose')).toHaveCount(0);
    await expect(head).toHaveText(before);
    await head.locator('button').click();
    await expect(loose.locator('.fr-add input')).toHaveValue('打了一半的');
  } finally {
    mock.server.close();
  }
});

test('a read from another machine offers no strike and no input; items alone still show', async ({ page }) => {
  let mock = await open(page, ledger(false));
  try {
    const row = page.locator('#pl-front .th-row[data-id="gateway-refactor"]');
    await more(row);
    await expect(row.locator('.th-detail')).toBeVisible();
    await expect(row.locator('.tk-act')).toHaveCount(0);
    await openLine(page, 'gateway-refactor');
    await expect(page.locator('#pl-panel-items .fr-item')).toHaveCount(5);
    await openOther(page, 'loose', 'patrol');
    await expect(page.locator('#pl-left-body .fr-item')).toHaveCount(3);
    await expect(page.locator('#pl-left-body .fr-item-x, #pl-panel .fr-item-x')).toHaveCount(0);
    await expect(page.locator('#pl-left-body .fr-add, #pl-panel .fr-add')).toHaveCount(0);
    // Nor does this page speak to the line: the box says why.
    await expect(page.locator('#pl-input')).toBeDisabled();
    await expect(page.locator('#pl-target-note')).toContainText('这个页面只能看这件事的对话');
  } finally {
    mock.server.close();
  }
  // No line, but something left: 其他 holds it.
  const only = ledger(true);
  only.fronts = [];
  mock = await open(page, only);
  try {
    await expect(page.locator('#pl-front .pl-group-h')).toHaveText('进行中的事');
    await expect(page.locator('#pl-front .th-row')).toHaveCount(1);
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 巡查 1 · 未归 9');
    await openOther(page, 'loose');
    const group = page.locator('#pl-items');
    await expect(group.locator('.fr-loose-h')).toHaveText('未归事项 9');
    await expect(group.locator('.fr-patrol-h')).toHaveText('巡查 1');
    await expect(group.locator('.fr-loose')).toHaveCount(2);
  } finally {
    mock.server.close();
  }
});
