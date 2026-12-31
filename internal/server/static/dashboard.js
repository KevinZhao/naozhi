import { NZ_CONTRACT } from './contract.js';
import { lsGet, lsRemove, lsSet } from './platform.js';
import { registerShell } from './shell.js';
import { sessionStream } from './session_stream.js';
import { WS_STATES, wsm } from './ws_manager.js';
import { composer, perSession, selection, serverInfo, sessionList, timers, transcript, ui } from './state.js';
import { esc, escAttr, fetchJSON, isComposingKey, showToast, trapFocus, nzBus, nzViews, registerActions, sessionExitChipHtml, sessionTitleText } from './nz_util.js';
import { onAskOptionToggle, onAskSubmit } from './ask_card.js';
import { eventIdentityKey, fetchEvents, hasMoreHeader, loadEarlierEvents, memoryOnlyHeader, renderEvents } from './event_stream.js';
import { dropSheet } from './phone_sheet.js';
import './session_menu.js';
import { fetchSessionRuns, headerBackHtml, headerStatusHtml, paintHeaderStatus, setHeaderEffortChip, setHeaderOverlayDriftChip, setHeaderPRChip, setHeaderSpawnDiagChip } from './session_header.js';
import { paintCustodyChip } from './custody.js';
import { paintTaskHeader } from './tasks.js';
import {
  handleFiles,
  onThumbDragEnd,
  onThumbDragLeave,
  onThumbDragOver,
  onThumbDragStart,
  onThumbDrop,
  onThumbKeyDown,
  openFilePicker,
  removeFile,
  renderFilePreviews,
  restoreComposer,
  retryUpload,
  saveDraft,
  stashComposer,
  trayOf,
} from './composer_files.js';
import {
  initMobile,
  initSidebarCollapsed,
  initSwipeBack,
  initSwipeDelete,
  initViewportTracking,
  mobileBack,
  toggleSidebarCollapsed,
} from './mobile_nav.js';
import { escCloseVoiceOverlay, toggleInputMode, voiceMouseDown, voiceTouchStart } from './voice.js';
import { initSplitWidth } from './split_view.js';
import {
  fetchSystemDaemons,
  openSystemPanel,
  renderSystemView,
  stopSystemPoll,
} from './system_view.js';
import { closePlannerPanel, openPlannerPanel } from './planner_view.js';
import { paintHandoffButton } from './planner_chat.js';
import { interruptSession, resetTurnState, saveScrollPos, updateSendButton } from './running_banner.js';
import { closeFilePreview, startFileRefObserver } from './file_refs.js';
import { workbenchButtonHtml } from './workbench_panes.js';
import { startSessionNotes } from './session_notes.js';
import { mountAuthSettings } from './settings_auth.js';
import './settings_devices.js';
import './push.js';
import { mountMemoryView, showMemoryView } from './memory_view.js';
import {
  applyFeatureGates,
  closeHistoryPopover,
  copyCodeBlock,
  copyEventContent,
  dismissAuthModal,
  formatAbsTime,
  historyDayLabel,
  isMobile,
  mobileEnterChat,
  reconnectNow,
  setActiveSessionCard,
  showAPIError,
  showNetworkError,
  startSidebarTimeTick,
  stopPreviewPolling,
  stopSidebarTimeTick,
  timeAgo,
} from './utilities.js';
import { previewDiscovered, scanDiscovered } from './discovery.js';
import {
  dismissSession,
  fetchGitState,
  invalidateGitState,
  openAccessProfilePopover,
  openTuningPopover,
  renameSession,
  repaintGitChip,
} from './tuning.js';
import { navDismissPopover, navMsg, navRebuild, navShowList } from './msg_nav.js';
import {
  openProjectSettings,
  showGitRemote,
  toggleFavorite,
  toggleProjectCollapsed,
} from './sidebar_project.js';
import { backendDisplayName, backendDisplayVersion, createNewSession, doCreateSession, keyTailDisplay, saveToken, startWSAuthRetryCountdown } from './auth_modal.js';
import { accessProfileChipInfo, fetchAccessProfiles, fetchCLIBackends, soleAccessProfile } from './backend_catalog.js';
import { pendingBackendID } from './features.js';
import { handleKey, paintLost, sendMessage } from './send_message.js';
import { collectWorkspaceSessionIDs, fetchSessions, onSessionsApplied, originBadgeHtml, refreshHeaderExitChip, renderSidebar, restorePending, toggleOnlyDispatched, toggleOnlyNeedsYou, updateCardUnreadChip, updateMainState } from './session_list.js';
import { findDiscovered, isDiscoveredKey, matchProject, parseDiscoveredPid, sid } from './session_ident.js';
import { ICONS, PHONE_ICONS, iconFor } from './icons.js';
import { initLightbox } from './lightbox.js';
import './resume_state.js';
import { initMemPopover } from './mem_popover.js';
import { askAside, closeScratchDrawer, initAsideDrawer, promoteScratch } from './aside_drawer.js';
import { onSessionsRefreshed, onWorkflowSessionSwitched, renderWorkflowPanel, workflowActions } from './workflow_view.js';
// Service worker registration
if('serviceWorker' in navigator) navigator.serviceWorker.register('/sw.js').catch(()=>{});

// Collapsed project sections: Set of "node:name" keys. Persisted in
// localStorage so a user's fold state survives reloads. Toggled via the
// chevron button in the project section-header; the renderer skips emitting
// cards/empty-CTA for groups whose key is in this set.
sessionList.collapsedProjects = (function() {
  try { return new Set(JSON.parse(localStorage.getItem('nz_collapsedProjects') || '[]')); }
  catch(_) { return new Set(); }
})();
sessionList.onlyDispatched = (function() {
  try { return localStorage.getItem('nz_sidebarOnlyDispatched') === '1'; }
  catch(_) { return false; }
})();
sessionList.onlyNeedsYou = (function() {
  try { return localStorage.getItem('nz_sidebarOnlyNeedsYou') === '1'; }
  catch(_) { return false; }
})();
// selectedNode doubles as (a) the node the currently-selected session lives on
// and (b) the "view" filter applied to the sidebar session list when multiple
// nodes are connected. Persisted to localStorage so a reload keeps the user on
// the node they were browsing; validated against nodesData on every fetch so a
// removed/offline remote falls back to 'local'.
selection.node = (function() {
  try { return localStorage.getItem('nz_selectedNode') || 'local'; }
  catch(_) { return 'local'; }
})();

// Theme: 'light' / 'dark' / 'auto' (default) in localStorage('nz_theme').
// The inline early-paint applier in dashboard.html sets data-theme before
// stylesheet evaluation to avoid FOUC; CSS keys off :root[data-theme]. The
// key is raw (not lsSet's prefixed JSON) because that early script reads it.
const THEME_LS_KEY = 'nz_theme';
const THEME_ORDER = ['auto', 'light', 'dark'];
const THEME_LABELS = { auto: '跟随系统', light: '浅色', dark: '深色' };
function getCurrentTheme() {
  try {
    const t = localStorage.getItem(THEME_LS_KEY);
    if (THEME_ORDER.indexOf(t) >= 0) return t;
  } catch (_) {}
  return 'auto';
}
// applyTheme sets data-theme + writes the localStorage early-paint cache, and
// when persist is true also pushes the choice to the server (PUT /api/settings)
// so it survives a browser/device change or cache clear. localStorage stays
// the first-paint source of truth (the inline applier in dashboard.html reads
// it before any JS) — the server copy is reconciled in on load by syncThemeFromServer.
// persist defaults false so the load-time reconcile and the initial
// applyTheme(getCurrentTheme()) don't echo back to the server.
function applyTheme(theme, persist) {
  if (THEME_ORDER.indexOf(theme) < 0) theme = 'auto';
  document.documentElement.setAttribute('data-theme', theme);
  try { localStorage.setItem(THEME_LS_KEY, theme); } catch (_) {}
  syncThemeColorMeta();
  if (persist) persistTheme(theme);
}
// persistTheme writes the theme to the server, best-effort: a failure leaves
// the localStorage copy intact (still applied locally) and just surfaces a
// toast, since the change isn't lost — only un-synced to other devices.
function persistTheme(theme) {
  const headers = { 'Content-Type': 'application/json' };
  fetchJSON(NZ_CONTRACT.API.settings, { method: 'PUT', headers, body: JSON.stringify({ theme: theme }), timeoutMs: 10000 })
    .catch(function (err) {
      showToast('主题已应用，但未能保存到服务器', 'error');
    });
}
// syncThemeFromServer pulls the server-persisted theme on load and reconciles
// it with the localStorage cache. The server is the cross-device source of
// truth, so a differing server value wins and is re-applied (without
// re-persisting). On error/no-store we keep whatever localStorage gave us.
function syncThemeFromServer() {
  const headers = {};
  fetchJSON(NZ_CONTRACT.API.settings, { headers, timeoutMs: 8000 })
    .then(function (s) {
      const srv = s && s.theme;
      if (THEME_ORDER.indexOf(srv) < 0) return;       // unknown/empty → keep local
      if (srv === getCurrentTheme()) return;            // already in sync
      applyTheme(srv);                                  // server wins; persist=false
      if (ui.activeView === 'settings') renderSettingsView(); // refresh active pill if open
    })
    .catch(function () { /* offline / pre-persist server: keep localStorage */ });
}
// Keep the PWA/browser chrome (the standalone title bar, mobile status bar)
// in sync with the active theme. The manifest's static theme_color only
// covers first paint; once the page is live the resolved --nz-bg-0 is the
// source of truth, so a dark bar no longer bleeds through in light mode.
// Reads computed style after the data-theme attribute is set so 'auto' picks
// up the OS preference too.
function syncThemeColorMeta() {
  try {
    const bg = getComputedStyle(document.documentElement)
      .getPropertyValue('--nz-bg-0').trim();
    if (!bg) return;
    let meta = document.querySelector('meta[name="theme-color"]');
    if (!meta) {
      meta = document.createElement('meta');
      meta.setAttribute('name', 'theme-color');
      document.head.appendChild(meta);
    }
    meta.setAttribute('content', bg);
  } catch (_) {}
}
// In 'auto' mode the resolved bg follows the OS scheme, so re-sync when the
// system preference flips while the page is open.
try {
  if (window.matchMedia) {
    const _themeMql = window.matchMedia('(prefers-color-scheme: light)');
    const _onSchemeChange = function () {
      if (getCurrentTheme() === 'auto') syncThemeColorMeta();
    };
    if (_themeMql.addEventListener) _themeMql.addEventListener('change', _onSchemeChange);
    else if (_themeMql.addListener) _themeMql.addListener(_onSchemeChange);
  }
} catch (_) {}
document.addEventListener('DOMContentLoaded', function () {
  // Rehydrate pending-session workspaces from localStorage BEFORE the first
  // fetchSessions/send so a reload-before-first-send still carries the chosen
  // workspace. Idempotent via _pendingRestored.
  restorePending();
  applyTheme(getCurrentTheme());
  // Reconcile with the server-persisted theme (cross-device source of truth).
  // Runs after the localStorage-based applyTheme above so first paint is
  // instant and a differing server value re-applies once it resolves.
  syncThemeFromServer();
  // Activity-bar view switch (codex-style rail). Each abnav-* routes through the top-level
  // setActivityView() which toggles the matching body.nz-view-* class and
  // swaps the chat sidebar/main for the target view's panels in place.
  ['abnav-planner', 'abnav-chat', 'abnav-assets', 'abnav-files', 'abnav-cron', 'abnav-system', 'abnav-settings'].forEach(function (id) {
    const el = document.getElementById(id);
    if (el) el.addEventListener('click', function () { setActivityView(el.dataset.view); });
  });
  // Header/sidebar controls. Each bind is guarded so a missing element is a
  // no-op.
  const bindClick = function (id, fn) {
    const el = document.getElementById(id);
    if (el) el.addEventListener('click', fn);
  };
  bindClick('btn-history', function () { toggleHistory(); });
  bindClick('btn-new-session', function () { createNewSession(); });
  bindClick('btn-sidebar-toggle', function () { toggleSidebarCollapsed(); });
  // NOTE: the quick-ask form submit is NOT bound here. That form lives in
  // `#main`, which is repainted via innerHTML (mainEmptyHtml()), so its submit
  // handler is (re)bound in wireQuickAskInput() — the designated re-wire hook.
});

