// planner_chat.js — talking from the Planner page and handing work to it
// (docs/rfc/planner.md §10 D77, §10.1 输入 / 先回执 / 状态三层; §15.1 PR ⑬;
// §15.24 ③, D145 / D146):
//
//   - the page's one input box (#pl-composer) sends to what the middle
//     column shows. On "Planner 总览" that is the Planner, through POST
//     /api/planner/send: the gateway adds the snapshot and pushes its
//     "收到，正在看" to the planner:main stream; that receipt (D63) shows as
//     the box's note until the answer comes (D91). On a line of work
//     (planner_thing.js, setThingTarget) the box reads "对「名字」说…" and
//     the line's own sender takes the words (POST /api/planner/fronts/send:
//     the gateway picks the session). With a session opened by itself it
//     sends to that session (POST /api/sessions/send). The images and PDFs
//     pasted, dropped or picked into the box go along as file_ids
//     (composer_files.js's upload tray, with the chat view's limits). What
//     is typed and not sent is kept per target.
//   - a session opens by itself in the middle column — the expert's view —
//     under the breadcrumb "Planner › 会话名", or "Planner › 事 › 会话名"
//     when it was opened from a line's conversation, which closing it goes
//     back to; with 停止 while it is a dispatched session in progress
//     (tasks.js's task-stop): its status line, then its milestones (the
//     bubbles the chat view shows), and 原始记录 adds the tool calls. Its
//     events are polled while the page is visible; the workbench follows it.
//   - 后台动态 (the "⋯" menu of the Planner's own conversation) opens the
//     Planner's back session the same way, read-only: what brought each of
//     its turns is a folded card (the gateway wrote it, not you), its
//     replies show with their action blocks as cards, a turn it had nothing
//     to say on does not show (planner_layers.js layBackTurns), a card with
//     nothing under it says why, and there is no input box.
//   - 交给 Planner, beside the chat view's input, sends the session's
//     reference with what is typed and the attachments in that input. A
//     session opened here is already in front of the Planner, so its input
//     box has no 交给 Planner.
//
// The switch (GET /api/planner) is read once the socket is up and whenever
// the Planner page reads it; with planner.enabled off the chat view's button
// is hidden, and stopped it is disabled.
// Layering: never import dashboard.js back; setActivityView is a shell slot.
import { NZ_CONTRACT } from './contract.js';
import { composer, perSession, selection, sessionList, ui } from './state.js';
import { esc, escAttr, fetchJSON, fitInput, nzBus, registerActions, sendsOnEnter, showToast } from './nz_util.js';
import { isDiscoveredKey, sid } from './session_ident.js';
import { eventHtml } from './event_render.js';
import { hydrateAskAnsweredFromHistory, lockRenderedAskCards } from './ask_card.js';
import { runPendingAsync } from './render_md.js';
import { ICONS } from './icons.js';
import { decorateEvents, refreshHealth, sessionStatusHtml, sessionTitle } from './planner_cards.js';
import { backMarkHtml, layBackTurns, turnCardHtml } from './planner_layers.js';
import { closeTaskActs, isRunningTask, seenTask, taskOf } from './tasks.js';
import { followPlannerSubject, noteWorkbenchEvent } from './workbench_panes.js';
import { closePlannerScratch } from './aside_drawer.js';
import { wsm } from './ws_manager.js';
import { shell } from './shell.js';
import { unwatchSend, watchSend } from './late_failure.js';
import { asLogged, logged } from './unacked_sends.js';
import { followPane, notePane, settlePane } from './scroll_follow.js';
import { splitDock } from './split_view.js';
import { dropView, getMsgValue, isMobile, pushView, replaceView, setMsgValue } from './utilities.js';
import { MAYBE_SENT, noteMaybe, registerDrafts, saveDrafts, takeMaybe } from './draft_store.js';
import { awaitPendingOrients, clearFiles, createFileTray, dropSentFiles, filesBlockSend, handleFiles, renderFilePreviews } from './composer_files.js';
import { eventsURL, hostOnline, hostRemote, isLocalNode, nodeAPI, plannerAPI, plannerHost } from './planner_host.js';

const PLANNER_KEY = 'planner:main';
// BACK_KEY is the Planner's back session (D148): its record opens here as
// 后台动态, read-only — nothing is said to it from the page.
const BACK_KEY = 'planner:bg';
const BACK_NAME = '后台动态';
const isBack = (key) => key === BACK_KEY;
// SESS_LIMIT is the opened session's first page; SESS_KEEP the events kept
// to re-render when 原始记录 flips; SESS_POLL_MS its poll.
const SESS_LIMIT = 200;
const SESS_KEEP = 500;
const SESS_POLL_MS = 2000;
// NOTE_MS is how long the chat view's "已交给 Planner" note stays.
const NOTE_MS = 8000;
const st = {
  status: null, // GET /api/planner; null until read
  statusLoading: '', // the node whose switch is being read, '' for none
  sending: false,
  // posting: {target, text} of the box's send while it is out; its text left
  // the box already.
  posting: null,
  // acked: the gateway took a message to the Planner whose answer has not
  // come yet.
  acked: false,
  // sess is the session opened by itself in the middle column, or null.
  sess: null,
  // thing is the line of work whose conversation the middle column shows,
  // or null (setThingTarget): a session of it opened over it leaves it set,
  // to come back to.
  thing: null,
  noteTimer: 0,
};

// BOX_MAX_PX is how tall the input box grows with its text.
const BOX_MAX_PX = 160;

const $ = (id) => document.getElementById(id);

