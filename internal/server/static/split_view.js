// split_view.js — the desktop split dock for the preview and 追问 panes.
// Layering: never import dashboard.js back; dashboard's module body runs
// initSplitWidth().
import { lsGet, lsRemove, lsSet } from './platform.js';
import { followPane, paneFollows } from './scroll_follow.js';
import { isMobile, stickEventsBottom } from './utilities.js';

/* ===== Split-view docking (desktop only) =====
   The preview (#fv-drawer) and 追问 (#aside-drawer) panes used to overlay the
   transcript as a fixed slide-over. On desktop we now dock them as a right-hand
   split: body.nz-split-open reserves `--nz-split-w` on .container so the
   transcript compresses into the remaining width and stays fully visible
   beside the pane. splitDock.enter/exit are called from the drawer
   open/close paths (openFilePreview / closeFilePreview / scratch showDrawer /
   hideDrawer). Phone keeps the original full-width overlay — every
   path here bails on a phone, and the CSS overrides are gated behind the
   opposite condition, so the two layouts never fight.

   The "keep the transcript's latest progress visible" requirement is handled
   by capturing whether the events pane was bottom-anchored BEFORE the width
   change, then re-pinning to the bottom AFTER layout settles — narrowing the
   transcript reflows text taller, which would otherwise leave the newest
   bubbles scrolled off-screen. */
const LS_SPLIT_W = 'split_w';
const MIN_W = 320;
// Reserve at least this much for the activity-bar + sidebar + transcript so
// the split can never swallow the whole window.
const MIN_LEFT = 420;
// MIN_MAIN is the narrowest the transcript beside the pane may get: its
// composer (attach, mic, input, 交给 Planner, send) still leaves room to type.
const MIN_MAIN = 420;
// dock.customW: the width the user dragged the seam to, which takes the place
// of the half-width; 0 for none. It is kept as dragged while a narrow window
// shows less of it. Seeded by initSplitWidth(), which dashboard's module body
// runs.
const dock = { customW: 0 };

// The pane defaults to HALF the dashboard width on PC. clampW still caps it
// so the transcript keeps MIN_MAIN beside what sits left of it — on a narrow
// desktop the "half" yields to that floor.
function splitDefaultW() {
  return Math.round(window.innerWidth / 2);
}
// chromeW is what stays left of the transcript while a pane is docked: the
// activity bar and the session sidebar, or the Planner page's left column,
// where they are not away (isTight).
function chromeW() {
  for (const el of document.querySelectorAll('#main, #planner-main .pl-center')) {
    const r = el.getBoundingClientRect();
    if (r.width > 0) return Math.max(0, r.left);
  }
  return 0;
}
// isTight is whether a docked pane, at its narrowest, leaves the conversation
// less than MIN_MAIN with the column left of it in place. A column that is
// away counts as if it were back, so the answer does not turn on itself.
function isTight() {
  if (isMobile()) return false;
  const col = document.getElementById(document.body.classList.contains('nz-view-planner') ? 'pl-left' : 'sidebar');
  const away = col && !col.getBoundingClientRect().width ? parseFloat(getComputedStyle(col).width) || 0 : 0;
  return window.innerWidth - chromeW() - away - MIN_MAIN < MIN_W;
}
function clampW(w) {
  const max = Math.max(MIN_W, window.innerWidth - Math.max(MIN_LEFT, chromeW() + MIN_MAIN));
  return Math.min(Math.max(w, MIN_W), max);
}
function applyW(w) {
  document.documentElement.style.setProperty('--nz-split-w', clampW(w) + 'px');
}
function currentW() {
  return parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--nz-split-w'));
}
// Cold-load: a persisted custom width wins; otherwise default to half.
export function initSplitWidth() {
  const savedW = parseFloat(lsGet(LS_SPLIT_W, 0));
  dock.customW = savedW >= MIN_W ? savedW : 0;
  applyW(dock.customW || splitDefaultW());
}

function workbenchOpen() {
  return !!document.getElementById('fv-drawer')?.classList.contains('fv-open');
}
function asideOpen() {
  return !!document.getElementById('aside-drawer')?.classList.contains('visible');
}
function anyDrawerOpen() { return workbenchOpen() || asideOpen(); }
// crowded is whether the open workbench has no room for the sidebar.
function crowded() { return workbenchOpen() && isTight(); }
// wantsSidebarAway is whether an open pane still has the sidebar fold away:
// 追问 always does, the workbench where it is crowded.
function wantsSidebarAway() { return asideOpen() || crowded(); }
// Was the transcript scrolled to (or near) the bottom? 40px slack mirrors
// the main-window wasBottom checks elsewhere.
function eventsAtBottom() {
  const el = document.getElementById('events-scroll');
  if (!el) return false;
  return el.scrollTop + el.clientHeight >= el.scrollHeight - 40;
}
// Re-pin to the bottom after a width change, but only if the user was
// already there — never drag them away from history they're reading.
function preserveBottom(wasBottom) {
  if (!wasBottom) return;
  requestAnimationFrame(() => {
    stickEventsBottom();
  });
}

