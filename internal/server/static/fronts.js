// fronts.js — "进行中的事", the middle part of the Planner page's left column
// (planner RFC §15.24 ③, D146), and the two folds of "其他" that come from
// the same ledger. The ledger is the lines of work the Planner keeps
// (planner/fronts.json, §15.17), read with GET /api/planner/fronts, the
// latest updated first, each with its sessions and what they are doing.
//
// The part's first row is always "Planner 总览", the Planner's own
// conversation. Under it each line is one row: a dot, its name (cut to the
// row, whole in the tooltip), one word for where it stands — 等你 (one of
// its sessions waits on your answer, the Planner has a question open about
// it, or the ledger says it waits on you),
// else 新结果 (one finished and you have not looked), else 在跑 N — and the
// count of its open items (未了事项, §15.23). A row is chosen with a click
// (openThing): the middle column shows the line's conversation
// (planner_thing.js), and the row it shows is lit. The rows scroll among
// themselves when there are more than fit, so the parts above and below
// keep their place.
//
// A row's "⋯" opens what the ledger holds of the line under it: where it
// stands, the next step, who it waits on, what was decided (the latest
// three), and 编辑 and 结束: the user's own change to the ledger, which the
// Planner sees in its next snapshot.
//
// The line shown has a panel beside its conversation (planner_thing.js owns
// it, mountThingPanel gives this module two of its tabs to fill): 未了, the
// line's open items — the oldest first, five shown and the rest behind
// "另有 N 条", each with where it came from, its source and "×" — with an
// input for one more; 会话, its sessions — each with what it is doing, its
// title opening it by itself (its raw record a click further), its own "⋯"
// the controls 其他's cards have (停止, 标为已完成, 重新打开).
//
// A promise listed under a line (§15.24: `todos`, the rows the 任务 list
// gives of them) shows in that line's 未了 tab, after its open items, and
// not among 其他's: 你的待办, the things you are to do yourself (a meeting's
// summary left them, or you had the Planner note one down), and Planner
// 答应的, what it took on for you. Each is ticked off and reopened in place,
// with the 任务 list's own controls (tasks.js). The row's "未了 N" counts
// the ones not done with the open items; its tooltip tells them apart.
//
// The items under no line (未归事项) and what the project patrol filed,
// under a line or not (巡查), are two folds of "其他", each by workspace,
// folded until asked for. What was unfolded is kept by this module, so a
// repaint leaves it; a reload starts folded again.
//
// An item the project patrol filed opens with "⋯" (§15.23 ④, D142). One
// that is a deep check's finding (its source "patrol:<ref>") shows what
// was found: kind, size, how sure, the evidence as links, what it costs
// and how to fix it, its pull request once there is one. With it come the
// user's choices: 做 hands it to the Planner to have fixed, 不做 turns it
// down, 这类别再提 turns it down with its kind in that workspace; every
// patrol item has 这个工作区别巡查了. What is turned down goes into
// planner/patrol/declined.json and is not reported again. The session
// dispatched to fix a finding is on no line (§15.24 ①): it lists under its
// finding here, its word on the item's row, and not among 其他's sessions.
//
// A medium or large finding is no item of the ledger (§15.24, D151): the
// gateway lists it apart (`listed`), waiting on your say, and this fold is
// the one place it shows — a row like the patrol's items, marked 待处置,
// with the same choices. 做 makes it the item it then is.
//
// The ledger is the one of the node whose Planner the page shows
// (planner_host.js plannerAPI, D153): another node's reads and edits go to
// that node's own handlers, and the page works its lines as it works this
// machine's. `writable` says whether the gateway takes an edit (a node of
// an older version takes none from another machine); without it 编辑, 结束,
// "×" and the input are not offered.
//
// The ledger is read when the page opens, after each Planner turn
// (refreshFronts) and when the 任务 list read says a session moved on. An
// edit, 结束, an item struck or added and a choice about a finding show at
// once, ahead of the gateway (held, heldItems, heldDoing); a failure puts
// it back as it was.
import { NZ_CONTRACT } from './contract.js';
import { esc, escAttr, fetchJSON, nzBus, registerActions, showToast } from './nz_util.js';
import { formatAbsTime, formatMonthDayTime, timeAgo } from './utilities.js';
import { plannerAPI, plannerHost } from './planner_host.js';
import { noteFronts, sessionTitle, workspaceName } from './planner_cards.js';
import { NEW_DOT, noteLineTasks, sessionActsHtml, taskOf, taskStatus } from './tasks.js';
import { isLit, light } from './notify.js';
import { ui } from './state.js';

// IDLE_MS is how long a line goes unchanged before its row's "⋯" says so,
// the morning brief's three days.
const IDLE_MS = 3 * 24 * 3600 * 1000;
// MAX_DECISIONS is how many of a line's decisions its "⋯" lists.
const MAX_DECISIONS = 3;
// MAX_ITEMS is how many open items a line (or a workspace's loose ones)
// lists before "另有 N 条".
const MAX_ITEMS = 5;
// FLOOR_ROWS is how many of the lines' rows 进行中的事 keeps in view when
// 其他, unfolded on a long fold, takes the rest of the column.
const FLOOR_ROWS = 5;
// FROM names where an item came from. The patrol's are told by their fold
// (巡查), not one by one.
const FROM = { report: '汇报', planner: 'Planner', user: '你' };
// PATROL opens the source of an item that is a deep check's finding;
// LISTED the ID this page gives the row of a finding that is no item.
const PATROL = 'patrol:';
const LISTED = 'finding:';
// CONFIDENCE and STATE word a finding's sureness and what became of it.
const CONFIDENCE = { high: '把握大', medium: '把握中等', low: '把握小' };
const STATE = { doing: '已交给 Planner 派任务', dispatched: '已派任务在修', pr: '已备好 PR' };
// RESTORE says how a kind or a workspace turned down comes back.
const RESTORE = '要恢复，从 planner/patrol/declined.json 里删掉它';

// mount holds 进行中的事, itemsMount the two folds of 其他.
let mount = null;
let itemsMount = null;
// panel is the two tabs of the shown line's panel this module fills
// (mountThingPanel): {items, sess, onPaint}; panelId is the line they are of.
let panel = null;
let panelId = '';
let last = null; // { fronts, items (the listed findings among them), loose, findings, writable }
// reading is the read of the ledger in flight, null with none (frontsRead).
let reading = null;
// openId is the line whose "⋯" is open, editId the one being edited;
// openMember is the session, of a line or of a finding, whose own "⋯" is
// open.
let openId = '';
let editId = '';
let openMember = '';
// shown is what the middle column shows (nzBus 'planner:shown'): a line of
// work (thing), a session (key), or with neither the Planner's own
// conversation. The row lit is the line shown, else the line the session
// shown is one of.
let shown = { thing: '', key: '' };
// told is what the rest of the left column was last told of the ledger
// ('fronts:list', tasks.js's noteLineTasks): said again only on a change.
let told = '';
// openItem is the patrol item opened with its "⋯".
let openItem = '';
let gen = 0;
// held is the user's edits this page shows ahead of the ledger, by line:
// {edit} (the fields saved; close drops the line). While the POST is out
// (upTo Infinity), and for a read started before it answered (gen ≤ upTo),
// a list still showing the line as it was must not undo the edit.
const held = new Map();
// heldItems is the same for the open items, by item: {op: 'done'} keeps a
// struck one off the list, {op: 'add', item} keeps an added one on it.
const heldItems = new Map();
// heldDoing are the findings (by ref) the user said to do, shown as handed
// to the Planner ahead of the gateway's record.
const heldDoing = new Map();
// moreKeys are the item lists unfolded past MAX_ITEMS, by listKey.
const moreKeys = new Set();
// unfolded are the folds of 其他 the user opened: the items under no line
// (LOOSE), the patrol's (PATROL_FOLD). Kept here, not in the DOM: the folds
// are repainted whole every half minute.
const unfolded = new Set();
const LOOSE = 'loose';
const PATROL_FOLD = 'patrol';
// drafts is what is typed in each "加一条" input and not yet sent, by its
// list's key: a repaint, and a fold closed over the input, keep it.
const drafts = new Map();
let tmpSeq = 0;

