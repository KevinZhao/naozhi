// utilities.js — shared dashboard helpers. A leaf: it imports only contract.js,
// state.js, nz_util.js and the other leaves, so any module can import it
// without forming a cycle. Shared state is read from the state.js objects.
import { NZ_CONTRACT } from './contract.js';
import { composer, perSession, selection, serverInfo, sessionList, timers, transcript, ui } from './state.js';
import { esc, escAttr, isComposingKey, showToast, trapFocus, sessionDot, sessionExitChipHtml, sessionTitleText } from './nz_util.js';
import { wsm } from './ws_manager.js';
import { lsGet, lsSet } from './platform.js';
import { sid } from './session_ident.js';
import { shell } from './shell.js';
import { featureForBackend, pendingBackendID } from './features.js';
import { followPane } from './scroll_follow.js';

// --- Utilities ---

// mainEmptyHtml returns the inner HTML for `#main` when no session is
// selected. Called after dismiss/remove flows that nuke the active
// session. Kept in sync with the cold-start markup in dashboard.html —
// both render a `>_` mark, a Chinese lead line "问点什么？", and the
// quick-ask textarea that fires submitQuickAsk() on Enter. Consolidating
// the copies into a helper means a future tweak touches one place and
// prevents cold-start / dismiss-path divergence.
//
// After rendering, callers SHOULD invoke wireQuickAskInput() to bind the
// keydown / auto-grow handlers on the freshly-painted textarea (the cold
// start HTML gets wired on DOMContentLoaded).
function mainEmptyHtml() {
  return '<div class="empty-state empty-cta empty-quick nz-stack">' +
    '<span class="nz-empty-glyph" aria-hidden="true">&gt;_</span>' +
    '<div class="nz-empty-title">问点什么？</div>' +
    '<form class="quick-ask-form" id="quick-ask-form">' +
      '<textarea id="quick-ask-input" class="quick-ask-input" rows="1" ' +
        'placeholder="Enter 发送 · Shift+Enter 换行" enterkeyhint="enter" autocomplete="off" spellcheck="false" ' +
        'aria-label="快速提问输入框"></textarea>' +
      '<button type="submit" class="quick-ask-send" aria-label="发送">' +
        '<svg viewBox="0 0 24 24" aria-hidden="true">' +
          '<line x1="22" y1="2" x2="11" y2="13"/>' +
          '<polygon points="22 2 15 22 11 13 2 9 22 2"/>' +
        '</svg></button>' +
    '</form>' +
    '<div class="nz-hint-dim">默认目录 · 通用助手 · 随时 <code>/cd</code> 切换目录，或用上方 <b>+</b> 开项目会话</div>' +
    // What needs you (home_attn.js fills it on 'home:shown').
    '<div id="home-attn" class="home-attn"></div>' +
    // 空闲态 Home：renderRecentSessionsPanel()
    // 按需注入"最近会话"缩略列表；零 session 时渲染为空字符串，保留冷启动
    // 简洁空态不退化。Helper 外部调用，不嵌在本 HTML 里以保持 pure 可读。
    '<div id="recent-sessions-panel" class="recent-panel-wrap"></div>' +
  '</div>';
}

// computeHomeStats aggregates sessionList.allSessionsCache into the stats
// surfaced on the idle Home panel, from /api/sessions per-session fields.
//
//   todayActive — sessions whose last_active >= local-midnight today. Uses
//                 the JS Date constructor so the user's browser timezone
//                 matches what they'd consider "today" in the sidebar.
//   totalCost   — sum of s.total_cost across all cached sessions (not gated
//                 by today, because a cron-heavy workspace accumulates cost
//                 overnight and wiping at midnight would hide it).
//   totalPrompts — sum of s.message_count (the cumulative "user" turn
//                 count) across all cached sessions.
//
// Input shape tolerant: missing last_active / total_cost / message_count on a
// session contributes zero / is skipped rather than NaN-poisoning the totals.
function computeHomeStats(items, nowMs) {
  const arr = Array.isArray(items) ? items : [];
  const now = typeof nowMs === 'number' ? nowMs : Date.now();
  const d = new Date(now);
  const dayStart = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0).getTime();
  let todayActive = 0;
  let totalCost = 0;
  let totalPrompts = 0;
  for (const s of arr) {
    if (!s) continue;
    if (typeof s.last_active === 'number' && s.last_active >= dayStart) todayActive++;
    if (typeof s.total_cost === 'number' && isFinite(s.total_cost)) totalCost += s.total_cost;
    if (typeof s.message_count === 'number' && isFinite(s.message_count) && s.message_count > 0) totalPrompts += s.message_count;
  }
  return { todayActive: todayActive, totalCost: totalCost, totalPrompts: totalPrompts };
}

// formatHomeCost keeps the $/precision format close to the session card's
// header cost chip (.high-cost / .has-cost): two decimals once cost is
// measurable, four decimals for sub-cent fractions (so "$0.0023" still
// shows signal instead of collapsing to $0.00).
function formatHomeCost(cost) {
  const c = typeof cost === 'number' && isFinite(cost) ? cost : 0;
  if (c >= 0.01) return '$' + c.toFixed(2);
  if (c > 0) return '$' + c.toFixed(4);
  return '$0.00';
}

// buildHomeHealthLines turns the /api/sessions stats into the lines of the
// Home panel's bottom health strip, in order, each only when it has something
// to say: uptime, claude 子进程 running/max, CLI name + version, naozhi build
// tag, backends roll-up (more than one configured), watchdog kills.
//
// No DOM access, so a contract test can exercise each data-path directly. The
// backends line alone reads the global serverInfo.cliBackends, not `stats`.
// Returns [] without a snapshot: the caller hides the strip.
function buildHomeHealthLines(stats) {
  if (!stats || typeof stats !== 'object') return [];
  const lines = [];
  const running = typeof stats.running === 'number' ? stats.running : 0;
  if (stats.uptime) lines.push({ text: '已运行 ' + stats.uptime, kind: 'info' });
  // claude 子进程容量: live vs max_procs from the /api/sessions stats block.
  // Only when max_procs > 0
  // (a 0/missing cap means "uncapped" — no ratio to show). Warn when the
  // pool is saturated so operators notice spawn back-pressure.
  const maxProcs = typeof stats.max_procs === 'number' ? stats.max_procs : 0;
  if (maxProcs > 0) {
    lines.push({
      text: 'claude 子进程 ' + running + '/' + maxProcs,
      kind: running >= maxProcs ? 'warn' : 'info',
    });
  }
  // CLI identity. Helpful when operators have multiple naozhi
  // deployments on different CLI versions.
  if (stats.cli_name) {
    let cli = stats.cli_name;
    if (stats.cli_version) cli += ' ' + stats.cli_version;
    lines.push({ text: cli, kind: 'info' });
  }
  // naozhi build tag from the /api/sessions stats block (omitempty when the
  // -X ldflag is unset), so operators can confirm the running build.
  if (stats.version_tag) {
    lines.push({ text: 'naozhi ' + stats.version_tag, kind: 'info' });
  }
  // When ≥2 backends are configured, show a
  // one-liner summarizing per-backend availability + version. The rich
  // per-feature table lives in the doctor status panel (built by
  // renderBackendsDoctorPanel below) — this line is just the at-a-glance
  // health roll-up.
  if (serverInfo.cliBackends && Array.isArray(serverInfo.cliBackends.backends) && serverInfo.cliBackends.backends.length > 1) {
    const okCount = serverInfo.cliBackends.backends.filter(b => b && b.available).length;
    const totalCount = serverInfo.cliBackends.backends.length;
    const ids = serverInfo.cliBackends.backends.map(b => (b && b.id) || '?').join(' · ');
    lines.push({
      text: 'Backends: ' + okCount + '/' + totalCount + ' (' + ids + ')',
      kind: okCount === totalCount ? 'info' : 'warn',
    });
  }
  // Watchdog kills > 0 is a prod signal operators should see.
  const wd = stats.watchdog || {};
  const totalKills = typeof wd.total_kills === 'number' ? wd.total_kills : 0;
  if (totalKills > 0) {
    const noOutput = typeof wd.no_output_kills === 'number' ? wd.no_output_kills : 0;
    lines.push({
      text: 'Watchdog 已介入 ' + totalKills + ' 次（无输出 ' + noOutput + '）',
      kind: 'warn',
    });
  }
  return lines;
}