// setActivityView is the root view-router. It is the single owner of the
// mutually-exclusive body.nz-view-* classes and the rail button active state.
// Top-level (not closured) so openCronPanel / selectSession / openCronDetail
// can re-assert the active view.
//
// Recursion note: entering 'cron' calls openCronPanel(), which itself calls
// setActivityView('cron') when not already in cron view. We set activeView
// BEFORE dispatching, so openCronPanel's own `activeView !== 'cron'` guard is
// already false on the re-entry and the loop terminates after one hop.
const MORE_VIEWS = new Set(['files', 'assets', 'system']);
const ACTIVITY_VIEWS = ['planner', 'chat', 'assets', 'files', 'cron', 'system', 'settings'];
function setActivityView(view) {
  if (ACTIVITY_VIEWS.indexOf(view) === -1) view = 'chat';
  dropSheet();
  if (view === ui.activeView) return;
  const prev = ui.activeView;
  // Read the draft while the composer is still rendered (saveDraft).
  if (prev === 'chat') saveDraft();
  ui.activeView = view;
  // A session picked on the Planner page sets it again (selectSession).
  selection.fromPlanner = false;
  // Rail button active / aria-pressed state.
  [['abnav-planner', 'planner'], ['abnav-chat', 'chat'], ['abnav-assets', 'assets'], ['abnav-files', 'files'], ['abnav-cron', 'cron'], ['abnav-system', 'system'], ['abnav-settings', 'settings']]
    .forEach(function (pair) {
      const el = document.getElementById(pair[0]);
      // A phone enters these three from 更多 (设置), whose tab stays lit.
      const on = pair[1] === view || (pair[1] === 'settings' && MORE_VIEWS.has(view) && isMobile());
      if (el) { el.classList.toggle('active', on); el.setAttribute('aria-pressed', String(on)); }
    });
  // Mutually-exclusive view classes. 'chat' clears all of them.
  document.body.classList.toggle('nz-view-assets', view === 'assets');
  document.body.classList.toggle('nz-view-files', view === 'files');
  document.body.classList.toggle('nz-view-cron', view === 'cron');
  document.body.classList.toggle('nz-view-system', view === 'system');
  document.body.classList.toggle('nz-view-settings', view === 'settings');
  document.body.classList.toggle('nz-view-planner', view === 'planner');
  // Keep the [hidden] attr in sync with CSS for the always-resident containers
  // (asset_browser.js manages its own hidden flags on show/hide).
  const cm = document.getElementById('cron-main');
  if (cm) cm.hidden = view !== 'cron';
  const sm = document.getElementById('settings-main');
  if (sm) sm.hidden = view !== 'settings';
  const sysm = document.getElementById('system-main');
  if (sysm) sysm.hidden = view !== 'system';
  const plm = document.getElementById('planner-main');
  if (plm) plm.hidden = view !== 'planner';
  // Tear down the previous view if it owns external state.
  if (prev === 'assets' && view !== 'assets' && nzViews.asset) nzViews.asset.hide();
  if (prev === 'files' && view !== 'files' && nzViews.files) nzViews.files.hide();
  if (prev === 'system' && view !== 'system') stopSystemPoll();
  if (prev === 'planner' && view !== 'planner') {
    closePlannerPanel();
    // A ↗ 追问 on a Planner reply opens the drawer here; it is fixed and
    // would float over the next view.
    closeScratchDrawer();
  }
  // Leaving chat: close any docked preview / 追问 drawer. They are position:fixed
  // siblings of .container with no nz-view-* hide rule, so without this they
  // float over the assets/cron/settings view and leave the split padding
  // reserved. Both close paths run splitDock.exit, clearing nz-split-open.
  if (prev === 'chat' && view !== 'chat') {
    closeFilePreview();
    closeScratchDrawer();
  }
  // Enter the target view.
  if (view === 'assets') { if (nzViews.asset) nzViews.asset.show(); }
  else if (view === 'files') { if (nzViews.files) nzViews.files.show(); }
  else if (view === 'cron') { nzBus.dispatchEvent(new CustomEvent('cron:open-panel')); }
  else if (view === 'system') { openSystemPanel(); }
  else if (view === 'settings') { renderSettingsView(); showMemoryView(); }
  else if (view === 'planner') { openPlannerPanel(); }
}

// reconcileMainStateAfterPoll brings the open session's banner and send/stop
// buttons to the REST state when a session_state push was missed. With the
// socket down REST is the only source and always wins. Over a live socket only
// the finished direction applies (no optimistic running window is open: a
// terminal 'result' or 'ready' push was dropped), as running is the push side's
// job; a poll sent before the key's latest push keeps the pushed state
// (mergeBackendSessions), so only a later poll heals a dropped push.
function reconcileMainStateAfterPoll(wsConnected) {
  if (!selection.key) return;
  const sKey = sid(selection.key, selection.node);
  const sd = sessionList.sessionsData[sKey];
  if (sd && (!wsConnected || (sd.state !== 'running' && !perSession.optimisticRunning[sKey]))) {
    // updateSendButton is not idempotent ('running' re-seeds agent rows,
    // 'ready' resets turn state and scroll) and this runs every 5 s under
    // fallback: re-apply only what differs from the last applied state.
    // The exit chip is idempotent and the poll may bring the death_detail a
    // 'dead' push left out, so it repaints either way.
    const applied = selection.lastAppliedMainState;
    if (!(applied && applied.key === sKey && applied.state === sd.state)) {
      updateMainState(sd.state);
    } else {
      refreshHeaderExitChip(sd.state);
    }
  } else if (sd && wsConnected && sd.state === 'running') {
    // A dropped 'running' push: the sidebar paints running from REST while
    // the banner, which only the push flips to running, stays idle. Heal it
    // only while the banner is fully hidden, so a banner that is correctly
    // showing (live activity, background agents) never flickers.
    const banner = document.getElementById('running-banner');
    if (banner && banner.classList.contains('nz-hidden')) {
      updateMainState('running');
    }
  }
}
onSessionsApplied(reconcileMainStateAfterPoll);
onSessionsApplied(() => { if (selection.key) updateHeaderCLI(); });
onSessionsApplied(onSessionsRefreshed);
// The chip shows for a session the list holds (custody.coverable).
onSessionsApplied(paintCustodyChip);
// A dispatched session's task badge: a session listed later gets it.
onSessionsApplied(paintTaskHeader);

// --- History Popover ---


document.addEventListener('click', function(e) {
  if (ui.activePopover && !ui.activePopover.contains(e.target) && !e.target.closest('#btn-history')) {
    closeHistoryPopover();
  }
});

// escHistoryPopover closes it on Esc, and the focus inside it goes back to its
// button, not to the page's start. An item picked leaves the focus to the
// session it opens.
function escHistoryPopover() {
  const held = ui.activePopover.contains(document.activeElement);
  closeHistoryPopover();
  if (held) document.getElementById('btn-history')?.focus({ preventScroll: true });
}

function toggleHistory() {
  if (ui.activePopover) { closeHistoryPopover(); return; }

  // Show all filesystem history sessions, deduplicated against workspace.
  // Includes prev_session_ids so that earlier links in a resumed-chain
  // session don't appear twice (once in the sidebar, once in history).
  const workspaceIDs = collectWorkspaceSessionIDs(sessionList.allSessionsCache);
  const merged = sessionList.historySessionsData
    .filter(r => !workspaceIDs.has(r.session_id))
    .map(r => ({
      key: '_history:' + r.session_id, node: 'local', source: 'recent',
      session_id: r.session_id, last_active: r.last_active || 0,
      retired_at: r.retired_at || 0,
      prompt: r.last_prompt || '',
      project: r.project || matchProject(r.workspace), tool: '',
    }));
  // Newest first by when the session left the sidebar (retired_at, unix ms);
  // one this process never saw retire sorts by its transcript's last write.
  merged.sort((a, b) => (b.retired_at || b.last_active) - (a.retired_at || a.last_active));

  const popover = document.createElement('div');
  popover.className = isMobile() ? 'history-sheet' : 'history-popover';
  // The header's count chip and filter input re-render the items through
  // applyHistoryFilter(merged, query): an O(N) scan of ≤200 entries per key.
  popover.innerHTML =
    '<div class="history-popover-header">' +
      '<span>历史 <span class="hp-count" id="hp-count">(' + merged.length + ')</span></span>' +
      '<span class="hp-subtitle">侧栏为当前活跃会话，此处为全部历史会话</span>' +
    '</div>' +
    (merged.length > 0
      ? '<div class="history-popover-search">' +
          '<input type="text" id="hp-search" class="hp-search-input" placeholder="搜索提示词、项目或回复…" autocomplete="off" spellcheck="false" />' +
        '</div>'
      : '') +
    '<div class="history-popover-items" id="hp-items"></div>';
  if (isMobile()) {
    popover.innerHTML = '<div class="sheet-handle"></div>' + popover.innerHTML;
  }
  // Backdrop: captures outside clicks explicitly (so clicking a covered
  // control like the node switcher dismisses the popover cleanly instead of
  // being silently swallowed) and gives a "a layer is open" cue. The mobile
  // sheet gets a dimmed variant; the desktop popover stays transparent so it
  // reads as a lightweight popover, not a blocking modal.
  const backdrop = document.createElement('div');
  backdrop.className = isMobile() ? 'history-backdrop is-sheet' : 'history-backdrop';
  backdrop.addEventListener('click', closeHistoryPopover);
  ui.activePopoverBackdrop = backdrop;
  document.body.appendChild(backdrop);

  ui.activePopover = popover;
  document.body.appendChild(popover);
  // ↑↓ walk the search box and the results; Tab stays inside, as the
  // popover covers what is behind it (Esc closes it).
  popover.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp' && e.key !== 'Tab') return;
    const stops = [...popover.querySelectorAll('#hp-search, .history-popover-item')];
    const i = stops.indexOf(document.activeElement);
    if (!stops.length || (i < 0 && e.key !== 'Tab')) return;
    e.preventDefault();
    const step = (e.key === 'ArrowUp' || (e.key === 'Tab' && e.shiftKey)) ? -1 : 1;
    const n = e.key === 'Tab' ? (i + step + stops.length) % stops.length : Math.max(0, Math.min(stops.length - 1, i + step));
    stops[n].focus();
  });

  if (!isMobile()) {
    const btn = document.getElementById('btn-history');
    const rect = btn.getBoundingClientRect();
    popover.style.position = 'fixed';
    popover.style.top = (rect.bottom + 4) + 'px';
    popover.style.right = (window.innerWidth - rect.right) + 'px';
    popover.style.maxHeight = Math.min(500, window.innerHeight - rect.bottom - 16) + 'px';
  }

  // Paint initial list (empty query = show everything).
  applyHistoryFilter(merged, '');

  // Wire search input. Setting `oninput` via property rather than HTML
  // attribute keeps the handler isolated from any CSP tightening that
  // might disable inline event handlers on the items HTML.
  const searchInput = document.getElementById('hp-search');
  if (searchInput) {
    replySearch.q = '';
    replySearch.hits = [];
    searchInput.addEventListener('input', e => {
      applyHistoryFilter(merged, e.target.value);
      scheduleReplySearch(merged, e.target.value);
    });
    // The global Esc handler skips a focused input, and this one has the
    // focus from the moment the popover opens.
    searchInput.addEventListener('keydown', e => {
      if (e.key === 'Escape' && !isComposingKey(e)) { e.preventDefault(); escHistoryPopover(); }
      // Enter opens the first match, as a click on it would.
      if (e.key === 'Enter' && !isComposingKey(e)) {
        const first = popover.querySelector('.history-popover-item');
        if (first) { e.preventDefault(); first.click(); }
      }
    });
    // Auto-focus on desktop only; mobile focus pops the keyboard and
    // pushes the sheet up, which is annoying if the user just wanted to
    // eyeball the list.
    if (!isMobile()) {
      setTimeout(() => searchInput.focus(), 50);
    }
  }
}

// Reply search (A9): the gateway searches the replies of every session's
// last turns (GET /api/sessions/history?q=). Prompt and project are still
// matched here, so a keystroke paints at once and the reply hits join when
// they arrive.
const REPLY_SEARCH_MIN = 2;
const REPLY_SEARCH_DELAY_MS = 250;
const replySearch = { q: '', hits: [], timer: 0, ctrl: null };

function scheduleReplySearch(merged, query) {
  clearTimeout(replySearch.timer);
  // A newer query supersedes the one in flight: aborting it ends its
  // transcript reads on the gateway too.
  if (replySearch.ctrl) { replySearch.ctrl.abort(); replySearch.ctrl = null; }
  const q = (query || '').trim();
  if ([...q].length < REPLY_SEARCH_MIN) return;
  replySearch.timer = setTimeout(async () => {
    const ctrl = new AbortController();
    replySearch.ctrl = ctrl;
    let resp;
    try {
      resp = await fetchJSON(NZ_CONTRACT.API.sessions_history + '?q=' + encodeURIComponent(q), { timeoutMs: 5000, signal: ctrl.signal });
    } catch {
      return; // the prompt / project matches stay as painted
    }
    const input = document.getElementById('hp-search');
    if (!ui.activePopover || !input || input.value.trim() !== q) return;
    replySearch.q = q;
    replySearch.hits = (resp && resp.hits) || [];
    applyHistoryFilter(merged, q);
  }, REPLY_SEARCH_DELAY_MS);
}

