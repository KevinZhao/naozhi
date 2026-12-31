// sidebar_project.js — the sidebar's project sections: headers, favorites,
// collapse state, git remote and the project settings modal.
// Layering: never import dashboard.js back. session_list.js imports this
// module, so the session_list functions it calls are shell slots.
import { NZ_CONTRACT } from './contract.js';
import { serverInfo, sessionList } from './state.js';
import { esc, escAttr, fetchJSON, showToast, trapFocus } from './nz_util.js';
import { ICONS } from './icons.js';
import { projectDisplayLabel, projectDisplayPrefix } from './session_ident.js';
import { showAPIError, showNetworkError } from './utilities.js';
import { accessProfileChipInfo, autoBackendLabel, fetchAccessProfiles, fetchCLIBackends, renderAccessProfilePicker, renderBackendPicker } from './backend_catalog.js';
import { shell } from './shell.js';

// --- Project section header (favorite + github icons) ---

// The star glyph is identical in both states — CSS class `star-on` + `fill:currentColor`
// controls the visual fill. A single constant avoids the misleading dead ternary
// that previously implied a per-state SVG difference.
const STAR_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><polygon points="12,2 15.09,8.26 22,9.27 17,14.14 18.18,21.02 12,17.77 5.82,21.02 7,14.14 2,9.27 8.91,8.26"/></svg>';
const GITHUB_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M9 19c-5 1.5-5-2.5-7-3m14 6v-3.87a3.37 3.37 0 0 0-.94-2.61c3.14-.35 6.44-1.54 6.44-7A5.44 5.44 0 0 0 20 4.77 5.07 5.07 0 0 0 19.91 1S18.73.65 16 2.48a13.38 13.38 0 0 0-7 0C6.27.65 5.09 1 5.09 1A5.07 5.07 0 0 0 5 4.77a5.44 5.44 0 0 0-1.5 3.78c0 5.42 3.3 6.61 6.44 7A3.37 3.37 0 0 0 9 18.13V22"/></svg>';
// Chevron: points down when expanded (`▾`-like), rotated 90deg via CSS
// when collapsed so the same glyph serves both states.
const CHEVRON_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><polyline points="6 9 12 15 18 9"/></svg>';

// sectionHeaderFallbackHtml renders the minimal header for ad-hoc workspace
// groups (p.fallback === true). The group's "project name" is just the
// workspace basename — it is NOT a registered ProjectManager project — so
// favorite / GitHub / + buttons have no stable semantics and are omitted.
// Split out of sectionHeaderHtml to preserve the R110-P2 invariant that
// sectionHeaderHtml has a single unconditional `return '<div...` with
// `newBtn` concatenated directly (locked by static_ux_contract_test).
function sectionHeaderFallbackHtml(p) {
  const node = p.node || 'local';
  const workspace = p.workspace || '';
  // Collapse key matches the group key used in shell.renderSidebar (node:name:ws)
  // so two folders with the same basename each own their own fold state.
  const ck = node + ':' + p.name + ':' + workspace;
  const collapsed = sessionList.collapsedProjects.has(ck);
  const count = typeof p._sessionCount === 'number' ? p._sessionCount : 0;
  const cCls = collapsed ? 'sh-btn sh-collapse collapsed' : 'sh-btn sh-collapse';
  const cTitle = collapsed ? '展开' : '收起';
  const collapseBtn = '<button type="button" class="' + cCls + '" data-action="project-collapse" data-key="' + escAttr(ck) + '" title="' + cTitle + ' ' + escAttr(p.name) + '" aria-label="' + cTitle + ' ' + escAttr(p.name) + '" aria-expanded="' + (collapsed ? 'false' : 'true') + '">' + CHEVRON_SVG + '</button>';
  const countBadge = collapsed && count > 0 ? '<span class="sh-count">' + count + '</span>' : '';
  const nameTitle = workspace ? escAttr(p.name + ' — ' + workspace) : escAttr(p.name);
  const collapsedCls = collapsed ? ' is-collapsed' : '';
  return '<div class="section-header section-header-fallback' + collapsedCls + '" role="group" aria-label="' + escAttr(p.name) + '">' +
    collapseBtn +
    '<span class="sh-name" title="' + nameTitle + '">' + esc(p.name) + '</span>' +
    countBadge +
    '</div>';
}

