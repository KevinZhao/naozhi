// ask_card.js — the AskUserQuestion card (提问): its renderer, the
// option-toggle and submit handlers, and the answered-lock that history and
// live user events apply. An answered card folds to one line — 已回答：<选择>,
// or 已按建议选：<选择> · 撤回 when custody answered it by the recommended
// option, whose message then shows no bubble of its own. event_render.js
// imports the renderer; dashboard.js registers the two data-action handlers.
import { NZ_CONTRACT } from './contract.js';
import { selection, sessionList, transcript } from './state.js';
import { esc, escAttr, showToast } from './nz_util.js';
import { featureForCurrent } from './features.js';
import { formatTimeFull } from './utilities.js';
import { custodyMessage, isSuggestedMessage, optionText, suggestedChoice, undoHtml } from './custody.js';
import { sid } from './session_ident.js';
import { nodeAPI } from './planner_host.js';
import { unwatchSend, watchSend } from './late_failure.js';

// answers holds what answered each card (tool_use_id → {text, custody, id,
// header: a single question's header, which its line leaves out, logged: the
// session got a message since}),
// folded the custody answers shown on their card instead of a bubble (by
// the bubble id custody.js's 撤回 names).
const answers = new Map();
const folded = new Set();

const bubbleID = (e) => e.uuid || String(e.time || '');

// answerOf is what user event e answered a card with.
function answerOf(e) {
  const custody = e.source === 'custody' && isSuggestedMessage(e);
  const text = custody ? custodyMessage(e).body : (e.detail || e.summary || '');
  return { text, custody, id: bubbleID(e) };
}

// noteAnswer records e as the answer to card tuid; header is the card's
// single question's header ('' for several).
function noteAnswer(tuid, e, header) {
  if (!e) return;
  const a = Object.assign(answerOf(e), { header: header || '' });
  answers.set(tuid, a);
  if (a.custody) folded.add(a.id);
}

// isFoldedAnswer reports whether user event e is custody's answer a card
// shows on its own line: no bubble renders for it.
export function isFoldedAnswer(e) {
  return !!e && e.type === 'user' && e.source === 'custody' && folded.has(bubbleID(e));
}

// answerText is an answer as the card line shows it: the trailing period,
// the recommended markers and a single question's "<header>: " left out.
function answerText(a) {
  const t = suggestedChoice(a.text);
  return a.header && t.startsWith(a.header + ': ') ? t.slice(a.header.length + 2) : t;
}

// SHORT_QUESTION is how many characters of a question an answered card's
// line keeps.
const SHORT_QUESTION = 40;

// shortQuestion is what an answered card's line keeps of what it asked, the
// whole in its title: a single question cut short, or several's headers. On
// a phone, with no hover for the title, it is what says what custody's
// answer answered.
function shortQuestion(items) {
  const qs = (items || []).filter(Boolean);
  const text = qs.length === 1 ? (qs[0].question || qs[0].header || '')
    : qs.map((it) => it.header || it.question || '').filter(Boolean).join('、');
  const cps = Array.from(String(text).replace(/\s+/g, ' ').trim());
  return cps.length > SHORT_QUESTION ? cps.slice(0, SHORT_QUESTION).join('') + '…' : cps.join('');
}

// singleHeader is the header of a card's only question, '' otherwise.
const singleHeader = (items) => (Array.isArray(items) && items.length === 1 && items[0] && items[0].header) || '';

// answeredHtml is an answered card's line; sk is the card's session.
function answeredHtml(tuid, sk) {
  const a = answers.get(tuid);
  if (!a || !a.text) return '已回答';
  if (!a.custody) return '已回答：<span class="ask-choice">' + esc(answerText(a)) + '</span>';
  return '已按建议选：<span class="ask-choice">' + esc(answerText(a)) + '</span>' +
    '<span class="custody-sep" aria-hidden="true">·</span>' + undoHtml(sk, a.id);
}

