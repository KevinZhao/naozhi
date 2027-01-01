// planner_view.js — the Planner page (docs/rfc/planner.md §10, §10.1, D77;
// §15.1 PR ⑥, §15.4 D85, §15.7; the left column §15.24 ③, D146). Left, in
// three parts: 要你处理 (the open inbox items of GET /api/inbox that wait on
// you to act, decisions and questions first and labelled, each closable;
// decision cards answer through /api/inbox/decide; a dispatched session
// waiting on your word with no answers to pick from takes it in a reply box
// on its card, sent to that session through POST /api/planner/fronts/send;
// below them, for a while, the questions that expired and why, §15.14 ④,
// but not one you settled yourself, which is cleared, D153),
// 进行中的事 (fronts.js: "Planner 总览" and a row per line of work, which
// scroll among themselves) and 其他, folded to one line that counts what it
// holds: the ledger's items under no line and the patrol's (fronts.js), the
// sessions on no line, the promises and what is done (tasks.js). The header's "⋯"
// menu holds the seldom used controls — browser notifications (only while
// the browser has not asked yet), the one pause of pushes and custody (D94:
// no push goes out and no session is replied for while it holds) and 停用
// Planner — and while paused the header says so, with 恢复. Middle, what the
// left column's 进行中的事 has chosen. "Planner 总览" is the planner:main event
// stream with the morning briefs of GET /api/planner/briefs placed in it by
// the time they were made (D91), its action blocks and the sessions and
// lines of work it names as cards (planner_cards.js); a line of work is its
// own conversation with its panel beside it (planner_thing.js); a session
// opens by itself over either (planner_chat.js, which also owns the one
// input box). Right: the workbench, on planner:main or the opened session
// (workbench_panes.js); it opens only from its button and leaves the left
// column as it is (D91) where the window has room for it. On a phone the left
// column is a block above the stream that, unfolded, takes the stream's place.
//
// The stream follows a WS subscription to planner:main; GET
// /api/sessions/events loads the first page, the older ones as the stream is
// scrolled to its top, and polls while the subscription is not live. What the gateway writes for the Planner (its receipts) is not
// shown, but for your answer to a question, which is your bubble; its
// "收到，正在看" to subscribers is the input box's note (D91). The turns
// you did not start fold into 动态 rows (planner_layers.js, D113) unless
// the "⋯" menu's 完整时间线 is on. The gateway's notes in the conversation (due reminders, dispatch
// outcomes) live in its in-memory history, which a restart drops: the first
// page merges in the journaled ones from GET /api/planner/notes by time.
//
// The Planner's own questions with answers stand at the conversation's end
// (#pl-cards), but for one about a line of work (D151), whose whole card the
// left column keeps and that line's conversation shows; the header pins
// "要你决定 N" to them (also over an opened
// session, and in the drawer, which holds the same end), and a desktop's
// left column keeps one line each that points there (UX review 9). A report
// line in the conversation (planner_cards.js) opens what it is about
// (openReport).
//
// The rail badge counts the inbox's `badge` (notify.js: what waits on you to
// act — questions, decisions and errors, §15.7 S1), the one count of what is
// yours to handle, and the left column's 要你处理 lists those items alone (D94:
// a notice goes to the morning brief). It is seeded from GET /api/inbox on every WS auth_ok and kept
// by inbox_count frames. The 会话 view's sidebar bar (side_wait.js) shows the
// badge's items and count: actionListHtml and fetchInbox, with 'inbox:items'
// on nzBus after the list changes.
//
// The middle column (#pl-center) is one component with two hosts: the page
// and the Planner drawer (planner_drawer.js, §15.3 ②), which gets the very
// nodes moved in. pl.host says which one runs it, so every id and handler
// here serves both; opening the page takes it back from the drawer. The
// drawer shows the Planner's own conversation only: a line of work chosen
// on the page stays the page's (pl.kept), with its panel.
// Layering: never import dashboard.js back; setActivityView is a shell slot.
import { NZ_CONTRACT } from './contract.js';
import { sessionList, ui } from './state.js';
import { esc, escAttr, fetchJSON, nzBus, registerActions, sessionFailureText, sessionTitleText, showToast } from './nz_util.js';
import { sid } from './session_ident.js';
import { eventHtml, leadingTimeDivider } from './event_render.js';
import { dedupEarlierPage, hasMoreHeader } from './event_stream.js';
import { renderMd, runPendingAsync } from './render_md.js';
import { inbox, isLit, light, notifySupported, onInboxCount, onNotify, revealFocus } from './notify.js';
import { allowNotifications, preparePush } from './push.js';
import { followWorkbenchSubject, noteWorkbenchEvent } from './workbench_panes.js';
import { decisionActsHtml, decorateEvents, noteWorkspaces, paintSessionCards, refreshHealth, tidyEmpty, unitName, webLinkHtml, workspaceName } from './planner_cards.js';
import { clearAck, clearPending, keepUnsent, mountComposer, noteAck, notePlannerStatus, openPlannerSession, showPlannerHome, showPlannerLeft } from './planner_chat.js';
import './planner_thing.js';
import { onSessionsApplied } from './session_list.js';
import { countHeadHtml, ensureTasks, mountTasks, newResultIds, newResults, refreshTasks, revealTask, taskCounts, taskOf } from './tasks.js';
import { frontCounts, frontsRead, frontsWritable, mountFronts, openThing, openThingRead, paintFronts, refreshFronts, revealFixer, shownThing, thingName, thingOf } from './fronts.js';
import { initPlannerResize } from './planner_resize.js';
import { custody, holdCustodyPaused, refreshCustody } from './custody.js';
import { workbench } from './workbench.js';
import { choosePlannerNode, eventsURL, hostName, hostOnline, hostRemote, isLocalNode, nodeAPI, notePlannerNodes, plannerAPI, plannerHost, plannerNodes, readLocalPlanner } from './planner_host.js';
import { WS_STATES, wsm } from './ws_manager.js';
import { unwatchSend, watchSend } from './late_failure.js';
import { shell } from './shell.js';
import { followPane, notePane, placedPane, settlePane } from './scroll_follow.js';
import { EARLIER_PAGE_LIMIT, EVENT_DIVIDER_GAP_MS, formatAbsTime, formatMonthDayTime, lastDividerTime, timeAgo, timeDividerHtml } from './utilities.js';
import { answerOf, endHtml, fullTimeline, layerStream, markerHtml, noteRunning, plannerHead, setFullTimeline } from './planner_layers.js';

const PLANNER_KEY = 'planner:main';
// BACK_KEY is the Planner's back session (D148): what the gateway and the
// sessions bring in runs there, out of this conversation. The header says
// how much of it is under way, and 后台动态 in the "⋯" menu opens its record.
const BACK_KEY = 'planner:bg';
// EVENTS_LIMIT is the first page of the conversation; later events come in
// by the subscription or the poll's `after` cursor.
const EVENTS_LIMIT = 200;
// POLL_MS: without a live subscription the stream is polled while the page
// is visible; every SLOW_TICKS-th tick also repaints the waiting times and
// the status, and retries a subscription that is not up.
const POLL_MS = 3000;
const SLOW_TICKS = 10;
// TASK_REFRESH_MS is how long after a Planner turn ends the tasks and the
// ledger are read again: the turn's blocks are run off the read loop.
const TASK_REFRESH_MS = 1500;

// KIND_LABEL labels a card by kind: the kinds that wait on you to act, the
// only ones listed. A notice is not labelled.
const KIND_LABEL = { decision: '待你决定', question: '提问', error: '失败' };
const KIND_ORDER = { decision: 0, question: 1, error: 2, notice: 3 };

const pl = {
  status: null, // GET /api/planner
  briefs: [], // the sent morning briefs, newest first, GET /api/planner/briefs
  // briefOpen is the fold the user chose per brief day: a first page
  // repaints the stream, and a brief folded stays folded.
  briefOpen: new Map(),
  open: [], // the open inbox items
  // openState is whether open is a list read from this Planner's node:
  // 'unread' (not yet), 'read', or 'failed' (offline, or the read failed).
  openState: 'unread',
  expired: [], // the questions closed without an answer lately (expiredHtml)
  notice: '', // the notice a push or link opened, shown in 要你处理 (waitListHtml)
  // otherOpen is whether 其他 is unfolded: kept here, so a repaint leaves
  // it; a reload starts folded again.
  otherOpen: false,
  // waitStale: 要你处理 was not repainted because a reply was being typed
  // in it; it is once the input lets go.
  waitStale: false,
  // kept is the line of work the page showed when it was left (and the
  // session of it), shown again when the page is back (the drawer shows the
  // Planner's own conversation meanwhile); null for none.
  kept: null,
  pausedUntil: 0,
  customPause: false,
  // lastTime is the newest logged event time taken; seenAtWM the uuids taken
  // at it (`after` and a re-subscribe both re-deliver that millisecond).
  lastTime: 0,
  seenAtWM: new Set(),
  // ack follows the "收到，正在看" by the input box (followAck), null when
  // none is shown.
  ack: null,
  // sub is the planner:main subscription: '' none, 'pending' sent,
  // 'suspended' acked without a process (no live events), 'live'.
  sub: '',
  // subNode is the node the subscription is on (plannerHost.node then).
  subNode: 'local',
  loading: false,
  gen: 0, // bumped by each first-page load
  timer: 0,
  ticks: 0,
  // seeding: onInboxCount runs from our own fetch, so its inbox:count must
  // not refetch.
  seeding: false,
  // host runs the conversation: 'page', 'drawer', or '' (not shown).
  host: '',
  // older is the cursor for the pages before the first (seedOlder); notes
  // the journaled notes the first page fetched, for the older pages too.
  older: { ms: 0, keys: [], more: false, loading: false },
  notes: [],
  // revealed is the day of the brief a push or link scrolled to: an older
  // page that moves it from the stream's top keeps it in view.
  revealed: '',
};

const $ = (id) => document.getElementById(id);

// ---- 要你处理 ----

// waitedText is how long a question or a decision has waited on you.
function waitedText(ms) {
  const m = Math.floor(ms / 60000);
  if (m < 1) return '不到 1 分钟';
  if (m < 60) return m + ' 分钟';
  const h = Math.floor(m / 60);
  if (h < 24) return h + ' 小时';
  return Math.floor(h / 24) + ' 天';
}

// itemWhy is a card's subtitle: the item's own why when it is a sentence,
// which says what to do besides the cause; else for a failed session the
// cause in words (its death reason, else its error class), which may know
// more than a why that is a bare label or empty.
function itemWhy(it, target) {
  const why = it.why || '';
  if (/[；。]/.test(why)) return why;
  return (it.kind === 'error' && target ? sessionFailureText(target.s) : '') || why;
}

// unitTarget is the listed session an item is about, or null: a local one,
// or a remote node's, whose unit is "<node>/<key>"; an item a node's inbox
// holds (it.node) is about that node's session.
function unitTarget(unit, from) {
  if (!unit) return null;
  if (!isLocalNode(from)) {
    const s = sessionList.sessionsData[sid(unit, from)];
    return s ? { key: unit, node: from, s, title: sessionTitleText(s) || unit, project: s.project || '' } : null;
  }
  let key = unit, node = 'local';
  let s = sessionList.sessionsData[sid(key, node)];
  const i = unit.indexOf('/');
  if (!s && i > 0) {
    node = unit.slice(0, i);
    key = unit.slice(i + 1);
    s = sessionList.sessionsData[sid(key, node)];
  }
  return s ? { key, node, s, title: sessionTitleText(s) || key, project: s.project || '' } : null;
}

// srcHtml is a source's words in an element of their own: a long name is cut
// short there, not 打开 after it (views.css).
const srcHtml = (...parts) => {
  const text = parts.filter(Boolean).map(esc).join(' · ');
  return text && '<span class="pl-card-src">' + text + '</span>';
};

// metaHtml is where an item comes from: its session's workspace and name
// (the name left out when the title says it) with 打开, else the workspace
// and name of a unit that is not listed, never its ID (D92); the Planner's
// own items need no source.
function metaHtml(it) {
  const title = it.title || '';
  const target = unitTarget(it.unit, it.node);
  if (target) {
    const name = title.includes(target.title) ? '' : target.title;
    return srcHtml(target.project, name) +
      ' <button type="button" class="pl-link" data-action="session-select" data-key="' + escAttr(target.key) + '" data-node="' + escAttr(target.node) + '">打开</button>';
  }
  if (!it.unit || it.unit === PLANNER_KEY) return '';
  const name = unitName(it.unit);
  return srcHtml(workspaceName(it.ws), title.includes(name) ? '' : name);
}

// timeHtml is how long a question or a decision has waited on you, or how
// long ago anything else came in.
function timeHtml(it, kind) {
  const created = Date.parse(it.created);
  if (isNaN(created)) return '';
  const waits = kind === 'decision' || kind === 'question';
  return '<span class="pl-wait" title="' + escAttr(formatAbsTime(created)) + '">' +
    esc(waits ? '等了 ' + waitedText(Date.now() - created) : timeAgo(created)) + '</span>';
}

