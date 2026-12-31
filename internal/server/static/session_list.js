// session_list.js — the sidebar's session list: the /api/sessions poll and its
// merge with pending (not yet sent) sessions, the cards and badges, the status
// bar, the node helpers, and the WS state, subscription and session_state frames.
import { NZ_CONTRACT } from './contract.js';
import { lsGet } from './platform.js';
import { sessionStream } from './session_stream.js';
import { WS_STATES, wsm } from './ws_manager.js';
import { perSession, selection, serverInfo, sessionList, timers, transcript } from './state.js';
import { NEEDS_YOU, backgroundTasksText, esc, escAttr, fetchJSON, nzBus, patchCardHealth, reconcileChildren, sessionDot, sessionExitChipHtml, sessionFailureText, sessionHealthState, sessionStateChipHtml, sessionTitleText } from './nz_util.js';
import { setHeaderEffortChip, setHeaderOverlayDriftChip, setHeaderPRChip, setHeaderSpawnDiagChip } from './session_header.js';
import { deselectNodeSession, reconcileSelectedNode } from './system_view.js';
import { turnState, updateSendButton } from './running_banner.js';
import { PENDING_LS_KEY, announce, formatAbsTime, persistPending, refreshSidebarTimes, renderRecentSessionsPanel, setActiveSessionCard, showAuthModal, sidebarHidden, storedPending, timeAgo } from './utilities.js';
import { scanDiscovered } from './discovery.js';
import { invalidateGitState } from './tuning.js';
import { NODE_GROUP_PREFIX, nodeHeaderHtml, sectionHeaderFallbackHtml, sectionHeaderHtml, withPendingFavorites } from './sidebar_project.js';
import { nodeRunsPlanner, plannerHost } from './planner_host.js';
import { custody, statusOf } from './custody.js';
import { accessProfileChipHtml, backendDisplayName, backendDisplayVersion } from './auth_modal.js';
import { _optimisticRunningTimers } from './send_message.js';
import { fetchEvents, showHistoryRetry } from './event_stream.js';
import { discoveredKey, getNodeDisplayName, isMultiNode, matchProject, nodeColor, projectDisplayLabel, sessionTypeTag, sid } from './session_ident.js';
import { pendingBackendID } from './features.js';
import { WORKFLOW_STATUS_DISPLAY } from './workflow_state.js';
import { ICONS } from './icons.js';
import { registerShell } from './shell.js';

// collectWorkspaceSessionIDs returns the Claude session UUIDs the sidebar
// already represents — each session_id plus its auto-chain prev_session_ids —
// so the history popover does not list a chain's links a second time. Empty
// strings are skipped in case the API ever returns nulls in prev_session_ids.
export function collectWorkspaceSessionIDs(sessions) {
  const ids = new Set();
  for (const s of sessions || []) {
    if (s && s.session_id) ids.add(s.session_id);
    const prev = s && s.prev_session_ids;
    if (Array.isArray(prev)) {
      for (const p of prev) {
        if (p) ids.add(p);
      }
    }
  }
  return ids;
}

// restorePending rehydrates the in-memory pending maps from localStorage at
// boot, BEFORE the first fetchSessions/send. Idempotent via _pendingRestored
// (multiple DOMContentLoaded listeners exist). Every entry is shape-validated:
// a hand-edited blob cannot inject a non-string key or a non-absolute ws path
// (defense in depth — the server still re-validates the workspace on send).
export function restorePending() {
  if (selection.pendingRestored) return;
  selection.pendingRestored = true;
  const saved = lsGet(PENDING_LS_KEY, {});
  if (!saved || typeof saved !== 'object') return;
  for (const [k, v] of Object.entries(saved)) {
    if (typeof k !== 'string' || !k) continue;
    storedPending.add(k); // a rejected one too: the next write drops it
    if (!v || typeof v !== 'object' || typeof v.ws !== 'string' || !v.ws) continue;
    if (v.ws[0] !== '/' && v.ws[0] !== '~') continue; // reject relative / junk
    perSession.workspaces[k] = v.ws;
    if (v.node && v.node !== 'local') perSession.nodes[k] = v.node;
    if (v.backend) perSession.backends[k] = v.backend;
    if (typeof v.access_profile === 'string' && v.access_profile) perSession.accessProfiles[k] = v.access_profile;
  }
}

// fetchSessionsPayload GETs /api/sessions: {data, validator}, NOT_MODIFIED on a
// 304 (the body last handled, uptime aside), or null for a failed poll the
// caller reports as false (an auth failure, after prompting for a token, or an
// HTTP error); a network error throws. If-None-Match goes out only while
// lastVersion > 0 (the sites that need a repaint zero it) and, for a body the
// sidebar has not painted, only over a live socket. A header rebuild, which
// paints the chips from cache, drops the validator (setHeaderEffortChip).
const NOT_MODIFIED = 'not-modified';
async function fetchSessionsPayload() {
  const headers = {};
  const v = sessionList.lastETag;
  if (v && sessionList.lastVersion > 0 && (!v.unpainted || wsm.state === WS_STATES.CONNECTED)) headers['If-None-Match'] = v.etag;
  let etag = '';
  try {
    const data = (await fetchJSON(NZ_CONTRACT.API.sessions, { headers, timeoutMs: 8000, onResponse: r => { etag = r.headers.get('ETag') || ''; } }));
    return data && { data, validator: etag && { etag, unpainted: true } };
  } catch (err) {
    if (err.status === 304) return NOT_MODIFIED;
    // A background poll's prompt respects the auth modal's de-dupe + cooldown.
    if (err.status === 401 || err.status === 403) showAuthModal({ auto: true });
    if (err.status) return null;
    throw err;
  }
}

// sessionsUnchanged reports whether the poll carries nothing new, and
// otherwise records it as the last one seen. stats.version changes on session
// add/remove/rename/reset and a listed key's failed spawn; nodes have no
// version and compare as JSON. State flips (running↔ready, last_response)
// never advance it: over a live socket session_state covers them for this
// machine's sessions, but under WS-fallback polling REST is the only state
// source, so the short-circuit applies only while connected; idempotent
// renderSidebar runs every 5 s. Another node's session_state reaches only a
// page subscribed to that session, and its renames move no version here, so
// its rows' state and label are compared.
// Health verdicts (the status dot) arrive only by poll, so they are compared
// too, and so is the last reply: a turn the CLI started on its own (a
// background task's end) pushes no session_state.
let lastHealthSig = '';
function sessionsUnchanged(data, wsConnected) {
  const version = (data.stats && data.stats.version) || 0;
  const nodesHash = JSON.stringify(data.nodes || {});
  const remoteState = s => s.node && s.node !== 'local' ? '\t' + s.state + '\t' + (s.death_reason || '') + '\t' + (s.user_label || '') : '';
  const healthSig = (data.sessions || []).map(s => s.key + remoteState(s) + '\t' + (s.health ? s.health.state + '\t' + s.health.since + '\t' + (s.health.background_since || '') + '\t' + (s.health.background_n || '') + '\t' + (s.health.background_tasks || []).join('|') + '\t' + (s.health.background_progress || '') : '') + '\t' + (s.last_response || '')).join('\n');
  if (wsConnected && version === sessionList.lastVersion && version > 0 && nodesHash === sessionList.lastNodesJSON && healthSig === lastHealthSig) return true;
  sessionList.lastVersion = version;
  sessionList.lastNodesJSON = nodesHash;
  lastHealthSig = healthSig;
  return false;
}

// syncHistory keeps historySessionsData on the list stats.history_tag names,
// fetched only when the tag moves; nothing waits on it. A fetch that fails, or
// lands on a tag other than the latest poll's (an older one resolving last),
// drops the sessions validator, so the next poll brings the tag back.
function syncHistory(tag) {
  sessionList.historyPollTag = tag;
  if (tag === sessionList.historyTag) return;
  const load = (tag ? fetchJSON(NZ_CONTRACT.API.sessions_history, { timeoutMs: 8000 }) : Promise.resolve(null));
  load.then(h => {
    sessionList.historySessionsData = (h && h.history_sessions) || [];
    sessionList.historyTag = (h && h.history_tag) || '';
    if (sessionList.historyTag !== sessionList.historyPollTag) sessionList.lastETag = null;
  }, () => { sessionList.lastETag = null; });
}

function applySessionsStats(data) {
  if (data.nodes) sessionList.nodesData = data.nodes;
  if (data.stats.default_workspace) serverInfo.defaultWorkspace = data.stats.default_workspace;
  // A star toggled but not yet confirmed keeps its new flag over the poll's.
  if (data.stats.projects) sessionList.projectsData = withPendingFavorites(data.stats.projects);
  if (data.stats.cli_name) serverInfo.defaultCLIName = data.stats.cli_name;
  if (data.stats.cli_version) serverInfo.defaultCLIVersion = data.stats.cli_version;
  // The Home panel's health strip reads uptime / watchdog / active-count off
  // the full stats object without a second fetch.
  serverInfo.lastStatsSnapshot = data.stats;
}

// NODE_ROW_LAG_MS bounds how old another node's row in the list may be: the
// gateway reads each node every 10 s, a read taking up to 5 s.
const NODE_ROW_LAG_MS = 16000;