// tray is the input box's attachments; the box carries data-file-tray so
// the shared file actions (dashboard.js) reach it.
const TRAY = 'planner';
const tray = createFileTray(TRAY, 'pl-file-preview', 'pl-file-input');

// drafts keeps the unsent text and attachments of each target the one box
// left (a node's Planner, a line of work, or a session by node and key), so
// they come back with it and never go to the next one.
const drafts = new Map();

// draftOf is the box's target as drafts keys it: the session opened, else
// the line of work shown, else the Planner. planner:main is the same key on
// every node, so the node goes in.
const draftKey = (node, key) => node + ' ' + key;
const draftOf = () => (st.sess ? draftKey(st.sess.node, st.sess.key)
  : draftKey(plannerHost.node, st.thing ? 'front:' + st.thing.id : PLANNER_KEY));

// boxOf is the target the box's text was written for: once the node
// switched, draftOf already names the next one.
let boxOf = '';
const boxTarget = () => boxOf || draftOf();

// stashDraft moves the box's text and attachments into drafts, emptying it.
// Before mountComposer there is no box: it and restoreDraft leave the stored
// drafts where they are.
function stashDraft() {
  const input = $('pl-input');
  if (!input) return;
  const text = input.value;
  const files = tray.files;
  const k = boxTarget();
  if (text || files.length) drafts.set(k, { text, files });
  else drafts.delete(k);
  tray.files = [];
  input.value = '';
  fitInput(input, BOX_MAX_PX);
  renderFilePreviews(tray);
}

// restoreDraft puts the target's own draft back into the box.
function restoreDraft() {
  const input = $('pl-input');
  if (!input) return;
  boxOf = draftOf();
  const d = drafts.get(boxOf);
  drafts.delete(boxOf);
  tray.files = d ? d.files : [];
  input.value = d ? d.text : '';
  fitInput(input, BOX_MAX_PX);
  if (d && !st.sending && takeMaybe('planner', boxOf, d.text)) showToast(MAYBE_SENT, 'warning', 8000);
  renderFilePreviews(tray);
}

// texts lists every target's unsent text: those stashed, the box's, and a
// send still out, ahead of what was typed for that target since.
function texts() {
  const all = new Map([...drafts].map(([k, d]) => [k, d.text]));
  const input = $('pl-input');
  if (input) all.set(boxTarget(), input.value);
  const p = st.posting;
  if (p) all.set(p.target, [p.text, all.get(p.target)].filter(Boolean).join('\n'));
  return all;
}

for (const [k, text] of registerDrafts('planner', {
  texts,
  holds: () => st.sending || !!tray.files.length || [...drafts.values()].some((d) => d.files.length),
  adopt(k, text) {
    if ($('pl-input') && k === boxTarget()) return false;
    const files = drafts.get(k)?.files || [];
    if (text || files.length) drafts.set(k, { text, files });
    else drafts.delete(k);
    return true;
  },
  forget: (key, node) => { drafts.delete(draftKey(node || 'local', key)); },
})) drafts.set(k, { text, files: [] });

// giveBack puts text not sent back to the target it was written for, ahead
// of what was typed there since: the box may show another one by now.
function giveBack(target, text) {
  const input = $('pl-input');
  if (input && boxTarget() === target) {
    input.value = [text, input.value].filter(Boolean).join('\n');
    fitInput(input, BOX_MAX_PX);
  } else if (text) {
    const d = drafts.get(target);
    if (!d) drafts.set(target, { text, files: [] });
    else d.text = [text, d.text].filter(Boolean).join('\n');
  }
}

// giveBackMaybe is giveBack for words whose record is not on screen: it may
// hold them, only their turn having failed.
function giveBackMaybe(target, text) {
  giveBack(target, text);
  noteMaybe('planner', target, text);
  saveDrafts();
}

// keepUnsent is giveBackMaybe for words said to session key elsewhere on the
// page.
export const keepUnsent = (node, key, text) => giveBackMaybe(draftKey(node, key), text);

// dropDraftFiles takes files a send took out of every stashed draft: the
// box may have moved to another target while it was out.
function dropDraftFiles(files) {
  for (const [k, d] of drafts) {
    d.files = d.files.filter((f) => !files.includes(f));
    if (!d.text && !d.files.length) drafts.delete(k);
  }
}

// ---- the phone's back ----
//
// On a phone the line of work shown, the session opened and the unfolded
// left block each push a history entry (as mobileEnterChat does for the
// chat view), so the system back (Android's key, the browser's back, iOS's
// swipe) closes them as the page's own controls do instead of leaving the
// dashboard. A line's session stacks on the line's entry, so back shows the
// line again; the block unfolded over either stacks on that one's (over
// names it), so folding it shows what was under it; what is opened from the
// block takes the block's place.
const ENTRY_SESS = 'pl-sess';
const ENTRY_THING = 'pl-thing';
const ENTRY_LEFT = 'pl-left';

function ownEntry() {
  const v = history.state && history.state.view;
  return v === ENTRY_SESS || v === ENTRY_THING || v === ENTRY_LEFT ? v : '';
}

// pushEntry gives view its history entry; stack puts it on the entry there
// is rather than in its place.
function pushEntry(view, stack) {
  const cur = ownEntry();
  if (!isMobile() || cur === view) return;
  if (cur && cur !== ENTRY_LEFT && (view === ENTRY_LEFT || stack)) pushView({ view, over: cur });
  // Back onto the entry under the block, when it is one of what opens now.
  else if (cur === ENTRY_LEFT && history.state.over === view) dropView();
  else if (cur) replaceView({ view });
  else pushView({ view });
}

// popEntry drops view's entry when the page closes it itself; leaving the
// page leaves it (a back then would land on whatever view comes next).
function popEntry(view) {
  if (isMobile() && ownEntry() === view && ui.activeView === 'planner') dropView();
}