// renderRecentSessionsPanel populates the Home-panel slot inside the main
// empty-state body. Reads sessionList.allSessionsCache (written by renderSidebar after
// each fetchSessions → so reflects the same authoritative snapshot the
// sidebar shows), picks the 5 most recently active sessions, and renders a
// compact clickable list. When there are zero sessions, returns an empty
// innerHTML so the cold-start minimal CTA stays unchanged. Callers must
// guard by selection.key == null (active-session main shell wins).
//
// Pure-rendering: writes to the DOM by id rather than returning HTML, because
// the cold-start HTML already carries the placeholder div and we don't want
// to fight the order of initial paint.
function renderRecentSessionsPanel() {
  const host = document.getElementById('recent-sessions-panel');
  if (!host) return;
  if (selection.key) return; // active session rendered by renderMainShell
  const items = Array.isArray(sessionList.allSessionsCache) ? sessionList.allSessionsCache : [];
  if (items.length === 0) { host.innerHTML = ''; return; }
  // Sort by last_active desc; sessions without last_active sink to the
  // bottom so a brand-new "new" card doesn't squat on position 1 forever.
  const top = items.slice().sort((a, b) => (b.last_active || 0) - (a.last_active || 0)).slice(0, 5);
  const rows = top.map(s => {
    const sNode = s.node || 'local';
    const label = sessionTitleText(s) || '未命名';
    const dot = sessionDot(s);
    const ago = s.last_active ? timeAgo(s.last_active) : '';
    return '<button type="button" class="recent-row" ' +
      'data-key="' + escAttr(s.key) + '" data-node="' + escAttr(sNode) + '" ' +
      'data-action="session-select">' +
      '<span class="recent-dot ' + dot.cls + '" title="' + escAttr(dot.title) + '"></span>' +
      '<span class="recent-label" title="' + escAttr(label) + '">' + esc(label) + '</span>' +
      sessionExitChipHtml(s) +
      (ago ? '<span class="recent-time">' + esc(ago) + '</span>' : '') +
      '</button>';
  }).join('');
  host.innerHTML =
    '<div class="recent-panel">' +
      '<div class="recent-panel-title">最近会话</div>' +
      '<div class="recent-panel-list" role="list">' + rows + '</div>' +
    '</div>';
}

// summarizeCostBuckets folds a /api/cost/summary (group_by=unit) payload into
// the card model. Pure so a contract test can drive it without the DOM.
function summarizeCostBuckets(data) {
  const out = { usd: 0, credits: 0, tokens: 0, entries: 0, unknown: 0, dropped: 0, partial: 0, loadedAt: Date.now() };
  const buckets = data && Array.isArray(data.buckets) ? data.buckets : [];
  for (const b of buckets) {
    if (!b || typeof b.amount !== 'number' || !isFinite(b.amount)) continue;
    if (b.unit === 'USD') out.usd += b.amount;
    else if (b.unit === 'credits') out.credits += b.amount;
    else if (b.unit === 'tokens') out.tokens += b.amount;
    out.entries += (b.entries | 0);
  }
  if (data && data.basis && typeof data.basis.unknown === 'number') out.unknown = data.basis.unknown;
  if (data && typeof data.dropped === 'number') out.dropped = data.dropped;
  if (data && data.kinds && typeof data.kinds.partial === 'number') out.partial = data.kinds.partial;
  return out;
}

// buildCostHealthLines adds a warn line when the ledger reports dropped
// entries or unknown-priced models, so the figure on the card is read with
// the right amount of trust. [] when the ledger is healthy or not loaded.
function buildCostHealthLines(c) {
  if (!c) return [];
  const lines = [];
  if (c.dropped > 0) {
    lines.push({ text: '成本账本丢弃 ' + c.dropped + ' 条（写入队列满），金额偏低', kind: 'warn' });
  }
  if (c.unknown > 0) {
    lines.push({ text: '成本账本含 ' + c.unknown + ' 条未知定价（模型不在 CLI 价表）', kind: 'warn' });
  }
  if (c.partial > 0) {
    lines.push({ text: '成本账本含 ' + c.partial + ' 个进程中断的轮次（按 CLI 实测单价估算）', kind: 'info' });
  }
  return lines;
}

// costCardTitle explains what the ledger figure is (and is not): a CLI
// estimate at list/contract price, never an invoice. A narrower `scope` marks
// the dropped count ledger-wide: a lost entry has no owner to filter on.
function costCardTitle(c, scope) {
  let t = '近 30 天账本合计（' + (scope || '会话 + cron') + '），CLI 估算口径，非账单';
  if (c.unknown > 0) t += '；含 ' + c.unknown + ' 条未知定价（模型不在 CLI 价表，按默认模型估算）';
  if (c.dropped > 0) t += (scope ? '；整个账本曾丢弃 ' + c.dropped + ' 条（无法归到来源），此项可能偏低' : '；账本曾丢弃 ' + c.dropped + ' 条，金额可能偏低');
  return t;
}

// refreshCostSummary pulls the ledger's last-30-day totals, for the whole
// ledger or one session key (a daemon books under sys:<name>), into
// costSummaries. Each key is asked at most once per 30 s (attempts, not
// successes, so a failing endpoint is not hammered on every repaint), one
// fetch in flight at a time; resolves true when the key took a new snapshot,
// so the caller can repaint. Failures keep the previous snapshot.
const COST_SUMMARY_TTL_MS = 30 * 1000;
const costSummaries = new Map();
async function refreshCostSummary(sessionKey = '') {
  let e = costSummaries.get(sessionKey);
  if (!e) costSummaries.set(sessionKey, e = { at: 0, inFlight: false, c: null });
  const now = Date.now();
  if (e.inFlight || (now - e.at) < COST_SUMMARY_TTL_MS) return false;
  e.at = now;
  e.inFlight = true;
  try {
    const data = await fetchCostSummary('group_by=unit' + (sessionKey ? '&session_key=' + encodeURIComponent(sessionKey) : ''));
    if (!data) return false;
    e.c = summarizeCostBuckets(data);
    return true;
  } catch (_) {
    return false;
  } finally {
    e.inFlight = false;
  }
}

// cachedCostSummary is refreshCostSummary(sessionKey)'s last snapshot, or null.
const cachedCostSummary = (sessionKey = '') => (costSummaries.get(sessionKey) || { c: null }).c;

// fetchCostSummary GETs /api/cost/summary for the last 30 days with `query`
// (already encoded) and resolves the body, or null on a non-2xx answer.
async function fetchCostSummary(query) {
  const to = new Date();
  const from = new Date(to.getTime() - 30 * 24 * 3600 * 1000);
  const resp = await fetch(NZ_CONTRACT.API.cost_summary + '?' + query + '&from=' + encodeURIComponent(from.toISOString()) +
    '&to=' + encodeURIComponent(to.toISOString()));
  return resp.ok ? resp.json() : null;
}

// fetchCostBudget resolves /api/cost/budget for `query` (an encoded
// session_key= or job_id=), or null when the request fails.
const fetchCostBudget = (query) => fetch(NZ_CONTRACT.API.cost_budget + '?' + query)
  .then((r) => (r.ok ? r.json() : null)).catch(() => null);

// costBudgetChipHtml renders a /api/cost/budget answer as "今日 $x / $y",
// ⚠-flagged from warn_ratio on, or '' when no cost.budget cap applies.
const COST_BUDGET_SCOPES = { chat: '本聊天', project: '本项目（绑定的群共享）', job: '本任务', global: '整机' };
function costBudgetChipHtml(b, cls) {
  if (!b || !(b.limit > 0)) return '';
  const usage = '$' + Number(b.spent || 0).toFixed(2) + ' / $' + b.limit.toFixed(2);
  const title = (COST_BUDGET_SCOPES[b.scope] || '') + '今日费用预算（cost.budget）已用 ' + usage + '，' + formatAbsTime(b.reset_at) +
    ' 重置' + (b.blocked ? '；已用尽，IM 新消息和 cron 运行会被拒绝（dashboard 不受限）' : b.over ? '；已超出，仅提醒' : '');
  return '<span class="' + cls + (b.over ? ' bad' : '') + '" title="' + escAttr(title) + '">' + (b.warn ? '⚠ ' : '') + '今日 ' + esc(usage) + '</span>';
}

// costStatHtml renders the 花费 card: ledger figure when loaded (with a
// credits sub-line for kiro sessions and an honest hover explanation),
// otherwise the legacy live-session sum labelled as such.
function costStatHtml(stats) {
  const c = cachedCostSummary();
  if (!c) {
    return '<div class="svc-stat" title="当前会话列表 total_cost 之和（不含已删会话 / cron）">' +
        '<div class="svc-stat-value">' + esc(formatHomeCost(stats.totalCost)) + '</div>' +
        '<div class="svc-stat-label">累计花费</div>' +
      '</div>';
  }
  const sub = c.credits > 0
    ? '<div class="svc-stat-sub">' + esc(c.credits.toFixed(2)) + ' credits</div>'
    : '';
  const flag = (c.unknown > 0 || c.dropped > 0)
    ? ' <span class="svc-stat-flag" role="img" aria-label="金额存疑">⚠</span>'
    : '';
  return '<div class="svc-stat" title="' + escAttr(costCardTitle(c)) + '">' +
      '<div class="svc-stat-value">' + esc(formatHomeCost(c.usd)) + flag + '</div>' +
      sub +
      '<div class="svc-stat-label">近 30 天花费</div>' +
    '</div>';
}