// rowLagsPush says whether polled row s of another node may predate the last
// pushed state, which then stands. Only for the session this page streams, and
// a push of this subscription: none tells it how a turn ended while it was
// away. A lost push is healed by the first poll past the lag.
function rowLagsPush(s, n, sKey, cur) {
  const push = sessionList.statePushes.when.get(sKey);
  if (n === 'local' || !push || s.state === cur.state || !sessionStream.covers(s.key, n)) return false;
  // A queued message's turn follows a result so closely that a reverse node
  // may push no state between them: a row active since then is that turn's.
  if (push.resultTime && s.state === 'running' && s.last_active > push.resultTime) return false;
  return push.t >= sessionStream.since && Date.now() - push.t < NODE_ROW_LAG_MS;
}

// mergeBackendSessions folds the polled sessions into sessionsData, adds each
// key to backendKeys and returns the list the sidebar paints from. A key pushed
// since the poll went out (pushesBefore), or whose row may be older than the
// push (rowLagsPush), keeps its pushed state and death_reason;
// overriding a state zeroes lastVersion, as the snapshot may postdate a lost push.
function mergeBackendSessions(polled, backendKeys, pushesBefore, seq) {
  // A rename whose PATCH answered before this read went out: the read has it.
  for (const [k, m] of sessionList.pendingLabels) if (m.settled != null && seq > m.settled) sessionList.pendingLabels.delete(k);
  // A session the operator just dismissed stays out until its DELETE
  // resolves, or a lagging poll re-adds the card; a failed delete clears the
  // key and the session reappears on the next poll.
  const live = sessionList.optimisticDeleteKeys.size > 0
    ? polled.filter(s => !sessionList.optimisticDeleteKeys.has(sid(s.key, s.node || 'local')))
    : polled;
  return live.map(s => {
    const n = s.node || 'local';
    const sKey = sid(s.key, n);
    const cur = sessionList.sessionsData[sKey];
    if (cur && (sessionList.statePushes.at.get(sKey) > pushesBefore || rowLagsPush(s, n, sKey, cur))) {
      if (s.state !== cur.state) sessionList.lastVersion = 0;
      s = Object.assign({}, s, { state: cur.state, death_reason: cur.death_reason });
    }
    // Keep the optimistic 'running' flip while the REST snapshot lags the send,
    // or the banner hides until the push catches up. The returned copy keeps it
    // too, or a re-render from the cached payload (project collapse, sidebar
    // search) paints the card idle under a running banner.
    if (perSession.optimisticRunning[sKey] && s.state !== 'running') {
      s = Object.assign({}, s, { state: 'running' });
    }
    // A rename in flight or just answered: the snapshot may predate the PATCH.
    const label = sessionList.pendingLabels.get(sKey);
    if (label && s.user_label !== label.label) s = Object.assign({}, s, { user_label: label.label });
    // A new workspace (/cd, or the first snapshot after spawn resolved the
    // real cwd) can be another repo, another worktree or no repo at all.
    const prevWS = cur && cur.workspace;
    if (prevWS !== undefined && prevWS !== s.workspace) {
      invalidateGitState(s.key, n);
    }
    sessionList.sessionsData[sKey] = s;
    backendKeys.add(s.key);
    return s;
  });
}

// reconcilePending forgets the pending sessions the backend now lists, and the
// sentPicks and pendingTuning of sent ones, and persists once: the durable
// blob must drop them, or a reload re-injects a ghost card, and
// removePendingSession per key would re-serialize the whole blob once per key.
function reconcilePending(backendKeys) {
  let reconciledAny = false;
  for (const key of Object.keys(perSession.workspaces)) {
    if (!backendKeys.has(key)) continue;
    delete perSession.workspaces[key];
    delete perSession.nodes[key];
    delete perSession.backends[key];
    delete perSession.accessProfiles[key];
    reconciledAny = true;
  }
  // The first send removed workspaces[key]: the loop above never sees a sent key.
  for (const key of Object.keys(perSession.sentPicks)) if (backendKeys.has(key)) delete perSession.sentPicks[key];
  for (const key of Object.keys(perSession.pendingTuning)) if (backendKeys.has(key)) delete perSession.pendingTuning[key];
  if (reconciledAny) persistPending();
}

// appendPendingCards adds a card for each pending session the backend does
// not list yet. After reconcilePending no such key is left; the check keeps
// the backend copy the only card if the two calls are ever reordered.
function appendPendingCards(sessions, backendKeys) {
  for (const key of Object.keys(perSession.workspaces)) {
    if (!backendKeys.has(key)) sessions.push(pendingCardFor(key));
  }
}

// pendingCardFor is the sidebar row of a session this browser created but the
// backend does not list yet.
function pendingCardFor(key) {
  const parts = key.split(':');
  // The agent chip shows the palette pick off the key tail; a legacy
  // 3-segment key degrades to "general".
  const pendingAgent = parts.length >= 4 && parts[3] ? parts[3] : 'general';
  // The CLI brand (sidebar icon, chat header) follows the backend the first
  // message will spawn; a kiro session must not show the claude logomark.
  const pendingBackend = pendingBackendID(key);
  const pendingCLIName = backendDisplayName(pendingBackend) || serverInfo.defaultCLIName;
  // On the default backend the live version (from system/init, refreshed
  // every poll) beats the manifest, which is cached up to 60 s and would flash
  // the pre-upgrade version; another backend has no live source, and the
  // default's version would mislabel it.
  const isDefaultBackend = !pendingBackend || (serverInfo.cliBackends !== null && pendingBackend === serverInfo.cliBackends.default);
  const pendingCLIVersion = isDefaultBackend
    ? (serverInfo.defaultCLIVersion || backendDisplayVersion(pendingBackend))
    : (backendDisplayVersion(pendingBackend) || serverInfo.defaultCLIVersion);
  // Mirror the server's project/project_fallback shape, so an unregistered
  // workspace groups under its basename from the first paint.
  const pendingWS = perSession.workspaces[key];
  const pendingProject = matchProject(pendingWS);
  const pendingFallback = pendingProject ? '' : workspaceFallbackName(pendingWS);
  return {
    key: key,
    state: 'new',
    platform: parts[0] || 'dashboard',
    agent: pendingAgent,
    workspace: pendingWS,
    // "now" sorts the card to the bottom (oldest first) at once; 0 would sort
    // it to the top until the real session, stamped about the same, snaps it
    // down.
    created_at: Date.now(),
    last_active: 0,
    last_prompt: '',
    last_response: '',
    node: perSession.nodes[key] || 'local',
    project: pendingProject || pendingFallback,
    project_fallback: !!pendingFallback,
    backend: pendingBackend,
    access_profile: perSession.accessProfiles[key] || '',
    cli_name: pendingCLIName,
    cli_version: pendingCLIVersion,
  };
}

// onSessionsApplied registers fn(wsConnected) to run, in registration order,
// at the end of every poll that applied a new payload, after the sidebar
// repaint. dashboard.js hooks the main-state reconcile and the header's CLI
// label here, so this module does not import it back.
const sessionsAppliedHooks = [];
export function onSessionsApplied(fn) {
  sessionsAppliedHooks.push(fn);
}

export async function fetchSessions() {
  try {
    const pushesBefore = sessionList.statePushes.n;
    const seq = ++sessionList.fetchSeq;
    const got = await fetchSessionsPayload();
    if (got === NOT_MODIFIED) return;
    if (!got) { noteFirstLoadFailed(); return false; }
    let data = got.data;
    // The effort tier, spawn diagnosis and overlay drift change at turn
    // boundaries, which do not advance stats.version, and renderMainShell does
    // not run on turn completion: they repaint here, before the short-circuit.
    if (selection.key) setHeaderEffortChip(data.sessions);
    if (selection.key) setHeaderSpawnDiagChip(data.sessions);
    if (selection.key) setHeaderOverlayDriftChip(data.sessions);
    if (selection.key) setHeaderPRChip(data.sessions);
    const wsConnected = wsm.state === WS_STATES.CONNECTED;
    sessionList.lastETag = got.validator;
    syncHistory((data.stats && data.stats.history_tag) || '');
    if (sessionsUnchanged(data, wsConnected)) return;
    applySessionsStats(data);
    const backendKeys = new Set();
    const replied = repliedSince(data.sessions || []);
    data = Object.assign({}, data, { sessions: mergeBackendSessions(data.sessions || [], backendKeys, pushesBefore, seq) });
    replied.forEach(noteUnseenTurnEnd);
    reconcilePending(backendKeys);
    appendPendingCards(data.sessions, backendKeys);
    renderSidebar(data);
    // The sidebar search re-renders from this payload, not a fetch per key.
    sessionList.lastSidebarData = data;
    if (got.validator) got.validator.unpainted = false;
    // The 5 s poll outlives CONNECTED until the list has painted once.
    if (wsConnected && timers.sessionPoll) { clearInterval(timers.sessionPoll); timers.sessionPoll = null; }
    for (const fn of sessionsAppliedHooks) fn(wsConnected);
    return true;
  } catch (e) {
    console.error('fetchSessions:', e);
    noteFirstLoadFailed();
    return false;
  }
}

// noteFirstLoadFailed says so in place of the skeletons while the list has
// never painted; the 5 s poll keeps retrying (wsStateChanged leaves it armed).
function noteFirstLoadFailed() {
  if (sessionList.lastSidebarData) return;
  const el = document.getElementById('session-list');
  if (el && !el.querySelector('.sl-load-err')) el.innerHTML = '<div class="no-sessions sl-load-err" role="status">会话列表加载失败，重试中…</div>';
}