window.addEventListener('popstate', () => {
  if (!isMobile()) return;
  // Forward onto a closed sheet or image, which steps back off it.
  if (history.state?.view === 'sheet' || history.state?.view === 'lightbox') return;
  const v = ownEntry();
  if (st.sess && v !== ENTRY_SESS) closePlannerSession(false, true);
  if (st.thing && !st.sess && v !== ENTRY_THING && v !== ENTRY_LEFT) st.thing.close(false, true);
  if (v !== ENTRY_LEFT) showPlannerLeft(false, true);
  // An entry whose line or session the page closed itself while another
  // entry lay on it (popEntry drops the top one only) shows nothing: on to
  // the one before it, or this back would change nothing on screen. Not
  // while the page is not shown: coming back to it shows the line again.
  if (ui.activeView === 'planner' && ((v === ENTRY_THING && !st.thing) || (v === ENTRY_SESS && !st.sess))) dropView();
});

// apiError is the user-facing text of a failed fetchJSON: the JSON error a
// handler wrote, else the status line.
function apiError(e) {
  const m = /^HTTP \d+: ([\s\S]*)$/.exec(e && e.message || '');
  if (!m) return (e && e.message) || '';
  try { const j = JSON.parse(m[1]); if (j && j.error) return j.error; } catch { /* plain text */ }
  return m[1].trim() || e.message;
}

// filesConsumed is a refusal that took the uploads already (files_consumed):
// their IDs are gone, so the attachments must be added again.
function filesConsumed(e) {
  const m = /^HTTP \d+: ([\s\S]*)$/.exec(e && e.message || '');
  try { return !!(m && JSON.parse(m[1]).files_consumed); } catch { return false; }
}

function plannerUsable() {
  return !!(st.status && st.status.enabled && !st.status.stopped) && hostOnline();
}

// ---- the switch ----

// notePlannerStatus takes GET /api/planner's answer (planner_view.js reads
// it too) and repaints what depends on it.
export function notePlannerStatus(s) {
  if (s) st.status = s;
  paintComposer();
  paintHandoffButton();
  // Whether the back session's last turn is under way.
  layBack();
}

async function fetchPlannerStatus() {
  const node = plannerHost.node;
  if (st.statusLoading === node) return;
  st.statusLoading = node;
  const s = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner), { timeoutMs: 8000 }).catch(() => null);
  if (st.statusLoading === node) st.statusLoading = '';
  // The page went to another node's Planner, which is read by itself.
  if (node !== plannerHost.node) return;
  // An unreadable switch hides the button until the next connect.
  notePlannerStatus(s || st.status || { enabled: false });
}

// sendToPlanner says text to node's Planner.
async function sendToPlanner(node, text, ref, fileIDs) {
  const body = { text };
  if (ref) body.ref = ref;
  if (fileIDs && fileIDs.length) body.file_ids = fileIDs;
  // Before the POST: the stream's watermark now is what the answer follows.
  if (node === plannerHost.node) nzBus.dispatchEvent(new CustomEvent('planner:sent'));
  await fetchJSON(nodeAPI(node, NZ_CONTRACT.API.planner_send), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 15000,
  });
}

// ---- pending bubbles ----

// addPending shows what was just sent until the logged user event replaces
// it (clearPending, from the stream that takes it). data-at is when: a
// stream painted anew tells by it whether what it read holds the message.
function addPending(box, text) {
  if (!box || !text) return null;
  box.querySelector(':scope > .pl-empty')?.remove();
  box.insertAdjacentHTML('beforeend', '<div class="event user pl-pending" data-at="' + Date.now() + '"><span class="event-icon">' + ICONS.user + '</span>' +
    '<div class="event-content">' + esc(text) + '</div></div>');
  const bubble = box.lastElementChild;
  followPane(box.closest('.pl-events'));
  return bubble;
}

// clearPending takes away the bubbles of the messages just logged: said is
// their events, each {text, time, parts: the messages in it when the caller
// read them out of text}. Messages merged into one turn come in one event,
// and one the record cut short holds, unseen, all sent by its time (the
// Planner's carry a snapshot each, which two of fill it). Those logged say so
// (dataset.logged). With none of them waiting the oldest goes.
export function clearPending(box, said) {
  const waiting = [...(box?.querySelectorAll('.pl-pending') || [])];
  const gone = [];
  const take = (i) => {
    waiting[i].dataset.logged = '1';
    gone.push(...waiting.splice(i, 1));
  };
  for (const { text, time, parts } of said) {
    const { texts, short } = logged(text);
    for (const t of parts || texts) {
      const i = waiting.findIndex((b) => asLogged(b.querySelector('.event-content').textContent) === t.trim());
      if (i >= 0) take(i);
    }
    while (short && waiting.length && Number(waiting[0].dataset.at) <= time) take(0);
  }
  for (const b of gone.length ? gone : waiting.slice(0, 1)) b.remove();
}

// noteAck shows the gateway's receipt for a message to the Planner by the
// input box; clearAck takes it away once the answer to that message (or a
// failure) comes, which planner_view.js tells from the stream.
export function noteAck() {
  st.acked = true;
  paintComposer();
}

export function clearAck() {
  if (!st.acked) return;
  st.acked = false;
  paintComposer();
}

// ---- the Planner page's input box ----

// putAway reports whether key is a done task's session that was put away
// (planner/reap): out of the session list, its record kept, which the pane
// still shows; 重新打开 puts it back (D136).
function putAway(key) {
  const t = taskOf(key);
  return !!(t && t.reap);
}