// renderServiceOverviewHtml builds the 系统 view's 服务概览: today's stats, the
// health strip from the /api/sessions snapshot and the backend doctor panel.
function renderServiceOverviewHtml() {
  const items = Array.isArray(sessionList.allSessionsCache) ? sessionList.allSessionsCache : [];
  const stats = computeHomeStats(items, Date.now());
  const statsHtml =
    '<div class="svc-stats" role="group" aria-label="今日概览">' +
      '<div class="svc-stat">' +
        '<div class="svc-stat-value">' + stats.todayActive + '</div>' +
        '<div class="svc-stat-label">今日活跃会话</div>' +
      '</div>' +
      '<div class="svc-stat">' +
        '<div class="svc-stat-value">' + stats.totalPrompts + '</div>' +
        '<div class="svc-stat-label">已处理消息</div>' +
      '</div>' +
      costStatHtml(stats) +
    '</div>';
  const healthLines = buildHomeHealthLines(serverInfo.lastStatsSnapshot);
  for (const l of buildCostHealthLines(cachedCostSummary())) healthLines.push(l);
  const healthHtml = healthLines.length === 0
    ? ''
    : '<div class="svc-health" role="status" aria-label="服务健康">' +
        healthLines.map(l =>
          '<div class="svc-health-line ' + esc(l.kind || 'info') + '">' + esc(l.text) + '</div>'
        ).join('') +
      '</div>';
  // Doctor status panel — clickable details
  // block listing each enabled backend's caps + features. Single-backend
  // mode skips it (renderBackendsDoctorPanel returns '').
  const doctorHtml = renderBackendsDoctorPanel();
  return '<section class="svc-overview" aria-label="服务概览">' +
      '<h2 class="svc-overview-title">服务概览</h2>' +
      statsHtml + healthHtml + doctorHtml +
    '</section>';
}

// renderBackendsDoctorPanel builds a foldable <details> panel listing each
// enabled backend with its protocol caps + user-feature flags. Returns '' for
// single-backend deployments / when serverInfo.cliBackends is unavailable so
// the cold-start home page doesn't show a half-empty section. The output
// includes a small "▼" affordance and a screen-reader label so keyboard users
// know the section is expandable.
function renderBackendsDoctorPanel() {
  if (!serverInfo.cliBackends || !Array.isArray(serverInfo.cliBackends.backends)) return '';
  if (serverInfo.cliBackends.backends.length <= 1) return '';
  const rows = serverInfo.cliBackends.backends.map(b => {
    if (!b) return '';
    const id = esc(b.id || '?');
    const name = esc(b.display_name || b.id || '?');
    const ver = b.version ? ' v' + esc(b.version) : '';
    const proto = b.protocol ? esc(b.protocol) : '';
    const status = b.available
      ? '<span class="doctor-status doctor-status-ok">●</span>'
      : '<span class="doctor-status doctor-status-bad" title="binary missing or --version probe failed">○</span>';
    // !Array.isArray gate: typeof [] is 'object', so without this an array-typed
    // features field would render numeric-keyed pills like "0", "1".
    const features = b.features && typeof b.features === 'object' && !Array.isArray(b.features)
      ? b.features
      : {};
    // Render features as compact pills — green for supported, struck for missing.
    const featPills = Object.keys(features).sort().map(k => {
      const on = features[k] === true;
      return '<span class="doctor-feat ' + (on ? 'doctor-feat-on' : 'doctor-feat-off') +
        '" title="' + escAttr(k) + (on ? '' : ' (not supported)') + '">' + esc(k) + '</span>';
    }).join('');
    return '<div class="doctor-row">' +
      '<div class="doctor-row-head">' + status +
        '<span class="doctor-row-name">[' + id + '] ' + name + ver + '</span>' +
        (proto ? '<span class="doctor-row-proto">' + proto + '</span>' : '') +
      '</div>' +
      (featPills ? '<div class="doctor-row-feats">' + featPills + '</div>' : '') +
    '</div>';
  }).join('');
  const defaultID = esc(serverInfo.cliBackends.default || '');
  // Arrow is supplied by the .doctor-summary::before CSS so it can flip
  // 90° on [open]. Don't bake it into the text.
  return '<details class="doctor-panel" aria-label="后端状态详情">' +
    '<summary class="doctor-summary">后端状态（默认 ' + defaultID + '）</summary>' +
    '<div class="doctor-body">' + rows + '</div>' +
  '</details>';
}

// Polite announcement into #sr-announce for screen readers.
// Used for signals that don't surface as a toast (WS connect/disconnect,
// new-session arrival, cron completion). We clear the textContent after a
// short tick so an identical follow-up message still re-triggers the AT
// announcement (some readers skip unchanged text). Silent no-op if the
// element isn't mounted yet (e.g. during very early boot).
function announce(msg) {
  const el = document.getElementById('sr-announce');
  if (!el || !msg) return;
  el.textContent = '';
  setTimeout(() => { el.textContent = String(msg); }, 50);
  clearTimeout(el._clearTid);
  el._clearTid = setTimeout(() => { el.textContent = ''; }, 3000);
}

// API_ERROR_HEADS: substrings of server error messages → the Chinese head
// localizeAPIError uses instead of the status-class one. Labels mirror
// internal/server classifyWorkspaceErr (work_dir), internal/dashboard/cron
// writeAddUpdateRejection and internal/dashboard/discovery writeTakeoverRefusal.
const API_ERROR_HEADS = [
  ['work_dir outside allowed root', '工作目录不在允许范围内'],
  ['work_dir does not exist', '工作目录不存在'],
  ['work_dir is not a directory', '路径不是目录'],
  ['work_dir is not a valid path', '工作目录路径不合法'],
  ['cron job quota reached', '定时任务数已达上限，请先删除不用的任务'],
  ['schedule interval below the 5m minimum', '执行间隔不能短于 5 分钟'],
  ['invalid prompt: empty, too long or contains control characters', '提示词为空、过长或含控制字符'],
  ['invalid schedule expression', '定时表达式不合法'],
  ['takeover refused: max concurrent processes reached', '进程数已满，外部进程未被终止；请先关闭一个空闲会话后重试'],
  ['takeover already in progress', '该会话正在被接管，请稍候'],
  ['takeover refused: router is shutting down', '服务正在重启，外部进程未被终止，请稍后重试'],
];

// localizeAPIError turns an HTTP status code + raw server message into a
// user-facing Chinese string. Classifies by status class so operators get
// a consistent mental model — 4xx = "你这边要改", 5xx = "服务端问题，请
// 稍后重试". The raw tail is appended (truncated to 120 chars) so diagnostic
// signal isn't lost, but the Chinese prefix is always there for screen-readers
// and non-technical operators. Single locale (zh-CN), so no i18n layer.
function localizeAPIError(status, raw) {
  const tail = (raw || '').toString().trim().slice(0, 120);
  const withTail = tail ? '（' + tail + '）' : '';
  if (status === 0 || status === undefined || status === null) {
    return '网络错误' + withTail;
  }
  if (status === 401) {
    return '鉴权失败，请重新登录' + withTail;
  }
  // 服务端自带原因的标签换成精确中文，免得状态码类的通用文案误导操作员
  // （如配额满的 409 被说成"刷新后重试"）。表见 API_ERROR_HEADS。
  const r = String(raw || '');
  const known = API_ERROR_HEADS.find(([needle]) => r.indexOf(needle) !== -1);
  if (known) return known[1] + withTail;
  if (status === 403) {
    return '无权限或参数越界' + withTail;
  }
  if (status === 404) {
    return '资源不存在' + withTail;
  }
  if (status === 409) {
    return '状态冲突，请刷新后重试' + withTail;
  }
  if (status === 413) {
    return '内容过大' + withTail;
  }
  if (status === 429) {
    return '请求过于频繁，请稍后重试' + withTail;
  }
  if (status >= 400 && status < 500) {
    return '请求失败（HTTP ' + status + '）' + withTail;
  }
  if (status === 502 || status === 503 || status === 504) {
    return '服务暂时不可用，请稍后重试' + withTail;
  }
  if (status >= 500) {
    return '服务器错误（HTTP ' + status + '）' + withTail;
  }
  return '操作失败（HTTP ' + status + '）' + withTail;
}

// showAPIError renders a HTTP-failed fetch as a Chinese toast. `action`
// is a short user-facing verb (e.g. '删除会话', '保存任务') — it prefixes
// the localized status reason, so the full toast reads like
// "删除会话失败：鉴权失败，请重新登录（...）". Pass the raw server message
// as `raw` (from `await r.text()`) for diagnostic context; truncated at the
// localize layer.
function showAPIError(action, status, raw, duration) {
  const msg = (action ? action + '失败：' : '') + localizeAPIError(status, raw);
  showToast(msg, 'error', duration);
}

// showNetworkError handles the catch-branch of fetch/awaited calls. A thrown
// Error typically means the request never reached the server (DNS / offline
// / CORS / abort). Keep the Chinese verbiage identical to localizeAPIError's
// status=0 arm so the user's mental model stays unified.
function showNetworkError(action, err, duration) {
  // The browser's own words ("Failed to fetch") go to the console, not the toast.
  if (err && err.message) console.warn('network error', action || '', err.message);
  showToast((action ? action + '失败：' : '') + '网络错误', 'error', duration);
}

// reconnectNow redials without waiting out the backoff. Triggered by the
// #conn-status "重连" button that surfaces after backoff has grown past 8s
// (see updateStatusBar). A double-click dials once: wake leaves a fresh dial be.
function reconnectNow() {
  // No toast: the #conn-status pill already flips to "正在重连" when
  // wsm.connect() sets CONNECTING, and the outage/reconnect button update
  // through updateStatusBar. A toast here was redundant with that signal.
  wsm.wake();
}