function enter() {
  if (isMobile()) return;  // phone keeps the full-width overlay
  if (document.body.classList.contains('nz-split-open')) return;
  const wasBottom = eventsAtBottom();
  // The Planner page's left column yields by this class (views.css), before
  // the pane is sized beside it.
  document.body.classList.toggle('nz-split-tight', isTight());
  // The window may have been resized, or the sidebar opened, while the split
  // was closed.
  applyW(dock.customW || splitDefaultW());
  document.body.classList.add('nz-split-open');
  preserveBottom(wasBottom);
}
function exit() {
  // Keep the split open while either drawer is still docked.
  if (anyDrawerOpen()) return;
  if (!document.body.classList.contains('nz-split-open')) return;
  const wasBottom = eventsAtBottom();
  document.body.classList.remove('nz-split-open', 'nz-split-tight');
  preserveBottom(wasBottom);
}
// Preview and 追问 can be open at once and share the right strip. Whichever
// was opened LAST should stack on top. Stamp .nz-split-front on the given
// drawer and strip it from the other so exactly one pane is ever in front.
// Called from both open paths (openFilePreview / scratch showDrawer).
function bringToFront(which) {
  const ids = { preview: 'fv-drawer', scratch: 'aside-drawer' };
  const frontId = ids[which];
  if (!frontId) return;
  Object.values(ids).forEach(id => {
    const el = document.getElementById(id);
    if (el) el.classList.toggle('nz-split-front', id === frontId);
  });
}

// wireResizer: drag the seam to resize; double-click resets to the
// half-width default and re-enables auto-tracking.
function wireResizer(resizer) {
  if (!resizer) return;
  let startX, startW, dragBottom;
  function onMove(e) {
    // Strip grows when dragged left (toward smaller clientX). Width is the
    // distance from the seam to the right viewport edge.
    applyW(clampW(startW + (startX - e.clientX)));
    // Keep the transcript pinned to the bottom live during the drag.
    if (dragBottom) {
      const el = document.getElementById('events-scroll');
      if (el) el.scrollTop = el.scrollHeight;
    }
  }
  function onUp() {
    resizer.classList.remove('dragging');
    document.body.style.cursor = '';
    document.body.style.userSelect = '';
    document.removeEventListener('mousemove', onMove);
    document.removeEventListener('mouseup', onUp);
    const cur = currentW();
    // A manual drag opts out of half-width auto-tracking and persists the
    // chosen width.
    if (cur >= MIN_W) { lsSet(LS_SPLIT_W, Math.round(cur)); dock.customW = cur; }
  }
  resizer.addEventListener('mousedown', function(e) {
    e.preventDefault();
    startX = e.clientX;
    startW = currentW() || splitDefaultW();
    dragBottom = eventsAtBottom();
    resizer.classList.add('dragging');
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);
  });
  resizer.addEventListener('dblclick', function() {
    const wasBottom = eventsAtBottom();
    applyW(splitDefaultW());
    lsRemove(LS_SPLIT_W);
    dock.customW = 0;
    preserveBottom(wasBottom);
  });
}

// refit keeps the pane at half the window, or at the user's own width, within
// what the conversation leaves as the window or the column left of it changes.
// Only while a pane is open: else it would clobber a value before it is shown.
function refit() {
  if (!document.body.classList.contains('nz-split-open')) {
    // Opened full-screen on a phone that has since been turned or widened.
    if (anyDrawerOpen()) enter();
    return;
  }
  // A conversation narrowed by the window and given its width back here ends as
  // wide as it was: no ResizeObserver brings it back to its bottom, and the
  // browser's own move in between would read as the reader's (scroll_follow.js).
  const following = [...document.querySelectorAll('#events-scroll, .pl-events')]
    .filter((el) => el.clientHeight && paneFollows(el));
  document.body.classList.toggle('nz-split-tight', isTight());
  applyW(dock.customW || splitDefaultW());
  following.forEach(followPane);
}

wireResizer(document.getElementById('split-resizer'));
window.addEventListener('resize', refit);

// splitDock is the dock's API for the drawer modules and the sidebar; which
// drawers exist is known here alone.
const splitDock = { bringToFront, crowded, enter, exit, refit, wantsSidebarAway };


export {
  splitDock,
};
