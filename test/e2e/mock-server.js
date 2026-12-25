// Shared mock server for naozhi dashboard E2E tests.
// Serves dashboard.html and stubs all API endpoints with configurable responses.
const http = require('http');
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');
const zlib = require('zlib');

const STATIC_DIR = path.join(__dirname, '..', '..', 'internal', 'server', 'static');
// The generated backend contract — the same ES module the dashboard imports.
// Stub paths reference it so a route rename breaks the mock in the same
// commit that regenerates contract.js (#2539). startMockServer listens only
// once it has loaded.
let NZ_CONTRACT;
const contractReady = import(require('url').pathToFileURL(path.join(STATIC_DIR, 'contract.js')).href)
  .then((m) => { NZ_CONTRACT = m.NZ_CONTRACT; });

// sendEntries answers an event route with page.
function sendEntries(res, page, headers = { 'Content-Type': 'application/json' }) {
  res.writeHead(200, headers);
  res.end(JSON.stringify(page));
}

// The dashboard CSP exactly as production serves it (routes.go / #1980).
// A Go drift test (TestDashboardCSP_MockServerHeaderInSync) compares this
// literal against the runtime header, so edit both together.
const MOCK_DASHBOARD_CSP =
  "default-src 'self'; script-src 'self' 'sha256-Dc5Mfm9TcKn7OwTLyG3/T2KjnRh7zV1Xc4ct4adm4/g='; connect-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data: blob:; frame-src 'self' blob:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

/**
 * workflowReply answers GET /api/sessions/workflow for the fixture of one
 * task, as the Go handler does (ext/workflows): rows=none → no rows,
 * since=V&epoch=E → the rows with rev > V when E is the fixture's epoch and
 * V ≤ its version, else all of them; since with rows=none or a lone epoch
 * is a 400. The fixture is the response minus rows_mode and server_now; its
 * workflow.agents holds every row. Returns {status, body}.
 */
function workflowReply(fx, params) {
  const has = (k) => params.has(k);
  // A decimal uint64, as strconv.ParseUint reads it (leading zeros too).
  const sinceText = has('since') ? params.get('since') : null;
  const since = sinceText !== null && /^\d+$/.test(sinceText) && BigInt(sinceText) <= 0xffffffffffffffffn ? BigInt(sinceText) : null;
  const epoch = has('epoch') ? params.get('epoch') : null;
  if ((has('rows') && params.get('rows') !== 'none') || has('since') !== has('epoch')
    || (has('rows') && has('since')) || (sinceText !== null && since === null)
    || (epoch !== null && !/^[0-9a-f]{16}$/.test(epoch))) {
    return { status: 400, body: { error: 'invalid rows, since or epoch parameter' } };
  }
  const all = fx.workflow.agents || [];
  let rowsMode = 'full';
  let rows = all;
  if (has('rows')) {
    rowsMode = 'none';
    rows = [];
  } else if (since !== null && epoch === fx.epoch && since <= BigInt(fx.version)) {
    rowsMode = 'delta';
    rows = all.filter((a) => BigInt(a.rev) > since);
  }
  const body = { ...fx, server_now: Date.now(), rows_mode: rowsMode, workflow: { ...fx.workflow, agents: rows } };
  return { status: 200, body };
}

function defaultSessions() {
  return {
    sessions: [
      {
        key: 'dashboard:direct:2026-01-01-120000-1:myproject',
        state: 'ready',
        platform: 'dashboard',
        agent: 'general',
        cli_name: 'claude',
        cli_version: '1.0.30',
        workspace: '/home/user/workspace/myproject',
        last_active: Date.now() - 60000,
        last_prompt: 'hello world',
        last_activity: '',
        node: 'local',
        project: 'myproject',
      },
      {
        key: 'dashboard:direct:2026-01-01-120001-2:otherproject',
        state: 'running',
        platform: 'dashboard',
        agent: 'reviewer',
        cli_name: 'claude',
        cli_version: '1.0.30',
        workspace: '/home/user/workspace/otherproject',
        last_active: Date.now() - 30000,
        last_prompt: 'review this code',
        last_activity: 'reviewing code',
        node: 'local',
        project: 'otherproject',
      },
      {
        key: 'dashboard:direct:2026-01-01-120002-3:myproject',
        state: 'ready',
        platform: 'dashboard',
        agent: 'general',
        cli_name: 'claude',
        workspace: '/home/user/workspace/myproject',
        last_active: Date.now() - 300000,
        last_prompt: 'fix the bug',
        node: 'local',
        project: 'myproject',
        session_id: 'sess-001',
      },
    ],
    stats: {
      total: 3,
      running: 1,
      ready: 1,
      active: 3,
      uptime: '2h30m00s',
      backend: 'cc',
      max_procs: 20,
      default_workspace: '/home/user/workspace',
      agents: ['general', 'reviewer', 'researcher'],
      projects: [
        { name: 'myproject', path: '/home/user/workspace/myproject', favorite: false, github: true, git_remote_url: 'https://github.com/acme/myproject.git', stableKey: 'dashboard:pj:0123456789abcdef:general' },
        { name: 'otherproject', path: '/home/user/workspace/otherproject', favorite: false, github: false, git_remote_url: '' },
        { name: 'pinned-empty', path: '/home/user/workspace/pinned-empty', favorite: true, github: true, git_remote_url: 'git@github.com:acme/pinned.git' },
      ],
      version: 1,
    },
    history_sessions: [
      {
        session_id: 'hist-001',
        workspace: '/home/user/workspace/myproject',
        project: 'myproject',
        last_prompt: 'old task from yesterday',
        last_active: Date.now() - 86400000,
      },
    ],
    nodes: { local: { display_name: 'Local', status: 'ok' } },
  };
}

function defaultEvents() {
  return [
    { type: 'system', summary: 'session started', time: Date.now() - 10000, uuid: 'ev-sys-0001' },
    { type: 'user', detail: 'hello world', time: Date.now() - 8000, uuid: 'ev-usr-0002' },
    {
      type: 'text',
      detail: 'Hi! Here is some **bold** and `inline code`.\n\n```javascript\nconsole.log("hello");\n```\n\nAnd a table:\n\n| Col A | Col B |\n|-------|-------|\n| 1     | 2     |',
      time: Date.now() - 5000,
      uuid: 'ev-txt-0003',
    },
  ];
}

// defaultCronRuns — 为 cron-001 生成 N 条 recent_runs（混合状态），覆盖
// PR-1 timeline 行选中、sheet 打开、↑↓ 切换、详情 fetch、followup #1
// scroll-into-view（多于 timeline 可视区） 等场景。
function defaultCronRuns() {
  const now = Date.now();
  const head = [
    { run_id: 'run-aaaa1111', state: 'failed',    started_at: now - 1*60*60*1000, ended_at: now - 1*60*60*1000 + 31000, duration_ms: 31000, trigger: 'cron',   session_id: 'sess-fail0001', error_class: 'network' },
    { run_id: 'run-bbbb2222', state: 'succeeded', started_at: now - 2*60*60*1000, ended_at: now - 2*60*60*1000 + 12000, duration_ms: 12000, trigger: 'cron',   session_id: 'sess-ok000002' },
    { run_id: 'run-cccc3333', state: 'succeeded', started_at: now - 3*60*60*1000, ended_at: now - 3*60*60*1000 + 9000,  duration_ms: 9000,  trigger: 'manual', session_id: 'sess-ok000003' },
    { run_id: 'run-dddd4444', state: 'skipped',   started_at: now - 4*60*60*1000, ended_at: now - 4*60*60*1000 + 100,   duration_ms: 100,   trigger: 'cron'                                  },
    { run_id: 'run-eeee5555', state: 'succeeded', started_at: now - 5*60*60*1000, ended_at: now - 5*60*60*1000 + 11000, duration_ms: 11000, trigger: 'cron',   session_id: 'sess-ok000005' },
  ];
  // 后追 15 条 succeeded 充实 timeline 让 followup #1 测试可触发 scroll
  const tail = [];
  for (let i = 6; i <= 20; i++) {
    const id = String(i).padStart(4, '0');
    tail.push({
      run_id: 'run-tail' + id,
      state: 'succeeded',
      started_at: now - i*60*60*1000,
      ended_at:   now - i*60*60*1000 + 10000,
      duration_ms: 10000,
      trigger: 'cron',
      session_id: 'sess-tail' + id,
    });
  }
  return head.concat(tail);
}

function defaultCronJobs() {
  return [
    {
      id: 'cron-001',
      schedule: '@every 1h',
      prompt: 'check server status',
      work_dir: '/home/user/workspace/myproject',
      paused: false,
      created_at: Date.now() - 86400000,
      next_run: Date.now() + 3600000,
      last_run_at: Date.now() - 3600000,
      last_result: 'Server is healthy',
      recent_runs: defaultCronRuns(),
      stats: { total: 120, succeeded: 110, failed: 8, skipped: 2 },
    },
    {
      id: 'cron-002',
      schedule: '0 9 * * 1-5',
      prompt: 'daily report',
      work_dir: '/home/user/workspace/otherproject',
      paused: true,
      created_at: Date.now() - 172800000,
      next_run: Date.now() + 86400000,
    },
  ];
}

function defaultProjects() {
  return [
    { name: 'myproject', path: '/home/user/workspace/myproject' },
    { name: 'otherproject', path: '/home/user/workspace/otherproject' },
  ];
}

// defaultGitStates maps a session key → GET /api/sessions/git payload, one per
// chip shape: main-tree branch, linked worktree, and (by omission) non-repo.
function defaultGitStates() {
  return {
    'dashboard:direct:2026-01-01-120000-1:myproject': {
      is_repo: true,
      workspace: '/home/user/workspace/myproject',
      root: '/home/user/workspace/myproject',
      repo: 'myproject',
      branch: 'master',
    },
    'dashboard:direct:2026-01-01-120001-2:otherproject': {
      is_repo: true,
      workspace: '/home/user/workspace/otherproject/.claude/worktrees/feat-x',
      root: '/home/user/workspace/otherproject/.claude/worktrees/feat-x',
      repo: 'otherproject',
      branch: 'worktree-feat-x',
      worktree: 'feat-x',
    },
  };
}

