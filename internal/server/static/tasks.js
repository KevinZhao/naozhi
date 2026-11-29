// tasks.js — the sessions and the promises of GET /api/tasks on the Planner
// page (planner RFC §15.4, D85, §15.7). Since the left column reads by
// lines of work (§15.24 ③, D146) they are three folds of its "其他", each
// counted and folded until asked for:
//
//   - 会话: the sessions on no line of work in progress — the ones the
//     Planner dispatched, 等你 and 失败 first, then the ones you opened that
//     the gateway observes (§15.12 ⑥, D104; marked 你开的). A session of a
//     line is not listed here; its line's row stands for it, and its "⋯"
//     lists it with these controls (sessionActsHtml). Nor is the session
//     fixing a patrol finding: it is under its finding in 巡查 (fronts.js
//     says which sessions those are: noteLineSessions).
//   - 你的待办与提醒: the promises, what is yet to be done before what is
//     yet to remind you. Most are your own to-dos a meeting left, not work
//     the Planner has out.
//   - 已完成: what is done (the gateway archives a done task 24 hours on).
//     A done session whose result you have not looked at stays in 会话,
//     first, until you looked (D136).
//
// What was unfolded is kept by this module, so a repaint leaves it; a
// reload starts folded again.
//
// Every card has one shape, the column's full width: the title (two lines at
// most, the whole of it in the tooltip; a session's opens it in the middle
// column), then one status line — a badge (在跑 / 等你 / 停滞 / 失败 / 空闲 /
// 已完成 …, the colours of the sidebar's status dots), what it is doing now
// and how long — and a muted line only for what is not the default (the
// Planner's or your mark and why, a due time, a promise's condition, what
// became of a done session's worktrees).
//
// A dispatched session's status line reads the task's live (the router's
// view: running, the latest tool call or thinking, the start of the latest
// reply, last activity) and its health: 在跑 says what it is doing and how
// long the turn has run, 停滞 how long it has said nothing, 等你 the reply
// that asked, 失败 why. The texts are the session's output: escaped, cut to
// one line. While one runs the list is read again every LIVE_MS, and a
// session_state frame of a task: session (nzBus 'session:state') reads it
// at once (debounced).
//
// The controls sit behind the card's "⋯" (shown on hover or focus where
// there is a pointer, always on touch): 停止 a running session (POST
// /api/tasks/stop: its process is closed, the task 已完成 as yours, shown as
// 已停止), 标为已完成 / 标为进行中 (POST /api/tasks/state, as yours),
// 重新打开 a done one, and a session's 原始记录: it opens in the middle
// column on its raw record, tool calls and all, as 看原始记录 › under its
// expanded digest does (D124, the third of D67's layers). A session you
// opened has no 停止: the session itself is left alone. A done dispatched
// session is put away once its turn ended, you are not at it and it has
// been idle 2 hours (planner/reap, D105); one you marked done or stopped
// yourself, a session you opened included, goes as soon as nothing of it
// runs (D137). While only the idleness holds it
// its status line says about when (the task's reap_at), otherwise its card
// says what holds it, then that it was put away; 重新打开 puts it back. The
// Planner page's header offers the same 停止 for the session open in the
// middle column (isRunningTask, nzBus 'tasks:changed').
//
// A dispatched session runs in custody; its card marks custody only when it
// is off or stopped (custody.js's mark, not a switch: the header has that).
//
// The list is read again on inbox_count frames (nzBus 'inbox:count': the
// health changes that mark 等你 / 失败 open and close items too) and on
// refreshTasks() (a Planner turn ending, the page's slow tick). Each read
// goes out on nzBus as 'tasks:list': the lines' rows, the folded 其他 line
// and the phone's folded left block follow it.
//
// A result (§15.12 ④, D102: a report with a conclusion, done, failed) the
// user has not looked at is the task's new: a blue dot at the card's start
// (a dot, not the left edge that says 在跑), on its fold's heading while
// the fold hides it, and the Planner page's header says "N 件新结果" (text,
// not a count of 等你: never red, never pushed), which goes to the next of
// them — a line's session opens in the middle column, a card here is
// brought into view and lit, its fold opened; 全部已读 beside it marks the
// ones the page shows new. Opening the session, expanding its card or
// 全部已读 marks it
// read (POST /api/tasks/seen with the IDs; the gateway also marks this
// node's from the viewing frame, a node's session opened in the 会话 view
// is posted to its node, and again as each turn it ends there while you
// look at it); the Planner mentioning it does not. A dispatched session's
// card carries its latest report's first sentence ("最新结论", §15.12 ②; a
// progress report is no conclusion and goes in the status line), and with
// a digest its title row's chevron (or that line) expands the digest under
// it (GET /api/sessions/digest, rendered as markdown: the session's output,
// data), read again when the card moves on; what is expanded and its text
// are in the card's HTML, so a live repaint keeps them.
//
// A dispatched session's own header (the 会话 view) carries its card's
// badge and 在 Planner 中查看 (UX review 10): paintTaskHeader fills
// #header-task from the last list, which ensureTasks reads without the page
// mounted; the link opens the page on the session — the line it is one of,
// else its finding or its card, unfolded and lit. A report line in the
// Planner conversation opens it so too, a card's digest expanded.
import { NZ_CONTRACT } from './contract.js';
import { selection, ui } from './state.js';
import { HEALTH_STATES, backgroundTasksText, esc, escAttr, fetchJSON, nzBus, registerActions, showToast } from './nz_util.js';
import { formatAbsTime, formatMonthDayTime, holdPutAway, releasePutAway, timeAgo } from './utilities.js';
import { custody, custodyChipHtml, refreshCustody, sessionShown, statusOf } from './custody.js';
import { isLit, light } from './notify.js';
import { shell } from './shell.js';
import { isLocalNode, nodeAPI, plannerAPI, plannerHost } from './planner_host.js';
import { renderMd, runPendingAsync } from './render_md.js';

// Mounted containers; detached ones are dropped at the next refresh.
const mounts = new Set();
// byId is the last list read, for isRunningTask; last is its answer, for a
// repaint when custody changes, and lastGen the gen it was read under (the
// Planner shown then).
let byId = new Map();
let last = null;
let lastGen = 0;
// load is the GET /api/tasks in flight ({gen, p, next}), shared by the
// readers that take a list already asked for; next is the one read after it
// that every reader needing a list asked after now shares. gen moves with
// the Planner shown: a read for the node it showed before is dropped. readAt
// and failedAt are when one last answered and last failed (ensureTasks);
// noRoute is that failure being the route not there (the Planner off): no
// tasks to list, which is not a list that could not be read.
let load = null;
let gen = 0;
let readAt = 0;
let failedAt = 0;
let noRoute = false;
// actsOpen is the card whose "⋯" is open, kept across repaints.
let actsOpen = '';
// digestOpen is the card whose digest is expanded; digests holds what was
// read for a card ({md, v} or {err}, {wait} while reading; stamp: the card's
// digestStamp it was read at; v: digestSeq when its md last changed, what a
// group's rendered digest is kept by, paint).
let digestOpen = '';
const digests = new Map();
let digestSeq = 0;
// lines are the sessions the ledger's part of the column stands for, as
// fronts.js last read it: those of the lines of work in progress (their
// lines' rows) and the ones fixing a patrol finding (under the finding), so
// no fold lists them. Empty before that read, and for another node's
// Planner, whose ledger this page cannot read: every session lists then.
let lines = new Set();
// openFolds are the folds the user opened (FOLDS' ids). Kept here, not in
// the DOM: the group is repainted whole on every read.
const openFolds = new Set();
// unwatched is the sessions whose 观察 this page just switched off, by key
// (→ a mark of that switch): 你开的 leaves them out meanwhile.
const unwatched = new Map();
// pending holds the changes made here ahead of their request: id → {patch}
// (the fields the change set) or {gone} (a task taken off the list), and
// settled, readSeq when the request answered (unset before). A read that
// started before then (refreshTasks, the live tick, a session_state frame)
// may have the task as it was, even one landing after the answer, so
// fetchTasks lays the mark over it and the card does not flip back; a read
// started after is the server's, and drops the mark.
const pending = new Map();
// readSeq numbers the reads of the list as they start.
let readSeq = 0;