const str = (v) => (typeof v === 'string' ? v : '');
// listKey names an item list: a line's, or a workspace's loose ones.
const listKey = (front, ws) => (front ? 'f:' + front : 'w:' + ws);
// patrolKey names the list of what the patrol filed about a workspace.
const patrolKey = (ws) => 'p:' + ws;
const isPatrol = (it) => it.from === 'patrol';
// waitText drops the verb the Planner often writes itself ("等客户确认").
const waitText = (w) => str(w).replace(/^等\s*/, '').trim();

function idleText(f, now) {
  const t = Date.parse(f.updated || '');
  if (isNaN(t) || now - t < IDLE_MS) return '';
  return Math.floor((now - t) / (24 * 3600 * 1000)) + ' 天没动';
}

function metaHtml(f, now) {
  const parts = [];
  if (str(f.next)) parts.push('→ ' + esc(str(f.next)));
  const w = waitText(f.waiting);
  if (w) parts.push('等 ' + esc(w));
  const idle = idleText(f, now);
  if (idle) parts.push('<span class="fr-idle">' + idle + '</span>');
  return parts.length ? '<div class="fr-meta">' + parts.join(' · ') + '</div>' : '';
}

function decisionsHtml(f) {
  const ds = Array.isArray(f.decisions) ? f.decisions.slice(0, MAX_DECISIONS) : [];
  if (!ds.length) return '';
  return '<ul class="fr-decisions" aria-label="定了的事">' + ds.map((d) => {
    const at = Date.parse(d.at || '');
    return '<li' + (isNaN(at) ? '' : ' title="' + escAttr(formatAbsTime(at)) + '"') + '>定了：' + esc(str(d.text)) + '</li>';
  }).join('') + '</ul>';
}

function editHtml(f) {
  const field = (name, label, value) =>
    '<label class="fr-field"><span>' + label + '</span>' +
    '<textarea rows="2" maxlength="200" data-field="' + name + '">' + esc(value) + '</textarea></label>';
  return '<form class="fr-edit" data-id="' + escAttr(f.id) + '">' +
    field('state', '现状', str(f.state)) + field('next', '下一步', str(f.next)) + field('waiting', '等谁', waitText(f.waiting)) +
    '<div class="tk-acts"><button type="submit" class="pl-btn pri tk-act">保存</button>' +
    '<button type="button" class="pl-btn tk-act" data-action="front-edit-cancel">取消</button></div></form>';
}

// sourceHtml opens where an item came from: a web page in a new tab, a
// session in the middle column. A source that is neither (a promise, "11-22
// 用户说", a check) is in the item's tooltip only.
function sourceHtml(src) {
  if (/^https?:\/\//i.test(src)) {
    return '<a class="pl-link fr-src" href="' + escAttr(src) + '" target="_blank" rel="noopener noreferrer" title="' + escAttr(src) + '">出处</a>';
  }
  if (!src.includes(':') || /^(check|patrol):/.test(src) || /\s/.test(src)) return '';
  return '<button type="button" class="pl-link fr-src" data-action="planner-open-session" data-key="' + escAttr(src) + '" title="' + escAttr('打开会话：' + sessionTitle(src)) + '">出处</button>';
}

// listedItems are the findings that wait on your say and are no item of
// the ledger, each as a row of the patrol's fold: an item of this page's
// making, its source the finding. One the ledger has an item of already is
// that item.
function listedItems(data) {
  const have = new Set((Array.isArray(data.items) ? data.items : []).map((it) => str(it.source)));
  return (Array.isArray(data.listed) ? data.listed : []).filter((l) => l && str(l.ref) && !have.has(PATROL + l.ref)).map((l) => ({
    id: LISTED + l.ref, text: str(l.title), workspace: str(l.workspace), source: PATROL + l.ref, from: 'patrol', created: str(l.first), listed: true,
  }));
}

// findingOf is the deep check's finding an item is, with its ref; null for
// any other item (the gateway lists the findings its open items point at,
// and the ones that wait without one).
function findingOf(it) {
  const src = str(it.source);
  if (!isPatrol(it) || !src.startsWith(PATROL)) return null;
  const ref = src.slice(PATROL.length);
  const d = last && last.findings && typeof last.findings === 'object' ? last.findings[ref] : null;
  if (!d || typeof d !== 'object') return null;
  return { ref, d: heldDoing.has(ref) ? Object.assign({}, d, { state: 'doing' }) : d };
}

// evidenceHtml lists a finding's evidence: a piece that opens somewhere (a
// file line on GitHub, a link) as a link in a new tab, else as text.
function evidenceHtml(d) {
  const ev = Array.isArray(d.evidence) ? d.evidence : [];
  if (!ev.length) return '';
  return '<ul class="fr-ev" aria-label="证据">' + ev.map((e) => {
    const text = str(e && e.text);
    const link = str(e && e.link);
    return '<li>' + (/^https?:\/\//i.test(link)
      ? '<a class="pl-link" href="' + escAttr(link) + '" target="_blank" rel="noopener noreferrer">' + esc(text) + '</a>'
      : esc(text)) + '</li>';
  }).join('') + '</ul>';
}