// cardSession is the session a card belongs to, from its DOM ancestry: the
// scratch drawer's; the one a card names itself (data-ask-key, with
// data-ask-node its node: a line of work's conversation on the Planner page
// lists the cards of several sessions, planner_thing.js); the Planner
// page's opened session; else the selection.
function cardSession(card) {
  if (card && card.closest && card.closest('#aside-drawer')) return { key: selection.scratchKey || '', node: 'local' };
  const own = card && card.closest && card.closest('[data-ask-key]');
  if (own) return { key: own.dataset.askKey, node: own.dataset.askNode || 'local' };
  if (card && card.closest && card.closest('#pl-sess')) return { key: card.closest('#pl-sess').dataset.key || '', node: card.closest('#pl-sess').dataset.node || 'local' };
  return { key: selection.key, node: selection.node };
}

// foldCard folds a card on screen to its answered line.
function foldCard(card, tuid) {
  card.classList.add('ask-done');
  if (answers.get(tuid)?.custody) card.classList.add('custody-suggested-msg');
  const content = card.querySelector('.event-content');
  if (!content) return;
  let status = content.querySelector('.ask-status');
  if (!status) {
    status = document.createElement('div');
    status.className = 'ask-status';
    content.appendChild(status);
  }
  status.innerHTML = answeredHtml(tuid, cardSession(card));
}

// hydrateAskAnsweredFromHistory walks a time-sorted event list and marks
// every ask_question whose tool_use_id is followed by at least one user
// event as already-answered. Called from onHistory before rendering.
export function hydrateAskAnsweredFromHistory(events) {
  if (!Array.isArray(events)) return;
  for (let i = 0; i < events.length; i++) {
    const e = events[i];
    if (!e || e.type !== 'ask_question') continue;
    const tuid = (e.ask_question && e.ask_question.tool_use_id) || e.tool_use_id || '';
    if (!tuid) continue;
    // Any later user event → this question was answered by some surface.
    for (let j = i + 1; j < events.length; j++) {
      if (events[j] && events[j].type === 'user') {
        transcript.askAnswered.add(tuid);
        noteAnswer(tuid, events[j], singleHeader(e.ask_question.items));
        break;
      }
    }
  }
}

// lockRenderedAskCards applies hydrateAskAnsweredFromHistory's rule to the
// live DOM: a `user` event landing incrementally (WS onEvent, onHistory
// backfill, poll appendEvents) means every AskUserQuestion card already on
// screen was answered on some surface (Feishu, the input box, another tab), so
// it must lock now — not only after a reload replays history. Without this the
// stale card stayed submittable and pushed an out-of-date answer into the
// next turn. Idempotent: cards onAskSubmit already locked are skipped
// via the existing .ask-status marker. ev is the user event answering them,
// when the caller has it: a card it answers folds to its line. only, when
// given, picks the cards the event answers: a pane that holds several
// sessions' cards locks those of the session that got the message.
export function lockRenderedAskCards(scrollEl, ev, only) {
  if (!scrollEl) return;
  scrollEl.querySelectorAll('.event.ask_question[data-tool-use-id]').forEach(card => {
    const tuid = card.getAttribute('data-tool-use-id') || '';
    if (!tuid || (only && !only(card))) return;
    const fresh = !card.classList.contains('ask-done');
    transcript.askAnswered.add(tuid);
    if (answers.has(tuid)) answers.get(tuid).logged = true;
    const heads = card.querySelectorAll('.ask-q-group');
    if (fresh && !answers.has(tuid)) noteAnswer(tuid, ev, heads.length === 1 ? (heads[0].querySelector('.ask-q-header')?.textContent || '') : '');
    card.querySelectorAll('.ask-opt, .ask-submit').forEach(b => { b.disabled = true; });
    // onAskSubmit's failure rollback left a card actionable; a user event
    // from another surface has since answered it, so its failure copy goes.
    if (fresh) foldCard(card, tuid);
  });
}