// replyHits splits the hits of query's reply search into the sidebar
// sessions still listed and a history session_id → hit map.
function replyHits(query) {
  const live = [];
  const byHistory = new Map();
  const q = (query || '').trim();
  if (!q || q !== replySearch.q) return { live, byHistory };
  for (const h of replySearch.hits) {
    if (h.key) {
      if (sessionList.sessionsData[sid(h.key, 'local')]) live.push(h);
    } else if (h.session_id) {
      byHistory.set(h.session_id, h);
    }
  }
  return { live, byHistory };
}

// snippetHtml is a hit's sentence with the query marked.
function snippetHtml(text, query) {
  const q = query.trim().toLowerCase();
  const lower = text.toLowerCase();
  let out = '';
  let at = 0;
  for (let i = q ? lower.indexOf(q) : -1; i !== -1; i = lower.indexOf(q, at)) {
    out += esc(text.slice(at, i)) + '<mark>' + esc(text.slice(i, i + q.length)) + '</mark>';
    at = i + q.length;
  }
  return '<div class="hp-snippet">' + out + esc(text.slice(at)) + '</div>';
}

// hitAttrs carries the reply a hit names onto its row; hitTarget reads it back.
function hitAttrs(h) {
  return h ? ' data-time="' + escAttr(String(h.time || 0)) + '" data-uuid="' + escAttr(h.uuid || '') + '"' : '';
}
function hitTarget(el) {
  return el.dataset.time ? { time: el.dataset.time, uuid: el.dataset.uuid || '' } : null;
}

function liveHitHtml(h, query) {
  const s = sessionList.sessionsData[sid(h.key, 'local')];
  const title = s.user_label || s.last_prompt || '';
  return '<button type="button" class="history-popover-item" data-action="history-jump" data-key="' + escAttr(h.key) + '"' + hitAttrs(h) + '>' +
    (title ? '<div class="hp-prompt" title="' + escAttr(title) + '">' + esc(title) + '</div>' : '<div class="hp-prompt nz-dim">未命名</div>') +
    snippetHtml(h.snippet, query) +
    (h.time ? '<div class="hp-meta"><span title="' + escAttr(formatAbsTime(h.time)) + '">' + timeAgo(h.time) + '</span></div>' : '') +
    '</button>';
}

// revealEvent scrolls the opened session to the reply a hit names once its
// events paint (by data-uuid, else data-time) and flashes it. The opening page
// holds only the last few dozen bubbles, so a reply older than its head is
// paged in with "load earlier" (at most REVEAL_PAGES pages); a reply that
// never shows leaves the session at its own scroll, with a toast.
const REVEAL_TRIES = 20;
const REVEAL_MS = 250;
const REVEAL_PAGES = 10;
function revealEvent(target) {
  if (!target) return;
  const key = selection.key;
  const time = Number(target.time) || 0;
  const byUuid = target.uuid ? '#events-scroll .event[data-uuid="' + CSS.escape(target.uuid) + '"]' : '';
  const byTime = '#events-scroll .event[data-time="' + CSS.escape(String(target.time)) + '"]';
  let tries = 0, pages = 0;
  const look = async () => {
    if (selection.key !== key) return;
    const el = (byUuid && document.querySelector(byUuid)) || document.querySelector(byTime);
    if (!el) {
      if (pages < REVEAL_PAGES && olderThanHead(time)) {
        pages++;
        const cursor = transcript.oldestFetchedEventTime;
        await loadEarlierEvents(1);
        if (transcript.oldestFetchedEventTime !== cursor) { look(); return; }
      }
      if (++tries < REVEAL_TRIES) setTimeout(look, REVEAL_MS);
      else showToast('没找到那条回复，它可能已不在这个会话的记录里');
      return;
    }
    el.scrollIntoView({ block: 'center' });
    el.classList.add('nav-highlight');
    setTimeout(() => el.classList.remove('nav-highlight'), 1600);
  };
  look();
}

// olderThanHead reports a time before the first rendered bubble of a pane
// that can still load earlier events.
function olderThanHead(time) {
  const btn = document.getElementById('earlier-events-btn');
  const head = Number(document.querySelector('#events-scroll > .event')?.getAttribute('data-time') || 0);
  return !!btn && btn.dataset.state === 'ready' && head > 0 && time > 0 && time < head;
}

function jumpToHit(key, target) {
  if (ui.activeView !== 'chat') setActivityView('chat');
  selectSession(key, 'local');
  revealEvent(target);
}

// filterHistoryEntries: case-insensitive substring match against (prompt,
// project), plus the sessions whose replies matched (byHistory). Empty query
// returns the full list.
function filterHistoryEntries(merged, query, byHistory) {
  const q = (query || '').trim().toLowerCase();
  if (!q) return merged;
  return merged.filter(s => {
    if (byHistory && byHistory.has(s.session_id)) return true;
    const p = (s.prompt || '').toLowerCase();
    if (p.indexOf(q) !== -1) return true;
    const proj = (s.project || '').toLowerCase();
    if (proj.indexOf(q) !== -1) return true;
    return false;
  });
}

// applyHistoryFilter renders the filtered subset into the popover and
// updates the count chip. Separated from the render so the search input
// handler can call it without rebuilding the popover shell on every
// keystroke.
function applyHistoryFilter(merged, query) {
  const itemsEl = document.getElementById('hp-items');
  const countEl = document.getElementById('hp-count');
  if (!itemsEl) return;
  const { live, byHistory } = replyHits(query);
  const filtered = filterHistoryEntries(merged, query, byHistory);
  if (countEl) {
    // "Filtered" count uses the x/total shape so the user knows the
    // denominator hasn't shrunk — e.g. "(3 / 47)" after typing. When
    // the query is empty keep the compact "(47)" form. Decide on the same
    // trimmed query filterHistoryEntries matches on (whitespace-only input is
    // not a filter, so no "(N / N)"). The 当前会话 hits are not history and
    // are not counted.
    countEl.textContent = (query || '').trim()
      ? '(' + filtered.length + ' / ' + merged.length + ')'
      : '(' + merged.length + ')';
  }
  if (merged.length === 0 && live.length === 0) {
    itemsEl.innerHTML = '<div class="history-popover-empty">还没有历史<br><span class="hp-empty-hint">发起对话后，历史记录会出现在这里</span></div>';
    return;
  }
  if (filtered.length === 0 && live.length === 0) {
    itemsEl.innerHTML = '<div class="history-popover-empty">没有匹配的历史<br><span class="hp-empty-hint">调整关键词，或清空搜索框查看全部</span></div>';
    return;
  }
  // The sidebar's sessions whose replies matched lead, under their own header.
  const liveHtml = live.length
    ? '<div class="hp-day-header">当前会话</div>' + live.map(h => liveHitHtml(h, query)).join('')
    : '';
  // Group by day ("今天" / "昨天" / locale date), recomputed on filter, and by
  // the SAME key the list is sorted on (retired_at || last_active) so days
  // never interleave.
  let currentDay = '';
  itemsEl.innerHTML = liveHtml + filtered.map(s => {
    let dayHeader = '';
    const groupTs = s.retired_at || s.last_active;
    if (groupTs) {
      const d = new Date(groupTs);
      const dayStr = historyDayLabel(d);
      if (dayStr !== currentDay) {
        currentDay = dayStr;
        dayHeader = '<div class="hp-day-header">' + esc(dayStr) + '</div>';
      }
    }
    const ago = s.last_active ? timeAgo(s.last_active) : '';
    const abs = s.last_active ? formatAbsTime(s.last_active) : '';
    const hit = byHistory.get(s.session_id);
    return dayHeader +
      '<button type="button" class="history-popover-item" data-sid="' + escAttr(s.session_id) + '" data-action="history-resume"' + hitAttrs(hit) + '>' +
      (s.prompt ? '<div class="hp-prompt" title="' + escAttr(s.prompt) + '">' + esc(s.prompt) + '</div>' : '<div class="hp-prompt nz-dim">未命名</div>') +
      (hit ? snippetHtml(hit.snippet, query) : '') +
      '<div class="hp-meta">' +
        (s.project ? '<span class="hp-project">' + esc(s.project) + '</span><span class="hp-dot">&middot;</span>' : '') +
        (ago ? '<span' + (abs ? ' title="' + escAttr(abs) + '"' : '') + '>' + ago + '</span>' : '') +
      '</div>' +
      '</button>';
  }).join('');
}

// Keyboard activation for role=listitem session cards.
function sessionCardKey(card, e) {
  if (e.key !== 'Enter' && e.key !== ' ') return;
  if (e.target.closest('.btn-dismiss')) return;
  e.preventDefault();
  selectSession(card.dataset.key, card.dataset.node || 'local');
}

// resumeRecentSession resumes a history session and, for a reply-search
// hit, scrolls to the reply (target: {time, uuid}).
function resumeRecentSession(sessionId, target) {
  const found = sessionList.historySessionsData.find(r => r.session_id === sessionId);
  resumeRecentById(sessionId, found ? found.workspace : '', found ? (found.last_prompt || '') : '', target);
}

async function resumeRecentById(sessionId, workspace, lastPrompt, target) {
  // Guard: if already resuming this session, find the managed key and select it
  for (const s of sessionList.allSessionsCache) {
    if (s.session_id === sessionId) { selectSession(s.key, s.node || 'local'); revealEvent(target); return; }
  }

  try {
    const headers = {'Content-Type': 'application/json'};
    const r = await fetch(NZ_CONTRACT.API.sessions_resume, {
      method: 'POST', headers,
      body: JSON.stringify({session_id: sessionId, workspace: workspace || '', last_prompt: lastPrompt || ''})
    });
    if (!r.ok) {
      const raw = await r.text().catch(() => '');
      showAPIError('恢复会话', r.status, raw);
      return;
    }
    const data = await r.json();
    const key = data.key;
    if (!key) return;

    openFreshSession(key, { session_id: sessionId, workspace, last_prompt: lastPrompt });
    previewRecentSession(key, sessionId, workspace);
    revealEvent(target);
  } catch (e) {
    showNetworkError('恢复会话', e);
  }
}

// freshSeeds holds, per sid, the stand-in row of a session the server has
// just made (a resume, a promoted 追问) while the refresh that lists it is
// out. A poll sent before the server made it answers without the key; with
// the seed kept the open session's card does not vanish under it.
const freshSeeds = new Map();

// openFreshSession opens a session the server has just made as soon as its
// key is known, before the sidebar lists it: a seed row from what the caller
// knows (seed: session_id, workspace, last_prompt) gives the header its title
// and the sidebar its card, and the refresh's row replaces it. A key the
// sidebar already holds opens as it is.
function openFreshSession(key, seed) {
  const sKey = sid(key, 'local');
  const row = sessionList.sessionsData[sKey] ? null : freshRow(key, seed || {});
  if (row) {
    sessionList.sessionsData[sKey] = row;
    freshSeeds.set(sKey, row);
    paintFreshSeeds();
  }
  selectSession(key, 'local');
  // A zero version makes the refresh bypass the ETag and the unchanged
  // short-circuit, so it repaints with the new key.
  sessionList.lastVersion = 0;
  fetchSessions().finally(() => {
    freshSeeds.delete(sKey);
    // The header was drawn from the seed; the server's row (model, CLI,
    // title) shows once the refresh put it in place.
    if (row && sessionList.sessionsData[sKey] !== row && selection.key === key && selection.node === 'local') renderMainHeader();
  });
}

function freshRow(key, seed) {
  const parts = key.split(':');
  const ws = seed.workspace || serverInfo.defaultWorkspace || '';
  // Same project / project_fallback shape as the server's, so the card
  // lands in the group the refresh keeps it in.
  const project = matchProject(ws);
  const base = ws.replace(/\/+$/, '').split('/').pop() || '';
  const now = Date.now();
  return {
    key, node: 'local', state: 'ready', source: 'managed', seed: true,
    platform: parts[0] || 'dashboard', agent: parts[3] || 'general',
    workspace: ws, session_id: seed.session_id || '', last_prompt: seed.last_prompt || '', last_response: '',
    created_at: now, last_active: now,
    project: project || base, project_fallback: !project && !!base,
    cli_name: serverInfo.defaultCLIName, cli_version: serverInfo.defaultCLIVersion,
  };
}

// paintFreshSeeds adds to the sidebar each seed its last payload lacks. A
// session removed meanwhile (dismissManaged drops its row and marks the key)
// stays out: the payload lacks it for that reason, not for being stale. An
// undo puts the row back, and the seed with it.
function paintFreshSeeds() {
  const data = sessionList.lastSidebarData;
  if (!data || freshSeeds.size === 0) return;
  const listed = new Set((data.sessions || []).map(s => sid(s.key, s.node || 'local')));
  const missing = [...freshSeeds.keys()]
    .filter(k => !listed.has(k) && !sessionList.optimisticDeleteKeys.has(k) && sessionList.sessionsData[k])
    .map(k => sessionList.sessionsData[k]);
  if (missing.length === 0) return;
  // The sidebar search repaints from lastSidebarData: it keeps the seed too.
  sessionList.lastSidebarData = Object.assign({}, data, { sessions: (data.sessions || []).concat(missing) });
  renderSidebar(sessionList.lastSidebarData);
}
onSessionsApplied(paintFreshSeeds);