// detailHtml is an opened patrol item: what the finding is, and the user's
// choices about it (and about its workspace's patrol).
function detailHtml(it, f, writable) {
  const id = str(it.id);
  const m = fixerOf(it);
  let html = m ? '<ul class="th-members" aria-label="派去修它的会话">' + memberHtml(m, '') + '</ul>' : '';
  if (f) {
    const d = f.d;
    const pr = str(d.pr);
    const meta = [str(d.kind), str(d.size), CONFIDENCE[d.confidence] || '', pr ? '' : STATE[d.state] || ''].filter(Boolean);
    html += '<div class="fr-detail-meta">' + esc(meta.join(' · ')) + '</div>' + evidenceHtml(d) +
      (str(d.impact) ? '<div class="fr-detail-row"><span>影响</span>' + esc(str(d.impact)) + '</div>' : '') +
      (str(d.fix) ? '<div class="fr-detail-row"><span>改法</span>' + esc(str(d.fix)) + '</div>' : '') +
      (/^https?:\/\//i.test(pr)
        ? '<div class="fr-detail-row"><span>PR</span><a class="pl-link" href="' + escAttr(pr) + '" target="_blank" rel="noopener noreferrer">' + esc(pr.replace(/^https?:\/\/github\.com\//i, '')) + '</a>' +
          (str(d.ci) ? ' · CI ' + esc(str(d.ci)) : '') + '</div>'
        : '');
  }
  if (!writable) return html ? '<div class="fr-detail">' + html + '</div>' : '';
  const act = (choice, label, title, pri) =>
    '<button type="button" class="pl-btn tk-act' + (pri ? ' pri' : '') + '" data-action="front-item-decide" data-id="' + escAttr(id) + '" data-choice="' + choice + '" title="' + escAttr(title) + '">' + label + '</button>';
  let acts = '';
  if (f) {
    // In a task's hands, or with its pull request ready, "do" is past.
    if (!STATE[f.d.state]) acts += act('do', '做', '交给 Planner 派一个任务去修：开 PR，不合并', true);
    acts += act('skip', '不做', '这条不做，以后也不再报', false) +
      act('mute_kind', '这类别再提', '这条不做，这个工作区的 ' + str(f.d.kind) + ' 类以后都不报；' + RESTORE, false);
  }
  if (str(it.workspace)) {
    acts += '<button type="button" class="pl-link fr-mute-ws" data-action="front-item-decide" data-id="' + escAttr(id) + '" data-choice="mute_ws" title="' +
      escAttr('每小时的检查和每周的深查都不再看这个工作区；' + RESTORE) + '">这个工作区别巡查了</button>';
  }
  return '<div class="fr-detail">' + html + (acts ? '<div class="tk-acts fr-detail-acts">' + acts + '</div>' : '') + '</div>';
}

function itemHtml(it, writable) {
  const id = str(it.id);
  const text = str(it.text);
  const src = str(it.source);
  const from = FROM[it.from] || '';
  const f = findingOf(it);
  // A patrol item opens when there is something behind it: a finding to
  // read, or (where this page may write) a choice to make.
  const m = fixerOf(it);
  const opens = isPatrol(it) && (f || m || (writable && str(it.workspace)));
  const open = opens && openItem === id;
  // One being added has no ID of the ledger's yet: nothing to strike. A
  // finding is not struck: it is done, turned down, or left.
  const strike = writable && !f && !it.listed && !id.startsWith('tmp-')
    ? '<button type="button" class="fr-item-x" data-action="front-item-done" data-id="' + escAttr(id) + '" aria-label="划掉这一条" title="划掉：做完了，或不做了">×</button>'
    : '';
  const more = opens
    ? '<button type="button" class="fr-item-x fr-item-more" data-action="front-item-more" data-id="' + escAttr(id) + '" aria-expanded="' + !!open + '" aria-label="' +
      escAttr('「' + text + '」的' + (f ? '详情与处置' : '更多操作')) + '" title="' + (f ? '详情与处置' : '更多操作') + '">⋯</button>'
    : '';
  return '<li class="fr-item' + (open ? ' fr-item-open' : '') + (isLit(id) ? ' inbox-lit' : '') + '" data-id="' + escAttr(id) + '">' +
    '<span class="fr-item-t" title="' + escAttr(text + (src ? '\n出处：' + src : '')) + '">' + esc(text) + '</span>' +
    (m && WORD[m.status] ? '<span class="fr-word" data-status="' + m.status + '">' + WORD[m.status] + '</span>' : '') +
    (it.listed ? '<span class="fr-from" title="等你定：做、不做，或这类别再提">待处置</span>' : from ? '<span class="fr-from">' + from + '</span>' : '') + sourceHtml(src) + more + strike +
    (open ? detailHtml(it, f, writable) : '') + '</li>';
}

// itemsHtml lists items, MAX_ITEMS of them until unfolded.
function itemsHtml(items, key, writable) {
  if (!items.length) return '';
  const all = moreKeys.has(key);
  const shown = all ? items : items.slice(0, MAX_ITEMS);
  return '<ul class="fr-items" aria-label="未了事项">' + shown.map((it) => itemHtml(it, writable)).join('') + '</ul>' +
    (items.length > MAX_ITEMS
      ? '<button type="button" class="pl-link fr-items-more" data-action="front-items-more" data-key="' + escAttr(key) + '" aria-expanded="' + all + '">' +
        (all ? '收起' : '另有 ' + (items.length - MAX_ITEMS) + ' 条') + '</button>'
      : '');
}

// addHtml is the one-line input an item is added with: under the line
// front, or among workspace ws's loose ones.
function addHtml(front, ws, label) {
  return '<form class="fr-add" data-key="' + escAttr(listKey(front, ws)) + '" data-front="' + escAttr(front) + '" data-ws="' + escAttr(ws) + '">' +
    '<input type="text" maxlength="100" autocomplete="off" placeholder="加一条未了事项，回车记下" aria-label="' + escAttr(label) + '"></form>';
}

// foldHtml is the button a fold opens and closes with: its label and how
// many it holds. The mark is the stylesheet's, by aria-expanded.
function foldHtml(key, label, n, title) {
  return '<button type="button" class="fr-fold" data-action="front-fold" data-key="' + escAttr(key) + '" aria-expanded="' + unfolded.has(key) + '"' +
    (title ? ' title="' + escAttr(title) + '"' : '') + '>' + label + ' <span class="tk-n">' + n + '</span></button>';
}

// membersOf is line f's sessions as the gateway lists them, the most
// recently active first; a ledger read without them (an older gateway)
// gives the keys the line holds.
function membersOf(f) {
  if (Array.isArray(f.members)) return f.members;
  return (Array.isArray(f.sessions) ? f.sessions : []).map((key) => ({ key }));
}

// todosOf is the promises listed under line f, each as the 任务 list last
// read has it: one ticked off here shows so at once, ahead of the next read
// of the ledger. A ledger read without them (an older gateway) gives none.
function todosOf(f) {
  return (Array.isArray(f.todos) ? f.todos : []).map((t) => taskOf(str(t.id)) || t);
}

// openTodos is how many of them are not done.
const openTodos = (f) => todosOf(f).filter((t) => t.state !== 'done').length;

// leftTip spells out a line's "未了 N": its open items, the user's own
// to-dos not done, and what the Planner took on and has yet to do; "" with
// none of them.
function leftTip(f, items) {
  const open = todosOf(f).filter((t) => t.state !== 'done');
  const mine = open.filter((t) => t.mine).length;
  return [[items.length, ' 条未了事项'], [mine, ' 条你的待办'], [open.length - mine, ' 条 Planner 答应的']]
    .filter(([n]) => n).map(([n, what]) => n + what).join('，');
}

// todoHtml is one promise of a line: the box that ticks it off (or, done,
// reopens it), its text, and when it is due — past due and not done, said
// in the colour of what waits.
function todoHtml(t, now) {
  const id = str(t.id);
  const title = str(t.title);
  const done = t.state === 'done';
  const st = taskStatus(t, now);
  const d = Date.parse(t.due || '');
  const tip = [st.badge.label, st.text].filter(Boolean).join(' · ');
  return '<li class="fr-todo' + (done ? ' done' : '') + '" data-id="' + escAttr(id) + '" data-state="' + escAttr(str(t.state)) + '">' +
    '<button type="button" class="fr-todo-c" role="checkbox" aria-checked="' + done + '" data-action="' + (done ? 'task-reopen' : 'task-done') + '" data-id="' + escAttr(id) +
      '" aria-label="' + escAttr(title) + '" title="' + (done ? '重新打开' : '标为已完成') + '"></button>' +
    '<span class="fr-todo-t" title="' + escAttr(title + (tip ? '\n' + tip : '')) + '">' + esc(title) + '</span>' +
    (done ? '<span class="fr-todo-at">已完成</span>'
      : isNaN(d) ? ''
      : '<span class="fr-todo-at' + (d < now ? ' fr-todo-late' : '') + '" title="' + escAttr((t.state === 'remind' ? '到点提醒 ' : '到期 ') + formatAbsTime(d)) + '">' + esc(formatMonthDayTime(d)) + '</span>') +
    '</li>';
}

// todosHtml is the promises of line f, yours apart from the Planner's, each
// part headed with how many are not done; "" with none.
function todosHtml(f, now = Date.now()) {
  const rows = todosOf(f);
  const part = (cls, label, tip, list) => {
    if (!list.length) return '';
    const left = list.filter((t) => t.state !== 'done').length;
    return '<section class="fr-todo-sec ' + cls + '"><h3 class="fr-todo-h" title="' + escAttr(tip) + '">' + label + (left ? ' <span class="tk-n">' + left + '</span>' : '') + '</h3>' +
      '<ul class="fr-todos" aria-label="' + label + '">' + list.map((t) => todoHtml(t, now)).join('') + '</ul></section>';
  };
  return part('fr-todo-mine', '你的待办', '你自己要做的事：会议纪要记下的，或你让 Planner 记的。到点只提醒你', rows.filter((t) => t.mine)) +
    part('fr-todo-planner', 'Planner 答应的', 'Planner 答应你的事：到点提醒你，带完成条件的它会去做', rows.filter((t) => !t.mine));
}

// WAITS_ON_YOU is a line's "等谁" naming the user.
const WAITS_ON_YOU = /^(你|用户)/;
// WORD says what a session is doing (the gateway's status), in the words a
// row says of its line; an idle one says how its task stands instead.
const WORD = { waiting: '等你', new: '新结果', running: '在跑' };

// fixers are the sessions dispatched to fix a patrol finding, by the
// finding's ref, as the ledger read (of) lists them under no line.
let fixersBy = { of: null, by: new Map() };
function fixers() {
  if (fixersBy.of !== last) {
    const by = new Map();
    for (const m of last && Array.isArray(last.loose) ? last.loose : []) if (str(m.finding) && !by.has(m.finding)) by.set(m.finding, m);
    fixersBy = { of: last, by };
  }
  return fixersBy.by;
}

// fixerOf is the session dispatched to fix the finding item it is, null
// for none.
function fixerOf(it) {
  const src = str(it.source);
  if (!isPatrol(it) || !src.startsWith(PATROL)) return null;
  return fixers().get(src.slice(PATROL.length)) || null;
}

// memberHtml is one session in a list of them: what it is doing, its title
// (which opens it by itself in the middle column, under line's name when it
// is one of a line's), when it was last active, and behind its "⋯" the
// controls its task has.
function memberHtml(m, line) {
  const key = str(m.key);
  const title = str(m.title) || sessionTitle(key);
  const word = WORD[m.status] || (m.task === 'done' ? '已完成' : m.task === 'failed' ? '失败' : !m.live && m.reopen ? '已收起' : '空闲');
  const at = Date.parse(m.last_active || '');
  const acts = sessionActsHtml(key);
  const open = !!acts && openMember === key;
  return '<li class="th-member' + (open ? ' th-member-open' : '') + '" data-key="' + escAttr(key) + '" data-status="' + escAttr(WORD[m.status] ? m.status : 'idle') + '">' +
    '<span class="th-member-w">' + word + '</span>' +
    '<button type="button" class="pl-link th-member-t" data-action="planner-open-session"' + (line ? ' data-thing="' + escAttr(line) + '" data-raw="1"' : '') + ' data-key="' + escAttr(key) + '" title="' + escAttr((line ? '打开这个会话，连工具调用一起看：' : '打开这个会话：') + title) + '">' + esc(title) + '</button>' +
    (isNaN(at) ? '' : '<span class="th-member-at" title="' + escAttr('最后活动 ' + formatAbsTime(at)) + '">' + esc(timeAgo(at)) + '</span>') +
    (acts ? '<button type="button" class="tk-more" data-action="front-member-more" data-key="' + escAttr(key) + '" aria-expanded="' + open + '" aria-label="' + escAttr('「' + title + '」的操作') + '" title="停止、标为已完成、原始记录">⋯</button>' : '') +
    (open ? '<div class="tk-acts">' + acts + '</div>' : '') + '</li>';
}

// membersHtml lists line f's sessions, the most recently active first.
function membersHtml(f) {
  const ms = membersOf(f);
  return ms.length ? '<ul class="th-members" aria-label="会话">' + ms.map((m) => memberHtml(m, str(f.id))).join('') + '</ul>' : '';
}

// asked are the lines the Planner has a question open about (§15.24, D151),
// as "要你处理" last listed them ('inbox:items', planner_view.js): such a
// line waits on you.
let asked = new Set();

// thingStatus is the one word a line's row says, and its dot's class: 等你
// before 新结果 before 在跑 N, none when its sessions are idle.
function thingStatus(f) {
  const ms = membersOf(f);
  if (ms.some((m) => m.status === 'waiting') || WAITS_ON_YOU.test(waitText(f.waiting)) || asked.has(str(f.id))) return { cls: 'wait', word: '等你' };
  if (ms.some((m) => m.status === 'new')) return { cls: 'new', word: '新结果' };
  const n = ms.filter((m) => m.status === 'running').length;
  return n ? { cls: 'run', word: '在跑 ' + n } : { cls: 'idle', word: '' };
}

// lineOfSession is the line in progress key is a session of, '' for none: the
// latest updated of them when it is on two (the ledger's own rule for an
// item's line).
function lineOfSession(key) {
  if (!key || !last) return '';
  const f = last.fronts.find((x) => membersOf(x).some((m) => m.key === key));
  return f ? str(f.id) : '';
}

// thingOf is the line of work session key belongs to, '' for none;
// thingName is line id's name, '' for a line the ledger does not list.
export const thingOf = (key) => lineOfSession(key);
export function thingName(id) {
  const f = id ? byId(id) : null;
  return f ? str(f.name) || str(f.id) : '';
}

// thingInfo is what the ledger last read says of line id, for its
// conversation's header and input box: its name, where it stands and what
// comes next, its sessions as the gateway lists them, and whether this page
// may speak to it; null for a line the ledger does not list.
export function thingInfo(id) {
  const f = id ? byId(id) : null;
  if (!f) return null;
  return { id: str(f.id), name: str(f.name) || str(f.id), state: str(f.state), next: str(f.next), members: membersOf(f), writable: frontsWritable() };
}

// shownLine is the line the middle column shows, '' for none.
const shownLine = () => shown.thing || lineOfSession(shown.key);

// shownThing is the line the middle column shows and the session it shows
// of it, for the page to come back to; null on the Planner's own
// conversation or a session of no line.
export function shownThing() {
  const id = shownLine();
  return id ? { id, key: shown.key } : null;
}

// lineHtml is what a row's "⋯" opens: the ledger's record of the line and
// the user's controls over it.
function lineHtml(f, writable, now) {
  const id = str(f.id);
  if (writable && editId === id) return '<div class="th-detail">' + editHtml(f) + '</div>';
  const body = (str(f.state) ? '<div class="fr-state">' + esc(str(f.state)) + '</div>' : '') + metaHtml(f, now) + decisionsHtml(f);
  const acts = writable
    ? '<button type="button" class="pl-btn tk-act" data-action="front-edit" data-id="' + escAttr(id) + '">编辑</button>' +
      '<button type="button" class="pl-btn tk-act" data-action="front-close" data-id="' + escAttr(id) + '" title="这件事结束了；以后再提到它会重新打开">结束</button>'
    : '';
  return '<div class="th-detail">' + (body || '<div class="pl-none">台账里还没有记下它的现状</div>') +
    (acts ? '<div class="tk-acts">' + acts + '</div>' : '') + '</div>';
}

// thingHtml is a line's row.
function thingHtml(f, items, writable, now) {
  const id = str(f.id);
  const name = str(f.name) || id;
  const st = thingStatus(f);
  const open = openId === id;
  const sel = shownLine() === id;
  const where = [str(f.state), str(f.next) ? '→ ' + str(f.next) : ''].filter(Boolean).join(' ');
  // What is left on the line: its open items and the promises not done.
  const todo = openTodos(f);
  const left = leftTip(f, items);
  return '<div class="th-row' + (sel ? ' sel' : '') + (open ? ' th-open' : '') + '" role="listitem" data-id="' + escAttr(id) + '" data-status="' + st.cls + '">' +
    '<div class="th-line">' +
      '<button type="button" class="th-main" data-action="thing-open" data-id="' + escAttr(id) + '"' + (sel ? ' aria-current="true"' : '') + ' title="' + escAttr(name + (where ? '\n' + where : '')) + '">' +
        '<span class="th-dot" aria-hidden="true"></span><span class="th-name">' + esc(name) + '</span>' +
        (st.word ? '<span class="th-word">' + st.word + '</span>' : '') +
        (left ? '<span class="th-left" title="' + left + '">未了 <span class="tk-n">' + (items.length + todo) + '</span></span>' : '') +
      '</button>' +
      '<button type="button" class="tk-more" data-action="front-more" data-id="' + escAttr(id) + '" aria-expanded="' + open + '" aria-label="' + escAttr(name + ' 的记录与操作') + '" title="现状与决定' + (writable ? '，编辑与结束' : '') + '">⋯</button>' +
    '</div>' +
    (open ? lineHtml(f, writable, now) : '') + '</div>';
}

// homeHtml is the first row, the Planner's own conversation: lit while the
// middle column shows neither a line nor a session. It stands above the
// rows that scroll, the one way back to that conversation always in view.
function homeHtml() {
  const sel = !shown.thing && !shown.key;
  return '<div class="th-row th-home' + (sel ? ' sel' : '') + '" data-id="">' +
    '<div class="th-line"><button type="button" class="th-main" data-action="thing-open" data-id=""' + (sel ? ' aria-current="true"' : '') +
    ' title="Planner 的对话：开一件新的事，问跨事的问题"><span class="th-dot" aria-hidden="true"></span><span class="th-name">Planner 总览</span></button></div></div>';
}

// byWorkspace groups items by workspace, in the order their first item
// came, each with the name the page shows for it.
function byWorkspace(items) {
  const by = new Map();
  for (const it of items) {
    const ws = str(it.workspace);
    if (!by.has(ws)) by.set(ws, []);
    by.get(ws).push(it);
  }
  return [...by].map(([ws, list]) => ({ ws, list, name: ws ? workspaceName(ws) || ws : '没有工作区' }));
}

// looseHtml is 其他's fold of the items under no line, by workspace.
function looseHtml(items, writable) {
  if (!items.length) return '';
  let html = '<h3 class="fr-loose-h">' + foldHtml(LOOSE, '未归事项', items.length, '没挂在哪件事下的未了事项') + '</h3>';
  if (!unfolded.has(LOOSE)) return html;
  for (const { ws, list, name } of byWorkspace(items)) {
    html += '<div class="fr-loose" data-ws="' + escAttr(ws) + '"><div class="fr-loose-ws" title="' + escAttr(ws) + '">' + esc(name) + '</div>' +
      itemsHtml(list, listKey('', ws), writable) + (writable ? addHtml('', ws, '给「' + name + '」加一条未了事项') : '') + '</div>';
  }
  return html;
}

// patrolHtml is 其他's fold of what the project patrol filed, by workspace:
// its items read apart from the ones you, the Planner and the sessions
// left, whatever line the ledger shows them under. Nothing is typed in
// here: an item added is yours.
function patrolHtml(items, writable) {
  if (!items.length) return '';
  let html = '<h3 class="fr-patrol-h">' + foldHtml(PATROL_FOLD, '巡查', items.length, '项目巡查记下的事，和等你处置的发现；点开一条可以定 做 / 不做') +
    (items.some((it) => fixerOf(it)?.status === 'new') ? NEW_DOT : '') + '</h3>';
  if (!unfolded.has(PATROL_FOLD)) return html;
  for (const { ws, list, name } of byWorkspace(items)) {
    html += '<div class="fr-patrol" data-ws="' + escAttr(ws) + '"><div class="fr-patrol-ws" title="' + escAttr(ws) + '">' + esc(name) + '</div>' +
      itemsHtml(list, patrolKey(ws), writable) + '</div>';
  }
  return html;
}

// applyItems returns items with the held ones applied: a struck one off the
// list, an added one on it.
function applyItems(items) {
  for (const [id, h] of heldItems) {
    if (h.op === 'done') items = items.filter((it) => it.id !== id);
    else if (!items.some((it) => it.id === h.item.id)) items = items.concat([h.item]);
  }
  return items;
}

// applyEdit returns fronts with edit applied as the ledger applies it: the
// fields given, the line then the latest updated (first); close takes it
// off the open list.
function applyEdit(fronts, edit) {
  const i = fronts.findIndex((f) => f.id === edit.id);
  if (i < 0) return fronts;
  const rest = fronts.slice(0, i).concat(fronts.slice(i + 1));
  if (edit.close) return rest;
  const f = Object.assign({}, fronts[i], { updated: new Date().toISOString() });
  for (const k of ['state', 'next', 'waiting']) if (typeof edit[k] === 'string') f[k] = edit[k];
  return [f].concat(rest);
}

// split sorts the ledger's open items: under the line the ledger shows
// each under (by), under none (loose), and the patrol's, which are their
// own fold whatever line they are under. One whose line this page no longer
// lists is loose.
function split(data) {
  const fronts = data && Array.isArray(data.fronts) ? data.fronts : [];
  const by = new Map(fronts.map((f) => [f.id, []]));
  const loose = [];
  const patrol = [];
  for (const it of data && Array.isArray(data.items) ? data.items : []) (isPatrol(it) ? patrol : by.get(it.front) || loose).push(it);
  return { fronts, by, loose, patrol };
}

// thingsHtml renders 进行中的事 from a GET /api/planner/fronts answer: the
// heading with how many lines, "Planner 总览", then a row per line. With no
// ledger read yet it is the first row alone.
export function thingsHtml(data, now = Date.now()) {
  const { fronts, by } = split(data);
  const writable = !!(data && data.writable);
  return '<h2 class="pl-group-h tk-head">进行中的事' + (fronts.length ? ' <span class="tk-n">' + fronts.length + '</span>' : '') + '</h2>' +
    homeHtml() + '<div class="th-list" role="list">' + fronts.map((f) => thingHtml(f, by.get(f.id), writable, now)).join('') + '</div>';
}

// otherItemsHtml renders 其他's two folds of open items, "" with none.
export function otherItemsHtml(data) {
  const { loose, patrol } = split(data);
  const writable = !!(data && data.writable);
  return patrolHtml(patrol, writable) + looseHtml(loose, writable);
}

// frontCounts is what the ledger last read holds, for the folded 其他 line
// and the phone's folded left block: the lines in progress, the patrol's
// items and the items under no line, and whether a session fixing one of
// the patrol's findings has a result not looked at (news); known false
// before a read.
export function frontCounts() {
  const { fronts, loose, patrol } = split(last);
  return { known: !!last, things: fronts.length, patrol: patrol.length, loose: loose.length, news: patrol.some((it) => fixerOf(it)?.status === 'new') };
}

// frontsWritable reports whether this page may write to the ledger and to
// its lines' sessions (the gateway's `writable`).
export const frontsWritable = () => !!(last && last.writable);

// tell says what the ledger now holds to the rest of the left column: which
// tasks this part of it stands for — a line's sessions and the promises
// listed under it, and the session fixing a finding the patrol's fold lists
// (tasks.js lists the others under 其他) — and 'fronts:list' on nzBus for
// the counts. Only on a change.
function tell() {
  const keys = last ? last.fronts.flatMap((f) => membersOf(f).map((m) => m.key).concat((Array.isArray(f.todos) ? f.todos : []).map((t) => str(t.id)))) : [];
  if (last) for (const it of split(last).patrol) { const m = fixerOf(it); if (m) keys.push(m.key); }
  const c = frontCounts();
  const names = last ? last.fronts.map((f) => [str(f.id), str(f.name) || str(f.id)]) : null;
  const sig = JSON.stringify([c, frontsWritable(), keys, names]);
  if (sig === told) return;
  told = sig;
  noteLineTasks(keys);
  // A card that jumps to a line (planner_cards.js) reads by its name.
  noteFronts(names);
  nzBus.dispatchEvent(new CustomEvent('fronts:list'));
}

// paintFronts repaints from the last read: the workspaces' names may come
// after it.
export function paintFronts() { paint(); }

// panelItemsHtml is the shown line's 未了 tab: its open items (the patrol's
// are 其他's) and the input for one more, then the promises listed under it.
// It says the line has nothing left only when it has neither: the tab's
// count is of both.
function panelItemsHtml(f, items, writable) {
  const id = str(f.id);
  const todos = todosHtml(f);
  return (itemsHtml(items, listKey(id, ''), writable) || (todos ? '' : '<div class="pl-none">这件事没有未了事项</div>')) +
    (writable ? addHtml(id, '', '给「' + (str(f.name) || id) + '」加一条未了事项') : '') + todos;
}

// paintPanel fills the two tabs of the shown line's panel, and tells its
// owner how many each holds.
function paintPanel() {
  if (!panel) return;
  const f = panelId ? byId(panelId) : null;
  const items = f ? split(last).by.get(f.id) || [] : [];
  put(panel.items, f ? panelItemsHtml(f, items, frontsWritable()) : '');
  put(panel.sess, f ? membersHtml(f) || '<div class="pl-none">这件事还没有会话</div>' : '');
  panel.onPaint({ items: items.length + (f ? openTodos(f) : 0), itemsTip: f ? leftTip(f, items) : '', sessions: f ? membersOf(f).length : 0 });
}

// mountThingPanel gives this module the two tabs of the shown line's panel
// to fill: its open items into itemsEl, its sessions into sessEl. onPaint
// hears how many each holds after every paint. showThingPanel says which
// line they are of ('' for none).
export function mountThingPanel(itemsEl, sessEl, onPaint) {
  if (!itemsEl || !sessEl || (panel && panel.items === itemsEl)) return;
  panel = { items: itemsEl, sess: sessEl, onPaint };
  itemsEl.addEventListener('submit', onSubmit);
  follow(itemsEl);
}

export function showThingPanel(id) {
  panelId = id || '';
  paintPanel();
}

// put writes html into el unless it is what el shows. What was typed (an
// edit in progress, an item half typed) is kept through the repaint, as are
// the focus and how far the rows were scrolled.
function put(el, html) {
  if (!el || !el.isConnected || el._frHtml === html) return;
  const typed = {};
  el.querySelectorAll('.fr-edit textarea').forEach((t) => { typed[t.dataset.field] = t.value; });
  el.querySelectorAll('.fr-add').forEach((f) => {
    const v = f.querySelector('input').value;
    if (v) drafts.set(f.dataset.key, v); else drafts.delete(f.dataset.key);
  });
  const a = document.activeElement;
  const within = a && el.contains(a);
  const at = within ? a.closest('.fr-add') : null;
  const focused = at ? at.dataset.key : null;
  // The field being edited keeps the focus and the caret; a control
  // pressed, the focus on the one that takes its place.
  const field = within && a.matches('.fr-edit textarea') ? { name: a.dataset.field, from: a.selectionStart, to: a.selectionEnd } : null;
  const ctl = within && !at && a.dataset.action ? '[data-action="' + CSS.escape(a.dataset.action) + '"]' +
    ['id', 'key', 'choice'].map((k) => (k in a.dataset ? '[data-' + k + '="' + CSS.escape(a.dataset[k]) + '"]' : '')).join('') : '';
  // A promise's box changes what it does as it is ticked: found by its row.
  const box = within && a.classList.contains('fr-todo-c') ? '.fr-todo-c[data-id="' + CSS.escape(a.dataset.id || '') + '"]' : '';
  const scroll = el.querySelector('.th-list')?.scrollTop || 0;
  el._frHtml = html;
  el.innerHTML = html;
  el.querySelectorAll('.fr-edit textarea').forEach((t) => {
    if (t.dataset.field in typed) t.value = typed[t.dataset.field];
    if (field && t.dataset.field === field.name) {
      t.focus({ preventScroll: true });
      t.setSelectionRange(field.from, field.to);
    }
  });
  el.querySelectorAll('.fr-add').forEach((f) => {
    const input = f.querySelector('input');
    if (drafts.has(f.dataset.key)) input.value = drafts.get(f.dataset.key);
    if (f.dataset.key === focused) input.focus();
  });
  if (ctl) (el.querySelector(ctl) || (box ? el.querySelector(box) : null))?.focus({ preventScroll: true });
  const list = el.querySelector('.th-list');
  if (list && scroll) list.scrollTop = scroll;
}

// composing is whether an IME composition is under way in a field of
// either mount: a repaint would end it under the caret, so it waits (stale)
// for the composition to end.
let composing = false;
let stale = false;

function paint() {
  if (composing) {
    stale = true;
    return;
  }
  put(mount, thingsHtml(last));
  // How many rows the part keeps in view whatever 其他 takes (views.css).
  mount?.parentElement?.style.setProperty('--th-rows', String(Math.min(last ? last.fronts.length : 0, FLOOR_ROWS)));
  put(itemsMount, otherItemsHtml(last));
  paintPanel();
  tell();
}

// follow keeps composing current for a mount.
function follow(el) {
  el.addEventListener('compositionstart', () => { composing = true; });
  el.addEventListener('compositionend', () => {
    composing = false;
    if (!stale) return;
    stale = false;
    // After the field took the composed text.
    setTimeout(paint);
  });
}

// refreshFronts reads the ledger of the node whose Planner the page shows,
// and repaints.
export function refreshFronts() {
  const p = readFronts();
  reading = p;
  p.then(() => { if (reading === p) reading = null; });
  return p;
}

// frontsRead resolves once no read of the ledger is in flight, the last
// one painted: what asks which line a session is of right after the page
// opened (thingOf) waits for it, or it would be told "none" by a ledger not
// read. A read another replaced answers nothing (the tasks, read as the
// page opens, start a second when a session moved on), so the wait goes on
// to the one that replaced it.
export async function frontsRead() {
  while (reading) await reading;
}

async function readFronts() {
  if (!mount) return;
  const g = ++gen;
  const host = plannerHost.node;
  try {
    const data = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_fronts), { cond: true, timeoutMs: 8000 });
    // An answer for the node shown before is not this one's ledger.
    if (g !== gen || host !== plannerHost.node) return;
    let list = Array.isArray(data.fronts) ? data.fronts : [];
    for (const [id, h] of held) {
      if (g > h.upTo) held.delete(id);
      else list = applyEdit(list, h.edit);
    }
    for (const [id, h] of heldItems) if (g > h.upTo) heldItems.delete(id);
    for (const [ref, h] of heldDoing) if (g > h.upTo) heldDoing.delete(ref);
    last = Object.assign({}, data, { fronts: list, items: applyItems((Array.isArray(data.items) ? data.items : []).concat(listedItems(data))) });
    if (openItem && !last.items.some((it) => it.id === openItem)) {
      // A listed finding said to be done is the ledger's item from then on:
      // what was open stays open.
      const it = openItem.startsWith(LISTED) ? last.items.find((x) => isPatrol(x) && str(x.source) === PATROL + openItem.slice(LISTED.length)) : null;
      openItem = it ? str(it.id) : '';
    }
    if (openId && !(data.fronts || []).some((f) => f.id === openId)) openId = '';
    if (editId && !(data.fronts || []).some((f) => f.id === editId)) editId = '';
  } catch (e) {
    if (g !== gen || host !== plannerHost.node) return;
    // No such route is a gateway with no ledger, or a node of a version
    // that does not serve its ledger to another's page: none, known.
    // Anything else leaves the last read: a blip must not empty the column.
    if (e && e.status === 404) last = { fronts: [], items: [], writable: false };
  }
  paint();
}