// renderAskQuestionCard renders card e of session sk (for 撤回 on its line).
export function renderAskQuestionCard(e, sk) {
  const aq = e.ask_question;
  // data-uuid as eventHtml writes it: the watermark millisecond a poll or a
  // resubscribe re-delivers is deduped by it, so without it every redelivery
  // appends another live copy of the card.
  const uuidAttr = e.uuid ? ' data-uuid="' + escAttr(e.uuid) + '"' : '';
  if (!aq || !Array.isArray(aq.items) || aq.items.length === 0) {
    // Defensive: if payload missing, fall back to a plain status bubble.
    return '<div class="event ask_question"' + uuidAttr + '><span class="event-icon">?</span>' +
      '<div class="event-content">' + esc(e.summary || 'AskUserQuestion') + '</div></div>';
  }
  // Multi-Backend RFC §8.3 D12 — when the active session's backend doesn't
  // declare askuser, render a degraded card that lists the questions/options
  // as plain text and tells the operator to type the answer manually. Stops
  // the interactive submit-handler from sending an answer the backend can't
  // route (kiro 2.3.0 has no AskUserQuestion equivalent — V13 validation).
  if (!featureForCurrent('askuser')) {
    const lines = aq.items.map(it => {
      const header = it && it.header ? '<strong>' + esc(it.header) + '</strong>: ' : '';
      const q = it && it.question ? esc(it.question) : '';
      const opts = (it && Array.isArray(it.options))
        ? it.options.map(o => '· ' + esc((o && o.label) || '')).join('<br>')
        : '';
      return '<div class="ask-degraded-q">' + header + q +
        (opts ? '<div class="ask-degraded-opts">' + opts + '</div>' : '') + '</div>';
    }).join('');
    return '<div class="event ask_question ask-degraded"' + uuidAttr + '><span class="event-icon">?</span>' +
      '<div class="event-content">' +
        '<div class="ask-degraded-hint">' +
          '当前后端不支持 AskUserQuestion，请直接回复你的选择：' +
        '</div>' + lines +
      '</div></div>';
  }
  // A question with zero options would deadlock the submit button
  // (updateAskSubmitState requires every group to have a .selected option,
  // and a group with no .ask-opt can never satisfy that). Rather than
  // render a broken card, fall back to a simple label and log at debug so
  // the malformed payload surfaces in dev tools.
  const hasDegenerateItem = aq.items.some(it => !it || !Array.isArray(it.options) || it.options.length === 0);
  if (hasDegenerateItem) {
    return '<div class="event ask_question"' + uuidAttr + '><span class="event-icon">?</span>' +
      '<div class="event-content">' + esc(e.summary || 'AskUserQuestion (malformed: empty options)') + '</div></div>';
  }
  const tuid = aq.tool_use_id || '';
  const locked = transcript.askAnswered.has(tuid);
  const groups = aq.items.map((item, qi) => {
    const header = item.header ? '<div class="ask-q-header">' + esc(item.header) + '</div>' : '';
    const question = '<div class="ask-q-text">' + esc(item.question || '') + '</div>';
    const multi = !!item.multi_select;
    const opts = (item.options || []).map((opt, oi) => {
      // Buttons toggle a .selected class only; nothing is sent until the
      // card-level submit. data-* attrs carry the minimal info the compose
      // step needs so the handler doesn't have to walk the aq tree.
      return '<button class="ask-opt" type="button"' +
        ' data-tuid="' + escAttr(tuid) + '"' +
        ' data-qi="' + qi + '"' +
        ' data-oi="' + oi + '"' +
        ' data-multi="' + (multi ? '1' : '0') + '"' +
        ' data-header="' + escAttr(item.header || '') + '"' +
        ' data-label="' + escAttr(opt.label || '') + '"' +
        (locked ? ' disabled' : '') +
        ' data-action="ask-option-toggle">' +
        '<span class="ask-opt-label">' + esc(optionText(opt.label)) + '</span>' +
        (opt.description ? '<span class="ask-opt-desc">' + esc(opt.description) + '</span>' : '') +
        '</button>';
    }).join('');
    const hint = multi
      ? '<div class="ask-q-hint">可多选</div>'
      : '';
    return '<div class="ask-q-group" data-qi="' + qi + '" data-multi="' + (multi ? '1' : '0') + '">' +
      header + question + hint +
      '<div class="ask-opts">' + opts + '</div>' +
      '</div>';
  }).join('');
  // Single bottom submit: always starts disabled (no selection yet); either
  // unlocked dynamically by updateAskSubmitState when every group has ≥1
  // selected option, or permanently disabled if the card is locked
  // (replayed after a prior answer).
  const submitBtn =
    '<button class="ask-submit" type="button"' +
    ' data-tuid="' + escAttr(tuid) + '"' +
    ' disabled' +
    ' data-action="ask-submit">' + (aq.items.length > 1 ? '提交全部回答' : '提交') + '</button>';
  const status = locked
    ? '<div class="ask-status">' + answeredHtml(tuid, sk || { key: selection.key, node: selection.node }) + '</div>'
    : '';
  const done = locked ? ' ask-done' + (answers.get(tuid)?.custody ? ' custody-suggested-msg' : '') : '';
  const questions = aq.items.map((it) => (it && it.question) || '').filter(Boolean).join('\n');
  const timeAttr = e.time ? ' data-time="' + e.time + '" title="' + escAttr([formatTimeFull(e.time), questions].filter(Boolean).join('\n')) + '"' : '';
  return '<div class="event ask_question' + done + '"' + timeAttr +
    ' data-tool-use-id="' + escAttr(tuid) + '"' + uuidAttr + '>' +
    '<span class="event-icon">?</span>' +
    '<div class="event-content ask-card">' +
      '<div class="ask-title">提问' + (aq.items.length > 1 ? '<span class="ask-title-hint"> · 全部作答后提交</span>' : '') + '</div>' +
      '<span class="ask-q-short">' + esc(shortQuestion(aq.items)) + '</span>' +
      groups +
      '<div class="ask-submit-row">' + submitBtn + '</div>' +
      status +
    '</div></div>';
}