// itemRef is an item's ID on the page: its own for this node's inbox,
// "<node>|<id>" for the Planner's node's (the two inboxes number apart);
// itemOf reads one back.
const itemRef = (it) => (isLocalNode(it.node) ? it.id : it.node + '|' + it.id);
function itemOf(ref) {
  const i = ref.indexOf('|');
  return i > 0 ? { node: ref.slice(0, i), id: ref.slice(i + 1) } : { node: 'local', id: ref };
}

// REPORT_SOURCE leads the source of the question a dispatched session's
// report opens when it needs your word (planner/action ReportSource): the
// one kind of item with no answers to pick from that a line you type
// answers.
const REPORT_SOURCE = 'report:';

// replies are the answers typed into such cards and sent, by the card's
// ref: {text, title, at}. The gateway closes the question once that session
// ends a turn after your message; until then the card says what you
// replied. One the session asked again since (retitled, or reported that it
// needs you after the reply went) takes a reply again. replyDrafts is what
// is typed and not sent, kept through a repaint.
const replies = new Map();
const replyDrafts = new Map();

// repliable reports whether card it takes a typed reply: a dispatched
// session's question to you, where the gateway of the Planner shown takes a
// message to a line's session from this page (the ledger's `writable`; a
// node of an older version says no).
function repliable(it) {
  return it.kind === 'question' && !it.decision && !!it.unit &&
    String(it.source || '').startsWith(REPORT_SOURCE) && frontsWritable();
}

// repliedTo is the reply sent to card it that still answers it, or null.
function repliedTo(it) {
  const ref = itemRef(it);
  const m = replies.get(ref);
  if (!m) return null;
  const r = taskOf(it.unit)?.report;
  if (m.title !== (it.title || '') || (r && r.state === 'need_user' && Date.parse(r.at) > m.at)) {
    replies.delete(ref);
    return null;
  }
  return m;
}

// replyHtml is the card's reply box, or what was replied through it.
function replyHtml(it, ref) {
  const m = repliedTo(it);
  if (m) return '<div class="pl-replied" title="' + escAttr(m.text) + '"><b>已回复</b>' + esc(m.text) + '</div>';
  return '<form class="pl-reply" data-id="' + escAttr(ref) + '">' +
    '<input type="text" maxlength="2000" autocomplete="off" placeholder="回复它，回车发送" aria-label="' + escAttr('回复「' + (it.title || '') + '」') + '">' +
    '<button type="submit" class="pl-btn pri" aria-label="发送回复">发送</button></form>';
}

// ASK_FRONT leads the source of the Planner's question about a line of work
// (planner/front AskSource, §15.24 D151): the rest is the line's id. Such a
// question is one a line a day, what the Planner would pick its first
// answer; its card names the line and stands in the line's conversation too
// (planner_thing.js), not at the end of the Planner's own.
const ASK_FRONT = 'ask:front:';

// askLine is the line of work question it is about, '' for any other item.
// The items listed and the ledger read are the same node's, the Planner's.
function askLine(it) {
  const src = String(it.source || '');
  return src.startsWith(ASK_FRONT) ? src.slice(ASK_FRONT.length) : '';
}

// lineOf is the line of work item it is about: the one the Planner asked
// about, else the one its session is one of; '' for none (the Planner's own
// question about no line, another node's, a session of no line).
const lineOf = (it) => askLine(it) || (it.unit && it.unit !== PLANNER_KEY && (it.node || 'local') === plannerHost.node ? thingOf(it.unit) : '');

// titleHtml is a card's title. In the left column (page) the title of a
// card about a session opens it in the middle column: the line of work it
// is one of, else the session itself; the title of the Planner's question
// about a line opens that line, while the ledger lists it.
function titleHtml(it, page) {
  const title = esc(it.title || '');
  const key = page && it.unit && it.unit !== PLANNER_KEY && (it.node || 'local') === plannerHost.node ? it.unit : '';
  const about = page ? askLine(it) : '';
  const line = key ? lineOf(it) : thingName(about) ? about : '';
  if (line) return '<button type="button" class="pl-link pl-card-title" data-action="thing-open" data-id="' + escAttr(line) + '" data-key="' + escAttr(key) + '" title="在中栏打开这件事">' + title + '</button>';
  if (key && taskOf(key)) return '<button type="button" class="pl-link pl-card-title" data-action="planner-open-session" data-key="' + escAttr(key) + '" title="在中栏打开这个会话">' + title + '</button>';
  return '<div class="pl-card-title">' + title + '</div>';
}

// itemHtml is an item's card. opts.page is the left column's own card: its
// title opens what it is about and it takes a reply; the 会话 sidebar's bar
// and the conversation's end list the same cards without either. opts.ref
// (the left column, for the Planner's own question the conversation's end
// repeats, UX review 9) adds the one line that points there, which a
// desktop shows in place of the card's body; a phone keeps the whole card,
// its left block covering the conversation.
function itemHtml(it, opts = {}) {
  const kind = KIND_LABEL[it.kind] ? it.kind : 'notice';
  const id = itemRef(it);
  const body = cardBodyHtml(it, kind, id, !!opts.page);
  return '<div class="pl-card pl-k-' + kind + (opts.ref ? ' pl-card-mine' : '') + (isLit(id) ? ' inbox-lit' : '') + '" role="listitem" data-id="' + escAttr(id) + '">' +
    (opts.ref ? '<div class="pl-card-ref"><span class="pl-card-ref-t" title="' + escAttr(it.title || '') + '">' + esc(it.title || '') + '</span>' +
      '<button type="button" class="pl-link" data-action="planner-jump-ask" data-id="' + escAttr(id) + '">在对话底部回答 ↓</button></div>' +
      '<div class="pl-card-full">' + body + '</div>' : body) +
    '</div>';
}

// cardBodyHtml is a card's content: its kind and age, title, reason, source
// and answers, or the reply box of one that takes a typed reply. In the left
// column (page) a card about a line of work (a session of it, or the
// Planner's question about it) names the line
// beside its kind, and one that takes a reply leaves out the reason: that a
// dispatched session waits on your word is what the box under it says.
function cardBodyHtml(it, kind, ref, page) {
  const meta = metaHtml(it);
  const link = webLinkHtml(it.link);
  const acts = decisionActsHtml(Object.assign({}, it, { id: ref }));
  const takes = page && repliable(it);
  const why = takes ? '' : itemWhy(it, unitTarget(it.unit, it.node));
  const of = page && KIND_LABEL[kind] ? thingName(lineOf(it)) : '';
  return '<div class="pl-card-top">' +
      (KIND_LABEL[kind] ? '<span class="pl-kind">' + esc(KIND_LABEL[kind]) + '</span>' : '') +
      (of ? '<span class="pl-kind-of" title="' + escAttr('这件事：' + of) + '">' + esc(of) + '</span>' : '') +
      timeHtml(it, kind) +
      '<button type="button" class="pl-close btn-close" data-action="planner-inbox-close" data-id="' + escAttr(ref) + '" title="关闭" aria-label="关闭这一条">&times;</button>' +
    '</div>' +
    titleHtml(it, page) +
    (why ? '<div class="pl-card-why" title="' + escAttr(why) + '">' + esc(why) + '</div>' : '') +
    (meta || link ? '<div class="pl-card-meta">' + [meta, link].filter(Boolean).join(' · ') + '</div>' : '') +
    acts + (takes ? replyHtml(it, ref) : '');
}

// sortedOpen orders the open items: decisions first, then questions,
// errors and notices, the oldest first within a kind.
function sortedOpen() {
  return pl.open.slice().sort((a, b) =>
    ((KIND_ORDER[a.kind] ?? 3) - (KIND_ORDER[b.kind] ?? 3)) || (Date.parse(a.created) - Date.parse(b.created)));
}

// actionItems are the open items that wait on you to act (KIND_LABEL's
// kinds: questions — custody's stops among them —, decisions and errors), the
// badge's count. A notice is the morning brief's (D94): no list holds it.
const actionItems = () => sortedOpen().filter((it) => KIND_LABEL[it.kind]);

// waitListHtml is the left column's 要你处理: the cards actionListHtml
// lists, and the notice a push or link opened (inbox.focus), which no list
// holds otherwise: it stays at the end, uncounted, until it closes. With
// none it is one faint line.
function waitListHtml() {
  if (inbox.focus && pl.open.some((it) => itemRef(it) === inbox.focus && !KIND_LABEL[it.kind])) pl.notice = inbox.focus;
  const notice = pl.notice ? pl.open.find((it) => itemRef(it) === pl.notice) : null;
  if (!notice) pl.notice = '';
  const html = actionItems().map((it) => itemHtml(it, { page: true, ref: isPlannerAsk(it) })).join('') + (notice ? itemHtml(notice, { page: true }) : '');
  // Not readable (the node offline, or the read failed) is not "none".
  const none = { read: '没有要你处理的', failed: '连上后显示' }[pl.openState];
  return (html || (none ? '<div class="pl-none">' + none + '</div>' : '')) + pl.expired.map(expiredHtml).join('');
}

// EXPIRED_MS is how long a question that closed without an answer stays in
// 要你处理 as a card saying why (§15.14 ④: you handled it in the session, or
// its task is done), so an answer meant for it finds where it went. It
// counts nowhere and has nothing to press but its session.
const EXPIRED_MS = 12 * 3600 * 1000;

// expiredOf picks those questions from GET /api/inbox's closed items, each
// with its node. Not one the gateway closed quietly (notify Settle, D153):
// a line's question you settled yourself — you said what you wanted in its
// conversation, or ended the line — or that a new one took the place of.
// There is nothing to tell you of it; the line's conversation and its 活动
// keep what was asked and why it closed.
function expiredOf(closed) {
  const now = Date.now();
  return closed.filter((it) => it.kind === 'question' && it.closed_why && !it.quiet &&
    now - (Date.parse(it.closed_at) || 0) < EXPIRED_MS);
}

function expiredHtml(it) {
  const target = unitTarget(it.task, it.node);
  const closed = Date.parse(it.closed_at);
  const open = target ? '<div class="pl-card-meta"><button type="button" class="pl-link" data-action="session-select" data-key="' + escAttr(target.key) + '" data-node="' + escAttr(target.node) + '">打开会话</button></div>' : '';
  const of = thingName(askLine(it));
  return '<div class="pl-card pl-k-question pl-card-expired" role="listitem" data-id="' + escAttr(itemRef(it)) + '">' +
    '<div class="pl-card-top"><span class="pl-kind">提问 · 已过期</span>' +
      (of ? '<span class="pl-kind-of" title="' + escAttr('这件事：' + of) + '">' + esc(of) + '</span>' : '') +
      (isNaN(closed) ? '' : '<span class="pl-wait" title="' + escAttr(formatAbsTime(closed)) + '">' + esc(timeAgo(closed)) + '</span>') + '</div>' +
    '<div class="pl-card-title">' + esc(it.title || '') + '</div>' +
    '<div class="pl-card-why">' + esc(it.closed_why) + '，不用再回答</div>' + open +
    '</div>';
}

// isPlannerAsk is a question of the Planner shown with its answers, which the
// conversation's end lists (paintInlineCards) where it was asked. One about
// a line of work is not among them: it stands in that line's conversation,
// and the left column keeps its whole card.
const isPlannerAsk = (it) => it.unit === PLANNER_KEY && (it.node || 'local') === plannerHost.node && !!it.decision && !askLine(it);

// waitingItems are the items that wait on you to act, as the Home's summary
// (home_attn.js) lists them: the left column's order, each with its ref on
// the page and the listed session it is about (key '' for none, the
// Planner's own among them).
export function waitingItems() {
  return actionItems().map((it) => {
    const t = unitTarget(it.unit, it.node);
    return { ref: itemRef(it), id: it.id, kind: it.kind, label: KIND_LABEL[it.kind], title: it.title || '', created: it.created,
      key: t && t.key !== PLANNER_KEY ? t.key : '', node: t ? t.node : '' };
  });
}

// actionListHtml is the cards of the items that wait on you to act, for the
// 会话 sidebar's bar: the first max of them, and their count n.
export function actionListHtml(max = Infinity) {
  const items = actionItems();
  return { html: items.slice(0, max).map((it) => itemHtml(it)).join(''), n: items.length };
}

// paintLeftToggle writes the phone's folded left block: 要你处理 N · 事 M,
// the badge's count and the lines of work in progress, of the node whose
// Planner the page shows. Known to hold nothing at all (no item by the
// badge, no line, no task, done ones neither, nothing the ledger lists
// under no line, no expired question saying why) the block takes no row:
// pl-left-none hides it on a phone while it is folded. Until all of it is
// known it stays, so the conversation does not move under a row coming
// back.
function paintLeftToggle() {
  const el = $('pl-left-toggle')?.querySelector('span');
  if (!el) return;
  const n = actionItems().length;
  const f = frontCounts();
  const t = taskCounts();
  // A count not read yet (or not readable) is left out rather than said as 0.
  const text = (pl.openState === 'read' ? '要你处理 ' + n : '要你处理') + ' · ' + (f.known ? '事 ' + f.things : '事');
  if (el.textContent !== text) el.textContent = text;
  const none = !n && inbox.badge === 0 && !pl.expired.length && t.known && !t.all && f.known && !f.things && !f.patrol && !f.loose;
  $('planner-main')?.classList.toggle('pl-left-none', none);
}