// copyText writes text to the clipboard and resolves whether it worked:
// navigator.clipboard where it exists (secure contexts), else a textarea and
// execCommand for plain-HTTP LAN access. The textarea is always detached.
async function copyText(text) {
  try {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch (_) { /* fall through */ }
  const ta = document.createElement('textarea');
  try {
    ta.value = text;
    ta.style.cssText = 'position:fixed;left:-9999px';
    document.body.appendChild(ta);
    ta.select();
    return document.execCommand('copy');
  } catch (_) {
    return false;
  } finally {
    if (ta.parentNode) ta.parentNode.removeChild(ta);
  }
}

// Flash a button to "已复制" for ~1.5s then revert.
function flashCopyButton(btn) {
  btn.textContent = '已复制';
  btn.classList.add('copied');
  setTimeout(() => { btn.textContent = '复制'; btn.classList.remove('copied'); }, 1500);
}

function copyWithFeedback(btn, text) {
  copyText(text).then(() => flashCopyButton(btn));
}

function copyCodeBlock(btn) {
  // DOM may be re-rendered between render and click (event list ticks every
  // ~1s). Fall back silently instead of throwing when the wrap is gone.
  const { code } = _codeBlockInfo(btn);
  if (!code) return;
  copyWithFeedback(btn, code);
}

function _codeBlockInfo(btn) {
  const wrap = btn.closest('.md-code-wrap');
  if (!wrap) return { code: '', lang: '' };
  // Path-list blocks (.md-pathlist) render one <code> per line instead of a
  // single <pre><code>, so copy must join every row's text — querySelector
  // alone would copy just the first path. file-ref button injection may also
  // nest extra <code> inside .fr-slot, so scope to the row's first <code>.
  if (wrap.classList.contains('md-pathlist')) {
    const code = Array.from(wrap.querySelectorAll('.md-pathline'))
      .map(row => { const c = row.querySelector('code'); return c ? c.textContent : ''; })
      .join('\n');
    return { code, lang: '' };
  }
  const codeEl = wrap.querySelector('code');
  const code = codeEl ? codeEl.textContent : '';
  const lang = (codeEl && codeEl.getAttribute('data-lang') || '').toLowerCase();
  return { code, lang };
}

// Snippet payload for preview drawer. Storing in a module variable instead of
// drawer.dataset avoids the multi-MB attribute truncation and DOM-serialize cost.

// copyEventContent copies a bubble as it reads: the rendered HTML (a mail
// or a doc pastes it formatted) and its text without Markdown marks, falling
// back to the raw text where ClipboardItem is missing.
function copyEventContent(btn) {
  const content = btn.closest('.event')?.querySelector('.event-content');
  const raw = btn.dataset.raw || (content ? content.textContent : '');
  const rich = content && richCopy(content);
  if (!rich || !navigator.clipboard || !navigator.clipboard.write || typeof ClipboardItem !== 'function') {
    copyWithFeedback(btn, raw);
    return;
  }
  const item = new ClipboardItem({
    'text/html': new Blob([rich.html], { type: 'text/html' }),
    'text/plain': new Blob([rich.text], { type: 'text/plain' }),
  });
  navigator.clipboard.write([item]).then(() => flashCopyButton(btn), () => copyWithFeedback(btn, raw));
}

// richCopy is a bubble's content without its buttons: {html, text}.
function richCopy(content) {
  const clone = content.cloneNode(true);
  clone.querySelectorAll('button, .custody-source, .leaked-toolcall').forEach((el) => el.remove());
  // innerText needs layout: the clone is measured off screen.
  clone.style.cssText = 'position:fixed;left:-9999px;top:0;white-space:normal';
  document.body.appendChild(clone);
  try {
    return { html: clone.innerHTML, text: clone.innerText.replace(/\n{3,}/g, '\n\n').trim() };
  } finally {
    clone.remove();
  }
}

function shortPath(p) {
  // Collapse the OS home prefix (/home/<user>/ or /Users/<user>/) to ~.
  for (const home of ['/home/', '/Users/']) {
    const i = p.indexOf(home);
    if (i >= 0) {
      const rest = p.substring(i + home.length);
      const slash = rest.indexOf('/');
      if (slash >= 0) return '~' + rest.substring(slash);
    }
  }
  return p.length > 40 ? '...' + p.substring(p.length - 37) : p;
}

// historyDayLabel formats a Date as the history drawer's day-group label:
// "今天" / "昨天" for today and yesterday, else the browser-locale date
// ("4月29日 周三" / "Wed, Apr 29").
function historyDayLabel(d) {
  if (!d || isNaN(d.getTime())) return '';
  const today = new Date();
  today.setHours(0, 0, 0, 0);
  const target = new Date(d.getFullYear(), d.getMonth(), d.getDate());
  const diffDays = Math.round((today.getTime() - target.getTime()) / 86400000);
  if (diffDays === 0) return '\u4eca\u5929';
  if (diffDays === 1) return '\u6628\u5929';
  const opts = { month: 'short', day: 'numeric', weekday: 'short' };
  if (d.getFullYear() !== today.getFullYear()) opts.year = 'numeric';
  return d.toLocaleDateString(undefined, opts);
}

// Sidebar relative-time ticker. While WS is connected renderSidebar only runs
// on sessions_update (the 5s /api/sessions poll short-circuits on an unchanged
// version), so every minute the .sc-time text is recomputed from the data-ts
// stamp renderSessionCard emits instead of rebuilding the sidebar. Paused while
// the tab is hidden via the visibilitychange gate below (same as the other
// pollers) — stale text on a hidden tab costs nothing.
const SIDEBAR_TIME_TICK_MS = 60000;
let sidebarTimeTimer = null;
function refreshSidebarTimes() {
  const list = document.getElementById('session-list');
  if (!list) return;
  list.querySelectorAll('.sc-time[data-ts]').forEach(el => {
    const ts = Number(el.dataset.ts);
    if (!ts) return;
    const txt = timeAgo(ts);
    if (el.textContent !== txt) el.textContent = txt;
  });
}
function startSidebarTimeTick() {
  if (sidebarTimeTimer) return;
  refreshSidebarTimes();
  sidebarTimeTimer = setInterval(refreshSidebarTimes, SIDEBAR_TIME_TICK_MS);
}
function stopSidebarTimeTick() {
  if (sidebarTimeTimer) { clearInterval(sidebarTimeTimer); sidebarTimeTimer = null; }
}

// timeAgo is the one relative-time wording: \u521a\u521a / N \u5206\u949f\u524d / N \u5c0f\u65f6\u524d / N \u5929\u524d.
function timeAgo(ms) {
  if (!ms) return '\u2014';
  const m = Math.floor((Date.now() - ms) / 60000);
  if (m < 1) return '\u521a\u521a';
  if (m < 60) return m + ' \u5206\u949f\u524d';
  const h = Math.floor(m / 60);
  if (h < 24) return h + ' \u5c0f\u65f6\u524d';
  return Math.floor(h / 24) + ' \u5929\u524d';
}

// formatAbsTime renders an epoch-ms timestamp in local time as
// "YYYY-MM-DD HH:MM:SS (TZ)" for use inside title attributes on the various
// "3m ago" / "next 2h" relative labels, so hover reveals the exact instant.
// Falls back to '' on falsy input so callers can
// safely gate the title attribute with a truthy check.
function formatAbsTime(ms) {
  if (!ms) return '';
  const d = new Date(ms);
  if (isNaN(d.getTime())) return '';
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const tz = (() => {
    const off = -d.getTimezoneOffset();
    const sign = off >= 0 ? '+' : '-';
    const abs = Math.abs(off);
    return 'UTC' + sign + pad(Math.floor(abs / 60)) + ':' + pad(abs % 60);
  })();
  return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
    ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()) +
    ' (' + tz + ')';
}