// Compose the final reply text from every question's chosen labels.
// Format: "Header1: Label1. Header2: A, B. Label-only question: Label."
// The final "." is added per group so grouping is unambiguous to CC.
// AQ4 verified this format is sufficient context for CC to continue.
function composeAskAnswerFromGroups(groups) {
  const parts = [];
  groups.forEach(g => {
    if (!g.labels.length) return;
    const h = (g.header || '').trim();
    const l = g.labels.map(s => s.trim()).filter(Boolean).join(', ');
    if (!l) return;
    parts.push(h ? (h + ': ' + l) : l);
  });
  if (parts.length === 0) return '';
  return parts.join('. ') + '.';
}

// Toggle the clicked option. Single-select: clear siblings in the same
// question group, mark the clicked one. Multi-select: just toggle.
// Then re-evaluate the submit button's disabled state.
export function onAskOptionToggle(btn) {
  const tuid = btn.dataset.tuid || '';
  if (!tuid || transcript.askAnswered.has(tuid)) return;
  const group = btn.closest('.ask-q-group');
  if (!group) return;
  const multi = group.dataset.multi === '1';
  if (multi) {
    btn.classList.toggle('selected');
  } else {
    group.querySelectorAll('.ask-opt').forEach(b => b.classList.remove('selected'));
    btn.classList.add('selected');
  }
  updateAskSubmitState(btn.closest('.event.ask_question'));
}

// Enable submit only when every question has at least one selected option.
function updateAskSubmitState(card) {
  if (!card) return;
  const groups = card.querySelectorAll('.ask-q-group');
  let allAnswered = groups.length > 0;
  groups.forEach(g => {
    if (!g.querySelector('.ask-opt.selected')) allAnswered = false;
  });
  const submit = card.querySelector('.ask-submit');
  if (!submit) return;
  submit.disabled = !allAnswered;
}