// Another node's Planner: its ledger, read afresh (planner_view.js asks).
// What this page held ahead of the last node's ledger, and what it had
// opened of it, goes with it.
nzBus.addEventListener('planner:node', () => {
  last = null;
  held.clear();
  heldItems.clear();
  heldDoing.clear();
  drafts.clear();
  openId = '';
  editId = '';
  openMember = '';
  openItem = '';
  if (mount) paint();
});

// onSubmit takes an item typed in, or an edit saved, in either mount.
function onSubmit(ev) {
  const add = ev.target.closest('.fr-add');
  if (add) {
    ev.preventDefault();
    addItem(add);
    return;
  }
  const form = ev.target.closest('.fr-edit');
  if (!form) return;
  ev.preventDefault();
  const body = { id: form.dataset.id };
  form.querySelectorAll('textarea').forEach((t) => { body[t.dataset.field] = t.value.trim(); });
  save(body, '没有保存：');
}

// mountFronts renders 进行中的事 into el and 其他's folds of open items
// into itemsEl, and keeps them current.
export function mountFronts(el, itemsEl) {
  if (!el) return;
  if (mount !== el) {
    mount = el;
    el.classList.add('tk-group');
    el.addEventListener('submit', onSubmit);
    follow(el);
  }
  if (itemsEl && itemsMount !== itemsEl) {
    itemsMount = itemsEl;
    itemsEl.addEventListener('submit', onSubmit);
    follow(itemsEl);
  }
  // Painted before the read answers: "Planner 总览" is there from the start.
  paint();
  return refreshFronts();
}

