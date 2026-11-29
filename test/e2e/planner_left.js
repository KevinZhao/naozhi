// Getting at the Planner page's left column (planner RFC §15.24 ③): 其他 is
// one line until unfolded, and each fold inside it is folded too.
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

module.exports = { openOther };