export function debouncedFetchSessions() {
  return new Promise(resolve => {
    timers.fetchDebounceResolvers.push(resolve);
    if (timers.fetchDebounce) clearTimeout(timers.fetchDebounce);
    timers.fetchDebounce = setTimeout(() => {
      timers.fetchDebounce = null;
      const resolvers = timers.fetchDebounceResolvers;
      timers.fetchDebounceResolvers = [];
      fetchSessions().then(() => resolvers.forEach(r => r()));
    }, 300);
  });
}

// sidebarRowKey is a sidebar row's reconcile identity: a card by its node and
// session key, a project header by its group key; other rows (the 未分组
// header, the empty-state CTA) match by position.
function sidebarRowKey(el) {
  if (el.classList.contains('session-card')) return 'c:' + (el.dataset.node || 'local') + '\n' + (el.dataset.key || '');
  if (el.classList.contains('sb-filter')) return 'f';
  if (el.classList.contains('section-header')) {
    const btn = el.querySelector('[data-action="project-collapse"]');
    if (btn) return 'h:' + btn.dataset.key;
  }
  return null;
}

export function renderSidebar(data) {
  const st = data.stats;
  updateStatusBar();
  if (st.default_workspace) serverInfo.defaultWorkspace = st.default_workspace;
  if (st.projects) sessionList.projectsData = st.projects;

  bgRowsSig = bgRowsSignature(data, Date.now());
  const list = document.getElementById('session-list');
  // Empty state: the "no sessions" text + the header `+` action.
  const items = buildSidebarItems(data);
  const dispatched = items.filter(isDispatched).length;
  const need = items.filter(needsYou).length;
  // A filter holds only while there is something to show; with no
  // dispatched session (or none waiting on you) left the list is the whole
  // list again. Both on keep the rows both keep.
  const onlyD = sessionList.onlyDispatched && dispatched > 0;
  const onlyN = sessionList.onlyNeedsYou && need > 0;
  const only = onlyD || onlyN;
  const shown = items.filter((s) => (!onlyD || isDispatched(s)) && (!onlyN || needsYou(s)));
  const rows = sidebarHtml(shown, only);
  const chips = filterHtml(dispatched, onlyD, need, onlyN);
  const html = rows ? chips + rows
    : only ? chips + '<div class="no-sessions">没有符合筛选的会话</div>'
      : '<div class="no-sessions">还没有会话<br><button type="button" class="no-sessions-cta" data-action="session-new">+ 开启你的第一个会话</button></div>';
  // On a phone a card names its backend and its access profile only when the
  // sessions differ in it (responsive.css), whichever of them are filtered in.
  // A profile is its node's own, and an unsent session's is not known yet.
  const managed = items.filter((s) => s.source !== 'terminal');
  const count = (rows, f) => new Set(rows.map(f)).size;
  const node = (s) => s.node || 'local';
  const profiled = managed.filter((s) => s.state !== 'new' || s.access_profile);
  list.classList.toggle('sl-mixed-backend', count(managed, (s) => s.cli_name || '') > 1);
  list.classList.toggle('sl-mixed-profile', count(profiled, (s) => node(s) + ' ' + (s.access_profile || '')) > count(profiled, node));
  // Keyed reconcile: only rows whose markup changed are replaced, so a poll
  // with nothing new touches no DOM, in-place patches (state dot, unread chip,
  // a removed card) compare as they stand, and kept nodes keep the scroll
  // position. The live time labels are first brought to html's instant, or a
  // rolled "30s ago" replaces an unchanged card and swallows a click on it.
  refreshSidebarTimes();
  if (reconcileChildren(list, html, sidebarRowKey) && selection.key) {
    // A replaced card drops the cached active-card ref; re-resolve it (O(1) switches).
    setActiveSessionCard(selection.key, selection.node);
  }

  // The Home panel's 最近会话 list mirrors every repaint.
  renderRecentSessionsPanel();
}

// buildSidebarItems is every row the sidebar lists: managed sessions and
// discovered terminal sessions from every connected node (each card carries
// a node badge), oldest first. It sorts in place the list it caches as
// allSessionsCache, whose order msg_nav walks. Cron stubs never reach it: the
// server filters them (cron-panel-consolidation RFC §4.2).
function buildSidebarItems(data) {
  const items = (data.sessions || []).filter(s => !sidebarHidden(sid(s.key, s.node || 'local'))).map(s => {
    if (!s.source) s.source = 'managed';
    return s;
  });
  sessionList.discoveredItems.forEach(d => {
    // A close in flight: the discovery poll may list it again meanwhile.
    if (sidebarHidden(sid(discoveredKey(d.pid, d.node), d.node || 'local'))) return;
    items.push({
      key: discoveredKey(d.pid, d.node),
      state: d.state || 'ready',
      cli_name: d.cli_name || 'cli',
      type_label: d.type_label || '',
      last_active: d.last_active || d.started_at,
      last_prompt: d.last_prompt || '',
      workspace: d.cwd,
      project: d.project || matchProject(d.cwd),
      node: d.node || 'local',
      source: 'terminal',
      _discovered: d,
    });
  });
  sessionList.allSessionsCache = items;
  // Stable order: a row never moves on activity or state change. created_at
  // is server-stamped (unix ms); a pre-feature payload falls back to
  // last_active.
  items.sort((a, b) => {
    const aC = a.created_at || a.last_active || 0;
    const bC = b.created_at || b.last_active || 0;
    if (aC !== bC) return aC - bC;
    return (a.key || '').localeCompare(b.key || '');
  });
  return items;
}

// isDispatched is a session the Planner dispatched (purpose task, §15.1).
const isDispatched = (s) => s.purpose === 'task';

// needsYou is a session whose state waits on you: 等你, 停滞, 失联, 失败.
const needsYou = (s) => NEEDS_YOU.has(sessionHealthState(s));

// filterChipHtml is one filter chip: n rows it would keep, on while it filters.
function filterChipHtml(action, label, offTitle, n, on) {
  return '<button type="button" class="sb-filter-chip' + (on ? ' on' : '') + '" data-action="' + action + '" aria-pressed="' + on + '" title="' + (on ? '显示全部会话' : offTitle) + '">' + label + ' <b>' + n + '</b></button>';
}

// filterHtml is the chips atop the list that narrow it to what waits on you
// (need, onlyN) and to the dispatched sessions (dispatched, onlyD); each is
// left out while it has no row, the bar while neither has.
function filterHtml(dispatched, onlyD, need, onlyN) {
  const chips = (need ? filterChipHtml('sidebar-only-need', '只看需要我', '只看等你、停滞、失败的会话', need, onlyN) : '') +
    (dispatched ? filterChipHtml('sidebar-only-dispatched', '只看 Planner 派出', '只看 Planner 派出的会话', dispatched, onlyD) : '');
  return chips ? '<div class="sb-filter">' + chips + '</div>' : '';
}

// toggleOnlyDispatched flips the 派出 filter, kept across reloads, and
// repaints from the last payload.
export function toggleOnlyDispatched() {
  sessionList.onlyDispatched = !sessionList.onlyDispatched;
  try { localStorage.setItem('nz_sidebarOnlyDispatched', sessionList.onlyDispatched ? '1' : ''); } catch (_) {}
  if (sessionList.lastSidebarData) renderSidebar(sessionList.lastSidebarData);
}

// toggleOnlyNeedsYou flips 只看需要我, kept across reloads like the 派出 one.
export function toggleOnlyNeedsYou() {
  sessionList.onlyNeedsYou = !sessionList.onlyNeedsYou;
  try { localStorage.setItem('nz_sidebarOnlyNeedsYou', sessionList.onlyNeedsYou ? '1' : ''); } catch (_) {}
  if (sessionList.lastSidebarData) renderSidebar(sessionList.lastSidebarData);
}

// groupSidebarItems buckets the rows by project, keyed by (node, name) so a
// remote and a local project of the same name stay apart. A fallback group
// (named after the workspace basename, no registered project) adds the path
// to its key, so /a/tmp and /b/tmp do not collapse into one mislabeled group.
// Every favorite project gets a group, empty or not, so its header always
// renders; with node set only that node's favorites. Under the 派出 filter
// (only) a favorite with none of its rows is left out.
function groupSidebarItems(items, node, only) {
  const groups = {};
  const ungrouped = [];
  items.forEach(s => {
    const pn = s.project || '';
    if (!pn) { ungrouped.push(s); return; }
    const node = s.node || 'local';
    const k = s.project_fallback
      ? node + ':' + pn + ':' + (s.workspace || '')
      : node + ':' + pn;
    if (!groups[k]) {
      groups[k] = {
        name: pn,
        node,
        items: [],
        fallback: !!s.project_fallback,
        workspace: s.workspace || '',
      };
    }
    groups[k].items.push(s);
  });
  sessionList.projectsData.forEach(p => {
    if (!p.favorite || only) return;
    const pNode = p.node || 'local';
    if (node && pNode !== node) return;
    const k = pNode + ':' + p.name;
    if (!groups[k]) groups[k] = {name: p.name, node: pNode, items: []};
  });
  return { groups, ungrouped };
}

