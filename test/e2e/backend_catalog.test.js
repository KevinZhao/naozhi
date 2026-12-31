// The backend catalog (backend_catalog.js) as its readers see it, against
// /api/cli/backends, /api/access-profiles and /api/projects/config answered
// by page.route (the mock server serves none of them):
//
//   - The composer's feature gates follow the backends manifest even when it
//     lands after the session opened: fetchCLIBackends re-applies them, so a
//     kiro session's image button turns disabled without another render.
//   - Project settings builds its backend and access-profile pickers from the
//     catalog, preselects the project's saved values, shows a profile whose
//     secret is missing as a disabled option, and labels the effective-link
//     preview with the profile's display name.
//   - Project settings saved without a picker (its list failed to load) keeps
//     the project's access profile and backend.
//   - The create-profile form's Isengard / AWS profile template posts the
//     profile name and region, and no token.
//   - One configured profile still draws the access-profile picker (the
//     "（全局默认）" option makes it a choice) in the new-session flow and in
//     project settings, whose preview names the profile; none draws no picker,
//     nor does the new-session flow when that one profile is the default.
//   - The header's effort tag stays the way to the tier picker when no tier is
//     known: it reads 默认档位 on a backend with tiers, shows the tier picked
//     for the next start, and is absent on a backend without tiers.
//   - A model pick that restarts a running session's CLI (恢复默认 over an
//     override, any model while a tier is in force) is confirmed first; one
//     that does not is sent as is.
//
// 跑法：cd test/e2e && npx playwright test backend_catalog.test.js --project=desktop-chrome

const { test, expect } = require('@playwright/test');
const { startMockServer, defaultSessions } = require('./mock-server');
const { openSessionCard } = require('./session_nav');

const KIRO_KEY = 'dashboard:direct:2026-01-01-120000-1:myproject';

const MANIFEST = {
  backends: [
    { id: 'claude', display_name: 'claude-code', protocol: 'stream-json', available: true, features: { image_input: true } },
    { id: 'kiro', display_name: 'kiro', protocol: 'acp', available: true, features: { image_input: false } },
  ],
  default: 'claude',
  detected: [],
};

const PROFILES = {
  profiles: [
    { id: 'broken', display_name: 'Broken', secret_ok: false },
    { id: 'team', display_name: 'Team Bedrock', default_model: 'opus', secret_ok: true },
  ],
  default: '',
};

function json(body) {
  return { status: 200, contentType: 'application/json', body: JSON.stringify(body) };
}

test.beforeEach(({ }, testInfo) => {
  if (testInfo.project.name !== 'desktop-chrome') {
    testInfo.skip(true, 'viewport-independent; desktop-chrome only');
  }
});

let mock;

test.beforeAll(async () => {
  const sessions = defaultSessions();
  Object.assign(sessions.sessions[0], { backend: 'kiro', cli_name: 'kiro' });
  mock = await startMockServer({ sessions });
});

test.afterAll(async () => {
  await new Promise(r => mock.server.close(r));
});

test('a backends manifest that lands after the session opened still gates the image button', async ({ page }) => {
  let release = () => {};
  const held = new Promise(r => { release = () => r(undefined); });
  await page.route(url => url.pathname === '/api/cli/backends', async route => {
    await held;
    await route.fulfill(json(MANIFEST));
  });
  await page.goto(`${mock.url}/dashboard`);
  await openSessionCard(page, page.locator(`.session-card[data-key="${KIRO_KEY}"]`));
  const btn = page.locator('button[data-action="file-picker"]');
  await expect(btn).toBeVisible();
  // No manifest yet: the gates have nothing to read and leave the button alone.
  await expect(btn).toBeEnabled();

  release();
  await expect(btn).toBeDisabled();
  await expect(btn).toHaveAttribute('title', '当前后端 (kiro) 不支持图片上传');
});

test('project settings draws its pickers from the catalog and preselects the saved values', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill(json(PROFILES)));
  await page.route(url => url.pathname === '/api/projects/config', route => route.fulfill(json({ access_profile: 'team', backend: 'kiro' })));
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('[data-action="project-settings"][data-name="myproject"]').click();

  const backend = page.locator('#ps-backend');
  await expect(backend).toHaveValue('kiro');
  await expect(backend.locator('option')).toHaveText(['自动（claude-code）', 'claude-code', 'kiro']);
  const profile = page.locator('#ps-access-profile');
  await expect(profile).toHaveValue('team');
  await expect(profile.locator('option[value="broken"]')).toBeDisabled();
  await expect(profile.locator('option[value="broken"]')).toHaveText('Broken ⚠ 凭证缺失');
  await expect(page.locator('#ps-preview')).toHaveText('生效链路：Team Bedrock → opus');
});