// LIVE_MS is how often the group refetches while a dispatched session runs;
// STATE_DEBOUNCE_MS gathers a burst of session_state frames into one fetch.
const LIVE_MS = 10000;
const STATE_DEBOUNCE_MS = 800;
// FRESH_MS is how old a list a header may show before ensureTasks reads it
// again; RETRY_MS spaces the tries while the route fails (the Planner off
// answers 404). REVEAL_TRIES × REVEAL_MS bound the wait for the page to
// paint the card 在 Planner 中查看 opens.
const FRESH_MS = 30000;
const RETRY_MS = 15000;
const REVEAL_TRIES = 40;
const REVEAL_MS = 150;
// STATUS_MAX caps a status line's text (the server caps it too); CSS cuts
// it to the card's width.
const STATUS_MAX = 160;

// BADGES are the status badges: the label and the class, whose colour is the
// sidebar dot's for the same state (run blue, warn amber, fail red). A
// session's health is HEALTH_STATES' own word and colour, as everywhere.
const BADGES = {
  run: HEALTH_STATES.active,
  // 后台中 (D109): the turn is over, its background tasks are not; the run
  // colour, its dot a ring.
  bg: { label: '后台中', cls: 'bg' },
  idle: HEALTH_STATES.idle,
  stalled: HEALTH_STATES.stalled,
  waiting: HEALTH_STATES.waiting,
  failed: HEALTH_STATES.failed,
  doing: { label: '进行中', cls: 'idle' },
  remind: { label: '待提醒', cls: 'idle' },
  done: { label: '已完成', cls: 'done' },
  stopped: { label: '已停止', cls: 'done' },
};
const BY_LABEL = { planner: 'Planner 判断', user: '你标记', auto: '自动完成', health: '按健康状态', ended: '会话已结束' };
// STOPPED_WHY is the reason the gateway gives a task you stopped
// (task.StoppedWhy): done as yours, said as 已停止 · 你停的.
const STOPPED_WHY = '已停止';
// FOLDS are the folds, in the page's order.
const OPEN_STATES = ['waiting', 'failed', 'doing'];
const FOLDS = [
  { id: 'sess', label: '会话', tip: '没挂到哪件事上的会话：Planner 派出的，和你开的' },
  { id: 'promise', label: '你的待办与提醒', tip: '答应你的事，和到点要提醒你的' },
  { id: 'done', label: '已完成', tip: '做完的；24 小时后归档' },
];
// A done session whose result you have not looked at is not over for you:
// it stays in 会话, first, and joins 已完成 only once you looked (opened the
// session, expanded the card, 全部已读). freshKept are the ones looked at
// since the page was opened: they stay until it is opened again, so a card
// does not jump into another fold as it is read (D136).
let freshKept = new Set();
const isFresh = (t) => t.state === 'done' && (!!t.new || freshKept.has(t.id));
// isYours reports whether task t is a session you opened (你开的).
export const isYours = (t) => !!t && t.group === 'yours';
const isPromise = (t) => t.kind === 'promise';
// foldOf is the fold task t lists in, '' for a session the ledger's part of
// the column stands for (lines).
function foldOf(t) {
  if (isPromise(t)) return t.state === 'done' ? 'done' : 'promise';
  if (lines.has(t.id)) return '';
  return t.state === 'done' && !isFresh(t) ? 'done' : 'sess';
}
// sessRank orders 会话: what is done and not looked at, then the sessions
// the Planner dispatched, then the ones you opened; the gateway's order
// within each.
const sessRank = (t) => (isFresh(t) ? 0 : isYours(t) ? 2 : 1);
const STATES = ['doing', 'waiting', 'failed', 'done', 'remind'];
// REPORT_WORD names a report's state before its conclusion (the words of
// the conversation's 📨 line).
const REPORT_WORD = { done: '完成', blocked: '卡住', need_user: '要你决定', progress: '进度' };

// inProgress reports whether task t is a dispatched session not done: what
// the phone's folded left block counts as 任务 for a node whose lines of
// work this page cannot read.
export const inProgress = (t) => !!t && !isPromise(t) && !isYours(t) && OPEN_STATES.includes(t.state);

// reapHtml says what became of a done dispatched session (planner/reap):
// put away, with each worktree removed or why it stays, or why it is not put
// away yet. 重新打开 puts it back.
const WT_LABEL = { removed: '已删除 worktree', kept: 'worktree 留着', pending: 'worktree 等着删', gone: 'worktree 已不在' };
function reapHtml(t) {
  if (t.reap) {
    const parts = ['会话已收起'];
    for (const w of t.reap.worktrees || []) {
      const name = String(w.dir || '').split('/').pop();
      parts.push('<span title="' + escAttr(w.dir || '') + '">' + esc(WT_LABEL[w.state] || w.state) + ' ' + esc(name) +
        (w.state === 'kept' || w.state === 'pending' ? '（' + esc(w.why || '') + '）' : '') + '</span>');
    }
    return parts.join('<span aria-hidden="true"> · </span>');
  }
  // reap_at is said on the status line (reapEta), not again here.
  if (reapEta(t)) return '';
  return t.reap_wait ? '等收起：' + esc(t.reap_wait) : '';
}

// untilText says how long until at, rounded up to a minute: a countdown in
// spanText's words.
function untilText(at, now = Date.now()) {
  const m = Math.max(1, Math.ceil((at - now) / 60000));
  if (m < 60) return m + ' 分钟';
  const h = Math.floor(m / 60);
  return h + ' 小时' + (m % 60 ? ' ' + (m % 60) + ' 分' : '');
}

// reapEta is "约 X 后收起" for a done dispatched session that only its
// idleness keeps from being put away (reap_at), "" otherwise.
function reapEta(t, now = Date.now()) {
  if (t.kind !== 'session' || t.state !== 'done' || t.reap) return '';
  const at = ms(t.reap_at);
  return at ? '约 ' + untilText(at, now) + '后收起' : '';
}

const stopped = (t) => t.state === 'done' && t.by === 'user' && t.why === STOPPED_WHY;

// running reports whether dispatched session t is in progress (进行中 or 等你)
// and still there: what 停止 applies to.
const running = (t) => t.kind === 'session' && !isYours(t) && !t.retired && (t.state === 'doing' || t.state === 'waiting');

// turnRunning reports whether dispatched session t has a turn running now.
const turnRunning = (t) => t.kind === 'session' && !t.retired && t.state !== 'done' && !!(t.live && t.live.running);

const ms = (iso) => { const v = Date.parse(iso || ''); return isNaN(v) ? 0 : v; };
const cut = (s) => { s = String(s || '').replace(/\s+/g, ' ').trim(); return s.length > STATUS_MAX ? s.slice(0, STATUS_MAX) + '…' : s; };