// sortedGroupKeys orders the groups { tier, created, name }: favorites on top,
// fallback groups at the bottom, then by the project's server-stamped
// created_at. A group without one (a fallback group, or a pre-feature server)
// is anchored by its earliest session, so ad-hoc sessions land in the order
// their workspace was first opened; with no stamp at all, name decides.
function sortedGroupKeys(groups, projIndex) {
  const sortKeys = {};
  const groupKeys = Object.keys(groups);
  groupKeys.forEach(k => {
    const g = groups[k];
    const p = projIndex[k];
    let created = (p && p.created_at) ? p.created_at : 0;
    if (!created) {
      let earliest = 0;
      for (const s of g.items) {
        const c = s.created_at || s.last_active || 0;
        if (c && (earliest === 0 || c < earliest)) earliest = c;
      }
      created = earliest;
    }
    const tier = g.fallback ? 2 : ((p && p.favorite) ? 0 : 1);
    sortKeys[k] = { tier, created, name: g.name };
  });
  return groupKeys.sort((a, b) => {
    const ka = sortKeys[a], kb = sortKeys[b];
    if (ka.tier !== kb.tier) return ka.tier - kb.tier;
    if (ka.created !== kb.created) return ka.created - kb.created;
    return ka.name.localeCompare(kb.name);
  });
}

// sidebarHtml renders the rows: with more than one node, a group per node
// (docs/rfc/remote-planner.md §5) — the node the Planner runs on first,
// then this one, then the others by ID — each holding what a single node
// lists; with this node alone exactly that, no node header. Under the 派出
// filter (only) a node with no row is left out.
function sidebarHtml(items, only) {
  // Indexed by (node, name) to reach a project's favorite/github flags.
  const projIndex = {};
  sessionList.projectsData.forEach(p => {
    projIndex[(p.node || 'local') + ':' + p.name] = p;
  });
  if (!isMultiNode()) return nodeBodyHtml(items, projIndex, '', only);
  const byNode = new Map();
  if (!only) for (const id of Object.keys(sessionList.nodesData)) byNode.set(id, []);
  for (const s of items) {
    const n = s.node || 'local';
    if (!byNode.has(n)) byNode.set(n, []);
    byNode.get(n).push(s);
  }
  const rank = (n) => (n === plannerHost.node ? 0 : n === 'local' ? 1 : 2);
  const order = [...byNode.keys()].sort((a, b) => (rank(a) - rank(b)) || a.localeCompare(b));
  return order.map((n) => {
    const rows = byNode.get(n);
    const head = nodeHeaderHtml(n, rows.length, nodeRunsPlanner(n));
    return sessionList.collapsedProjects.has(NODE_GROUP_PREFIX + n) ? head : head + nodeBodyHtml(rows, projIndex, n, only);
  }).join('');
}

// nodeBodyHtml renders one node's rows (node '' for a single-node list)
// grouped under their project headers, the sessions with no project at all
// last under 未分组, and a collapsed project as its header alone. An empty
// favorite group renders its header and no row: the top-right `+` button is
// the create affordance. The sessions the Planner dispatched sit in their
// workspace's group like any other, their card marked 派出.
function nodeBodyHtml(items, projIndex, node, only) {
  let html = '';
  const { groups, ungrouped } = groupSidebarItems(items, node, only);
  const groupKeys = sortedGroupKeys(groups, projIndex);
  if (groupKeys.length === 0) return items.map((s) => sessionCardHtml(s)).join('');
  let bareHeader = false; // the last row is a header with no rows under it
  groupKeys.forEach(k => {
    const g = groups[k];
    const p = projIndex[k] || {
      name: g.name,
      node: g.node,
      favorite: false,
      fallback: !!g.fallback,
      workspace: g.workspace || '',
    };
    p._sessionCount = g.items.length;
    const collapsed = sessionList.collapsedProjects.has(k);
    // One session under a header is a header per row on a phone: the header
    // is hidden there (.sh-single) and the card names the group. Not right
    // under a header with no rows (an empty or folded group), or the card
    // would read as that group's.
    const single = !collapsed && g.items.length === 1 && !bareHeader;
    const header = g.fallback ? sectionHeaderFallbackHtml(p) : sectionHeaderHtml(p);
    html += single ? header.replace('class="section-header', 'class="section-header sh-single') : header;
    bareHeader = collapsed || g.items.length === 0;
    if (collapsed) return;
    html += g.items.map((s) => sessionCardHtml(s, single ? projectDisplayName(p) : '')).join('');
  });
  if (ungrouped.length > 0) {
    html += '<div class="section-header"><span class="sh-name">未分组</span></div>';
    html += ungrouped.map((s) => sessionCardHtml(s)).join('');
  }
  return html;
}

// projectDisplayName is a group's name as its header shows it.
const projectDisplayName = (p) => (p.fallback ? p.name : projectDisplayLabel(p)) || p.name || '';

// workspaceFallbackName mirrors internal/dashboard/session/handlers.go's
// workspaceFallbackName: the folder basename used as a sidebar group label
// when the workspace is not a registered project. '' for empty, "/" and ".".
function workspaceFallbackName(ws) {
  if (!ws) return '';
  const trimmed = ws.replace(/\/+$/, '');
  if (!trimmed) return '';
  const base = trimmed.slice(trimmed.lastIndexOf('/') + 1);
  return (!base || base === '.') ? '' : base;
}

// PLATFORM_ORIGINS maps the first component of a session key (the platform
// tag emitted by session.SessionKey) to the label on the IM-origin badge. A
// new IM platform needs this map, a `.sc-origin.kind-*` CSS variant and the
// adapter in cmd/naozhi initPlatforms. Non-IM prefixes (dashboard, local,
// cron, scratch_*, planner) are deliberately absent so they get no badge.
const PLATFORM_ORIGINS = {
  feishu:  { name: '飞书',    kind: 'feishu' },
  slack:   { name: 'Slack',   kind: 'slack' },
  discord: { name: 'Discord', kind: 'discord' },
  weixin:  { name: '微信',    kind: 'weixin' },
};

// originBadgeInfo derives the IM-origin chip payload from a session key.
// Returns null when the key doesn't come from a real IM platform — that's
// the common case (dashboard-created sessions, cron jobs, scratch drawers,
// planner sessions, local takeovers) and those should render without a
// badge. Scope is "platform + 私聊/群" only; the opaque chat_id is not shown.
function originBadgeInfo(key) {
  if (typeof key !== 'string' || !key) return null;
  const colon = key.indexOf(':');
  if (colon <= 0) return null;
  const platform = key.substring(0, colon);
  const origin = PLATFORM_ORIGINS[platform];
  if (!origin) return null;
  // chatType is the second segment; sanitizeKeyComponent in the Go layer
  // replaces unsafe chars but keeps 'direct'/'group' verbatim, so raw
  // substring equality is safe here. Default to 'direct' if the segment
  // is missing (shouldn't happen for a real IM key but keeps the helper
  // defensive against malformed inputs).
  const rest = key.substring(colon + 1);
  const colon2 = rest.indexOf(':');
  const chatType = colon2 > 0 ? rest.substring(0, colon2) : 'direct';
  const chatLabel = chatType === 'group' ? '群' : '私聊';
  return {
    label: origin.name + ' · ' + chatLabel,
    kind: origin.kind,
  };
}

// originBadgeHtml renders the IM-origin chip for a given session key.
// Returns '' when originBadgeInfo yields null — never emit a stray chip
// for dashboard/cron/scratch/planner sessions. Separate layer so templates
// can call one function instead of re-implementing the null-check.
export function originBadgeHtml(key) {
  const info = originBadgeInfo(key);
  if (!info) return '';
  return '<span class="sc-origin kind-' + esc(info.kind) + '" title="' + escAttr(info.label) + '">' + esc(info.label) + '</span>';
}

