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
//     answer in place, and the Planner's side notes. Where it passes from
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
//     session could take it the gateway hands it to the Planner, and a line
//     says so with the way to the Planner's conversation, where it answers.
//
// Beside the column stands the line's panel (#pl-panel), opened and closed
// from the header and remembered on this device (closed by default under
// PANEL_MIN_PX; a phone opens it over the page from the "⋯" menu): 未了 and
// 会话 are the ledger's (fronts.js mountThingPanel), 产出 the outputs of its
// sessions (GET /api/sessions/outputs, the library's list by those keys),
// each previewed in the workbench.
//
// A question card belongs to the session that asked: the cards of several
// sessions share the stream, so which are answered is read per session,
// and a message to one session locks only its own.
//
// The ledger is this machine's and is not among a reverse node's routes:
// another node's Planner shows no line, and switching to one closes this.
// Layering: planner_view.js imports this; nothing here imports it back.
import { NZ_CONTRACT } from './contract.js';
import { transcript, ui } from './state.js';
import { esc, escAttr, fetchJSON, nzBus, registerActions, showToast } from './nz_util.js';
import { eventHtml, withoutGatewayNote } from './event_render.js';
import { hydrateAskAnsweredFromHistory, lockRenderedAskCards } from './ask_card.js';
import { renderMd, runPendingAsync } from './render_md.js';
import { firstSentence, sessionTitle } from './planner_cards.js';
import { REPORT_WORD, isRunningTask, refreshTasks, seenTask } from './tasks.js';
import { frontCounts, frontsWritable, mountThingPanel, showThingPanel, thingInfo } from './fronts.js';
import { clearPending, closePlannerSession, repaintComposer, setThingTarget, showPlannerHome, showPlannerLeft } from './planner_chat.js';
import { isLocalNode, plannerHost } from './planner_host.js';
import { followPane, notePane, placedPane, settlePane } from './scroll_follow.js';
import { EVENT_DIVIDER_GAP_MS, formatAbsTime, formatTimeFull, formatTimeShort, isMobile, timeDividerHtml } from './utilities.js';
import { isPreviewableOutput, mimeForPath, outputRowsHtml } from './file_rows.js';
import { openFilePreview } from './file_refs.js';
import { previewRef } from './workbench_panes.js';
import { lsGet, lsSet } from './platform.js';
import { light } from './notify.js';