function sectionHeaderHtml(p) {
  const node = p.node || 'local';
  const fav = !!p.favorite;
  const starCls = fav ? 'sh-btn star-on' : 'sh-btn';
  const starTitle = fav ? '取消收藏' : '收藏';
  const ck = node + ':' + p.name;
  const collapsed = sessionList.collapsedProjects.has(ck);
  const count = typeof p._sessionCount === 'number' ? p._sessionCount : 0;
  const cCls = collapsed ? 'sh-btn sh-collapse collapsed' : 'sh-btn sh-collapse';
  const cTitle = collapsed ? '展开' : '收起';
  const collapseBtn = '<button type="button" class="' + cCls + '" data-action="project-collapse" data-key="' + escAttr(ck) + '" title="' + cTitle + ' ' + escAttr(p.name) + '" aria-label="' + cTitle + ' ' + escAttr(p.name) + '" aria-expanded="' + (collapsed ? 'false' : 'true') + '">' + CHEVRON_SVG + '</button>';
  const countBadge = collapsed && count > 0 ? '<span class="sh-count">' + count + '</span>' : '';

  // No longer pass `data-fav` — the handler derives current state from the
  // authoritative `sessionList.projectsData` at click time, avoiding a stale DOM attribute
  // that could cause a fast second click (before re-render) to send a
  // redundant or wrong-polarity toggle.
  const starBtn = '<button type="button" class="' + starCls + '" data-action="project-favorite" data-name="' + escAttr(p.name) + '" data-node="' + escAttr(node) + '" title="' + starTitle + '" aria-label="' + starTitle + ' ' + escAttr(p.name) + '">' + STAR_SVG + '</button>';

  // Project settings gear (RFC project-access-profile §8.1). Opens the
  // right-side settings drawer for this project. Remote projects are edited on
  // their own node's dashboard, so the gear is local-only (the PUT
  // /api/projects/config remote proxy exists but the drawer's live pickers read
  // the LOCAL backend/access-profile registries).
  let gearBtn = '';
  if (node === 'local') {
    gearBtn = '<button type="button" class="sh-btn" data-action="project-settings" data-name="' + escAttr(p.name) + '" title="项目设置：' + escAttr(p.name) + '" aria-label="项目设置 ' + escAttr(p.name) + '">' + ICONS.gear + '</button>';
  }

  let ghBtn = '';
  if (p.github) {
    const url = p.git_remote_url || '';
    // R110-P2 tooltip clarity: the old "GitHub: <url>" left the CTA implicit
    // — click-to-open was only discoverable by trial. Lead with the verb
    // "在 GitHub 打开仓库" so the affordance is explicit; append the URL so
    // operators can still eyeball the remote for the common case where
    // they're verifying the repo match before clicking.
    ghBtn = '<button type="button" class="sh-btn github-on" data-action="project-github" data-url="' + escAttr(url) + '" title="在 GitHub 打开仓库：' + escAttr(url) + '" aria-label="在 GitHub 打开仓库 ' + escAttr(p.name) + '">' + GITHUB_SVG + '</button>';
  }

  const collapsedCls = collapsed ? ' is-collapsed' : '';
  // R110-P2 / #448: prefix the display name with the configured emoji
  // (if any) and use display_name when set; aria-label / title still
  // carry p.name so screen-readers + tooltips disambiguate when the
  // dirname differs from the human-friendly label.
  const emojiPrefix = projectDisplayPrefix(p);
  const displayName = projectDisplayLabel(p);
  const labelTitle = (displayName && displayName !== p.name)
    ? p.name + ' — ' + displayName
    : p.name;
  return '<div class="section-header' + collapsedCls + '" role="group" aria-label="' + escAttr(labelTitle) + '">' +
    collapseBtn + starBtn +
    '<span class="sh-name" title="' + escAttr(labelTitle) + '">' +
      (emojiPrefix ? esc(emojiPrefix) : '') + esc(displayName) +
    '</span>' +
    countBadge +
    ghBtn +
    gearBtn +
    '</div>';
}

// NODE_GROUP_PREFIX keys a node group's fold in collapsedProjects, apart
// from the projects' "<node>:<name>" keys.
export const NODE_GROUP_PREFIX = '@node:';

const NODE_STATE_TEXT = { offline: '离线', error: '出错', disconnected: '离线', connecting: '连接中', unreachable: '连不上' };