test('project settings saved while the catalogs are down keeps the access profile and the backend', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill({ status: 500, body: '' }));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill({ status: 500, body: '' }));
  let put = null;
  await page.route(url => url.pathname === '/api/projects/config', route => {
    if (route.request().method() === 'PUT') put = route.request().postDataJSON();
    return route.fulfill(json({ access_profile: 'team', backend: 'kiro', git_sync: true }));
  });
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('[data-action="project-settings"][data-name="myproject"]').click();
  await expect(page.locator('#ps-display-name')).toBeVisible();
  await expect(page.locator('#ps-access-profile, #ps-backend')).toHaveCount(0);
  await page.locator('#ps-display-name').fill('New');
  await page.locator('.modal-overlay button.primary').click();
  await expect.poll(() => put).toMatchObject({ display_name: 'New', access_profile: 'team', backend: 'kiro', git_sync: true });
});

test('the Isengard / AWS profile template posts the profile name and region, never a token', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/projects/config', route => route.fulfill(json({})));
  let posted = null;
  await page.route(url => url.pathname === '/api/access-profiles', route => {
    if (route.request().method() === 'POST') {
      posted = route.request().postDataJSON();
      return route.fulfill(json({ ok: true, id: posted.id }));
    }
    return route.fulfill(json(PROFILES));
  });
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('[data-action="project-settings"][data-name="myproject"]').click();
  await page.locator('[data-action="ps-new-profile"]').click();

  await page.locator('#cap-template').selectOption('aws-profile');
  await expect(page.locator('#cap-aws-wrap')).toBeVisible();
  await expect(page.locator('#cap-token-wrap')).toBeHidden();
  await expect(page.locator('#cap-aws-region')).toHaveValue('us-west-2');
  await page.locator('#cap-id').fill('iso');

  // A name the server would refuse is stopped in the form.
  await page.locator('#cap-aws-profile').fill('bad name');
  await page.locator('[data-action="cap-create"]').click();
  await expect(page.locator('#cap-error')).toContainText('AWS profile');
  expect(posted).toBeNull();

  await page.locator('#cap-aws-profile').fill('my-isengard');
  await page.locator('[data-action="cap-create"]').click();
  await expect.poll(() => posted).not.toBeNull();
  expect(posted.aws_profile).toBe('my-isengard');
  expect(posted.env).toEqual({ CLAUDE_CODE_USE_BEDROCK: '1', CLAUDE_CODE_SKIP_BEDROCK_AUTH: '0', AWS_REGION: 'us-west-2' });
  expect(posted.token_content).toBeUndefined();
});

const ONE_PROFILE = {
  profiles: [{ id: 'isengard', display_name: 'isengard', default_model: 'opus', secret_ok: true }],
  default: '',
};

test('one access profile is still a choice: the new-session picker offers it beside the global default', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill(json(ONE_PROFILE)));
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('#btn-new-session').click();

  const profile = page.locator('#new-access-profile');
  await expect(profile).toBeVisible();
  await expect(profile.locator('option')).toHaveText(['（全局默认）', 'isengard']);
  await expect(profile).toHaveValue('');
  await profile.selectOption('isengard');
  await expect(profile).toHaveValue('isengard');
});

test('the only access profile, when it is the default one, draws no new-session picker unless its secret is missing', async ({ page }) => {
  let secretOK = true;
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill(json({
    profiles: [{ ...ONE_PROFILE.profiles[0], secret_ok: secretOK }], default: 'isengard',
  })));
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('#btn-new-session').click();
  await expect(page.locator('#new-backend')).toBeVisible();
  await expect(page.locator('#new-access-profile')).toHaveCount(0);

  secretOK = false;
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('#btn-new-session').click();
  await expect(page.locator('#new-access-profile')).toBeVisible();
});

test('one access profile shows in project settings and its preview names it', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill(json(ONE_PROFILE)));
  await page.route(url => url.pathname === '/api/projects/config', route => route.fulfill(json({ access_profile: 'isengard' })));
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('[data-action="project-settings"][data-name="myproject"]').click();

  const profile = page.locator('#ps-access-profile');
  await expect(profile.locator('option')).toHaveText(['（全局默认）', 'isengard']);
  await expect(profile).toHaveValue('isengard');
  await expect(page.locator('#ps-preview')).toHaveText('生效链路：isengard → opus');
});

test('no access profile configured draws no picker', async ({ page }) => {
  await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(MANIFEST)));
  await page.route(url => url.pathname === '/api/access-profiles', route => route.fulfill(json({ profiles: [], default: '' })));
  await page.route(url => url.pathname === '/api/projects/config', route => route.fulfill(json({})));
  await page.goto(`${mock.url}/dashboard`);
  await page.locator('#btn-new-session').click();
  // The backend picker is there, so the modal has drawn its pickers.
  await expect(page.locator('#new-backend')).toBeVisible();
  await expect(page.locator('#new-access-profile')).toHaveCount(0);
  await page.goto(`${mock.url}/dashboard`);

  await page.locator('[data-action="project-settings"][data-name="myproject"]').click();
  await expect(page.locator('#ps-backend')).toBeVisible();
  await expect(page.locator('#ps-access-profile')).toHaveCount(0);
});