// noteItems tells the page the list changed: `open` the refs of the items
// listed (one taken off ahead of the gateway is not among them), `asked`
// the lines of work the Planner has a question open about — a line's row
// says 等你 (fronts.js), and the question's card in the line's conversation
// answers while the list holds it (planner_thing.js).
function noteItems() {
  nzBus.dispatchEvent(new CustomEvent('inbox:items', { detail: {
    open: pl.open.map(itemRef),
    asked: [...new Set(pl.open.map(askLine).filter(Boolean))],
  } }));
}

// paintWaitHead writes 要你处理's heading with the count the badge gives.
function paintWaitHead() {
  const el = $('pl-wait-h');
  if (!el) return;
  const html = countHeadHtml('要你处理', actionItems().length);
  if (el.innerHTML !== html) el.innerHTML = html;
}

// replyInput is the reply input holding the focus in 要你处理, or null.
function replyInput() {
  const a = document.activeElement;
  return a && a.matches?.('#pl-wait .pl-reply input') ? a : null;
}

// heldFocus is where the focus is in 要你处理, null when it is elsewhere:
// its card, by ref and by place, and what in it holds it.
function heldFocus(box) {
  const a = box.contains(document.activeElement) ? document.activeElement : null;
  const card = a?.closest('.pl-card');
  if (!card) return null;
  const { action, act } = a.dataset;
  return {
    ref: card.dataset.id, at: [...box.querySelectorAll('.pl-card')].indexOf(card),
    // A card has one each of what carries no action: the reply's input and
    // its 发送, 打开原文, "⋯".
    sel: a === card ? '' : a.localName + (action ? '[data-action="' + CSS.escape(action) + '"]' : ':not([data-action])') + (act ? '[data-act="' + CSS.escape(act) + '"]' : ''),
  };
}

// refocus puts the focus back after a repaint: on the same button, else on
// its card, or the card now in the place of one handled. The card itself and
// not its ×: a held Enter would close one item after another.
function refocus(box, was) {
  const cards = [...box.querySelectorAll('.pl-card')];
  const same = cards.find((c) => c.dataset.id === was.ref);
  const btn = same && was.sel ? same.querySelector(was.sel) : null;
  btn?.focus({ preventScroll: true });
  if (btn && document.activeElement === btn) return;
  const card = same || cards[Math.min(was.at, cards.length - 1)];
  if (!card) return;
  card.tabIndex = -1;
  card.focus({ preventScroll: true });
}

// paintWaiting repaints 要你处理 and what counts it. While a reply is being
// typed in one of its cards the cards wait (a repaint would end an IME
// composition under the caret) until the input lets go; force repaints all
// the same, for the reply itself going out.
function paintWaiting(force) {
  const box = $('pl-wait');
  if (!box) return;
  if (!force && replyInput()) pl.waitStale = true;
  else {
    pl.waitStale = false;
    const refs = new Set(pl.open.map(itemRef));
    for (const ref of replies.keys()) if (!refs.has(ref)) replies.delete(ref);
    for (const ref of replyDrafts.keys()) if (!refs.has(ref)) replyDrafts.delete(ref);
    // Only what changed is painted: the lists that feed it are read every
    // few seconds, and a card's "⋯" opened must not fold under the pointer.
    const html = waitListHtml();
    if (box._plHtml !== html) {
      const held = heldFocus(box);
      box._plHtml = html;
      box.innerHTML = html;
      for (const f of box.querySelectorAll('.pl-reply')) {
        const text = replyDrafts.get(f.dataset.id);
        if (text) f.querySelector('input').value = text;
      }
      if (held) refocus(box, held);
    }
  }
  paintInlineCards(sortedOpen());
  paintWaitHead();
  paintLeftToggle();
  revealWaiting();
}

// sendReply sends what was typed in a card's reply box to the session that
// asked (POST /api/planner/fronts/send by key: reopened first when it was
// put away), the card saying 已回复 at once. A refusal puts the words back
// in the box and says why.
async function sendReply(form) {
  const ref = form.dataset.id || '';
  const input = form.querySelector('input');
  const text = input.value.trim();
  const it = pl.open.find((x) => itemRef(x) === ref);
  if (!text || replies.has(ref)) return;
  // Closed while it was being typed (the card stays under a focused input):
  // the words are kept, and said not to have gone.
  if (!it) {
    showToast('这个提问已经关了，没有发出', 'warning');
    return;
  }
  const mark = { text, title: it.title || '', at: Date.now() };
  const node = plannerHost.node;
  // back puts the words back in the card's box; false once the card is gone.
  const back = () => {
    if (replies.get(ref) !== mark) return false;
    replies.delete(ref);
    if (!replyDrafts.has(ref)) replyDrafts.set(ref, text);
    paintWaiting(true);
    return true;
  };
  const body = { key: it.unit, text };
  // Another node's gateway says in its answer whether the session started,
  // and one of an older version takes no send_id.
  if (isLocalNode(node)) {
    body.send_id = watchSend((why) => {
      const inCard = back();
      if (!inCard) keepUnsent(node, it.unit, text);
      showToast(inCard ? '没有发出：' + why : '这条回复没有处理完：' + why + '；原话放回了这个会话的输入框，请先看对话再发', 'error', 8000);
    });
  }
  replies.set(ref, mark);
  replyDrafts.delete(ref);
  paintWaiting(true);
  try {
    // Reopening a session put away waits its turn at the gateway: well past
    // fetchJSON's default.
    await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_fronts_send), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 60000,
    });
  } catch (e) {
    unwatchSend(body.send_id);
    if (back()) {
      $('pl-wait')?.querySelector('.pl-reply[data-id="' + CSS.escape(ref) + '"] input')?.focus();
    }
    showToast('没有发出：' + errorText(e), 'error');
    return;
  }
  // The session takes a turn on it: its line's word and its card follow.
  refreshTasks();
}

// errorText is why a request was refused, as its handler said it, else the
// failure as fetchJSON words it.
function errorText(e) {
  const m = /^HTTP \d+: ([\s\S]*)$/.exec((e && e.message) || '');
  try { const j = m && JSON.parse(m[1]); if (j && j.error) return j.error; } catch { /* not JSON */ }
  return (e && e.message) || '';
}

// ---- 其他 ----

// paintOther writes the folded line of 其他 — what it holds, each with its
// count, and the dot of a new result inside — and shows its body as the
// user last left it. With nothing in it the part takes no room.
function paintOther() {
  const sec = $('pl-other')?.closest('.pl-group');
  const btn = $('pl-other-toggle');
  const sum = $('pl-other-sum');
  if (!sec || !btn || !sum) return;
  const f = frontCounts();
  const t = taskCounts();
  const parts = [['巡查', f.patrol], ['未归', f.loose], ['会话', t.sess], ['待办', t.promise], ['已完成', t.done]]
    .filter((p) => p[1] > 0).map((p) => p[0] + ' ' + p[1]);
  // No list of the tasks could be read: said, not left out as none.
  if (t.failed) parts.push('任务没读到');
  const html = esc(parts.join(' · ')) + (t.news || f.news ? '<span class="tk-new" role="img" aria-label="里面有新结果" title="里面有新结果"></span>' : '');
  if (sum.innerHTML !== html) sum.innerHTML = html;
  sec.hidden = !parts.length;
  const open = pl.otherOpen && parts.length > 0;
  btn.setAttribute('aria-expanded', open ? 'true' : 'false');
  $('pl-other').hidden = !open;
  sec.classList.toggle('pl-other-open', open);
}

// openOther unfolds 其他, for a card inside it about to be shown.
function openOther() {
  if (pl.otherOpen) return;
  pl.otherOpen = true;
  paintOther();
}

// revealWaiting brings the focused item into view (notify.js), unfolding
// the phone's left block when it is folded. The Planner's own question,
// one line in a desktop's left column (UX review 9), is brought into view
// where it is answered, at the conversation's end.
function revealWaiting() {
  const card = inbox.focus && ui.activeView === 'planner' ? $('pl-wait')?.querySelector('.pl-card[data-id="' + CSS.escape(inbox.focus) + '"]') : null;
  if (!card) return;
  if (card.querySelector('.pl-card-ref')?.getClientRects().length) {
    const id = inbox.focus;
    inbox.focus = '';
    jumpToAsk(id);
    return;
  }
  showPlannerLeft(true);
  revealFocus($('pl-wait'));
}

// paintInlineCards repeats the Planner's open questions with options at the
// end of the conversation, where they were asked; the left column points
// there (a phone's keeps the whole card), and either answers. The header's
// pin counts them.
function paintInlineCards(items) {
  const box = $('pl-cards');
  if (!box) return;
  const mine = items.filter(isPlannerAsk);
  const html = mine.length ? '<div class="pl-cards-h">待你回答 · ' + mine.length + '</div>' + mine.map((it) => itemHtml(it)).join('') : '';
  if (box.innerHTML !== html) {
    // An answer jumped to (jumpToAsk) keeps the focus across the repaint.
    const f = box.contains(document.activeElement) ? document.activeElement : null;
    const was = f && f.dataset.id ? '[data-id="' + CSS.escape(f.dataset.id) + '"][data-act="' + CSS.escape(f.dataset.act || '') + '"]' : '';
    box.innerHTML = html;
    if (was) box.querySelector(was)?.focus({ preventScroll: true });
  }
  box.hidden = !html;
  paintPin(mine.length);
}

// paintPin writes "要你决定 N" in the conversation's header and the opened
// session's (§15.12 ⑤, D103), N the questions at the Planner's
// conversation's end: not red (the badge is the one red count, D91), none
// with none. A line of work's header has none: beside the line's name the
// count would read as the line's, and the questions are the Planner's. A
// phone's header with the machine switch or N 件新结果 says "决定 N"
// (responsive.css).
function paintPin(n) {
  const html = '<span class="pl-pin-k">要你</span>决定 ' + n;
  for (const el of document.querySelectorAll('.pl-pin')) {
    if (el.innerHTML !== html) el.innerHTML = html;
    el.hidden = !n;
    el.title = '要你决定 ' + n + ' 件：跳到对话底部的提问';
  }
}

// jumpToAsk brings the questions at the Planner's conversation's end into
// view and lights them (one, given its ref): from the header of an opened
// session or a card of the left column back to that conversation, from a
// phone's unfolded left block onto it.
//
// The focus goes to the question's first answer (the first question's for
// the pin): the button pressed scrolled away, and Tab from it would cross
// the whole left column and the conversation to get there.
function jumpToAsk(ref) {
  showPlannerHome();
  showPlannerLeft(false);
  const box = $('pl-cards');
  if (!box || box.hidden) return;
  const sel = ref ? '#pl-cards .pl-card[data-id="' + CSS.escape(ref) + '"]' : '#pl-cards';
  const el = document.querySelector(sel) || box;
  el.scrollIntoView({ block: 'nearest' });
  light(el, sel, ref || '');
  el.querySelector('.pl-card-acts button')?.focus({ preventScroll: true });
}

// showSession shows session key where the left column has it: the line of
// work it is one of opens in the middle column, its conversation brought to
// that session; else 其他 opens (on a phone the left block too) around the
// finding it was dispatched to fix, or its card, which expand opens on its
// digest.
function showSession(key, expand) {
  const line = thingOf(key);
  if (line) {
    openThing(line, key);
    return;
  }
  openOther();
  showPlannerLeft(true);
  if (!revealFixer(key)) revealTask(key, { expand });
}

// openReport opens what a report line is about: the line of work its
// session is one of, in the middle column; else the session's card under
// 其他, expanded on its digest and lit (on a phone in the unfolded left
// block); a session no list holds (put away) opens in the middle column
// instead. From the drawer each goes to the page first: the drawer has no
// left column, and no middle column for a session (the composer would send
// to it there).
async function openReport(key) {
  if (!key) return;
  // The drawer may show the conversation with the tasks never read.
  if (!taskOf(key)) await ensureTasks();
  if (pl.host !== 'page') shell.setActivityView('planner');
  // The page just opened is still reading the ledger: which line the
  // session is of is known once it has.
  await frontsRead();
  if (ui.activeView !== 'planner') return;
  if (!thingOf(key) && !taskOf(key)) {
    openPlannerSession(key);
    return;
  }
  showSession(key, true);
}