async function previewRecentSession(expectedKey, sessionId, cwd) {
  try {
    const headers = {};
    // Pass cwd (the resumed session's workspace) so the backend hits the
    // O(1) CWD-derived path lookup and skips the findSessionJSONL negative
    // cache — see previewDiscovered for the full rationale.
    const cwdParam = cwd ? '&cwd=' + encodeURIComponent(cwd) : '';
    // 5s timeout — this is a best-effort snapshot after resume; if the
    // backend stalls, drop the preview rather than hang.
    let entries;
    try {
      entries = await fetchJSON(NZ_CONTRACT.API.discovered_preview + '?session_id=' + encodeURIComponent(sessionId) + cwdParam, { headers, timeoutMs: 5000 });
    } catch (err) {
      if (err.status) return;
      throw err;
    }
    if (selection.key !== expectedKey) return; // user navigated away
    if (!entries || entries.length === 0) return;
    renderEvents(entries);
  } catch (e) {
    console.error('previewRecentSession:', e);
  }
}

// CHEATSHEET_ENTRIES is the single source of truth for the shortcut modal;
// `keys` render as <kbd> chips joined by "+". Rows promise working UX only.
// '斜杠命令' lists exactly what turn.Parse handles in sessionSend (send.go);
// the IM-only section mirrors internal/dispatch/commands.go.
// TestCheatsheetDashboardSlashCommandsAreRecognised pins the split.
const CHEATSHEET_ENTRIES = [
  { section: '会话' },
  { keys: ['Cmd/Ctrl', '1'], alt: ['Cmd/Ctrl', '9'], desc: '切换到项目组内第 N 个会话' },
  { keys: ['Cmd/Ctrl', '↑'], alt: ['Cmd/Ctrl', '↓'], desc: '上/下一会话（同项目组内）' },
  { keys: ['Cmd/Ctrl', 'K'], desc: '打开新建会话面板（最近使用置顶）' },
  { keys: ['Alt', 'N'], desc: '新建会话' },
  { keys: ['Alt', 'P'], desc: '打开 / 收起 Planner 抽屉' },
  { section: '消息' },
  { keys: ['Enter'], desc: '发送消息' },
  { keys: ['Shift', 'Enter'], desc: '输入框内换行' },
  { keys: ['Esc', 'Esc'], desc: '双击 Esc 打断当前运行中的回复' },
  { keys: ['Alt', '↑'], alt: ['Alt', '↓'], desc: '跳到上/下一条消息' },
  { keys: ['Esc'], desc: '关闭弹窗 / 关闭历史面板' },
  { section: '斜杠命令' },
  { keys: ['/new'], desc: '重置当前会话（不带参数；/new <agent> 在这里会当普通消息发送）' },
  { keys: ['/clear'], desc: '重置当前会话（同 /new）' },
  { keys: ['/urgent'], desc: '/urgent <消息> 中断当前回复并优先发送（正在运行的工具需先结束；需后端支持抢占）' },
  { section: '斜杠命令（仅 IM 平台）' },
  { keys: ['/new <agent>'], desc: '重置指定 agent 的对话（如 /new review 对应 code-reviewer）' },
  { keys: ['/cd'], desc: '切换工作目录（/cd <path>；受 session.cwd 的 allowed_root 限制）' },
  { keys: ['/pwd'], desc: '显示当前工作目录' },
  { keys: ['/project'], desc: '绑定会话到项目（/project <name> 或 /project off 解绑）' },
  { keys: ['/cron'], desc: '定时任务：/cron add [--keep-context] "<schedule>" <prompt> · /cron list · /cron del|pause|resume <id> · /cron mode <id> fresh|keep' },
  { keys: ['/help'], desc: '显示可用命令' },
  { keys: ['/stop'], desc: '中断当前回复（保留排队消息）；dashboard 上用双击 Esc' },
  { section: '上传' },
  { keys: ['📎'], desc: '点击输入栏左侧图标选图（单文件最多 40MB，总计 20 张）' },
  { keys: ['拖拽'], desc: '把图片拖入输入区，边框变蓝即可放下上传' },
  { section: '帮助' },
  { keys: ['?'], desc: '打开本快捷键面板' },
];

// renderCheatsheetHTML returns an HTML string; esc-safe because every
// piece of user-visible text originates from CHEATSHEET_ENTRIES (static
// const). kbd chips are literal HTML but the content is whitelisted.
function renderCheatsheetHTML() {
  let rows = '';
  for (const entry of CHEATSHEET_ENTRIES) {
    if (entry.section) {
      rows += '<div class="ks-section">' + esc(entry.section) + '</div>';
      continue;
    }
    let keysHTML = entry.keys.map(k => '<kbd>' + esc(k) + '</kbd>').join(' + ');
    if (entry.alt) {
      keysHTML += ' / ' + entry.alt.map(k => '<kbd>' + esc(k) + '</kbd>').join(' + ');
    }
    rows += '<div class="ks-keys">' + keysHTML + '</div>';
    rows += '<div class="ks-desc">' + esc(entry.desc) + '</div>';
  }
  return rows;
}

// showCheatsheet opens the shortcut modal. Reuses .modal-overlay + trapFocus
// so Esc-to-close and focus trapping come for free. Idempotent: a second
// call while the modal is open is a no-op.
function showCheatsheet() {
  if (document.querySelector('.modal-overlay.cheatsheet-overlay')) return;
  const overlay = document.createElement('div');
  overlay.className = 'modal-overlay cheatsheet-overlay';
  overlay.innerHTML =
    '<div class="modal cheatsheet" role="dialog" aria-modal="true" aria-label="键盘快捷键">' +
      '<h3>键盘快捷键</h3>' +
      '<div class="ks-sub">按 <kbd>?</kbd> 可随时打开本面板，<kbd>Esc</kbd> 关闭。</div>' +
      '<div class="ks-grid">' + renderCheatsheetHTML() + '</div>' +
      '<div class="modal-btns">' +
        '<button type="button" class="primary" data-action="cheatsheet-dismiss">好的</button>' +
      '</div>' +
    '</div>';
  overlay.addEventListener('click', e => {
    if (e.target === overlay) dismissCheatsheet();
  });
  document.body.appendChild(overlay);
  trapFocus(overlay);
}

function dismissCheatsheet() {
  const ov = document.querySelector('.modal-overlay.cheatsheet-overlay');
  if (ov) ov.remove();
}

// Global "?" shortcut: open the cheatsheet when not typing in an input
// and no other modal is already open. The same Shift+/ also fires "?"
// on US layouts, so the `key === '?'` check covers both.
document.addEventListener('keydown', function(e) {
  if (e.key !== '?') return;
  const tag = (e.target.tagName || '').toLowerCase();
  if (tag === 'input' || tag === 'textarea' || e.target.isContentEditable) return;
  // Don't stack cheatsheet on top of another modal — let Esc chain first.
  if (document.querySelector('.modal-overlay, .cmd-palette-overlay')) return;
  if (e.metaKey || e.ctrlKey || e.altKey) return;
  e.preventDefault();
  showCheatsheet();
});

// Cmd/Ctrl+K opens the command palette. Fires even from inside the message
// input / textareas because switching sessions mid-typing is a common
// flow; the palette's trapFocus and input field take over focus so the
// prior draft remains saved via sessionDrafts per selectSession contract.
// Skips when another modal/palette is already open so repeated Cmd+K
// doesn't stack overlays.
document.addEventListener('keydown', function(e) {
  if (!(e.metaKey || e.ctrlKey) || e.key !== 'k') return;
  if (document.querySelector('.modal-overlay, .cmd-palette-overlay')) return;
  e.preventDefault();
  createNewSession();
});

// Global Esc: close the voice overlay, the history popover, the nav list and
// cron's inline expand / drawer when no modal or input has focus. Four
// independent ifs, not else-if: one Esc closes every one that is open. cron
// goes through nzViews.cron; its own priority (expanded row before drawer)
// lives in cron_view.js's cronEscClose.
document.addEventListener('keydown', function(e) {
  if (e.key !== 'Escape' || isComposingKey(e)) return;
  // Overlays with their own Esc trapFocus handling take precedence.
  if (document.querySelector('.modal-overlay, .cmd-palette-overlay')) return;
  const tag = (e.target.tagName || '').toLowerCase();
  // The history popover's own search box closes it too, as a drawer's would.
  const inPopover = !!(ui.activePopover && ui.activePopover.contains(e.target));
  if (!inPopover && (tag === 'input' || tag === 'textarea' || e.target.isContentEditable)) return;
  let closed = false;
  if (escCloseVoiceOverlay()) closed = true;
  if (ui.activePopover) { escHistoryPopover(); closed = true; }
  if (document.getElementById('nav-list-popover')) { navDismissPopover(); closed = true; }
  if (nzViews.cron && nzViews.cron.escClose()) { closed = true; }
  if (closed) e.preventDefault();
});

function selectSession(key, node) {
  // Even for the session already open: a link to it has something to show.
  dropSheet();
  node = node || 'local';
  resetTurnState();
  // Close any open agent drill-in view before the selectedKey flips. Its pane
  // is the agent's: the session keeps the scroll snapshot switchTo took on the
  // way in.
  const drilledIn = !!nzViews.agent?.activeTaskID();
  if (nzViews.agent) nzViews.agent.onSessionSwitch();
  // Recent session card click → trigger resume flow
  // Discovered session card click → trigger preview flow
  // Save the current session's draft and attachments before switching
  // 同时快照当前会话的滚动位置，回来时恢复
  if (selection.key && !drilledIn) saveScrollPos(selection.key, selection.node);
  stashComposer();
  if (isDiscoveredKey(key)) {
    const d = findDiscovered(parseDiscoveredPid(key), node);
    if (d) {
      // Same as the managed path below — leave assets/cron/settings
      // first, or the preview panel is written into a hidden #main while the
      // previous session has already been unsubscribed.
      if (ui.activeView !== 'chat') setActivityView('chat');
      previewDiscovered(d.session_id, d.cwd, d.pid, d.proc_start_time || 0, d.node || '', d.type_label || '');
      return;
    }
  }
  selection.pendingDiscovered = null;
  // Picking a session returns to the chat view from any other top-level view
  // (assets / cron / settings). This restores the chat sidebar+main, hides the
  // other view's panels, and flips activeView back to 'chat' so renderMainShell
  // (which writes #main) is visible and any in-flight cron repaint is suppressed.
  const fromPlanner = ui.activeView === 'planner';
  if (ui.activeView !== 'chat') setActivityView('chat');
  selection.fromPlanner = fromPlanner;
  const prevKey = selection.key;
  const prevNode = selection.node;
  selection.key = key;
  selection.node = node;
  selection.lastAppliedMainState = null; // #2431: new session → first poll must reconcile
  if (prevKey && (prevKey !== key || prevNode !== node)) onWorkflowSessionSwitched(sid(prevKey, prevNode));
  if (prevKey !== key || prevNode !== node) nzBus.dispatchEvent(new CustomEvent('session:select'));
  // Opening a card counts as "reading" it — clear the chat-style unread chip
  // before the DOM toggle below so the next render reflects a zeroed state.
  const selSid = sid(key, node);
  if (perSession.unread[selSid]) {
    delete perSession.unread[selSid];
  }
  // Opening a session on another node retargets dispatch (selectedNode drives
  // the dispatch node + main header). The sidebar no longer filters by node,
  // so there is no list to re-render — just persist the new target.
  if (prevNode !== selection.node) {
    try { localStorage.setItem('nz_selectedNode', selection.node); } catch(_) {}
  }
  transcript.lastEventTime = 0;
  transcript.lastRenderedEventTime = 0;
  transcript.oldestFetchedEventTime = 0;
  transcript.autoPageBackCount = 0; // reset the blank-page recovery budget per session
  // Invalidate any in-flight "load earlier" page of the previous session and
  // free the flag so the new session can page back immediately.
  transcript.earlierGen++;
  transcript.earlierLoading = false;
  mobileEnterChat();
  stopPreviewPolling();
  const activeCard = setActiveSessionCard(key, node);
  if (activeCard) updateCardUnreadChip(activeCard, 0);
  renderMainShell();
  fetchSessionRuns(key, node); // populate the run-history timeline (best-effort)
  fetchGitState(key, node); // populate the branch / worktree chip (best-effort)
  navRebuild(); // clear stale nav state before async events arrive
  restoreComposer();
  paintLost(); // a session that never came to be has no history frame to paint them

  const changed = prevKey !== key || prevNode !== node;
  if (wsm.isConnected()) {
    if (changed) sessionStream.unsubscribe();
    sessionStream.lastEventTimeWs = 0;
    sessionStream.subscribe(key, node);
    if (timers.events) { clearInterval(timers.events); timers.events = null; }
  } else {
    fetchEvents(true);
    if (timers.events) clearInterval(timers.events);
    timers.events = setInterval(() => fetchEvents(false), 1000);
  }
}

