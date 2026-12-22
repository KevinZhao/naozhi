// resume_state.js — a page the phone killed in the background opens where it
// was left (docs/rfc/mobile-pwa-basics.md B3): the view, or the session on
// screen, is noted as the page goes away and entered again once the sessions
// list holds it. Phone width only: a desktop tab is reloaded on purpose.
// It also has the drafts written as the page goes away (draft_store.js).
// Layering: never import dashboard.js back; it is entered through the shell.
import { lsGet, lsRemove, lsSet } from './platform.js';
import { composer, perSession, selection, sessionList, ui } from './state.js';
import { sid } from './session_ident.js';
import { adoptDrafts, saveDrafts } from './draft_store.js';
import { linkPending } from './notify.js';
import { onSessionsApplied } from './session_list.js';
import { shell } from './shell.js';
import { isMobile } from './utilities.js';

const LS_KEY = 'resume';
const MAX_AGE_MS = 12 * 3600 * 1000;
// WAIT_MS bounds the wait for the session: a remote node's come some seconds
// after the primary restarted.
const WAIT_MS = 30000;

// left is the place to go back to, null once gone to or given up. Until then
// nothing is noted: leaving at once must not replace it with an empty page.
// A link the page was opened by wins, wherever it leads.
let left = isMobile() && !linkPending() ? lsGet(LS_KEY, null) : null;
if (!left || typeof left !== 'object' || !(Date.now() - left.at < MAX_AGE_MS)) left = null;

function settle() {
  left = null;
  for (const t of ['pointerdown', 'keydown']) window.removeEventListener(t, touched, true);
}

// Signing in comes before the list and is not going elsewhere.
const signingIn = () => !!document.getElementById('token-input');
function touched() { if (!signingIn()) settle(); }
function expire() {
  if (signingIn()) setTimeout(expire, WAIT_MS);
  else settle();
}

// resume enters the place left, or waits for its session to be listed.
// Anything opened meanwhile wins over it.
function resume() {
  if (!left) return;
  const { view, key, node, fromPlanner } = left;
  if (selection.key || ui.activeView !== 'chat') { settle(); return; }
  if (view !== 'chat') {
    settle();
    shell.setActivityView(view);
    return;
  }
  const fresh = !!perSession.workspaces[key] && (perSession.nodes[key] || 'local') === node;
  if (!fresh && !sessionList.sessionsData[sid(key, node)]) return;
  settle();
  shell.selectSession(key, node);
  selection.fromPlanner = !!fromPlanner;
}

function note() {
  if (left) return;
  if (!isMobile()) { lsRemove(LS_KEY); return; }
  const inChat = ui.activeView === 'chat';
  // The list on screen is where a page opens anyway.
  if (inChat && (!selection.key || !document.body.classList.contains('mobile-chat-view'))) { lsRemove(LS_KEY); return; }
  const at = { view: ui.activeView, at: Date.now() };
  lsSet(LS_KEY, inChat ? Object.assign(at, { key: selection.key, node: composer.owner?.node || 'local', fromPlanner: selection.fromPlanner }) : at);
}

function leaving() {
  saveDrafts();
  note();
}
document.addEventListener('visibilitychange', () => { if (document.hidden) leaving(); });
window.addEventListener('pagehide', leaving);
window.addEventListener('storage', (e) => { if (e.key === 'nz:drafts') adoptDrafts(); });

if (left) {
  for (const t of ['pointerdown', 'keydown']) window.addEventListener(t, touched, true);
  setTimeout(expire, WAIT_MS);
  onSessionsApplied(resume);
}