// fetchInbox lists the inbox of the node the Planner shown runs on: each
// node's Planner has its own 要你处理 (remote-planner.md §2), so another node's
// never mixes in. Items carry their node; a node offline keeps what it
// listed last.
export async function fetchInbox() {
  const host = plannerHost.node;
  const seq = ++inboxSeq;
  const local = isLocalNode(host);
  // What it listed last stays; never listed, 要你处理 says it could not read.
  const failed = () => {
    if (host !== plannerHost.node || pl.openState === 'read') return;
    pl.openState = 'failed';
    if (pl.host) { paintWaiting(); paintTools(); }
  };
  if (!local && !hostOnline()) { failed(); return; }
  let res;
  try {
    res = await fetchJSON(plannerAPI(NZ_CONTRACT.API.inbox), { cond: true, timeoutMs: 8000 });
  } catch { failed(); return; }
  // An answer older than one shown already says less than it.
  if (host !== plannerHost.node || seq < inboxShown) return;
  inboxShown = seq;
  for (const [ref, mark] of gone) if (seq > mark.upTo) gone.delete(ref);
  if (pauseHold && seq > pauseHold.upTo) pauseHold = null;
  const listed = ((res && Array.isArray(res.open)) ? res.open : []).map((it) => Object.assign({}, it, { node: host }));
  // What this tab closed or answered stays off, uncounted, until the list
  // says so itself.
  const held = listed.filter((it) => gone.has(itemRef(it)));
  pl.open = listed.filter((it) => !gone.has(itemRef(it)));
  pl.openState = 'read';
  pl.expired = expiredOf(((res && Array.isArray(res.closed)) ? res.closed : []).map((it) => Object.assign({}, it, { node: host })));
  // Without a socket this node's notify frames do not come either: its new
  // items are told from the list too. With one, the list only marks them seen.
  if (!local || !wsm.isConnected()) notifyNewRemote(host, pl.open);
  else remoteSeen = new Set(pl.open.map(itemRef));
  pl.pausedUntil = pauseHold ? pauseHold.until : res && res.paused_until ? Date.parse(res.paused_until) || 0 : 0;
  if (res && res.counts) {
    const counts = held.length ? {
      open: Math.max(0, (Number(res.counts.open) || 0) - held.length),
      badge: Math.max(0, (Number(res.counts.badge) || 0) - held.filter((it) => KIND_LABEL[it.kind]).length),
    } : res.counts;
    pl.seeding = true;
    try { onInboxCount(local ? counts : null, local ? null : counts); } finally { pl.seeding = false; }
  }
  if (pl.host) { paintWaiting(); paintTools(); }
  noteItems();
}

// inboxSeq numbers the reads of GET /api/inbox, inboxShown is the latest
// one shown.
let inboxSeq = 0;
let inboxShown = 0;
// gone is the items this tab took off 要你处理 ahead of the gateway (closed, or
// answered), by ref: {it, upTo}. While the request is out (upTo Infinity),
// and for a read started before it answered (seq ≤ upTo), a list still
// holding the item must not put it back.
const gone = new Map();
// pauseHold is the pause this tab set ahead of the gateway, {until, upTo}
// (until 0: resumed), held against the reads of the list as gone is.
let pauseHold = null;

// countBy moves the badge's counts by d for item it, as the gateway's will
// once it closed (or reopened) it; inbox:count is ours then, no refetch.
function countBy(it, d) {
  if (inbox.open === null) return;
  const c = { open: Math.max(0, inbox.open + d), badge: Math.max(0, (inbox.badge || 0) + (KIND_LABEL[it.kind] ? d : 0)) };
  pl.seeding = true;
  try { if (hostRemote()) onInboxCount(null, c); else onInboxCount(c); } finally { pl.seeding = false; }
}

// takeOff takes item ref off 要你处理 at once, with what counts it, ahead of
// the request that closes it. done() once the gateway closed it; back() when
// it did not: the item is listed again as it was. Either reads the list
// again.
function takeOff(ref) {
  const host = plannerHost.node;
  const it = pl.open.find((x) => itemRef(x) === ref);
  // A notice shows only as pl.notice, which painting without its item
  // clears and nothing sets again (the push's focus is spent): back() must
  // set it again for the card to come back.
  const notice = pl.notice === ref;
  const mark = { it, upTo: Infinity };
  gone.set(ref, mark);
  if (it) {
    pl.open = pl.open.filter((x) => x !== it);
    countBy(it, -1);
  }
  paintWaiting();
  noteItems();
  return {
    done() {
      if (gone.get(ref) === mark) mark.upTo = inboxSeq;
      fetchInbox();
    },
    back() {
      if (gone.get(ref) === mark) gone.delete(ref);
      if (it && host === plannerHost.node && !pl.open.some((x) => itemRef(x) === ref)) {
        pl.open = pl.open.concat(it);
        if (notice) pl.notice = ref;
        countBy(it, 1);
        paintWaiting();
        noteItems();
      }
      fetchInbox();
    },
  };
}

// remoteSeen is the Planner's node's open items already seen (by ref): this
// node pushes no frame for that node's items (nor, without its socket, for
// its own), so a new one that waits on you is notified from here (notify.js
// onNotify, in the background only). null until the first list, which
// notifies nothing.
let remoteSeen = null;
function notifyNewRemote(node, items) {
  const refs = new Set(items.map(itemRef));
  if (remoteSeen) {
    for (const it of items) {
      if (!remoteSeen.has(itemRef(it)) && KIND_LABEL[it.kind]) {
        onNotify({ title: it.title || '通知', body: it.why || '', id: itemRef(it), key: it.unit || '', node });
      }
    }
  }
  remoteSeen = refs;
}

// REMOTE_INBOX_MS: with the Planner on another node, or this page without
// its socket (HTTP fallback), the inbox is polled, for the badge and the
// notifications no frame carries then.
const REMOTE_INBOX_MS = 15000;

// ---- the Planner's node ----

// paintHost names the node the Planner runs on in the header, a switch
// when more than one runs one (remote-planner.md §2, §5): each node's Planner
// manages that node only, and the switch picks which one this page works.
function paintHost() {
  const el = $('pl-host');
  if (!el) return;
  const nodes = plannerNodes();
  let html = '';
  if (nodes.length > 1) {
    html = '<select class="pl-host-pick" data-action-change="planner-host" aria-label="看哪台机器的 Planner">' +
      nodes.map((n) => '<option value="' + escAttr(n) + '"' + (n === plannerHost.node ? ' selected' : '') + '>' +
        esc(n === 'local' ? '本机' + (sessionList.nodesData.local?.display_name && sessionList.nodesData.local.display_name !== 'Local' ? ' · ' + sessionList.nodesData.local.display_name : '') : (sessionList.nodesData[n]?.display_name || n)) + '</option>').join('') + '</select>';
  } else if (hostRemote()) {
    html = '<span class="pl-host-name" title="Planner 运行在这台机器上">' + esc(hostName()) + '</span>';
  }
  if (el.innerHTML !== html) el.innerHTML = html;
  el.hidden = !html;
}

// hostWasOnline is the Planner's node's link as last painted: coming back
// re-reads what the page shows.
let hostWasOnline = true;

// onHostChanged re-runs what the page shows for the Planner now shown.
function onHostChanged() {
  pl.status = null;
  noteRunning(null);
  pl.briefs = [];
  pl.notes = [];
  pl.open = [];
  pl.openState = 'unread';
  // What was held was the last node's.
  gone.clear();
  pauseHold = null;
  // What was replied was replied on the last node.
  replies.clear();
  replyDrafts.clear();
  remoteSeen = null;
  hostWasOnline = hostOnline();
  paintHost();
  const center = $('pl-center');
  if (pl.host && center?.parentElement) hostConversation(pl.host, center.parentElement);
  else fetchInbox();
  if (pl.host === 'page') { refreshTasks(); refreshFronts(); }
  refreshCustody();
}

// onHostBack reads anew what the page shows once its node answers again.
// Nothing shown is dropped for it, nor what is typed: the line of work or
// the session open reads on by its own poll.
function onHostBack() {
  fetchStatus();
  fetchInbox();
  refreshCustody();
  if (!pl.host) return;
  fetchBriefs();
  refreshHealth($('pl-center'), true);
  if (pl.host === 'page') { refreshTasks(); refreshFronts(); }
  // The subscription went with the link, not always with a frame saying so.
  // A first page that never came is read as one.
  pl.sub = '';
  loadEvents(!pl.lastTime).then(() => { if (pl.host && !pl.sub) subscribe(); });
}

// ---- controls ----

// notifyToolHtml is 允许浏览器通知 while the browser has not asked yet; once
// allowed or refused there is nothing to do here.
function notifyToolHtml() {
  if (!notifySupported() || Notification.permission !== 'default') return '';
  preparePush();
  return '<div class="pl-tool"><button type="button" class="pl-btn" data-action="planner-notify-perm">允许浏览器通知</button></div>';
}

// pausedAt is the pause's end as HH:mm, with the date (M/D) when not today.
function pausedAt() {
  const at = formatMonthDayTime(pl.pausedUntil);
  return new Date(pl.pausedUntil).toDateString() === new Date().toDateString() ? at.slice(at.indexOf(' ') + 1) : at;
}

// pauseToolHtml is the one pause (D94): pushes and custody together, for
// a while or until resumed.
function pauseToolHtml() {
  if (paused()) {
    return '<button type="button" class="pl-btn" data-action="planner-pause-resume">恢复</button>';
  }
  if (pl.customPause) {
    return '<label class="pl-pause-custom"><input type="number" id="pl-pause-hours" min="1" max="168" value="3" aria-label="暂停小时数"> 小时</label>' +
      '<button type="button" class="pl-btn pri" data-action="planner-pause-custom-ok">暂停</button>' +
      '<button type="button" class="pl-btn" data-action="planner-pause-custom-cancel">取消</button>';
  }
  return '<button type="button" class="pl-btn" data-action="planner-pause" data-for="1h">1 小时</button>' +
    '<button type="button" class="pl-btn" data-action="planner-pause" data-for="today">今天</button>' +
    '<button type="button" class="pl-btn" data-action="planner-pause-custom">自定义</button>';
}

// paused reports whether pushes and custody are paused: PUT /api/inbox/pause
// pauses both; a custody pause from before they were one also counts.
const paused = () => pl.pausedUntil > Date.now() || (custody.paused && !!pl.status?.enabled);

function stopToolHtml() {
  const s = pl.status;
  const on = !!(s && s.enabled);
  return '<label class="pl-switch' + (on ? '' : ' off') + '"' + (on ? '' : ' title="planner.enabled 未开启"') + '>' +
    '<input type="checkbox" id="pl-stop" data-action-change="planner-stop"' + (s && s.stopped ? ' checked' : '') + (on ? '' : ' disabled') + '>' +
    '<span>停用 Planner</span></label>';
}

// closeMenu folds the header's "⋯" menu.
function closeMenu() {
  const more = $('pl-more');
  if (more) more.open = false;
}

// pausedHtml is the header's line while paused: until when, or (a custody
// pause from before the two were one) with no end. The until part is its
// own span, which a crowded phone header leaves out (responsive.css): the
// line's title has it.
function pausedHtml() {
  return '已暂停' + (pl.pausedUntil > Date.now() ? '<span class="pl-paused-to">到 ' + esc(pausedAt()) + '</span>' : '');
}

// paintTools fills the header's "⋯" menu and, while pushes and custody are
// paused, its 已暂停到 … · 恢复 line. The menu is written only when what it
// says changed: it is painted on every status read, every few seconds while
// the back session works, and a rebuild under an open menu takes the focus
// off its button and loses a click in the making. fresh writes it anyway,
// for a control a request left as the user set it and the answer did not.
function paintTools(fresh) {
  const line = $('pl-paused');
  if (line) {
    const on = paused();
    const html = on ? '<span>' + pausedHtml() + '</span>' +
      '<span aria-hidden="true">·</span><button type="button" class="pl-link" data-action="planner-pause-resume">恢复</button>' : '';
    if (line.innerHTML !== html) line.innerHTML = html;
    line.title = on ? '推送与托管已暂停' + (pl.pausedUntil > Date.now() ? '，到 ' + formatAbsTime(pl.pausedUntil) : '') : '';
    line.hidden = !on;
  }
  const box = $('pl-tools');
  if (!box) return;
  // Repainting under the custom-pause input would drop what is typed; only
  // the input holding focus counts (Chromium focuses the clicked 自定义).
  if (pl.customPause && document.activeElement?.id === 'pl-pause-hours') return;
  const html = timelineToolHtml() + backToolHtml() + newsToolHtml() + notifyToolHtml() +
    '<div class="pl-tool" title="暂停期间不推送，也不替任何会话回话；正在跑的回合不受影响"><span class="pl-tool-l">暂停推送与托管</span><div class="pl-tool-btns">' + pauseToolHtml() + '</div></div>' +
    '<div class="pl-tool">' + stopToolHtml() + '</div>' +
    '<div class="pl-tool"><button type="button" class="pl-link" data-action="memory-open" data-node="' + escAttr(plannerHost.node) + '" title="这台机器的 Planner 和各项目会话记住的事">懂你（记忆）›</button></div>';
  // Compared with what was written, not with the DOM: a box ticked reads
  // the same there.
  if (!fresh && box._html === html) return;
  box._html = html;
  box.innerHTML = html;
}

