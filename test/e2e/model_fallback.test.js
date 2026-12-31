// E2E: a model_fallback entry names the model the CLI switched to and why
// (event_render.js modelFallbackHtml); the CLI's explanation is the title. An
// entry logged before the frame was parsed (a bare system row) still reads
// 模型回退 rather than the subtype.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openSessionCard } = require('./session_nav');

const A = 'dashboard:direct:2026-01-01-120000-1:myproject';
const now = Date.now();

test('a model fallback shows both models and why', async ({ page }) => {
  const mock = await startMockServer({ ws: true });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await openSessionCard(page, page.locator(`.session-card[data-key="${A}"]`));
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    await expect.poll(() => conn.messages.filter((m) => m.type === 'subscribe' && m.key === A).length).toBe(1);
    conn.send({ type: 'subscribed', key: A, state: 'ready' });
    conn.send({ type: 'history', key: A, initial: true, events: [
      { type: 'user', detail: '你好', time: now - 60000, uuid: 'u1' },
      { type: 'system', summary: 'model_fallback', time: now - 50000, uuid: 's1' },
      { type: 'model_fallback', summary: 'claude-sonnet-5-5 → global.anthropic.claude-sonnet-5-5', reason: 'last_resort',
        detail: 'Switched to Sonnet 5.5 because Sonnet 5.5 returned an error', time: now - 40000, uuid: 'f1' },
      { type: 'text', detail: '你好！', time: now - 30000, uuid: 't1' },
    ] });

    const row = page.locator('#events-scroll .event.model_fallback');
    await expect(row).toHaveCount(1);
    await expect(row).toContainText('模型回退 claude-sonnet-5-5 → global.anthropic.claude-sonnet-5-5（不可重试的错误）');
    await expect(row.locator('[title]').first()).toHaveAttribute('title', /returned an error/);
    await expect(page.locator('#events-scroll .event.system')).toContainText('模型回退');
    await expect(page.locator('#events-scroll')).not.toContainText('model_fallback');
  } finally {
    mock.server.close();
  }
});

// An API error the CLI wrote as its reply (error_class) says so in words,
// the original below it; an answer that talks about one, or an entry logged
// before the field, reads as before.
test('an API error reply names its cause in words', async ({ page }) => {
  const raw = 'API Error: Could not load AWS credentials · Could not load credentials from any providers.';
  const mock = await startMockServer({ ws: true });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await openSessionCard(page, page.locator(`.session-card[data-key="${A}"]`));
    const conn = mock.wsConnections[mock.wsConnections.length - 1];
    await expect.poll(() => conn.messages.filter((m) => m.type === 'subscribe' && m.key === A).length).toBe(1);
    conn.send({ type: 'subscribed', key: A, state: 'ready' });
    conn.send({ type: 'history', key: A, initial: true, events: [
      { type: 'user', detail: '你好', time: now - 60000, uuid: 'u1' },
      { type: 'text', detail: raw, error_class: 'credential_expired', time: now - 50000, uuid: 'e1' },
      { type: 'text', detail: 'API Error: 529 overloaded_error', error_class: 'other', time: now - 40000, uuid: 'e2' },
      { type: 'text', detail: raw, time: now - 30000, uuid: 't1' },
    ] });

    const rows = page.locator('#events-scroll .event.text .event-content');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0).locator('div').first()).toHaveText('接口错误 凭证过期 · 运行 mwinit 续期');
    await expect(rows.nth(0).locator('.api-error-raw')).toContainText(raw);
    await expect(rows.nth(1).locator('div').first()).toHaveText('接口错误');
    await expect(rows.nth(1)).not.toContainText('undefined');
    await expect(rows.nth(2)).not.toContainText('接口错误');
    await page.screenshot({ path: test.info().outputPath('api-error.png') });
  } finally {
    mock.server.close();
  }
});