// nodeHeaderHtml is a node group's header in a multi-node list
// (docs/rfc/remote-planner.md §5): the fold, the node's name, its link when
// not up, a Planner tag on the node it runs on, and its sessions' count.
export function nodeHeaderHtml(node, count, planner) {
  const ck = NODE_GROUP_PREFIX + node;
  const collapsed = sessionList.collapsedProjects.has(ck);
  const nd = sessionList.nodesData[node] || {};
  const local = node === 'local';
  const name = local ? '本机' + (nd.display_name && nd.display_name !== 'Local' ? ' · ' + nd.display_name : '') : (nd.display_name || node);
  const state = local ? '' : NODE_STATE_TEXT[nd.status || 'offline'] || '';
  const cTitle = (collapsed ? '展开' : '收起') + ' ' + name;
  return '<div class="section-header node-header' + (collapsed ? ' is-collapsed' : '') + (state ? ' node-down' : '') + '" role="group" aria-label="' + escAttr(name) + '" data-node="' + escAttr(node) + '">' +
    '<button type="button" class="sh-btn sh-collapse' + (collapsed ? ' collapsed' : '') + '" data-action="project-collapse" data-key="' + escAttr(ck) + '" title="' + escAttr(cTitle) + '" aria-label="' + escAttr(cTitle) + '" aria-expanded="' + (collapsed ? 'false' : 'true') + '">' + CHEVRON_SVG + '</button>' +
    '<span class="sh-name" title="' + escAttr(local ? name : name + '（' + node + '）') + '">' + esc(name) + '</span>' +
    (planner ? '<span class="node-tag">Planner</span>' : '') +
    (state ? '<span class="node-state">' + esc(state) + '</span>' : '') +
    '<span class="sh-count">' + count + '</span>' +
    '</div>';
}

// SIDEBAR_PROJECT_ACTIONS maps the `data-action` token on a project-header
// control to the handler it invokes, reading arguments from the button's
// own dataset. This is the data-action dispatch idiom already used by the
// cron menu (CRON_MENU_ACTIONS / handleCronMenuClick) — it lets the section
// header buttons drop their inline click attributes, shrinking the
// script-src 'unsafe-inline' surface without changing
// behaviour. Keys must match the data-action values emitted in
// sectionHeaderHtml / sectionHeaderFallbackHtml.
// #1980 PR-2: the project-header buttons' scoped #session-list delegation
// (SIDEBAR_PROJECT_ACTIONS / initSidebarProjectActions) merged into the
// global nz.actions registry at the tail of this file — closest() single
// dispatch subsumes the old stopPropagation, and the capture-phase
// long-press swallow from initSwipeDelete still runs first (capture).

// toggleProjectCollapsed flips a project section's fold state, persists
// it, and re-renders from the last sidebar payload (no network round-trip).
// Key format: "<node>:<name>" matching the grouping key in shell.renderSidebar.
function toggleProjectCollapsed(key) {
  if (!key) return;
  if (sessionList.collapsedProjects.has(key)) sessionList.collapsedProjects.delete(key);
  else sessionList.collapsedProjects.add(key);
  try {
    localStorage.setItem('nz_collapsedProjects', JSON.stringify([...sessionList.collapsedProjects]));
  } catch (_) {}
  if (sessionList.lastSidebarData) {
    shell.renderSidebar(sessionList.lastSidebarData);
  } else {
    shell.debouncedFetchSessions();
  }
}

// _favPending is, per (node, name), the favorite flag the star shows ahead
// of the server: {value, busy, timer}. A sessions poll answering from before
// the change would flip it back, so withPendingFavorites lays value over
// every polled project list. While busy a POST is out; after it, the entry
// stays until a poll echoes value or FAV_ECHO_MS passes, because a remote
// node's projects reach /api/sessions through the node cache, which picks the
// change up only on its next tick.
const _favPending = new Map();
const FAV_ECHO_MS = 30000;

// withPendingFavorites overrides, in place, the favorite flag of the
// projects whose change the server has not shown yet, and answers the list.
export function withPendingFavorites(projects) {
  if (_favPending.size === 0 || !Array.isArray(projects)) return projects;
  for (const p of projects) {
    const key = (p.node || 'local') + ':' + p.name;
    const e = _favPending.get(key);
    if (!e) continue;
    if (!e.busy && !!p.favorite === e.value) {
      clearTimeout(e.timer);
      _favPending.delete(key);
      continue;
    }
    p.favorite = e.value;
  }
  return projects;
}