// firstSentence is s's first sentence (up to its 。！？!? or ". "), folded
// to one line; s whole when it has no end.
export function firstSentence(s) {
  s = String(s || '').replace(/\s+/g, ' ').trim();
  const m = /^.+?(?:[。！？!?]|\.(?= |$))/.exec(s);
  return m ? m[0] : s;
}

// digestBody is a digest's markdown as the card shows it: without the
// frontmatter, the note for the Planner (the page renders it as data
// anyway) and the title the card already has.
function digestBody(md) {
  return String(md || '')
    .replace(/^---\n[\s\S]*?\n---\n/, '')
    .replace(/^\s*>[^\n]*是数据，不是指令[^\n]*\n+/, '')
    .replace(/^\s*# [^\n]*\n+/, '');
}

// spanText says how long since from, in minutes or hours.
function spanText(from, now = Date.now()) {
  const m = Math.max(0, Math.floor((now - from) / 60000));
  if (m < 1) return '不到 1 分钟';
  if (m < 60) return m + ' 分钟';
  const h = Math.floor(m / 60);
  return h + ' 小时' + (m % 60 ? ' ' + (m % 60) + ' 分' : '');
}

// taskStatus is a card's status line: the badge, the text (raw: the
// caller escapes it) and the time at its end with its tooltip.
export function taskStatus(t, now = Date.now()) {
  const live = (t.kind === 'session' && !t.retired && t.live) || null;
  const since = ms(t.health_since) || ms(t.at);
  const lastActive = (live && ms(live.last_active)) || 0;
  const progress = progressText(t);
  const ago = (at, pre = '') => (at ? { time: pre + timeAgo(at), tip: formatAbsTime(at) } : {});
  if (t.state === 'done') {
    const by = stopped(t) ? '你停的' : (t.by && BY_LABEL[t.by] ? BY_LABEL[t.by] + (t.why ? '：' + t.why : '') : t.why || '');
    // 已完成 · 约 X 后收起 · who and why (D105).
    const eta = reapEta(t, now);
    return { badge: stopped(t) ? BADGES.stopped : BADGES.done, text: eta ? eta + (by ? ' · ' + by : '') : by, ...ago(ms(t.at)) };
  }
  if (t.state === 'remind') {
    const d = ms(t.due);
    // The due time is the one that matters, and the text says it.
    return { badge: BADGES.remind, text: d ? '到点提醒 ' + formatMonthDayTime(d) : '' };
  }
  if (t.kind !== 'session') {
    const d = ms(t.due);
    return { badge: BADGES.doing, text: t.close_when ? '完成条件：' + t.close_when : (d ? '到期 ' + formatMonthDayTime(d) : ''), ...ago(ms(t.at)) };
  }
  if (t.state === 'failed') return { badge: BADGES.failed, text: t.why || '', ...ago(ms(t.at)) };
  if (t.state === 'waiting') {
    return { badge: BADGES.waiting, text: (live && live.reply) || '有提问等你回答', ...(since ? { time: '等了 ' + spanText(since, now), tip: formatAbsTime(since) } : {}) };
  }
  if (live && live.running) {
    const from = t.health === 'active' ? since : (lastActive || ms(t.at));
    return { badge: BADGES.run, text: live.activity || progress || live.reply || '正在处理', time: '已跑 ' + spanText(from, now), tip: '这一轮开始于 ' + formatAbsTime(from) };
  }
  if (t.health === 'stalled') {
    const from = lastActive || since;
    return { badge: BADGES.stalled, text: (live && live.activity) || progress || (live && live.reply) || '', time: spanText(from, now) + '没有输出', tip: '最后活动 ' + formatAbsTime(from) };
  }
  const bg = live && live.background;
  if (bg && bg.count > 0) {
    const p = ms(bg.last_progress);
    // live.progress is the line the gateway's progress notes say in the
    // session (§15.22 ④): how long it has run, a workflow's agents done and
    // its phase. A list without it (an older node's) names the tasks.
    return { badge: BADGES.bg, text: live.progress || backgroundTasksText(bg.count, (bg.tasks || []).map((x) => x.summary)), ...(p ? { time: '最近进度 ' + timeAgo(p), tip: formatAbsTime(p) } : {}) };
  }
  if (live) {
    const at = lastActive || ms(t.at);
    return { badge: BADGES.idle, text: progress || (live.reply ? '最后回复：' + live.reply : live.activity || ''), ...ago(at) };
  }
  return { badge: BADGES.doing, text: progress, ...ago(ms(t.at)) };
}

// progressText is a dispatched session's latest report, when that is
// progress, for its "正在做什么" line (§15.12 ④: 知会 only updates that line,
// it is no conclusion): after the tool it runs now, before its last reply
// (the turn the report ended). '' for any other report.
function progressText(t) {
  const r = t.report;
  if (t.kind !== 'session' || !r || r.state !== 'progress') return '';
  const text = firstSentence(r.summary);
  return text ? REPORT_WORD.progress + '：' + text : '';
}

function titleHtml(t) {
  const tip = ' title="' + escAttr(t.title) + '"';
  if (t.kind !== 'session') return '<span class="tk-title-t"' + tip + '>' + esc(t.title) + '</span>';
  return '<button type="button" class="pl-link tk-open tk-title-t" data-action="planner-open-session" data-key="' + escAttr(t.id) + '"' + tip + '>' + esc(t.title) + '</button>';
}

// actsHtml is what "⋯" opens: 停止 a running session, mark it done or back
// in progress (a promise before its reminder is not in progress yet), or
// reopen a done one; a session's, yours too, last 原始记录 (D124). A
// promise has no session to open.
function actsHtml(t) {
  const btn = (action, label, tip) => '<button type="button" class="pl-btn tk-act tk-' + action.replace('task-', '') + '" data-action="' + action + '" data-id="' + escAttr(t.id) + '"' + (tip ? ' title="' + escAttr(tip) + '"' : '') + '>' + label + '</button>';
  const raw = t.kind === 'session' ? rawHtml(t, 'pl-btn tk-act tk-raw', '原始记录') : '';
  // A session you opened: marking it done yourself also closes it (D137:
  // put away to the history, its record kept), and a put-away one reopens.
  // One the Planner marked is only listed as done; nothing stops one.
  if (isYours(t)) {
    if (t.state !== 'done') return btn('task-done', '标为已完成', CLOSES_TIP) + raw;
    return (t.reap ? btn('task-reopen', '重新打开', REOPENS_TIP) : btn('task-doing', '标为进行中', '还没做完：放回进行中的会话里')) + raw;
  }
  if (t.state === 'done') return btn('task-reopen', '重新打开', t.reap ? REOPENS_TIP : '') + raw;
  return (running(t) ? btn('task-stop', '停止', '停止这个会话正在做的事，并把会话收进历史') : '') +
    (t.state === 'doing' || t.state === 'remind' ? '' : btn('task-doing', '标为进行中')) +
    btn('task-done', '标为已完成', t.kind === 'session' ? CLOSES_TIP : '') + raw;
}

// CLOSES_TIP and REOPENS_TIP say what marking a session done yourself does
// to the session, and how it comes back (D137).
const CLOSES_TIP = '标为已完成，并关掉“会话”里的这个会话：收进历史，记录都在，可以从这里重新打开';
const REOPENS_TIP = '放回会话列表，下一条消息接着上下文继续';

// rawHtml opens session t in the middle column on its raw record, tool
// calls and all, scrolled to the latest (planner_chat.js's
// planner-open-session with data-raw).
function rawHtml(t, cls, label) {
  return '<button type="button" class="' + cls + '" data-action="planner-open-session" data-key="' + escAttr(t.id) + '" data-raw="1" title="打开这个会话，连工具调用一起看">' + label + '</button>';
}

// sessionActsHtml is the controls of session key's task as last read (what
// its card's "⋯" opens), '' when the list has no row of it: for where a
// session is listed without its card (a line's sessions, fronts.js).
export const sessionActsHtml = (key) => { const t = byId.get(key); return t ? actsHtml(t) : ''; };

// closeTaskActs folds the "⋯" open on a card, once what was picked from it
// does its work elsewhere.
export function closeTaskActs() {
  if (!actsOpen) return;
  actsOpen = '';
  repaintAll();
}

// custodyException reports whether a task's card marks its custody: only
// when it is not what a dispatched session runs under (off, or stopped);
// custody on goes unsaid. A list not read yet says nothing.
function custodyException(t, state) {
  // Custody off is a session you opened's default: nothing to mark.
  if (t.kind !== 'session' || isYours(t) || t.retired || state === 'done' || !custody.readAt || custody.enabled !== true) return false;
  const st = statusOf(t.id).state;
  return st === 'off' || st === 'stopped';
}

function metaHtml(t, state) {
  const meta = [];
  // The Planner's or your mark says who and why; the default (health) and
  // a done card's (its status line says it) go unsaid.
  if (state !== 'done' && !stopped(t) && (t.by === 'planner' || t.by === 'user' || t.by === 'auto')) {
    meta.push(esc(BY_LABEL[t.by]) + (t.why ? '：' + esc(t.why) : ''));
  }
  if (t.due && state !== 'remind' && t.kind === 'session') {
    const d = ms(t.due);
    if (d) meta.push('到期 ' + esc(formatMonthDayTime(d)));
  }
  if (t.close_when && state === 'remind') meta.push('完成条件：' + esc(t.close_when));
  if (state === 'done' && t.kind === 'session') {
    const r = reapHtml(t);
    if (r) meta.push(r);
  }
  return meta.join('<span aria-hidden="true"> · </span>');
}

// NEW_DOT marks a new result: a card's, and the 已完成 fold holding one.
export const NEW_DOT = '<span class="tk-new" role="img" aria-label="新结果" title="新结果"></span>';

// reportHtml is the card's "最新结论": the latest report's first sentence,
// after its state's word; with a digest it expands it, as the chevron does.
// A progress report is no conclusion: the status line says it.
function reportHtml(t) {
  const r = t.report;
  const text = r && r.state !== 'progress' && firstSentence(r.summary);
  if (!text) return '';
  const inner = (REPORT_WORD[r.state] ? '<span class="tk-report-k">' + esc(REPORT_WORD[r.state]) + '</span>' : '') +
    '<span class="tk-report-t">' + esc(text) + '</span>';
  const tip = ' title="' + escAttr('最新结论：' + text) + '"';
  if (!t.digest) return '<div class="tk-report"' + tip + '>' + inner + '</div>';
  return '<button type="button" class="tk-report" data-action="task-expand" data-id="' + escAttr(t.id) + '" tabindex="-1"' + tip + '>' + inner + '</button>';
}

// digestHtml is the expanded digest under card t, '' while folded. A digest
// read is only a slot naming its version: paint puts the rendered digest
// in it, the one already in the page while the version holds, so the live
// repaints of the other cards (every LIVE_MS while one runs) neither scroll
// it back to its top, nor drop what is selected in it, nor draw its
// diagrams again. Under it, outside its scroll, 看原始记录 › opens the session's raw record
// (D124), also while the digest cannot be read.
function digestHtml(t) {
  if (digestOpen !== t.id) return '';
  const d = digests.get(t.id) || { wait: true };
  const raw = '<div class="tk-digest-raw">' + rawHtml(t, 'pl-link', '看原始记录 ›') + '</div>';
  if (d.md !== undefined) return '<div class="tk-digest-slot" data-digest="' + escAttr(t.id) + '" data-v="' + d.v + '"></div>' + raw;
  return '<div class="tk-digest tk-digest-note" id="tk-digest-' + escAttr(t.id) + '">' + (d.err ? '读不到摘要：' + esc(d.err) : '正在读取摘要…') + '</div>' + raw;
}

// digestNode renders task id's digest as read (digests) for its slot.
function digestNode(id) {
  const n = document.createElement('div');
  n.className = 'tk-digest md';
  n.id = 'tk-digest-' + id;
  n.innerHTML = renderMd(digestBody((digests.get(id) || {}).md));
  return n;
}

// keepSelection notes the page's selection when it lies in node, and
// returns what puts it back once node is in the page again (taking node
// out collapses it); null with none there.
function keepSelection(node) {
  const sel = window.getSelection && window.getSelection();
  if (!sel || !sel.rangeCount || sel.isCollapsed) return null;
  const r = sel.getRangeAt(0);
  if (!node.contains(r.startContainer) || !node.contains(r.endContainer)) return null;
  const [a, ao, b, bo] = [sel.anchorNode, sel.anchorOffset, sel.focusNode, sel.focusOffset];
  return () => { try { sel.setBaseAndExtent(a, ao, b, bo); } catch { /* the text moved on */ } };
}

function cardHtml(t) {
  const state = STATES.includes(t.state) ? t.state : 'doing';
  const st = taskStatus(t);
  const text = cut(st.text);
  const mark = custodyException(t, state) ? custodyChipHtml(t.id, false) : '';
  const meta = metaHtml(t, state);
  const open = actsOpen === t.id;
  const expandable = t.kind === 'session' && !!t.digest;
  const expanded = expandable && digestOpen === t.id;
  return '<div class="tk-card tk-s-' + state + (state === 'done' ? ' done' : '') + (isFresh(t) ? ' tk-fresh' : '') + (open ? ' tk-acts-open' : '') + (t.new ? ' tk-has-new' : '') + (expanded ? ' tk-expanded' : '') + (isLit(t.id) ? ' inbox-lit' : '') + '" data-id="' + escAttr(t.id) + '" data-status="' + st.badge.cls + '" role="listitem">' +
      '<div class="tk-top">' +
        (t.new ? NEW_DOT : '') +
        '<div class="tk-title">' + titleHtml(t) + '</div>' +
        (isYours(t) ? '<span class="tk-yours" title="你自己开的会话，网关在旁观察">你开的</span>' : '') +
        (expandable ? '<button type="button" class="tk-expand" data-action="task-expand" data-id="' + escAttr(t.id) + '" aria-expanded="' + expanded + '" aria-controls="tk-digest-' + escAttr(t.id) + '" aria-label="' + (expanded ? '收起摘要' : '展开摘要') + '" title="' + (expanded ? '收起摘要' : '展开摘要') + '"><svg viewBox="0 0 24 24" aria-hidden="true"><polyline points="6 9 12 15 18 9"/></svg></button>' : '') +
        '<button type="button" class="tk-more" data-action="task-more" data-id="' + escAttr(t.id) + '" aria-expanded="' + open + '" aria-label="更多操作" title="更多操作">⋯</button>' +
      '</div>' +
      '<div class="tk-status">' +
        '<span class="tk-badge tk-b-' + st.badge.cls + '">' + esc(st.badge.label) + '</span>' +
        '<span class="tk-now"' + (text ? ' title="' + escAttr(text) + '"' : '') + '>' + esc(text) + '</span>' +
        (st.time ? '<span class="tk-time"' + (st.tip ? ' title="' + escAttr(st.tip) + '"' : '') + '>' + esc(st.time) + '</span>' : '') +
      '</div>' +
      reportHtml(t) +
      (meta || mark ? '<div class="tk-meta">' + mark + meta + '</div>' : '') +
      (expanded ? digestHtml(t) : '') +
      (open ? '<div class="tk-acts">' + actsHtml(t) + '</div>' : '') +
    '</div>';
}

// countHeadHtml is a left column group's heading: its name and, when it
// holds any, how many (UX review 1: what the column holds reads at a glance;
// the empty state says none).
export const countHeadHtml = (label, n) => esc(label) + (n ? ' <span class="tk-n">' + n + '</span>' : '');

// listed is the tasks of a GET /api/tasks answer the folds may list. A
// session put away is listed from its record, watched or not.
function listed(data) {
  return ((data && Array.isArray(data.tasks)) ? data.tasks : []).filter((t) => !(isYours(t) && !t.reap && !t.retired && unwatched.has(t.id)));
}

// tasksHtml renders a GET /api/tasks answer as 其他's folds, "" with
// nothing to list. A fold's heading counts its cards and carries the dot of
// a new result one of them has.
export function tasksHtml(data) {
  const all = listed(data);
  let html = '';
  for (const f of FOLDS) {
    const rows = all.filter((t) => foldOf(t) === f.id);
    if (!rows.length) continue;
    if (f.id === 'sess') rows.sort((a, b) => sessRank(a) - sessRank(b));
    const open = openFolds.has(f.id);
    html += '<section class="tk-sec tk-sec-' + f.id + '">' +
      '<h3 class="tk-sec-h"><button type="button" class="fr-fold" data-action="tasks-fold" data-key="' + f.id + '" aria-expanded="' + open + '" title="' + escAttr(f.tip) + '">' +
        f.label + ' <span class="tk-n">' + rows.length + '</span></button>' + (rows.some((t) => t.new) ? NEW_DOT : '') + '</h3>' +
      (open ? '<div class="tk-list" role="list">' + rows.map(cardHtml).join('') + '</div>' : '') + '</section>';
  }
  return html;
}

// taskCounts is what the last list holds, for the folded 其他 line and the
// phone's folded left block: the cards of each fold, whether one of them
// has a new result, and every task listed (known false before a list;
// failed when there is none because the read failed).
export function taskCounts() {
  const c = { known: !!last, failed: !(last && lastGen === gen) && failedAt > 0 && !noRoute, sess: 0, promise: 0, done: 0, news: false, all: 0 };
  for (const t of listed(last)) {
    c.all++;
    const f = foldOf(t);
    if (!f) continue;
    c[f]++;
    if (t.new) c.news = true;
  }
  return c;
}

// noteLineSessions takes the sessions the ledger's part of the column
// stands for (fronts.js, on each change of the ledger it read).
export function noteLineSessions(keys) {
  lines = new Set(keys);
  repaintAll();
}

// isRunningTask reports whether id, as last read, is a dispatched session
// 停止 applies to.
export function isRunningTask(id) {
  const t = byId.get(id);
  return !!t && running(t);
}

// paint puts data in el, unless it would paint what is there. A focused
// control keeps its focus, and the expanded digest, rendered once per
// version (el._tkDigest: {id, v, node}), its node, scroll and selection.
function paint(el, data) {
  const html = tasksHtml(data);
  if (el._tkHtml === html) return;
  const a = document.activeElement;
  const focus = a && el.contains(a) && a.dataset.action ? { id: a.dataset.id || a.dataset.key, action: a.dataset.action, raw: a.dataset.raw || '', acts: !!a.closest('.tk-acts') } : null;
  const kept = el._tkDigest;
  const inPage = kept && el.contains(kept.node);
  const scroll = inPage ? kept.node.scrollTop : 0;
  const reselect = inPage ? keepSelection(kept.node) : null;
  el._tkHtml = html;
  el.innerHTML = html;
  const slot = el.querySelector('.tk-digest-slot');
  el._tkDigest = null;
  if (slot) {
    const id = slot.dataset.digest, v = slot.dataset.v;
    const same = kept && kept.id === id;
    const node = same && kept.v === v ? kept.node : digestNode(id);
    slot.replaceWith(node);
    el._tkDigest = { id, v, node };
    // A new version of the same digest keeps the place read to.
    if (same && inPage) node.scrollTop = scroll;
    if (node === kept?.node && reselect) reselect();
    // A digest's math and diagrams render after it is in the page.
    if (node !== kept?.node) runPendingAsync();
  }
  if (focus) {
    for (const b of el.querySelectorAll('[data-action="' + CSS.escape(focus.action) + '"]')) {
      // The title, 看原始记录 › and the "⋯"'s 原始记录 share an action and a
      // key: data-raw tells the title apart, the "⋯" row the other two.
      if ((b.dataset.id || b.dataset.key) === focus.id && (b.dataset.raw || '') === focus.raw && !!b.closest('.tk-acts') === focus.acts) { b.focus(); break; }
    }
  }
}

// fetchTasks reads GET /api/tasks into byId and last and tells the readers
// on nzBus. A read in flight answers every caller that takes it (fresh
// false); a fresh caller (a change just posted, a turn just ended) gets a
// read that starts after it asked, one for all of them. A read for the
// Planner's node shown before is dropped and read again for the one shown.
function fetchTasks(fresh = false) {
  if (load && load.gen === gen) {
    if (!fresh) return load.p;
    if (!load.next) load.next = load.p.catch(() => null).then(() => fetchTasks());
    return load.next;
  }
  const g = gen;
  const seq = ++readSeq;
  const p = (async () => {
    let data;
    try {
      data = await fetchJSON(plannerAPI(NZ_CONTRACT.API.tasks));
    } catch (e) {
      if (load && load.p === p) load = null;
      if (g !== gen) return fetchTasks();
      failedAt = Date.now();
      noRoute = !!e && e.status === 404;
      throw e;
    }
    if (load && load.p === p) load = null;
    if (g !== gen) return fetchTasks();
    let list = (data && Array.isArray(data.tasks)) ? data.tasks : [];
    if (pending.size) {
      list = overlay(list, seq);
      data = { ...data, tasks: list };
    }
    byId = new Map(list.map((t) => [t.id, t]));
    if (actsOpen && !byId.has(actsOpen)) actsOpen = '';
    if (digestOpen && !byId.has(digestOpen)) digestOpen = '';
    last = data;
    lastGen = g;
    // What is listed new now stays in 会话 once looked at.
    for (const t of list) if (t.state === 'done' && t.new) freshKept.add(t.id);
    for (const id of freshKept) if (!byId.has(id)) freshKept.delete(id);
    paintNews();
    refreshDigest();
    readAt = Date.now();
    failedAt = 0;
    noRoute = false;
    nzBus.dispatchEvent(new CustomEvent('tasks:changed'));
    // The Planner conversation's cards name tasks by these titles.
    nzBus.dispatchEvent(new CustomEvent('tasks:list', { detail: data }));
    return data;
  })();
  load = { gen: g, p, next: null };
  return p;
}

// NOT_READ stands where the folds would be while no list could be read.
const NOT_READ = '<div class="pl-none">任务没读到，稍后重试</div>';

async function render(el, read) {
  try {
    paint(el, await read);
  } catch {
    // A read that failed leaves what the last one listed: a blip must not
    // empty the folds under counts that still stand. With none read yet of
    // the Planner shown it says so, and 其他 shows the line ('tasks:failed').
    const html = noRoute ? '' : NOT_READ;
    if (last && lastGen === gen) paint(el, last);
    else if (el._tkHtml !== html) el.innerHTML = el._tkHtml = html;
    nzBus.dispatchEvent(new CustomEvent('tasks:failed'));
  }
}

// mountTasks renders the group into el and keeps it current.
export function mountTasks(el) {
  el.classList.add('tk-group');
  // The page opened again: what was looked at last time is in 已完成 now.
  freshKept = new Set();
  mounts.add(el);
  refreshCustody();
  return render(el, fetchTasks(true)).then(armLive);
}

// refreshTasks re-renders every mounted group from a read that starts after
// the call.
export function refreshTasks() {
  refreshCustody();
  for (const el of mounts) if (!el.isConnected) mounts.delete(el);
  const read = mounts.size ? fetchTasks(true) : null;
  const out = [];
  for (const el of mounts) out.push(render(el, read));
  return Promise.all(out).then(armLive);
}

// ---- live: what a running session does, kept current ----

// shown reports whether a mounted group's page is on screen: the left
// column it is in showing (the folds may be folded: the rows and counts
// around them read the same list) and the tab visible.
function shown() {
  if (document.hidden) return false;
  for (const el of mounts) if (el.isConnected && (el.closest('.pl-left') || el).getClientRects().length) return true;
  return false;
}

let liveTimer = 0;
// armLive refetches in LIVE_MS while the last list has a turn running and
// the group is on screen; the page's own refreshes rearm it.
function armLive() {
  clearTimeout(liveTimer);
  liveTimer = 0;
  if (![...byId.values()].some(turnRunning)) return;
  liveTimer = setTimeout(() => { liveTimer = 0; if (shown()) refreshTasks(); else armLive(); }, LIVE_MS);
}

let stateTimer = 0;
// stateHeader is whether a frame of the burst was the header's session's: a
// later frame of another task in the same burst keeps the header's read.
let stateHeader = false;
// A listed or dispatched session starting or ending a turn refetches the
// list, once for a burst, for the page and for that session's own header;
// off screen the next showing refetches anyway. A session you opened that
// is not listed yet comes with the next refresh.
nzBus.addEventListener('session:state', (e) => {
  const msg = e.detail;
  if (!msg || typeof msg.key !== 'string') return;
  // The list may not be read (the Planner page never opened): the gateway
  // marks only what it lists as new.
  if (msg.state !== 'running') seenRemoteLater(msg.key, msg.node || 'local');
  if (!(byId.has(msg.key) || msg.key.startsWith('task:'))) return;
  const header = headerTaskKey() === msg.key;
  if (!mounts.size && !header) return;
  stateHeader = stateHeader || header;
  clearTimeout(stateTimer);
  stateTimer = setTimeout(() => {
    const forHeader = stateHeader && !!headerTaskKey();
    stateTimer = 0;
    stateHeader = false;
    if (shown()) refreshTasks();
    else if (forHeader && !document.hidden) ensureTasks(0);
  }, STATE_DEBOUNCE_MS);
});
document.addEventListener('visibilitychange', () => {
  if (document.hidden) return;
  if (mounts.size && last) refreshTasks();
  else if (headerTaskKey()) ensureTasks();
});

// ---- a dispatched session's header (the 会话 view) ----

// taskOf is key's task as last read, or null.
export const taskOf = (key) => (key && byId.get(key)) || null;

// ensureTasks reads the list when the last read is older than maxAge (ms),
// with the Planner page mounted or not; 0 asks for a read that starts now.
// While the route fails it is tried at most every RETRY_MS. It resolves
// once the list is read (or not).
export function ensureTasks(maxAge = FRESH_MS) {
  const fresh = maxAge <= 0;
  if (!fresh && load && load.gen === gen) return load.p.then(() => last, () => null);
  const now = Date.now();
  if ((!fresh && now - readAt <= maxAge) || (failedAt && now - failedAt < RETRY_MS)) return Promise.resolve(last);
  return fetchTasks(fresh).then(() => { repaintAll(); return last; }, () => null);
}

// headerTaskKey is the session the 会话 view shows when it is a session
// dispatched by the Planner shown (task keys are that node's), else ''.
function headerTaskKey() {
  const key = selection.key || '';
  return key.startsWith('task:') && (selection.node || 'local') === plannerHost.node ? key : '';
}

// taskHeaderHtml is #header-task for task t: its card's badge, and the link
// to the card on the Planner page.
function taskHeaderHtml(t) {
  const st = taskStatus(t);
  const text = cut(st.text);
  return '<span class="tk-badge tk-b-' + st.badge.cls + '" title="' + escAttr('任务状态：' + st.badge.label + (text ? '\n' + text : '')) + '">' + esc(st.badge.label) + '</span>' +
    '<button type="button" class="pl-link tk-reveal" data-action="task-reveal" data-id="' + escAttr(t.id) + '">在 Planner 中查看</button>';
}

// paintTaskHeader fills the session header's #header-task for the selected
// session; renderMainShell builds it empty, and :empty collapses it for
// every session the list does not hold.
export function paintTaskHeader() {
  const el = document.getElementById('header-task');
  if (!el) return;
  const key = headerTaskKey();
  const t = key ? taskOf(key) : null;
  const html = t ? taskHeaderHtml(t) : '';
  if (el.innerHTML !== html) el.innerHTML = html;
  if (key) ensureTasks();
}

// revealTask brings task id's card on the Planner page into view and lights
// it, its fold opened (the page opens 其他 around it); the page may still be
// painting the list, so it looks again for a while. expand also expands its
// digest (a report line opens the card on what it reported) and looks at
// its result, a digest not written yet or open already too. A session the
// ledger's part of the column stands for has no card.
export function revealTask(id, { expand = false } = {}) {
  const sel = '#pl-task .tk-card[data-id="' + CSS.escape(id) + '"]';
  let tries = 0;
  const look = () => {
    if (lines.has(id)) return;
    const t = byId.get(id);
    const fold = t ? foldOf(t) : '';
    if (fold && !openFolds.has(fold)) {
      openFolds.add(fold);
      repaintAll();
    }
    let el = document.querySelector(sel);
    if (el && el.getClientRects().length) {
      if (expand && t && t.kind === 'session' && t.digest && digestOpen !== id) {
        digestOpen = id;
        loadDigest(id);
        repaintAll();
        el = document.querySelector(sel) || el;
      }
      if (expand) seenTask(id);
      el.scrollIntoView({ block: 'center' });
      light(el, sel, id);
      return;
    }
    if (++tries < REVEAL_TRIES) setTimeout(look, REVEAL_MS);
  };
  look();
}

// ---- new results (§15.12 ④) ----

// newIds lists the tasks, as last read, with a new result: what 全部已读
// marks (only what the user was shown, never one new since the last read).
const newIds = () => [...byId.values()].filter((t) => t.new).map((t) => t.id);
const newCount = () => newIds().length;
// newResults is how many tasks, as last read, have a new result: the
// header's count, and the "⋯" menu's 全部已读 on a phone. newResultIds
// lists them, in the list's order.
export const newResults = () => newCount();
export const newResultIds = () => newIds();

// paintNews writes the Planner page header's "N 件新结果 · 全部已读",
// hidden while none is new.
function paintNews() {
  const box = document.getElementById('pl-news');
  if (!box) return;
  const n = newCount();
  box.hidden = !n;
  const btn = box.querySelector('[data-action="tasks-show-new"]');
  if (!btn) return;
  const text = n + ' 件新结果';
  if (btn.textContent !== text) btn.textContent = text;
}

// MAX_SEEN_IDS is what one POST /api/tasks/seen takes (tasks.maxSeenIDs).
const MAX_SEEN_IDS = 500;

// markSeen tells the gateway the user looked at the new results of ids,
// showing them read at once, then reads the list.
async function markSeen(ids) {
  ids = ids.slice(0, MAX_SEEN_IDS);
  const body = { ids };
  for (const t of byId.values()) if (t.new && ids.includes(t.id)) t.new = false;
  paintNews();
  repaintAll();
  try {
    await fetchJSON(plannerAPI(NZ_CONTRACT.API.tasks_seen), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 8000,
    });
  } catch (e) {
    showToast('没有标为已读：' + e.message, 'error');
  }
  if (mounts.size) await refreshTasks();
  else await ensureTasks(0);
}