// sessionListed reports whether key is listed on the Planner's node, the
// node every session it names runs on.
function sessionListed(key) {
  return !!sessionList.sessionsData[sid(key, plannerHost.node)];
}

// setThingTarget points the middle column's input box at a line of work
// (planner_thing.js, which shows its conversation), or with null back at
// the Planner. t is {id, name, box() the stream a message just sent shows
// in, send(text, fileIDs, sendID) which resolves once the gateway took it,
// blocked() why this page may not speak to it ('' when it may), has(key)
// whether a session is one of its, close(quiet, fromBack) which stops
// showing it}. What was typed for the target left is kept for it. quiet
// says nothing of the change (another line or a session takes the column
// next); fromBack: a back closed it, its history entry is gone.
export function setThingTarget(t, quiet, fromBack) {
  const was = st.thing;
  if (was === t) return;
  if (!st.sess) stashDraft();
  st.thing = t;
  if (!st.sess) restoreDraft();
  if (t) pushEntry(ENTRY_THING);
  else if (!quiet && !fromBack) popEntry(ENTRY_THING);
  if (quiet) return;
  paintComposer();
  followPlannerSubject(PLANNER_KEY);
  noteShown();
}

// showPlannerHome goes back to the Planner's own conversation: the session
// opened and the line of work shown both close.
export function showPlannerHome() {
  closePlannerSession(false);
  if (st.thing) st.thing.close(false);
}

// mountComposer fills #pl-composer once.
export function mountComposer() {
  const box = $('pl-composer');
  if (!box || box.dataset.mounted) return;
  box.dataset.mounted = '1';
  box.dataset.fileTray = TRAY;
  box.innerHTML =
    '<div class="pl-target" id="pl-target" hidden><span class="pl-target-to" id="pl-target-to"></span>' +
      '<span class="pl-target-note" id="pl-target-note"></span></div>' +
    '<div class="file-preview" id="pl-file-preview"></div>' +
    '<input type="file" id="pl-file-input" accept="image/*,application/pdf" multiple class="nz-hidden" data-action-change="file-input-change">' +
    '<div class="pl-input-row">' +
      '<button type="button" class="btn-icon" id="pl-attach" data-action="file-picker" title="上传图片或 PDF" aria-label="上传图片或 PDF">' + ICONS.attach + '</button>' +
      '<textarea id="pl-input" rows="1" enterkeyhint="enter" aria-label="消息输入框"></textarea>' +
      '<button type="button" class="btn-icon btn-send" id="pl-send" data-action="planner-composer-send" title="发送" aria-label="发送消息">' + ICONS.send + '</button>' +
    '</div>';
  box.hidden = false;
  const input = $('pl-input');
  input.addEventListener('keydown', (e) => {
    if (sendsOnEnter(e)) { e.preventDefault(); sendFromComposer(); }
  });
  input.addEventListener('input', () => fitInput(input, BOX_MAX_PX));
  // Dropped files join the box's attachments, as in the chat view's input.
  box.addEventListener('dragover', (e) => { e.preventDefault(); box.classList.add('pl-drop'); });
  box.addEventListener('dragleave', () => box.classList.remove('pl-drop'));
  box.addEventListener('drop', (e) => {
    e.preventDefault();
    box.classList.remove('pl-drop');
    // #pl-attach says whether this box takes files: not to another node,
    // which cannot read the uploads kept here (remote-planner.md §7).
    if (!$('pl-attach').disabled) handleFiles(e.dataTransfer.files, tray);
    else if (!input.disabled && e.dataTransfer.files.length) showToast('发给别的节点的消息不能带附件', 'warning');
  });
  restoreDraft();
  paintComposer();
}

// shortName is a line's name as the input box's placeholder holds it: cut
// to what one row of the box shows (the header over it has the whole).
function shortName(name) {
  const cps = Array.from(String(name || ''));
  const max = isMobile() ? 6 : 24;
  return cps.length > max ? cps.slice(0, max).join('') + '…' : cps.join('');
}

function paintComposer() {
  const to = $('pl-target-to');
  const input = $('pl-input');
  const send = $('pl-send');
  if (!to || !input || !send) return;
  const note = $('pl-target-note');
  // The back session's record is read-only: no box under it at all.
  const box = $('pl-composer');
  const none = !!st.sess && isBack(st.sess.key);
  if (box && box.hidden !== none) box.hidden = none;
  if (none) return;
  // The row above the input takes room only while it says something.
  const row = () => { const r = $('pl-target'); if (r) r.hidden = !to.textContent && !(note && note.textContent); };
  if (st.sess) {
    // A card may name a session that does not exist (yet): a send would
    // create it as an ordinary session under that key.
    const listed = sessionListed(st.sess.key);
    to.textContent = '→ ' + sessionTitle(st.sess.key);
    if (note) note.textContent = listed ? '' : putAway(st.sess.key) ? '已收起，记录还在；要接着做先点上面的“重新打开”' : '不在会话列表里，不能发消息';
    input.placeholder = listed ? '追问或调整方向…' : '';
    input.disabled = !listed;
    $('pl-attach').disabled = input.disabled || hostRemote();
    send.disabled = st.sending || !listed;
    row();
    return;
  }
  // The header over the conversation names what the box speaks to.
  to.textContent = '';
  if (st.thing) {
    // Which session takes the words is the gateway's to pick; the Planner
    // takes them when none can, so the box needs neither to be there.
    const why = st.thing.blocked();
    if (note) note.textContent = why || (st.sending ? '发送中…' : '');
    input.placeholder = why ? '' : '对「' + shortName(st.thing.name) + '」说…';
    input.disabled = !!why;
    // As to the Planner: the uploads stay in this node's store.
    $('pl-attach').disabled = input.disabled || hostRemote();
    send.disabled = st.sending || !!why;
    row();
    return;
  }
  const usable = plannerUsable();
  // Offline, off and stopped are said once, by the header's chip and the
  // note over the stream (paintStatus); the input is disabled besides.
  if (note) note.textContent = !hostOnline() || !st.status || !st.status.enabled || st.status.stopped ? '' : st.sending ? '发送中…' : st.acked ? '收到，正在看' : '';
  input.placeholder = usable || !st.status ? '交代、追问…' : '';
  input.disabled = (!!st.status || !hostOnline()) && !usable;
  // The uploads stay in this node's store, which the Planner's node cannot
  // read (remote-planner.md §7).
  $('pl-attach').disabled = input.disabled || hostRemote();
  send.disabled = st.sending || (!!st.status && !usable);
  row();
}

