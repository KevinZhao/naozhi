// E2E: the lines of work on the Planner page (planner RFC §15.19, D134;
// the rows §15.24 ③). Each line the Planner keeps is one row of 进行中的事;
// its "⋯" opens what the ledger holds of it — where it stands, the next
// step, who it waits on, what was decided — and 编辑 and 结束, which change
// the ledger. A ledger that says it is not writable (a node of an older
// version, read from another machine) offers no edit; with no line the part
// is "Planner 总览" alone.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');

const PLANNER = 'planner:main';
const day = 24 * 3600 * 1000;
const iso = (ms) => new Date(ms).toISOString();

function fronts(writable) {
  const now = Date.now();
  return {
    writable,
    fronts: [
      { id: 'net-move', name: '网络迁移', state: '第一版方案被否', next: '改迁移路线图', waiting: '等客户确认配置',
        decisions: [{ at: iso(now - 3600e3), text: '先把资源迁回原来的网络' }], created: iso(now - 2 * day), updated: iso(now - 3600e3) },
      { id: 'blog', name: '技术博客', state: '草稿完成', created: iso(now - 9 * day), updated: iso(now - 5 * day) },
    ],
  };
}

async function open(page, overrides) {
  const mock = await startMockServer({
    ws: true,
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    plannerEvents: [],
    ...overrides,
  });
  await page.goto(mock.url + '/dashboard');
  await waitForWs(page, 'CONNECTED');
  await page.click('#abnav-planner');
  return mock;
}

test('each line of work is a row; its "⋯" opens the ledger\'s record, 编辑 and 结束', async ({ page }) => {
  const mock = await open(page, { fronts: fronts(true) });
  try {
    const group = page.locator('#pl-front');
    await expect(group.locator('.pl-group-h')).toHaveText('进行中的事 2');
    // The first row is the Planner's own conversation; then the lines.
    const rows = group.locator('.th-row');
    await expect(rows.locator('.th-name')).toHaveText(['Planner 总览', '网络迁移', '技术博客']);
    // A row is its name alone until asked for more: none of the ledger's
    // text, and the whole of it in the tooltip.
    await expect(group.locator('.th-detail')).toHaveCount(0);
    await expect(rows.nth(1).locator('.th-main')).toHaveAttribute('title', '网络迁移\n第一版方案被否 → 改迁移路线图');
    await expect(rows.nth(0).locator('.tk-more')).toHaveCount(0);

    // "⋯": where it stands, the next step, who it waits on (等 stripped),
    // what was decided, and the controls.
    await rows.nth(1).hover();
    await rows.nth(1).locator('.tk-more').click();
    const detail = rows.nth(1).locator('.th-detail');
    await expect(detail.locator('.fr-state')).toHaveText('第一版方案被否');
    await expect(detail.locator('.fr-meta')).toHaveText('→ 改迁移路线图 · 等 客户确认配置');
    await expect(detail.locator('.fr-decisions li')).toHaveText('定了：先把资源迁回原来的网络');
    await expect(detail.locator('.tk-act')).toHaveText(['编辑', '结束']);
    // One row's "⋯" is open at a time; the other line has gone five days
    // unchanged.
    await rows.nth(2).hover();
    await rows.nth(2).locator('.tk-more').click();
    await expect(group.locator('.th-detail')).toHaveCount(1);
    await expect(rows.nth(2).locator('.fr-meta')).toHaveText('5 天没动');

    // 编辑: the three fields; a field emptied is cleared.
    await rows.nth(1).hover();
    await rows.nth(1).locator('.tk-more').click();
    await rows.nth(1).locator('[data-action="front-edit"]').click();
    const form = rows.nth(1).locator('.fr-edit');
    await expect(form.locator('textarea[data-field="waiting"]')).toHaveValue('客户确认配置');
    await form.locator('textarea[data-field="state"]').fill('路线图已改');
    await form.locator('textarea[data-field="waiting"]').fill('');
    await form.locator('[type="submit"]').click();
    await expect(rows.nth(1).locator('.fr-state')).toHaveText('路线图已改');
    await expect(rows.nth(1).locator('.fr-meta')).toHaveText('→ 改迁移路线图');
    expect(mock.frontsCalls).toEqual([{ id: 'net-move', state: '路线图已改', next: '改迁移路线图', waiting: '' }]);

    // 结束 takes the line off the list.
    await rows.nth(2).hover();
    await rows.nth(2).locator('.tk-more').click();
    await rows.nth(2).locator('[data-action="front-close"]').click();
    await expect(rows.locator('.th-name')).toHaveText(['Planner 总览', '网络迁移']);
    await expect(group.locator('.pl-group-h')).toHaveText('进行中的事 1');
    expect(mock.frontsCalls[1]).toEqual({ id: 'blog', close: true });
  } finally {
    mock.server.close();
  }
});

test('a read from another machine offers no edit; no line, "Planner 总览" alone', async ({ page }) => {
  let mock = await open(page, { fronts: fronts(false) });
  try {
    const row = page.locator('#pl-front .th-row[data-id="net-move"]');
    await row.hover();
    await row.locator('.tk-more').click();
    // The record still reads.
    await expect(row.locator('.fr-decisions li')).toHaveCount(1);
    await expect(row.locator('[data-action="front-edit"]')).toHaveCount(0);
    await expect(row.locator('[data-action="front-close"]')).toHaveCount(0);
    await expect(row.locator('.fr-add')).toHaveCount(0);
  } finally {
    mock.server.close();
  }
  mock = await open(page, { fronts: { fronts: [], writable: true } });
  try {
    const group = page.locator('#pl-front');
    await expect(group.locator('.pl-group-h')).toHaveText('进行中的事');
    await expect(group.locator('.th-row .th-name')).toHaveText(['Planner 总览']);
    await expect(group.locator('.th-row')).toHaveClass(/sel/);
    // Nothing else to list either: 其他 takes no room.
    await expect(page.locator('.pl-g-other')).toBeHidden();
  } finally {
    mock.server.close();
  }
});