// timelineToolHtml is the "⋯" menu's 完整时间线: off, the turns you did not
// start fold into 动态 rows; on, they show one by one (planner_layers.js).
function timelineToolHtml() {
  return '<div class="pl-tool" title="回执、巡检、观察这些机器触发的回合也逐条展开；关掉时它们折成动态行"><label class="pl-switch">' +
    '<input type="checkbox" id="pl-timeline" data-action-change="planner-timeline"' + (fullTimeline() ? ' checked' : '') + '><span>完整时间线</span></label></div>';
}

// backToolHtml is the "⋯" menu's 后台动态: the record of the Planner's back
// session, read-only, opened in the middle column (planner_chat.js). With
// the Planner off there is none.
function backToolHtml() {
  const s = pl.status;
  if (!s || !s.enabled) return '';
  return '<div class="pl-tool"><button type="button" class="pl-link" data-action="planner-back-open" ' +
    'title="汇报、观察、巡检、到点的提醒这些不是你发起的事，Planner 在后台会话里处理；这里看它的记录，只读">后台动态 ›</button></div>';
}

// newsToolHtml is 全部已读 in the "⋯" menu, where a phone has it: its
// header keeps "N 件新结果" alone (responsive.css).
function newsToolHtml() {
  const n = newResults();
  return n ? '<div class="pl-tool pl-news-tool"><button type="button" class="pl-link" data-action="tasks-seen-all">全部已读（' + n + ' 件新结果）</button></div>' : '';
}

// pauseEnd is when a pause asked for as forVal ends, as the gateway reads
// it (notify.ParsePause): "today" until the next midnight, else hours.
function pauseEnd(forVal) {
  if (forVal === 'today') {
    const d = new Date();
    return new Date(d.getFullYear(), d.getMonth(), d.getDate() + 1).getTime();
  }
  return Date.now() + (parseInt(forVal, 10) || 1) * 3600000;
}

// holdPause shows the pause ending at until (0: resumed) at once, ahead of
// the request: done(u) takes the gateway's end, back() puts back the one
// the gateway last said, true when it did. Over a hold still unanswered (恢复
// clicked while the pause is out) what shows is only that one's prediction:
// the prior is the one it held, so a failure never puts back a pause that
// never was. A request answering after another took over reads the list
// again: the later one's prior may be what this one just changed.
function holdPause(until) {
  const prev = pauseHold && pauseHold.upTo === Infinity ? pauseHold : null;
  const prior = prev ? prev.prior : pl.pausedUntil;
  const mark = { until, upTo: Infinity, prior };
  pauseHold = mark;
  pl.pausedUntil = until;
  return {
    done(u) {
      if (pauseHold !== mark) { fetchInbox(); return; }
      mark.until = u;
      mark.upTo = inboxSeq;
      pl.pausedUntil = u;
    },
    back() {
      const mine = pauseHold === mark;
      if (mine) {
        pauseHold = null;
        pl.pausedUntil = prior;
      }
      fetchInbox();
      return mine;
    },
  };
}

// pause shows the pause at once, ending when it should, then asks the
// gateway, whose end it takes. The gateway pauses custody with the pushes:
// the chips follow at once too.
async function pause(forVal) {
  const custom = pl.customPause;
  const h = holdPause(pauseEnd(forVal));
  const c = holdCustodyPaused(true);
  pl.customPause = false;
  closeMenu();
  paintTools();
  try {
    const res = await fetchJSON(plannerAPI(NZ_CONTRACT.API.inbox_pause), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ for: forVal }), timeoutMs: 8000,
    });
    h.done(res && res.paused_until ? Date.parse(res.paused_until) || 0 : 0);
    paintTools();
    c.done();
  } catch (e) {
    if (h.back()) pl.customPause = custom;
    c.undo();
    paintTools();
    showToast('暂停失败：' + e.message, 'error');
  }
}

// resume ends the pause of pushes and custody at once, then asks the
// gateway.
async function resume() {
  const h = holdPause(0);
  const c = holdCustodyPaused(false);
  closeMenu();
  paintTools();
  try {
    await fetchJSON(plannerAPI(NZ_CONTRACT.API.inbox_pause), { method: 'DELETE', timeoutMs: 8000 });
  } catch (e) {
    h.back();
    c.undo();
    paintTools();
    showToast('恢复失败：' + e.message, 'error');
    return;
  }
  h.done(0);
  await c.done();
  paintTools();
}

// ---- center ----

function paintStatus() {
  const s = pl.status;
  const chip = $('pl-status');
  const note = $('pl-note');
  let text = '', cls = '', busy = false;
  const away = hostRemote() && !hostOnline();
  if (away) { text = '离线'; cls = 'off'; } else if (s) {
    if (!s.enabled) { text = '未开启'; cls = 'off'; }
    else if (s.stopped) { text = '已停用'; cls = 'off'; }
    // Running is the normal case and goes unsaid. What you did not start
    // is worked on in the back session, out of this conversation's sight
    // (D148): how much of it is under way is said, and no more.
    else if (s.alive) { text = s.back > 0 ? '后台在处理 ' + s.back + ' 件' : ''; busy = !!text; }
    else { text = '启动中'; cls = 'wait'; }
  }
  if (chip) {
    chip.textContent = text;
    chip.className = 'pl-status' + (cls ? ' ' + cls : '');
    // The drawer has no "⋯" menu: the record is the page's to open.
    chip.title = busy ? '汇报、观察、巡检这些不是你发起的事在后台会话里处理，不占这条对话；' +
      (pl.host === 'drawer' ? '它做了什么，在 Planner 页面头部“⋯”里的“后台动态”看' : '头部“⋯”里的“后台动态”看它做了什么') : '';
  }
  if (note) {
    // The drawer has neither the left column nor the "⋯" menu: point at the
    // page instead.
    const drawer = pl.host === 'drawer';
    const left = drawer ? 'Planner 页面左栏' : '左栏';
    const menu = drawer ? 'Planner 页面头部的"⋯"' : '头部的"⋯"';
    let html = '';
    if (away) {
      html = '<b>' + esc(hostName()) + ' 离线。</b>Planner 和它派出的会话都在那台机器上，照常运行；连上后这里自动刷新。';
    } else if (s && !s.enabled) {
      html = '<b>Planner 没有开启。</b>在配置里设 <code>planner.enabled: true</code> 并重启 naozhi 后，这里是你和 Planner 的对话：早报、它派出的会话与汇报。' + left + '的"要你处理"照常可用。';
    } else if (s && s.stopped) {
      html = '<b>Planner 已停用。</b>它不再运行，也不收消息；关掉' + menu + '里的"停用 Planner"即可恢复。';
    }
    note.innerHTML = html;
    note.hidden = !html;
  }
}

// ---- 早报 ----

// BRIEF_FOCUS leads the push ID of a morning brief (planner/brief:
// "brief:<day>"), which a notification or #planner link brings into view.
const BRIEF_FOCUS = 'brief:';

function briefHtml(b, t) {
  const day = b.day || '';
  const open = pl.briefOpen.has(day) ? pl.briefOpen.get(day) : new Date(t).toDateString() === new Date().toDateString();
  const when = ' · ' + formatMonthDayTime(t);
  return '<details class="pl-brief' + (isLit(BRIEF_FOCUS + day) ? ' inbox-lit' : '') + '" data-day="' + escAttr(day) + '" data-time="' + t + '"' + (open ? ' open' : '') + '>' +
    '<summary><b>早报</b>' + esc(when) + '</summary><div class="md">' + renderMd(b.markdown) + '</div></details>';
}

// placeBriefs puts each brief not yet shown into the stream by the time it
// was made (D91): a message among the others, the day's open and the older
// ones folded unless the user chose otherwise (pl.briefOpen).
function placeBriefs() {
  const box = $('pl-stream');
  const scroller = $('pl-events');
  if (!box || !scroller) return;
  notePane(scroller);
  let placed = false;
  for (const b of pl.briefs.slice().reverse()) {
    const t = Date.parse(b.at);
    if (isNaN(t) || box.querySelector(':scope > .pl-brief[data-day="' + CSS.escape(b.day || '') + '"]')) continue;
    const next = [...box.children].find((c) => Number(c.dataset.time || 0) > t);
    if (next) next.insertAdjacentHTML('beforebegin', briefHtml(b, t));
    else box.insertAdjacentHTML('beforeend', briefHtml(b, t));
    placed = true;
  }
  if (!placed) return;
  tidyEmpty(box);
  relayer();
  runPendingAsync();
  settlePane(scroller);
  revealBrief();
}

// revealBrief opens, scrolls to and highlights the brief a push or link
// asked for (inbox.focus "brief:<day>"), once the stream shows it: a first
// page in flight is about to repaint the stream, placeBriefs reveals it then.
function revealBrief() {
  if (!inbox.focus.startsWith(BRIEF_FOCUS) || pl.host !== 'page' || pl.loading) return;
  const id = inbox.focus;
  const day = id.slice(BRIEF_FOCUS.length);
  const sel = '#pl-stream > .pl-brief[data-day="' + CSS.escape(day) + '"]';
  const el = document.querySelector(sel);
  if (!el) return;
  inbox.focus = '';
  el.open = true;
  pl.briefOpen.set(day, true);
  pl.revealed = day;
  el.scrollIntoView({ block: 'start' });
  // The reader is on the brief now: what arrives below does not take them off it.
  placedPane($('pl-events'));
  light(el, sel, id);
}

// fetchBriefs takes the sent briefs; an unreadable list leaves the stream
// as it was.
async function fetchBriefs() {
  const host = plannerHost.node;
  let res;
  try {
    res = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_briefs), { cond: true, timeoutMs: 8000 });
  } catch { return; }
  if (host !== plannerHost.node) return;
  const list = res && Array.isArray(res.briefs) ? res.briefs : [];
  pl.briefs = list.filter((b) => b && b.sent && b.markdown);
  if (pl.host) placeBriefs();
}

// statusSeq numbers the status reads and statusTaken is the latest one
// whose answer was taken: the back session's frames ask for a read beside
// the tick's, and an answer that a later read's overtook would put an older
// count back.
let statusSeq = 0;
let statusTaken = 0;

async function fetchStatus() {
  const host = plannerHost.node;
  const seq = ++statusSeq;
  try {
    const s = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner), { timeoutMs: 8000 });
    if (host !== plannerHost.node || seq < statusTaken) return;
    statusTaken = seq;
    pl.status = s;
    noteRunning(s && s.running);
  } catch {
    if (hostRemote()) paintStatus();
    return;
  }
  notePlannerStatus(pl.status);
  const named = noteWorkspaces(pl.status && pl.status.workspaces);
  if (pl.host) { paintStatus(); paintTools(); paintStreamEmpty(); if (named) { paintWaiting(); paintFronts(); } }
}

// EXAMPLES are the empty conversation's starters: a tap puts one in the
// input box (planner_chat.js planner-example), the caret at its "…", and
// sends nothing.
const EXAMPLES = ['今天要做…帮我派出去', '现在都在干什么？', '明早 9 点提醒我…'];

// paintStreamEmpty writes the empty conversation's text and starters where
// the stream has nothing to read: no bubble but those of the watch turns
// the Planner had nothing to say on (planner_layers.js .pl-nothing), and no
// older page that may hold one.
function paintStreamEmpty() {
  const box = $('pl-stream');
  if (!box) return;
  const empty = box.querySelector(':scope > .pl-empty');
  const hasEvents = !!box.querySelector('.event:not(.pl-nothing), .pl-brief') || pl.older.more;
  if (hasEvents || !(pl.status && pl.status.enabled)) { if (empty) empty.remove(); return; }
  if (!empty) box.insertAdjacentHTML('beforeend', '<div class="pl-empty">这里是你和 Planner 的对话：早报、它派出的会话与汇报。<span>直接说要做的事，或在会话里点"交给 Planner"。</span>' +
    '<div class="pl-examples" role="group" aria-label="示例">' + EXAMPLES.map((t) =>
      '<button type="button" class="pl-example" data-action="planner-example" data-text="' + escAttr(t) + '">' + esc(t) + '</button>').join('') + '</div></div>');
}


// admitEvent is the same-ms replay gate (scratchAdmitEvent's rule): false
// for a logged event already taken. A uuid-less event is a pushed system
// line (stamped with the push's wall clock) that is never replayed: it is
// taken and leaves the watermark to the log.
function admitEvent(e) {
  if (!e || !e.uuid) return !!e;
  const t = e.time || 0;
  if (t < pl.lastTime || (t === pl.lastTime && pl.seenAtWM.has(e.uuid))) return false;
  if (t > pl.lastTime) { pl.lastTime = t; pl.seenAtWM.clear(); }
  pl.seenAtWM.add(e.uuid);
  return true;
}

