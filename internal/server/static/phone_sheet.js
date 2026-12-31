// phone_sheet.js — the phone's bottom sheet (docs/rfc/mobile-layout.md
// §4.3): one at a time, holding the session's "⋯" menu or a picker opened
// from it, with one history entry {view: 'sheet'} so the system back closes
// the sheet and nothing under it.
// Layering: imports utilities and nz_util only; what it shows is the caller's.
import { isComposingKey, nzBus, trapFocus } from './nz_util.js';
import { isMobile, mobileQuery, pushView, replaceView } from './utilities.js';

const VIEW = 'sheet';
// history.back() answers with a popstate; past this the callback waiting for
// it runs anyway.
const BACK_WAIT_MS = 500;

let cur = null; // {root, onClose}
let waiting = null; // {fn, timer}: what runs once the entry is taken back

const ours = () => !!(history.state && history.state.view === VIEW);

// sheetBox is what the sheet shows, null when closed: an answer that comes
// late compares it with the one it was asked from.
export const sheetBox = () => (cur ? cur.root.firstElementChild : null);
export const sheetHolds = (el) => !!(cur && el && cur.root.contains(el));

// openSheet shows box (a role=dialog element) in the sheet; over an open one
// it takes that one's place and history entry. onClose runs when box leaves
// the sheet, however it does.
export function openSheet(box, { onClose } = {}) {
  if (cur) {
    const left = cur.onClose;
    cur.onClose = onClose;
    if (left) left();
    cur.root.replaceChildren(box);
    box.setAttribute('tabindex', '-1');
    box.focus({ preventScroll: true });
    return;
  }
  const root = document.createElement('div');
  root.className = 'phone-sheet';
  root.append(box);
  root.addEventListener('click', (e) => { if (e.target === root) closeSheet(); });
  document.body.append(root);
  cur = { root, onClose };
  trapFocus(root);
  pushView({ view: VIEW });
}

function teardown() {
  const { root, onClose } = cur;
  cur = null;
  root.remove();
  if (onClose) onClose();
}

function runWaiting() {
  if (!waiting) return;
  const { fn, timer } = waiting;
  waiting = null;
  clearTimeout(timer);
  fn();
}

// closeSheet closes the sheet and takes its history entry back; then runs
// once that is done, so it may move through the history itself.
export function closeSheet(then) {
  const back = !!cur && isMobile() && ours();
  if (cur) teardown();
  if (!back) {
    if (then) then();
    return;
  }
  if (then) waiting = { fn: then, timer: setTimeout(runWaiting, BACK_WAIT_MS) };
  history.back();
}

// dropSheet closes the sheet because the page under it goes elsewhere (a
// notification's link, another view, the session gone). Its entry becomes the
// chat's: a back still on its way would pop the entry that place pushes.
export function dropSheet() {
  if (!cur) return;
  if (ours()) replaceView({ view: 'chat' });
  teardown();
}

window.addEventListener('popstate', () => {
  if (cur && !ours()) teardown();
  // A forward, or a back over a link followed from the sheet: nothing is here.
  if (!cur && ours()) history.back();
  // After the other popstate listeners have seen this one.
  if (waiting) setTimeout(runWaiting);
});

// Ahead of the panes' own Esc, which close what is under the sheet; a dialog
// opened over it (Ctrl+K, the login) takes its own first.
window.addEventListener('keydown', (e) => {
  if (!cur || e.key !== 'Escape' || isComposingKey(e)) return;
  if (document.querySelector('.modal-overlay, .cmd-palette-overlay')) return;
  e.preventDefault();
  e.stopPropagation();
  closeSheet();
}, true);

nzBus.addEventListener('session:select', dropSheet);
mobileQuery().addEventListener('change', (e) => { if (!e.matches) dropSheet(); });

// A page reloaded with the sheet open keeps its entry with no sheet.
if (ours()) history.back();