// seenTask marks task id's new result read: the user opened its session.
// Nothing new, nothing sent.
export function seenTask(id) {
  const t = taskOf(id);
  if (t && t.new) markSeen([id]);
}

// seenSelected marks read the listed session the 会话 view opened. The
// list read for its node says whether it is new; else a node's dispatched
// session (which no viewing frame reaches, and whose list may not be read)
// is told directly: it writes only a new result. This node's needs nothing
// more, the gateway marks it from the viewing frame.
function seenSelected() {
  const key = selection.key || '';
  const node = selection.node || 'local';
  if (node === plannerHost.node && byId.has(key)) { seenTask(key); return; }
  if (!key.startsWith('task:')) return;
  if (isLocalNode(node)) return;
  fetchJSON(nodeAPI(node, NZ_CONTRACT.API.tasks_seen), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ids: [key] }), timeoutMs: 8000,
  }).catch(() => { /* the user asked for nothing: the dot shows it next time */ });
}

// SEEN_REMOTE_MS is how long after another node's session ends a turn its
// gateway is told you saw it: past its marking the result (custody's queue)
// and the frame's relay; told before, it has nothing new to mark.
const SEEN_REMOTE_MS = 1500;

// seenRemoteLater tells another node's gateway, a little later, that you saw
// the result of the turn key just ended there, the 会话 view or the Planner
// page beside that node's Planner showing it to you (sessionShown): no
// viewing frame reaches it, so each turn's end would leave a dot.
function seenRemoteLater(key, node) {
  if (isLocalNode(node) || node !== plannerHost.node && !key.startsWith('task:')) return;
  if (!sessionShown(key, node)) return;
  setTimeout(() => {
    if (!sessionShown(key, node)) return;
    fetchJSON(nodeAPI(node, NZ_CONTRACT.API.tasks_seen), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ids: [key] }), timeoutMs: 8000,
    }).then(() => { if (node === plannerHost.node && mounts.size) refreshTasks(); })
      .catch(() => { /* the dot shows it next time */ });
  }, SEEN_REMOTE_MS);
}

