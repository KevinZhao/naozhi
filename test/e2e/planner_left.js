// Getting at the Planner page (planner RFC §15.24 ③): the left column's 其他
// is one line until unfolded, and each fold inside it is folded too; the
// Planner's whole timeline is a switch in its "⋯" menu; a line of work's
// open items, sessions and outputs are the tabs of its panel.
const { expect } = require('@playwright/test');

/**
 * Unfolds 其他 and the folds of it named: 'sess' (会话), 'promise'
 * (你的待办与提醒), 'done' (已完成), 'patrol' (巡查), 'loose' (未归事项). One
 * already open is left open. On a phone the left block must be unfolded first.
 */
async function openOther(page, ...folds) {
  const toggle = page.locator('#pl-other-toggle');
  await expect(toggle).toBeVisible();
  if ((await toggle.getAttribute('aria-expanded')) !== 'true') await toggle.click();
  await expect(page.locator('#pl-other')).toBeVisible();
  for (const f of folds) {
    const b = f === 'patrol' || f === 'loose'
      ? page.locator('#pl-items [data-action="front-fold"][data-key="' + f + '"]')
      : page.locator('#pl-task [data-action="tasks-fold"][data-key="' + f + '"]');
    await expect(b).toBeVisible();
    if ((await b.getAttribute('aria-expanded')) !== 'true') await b.click();
    await expect(b).toHaveAttribute('aria-expanded', 'true');
  }
}

/**
 * Switches 完整时间线 on or off: the switch in the "⋯" menu of the Planner's
 * own conversation (planner RFC §15.24 ③; off, the turns you did not start
 * fold into 动态 rows). The menu is closed again after.
 */
async function fullTimeline(page, on) {
  await page.locator('#pl-more > summary').click();
  const sw = page.locator('#pl-timeline');
  await expect(sw).toBeVisible();
  await sw.setChecked(on);
  await page.keyboard.press('Escape');
  await expect(page.locator('#pl-tools')).toBeHidden();
}

/**
 * Opens the panel of the line of work shown on tab ('items' 未了, 'sess'
 * 会话, 'out' 产出), unfolding it first when it is closed.
 */
async function openPanel(page, tab) {
  const panel = page.locator('#pl-panel');
  if (await panel.isHidden()) await page.locator('#pl-panel-b').click();
  await expect(panel).toBeVisible();
  await page.locator('#pl-tab-' + tab).click();
  await expect(page.locator('#pl-panel-' + tab)).toBeVisible();
}

module.exports = { openOther, fullTimeline, openPanel };