// confirmDialog renders a styled confirm prompt matching the rest of the
// dashboard (reuses .modal-overlay / .modal / .modal-btns). Returns a Promise
// that resolves to `true` on confirm or `false` on cancel / Esc / backdrop
// click. Native window.confirm() is blocking + looks out of place next to our
// custom dark-theme modals; this helper fixes both.
//
// Call shape:
//   const ok = await confirmDialog({
//     title: '删除定时任务？',
//     message: '任务将被永久删除，下次不再触发。',
//     detail: 'cron-id-12345',      // optional mono-spaced tail
//     confirmText: '删除',
//     variant: 'danger',            // 'danger' | 'primary' (default danger)
//   });
//
// Semantics:
//   - Default focus lands on the CANCEL button (safer than focusing the
//     destructive primary). Enter in a destructive dialog still requires
//     the user to Tab over first, matching macOS confirm dialogs.
//   - Esc and backdrop click both resolve to false — identical to the
//     cancel button. Consistent with every other modal in the dashboard.
//   - XSS-safe: all caller-supplied text is routed through esc() before
//     insertion; callers may pass untrusted content (session key, cron id).
//   - If a dialog is already open, this call resolves immediately to false
//     to avoid stacking multiple confirms on the same decision.
function confirmDialog(opts) {
  return new Promise((resolve) => {
    if (document.querySelector('.modal-overlay.confirm-overlay')) {
      resolve(false);
      return;
    }
    const title = (opts && opts.title) || '确认操作';
    const message = (opts && opts.message) || '';
    const detail = (opts && opts.detail) || '';
    const confirmText = (opts && opts.confirmText) || '确认';
    const cancelText = (opts && opts.cancelText) || '取消';
    const variant = (opts && opts.variant) || 'danger';
    const confirmClass = variant === 'danger' ? 'danger' : 'primary';
    // Optional countdown (seconds) before the confirm button activates, so
    // destructive flows catch a fat-fingered double-Enter. Default 0.
    const countdownSecs = (opts && typeof opts.countdownSecs === 'number') ? Math.max(0, Math.floor(opts.countdownSecs)) : 0;

    const overlay = document.createElement('div');
    overlay.className = 'modal-overlay confirm-overlay';
    // message may include line breaks now (RFC §7.5 multi-paragraph
    // copy). Render via <pre>-style white-space:pre-wrap on .confirm-msg
    // so existing toast-style single-line callers still look right.
    overlay.innerHTML =
      '<div class="modal confirm-dialog" role="alertdialog" aria-modal="true" aria-labelledby="confirm-title">' +
        '<h3 id="confirm-title">' + esc(title) + '</h3>' +
        (message ? '<p class="confirm-msg">' + esc(message) + '</p>' : '') +
        (detail ? '<p class="confirm-detail"><code>' + esc(detail) + '</code></p>' : '') +
        '<div class="modal-btns">' +
          '<button type="button" class="confirm-cancel">' + esc(cancelText) + '</button>' +
          '<button type="button" class="' + confirmClass + ' confirm-ok"' + (countdownSecs > 0 ? ' disabled' : '') + '>' +
            esc(confirmText) + (countdownSecs > 0 ? ' (' + countdownSecs + ')' : '') +
          '</button>' +
        '</div>' +
      '</div>';

    let settled = false;
    let tickTimer = null;
    const finish = (ok) => {
      if (settled) return;
      settled = true;
      if (tickTimer) { clearInterval(tickTimer); tickTimer = null; }
      overlay.remove();
      resolve(!!ok);
    };

    const okBtn = overlay.querySelector('.confirm-ok');
    overlay.querySelector('.confirm-cancel').addEventListener('click', () => finish(false));
    okBtn.addEventListener('click', () => {
      // Defensive: while disabled the click won't fire on a real button,
      // but if a custom CSS rule ever overrides pointer-events we still
      // refuse early activation by checking the disabled attribute.
      if (okBtn.hasAttribute('disabled')) return;
      finish(true);
    });
    // Backdrop click cancels. Guard against inner clicks bubbling through
    // by checking that the click's target is the overlay itself.
    overlay.addEventListener('click', (e) => { if (e.target === overlay) finish(false); });
    // trapFocus handles Esc (removes overlay); mirror that by observing the
    // removal and resolving false if the consumer used Esc / other removal.
    const obs = new MutationObserver(() => {
      if (!document.body.contains(overlay)) { obs.disconnect(); finish(false); }
    });
    obs.observe(document.body, { childList: true, subtree: false });

    document.body.appendChild(overlay);
    trapFocus(overlay);
    // Focus cancel first — protects against a stray Enter auto-firing the
    // destructive primary. User must explicitly Tab or click to confirm.
    setTimeout(() => overlay.querySelector('.confirm-cancel').focus(), 50);

    if (countdownSecs > 0) {
      let remaining = countdownSecs;
      tickTimer = setInterval(() => {
        remaining -= 1;
        if (remaining <= 0) {
          clearInterval(tickTimer);
          tickTimer = null;
          okBtn.removeAttribute('disabled');
          okBtn.textContent = confirmText;
          // Live region for SR — announce activation politely so a
          // keyboard user knows they can now Tab + Enter.
          okBtn.setAttribute('aria-live', 'polite');
        } else {
          okBtn.textContent = confirmText + ' (' + remaining + ')';
        }
      }, 1000);
    }
  });
}

// promptDialog is the themed replacement for native window.prompt().
// Matches confirmDialog shape (overlay + .modal-btns) so the two share styling,
// trapFocus, Esc/backdrop-cancel semantics, and XSS-safe rendering. Returns a
// Promise that resolves to the trimmed input string on confirm, or null on
// cancel / Esc / backdrop click (mirroring window.prompt's null-for-cancel
// convention so existing call sites translate without special-casing).
//
// Call shape:
//   const next = await promptDialog({
//     title: '重命名会话',
//     message: '留空恢复默认标题，最多 128 字节',
//     defaultValue: current,
//     placeholder: '输入新标题',
//     confirmText: '保存',
//     maxLength: 128,
//   });
//   if (next === null) return;  // user cancelled
//
// Semantics:
//   - Enter inside the input submits (matching window.prompt expectations —
//     the information-entry dialog defaults to primary, not cancel, because
//     the action isn't destructive).
//   - Esc and backdrop cancel (resolve null). Consistent with confirmDialog.
//   - If a prompt dialog is already open, this call resolves immediately to
//     null to avoid stacking.
//   - XSS-safe: every caller-supplied string routes through esc() before
//     insertion. defaultValue is set via .value (DOM property) not innerHTML.
//   - opts.validate(value) may return an error text: the dialog then stays
//     open with the text under the input, and what was typed is kept.
function promptDialog(opts) {
  return new Promise((resolve) => {
    if (document.querySelector('.modal-overlay.prompt-overlay')) {
      resolve(null);
      return;
    }
    const title = (opts && opts.title) || '输入内容';
    const message = (opts && opts.message) || '';
    const defaultValue = (opts && opts.defaultValue) != null ? String(opts.defaultValue) : '';
    const placeholder = (opts && opts.placeholder) || '';
    const confirmText = (opts && opts.confirmText) || '确认';
    const cancelText = (opts && opts.cancelText) || '取消';
    const maxLength = (opts && opts.maxLength) || 0;
    const validate = (opts && opts.validate) || null;

    const overlay = document.createElement('div');
    overlay.className = 'modal-overlay prompt-overlay';
    const maxAttr = maxLength > 0 ? ' maxlength="' + maxLength + '"' : '';
    overlay.innerHTML =
      '<div class="modal prompt-dialog" role="dialog" aria-modal="true" aria-labelledby="prompt-title">' +
        '<h3 id="prompt-title">' + esc(title) + '</h3>' +
        (message ? '<p class="prompt-message">' + esc(message) + '</p>' : '') +
        '<input type="text" class="prompt-input" placeholder="' + escAttr(placeholder) + '"' + maxAttr + '>' +
        '<div class="nz-form-error prompt-error" role="alert"></div>' +
        '<div class="modal-btns">' +
          '<button type="button" class="prompt-cancel">' + esc(cancelText) + '</button>' +
          '<button type="button" class="primary prompt-ok">' + esc(confirmText) + '</button>' +
        '</div>' +
      '</div>';

    const input = overlay.querySelector('.prompt-input');
    // Use the DOM .value property (not innerHTML interpolation) to seed the
    // default — avoids having to escape attribute quotes and preserves any
    // literal whitespace the caller relied on.
    input.value = defaultValue;

    let settled = false;
    const finish = (value) => {
      if (settled) return;
      settled = true;
      overlay.remove();
      resolve(value);
    };

    const errBox = overlay.querySelector('.prompt-error');
    const submit = () => {
      const msg = validate ? validate(input.value) : '';
      if (msg) {
        errBox.textContent = msg;
        errBox.style.display = 'block';
        input.focus();
        return;
      }
      finish(input.value);
    };
    input.addEventListener('input', () => { errBox.style.display = 'none'; });
    overlay.querySelector('.prompt-cancel').addEventListener('click', () => finish(null));
    overlay.querySelector('.prompt-ok').addEventListener('click', submit);
    overlay.addEventListener('click', (e) => { if (e.target === overlay) finish(null); });
    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && !isComposingKey(e)) { e.preventDefault(); submit(); }
    });
    // Mirror confirmDialog: if the overlay is removed externally (trapFocus
    // Esc handling, or a caller manipulating DOM), settle as cancelled.
    const obs = new MutationObserver(() => {
      if (!document.body.contains(overlay)) { obs.disconnect(); finish(null); }
    });
    obs.observe(document.body, { childList: true, subtree: false });

    document.body.appendChild(overlay);
    trapFocus(overlay);
    // Focus the input so the user can type immediately. Select all so the
    // default value is replaced on first keystroke — matches window.prompt
    // behaviour in Chrome/Firefox.
    setTimeout(() => { input.focus(); input.select(); }, 50);
  });
}

// Auth-prompt de-dupe + debounce. Two guards keep the token modal from
// machine-gunning back open: (1) only ever one overlay at a time, and
// (2) after the operator explicitly dismisses the prompt, suppress
// *background* re-prompts (the 5s /api/sessions poll, WS reconnect) for a
// cooldown window. User-initiated actions (send / upload) pass {auto:false}
// and bypass the cooldown so a click still gets immediate feedback. A
// successful login clears the cooldown.
const authModalCooldown = { until: 0 };
const AUTH_MODAL_COOLDOWN_MS = 60000;