export function onAskSubmit(btn) {
  const tuid = btn.dataset.tuid || '';
  if (!tuid || transcript.askAnswered.has(tuid)) return;
  const card = btn.closest('.event.ask_question');
  if (!card) return;
  // Gather selections per question group.
  const groups = [];
  card.querySelectorAll('.ask-q-group').forEach(g => {
    const header = (g.querySelector('.ask-q-header') || {}).textContent || '';
    const labels = [];
    g.querySelectorAll('.ask-opt.selected').forEach(b => {
      const l = b.dataset.label || '';
      if (l) labels.push(l);
    });
    groups.push({ header: header, labels: labels });
  });
  const answer = composeAskAnswerFromGroups(groups);
  if (!answer) return;
  // Lock the card so re-clicks or slow network can't duplicate the send.
  transcript.askAnswered.add(tuid);
  const mine = { text: answer, custody: false, id: '', header: groups.length === 1 ? groups[0].header : '' };
  answers.set(tuid, mine);
  card.querySelectorAll('button').forEach(b => { b.disabled = true; });
  foldCard(card, tuid);
  // Route through the regular session send endpoint so queue / passthrough /
  // broadcast semantics all apply; we do NOT call sendMessage() because that
  // path reads from the input box and manages optimistic rendering — the card
  // already shows "已回答", so duplicating would clash.
  const unlock = (why) => {
    transcript.askAnswered.delete(tuid);
    answers.delete(tuid);
    card.classList.remove('ask-done');
    card.querySelectorAll('button').forEach(b => { b.disabled = false; });
    updateAskSubmitState(card);
    const status = card.querySelector('.ask-status');
    if (status) status.textContent = '发送失败：' + why;
  };
  // A failure after the answer was taken also says so aside: the reader has
  // moved on from the card, or a repaint put another in its place.
  sendAskAnswerViaAPI(answer, card, (why, unknown) => {
    if (unknown) { showToast('回答：' + why, 'warning', 8000); return; }
    // The session has the answer (a history read since put its own record of
    // it in place of mine): only its turn failed.
    if (mine.logged || answers.get(tuid) !== mine) { showToast('这一轮失败了：' + why, 'error', 8000); return; }
    unlock(why);
    showToast('回答没有发出：' + why, 'error', 8000);
  }).catch(err => unlock(err && err.message || err));
}

// sendAskAnswerViaAPI routes the composed answer text to the session that
// rendered the AskUserQuestion card. The renderer (eventHtml →
// renderAskQuestionCard) is shared between the main transcript, the scratch
// (aside) drawer, the Planner page's opened session and a line of work's
// conversation there, so we MUST pick the route from the card's DOM
// ancestry (cardSession) rather than the global selectedKey — otherwise an
// answer chosen inside the drawer would land in the parent session and
// silently bypass the scratch CLI process.
// failed hears of a send that fails after it was taken (watchSend).
async function sendAskAnswerViaAPI(text, card, failed) {
  const inScratch = !!(card && card.closest && card.closest('#aside-drawer'));
  // Scratch sessions are always local — never forward to a remote node.
  const { key, node } = cardSession(card);
  if (!key) throw new Error(inScratch ? 'no active scratch session' : 'no active session');
  const headers = { 'Content-Type': 'application/json' };
  const payload = { key: key, text: text };
  // A card of a line's conversation may be of a session put away: a session
  // send would start a new one under its key, so the answer goes the way
  // the line's messages do, which reopens it first (POST
  // /api/planner/fronts/send by key, on the node the line is of).
  const viaLine = !!(card && card.closest && card.closest('[data-ask-key]')) && !sessionList.sessionsData[sid(key, node || 'local')];
  const remote = !!node && node !== 'local';
  if (!viaLine && remote) payload.node = node;
  // Another node's gateway says in its answer whether the session of a line
  // started, and one of an older version takes no send_id.
  if (!viaLine || !remote) payload.send_id = watchSend(failed);
  const r = await fetch(viaLine ? nodeAPI(node, NZ_CONTRACT.API.planner_fronts_send) : NZ_CONTRACT.API.sessions_send, { method: 'POST', headers, body: JSON.stringify(payload) });
  if (!r.ok) {
    unwatchSend(payload.send_id);
    const raw = await r.text().catch(() => '');
    throw new Error('send failed: ' + r.status + ' ' + raw.slice(0, 200));
  }
}