// setFavoriteLocal sets the flag on the cached project lists and repaints
// the sidebar from the cached payload: favorites sort first, and an empty
// favorite group shows or leaves at once. projectsData and the payload's
// stats.projects are normally one array; both are set in case they are not,
// since renderSidebar takes projectsData from the payload.
function setFavoriteLocal(name, nodeID, value) {
  const lists = [sessionList.projectsData, sessionList.lastSidebarData && sessionList.lastSidebarData.stats && sessionList.lastSidebarData.stats.projects];
  for (const list of lists) {
    if (!Array.isArray(list)) continue;
    for (const p of list) if (p.name === name && (p.node || 'local') === nodeID) p.favorite = value;
  }
  if (sessionList.lastSidebarData) shell.renderSidebar(sessionList.lastSidebarData);
}

// postFavorite asks the server for value; it throws as fetchJSON does.
function postFavorite(name, node, value) {
  const qs = 'name=' + encodeURIComponent(name) + '&favorite=' + (value ? 'true' : 'false') +
    (node && node !== 'local' ? '&node=' + encodeURIComponent(node) : '');
  return fetchJSON(NZ_CONTRACT.API.projects_favorite + '?' + qs, { timeoutMs: 10000, method: 'POST', headers: {} });
}

async function toggleFavorite(name, node) {
  const nodeID = node || 'local';
  const key = nodeID + ':' + name;
  // Derive current state from the source of truth (sessionList.projectsData), not the
  // button's data-fav attribute which may not have been re-rendered yet.
  const proj = sessionList.projectsData.find(x => x.name === name && (x.node || 'local') === nodeID);
  if (!proj) return;
  const cur = _favPending.get(key);
  if (cur && cur.busy) {
    // A click while the POST is out changes where it should end: the star
    // follows now, the loop below sends it once that POST settles.
    cur.value = !cur.value;
    setFavoriteLocal(name, nodeID, cur.value);
    return;
  }
  if (cur) clearTimeout(cur.timer);
  let saved = !!proj.favorite;
  const entry = { value: !saved, busy: true, timer: 0 };
  _favPending.set(key, entry);
  setFavoriteLocal(name, nodeID, entry.value);
  // One POST at a time, the last click winning: two out at once could land
  // in either order.
  while (entry.value !== saved) {
    const want = entry.value;
    try {
      await postFavorite(name, node, want);
    } catch (err) {
      _favPending.delete(key);
      // Back to what the server last took.
      setFavoriteLocal(name, nodeID, saved);
      if (err && err.status) {
        showAPIError(want ? '收藏项目' : '取消收藏', err.status, '');
      } else {
        showNetworkError(want ? '收藏项目' : '取消收藏', err);
      }
      // The server may have taken it after all (a timeout): the next poll says.
      shell.fetchSessions();
      return;
    }
    saved = want;
  }
  entry.busy = false;
  entry.timer = setTimeout(() => { if (_favPending.get(key) === entry) _favPending.delete(key); }, FAV_ECHO_MS);
  showToast(saved ? '已收藏 ' + name : '已取消收藏 ' + name, 'success');
  shell.fetchSessions();
}