// choice numbers what was asked to be shown.
let choice = 0;

// openThing shows line id's conversation in the middle column, '' the
// Planner's own. It only says which ('planner:thing' on nzBus, with the
// line's name and key, the session of it to bring into view, '' for its
// latest); planner_thing.js does the showing, and planner_chat.js, which
// owns the input box, says what the column shows ('planner:shown'). A line
// the ledger does not list (ended, or never there) is said as such (gone)
// rather than shown as the Planner's conversation.
export function openThing(id, key = '') {
  choice++;
  const f = id ? byId(id) : null;
  nzBus.dispatchEvent(new CustomEvent('planner:thing', {
    detail: { id: f ? f.id : '', name: f ? str(f.name) || f.id : '', key: f ? key : '', gone: !!id && !f },
  }));
}

// openThingRead is openThing for a line the last read may not list: one it
// lists opens at once, whatever read is out. For another the ledger still
// being read (the page just opened) is waited for, and a line it does not
// list is asked for once more before it is said to be over — the Planner
// names a line in the reply that makes it, which the page may show before
// it reads the ledger again. Something else chosen meanwhile stands.
export async function openThingRead(id, key = '') {
  const mine = ++choice;
  if (id && !byId(id)) {
    await frontsRead();
    if (!byId(id)) {
      refreshFronts();
      await frontsRead();
    }
    if (mine !== choice) return;
  }
  openThing(id, key);
}