function showAuthModal(opts) {
  opts = opts || {};
  // De-dupe: never stack a second auth prompt over an existing modal.
  if (document.querySelector('.modal-overlay')) return;
  // Debounce: a freshly-dismissed prompt should not be reopened by the
  // next background poll. User actions (auto !== true) always prompt.
  if (opts.auto && Date.now() < authModalCooldown.until) return;
  const overlay = document.createElement('div');
  overlay.className = 'modal-overlay';
  overlay.innerHTML =
    '<div class="modal" role="dialog" aria-modal="true" aria-label="登录 naozhi">' +
      // Brand lockup: `>_` mark + `naozhi` wordmark, pure text.
      '<div class="auth-brand">' +
        '<div class="ab-mark" aria-hidden="true">&gt;_</div>' +
        '<div class="ab-wordmark">' +
          '<span class="ab-name">naozhi</span>' +
          '<span class="ab-tag">Claude Code on IM</span>' +
        '</div>' +
      '</div>' +
      '<h3>登录</h3>' +
      // Onboarding hint: points first-time operators at dashboard_token in
      // config.yaml.
      '<div class="auth-hint">token 配置于 <code>config.yaml</code> 的 <code>dashboard_token</code> 字段</div>' +
      '<input id="token-input" type="password" placeholder="请输入 dashboard token…" data-action-keydown="token-input-key">' +
      '<label class="auth-keep"><input id="token-remember" type="checkbox" checked> 在这台设备上保持登录</label>' +
      '<div class="modal-btns">' +
        '<button type="button" data-action="auth-dismiss">取消</button>' +
        '<button type="button" class="primary" data-action="token-save">保存</button>' +
      '</div>' +
    '</div>';
  document.body.appendChild(overlay);
  trapFocus(overlay);
  // Guarded: a quick-ask session unmounts every overlay, so the input can be
  // gone by the time this fires — bare .focus() throws from the timer.
  setTimeout(() => { const i = document.getElementById('token-input'); if (i) i.focus(); }, 100);
}

// dismissAuthModal closes the auth prompt and starts the background-reprompt
// cooldown so the next /api/sessions poll (or WS reconnect) doesn't pop it
// straight back open. The operator can still trigger it immediately via an
// explicit send/upload.
function dismissAuthModal() {
  authModalCooldown.until = Date.now() + AUTH_MODAL_COOLDOWN_MS;
  const overlay = document.querySelector('.modal-overlay');
  if (overlay) overlay.remove();
}

// Time-divider threshold: insert a visual gap label when the interval between
// adjacent rendered events exceeds this many ms. 5 minutes matches iMessage-ish
// chat grouping — tight enough to separate turns, loose enough to not spam.
const EVENT_DIVIDER_GAP_MS = 5 * 60 * 1000;

// Avatar-grouping threshold (WeChat-style): when a bubble follows another from
// the SAME sender within this gap, its repeated avatar is hidden via the
// .nz-grouped class (see regroupAvatars). Deliberately MUCH tighter than
// EVENT_DIVIDER_GAP_MS — grouping reacts to rapid-fire turns (sub-minute),
// while the time divider marks coarse conversation breaks. The two are
// independent: a 30s gap groups avatars but emits no divider.
const AVATAR_GROUP_GAP_MS = 30 * 1000;

const EARLIER_PAGE_LIMIT = 100;

// Cap on live-pushed event DOM nodes: appendEvents trims the oldest from the
// top once exceeded so a long-streaming session cannot grow #events-scroll
// without bound. Only rendered DOM goes; "load earlier" re-fetches.
const MAX_LIVE_DOM_EVENTS = 600;

// cron-live RFC §5: cron live 容器内最多保留 200 条事件。后端
// EventEntriesSince(after) 不受 50 条上限约束（After>0 时 Limit 被忽略），
// 一次 history 帧可能返回数百条事件 —— 前端必须自己截尾。超出部分计入
// truncatedCount 并用容器顶部的提示告知操作员。
const CRON_LIVE_MAX_EVENTS = 200;

// 当 cron live 收到的事件全被 INTERNAL_EVENT_TYPES 过滤光（parallel agent
// team 整段是 agent / task_* / tool_use），渲这条占位而非留空 innerHTML，
// 否则 CSS .cdl-events:empty::before 会误报"暂无事件"。.cdl-agent-only 类名
// 供 appendEventsToContainer 在追加真实事件前识别并清除占位。
const CRON_LIVE_AGENT_ONLY_HTML =
  '<div class="empty-state cdl-agent-only">本轮仅有 agent / 工具活动，正文消息请在任务结束后查看历史详情</div>';

// formatTimeShort returns a chat-style label for a divider: today -> HH:MM,
// yesterday -> "昨天 HH:MM", within a week -> "周三 HH:MM", older -> "M/D HH:MM",
// different year -> "YYYY/M/D HH:MM".
function formatTimeShort(ms) {
  if (!ms) return '';
  const d = new Date(ms);
  const now = new Date();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const hm = hh + ':' + mm;
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
  if (sameDay) return hm;
  const yesterday = new Date(now); yesterday.setDate(now.getDate() - 1);
  const isYesterday = d.getFullYear() === yesterday.getFullYear() && d.getMonth() === yesterday.getMonth() && d.getDate() === yesterday.getDate();
  if (isYesterday) return '昨天 ' + hm;
  // Local calendar-day difference (not floor(ms/24h)): an event 6d23.5h ago
  // is the same weekday as today and must not get a weekday label.
  const dayStart = x => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  const diffDays = Math.round((dayStart(now) - dayStart(d)) / 86400000);
  if (diffDays < 7 && diffDays >= 0) {
    const wk = ['周日','周一','周二','周三','周四','周五','周六'][d.getDay()];
    return wk + ' ' + hm;
  }
  const md = (d.getMonth() + 1) + '/' + d.getDate();
  if (d.getFullYear() !== now.getFullYear()) return d.getFullYear() + '/' + md + ' ' + hm;
  return md + ' ' + hm;
}

// formatTimeFull is a locale-ish absolute timestamp used in the event tooltip.
function formatTimeFull(ms) {
  if (!ms) return '';
  const d = new Date(ms);
  const pad = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' +
    pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
}

// formatMonthDayTime is a point in time as the Planner page writes one:
// M/D HH:mm, local, as the gateway's texts (brief, promise) write it too.
function formatMonthDayTime(ms) {
  const d = new Date(ms);
  if (!ms || isNaN(d.getTime())) return '';
  const pad = n => String(n).padStart(2, '0');
  return (d.getMonth() + 1) + '/' + d.getDate() + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
}

function timeDividerHtml(ms) {
  return '<div class="event-time-divider" data-time="' + (ms || 0) + '">' + esc(formatTimeShort(ms)) + '</div>';
}

// SECURITY: nz_util.js is the single source of truth for HTML/attr/JS escaping
// (esc / escAttr / escJs); never re-define a local copy here or in a view module.

