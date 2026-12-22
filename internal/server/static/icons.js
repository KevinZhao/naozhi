// icons.js — the dashboard's glyph set: ICONS and the Clawd mascot SVG. A
// leaf with no imports.

// "Clawd" pixel mascot for claude-backend assistant turns. Sourced from
// the Custom Brand Icons set, icon `cbi:claude-clawd`
// (https://github.com/elax46/custom-brand-icons), licensed CC BY-NC-SA
// 4.0. Naozhi ships under BSL 1.1 (non-commercial Additional Use Grant
// through 2030-03-21), so the NC clause is compatible for the current
// licensed term — see ATTRIBUTIONS.md. Fill flows from currentColor so
// the rust hex lives once in dashboard.html as --nz-clawd-rust (CSS sets
// .cc-clawd { color: var(--nz-clawd-rust) }) — no inline hex in JS.
export const CLAWD_SVG = '<svg class="cc-clawd" viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><path fill="currentColor" d="M4.5 6h15v5H22v2h-2.5v3h-1v2H17v-2h-1v2h-1.5v-2h-5v2H8v-2H7v2H5.5v-2h-1v-3H2v-2h2.5ZM7 8v3h1V8Zm9 0v3h1V8Z"/></svg>';

// ICONS — single source of truth for the non-SVG glyph set. Before
// this map the dashboard carried four parallel icon notations (SVG consts,
// `&#x..;` / `&#..;` HTML entities, bare Unicode glyphs like `✎ ⎘`, and raw
// `\u{..}` escapes) with the same semantic icon spelled differently at each
// call site. Centralising here means one icon → one definition → one notation.
//
// Notation rule: literal Unicode glyph characters (one form, no mixing decimal
// `&#128277;` with hex `&#x2328;`, no mixing `\u{1f464}` lowercase with
// `\u{1F916}` uppercase). Literal glyphs are the only notation that renders
// correctly in BOTH consumption contexts used here: dropped raw into innerHTML
// / template strings, and passed through esc() (which would HTML-escape an
// entity's `&` into `&amp;` and show it verbatim). SVG-backed icons
// keep dedicated *_SVG consts: CLAWD_SVG above, the rest in sidebar_project.js.
export const ICONS = {
  close:    '×', // dismiss / close affordance
  back:     '←', // mobile back
  navUp:    '▲', // previous user message
  navDown:  '▼', // next user message
  edit:     '✎', // rename / edit
  copy:     '⎘', // copy key
  trash:    '🗑', // delete
  attach:   '📎', // attach file
  mic:      '🎤', // voice input
  keyboard: '⌨', // keyboard input
  send:     '➤', // send message
  stop:     '■', // interrupt turn
  download: '⬇', // download
  downArrow:'↓', // file-row download (thinner, paired with ↗)
  preview:  '↗', // preview / ask-aside
  gear:     '⚙', // init / system event
  user:     '&gt;_', // user event — brand ">_" terminal prompt mark (rust mono, see .event.user .event-icon)
  spark:    '✦', // assistant text event (non-claude backends)
  todo:     '☰', // todo event
  robot:    '🤖', // subagent badge / agent count
  galleryPrev:  '‹', // lightbox previous image
  galleryNext:  '›', // lightbox next image
  zoomOut:      '−', // lightbox zoom out
  zoomIn:       '+', // lightbox zoom in
  rotateLeft:   '↺', // lightbox rotate left
  rotateRight:  '↻', // lightbox rotate right
};

const phoneSvg = (body) => '<svg class="nz-only-phone nz-ph-icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">' + body + '</svg>';

// PHONE_ICONS are line icons the phone layout shows where a wide screen has a
// glyph or a word (docs/rfc/mobile-layout.md); .nz-only-phone hides them there.
export const PHONE_ICONS = {
  back:      phoneSvg('<path d="M15 5l-7 7 7 7"/>'),
  menu:      phoneSvg('<circle cx="5" cy="12" r="1.2" fill="currentColor"/><circle cx="12" cy="12" r="1.2" fill="currentColor"/><circle cx="19" cy="12" r="1.2" fill="currentColor"/>'),
  workbench: phoneSvg('<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M14 4v16"/>'),
  attach:    phoneSvg('<path d="M12 5v14M5 12h14"/>'),
  mic:       phoneSvg('<rect x="9" y="3" width="6" height="11" rx="3"/><path d="M5 11a7 7 0 0 0 14 0M12 18v3"/>'),
  keyboard:  phoneSvg('<rect x="2.5" y="6" width="19" height="12" rx="2"/><path d="M6 10h.01M10 10h.01M14 10h.01M18 10h.01M8 14h8"/>'),
  chevron:   phoneSvg('<path d="M9 6l6 6-6 6"/>'),
};

// iconFor is icon name in both layouts: ICONS' glyph and the phone's line icon.
export const iconFor = (name) => '<span class="nz-only-wide">' + ICONS[name] + '</span>' + PHONE_ICONS[name];