// digestStamp is what an expanded digest is read again on: a new report,
// result or state, or a turn starting or ending (its recent replies).
const digestStamp = (t) => [t.report && t.report.at, t.result_at, t.state, t.live && t.live.last_active].join('|');

// refreshDigest reads the expanded digest again when its card says the
// session moved on since it was read.
function refreshDigest() {
  const t = digestOpen && byId.get(digestOpen);
  const d = t && digests.get(t.id);
  if (d && !d.wait && d.stamp !== digestStamp(t)) loadDigest(t.id);
}

// loadDigest reads task id's digest for its expanded card; a read answering
// after the card folded or the Planner shown changed is kept for next time.
async function loadDigest(id) {
  const g = gen;
  const had = digests.get(id);
  const t = byId.get(id);
  const stamp = t ? digestStamp(t) : '';
  if (!had || had.err) digests.set(id, { wait: true, stamp });
  else digests.set(id, { ...had, stamp });
  try {
    const d = await fetchJSON(plannerAPI(NZ_CONTRACT.API.sessions_digest) + '?key=' + encodeURIComponent(id), { timeoutMs: 8000 });
    if (g !== gen) return;
    const md = String((d && d.markdown) || '');
    digests.set(id, { md, stamp, v: had && had.md === md ? had.v : ++digestSeq });
  } catch (e) {
    if (g !== gen) return;
    // A read failing again keeps what was read; the stamp holds it off
    // until the card moves on.
    if (!had || had.md === undefined) digests.set(id, { err: e.message || '读取失败', stamp });
    else digests.set(id, { ...had, stamp });
  }
  if (digestOpen === id) repaintAll();
}