test('a session with no known effort tier still offers the picker, unless its backend has none', async ({ page }) => {
  const CLAUDE_KEY = 'dashboard:direct:2026-01-01-120000-1:myproject';
  const sessions = defaultSessions();
  Object.assign(sessions.sessions[0], { backend: 'claude', cli_name: 'claude-code' });
  const manifest = (tiers) => ({
    backends: [{ id: 'claude', display_name: 'claude-code', protocol: 'stream-json', available: true, features: { effort_tier: tiers } }],
    default: 'claude',
    detected: [],
  });
  const own = await startMockServer({ sessions });
  try {
    let tiers = true;
    await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json(manifest(tiers))));
    let posted = null;
    await page.route(url => url.pathname === '/api/sessions/override', route => {
      posted = route.request().postDataJSON();
      sessions.sessions[0].tuning_effort = posted.effort;
      return route.fulfill(json({ applied_via: 'respawn' }));
    });
    const open = async () => {
      await page.goto(`${own.url}/dashboard`);
      await openSessionCard(page, page.locator(`.session-card[data-key="${CLAUDE_KEY}"]`));
      await expect(page.locator('#header-model')).toBeVisible();
    };
    await open();
    const tag = page.locator('#header-effort .effort-tag');
    await expect(tag).toHaveText('默认档位');
    await tag.click();
    await page.locator('#tuning-popover .nz-tuning-opt[data-value="xhigh"]').click();
    await expect.poll(() => posted).toEqual({ key: CLAUDE_KEY, effort: 'xhigh' });
    // The process is gone until the next message; the pick shows meanwhile.
    await expect(tag).toHaveText('xhigh');

    tiers = false;
    delete sessions.sessions[0].tuning_effort;
    const landed = page.waitForResponse(r => new URL(r.url()).pathname === '/api/cli/backends');
    await open();
    await landed;
    await expect(page.locator('#header-effort')).toBeEmpty();
  } finally {
    await new Promise(r => own.server.close(r));
  }
});

test('a model pick that would cut off a running turn is confirmed first', async ({ page }) => {
  const KEY = 'dashboard:direct:2026-01-01-120001-2:otherproject';
  const sessions = defaultSessions();
  const row = sessions.sessions.find(x => x.key === KEY);
  row.backend = 'claude';
  const own = await startMockServer({ sessions });
  try {
    await page.route(url => url.pathname === '/api/cli/backends', route => route.fulfill(json({
      backends: [{ id: 'claude', display_name: 'claude-code', protocol: 'stream-json', available: true, models: [{ id: 'claude-opus-5-5[1m]' }] }],
      default: 'claude',
      detected: [],
    })));
    const asked = [];
    let accept = false;
    page.on('dialog', d => { asked.push(d.message()); return accept ? d.accept() : d.dismiss(); });
    // Opens the page on row as fields leave it, then picks value.
    const pick = async (fields, value) => {
      for (const f of ['tuning_model', 'tuning_effort']) delete row[f];
      Object.assign(row, { state: 'running', model: 'claude-sonnet-5-5[1m]' }, fields);
      await page.goto(`${own.url}/dashboard`);
      await openSessionCard(page, page.locator(`.session-card[data-key="${KEY}"]`));
      await page.locator('#header-model').click();
      await page.locator(`#tuning-popover .nz-tuning-opt[data-value="${value}"]`).click();
      await expect(page.locator('#tuning-popover')).toHaveCount(0);
    };

    await pick({ tuning_model: 'claude-sonnet-5-5[1m]' }, '');
    await expect.poll(() => asked).toEqual([expect.stringContaining('切换模型将中断当前回合')]);
    await pick({ tuning_effort: 'high' }, 'claude-opus-5-5[1m]');
    await expect.poll(() => asked.length).toBe(2);
    expect(own.overrideCalls).toHaveLength(0);

    accept = true;
    await pick({ tuning_model: 'claude-sonnet-5-5[1m]' }, '');
    await expect.poll(() => own.overrideCalls).toEqual([{ key: KEY, model: '' }]);
    expect(asked).toHaveLength(3);

    // No restart: nothing to clear, a switch over the live CLI, no turn.
    await pick({}, '');
    await expect.poll(() => own.overrideCalls.length).toBe(2);
    await pick({}, 'claude-opus-5-5[1m]');
    await expect.poll(() => own.overrideCalls.length).toBe(3);
    await pick({ tuning_model: 'claude-sonnet-5-5[1m]', state: 'ready' }, '');
    await expect.poll(() => own.overrideCalls.length).toBe(4);
    expect(asked).toHaveLength(3);
  } finally {
    await new Promise(r => own.server.close(r));
  }
});