// revealFixer brings the finding session key was dispatched to fix into
// view under 其他's 巡查 — the fold and the item opened, the item lit — and
// reports whether the fold lists one. The page opens 其他 around it.
export function revealFixer(key) {
  const it = last ? split(last).patrol.find((x) => fixerOf(x)?.key === key) : null;
  if (!it) return false;
  unfolded.add(PATROL_FOLD);
  moreKeys.add(patrolKey(str(it.workspace)));
  openItem = str(it.id);
  paint();
  const sel = '.fr-item[data-id="' + CSS.escape(openItem) + '"]';
  const el = itemsMount?.querySelector(sel);
  if (el) {
    el.scrollIntoView({ block: 'center' });
    light(el, sel, openItem);
  }
  return true;
}

nzBus.addEventListener('planner:shown', (e) => {
  const d = e.detail || {};
  shown = { thing: str(d.thing), key: str(d.key) };
  paint();
});

// "要你处理" listed anew: the lines the Planner has a question open about.
nzBus.addEventListener('inbox:items', (e) => {
  const lines = e.detail && Array.isArray(e.detail.asked) ? e.detail.asked : [];
  if (lines.length === asked.size && lines.every((id) => asked.has(id))) return;
  asked = new Set(lines);
  if (mount) paint();
});

