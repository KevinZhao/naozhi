// state.js — the dashboard's shared state, one object per concern.
//
// Every object here is exported as a const and changed field by field, never
// replaced, so a module that imports it always sees the current values: no
// copy taken at startup can go stale, and no write can land on a property
// nobody reads. A module owns the fields it writes; others read them.
//
// This module imports nothing, so any module can import it without a cycle.

// ui: which activity view and popover are showing.
export const ui = {
  // activeView is the root view-router state: which top-level view owns the
  // viewport. 'chat' is the default (session sidebar + chat main). 'assets' /
  // 'cron' / 'settings' are full-screen peers driven by setActivityView() and
  // the matching body.nz-view-* CSS classes. Cron rendering is gated on
  // activeView==='cron' (was selectedKey===null) so async cron repaints never
  // clobber the chat DOM and vice-versa.
  activeView: 'chat',
  activePopover: null,
  activePopoverBackdrop: null,
};

// selection: the session the main pane shows.
export const selection = {
  key: null,
  // Initialized in dashboard.js at load.
  node: null,
  // last (session, state) pushed through updateSendButton — the main-area
  // state that is actually on screen, whichever path (WS push, optimistic flip,
  // renderMainShell, REST reconcile) applied it. The fetchSessions reconcile
  // compares against this so a 5 s fallback poll only re-applies a state that
  // has actually changed. Cleared on session switch.
  lastAppliedMainState: null,
  // {pid, sessionId, cwd, procStartTime, node} when previewing a discovered session
  pendingDiscovered: null,
  pendingRestored: false,
  // Router key of the open 追问 scratch session ('' when none), written by
  // aside_drawer.js; ask_card sends answers given inside the drawer there.
  scratchKey: '',
  // fromPlanner: the open session was picked on the Planner page, where the
  // phone's ← goes back to (mobile_nav.js mobileBack).
  fromPlanner: false,
};

// composer: the message being written.
export const composer = {
  lastCompositionEnd: 0,
  // {file, id, status: 'uploading'|'ready'|'error'}
  pendingFiles: [],
  sending: false,
  // owner: {key, node} of the session the box on screen was built for. The
  // new-session dialog's node picker writes selection.node while the box still
  // shows the session left. A discovered session's preview has no session key:
  // its key is previewKey's, and pd its selection.pendingDiscovered.
  owner: null,
  // takeovers: the sids of the previews whose takeover is under way.
  takeovers: new Set(),
  // voiceInputMode: the composer shows the hold-to-talk mic instead of the
  // textarea (toggled by voice.js, read by the composer render).
  voiceInputMode: false,
};

// transcript: the events pane: time cursors, paging and fetch generations.
export const transcript = {
  lastEventTime: 0,
  lastRenderedEventTime: 0,
  // The "load earlier" cursor: the oldest fetched event's ms, whatever got
  // rendered (an all-internal page draws no `.event` to take a cursor from),
  // and the identity keys of the entries already held at that ms, so the next
  // page can re-admit the ms and keep a sibling group split by a page edge.
  oldestFetchedEventTime: 0,
  oldestFetchedKeys: [],
  previewEventCount: 0,
  // _previewGen is bumped on every previewDiscovered() entry. The awaited
  // preview fetch and the 2s poll tick compare their captured generation
  // against it so a stale call can't render into (or start a second interval
  // for) a card the operator has since clicked away from.
  previewGen: 0,
  // _fetchEventsInFlight gates concurrent HTTP polls of `/api/sessions/events`.
  // The 1 s `setInterval` driver and the on-demand `full` fetch (session
  // switch / WS fallback) can otherwise pile up when the network lags or the
  // server is slow: the second request completes first, `appendEvents`
  // re-orders events, and the first response is then applied on top. The
  // simpler in-flight flag (mirroring `_earlierLoading` on
  // `loadEarlierEvents`) skips overlapping polls — a missed tick is cheap
  // because the next tick will pick up any accumulated events via `after=`
  // anyway.
  //
  // A `full` fetch must NOT be coalesced: it is the session-switch
  // render. Dropping it left the new session to the next tick, which ran with
  // lastEventTime=0 and no `limit` → the server's legacy default branch handed
  // back the whole ring, appendEvents grafted ≤500 bubbles in one shot, and
  // neither "load earlier" nor the saved scroll position was restored. Instead
  // a full fetch bumps _fetchEventsGen so the tail still in flight becomes
  // stale: it can neither append into the new render nor release the in-flight
  // flag the full fetch now owns.
  fetchInFlight: false,
  fetchGen: 0,
  // earlierLoading is set while loadEarlierEvents pages back from the cursor
  // above; a second call bails out until it clears.
  earlierLoading: false,
  // _earlierGen is bumped by selectSession so a stale loadEarlierEvents (still
  // awaiting the previous session's page) can neither prepend into the new
  // session's scroller nor clear the new session's in-flight flag.
  earlierGen: 0,
  // _autoPageBackCount bounds the frontend safety net for the "parallel agent
  // team ate my history" bug. The server's visible-aware initial read
  // (EventLastNVisibleCtx) already keeps the first page non-blank for local
  // sessions, but a few paths still can't guarantee it — remote nodes (their
  // reverse-RPC fetch predates the visible-aware read), disk-exhausted sessions,
  // an internal run longer than the read's ceiling, or a precision gap where a
  // visible-typed entry still renders to empty HTML.
  // When the rendered page is blank despite events existing, maybeAutoPageBack
  // transparently pages backward (one loadEarlierEvents walk from the
  // oldestFetchedEventTime cursor, AUTO_PAGEBACK_MAX times) so the operator
  // sees real messages instead of the "该会话最近仅有 agent 活动" placeholder.
  // The counter resets on every session switch (selectSession).
  autoPageBackCount: 0,
  exportInFlight: false,
  // AskUserQuestion cards are single-submit: user picks one option per question
  // (or multiple when multiSelect=true), then clicks a bottom "提交" button.
  // That one click produces a single user message combining all answers, so CC
  // never sees a partial answer. _askAnswered stores tool_use_ids that have
  // already been submitted so a re-render (e.g. late history replay) can't
  // resurrect an actionable card.
  //
  // Persistence note: the Set is in-memory only. History replay after a page
  // reload rebuilds it in hydrateAskAnsweredFromHistory() by scanning for any
  // user event that arrived AFTER a given ask_question — a later user message
  // means the question was answered on some surface, so re-actioning must be
  // disabled to prevent duplicate answers to CC.
  askAnswered: new Set(),
};