// repaintComposer repaints the input box for a target whose state moved (a
// line of work that may now be spoken to, or no longer, or was renamed),
// and with it the breadcrumb of a session opened over the line.
export const repaintComposer = () => (st.sess ? paintSessionStatus() : paintComposer());

// sendFromComposer sends what the box holds to what the column shows, both
// as they are now: the wait for the pictures and the POST leave the user
// free to move on to another target, or another node's Planner.
async function sendFromComposer() {
  const input = $('pl-input');
  if (!input || st.sending) return;
  const text = input.value.trim();
  if (!text && !tray.files.length) return;
  const thing = st.sess ? null : st.thing;
  const key = st.sess ? st.sess.key : PLANNER_KEY;
  const node = plannerHost.node;
  if (st.sess && (isBack(key) || !sessionListed(key))) return;
  if (thing && thing.blocked()) return;
  if (filesBlockSend(tray)) return;
  st.sending = true;
  paintComposer();
  const box = thing ? thing.box() : key === PLANNER_KEY ? $('pl-stream') : $('pl-sess-stream');
  const target = boxTarget();
  const files = tray.files.slice();
  st.posting = { target, text };
  noteMaybe('planner', target, text);
  const bubble = addPending(box, text);
  // Not to the Planner, whose failures its own conversation says, nor to a
  // line on another node: its gateway says in its answer whether the session
  // started, and one of an older version takes no send_id.
  const sendID = (thing ? isLocalNode(node) : key !== PLANNER_KEY) ? watchSend((why, unknown) => {
    if (unknown) { showToast(why, 'warning', 8000); return; }
    // Logged, the words are in the conversation: only its turn failed.
    if (bubble && bubble.dataset.logged) { showToast('这一轮失败了：' + why, 'error', 8000); return; }
    // The bubble tells only while its stream is on screen and read.
    const seen = !text || (boxTarget() === target && !!bubble?.isConnected && !document.hidden && ui.activeView === 'planner');
    bubble?.remove();
    if (!seen) {
      giveBackMaybe(target, text);
      showToast('有一条消息没有处理完：' + why + '；原话放回了它的输入框，请先看对话再发', 'error', 8000);
      return;
    }
    giveBack(target, text);
    saveDrafts();
    showToast('没有发出：' + why + (files.length ? '；附件没有放回，请重新添加' : ''), 'error', 8000);
  }) : '';
  input.value = '';
  fitInput(input, BOX_MAX_PX);
  try {
    // An auto-orient still running lands before the send takes the upload.
    await awaitPendingOrients(files);
    const fileIDs = files.map((f) => f.id).filter(Boolean);
    try {
      if (thing) {
        await thing.send(text, fileIDs, sendID);
      } else if (key === PLANNER_KEY) {
        await sendToPlanner(node, text, '', fileIDs);
        if (node === plannerHost.node) st.acked = true;
      } else {
        const body = { key, text, send_id: sendID };
        if (!isLocalNode(node)) body.node = node;
        if (fileIDs.length) body.file_ids = fileIDs;
        await fetchJSON(NZ_CONTRACT.API.sessions_send, {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 15000,
        });
        if (st.sess && st.sess.key === key && st.sess.node === node) loadSession(false);
      }
      takeMaybe('planner', target);
      clearFiles(tray, files);
      dropDraftFiles(files);
    } catch (e) {
      if (e.status) takeMaybe('planner', target);
      if (filesConsumed(e)) {
        clearFiles(tray, files);
        dropDraftFiles(files);
        showToast('附件已失效，请重新添加后再发送', 'warning');
      }
      throw e;
    }
  } catch (e) {
    unwatchSend(sendID);
    bubble?.remove();
    giveBack(target, text);
    showToast('没有发出：' + apiError(e), 'error');
  } finally {
    st.sending = false;
    st.posting = null;
    saveDrafts();
    paintComposer();
    input.focus();
  }
}

// ---- a session opened in the middle column ----

function sessEvents(evs) {
  const p = st.sess;
  if (!p) return [];
  const fresh = [];
  for (const e of evs) {
    if (!e) continue;
    if (e.uuid) {
      if (p.uuids.has(e.uuid)) continue;
      p.uuids.add(e.uuid);
    } else if ((e.time || 0) <= p.lastTime) continue;
    if ((e.time || 0) > p.lastTime) p.lastTime = e.time;
    fresh.push(e);
  }
  p.events.push(...fresh);
  if (p.events.length > SESS_KEEP) p.events.splice(0, p.events.length - SESS_KEEP);
  return fresh;
}