// URL schemes that are safe to embed in <a href>: only https?: and
// fragment-only URLs (#...). No mailto:, absolute paths or query-only URLs —
// a leading "/" would let an un-escaped capture reach href, so the strict
// regex fails closed. Internal links are built in code, not via safeUrl.
// Anything else (javascript:, data:, vbscript:, file:, about:) -> '#'.
function safeUrl(u) {
  if (!u) return '#';
  const trimmed = String(u).trim();
  if (/^(https?:|#)/i.test(trimmed)) return trimmed;
  return '#';
}

// Reverse exactly the three entities esc() emits (&amp; &lt; &gt;) in a
// single pass. inlineMd runs esc(s) before its link passes, so a URL capture
// arrives with `&` already encoded; feeding that straight into escAttr()
// double-encodes the href. Single-pass means a literal `&amp;lt;` in the
// source decodes to `&lt;` (as authored), never to `<`.
function decodeEscEntities(s) {
  return s.replace(/&(amp|lt|gt);/g, function(_, name) {
    return name === 'amp' ? '&' : name === 'lt' ? '<' : '>';
  });
}

// formatFileSize renders a byte count as a short human label (e.g. "1.2 MB").
// Promotion checks the *rounded* value so 1048575 B renders "1.0 MB" rather
// than "1024.0 KB".
export function formatFileSize(bytes) {
  if (!bytes || bytes <= 0) return '';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let v = bytes, i = 0;
  while (i < units.length - 1 && (i === 0 ? v >= 1024 : Number(v.toFixed(1)) >= 1024)) {
    v /= 1024;
    i++;
  }
  return i === 0 ? v + ' B' : v.toFixed(1) + ' ' + units[i];
}

// setActiveSessionCard flips the .active class on at most one session card,
// kept in a cached reference (activeCard.el). key===null drops selection
// altogether (used by openCronPanel / previewDiscovered clear paths). Node
// defaults to 'local' to match data-node attribute emission. A subsequent
// card with the same key but a different node counts as "different" — the
// data-key + data-node pair is the identity.
const activeCard = { el: null };
export function setActiveSessionCard(key, node) {
  const n = node || 'local';
  // Drop stale cached ref if the previous card was detached by a sidebar
  // rebuild (renderSidebar replaces list.innerHTML wholesale).
  if (activeCard.el && !activeCard.el.isConnected) activeCard.el = null;
  if (activeCard.el) activeCard.el.classList.remove('active');
  activeCard.el = null;
  if (key === null || key === undefined) return null;
  const next = document.querySelector(
    '.session-card[data-key="' + (window.CSS && CSS.escape ? CSS.escape(key) : key) + '"]'
    + '[data-node="' + (window.CSS && CSS.escape ? CSS.escape(n) : n) + '"]'
  );
  if (next) {
    next.classList.add('active');
    activeCard.el = next;
  }
  return next;
}

// getMsgValue is the text of the chat's contenteditable box. Voice mode hides
// it, and innerText of an unrendered box is its textContent, without the line
// breaks: it is shown for the read.
export function getMsgValue(el) {
  if (!el) return '';
  const hidden = !el.getClientRects().length;
  if (hidden) el.style.display = 'block';
  const text = el.innerText;
  if (hidden) el.style.display = '';
  return text.trim();
}
export function setMsgValue(el, v) { if (el) el.innerText = v; }

// stickEventsBottom puts the events pane at its last bubble and has it follow
// what comes after (scroll_follow.js): opening a session, the reader's own
// send, a repaint with no reading position to go back to.
export function stickEventsBottom() {
  followPane(document.getElementById('events-scroll'));
}

// Read the data-time of the last event-time-divider in the scroll container so
// incremental appenders can decide whether a new divider is needed.
export function lastDividerTime(el) {
  if (!el) return 0;
  // Walk the last few children back to find the most recent divider or bubble.
  const kids = el.children;
  for (let i = kids.length - 1; i >= 0; i--) {
    const c = kids[i];
    if (c.classList && (c.classList.contains('event') || c.classList.contains('event-time-divider'))) {
      const t = Number(c.getAttribute('data-time') || 0);
      if (t) return t;
    }
  }
  return 0;
}

export function closeHistoryPopover() {
  if (ui.activePopoverBackdrop) { ui.activePopoverBackdrop.remove(); ui.activePopoverBackdrop = null; }
  if (ui.activePopover) { ui.activePopover.remove(); ui.activePopover = null; }
}

export function stopPreviewPolling() {
  if (timers.preview) { clearInterval(timers.preview); timers.preview = null; }
  transcript.previewEventCount = 0;
  // Invalidate any in-flight previewDiscovered(): every caller of this
  // function (selectSession, the createSession paths, a newer preview) is
  // moving the operator off the discovered panel, so a preview fetch that
  // resolves afterwards must neither paint into the now-managed
  // #events-scroll nor re-arm previewTimer.
  transcript.previewGen++;
}

// PHONE is the phone layout's condition, the same as in the css files: a narrow
// window, or a touch screen as low as a phone's on its side.
const PHONE = '(max-width:768px),(max-width:1000px) and (max-height:500px) and (orientation:landscape) and (pointer:coarse)';

// mobileQuery is the phone breakpoint, created on first use: a module-scope
// matchMedia call would run at import time.
const mobileMQ = { list: null };
export function mobileQuery() { return mobileMQ.list || (mobileMQ.list = window.matchMedia(PHONE)); }
export function isMobile() { return mobileQuery().matches; }

// nav is the view of the history entry the page is on, as the dashboard's
// own pushes and the backs and forwards left it: poppedView tells a popstate
// handler whose entry was just left. This listener is registered before
// those of the modules importing this one. Optional chaining: the node tests
// import this module without a browser's history.
// Each entry pushed also holds its depth, which tells a forward from a back.
const viewOf = (s) => (s && s.view) || '';
const depthOf = (s) => (s && s.depth) || 0;
const nav = { view: viewOf(globalThis.history?.state), depth: depthOf(globalThis.history?.state), popped: '', quiet: false, own: false };
const covers = [];
globalThis.addEventListener?.('popstate', (e) => {
  const left = nav.view;
  const back = !nav.own && depthOf(history.state) <= nav.depth;
  nav.own = false;
  nav.view = viewOf(history.state);
  nav.depth = depthOf(history.state);
  if (nav.quiet) { nav.quiet = false; e.stopImmediatePropagation(); return; }
  // A link followed in the page pops too, with its hash in the address.
  const cover = back && left && !location.hash && isMobile() && covers.find((c) => c.over(left));
  if (cover) {
    // Forward onto the entry just left, rather than a new one: a browser
    // skips, on the next back, an entry that was pushed from without a tap.
    e.stopImmediatePropagation();
    nav.quiet = true;
    history.forward();
    cover.close();
    return;
  }
  nav.popped = left;
});
export const poppedView = () => nav.popped;
// coverView registers what can lie over a phone's view with no history entry
// of its own (a dialog, a line's panel): the user's back while over(view)
// holds for the view it leaves closes that and stays on the view.
export function coverView(over, close) { covers.push({ over, close }); }
// stepOff goes back from an entry with nothing to show, telling no one: at a
// reload the pop may come after the page is back where it was, and would read
// as leaving that.
export function stepOff() { nav.quiet = true; history.back(); }
// dropView takes back the entry of a view the page closed itself: what lies
// over it then, a dialog say, is not what that back is for.
export function dropView() { nav.own = true; history.back(); }
export function pushView(state) { history.pushState({ ...state, depth: ++nav.depth }, ''); nav.view = viewOf(state); }
export function replaceView(state) { history.replaceState({ ...state, depth: nav.depth }, ''); nav.view = viewOf(state); }

export function mobileEnterChat() {
  if (!isMobile()) return;
  // Switching sessions while already in chat view must not stack
  // another entry — replace ours so a single back press leaves chat. An
  // image's entry goes the same way: a clicked notification opened this.
  if (history.state && (history.state.view === 'chat' || history.state.view === 'lightbox')) replaceView({ view: 'chat' });
  else pushView({ view: 'chat' });
  document.body.classList.remove('mobile-list-view');
  document.body.classList.add('mobile-chat-view');
}

// removeSidebarCard drops a session card from the DOM without waiting for
// the next renderSidebar. The next render reconciles against the DOM, so a
// card whose removal the server refused (a failed DELETE re-fetches the list)
// comes back.
export function removeSidebarCard(key) {
  // Escape like setActiveSessionCard: discovered keys embed the node name, so
  // a `"` or `\` would otherwise make querySelector throw mid-takeover/dismiss.
  const card = document.querySelector('.session-card[data-key="' + (window.CSS && CSS.escape ? CSS.escape(key) : key) + '"]');
  if (card) card.remove();
}

// sidebarHidden reports whether the row sKey (sid(key,node)) is kept off the
// sidebar for now: a removal in flight, or a put away the gateway is about
// to do. The row may still be in sessionsData (a put-away session open in the
// main panel keeps its header); only the list leaves it out.
export function sidebarHidden(sKey) {
  return sessionList.optimisticDeleteKeys.has(sKey) || sessionList.putAwayHolds.has(sKey);
}

// repaintSidebar paints the sidebar from the last payload as the local
// changes since have left it: what an optimistic change shows before its
// request answers. Everything derived from the rows comes with it (project
// groups and their counts, the phone's one-row header, the filter chips, the
// Home 最近会话), which removing one card's node would leave stale.
export function repaintSidebar() {
  if (sessionList.lastSidebarData) shell.renderSidebar(sessionList.lastSidebarData);
}

const sameRow = (key, node) => (s) => s.key === key && (s.node || 'local') === node;

// dropSidebarRow takes key's row out of sessionsData and the cached payload,
// so no repaint from the cache brings it back once its hold ends, and returns
// it for restoreSidebarRow (null when neither had it).
export function dropSidebarRow(key, node) {
  node = node || 'local';
  const sKey = sid(key, node);
  let row = sessionList.sessionsData[sKey] || null;
  delete sessionList.sessionsData[sKey];
  const d = sessionList.lastSidebarData;
  if (d && Array.isArray(d.sessions)) {
    const match = sameRow(key, node);
    row = row || d.sessions.find(match) || null;
    d.sessions = d.sessions.filter((s) => !match(s));
  }
  return row;
}

// restoreSidebarRow puts back a row dropSidebarRow took (an undo, a refused
// request), unless a poll listed the key again since.
export function restoreSidebarRow(row) {
  if (!row) return;
  const node = row.node || 'local';
  const sKey = sid(row.key, node);
  if (!sessionList.sessionsData[sKey]) sessionList.sessionsData[sKey] = row;
  const d = sessionList.lastSidebarData;
  if (d && Array.isArray(d.sessions) && !d.sessions.some(sameRow(row.key, node))) d.sessions = d.sessions.concat([row]);
}

// PUT_AWAY_HOLD_MS bounds holdPutAway: the gateway puts a session away a
// moment after the POST that marked it done (a poke, then git and gh checks
// and Router.Archive); past this the list shows what the server says.
const PUT_AWAY_HOLD_MS = 30000;

// holdPutAway takes key's card off the sidebar at once, for a put away the
// gateway is about to do, until releasePutAway or PUT_AWAY_HOLD_MS. The row
// stays in sessionsData: the main panel showing it is left alone.
export function holdPutAway(key, node) {
  const sKey = sid(key, node || 'local');
  clearTimeout(sessionList.putAwayHolds.get(sKey));
  sessionList.putAwayHolds.set(sKey, setTimeout(() => releasePutAway(key, node, false), PUT_AWAY_HOLD_MS));
  repaintSidebar();
}

// releasePutAway ends key's hold and reads the list again. repaint shows the
// card at once from the cache (a refused POST, a reopen); a hold that ran out
// waits for the read, as the cache may still list a session put away since.
export function releasePutAway(key, node, repaint) {
  const sKey = sid(key, node || 'local');
  if (!sessionList.putAwayHolds.has(sKey)) return;
  clearTimeout(sessionList.putAwayHolds.get(sKey));
  sessionList.putAwayHolds.delete(sKey);
  if (repaint) repaintSidebar();
  sessionList.lastVersion = 0;
  shell.debouncedFetchSessions();
}

// setPendingLabel shows label as key's title at once (sessionsData and the
// cached payload) and keeps it over polls answering with the one before. The
// returned settle(ok) runs once the PATCH answered: accepted, the label is
// kept over the polls sent before then still; refused, the label before goes
// back, unless a later rename replaced it.
export function setPendingLabel(key, node, label) {
  node = node || 'local';
  const sKey = sid(key, node);
  const mark = { label };
  sessionList.pendingLabels.set(sKey, mark);
  const prev = writeLabel(key, node, label);
  repaintSidebar();
  return (ok) => {
    if (sessionList.pendingLabels.get(sKey) !== mark || mark.settled != null) return;
    if (ok) {
      mark.settled = sessionList.fetchSeq;
    } else {
      sessionList.pendingLabels.delete(sKey);
      writeLabel(key, node, prev);
      repaintSidebar();
    }
    sessionList.lastVersion = 0;
    shell.debouncedFetchSessions();
  };
}

// writeLabel sets key's user_label in sessionsData and the cached payload
// and returns the one sessionsData had.
function writeLabel(key, node, label) {
  const row = sessionList.sessionsData[sid(key, node)];
  const prev = row ? row.user_label : undefined;
  if (row) row.user_label = label;
  const d = sessionList.lastSidebarData;
  const cached = d && Array.isArray(d.sessions) ? d.sessions.find(sameRow(key, node)) : null;
  if (cached && cached !== row) cached.user_label = label;
  return prev;
}

// Pending-session persistence: the three pending maps (sessionWorkspaces /
// sessionNodes / sessionBackends) are mirrored into localStorage so a reload
// before the first send still carries the chosen workspace (without it the
// spawn falls back to the workspace root). Only state authored in THIS
// browser is rehydrated — no cross-session guessing.
export const PENDING_LS_KEY = 'pending_sessions';
const PENDING_LS_MAX = 64; // bound localStorage size — far above realistic un-sent backlog

// storedPending is the stored sessions this page knows: those restored at boot
// and those it wrote. Another tab's are left as they are.
export const storedPending = new Set();

// persistPending writes this page's pending maps into localStorage. Called
// after every mutation of the three maps. lsSet swallows quota/disabled errors.
export function persistPending() {
  const saved = lsGet(PENDING_LS_KEY, {});
  const obj = saved && typeof saved === 'object' ? saved : {};
  for (const k of storedPending) {
    if (perSession.workspaces[k] !== undefined) continue;
    delete obj[k];
    storedPending.delete(k);
  }
  for (const k of Object.keys(perSession.workspaces)) {
    // Sent or removed in another tab since: not to be brought back.
    if (storedPending.has(k) && !obj[k]) continue;
    const entry = { ws: perSession.workspaces[k] };
    if (perSession.nodes[k] && perSession.nodes[k] !== 'local') entry.node = perSession.nodes[k];
    if (perSession.backends[k]) entry.backend = perSession.backends[k];
    if (perSession.accessProfiles[k]) entry.access_profile = perSession.accessProfiles[k];
    obj[k] = entry;
  }
  const kept = Object.entries(obj).slice(0, PENDING_LS_MAX);
  if (!lsSet(PENDING_LS_KEY, Object.fromEntries(kept))) return;
  for (const [k] of kept) if (perSession.workspaces[k] !== undefined) storedPending.add(k);
}

// eagerBindWorkspace tells the backend the chosen workspace the moment a
// session is created, instead of waiting for the first send to carry it. This
// writes the per-chat override eagerly (server-side validateWorkspace +
// SetWorkspace), so even a session opened in another browser/device — or one
// reloaded before its first send — spawns into the right directory. Local
// nodes only: remote sessions resolve their workspace on their own node.
// Fire-and-forget — never blocks or fails the creation flow: localStorage /
// network errors are swallowed rather than aborting session creation.
export function eagerBindWorkspace(key, workspace, node) {
  if (!key || !workspace) return;
  const nd = node || 'local';
  if (nd !== 'local') return;
  try {
    const headers = { 'Content-Type': 'application/json' };
    fetch(NZ_CONTRACT.API.sessions_bind, {
      method: 'POST', headers,
      body: JSON.stringify({ key: key, node: nd, workspace: workspace }),
    }).catch(() => {});
  } catch (_) { /* never break creation over a bind */ }
}

export function removePendingSession(key) {
  delete perSession.workspaces[key];
  delete perSession.nodes[key];
  delete perSession.backends[key];
  delete perSession.accessProfiles[key];
  persistPending();
}

// applyFeatureGates updates the input-area controls to reflect the
// active session's backend features. Called after every renderMainShell
// / selectSession / cliBackends fetch — cheap, just toggles aria + class.
// Never silently disable: the title attribute carries the reason.
export function applyFeatureGates() {
  if (!serverInfo.cliBackends || !Array.isArray(serverInfo.cliBackends.backends)) return;
  if (serverInfo.cliBackends.backends.length <= 1) return; // single-backend mode

  const sess = sessionList.sessionsData[sid(selection.key, selection.node)] || {};
  const backendID = sess.backend || pendingBackendID(selection.key, selection.node) || serverInfo.cliBackends.default || '';
  const backendName = (() => {
    const e = serverInfo.cliBackends.backends.find(b => b && b.id === backendID);
    return (e && (e.display_name || e.id)) || backendID || 'this backend';
  })();

  // image_input: file picker accepts both images + PDF; if image is
  // disabled but PDF still works, leave the button enabled — most kiro
  // deployments support image so this branch rarely hits in practice.
  // Audio is governed separately by the voice button.
  const imageOK = featureForBackend(backendID, 'image_input');
  const filePickBtn = document.querySelector('button[data-action="file-picker"]');
  if (filePickBtn) {
    if (!imageOK) {
      filePickBtn.classList.add('feat-disabled');
      filePickBtn.title = '当前后端 (' + backendName + ') 不支持图片上传';
      filePickBtn.setAttribute('aria-disabled', 'true');
      // The native disabled property is the hard gate (CSS alone would still
      // let Enter/Space fire the click).
      filePickBtn.disabled = true;
    } else {
      filePickBtn.classList.remove('feat-disabled');
      filePickBtn.title = '上传图片或 PDF';
      filePickBtn.removeAttribute('aria-disabled');
      filePickBtn.disabled = false;
    }
  }

  // audio_input: kiro acp 申报 audio:false 但 naozhi 后端会先转写
  // 再喂 prompt — 所以这里**不真正 disable**，只把 tooltip 改成提示性
  // 文案，让用户知道音频会经过转写阶段。
  const audioOK = featureForBackend(backendID, 'audio_input');
  const micBtn = document.getElementById('btn-mic');
  const holdBtn = document.getElementById('btn-hold-talk');
  // When audio is supported again (e.g. kiro → claude), reset the titles to
  // the renderMainShell template defaults so the transcription hint does not
  // stick.
  const micDefaultTitle = composer.voiceInputMode ? '切换键盘' : '切换语音';
  const holdDefaultTitle = '按住说话改录音';
  if (!audioOK) {
    const audioHint = '当前后端 (' + backendName + ') 不直接接收音频，naozhi 会先转写为文字再发送';
    if (micBtn) {
      micBtn.classList.add('feat-degraded');
      micBtn.title = audioHint;
    }
    if (holdBtn) {
      holdBtn.classList.add('feat-degraded');
      holdBtn.title = audioHint;
    }
  } else {
    if (micBtn) {
      micBtn.classList.remove('feat-degraded');
      micBtn.title = micDefaultTitle;
    }
    if (holdBtn) {
      holdBtn.classList.remove('feat-degraded');
      holdBtn.title = holdDefaultTitle;
    }
  }
}

export {
  AVATAR_GROUP_GAP_MS,
  CRON_LIVE_AGENT_ONLY_HTML,
  CRON_LIVE_MAX_EVENTS,
  EARLIER_PAGE_LIMIT,
  EVENT_DIVIDER_GAP_MS,
  MAX_LIVE_DOM_EVENTS,
  announce,
  authModalCooldown,
  cachedCostSummary,
  confirmDialog,
  copyCodeBlock,
  copyEventContent,
  copyText,
  costBudgetChipHtml,
  costCardTitle,
  decodeEscEntities,
  dismissAuthModal,
  fetchCostBudget,
  fetchCostSummary,
  formatAbsTime,
  formatHomeCost,
  formatMonthDayTime,
  formatTimeFull,
  formatTimeShort,
  historyDayLabel,
  mainEmptyHtml,
  promptDialog,
  reconnectNow,
  refreshCostSummary,
  refreshSidebarTimes,
  renderRecentSessionsPanel,
  renderServiceOverviewHtml,
  safeUrl,
  shortPath,
  showAPIError,
  showAuthModal,
  showNetworkError,
  startSidebarTimeTick,
  stopSidebarTimeTick,
  timeAgo,
  timeDividerHtml,
};