// openProjectSettings opens the per-project settings modal (RFC
// project-access-profile §8.1): GET /api/projects/config fills the display
// name / emoji / access profile / backend / planner fields, the pickers built
// from the new-session registries (backend 自动 = inherit, saved as ""), and
// 保存 PUTs them back. Local projects only (see gear-button gating).
async function openProjectSettings(name) {
  if (!name) return;
  // Config + the two picker registries in parallel. Only a config failure is
  // fatal; a registry failure hides its picker (as in the new-session modal).
  let cfg;
  try {
    const headers = {};
    const [c] = await Promise.all([
      fetchJSON(NZ_CONTRACT.API.projects_config + '?name=' + encodeURIComponent(name), { timeoutMs: 10000, headers, credentials: 'same-origin' }),
      fetchCLIBackends(),
      fetchAccessProfiles(),
    ]);
    cfg = c || {};
  } catch (err) {
    if (err && err.status) showAPIError('加载项目设置', err.status, '');
    else showNetworkError('加载项目设置', err);
    return;
  }

  const accessProfilePicker = renderAccessProfilePicker(serverInfo.accessProfiles, { selectId: 'ps-access-profile', selectedId: cfg.access_profile || '' });
  const backendPicker = renderBackendPicker(serverInfo.cliBackends, { selectId: 'ps-backend', selectedId: cfg.backend || '' });

  const overlay = document.createElement('div');
  overlay.className = 'modal-overlay';
  overlay.innerHTML =
    '<div class="modal" role="dialog" aria-modal="true" aria-label="项目设置：' + escAttr(name) + '">' +
      '<h3>项目设置 · ' + esc(name) + '</h3>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="ps-display-name">显示名称</label>' +
        '<input id="ps-display-name" class="nz-picker-select" maxlength="200" value="' + escAttr(cfg.display_name || '') + '" placeholder="' + escAttr(name) + '">' +
      '</div>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="ps-emoji">Emoji</label>' +
        '<input id="ps-emoji" class="nz-picker-select" maxlength="16" value="' + escAttr(cfg.emoji || '') + '" placeholder="🗂">' +
      '</div>' +
      accessProfilePicker +
      '<div class="nz-field-tight"><button type="button" class="linklike nz-link-btn" data-action="ps-new-profile">+ 新建访问档…</button></div>' +
      backendPicker +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="ps-planner-model">Planner model（留空则继承）</label>' +
        '<input id="ps-planner-model" class="nz-picker-select" maxlength="256" value="' + escAttr(cfg.planner_model || '') + '" placeholder="' + escAttr(accessProfileDefaultModel(cfg.access_profile) || '（继承默认）') + '">' +
      '</div>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="ps-planner-prompt">Planner prompt（可选，单行）</label>' +
        '<textarea id="ps-planner-prompt" rows="3" class="nz-picker-textarea" maxlength="8192" placeholder="附加系统提示…">' + esc(cfg.planner_prompt || '') + '</textarea>' +
      '</div>' +
      '<div id="ps-preview" class="nz-note-box"></div>' +
      '<div id="ps-error" class="nz-form-error"></div>' +
      '<div class="modal-btns">' +
        '<button type="button" data-action="modal-close">取消</button>' +
        '<button type="button" class="primary" data-action="ps-save" data-name="' + escAttr(name) + '">保存</button>' +
      '</div>' +
    '</div>';
  document.body.appendChild(overlay);
  trapFocus(overlay);

  // Live "effective link" preview (profile → resolved model; non-sensitive
  // only, §8.1 联动预览 / §8.4), and the backend 自动 label for that profile.
  const updatePreview = () => {
    const apEl = document.getElementById('ps-access-profile');
    const apID = apEl ? apEl.value : (cfg.access_profile || '');
    const pmEl = document.getElementById('ps-planner-model');
    const model = (pmEl && pmEl.value.trim()) || accessProfileDefaultModel(apID) || '（继承默认）';
    const info = accessProfileChipInfo(apID);
    const label = info ? info.label : '全局默认';
    const box = document.getElementById('ps-preview');
    if (box) box.textContent = '生效链路：' + label + ' → ' + model;
    const auto = document.querySelector('#ps-backend option[value=""]');
    if (auto) auto.textContent = autoBackendLabel(serverInfo.cliBackends, apID);
  };
  const apSel = document.getElementById('ps-access-profile');
  if (apSel) apSel.addEventListener('change', updatePreview);
  const pmInput = document.getElementById('ps-planner-model');
  if (pmInput) pmInput.addEventListener('input', updatePreview);
  updatePreview();

  const saveBtn = overlay.querySelector('[data-action="ps-save"]');
  if (saveBtn) saveBtn.addEventListener('click', () => saveProjectSettings(name, cfg, overlay));

  // "+ 新建访问档" opens the create form; on success it refreshes the registry
  // and re-selects the new profile in this drawer's picker.
  const newBtn = overlay.querySelector('[data-action="ps-new-profile"]');
  if (newBtn) newBtn.addEventListener('click', () => {
    openCreateAccessProfile((newID) => {
      const sel = document.getElementById('ps-access-profile');
      if (sel) {
        // The picker was rendered before the new profile existed; add + select
        // it so the drawer immediately reflects the creation without a reopen.
        if (![...sel.options].some(o => o.value === newID)) {
          const opt = document.createElement('option');
          opt.value = newID;
          opt.textContent = accessProfileChipInfo(newID)?.label || newID;
          sel.appendChild(opt);
        }
        sel.value = newID;
        updatePreview();
      }
    });
  });
}

