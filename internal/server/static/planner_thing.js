// planner_thing.js — a line of work in the Planner page's middle column
// (docs/rfc/planner.md §15.24 ③, D145 / D146): one thing, one conversation.
//
// A row chosen in the left column (fronts.js openThing, 'planner:thing' on
// nzBus) shows here in place of the Planner's own conversation:
//
//   - the header: the line's name, where it stands → what comes next, 停止
//     while one of its sessions runs (tasks.js's task-stop, on the one last
//     active), the switch of its panel and a "⋯" menu;
//   - its conversation, from GET /api/planner/fronts/talk: the milestones of
//     its sessions merged by time — what you said (your bubble), what the
//     Planner told a session it dispatched (a folded "Planner 交代" card,
//     never your bubble), each turn's last reply in full, a dispatched
//     session's report under the reply it ended, the question cards, which
//     answer in place, the Planner's side notes, and the Planner's questions
//     to you about the line (D151: the card "要你处理" lists, answered here
//     or there, the other following). Where it passes from
//     one session to another stands a line "会话：标题 · 时间" whose title
//     opens that session by itself, on its raw record (planner_chat.js: the
//     expert's view). The latest page comes first; scrolling to the top
//     brings the page before, and while the page is visible the news is
//     asked from one mark (with the gateway's hold: a reply shows once its
//     turn ended, at the time it was written, so it is placed by time, not
//     appended);
//   - the input box (planner_chat.js setThingTarget) reads "对「名字」说…"
//     and sends to POST /api/planner/fronts/send: the gateway picks the
//     session, reopening one put away. What you said shows at once; when no
//     session could take it the gateway hands it to the Planner and keeps
//     the words with the line (a 'handed' entry of the conversation, so a
//     page opened later shows them too): your bubble, and a line saying
//     where it went, with the way to the Planner's conversation.
//
// Beside the column stands the line's panel (#pl-panel), opened and closed
// from the header and remembered on this device (closed by default under
// PANEL_MIN_PX; a phone opens it over the page from the "⋯" menu): 未了 and
// 会话 are the ledger's (fronts.js mountThingPanel), 产出 the outputs of its
// sessions (GET /api/sessions/outputs, each session's own list), each
// previewed in the workbench, whose other tabs then describe that session;
// 活动 what was done for the line behind your back, the latest first (GET
// /api/planner/fronts/activity: the Planner's notes, the ledger's writes,
// questions, dispatches and reports, what custody sent for you, tasks
// marked done and put away), read while that tab shows.
//
// What the page shows of a line it tells as a session view would: a result
// is looked at once its session's latest entry is on screen (§15.12 ④,
// D136), and a question card not answered keeps custody from answering it
// for you (custody.js shownSession reads the cards here).
//
// A question card belongs to the session that asked: the cards of several
// sessions share the stream, so which are answered is read per session,
// and a message to one session locks only its own.
//
// The line is of the node whose Planner the page shows (planner_host.js,
// D153): its conversation, what is said to it and what was done for it go
// to that node's own handlers (plannerAPI), its sessions' outputs are read
// and previewed on that node, and switching to another node's Planner
// closes it (planner_chat.js). A message forwarded to a node carries no
// attachment, as one to its Planner carries none.
// Layering: planner_view.js imports this; nothing here imports it back.
import { NZ_CONTRACT } from './contract.js';
import { transcript, ui } from './state.js';
import { esc, escAttr, fetchJSON, nzBus, registerActions, showToast } from './nz_util.js';
import { eventHtml, withoutGatewayNote } from './event_render.js';
import { plannerNoteHtml } from './session_notes.js';
import { hydrateAskAnsweredFromHistory, lockRenderedAskCards } from './ask_card.js';
import { renderMd, runPendingAsync } from './render_md.js';
import { decisionActsHtml, firstSentence, sessionTitle } from './planner_cards.js';
import { REPORT_WORD, isRunningTask, refreshTasks, seenTask, taskOf } from './tasks.js';
import { frontCounts, frontsWritable, mountThingPanel, showThingPanel, thingInfo } from './fronts.js';
import { clearPending, closePlannerSession, repaintComposer, setThingTarget, showPlannerHome, showPlannerLeft } from './planner_chat.js';
import { hostName, hostRemote, isLocalNode, nodeAPI, plannerAPI, plannerHost } from './planner_host.js';
import { followPane, notePane, paneFollows, placedPane, settlePane } from './scroll_follow.js';
import { EVENT_DIVIDER_GAP_MS, coverView, formatAbsTime, formatTimeFull, formatTimeShort, isMobile, timeDividerHtml } from './utilities.js';
import { isPreviewableOutput, mimeForPath, outputRowsHtml, rowKeys } from './file_rows.js';
import { openFilePreview } from './file_refs.js';
import { followPlannerSubject, previewRef } from './workbench_panes.js';
import { lsGet, lsSet } from './platform.js';
import { light } from './notify.js';