// A read of the 任务 list in which a session moved on (a turn started or
// ended, a result looked at) is when a line's word may change, and one in
// which a promise came, went or was marked is when a line's promises may:
// the ledger is read again, once per change.
let tasksSig = '';
// tasksRead is whether a 任务 list was read yet: an empty one's signature is
// "" as well, and the first task to come into it must still read the ledger.
let tasksRead = false;
nzBus.addEventListener('tasks:list', (e) => {
  const tasks = e.detail && Array.isArray(e.detail.tasks) ? e.detail.tasks : [];
  const sig = tasks.map((t) => (t.kind === 'session'
    ? [t.id, t.state, t.health, !!t.new, !!(t.live && t.live.running), !!(t.live && t.live.background && t.live.background.count)]
    : [t.id, t.state]).join(',')).join('|');
  // A listed session's controls (memberHtml) and a line's promises
  // (todosOf) are their tasks' as just read.
  if (panelId || openItem) paint();
  const first = !tasksRead;
  tasksRead = true;
  if (sig === tasksSig) return;
  tasksSig = sig;
  // The page's opening reads both lists already, and so does coming back to
  // it: off screen the tasks are still read (a session's own header), and
  // each of those must not read the ledger, which asks every session of the
  // router what it is doing.
  if (!first && mount && ui.activeView === 'planner') refreshFronts();
});

// save shows the edit (or 结束) at once and leaves the editor, then sends
// it. A failure puts the line back as it was, the editor reopened on what
// was typed (or its "⋯" opened again, for 结束), and says why; a line the
// ledger no longer has is gone already, which is what 结束 asked.
//
// The row's "⋯" stays open after an edit, so 结束 may come while the edit is
// out: what shows is then only the edit's prediction. The later save takes
// over the line as the ledger last had it (was) and holds the edit with its
// own; the earlier one, failing, leaves the page to it (its own failure or
// the read after it puts back what it must).
async function save(body, failed) {
  if (!last || !Array.isArray(last.fronts)) return;
  const prior = { openId, editId };
  const prev = held.get(body.id);
  const chained = prev && prev.upTo === Infinity ? prev : null;
  const i = last.fronts.findIndex((f) => f.id === body.id);
  const was = chained ? chained.was : { line: i < 0 ? null : last.fronts[i], at: i };
  const mark = { edit: chained ? Object.assign({}, chained.edit, body) : body, upTo: Infinity, was };
  held.set(body.id, mark);
  last = Object.assign({}, last, { fronts: applyEdit(last.fronts, body) });
  editId = '';
  if (body.close && openId === body.id) openId = '';
  paint();
  let ok = true;
  try {
    const res = await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_fronts), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 8000,
    });
    // The ledger's line is what it holds now.
    if (!body.close && res && res.id === body.id && held.get(body.id) === mark && last) {
      last = Object.assign({}, last, { fronts: last.fronts.map((f) => (f.id === body.id ? Object.assign({}, f, res) : f)) });
      paint();
    }
  } catch (e) {
    ok = body.close && e.status === 404;
    if (!ok && held.get(body.id) === mark) {
      held.delete(body.id);
      if (was.line && last) {
        // Put back where it stood, among what the page lists now.
        const now = last.fronts.filter((f) => f.id !== body.id);
        last = Object.assign({}, last, { fronts: now.slice(0, was.at).concat([was.line], now.slice(was.at)) });
      }
      openId = prior.openId;
      editId = prior.editId;
      paint();
      if (!body.close && editId === body.id) {
        mount?.querySelectorAll('.fr-edit[data-id="' + CSS.escape(body.id) + '"] textarea').forEach((t) => {
          if (typeof body[t.dataset.field] === 'string') t.value = body[t.dataset.field];
        });
      }
    }
    if (!ok) showToast(failed + e.message, 'error');
  }
  if (ok && held.get(body.id) === mark) mark.upTo = gen;
  await refreshFronts();
}

const postItem = (body) => fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_fronts), {
  method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 8000,
});

// sameHost reports whether the page still shows the Planner of node host:
// what a request to another node's ledger answers, or fails with, after the
// page moved on is not put into the list of the node it shows now.
const sameHost = (host) => host === plannerHost.node;

// errorText is why the ledger refused, as it said it ("开着的未了事项已有
// 300 条"), else the failure as fetchJSON words it.
function errorText(e) {
  const m = /^HTTP \d+: ([\s\S]*)$/.exec((e && e.message) || '');
  try { const j = m && JSON.parse(m[1]); if (j && j.error) return j.error; } catch { /* not JSON */ }
  return (e && e.message) || '';
}

// setItems replaces the items this page lists.
function setItems(fn) {
  if (!last) return;
  last = Object.assign({}, last, { items: fn(Array.isArray(last.items) ? last.items : []) });
  paint();
}