// --- Markdown export ---

// Kinds the export drops (clievent kindTable's MarkdownIgnore column says why).
const MARKDOWN_EXPORT_IGNORE = new Set(NZ_CONTRACT.ENUMS.EVENT_TYPE_MD_IGNORE);

// sessionMarkdownFilename returns a safe, dated filename for a session
// export. Strips filesystem-hostile characters from the title and caps
// length so browser download dialogs don't truncate unpredictably.
function sessionMarkdownFilename(title, whenMS) {
  const d = new Date(whenMS || Date.now());
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const stamp = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate());
  let safe = String(title || 'session').replace(/[\\\/:*?"<>|\x00-\x1f]+/g, ' ').trim();
  // Collapse runs of whitespace to a single dash and cap at 80 chars so
  // the dated suffix always fits in common filesystem path limits.
  safe = safe.replace(/\s+/g, '-').slice(0, 80) || 'session';
  return 'naozhi-' + safe + '-' + stamp + '.md';
}

// formatSessionMarkdown builds the Markdown body from a list of events.
// Kept as a pure function (no DOM / fetch access) so it can be tested
// in isolation — see TestDashboardJS_MarkdownExport_FormatsContent
// which grep-checks the input→output contract.
// markdownPeerSource is the plain-text sender label of a peer_message or
// peer_hold, the export's copy of event_render.js's peerSourceHtml.
function markdownPeerSource(e) {
  const name = e.peer || '';
  if (e.peer_key && e.peer_key.startsWith('planner:')) return '来自 Planner';
  return (e.peer_key ? '来自会话 ' : '来自终端会话 ') + name;
}

function formatSessionMarkdown(meta, events) {
  const lines = [];
  lines.push('# ' + (meta.title || '未命名会话'));
  lines.push('');
  if (meta.key) lines.push('- **会话**: `' + meta.key + '`');
  if (meta.node && meta.node !== 'local') lines.push('- **节点**: `' + meta.node + '`');
  if (meta.cli) lines.push('- **CLI**: ' + meta.cli);
  if (meta.workspace) lines.push('- **工作目录**: `' + meta.workspace + '`');
  if (meta.cost != null) lines.push('- **花费**: $' + (meta.cost.toFixed ? meta.cost.toFixed(4) : meta.cost));
  lines.push('- **导出时间**: ' + new Date().toISOString());
  lines.push('');
  lines.push('---');
  lines.push('');

  for (const e of events) {
    if (!e || !e.type) continue;
    if (MARKDOWN_EXPORT_IGNORE.has(e.type)) continue;
    // Mirror the UI filter in eventHtml: Claude Code system XML injected
    // as user messages is noise in both renders.
    const raw = (e.detail || e.summary || '');
    if (e.type === 'user' && /^<(task-notification|system-reminder|local-command(?:-[a-z]+)?|command-name|available-deferred-tools)[\s>]/.test(raw)) continue;
    // CLI-synthesised interrupt marker (SIGINT-aborted turn): not user intent,
    // mirrors the Go-side isClaudeInterruptMarker filter.
    if (e.type === 'user' && (raw === '[Request interrupted by user]' || raw === '[Request interrupted by user for tool use]')) continue;

    const ts = e.time ? new Date(e.time).toISOString() : '';
    if (e.type === 'user') {
      lines.push('## 用户' + (ts ? ' · ' + ts : ''));
      lines.push('');
      lines.push(raw);
      if (e.images && e.images.length) {
        lines.push('');
        e.images.forEach((src, i) => lines.push('![image ' + (i + 1) + '](' + src + ')'));
      }
      lines.push('');
    } else if (e.type === 'text') {
      lines.push('## 助手' + (ts ? ' · ' + ts : ''));
      lines.push('');
      lines.push(raw);
      lines.push('');
    } else if (e.type === 'todo') {
      lines.push('### TODO' + (ts ? ' · ' + ts : ''));
      lines.push('');
      // e.detail for todo events is a JSON array of {content, status}; keep
      // markdown output simple and parseable even on malformed payloads.
      try {
        const items = JSON.parse(raw);
        if (Array.isArray(items)) {
          items.forEach(it => {
            const done = it && (it.status === 'completed' || it.status === 'done');
            lines.push('- [' + (done ? 'x' : ' ') + '] ' + (it && it.content ? it.content : ''));
          });
        } else {
          lines.push(raw);
        }
      } catch (_) {
        lines.push(raw);
      }
      lines.push('');
    } else if (e.type === 'system') {
      // Surface system notices as blockquotes so reviewers see session
      // boundaries (init, restart) without mixing them into conversation.
      const summary = e.summary || e.type;
      lines.push('> _' + summary + '_' + (ts ? ' · ' + ts : ''));
      lines.push('');
    } else if (e.type === 'peer_message') {
      lines.push('## ' + markdownPeerSource(e) + (ts ? ' · ' + ts : ''));
      lines.push('');
      lines.push(raw);
      lines.push('');
    } else if (e.type === 'model_fallback') {
      lines.push('> _模型回退：' + (e.summary || '') + (e.reason ? '（' + e.reason + '）' : '') + '_' + (ts ? ' · ' + ts : ''));
      lines.push('');
    } else if (e.type === 'peer_hold' || e.type === 'permission_denied' || e.type === 'model_refusal') {
      let note;
      if (e.type === 'peer_hold') {
        note = (e.status === 'dropped' ? '未送达：' : '已扣住：') + markdownPeerSource(e) + ' 的消息';
      } else {
        note = (e.type === 'model_refusal' ? '模型拒答' : '权限拒绝') + '：' + [e.tool, raw].filter(Boolean).join(' ');
      }
      lines.push('> _' + note + (e.reason ? '（' + e.reason + '）' : '') + '_' + (ts ? ' · ' + ts : ''));
      lines.push('');
    }
  }
  return lines.join('\n');
}

// Export pager bounds. A bare `/api/sessions/events?key=` only returns the
// in-memory ring (server default 500), so the pager walks backward with the
// same `before=` cursor loadEarlierEvents uses (which falls through to the
// on-disk JSONL when the ring is exhausted). EXPORT_PAGE_LIMIT mirrors the
// server's maxEventsPageLimit; EXPORT_MAX_PAGES is the hard stop (20k events)
// so a runaway session can't hang the tab.
const EXPORT_PAGE_LIMIT = 500;
const EXPORT_MAX_PAGES = 40;

// fetchAllSessionEvents returns { events, truncated, memoryOnly } (or
// { status } on a non-2xx first page). `truncated` is set whenever the export
// is known or suspected to be incomplete — page cap hit, a later page failed
// or was malformed, or a page with nothing new said has-more — so the caller
// must warn rather than claim a full export. A remote session pages the same
// way through its node; `memoryOnly` marks a node too old to page past its
// memory, whose older history the walk could not reach.
//
// Cursor: `before = oldest + 1`, NOT `before = oldest`. Both the ring
// (EntriesBefore) and the disk sources filter strictly `Time < before`, so a
// same-millisecond sibling group (one CLI frame's blocks) split by the ring
// edge or a 500-entry page edge would lose its older members for good under a
// strict cursor. Re-admitting the watermark millisecond and dropping what we
// already hold by eventIdentityKey keeps every sibling; progress is measured by
// "new entries after dedup", not by the cursor moving.
async function fetchAllSessionEvents(key, node, headers) {
  const remote = !!(node && node !== 'local');
  const base = NZ_CONTRACT.API.sessions_events + '?key=' + encodeURIComponent(key) +
    (remote ? '&node=' + encodeURIComponent(node) : '');
  const r = await fetch(base, { headers });
  if (!r.ok) return { status: r.status };
  let events = await r.json();
  if (!Array.isArray(events)) events = [];
  if (events.length === 0) return { events, truncated: false };

  const seen = new Set(events.map(eventIdentityKey));
  let truncated = false, memoryOnly = false;
  let oldest = (events[0] && events[0].time) || 0;
  for (let pages = 0; oldest > 0; pages++) {
    if (pages >= EXPORT_MAX_PAGES) { truncated = true; break; }
    const pr = await fetch(base + '&before=' + (oldest + 1) + '&limit=' + EXPORT_PAGE_LIMIT, { headers });
    if (!pr.ok) { truncated = true; break; }
    const page = await pr.json();
    if (!Array.isArray(page)) { truncated = true; break; }
    const hm = hasMoreHeader(pr);
    memoryOnly ||= memoryOnlyHeader(pr);
    const fresh = page.filter(e => {
      const k = eventIdentityKey(e);
      if (seen.has(k)) return false;
      seen.add(k);
      return true;
    });
    if (fresh.length === 0) {
      // has-more=1 here is a degraded read or a same-ms flood wider than a
      // page; an older server sends no header, so only a full page is suspect.
      truncated = hm === null ? page.length >= EXPORT_PAGE_LIMIT : hm;
      break;
    }
    events = fresh.concat(events);
    const pageOldest = (fresh[0] && fresh[0].time) || 0;
    if (!pageOldest) break; // untimed head reached; nothing older to cursor on
    if (hm === false) break;
    oldest = pageOldest;
  }
  return { events, truncated, memoryOnly };
}

async function downloadSessionMarkdown() {
  if (!selection.key) return;
  if (transcript.exportInFlight) return;
  transcript.exportInFlight = true;
  // Capture identity up front: the pager may take several round trips and
  // the operator can switch sessions meanwhile — the export still belongs to
  // the session whose button was clicked.
  const key = selection.key;
  const node = selection.node;
  try {
    const headers = {};
    const res = await fetchAllSessionEvents(key, node, headers);
    if (res.status) {
      showAPIError('导出会话', res.status, '');
      return;
    }
    const events = res.events;
    if (!Array.isArray(events) || events.length === 0) {
      showToast('会话无可导出内容', 'warning');
      return;
    }
    const s = sessionList.sessionsData[sid(key, node)] || {};
    const keyParts = (key || '').split(':');
    const title = s.user_label || s.last_prompt ||
      keyTailDisplay(keyParts) || key || '';
    const md = formatSessionMarkdown({
      title: title,
      key: key,
      node: node,
      cli: s.cli_name ? (s.cli_name + (s.cli_version ? ' v' + s.cli_version : '')) : '',
      workspace: s.workspace || perSession.workspaces[key] || '',
      cost: (typeof s.total_cost === 'number' ? s.total_cost : null),
    }, events);

    // Browser-download path. Using URL.createObjectURL keeps the blob in
    // memory only long enough for the anchor click to fire; revoking
    // immediately would race on some browsers, so we defer via timeout.
    const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' });
    const href = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = href;
    a.download = sessionMarkdownFilename(title, Date.now());
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(() => URL.revokeObjectURL(href), 60000);
    const done = '已导出 ' + events.length + ' 条事件';
    if (res.truncated) showToast(done + '（历史过长，更早的事件已截断）', 'warning', 5000);
    else if (res.memoryOnly) showToast(done + '（该节点版本过旧，只导出了它内存中的事件，更早的历史可能缺失；升级该节点后可完整导出）', 'warning', 5000);
    else showToast(done, 'success', 2000);
  } catch (e) {
    showNetworkError('导出会话', e);
  } finally {
    transcript.exportInFlight = false;
  }
}

// headerAccessProfileHtml is the header's access-profile chip, the switch to
// another profile: the profile's label and colour, or 全局默认 for none. Only
// where there is something to switch to (profiles configured, the session not
// on the only one: soleAccessProfile) and a session this node runs; a pending
// session picks its profile in the new-session form.
function headerAccessProfileHtml(s) {
  const ap = serverInfo.accessProfiles;
  if (!ap || !Array.isArray(ap.profiles) || ap.profiles.length === 0) return '';
  if ((selection.node || 'local') !== 'local' || isDiscoveredKey(selection.key)) return '';
  if (!sessionList.sessionsData[sid(selection.key, selection.node)]) return '';
  const id = s.access_profile || '';
  const sole = soleAccessProfile();
  if (sole && (id === sole || (!id && s.state === 'new'))) return '';
  const info = accessProfileChipInfo(id);
  if (!info) {
    return '<button type="button" class="sc-access-profile-chip header-access-profile is-global" id="header-access-profile" ' +
      'data-action="tuning-access-profile" title="全局默认凭证 — 点击切换访问档">全局默认</button>';
  }
  return '<button type="button" class="sc-access-profile-chip header-access-profile" id="header-access-profile" ' +
    'data-action="tuning-access-profile" data-access-profile="' + escAttr(id) + '" data-nz-bg="' + escAttr(info.color) +
    '" title="' + escAttr(info.tooltip + ' — 点击切换访问档') + '">' + esc(info.label) + '</button>';
}

// headerModelHtml is the header's model switch: SessionView.model (claude:
// from system/init, so empty only before the first turn; kiro:
// cli.backends[].model, "" = kiro's auto), or a pending session's tuning
// pick. Bedrock ids are compacted ("global.anthropic.claude-opus-4-7[1m]" →
// "claude-opus-4.7 1m", a phone leaving out "claude-"); the title keeps the
// raw value. No model yet reads 选模型 and stays the switch: it is the only
// way to pick one before the first message, and for a kiro session on auto.
function headerModelHtml(s) {
  const rawModel = s.model ||
    (!sessionList.sessionsData[sid(selection.key, selection.node)] && perSession.pendingTuning[selection.key]
      ? (perSession.pendingTuning[selection.key].model || '') : '');
  if (!rawModel) return '<button type="button" class="model-label model-label-unset" id="header-model" data-action="tuning-model" title="点击指定模型">· 选模型</button>';
  const compactModel = rawModel
    .replace(/^(global|us|eu|apac)\.anthropic\./, '') // strip Bedrock inference-profile prefix
    .replace(/-(\d+)-(\d+)/, '-$1.$2')          // 4-7 → 4.7 (matches kiro list)
    .replace(/\[(\d+m)\]$/i, ' $1');            // [1m] → " 1m"
  return '<button type="button" class="model-label" id="header-model" data-action="tuning-model" title="' + escAttr(rawModel + ' — 点击切换模型') + '">· ' +
    esc(compactModel).replace(/^claude-/, '<span class="nz-only-wide">claude-</span>') + '</button>';
}

// mainHeaderHtml builds the .main-header block (title, rename/export buttons,
// detail line with the empty #header-git / #header-effort / #header-runstats
// mounts) for session snapshot `s`. Shared by renderMainShell (full shell) and
// renderMainHeader (header-only repaint) so the two can never drift.
function mainHeaderHtml(s) {
  const keyParts = (selection.key || '').split(':');
  const agentIsGeneric = !s.agent || s.agent === 'general';
  // Primary title: user_label (operator-set rename) > summary > latest prompt
  // > agent name > key tail.
  const displayName = sessionTitleText(s) || (agentIsGeneric ? '' : s.agent) || keyTailDisplay(keyParts) || selection.key || '';

  // Detail line: CLI label + model on the left, then the IM origin chip (real
  // IM threads only), exit chip, git/PR mounts, effort/diag mounts, turn timer
  // and run stats. There is no backend chip (cliLabel names the backend) and
  // no cost chip: total_cost_usd misreads a Bedrock bill, so #header-runstats
  // carries the run history (N 轮 · 均 X · 最长 X) instead.
  const effCLIName = s.cli_name || backendDisplayName(pendingBackendID(selection.key, selection.node)) || serverInfo.defaultCLIName;
  const effCLIVersion = s.cli_version || backendDisplayVersion(pendingBackendID(selection.key, selection.node)) || serverInfo.defaultCLIVersion;
  // The version is debug info: it lives in the hover title (and the settings
  // 关于 section); the text is just the backend name.
  const cliLabel = headerCLILabelHtml(effCLIName, effCLIVersion);
  const modelLabel = headerModelHtml(s);
  const accessProfileLabel = headerAccessProfileHtml(s);
  const headerOriginBadge = originBadgeHtml(selection.key);
  // Last turn's duration; hidden when 0 or absent (claude does not report it).
  let turnTimerHtml = '';
  if (typeof s.turn_duration_ms === 'number' && s.turn_duration_ms > 0) {
    const sec = (s.turn_duration_ms / 1000).toFixed(1);
    turnTimerHtml = '<span class="detail-turn-timer" title="上一轮耗时 ' + esc(sec) + 's">' +
      esc(sec) + 's</span>';
  }

  // Rename is available only for managed sessions owned by this or a connected
  // naozhi instance. Discovered (_discovered:*) entries are external processes
  // with no backend label storage, and we intentionally hide the control there.
  const canRename = selection.key && !isDiscoveredKey(selection.key);
  const renameBtn = canRename
    ? '<button type="button" class="btn-rename" data-action="session-rename" title="重命名会话" aria-label="重命名会话">' + ICONS.edit + '</button>'
    : '';
  // Any addressable key, managed or discovered, can be exported: the
  // /api/sessions/events endpoint serves both. The button shares the
  // .btn-rename hover-reveal treatment so the header stays calm by default.
  const downloadBtn = selection.key
    ? '<button type="button" class="btn-rename btn-download" data-action="session-download-md" title="导出会话为 Markdown" aria-label="导出会话为 Markdown">' + ICONS.download + '</button>'
    : '';

  // The workbench (预览 · 产出 · 文件 · 详情) for managed sessions, a remote
  // one's read from its node; its panes have nothing to show for a
  // discovered one. It never opens by itself: its label counts the outputs.
  const workbenchBtn = selection.key && !isDiscoveredKey(selection.key)
    ? '<button type="button" class="fv-btn btn-workbench" data-action="workbench-toggle" title="工作台：预览 · 产出 · 文件 · 详情" aria-label="打开或关闭工作台">' + workbenchButtonHtml() + '</button>'
    : '';
  // A phone hides the controls above behind it (session_menu.js).
  const menuBtn = selection.key
    ? '<button type="button" class="btn-session-menu nz-only-phone" data-action="session-menu" title="会话菜单" aria-label="会话菜单" aria-haspopup="dialog">' + PHONE_ICONS.menu + '</button>'
    : '';
  return '<div class="main-header">' +
      headerBackHtml() +
      '<div class="main-header-content" data-action="session-menu">' +
      '<h2><span class="hdr-title-t">' + esc(displayName) + '</span>' + renameBtn + downloadBtn + '</h2>' +
      '<div class="detail">' +
        '<span class="detail-status nz-only-phone" id="header-status">' + headerStatusHtml() + '</span>' +
        '<span class="detail-left">' + cliLabel + modelLabel + accessProfileLabel + '</span>' +
        headerOriginBadge +
        '<span class="detail-exit" id="header-exit">' + sessionExitChipHtml(s) + '</span>' +
        // A dispatched session's task badge and 在 Planner 中查看 (tasks.js),
        // built empty and filled by paintTaskHeader; :empty collapses it for
        // every other session.
        '<span class="detail-task" id="header-task"></span>' +
        // Custody's switch (custody.js), built empty and filled by
        // paintCustodyChip; :empty collapses it where custody does not
        // apply (the Planner off, a remote or discovered session).
        '<span class="detail-custody" id="header-custody"></span>' +
        // Git branch / worktree chip. Built empty here and filled
        // asynchronously by renderGitChip once /api/sessions/git resolves;
        // stays empty (collapses via :empty) for non-repo workspaces and
        // remote-node sessions.
        '<span class="detail-git" id="header-git"></span><span class="detail-pr" id="header-pr"></span>' +
        // Thinking-effort tier. Built empty and filled by
        // setHeaderEffortChip (called below and from fetchSessions) so a tier
        // change lands without waiting for a header rebuild; collapses via
        // :empty for backends without tiers.
        '<span class="detail-effort" id="header-effort"></span>' +
        // Spawn-gate warnings. Built empty and filled by
        // setHeaderSpawnDiagChip (same lifecycle as the effort chip);
        // collapses via :empty when every configured input took effect.
        '<span class="detail-spawndiag" id="header-spawndiag"></span>' +
        // Overlay drift: live argv vs a fresh spawn under current
        // config. Same lifecycle as the spawn-diag chip; :empty collapses.
        '<span class="detail-overlaydrift" id="header-overlaydrift"></span>' +
        turnTimerHtml +
        // Run-history overview ("N 轮 · 均 X · 最长 X"). Built empty here and
        // filled asynchronously by renderSessionRunsPanel once /api/sessions/runs
        // resolves; stays empty (collapses) for sessions with no recorded runs.
        '<span class="detail-runstats" id="header-runstats"></span>' +
      '</div>' +
      '</div>' +
      workbenchBtn + menuBtn +
    '</div>';
}

// renderMainHeader repaints ONLY the header of the current session's shell
// (renameSession must not rebuild #events-scroll: nothing on that path
// refetches history). Falls back to a full rebuild when no shell is mounted.
function renderMainHeader() {
  const main = document.getElementById('main');
  const header = main ? main.querySelector(':scope > .main-header') : null;
  if (!header || !document.getElementById('events-scroll')) { renderMainShell(); return; }
  const s = sessionList.sessionsData[sid(selection.key, selection.node)] || {};
  header.outerHTML = mainHeaderHtml(s);
  // The mounts inside the header were just emptied — repaint from cache /
  // refetch exactly as renderMainShell's tail does.
  repaintGitChip();
  setHeaderEffortChip();
  setHeaderSpawnDiagChip();
  setHeaderOverlayDriftChip();
  setHeaderPRChip();
  paintCustodyChip();
  paintTaskHeader();
  paintHandoffButton();
  fetchSessionRuns(selection.key, selection.node);
}

// The cli label carries a fixed id so updateHeaderCLI can refresh it in
// place without touching the sibling #header-model span (the tuning popover
// anchor). It is always emitted, empty when no backend name is known yet.
function headerCLILabelHtml(name, version) {
  const title = (name && version) ? ' title="' + escAttr(name + ' v' + version) + '"' : '';
  return '<span id="header-cli"' + title + '>' + esc(name || '') + '</span>';
}

function renderMainShell() {
  const main = document.getElementById('main');
  const s = sessionList.sessionsData[sid(selection.key, selection.node)] || {};

  main.innerHTML =
    mainHeaderHtml(s) +
    // The run-history timeline (session-run-metrics RFC §8.2). Hidden until
    // renderSessionRunsPanel populates it; :empty/[hidden] keeps it out of
    // layout when a session has no recorded runs.
    '<div class="workflow-panel nz-hidden" id="workflow-panel"></div>' +
    '<details class="session-runs-panel" id="session-runs-panel" hidden></details>' +
    '<div class="events" id="events-scroll" role="log" aria-live="off">' + (s.state === 'running' ? '<div class="empty-state loading-indicator">\u6b63\u5728\u52a0\u8f7d\u4e8b\u4ef6\u2026</div>' : '') + '</div>' +
    '<div class="nav-pill" id="nav-pill">' +
      '<button type="button" data-action="nav-msg" data-dir="prev" id="nav-prev" title="\u4e0a\u4e00\u6761\u7528\u6237\u6d88\u606f (Alt+\u2191)" aria-label="\u8df3\u5230\u4e0a\u4e00\u6761\u7528\u6237\u6d88\u606f">' + ICONS.navUp + '</button>' +
      '<span class="nav-counter" id="nav-counter" data-action="nav-show-list" title="\u70b9\u51fb\u67e5\u770b\u5168\u90e8\u7528\u6237\u6d88\u606f"></span>' +
      '<button type="button" data-action="nav-msg" data-dir="next" id="nav-next" title="\u4e0b\u4e00\u6761\u7528\u6237\u6d88\u606f (Alt+\u2193)" aria-label="\u8df3\u5230\u4e0b\u4e00\u6761\u7528\u6237\u6d88\u606f">' + ICONS.navDown + '</button>' +
    '</div>' +
    '<div class="running-banner nz-hidden" id="running-banner">' +
      '<div class="rb-tool-row">' +
        '<span class="running-status"><span class="running-dot" aria-hidden="true"></span><span id="tool-activity">处理中...</span></span>' +
        '<span class="rb-elapsed" id="rb-elapsed" aria-hidden="true"></span>' +
      '</div>' +
      '<div class="rb-thinking-summary nz-hidden" id="rb-thinking-summary"></div>' +
      '<div class="rb-agents" id="rb-agents"></div>' +
      '<div class="rb-stats nz-hidden" id="rb-stats"></div>' +
    '</div>' +
    '<div class="input-area' + (composer.voiceInputMode ? ' voice-mode' : '') + '" id="input-area">' +
      '<div class="file-preview" id="file-preview"></div>' +
      '<div class="input-row">' +
        '<button type="button" class="btn-icon" data-action="file-picker" title="上传图片或 PDF" aria-label="上传图片或 PDF">' + iconFor('attach') + '</button>' +
        '<button type="button" class="btn-icon btn-mic" id="btn-mic" data-action="input-mode-toggle" title="' + (composer.voiceInputMode ? '\u5207\u6362\u952e\u76d8' : '\u5207\u6362\u8bed\u97f3') + '" aria-label="' + (composer.voiceInputMode ? '\u5207\u6362\u5230\u952e\u76d8\u8f93\u5165' : '\u5207\u6362\u5230\u8bed\u97f3\u8f93\u5165') + '">' + iconFor(composer.voiceInputMode ? 'keyboard' : 'mic') + '</button>' +
        '<div id="msg-input" contenteditable="true" enterkeyhint="enter" role="textbox" aria-label="消息输入框" aria-multiline="true" data-placeholder="发消息…" data-action-keydown="msg-input-key" data-action-compositionend="msg-input-compend" data-action-input="msg-input-edit"></div>' +
        '<button type="button" class="btn-hold-talk" id="btn-hold-talk" title="\u6309\u4f4f\u8bf4\u8bdd\u6539\u5f55\u97f3" aria-label="\u6309\u4f4f\u8bf4\u8bdd\u5f00\u59cb\u5f55\u97f3">\u6309\u4f4f\u8bf4\u8bdd</button>' +
        '<button type="button" class="btn-handoff" id="btn-handoff" data-action="planner-handoff" aria-label="交给 Planner" hidden>交给<span class="btn-handoff-to"> Planner</span></button>' +
        '<button type="button" class="btn-icon btn-send" id="btn-send" data-action="msg-send" title="发送" aria-label="发送消息">' + ICONS.send + '</button>' +
        '<button type="button" class="btn-icon btn-stop" id="btn-stop" data-action="session-interrupt" title="停止" aria-label="停止当前回合">' + ICONS.stop + '</button>' +
      '</div>' +
      '<div class="input-hints">Enter 发送 &middot; Shift+Enter 换行 &middot; Esc 中断</div>' +
      '<input type="file" id="file-input" accept="image/*,application/pdf" multiple class="nz-hidden" data-action-change="file-input-change">' +
    '</div>';

  // Enable drag-drop
  const ia = document.getElementById('input-area');
  ia.addEventListener('dragover', e => { e.preventDefault(); ia.style.borderColor='var(--nz-accent)'; });
  ia.addEventListener('dragleave', () => { ia.style.borderColor=''; });
  ia.addEventListener('drop', e => { e.preventDefault(); ia.style.borderColor=''; handleFiles(e.dataTransfer.files); });

  // Voice hold-to-talk: only touchstart on button; move/end on document (see voiceTouchStart)
  const holdBtn = document.getElementById('btn-hold-talk');
  if (holdBtn) {
    holdBtn.addEventListener('touchstart', voiceTouchStart, {passive: false});
    holdBtn.addEventListener('mousedown', voiceMouseDown);
  }

  updateSendButton(s.state || '');
  // The rebuilt #file-preview is empty: show the attachments still pending,
  // or they go out with the next send unseen.
  renderFilePreviews();
  // Attach file-ref observer to the freshly-created events-scroll so any
  // newly-inserted .event bubble gets auto-scanned for workspace path
  // references. Safe to call on every renderMainShell: dataset.frObserver
  // gates re-entry so we don't stack duplicate observers.
  startFileRefObserver();
  // The gateway's side notes on this session, placed among its bubbles.
  startSessionNotes();
  renderWorkflowPanel();
  // Double-tap events feed → focus input (mobile)
  let lastTapMs = 0;
  document.getElementById('events-scroll').addEventListener('touchend', (e) => {
    if (!isMobile() || e.target.closest('a,button,code,pre')) return;
    const now = Date.now();
    if (now - lastTapMs < 300) { document.getElementById('msg-input')?.focus(); lastTapMs = 0; }
    else lastTapMs = now;
  }, {passive:true});


  // Gray out input controls that the
  // active session's backend doesn't support. Single-backend deployments
  // short-circuit inside applyFeatureGates so this is a no-op there.
  applyFeatureGates();
  paintHandoffButton();
  // The header was just rebuilt from scratch, which emptied #header-git.
  // Repaint from cache so a rebuild driven by something unrelated (rename,
  // model arriving) doesn't blank the branch chip until the next fetch.
  repaintGitChip();
  // Same rationale as repaintGitChip: the rebuild emptied #header-effort.
  setHeaderEffortChip();
  setHeaderSpawnDiagChip();
  setHeaderOverlayDriftChip();
  setHeaderPRChip();
  paintCustodyChip();
  paintTaskHeader();
}

// renderSettingsView paints the standalone settings top-level view into
// #settings-main: theme (tri-state, reusing applyTheme/THEME_ORDER/
// THEME_LABELS), 懂你, auth, 关于. Theme buttons are wired via event
// delegation — no inline onclick (the HTML inline-handler cap is 0).
// Re-rendered on each theme click to refresh the active state; the 懂你
// section (memory_view.js) is mounted once between the repainted parts, so a
// repaint never drops an open editor or its draft.
function renderSettingsView() {
  const root = document.getElementById('settings-main');
  if (!root) return;
  if (!document.getElementById('settings-top')) {
    root.innerHTML =
      '<div class="settings-head"><h1><span class="nz-only-wide">设置</span><span class="nz-only-phone">更多</span></h1></div>' +
      '<div class="settings-body">' +
        '<div id="settings-top"></div>' +
        '<section class="settings-sec" id="settings-memory" aria-label="懂你"></section>' +
        '<div id="settings-rest"></div>' +
      '</div>';
    mountMemoryView(document.getElementById('settings-memory'));
  }
  const cur = getCurrentTheme();
  const themeBtns = THEME_ORDER.map(function (t) {
    return '<button type="button" class="settings-theme-opt' + (t === cur ? ' active' : '') +
      '" data-theme="' + esc(t) + '" aria-pressed="' + (t === cur ? 'true' : 'false') + '">' +
      esc(THEME_LABELS[t]) + '</button>';
  }).join('');
  // 关于 section: build identity from the /api/sessions stats snapshot; rows
  // render only when the field is present so a cold view stays clean.
  const s = serverInfo.lastStatsSnapshot || {};
  const aboutRows = [];
  if (s.version_tag) aboutRows.push(['naozhi', s.version_tag]);
  if (s.cli_name) aboutRows.push([s.cli_name, s.cli_version || '—']);
  if (serverInfo.cliBackends && Array.isArray(serverInfo.cliBackends.backends) && serverInfo.cliBackends.backends.length > 0) {
    aboutRows.push(['Backends', serverInfo.cliBackends.backends.map(function (b) {
      return (b && b.id) || '?';
    }).join(' · ')]);
  }
  const aboutHtml = aboutRows.length === 0 ? '' :
    '<section class="settings-sec"><h2>关于</h2>' +
      aboutRows.map(function (r) {
        return '<div class="settings-about-line"><span class="settings-about-key">' + esc(r[0]) + '</span><span>' + esc(r[1]) + '</span></div>';
      }).join('') +
    '</section>';
  // The views the phone's four tabs leave out, first on its 更多 page; a wide
  // screen has them in the rail. The tab's red dot is 系统's: its row has it
  // too (css).
  const sysLinkHtml = '<nav class="settings-more nz-only-phone" aria-label="更多视图">' +
    [['files', '文件'], ['assets', '资产'], ['system', '系统 · 全会话健康']].map(([view, label]) =>
      '<button type="button" class="settings-more-btn" id="settings-open-' + view + '" data-view="' + view + '">' +
        document.querySelector('#abnav-' + view + ' svg').outerHTML + '<span>' + label + '</span>' + PHONE_ICONS.chevron + '</button>').join('') +
  '</nav>';
  document.getElementById('settings-top').innerHTML = sysLinkHtml +
    '<section class="settings-sec"><h2>主题</h2>' +
      '<div class="settings-theme" id="settings-theme-group" role="group" aria-label="主题">' + themeBtns + '</div>' +
    '</section>' +
    '<section class="settings-sec" id="settings-push" hidden></section>';
  document.getElementById('settings-rest').innerHTML =
    '<section class="settings-sec" id="settings-devices" hidden></section>' +
    '<section class="settings-sec" id="settings-auth"></section>' +
    '<section class="settings-sec" id="settings-meeting" hidden></section>' +
    aboutHtml;
  mountAuthSettings(document.getElementById('settings-auth'));
  const grp = document.getElementById('settings-theme-group');
  if (grp) grp.addEventListener('click', function (e) {
    const b = e.target.closest('.settings-theme-opt');
    if (!b) return;
    applyTheme(b.dataset.theme, true); // persist=true: user-initiated → save to server
    renderSettingsView(); // refresh active state
  });
  document.querySelectorAll('.settings-more-btn').forEach((b) => b.addEventListener('click', () => setActivityView(b.dataset.view)));
  // meetings.js fills #settings-meeting, settings_devices.js #settings-devices,
  // push.js #settings-push.
  nzBus.dispatchEvent(new CustomEvent('settings:rendered'));
}

/* ===== WS receive: auth failures and system-daemon runs (the session frames register in event_stream.js and session_list.js) ===== */

// Classify the in-band WS auth error by pattern: the server emits
// "too many attempts" for rate-limit lockouts (should be a warn
// toast, not an error; the operator just needs to wait), and
// anything else is a token-mismatch fail requiring re-login.
//
// Rate-limit replies also carry `retry_after` (seconds) so the
// UI can show a countdown instead of the legacy generic "稍后
// 重试" hint. Older servers omit the field — Math.trunc of
// undefined is NaN, and startWSAuthRetryCountdown clamps to a
// 60s default so the UX degrades gracefully.
wsm.onAuthFail((msg) => {
  const raw = (msg.error || '').toString();
  if (raw.toLowerCase().includes('too many')) {
    let retryAfter = Math.trunc(msg.retry_after);
    if (!Number.isFinite(retryAfter) || retryAfter <= 0) retryAfter = 60;
    startWSAuthRetryCountdown(retryAfter);
  } else {
    showAPIError('WebSocket 鉴权', 401, raw || '令牌无效');
  }
});
// System-daemon run boundary. fetchSystemDaemons is the only path that
// updates the 系统 rail attention badge; without this a daemon failing in
// the background never lit the badge until the operator opened the view.
// Honour the hidden-tab suspension.
const daemonRun = () => {
  if (document.hidden) return;
  fetchSystemDaemons().then(() => {
    if (ui.activeView === 'system') renderSystemView();
  }).catch(() => {});
};
const sysRun = (msg) => msg.subsystem === 'sysession';
wsm.on(NZ_CONTRACT.WS.run_started, daemonRun, sysRun);
wsm.on(NZ_CONTRACT.WS.run_ended, daemonRun, sysRun);

/* ===== WS Helper Functions ===== */

function updateHeaderCLI() {
  const s = sessionList.sessionsData[sid(selection.key, selection.node)] || {};
  updateHeaderAccessProfile(s);
  updateHeaderModel(s);
  paintHeaderStatus();
  // Only touch the #header-cli span painted by headerCLILabelHtml.
  // Never rewrite the whole left container — #header-model lives next door.
  const el = document.getElementById('header-cli');
  if (!el) return;
  // Fallback chain mirrors mainHeaderHtml; pendingBackendID covers a session
  // the server does not list yet.
  const name = s.cli_name || backendDisplayName(pendingBackendID(selection.key, selection.node)) || serverInfo.defaultCLIName;
  const version = s.cli_version || backendDisplayVersion(pendingBackendID(selection.key, selection.node)) || serverInfo.defaultCLIVersion;
  // Same display rule as renderMainShell: version lives in the hover
  // title only, the text is just the backend name.
  const text = name || '';
  const title = (name && version) ? name + ' v' + version : '';
  if (el.textContent !== text) el.textContent = text;
  if (title !== (el.getAttribute('title') || '')) {
    if (title) el.setAttribute('title', title); else el.removeAttribute('title');
  }
}

// updateHeaderModel shows the model a switch brought once the poll has it.
function updateHeaderModel(s) {
  const cur = document.getElementById('header-model');
  if (!cur) return;
  const tpl = document.createElement('template');
  tpl.innerHTML = headerModelHtml(s);
  const next = tpl.content.firstElementChild;
  if (cur.textContent !== next.textContent || cur.title !== next.title) cur.replaceWith(next);
}

// updateHeaderAccessProfile keeps the header's access-profile chip in step
// with the sessions poll: a switch lands there, and so does a profile list
// that arrived after the header was painted.
function updateHeaderAccessProfile(s) {
  const model = document.getElementById('header-model');
  if (!model) return;
  const html = headerAccessProfileHtml(s);
  const cur = document.getElementById('header-access-profile');
  const tpl = document.createElement('template');
  tpl.innerHTML = html;
  const next = tpl.content.firstElementChild;
  if (!cur && !next) return;
  if (cur && next && cur.textContent === next.textContent &&
      (cur.dataset.accessProfile || '') === (next.dataset.accessProfile || '')) return;
  if (cur) cur.remove();
  if (next) model.after(next);
}

/* ===== Cron Tab =====
   The cron (定时任务) view lives in cron_view.js and the modules it imports
   (cron_live.js owns the live stream). They import this file, never the
   reverse; dashboard reaches them through nz.bus ('cron:open-panel')
   and the wsm.on / wsm.onReady registrations they make at load. */

/* ===== Sidebar resizer (desktop only) ===== */
(function(){
  const resizer = document.getElementById('resizer');
  const sidebar = document.querySelector('.sidebar');
  const LS_SIDEBAR_W = 'sidebar_w';
  const saved = parseFloat(lsGet(LS_SIDEBAR_W, 0));
  if (saved >= 200) sidebar.style.width = saved + 'px';

  let startX, startW;
  resizer.addEventListener('mousedown', function(e) {
    // Mid-line collapse handle lives inside the resizer; let its click run
    // without starting a drag. Also skip when collapsed (nothing to resize).
    if (e.target && e.target.closest && e.target.closest('.resizer-handle')) return;
    if (document.body.classList.contains('sidebar-collapsed')) return;
    e.preventDefault();
    startX = e.clientX;
    startW = sidebar.getBoundingClientRect().width;
    resizer.classList.add('dragging');
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);
  });
  function onMove(e) {
    const w = Math.min(Math.max(startW + e.clientX - startX, 200), window.innerWidth * 0.6);
    sidebar.style.width = w + 'px';
  }
  function onUp() {
    resizer.classList.remove('dragging');
    document.body.style.cursor = '';
    document.body.style.userSelect = '';
    document.removeEventListener('mousemove', onMove);
    document.removeEventListener('mouseup', onUp);
    lsSet(LS_SIDEBAR_W, Math.round(sidebar.getBoundingClientRect().width));
  }
  resizer.addEventListener('dblclick', function(e) {
    if (e.target && e.target.closest && e.target.closest('.resizer-handle')) return;
    if (document.body.classList.contains('sidebar-collapsed')) return;
    sidebar.style.width = '360px';
    lsRemove(LS_SIDEBAR_W);
  });
})();