function cliIcon(name) {
  // Kiro official ghost-style mark (sourced from https://kiro.dev/icon.svg).
  // Inlined here so the asset works offline + survives CSP. Compressed to
  // the essential shapes: rounded purple bg + white ghost body + 2 black
  // eyes. The original 1200×1200 is recoordinatized for the 16×16 viewbox
  // sidebar / header sc-cli-icon slot.
  if (name === 'kiro') return '<svg class="sc-cli-icon" viewBox="0 0 1200 1200" fill="none" xmlns="http://www.w3.org/2000/svg"><rect width="1200" height="1200" rx="260" fill="#9046FF"/><path d="M398.554 818.914C316.315 1001.03 491.477 1046.74 620.672 940.156C658.687 1059.66 801.052 970.473 852.234 877.795C964.787 673.567 919.318 465.357 907.64 422.374C827.637 129.443 427.623 128.946 358.8 423.865C342.651 475.544 342.402 534.18 333.458 595.051C328.986 625.86 325.507 645.488 313.83 677.785C306.873 696.424 297.68 712.819 282.773 740.645C259.915 783.881 269.604 867.113 387.87 823.883L399.051 818.914H398.554Z" fill="white"/><ellipse cx="636" cy="487" rx="40" ry="63" fill="black"/><ellipse cx="771" cy="487" rx="40" ry="63" fill="black"/></svg>';
  // codex: official OpenAI logomark (Simple Icons, MIT/brand path, 24×24).
  // Inlined for offline + CSP. Single path filled with the OpenAI brand green
  // (#10a37f, matches profile_codex.go ChipColor) so the codex session is
  // recognizable at a glance in the sidebar / header sc-cli-icon slot.
  if (name === 'codex') return '<svg class="sc-cli-icon" viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="#10a37f" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.872zm16.5963 3.8558L13.1038 8.364 15.1192 7.2a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.407-.667zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.409 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg>';
  // Default: official Claude logomark (from claude.ai/favicon.svg)
  return '<svg class="sc-cli-icon" viewBox="0 0 248 248" fill="none"><path d="M52.4285 162.873L98.7844 136.879L99.5485 134.602L98.7844 133.334H96.4921L88.7237 132.862L62.2346 132.153L39.3113 131.207L17.0249 130.026L11.4214 128.844L6.2 121.873L6.7094 118.447L11.4214 115.257L18.171 115.847L33.0711 116.911L55.485 118.447L71.6586 119.392L95.728 121.873H99.5485L100.058 120.337L98.7844 119.392L97.7656 118.447L74.5877 102.732L49.4995 86.1905L36.3823 76.62L29.3779 71.7757L25.8121 67.2858L24.2839 57.3608L30.6515 50.2716L39.3113 50.8623L41.4763 51.4531L50.2636 58.1879L68.9842 72.7209L93.4357 90.6804L97.0015 93.6343L98.4374 92.6652L98.6571 91.9801L97.0015 89.2625L83.757 65.2772L69.621 40.8192L63.2534 30.6579L61.5978 24.632C60.9565 22.1032 60.579 20.0111 60.579 17.4246L67.8381 7.49965L71.9133 6.19995L81.7193 7.49965L85.7946 11.0443L91.9074 24.9865L101.714 46.8451L116.996 76.62L121.453 85.4816L123.873 93.6343L124.764 96.1155H126.292V94.6976L127.566 77.9197L129.858 57.3608L132.15 30.8942L132.915 23.4505L136.608 14.4708L143.994 9.62643L149.725 12.344L154.437 19.0788L153.8 23.4505L150.998 41.6463L145.522 70.1215L141.957 89.2625H143.994L146.414 86.7813L156.093 74.0206L172.266 53.698L179.398 45.6635L187.803 36.802L193.152 32.5484H203.34L210.726 43.6549L207.415 55.1159L196.972 68.3492L188.312 79.5739L175.896 96.2095L168.191 109.585L168.882 110.689L170.738 110.53L198.755 104.504L213.91 101.787L231.994 98.7149L240.144 102.496L241.036 106.395L237.852 114.311L218.495 119.037L195.826 123.645L162.07 131.592L161.696 131.893L162.137 132.547L177.36 133.925L183.855 134.279H199.774L229.447 136.524L237.215 141.605L241.8 147.867L241.036 152.711L229.065 158.737L213.019 154.956L175.45 145.977L162.587 142.787H160.805V143.85L171.502 154.366L191.242 172.089L215.82 195.011L217.094 200.682L213.91 205.172L210.599 204.699L188.949 188.394L180.544 181.069L161.696 165.118H160.422V166.772L164.752 173.152L187.803 207.771L188.949 218.405L187.294 221.832L181.308 223.959L174.813 222.777L161.187 203.754L147.305 182.486L136.098 163.345L134.745 164.2L128.075 235.42L125.019 239.082L117.887 241.8L111.902 237.31L108.718 229.984L111.902 215.452L115.722 196.547L118.779 181.541L121.58 162.873L123.291 156.636L123.14 156.219L121.773 156.449L107.699 175.752L86.304 204.699L69.3663 222.777L65.291 224.431L58.2867 220.768L58.9235 214.27L62.8713 208.48L86.304 178.705L100.44 160.155L109.551 149.507L109.462 147.967L108.959 147.924L46.6977 188.512L35.6182 189.93L30.7788 185.44L31.4156 178.115L33.7079 175.752L52.4285 162.873Z" fill="#D97757"/></svg>';
}

// BG_ROW_LEAD starts the row line of a session 后台中 (D109).
const BG_ROW_LEAD = '后台中 · ';

// BG_TASK_SHOW_MS is how long a background task runs before its row says so.
const BG_TASK_SHOW_MS = 30 * 60000;

// rowStatusText is the row's second line when the session's state says more
// than its last reply: a failure in words (失败 · <原因>, and · 托管已停
// when custody gave up on it), the raw reply left to the title; its turn
// over with background tasks running (后台中 · N 个任务 · <summary> · 最近进度
// X, D109); or, from a node that does not count them, a background task
// that has run a while (后台任务 · 已跑 N 分钟). '' else.
export function rowStatusText(s, now = Date.now()) {
  if (sessionHealthState(s) === 'failed') {
    const why = sessionFailureText(s);
    return '失败' + (why ? ' · ' + why : '') + (statusOf(s.key).state === 'stopped' ? ' · 托管已停' : '');
  }
  const h = s.health;
  if (h && h.background_n > 0 && s.state !== 'running') {
    const p = h.background_progress;
    return BG_ROW_LEAD + backgroundTasksText(h.background_n, h.background_tasks) + (p ? ' · 最近进度 ' + timeAgo(p) : '');
  }
  const since = s.health && s.health.background_since;
  if (since && s.state !== 'running' && now - since >= BG_TASK_SHOW_MS) {
    return '后台任务 · 已跑 ' + Math.floor((now - since) / 60000) + ' 分钟';
  }
  return '';
}

// No list push comes while a background task runs past its turn, so the
// rows' 后台任务 · 已跑 N 分钟 is recomputed once a minute and the sidebar
// repainted when one of them changed (it crossed BG_TASK_SHOW_MS, or a
// minute went by).
let bgRowsSig = '';
function bgRowsSignature(data, now) {
  return ((data && data.sessions) || []).filter((s) => s.health && (s.health.background_since || s.health.background_n))
    .map((s) => s.key + '\t' + (s.node || '') + '\t' + rowStatusText(s, now)).join('\n');
}
setInterval(() => {
  const data = sessionList.lastSidebarData;
  if (document.hidden || !data) return;
  const sig = bgRowsSignature(data, Date.now());
  if (sig !== bgRowsSig) renderSidebar(data);
}, 60000);