// SNAPSHOT_RE is the <naozhi-snapshot> block the gateway puts before every
// message to the Planner (planner/agent Send), or its one-tag stand-in
// <naozhi-snapshot unchanged since="HH:MM" at="…"/> when it says what the
// last one said; the bubble shows what you wrote.
// A session handed over with it (<naozhi-session-ref>) leads the message and
// becomes a fence that planner_cards.js turns into its card. The logged
// bubble keeps only the message's head (detail 2000 runes, summary 120). The
// gateway logs the snapshot without its body so what you wrote fits, but a
// summary, or an entry logged with the body, may arrive with either block cut.
const SNAPSHOT_RE = /^<naozhi-snapshot(?:\s[^>]*\/>|[\s>][\s\S]*?<\/naozhi-snapshot>)\s*/;
const SNAPSHOT_CUT_RE = /^<naozhi-snapshot[\s>][\s\S]*$/;
const SESSION_REF_RE = /^<naozhi-session-ref>(\{[^\n]*?\})<\/naozhi-session-ref>\s*/;
const SESSION_REF_CUT_RE = /^<naozhi-session-ref>[\s\S]*$/;
// FRONT_REF_RE is the line of work a message was said in, leading it as a
// session's reference does (planner/agent SendFront: none of the line's
// sessions could take it, so the Planner did). It becomes a fence that
// planner_cards.js turns into the card that jumps to that line.
const FRONT_REF_RE = /^<naozhi-front-ref>(\{[^\n]*?\})<\/naozhi-front-ref>\s*/;
const FRONT_REF_CUT_RE = /^<naozhi-front-ref>[\s\S]*$/;
const GATEWAY_HEAD_RE = /^<naozhi-(?:snapshot[\s>]|session-ref>|front-ref>)/;
const IMAGES_ONLY_RE = /^\[\+\d+ image\(s\)\]$/;
// RECEIPT_RE is a gateway receipt to the Planner (planner/agent Tell: a
// dispatch's outcome, your answer to its question, a task you stopped):
// written for the model, with keys and block formats in it, so it is not
// shown (D91); what it reports has its own line or card already.
const RECEIPT_RE = /^<naozhi-receipt>/;
// SCOUT_RE is a scout run waking the Planner with what it found
// (planner/scout): the turn is marked 来自巡检 rather than shown as your bubble.
// MEETING_RE is a pre-meeting brief's material, marked 来自会前简报.
const SCOUT_RE = /^<naozhi-scout findings="(\d+)"/;
const MEETING_RE = /^<naozhi-scout kind="meeting" start="(\d\d:\d\d)"/;
// OLD_LOOKUP_RE is a web lookup's answer, which the gateway brought the
// Planner before v0.13: a conversation that old still holds such turns,
// marked 来自网页查询 rather than shown as your bubble.
const OLD_LOOKUP_RE = /^<naozhi-lookup /;
// WATCH_RE is the gateway telling the Planner a session you opened ended a
// turn (planner/agent TellWatch, D138): written for the model, as a receipt
// is, so it is not shown.
const WATCH_RE = /^<naozhi-watch>/;
// PATROL_RE is a project patrol's weekly deep check waking the Planner with
// what it found in a workspace (planner/patrol): the turn is marked 来自项目巡查
// with the workspace's name rather than shown as your bubble.
const PATROL_RE = /^<naozhi-patrol workspace="[^"]*" name="([^"]*)" run="[^"]*" findings="(\d+)"/;
// COALESCE_HEAD leads requests that queued while the Planner was busy and
// were merged into one turn (turn.Coalesce): each follows as "\n[HH:MM] ".
// Every part gets the rules above, the gateway's as their lines and yours
// joined into one bubble.
const COALESCE_HEAD = '[以下是用户在你处理上一条消息期间追加发送的内容]\n';
const COALESCE_SPLIT_RE = /\n\[\d\d:\d\d\] /;
const isMerged = (e) => e.type === 'user' && (e.detail || e.summary || '').startsWith(COALESCE_HEAD);

// partsOf is the requests event e carries, each as the conversation takes it.
function partsOf(e) {
  if (!isMerged(e)) return [withoutSnapshot(e)].filter(Boolean);
  return (e.detail || e.summary).slice(COALESCE_HEAD.length).split(COALESCE_SPLIT_RE).map((part) => part.trim()).filter(Boolean)
    .map((t) => withoutSnapshot(Object.assign({}, e, { detail: t, summary: t }))).filter(Boolean);
}

function plannerEvents(e) {
  const parts = partsOf(e);
  if (!isMerged(e)) return parts;
  const out = [];
  let mine = null;
  for (const p of parts) {
    // The turn's images are yours: they stay on your bubble.
    if (p.type !== 'user') { delete p.uuid; delete p.images; delete p.image_paths; out.push(p); continue; }
    if (!mine) { mine = p; out.push(mine); continue; }
    mine.detail = [mine.detail, p.detail].filter(Boolean).join('\n\n');
    mine.summary = [mine.summary, p.summary].filter(Boolean).join(' ');
  }
  return out;
}

// CLI_NOISE are the CLI's own system lines (its API retries), which say
// nothing to you about the Planner's work.
const CLI_NOISE = new Set(['api_retry']);
// ASIDE_NOTE_RE is the line a 单独聊 left in the conversation before v0.11
// ("💬 <key> 你开了单独聊：<title>"): those sessions are ordinary ones now,
// listed under 其他, and the line is not shown.
const ASIDE_NOTE_RE = /^💬 \S+ 你开了单独聊：/;

// withoutSnapshot is e as the conversation shows it, null for a receipt, CLI
// noise or a permission the Planner's own tool was refused (nothing for you
// to do; a session's view still shows its own).
function withoutSnapshot(e) {
  if (e.type === 'user' && RECEIPT_RE.test(e.detail || e.summary || '')) return answerBubble(e);
  if (e.type === 'user' && WATCH_RE.test(e.detail || e.summary || '')) return null;
  if (e.type === 'system' && (CLI_NOISE.has(e.summary) || ASIDE_NOTE_RE.test(e.summary || ''))) return null;
  if (e.type === 'permission_denied') return null;
  const sc = e.type === 'user' && SCOUT_RE.exec(e.detail || e.summary || '');
  if (sc) return Object.assign({}, e, { type: 'system', summary: '来自巡检：' + sc[1] + ' 条新发现', detail: '' });
  const mt = e.type === 'user' && MEETING_RE.exec(e.detail || e.summary || '');
  if (mt) return Object.assign({}, e, { type: 'system', summary: '来自会前简报：' + mt[1] + ' 开始的会议', detail: '' });
  const pa = e.type === 'user' && PATROL_RE.exec(e.detail || e.summary || '');
  if (pa) return Object.assign({}, e, { type: 'system', summary: '来自项目巡查 · ' + pa[1] + '：' + pa[2] + ' 条新发现', detail: '' });
  if (e.type === 'user' && OLD_LOOKUP_RE.test(e.detail || e.summary || '')) return Object.assign({}, e, { type: 'system', summary: '来自网页查询', detail: '' });
  if (e.type !== 'user' || !GATEWAY_HEAD_RE.test(e.detail || e.summary || '')) return e;
  let ref = '';
  let front = '';
  let detail = (e.detail || '').replace(SESSION_REF_RE, (_, r) => { ref = r; return ''; }).replace(FRONT_REF_RE, (_, r) => { front = r; return ''; });
  const cut = SNAPSHOT_CUT_RE.test(detail.replace(SNAPSHOT_RE, ''));
  detail = detail.replace(SNAPSHOT_RE, '').replace(SNAPSHOT_CUT_RE, '').replace(SESSION_REF_CUT_RE, '').replace(FRONT_REF_CUT_RE, '');
  if (cut) detail = '（消息过长，气泡里显示不下）';
  if (ref) detail = '```naozhi-session-ref\n' + ref + '\n```\n' + detail;
  if (front) detail = '```naozhi-front-ref\n' + front + '\n```\n' + detail;
  const handed = /^<naozhi-session-ref>/.test(e.summary || '');
  let summary = (e.summary || '').replace(SESSION_REF_RE, '').replace(SESSION_REF_CUT_RE, '').replace(FRONT_REF_RE, '').replace(FRONT_REF_CUT_RE, '');
  summary = summary.replace(SNAPSHOT_RE, '').replace(SNAPSHOT_CUT_RE, '');
  // Pictures with no text: the snapshot took the space before the summary's
  // " [+N image(s)]", which the bubble drops only after one.
  if (IMAGES_ONLY_RE.test(summary)) summary = '';
  if (handed) summary = '交给 Planner' + (summary ? '：' + summary : '');
  return Object.assign({}, e, { detail, summary });
}

// answerBubble is your answer to a question as your bubble (D113: the turn
// is yours): the question quoted over what you picked. Any other receipt is
// the gateway's, null.
function answerBubble(e) {
  const a = answerOf(e.detail || e.summary || '');
  if (!a) return null;
  const quoted = a.question.split('\n').map((l) => '> ' + l).join('\n');
  return Object.assign({}, e, { detail: quoted + '\n\n' + a.answer, summary: a.answer });
}

// renderOpts: a reply of this node's Planner offers ↗ 追问 (the drawer runs
// on this node).
const renderOpts = () => ({ key: PLANNER_KEY, ask: isLocalNode(plannerHost.node) });

// renderPlanner renders events as the conversation shows them, a time
// divider where the gap since the bubble before (at prevTime) asks for
// one, and the markers planner_layers.js folds by: before each turn, and
// where its result came.
function renderPlanner(events, prevTime) {
  let html = '';
  let last = prevTime || 0;
  const opts = renderOpts();
  for (const e of events) {
    html += endHtml(e);
    const head = plannerHead(e);
    if (head) html += markerHtml(head);
    for (const p of plannerEvents(e)) {
      const h = eventHtml(p, opts);
      if (!h) continue;
      const t = p.time || 0;
      if (t && (last === 0 || t - last >= EVENT_DIVIDER_GAP_MS)) html += timeDividerHtml(t);
      html += h;
      if (t) last = t;
    }
  }
  return html;
}

// relayer folds the stream, unless 完整时间线 is on, and repaints what
// follows from it: the empty conversation's text, which goes by what the
// fold left to read.
function relayer() {
  layerStream($('pl-stream'));
  paintStreamEmpty();
}

// ACK_TEXT is the gateway's "got it" for a message you sent (planner/agent
// ReceiptText), pushed to subscribers only: it shows by the input box until
// the answer comes, not as a line above your bubble (D91).
const ACK_TEXT = '收到，正在看';
const isAck = (e) => !!e && !e.uuid && e.type === 'system' && e.summary === ACK_TEXT;
// ACK_SLACK_MS is how far before an ack from another tab its message's user
// bubble may be logged: the turn can start before the gateway pushes it.
const ACK_SLACK_MS = 2000;

// followAck takes the ack away once the answer to your message starts: the
// first reply after the user bubble logged past pl.ack.after, your message
// taken into a turn. A turn already running when you sent (a scout run, an
// earlier message) answers something else and leaves it.
function followAck(shown) {
  const a = pl.ack;
  if (!a) return;
  for (const e of shown) {
    const t = e.time || 0;
    if (!a.mine) {
      if (e.type === 'user' && t > a.after) a.mine = t;
    } else if ((e.type === 'text' || e.type === 'result') && t >= a.mine) {
      pl.ack = null;
      clearAck();
      return;
    }
  }
}

// dropAck takes the ack away when no answer will come.
function dropAck() {
  pl.ack = null;
  clearAck();
}

function appendEvents(events, reset) {
  const box = $('pl-stream');
  const scroller = $('pl-events');
  if (!box || !scroller) return;
  notePane(scroller);
  if (reset) { pl.lastTime = 0; pl.seenAtWM.clear(); }
  const ack = events.find(isAck);
  if (ack) {
    if (!pl.ack) pl.ack = { after: (ack.time || 0) - ACK_SLACK_MS, mine: 0 };
    noteAck();
  }
  const fresh = events.filter((e) => admitEvent(e) && !isAck(e));
  const shown = fresh.flatMap(plannerEvents);
  const html = renderPlanner(fresh, reset ? 0 : lastDividerTime(box));
  followAck(shown);
  if (reset) box.innerHTML = html;
  else if (fresh.length) {
    box.querySelector(':scope > .pl-empty')?.remove();
    const mine = fresh.filter((e) => e.type === 'user');
    if (mine.length) {
      clearPending(box, mine.map((e) => ({
        text: e.detail || e.summary || '', time: e.time,
        parts: partsOf(e).filter((p) => p.type === 'user').map((p) => p.detail || p.summary || ''),
      })));
    }
    if (fresh.some((e) => e.type === 'result')) setTimeout(() => { refreshTasks(); refreshFronts(); }, TASK_REFRESH_MS);
    box.insertAdjacentHTML('beforeend', html);
    // The workbench follows planner:main on the page only; beside the
    // drawer it shows the chat view's session.
    if (pl.host === 'page') fresh.forEach(noteWorkbenchEvent);
  }
  decorateEvents(box);
  relayer();
  runPendingAsync();
  // A first page opens at the newest; after it the pane follows until its
  // reader scrolls up (scroll_follow.js).
  if (reset) followPane(scroller);
  else settlePane(scroller);
  // After the scroll: a brief a push asked for scrolls to itself.
  if (reset) placeBriefs();
  // A first page shorter than the stream leaves nothing to scroll up by.
  if (reset && nearTop()) loadOlder();
}

// subscribe asks for planner:main's live events after the last one taken.
function subscribe() {
  const msg = { type: NZ_CONTRACT.WS.subscribe, key: PLANNER_KEY };
  if (hostRemote()) msg.node = plannerHost.node;
  pl.subNode = plannerHost.node;
  if (pl.lastTime) msg.after = pl.lastTime;
  else msg.limit = EVENTS_LIMIT;
  pl.sub = wsm.send(msg) ? 'pending' : '';
}

function unsubscribe() {
  if (pl.sub) {
    const msg = { type: NZ_CONTRACT.WS.unsubscribe, key: PLANNER_KEY };
    if (!isLocalNode(pl.subNode)) msg.node = pl.subNode;
    wsm.send(msg);
  }
  pl.sub = '';
}

// NOTE_SAME_MS: a note the history still holds (no restart since it was
// written) was logged within this of its journal line.
const NOTE_SAME_MS = 5000;

// withNotes merges the journaled notes into a page, as the system lines they
// were: those the history no longer holds, timed in [floor, ceil) (ceil 0:
// no end). A page's floor is its first event, older notes belonging to the
// pages before it, and 0 for the oldest page or an empty one (a restart left
// no history).
function withNotes(events, notes, floor, ceil) {
  const logged = events.filter((e) => e && e.type === 'system');
  const extra = [];
  for (const n of notes) {
    const t = Date.parse(n && n.time);
    if (!n || !n.text || isNaN(t) || t < floor || (ceil && t >= ceil)) continue;
    if (logged.some((e) => Math.abs((e.time || 0) - t) <= NOTE_SAME_MS && e.summary && n.text.startsWith(e.summary))) continue;
    extra.push({ type: 'system', time: t, summary: n.text });
  }
  if (!extra.length) return events;
  return events.concat(extra).sort((a, b) => (a.time || 0) - (b.time || 0));
}

// loadEvents fetches the first page (reset), with the journaled notes, or
// what came after the last event taken. A reset supersedes a poll still in
// flight.
async function loadEvents(reset) {
  if (reset) pl.gen++;
  else if (pl.loading) return;
  const gen = pl.gen;
  pl.loading = true;
  const q = reset || !pl.lastTime ? '&limit=' + EVENTS_LIMIT : '&after=' + pl.lastTime;
  // An unreadable journal leaves the page as the history has it.
  const notes = reset ? fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_notes), { timeoutMs: 8000 }).catch(() => null) : null;
  let more = null;
  try {
    // No planner:main session yet (it never had a turn) is no history, and
    // the notes still show.
    const res = await fetchJSON(eventsURL(PLANNER_KEY, plannerHost.node, q),
      { timeoutMs: 8000, onResponse: (r) => { more = hasMoreHeader(r); } })
      .catch((e) => { if (reset && e && e.status === 404) return []; throw e; });
    let events = Array.isArray(res) ? res : [];
    const n = notes && await notes;
    if (gen === pl.gen && pl.host) {
      if (reset) {
        more = more ?? events.length >= EVENTS_LIMIT;
        pl.notes = n && Array.isArray(n.notes) ? n.notes : [];
        seedOlder(events, more);
        events = withNotes(events, pl.notes, more && events.length ? (events[0].time || 0) : 0, 0);
      }
      // The page is in: what it paints is no longer about to be replaced.
      pl.loading = false;
      $('pl-stream')?.querySelector(':scope > .pl-stream-fail')?.remove();
      appendEvents(events, reset);
    }
  } catch {
    // The next tick retries; an empty page meanwhile says it could not read,
    // not that there is nothing.
    const box = $('pl-stream');
    if (gen === pl.gen && pl.host && box && !box.children.length) box.innerHTML = '<div class="pl-empty pl-stream-fail">加载失败，连上后自动刷新</div>';
  } finally {
    if (gen === pl.gen) pl.loading = false;
  }
}

