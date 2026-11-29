// E2E: the open items under the Planner page's 工作线 group (planner RFC
// §15.23, D143; folded by §15.24 第 0 期). A line's card counts the things
// left undone on it ("未了 N"), which unfolds them, five until unfolded
// further; each says where it came from, opens its source and can be
// struck; an opened card takes one more typed in. The items under no line
// come after the cards as 未归线, by workspace, and what the patrol filed,
// under a line or not, as 巡查: both folded until asked for, and what was
// unfolded stays so through a repaint. A read from another machine offers
// neither the strike nor the input.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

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

test('a line counts its open items; unfolded, five until unfolded further, each with where it came from and its source', async ({ page }) => {
  const mock = await open(page, ledger(true));
  try {
    const group = page.locator('#pl-front');
    await expect(group.locator('.pl-group-h')).toHaveText('工作线 2');
    const card = group.locator('.fr-card[data-id="gateway-refactor"]');
    const items = card.locator('.fr-item');
    // Folded: the count alone, the patrol's item not in it. A line with
    // nothing left has no count.
    const left = card.locator('.fr-left');
    await expect(left).toHaveText('未了 7');
    await expect(left).toHaveAttribute('aria-expanded', 'false');
    await expect(group.locator('.fr-item')).toHaveCount(0);
    await expect(group.locator('.fr-card[data-id="docs"] .fr-left')).toHaveCount(0);
    await left.click();
    await expect(left).toHaveAttribute('aria-expanded', 'true');
    await expect(left).toBeFocused();
    await expect(items).toHaveCount(5);
    await expect(items.nth(0).locator('.fr-item-t')).toHaveText('第 1 件没做完的事');
    await expect(items.nth(0).locator('.fr-from')).toHaveText('汇报');
    await expect(items.nth(1).locator('.fr-from')).toHaveText('汇报');
    await expect(items.nth(2).locator('.fr-from')).toHaveText('你');
    await expect(items.nth(3).locator('.fr-from')).toHaveText('Planner');
    await expect(group.locator('.fr-card[data-id="docs"] .fr-item')).toHaveCount(0);

    // The source: a link opens in a new tab, a session in the middle
    // column, anything else is in the tooltip only.
    const link = items.nth(1).locator('a.fr-src');
    await expect(link).toHaveAttribute('href', 'https://github.com/owner/repo/pull/12');
    await expect(link).toHaveAttribute('target', '_blank');
    await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    await expect(items.nth(2).locator('.fr-src')).toHaveCount(0);
    await expect(items.nth(2).locator('.fr-item-t')).toHaveAttribute('title', '第 3 件没做完的事\n出处：11-22 用户说');
    await expect(items.nth(3).locator('.fr-src')).toHaveCount(0);

    // "另有 2 条" unfolds the rest, and folds them again; a repaint keeps it.
    const more = card.locator('[data-action="front-items-more"]');
    await expect(more).toHaveText('另有 2 条');
    await more.click();
    await expect(items).toHaveCount(7);
    await expect(more).toHaveText('收起');
    await card.locator('.tk-more').click();
    await expect(items).toHaveCount(7);
    await more.click();
    await expect(items).toHaveCount(5);
    await expect(card.locator('.fr-item', { hasText: 'feat/x' })).toHaveCount(0);

    await items.nth(0).locator('button.fr-src').click();
    await expect(page.locator('#pl-sess')).toBeVisible();
    await expect(page.locator('#pl-sess')).toHaveAttribute('data-key', TASK);
    // Folded again, the list goes and the count stays.
    await left.click();
    await expect(items).toHaveCount(0);
    await expect(left).toHaveText('未了 7');
  } finally {
    mock.server.close();
  }
});