/**
 * Start a mock HTTP server.
 * @param {object} [overrides] - Override specific route handlers.
 * @param {boolean} [overrides.shim] - false serves dashboard.html without the e2e shim, as production does.
 * @param {object} [overrides.sessions] - Custom sessions response. A `history_sessions` key
 *   in it is not served there: like the backend, /api/sessions carries stats.history_tag and
 *   GET /api/sessions/history serves the list.
 * @param {object[]} [overrides.events] - Custom events response.
 * @param {object} [overrides.workflows] - task_id → GET /api/sessions/workflow fixture ({epoch, version,
 *   workflow: WireView with every row in agents, result?, logs?, logs_truncated?, result_unavailable?});
 *   the route applies rows=none / since=&epoch= to it and 404s task ids not listed. A test may edit
 *   the object in place; each request reads it then.
 * @param {number} [overrides.workflowDelayMs] - Hold GET /api/sessions/workflow answers this long.
 * @param {object[]} [overrides.replyHits] - GET /api/sessions/history?q= hits ({key | session_id,
 *   time, uuid, snippet}); the route answers those whose snippet holds q and records q in
 *   historySearchCalls.
 * @param {object[]} [overrides.outputs] - GET /api/sessions/outputs entries (activity.Output wire
 *   shape, newest first); ?key= filters them. A test may edit the array in place.
 * @param {object} [overrides.sessionDetails] - key → GET /api/sessions/detail payload.
 * @param {object} [overrides.notes] - key → GET /api/sessions/notes entries (note.Note wire shape,
 *   oldest first); other keys list none. A test may edit the arrays in place. POST
 *   /api/sessions/notes/useless ({key, id}) lands in noteUselessCalls and marks that entry
 *   useless, answering {note}; 404 for a note not listed.
 * @param {boolean} [overrides.noteUselessFail] - that POST answers 500 and marks nothing.
 * @param {object} [overrides.digests] - key → the session's digest markdown, GET
 *   /api/sessions/digest?key= answers {key, updated, markdown}; other keys 404, as a session
 *   without one does. Each request's key lands in digestCalls. A test may edit it in place.
 * @param {object} [overrides.inbox] - GET /api/inbox body ({open, closed, counts, paused_until});
 *   POST /api/inbox/close moves the item from open to closed, /decide with its answer (each with
 *   state, closed_by and closed_at, as the gateway closes one);
 *   an open item with `expire` (a why) answers /decide 409 as an expired question does and moves
 *   to closed with closed_why (§15.14 ④) — a line's question (source `ask:front:<line id>`) with
 *   `quiet` besides, as the gateway closes one you settled yourself, and leading the line's
 *   frontActivity when the test gives it one,
 *   PUT / DELETE /api/inbox/pause set
 *   paused_until, and pause or resume custody with it (D94: one pause). Every write lands in
 *   inboxCalls. Unset, the routes 404.
 * @param {object} [overrides.frontTalk] - the conversations of the lines of work, by line id:
 *   {front, sessions, entries}, entries oldest first, each {key, title, kind, time, event | note,
 *   report} as GET /api/planner/fronts/talk gives them (kind: user | brief | relay | reply | report |
 *   ask | note | handed — the last of no session: {key: '', kind, time, text}). With overrides.inbox, the
 *   items whose source is `ask:front:<line id>` (open or closed) join the line's entries as the
 *   Planner's questions about it ({key: '', kind: 'question', time: created, item}), each as the
 *   inbox holds it when read; one closed since a mark comes again with the next news, as the
 *   gateway gives it. The route pages them as the gateway does: no cursor is the latest `limit` (100)
 *   with has_more, `before` (the cursor to go back with) and `mark`; ?before= the page before it;
 *   ?after= what came from that mark on (the mark's own time included), oldest first, with the
 *   next mark and, as the gateway answers it, no `sessions`; after=0 is a 400. `hold` (a time, a
 *   reply whose turn still runs) is given with the latest page and the news as it stands; the
 *   ?hold= a page gives back is recorded, nothing more. `late` (entries, not served with a page)
 *   are replies written before the mark whose turn ended since: the next news gives them once,
 *   ahead of what came after the mark, and they join `entries`. A line overrides.fronts lists with no
 *   conversation here has an empty one (its members as its sessions); any other id is a 404.
 *   Every read lands in frontTalkCalls ({id, before, after, hold, limit}). With neither this nor
 *   overrides.fronts the route 404s.
 * @param {object} [overrides.frontSend] - POST /api/planner/fronts/send ({id | key, text, file_ids}):
 *   lands in frontSendCalls and answers 202 {status, route, key} — `route` (sent | reopened |
 *   handed, default sent) and `key` as given, else the key posted, else the line's first session in
 *   frontTalk, else planner:main (always planner:main when handed). `fail: {status, error,
 *   files_consumed}` answers that instead; a ledger that is not writable (overrides.fronts.writable
 *   false) answers 403, as a gateway of before D153 does a request not from loopback. A message that reached a session is
 *   added to the line's frontTalk entries as what you said, so the next read shows it; one handed
 *   to the Planner is added as a `handed` entry, as the gateway journals it with the line (a line
 *   overrides.fronts lists gets a conversation for it), and leads the line's frontActivity. Read on
 *   each request: a test changes route / fail between sends. Unset, the route 404s.
 * @param {object} [overrides.frontActivity] - GET /api/planner/fronts/activity?id=: what was done
 *   for each line, by line id, the latest first: [{id, time (ISO), kind, key, title, text, why}],
 *   served as {activity}. A line overrides.fronts lists with none here has an empty list; any other
 *   id is a 404. `frontActivityFail` (a status) answers that instead while set. Every read's id
 *   lands in frontActivityCalls. With neither this nor overrides.fronts the route 404s.
 * @param {object} [overrides.fronts] - GET /api/planner/fronts body ({fronts, items, writable}; each
 *   line may carry `members`, its sessions [{key, title, live, reopen, last_active, status, task}],
 *   and `todos`, the promises listed under it as GET /api/tasks rows them (give the same objects
 *   as overrides.tasks holds, so a state set there shows here, as the gateway rows both from one
 *   store), and the body `loose`, the sessions on no line, as the gateway lists them — served as given); POST
 *   /api/planner/fronts lands in frontsCalls and edits or closes the line when writable (403 otherwise);
 *   {item} adds an open item (id i<n>, from user) and {item_done} drops one. `itemsFail` (not served)
 *   makes those two answer 500. `findings` (served) are the patrol findings the items point at, by
 *   ref, and `listed` (served) the ones that wait with no item ([{ref, title, workspace, first}]);
 *   POST /api/planner/patrol/decide lands in patrolCalls and, when writable (403 otherwise),
 *   does what the gateway does: skip drops the finding's item (or the listed finding), mute_kind
 *   drops it with the workspace's other findings of its kind nobody has in hand, mute_ws drops the
 *   patrol's items and listed findings of the workspace, do marks the finding doing and makes a
 *   listed one an item. `decideFail` (not served, a message) makes it answer 409 with that message.
 * @param {object} [overrides.meetings] - GET /api/meetings body ({status, meetings}) and
 *   `details` (id → GET /api/meetings/{id} body); POST /api/meetings/stop clears
 *   status.recording, every POST / DELETE lands in meetingCalls. Unset, the routes 404.
 * @param {object} [overrides.tasks] - GET /api/tasks body ({tasks}, task.Task wire shape); POST
 *   /api/tasks/state sets the task's state as the user's and lands in tasksCalls; POST
 *   /api/tasks/stop marks the task done as the user's ('已停止') and lands in taskStopCalls;
 *   POST /api/tasks/seen ({ids} or {all:true}) clears the tasks' `new` and lands in
 *   tasksSeenCalls. As the gateway's viewing sink does, GET /api/tasks clears the `new` of
 *   the task a socket's latest viewing frame names (with ws: true). Unset, the routes 404.
 *   `tasksSeenFail` makes POST /api/tasks/seen answer 500 and clear nothing, `tasksStateFail`
 *   POST /api/tasks/state answer 500 and set nothing; the reads of
 *   GET /api/tasks are counted in tasksReads.
 * @param {object} [overrides.custody] - GET /api/custody body ({paused, paused_at, sessions}, the
 *   custody.Status wire shape of the sessions in custody); ?key= answers {paused, session}. PUT
 *   /api/custody ({key, on}) sets the session's switch as the user's, ({key, watch}) its 观察 (a
 *   session with it off stays listed, with watch:false, and leaves overrides.tasks' 你开的), each
 *   landing in custodyCalls;
 *   PUT / DELETE /api/custody/pause set paused. A session in custody the tab last said it views
 *   (a viewing frame on the latest socket) reads as deferred, as the gateway holds it. POST
 *   /api/custody/undo ({key}) lands in custodyCalls as {undo: key} and answers {answer: undo}, or
 *   404 without overrides.custody.undo. Unset, the routes 404.
 * @param {object} [overrides.planner] - GET /api/planner body ({enabled, stopped, key, alive});
 *   POST /api/planner/state sets `stopped` and lands in plannerStateCalls. Unset, the routes 404.
 *   POST /api/planner/memory/forget ({workspace, name}) lands in plannerForgetCalls and answers
 *   200 the first time a name is taken back, 404 after.
 * @param {object[]} [overrides.plannerEvents] - GET /api/sessions/events answer for key=planner:main
 *   (the other keys keep the default events). A test may push to it. POST /api/planner/send
 *   (with overrides.planner) lands in plannerSendCalls and answers 202, or 409 while stopped.
 * @param {object[]} [overrides.plannerNotes] - GET /api/planner/notes answer ({time, text}, the
 *   gateway's journaled notes in the Planner conversation). Unset, the route 404s.
 * @param {object[]} [overrides.plannerBriefs] - GET /api/planner/briefs answer (the morning
 *   briefs, newest first: {day, at, sent, counts, markdown}). Unset, the route 404s.
 * @param {object} [overrides.remote] - node → the Planner a node runs (docs/rfc/remote-planner.md):
 *   {planner, tasks, inbox, custody, notes: {key: [...]}, digests: {key: md}, events: {key: [...]}}. /api/remote/<node>/<route>
 *   answers the GETs of /api/planner, /api/tasks, /api/inbox, /api/custody, /api/planner/briefs,
 *   /api/planner/notes, /api/system/health, /api/sessions/notes and /api/sessions/digest from it; every write lands in
 *   remoteCalls ({node, method, path, body}) and answers 202 — a POST /api/planner/send also
 *   runs remote[node].onSend(body) when set, and POST /api/inbox/close or /decide moves the
 *   node's item from open to closed, as this node's moves; GET /api/sessions/events?node=<node>
 *   answers events[key]. A node with `offline: true` answers 503, as the primary does. Unset, 404.
 *   A node's ledger of the lines of work is the node's own {fronts, frontTalk, frontSend,
 *   frontActivity} (and its inbox, for the Planner's questions about a line), each as the
 *   override of that name is for this node: /api/remote/<node>/planner/fronts, fronts/talk,
 *   fronts/send, fronts/activity and patrol/decide do there what the same routes do here. Each
 *   lands in remoteCalls too (a read with its `query`), a write once more in the node's own list.
 *   Without `fronts` (a node of a version that serves no ledger to another's page) they 404.
 * @param {object} [overrides.memories] - the 懂你 section's memories (planner RFC §15.15 ⑦):
 *   {writable, claude_md, groups: [...], files: {'<project>/<name>': fileResponse}}. GET /api/memories
 *   answers {writable, claude_md, groups}; GET /api/memories/file answers files[key] or 404
 *   memory_gone; PUT takes the text when its version is the file's (bumping it), else 409 with the
 *   file as it is; DELETE (status overrides.memories.deleteStatus when set; a version not the
 *   file's is 409 with the file as it is) drops the file and the
 *   entry. Every PUT / DELETE lands in memoryCalls ({method, project, name, version, text}).
 *   overrides.remote[node].memories is the same for a node, read-only (GETs). Unset, the routes 404.
 * @param {boolean} [overrides.uploads] - If true, POST /api/sessions/upload takes the file and
 *   answers {id: 'up-<n>', kind, size, name} (image_inline, file_ref for a PDF); each lands in
 *   uploadCalls ({id, bytes}). Unset, the route 404s and an upload fails.
 * @param {object} [overrides.keyEvents] - key → GET /api/sessions/events answer for that key.
 * @param {string[]} [overrides.eventsMissing] - keys GET /api/sessions/events answers 404 for.
 * @param {object[]} [overrides.cronJobs] - Custom cron jobs response.
 * @param {object} [overrides.cronListMeta] - Extra top-level fields merged into GET /api/cron
 *   (timezone / timezone_abbr / timezone_label ...). recent_runs_cap defaults to 5 like the backend.
 * @param {boolean} [overrides.requireAuth] - If true, require bearer token.
 * @param {string} [overrides.authToken] - Expected token value.
 * @param {string} [overrides.loginStatus400] - The FIRST POST /api/auth/login answers 400 with
 *   this string as the JSON "error" (the trusted_proxy XFF refusal); later logins take the
 *   normal token check.
 * @param {number} [overrides.sendStatus] - Status code for POST /api/sessions/send.
 * PATCH /api/sessions/label lands in labelCalls (each with the status answered); a label over
 * 128 bytes is refused with 400, as the real handler does.
 * @param {number} [overrides.labelStatus] - Status code for every PATCH /api/sessions/label.
 * POST /api/scratch/open lands in scratchOpenCalls; POST /api/scratch/{id}/promote lands in
 * scratchPromoteCalls and lists overrides.scratchPromoteKey (default a dashboard aside key) as
 * a ready session, answering {key}.
 * @param {boolean} [overrides.ws] - If true, accept /ws upgrades with a minimal
 *   WebSocket server (auth → auth_ok, everything else recorded). Default: no
 *   upgrade listener, so the dashboard falls back to polling.
 * @param {boolean} [overrides.wsHoldAuth] - With ws:true, record the dashboard's
 *   {type:'auth'} but never answer it, so wsm stays in AUTH (authenticating).
 * @param {{html: string, csp: string}} [overrides.dashboardPage] - Serve this page
 *   and CSP at /dashboard instead of the raw file and MOCK_DASHBOARD_CSP: the
 *   page Go renders, written by tools/render-dashboard.
 * @returns {Promise<{server: http.Server, port: number, url: string}>}
 */