// ---- older pages ----

// OLDER_EDGE_PX: the stream scrolled to within this of its top loads the
// page before the oldest one shown, through the session view's load-earlier
// paging (GET /api/sessions/events?before=, event_stream.js's cursor).
const OLDER_EDGE_PX = 80;
const OLDER_RETRY_MS = 5000;

// seedOlder starts the cursor at a first page's head; more is whether the
// server holds older events.
function seedOlder(events, more) {
  const c = dedupEarlierPage(events, 0, []);
  pl.older = { ms: c.oldestMS, keys: c.seenKeys, more: !!(more && c.oldestMS), loading: false };
}

// nearTop reports whether the stream shows its top, or does not scroll.
function nearTop() {
  const scroller = $('pl-events');
  return !!scroller && scroller.offsetParent !== null && scroller.scrollTop < OLDER_EDGE_PX;
}

// loadOlder prepends the page before the cursor, with the journaled notes
// of its span, and goes on while the stream still shows its top.
async function loadOlder() {
  const o = pl.older;
  if (!o.more || o.loading || !pl.host || pl.loading || Date.now() < (o.retryAt || 0)) return;
  o.loading = true;
  const gen = pl.gen;
  const limit = EARLIER_PAGE_LIMIT + o.keys.length;
  let more = null;
  try {
    const res = await fetchJSON(eventsURL(PLANNER_KEY, plannerHost.node, '&before=' + (o.ms + 1) + '&limit=' + limit),
      { timeoutMs: 8000, onResponse: (r) => { more = hasMoreHeader(r); } });
    if (gen !== pl.gen || pl.older !== o || !pl.host) return;
    const raw = Array.isArray(res) ? res : [];
    const page = dedupEarlierPage(raw, o.ms, o.keys);
    const ceil = o.ms;
    o.ms = page.oldestMS;
    o.keys = page.seenKeys;
    // A page that brought nothing new ends the paging rather than asking
    // for the same one again.
    o.more = !!page.events.length && (more ?? raw.length >= limit);
    prependEvents(withNotes(page.events, pl.notes, o.more ? o.ms : 0, ceil));
  } catch {
    // Scrolling up again retries, not before OLDER_RETRY_MS.
    o.retryAt = Date.now() + OLDER_RETRY_MS;
    return;
  } finally { o.loading = false; }
  if (nearTop()) loadOlder();
}

// prependEvents puts an older page above the stream, the reader kept on
// what they were reading. The briefs placed at the top go back in by time,
// and a revealed one still in view is what the reader is reading.
function prependEvents(events) {
  const box = $('pl-stream');
  const scroller = $('pl-events');
  if (!box || !scroller || !events.length) return;
  const html = renderPlanner(events, 0);
  if (!html) return;
  const fromBottom = scroller.scrollHeight - scroller.scrollTop;
  const anchor = revealedTop();
  for (const c of [...box.children]) {
    if (c.matches('.event')) break;
    if (c.matches('.pl-brief')) c.remove();
  }
  const lead = leadingTimeDivider(box);
  const frag = document.createElement('div');
  frag.innerHTML = html;
  const newest = lastDividerTime(frag);
  box.prepend(...frag.childNodes);
  if (lead && newest && Number(lead.dataset.time || 0) - newest < EVENT_DIVIDER_GAP_MS) lead.remove();
  decorateEvents(box);
  placeBriefs();
  relayer();
  runPendingAsync();
  const moved = anchor !== null && revealedEl();
  if (moved) scroller.scrollTop += moved.getBoundingClientRect().top - anchor;
  else scroller.scrollTop = scroller.scrollHeight - fromBottom;
  placedPane(scroller);
}

function revealedEl() {
  return pl.revealed ? $('pl-stream')?.querySelector(':scope > .pl-brief[data-day="' + CSS.escape(pl.revealed) + '"]') : null;
}

// revealedTop is where the revealed brief shows in the stream's viewport,
// null once it is out of view, which forgets it.
function revealedTop() {
  const r = revealedEl()?.getBoundingClientRect();
  const view = $('pl-events')?.getBoundingClientRect();
  if (r && view && r.bottom > view.top && r.top < view.bottom) return r.top;
  pl.revealed = '';
  return null;
}

// ---- the conversation and its hosts ----

function startConversation() {
  mountComposer();
  paintHost();
  paintStatus();
  paintWaiting();
  refreshHealth($('pl-center'), false);
  // The subscription follows the first page: its `after` is the page's end.
  loadEvents(true).then(() => { if (pl.host && !pl.sub) subscribe(); });
  fetchStatus();
  fetchBriefs();
  fetchInbox();
  // The drawer mounts no left column, whose tasks' titles name the tasks in its cards
  // (a status line, a report line): read them once.
  if (pl.host === 'drawer') ensureTasks();
  if (!pl.timer) {
    pl.timer = setInterval(() => {
      if (document.hidden || !pl.host) return;
      if (!(pl.sub === 'live' && wsm.isConnected())) loadEvents(false);
      // The back at work: how much is left is read each tick until none
      // is (its turn's end may reach the page before the count drops).
      const slow = ++pl.ticks % SLOW_TICKS === 0;
      if (!slow && pl.status && pl.status.back > 0) fetchStatus();
      if (slow) {
        // A list that failed is read again: with the socket up nothing else
        // re-reads this node's until it changes.
        if (pl.openState === 'failed') fetchInbox();
        paintWaiting();
        fetchStatus();
        fetchBriefs();
        refreshHealth($('pl-center'), false);
        paintSessionCards($('pl-center'));
        // A task's 等你 / 失败 follow health, which pushes no frame.
        if (pl.host === 'page') { refreshTasks(); refreshFronts(); }
        if (!pl.sub) subscribe();
      }
    }, POLL_MS);
  }
}

function stopConversation() {
  if (pl.timer) { clearInterval(pl.timer); pl.timer = 0; }
  unsubscribe();
  // The next host starts on the Planner's own conversation.
  showPlannerHome();
  pl.host = '';
}

// hostConversation moves #pl-center into box and runs it there for host;
// the host it leaves hears it on nzBus 'planner:host' (detail.host).
function hostConversation(host, box) {
  const center = $('pl-center');
  if (!center || !box) return;
  const prev = pl.host;
  if (prev) stopConversation();
  // On the page it stands before the panel of the line shown (#pl-panel).
  if (center.parentElement !== box) box.insertBefore(center, box === $('planner-main') ? $('pl-panel') : null);
  pl.host = host;
  if (prev && prev !== host) nzBus.dispatchEvent(new CustomEvent('planner:host', { detail: { host } }));
  startConversation();
}

// attachPlannerConversation runs the conversation in the drawer's box.
export function attachPlannerConversation(box) {
  hostConversation('drawer', box);
}

// detachPlannerConversation stops it there and puts it back on the page.
export function detachPlannerConversation() {
  if (pl.host !== 'drawer') return;
  stopConversation();
  const center = $('pl-center');
  if (center) $('planner-main')?.insertBefore(center, $('pl-panel'));
}

// ---- page lifecycle ----

export function openPlannerPanel() {
  if (ui.activeView !== 'planner') { shell.setActivityView('planner'); return; }
  hostConversation('page', $('planner-main'));
  mountTasks($('pl-task'));
  mountFronts($('pl-front'), $('pl-items'));
  paintOther();
  paintTools();
  followWorkbenchSubject();
  // The line of work the page showed when it was left is shown again, with
  // the session of it that was opened over it: the drawer, and the other
  // views, do not change what the page has chosen.
  const kept = pl.kept;
  pl.kept = null;
  if (!kept) return;
  openThing(kept.id);
  if (kept.key) openPlannerSession(kept.key, { thing: kept.id, thingName: thingName(kept.id) });
}

// showThingOnPage opens line id's conversation on the Planner page, at
// session key of it when one is given: from the drawer, which shows the
// Planner's own conversation only, a card that jumps to a line goes to the
// page for it, and so does a link to a line from any view.
export async function showThingOnPage(id, key = '') {
  if (pl.host !== 'page') shell.setActivityView('planner');
  // The page just opened is still reading the ledger; a line it does not
  // list is asked for once more (openThingRead).
  await frontsRead();
  if (ui.activeView === 'planner') await openThingRead(id, key);
}

// closePlannerPanel runs on leaving the page (ui.activeView already moved):
// the workbench was showing planner:main, so it closes and re-points.
export function closePlannerPanel() {
  if (pl.host === 'page') {
    pl.kept = shownThing();
    stopConversation();
  }
  pl.customPause = false;
  closeMenu();
  if (workbench.isOpen()) workbench.close();
  followWorkbenchSubject();
}

