// session_menu.js — the phone's "⋯" menu of the open session
// (docs/rfc/mobile-layout.md §4.4). On a phone the session header hides its
// small controls but keeps them, painted by their own modules; the menu
// lists them as labelled rows, and a row's tap is a click on the control. It
// watches the header while open, so a row follows its control.
// Layering: never import dashboard.js back.
import { selection } from './state.js';
import { esc, escAttr, registerActions } from './nz_util.js';
import { PHONE_ICONS } from './icons.js';
import { closeSheet, openSheet } from './phone_sheet.js';
import { mobileBack } from './mobile_nav.js';
import { dismissSession } from './tuning.js';
import { isMobile } from './utilities.js';

const headerEl = () => document.querySelector('#main > .main-header');
const text = (el) => (el ? el.textContent.trim() : '');

// noticeRows are the header's warnings with their whole text, which the
// header has in a title no finger can read.
function noticeRows(q) {
  return ['#header-exit .sc-exit', '#header-spawndiag .spawn-diag-tag', '#header-overlaydrift .overlay-drift-tag']
    .map(q).filter(Boolean).map((el) => ({ id: el.className, label: text(el), note: el.title, warn: true }));
}

// pickRow is a header control that opens a picker in this sheet's place.
function pickRow(id, label, el, value) {
  return el ? { id, label, value, el, pick: true } : null;
}

// switchRow is 托管 or 观察: its title's first line, less the state it
// opens with, says what it does.
function switchRow(id, el) {
  if (!el) return null;
  const line = el.title.split('\n')[0];
  const word = text(el.querySelector('.custody-chip-s'));
  return {
    id, label: text(el.querySelector('.custody-chip-l')), note: line.slice(line.indexOf('：') + 1), el,
    on: el.getAttribute('aria-pressed') === 'true', value: word === '开' || word === '关' ? '' : word,
  };
}

function prRows(q, header) {
  const rows = [...header.querySelectorAll('#header-pr .pr-chip-link')].map((a, i) => ({
    id: 'pr' + i, label: 'PR ' + text(a), value: i === 0 ? text(q('.pr-chip-action')) : '', href: a.href,
  }));
  const more = q('#header-pr .pr-chip-more');
  if (more) rows.push({ id: 'pr-more', label: '更早的 PR', note: more.title });
  return rows;
}

function runsRow(q) {
  const panel = document.getElementById('session-runs-panel');
  const note = text(q('#header-runstats'));
  const has = !!panel && !panel.hidden;
  if (!has && !note) return null;
  return { id: 'runs', label: '运行记录', note, run: has ? () => { panel.open = true; } : null, more: has };
}

function menuRows() {
  const header = headerEl();
  if (!header) return [];
  const q = (sel) => header.querySelector(sel);
  const model = q('#header-model');
  const task = q('#header-task .tk-reveal');
  const branch = q('#header-git .git-chip');
  const origin = q('.detail > .sc-origin');
  const rename = q('.btn-rename:not(.btn-download)');
  const save = q('.btn-download');
  const { key, node } = selection;
  return [
    ...noticeRows(q),
    pickRow('model', '模型', model, text(model).replace(/^·\s*/, '')),
    pickRow('effort', '档位', q('#header-effort .effort-tag'), text(q('#header-effort'))),
    pickRow('profile', '访问档', q('#header-access-profile'), text(q('#header-access-profile'))),
    switchRow('custody', q('#header-custody .custody-chip')),
    switchRow('watch', q('#header-custody .watch-chip')),
    task && { id: 'task', label: '在 Planner 中查看', value: text(q('#header-task .tk-badge')), run: () => task.click(), more: true },
    ...prRows(q, header),
    branch && { id: 'branch', label: '分支', note: text(branch.querySelector('.git-chip-text')) },
    origin && { id: 'origin', label: '来源', value: text(origin) },
    runsRow(q),
    rename && { id: 'rename', label: '重命名', run: () => rename.click() },
    save && { id: 'export', label: '导出为 Markdown', run: () => save.click() },
    { id: 'remove', label: '移除会话', danger: true, run: () => { mobileBack(); dismissSession(key, node); } },
  ].filter(Boolean);
}

function rowHtml(r) {
  const inner = '<span class="sm-main"><span class="sm-label">' + esc(r.label) + '</span>' +
    (r.note ? '<span class="sm-note">' + esc(r.note) + '</span>' : '') + '</span>' +
    (r.value ? '<span class="sm-value">' + esc(r.value) + '</span>' : '') +
    (r.on === undefined ? '' : '<span class="sm-switch" aria-hidden="true"></span>') +
    (r.pick || r.more || r.href ? PHONE_ICONS.chevron : '');
  const cls = 'sm-row' + (r.warn ? ' sm-warn' : '') + (r.danger ? ' sm-danger' : '');
  const id = ' data-row="' + escAttr(r.id) + '"';
  if (r.href) return '<a class="' + cls + '"' + id + ' href="' + escAttr(r.href) + '" target="_blank" rel="noopener noreferrer">' + inner + '</a>';
  if (!r.el && !r.run) return '<div class="' + cls + '"' + id + '>' + inner + '</div>';
  return '<button type="button" class="' + cls + '"' + id + (r.on === undefined ? '' : ' role="switch" aria-checked="' + r.on + '"') + '>' + inner + '</button>';
}

function openSessionMenu() {
  if (!isMobile() || !headerEl() || !selection.key) return;
  const box = document.createElement('div');
  box.className = 'session-menu';
  box.setAttribute('role', 'dialog');
  box.setAttribute('aria-modal', 'true');
  box.setAttribute('aria-label', '会话菜单');
  let rows = [];
  let html = '';
  const paint = () => {
    rows = menuRows();
    const next = rows.map(rowHtml).join('');
    if (next === html) return;
    html = next;
    const at = document.activeElement && box.contains(document.activeElement) ? document.activeElement.dataset.row : '';
    box.innerHTML = html;
    if (at) box.querySelector('[data-row="' + CSS.escape(at) + '"]')?.focus({ preventScroll: true });
  };
  box.addEventListener('click', (e) => {
    const el = e.target.closest('.sm-row');
    const r = el && rows.find((x) => x.id === el.dataset.row);
    if (!r) return;
    if (r.el) r.el.click();
    else if (r.run) closeSheet(r.run);
  });
  // The header is watched for its controls; #main's own children (not its
  // subtree, where the transcript streams) for a header put in its place.
  const watch = new MutationObserver(() => { observe(); paint(); });
  const main = document.getElementById('main');
  function observe() {
    watch.disconnect();
    watch.observe(main, { childList: true });
    const header = headerEl();
    if (header) watch.observe(header, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['title', 'aria-pressed', 'href'] });
    const runs = document.getElementById('session-runs-panel');
    if (runs) watch.observe(runs, { attributes: true, attributeFilter: ['hidden'] });
  }
  observe();
  paint();
  // What the focus returns to; Safari gives a tapped button none.
  document.querySelector('.btn-session-menu')?.focus({ preventScroll: true });
  openSheet(box, { onClose: () => watch.disconnect() });
}

registerActions({ 'session-menu': openSessionMenu });