function sessHtml(events) {
  const p = st.sess;
  const opts = { key: p.key, node: p.node, includeInternal: p.raw };
  if (!isBack(p.key) || p.raw) return events.map((e) => eventHtml(e, opts)).join('');
  // The back session's record: what brought a turn is the gateway's, not
  // your bubble, and a reply that says it has nothing to say is no bubble
  // but a mark, as a turn's end is (layBack reads the turns by them).
  return events.map((e) => (e.type === 'user' ? turnCardHtml(e) : backMarkHtml(e) || eventHtml(e, opts))).join('');
}

// layBack lays the back session's milestones turn by turn, where its
// record is what the middle column shows.
function layBack() {
  const p = st.sess;
  if (!p || !isBack(p.key) || p.raw) return;
  layBackTurns($('pl-sess-stream'), !!(st.status && st.status.back > 0));
}

function paintSessionPane(reset, fresh) {
  const p = st.sess;
  const box = $('pl-sess-stream');
  const scroller = $('pl-sess-events');
  if (!p || !box || !scroller) return;
  notePane(scroller);
  // An AskUserQuestion followed by a user event was answered: its card
  // renders locked (answering it posts to #pl-sess's key, ask_card.js).
  hydrateAskAnsweredFromHistory(p.events);
  if (reset) {
    box.innerHTML = sessHtml(p.events) || '<div class="pl-empty">还没有记录</div>';
  } else if (fresh.length) {
    const html = sessHtml(fresh);
    if (html) {
      box.querySelector(':scope > .pl-empty')?.remove();
      const mine = fresh.filter((e) => e.type === 'user');
      if (mine.length) {
        clearPending(box, mine.map((e) => ({ text: e.detail || e.summary || '', time: e.time })));
        lockRenderedAskCards(box);
      }
      box.insertAdjacentHTML('beforeend', html);
    }
    fresh.forEach(noteWorkbenchEvent);
  }
  // The Planner's own replies carry action blocks: cards, as in its
  // conversation. Then the turns: the cards tell an empty reply by them.
  if (isBack(p.key) && !p.raw) {
    decorateEvents(box);
    layBack();
  }
  runPendingAsync();
  paintSessionStatus();
  // Opened at the newest; after that the pane follows until its reader
  // scrolls up (scroll_follow.js).
  if (reset) followPane(scroller);
  else settlePane(scroller);
}

function paintSessionStatus() {
  const p = st.sess;
  if (!p) return;
  const name = $('pl-sess-name');
  if (name) name.textContent = isBack(p.key) ? BACK_NAME : sessionTitle(p.key);
  // Opened from a line of work, the breadcrumb names the line before it:
  // the way back to its conversation.
  const of = $('pl-sess-thing');
  if (of) {
    // The line it was opened over says its own name, as it is now.
    const name = st.thing && st.thing.id === p.thing ? st.thing.name : p.thingName;
    if (of.textContent !== name) of.textContent = name;
    of.hidden = !name;
  }
  const line = $('pl-sess-line');
  if (line) {
    // The breadcrumb names it. A session put away says so, with the way
    // back: its status would read as one that is simply gone.
    const html = isBack(p.key)
      ? '<span class="pl-sess-away-why" title="汇报、观察、巡检、到点的提醒这些不是你发起的事，Planner 在这个后台会话里处理；这里只能看">不是你发起的事在这里处理，只读</span>'
      : putAway(p.key)
        ? '<span class="pl-sess-away">已收起</span><span class="pl-sess-away-why">做完后收进了历史，记录都在</span>' +
          '<button type="button" class="pl-btn" data-action="task-reopen" data-id="' + escAttr(p.key) + '" title="放回会话列表，下一条消息接着上下文继续">重新打开</button>'
        : sessionStatusHtml(p.key, false);
    if (line.innerHTML !== html) line.innerHTML = html;
  }
  paintStop();
  const raw = $('pl-sess-raw');
  if (raw) {
    raw.setAttribute('aria-pressed', p.raw ? 'true' : 'false');
    raw.textContent = p.raw ? '只看里程碑' : '原始记录';
  }
  paintComposer();
}

// paintStop shows the header's 停止 while the opened session is a dispatched
// one in progress, as 任务 last read it.
function paintStop() {
  const btn = $('pl-sess-stop');
  if (!btn) return;
  const key = st.sess ? st.sess.key : '';
  btn.dataset.id = key;
  btn.hidden = !key || !isRunningTask(key);
}

async function loadSession(reset) {
  const p = st.sess;
  if (!p || (p.loading && !reset)) return;
  if (reset) p.gen++;
  const gen = p.gen;
  p.loading = true;
  const q = reset || !p.lastTime ? '&limit=' + SESS_LIMIT : '&after=' + p.lastTime;
  try {
    const evs = await fetchJSON(eventsURL(p.key, p.node, q), { timeoutMs: 8000 });
    if (st.sess !== p || gen !== p.gen) return;
    const fresh = sessEvents(Array.isArray(evs) ? evs : []);
    paintSessionPane(reset, fresh);
  } catch {
    // The next tick retries. A first read that fails says so: "正在加载…"
    // left standing reads as a session that cannot be found.
    if (st.sess === p && gen === p.gen && !p.events.length) {
      const box = $('pl-sess-stream');
      if (box && box.querySelector(':scope > .pl-empty')) {
        // The back session is in no list and has no "⋯": it is not there
        // before the Planner first worked in it, or on a node not upgraded.
        box.innerHTML = isBack(p.key)
          ? '<div class="pl-empty">后台会话还没有记录<span>Planner 还没在后台处理过事，或这台机器的版本还没有后台会话；稍后自动重试</span></div>'
          : '<div class="pl-empty">读不到这个会话的记录<span>它不在会话列表里了；在它的“⋯”里重新打开，或到历史里找它</span></div>';
      }
    }
  } finally {
    if (st.sess === p && gen === p.gen) p.loading = false;
  }
}