test('the items under no line are folded as 未归线; unfolded, listed by workspace, named', async ({ page }) => {
  const mock = await open(page, ledger(true));
  try {
    const group = page.locator('#pl-front');
    const head = group.locator('.fr-loose-h');
    await expect(head).toHaveText('未归线 2');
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

    // A line closed takes its items to 未归线: they are still left.
    const card = group.locator('.fr-card[data-id="gateway-refactor"]');
    await card.locator('.tk-more').click();
    await card.locator('[data-action="front-close"]').click();
    await expect(group.locator('.fr-card')).toHaveCount(1);
    await expect(group.locator('.fr-loose-h')).toHaveText('未归线 9');
    // The repaint left the fold open: the line's items are among them.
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
    const group = page.locator('#pl-front');
    const head = group.locator('.fr-patrol-h');
    await expect(head).toHaveText('巡查 1');
    await expect(head.locator('button')).toHaveAttribute('aria-expanded', 'false');
    await expect(group.locator('.fr-patrol')).toHaveCount(0);
    // After the lines and 未归线.
    const [loose, patrol] = await Promise.all([group.locator('.fr-loose-h').boundingBox(), head.boundingBox()]);
    expect(patrol.y).toBeGreaterThan(loose.y);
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

    // The ledger moves on and the group is read again (as the page's tick
    // and each Planner turn do): what was unfolded stays unfolded, what was
    // not stays folded.
    const card = group.locator('.fr-card[data-id="gateway-refactor"]');
    await card.locator('.fr-left').click();
    await expect(card.locator('.fr-item')).toHaveCount(5);
    const created = new Date().toISOString();
    fronts.items.push({ id: 'i0000011', text: '2 处改动没提交', from: 'patrol', source: 'check:dirty:/srv/gateway', workspace: WS, created },
      { id: 'i0000012', text: '第 12 件没做完的事', from: 'report', front: 'gateway-refactor', created });
    mock.wsConnections.at(-1).send({ type: 'event', key: PLANNER, event: { type: 'result', time: Date.now(), uuid: 'fi-r1' } });
    await expect(head).toHaveText('巡查 2', { timeout: 10000 });
    await expect(card.locator('.fr-left')).toHaveText('未了 8');
    await expect(card.locator('.fr-left')).toHaveAttribute('aria-expanded', 'true');
    await expect(card.locator('.fr-item')).toHaveCount(5);
    await expect(block.locator('.fr-item')).toHaveCount(2);
    await expect(block.locator('.fr-detail')).toHaveCount(1);
    await expect(group.locator('.fr-loose-h button')).toHaveAttribute('aria-expanded', 'false');
    await expect(group.locator('.fr-loose')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
});

test('an item is struck at once, and comes back when the ledger refuses', async ({ page }) => {
  const fronts = ledger(true);
  const mock = await open(page, fronts);
  try {
    const card = page.locator('#pl-front .fr-card[data-id="gateway-refactor"]');
    const items = card.locator('.fr-item');
    await card.locator('.fr-left').click();
    await expect(items).toHaveCount(5);
    await items.nth(1).locator('.fr-item-x').click();
    await expect(card.locator('.fr-item[data-id="i0000002"]')).toHaveCount(0);
    await expect(card.locator('[data-action="front-items-more"]')).toHaveText('另有 1 条');
    // The list stays unfolded, the count follows.
    await expect(card.locator('.fr-left')).toHaveText('未了 6');
    await expect.poll(() => mock.frontsCalls).toEqual([{ item_done: 'i0000002' }]);
    expect(fronts.items.some((it) => it.id === 'i0000002')).toBe(false);

    // The ledger fails: the item is back where it stood, with why.
    fronts.itemsFail = true;
    await items.nth(0).locator('.fr-item-x').click();
    await expect(page.locator('#toast')).toContainText('没有划掉：台账写不进去');
    await expect(items.nth(0)).toHaveAttribute('data-id', 'i0000001');
    await expect(card.locator('[data-action="front-items-more"]')).toHaveText('另有 1 条');
    expect(mock.frontsCalls[1]).toEqual({ item_done: 'i0000001' });

    // One the ledger no longer has is struck already.
    fronts.itemsFail = false;
    fronts.items = fronts.items.filter((it) => it.id !== 'i0000001');
    await items.nth(0).locator('.fr-item-x').click();
    await expect(card.locator('.fr-item[data-id="i0000001"]')).toHaveCount(0);
    await expect(items.nth(0)).toHaveAttribute('data-id', 'i0000003');
  } finally {
    mock.server.close();
  }
});

test('an item typed under a line or a workspace is added as yours', async ({ page }) => {
  const fronts = ledger(true);
  const mock = await open(page, fronts);
  try {
    const group = page.locator('#pl-front');
    const card = group.locator('.fr-card[data-id="docs"]');
    await expect(card.locator('.fr-add')).toHaveCount(0);
    await card.locator('.tk-more').click();
    const input = card.locator('.fr-add input');
    await input.fill('  给 README 补上   安装步骤 ');
    await input.press('Enter');
    // What was typed shows: the line's list unfolds for it.
    await expect(card.locator('.fr-item-t')).toHaveText('给 README 补上 安装步骤');
    await expect(card.locator('.fr-from')).toHaveText('你');
    await expect(card.locator('.fr-left')).toHaveText('未了 1');
    await expect(card.locator('.fr-left')).toHaveAttribute('aria-expanded', 'true');
    await expect(input).toHaveValue('');
    await expect.poll(() => mock.frontsCalls).toEqual([{ item: { text: '给 README 补上 安装步骤', front: 'docs' } }]);
    // The ledger's item took the typed one's place: it can be struck.
    await expect(card.locator('.fr-item-x')).toHaveCount(1);
    await expect(card.locator('.fr-item')).toHaveAttribute('data-id', /^i\d{7}$/);

    // Among a workspace's loose ones, 未归线 unfolded.
    await group.locator('.fr-loose-h button').click();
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
    await expect(card.locator('.fr-item')).toHaveCount(1);
    await expect(input).toHaveValue('写不进去的一条');

    // Half typed among the loose ones, 未归线 folded over it and opened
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
    const group = page.locator('#pl-front');
    const card = group.locator('.fr-card[data-id="gateway-refactor"]');
    await card.locator('.fr-left').click();
    await expect(card.locator('.fr-item')).toHaveCount(5);
    await group.locator('.fr-loose-h button').click();
    await group.locator('.fr-patrol-h button').click();
    await expect(group.locator('.fr-item')).toHaveCount(8);
    await card.locator('.tk-more').click();
    await expect(card.locator('[data-action="front-continue"]')).toBeVisible();
    await expect(group.locator('.fr-item-x')).toHaveCount(0);
    await expect(group.locator('.fr-add')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
  // No line, but something left: the group shows it.
  const only = ledger(true);
  only.fronts = [];
  mock = await open(page, only);
  try {
    const group = page.locator('#pl-front');
    await expect(group.locator('.pl-group-h')).toHaveText('工作线');
    await expect(group.locator('.fr-loose-h')).toHaveText('未归线 9');
    await expect(group.locator('.fr-patrol-h')).toHaveText('巡查 1');
    await group.locator('.fr-loose-h button').click();
    await expect(group.locator('.fr-loose')).toHaveCount(2);
  } finally {
    mock.server.close();
  }
});