// ACCESS_PROFILE_TEMPLATES pre-fill the create form for the two common cases so
// the operator doesn't have to know env-var names (RFC P1-d). Values are the
// literal overlay keys the server accepts; the token goes to a *_FILE.
const ACCESS_PROFILE_TEMPLATES = {
  '1p': {
    label: '个人 Anthropic（1P 直连）',
    display_name: '个人 Anthropic',
    // Reference a design token rather than an inline hex literal (RNEW-UX-015
    // ratchet). The operator can edit the colour later by hand-editing config.
    chip_color: 'var(--nz-accent)',
    env: { CLAUDE_CODE_USE_BEDROCK: '0', ANTHROPIC_BASE_URL: 'https://api.anthropic.com' },
    token_env_key: 'ANTHROPIC_AUTH_TOKEN_FILE',
    token_hint: '粘贴 1P Anthropic 的 auth token（写入 0600 文件，不进 config）',
    default_model: 'claude-fable-5',
  },
  'bedrock': {
    label: '公司 Bedrock（经本机 proxy）',
    display_name: '公司 Bedrock',
    chip_color: 'var(--nz-purple)',
    env: { CLAUDE_CODE_USE_BEDROCK: '1', CLAUDE_CODE_SKIP_BEDROCK_AUTH: '1', ANTHROPIC_BEDROCK_BASE_URL: 'http://127.0.0.1:8889', AWS_REGION: 'us-west-2' },
    token_env_key: '',
    token_hint: '',
    default_model: 'claude-opus-4-8',
  },
  // Bedrock on the operator's own AWS profile (an Isengard account through
  // ada's credential_process, SSO, ...): the server binds the sessions'
  // awsCredentialExport to the named profile; only the name leaves the form.
  'aws-profile': {
    label: 'Isengard / 自定义 AWS profile（Bedrock）',
    display_name: 'Isengard',
    chip_color: 'var(--nz-amber)',
    env: { CLAUDE_CODE_USE_BEDROCK: '1', CLAUDE_CODE_SKIP_BEDROCK_AUTH: '0' },
    aws_profile: true,
    region: 'us-west-2',
    token_env_key: '',
    token_hint: '',
    default_model: '',
  },
};