// showPlannerLeft unfolds (open) or folds the phone's left block, which
// unfolded hides the middle column. keepEntry leaves the history entry to
// the caller: a back that folded it, or a session taking its place.
export function showPlannerLeft(open, keepEntry) {
  const main = $('planner-main');
  if (!main || main.classList.contains('pl-left-open') === open) return;
  main.classList.toggle('pl-left-open', open);
  $('pl-left-toggle')?.setAttribute('aria-expanded', open ? 'true' : 'false');
  // A docked pane is sized beside what the column leaves.
  splitDock.refit();
  if (keepEntry) return;
  if (open) pushEntry(ENTRY_LEFT);
  else popEntry(ENTRY_LEFT);
}

// noteShown says what the middle column shows now on nzBus
// ('planner:shown'): the line of work (thing) and, when one is opened by
// itself, the session (key); neither for the Planner's own conversation.
// The left column lights the row it names.
function noteShown() {
  const thing = st.sess ? st.sess.thing : st.thing ? st.thing.id : '';
  nzBus.dispatchEvent(new CustomEvent('planner:shown', { detail: { thing, key: st.sess ? st.sess.key : '' } }));
}

// openPlannerSession opens key by itself in the middle column, folding the
// phone's left block a title was tapped in, and marks its new result read.
// opts.raw opens it on its raw record, tool calls and all (D124: a card's
// 原始记录, its digest's 看原始记录), scrolled to the latest, also when it is
// open already. Every other opening starts on its milestones: the switch is
// not remembered, or a title clicked later would open raw too. opts.thing
// is the line of work it is opened from and opts.thingName its name: the
// line shown stays under it, any other closes.
export function openPlannerSession(key, opts) {
  if (!key || key === PLANNER_KEY) return;
  const raw = !!(opts && opts.raw);
  const thing = (opts && opts.thing) || (st.thing && st.thing.has(key) ? st.thing.id : '');
  const thingName = thing ? (opts && opts.thingName) || (st.thing && st.thing.id === thing ? st.thing.name : '') : '';
  showPlannerLeft(false, true);
  // Opening it looks at its new result (§15.12 ④), also a remote node's,
  // which no viewing frame reaches.
  if (!isBack(key)) seenTask(key);
  if (st.sess && st.sess.key === key) {
    if (thing && st.sess.thing !== thing) {
      st.sess.thing = thing;
      st.sess.thingName = thingName;
      paintSessionStatus();
      noteShown();
    }
    // Switched or on its raw record already, it lands on the latest.
    if (raw) {
      st.sess.raw = true;
      paintSessionPane(true, []);
    }
    return;
  }
  if (st.thing && st.thing.id !== thing) st.thing.close(true);
  pushEntry(ENTRY_SESS, !!st.thing);
  if (st.sess) closePlannerSession(true);
  else stashDraft();
  st.sess = { key, node: plannerHost.node, events: [], uuids: new Set(), lastTime: 0, raw, loading: false, gen: 0, timer: 0, thing, thingName };
  noteShown();
  restoreDraft();
  $('planner-main')?.classList.add('pl-sess-open');
  const pane = $('pl-sess');
  if (pane) { pane.hidden = false; pane.dataset.key = key; pane.dataset.node = plannerHost.node; }
  const box = $('pl-sess-stream');
  if (box) box.innerHTML = '<div class="pl-empty">正在加载…</div>';
  paintSessionStatus();
  followPlannerSubject(key);
  loadSession(true);
  refreshHealth($('pl-sess-line')?.parentElement);
  st.sess.timer = setInterval(() => {
    if (document.hidden || ui.activeView !== 'planner') return;
    loadSession(false);
  }, SESS_POLL_MS);
}

// closePlannerSession closes the session opened by itself: back to the line
// of work it was opened over, else to the Planner's conversation. quiet
// keeps the workbench on its subject (another session is about to open, and
// takes its history entry and the box). fromBack: a back closed it, its
// entry is gone.
export function closePlannerSession(quiet, fromBack) {
  const p = st.sess;
  if (!p) return;
  clearInterval(p.timer);
  stashDraft();
  st.sess = null;
  if (!quiet) {
    restoreDraft();
    if (!fromBack) popEntry(ENTRY_SESS);
  }
  $('planner-main')?.classList.remove('pl-sess-open');
  const pane = $('pl-sess');
  if (pane) { pane.hidden = true; delete pane.dataset.key; delete pane.dataset.node; }
  const box = $('pl-sess-stream');
  if (box) box.innerHTML = '';
  paintStop();
  if (!quiet) {
    paintComposer();
    followPlannerSubject(PLANNER_KEY);
    noteShown();
  }
}

// ---- 交给 Planner ----

// handoffKey is the chat view's session that can be handed over: one naozhi
// runs on the Planner's node, the only sessions it can read.
function handoffKey() {
  const key = selection.key;
  if (!key || isDiscoveredKey(key) || (selection.node || 'local') !== plannerHost.node || key.startsWith('planner:')) return '';
  return key;
}

// watchedInput is the #msg-input whose edits repaint #btn-handoff: typing,
// and the draft restores, sends and dictation that set it without an input
// event.
let watchedInput = null;