// POLL_MS is how often the news is asked while the conversation is in view;
// SEND_MS how long a message may take to be accepted (reopening a session
// put away waits its turn at the gateway, well past fetchJSON's default).
const POLL_MS = 3000;
const SEND_MS = 60000;
// STALE_MS: news not asked for this long (a hidden tab, a session read over
// the line) is not asked from the old mark. A running session's news comes
// from its in-memory record, which holds its latest entries only: what it
// wrote meanwhile may have left it, so the latest page is read anew.
const STALE_MS = 120000;
// OLDER_EDGE_PX: scrolled to within this of its top the stream loads the
// page before the oldest shown; a failed read is tried again no sooner than
// OLDER_RETRY_MS.
const OLDER_EDGE_PX = 80;
const OLDER_RETRY_MS = 5000;
// PANEL_KEY keeps whether the panel is open on this device; with nothing
// kept it is open on a window at least PANEL_MIN_PX wide.
const PANEL_KEY = 'plannerPanel';
const PANEL_MIN_PX = 1280;
// PANEL_ALONE_PX: up to this width the open panel takes the left column's
// place (views.css).
const PANEL_ALONE_PX = 1000;
// OUTPUTS_MS is how long after a session's turn ended its outputs are read
// again: the turn-end scan that lists them runs off the read loop.
// OUTPUTS_AT_ONCE is how many sessions' lists are read at a time.
const OUTPUTS_MS = 1500;
const OUTPUTS_AT_ONCE = 4;
// REPORT_FENCE_RE finds the lines a report block may open with; the last
// one is the block the gateway read (planner/action ParseReport).
const REPORT_FENCE_RE = /^[ \t]*`{3,}[ \t]*naozhi-report[ \t]*$/gm;
// HANDED is the route of a message no session could take, and the kind of
// the conversation's entry that keeps it: it went to the Planner with the
// line named.
const HANDED = 'handed';
// QUESTION is the kind of the entry that is the Planner's question to you
// about the line: an inbox item, of no session.
const QUESTION = 'question';
// ASK_WHY is the reason a question's card carries when the Planner gave
// none: the card's own label says as much.
const ASK_WHY = 'Planner 问你';
// ACT_MS is the least time between two reads of 活动 that nobody asked for
// (the ledger painted again, a turn ended): one that comes sooner waits
// for it.
const ACT_MS = 5000;
// ACT_WORD names each kind of thing done (planner/note ActKind).
const ACT_WORD = { note: '旁注', ledger: '台账', ask: '要你处理', dispatch: '派出', report: '汇报', custody: '托管', task: '任务', reap: '收起', handed: '续派' };
// GONE is said of a line asked for that the ledger does not list.
const GONE = '这件事已经结束，或不在台账里';
// SKEW_MS is how far apart this browser's clock and the gateway's may be
// (the gateway may be another machine): a message of the words just sent,
// logged within it before the send by the page's clock, is that message.
const SKEW_MS = 120000;

const $ = (id) => document.getElementById(id);

// th is the line shown: id '' for none.
const th = {
  id: '',
  name: '',
  // target is what the input box was pointed at for the line (planner_chat.js
  // setThingTarget); its name follows the ledger's.
  target: null,
  gen: 0, // bumped by every opening and closing: an answer of before is dropped
  // seen are the entries placed, by entryId: the mark's own millisecond and
  // a late reply are given again.
  seen: new Set(),
  // byKey are the record's entries taken, by session, in time order: which
  // question cards were answered is read from each session's own.
  byKey: new Map(),
  mark: 0, // what the next news is asked from
  hold: 0, // the gateway's hold, given back with the mark
  readAt: 0, // when the conversation was last read up to the mark
  // sessions are the keys of the line's sessions the conversation was read
  // for, null before the ledger named them.
  sessions: null,
  before: 0, // the cursor of the page before the oldest shown
  more: false,
  loading: false, // the first page is being read
  polling: false,
  older: false, // an older page is being read
  olderRetryAt: 0,
  timer: 0,
  // locate is the session to bring into view once the first page is in.
  locate: '',
  // outByKey are the outputs read, by session; outputs the line's sessions'
  // among them, newest first; outFailed the sessions whose list could not
  // be read; outLater the ones to read again once their turn's scan ran.
  outByKey: new Map(),
  outputs: [],
  outFailed: new Set(),
  outLater: new Set(),
  // outReading: lists are being read; outNext what a read asked for
  // meanwhile reads once they are in ('' for none).
  outReading: false,
  outNext: '',
  outputsTimer: 0,
  // acts is what was done for the line as last read, null before a read;
  // actFailed a read that failed; actAt when it was last read; actReading
  // a read under way, actAgain one asked for meanwhile; actTimer the read
  // put off to ACT_MS after the last.
  acts: null,
  actFailed: false,
  actAt: 0,
  actReading: false,
  actAgain: false,
  actTimer: 0,
};

// seenTried are the results a mark was sent for, by session: the result's
// time. One mark a result: a mark that failed leaves it new, and the list
// read after the failure would send the next one at once, without end.
const seenTried = new Map();

// tab is the panel's tab shown; panelOpen whether the panel is open for
// the lines shown (a phone starts closed each time, and keeps nothing).
const TABS = ['items', 'sess', 'out', 'act'];
let tab = 'items';
let panelOpen = false;

const stream = () => $('pl-thing-stream');
const scroller = () => $('pl-thing-events');

// info is what the ledger last read says of the line shown, null when it
// lists it no longer.
const info = () => (th.id ? thingInfo(th.id) : null);
const members = () => { const f = info(); return f ? f.members : []; };

// inView reports whether the conversation is what the page shows now: not
// under a session opened over it, not in a hidden tab, not off the page.
function inView() {
  return !!th.id && !document.hidden && ui.activeView === 'planner' && !!$('pl-thing')?.getClientRects().length;
}

// ---- entries ----

// entryId names an entry for the dedup: a note by its own ID, words handed
// to the Planner by their time, the Planner's question by its item and
// whether it is open, a record's entry by its session and uuid.
function entryId(e) {
  if (e.kind === 'note') return 'n ' + ((e.note && e.note.id) || e.time);
  if (e.kind === HANDED) return 'h ' + e.time;
  // A question comes again once it closed: as it then stands it is another
  // entry, which takes the open card's place (render).
  if (e.kind === QUESTION) return 'q ' + ((e.item && e.item.id) || e.time) + ' ' + ((e.item && e.item.state) || '');
  const ev = e.event || {};
  return e.key + ' ' + (ev.uuid || e.kind + ':' + e.time);
}

// said is what a record's entry says.
const said = (ev) => (ev && (ev.detail || ev.summary)) || '';

// itemRef is an inbox item's ID as "要你处理" names it (planner_view.js):
// its own on this node, "<node>|<id>" for the item of another node's
// Planner. The question cards here answer and are held by it.
const itemRef = (id) => (isLocalNode(plannerHost.node) ? id : plannerHost.node + '|' + id);

// reportBody is a reply's text before the report block that ends it.
function reportBody(text) {
  let at = -1;
  for (const m of text.matchAll(REPORT_FENCE_RE)) at = m.index;
  return at < 0 ? text : text.slice(0, at).trimEnd();
}

// reportHtml is a dispatched session's report under the reply it ended: its
// state's word, its conclusion (left out where the reply's own text is
// only that), what it still has left.
function reportHtml(r, withSummary) {
  const left = Array.isArray(r.left) ? r.left.filter((x) => typeof x === 'string' && x) : [];
  return '<div class="tt-report" data-state="' + escAttr(r.state || '') + '"><span class="tt-report-k">汇报' + (REPORT_WORD[r.state] ? ' · ' + esc(REPORT_WORD[r.state]) : '') + '</span>' +
    (withSummary ? esc(r.summary || '') : '') +
    (left.length ? '<ul aria-label="还剩下的">' + left.map((x) => '<li>' + esc(x) + '</li>').join('') + '</ul>' : '') + '</div>';
}

// wordsOf is what you said in entry e: a session's record holds it, or the
// line's own for one handed to the Planner.
const wordsOf = (e) => (e.kind === HANDED ? e.text || '' : said(e.event));

// cutHtml says an entry is only the head of what was said: the record keeps
// no more of a long text, so nothing on the page has the rest. The session
// itself, opened on its raw record, is where what it went on to do shows.
function cutHtml(e) {
  return '<div class="tt-cut">这段话很长，这里只有开头。<button type="button" class="pl-link" data-action="planner-open-session" data-key="' + escAttr(e.key) +
    '" data-thing="' + escAttr(th.id) + '" data-raw="1" title="打开这个会话，连工具调用一起看">打开这个会话</button></div>';
}

// briefHtml is what the Planner told a session it dispatched: a card
// folded to its goal, never your bubble.
function briefHtml(e) {
  const text = withoutGatewayNote(said(e.event)).trim();
  return '<details class="tt-brief"><summary title="' + escAttr(formatTimeFull(e.time)) + '"><span class="tt-brief-k">Planner 交代</span>' +
    '<span class="tt-brief-goal">' + esc(firstSentence(text.replace(/\s+/g, ' '))) + '</span></summary>' +
    '<div class="md">' + renderMd(text) + (e.cut ? cutHtml(e) : '') + '</div></details>';
}

// noteHtml is a side note the Planner wrote on a session, as the session's
// own view shows it (session_notes.js): its words, what it goes by, 没用.
function noteHtml(e) {
  const n = e.note || {};
  return plannerNoteHtml({ id: n.id || '', text: n.text, why: n.why, useless: n.useless, ms: e.time }, { action: 'thing-note-useless', key: e.key });
}

// handedHtml is a message of yours the gateway handed to the Planner (the
// line keeps it: no session's record does): your bubble, and the line
// saying where it went. Words with nothing typed came with files only.
function handedHtml(h) {
  const text = h.text || '（附件）';
  return '<div class="tt-handed">' + eventHtml({ type: 'user', time: h.time, detail: text, summary: text }, { key: 'planner:main' }) +
    '<div class="tt-sys" role="note">这件事没有能接着聊的会话，这句话已交给 Planner 续派' +
    '<button type="button" class="pl-link" data-action="thing-open" data-id="">去 Planner 总览看它怎么接 ›</button></div></div>';
}

// questionHtml is the Planner's question to you about the line, as its
// card in "要你处理": the question, why the first answer is the one the
// Planner would pick, and the answers, which answer as that card's do (one
// item, POST /api/inbox/decide). Closed, it says how: what you picked, why
// it expired, or that it was closed unanswered.
function questionHtml(e) {
  const it = e.item || {};
  const why = it.why && it.why !== ASK_WHY ? it.why : '';
  let end = '';
  if (it.state !== 'open') {
    const answer = it.decision && it.decision.answer;
    end = answer ? '<b>你选了</b>' + esc(answer) : it.closed_why ? esc('没有回答：' + it.closed_why) : '已关闭，没有回答';
  }
  const ref = itemRef(it.id || '');
  return '<div class="tt-q" data-item="' + escAttr(ref) + '" data-state="' + (it.state === 'open' ? 'open' : 'closed') + '">' +
    '<div class="pl-card pl-k-question" role="group" aria-label="' + escAttr('Planner 问你：' + (it.title || '')) + '">' +
      '<div class="pl-card-top"><span class="pl-kind">Planner 问你</span>' +
        '<span class="pl-wait" title="' + escAttr(formatAbsTime(e.time)) + '">' + esc(formatTimeShort(e.time)) + '</span></div>' +
      '<div class="pl-card-title">' + esc(it.title || '') + '</div>' +
      (why ? '<div class="pl-card-why" title="' + escAttr(why) + '">' + esc(why) + '</div>' : '') +
      (end ? '<div class="tt-q-done">' + end + '</div>' : decisionActsHtml(Object.assign({}, it, { id: ref }))) +
    '</div></div>';
}

// entryEl is an entry's element, null for one that shows nothing. Each
// carries the session it is of (data-key), its time and its entryId; a
// question card names its session for its answer (ask_card.js).
function entryEl(e) {
  let html = '';
  let extra = '';
  if (e.kind === 'note') html = noteHtml(e);
  else if (e.kind === 'brief') html = briefHtml(e);
  else if (e.kind === HANDED) html = handedHtml(e);
  else if (e.kind === QUESTION) html = e.item ? questionHtml(e) : '';
  else if (e.event) {
    let ev = e.event;
    if (e.kind === 'report' && e.report) {
      const body = reportBody(said(ev));
      ev = Object.assign({}, ev, { detail: body || e.report.summary || '', summary: '' });
      extra = reportHtml(e.report, !!body);
    }
    if (e.cut) extra += cutHtml(e);
    html = eventHtml(ev, { key: e.key, node: plannerHost.node });
  }
  if (!html) return null;
  const t = document.createElement('template');
  t.innerHTML = html;
  const el = t.content.firstElementChild;
  if (!el) return null;
  el.classList.add('tt-e');
  el.dataset.key = e.key || '';
  el.dataset.time = String(e.time || 0);
  el.dataset.eid = entryId(e);
  if (e.kind === 'ask') { el.dataset.askKey = e.key; el.dataset.askNode = plannerHost.node; }
  if (extra) {
    const content = el.querySelector('.event-content');
    const own = content && content.querySelector(':scope > .event-copy-btn, :scope > .event-ask-btn');
    if (own) own.insertAdjacentHTML('beforebegin', extra);
    else if (content) content.insertAdjacentHTML('beforeend', extra);
  }
  return el;
}

// titleOf is how a session reads in a separator: as the entry names it,
// else as the ledger lists it, else as the page names any session.
function titleOf(key, title) {
  return title || members().find((m) => m.key === key)?.title || sessionTitle(key);
}

// sepEl is the line where the conversation passes to session key, at time.
function sepEl(key, title, time) {
  const el = document.createElement('div');
  el.className = 'tt-sep tt-lead';
  el.dataset.lead = 'sep ' + key;
  el.setAttribute('role', 'separator');
  el.innerHTML = '<span>会话：</span><button type="button" class="pl-link" data-action="planner-open-session" data-key="' + escAttr(key) +
    '" data-thing="' + escAttr(th.id) + '" data-raw="1" title="打开这个会话，连工具调用一起看">' + esc(titleOf(key, title)) + '</button>' +
    '<span class="tt-sep-at" title="' + escAttr(formatAbsTime(time)) + '">· ' + esc(formatTimeShort(time)) + '</span>';
  return el;
}

// lay puts before each entry what leads it: the separator where the session
// changes (and before the first), a time divider where a session's own
// entries are far apart. Only what changed is touched, so a control inside
// an entry keeps its state and the focus.
function lay() {
  const box = stream();
  if (!box) return;
  let prevKey = null;
  let prevTime = 0;
  for (const el of [...box.querySelectorAll(':scope > .tt-e')]) {
    const key = el.dataset.key;
    const time = Number(el.dataset.time || 0);
    let want = '';
    // A message handed to the Planner is of no session: it stands apart.
    if (key && key !== prevKey) want = 'sep ' + key;
    else if (time && prevTime && time - prevTime >= EVENT_DIVIDER_GAP_MS) want = 'div';
    const cur = el.previousElementSibling && el.previousElementSibling.matches('.tt-lead') ? el.previousElementSibling : null;
    if ((cur ? cur.dataset.lead : '') !== want) {
      if (cur) cur.remove();
      if (want === 'div') {
        el.insertAdjacentHTML('beforebegin', timeDividerHtml(time));
        const d = el.previousElementSibling;
        d.classList.add('tt-lead');
        d.dataset.lead = 'div';
      } else if (want) el.before(sepEl(key, el.dataset.title || '', time));
    }
    prevKey = key;
    prevTime = time;
  }
  // A lead whose entry went (none does today) would stand alone.
  box.querySelectorAll(':scope > .tt-lead').forEach((l) => { if (!l.nextElementSibling || !l.nextElementSibling.matches('.tt-e')) l.remove(); });
  // 撤回 takes back the latest answer custody gave a session: it stays on
  // that one of each session, where a session's own view keeps it on the
  // pane's last (views.css).
  const answers = [...box.querySelectorAll(':scope > .tt-e.custody-suggested-msg')];
  const latest = new Map(answers.map((el) => [el.dataset.key, el]));
  for (const el of answers) el.classList.toggle('tt-undo', latest.get(el.dataset.key) === el);
}

// place puts el among the entries by its time: after the last one no later
// than it. News comes at the end but for a late reply, which is given at
// the time it was written.
function place(box, el) {
  const t = Number(el.dataset.time || 0);
  const kids = box.querySelectorAll(':scope > .tt-e');
  for (let i = kids.length - 1; i >= 0; i--) {
    if (Number(kids[i].dataset.time || 0) <= t) { kids[i].after(el); return; }
  }
  if (kids.length) (kids[0].previousElementSibling?.matches('.tt-lead') ? kids[0].previousElementSibling : kids[0]).before(el);
  else box.prepend(el);
}

// answered marks the question cards of session key that were answered, and
// returns their tool_use IDs. A card is answered by a later message in its
// own session — yours, or the one custody sent by the recommended option
// (an 'answer' entry, which shows on its card with 撤回 and as no bubble) —
// and the card then says what was picked; or by that session having ended
// another turn since: the turn that asked goes on to a last reply of its
// own (the CLI answers the tool itself), so the second reply after a card
// is a turn an answer started that the conversation does not hold.
// Another session's entry answers nothing.
function answered(key) {
  const list = th.byKey.get(key) || [];
  hydrateAskAnsweredFromHistory(list.map((e) => e.event));
  const done = new Set();
  list.forEach((e, i) => {
    const tuid = e.kind === 'ask' && e.event.ask_question && e.event.ask_question.tool_use_id;
    if (!tuid) return;
    const later = list.slice(i + 1);
    if (later.some((x) => x.event.type === 'user') || later.filter((x) => x.kind === 'reply' || x.kind === 'report').length > 1) {
      transcript.askAnswered.add(tuid);
      done.add(tuid);
    }
  });
  return done;
}

// take admits a page's entries not placed yet, the record's ones into
// their session's list, and returns them.
function take(entries) {
  const fresh = [];
  for (const e of entries) {
    if (!e || !e.kind) continue;
    const id = entryId(e);
    if (th.seen.has(id)) continue;
    th.seen.add(id);
    fresh.push(e);
    if (!e.event || !e.key) continue;
    const list = th.byKey.get(e.key) || [];
    list.push(e);
    list.sort((a, b) => a.time - b.time);
    th.byKey.set(e.key, list);
  }
  return fresh;
}

// render places fresh entries in the stream and lays their leads again.
// It returns the keys of the sessions whose records brought something.
function render(fresh) {
  const box = stream();
  if (!box) return [];
  const keys = [...new Set(fresh.filter((e) => e.event && e.key).map((e) => e.key))];
  const done = new Map(keys.map((key) => [key, answered(key)]));
  for (const e of fresh) {
    const el = entryEl(e);
    if (!el) continue;
    if (e.title) el.dataset.title = e.title;
    // A question that closed stands where it stood open.
    const was = e.kind === QUESTION ? box.querySelector(':scope > .tt-q[data-item="' + CSS.escape(el.dataset.item) + '"]') : null;
    if (was) was.replaceWith(el);
    else place(box, el);
  }
  holdQuestions();
  // A card already on screen that what came answered locks: only the
  // cards of the session it came to.
  for (const [key, tuids] of done) {
    if (tuids.size) lockRenderedAskCards(box, undefined, (card) => card.dataset.askKey === key && tuids.has(card.dataset.toolUseId));
  }
  lay();
  runPendingAsync();
  return keys;
}

// listed are the refs of the items "要你处理" lists ('inbox:items',
// planner_view.js): an item answered or closed there — or here, the request
// still out — is off it at once. wasListed are the ones it ever listed: a
// question the conversation's news brought ahead of the list is not off it.
// answering are the ones an answer was picked for here, until the list
// holds them again: the list may not have listed the card yet (without a
// socket it reads on its own beat), and a second click on it would be told
// the item is closed already.
let listed = new Set();
const wasListed = new Set();
const answering = new Set();

// holdQuestions keeps the open question cards with "要你处理": one whose
// item the list held and holds no longer, or whose answer was picked here,
// was answered or closed (its answer may still be on its way), so its
// answers are held until the conversation's news brings it closed, or the
// list holds it again (the answer did not go through). It returns whether
// any is held.
function holdQuestions() {
  const box = stream();
  if (!box) return false;
  let held = false;
  for (const el of box.querySelectorAll(':scope > .tt-q[data-state="open"]')) {
    const off = answering.has(el.dataset.item) || (wasListed.has(el.dataset.item) && !listed.has(el.dataset.item));
    held = held || off;
    for (const b of el.querySelectorAll('.pl-card-acts button')) b.disabled = off;
  }
  return held;
}

// emptyHtml is what the stream says with nothing to show.
function emptyHtml(sessions) {
  return sessions
    ? '<div class="pl-empty">还没有记录<span>这件事的会话还没有说过话</span></div>'
    : '<div class="pl-empty">还没有会话；在下面说一句，Planner 会接着办</div>';
}

// paintEmpty writes or takes away the empty conversation's text.
function paintEmpty(sessions) {
  const box = stream();
  if (!box) return;
  const has = !!box.querySelector(':scope > .tt-e, :scope > .pl-pending');
  const empty = box.querySelector(':scope > .pl-empty');
  if (has) { empty?.remove(); return; }
  const html = emptyHtml(sessions);
  if (!empty || empty.outerHTML !== html) box.innerHTML = html;
}

// ---- reading ----

const talkURL = (q) => plannerAPI(NZ_CONTRACT.API.planner_fronts_talk) + '?id=' + encodeURIComponent(th.id) + q;

// load reads the latest page and paints the conversation anew. keep: a line
// already shown is read again (STALE_MS, a session joined it), its reader
// left where they were reading rather than put at the latest.
async function load(keep) {
  const gen = th.gen;
  th.loading = true;
  let res;
  try {
    res = await fetchJSON(talkURL(''), { timeoutMs: 15000 });
  } catch (e) {
    if (gen !== th.gen) return;
    th.loading = false;
    // A read again that failed leaves what is shown; the next tick tries.
    if (keep && th.mark) return;
    const box = stream();
    if (box) {
      box.innerHTML = e && e.status === 404
        ? '<div class="pl-empty">这件事不在台账里了<span>它已经结束，或被改了名字</span></div>'
        : '<div class="pl-empty pl-stream-fail">读不到这件事的对话，稍后自动重试</div>';
    }
    return;
  }
  if (gen !== th.gen) return;
  th.loading = false;
  th.mark = Number(res.mark) || 0;
  th.hold = Number(res.hold) || 0;
  th.before = Number(res.before) || 0;
  th.more = !!res.has_more && !!th.before;
  th.readAt = Date.now();
  const box = stream();
  const pane = scroller();
  if (!box || !pane) return;
  notePane(pane);
  const fromEnd = keep && !paneFollows(pane) ? pane.scrollHeight - pane.scrollTop : 0;
  const pending = box.querySelector(':scope > .pl-pending');
  const shown = th.seen;
  box.innerHTML = '';
  th.seen = new Set();
  th.byKey = new Map();
  const entries = Array.isArray(res.entries) ? res.entries : [];
  render(take(entries));
  // The stand-in of a message just sent stays until the record holds the
  // message (a session's, or the line's own for one handed to the Planner):
  // read with this page, it would show twice. The send's time is this
  // browser's and the record's the gateway's: the same words logged a
  // little before the send (SKEW_MS) are the message too. Not an entry the
  // stream already showed beside the stand-in, though: that is an earlier
  // message, of the same words when they were said twice.
  const sentAt = pending ? Number(pending.dataset.at) || 0 : 0;
  const sent = pending ? (pending.querySelector('.event-content')?.textContent || '').trim() : '';
  const isSent = (e) => e && (e.kind === 'user' || e.kind === HANDED) && !shown.has(entryId(e)) &&
    (e.time >= sentAt || (e.time >= sentAt - SKEW_MS && wordsOf(e).trim() === sent));
  if (pending && entries.some(isSent)) pending.dataset.logged = '1';
  else if (pending) box.append(pending);
  paintEmpty(Array.isArray(res.sessions) ? res.sessions.length > 0 : members().length > 0);
  if (fromEnd) {
    pane.scrollTop = Math.max(0, pane.scrollHeight - fromEnd);
    placedPane(pane);
  } else {
    followPane(pane);
    if (!keep) reveal();
  }
  seeResults();
  if (nearTop()) loadOlder();
}

// poll asks what came since the mark, and goes on while the answer says
// more remains; then the results now on screen are looked at. A first page
// that failed is read again instead, and so is a conversation whose news
// was not asked for long (STALE_MS).
async function poll() {
  if (!th.id || th.polling || th.loading) return;
  if (!th.mark) { load(); return; }
  if (Date.now() - th.readAt > STALE_MS) { load(true); return; }
  const gen = th.gen;
  th.polling = true;
  try {
    for (let more = true; more;) {
      const res = await fetchJSON(talkURL('&after=' + th.mark + (th.hold ? '&hold=' + th.hold : '')), { timeoutMs: 15000 });
      if (gen !== th.gen) return;
      const fresh = take(Array.isArray(res.entries) ? res.entries : []);
      const moved = Number(res.mark) > th.mark;
      th.mark = Number(res.mark) || th.mark;
      th.hold = Number(res.hold) || 0;
      th.readAt = Date.now();
      // An answer that neither moved the mark nor brought anything ends
      // the round, whatever it says of more.
      more = !!res.has_more && (moved || fresh.length > 0);
      if (!fresh.length) continue;
      const box = stream();
      const pane = scroller();
      if (!box || !pane) return;
      notePane(pane);
      box.querySelector(':scope > .pl-empty')?.remove();
      // Your message is in the record now (a session's, or the line's own
      // for one handed to the Planner): its stand-in goes.
      const mine = fresh.filter((e) => e.kind === 'user' || e.kind === HANDED);
      if (mine.length) clearPending(box, mine.map((e) => ({ text: wordsOf(e), time: e.time })));
      render(fresh);
      settlePane(pane);
      // A turn that ended may have written something.
      outputsLater(fresh.filter((e) => e.kind === 'reply' || e.kind === 'report').map((e) => e.key));
      // And what came is often something done for the line.
      readActivity();
    }
  } catch {
    // The next tick asks again from the same mark.
  } finally {
    if (gen === th.gen) th.polling = false;
  }
  if (gen === th.gen) seeResults();
}

// nearTop reports whether the stream shows its top, or does not scroll.
function nearTop() {
  const pane = scroller();
  return !!pane && pane.offsetParent !== null && pane.scrollTop < OLDER_EDGE_PX;
}

// loadOlder puts the page before the oldest shown above it, the reader
// kept on what they were reading, and goes on while the top still shows.
async function loadOlder() {
  if (!th.id || !th.more || th.older || th.loading || Date.now() < th.olderRetryAt) return;
  const gen = th.gen;
  th.older = true;
  try {
    const res = await fetchJSON(talkURL('&before=' + th.before), { timeoutMs: 15000 });
    if (gen !== th.gen) return;
    const fresh = take(Array.isArray(res.entries) ? res.entries : []);
    const next = Number(res.before) || 0;
    // A page that brought nothing new, or no cursor on, ends the paging.
    th.more = !!res.has_more && fresh.length > 0 && next > 0 && next < th.before;
    th.before = next || th.before;
    const pane = scroller();
    if (!pane || !fresh.length) return;
    const fromBottom = pane.scrollHeight - pane.scrollTop;
    render(fresh);
    pane.scrollTop = pane.scrollHeight - fromBottom;
    placedPane(pane);
  } catch {
    th.olderRetryAt = Date.now() + OLDER_RETRY_MS;
    return;
  } finally {
    if (gen === th.gen) th.older = false;
  }
  if (nearTop()) loadOlder();
}

// lastOf is the latest entry of session key the stream shows, null for none.
function lastOf(key) {
  const els = stream()?.querySelectorAll(':scope > .tt-e[data-key="' + CSS.escape(key) + '"]');
  return els && els.length ? els[els.length - 1] : null;
}

// onScreen reports whether el shows in the stream's pane.
function onScreen(el) {
  const pane = scroller();
  if (!pane || !el) return false;
  const p = pane.getBoundingClientRect();
  const r = el.getBoundingClientRect();
  return r.bottom > p.top && r.top < p.bottom;
}

// unseen reports whether session key has a result not looked at, as 任务
// last read it.
const unseen = (key) => !!taskOf(key)?.new;

// reveal brings into view, once, what the line was opened for: the latest
// entry of the session asked for (th.locate: a card of 要你处理 opens the
// line on the session that asked), lit; with none asked for, the earliest
// result not looked at that the latest screen does not show, so that
// reading on from it passes the ones after it.
function reveal() {
  const key = th.locate;
  th.locate = '';
  let el = key ? lastOf(key) : null;
  if (!key) {
    el = members().filter((m) => unseen(m.key)).map((m) => lastOf(m.key)).filter((x) => x && !onScreen(x))
      .sort((a, b) => Number(a.dataset.time) - Number(b.dataset.time))[0];
  }
  if (!el) return;
  el.scrollIntoView({ block: key ? 'center' : 'start' });
  placedPane(scroller());
  light(el, '#pl-thing-stream > .tt-e.inbox-lit', '');
}

// seeResults marks looked at the new results of the line's sessions that
// the conversation has on screen: a result is its session's latest entry
// (§15.12 ④; D136 keeps a session whose result was not looked at from
// being put away, so one further up than the reader went stays new). A
// session with nothing in the conversation has nothing to bring on screen:
// the line opened is the look. Each result is marked once (seenTried).
function seeResults() {
  if (!inView() || th.loading) return;
  for (const m of members()) {
    const t = taskOf(m.key);
    if (!t || !t.new) continue;
    const at = t.result_at || '';
    if (seenTried.get(m.key) === at) continue;
    const el = lastOf(m.key);
    if (el && !onScreen(el)) continue;
    seenTried.set(m.key, at);
    seenTask(m.key);
  }
}

// ---- the header and its menu ----

// running is the session of the line 停止 stops: the one last active among
// those the ledger says have a turn or background work under way, and that
// 任务 can stop (a dispatched one in progress).
function running() {
  const m = members().find((x) => x.status === 'running' && isRunningTask(x.key));
  return m ? m.key : '';
}

function paintHead() {
  if (!th.id) return;
  const f = info();
  const name = $('pl-thing-name');
  const where = $('pl-thing-where');
  const title = f ? f.name : th.name;
  if (name && name.textContent !== title) { name.textContent = title; name.title = title; }
  // Another node's line says whose it is: what is said and edited here
  // goes to that machine, and the Planner's own header, which names it, is
  // not showing.
  const host = $('pl-thing-host');
  if (host) {
    const on = hostName();
    if (host.textContent !== on) host.textContent = on;
    host.hidden = !on;
  }
  const line = f ? [f.state, f.next ? '→ ' + f.next : ''].filter(Boolean).join(' ') : '';
  if (where && where.textContent !== line) { where.textContent = line; where.title = line; }
  const stop = $('pl-thing-stop');
  if (stop) {
    const key = running();
    stop.dataset.id = key;
    stop.hidden = !key;
    stop.title = key ? '停止「' + titleOf(key, '') + '」正在做的事' : '';
  }
  const tools = $('pl-thing-tools');
  if (tools) {
    const html = '<div class="pl-tool pl-panel-tool"><button type="button" class="pl-link" data-action="thing-panel">未了 · 会话 · 产出 · 活动 ›</button></div>' +
      (f && f.writable ? '<div class="pl-tool"><button type="button" class="pl-link" data-action="front-close" data-id="' + escAttr(th.id) + '" title="这件事结束了；以后再提到它会重新打开">结束这件事</button></div>' : '') +
      '<div class="pl-tool"><button type="button" class="pl-link" data-action="thing-open" data-id="">回到 Planner 总览</button></div>';
    if (tools.innerHTML !== html) tools.innerHTML = html;
  }
}

// blocked is why this page may not speak to the line, '' when it may: the
// ledger read says whether its gateway takes a message to a line from here
// (a node of an older version takes none from another machine's page).
function blocked() {
  if (frontsWritable()) return '';
  return '这个页面只能看这件事的对话' + (hostRemote() ? '：' + hostName() + ' 上的 naozhi 版本较旧，升级后才能从这里对它说话' : '');
}

// ---- sending ----

// send takes what the input box sent to line id of node. Sent or reopened, a
// session's record soon holds it; handed to the Planner, the line's own
// does (the gateway journals the words with the line). Either way the news
// brings it, and takes the stand-in bubble away.
async function send(id, node, text, fileIDs, sendID) {
  const body = { id, text };
  if (sendID) body.send_id = sendID;
  if (fileIDs.length) body.file_ids = fileIDs;
  await fetchJSON(nodeAPI(node, NZ_CONTRACT.API.planner_fronts_send), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: SEND_MS,
  });
  // The session takes a turn on it: the row's word and the tasks follow.
  refreshTasks();
  if (th.id === id) poll();
}

// ---- the panel ----

// panelWanted is whether the panel is open for a line just shown: as this
// device last left it, else by the window's width; a phone opens it only
// from the menu. So does a window where the left column yields to it
// (views.css): the row just chosen there would go with the column.
function panelWanted() {
  if (isMobile() || window.innerWidth <= PANEL_ALONE_PX) return false;
  const kept = lsGet(PANEL_KEY, null);
  return kept === null ? window.innerWidth >= PANEL_MIN_PX : !!kept;
}

function paintPanel() {
  const el = $('pl-panel');
  if (!el) return;
  const open = !!th.id && panelOpen;
  el.hidden = !open;
  // An open workbench takes the panel's place on a window too narrow for
  // both (views.css): the button then says the panel is not showing, and
  // waits, rather than flip a choice whose effect cannot be seen.
  const away = open && getComputedStyle(el).display === 'none';
  const btn = $('pl-panel-b');
  if (btn) {
    btn.setAttribute('aria-pressed', open && !away ? 'true' : 'false');
    btn.disabled = away;
    btn.title = away ? '工作台开着时面板先让出来；关掉工作台它回来' : '这件事的未了事项、会话、产出与活动';
  }
  for (const t of TABS) {
    const b = $('pl-tab-' + t);
    // One tab stop, the arrows move among them (the tablist's keys).
    if (b) { b.setAttribute('aria-selected', t === tab ? 'true' : 'false'); b.tabIndex = t === tab ? 0 : -1; }
    const pane = $('pl-panel-' + t);
    if (pane) pane.hidden = t !== tab;
  }
}

// showTab shows tab t of the panel; 产出 reads its sessions' lists again,
// 活动 what was done.
function showTab(t) {
  tab = TABS.includes(t) ? t : 'items';
  paintPanel();
  if (tab === 'out') readOutputs('all');
  if (tab === 'act') readActivity(true);
}

// setCount writes how many a tab holds beside its name, none for zero.
function setCount(t, n) {
  const el = $('pl-tab-' + t)?.querySelector('.tk-n');
  const text = n ? String(n) : '';
  if (el && el.textContent !== text) el.textContent = text;
}

// The ledger painted again: the tabs it fills count what they hold, and
// what the header and the input box say of the line follows.
function onLedger(counts) {
  setCount('items', counts.items);
  setCount('sess', counts.sessions);
  // 未了 counts the line's open items and its promises not done, as its row
  // in the left column does: the tab says which, as the row does.
  const items = $('pl-tab-items');
  if (items && items.title !== (counts.itemsTip || '')) items.title = counts.itemsTip || '';
  if (!th.id) return;
  // The line ended (结束 here or in the left column) or a ledger read lists
  // it no more: nothing is left to speak to. A ledger not read (a blip, the
  // page just opened) says nothing of it. A session being read over it
  // stays open, by itself.
  if (!info() && frontCounts().known) {
    if ($('pl-sess') && !$('pl-sess').hidden) close(true);
    else showPlannerHome();
    return;
  }
  const f = info();
  if (f) {
    // Renamed: the input box, and the breadcrumb of a session opened over
    // the line, say its name as it is now.
    th.name = f.name;
    if (th.target) th.target.name = f.name;
    // A session that joined the line brings what it said before it did,
    // which the news from the mark on does not hold.
    const keys = f.members.map((m) => m.key).sort().join(' ');
    if (th.sessions === null) th.sessions = keys;
    else if (th.sessions !== keys && !th.loading) { th.sessions = keys; load(true); }
  }
  paintHead();
  // Something else docked beside the column may have taken the panel's
  // place since (paintPanel).
  paintPanel();
  repaintComposer();
  paintOutputs();
  readOutputs('new');
  // The ledger moved: that is often something done for the line.
  readActivity();
}

// readOutputs reads the outputs of the line's sessions, each session's own
// list: the library's one list of every session's holds only the latest,
// which a line's older ones fall out of. which says whose: 'all' every
// session's (产出 chosen, the panel opened), 'later' also the ones whose
// turn just ended (outLater), 'new' only the ones not asked yet — not a
// list that failed, which 'all' reads again. Only with the panel open:
// nothing else shows them.
const OUT_RANK = { '': 0, new: 1, later: 2, all: 3 };
async function readOutputs(which) {
  if (!th.id || !panelOpen) return;
  if (th.outReading) {
    if (OUT_RANK[which] > OUT_RANK[th.outNext]) th.outNext = which;
    return;
  }
  const queue = members().map((m) => m.key).filter((k) => which === 'all' || (which === 'later' && th.outLater.has(k)) ||
    (!th.outByKey.has(k) && !th.outFailed.has(k)));
  if (which !== 'new') th.outLater.clear();
  if (!queue.length) return;
  th.outReading = true;
  const gen = th.gen;
  // The sessions are the Planner's node's: so are their outputs.
  const node = hostRemote() ? '&node=' + encodeURIComponent(plannerHost.node) : '';
  const worker = async () => {
    for (let key = queue.shift(); key && gen === th.gen; key = queue.shift()) {
      try {
        const res = await fetchJSON(NZ_CONTRACT.API.sessions_outputs + '?key=' + encodeURIComponent(key) + node, { timeoutMs: 8000 });
        if (gen !== th.gen) return;
        th.outByKey.set(key, res && Array.isArray(res.outputs) ? res.outputs : []);
        th.outFailed.delete(key);
      } catch {
        // What was listed of it stays.
        if (gen === th.gen) th.outFailed.add(key);
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(OUTPUTS_AT_ONCE, queue.length) }, worker));
  if (gen !== th.gen) return;
  th.outReading = false;
  paintOutputs();
  const next = th.outNext;
  th.outNext = '';
  if (next) readOutputs(next);
}

// outputsLater reads the outputs of the sessions keys again a little after
// their turn ended.
function outputsLater(keys) {
  if (!keys.length) return;
  for (const k of keys) th.outLater.add(k);
  if (th.outputsTimer) return;
  th.outputsTimer = setTimeout(() => { th.outputsTimer = 0; readOutputs('later'); }, OUTPUTS_MS);
}

function paintOutputs() {
  const keys = members().map((m) => m.key);
  th.outputs = keys.flatMap((k) => th.outByKey.get(k) || []).sort((a, b) => Date.parse(b.time) - Date.parse(a.time));
  setCount('out', th.outputs.length);
  const box = $('pl-panel-out');
  if (!box) return;
  // Nothing is said of a line whose lists are not in yet, and a list that
  // could not be read is not "none".
  const failed = keys.some((k) => th.outFailed.has(k));
  const read = !keys.length || keys.some((k) => th.outByKey.has(k) || th.outFailed.has(k));
  const html = (failed ? '<div class="pl-none pl-out-fail">' + (th.outputs.length ? '有会话的产出没读到' : '读不到这件事的产出') + '，再点一次“产出”重读</div>' : '') +
    (outputRowsHtml(th.outputs, (o) => titleOf(o.key, '')) ||
      (failed || !read ? '' : '<div class="pl-none">这件事的会话还没有产出：写出的文档、网页、图片和 PR 会出现在这里</div>'));
  if (box._ttHtml !== html) { box._ttHtml = html; box.innerHTML = html; }
}

// ---- 活动 ----

// readActivity reads what was done for the line, while 活动 is the tab
// shown: nothing else shows it. force reads now (the tab chosen, the panel
// opened); without it a read made less than ACT_MS ago stands until then.
async function readActivity(force) {
  if (!th.id || !panelOpen || tab !== 'act') return;
  if (th.actReading) { th.actAgain = true; return; }
  const wait = force ? 0 : ACT_MS - (Date.now() - th.actAt);
  if (wait > 0) {
    if (!th.actTimer) th.actTimer = setTimeout(() => { th.actTimer = 0; readActivity(true); }, wait);
    return;
  }
  clearTimeout(th.actTimer);
  th.actTimer = 0;
  const gen = th.gen;
  th.actReading = true;
  th.actAt = Date.now();
  if (th.acts === null) paintActivity();
  try {
    const res = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_fronts_activity) + '?id=' + encodeURIComponent(th.id), { timeoutMs: 15000 });
    if (gen !== th.gen) return;
    th.acts = res && Array.isArray(res.activity) ? res.activity : [];
    th.actFailed = false;
  } catch {
    // What was listed stays; a first read that failed says so.
    if (gen !== th.gen) return;
    th.actFailed = true;
  } finally {
    if (gen === th.gen) th.actReading = false;
  }
  paintActivity();
  if (th.actAgain) { th.actAgain = false; readActivity(); }
}

// actHtml is one thing done: when, what kind, what, and the session it was
// done on, which opens by itself on its raw record. Why (a note's ground,
// the words a line is about) folds under it.
function actHtml(a) {
  const ms = Date.parse(a.time) || 0;
  const sess = a.key ? '<button type="button" class="pl-link act-sess" data-action="planner-open-session" data-key="' + escAttr(a.key) +
    '" data-thing="' + escAttr(th.id) + '" data-raw="1" title="打开这个会话，连工具调用一起看">' + esc(titleOf(a.key, a.title || '')) + '</button>' : '';
  return '<li class="act-row" data-kind="' + escAttr(a.kind || '') + '" data-id="' + escAttr(a.id || '') + '">' +
    '<div class="act-h"><span class="act-t" title="' + escAttr(formatTimeFull(ms)) + '">' + esc(formatTimeShort(ms)) + '</span>' +
    '<span class="act-k">' + esc(ACT_WORD[a.kind] || '') + '</span>' + sess + '</div>' +
    '<div class="act-text">' + esc(a.text || '') + '</div>' +
    (a.why ? '<div class="act-why" title="' + escAttr(a.why) + '">' + esc(a.why) + '</div>' : '') +
    '</li>';
}

function paintActivity() {
  const box = $('pl-panel-act');
  if (!box) return;
  let html;
  if (th.acts === null) {
    html = th.actFailed ? '<div class="pl-none pl-act-fail">读不到这件事的活动，再点一次“活动”重读</div>' : '<div class="pl-none">正在加载…</div>';
  } else {
    html = (th.actFailed ? '<div class="pl-none pl-act-fail">刚才没读到新的，下面是上一次读到的</div>' : '') +
      (th.acts.length ? '<ul class="act-list" aria-label="后台为这件事做过的事，最新的在前">' + th.acts.map(actHtml).join('') + '</ul>'
        : '<div class="pl-none">后台还没有为这件事做过什么：Planner 的旁注、台账更新、提问、派出与汇报、托管替你发的消息会记在这里</div>');
  }
  if (box._ttHtml !== html) { box._ttHtml = html; box.innerHTML = html; }
}

// ---- opening and closing ----

// close stops showing the line: back to the Planner's conversation, unless
// quiet (another line or a session takes the column next). fromBack: a
// phone's back closed it.
function close(quiet, fromBack) {
  if (!th.id) return;
  clearInterval(th.timer);
  clearTimeout(th.outputsTimer);
  th.timer = 0;
  th.outputsTimer = 0;
  th.gen++;
  th.id = '';
  th.name = '';
  th.target = null;
  th.seen = new Set();
  th.byKey = new Map();
  th.outByKey = new Map();
  th.outputs = [];
  th.outFailed = new Set();
  th.outLater = new Set();
  th.outReading = false;
  th.outNext = '';
  clearTimeout(th.actTimer);
  th.actTimer = 0;
  th.acts = null;
  th.actFailed = false;
  th.actAt = 0;
  th.actReading = false;
  th.actAgain = false;
  $('planner-main')?.classList.remove('pl-thing-open');
  const pane = $('pl-thing');
  if (pane) pane.hidden = true;
  const box = stream();
  if (box) box.innerHTML = '';
  const more = $('pl-thing-more');
  if (more) more.open = false;
  showThingPanel('');
  paintPanel();
  setThingTarget(null, quiet, fromBack);
}

// open shows line id's conversation; key is the session of it to bring
// into view.
function open(id, name, key) {
  if (th.id === id) {
    // Shown already: a session of it opened over it closes, and a phone's
    // left block the row was tapped in folds.
    showPlannerLeft(false);
    closePlannerSession(false);
    if (key) { th.locate = key; reveal(); }
    seeResults();
    return;
  }
  // A line the ledger read no longer lists has no conversation to show: the
  // breadcrumb of a session kept open past its line's end still names it.
  if (!thingInfo(id) && frontCounts().known) { showToast(GONE, 'warning'); return; }
  // A phone's left block the row was tapped in folds, and a session opened
  // by itself closes: the line takes the column and their history entry,
  // as it takes the place of the line shown before.
  showPlannerLeft(false, true);
  closePlannerSession(false, true);
  close(true);
  th.gen++;
  th.id = id;
  th.name = name || id;
  th.mark = 0;
  th.hold = 0;
  th.readAt = 0;
  th.sessions = null;
  th.before = 0;
  th.more = false;
  // Being read from here on: what hears of the line shown before the read
  // starts (the news asked on 'planner:shown') must not start another.
  th.loading = true;
  th.polling = false;
  th.older = false;
  th.olderRetryAt = 0;
  th.locate = key || '';
  panelOpen = panelWanted();
  mountThingPanel($('pl-panel-items'), $('pl-panel-sess'), onLedger);
  $('planner-main')?.classList.add('pl-thing-open');
  const pane = $('pl-thing');
  if (pane) pane.hidden = false;
  const box = stream();
  if (box) box.innerHTML = '<div class="pl-empty">正在加载…</div>';
  // A mark that failed is sent again when the line is opened again.
  seenTried.clear();
  // The line is of the Planner shown now: what is said to it goes there,
  // also once the page shows another node's.
  const node = plannerHost.node;
  th.target = {
    id, name: th.name, box: stream, blocked, close,
    send: (text, fileIDs, sendID) => send(id, node, text, fileIDs, sendID),
    has: (k) => members().some((m) => m.key === k),
  };
  setThingTarget(th.target);
  showThingPanel(id);
  // The ledger painted for it may have closed it (onLedger: a line it no
  // longer lists): nothing is left to read, and no tick to start.
  if (th.id !== id) return;
  paintHead();
  paintPanel();
  paintActivity();
  load();
  readOutputs('all');
  readActivity(true);
  th.timer = setInterval(() => { if (inView()) poll(); }, POLL_MS);
}

nzBus.addEventListener('planner:thing', (e) => {
  const d = e.detail || {};
  if (d.gone) { showToast(GONE, 'warning'); return; }
  if (!d.id) {
    showPlannerHome();
    showPlannerLeft(false);
    return;
  }
  open(d.id, d.name || '', d.key || '');
});
// A session of the line moved on: 停止 follows what runs, and its news is
// asked at once — a new result is looked at only once the reply it ended
// with is in the conversation (poll, then seeResults).
nzBus.addEventListener('tasks:list', () => {
  if (!th.id) return;
  paintHead();
  if (inView()) poll();
});
nzBus.addEventListener('tasks:changed', () => { if (th.id) paintHead(); });
// "要你处理" listed anew: a question answered or closed there is held here
// at once, and the conversation's news, asked now, brings it closed.
nzBus.addEventListener('inbox:items', (e) => {
  const open = e.detail && Array.isArray(e.detail.open) ? e.detail.open : [];
  listed = new Set(open);
  for (const ref of open) {
    wasListed.add(ref);
    answering.delete(ref);
  }
  if (th.id && holdQuestions()) poll();
});
// Back in view (a session closed over it, the tab shown again): the news
// at once, not a tick later.
nzBus.addEventListener('planner:shown', (e) => {
  // A phone's panel covers the page: a session opened from it shows under
  // it otherwise.
  if (e.detail && e.detail.key && panelOpen && isMobile()) { panelOpen = false; paintPanel(); }
  if (inView()) poll();
});
document.addEventListener('visibilitychange', () => { if (inView()) poll(); });
// The workbench opened or closed: the panel yields to it or comes back.
nzBus.addEventListener('workbench:open', () => {
  if (th.id) paintPanel();
  // As for the panel below: something shown in the left column before would
  // keep it beside the workbench where there is no room (views.css).
  if (!isMobile()) showPlannerLeft(false, true);
});
nzBus.addEventListener('workbench:close', () => { if (th.id) paintPanel(); });

// A phone's back closes the panel over the line, not the line with it.
coverView((view) => view === 'pl-thing' && !!th.id && panelOpen, () => { panelOpen = false; paintPanel(); });

registerActions({
  'thing-panel': () => {
    panelOpen = !panelOpen;
    // A phone's panel is of the moment; a desktop's choice is kept.
    if (!isMobile()) lsSet(PANEL_KEY, panelOpen);
    const more = $('pl-thing-more');
    if (more) more.open = false;
    paintPanel();
    if (panelOpen) {
      // Something shown in the left column before would keep it beside the
      // panel where there is no room for both (views.css).
      showPlannerLeft(false, true);
      $('pl-tab-' + tab)?.focus({ preventScroll: true });
      readOutputs('all');
      readActivity(true);
    } else $('pl-panel-b')?.focus({ preventScroll: true });
  },
  'thing-tab': (el) => showTab(el.dataset.tab),
  'thing-note-useless': async (el) => {
    const note = el.closest('.gw-note');
    if (!note) return;
    const done = document.createElement('span');
    done.className = 'gw-note-done';
    done.textContent = '已标没用';
    el.replaceWith(done);
    note.classList.add('gw-note-off');
    try {
      await fetchJSON(plannerAPI(NZ_CONTRACT.API.sessions_notes_useless), {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ key: el.dataset.key || '', id: el.dataset.id || '' }), timeoutMs: 8000,
      });
    } catch {
      done.replaceWith(el);
      note.classList.remove('gw-note-off');
      showToast('没记下，请再点一次', 'error');
    }
  },
});

document.addEventListener('DOMContentLoaded', () => {
  // An answer picked on a question's card here holds the card from the
  // click on (holdQuestions), whichever of this and the answer's own
  // handler runs first.
  stream()?.addEventListener('click', (e) => {
    const b = e.target.closest('.tt-q[data-state="open"] .pl-card-acts button[data-action="planner-inbox-decide"]');
    if (!b) return;
    answering.add(b.closest('.tt-q').dataset.item);
    if (holdQuestions()) poll();
  });
  // Scrolled: the page before at the top, and the results that came on
  // screen are looked at (once a frame).
  let seeing = 0;
  scroller()?.addEventListener('scroll', () => {
    if (nearTop()) loadOlder();
    if (!seeing) seeing = requestAnimationFrame(() => { seeing = 0; seeResults(); });
  }, { passive: true });
  // The tablist's keys: the arrows, Home and End move among the tabs.
  document.querySelector('#pl-panel .pl-panel-tabs')?.addEventListener('keydown', (e) => {
    const at = TABS.indexOf(tab);
    const to = e.key === 'ArrowRight' ? (at + 1) % TABS.length : e.key === 'ArrowLeft' ? (at + TABS.length - 1) % TABS.length
      : e.key === 'Home' ? 0 : e.key === 'End' ? TABS.length - 1 : -1;
    if (to < 0) return;
    e.preventDefault();
    showTab(TABS[to]);
    $('pl-tab-' + tab)?.focus({ preventScroll: true });
  });
  // An output row previews in the workbench, as the library's rows do.
  $('pl-panel-out')?.addEventListener('click', (e) => {
    const row = e.target.closest('.files-row[data-kind="output"]');
    const o = row ? th.outputs[+row.dataset.i] : null;
    if (!o || !isPreviewableOutput(o)) return;
    // The output was made on the Planner's node, and is read there.
    const node = plannerHost.node;
    const ref = previewRef(o, node);
    if (!ref) { showToast('这个产出所在的目录已不在可浏览范围，无法预览', 'warning'); return; }
    // The workbench's other tabs (产出 · 文件 · 详情) describe a session:
    // the one whose output is previewed, until the column shows something
    // else (planner_chat.js points them back).
    followPlannerSubject(o.key);
    openFilePreview({ dataset: { project: ref.project, node, path: ref.path, mime: mimeForPath(ref.path), displayPath: o.path } });
  });
  rowKeys($('pl-panel-out'));
});