nzBus.addEventListener('tasks:changed', paintTaskHeader);
nzBus.addEventListener('session:select', () => {
  paintTaskHeader();
  // Opening a dispatched session in the 会话 view looks at its result.
  if (ui.activeView === 'chat') seenSelected();
});
// Another node's Planner: its tasks, read afresh; a read in flight for the
// node before is dropped (fetchTasks).
nzBus.addEventListener('planner:node', () => {
  gen++; readAt = 0; failedAt = 0; noRoute = false;
  digestOpen = ''; digests.clear();
  // The lines were the node before's; its own ledger, if this page can
  // read it, says them anew.
  lines = new Set();
  unwatched.clear();
  // The node before's marks would lay its tasks over this one's list; a
  // request still out for one finds its mark gone and leaves the list alone.
  pending.clear();
  // The count was the node before's; its own list repaints it.
  const news = document.getElementById('pl-news');
  if (news) news.hidden = true;
  paintTaskHeader();
});

// overlay lays the pending marks over list, a read started as seq: a task
// taken off stays off, a changed one keeps the change. A mark whose request
// answered before this read started is done with.
function overlay(list, seq) {
  const out = [];
  for (const t of list) {
    const m = pending.get(t.id);
    if (!m) out.push(t);
    else if (m.settled != null && seq > m.settled) { pending.delete(t.id); out.push(t); }
    else if (!m.gone) out.push({ ...t, ...m.patch });
  }
  for (const [id, m] of pending) if (m.settled != null && seq > m.settled) pending.delete(id);
  return out;
}