/* ===== Initialization ===== */

// Fill dashboard's shell slots before the bootstrap below: the pollers and
// the discovered-session scan it starts may call back up at once.
registerShell({ renderMainHeader, renderMainShell, selectSession, setActivityView });
initSplitWidth();
initSidebarCollapsed();

// Multi-Backend RFC §8.5: fire fetchCLIBackends at boot so the chip / cost
// unit / context bar all have backend metadata available on the first
// renderHeader call. Failure / single-backend deployments still work — the
// chip-render helpers return '' when cliBackends is null.
fetchCLIBackends();
// RFC project-access-profile §8.3: fire at boot so the session-card chip has
// profile metadata (label/colour) on the first renderSidebar. Failure /
// single-auth deployments still work — the chip helpers return '' when
// accessProfiles is null.
fetchAccessProfiles();
fetchSessions();
timers.sessionPoll = setInterval(fetchSessions, 5000);
scanDiscovered();
timers.discoveredPoll = setInterval(scanDiscovered, 30000);
// fetchCronJobs() bootstrap moved to cron_view.js tail (PR-1).
fetchSystemDaemons().catch(function () {}); // prime the 系统 rail badge
startSidebarTimeTick();
wsm.connect();

// Suspend background pollers while the tab is hidden (battery, mobile data,
// server bandwidth) and resume on visibility change so a returning user sees
// fresh state. The WS stays open in hidden tabs. eventTimer (the 1s fallback
// poll) resumes only if a session is selected and WS is not already
// delivering live events, to avoid double-fetching.
(function () {
  const stopPollers = () => {
    if (timers.sessionPoll) { clearInterval(timers.sessionPoll); timers.sessionPoll = null; }
    if (timers.discoveredPoll) { clearInterval(timers.discoveredPoll); timers.discoveredPoll = null; }
    if (timers.events) { clearInterval(timers.events); timers.events = null; }
    stopSidebarTimeTick();
    // The server's protocol-level Ping/Pong keeps the hidden tab's socket;
    // startPollers checks it on return.
    wsm.rest();
  };
  const startPollers = () => {
    if (!timers.sessionPoll) {
      // A half-open socket (lid close / network switch) still reports
      // CONNECTED, so no frames arrive and no fallback poll is armed below;
      // the version gate would then short-circuit this one-shot fetch too.
      // Zero lastVersion so returning to the tab always repaints once.
      sessionList.lastVersion = 0;
      fetchSessions(); // immediate refresh on resume so UI is not stale
      // The 5 s sessions poll is a WS-outage fallback: over a live socket
      // session_state pushes already drive the sidebar.
      if (!(wsm.state === WS_STATES.CONNECTED)) {
        timers.sessionPoll = setInterval(fetchSessions, 5000);
      }
    }
    // Same rationale as the turn-boundary refresh in onSessionState: the branch
    // can change without the workspace path changing, and an operator switching
    // branches in their own terminal produces no turn at all. Re-resolving when
    // the tab regains focus catches that case without a dedicated poller.
    if (selection.key) invalidateGitState(selection.key, selection.node);
    if (!timers.discoveredPoll) {
      timers.discoveredPoll = setInterval(scanDiscovered, 30000);
    }
    // Relative-time labels drifted while hidden; startSidebarTimeTick
    // refreshes them once immediately before re-arming the 60s tick.
    startSidebarTimeTick();
    // daemon_run_* WS frames are ignored while hidden (see wsm.onMessage), so
    // re-sync the 系统 rail badge once on return.
    fetchSystemDaemons().catch(function () {});
    // eventTimer is a WS-outage fallback. If WS is live, events already
    // arrive via the socket and the timer is redundant; let the normal
    // WS state transitions re-arm it if the socket drops.
    if (!timers.events && selection.key && wsm.state !== WS_STATES.CONNECTED) {
      fetchEvents(false);
      timers.events = setInterval(() => fetchEvents(false), 1000);
    }
    // The network may have changed meanwhile: check the socket, or redial now.
    wsm.wake();
  };
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) stopPollers();
    else startPollers();
  });
  window.addEventListener('online', () => { if (!document.hidden) wsm.wake(); });
  // Back from the back/forward cache, whose pages lose their sockets.
  window.addEventListener('pageshow', (e) => { if (e.persisted) wsm.wake(); });
})();