// sessionCardHtml is s's sidebar row; group names its group on a phone,
// where a single-session group shows no header.
function sessionCardHtml(s, group) {
  const sNode = s.node || 'local';
  const isActive = selection.key === s.key && selection.node === sNode;
  const isNew = s.state === 'new';
  // cron-panel-consolidation RFC §4.2: cron sessions never render here
  // (server-side filter), so the prior `sc-cron-card` / `sc-cron` chip
  // were removed. If the filter ever leaked, the row would still render
  // as a normal card — the dismissSession isCron guard then prevents the
  // × button from accidentally invoking cron-job deletion.
  const cls = 'session-card' + (isActive ? ' active' : '') + (isNew ? ' new-card' : '') + (s.source === 'terminal' ? ' sc-external' : '');

  // Line 1: prompt. user_label (operator-set via rename) wins over any
  // auto-derived title so the rename is visible immediately across refreshes.
  const prompt = sessionTitleText(s) || (isNew ? '新会话' : '未命名');
  const icon = cliIcon(s.cli_name || 'cli');

  // Line 2: status dot + meta. The dot is the session's health (sessionDot);
  // a state that waits on you is also said in a word beside it.
  const dot = sessionDot(s);
  const ago = s.last_active ? timeAgo(s.last_active) : '';
  const absTime = s.last_active ? formatAbsTime(s.last_active) : '';
  // Chat-style unread chip: rendered only when the session has completed
  // turns that the operator hasn't opened yet. Hidden on the active card —
  // selectSession zeroes the counter so this stays consistent on re-render.
  const unreadCount = perSession.unread[sid(s.key, sNode)] || 0;
  const unreadBadge = (unreadCount > 0 && !isActive)
    ? '<span class="sc-unread" aria-label="' + unreadCount + ' 条未读">' + (unreadCount > 99 ? '99+' : unreadCount) + '</span>'
    : '';
  // Per-card node badge: the sidebar lists every connected node's sessions
  // together, so each non-local card names its node; local sessions, the
  // common case, stay unmarked. The hue comes from the node id (nodeColor), so
  // it matches the palette's .cp-node badge and the modal node picker.
  const nodeBadge = (isMultiNode() && sNode !== 'local')
    ? '<span class="sc-node" data-nz-bg="' + escAttr(nodeColor(sNode)) + '" title="' + escAttr(getNodeDisplayName(sNode)) + '">' + esc(getNodeDisplayName(sNode)) + '</span>'
    : '';

  const dismissBtn = '<button type="button" class="btn-close btn-dismiss" data-key="' + escAttr(s.key) + '" data-node="' + escAttr(sNode) + '" data-action="session-dismiss" title="移除" aria-label="移除会话">' + ICONS.close + '</button>';

  const typeTag = s.source === 'terminal' ? sessionTypeTag(s.type_label) : '';
  const agentCount = (isActive && turnState.agents.length) || (s.subagents ? s.subagents.length : 0);
  const agentBadge = agentCount > 0 ? '<span class="sc-agents">' + ICONS.robot + '\u00D7' + agentCount + '</span>' : '';
  // IM origin: show a small chip for sessions sourced from feishu /
  // slack / discord / weixin so operators can eyeball which cards are real
  // IM threads vs dashboard-local conversations. originBadgeHtml returns ''
  // for non-IM prefixes so the meta line stays clean for those.
  const originBadge = originBadgeHtml(s.key);
  // Access-profile chip (RFC project-access-profile §8.3): unlike the backend,
  // which the cli icon shows, it has no icon, and it carries a billing/account
  // dimension an operator must be able to eyeball ("is this card on the
  // personal 1P or the company Bedrock account?"). Empty for single-auth mode /
  // global default so deployments that don't use profiles see no change.
  const accessProfileChip = accessProfileChipHtml(s.access_profile);
  // A dispatched session lists in its workspace's group; the chip tells it apart.
  const dispatchTag = isDispatched(s) ? '<span class="sc-origin kind-planner" title="Planner 派出">派出</span>' : '';
  // The cli icon rides inside the meta line at 18px so the title owns line 1.
  const metaHtml = icon +
    '<span class="sc-dot ' + dot.cls + '" title="' + escAttr(dot.title) + '"></span>' + sessionStateChipHtml(s) + sessionExitChipHtml(s) +
    nodeBadge +
    originBadge +
    accessProfileChip +
    dispatchTag +
    typeTag +
    agentBadge + workflowBadgeHtml(s, sNode);

  // Dim 30-rune preview of last assistant text reply. Skipped when
  // empty (omitempty hides it for brand-new sessions / runs that have not
  // produced an assistant text block yet — tool-only turns intentionally
  // leave the slot blank rather than echoing the prompt). Server already
  // truncates to 120 runes via textutil.TruncateRunes in
  // EventEntriesFromEventAt; the 30-cap here is a sidebar-specific second
  // truncation to keep the line tight on narrow widths.
  // A session the Planner dispatched says what it was dispatched for there
  // instead (its sidecar's title, D92), left out where the title says it.
  const responseRaw = s.purpose === 'task'
    ? (s.purpose_title && s.purpose_title !== prompt ? s.purpose_title : '')
    : s.last_response || '';
  const status = rowStatusText(s);
  const responseTrunc = status || truncateForSidebar(responseRaw, 30);
  // A 后台中 line is cut on a narrow row: its tooltip has it whole.
  const tip = status.startsWith(BG_ROW_LEAD) ? status : responseRaw || responseTrunc;
  const responseHtml = responseTrunc
    ? '<div class="sc-response' + (status ? ' sc-status' : '') + '" title="' + escAttr(tip) + '">' + esc(responseTrunc) + '</div>'
    : '';
  // A single-session group shows no header on a phone (sidebarHtml): the
  // card names its group instead.
  const groupTag = group ? '<span class="sc-group">' + esc(group) + '</span>' : '';

  return '<div class="' + cls + '" role="listitem" data-key="' + escAttr(s.key) + '" data-node="' + escAttr(sNode) + '" tabindex="0" aria-label="' + escAttr(prompt + ' · ' + dot.title) + '" data-action="session-select" data-action-keydown="session-card-key">' +
    dismissBtn +
    '<div class="sc-body">' +
      '<div class="sc-header">' +
        '<div class="sc-prompt" title="' + escAttr(prompt) + '">' + esc(prompt) + '</div>' +
        unreadBadge +
        (ago ? '<span class="sc-time"' + (absTime ? ' title="' + escAttr(absTime) + '"' : '') + ' data-ts="' + s.last_active + '">' + ago + '</span>' : '') +
      '</div>' +
      responseHtml +
      '<div class="sc-meta">' + metaHtml + '</div>' +
      groupTag +
    '</div>' +
  '</div>';
}

// workflowBadgeHtml is a card's "⚙ done/total" over its running workflows
// as of the last /api/sessions, up to 30 s behind (docs/rfc/workflow-dashboard.md
// §5.8); the open session's card hides it in CSS. A remote node's workflows
// cannot be opened, so its cards get none (NG3).
function workflowBadgeHtml(s, sNode) {
  if (sNode !== 'local' || !Array.isArray(s.workflows)) return '';
  let done = 0, total = 0;
  const lines = [];
  for (const w of s.workflows) {
    const d = WORKFLOW_STATUS_DISPLAY[w.status];
    if (d !== WORKFLOW_STATUS_DISPLAY.running && d !== WORKFLOW_STATUS_DISPLAY.paused) continue;
    done += w.counts.done;
    total += w.counts.total;
    lines.push((w.name || 'workflow') + ' · ' + w.counts.done + '/' + w.counts.total);
  }
  if (!lines.length) return '';
  return '<span class="sc-wf" title="' + escAttr(lines.join('\n')) + '">' + ICONS.gear + ' ' + done + '/' + total + '</span>';
}

// truncateForSidebar caps `s` to at most `n` Unicode code points (so CJK
// characters count as one each, matching textutil.TruncateRunes on the
// backend) and appends an ellipsis when truncation actually fired. Returns
// '' for null/empty inputs so callers can chain `if (out)` cheaply.
function truncateForSidebar(s, n) {
  if (!s) return '';
  // Array.from splits by code point; .length on a string would split by
  // UTF-16 code unit and double-count surrogate-pair emoji. n=30 with
  // emoji-heavy responses would otherwise cut a row at ~15 visible glyphs.
  const arr = Array.from(s);
  if (arr.length <= n) return s;
  return arr.slice(0, n).join('') + '…';
}

// updateCardUnreadChip patches the chat-style unread bubble inside a session
// card's header. Pulled out of onSessionState so selectSession (and any future
// caller) can share the same DOM shape without string-rebuilding the card.
export function updateCardUnreadChip(card, count) {
  if (!card) return;
  const header = card.querySelector('.sc-header');
  if (!header) return;
  let chip = header.querySelector('.sc-unread');
  if (count > 0 && !card.classList.contains('active')) {
    const text = count > 99 ? '99+' : String(count);
    if (!chip) {
      chip = document.createElement('span');
      chip.className = 'sc-unread';
      const timeEl = header.querySelector('.sc-time');
      if (timeEl) header.insertBefore(chip, timeEl);
      else header.appendChild(chip);
    }
    chip.textContent = text;
    chip.setAttribute('aria-label', count + ' 条未读');
  } else if (chip) {
    chip.remove();
  }
}

// formatOutageDuration turns an elapsed millisecond count into a Chinese
// label suitable for the #conn-status hint. Pure function so a contract
// test can exercise it without driving the DOM or a WS state machine.
// Under 5s returns '' (render-suppressed - transient reconnects don't
// warrant a duration hint); otherwise rounds to seconds up to 90s, then
// to minutes, then to hours. Kept coarse deliberately: a live-ticking
// ms counter is anxiety-inducing and would force a re-render every
// animation frame.
function formatOutageDuration(elapsedMs) {
  const ms = Math.max(0, Math.floor(elapsedMs));
  if (ms < 5000) return '';
  const s = Math.floor(ms / 1000);
  if (s < 90) return '已断开 ' + s + ' 秒';
  const m = Math.floor(s / 60);
  if (m < 60) return '已断开 ' + m + ' 分';
  const h = Math.floor(m / 60);
  const remM = m - h * 60;
  return remM > 0 ? '已断开 ' + h + ' 小时 ' + remM + ' 分' : '已断开 ' + h + ' 小时';
}

// updateStatusBar paints #conn-status, shown only while this page has no
// socket to its own node: an outage past 5s (formatOutageDuration), with a
// 重连 once the backoff passed 8s, or the auth rate-limit countdown. Online it
// is hidden and takes no room. Remote nodes are not its business: the node picker marks theirs.
export function updateStatusBar() {
  reconcileSelectedNode();
  const el = document.getElementById('conn-status');
  if (!el) return;
  const wsUp = wsm.state === WS_STATES.CONNECTED;
  const outage = (!wsUp && wsm._disconnectedSince > 0) ? formatOutageDuration(Date.now() - wsm._disconnectedSince) : '';
  const authWaitSecs = wsm._authBlockUntil > 0 ? Math.max(0, Math.ceil((wsm._authBlockUntil - Date.now()) / 1000)) : 0;
  const authWait = authWaitSecs > 0 ? '鉴权过于频繁，' + authWaitSecs + ' 秒后自动重连' : '';
  const line = wsUp ? '' : (authWait || outage);
  if (!line) {
    el.hidden = true;
    if (el.innerHTML) el.innerHTML = '';
    return;
  }
  // Past 8s of backoff the next dial is far off: offer one now. Under it the
  // retry is imminent and the dot pulses.
  const stable = wsm.state === WS_STATES.DISCONNECTED && wsm.backoff > 8000;
  const html = '<span class="status-dot' + (stable ? ' disconnected' : ' connecting') + '" aria-hidden="true"></span>' +
    '<span class="status-ws">' + esc(line) + (authWait || stable ? '' : ' · 正在重连') + '</span>' +
    (stable && !authWait ? '<button type="button" class="status-reconnect" data-action="ws-reconnect" title="立即重连">重连</button>' : '');
  if (el.innerHTML !== html) el.innerHTML = html;
  el.hidden = false;
}

// The outage line counts on while it is down; a tick every 5s also brings
// it up once the first 5s are past.
let statusTick = null;
function armStatusTick(up) {
  if (up) { if (statusTick) { clearInterval(statusTick); statusTick = null; } return; }
  if (!statusTick) statusTick = setInterval(updateStatusBar, 5000);
}

/* ===== WebSocket state: status bar, fallback pollers, announcements ===== */