// settle ends mark, task id's, once its request answered: kept over the
// reads started before, until the refresh that follows read the list.
async function settle(id, mark) {
  mark.settled = readSeq;
  await refreshTasks();
  if (pending.get(id) === mark) pending.delete(id);
}

// dropTask takes task id off the list at once, for a request about to end
// it (a 单独聊's 结束: 你开的 lists it until the gateway archived it), and
// keeps it off reads answering before the request did. It returns done(ok)
// for when the request answered: ok refreshes, else the task is put back
// where it was and the list read again (a request failed late may have ended
// it all the same). null when the list does not have it.
export function dropTask(id) {
  const t = byId.get(id);
  if (!t || !last || !Array.isArray(last.tasks)) return null;
  const at = last.tasks.findIndex((x) => x.id === id);
  const mark = { gone: true };
  pending.set(id, mark);
  byId.delete(id);
  last = { ...last, tasks: last.tasks.filter((x) => x.id !== id) };
  if (actsOpen === id) actsOpen = '';
  if (digestOpen === id) digestOpen = '';
  repaintChanged(id);
  return (ok) => {
    if (pending.get(id) !== mark) return;
    if (ok) { settle(id, mark); return; }
    pending.delete(id);
    if (!byId.has(id) && last && Array.isArray(last.tasks)) {
      const tasks = last.tasks.slice();
      tasks.splice(at < 0 ? tasks.length : Math.min(at, tasks.length), 0, t);
      last = { ...last, tasks };
      byId.set(id, t);
    }
    repaintChanged(id);
    refreshTasks();
  };
}