/*
 * RNEW-UX-002: global error handler. Uncaught exceptions and unhandled
 * rejections get a warning toast (identical messages throttled to one per
 * 5s) and a [global-error] console dump; preventDefault is never called, so
 * the browser's own stack trace still prints. The error listener is
 * bubble-phase: a capture listener also receives element load errors (a
 * <style> the CSP refuses inside a mermaid SVG, a 404 <img>), which carry no
 * error object and would toast "[object Object]" on a working page.
 */
(function () {
  const THROTTLE_MS = 5 * 1000;
  const seen = new Map(); // message -> last-shown timestamp (ms)
  function handle(ev) {
    try {
      const isReject = ev && ev.type === 'unhandledrejection';
      const err = isReject ? (ev.reason || {}) : (ev && ev.error) || {};
      const rawMsg = (err && err.message) || (ev && ev.message) || String(err || 'unknown error');
      const msg = String(rawMsg).slice(0, 100);
      const now = Date.now();
      const last = seen.get(msg) || 0;
      if (now - last < THROTTLE_MS) return; // coalesce
      seen.set(msg, now);
      // Best-effort map trim so long-running tabs don't leak entries.
      if (seen.size > 64) { const k = seen.keys().next().value; if (k) seen.delete(k); }
      console.error('[global-error]', {
        type: ev && ev.type,
        message: rawMsg,
        stack: err && err.stack,
        source: ev && ev.filename,
        line: ev && ev.lineno,
        col: ev && ev.colno,
      });
      showToast('页面遇到异常，可能需要刷新：' + msg, 'warning', 4000);
    } catch (_) { /* last-resort: never throw from the error handler */ }
  }
  window.addEventListener('error', handle);
  window.addEventListener('unhandledrejection', handle);
})();