// A changed count means an item opened or closed: refetch the list shown.
nzBus.addEventListener('inbox:count', (e) => {
  const n = e.detail.badge;
  const badge = $('abnav-planner-count');
  if (badge) { badge.textContent = n > 99 ? '99+' : String(n); badge.hidden = !n; }
  if (!pl.seeding && pl.host) fetchInbox();
});
// The folded 其他 line and the phone's folded left block count what the
// tasks' list holds.
nzBus.addEventListener('tasks:list', () => {
  paintOther();
  paintLeftToggle();
  if (!pl.host) return;
  // A card whose session reported again takes a reply again, and a card's
  // title opens a session only once it is listed.
  if (pl.open.length) paintWaiting();
  // A 动态 row names its tasks by their titles.
  relayer();
});
// The ledger read anew: the counts, and which cards may take a reply and
// open a line of work.
nzBus.addEventListener('fronts:list', () => {
  paintOther();
  paintLeftToggle();
  if (pl.host && pl.open.length) paintWaiting();
});
// 在 Planner 中查看 from a dispatched session's header (tasks.js, with the
// session's id) opens the page on it (showSession). "N 件新结果" (news)
// goes to the next new result: a line's session before a card of 其他, so
// each press shows one more of them. Either may come as the page opens:
// which line a session is of is known once the ledger is read.
nzBus.addEventListener('tasks:reveal', async (e) => {
  const d = e.detail || {};
  await frontsRead();
  if (ui.activeView !== 'planner') return;
  const ids = d.news ? newResultIds() : [];
  const key = d.id || ids.find((id) => thingOf(id)) || ids[0] || '';
  if (key) showSession(key, false);
});
// A link to a line of work (notify.js: the morning brief names the line a
// question or a new result is about) opens the page on it.
nzBus.addEventListener('planner:thing-link', (e) => {
  const d = e.detail || {};
  if (d.id) showThingOnPage(d.id, d.key || '');
});
// No list of the tasks could be read: 其他 says so.
nzBus.addEventListener('tasks:failed', paintOther);
// The health table names the units no list holds.
nzBus.addEventListener('planner:health', () => { if (pl.host) { paintWaiting(); relayer(); } });
nzBus.addEventListener('custody:changed', () => { if (pl.host) paintTools(); });
// The "⋯" menu's 全部已读 counts the new results.
nzBus.addEventListener('tasks:changed', () => { if (pl.host === 'page') paintTools(); });
// A push or link without an item lands on the conversation, even where the
// phone's left block was left unfolded or a session opened in its place.
nzBus.addEventListener('inbox:focus', () => {
  if (!inbox.focus && ui.activeView === 'planner') {
    showPlannerLeft(false);
    showPlannerHome();
  }
  // A notice the focus names is listed only once it is (waitListHtml).
  if (inbox.focus) paintWaiting();
  else revealWaiting();
  revealBrief();
});
// toggle does not bubble: a brief's fold is taken on the way down.
document.addEventListener('toggle', (e) => {
  const el = e.target;
  if (el.matches?.('#pl-stream > .pl-brief')) pl.briefOpen.set(el.dataset.day || '', el.open);
}, true);
// A brief's links into the dashboard (#session=, #planner&thing=,
// #planner&item=) are followed on this page (notify.js, on hashchange): the
// renderer opens every link in a new tab, which would load the dashboard a
// second time, and outside the window of an installed app. A modified
// click is the browser's. With another node's Planner shown the brief is
// that node's: its session opens as that node's, and its line of work is
// looked for in the ledger the page shows, which is that node's too.
document.addEventListener('click', (e) => {
  const a = e.target.closest?.('.pl-brief a[href^="#"]');
  if (!a || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  let hash = a.getAttribute('href');
  if (hostRemote()) {
    const params = new URLSearchParams(hash.slice(1));
    if (params.get('session') && !params.has('node')) {
      params.set('node', plannerHost.node);
      hash = '#' + params.toString();
    }
  }
  location.hash = hash;
});
// A message to the Planner is going out: its ack waits for a user bubble
// logged past what the stream has taken so far.
nzBus.addEventListener('planner:sent', () => { pl.ack = { after: pl.lastTime, mine: 0 }; });
// A session listed since a card named it gets its name and state; the
// nodes it brings may move the Planner, or bring its node back.
onSessionsApplied(() => {
  notePlannerNodes();
  paintHost();
  const online = hostOnline();
  if (online !== hostWasOnline) {
    hostWasOnline = online;
    paintStatus();
    notePlannerStatus(pl.status);
    if (online) onHostBack();
  }
  if (pl.host) { paintSessionCards($('pl-stream')); relayer(); }
});
// The ack was the last node's Planner's: its answer does not come here.
nzBus.addEventListener('planner:node', () => { dropAck(); onHostChanged(); });
readLocalPlanner();
setInterval(() => { if (hostRemote() || !wsm.isConnected()) fetchInbox(); }, REMOTE_INBOX_MS);
// The socket given up on for now (a fallback poll starts): list at once, the
// interval keeps it fresh until the next onReady.
wsm.onStateChange((s, prev) => { if (s === WS_STATES.DISCONNECTED && prev !== WS_STATES.DISCONNECTED) fetchInbox(); });
// A new socket holds no subscriptions: re-subscribe after the last event
// taken, the history frame fills the gap.
wsm.onReady(() => {
  readLocalPlanner(true);
  fetchInbox();
  pl.sub = '';
  // The first page still on its way subscribes as it lands (startConversation),
  // from its end; subscribed now, the whole page would come a second time.
  if (pl.timer && (pl.lastTime || !pl.loading)) subscribe();
});

// planner:main's frames are all claimed, so the session stream's bookkeeping
// never sees them (a late ack would pose as its subscription); they count
// only while the page holds a subscription.
const ours = (msg) => msg.key === PLANNER_KEY && (msg.node || 'local') === (pl.subNode || 'local');
wsm.on(NZ_CONTRACT.WS.subscribed, (msg) => {
  if (pl.sub) pl.sub = msg.reason === 'suspended' ? 'suspended' : 'live';
}, ours);
wsm.on(NZ_CONTRACT.WS.error, () => { pl.sub = ''; }, ours);
wsm.on(NZ_CONTRACT.WS.history, (msg) => { if (pl.sub) appendEvents(msg.events || [], false); }, ours);
wsm.on(NZ_CONTRACT.WS.event, (msg) => { if (pl.sub && msg.event) appendEvents([msg.event], false); }, ours);
wsm.on(NZ_CONTRACT.WS.send_error, (msg) => {
  dropAck();
  if (pl.sub) appendEvents([{ type: 'system', time: Date.now(), summary: '没有发出：' + (msg.error || '') }], false);
}, ours);
// A process appearing upgrades a suspended subscription; a dead process or
// a timed-out push loop ends it, and polling covers until the next one.
wsm.on(NZ_CONTRACT.WS.session_state, (msg) => {
  if (msg.state === 'dead') dropAck();
  if (msg.state === 'running' || msg.state === 'ready' || msg.state === 'dead') { noteRunning(msg.state === 'running'); if (pl.host) relayer(); }
  if (msg.state === 'running' && pl.sub === 'suspended') subscribe();
  else if (pl.sub && (msg.state === 'dead' || msg.reason === 'subscription_timeout')) pl.sub = '';
}, ours);

// The back session took up a turn, or ended one (session_list.js tells
// every session's state): how much it has under way is read again.
nzBus.addEventListener('session:state', (e) => {
  const msg = e.detail || {};
  if (pl.host && msg.key === BACK_KEY && (msg.node || 'local') === plannerHost.node) fetchStatus();
});

registerActions({
  // 后台动态: the back session's record in the middle column, read-only.
  // The menu's button goes with the menu: the focus moves on to the pane
  // that opened, at the way back out of it.
  'planner-back-open': () => {
    closeMenu();
    openPlannerSession(BACK_KEY);
    $('pl-sess')?.querySelector('[data-action="planner-close-session"]')?.focus();
  },
  'planner-open-task': (el) => openReport(el.dataset.key || ''),
  'planner-jump-ask': (el) => jumpToAsk(el.dataset.id || ''),
  // Closing takes the card off at once; an item the gateway has closed
  // already (404, or 409 "already closed") is what was asked. Another 409
  // (an answer to it being applied) leaves it open: the card comes back.
  'planner-inbox-close': async (el) => {
    const ref = el.dataset.id;
    const { node, id } = itemOf(ref);
    const h = takeOff(ref);
    try {
      await fetchJSON(nodeAPI(node, NZ_CONTRACT.API.inbox_close), { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id }), timeoutMs: 8000 });
    } catch (e) {
      if (e.status !== 404 && !(e.status === 409 && /already closed|已过期/.test(e.message))) {
        h.back();
        showToast('关闭失败：' + e.message, 'error');
        return;
      }
    }
    h.done();
  },
  // An answer takes the card off at once (the left column's and the
  // conversation's repeat of it answer the same item); it comes back if the
  // answer did not go through, but for an expired question, closed on the
  // gateway already.
  'planner-inbox-decide': async (el) => {
    const ref = el.dataset.id;
    const { node, id } = itemOf(ref);
    const h = takeOff(ref);
    try {
      await fetchJSON(nodeAPI(node, NZ_CONTRACT.API.inbox_decide), {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id, action: el.dataset.act }), timeoutMs: 15000,
      });
    } catch (e) {
      // An expired question says why in words of its own (§15.14 ④).
      if (e.status === 409 && e.message.includes('已过期')) {
        showToast(e.message.replace(/^HTTP 409:\s*/, '').trim(), 'warning');
      } else {
        h.back();
        showToast('没有生效：' + e.message, 'error');
        return;
      }
    }
    h.done();
  },
  // 完整时间线 switched: the reader goes on at the end of the conversation,
  // where what changed under them is newest.
  'planner-timeline': (el) => {
    setFullTimeline(el.checked);
    if (!pl.host) return;
    relayer();
    followPane($('pl-events'));
  },
  'planner-other-fold': () => {
    pl.otherOpen = !pl.otherOpen;
    paintOther();
  },
  'planner-notify-perm': async () => {
    await allowNotifications();
    paintTools();
  },
  'planner-host': (el) => choosePlannerNode(el.value),
  'planner-pause': (el) => pause(el.dataset.for),
  'planner-pause-custom': () => { pl.customPause = true; paintTools(); $('pl-pause-hours')?.focus(); },
  'planner-pause-custom-cancel': () => { pl.customPause = false; paintTools(); },
  'planner-pause-custom-ok': () => {
    const h = Number($('pl-pause-hours')?.value);
    if (!(h >= 1 && h <= 168)) { showToast('填 1 到 168 小时', 'warning'); return; }
    pause(Math.round(h) + 'h');
  },
  'planner-pause-resume': () => resume(),
  'planner-stop': async (el) => {
    const stopped = el.checked;
    el.disabled = true;
    try {
      pl.status = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_state), {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ stopped }), timeoutMs: 15000,
      });
      // A read asked before the switch took effect tells the state before it.
      statusTaken = ++statusSeq;
      noteRunning(pl.status && pl.status.running);
      notePlannerStatus(pl.status);
    } catch (e) {
      showToast((stopped ? '停用' : '恢复') + '失败：' + e.message, 'error');
    }
    paintStatus();
    // The box was disabled above, and after a failure stands ticked as the
    // status is not: written again whatever the menu says.
    paintTools(true);
    paintStreamEmpty();
  },
});

document.addEventListener('DOMContentLoaded', () => {
  initPlannerResize();
  $('pl-events')?.addEventListener('scroll', () => {
    if (pl.revealed) revealedTop();
    if (nearTop()) loadOlder();
  }, { passive: true });
  $('pl-left-toggle')?.addEventListener('click', () => {
    showPlannerLeft(!$('planner-main')?.classList.contains('pl-left-open'));
  });
  // A card's reply box: Enter or 发送 sends it; what is typed is kept
  // through a repaint, and the repaint held back while it was typed runs
  // once the input lets go.
  const wait = $('pl-wait');
  wait?.addEventListener('submit', (e) => {
    const form = e.target.closest('.pl-reply');
    if (!form) return;
    e.preventDefault();
    sendReply(form);
  });
  wait?.addEventListener('input', (e) => {
    const form = e.target.closest?.('.pl-reply');
    if (!form) return;
    if (e.target.value) replyDrafts.set(form.dataset.id, e.target.value);
    else replyDrafts.delete(form.dataset.id);
  });
  wait?.addEventListener('focusout', () => {
    // After the focus has landed: on another reply box the cards still wait.
    setTimeout(() => { if (pl.waitStale && pl.host) paintWaiting(); });
  });
  // A "⋯" menu (the conversation's, a line of work's) closes on a click
  // outside it. The path is the one at dispatch: a menu button repaints
  // itself away before this runs.
  document.addEventListener('click', (e) => {
    for (const more of document.querySelectorAll('.pl-more[open]')) {
      if (!e.composedPath().includes(more)) more.open = false;
    }
  });
  // Esc closes it as every other popover here, before the workbench under
  // it takes the key; focus inside it goes back onto "⋯".
  window.addEventListener('keydown', (e) => {
    const more = document.querySelector('.pl-more[open]');
    if (e.key !== 'Escape' || !more) return;
    // A dialog or lightbox above the menu takes its Esc first.
    if (document.querySelector('.modal-overlay, .cmd-palette-overlay, .lightbox-overlay.active')) return;
    e.stopPropagation();
    const inside = more.contains(document.activeElement);
    more.open = false;
    if (inside) more.querySelector('summary')?.focus();
  }, true);
});