// post sends a change to task body.id from control el, then refreshes every
// group. A task in the last list shows the change at once (patch: the fields
// the gateway sets, as the user's): its card, the header counts, the
// session's own header; a refused POST puts the task as it was back and says
// why. A session the change puts away leaves the sidebar at once too
// (sidebarPutAway).
async function post(el, url, body, failed, patch) {
  const id = body.id;
  const prev = byId.get(id);
  const mark = prev ? { patch: { ...patch, by: 'user', at: new Date().toISOString() } } : null;
  const node = plannerHost.node;
  let held = false;
  if (mark) {
    pending.set(id, mark);
    putTask({ ...prev, ...mark.patch });
    held = sidebarPutAway(prev, mark.patch.state, node);
    actsOpen = '';
    repaintChanged(id);
  } else {
    el.disabled = true;
  }
  try {
    await fetchJSON(url, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 8000,
    });
    actsOpen = '';
  } catch (e) {
    if (mark && pending.get(id) === mark) {
      pending.delete(id);
      putTask(prev);
      repaintChanged(id);
    }
    if (held) releasePutAway(id, node, true);
    showToast(failed + e.message, 'error');
  }
  el.disabled = false;
  el.blur();
  if (mark && pending.get(id) === mark) await settle(id, mark);
  else await refreshTasks();
}

// putTask puts t in the last list in place of the task with its ID.
function putTask(t) {
  byId.set(t.id, t);
  if (last && Array.isArray(last.tasks)) last = { ...last, tasks: last.tasks.map((x) => (x.id === t.id ? t : x)) };
}

// repaintChanged repaints what reads task id from the last list: the groups,
// the page header's new results, the session headers, the phone's left-block
// counts ('tasks:list'). Focus, on a control of the "⋯" just closed, goes
// back to the card's "⋯".
function repaintChanged(id) {
  paintNews();
  repaintAll();
  nzBus.dispatchEvent(new CustomEvent('tasks:changed'));
  if (last) nzBus.dispatchEvent(new CustomEvent('tasks:list', { detail: last }));
  const a = document.activeElement;
  if (!a || a === document.body) document.querySelector('#pl-task .tk-card[data-id="' + CSS.escape(id) + '"] .tk-more')?.focus();
}

// putsAwayNow reports whether the gateway puts session task t away as soon
// as the user marks it done or stops it (planner/reap, D137: their own mark
// waits only on what still runs): it is in the session list (live), no turn
// runs, nothing runs in the background and no question waits. Anything else
// holds it there, possibly for long, and its card stays.
function putsAwayNow(t) {
  if (t.kind !== 'session' || t.retired || t.reap || !t.live) return false;
  if (t.live.running || (t.live.background && t.live.background.count > 0)) return false;
  return t.state !== 'waiting' && t.health !== 'waiting';
}

// sidebarPutAway takes task t's session card off the sidebar when the
// change to state puts it away at once (holdPutAway, bounded), and ends that
// hold for a change back to in progress. It reports whether it held one.
function sidebarPutAway(t, state, node) {
  if (state === 'done' && putsAwayNow(t)) {
    holdPutAway(t.id, node);
    return true;
  }
  if (state === 'doing') releasePutAway(t.id, node, true);
  return false;
}

function setState(el, id, state) {
  if (!id || !state) return;
  // Back in progress, a put-away session is reopened (planner/reap Reopen).
  const patch = state === 'doing' ? { state, why: '', reap: undefined } : { state, why: '' };
  return post(el, plannerAPI(NZ_CONTRACT.API.tasks_state), { id, state }, '没有改成：', patch);
}

function repaintAll() {
  if (!last) return;
  for (const el of mounts) if (el.isConnected) paint(el, last);
}

// A health change (等你, 失败, 停滞) is no turn's edge: the header of a
// dispatched session reads it here too, the page not mounted (mounted, the
// page's read repaints it).
nzBus.addEventListener('inbox:count', () => {
  refreshTasks();
  if (!mounts.size && headerTaskKey()) ensureTasks(0);
});
nzBus.addEventListener('custody:changed', repaintAll);
// 观察 switched in a session's header (custody.js): 你开的 loses it at once,
// ahead of the gateway, and gains it from the list read once the gateway
// answered (a card needs what only the list says). The key stays out until
// that read is shown: one started before the answer still lists it.
nzBus.addEventListener('watch:changed', (e) => {
  const { key, watch, pending, failed } = e.detail || {};
  if (!key) return;
  if (pending) {
    if (watch) unwatched.delete(key);
    else unwatched.set(key, {});
    repaintAll();
    return;
  }
  const mark = unwatched.get(key);
  const settle = () => {
    if (!mark || unwatched.get(key) !== mark) return;
    unwatched.delete(key);
    repaintAll();
  };
  if (failed || !mounts.size) { settle(); return; }
  refreshTasks().finally(settle);
});

registerActions({
  'tasks-fold': (el) => {
    const key = el.dataset.key || '';
    if (!openFolds.delete(key)) openFolds.add(key);
    repaintAll();
  },
  'task-more': (el) => {
    const id = el.dataset.id || '';
    actsOpen = actsOpen === id ? '' : id;
    repaintAll();
    // Focus follows into the opened row, so the keyboard reaches it.
    if (actsOpen) document.querySelector('.tk-card.tk-acts-open[data-id="' + CSS.escape(actsOpen) + '"] .tk-act')?.focus();
  },
  // The chevron or 最新结论 expands the digest under the card, and looks at
  // its result; again folds it.
  'task-expand': (el) => {
    const id = el.dataset.id || '';
    if (!id) return;
    digestOpen = digestOpen === id ? '' : id;
    if (digestOpen) loadDigest(id);
    repaintAll();
    if (digestOpen) seenTask(id);
  },
  // "N 件新结果" goes to the next new result: the folds holding a card
  // with one open, and the page (planner_view.js, 'tasks:reveal') shows the
  // first — a line's session in the middle column, else a card here, 其他
  // opened around it.
  'tasks-show-new': () => {
    for (const t of byId.values()) {
      const f = t.new ? foldOf(t) : '';
      if (f) openFolds.add(f);
    }
    repaintAll();
    nzBus.dispatchEvent(new CustomEvent('tasks:reveal', { detail: { news: true } }));
  },
  // 全部已读 marks what the list shows new (a result since its last read
  // stays new).
  'tasks-seen-all': () => {
    const ids = newIds();
    if (ids.length) markSeen(ids);
  },
  'task-done': (el) => setState(el, el.dataset.id, 'done'),
  'task-doing': (el) => setState(el, el.dataset.id, 'doing'),
  'task-reopen': (el) => setState(el, el.dataset.id, 'doing'),
  'task-stop': (el) => el.dataset.id && post(el, plannerAPI(NZ_CONTRACT.API.tasks_stop), { id: el.dataset.id }, '没有停下：', { state: 'done', why: STOPPED_WHY }),
  // The Planner page opens on the session: planner_view.js shows the line
  // of work it is one of, else opens 其他 (and a phone's left block) around
  // its finding or its card ('tasks:reveal'), once the ledger just asked
  // for says which.
  'task-reveal': (el) => {
    const id = el.dataset.id || '';
    if (!id) return;
    if (shell.setActivityView) shell.setActivityView('planner');
    nzBus.dispatchEvent(new CustomEvent('tasks:reveal', { detail: { id } }));
  },
});