// openCreateAccessProfile renders the guided create-profile form (RFC P1-d).
// A template pre-fills env keys + colour so the operator only supplies an id,
// a display name, and (for 1P) a token. On submit it POSTs /api/access-profiles;
// on success it refreshes the cached registry and calls onCreated(id). The
// token textarea value is sent once and never read back (write-only secret).
function openCreateAccessProfile(onCreated) {
  const tplOptions = Object.keys(ACCESS_PROFILE_TEMPLATES)
    .map(k => '<option value="' + escAttr(k) + '">' + esc(ACCESS_PROFILE_TEMPLATES[k].label) + '</option>').join('');
  const overlay = document.createElement('div');
  overlay.className = 'modal-overlay';
  overlay.innerHTML =
    '<div class="modal" role="dialog" aria-modal="true" aria-label="新建访问档">' +
      '<h3>新建访问档</h3>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="cap-template">模板</label>' +
        '<span class="picker-select-wrap"><select id="cap-template" class="nz-picker-select nz-picker-select-only">' + tplOptions + '</select></span>' +
      '</div>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="cap-id">档 ID（英数字 . _ -，唯一）</label>' +
        '<input id="cap-id" class="nz-picker-select" maxlength="64" placeholder="1p-fable">' +
      '</div>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="cap-display">显示名称</label>' +
        '<input id="cap-display" class="nz-picker-select" maxlength="200">' +
      '</div>' +
      '<div class="nz-field">' +
        '<label class="nz-field-label" for="cap-model">默认 model（可选）</label>' +
        '<input id="cap-model" class="nz-picker-select" maxlength="256">' +
      '</div>' +
      '<div id="cap-aws-wrap">' +
        '<div class="nz-field">' +
          '<label class="nz-field-label" for="cap-aws-profile">AWS profile（~/.aws/config 里的名字）</label>' +
          '<input id="cap-aws-profile" class="nz-picker-select" maxlength="64" placeholder="my-isengard" autocomplete="off">' +
          '<div class="nz-hint-sm">如 [profile my-isengard] 配 credential_process = ada credentials print --account=… --role=… --provider=isengard；会话的 Bedrock 凭证只从这里取</div>' +
        '</div>' +
        '<div class="nz-field">' +
          '<label class="nz-field-label" for="cap-aws-region">AWS region</label>' +
          '<input id="cap-aws-region" class="nz-picker-select" maxlength="32" placeholder="us-west-2" autocomplete="off">' +
        '</div>' +
      '</div>' +
      '<div id="cap-token-wrap" class="nz-field">' +
        '<label class="nz-field-label" for="cap-token">Token（写入 0600 文件，仅此一次可见）</label>' +
        '<textarea id="cap-token" rows="2" class="nz-picker-textarea" placeholder="" autocomplete="off"></textarea>' +
        '<div id="cap-token-hint" class="nz-hint-sm"></div>' +
      '</div>' +
      '<div id="cap-error" class="nz-form-error"></div>' +
      '<div class="modal-btns">' +
        '<button type="button" data-action="modal-close">取消</button>' +
        '<button type="button" class="primary" data-action="cap-create">创建</button>' +
      '</div>' +
    '</div>';
  document.body.appendChild(overlay);
  trapFocus(overlay);

  const tplSel = overlay.querySelector('#cap-template');
  const applyTemplate = () => {
    const tpl = ACCESS_PROFILE_TEMPLATES[tplSel.value];
    if (!tpl) return;
    const dEl = overlay.querySelector('#cap-display');
    if (dEl && !dEl.value) dEl.value = tpl.display_name || '';
    const mEl = overlay.querySelector('#cap-model');
    if (mEl && !mEl.value) mEl.value = tpl.default_model || '';
    // Token field only relevant when the template references a *_FILE key.
    const wrap = overlay.querySelector('#cap-token-wrap');
    const hint = overlay.querySelector('#cap-token-hint');
    if (wrap) wrap.style.display = tpl.token_env_key ? '' : 'none';
    if (hint) hint.textContent = tpl.token_hint || '';
    const awsWrap = overlay.querySelector('#cap-aws-wrap');
    if (awsWrap) awsWrap.style.display = tpl.aws_profile ? '' : 'none';
    const rEl = overlay.querySelector('#cap-aws-region');
    if (rEl && !rEl.value) rEl.value = tpl.region || '';
  };
  tplSel.addEventListener('change', applyTemplate);
  applyTemplate();


  overlay.querySelector('[data-action="cap-create"]').addEventListener('click', async () => {
    const tpl = ACCESS_PROFILE_TEMPLATES[tplSel.value] || {};
    const id = (overlay.querySelector('#cap-id').value || '').trim();
    const errBox = overlay.querySelector('#cap-error');
    const showErr = (m) => { if (errBox) { errBox.textContent = m; errBox.style.display = 'block'; } };
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(id)) {
      showErr('档 ID 无效（英数字 . _ -，1-64 位，不能以 - 开头）');
      return;
    }
    const body = {
      id: id,
      display_name: (overlay.querySelector('#cap-display').value || '').trim(),
      chip_color: tpl.chip_color || '',
      default_model: (overlay.querySelector('#cap-model').value || '').trim(),
      env: Object.assign({}, tpl.env || {}),
    };
    if (tpl.aws_profile) {
      const prof = (overlay.querySelector('#cap-aws-profile').value || '').trim();
      if (!/^[A-Za-z0-9_-]{1,64}$/.test(prof)) {
        showErr('AWS profile 名无效（英数字 _ -，1-64 位）');
        return;
      }
      body.aws_profile = prof;
      const region = (overlay.querySelector('#cap-aws-region').value || '').trim();
      if (region) body.env.AWS_REGION = region;
    }
    if (tpl.token_env_key) {
      const tok = (overlay.querySelector('#cap-token').value || '').trim();
      if (!tok) { showErr('该模板需要 token'); return; }
      body.token_env_key = tpl.token_env_key;
      body.token_content = tok;
    }
    try {
      const headers = { 'Content-Type': 'application/json' };
      await fetchJSON(NZ_CONTRACT.API.access_profiles, {
        timeoutMs: 10000, method: 'POST', headers, credentials: 'same-origin',
        body: JSON.stringify(body),
      });
    } catch (err) {
      if (err && err.status === 409) showErr('该档 ID 已存在');
      else if (err && err.status === 400) showErr('配置无效：请检查各字段');
      else if (err && err.status) showAPIError('创建访问档', err.status, '');
      else showNetworkError('创建访问档', err);
      return;
    }
    overlay.remove();
    showToast('访问档已创建 · ' + id, 'success');
    // Force a registry refresh (bypass the 60s cache) so the new profile is
    // visible immediately to pickers/chips.
    serverInfo.accessProfilesFetchedAt = 0;
    await fetchAccessProfiles();
    if (typeof onCreated === 'function') onCreated(id);
  });
}