// POLL_MS is how often the news is asked while the conversation is in view;
// SEND_MS how long a message may take to be accepted (reopening a session
// put away waits its turn at the gateway, well past fetchJSON's default).
const POLL_MS = 3000;
const SEND_MS = 60000;
// OLDER_EDGE_PX: scrolled to within this of its top the stream loads the
// page before the oldest shown; a failed read is tried again no sooner than
// OLDER_RETRY_MS.
const OLDER_EDGE_PX = 80;
const OLDER_RETRY_MS = 5000;
// PANEL_KEY keeps whether the panel is open on this device; with nothing
// kept it is open on a window at least PANEL_MIN_PX wide.
const PANEL_KEY = 'plannerPanel';
const PANEL_MIN_PX = 1280;
// OUTPUTS_MS is how long after a session's turn ended its outputs are read
// again: the turn-end scan that lists them runs off the read loop.
const OUTPUTS_MS = 1500;
// REPORT_FENCE_RE finds the lines a report block may open with; the last
// one is the block the gateway read (planner/action ParseReport).
const REPORT_FENCE_RE = /^[ \t]*`{3,}[ \t]*naozhi-report[ \t]*$/gm;
// HANDED is the route of a message no session could take: it went to the
// Planner with the line named.
const HANDED = 'handed';

const $ = (id) => document.getElementById(id);

// th is the line shown: id '' for none.
const th = {
  id: '',
  name: '',
  gen: 0, // bumped by every opening and closing: an answer of before is dropped
  // seen are the entries placed, by entryId: the mark's own millisecond and
  // a late reply are given again.
  seen: new Set(),
  // byKey are the record's entries taken, by session, in time order: which
  // question cards were answered is read from each session's own.
  byKey: new Map(),
  mark: 0, // what the next news is asked from
  hold: 0, // the gateway's hold, given back with the mark
  before: 0, // the cursor of the page before the oldest shown
  more: false,
  loading: false, // the first page is being read
  polling: false,
  older: false, // an older page is being read
  olderRetryAt: 0,
  timer: 0,
  // locate is the session to bring into view once the first page is in.
  locate: '',
  outputsAll: [], // every session's outputs, as the library lists them
  outputs: [], // the line's sessions' among them, newest first
  outputsTimer: 0,
};

// tab is the panel's tab shown; panelOpen whether the panel is open for
// the lines shown (a phone starts closed each time, and keeps nothing).
let tab = 'items';
let panelOpen = false;
// handed are the messages the gateway handed to the Planner, by line: no
// session's record holds them, so the page keeps them while it lives.
const handed = new Map();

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

// entryId names an entry for the dedup: a note by its own ID, a record's
// entry by its session and uuid.
function entryId(e) {
  if (e.kind === 'note') return 'n ' + ((e.note && e.note.id) || e.time);
  const ev = e.event || {};
  return e.key + ' ' + (ev.uuid || e.kind + ':' + e.time);
}

// said is what a record's entry says.
const said = (ev) => (ev && (ev.detail || ev.summary)) || '';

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

// briefHtml is what the Planner told a session it dispatched: a card
// folded to its goal, never your bubble.
function briefHtml(e) {
  const text = withoutGatewayNote(said(e.event)).trim();
  return '<details class="tt-brief"><summary title="' + escAttr(formatTimeFull(e.time)) + '"><span class="tt-brief-k">Planner 交代</span>' +
    '<span class="tt-brief-goal">' + esc(firstSentence(text.replace(/\s+/g, ' '))) + '</span></summary>' +
    '<div class="md">' + renderMd(text) + '</div></details>';
}

// noteHtml is a side note the Planner wrote on a session, as the session's
// own view shows it (session_notes.js): its words, what it goes by, 没用.
function noteHtml(e) {
  const n = e.note || {};
  const mark = n.useless ? '<span class="gw-note-done">已标没用</span>'
    : '<button type="button" class="gw-note-btn" data-action="thing-note-useless" data-key="' + escAttr(e.key) + '" data-id="' + escAttr(n.id || '') +
      '" title="告诉 Planner 这条旁注没有帮助；同一会话一天点 3 次，当天不再给它写">没用</button>';
  return '<div class="gw-note gw-planner gw-note-pl' + (n.useless ? ' gw-note-off' : '') + '" role="note" title="' + escAttr(formatTimeFull(e.time)) + '">' +
    '<span class="gw-note-icon" aria-hidden="true">✎</span><span class="gw-note-by">Planner</span>' +
    '<span class="gw-note-text">' + esc(n.text || '') + '</span>' +
    (n.why ? '<details class="gw-note-why"><summary>依据</summary><div>' + esc(n.why) + '</div></details>' : '') +
    mark + '<span class="gw-note-time">' + esc(formatTimeShort(e.time)) + '</span></div>';
}

// handedHtml is a message of yours the gateway handed to the Planner: your
// bubble, and the page's line saying where it went.
function handedHtml(h) {
  return '<div class="tt-handed">' + eventHtml({ type: 'user', time: h.time, detail: h.text, summary: h.text }, { key: 'planner:main' }) +
    '<div class="tt-sys" role="note">这件事没有能接着聊的会话，已交给 Planner 续派' +
    '<button type="button" class="pl-link" data-action="thing-open" data-id="">去 Planner 总览看它怎么接 ›</button></div></div>';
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
  else if (e.event) {
    let ev = e.event;
    if (e.kind === 'report' && e.report) {
      const body = reportBody(said(ev));
      ev = Object.assign({}, ev, { detail: body || e.report.summary || '', summary: '' });
      extra = reportHtml(e.report, !!body);
    }
    if (e.cut) {
      extra += '<div class="tt-cut">这段话很长，记录里只留了开头。<button type="button" class="pl-link" data-action="thing-full" data-key="' + escAttr(e.key) + '">看摘要里的全文</button></div>';
    }
    html = eventHtml(ev, { key: e.key });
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
  if (e.kind === 'ask') el.dataset.askKey = e.key;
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
// own session (the card then says what you picked), or by that session
// having ended another turn since: the turn that asked goes on to a last
// reply of its own (the CLI answers the tool itself), so the second reply
// after a card is a turn someone's answer started — custody's, whose
// message is no milestone. Another session's entry answers nothing.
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
    place(box, el);
  }
  // A card already on screen that what came answered locks: only the
  // cards of the session it came to.
  for (const [key, tuids] of done) {
    if (tuids.size) lockRenderedAskCards(box, undefined, (card) => card.dataset.askKey === key && tuids.has(card.dataset.toolUseId));
  }
  lay();
  runPendingAsync();
  return keys;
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

const talkURL = (q) => NZ_CONTRACT.API.planner_fronts_talk + '?id=' + encodeURIComponent(th.id) + q;

// load reads the latest page and paints the conversation anew.
async function load() {
  const gen = th.gen;
  th.loading = true;
  let res;
  try {
    res = await fetchJSON(talkURL(''), { timeoutMs: 15000 });
  } catch (e) {
    if (gen !== th.gen) return;
    th.loading = false;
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
  const box = stream();
  const pane = scroller();
  if (!box || !pane) return;
  notePane(pane);
  const pending = box.querySelector(':scope > .pl-pending');
  box.innerHTML = '';
  th.seen = new Set();
  th.byKey = new Map();
  const mine = (handed.get(th.id) || []).map((h) => ({ kind: HANDED, key: '', time: h.time, text: h.text }));
  render(take((Array.isArray(res.entries) ? res.entries : []).concat(mine).sort((a, b) => a.time - b.time)));
  if (pending) box.append(pending);
  paintEmpty(Array.isArray(res.sessions) ? res.sessions.length > 0 : members().length > 0);
  followPane(pane);
  reveal();
  seeResults();
  if (nearTop()) loadOlder();
}

// poll asks what came since the mark, and goes on while the answer says
// more remains. A first page that failed is read again instead.
async function poll() {
  if (!th.id || th.polling || th.loading) return;
  if (!th.mark) { load(); return; }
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
      // An answer that neither moved the mark nor brought anything ends
      // the round, whatever it says of more.
      more = !!res.has_more && (moved || fresh.length > 0);
      if (!fresh.length) continue;
      const box = stream();
      const pane = scroller();
      if (!box || !pane) return;
      notePane(pane);
      box.querySelector(':scope > .pl-empty')?.remove();
      // Your message is in the record now: its stand-in goes.
      if (fresh.some((e) => e.kind === 'user')) clearPending(box);
      render(fresh);
      settlePane(pane);
      // A turn that ended may have written something.
      if (fresh.some((e) => e.kind === 'reply' || e.kind === 'report')) outputsLater();
    }
  } catch {
    // The next tick asks again from the same mark.
  } finally {
    if (gen === th.gen) th.polling = false;
  }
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

// reveal brings the latest entry of the session asked for (th.locate) into
// view and lights it, once: a card of 要你处理 opens the line on the session
// that asked.
function reveal() {
  const key = th.locate;
  th.locate = '';
  const box = stream();
  if (!key || !box) return;
  const els = box.querySelectorAll(':scope > .tt-e[data-key="' + CSS.escape(key) + '"]');
  const el = els[els.length - 1];
  if (!el) return;
  el.scrollIntoView({ block: 'center' });
  placedPane(scroller());
  light(el, '#pl-thing-stream > .tt-e.inbox-lit', '');
}

// seeResults marks the new results of the line's sessions looked at: its
// conversation in view shows each turn's last reply (§15.12 ④).
function seeResults() {
  if (!inView()) return;
  for (const m of members()) seenTask(m.key);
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
    const html = '<div class="pl-tool pl-panel-tool"><button type="button" class="pl-link" data-action="thing-panel">未了 · 会话 · 产出 ›</button></div>' +
      (f && f.writable ? '<div class="pl-tool"><button type="button" class="pl-link" data-action="front-close" data-id="' + escAttr(th.id) + '" title="这件事结束了；以后再提到它会重新打开">结束这件事</button></div>' : '') +
      '<div class="pl-tool"><button type="button" class="pl-link" data-action="thing-open" data-id="">回到 Planner 总览</button></div>';
    if (tools.innerHTML !== html) tools.innerHTML = html;
  }
}

// blocked is why this page may not speak to the line, '' when it may: the
// gateway takes a message to a line only from a page opened straight on the
// machine that keeps the ledger.
function blocked() {
  return frontsWritable() ? '' : '这个页面只能看这件事的对话：要对它说话，在运行 naozhi 的那台机器上直接打开页面';
}

// ---- sending ----

// send takes what the input box sent to line id. Sent or reopened, the
// record soon holds it and the news brings it; handed to the Planner, no
// record of the line's will: the page keeps it, with the line saying so.
async function send(id, text, fileIDs) {
  const body = { id, text };
  if (fileIDs.length) body.file_ids = fileIDs;
  const res = await fetchJSON(NZ_CONTRACT.API.planner_fronts_send, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: SEND_MS,
  });
  // The session takes a turn on it: the row's word and the tasks follow.
  refreshTasks();
  if (res && res.route === HANDED) {
    const h = { time: Date.now(), text: text || '（附件）' };
    handed.set(id, (handed.get(id) || []).concat(h));
    if (th.id !== id) return;
    const box = stream();
    clearPending(box);
    box?.querySelector(':scope > .pl-empty')?.remove();
    render(take([{ kind: HANDED, key: '', time: h.time, text: h.text }]));
    followPane(scroller());
    return;
  }
  if (th.id === id) poll();
}

// ---- the panel ----

// panelWanted is whether the panel is open for a line just shown: as this
// device last left it, else by the window's width; a phone opens it only
// from the menu.
function panelWanted() {
  if (isMobile()) return false;
  const kept = lsGet(PANEL_KEY, null);
  return kept === null ? window.innerWidth >= PANEL_MIN_PX : !!kept;
}

function paintPanel() {
  const el = $('pl-panel');
  if (!el) return;
  const open = !!th.id && panelOpen;
  el.hidden = !open;
  $('pl-panel-b')?.setAttribute('aria-pressed', open ? 'true' : 'false');
  for (const t of ['items', 'sess', 'out']) {
    $('pl-tab-' + t)?.setAttribute('aria-selected', t === tab ? 'true' : 'false');
    const pane = $('pl-panel-' + t);
    if (pane) pane.hidden = t !== tab;
  }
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
  paintHead();
  repaintComposer();
  paintOutputs();
}

// readOutputs reads the outputs of the line's sessions: the library's list
// (every session's, newest first) by their keys.
async function readOutputs() {
  const id = th.id;
  if (!id) return;
  try {
    const res = await fetchJSON(NZ_CONTRACT.API.sessions_outputs, { timeoutMs: 8000 });
    if (th.id !== id) return;
    th.outputsAll = res && Array.isArray(res.outputs) ? res.outputs : [];
  } catch {
    // What was listed stays; the next turn end reads again.
    return;
  }
  paintOutputs();
}

// outputsLater reads the outputs again a little after a turn ended.
function outputsLater() {
  if (th.outputsTimer) return;
  th.outputsTimer = setTimeout(() => { th.outputsTimer = 0; readOutputs(); }, OUTPUTS_MS);
}

function paintOutputs() {
  const keys = new Set(members().map((m) => m.key));
  th.outputs = (th.outputsAll || []).filter((o) => o && keys.has(o.key));
  setCount('out', th.outputs.length);
  const box = $('pl-panel-out');
  if (!box) return;
  const html = outputRowsHtml(th.outputs, (o) => titleOf(o.key, '')) ||
    '<div class="pl-none">这件事的会话还没有产出：写出的文档、网页、图片和 PR 会出现在这里</div>';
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
  th.seen = new Set();
  th.byKey = new Map();
  th.outputsAll = [];
  th.outputs = [];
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
  setThingTarget({
    id, name: th.name, box: stream, blocked, close,
    send: (text, fileIDs) => send(id, text, fileIDs),
    has: (k) => members().some((m) => m.key === k),
  });
  showThingPanel(id);
  paintHead();
  paintPanel();
  load();
  readOutputs();
  th.timer = setInterval(() => { if (inView()) poll(); }, POLL_MS);
}

nzBus.addEventListener('planner:thing', (e) => {
  const d = e.detail || {};
  if (d.gone) { showToast('这件事已经结束，或不在台账里', 'warning'); return; }
  if (!d.id) {
    showPlannerHome();
    showPlannerLeft(false);
    return;
  }
  if (isLocalNode(plannerHost.node)) open(d.id, d.name || '', d.key || '');
});
// A session of the line moved on: what was a new result is looked at here,
// and 停止 follows what runs.
nzBus.addEventListener('tasks:list', () => { if (th.id) { seeResults(); paintHead(); } });
nzBus.addEventListener('tasks:changed', () => { if (th.id) paintHead(); });
// Back in view (a session closed over it, the tab shown again): the news
// at once, not a tick later.
nzBus.addEventListener('planner:shown', (e) => {
  // A phone's panel covers the page: a session opened from it shows under
  // it otherwise.
  if (e.detail && e.detail.key && panelOpen && isMobile()) { panelOpen = false; paintPanel(); }
  if (inView()) { poll(); seeResults(); }
});
document.addEventListener('visibilitychange', () => { if (inView()) poll(); });

registerActions({
  'thing-panel': () => {
    panelOpen = !panelOpen;
    // A phone's panel is of the moment; a desktop's choice is kept.
    if (!isMobile()) lsSet(PANEL_KEY, panelOpen);
    const more = $('pl-thing-more');
    if (more) more.open = false;
    paintPanel();
    if (panelOpen) $('pl-tab-' + tab)?.focus({ preventScroll: true });
    else $('pl-panel-b')?.focus({ preventScroll: true });
  },
  'thing-tab': (el) => {
    tab = ['items', 'sess', 'out'].includes(el.dataset.tab) ? el.dataset.tab : 'items';
    paintPanel();
    if (tab === 'out') readOutputs();
  },
  // The digest holds the whole of what the record cut short.
  'thing-full': async (el) => {
    const key = el.dataset.key || '';
    el.disabled = true;
    try {
      const d = await fetchJSON(NZ_CONTRACT.API.sessions_digest + '?key=' + encodeURIComponent(key), { timeoutMs: 8000 });
      const md = String((d && d.markdown) || '');
      if (!md) throw new Error('empty');
      el.closest('.tt-cut').outerHTML = '<details class="tt-brief tt-full" open><summary><span class="tt-brief-k">摘要</span></summary><div class="md">' + renderMd(md) + '</div></details>';
      runPendingAsync();
    } catch {
      el.disabled = false;
      showToast('读不到这个会话的摘要', 'error');
    }
  },
  'thing-note-useless': async (el) => {
    const note = el.closest('.gw-note');
    if (!note) return;
    const done = document.createElement('span');
    done.className = 'gw-note-done';
    done.textContent = '已标没用';
    el.replaceWith(done);
    note.classList.add('gw-note-off');
    try {
      await fetchJSON(NZ_CONTRACT.API.sessions_notes_useless, {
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
  scroller()?.addEventListener('scroll', () => { if (nearTop()) loadOlder(); }, { passive: true });
  // An output row previews in the workbench, as the library's rows do.
  $('pl-panel-out')?.addEventListener('click', (e) => {
    const row = e.target.closest('.files-row[data-kind="output"]');
    const o = row ? th.outputs[+row.dataset.i] : null;
    if (!o || !isPreviewableOutput(o)) return;
    const ref = previewRef(o, 'local');
    if (!ref) { showToast('这个产出所在的目录已不在可浏览范围，无法预览', 'warning'); return; }
    openFilePreview({ dataset: { project: ref.project, node: 'local', path: ref.path, mime: mimeForPath(ref.path), displayPath: o.path } });
  });
});