// sessionList: the sidebar and its sources: sessions, nodes, projects, discovered and history sessions.
export const sessionList = {
  sessionsData: {},
  allSessionsCache: [],
  // Keys (sid(key,node)) taken off the sidebar while the request that removes
  // them server-side is in flight (or, for 移除, waits out its 撤销 window): a
  // managed session's DELETE, a discovered CLI's close.
  // fetchSessions/renderSidebar skip them so a lagging poll or sessions_update
  // cannot resurrect the card. Cleared once the request settles.
  optimisticDeleteKeys: new Set(),
  // putAwayHolds: sid(key,node) → the timer ending the hold that keeps a
  // session the user just marked done or stopped in 任务 off the sidebar: the
  // gateway puts it away (planner/reap, D137) only after the POST answered.
  // Bounded, so a put away that does not come shows the card again
  // (holdPutAway).
  putAwayHolds: new Map(),
  // pendingLabels: sid(key,node) → {label, settled}: the user_label a rename
  // set locally, kept over the polls sent before its PATCH answered (settled:
  // fetchSeq then, unset before), which may carry the label from before even
  // when they land after it (setPendingLabel).
  pendingLabels: new Map(),
  // fetchSeq numbers the session list's reads as they go out.
  fetchSeq: 0,
  // Initialized in dashboard.js at load.
  collapsedProjects: null,
  // The sidebar's 只看 Planner 派出 and 只看需要我 filters; initialized in dashboard.js.
  onlyDispatched: false,
  onlyNeedsYou: false,
  nodesData: {},
  lastVersion: 0,
  // statePushes: changes a poll must not undo, counted (n) and stamped per key
  // by count (at) and by clock (when). resultTime is the node's own time of the
  // result that made the change, 0 for a pushed state. The next poll is applied
  // even if it repeats the last one: the page has moved off what that one said.
  statePushes: {
    n: 0, at: new Map(), when: new Map(),
    mark(sKey, resultTime = 0) { this.at.set(sKey, ++this.n); this.when.set(sKey, { t: Date.now(), resultTime }); sessionList.lastVersion = 0; },
  },
  // lastETag is {etag, unpainted} for the last /api/sessions body handled
  // (see fetchSessionsPayload); null sends no If-None-Match.
  lastETag: null,
  lastNodesJSON: '',
  // The most recent /api/sessions payload, so the sidebar can re-render
  // locally without re-hitting the server; set by fetchSessions after a render.
  lastSidebarData: null,
  // discovered sessions, merged into sidebar
  discoveredItems: [],
  // last /api/discovered payload, to skip forced re-render when unchanged
  lastDiscoveredJSON: '',
  sessionCounter: 0,
  // [{name, path, node}] from API
  projectsData: [],
  // syncHistory's state: the history list, its tag, and the latest poll's tag
  historySessionsData: [],
  historyTag: '',
  historyPollTag: '',
};

// serverInfo: server-side facts cached by the dashboard.
export const serverInfo = {
  defaultWorkspace: '',
  defaultCLIName: '',
  defaultCLIVersion: '',
  // The last /api/sessions `stats` fetchSessions handled, read by the Home
  // health strip and the settings 关于 rows; null until the first poll.
  lastStatsSnapshot: null,
  // cached LOCAL /api/cli/backends response: {backends, default, detected}
  cliBackends: null,
  cliBackendsFetchedAt: 0,
  // cached /api/access-profiles response: {profiles, default}
  accessProfiles: null,
  accessProfilesFetchedAt: 0,
  // Per-node backend manifest cache for the node-aware new-session picker.
  // Keyed by node id ('local' or a remote node id). Values: {data, at}. The
  // global cliBackends above stays LOCAL-only — every chip / feature-gate /
  // cost-unit consumer reads the local manifest — while the picker resolves
  // the manifest for whichever node the "New Session" modal targets, so a
  // remote node's backends + default drive the picker (picker node-aware fix).
  cliBackendsByNode: {},
};