// wsStateChanged follows wsm (ws_manager.js): every transition repaints the
// status bar; CONNECTED stops the REST fallback pollers, DISCONNECTED arms them.
function wsStateChanged(s, prev) {
  updateStatusBar();
  armStatusTick(s === WS_STATES.CONNECTED);
  if (s === WS_STATES.CONNECTED) {
    // Sighted users see the dot flip; AT users get the
    // transition announced politely. Only announce when it's a real
    // transition (prev !== CONNECTED) to avoid re-announcing on no-op
    // state refreshes.
    if (prev !== WS_STATES.CONNECTED) announce(wsm._everConnected ? '已重新连接' : '已连接');
    // WS connected: stop session polling, rely on push — once the list has
    // painted: a first load that failed has no push to wait for.
    if (timers.sessionPoll && sessionList.lastSidebarData) { clearInterval(timers.sessionPoll); timers.sessionPoll = null; }
    // Reduce discovered scan frequency
    if (timers.discoveredPoll) { clearInterval(timers.discoveredPoll); timers.discoveredPoll = null; }
    // A hidden tab has had its pollers suspended by stopPollers;
    // re-arming here would undo that. startPollers re-arms on return.
    if (!document.hidden) timers.discoveredPoll = setInterval(scanDiscovered, 30000);
    // Pull fresh node/session state immediately to clear stale data
    debouncedFetchSessions();
  } else if (s === WS_STATES.DISCONNECTED) {
    // Announce only on real transitions from connected, so
    // initial cold boot (OFF→CONNECTING→DISCONNECTED retry) stays silent.
    if (prev === WS_STATES.CONNECTED) announce('连接已断开，正在重试');
    // WS lost: start fallback polling — unless the tab is hidden:
    // stopPollers already suspended everything and startPollers re-arms on
    // visibilitychange from the then-current WS state.
    const visible = !document.hidden;
    if (visible && !timers.sessionPoll) timers.sessionPoll = setInterval(fetchSessions, 5000);
    if (timers.discoveredPoll) { clearInterval(timers.discoveredPoll); timers.discoveredPoll = null; }
    if (visible) timers.discoveredPoll = setInterval(scanDiscovered, 5000);
    if (selection.key && !timers.events) {
      transcript.lastEventTime = sessionStream.lastEventTimeWs;
      if (visible) timers.events = setInterval(() => fetchEvents(false), 1000);
    }
  }
}
wsm.onStateChange(wsStateChanged);

// onSessionState applies a pushed process state to the session: the optimistic
// flip it settles, its bookkeeping, its card, the header and the subscription.
function onSessionState(msg) {
  const msgNode = msg.node || 'local';
  const sKey = sid(msg.key, msgNode);
  sessionList.statePushes.mark(sKey);
  // Real state arrived — the optimistic flip has served its purpose, regardless
  // of whether the server says running/ready/dead. Clear the flag so future
  // turns don't short-circuit the running→ready rollback logic. Capture it
  // FIRST: the wasDead computation below needs to know whether prev.state
  // is a real server-reported 'running' or just the pre-send optimistic flip.
  const wasOptimisticRunning = !!perSession.optimisticRunning[sKey];
  const optimisticPrevState = perSession.optimisticPrevState[sKey];
  delete perSession.optimisticRunning[sKey];
  delete perSession.optimisticPrevState[sKey];
  if (_optimisticRunningTimers[sKey]) {
    clearTimeout(_optimisticRunningTimers[sKey]);
    delete _optimisticRunningTimers[sKey];
  }
  // The server dropped this subscription after resubscribeEvents' 60 s timeout
  // (wshub_eventpush.go). Forget it here too, or no needSub case fires on the
  // next running push and the whole turn streams to nobody; cleared, case 1
  // resubscribes and gets the full initial frames.
  if (msg.reason === 'subscription_timeout' &&
      sessionStream.subscribedKey === msg.key &&
      (sessionStream.subscribedNode || 'local') === msgNode) {
    sessionStream.subscribedKey = null;
    sessionStream.subscribedNode = null;
    sessionStream._subscriptionSuspended = false;
    sessionStream.lastEventTimeWs = 0;
  }
  const prev = sessionList.sessionsData[sKey] || {};
  const prevState = prev.state;   // capture before mutation
  // wasDead looks through the optimistic flip: a send from this page writes
  // 'running' before the round trip, so prevState alone would make case 2
  // (dead→running resubscribe) dead code for the commonest revive path.
  const effectivePrevState = wasOptimisticRunning ? optimisticPrevState : prevState;
  // Test state, not death_reason: a send timeout writes death_reason too
  // (managed_send.go) and the session returns to ready keeping it, so every
  // later send would full-resubscribe and wipe the unechoed .optimistic-msg.
  const wasDead = effectivePrevState === 'dead';
  settleTurnBoundary(msg, msgNode, sKey, prevState);
  if (sessionList.sessionsData[sKey]) {
    sessionList.sessionsData[sKey].state = msg.state;
    for (const f of ['death_detail', 'startup_failure']) delete sessionList.sessionsData[sKey][f]; // a push carries neither; the poll below refills them
    if (msg.reason) {
      sessionList.sessionsData[sKey].death_reason = msg.reason;
    } else if (msg.state === 'running') {
      delete sessionList.sessionsData[sKey].death_reason;
    }
  }
  paintSessionCardState(msg, msgNode, sKey);
  if (msg.key === selection.key && msgNode === selection.node) updateMainState(msg.state);
  resubscribeOnRunning(msg, msgNode, wasDead);
  // State changed: force next fetchSessions to re-render sidebar.
  // storeGen doesn't increment on process state transitions (only session
  // mutations), so the version cache would otherwise skip the re-render.
  sessionList.lastVersion = 0;
  if (msg.reason) debouncedFetchSessions();
  // Views beyond the sidebar follow a turn starting or ending (tasks.js).
  nzBus.dispatchEvent(new CustomEvent('session:state', { detail: msg }));
}

// ---- turns no session_state ends ----

// A turn the CLI starts on its own (it wakes for a background task's end)
// has no send, so no session_state starts or ends it: its end shows as a
// result on the open session's stream, or a new last reply in the list.
// turnSettledAt is when a session_state last ended a turn of a session; a
// reply seen within SETTLED_REPLY_MS of it is that turn's (the list's poll
// lags the push), a result within SETTLED_RESULT_MS (the event push lags it).
const SETTLED_REPLY_MS = 60000;
const SETTLED_RESULT_MS = 10000;
const turnSettledAt = new Map();

// repliedSince lists the polled sessions whose last reply moved since the
// last poll while no turn of theirs was running or just settled. A stand-in
// row (seed: dashboard's openFreshSession) never knew the reply, so the
// server's first row is not a turn that ended.
function repliedSince(polled) {
  const now = Date.now();
  return polled.filter((s) => {
    const sKey = sid(s.key, s.node || 'local');
    const cur = sessionList.sessionsData[sKey];
    if (!cur || cur.state === 'new' || cur.seed || !s.last_response || s.last_response === cur.last_response) return false;
    if (s.state === 'running' || cur.state === 'running' || perSession.optimisticRunning[sKey]) return false;
    return now - (turnSettledAt.get(sKey) || 0) >= SETTLED_REPLY_MS;
  });
}

// noteUnseenTurnEnd counts a turn no session_state ended as unread, as
// settleTurnBoundary counts one it ended: not for the session in view, read
// live. A background task's end reaches you through the gateway's push
// (notify), which keeps the push pause and quiet hours: no notification of
// its own here.
function noteUnseenTurnEnd(s) {
  const node = s.node || 'local';
  const sKey = sid(s.key, node);
  turnSettledAt.set(sKey, Date.now());
  if (s.key === selection.key && node === selection.node) return;
  perSession.unread[sKey] = (perSession.unread[sKey] || 0) + 1;
  document.querySelectorAll('.session-card').forEach((c) => {
    if (c.dataset.key === s.key && (c.dataset.node || 'local') === node) updateCardUnreadChip(c, perSession.unread[sKey]);
  });
}

// A result on the open session's stream (event_stream.js) settles its turn;
// one no turn was running for ends a turn no session_state will, and the
// list's row is fetched again (read live, it counts no unread).
nzBus.addEventListener('session:result', (e) => {
  const { key, node, owned } = e.detail;
  const sKey = sid(key, node);
  const settled = Date.now() - (turnSettledAt.get(sKey) || 0) < SETTLED_RESULT_MS;
  turnSettledAt.set(sKey, Date.now());
  if (!owned && !settled) debouncedFetchSessions();
});

// A failed row says 托管已停 once custody gives up on it: the rows repaint
// when the set of stopped sessions changes.
let stoppedSig = '';
nzBus.addEventListener('custody:changed', () => {
  const sig = [...custody.byKey.values()].filter((st) => st.state === 'stopped').map((st) => st.key).sort().join('\n');
  if (sig === stoppedSig) return;
  stoppedSig = sig;
  if (sessionList.lastSidebarData) renderSidebar(sessionList.lastSidebarData);
});