// accessProfileDefaultModel resolves a profile id to its default_model from the
// cached registry, or "" when unknown / global default. Used only for the
// planner-model placeholder + preview — never a value the form submits.
function accessProfileDefaultModel(profileID) {
  if (!profileID || !serverInfo.accessProfiles || !Array.isArray(serverInfo.accessProfiles.profiles)) return '';
  const e = serverInfo.accessProfiles.profiles.find(p => p && p.id === profileID);
  return (e && e.default_model) ? e.default_model : '';
}

// saveProjectSettings collects the settings-modal fields, merges them onto the
// loaded config (preserving fields the drawer doesn't edit — chat_bindings,
// git_sync, created_at, …), and PUTs. On success it refreshes the sidebar +
// the access-profile chip source; on validation failure it shows the server's
// generic reason inline.
async function saveProjectSettings(name, baseCfg, overlay) {
  const val = (id) => { const el = document.getElementById(id); return el ? el.value : undefined; };
  // Start from the loaded config so unedited fields (chat_bindings, git_sync,
  // memory_file, created_at) round-trip untouched.
  const cfg = Object.assign({}, baseCfg);
  cfg.display_name = (val('ps-display-name') || '').trim();
  cfg.emoji = (val('ps-emoji') || '').trim();
  // A picker is not drawn when its list failed to load or has nothing to pick
  // from; the saved value stays then.
  cfg.access_profile = val('ps-access-profile') ?? cfg.access_profile;
  cfg.backend = val('ps-backend') ?? cfg.backend;
  cfg.planner_model = (val('ps-planner-model') || '').trim();
  cfg.planner_prompt = (val('ps-planner-prompt') || '').trim();

  const errBox = overlay.querySelector('#ps-error');
  const showErr = (msg) => { if (errBox) { errBox.textContent = msg; errBox.style.display = 'block'; } };

  try {
    const headers = { 'Content-Type': 'application/json' };
    await fetchJSON(NZ_CONTRACT.API.projects_config + '?name=' + encodeURIComponent(name), {
      timeoutMs: 10000, method: 'PUT', headers, credentials: 'same-origin',
      body: JSON.stringify(cfg),
    });
  } catch (err) {
    if (err && err.status === 400) showErr('配置无效：请检查各字段（未知 backend / 访问档、超长 prompt 等）');
    else if (err && err.status) showAPIError('保存项目设置', err.status, '');
    else showNetworkError('保存项目设置', err);
    return;
  }
  overlay.remove();
  showToast('项目设置已保存 · ' + name, 'success');
  // Access-profile binding change affects the next session's chip; refresh both
  // the profile registry and the sidebar so chips repaint.
  shell.fetchSessions();
}

function showGitRemote(url) {
  if (!url) return;
  // Only open http(s)/git URLs; refuse ssh:// or git@host:user/repo remotes
  // because ssh URLs can include embedded credentials (user:pass@host) that
  // a toast would leak to anyone peering at the screen, and window.open on
  // ssh:// does nothing useful in a browser.
  //
  // R244-SEC-P3-4: explicit positive startsWith allowlist (lowercased) instead
  // of a /^(https?|git):\/\// regex so a future copy-paste cannot accidentally
  // drop the leading anchor and accept "javascript:foo http://" or similar
  // mixed-scheme strings. The lowercased prefix check matches scheme parsing
  // semantics (RFC 3986 §3.1: schemes are case-insensitive).
  const lower = String(url).toLowerCase();
  const allowed = ['https://', 'http://', 'git://'];
  let safe = false;
  for (const scheme of allowed) {
    if (lower.startsWith(scheme)) { safe = true; break; }
  }
  if (safe) {
    window.open(url, '_blank', 'noopener,noreferrer');
    return;
  }
  // Fallback: surface the URL but truncated to keep credentials embedded in
  // ssh URLs from being broadcast via the toast surface.
  const shown = url.length > 80 ? url.slice(0, 77) + '…' : url;
  showToast('GitHub remote: ' + shown);
}


export {
  openProjectSettings,
  sectionHeaderFallbackHtml,
  sectionHeaderHtml,
  showGitRemote,
  toggleFavorite,
  toggleProjectCollapsed,
};