function startMockServer(overrides = {}) {
  // e2e-shim (#2941): production exports exactly one global, window.nz,
  // and carries no test surface. The mock injects test/e2e/e2e-shim.js,
  // which imports the modules' exports and mirrors the names the suite
  // probes onto window and window.nz.test. New tests should use nz.test.*.
  // overrides.shim === false serves the page exactly as production does.
  const rendered = overrides.dashboardPage;
  const page = rendered ? rendered.html : fs.readFileSync(path.join(STATIC_DIR, 'dashboard.html'), 'utf8');
  const dashboardCSP = rendered ? rendered.csp : MOCK_DASHBOARD_CSP;
  const html = overrides.shim === false
    ? page
    : page.replace('</body>', '<script type="module" src="/e2e-shim.js"></script>\n</body>');
  const manifest = fs.readFileSync(path.join(STATIC_DIR, 'manifest.json'), 'utf8');

  const sessionsData = overrides.sessions || defaultSessions();
  const historyData = sessionsData.history_sessions || [];
  // historyTag mirrors historyContentTag: the list's content hash, '' for none.
  const tagOf = list => list.length ? crypto.createHash('sha256').update(JSON.stringify(list)).digest('hex').slice(0, 32) : '';
  const historyTag = () => tagOf(historyData);
  // sessionsBody is the /api/sessions body the backend would send for sessionsData.
  const sessionsBody = () => {
    const { history_sessions: _legacy, ...body } = sessionsData;
    const tag = historyTag();
    return tag && body.stats ? { ...body, stats: { ...body.stats, history_tag: tag } } : body;
  };
  const eventsData = overrides.events || defaultEvents();
  // The server's in-memory ring (EventEntries, default 500).
  const eventsRingSize = 500;
  const cronJobsData = overrides.cronJobs || defaultCronJobs();
  // 与后端 cronListResp 对齐：recent_runs_cap 恒为 recentRunsPerJob(5)；时区字段按需注入。
  const cronListMeta = Object.assign({ recent_runs_cap: 5 }, overrides.cronListMeta || {});
  const gitStates = defaultGitStates();
  const workflows = overrides.workflows || {};
  const outputs = overrides.outputs || [];
  const sessionDetails = overrides.sessionDetails || {};
  const notesData = overrides.notes || {};
  const noteUselessCalls = [];
  const digestsData = overrides.digests || {};
  const digestCalls = [];
  const outputsCalls = [];
  const historySearchCalls = [];
  // POST /api/sessions/override bodies, in order.
  const overrideCalls = [];
  const inboxData = overrides.inbox || null;
  const inboxCalls = [];
  const meetingsData = overrides.meetings || null;
  const meetingCalls = [];
  const apiWatchCalls = [];
  const tasksCalls = [];
  const frontsCalls = [];
  const frontTalkCalls = [];
  const frontSendCalls = [];
  const frontActivityCalls = [];
  const patrolCalls = [];
  const localLedgerCalls = { fronts: frontsCalls, talk: frontTalkCalls, send: frontSendCalls, activity: frontActivityCalls, patrol: patrolCalls };
  // LEDGER_ROUTES are the routes ledgerRoute serves.
  const LEDGER_ROUTES = new Set([NZ_CONTRACT.API.planner_fronts, NZ_CONTRACT.API.planner_fronts_talk, NZ_CONTRACT.API.planner_fronts_send,
    NZ_CONTRACT.API.planner_fronts_activity, NZ_CONTRACT.API.planner_patrol_decide]);
  // nodeLedgerCalls is where a node's ledger requests land: lists of its
  // own, as this node's are kept, each write also in remoteCalls ({node,
  // method, path, body}) with the node's other writes.
  const nodeLedgers = new Map();
  function nodeLedgerCalls(nodeID) {
    if (!nodeLedgers.has(nodeID)) {
      const writes = (path) => {
        const list = [];
        const push = list.push.bind(list);
        list.push = (body) => { remoteCalls.push({ node: nodeID, method: 'POST', path, body }); return push(body); };
        return list;
      };
      nodeLedgers.set(nodeID, {
        fronts: writes(NZ_CONTRACT.API.planner_fronts), send: writes(NZ_CONTRACT.API.planner_fronts_send),
        patrol: writes(NZ_CONTRACT.API.planner_patrol_decide), talk: [], activity: [],
      });
    }
    return nodeLedgers.get(nodeID);
  }
  const taskStopCalls = [];
  const tasksSeenCalls = [];
  let tasksReads = 0;
  const custodyData = overrides.custody || null;
  const custodyCalls = [];
  // custodyShown is a session's custody as the gateway reports it: held back
  // while the tab's latest viewing frame names it (custody.Engine.Status).
  const custodyShown = (st) => {
    const conn = wsConnections[wsConnections.length - 1];
    const frames = conn ? conn.messages.filter(m => m.type === NZ_CONTRACT.WS.viewing) : [];
    const viewed = frames.length ? frames[frames.length - 1].key : '';
    return st.state === 'on' && viewed && st.key === viewed ? { ...st, state: 'deferred' } : st;
  };
  // pauseCustody is custody's side of a pause (/api/custody/pause, or the
  // inbox's that pauses both).
  const pauseCustody = (paused) => {
    if (!custodyData) return;
    custodyData.paused = paused;
    custodyData.paused_at = paused ? new Date().toISOString() : undefined;
    for (const st of custodyData.sessions) if (st.state === 'on' || st.state === 'paused') st.state = paused ? 'paused' : 'on';
  };
  const plannerData = overrides.planner || null;
  const plannerStateCalls = [];
  const plannerForgetCalls = [];
  const plannerEvents = overrides.plannerEvents || null;
  const plannerNotes = overrides.plannerNotes || null;
  const plannerBriefs = overrides.plannerBriefs || null;
  const plannerSendCalls = [];
  const labelCalls = [];
  const scratchOpenCalls = [];
  const scratchPromoteCalls = [];
  const uploadCalls = [];
  const memoriesData = overrides.memories || null;
  const memoryCalls = [];
  const remoteData = overrides.remote || {};
  const remoteCalls = [];
  const keyEvents = overrides.keyEvents || {};
  const workflowDelayMs = overrides.workflowDelayMs || 0;
  // Every GET /api/sessions/workflow, as its query parameters.
  const workflowCalls = [];
  const requireAuth = overrides.requireAuth || false;
  const authToken = overrides.authToken || 'test-token-123';
  const loginStatus400 = overrides.loginStatus400 || '';

  let sendCalls = [];
  let bindCalls = [];
  // DELETE /api/sessions bodies, in order.
  const deleteCalls = [];
  let loginCalls = [];
  let devices = overrides.devices || [];
  const deviceCalls = [];
  const pushCalls = [];
  let favoriteCalls = [];
  let authedCookies = new Set();
  // listSession lists key as a ready dashboard session, as a send or a
  // promote makes one.
  const listSession = (key, workspace, prompt) => {
    if ((sessionsData.sessions || []).some(x => x.key === key)) return;
    (sessionsData.sessions = sessionsData.sessions || []).push({
      key, state: 'ready', platform: 'dashboard', agent: 'general', cli_name: 'claude',
      workspace, last_active: Date.now(), last_prompt: prompt, node: 'local',
    });
    if (sessionsData.stats && typeof sessionsData.stats.version === 'number') sessionsData.stats.version++;
  };

  // ledgerRoute serves the ledger of the lines of work, each line's
  // conversation and what is said to it, out of src ({fronts, frontTalk,
  // frontSend, frontActivity, frontActivityFail, inbox}): overrides itself
  // for this node's routes, overrides.remote[node] for the same routes of a
  // node (/api/remote/<node>/…, which the primary forwards). calls is
  // where each request lands. It returns whether the route was one of
  // these and src serves it.
  function ledgerRoute(src, calls, auth, route, req, res, url) {
    // The ledger of the lines of work (src.fronts: {fronts, items,
    // writable}). A POST lands in calls.fronts and, when writable, changes
    // the line as the gateway does: the fields named, "" clearing one, close
    // dropping it from the open list; {item} adds an open item and
    // {item_done} drops one, both answering 500 while itemsFail is set.
    if (route === NZ_CONTRACT.API.planner_fronts && req.method === 'GET' && src.fronts) {
      if (!auth()) return true;
      const { itemsFail: _, decideFail: __, ...ledger } = src.fronts;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(ledger));
      return true;
    }
    if (route === NZ_CONTRACT.API.planner_fronts && req.method === 'POST' && src.fronts) {
      if (!auth()) return true;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        calls.fronts.push(req2);
        if (!src.fronts.writable) { res.writeHead(403, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: 'fronts_readonly_remote' })); return; }
        if (req2.item || req2.item_done) {
          if (src.fronts.itemsFail) { res.writeHead(500, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: '台账写不进去' })); return; }
          const items = src.fronts.items || (src.fronts.items = []);
          let it;
          if (req2.item) {
            it = { id: 'i' + String(calls.fronts.length).padStart(7, '0'), from: 'user', created: new Date().toISOString(), ...req2.item };
            items.push(it);
          } else {
            it = items.find(x => x.id === req2.item_done);
            if (!it) { res.writeHead(404, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: '找不到这条未了事项' })); return; }
            src.fronts.items = items.filter(x => x !== it);
          }
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify(it));
          return;
        }
        const f = src.fronts.fronts.find(x => x.id === req2.id);
        if (!f) { res.writeHead(404); res.end(); return; }
        for (const k of ['state', 'next', 'waiting']) if (typeof req2[k] === 'string') f[k] = req2[k];
        f.updated = new Date().toISOString();
        if (req2.close) src.fronts.fronts = src.fronts.fronts.filter(x => x.id !== req2.id);
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(f));
      });
      return true;
    }
    // The conversation of a line of work (src.frontTalk, by line id),
    // paged as the gateway pages it: the latest page, the one before a
    // cursor, or the news from a mark on.
    if (route === NZ_CONTRACT.API.planner_fronts_talk && req.method === 'GET' && (src.frontTalk || src.fronts)) {
      if (!auth()) return true;
      const q = url.searchParams;
      const id = q.get('id') || '';
      const before = Number(q.get('before') || 0);
      const limit = Math.min(Number(q.get('limit') || 100), 200);
      calls.talk.push({ id, before, after: q.has('after') ? Number(q.get('after')) : null,
        hold: q.has('hold') ? Number(q.get('hold')) : null, limit });
      // A line the ledger lists with no conversation given has an empty one,
      // as the gateway answers for a line whose sessions said nothing yet.
      const listed = src.fronts && (src.fronts.fronts || []).find(f => f.id === id);
      const talk = (src.frontTalk || {})[id] || (listed ? { front: listed, sessions: listed.members || [], entries: [] } : null);
      if (!talk) { res.writeHead(404, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: '没有这条工作线' })); return true; }
      // The Planner's questions about the line, as the inbox holds them now.
      const asked = src.inbox
        ? (src.inbox.open || []).concat(src.inbox.closed || []).filter(it => it.source === 'ask:front:' + id)
          .map(it => ({ key: '', kind: 'question', time: Date.parse(it.created), item: it }))
        : [];
      const all = (talk.entries || []).concat(asked).sort((a, b) => a.time - b.time);
      const out = { front: talk.front || { id, name: id }, entries: [], has_more: false };
      if (q.has('after')) {
        const after = Number(q.get('after'));
        if (!(after > 0)) { res.writeHead(400, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: 'id、before、after 或 hold 不对' })); return; }
        const news = all.filter(e => e.time >= after);
        // A question asked before the mark that closed since comes again.
        const closed = asked.filter(e => e.time < after && e.item.state === 'closed' && Date.parse(e.item.closed_at) >= after);
        out.entries = closed.concat(news.slice(0, limit));
        out.has_more = news.length > limit;
        out.mark = Math.max(news.length ? out.entries[out.entries.length - 1].time : after, closed.length ? Date.now() : 0);
        if (talk.hold) out.hold = talk.hold;
        // Replies whose turn ended since the mark, written before it: given
        // once, ahead of the news, as the gateway gives a late reply.
        if (talk.late && talk.late.length) {
          out.entries = talk.late.concat(out.entries);
          (talk.entries || (talk.entries = [])).push(...talk.late);
          talk.late = [];
        }
      } else {
        out.sessions = talk.sessions || [];
        const older = before ? all.filter(e => e.time < before) : all;
        out.entries = older.slice(-limit);
        out.has_more = older.length > limit;
        if (out.has_more) out.before = out.entries[0].time;
        if (!before) {
          out.mark = all.length ? all[all.length - 1].time : 1;
          if (talk.hold) out.hold = talk.hold;
        }
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(out));
      return true;
    }
    // What you say to a line of work, or to one session of the page
    // (src.frontSend). Lands in calls.send.
    if (route === NZ_CONTRACT.API.planner_fronts_send && req.method === 'POST' && src.frontSend) {
      if (!auth()) return true;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        calls.send.push(req2);
        const cfg = src.frontSend;
        const json = (code, obj) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(obj)); };
        if (src.fronts && src.fronts.writable === false) return json(403, { error: 'fronts_readonly_remote' });
        if (cfg.fail) {
          const { status, ...rest } = cfg.fail;
          return json(status || 403, rest);
        }
        let talk = (src.frontTalk || {})[req2.id];
        const route = cfg.route || 'sent';
        if (route === 'handed' && req2.id) {
          // The gateway journals the words with the line: its conversation
          // holds them from here on, and its activity says so.
          const listed = src.fronts && (src.fronts.fronts || []).find(f => f.id === req2.id);
          if (!talk && listed) {
            talk = { front: listed, sessions: listed.members || [], entries: [] };
            (src.frontTalk || (src.frontTalk = {}))[req2.id] = talk;
          }
          const time = Date.now();
          if (talk) (talk.entries || (talk.entries = [])).push({ key: '', kind: 'handed', time, text: req2.text || '' });
          const acts = (src.frontActivity || {})[req2.id];
          if (acts) acts.unshift({ id: 'front' + time, time: new Date(time).toISOString(), kind: 'handed', text: '这件事没有能接着聊的会话，你的话交给了 Planner 续派', why: req2.text || '' });
        }
        const first = talk && talk.sessions && talk.sessions[0] ? talk.sessions[0].key : '';
        const key = route === 'handed' ? 'planner:main' : cfg.key || req2.key || first || 'planner:main';
        if (talk && route !== 'handed') {
          const time = Date.now();
          const sess = (talk.sessions || []).find(x => x.key === key);
          (talk.entries || (talk.entries = [])).push({
            key, title: sess ? sess.title : '', kind: 'user', time,
            event: { uuid: 'fs' + calls.send.length, type: 'user', time, summary: req2.text || '', detail: req2.text || '' },
          });
        }
        json(202, { status: cfg.status || 'accepted', route, key });
      });
      return true;
    }
    // What was done for a line of work (src.frontActivity, by line id).
    if (route === NZ_CONTRACT.API.planner_fronts_activity && req.method === 'GET' && (src.frontActivity || src.fronts)) {
      if (!auth()) return true;
      const id = url.searchParams.get('id') || '';
      calls.activity.push(id);
      const json = (code, obj) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(obj)); };
      if (src.frontActivityFail) { json(src.frontActivityFail, { error: '读不到' }); return true; }
      const listed = src.fronts && (src.fronts.fronts || []).some(f => f.id === id);
      const acts = (src.frontActivity || {})[id];
      if (!acts && !listed) { json(404, { error: '没有这条工作线' }); return true; }
      json(200, { activity: acts || [] });
      return true;
    }
    if (route === NZ_CONTRACT.API.planner_patrol_decide && req.method === 'POST' && src.fronts) {
      if (!auth()) return true;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        calls.patrol.push(req2);
        const fail = (code, error) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error })); };
        const led = src.fronts;
        if (!led.writable) return fail(403, 'patrol_readonly_remote');
        if (led.decideFail) return fail(409, led.decideFail);
        const items = led.items || [];
        const listed = led.listed || [];
        const findings = led.findings || {};
        const refOf = (x) => (x.from === 'patrol' && String(x.source || '').startsWith('patrol:') ? x.source.slice(7) : '');
        if (req2.choice === 'mute_ws') {
          led.items = items.filter(x => !(x.from === 'patrol' && x.workspace === req2.workspace && !String(x.source || '').startsWith('check:routine:')));
          led.listed = listed.filter(l => l.workspace !== req2.workspace);
        } else {
          const f = findings[req2.ref];
          const it = items.find(x => refOf(x) === req2.ref);
          const li = listed.find(l => l.ref === req2.ref);
          if (!f || !(it || li)) return fail(404, '没有这条巡查发现');
          const ws = it ? it.workspace : li.workspace;
          if (req2.choice === 'do') {
            f.state = 'doing';
            // Said to be done, a listed finding is an open item from then on.
            if (li) {
              led.listed = listed.filter(l => l !== li);
              led.items = items.concat([{ id: 'i' + String(calls.patrol.length).padStart(7, '0'), text: li.title, from: 'patrol', workspace: ws, source: 'patrol:' + li.ref, created: new Date().toISOString() }]);
            }
          }
          if (req2.choice === 'skip') { led.items = items.filter(x => x !== it); led.listed = listed.filter(l => l !== li); }
          if (req2.choice === 'mute_kind') {
            const gone = (ref, w) => { const o = findings[ref]; return ref === req2.ref || (o && w === ws && o.kind === f.kind && o.state !== 'dispatched' && o.state !== 'pr'); };
            led.items = items.filter(x => !(x === it || gone(refOf(x), x.workspace)));
            led.listed = listed.filter(l => !gone(l.ref, l.workspace));
          }
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ status: 'ok' }));
      });
      return true;
    }
    return false;
  }

  const server = http.createServer((req, res) => {
    // Auth check helper
    const checkAuth = () => {
      if (!requireAuth) return true;
      const authHeader = req.headers['authorization'];
      if (authHeader === 'Bearer ' + authToken) return true;
      const cookie = req.headers['cookie'] || '';
      if (cookie.includes('naozhi_auth=valid')) return true;
      res.writeHead(401, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ error: 'unauthorized' }));
      return false;
    };

    const url = new URL(req.url, 'http://localhost');
    const pathname = url.pathname;

    // Dashboard stylesheets (#2559 split them out of the inline <style>).
    // Served from disk so a layout-sensitive spec sees the same cascade as
    // production; an unknown name 404s like the Go handler does.
    if (pathname.startsWith('/static/css/')) {
      const name = pathname.slice('/static/css/'.length);
      if (!/^[\w.]+\.css$/.test(name)) { res.writeHead(404); res.end(); return; }
      let body;
      try { body = fs.readFileSync(path.join(STATIC_DIR, 'css', name)); }
      catch { res.writeHead(404); res.end(); return; }
      res.writeHead(200, { 'Content-Type': 'text/css; charset=utf-8' });
      res.end(body);
      return;
    }

    // Vendored libraries (KaTeX, mermaid): the same tree the Go handlers
    // serve, with the same types; a file embedded as <name>.gz is served as
    // <name>; anything outside the tree 404s.
    if (pathname.startsWith('/static/vendor/')) {
      const rel = pathname.slice('/static/'.length);
      const type = { '.js': 'application/javascript', '.css': 'text/css; charset=utf-8', '.woff2': 'font/woff2' }[path.extname(rel)];
      const file = path.join(STATIC_DIR, rel);
      let body;
      try {
        if (!type || rel.split('/').includes('..')) throw new Error('outside the tree');
        body = fs.existsSync(file) ? fs.readFileSync(file) : zlib.gunzipSync(fs.readFileSync(file + '.gz'));
      } catch { res.writeHead(404); res.end(); return; }
      res.writeHead(200, { 'Content-Type': type });
      res.end(body);
      return;
    }

    if (pathname === '/e2e-shim.js') {
      res.writeHead(200, { 'Content-Type': 'application/javascript' });
      res.end(fs.readFileSync(path.join(__dirname, 'e2e-shim.js')));
      return;
    }

    // Static routes
    if (pathname === '/dashboard') {
      // Mirror the production CSP (routes.go handleDashboard) so the whole
      // Playwright suite runs the dashboard under the real policy — inline
      // handlers or scripts that production would block fail here too.
      // The default MOCK_DASHBOARD_CSP is kept in lockstep by
      // TestDashboardCSP_MockServerHeaderInSync; a dashboardPage override
      // serves the CSP tools/render-dashboard wrote out instead.
      res.writeHead(200, {
        'Content-Type': 'text/html',
        'Content-Security-Policy': dashboardCSP,
      });
      res.end(html);
      return;
    }
    if (pathname === '/manifest.json') {
      res.writeHead(200, { 'Content-Type': 'application/manifest+json' });
      res.end(manifest);
      return;
    }
    // dashboard.html 引用 5 个 /static/*.js（nz_util / dashboard / cron_view /
    // agent_view / asset_browser，PR#1954 拆分后）。逐个白名单伺服跟不上拆分
    // 节奏：漏掉 nz_util.js 时 dashboard.js 因 window.nz 未定义直接崩，所有
    // e2e 卡在 .session-card 不出现。改为目录伺服（仅 .js、basename 防穿越）。
    if (pathname.startsWith('/static/') && pathname.endsWith('.js')) {
      try {
        const js = fs.readFileSync(path.join(STATIC_DIR, path.basename(pathname)));
        res.writeHead(200, { 'Content-Type': 'application/javascript' });
        res.end(js);
      } catch {
        res.writeHead(404);
        res.end();
      }
      return;
    }
    if (pathname.startsWith('/icons/') && pathname.endsWith('.png')) {
      try {
        const png = fs.readFileSync(path.join(STATIC_DIR, 'icons', path.basename(pathname)));
        res.writeHead(200, { 'Content-Type': 'image/png' });
        res.end(png);
      } catch {
        res.writeHead(404);
        res.end();
      }
      return;
    }
    if (pathname === '/sw.js') {
      res.writeHead(200, { 'Content-Type': 'application/javascript' });
      res.end(overrides.push ? fs.readFileSync(path.join(__dirname, '../../internal/server/static/sw.js')) : '// mock sw');
      return;
    }

    // Auth routes
    if (pathname === NZ_CONTRACT.API.auth_login && req.method === 'POST') {
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        loginCalls.push(body);
        if (loginStatus400 && loginCalls.length === 1) {
          res.writeHead(400, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ error: loginStatus400 }));
          return;
        }
        try {
          const data = JSON.parse(body);
          if (data.token === authToken) {
            const id = 'cookie-' + Date.now();
            authedCookies.add(id);
            res.writeHead(200, {
              'Content-Type': 'application/json',
              'Set-Cookie': 'naozhi_auth=valid; Path=/; HttpOnly; Max-Age=2592000',
            });
            res.end(JSON.stringify({ ok: true }));
          } else {
            res.writeHead(401, { 'Content-Type': 'application/json' });
            res.end(JSON.stringify({ error: 'invalid token' }));
          }
        } catch {
          res.writeHead(400);
          res.end('bad json');
        }
      });
      return;
    }

    // Login sessions: overrides.devices is the list; deviceCalls what was signed out.
    if (pathname.startsWith(NZ_CONTRACT.API.auth_devices)) {
      if (req.method === 'GET') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ enabled: !!overrides.devices, devices }));
        return;
      }
      const id = pathname.split('/').pop();
      deviceCalls.push(req.method + ' ' + id);
      devices = id === 'revoke-others' ? devices.filter((d) => d.current) : devices.filter((d) => d.id !== id);
      res.writeHead(overrides.deviceStatus || 200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(overrides.deviceStatus ? { error: 'iso 没能写入磁盘' } : { ok: true }));
      return;
    }

    // Web Push: overrides.push is GET's answer ({key, eligible}, or {error,
    // status}); pushCalls what the page asked for. It also turns the real
    // service worker on.
    if (overrides.push && pathname.startsWith(NZ_CONTRACT.API.push)) {
      let body = '';
      req.on('data', (c) => (body += c));
      req.on('end', () => {
        const answer = req.method === 'GET' ? overrides.push : overrides.pushAnswer || { ok: true };
        if (req.method !== 'GET') pushCalls.push([req.method, pathname, JSON.parse(body)]);
        res.writeHead(answer.status || 200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(answer));
      });
      return;
    }

    // Session routes
    if (pathname === NZ_CONTRACT.API.scratch_open && req.method === 'POST') {
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        try { scratchOpenCalls.push(JSON.parse(body || '{}')); } catch { scratchOpenCalls.push({}); }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          scratch_id: 'scr-0001',
          key: 'dashboard:scratch:2026-01-01-130000-9:myproject',
          agent_id: 'general',
          context_turns: 0,
          context_truncated: false,
        }));
      });
      return;
    }

    const promote = /^\/api\/scratch\/([^/]+)\/promote$/.exec(pathname);
    if (promote && req.method === 'POST') {
      const key = overrides.scratchPromoteKey || 'dashboard:direct:aside-0123456789abcdef:general';
      scratchPromoteCalls.push(promote[1]);
      listSession(key, '', '');
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ key }));
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(sessionsBody()));
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions_history && req.method === 'GET') {
      if (!checkAuth()) return;
      if (url.searchParams.has('q')) {
        // The reply search: overrides.replyHits whose snippet holds q.
        const q = url.searchParams.get('q').trim().toLowerCase();
        historySearchCalls.push(q);
        const hits = (overrides.replyHits || []).filter(h => q && h.snippet.toLowerCase().includes(q));
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ hits }));
        return;
      }
      const list = historyData;
      const tag = tagOf(list);
      const headers = { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' };
      if (tag) {
        headers.ETag = '"h' + tag + '"';
        if ((req.headers['if-none-match'] || '') === headers.ETag) {
          res.writeHead(304, { ETag: headers.ETag, 'Cache-Control': 'no-store' });
          res.end();
          return;
        }
      }
      res.writeHead(200, headers);
      res.end(JSON.stringify(tag ? { history_sessions: list, history_tag: tag } : { history_sessions: [] }));
      return;
    }

    // A node's Planner routes (overrides.remote), as the primary forwards them.
    if (pathname.startsWith('/api/remote/')) {
      if (!checkAuth()) return;
      const [nodeID, ...restParts] = pathname.slice('/api/remote/'.length).split('/');
      const r = remoteData[nodeID];
      const route = '/api/' + restParts.join('/');
      const answer = (status, body) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)); };
      if (!r) { answer(400, { error: 'unknown node', code: 'node_unknown' }); return; }
      if (r.offline) { answer(503, { error: '节点离线', code: 'node_offline' }); return; }
      // The node's ledger of the lines of work, served by its own handlers
      // as this node's is (ledgerRoute). A read lands in remoteCalls here,
      // a write as its handler takes it (nodeLedgerCalls).
      if (LEDGER_ROUTES.has(route)) {
        if (req.method === 'GET') remoteCalls.push({ node: nodeID, method: 'GET', path: route, query: url.search.slice(1) });
        if (ledgerRoute(r, nodeLedgerCalls(nodeID), () => true, route, req, res, url)) return;
        answer(404, { error: 'not found' });
        return;
      }
      if (req.method !== 'GET') {
        let body = '';
        req.on('data', c => (body += c));
        req.on('end', () => {
          let b = {};
          try { b = JSON.parse(body || '{}'); } catch { /* recorded as {} */ }
          remoteCalls.push({ node: nodeID, method: req.method, path: route, body: b });
          if (route === NZ_CONTRACT.API.planner_send && r.onSend) r.onSend(b);
          // The node's item closes there, with its answer when one was
          // picked, as this node's does.
          const it = (route === NZ_CONTRACT.API.inbox_close || route === NZ_CONTRACT.API.inbox_decide) && r.inbox ? (r.inbox.open || []).find(x => x.id === b.id) : null;
          if (it) {
            Object.assign(it, { state: 'closed', closed_by: 'user', closed_at: new Date().toISOString() });
            if (b.action) it.decision = Object.assign({}, it.decision, { answer: b.action });
            r.inbox.closed = [it].concat(r.inbox.closed || []);
            r.inbox.open = r.inbox.open.filter(x => x !== it);
            r.inbox.counts = { open: r.inbox.open.length, badge: r.inbox.open.filter(x => x.kind === 'decision' || x.kind === 'question' || x.kind === 'error').length };
          }
          answer(202, route === NZ_CONTRACT.API.planner_send ? { status: 'accepted', key: 'planner:main' } : { ok: true });
        });
        return;
      }
      const gets = {
        [NZ_CONTRACT.API.planner]: r.planner,
        [NZ_CONTRACT.API.tasks]: r.tasks,
        [NZ_CONTRACT.API.inbox]: r.inbox,
        [NZ_CONTRACT.API.custody]: r.custody,
        [NZ_CONTRACT.API.planner_briefs]: r.briefs ? { briefs: r.briefs } : undefined,
        [NZ_CONTRACT.API.planner_notes]: { notes: r.plannerNotes || [] },
        [NZ_CONTRACT.API.system_health]: r.health || { units: [] },
        [NZ_CONTRACT.API.sessions_notes]: { notes: (r.notes || {})[url.searchParams.get('key')] || [] },
      };
      if (r.memories && route === NZ_CONTRACT.API.memories) {
        // The node's own answer, passed on as the primary does: a node
        // reached over a loopback URL says writable:true.
        gets[route] = { writable: r.memories.writable === true, groups: r.memories.groups || [], claude_md: r.memories.claude_md };
      }
      if (r.memories && route === NZ_CONTRACT.API.memories_file) {
        const f = (r.memories.files || {})[(url.searchParams.get('project') || '') + '/' + (url.searchParams.get('name') || '')];
        if (!f) { remoteCalls.push({ node: nodeID, method: 'GET', path: route }); answer(404, { error: 'memory_gone' }); return; }
        gets[route] = f;
      }
      if (route === NZ_CONTRACT.API.sessions_digest) {
        const key = url.searchParams.get('key') || '';
        const md = (r.digests || {})[key];
        gets[route] = md === undefined ? undefined : { key, updated: '2026-11-08T09:00:00Z', markdown: md };
      }
      remoteCalls.push({ node: nodeID, method: 'GET', path: route });
      if (gets[route] === undefined) { answer(404, { error: 'not found' }); return; }
      answer(200, gets[route]);
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions_events && req.method === 'GET') {
      if (!checkAuth()) return;
      // Mirror HandleEvents: `after` is inclusive (clievent.SinceInclusive),
      // so every poll re-delivers the watermark millisecond.
      const evKey = url.searchParams.get('key');
      const evNode = url.searchParams.get('node');
      // A key the router no longer has and whose record is not kept.
      if ((overrides.eventsMissing || []).includes(evKey)) { res.writeHead(404); res.end('session not found'); return; }
      const nodeEvents = evNode && remoteData[evNode] && remoteData[evNode].events;
      const all = nodeEvents ? (nodeEvents[evKey] || []) : keyEvents[evKey] || (plannerEvents && evKey === 'planner:main' ? plannerEvents : eventsData);
      const after = Number(url.searchParams.get('after') || 0);
      const before = Number(url.searchParams.get('before') || 0);
      const limit = Number(url.searchParams.get('limit') || 0);
      const headers = { 'Content-Type': 'application/json' };
      let out;
      if (after > 0) {
        // The in-memory ring only: what fell out of it is not said.
        out = all.slice(-eventsRingSize).filter(e => !e?.time || e.time >= after);
        if (limit > 0 && out.length > limit) out = out.slice(-limit);
      } else if (before > 0) {
        // events.go `before` branch: strictly older, newest `limit` of them,
        // chronological, and whether the page left any of them out.
        const older = all.filter(e => e?.time && e.time < before);
        out = limit > 0 && older.length > limit ? older.slice(-limit) : older;
        headers['X-Events-Has-More'] = older.length > out.length ? '1' : '0';
      } else if (limit > 0) {
        // handlers.go initial-page branch: tail N + authoritative has-more header.
        out = all.slice(-limit);
        headers['X-Events-Has-More'] = all.length > out.length ? '1' : '0';
      } else {
        // handlers.go default branch: the in-memory ring only.
        out = all.slice(-eventsRingSize);
      }
      sendEntries(res, out, headers);
      return;
    }

    // Tuning / access-profile switch. Records the body and patches the
    // snapshot as the server's next poll would show it; a running session's
    // access-profile switch is a 409 like the real handler.
    if (pathname === NZ_CONTRACT.API.sessions_override && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        let b = {};
        try { b = JSON.parse(body || '{}'); } catch (_) { /* lenient */ }
        overrideCalls.push(b);
        const s = (sessionsData.sessions || []).find(x => x.key === b.key);
        if (s && s.state === 'running' && 'access_profile' in b) {
          res.writeHead(409, { 'Content-Type': 'text/plain' });
          res.end('session is running a turn; switch the access profile once it ends');
          return;
        }
        if (s) {
          if ('access_profile' in b) s.access_profile = b.access_profile;
          if (typeof b.model === 'string') s.model = b.model;
        }
        // A pick parked for a session not listed yet leaves the list as it was.
        if (s && sessionsData.stats && typeof sessionsData.stats.version === 'number') sessionsData.stats.version++;
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ applied_via: s ? 'respawn' : 'deferred' }));
      });
      return;
    }

    // Rename (user_label). Records the call and patches the snapshot like the
    // real handler; bumps stats.version so the next poll re-renders the card.
    if (pathname === NZ_CONTRACT.API.sessions_label && req.method === 'PATCH') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        let b = {};
        try { b = JSON.parse(body || '{}'); } catch (_) { /* malformed body: still ack like a lenient server */ }
        let status = overrides.labelStatus || 200;
        if (status < 400 && Buffer.byteLength(b.label || '', 'utf8') > 128) status = 400;
        labelCalls.push(Object.assign({}, b, { status }));
        if (status >= 400) {
          res.writeHead(status, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ error: status === 404 ? 'session not found' : status === 400 ? 'label exceeds 128-byte limit' : 'failed' }));
          return;
        }
        const s = (sessionsData.sessions || []).find(x => x.key === b.key);
        if (s) s.user_label = b.label || '';
        if (sessionsData.stats && typeof sessionsData.stats.version === 'number') sessionsData.stats.version++;
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }

    // Git branch / worktree chip. Keyed by session key so a test can give
    // different sessions different checkouts (main tree vs linked worktree vs
    // non-repo). Unknown keys fall through to the is_repo:false shape, which
    // is what the real handler returns for a plain folder.
    if (pathname === NZ_CONTRACT.API.sessions_git && req.method === 'GET') {
      if (!checkAuth()) return;
      const key = url.searchParams.get('key') || '';
      const state = gitStates[key] || { is_repo: false };
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(state));
      return;
    }

    // Outputs index: overrides.outputs, newest first, filtered by ?key= like
    // the backend (no key = the 成品库 across sessions). Tests may edit the
    // array in place; each request reads it then.
    if (pathname === NZ_CONTRACT.API.sessions_outputs && req.method === 'GET') {
      if (!checkAuth()) return;
      const key = url.searchParams.get('key');
      outputsCalls.push(key || '');
      const outs = outputs.filter((o) => !key || o.key === key);
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ outputs: outs }));
      return;
    }

    // Session side notes: overrides.notes[key], as the backend lists them.
    if (pathname === NZ_CONTRACT.API.sessions_notes && req.method === 'GET') {
      if (!checkAuth()) return;
      const key = url.searchParams.get('key') || '';
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ notes: notesData[key] || [] }));
      return;
    }

    // 没用 on a Planner note: recorded, and the listed entry marked.
    if (pathname === NZ_CONTRACT.API.sessions_notes_useless && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const { key, id } = JSON.parse(body || '{}');
        noteUselessCalls.push({ key, id });
        if (overrides.noteUselessFail) { res.writeHead(500); res.end('the mark was not kept'); return; }
        const n = (notesData[key] || []).find((x) => x.id === id && x.kind === 'planner');
        if (!n) { res.writeHead(404); res.end('note not found'); return; }
        n.useless = true;
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ note: n }));
      });
      return;
    }

    // Session digests: overrides.digests[key], 404 for a session without one.
    if (pathname === NZ_CONTRACT.API.sessions_digest && req.method === 'GET') {
      if (!checkAuth()) return;
      const key = url.searchParams.get('key') || '';
      digestCalls.push(key);
      const md = digestsData[key];
      if (md === undefined) {
        res.writeHead(404, { 'Content-Type': 'text/plain' });
        res.end('no digest');
        return;
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ key, updated: '2026-11-08T09:00:00Z', markdown: md }));
      return;
    }

    // Meeting recording (overrides.meetings): the list, one meeting, and the actions.
    if (meetingsData && pathname.startsWith(NZ_CONTRACT.API.meetings)) {
      if (!checkAuth()) return;
      const send = (code, v) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(v)); };
      if (req.method === 'GET' && pathname === NZ_CONTRACT.API.meetings) {
        return send(200, { status: meetingsData.status, meetings: meetingsData.meetings || [] });
      }
      const id = decodeURIComponent(pathname.slice(NZ_CONTRACT.API.meetings.length + 1).split('/')[0] || '');
      if (req.method === 'GET' && (meetingsData.details || {})[id] && pathname.split('/').length === 4) {
        return send(200, meetingsData.details[id]);
      }
      if (req.method === 'POST' || req.method === 'DELETE') {
        let body = '';
        req.on('data', c => (body += c));
        req.on('end', () => {
          meetingCalls.push({ path: pathname, method: req.method, body: body ? JSON.parse(body) : null });
          if (pathname === NZ_CONTRACT.API.meetings_stop) {
            const was = !!(meetingsData.status && meetingsData.status.recording);
            if (meetingsData.status) delete meetingsData.status.recording;
            return send(200, { stopped: was });
          }
          send(pathname === NZ_CONTRACT.API.meetings_authorize ? 202 : 200, { status: 'ok' });
        });
        return;
      }
      return send(404, { error: 'not found' });
    }

    // 等你 (overrides.inbox): the list, close and the push pause.
    if (inboxData && pathname === NZ_CONTRACT.API.inbox && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(inboxData));
      return;
    }
    if (inboxData && (pathname === NZ_CONTRACT.API.inbox_close || pathname === NZ_CONTRACT.API.inbox_decide || pathname === NZ_CONTRACT.API.inbox_pause)) {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const b = body ? JSON.parse(body) : {};
        inboxCalls.push({ path: pathname, method: req.method, body: b });
        let out = { status: 'ok' };
        const expiring = pathname === NZ_CONTRACT.API.inbox_decide && (inboxData.open || []).find(x => x.id === b.id && x.expire);
        if (expiring) {
          const why = expiring.expire;
          delete expiring.expire;
          Object.assign(expiring, { state: 'closed', closed_by: 'auto', closed_at: new Date().toISOString(), closed_why: why });
          // A line's question expires on your own doing (you spoke in its
          // conversation, or ended the line): the gateway closes it quietly
          // and the line's activity keeps what was asked and why it closed.
          const line = String(expiring.source || '').startsWith('ask:front:') ? expiring.source.slice('ask:front:'.length) : '';
          if (line) {
            expiring.quiet = true;
            const acts = (overrides.frontActivity || {})[line];
            if (acts) acts.unshift({ id: 'n' + expiring.id, time: expiring.closed_at, kind: 'ask', text: '已关闭（' + why + '）', why: expiring.title || '' });
          }
          inboxData.closed = [expiring].concat(inboxData.closed || []);
          inboxData.open = inboxData.open.filter(it => it !== expiring);
          inboxData.counts = { open: inboxData.open.length, badge: inboxData.open.filter(it => it.kind === 'decision' || it.kind === 'question' || it.kind === 'error').length };
          res.writeHead(409, { 'Content-Type': 'text/plain; charset=utf-8' });
          res.end('这条提问已过期（' + why + '），回答没有送出\n');
          return;
        }
        if (pathname === NZ_CONTRACT.API.inbox_close || pathname === NZ_CONTRACT.API.inbox_decide) {
          // A decision answered moves to closed with its answer, one closed
          // with none.
          const it = (inboxData.open || []).find(x => x.id === b.id);
          if (it) {
            Object.assign(it, { state: 'closed', closed_by: 'user', closed_at: new Date().toISOString() });
            if (b.action) it.decision = Object.assign({}, it.decision, { answer: b.action });
            inboxData.closed = [it].concat(inboxData.closed || []);
          }
          inboxData.open = (inboxData.open || []).filter(it => it.id !== b.id);
          inboxData.counts = { open: inboxData.open.length, badge: inboxData.open.filter(it => it.kind === 'decision' || it.kind === 'question' || it.kind === 'error').length };
        } else if (req.method === 'PUT') {
          const ms = b.for === 'today' ? 6 * 3600000 : parseInt(b.for, 10) * 3600000;
          inboxData.paused_until = new Date(Date.now() + ms).toISOString();
          out = { paused_until: inboxData.paused_until };
          pauseCustody(true);
        } else {
          delete inboxData.paused_until;
          pauseCustody(false);
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(out));
      });
      return;
    }

    // Planner status and the 停用 Planner switch (overrides.planner).
    if (plannerData && pathname === NZ_CONTRACT.API.planner && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(plannerData));
      return;
    }
    if (plannerData && pathname === NZ_CONTRACT.API.planner_state && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const b = JSON.parse(body || '{}');
        plannerStateCalls.push(b);
        plannerData.stopped = !!b.stopped;
        plannerData.alive = !b.stopped;
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(plannerData));
      });
      return;
    }

    if (memoriesData && (pathname === NZ_CONTRACT.API.memories || pathname === NZ_CONTRACT.API.memories_file)) {
      if (!checkAuth()) return;
      const answer = (status, body) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)); };
      const files = memoriesData.files || (memoriesData.files = {});
      if (pathname === NZ_CONTRACT.API.memories) {
        answer(200, { writable: memoriesData.writable !== false, groups: memoriesData.groups || [], claude_md: memoriesData.claude_md });
        return;
      }
      if (req.method === 'GET') {
        const f = files[(url.searchParams.get('project') || '') + '/' + (url.searchParams.get('name') || '')];
        if (f) answer(200, f); else answer(404, { error: 'memory_gone' });
        return;
      }
      if (req.method === 'DELETE') {
        const project = url.searchParams.get('project') || '', name = url.searchParams.get('name') || '';
        memoryCalls.push({ method: 'DELETE', project, name, version: url.searchParams.get('version') || '' });
        if (memoriesData.deleteStatus) { answer(memoriesData.deleteStatus, { error: memoriesData.deleteStatus === 409 ? 'memory_changed' : 'x' }); return; }
        const f = files[project + '/' + name];
        if (f && f.version !== (url.searchParams.get('version') || '')) { answer(409, { error: 'memory_changed', ...f }); return; }
        delete files[project + '/' + name];
        for (const g of memoriesData.groups || []) if (g.project === project) g.entries = g.entries.filter((e) => e.name !== name);
        answer(200, { ok: true, index_lines_removed: 1 });
        return;
      }
      if (req.method === 'PUT') {
        let body = '';
        req.on('data', c => (body += c));
        req.on('end', () => {
          const b = JSON.parse(body || '{}');
          memoryCalls.push({ method: 'PUT', project: b.project, name: b.name, version: b.version, text: b.text });
          const f = files[b.project + '/' + b.name];
          if (!f) { answer(404, { error: 'memory_gone' }); return; }
          if (b.version !== f.version) { answer(409, { error: 'memory_changed', ...f }); return; }
          f.text = b.text;
          f.body = b.text.replace(/^---\n[\s\S]*?\n---\n/, '');
          f.version = 'v' + (memoryCalls.length + 1);
          f.modified = new Date().toISOString();
          answer(200, { version: f.version, modified: f.modified, size: b.text.length });
        });
        return;
      }
    }

    if (plannerData && pathname === NZ_CONTRACT.API.planner_memory_forget && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const b = JSON.parse(body || '{}');
        const again = plannerForgetCalls.some((c) => c.workspace === b.workspace && c.name === b.name);
        plannerForgetCalls.push(b);
        res.writeHead(again ? 404 : 200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(again ? { error: '没有这条记忆' } : { status: 'forgotten' }));
      });
      return;
    }

    if (plannerBriefs && pathname === NZ_CONTRACT.API.planner_briefs && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ briefs: plannerBriefs }));
      return;
    }

    if (plannerNotes && pathname === NZ_CONTRACT.API.planner_notes && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ notes: plannerNotes }));
      return;
    }

    if (plannerData && pathname === NZ_CONTRACT.API.planner_send && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        plannerSendCalls.push(JSON.parse(body || '{}'));
        const off = !plannerData.enabled || plannerData.stopped;
        res.writeHead(off ? 409 : 202, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(off ? { error: '已停用 Planner' } : { status: 'accepted', key: 'planner:main' }));
      });
      return;
    }

    if (overrides.uploads && pathname === NZ_CONTRACT.API.sessions_upload && req.method === 'POST') {
      if (!checkAuth()) return;
      const chunks = [];
      req.on('data', c => chunks.push(c));
      req.on('end', () => {
        const raw = Buffer.concat(chunks);
        const pdf = raw.includes('application/pdf');
        const id = 'up-' + (uploadCalls.length + 1);
        uploadCalls.push({ id, bytes: raw.length });
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ id, kind: pdf ? 'file_ref' : 'image_inline', size: raw.length, name: pdf ? 'doc.pdf' : 'image.jpg' }));
      });
      return;
    }

    // Workbench 详情: overrides.sessionDetails[key], else just the key.
    if (pathname === NZ_CONTRACT.API.sessions_detail && req.method === 'GET') {
      if (!checkAuth()) return;
      const key = url.searchParams.get('key') || '';
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(sessionDetails[key] || { key }));
      return;
    }

    // Full-size attachment fetch used by the lightbox (data-full URL).
    // Serves a tiny valid PNG so naturalWidth>0; ?path=missing.png returns
    // 404 to exercise the thumb-fallback path.
    if (pathname === NZ_CONTRACT.API.sessions_attachment && req.method === 'GET') {
      if (!checkAuth()) return;
      const p = url.searchParams.get('path') || '';
      if (p.includes('missing')) {
        res.writeHead(404);
        res.end();
        return;
      }
      const png = Buffer.from(
        'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
        'base64'
      );
      res.writeHead(200, { 'Content-Type': 'image/png' });
      res.end(png);
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions_send && req.method === 'POST') {
      if (!checkAuth()) return;
      const status = overrides.sendStatus || 200;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        sendCalls.push(body);
        if (status === 429) {
          res.writeHead(429, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ error: 'message queue full' }));
        } else if (status >= 400) {
          res.writeHead(status, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ error: 'send failed' }));
        } else {
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ ok: true }));
        }
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions_bind && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        bindCalls.push(body);
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions && req.method === 'DELETE') {
      if (!checkAuth()) return;
      // Like the backend, a 200 means the key is already gone from the list:
      // the client's post-DELETE re-sync must not bring the card back.
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        try {
          const b = JSON.parse(body || '{}');
          deleteCalls.push(b);
          const list = sessionsData.sessions || [];
          const i = list.findIndex(x => x.key === b.key && (x.node || 'local') === (b.node || 'local'));
          if (i >= 0) list.splice(i, 1);
          if (sessionsData.stats && typeof sessionsData.stats.version === 'number') sessionsData.stats.version++;
        } catch (_) { /* malformed body: still ack like a lenient server */ }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.sessions_resume && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ key: 'dashboard:direct:resumed:myproject' }));
      });
      return;
    }

    // Discovery routes
    if (pathname === NZ_CONTRACT.API.discovered && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify([]));
      return;
    }

    if (pathname === NZ_CONTRACT.API.discovered_preview && req.method === 'GET') {
      if (!checkAuth()) return;
      sendEntries(res, []);
      return;
    }

    if (pathname === NZ_CONTRACT.API.discovered_close && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }

    // Cron routes
    if (pathname === NZ_CONTRACT.API.cron && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      // Dashboard expects { jobs: [...] } format (+ recent_runs_cap / timezone meta)
      res.end(JSON.stringify(Object.assign({ jobs: cronJobsData }, cronListMeta)));
      return;
    }

    if (pathname === NZ_CONTRACT.API.cron && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ id: 'cron-new-001', ok: true }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.cron && req.method === 'PATCH') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.cron && req.method === 'DELETE') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ ok: true }));
      return;
    }

    if (pathname === NZ_CONTRACT.API.cron_pause && req.method === 'POST') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ ok: true }));
      return;
    }

    if (pathname === NZ_CONTRACT.API.cron_resume && req.method === 'POST') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ ok: true }));
      return;
    }

    // /api/sessions/agent_events?key=&node=&task_id=&after=&limit=
    if (pathname === NZ_CONTRACT.API.sessions_agent_events && req.method === 'GET') {
      if (!checkAuth()) return;
      sendEntries(res, []);
      return;
    }

    // /api/sessions/workflow?key=&node=&task_id=[&rows=none | &since=&epoch=]
    if (pathname === NZ_CONTRACT.API.sessions_workflow && req.method === 'GET') {
      if (!checkAuth()) return;
      workflowCalls.push(Object.fromEntries(url.searchParams));
      const fx = workflows[url.searchParams.get('task_id') || ''];
      if (!fx) {
        res.writeHead(404, { 'Content-Type': 'text/plain' });
        res.end('unknown task');
        return;
      }
      const { status, body } = workflowReply(fx, url.searchParams);
      setTimeout(() => {
        res.writeHead(status, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(body));
      }, workflowDelayMs);
      return;
    }

    // /api/cron/runs/<run_id>?job_id=… — 单条 run 详情（PR-1 sheet 用）
    if (pathname.startsWith('/api/cron/runs/') && req.method === 'GET') {
      if (!checkAuth()) return;
      const runId = pathname.slice('/api/cron/runs/'.length);
      const jobId = url.searchParams.get('job_id') || '';
      const job = cronJobsData.find(j => j.id === jobId);
      const summary = job && Array.isArray(job.recent_runs)
        ? job.recent_runs.find(r => r.run_id === runId)
        : null;
      if (!summary) {
        res.writeHead(404, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: 'run not found' }));
        return;
      }
      // 构造详情：prompt + result + （失败时）error_msg
      const detail = {
        run_id: runId,
        job_id: jobId,
        state: summary.state,
        started_at: summary.started_at,
        ended_at: summary.ended_at,
        duration_ms: summary.duration_ms,
        trigger: summary.trigger,
        session_id: summary.session_id,
        prompt: job.prompt || '',
        work_dir: job.work_dir || '',
        fresh: false,
      };
      if (summary.state === 'succeeded') {
        detail.result = 'Task completed successfully.\nServer responded: 200 OK.\n(' + runId + ')';
        detail.result_bytes = detail.result.length;
      } else if (summary.state === 'failed') {
        detail.error_msg = 'connection refused: dial tcp 10.0.0.5:443: i/o timeout';
        detail.error_class = summary.error_class || 'network';
      } else if (summary.state === 'skipped') {
        detail.error_msg = 'previous run still in progress';
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(detail));
      return;
    }

    // /api/cron/runs?job_id=&limit=&before= — 翻页加载历史 runs (PR-1 加载更多)
    if (pathname === NZ_CONTRACT.API.cron_runs && req.method === 'GET') {
      if (!checkAuth()) return;
      const jobId = url.searchParams.get('job_id') || '';
      const job = cronJobsData.find(j => j.id === jobId);
      const runs = job && Array.isArray(job.recent_runs) ? job.recent_runs : [];
      res.writeHead(200, { 'Content-Type': 'application/json' });
      // 测试只用首页：next_before 缺失 → done
      res.end(JSON.stringify({ runs, next_before: 0 }));
      return;
    }

    // Project routes
    if (pathname === NZ_CONTRACT.API.projects && req.method === 'GET') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(defaultProjects()));
      return;
    }
    if (pathname === NZ_CONTRACT.API.projects_favorite && req.method === 'POST') {
      if (!checkAuth()) return;
      const name = url.searchParams.get('name');
      const fav = url.searchParams.get('favorite') === 'true';
      favoriteCalls.push({ name, favorite: fav });
      // Update mock sessions so next poll reflects change.
      const projects = sessionsData.stats && sessionsData.stats.projects;
      if (Array.isArray(projects)) {
        for (const p of projects) {
          if (p.name === name) p.favorite = fav;
        }
        if (typeof sessionsData.stats.version === 'number') {
          sessionsData.stats.version++;
        }
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ status: 'ok', favorite: fav }));
      return;
    }

    // GET /api/system/health: opt-in via overrides.systemHealth (the
    // body); unset, the route 404s like a backend without it.
    if (pathname === NZ_CONTRACT.API.system_health && req.method === 'GET' && overrides.systemHealth) {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(overrides.systemHealth));
      return;
    }

    // GET /api/system/apiwatch: opt-in via overrides.apiWatch (the body);
    // ?hours= lands in apiWatchCalls. Unset, the route 404s.
    if (pathname === NZ_CONTRACT.API.system_apiwatch && req.method === 'GET' && overrides.apiWatch) {
      if (!checkAuth()) return;
      apiWatchCalls.push(url.searchParams.get('hours'));
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(overrides.apiWatch));
      return;
    }

    // The ledger of the lines of work, its lines' conversations and the say
    // on the patrol's findings (ledgerRoute), of this node.
    if (ledgerRoute(overrides, localLedgerCalls, checkAuth, pathname, req, res, url)) return;

    // GET /api/tasks and POST /api/tasks/state: opt-in via overrides.tasks
    // ({tasks}); a state change sets the task's state, by and at in place,
    // so the test's object shows it, and lands in tasksCalls.
    if (pathname === NZ_CONTRACT.API.tasks && req.method === 'GET' && overrides.tasks) {
      if (!checkAuth()) return;
      tasksReads++;
      // Opening a session (a viewing frame) marks its result read
      // (task.Board.SetViewing).
      for (const conn of wsConnections) {
        const frames = conn.messages.filter(m => m.type === NZ_CONTRACT.WS.viewing);
        const viewed = frames.length ? frames[frames.length - 1].key : '';
        const t = viewed && overrides.tasks.tasks.find(x => x.id === viewed);
        if (t && t.new) t.new = false;
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(overrides.tasks));
      return;
    }
    if (pathname === NZ_CONTRACT.API.tasks_state && req.method === 'POST' && overrides.tasks) {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        tasksCalls.push(req2);
        if (overrides.tasksStateFail) { res.writeHead(500, { 'Content-Type': 'application/json' }); res.end(JSON.stringify({ error: '任务状态写不进去' })); return; }
        const t = overrides.tasks.tasks.find(x => x.id === req2.id);
        if (!t) { res.writeHead(404); res.end(); return; }
        Object.assign(t, { state: req2.state, by: 'user', why: '', at: new Date().toISOString() });
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ status: 'ok' }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.tasks_seen && req.method === 'POST' && overrides.tasks) {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        tasksSeenCalls.push(req2);
        if (overrides.tasksSeenFail) { res.writeHead(500); res.end('the mark was not kept'); return; }
        if (!req2.all === !(Array.isArray(req2.ids) && req2.ids.length)) { res.writeHead(400); res.end('give ids or all'); return; }
        let seen = 0;
        for (const t of overrides.tasks.tasks) {
          if (t.new && (req2.all || req2.ids.includes(t.id))) { t.new = false; seen++; }
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ status: 'ok', seen }));
      });
      return;
    }

    if (pathname === NZ_CONTRACT.API.tasks_stop && req.method === 'POST' && overrides.tasks) {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        taskStopCalls.push(req2);
        const t = overrides.tasks.tasks.find(x => x.id === req2.id && x.kind === 'session');
        if (!t) { res.writeHead(404); res.end(); return; }
        Object.assign(t, { state: 'done', by: 'user', why: '已停止', at: new Date().toISOString() });
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ status: 'ok' }));
      });
      return;
    }

    // GET / PUT /api/custody and PUT / DELETE /api/custody/pause: opt-in via
    // overrides.custody; changes edit the object in place.
    if (pathname === NZ_CONTRACT.API.custody && custodyData && (req.method === 'GET' || req.method === 'PUT')) {
      if (!checkAuth()) return;
      const pause = { paused: !!custodyData.paused, ...(custodyData.paused_at ? { paused_at: custodyData.paused_at } : {}) };
      const statusOf = (key) => custodyShown(custodyData.sessions.find(x => x.key === key) || { key, on: false, state: 'off', sent: 0, max: 8 });
      if (req.method === 'GET') {
        const key = url.searchParams.get('key');
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(key ? { ...pause, session: statusOf(key) } : { ...pause, sessions: custodyData.sessions.map(custodyShown) }));
        return;
      }
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        const req2 = JSON.parse(body || '{}');
        custodyCalls.push(req2);
        const was = custodyData.sessions.find(x => x.key === req2.key);
        custodyData.sessions = custodyData.sessions.filter(x => x.key !== req2.key);
        // {key, watch} is the 观察 switch: custody kept as it was. A session
        // with it off is listed (custody.Engine.List), and leaves 你开的.
        if (req2.watch !== undefined) {
          const st = { ...(was || { key: req2.key, on: false, state: 'off', sent: 0, max: 8 }), watch: !!req2.watch, watch_by: 'user' };
          if (st.on || st.state === 'stopped' || !st.watch) custodyData.sessions.push(st);
          if (!st.watch && overrides.tasks) overrides.tasks.tasks = overrides.tasks.tasks.filter(t => !(t.id === req2.key && t.group === 'yours'));
          res.writeHead(200, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify(custodyShown(st)));
          return;
        }
        const st = { key: req2.key, on: !!req2.on, by: 'user', at: new Date().toISOString(), state: req2.on ? (custodyData.paused ? 'paused' : 'on') : 'off', sent: 0, max: 8,
          ...(was && was.watch === false ? { watch: false, watch_by: was.watch_by } : {}) };
        if (st.on || st.watch === false) custodyData.sessions.push(st);
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(custodyShown(st)));
      });
      return;
    }
    if (pathname === (NZ_CONTRACT.API.custody_undo || NZ_CONTRACT.API.custody + '/undo') && custodyData && req.method === 'POST') {
      if (!checkAuth()) return;
      let body = '';
      req.on('data', c => (body += c));
      req.on('end', () => {
        custodyCalls.push({ undo: JSON.parse(body || '{}').key });
        if (!custodyData.undo) { res.writeHead(404); res.end('no answer custody gave to take back'); return; }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ answer: custodyData.undo }));
      });
      return;
    }
    if (pathname === NZ_CONTRACT.API.custody_pause && custodyData && (req.method === 'PUT' || req.method === 'DELETE')) {
      if (!checkAuth()) return;
      pauseCustody(req.method === 'PUT');
      custodyCalls.push({ pause: custodyData.paused });
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ paused: custodyData.paused, ...(custodyData.paused_at ? { paused_at: custodyData.paused_at } : {}) }));
      return;
    }

    // Transcribe route
    if (pathname === NZ_CONTRACT.API.transcribe && req.method === 'POST') {
      if (!checkAuth()) return;
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ text: 'transcribed text' }));
      return;
    }

    // WebSocket — reject to force polling fallback
    if (pathname === '/ws') {
      res.writeHead(404);
      res.end();
      return;
    }

    // Default 404
    res.writeHead(404);
    res.end();
  });

  // Minimal in-process WebSocket server (opt-in via overrides.ws). Real
  // browsers send /ws as an HTTP Upgrade, which never reaches the request
  // handler above — without an 'upgrade' listener node just destroys the
  // socket and the dashboard falls back to polling (the default the whole
  // suite relies on). With ws:true we complete the RFC6455 handshake, answer
  // the dashboard's {type:'auth'} with auth_ok, record every client message,
  // and let the test push arbitrary frames — enough to cover the
  // connect → auth → onMessage dispatch path that polling tests never touch.
  const wsConnections = [];
  if (overrides.ws) {
    server.on('upgrade', (req, socket) => {
      if (new URL(req.url, 'http://x').pathname !== '/ws') { socket.destroy(); return; }
      const accept = crypto
        .createHash('sha1')
        .update(req.headers['sec-websocket-key'] + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11')
        .digest('base64');
      socket.write(
        'HTTP/1.1 101 Switching Protocols\r\n' +
        'Upgrade: websocket\r\nConnection: Upgrade\r\n' +
        `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
      );
      const conn = {
        messages: [],
        mute: false,
        send(obj) {
          const payload = Buffer.from(JSON.stringify(obj));
          // RFC 6455 §5.2: a 7-bit length, or 126 + 16-bit, or 127 + 64-bit
          // (a 400-agent workflow frame passes 64 KiB).
          let head;
          if (payload.length < 126) {
            head = Buffer.from([0x81, payload.length]);
          } else if (payload.length < 0x10000) {
            head = Buffer.alloc(4);
            head.writeUInt16BE(payload.length, 2);
          } else {
            head = Buffer.alloc(10);
            head.writeBigUInt64BE(BigInt(payload.length), 2);
          }
          head[0] = 0x81;
          if (payload.length >= 126) head[1] = payload.length < 0x10000 ? 126 : 127;
          socket.write(Buffer.concat([head, payload]));
        },
        close() { socket.end(); },
      };
      wsConnections.push(conn);
      let buf = Buffer.alloc(0);
      socket.on('data', (chunk) => {
        buf = Buffer.concat([buf, chunk]);
        // Client frames are always masked; lengths in this suite stay < 64 KiB.
        for (;;) {
          if (buf.length < 2) return;
          const opcode = buf[0] & 0x0f;
          let len = buf[1] & 0x7f;
          let off = 2;
          if (len === 126) {
            if (buf.length < 4) return;
            len = buf.readUInt16BE(2);
            off = 4;
          }
          const masked = (buf[1] & 0x80) !== 0;
          const maskOff = off;
          if (masked) off += 4;
          if (buf.length < off + len) return;
          const payload = buf.subarray(off, off + len);
          if (masked) {
            for (let i = 0; i < payload.length; i++) payload[i] ^= buf[maskOff + (i % 4)];
          }
          buf = buf.subarray(off + len);
          if (opcode === 8) { socket.end(); return; }
          if (opcode !== 1) continue; // ignore ping/pong/binary
          let msg;
          try { msg = JSON.parse(payload.toString('utf8')); } catch { continue; }
          conn.messages.push(msg);
          if (msg.type === NZ_CONTRACT.WS.auth && !overrides.wsHoldAuth) {
            conn.send({ type: NZ_CONTRACT.WS.auth_ok });
          }
          // conn.mute = true makes a dead path of an open socket.
          if (msg.type === NZ_CONTRACT.WS.ping && !conn.mute) conn.send({ type: NZ_CONTRACT.WS.pong });
        }
      });
      socket.on('error', () => {});
    });
  }

  return new Promise((resolve) => {
    contractReady.then(() => server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      resolve({
        server,
        port,
        url: `http://127.0.0.1:${port}`,
        get sendCalls() { return sendCalls; },
        get bindCalls() { return bindCalls; },
        get deleteCalls() { return deleteCalls; },
        get loginCalls() { return loginCalls; },
        get deviceCalls() { return deviceCalls; },
        get pushCalls() { return pushCalls; },
        get favoriteCalls() { return favoriteCalls; },
        get wsConnections() { return wsConnections; },
        get workflowCalls() { return workflowCalls; },
        get outputsCalls() { return outputsCalls; },
        get digestCalls() { return digestCalls; },
        get noteUselessCalls() { return noteUselessCalls; },
        get inboxCalls() { return inboxCalls; },
        get meetingCalls() { return meetingCalls; },
        get apiWatchCalls() { return apiWatchCalls; },
        get tasksCalls() { return tasksCalls; },
        get frontsCalls() { return frontsCalls; },
        get frontTalkCalls() { return frontTalkCalls; },
        get frontSendCalls() { return frontSendCalls; },
        get frontActivityCalls() { return frontActivityCalls; },
        get patrolCalls() { return patrolCalls; },
        get taskStopCalls() { return taskStopCalls; },
        get tasksSeenCalls() { return tasksSeenCalls; },
        get tasksReads() { return tasksReads; },
        get custodyCalls() { return custodyCalls; },
        get plannerStateCalls() { return plannerStateCalls; },
        get plannerForgetCalls() { return plannerForgetCalls; },
        get plannerSendCalls() { return plannerSendCalls; },
        get labelCalls() { return labelCalls; },
        get scratchOpenCalls() { return scratchOpenCalls; },
        get scratchPromoteCalls() { return scratchPromoteCalls; },
        get uploadCalls() { return uploadCalls; },
        get remoteCalls() { return remoteCalls; },
        get memoryCalls() { return memoryCalls; },
        get historySearchCalls() { return historySearchCalls; },
        get overrideCalls() { return overrideCalls; },
        resetCalls() { sendCalls = []; bindCalls = []; loginCalls = []; favoriteCalls = []; },
      });
    }));
  });
}

module.exports = { startMockServer, defaultSessions };