// settleTurnBoundary is what a session_state owes the turn it ends: the unread
// count, the sent-text cache, the HTTP send mark and the git chip.
function settleTurnBoundary(msg, msgNode, sKey, prevState) {
  // Chat-style unread: a running→ready (or dead) transition means the model
  // just produced a reply. Bump the unread counter unless the operator is
  // already looking at that card — in which case they're reading it live.
  const turnCompleted = prevState === 'running' && (msg.state === 'ready' || msg.state === 'dead');
  const isActive = msg.key === selection.key && msgNode === selection.node;
  if (turnCompleted) turnSettledAt.set(sKey, Date.now());
  if (turnCompleted && !isActive) {
    perSession.unread[sKey] = (perSession.unread[sKey] || 0) + 1;
  }
  // A finished turn drops its sent text, or interrupting the next turn early
  // refills stale text; interruptSession consumes lastSent itself.
  if (turnCompleted) delete perSession.lastSent[sKey];
  // The HTTP send ended (or never became a turn): drop its originator mark, or
  // a much later send_error for someone else's send would slip through.
  // The same for a send's mid-turn mark: whatever it queued behind has ended.
  if (msg.state === 'ready' || msg.state === 'dead') {
    perSession.httpSendPending.delete(sKey);
    perSession.midTurnSent.delete(sKey);
  }
  // A turn may switch branches without changing the workspace path, so the
  // git chip re-resolves at each turn end (only for the selected session).
  if (turnCompleted) invalidateGitState(msg.key, msgNode);
}

// paintSessionCardState patches the session's sidebar card in place: dot,
// exit chip and unread chip.
function paintSessionCardState(msg, msgNode, sKey) {
  let card = null;
  document.querySelectorAll('.session-card').forEach(c => {
    if (c.dataset.key === msg.key && (c.dataset.node || 'local') === msgNode) card = c;
  });
  if (!card) return;
  patchCardHealth(card, sessionList.sessionsData[sKey] || { state: msg.state, death_reason: msg.reason });
  // Sync the unread chip in place. fetchSessions re-renders from template
  // and reads sessionUnread directly; this path keeps the bubble fresh
  // between polls (WS state arrives faster than the sessions poll tick).
  updateCardUnreadChip(card, perSession.unread[sKey] || 0);
}

// resubscribeOnRunning re-subscribes the session on screen when it turns
// "running" and needs a live event stream. Covers: (1) not subscribed yet (new session, subscribedKey mismatch)
//         (2) subscribed but process was dead → revived
//         (3) subscribed without eventPushLoop (no-process subscribe → process available)
//            — detected by the "suspended" reason the server sends for no-process subscribes.
// Case 3 must NOT fire on normal ready→running transitions for already-subscribed
// sessions — that would cause full re-render and wipe the optimistic user message.
function resubscribeOnRunning(msg, msgNode, wasDead) {
  if (msg.key === selection.key && msgNode === selection.node && msg.state === 'running') {
    const needSub = (
      !sessionStream.covers(msg.key, msgNode) ||                    // case 1: not subscribed and no pending subscribe
      (wasDead && !msg.reason) ||                                   // case 2
      (sessionStream.isSubscribed(msg.key, msgNode) && sessionStream._subscriptionSuspended) // case 3
    );
    if (needSub) {
      sessionStream.lastEventTimeWs = 0;
      sessionStream.subscribe(msg.key, selection.node);
    }
  }
}

/* ===== Session frames: subscription acks, errors, state pushes, list updates ===== */

wsm.on(NZ_CONTRACT.WS.subscribed, (msg) => {
  sessionStream.onSubscribed(msg);
  // Apply the state it carries, which is authoritative.
  const node = msg.node || 'local';
  if (msg.state && msg.key === selection.key && node === selection.node) {
    const subSKey = sid(msg.key, node);
    if (sessionList.sessionsData[subSKey]) {
      sessionList.statePushes.mark(subSKey);
      sessionList.sessionsData[subSKey].state = msg.state;
      updateMainState(msg.state);
    }
  }
});
// Server ack for an explicit unsubscribe (wshub_subscribe.go, three
// emit sites incl. the relayed remote ack). sessionStream.unsubscribe() already
// cleared the bookkeeping synchronously and a relayed ack may name
// a key this tab no longer tracks — nothing to reconcile. Registered so
// the frame is a documented no-op rather than an unhandled type.
wsm.on(NZ_CONTRACT.WS.unsubscribed, () => {});
wsm.on(NZ_CONTRACT.WS.error, (msg) => {
  // PurgeNodeSubscriptions broadcast: error{node, "node disconnected"}
  // reaches every tab regardless of what it is subscribed to. Drop only
  // the bookkeeping that points at the dead node, snap selectedNode back
  // to local via the existing reconcile path, and re-fetch so the
  // sidebar reflects the node's sessions going away.
  if (!msg.key && msg.node && msg.error === 'node disconnected') {
    if (sessionStream.subscribedNode === msg.node) {
      sessionStream.subscribedKey = null;
      sessionStream.subscribedNode = null;
    }
    if (sessionStream._pendingSubscribeNode === msg.node) {
      sessionStream._pendingSubscribeKey = null;
      sessionStream._pendingSubscribeNode = null;
    }
    // The selected session lived on the dead node: no pushes can reach
    // it any more and its key means nothing under the `local` node
    // reconcileSelectedNode snaps to, so deselect it (the backend's
    // "deselect stale sessions" contract) before selectedNode moves.
    // Ownership comes from the session store, NOT from selectedNode:
    // that global is a dispatch target, which can name another node.
    // Pending (never-sent) sessions are only a draft target — they stay
    // selected and are neither cleared nor deleted here.
    if (selection.key && perSession.workspaces[selection.key] === undefined &&
        (sessionList.sessionsData[sid(selection.key, msg.node)] || perSession.nodes[selection.key] === msg.node)) {
      deselectNodeSession(msg.node);
    }
    sessionList.nodesData = Object.fromEntries(Object.entries(sessionList.nodesData).filter(([id]) => id !== msg.node));
    reconcileSelectedNode();
    sessionList.lastVersion = 0;
    debouncedFetchSessions();
    return;
  }
  if (msg.error === 'history unavailable' && msg.key === selection.key && msg.node === selection.node) showHistoryRetry();
  // Subscribe failed (e.g. session not found yet): reset pending only when
  // the frame is about THIS subscribe. A keyed error for another key (or an
  // agent_subscribe validation error, also a bare `error`) must not wipe an
  // unrelated in-flight subscribe; keyless frames without a node are the
  // legacy shape of a subscribe rejection and still clear pending.
  if (!msg.key || msg.key === sessionStream._pendingSubscribeKey) {
    sessionStream._pendingSubscribeKey = null;
    sessionStream._pendingSubscribeNode = null;
  }
});
wsm.on(NZ_CONTRACT.WS.session_state, (msg) => onSessionState(msg));
// The node the Planner runs on leads the node groups.
nzBus.addEventListener('planner:node', () => { if (sessionList.lastSidebarData) renderSidebar(sessionList.lastSidebarData); });
wsm.on(NZ_CONTRACT.WS.sessions_update, () => {
  // cron_live.js waits on it for a run's process (a frame has one handler).
  nzBus.dispatchEvent(new CustomEvent('sessions:update'));
  // Snapshot the pre-update session-key set so we can spot
  // a newly-added key after the fetch completes. Comparing sizes is
  // not enough (delete+create at the same tick would net to zero).
  const prevSessKeys = new Set(Object.keys(sessionList.sessionsData || {}));
  debouncedFetchSessions().then(() => {
    // Auto-subscribe to newly created session if we don't have an active
    // subscription. _pendingSubscribeKey is intentionally not checked:
    // a no-process subscribe returns "subscribed" + persisted history but
    // no live eventPushLoop, so subscribedKey may not be set while the
    // pending flag was already cleared. This ensures recovery.
    const shown = sessionList.sessionsData[sid(selection.key, selection.node)];
    if (selection.key && !sessionStream.subscribedKey && shown) {
      sessionStream.subscribe(selection.key, selection.node);
    }
    // A subscription made without a process (suspended) has no push loops;
    // once the snapshot names a protocol the process is back, whether or not
    // it is running (docs/rfc/workflow-dashboard.md §6.1).
    if (shown?.protocol && sessionStream._subscriptionSuspended && sessionStream._pendingSubscribeKey !== selection.key &&
        sessionStream.subscribedKey === selection.key && sessionStream.subscribedNode === selection.node) {
      sessionStream.subscribe(selection.key, selection.node);
    }
    const added = Object.keys(sessionList.sessionsData || {}).filter(k => !prevSessKeys.has(k));
    if (added.length > 0) announce('新会话已创建');
  });
});

// The modules this one imports (sidebar_project, tuning, auth_modal, …) call
// these back through the shell; a plain import would be a cycle.
registerShell({ debouncedFetchSessions, fetchSessions, renderSidebar, updateStatusBar });

export function updateMainState(state) {
  const ia = document.getElementById('input-area');
  if (ia) ia.classList.toggle('disabled', false);
  updateSendButton(state);
  refreshHeaderExitChip(state);
}

// refreshHeaderExitChip repaints only the header's exit chip, from the
// session's own death_reason, death_detail, startup_failure and health: the reason a
// caller has in hand may be a subscription status ('suspended'), not a death.
export function refreshHeaderExitChip(state) {
  const exitEl = document.getElementById('header-exit');
  if (!exitEl) return;
  const sd = sessionList.sessionsData[sid(selection.key, selection.node)];
  const html = sessionExitChipHtml(Object.assign({}, sd, { state }));
  if (exitEl.innerHTML !== html) exitEl.innerHTML = html;
}