// timers: the dashboard's polling and debounce timer handles.
export const timers = {
  events: null,
  sessionPoll: null,
  discoveredPoll: null,
  preview: null,
  // Debounced variant: coalesces multiple calls within 300ms into a single fetch.
  // Returns a Promise that resolves after the actual fetch completes.
  fetchDebounce: null,
  fetchDebounceResolvers: [],
  // running_banner's turn watchdog interval, set only while the open session runs.
  turnWatchdog: null,
};

// perSession: per-session maps keyed by session id (sid), each filled and
// pruned in place.
export const perSession = {
  workspaces: {},
  nodes: {},
  // per-session CLI backend picked at creation ("claude" / "kiro" / ...)
  backends: {},
  // per-session access profile picked at creation ("" = global default)
  accessProfiles: {},
  // Copy of the spawn fields the first send consumed: display-only (never
  // sent again) unless that send is rejected, when restoreSpawnFields puts
  // them back. Dropped when the server lists the key.
  // key -> { backend, accessProfile, workspace, node, sendId }
  sentPicks: {},
  // Header-chip picks made on a session that has no server entry yet (created,
  // no message sent). The server parks them and applies them on first spawn;
  // this mirror lets the chips show the pick meanwhile. Dropped on promotion.
  // key -> { model, effort }
  pendingTuning: {},
  // sid(key,node) -> draft text, preserved across session switches and, by
  // draft_store.js, a page death
  drafts: {},
  // sid(key,node) -> the composer attachments (composer.pendingFiles entries)
  // of a session switched away from, put back when it is opened again
  // (stashComposer / restoreComposer). The list is one for the whole composer,
  // so a session's attachments must leave it with the session, or they go
  // out with the next session's send.
  files: {},
  // sessionScrollPos: sid(key,node) -> {fromBottom, atBottom}
  // 记住每个会话上次切走时的 events-scroll 位置，回来时恢复，避免正在阅读
  // 历史被强行拉回底部。atBottom=true 表示离开前就在底，回来后继续走贴底路径，
  // 让新事件照常把视口拉到最新。
  scrollPos: {},
  // sessionUnread: sid(key,node) -> integer count of unread "turn completed" events
  // for sessions that are NOT currently selected. Incremented on running->ready/dead
  // transitions (i.e. the model finished answering) and cleared when the user opens
  // the card. Drives the sidebar chat-style unread bubble.
  unread: {},
  // sessionOptimisticRunning: sid(key,node) -> true when sendMessage flipped
  // state to 'running' locally before the server broadcast arrived. Rolled back
  // by onSendAck on busy/error so the banner doesn't get stuck. Cleared on
  // accepted/queued (server-side session_state takes over) and on any real
  // session_state WS push.
  optimisticRunning: {},
  // sessionOptimisticPrevState: sid(key,node) -> 乐观翻转成 'running' 之前，服务端
  // 最后报告的真实状态。onSessionState 判 dead→running 重订阅时必须用它：翻转发生
  // 在网络往返之前，所以对每一次本页发起的 send，服务端真正的 running 广播到达时
  // sessionsData[sKey].state 恒为 'running'，直接读它会把"进程被回收后从本页发消息"
  // 这个最常见的失联场景判成普通 ready→running。与 sessionOptimisticRunning 同生
  // 同灭。
  optimisticPrevState: {},
  // sessionLastSent: sid(key,node) -> 最近一次发出的用户文本（当前 turn 的输入）。
  // 在 sendMessage 成功发出后记录；turn 自然跑完 (running→ready/dead) 时清掉。
  // 若用户在 running 中点击中断，则把这段文本回填到 #msg-input（Claude Code
  // 的中断-回填行为），方便修改后重发。只在输入框当前为空时回填，避免覆盖
  // 用户已经开始敲的新内容。
  lastSent: {},
  // midTurnSent: sids whose lastSent went out while a turn was already
  // running. Such a send waits in the turn queue (or the CLI's) and still runs
  // after an interrupt, so it is not the interrupted turn's text to refill.
  midTurnSent: new Set(),
  // httpSendPending: sids this tab has an HTTP send in flight for (added before
  // the request leaves, cleared on sync rejection / send_error / the key's next
  // ready|dead state). onSendError gates on it so a send_error that
  // names no send_id is acted on only by a tab that sent on the key — and,
  // unlike sessionLastSent (which carries interrupt re-fill semantics and is
  // only set when there is text), it also covers image-only sends, the main
  // HTTP-send case.
  httpSendPending: new Set(),
};