initMobile();
initViewportTracking();
initSwipeDelete();
initSwipeBack();
initLightbox();
initAsideDrawer();

initMemPopover();

export { setActivityView };

// ─── data-action registry (docs/rfc/csp-data-action.md) ────────────────────
// Every handler the dashboard's generated HTML wires via data-action(-<type>)
// attributes, plus the absorbed project-header / tuning-chip / modal-close
// dispatch maps. Parameters ride data-* attributes; keys are code literals.
function thumbIdxOf(el) {
  const t = el.closest('[data-idx]');
  return t ? parseInt(t.dataset.idx, 10) : -1;
}
const dashActivate = (fn) => (el, e) => {
  if (e.type === 'keydown') {
    if (e.key !== 'Enter' || isComposingKey(e)) return;
  }
  fn(el, e);
};
// clearEmptied drops the <br> a contenteditable keeps once its last character
// is deleted: its placeholder and the quiet send button go by :empty.
function clearEmptied(el) {
  if (!el.textContent && el.querySelectorAll('br').length === 1) el.textContent = '';
}

registerActions({
  'session-new': () => createNewSession(),
  'history-resume': (el) => { resumeRecentSession(el.dataset.sid, hitTarget(el)); closeHistoryPopover(); },
  'history-jump': (el) => { closeHistoryPopover(); jumpToHit(el.dataset.key, hitTarget(el)); },
  'session-dismiss': (el) => dismissSession(el.dataset.key, el.dataset.node),
  'session-select': (el) => selectSession(el.dataset.key, el.dataset.node),
  'session-card-key': (el, e) => sessionCardKey(el, e),
  'ws-reconnect': () => reconnectNow(),
  'cheatsheet-dismiss': () => dismissCheatsheet(),
  'session-rename': () => renameSession(),
  'session-download-md': () => downloadSessionMarkdown(),
  'mobile-back': () => mobileBack(),
  'nav-msg': (el) => navMsg(el.dataset.dir),
  'nav-show-list': () => navShowList(),
  'file-picker': (el) => openFilePicker(trayOf(el)),
  'input-mode-toggle': () => toggleInputMode(),
  'msg-input-key': (el, e) => handleKey(e),
  'msg-input-compend': (el) => { composer.lastCompositionEnd = Date.now(); clearEmptied(el); },
  'msg-input-edit': (el, ev) => { if (!ev.isComposing) clearEmptied(el); },
  'msg-send': () => sendMessage(),
  'session-interrupt': () => interruptSession(),
  'file-input-change': (el) => handleFiles(el.files, trayOf(el)),
  'ask-option-toggle': (el) => onAskOptionToggle(el),
  'ask-submit': (el) => onAskSubmit(el),
  'event-copy': (el) => copyEventContent(el),
  'ask-aside': (el) => askAside(el),
  'scratch-promote': () => promoteScratch().then((made) => { if (made) openFreshSession(made.key, made); }),
  'upload-retry': (el) => retryUpload(thumbIdxOf(el), trayOf(el)),
  'file-remove': (el) => removeFile(thumbIdxOf(el), trayOf(el)),
  'thumb-dragstart': (el, e) => onThumbDragStart(el, e, thumbIdxOf(el), trayOf(el)),
  'thumb-dragover': (el, e) => onThumbDragOver(el, e),
  'thumb-dragleave': (el) => onThumbDragLeave(el),
  'thumb-drop': (el, e) => onThumbDrop(el, e, thumbIdxOf(el), trayOf(el)),
  'thumb-dragend': (el) => onThumbDragEnd(trayOf(el)),
  'thumb-key': (el, e) => onThumbKeyDown(e, thumbIdxOf(el), trayOf(el)),
  'token-input-key': dashActivate(() => saveToken()),
  'auth-dismiss': () => dismissAuthModal(),
  'token-save': () => saveToken(),
  'create-session-key': dashActivate(() => doCreateSession()),
  'modal-close': (el) => { const o = el.closest('.modal-overlay'); if (o) o.remove(); },
  'session-create': () => doCreateSession(),
  'code-copy': (el) => copyCodeBlock(el),
  // absorbed: project-header buttons (ex SIDEBAR_PROJECT_ACTIONS)
  'project-collapse': (el) => toggleProjectCollapsed(el.dataset.key),
  'sidebar-only-dispatched': () => toggleOnlyDispatched(),
  'sidebar-only-need': () => toggleOnlyNeedsYou(),
  'project-favorite': (el) => toggleFavorite(el.dataset.name, el.dataset.node),
  'project-github': (el) => showGitRemote(el.dataset.url),
  'project-settings': (el) => openProjectSettings(el.dataset.name),
  // absorbed: header tuning chips
  'tuning-model': () => openTuningPopover('model'),
  'tuning-effort': () => openTuningPopover('effort'),
  'tuning-access-profile': () => openAccessProfilePopover(),
  ...workflowActions,
});

// selectSession and toggleHistory are read by the e2e suite through
// test/e2e/e2e-shim.js; the other names have no outside importer.
export { renderMainShell, selectSession, sessionCardKey, toggleHistory, updateHeaderCLI };