// strikeItem takes the item off the list at once, then tells the ledger. A
// failure puts it back where it stood and says why; one the ledger no
// longer has is struck already.
async function strikeItem(id) {
  const items = last && Array.isArray(last.items) ? last.items : [];
  const i = items.findIndex((it) => it.id === id);
  if (i < 0 || heldItems.has(id)) return;
  const was = items[i];
  const mark = { op: 'done', upTo: Infinity };
  const host = plannerHost.node;
  heldItems.set(id, mark);
  setItems((list) => list.filter((it) => it.id !== id));
  try {
    await postItem({ item_done: id });
  } catch (e) {
    if (!sameHost(host)) return;
    if (e.status !== 404) {
      heldItems.delete(id);
      setItems((list) => (list.some((it) => it.id === id) ? list : list.slice(0, i).concat([was], list.slice(i))));
      showToast('没有划掉：' + errorText(e), 'error');
      return;
    }
  }
  mark.upTo = gen;
  await refreshFronts();
}

// addItem lists what was typed at once, as the user's, then files it. A
// failure takes it off again, puts the words back in the input and says
// why.
async function addItem(form) {
  const input = form.querySelector('input');
  const text = input.value.trim().replace(/\s+/g, ' ');
  if (!text || !last) return;
  const { key, front, ws } = form.dataset;
  const tmp = { id: 'tmp-' + (++tmpSeq), text, front, workspace: ws, from: 'user', created: new Date().toISOString() };
  const mark = { op: 'add', upTo: Infinity, item: tmp };
  const host = plannerHost.node;
  heldItems.set(tmp.id, mark);
  input.value = '';
  setItems((list) => list.concat([tmp]));
  const body = { item: { text } };
  if (front) body.item.front = front;
  if (ws) body.item.workspace = ws;
  try {
    const res = await postItem(body);
    if (!sameHost(host)) return;
    // The ledger's item takes the place of the one typed.
    mark.item = Object.assign({}, tmp, res);
    setItems((list) => list.filter((it) => it.id !== mark.item.id).map((it) => (it.id === tmp.id ? mark.item : it)));
  } catch (e) {
    if (!sameHost(host)) return;
    heldItems.delete(tmp.id);
    setItems((list) => list.filter((it) => it.id !== tmp.id));
    // Into the input, or kept for it where a fold has closed over it since.
    const again = find('.fr-add[data-key="' + CSS.escape(key) + '"] input');
    if (again) { if (!again.value) again.value = text; } else if (!drafts.has(key)) drafts.set(key, text);
    showToast('没有记下：' + errorText(e), 'error');
    return;
  }
  mark.upTo = gen;
  await refreshFronts();
}

// decide is the user's choice about a patrol item, or a finding listed
// with none (§15.23 ④): do, skip and mute_kind about the finding it is,
// mute_ws about its workspace's patrol.
// What the choice takes off the list goes at once — the finding turned
// down, with mute_kind the workspace's other findings of its kind nobody
// has in hand, with mute_ws everything the patrol filed under the
// workspace but a standing task's failures — and "do" shows the finding as
// handed to the Planner. A failure puts all of it back and says why.
async function decide(id, choice) {
  const items = last && Array.isArray(last.items) ? last.items : [];
  const it = items.find((x) => x.id === id);
  if (!it || heldItems.has(id)) return;
  const f = findingOf(it);
  const ws = str(it.workspace);
  let body;
  let gone = [];
  if (choice === 'mute_ws') {
    if (!ws) return;
    body = { workspace: ws, choice };
    gone = items.filter((x) => isPatrol(x) && str(x.workspace) === ws && !str(x.source).startsWith('check:routine:'));
  } else {
    if (!f) return;
    body = { ref: f.ref, choice };
    if (choice === 'skip') gone = [it];
    if (choice === 'mute_kind') {
      gone = items.filter((x) => {
        const o = findingOf(x);
        return x === it || (o && str(x.workspace) === ws && o.d.kind === f.d.kind && o.d.state !== 'dispatched' && o.d.state !== 'pr');
      });
    }
  }
  const mark = { op: 'done', upTo: Infinity };
  const was = gone.map((x) => ({ item: x, at: items.indexOf(x) }));
  for (const x of gone) heldItems.set(x.id, mark);
  const doing = choice === 'do' ? { upTo: Infinity } : null;
  const host = plannerHost.node;
  if (doing) heldDoing.set(f.ref, doing);
  setItems((list) => list.filter((x) => !gone.includes(x)));
  try {
    await fetchJSON(plannerAPI(NZ_CONTRACT.API.planner_patrol_decide), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), timeoutMs: 15000,
    });
    if (!sameHost(host)) return;
  } catch (e) {
    if (!sameHost(host)) return;
    for (const x of gone) if (heldItems.get(x.id) === mark) heldItems.delete(x.id);
    if (doing && heldDoing.get(f.ref) === doing) heldDoing.delete(f.ref);
    // Each back where it stood, among what the page lists now.
    setItems((list) => {
      const out = list.slice();
      for (const w of was) if (!out.some((x) => x.id === w.item.id)) out.splice(Math.min(w.at, out.length), 0, w.item);
      return out;
    });
    showToast('没有生效：' + errorText(e), 'error', 6000);
    return;
  }
  mark.upTo = gen;
  if (doing) doing.upTo = gen;
  const name = ws ? workspaceName(ws) || ws : '';
  if (choice === 'mute_ws') showToast('不再巡查「' + name + '」；' + RESTORE, 'success', 6000);
  if (choice === 'mute_kind') showToast('「' + name + '」的 ' + str(f.d.kind) + ' 类不再报；' + RESTORE, 'success', 6000);
  await refreshFronts();
}

const byId = (id) => (last && Array.isArray(last.fronts) ? last.fronts.find((f) => f.id === id) : null);
// find is the first match of sel in what this module paints.
const find = (sel) => mount?.querySelector(sel) || itemsMount?.querySelector(sel) || panel?.items.querySelector(sel) || panel?.sess.querySelector(sel) || null;

registerActions({
  // A row chosen: its line in the middle column ('' is Planner 总览); a
  // card of 要你处理 names the session of the line it is about (data-key).
  'thing-open': (el) => openThingRead(el.dataset.id || '', el.dataset.key || ''),
  'front-more': (el) => {
    const id = el.dataset.id || '';
    openId = openId === id ? '' : id;
    if (!openId || editId !== openId) editId = '';
    paint();
  },
  'front-edit': (el) => {
    editId = el.dataset.id || '';
    paint();
    mount?.querySelector('.fr-edit textarea')?.focus();
  },
  'front-member-more': (el) => {
    const key = el.dataset.key || '';
    openMember = openMember === key ? '' : key;
    paint();
    find('.th-member[data-key="' + CSS.escape(key) + '"] .tk-act')?.focus();
  },
  'front-edit-cancel': () => {
    editId = '';
    paint();
  },
  'front-close': (el) => {
    const id = el.dataset.id || '';
    if (id) save({ id, close: true }, '没有结束：');
  },
  'front-item-done': (el) => strikeItem(el.dataset.id || ''),
  'front-item-more': (el) => {
    const id = el.dataset.id || '';
    openItem = openItem === id ? '' : id;
    paint();
    find('.fr-item[data-id="' + CSS.escape(id) + '"] .fr-item-more')?.focus();
  },
  'front-item-decide': (el) => decide(el.dataset.id || '', el.dataset.choice || ''),
  'front-items-more': (el) => {
    const key = el.dataset.key || '';
    if (!moreKeys.delete(key)) moreKeys.add(key);
    paint();
  },
  'front-fold': (el) => {
    const key = el.dataset.key || '';
    if (!unfolded.delete(key)) unfolded.add(key);
    paint();
    find('[data-action="front-fold"][data-key="' + CSS.escape(key) + '"]')?.focus();
  },
});