// paintHandoffButton shows #btn-handoff (renderMainShell's input row) for
// the selected session while planner.enabled is on; with nothing typed there
// is nothing to hand over, so it is disabled (and hidden on phone, by CSS on
// data-empty).
export function paintHandoffButton() {
  const btn = $('btn-handoff');
  if (!btn) return;
  const input = $('msg-input');
  if (input && input !== watchedInput) {
    watchedInput = input;
    new MutationObserver(paintHandoffButton).observe(input, { childList: true, characterData: true, subtree: true });
  }
  if (!st.status) { fetchPlannerStatus(); btn.hidden = true; return; }
  btn.hidden = !st.status.enabled;
  const key = handoffKey();
  const empty = !getMsgValue(input);
  btn.disabled = st.sending || !plannerUsable() || !key || empty;
  btn.toggleAttribute('data-empty', empty);
  btn.title = st.status.stopped ? '已停用 Planner（在 Planner 页面恢复）'
    : !key ? (isLocalNode(plannerHost.node) ? '只能交出本机由 naozhi 运行的会话' : '只能交出 Planner 所在机器上由 naozhi 运行的会话')
      : empty ? '先在输入框里写要交给 Planner 的事'
        : '把这个会话和输入框里的话一起交给 Planner';
}

function showHandoffNote() {
  const area = $('input-area');
  if (!area) return;
  let note = $('handoff-note');
  if (!note) {
    area.insertAdjacentHTML('afterbegin', '<div class="handoff-note" id="handoff-note" role="status"></div>');
    note = $('handoff-note');
  }
  note.innerHTML = '已交给 Planner <button type="button" class="pl-link" data-action="planner-goto">去 Planner 页面 ›</button>';
  clearTimeout(st.noteTimer);
  st.noteTimer = setTimeout(() => $('handoff-note')?.remove(), NOTE_MS);
}

// handoff sends key with text and the chat view's input's attachments.
async function handoff(key, text, done) {
  if (st.sending) return;
  if (filesBlockSend()) return;
  st.sending = true;
  paintHandoffButton();
  paintComposer();
  // What goes is key's as it is now, to the Planner of its node: another
  // session may be opened, or Planner shown, while this waits. The text stays
  // in key's box, or its draft once another session is opened, until the
  // Planner took it.
  const node = plannerHost.node;
  const files = hostRemote() ? [] : composer.pendingFiles.slice();
  const s = sid(key, node);
  try {
    await awaitPendingOrients(files);
    noteMaybe('chat', s, text);
    await sendToPlanner(node, text, key, files.map((f) => f.id).filter(Boolean));
    takeMaybe('chat', s);
    if (perSession.drafts[s] === text) delete perSession.drafts[s];
    dropSentFiles(files, key, node);
    done();
  } catch (e) {
    if (e.status) takeMaybe('chat', s);
    if (filesConsumed(e)) {
      dropSentFiles(files, key, node);
      showToast('附件已失效，请重新添加后再发送', 'warning');
    }
    showToast('没有交给 Planner：' + apiError(e), 'error');
  } finally {
    st.sending = false;
    saveDrafts();
    paintHandoffButton();
    paintComposer();
  }
}

registerActions({
  'planner-composer-send': () => sendFromComposer(),
  'planner-open-session': (el) => {
    const raw = el.dataset.raw === '1';
    // A card's "⋯" it was picked from has done its part.
    if (raw) closeTaskActs();
    openPlannerSession(el.dataset.key, { raw, thing: el.dataset.thing || '' });
  },
  // The breadcrumb's "Planner": the Planner's own conversation.
  'planner-close-session': () => showPlannerHome(),
  // The breadcrumb's line of work: its conversation, which the session was
  // opened over; shown anew when the column no longer holds it.
  'planner-back-thing': () => {
    const p = st.sess;
    if (!p) return;
    if (p.thing && !(st.thing && st.thing.id === p.thing)) {
      // Showing the line closes the session; a line that ended since is
      // not shown (planner_thing.js says so), and the session stays.
      nzBus.dispatchEvent(new CustomEvent('planner:thing', { detail: { id: p.thing, name: p.thingName, key: '' } }));
      return;
    }
    closePlannerSession(false);
  },
  'planner-sess-raw': () => {
    const p = st.sess;
    if (!p) return;
    p.raw = !p.raw;
    paintSessionPane(true, []);
  },
  'planner-handoff': () => {
    const key = handoffKey();
    if (!key) return;
    const input = $('msg-input');
    const text = getMsgValue(input);
    handoff(key, text, () => {
      if (input && getMsgValue(input) === text) setMsgValue(input, '');
      showHandoffNote();
    });
  },
  // An example of the empty conversation fills the input box and sends
  // nothing: the text without its "…", the caret where it was.
  'planner-example': (el) => {
    const input = $('pl-input');
    if (!input || input.disabled) return;
    const raw = el.dataset.text || '';
    const at = raw.indexOf('…');
    input.value = raw.replace('…', '');
    fitInput(input, BOX_MAX_PX);
    input.focus();
    const caret = at < 0 ? input.value.length : at;
    input.setSelectionRange(caret, caret);
  },
  'planner-goto': () => {
    $('handoff-note')?.remove();
    shell.setActivityView('planner');
  },
});

// A new socket may follow a restart that flipped planner.enabled.
wsm.onReady(fetchPlannerStatus);
// Another node's Planner: its switch, its sessions.
nzBus.addEventListener('planner:node', () => {
  st.status = null;
  // A 追问 on a reply of the Planner the page no longer shows goes with it.
  closePlannerScratch();
  // The box goes with the Planner it was written for.
  if (st.sess || st.thing) showPlannerHome();
  else { stashDraft(); restoreDraft(); }
  fetchPlannerStatus();
});
nzBus.addEventListener('session:select', () => paintHandoffButton());
// 重新打开 put it back: the status line and the input box follow.
nzBus.addEventListener('tasks:changed', () => { paintStop(); if (st.sess) paintSessionStatus(); });
