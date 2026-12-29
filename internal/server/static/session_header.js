// session_header.js — the chat header's run-history panel
// (docs/rfc/session-run-metrics.md §8) and its git / effort / overlay-drift /
// spawn-diag chips. Layering: never import dashboard.js back.
import { NZ_CONTRACT } from './contract.js';
import { perSession, selection, sessionList } from './state.js';
import { esc, escAttr, formatCostUSD, formatDurationShort, formatRunDuration, nzBus, runStateDot, runStateLabel, sessionDot } from './nz_util.js';
import { PHONE_ICONS } from './icons.js';
import { featureForBackend, pendingBackendID } from './features.js';
import { isDiscoveredKey, sid } from './session_ident.js';
import { costBudgetChipHtml, fetchCostBudget, formatAbsTime } from './utilities.js';

// ---- Session run-history timeline (docs/rfc/session-run-metrics.md §8) ----
//
// Best-effort: a fetch failure or empty history just leaves the panel hidden;
// the conversation surface is never blocked on it.

// sessionRunStateMeta maps the common run state to its dot class +
// Chinese label via the shared vocabulary in nz_util. The runs API used to
// speak a private outcome enum (completed/error/timeout/canceled) and this
// file kept its own copy of the colour table; both are gone — the wire says
// state, and the table lives once.
function sessionRunStateMeta(state) {
  return { dot: runStateDot(state), label: runStateLabel(state) };
}

function sessionRunStatLabel(ms) {
  return formatRunDuration(ms) || '0ms';
}

// sessionRunTotalLabel formats the header's cumulative 「共 X」: a session's
// runs often add up past an hour, so it takes formatDurationShort's "3h 07m"
// tier; per-run rows keep sessionRunStatLabel's "26.5s" precision.
function sessionRunTotalLabel(ms) {
  return formatDurationShort(ms);
}

function sessionRunsStatsHtml(stats) {
  if (!stats || !stats.count) return '';
  const parts = [];
  // 头部总览只显示「总计」三项——一共多少轮、总耗时、总花费——回答用户首屏
  // 关心的"这个会话累计跑了多少"。逐条 run 的耗时/成本/首字节延迟等明细
  // 保留在下方折叠的「运行记录」面板里（sessionRunRowHtml），保持头部简洁。
  // 对话的单位是「轮」(round)：一次 run = 一轮对话往返。
  parts.push('<span class="srp-stat" title="累计运行轮次">' + esc(stats.count + ' 轮') + '</span>');
  parts.push('<span class="srp-stat" title="累计耗时">共 ' + esc(sessionRunTotalLabel(stats.total_ms || 0)) + '</span>');
  // 总花费：仅当有成本数据时显示（本机 claude run 通常带 cost_usd；某些
  // backend / 旧记录可能为 0）。formatCostUSD 对 <$0.01 保留 4 位小数，返回 ''
  // 时整条不渲染，避免出现无意义的"花费 $0.00"。
  const costStr = formatCostUSD(stats.total_cost_usd || 0);
  if (costStr) {
    parts.push('<span class="srp-stat" title="累计花费">花费 ' + esc(costStr) + '</span>');
  }
  if (stats.timeout_count > 0) {
    parts.push('<span class="srp-stat bad" title="超时次数">⚠ ' + esc(String(stats.timeout_count)) + '</span>');
  }
  return parts.join('<span class="srp-stat-sep">·</span>');
}

function sessionRunRowHtml(r) {
  const meta = sessionRunStateMeta(r.state);
  // formatAbsTime is the dashboard's single timestamp formatter; use it for
  // both the visible label and the hover title (ux-contract: timestamps carry
  // a formatAbsTime title). A relative/colloquial label could be layered later.
  const started = r.started_at ? formatAbsTime(r.started_at) : '';
  const startedShort = started || '—';
  const dur = sessionRunStatLabel(r.duration_ms || 0);
  const sub = [];
  if (typeof r.first_byte_ms === 'number' && r.first_byte_ms > 0) {
    sub.push('<span title="首字节延迟">首字节 ' + esc(sessionRunStatLabel(r.first_byte_ms)) + '</span>');
  }
  if (r.cost_usd) {
    sub.push('<span title="本次成本估算">' + esc(formatCostUSD(r.cost_usd)) + '</span>');
  }
  const subRow = sub.length
    ? '<div class="srr-sub">' + sub.join('<span class="srr-sep">·</span>') + '</div>'
    : '';
  return '<div class="srr">' +
      '<div class="srr-main">' +
        '<span class="srr-dot ' + meta.dot + '" aria-hidden="true"></span>' +
        '<span class="srr-state">' + esc(meta.label) + '</span>' +
        '<span class="srr-time"' + (started ? ' title="' + escAttr(started) + '"' : '') + '>' + esc(startedShort) + '</span>' +
        '<span class="srr-dur">' + esc(dur) + '</span>' +
      '</div>' +
      subRow +
    '</div>';
}

// ---- The phone's header: back with 等你 N, and the state line ----

// waitN is what waits on you (inbox:count's badge, the number 会话's list and
// the Planner tab show), kept for the header's next repaint.
let waitN = 0;
const waitText = () => (waitN > 99 ? '99+' : String(waitN));
const backLabel = () => '返回会话列表' + (waitN ? '，等你处理 ' + waitN + ' 条' : '');

// headerBackHtml is the ← of a session's header or a preview's.
export function headerBackHtml() {
  return '<button type="button" class="btn-mobile-back" data-action="mobile-back" title="返回会话列表" aria-label="' + escAttr(backLabel()) + '">' +
    PHONE_ICONS.back + '<span class="hdr-wait" aria-hidden="true"' + (waitN ? '' : ' hidden') + '>' + waitText() + '</span></button>';
}

nzBus.addEventListener('inbox:count', (e) => {
  waitN = e.detail.badge;
  const back = document.querySelector('#main > .main-header .btn-mobile-back');
  if (!back) return;
  back.setAttribute('aria-label', backLabel());
  const n = back.querySelector('.hdr-wait');
  n.textContent = waitText();
  n.hidden = !waitN;
});

// headerStatusHtml is the open session's state in a word: the state applied
// to the main pane (the stop button's) before the list's, which an
// optimistic send runs ahead of.
export function headerStatusHtml() {
  const key = sid(selection.key, selection.node);
  const row = sessionList.sessionsData[key] || { state: 'new' };
  const applied = selection.lastAppliedMainState;
  const dot = sessionDot(applied && applied.key === key && applied.state ? Object.assign({}, row, { state: applied.state }) : row);
  return '<span class="sc-dot ' + dot.cls + '" aria-hidden="true"></span>' + esc(dot.title.split('：')[0]);
}

export function paintHeaderStatus() {
  const el = document.getElementById('header-status');
  if (!el) return;
  const html = headerStatusHtml();
  if (el.innerHTML !== html) el.innerHTML = html;
}

// setHeaderRunStats writes (or clears) the header's run-stats node, which
// renderMainShell builds empty; absence is a no-op.
function setHeaderRunStats(html) {
  const el = document.getElementById('header-runstats');
  if (el) el.innerHTML = html || '';
}

// renderSessionRunsPanel fills the run-history panel and the header stats,
// which end with the /api/cost/budget answer for the session's key.
function renderSessionRunsPanel(data, budget) {
  const panel = document.getElementById('session-runs-panel');
  if (!panel) return;
  const runs = (data && Array.isArray(data.runs)) ? data.runs : [];
  // Stats are surfaced in the header; the panel keeps only the per-run detail
  // rows behind a collapsed disclosure.
  const stats = runs.length ? sessionRunsStatsHtml(data.stats) : '';
  setHeaderRunStats([stats, costBudgetChipHtml(budget, 'srp-stat')].filter(Boolean).join('<span class="srp-stat-sep">·</span>'));
  if (!runs.length) {
    // Hidden entirely when there's no history (mirrors cron :empty behaviour).
    panel.hidden = true;
    panel.innerHTML = '';
    return;
  }
  panel.hidden = false;
  const rowsHtml = runs.map(sessionRunRowHtml).join('');
  // Collapsed by default everywhere: the run-history timeline grows without
  // bound as more runs accumulate, so leaving it open would steadily push the
  // conversation + composer down. The user's manual expand/collapse is honoured
  // afterwards via data-user-toggled.
  if (!panel.hasAttribute('data-user-toggled')) {
    panel.open = false;
  }
  panel.innerHTML =
    '<summary class="srp-summary">' +
      '<span class="srp-title">运行记录</span>' +
    '</summary>' +
    '<div class="srp-body">' +
      (rowsHtml ? '<div class="srp-rows">' + rowsHtml + '</div>'
                : '<div class="srp-empty">本会话暂无运行记录</div>') +
    '</div>';
}

// Remember the user's manual expand/collapse so a later refresh doesn't fight
// their choice (one listener, delegated on the panel).
document.addEventListener('toggle', function (e) {
  const panel = e.target;
  if (panel && panel.id === 'session-runs-panel') {
    panel.setAttribute('data-user-toggled', '1');
  }
}, true);

async function fetchSessionRuns(key, node) {
  const panel = document.getElementById('session-runs-panel');
  if (!panel) return;
  // Run history is a local-node concern; remote-node sessions skip it for now.
  // Clear the header stats too so a remote session doesn't inherit the
  // previously-selected local session's "N 轮" overview.
  if (node && node !== 'local') { panel.hidden = true; setHeaderRunStats(''); return; }
  try {
    const [resp, budget] = await Promise.all([fetch(NZ_CONTRACT.API.sessions_runs + '?key=' + encodeURIComponent(key)),
      fetchCostBudget('session_key=' + encodeURIComponent(key))]);
    // Stale-check the error branch too: the header we would clear belongs to
    // whichever session is selected NOW, not the one this fetch was for.
    if (!resp.ok) { if (selection.key !== key) return; panel.hidden = true; setHeaderRunStats(''); return; }
    const data = await resp.json();
    // Guard against a stale response landing after the user switched sessions.
    if (selection.key !== key) return;
    renderSessionRunsPanel(data, budget);
  } catch (_) {
    if (selection.key !== key) return;
    panel.hidden = true;
    setHeaderRunStats('');
  }
}


// ---- Git branch / worktree chip ----
//
// Tells the operator which checkout the selected session is editing, so a
// conversation running in `.claude/worktrees/feat-x` is never mistaken for one
// on master. Best-effort in exactly the same way as the run-history block: a
// fetch failure, a non-repo workspace, or a remote-node session just leaves
// the chip empty and the conversation surface is never blocked on it.

// gitChipHtml renders the chip for a /api/sessions/git payload, or '' when
// there is nothing to show. Two shapes:
//   - worktree present → "⑂ <worktree> · <branch>" (the worktree name is the
//     stronger signal, so it leads)
//   - main tree        → "⑂ <branch>"
// A detached HEAD shows the abbreviated sha with a warning tint, because
// "which branch am I on" has no answer there and silently showing nothing
// would read as "not a repo".
function gitChipHtml(g) {
  if (!g || !g.is_repo) return '';
  const branch = g.detached
    ? (g.head_sha || '')
    : (g.branch || '');
  if (!branch && !g.worktree) return '';

  // Tooltip carries the full picture; the chip itself stays short so it can't
  // crowd out the model / run-stats cells on a narrow header.
  const tipParts = [];
  if (g.repo) tipParts.push('仓库: ' + g.repo);
  if (g.worktree) tipParts.push('worktree: ' + g.worktree);
  tipParts.push(g.detached ? '分离 HEAD: ' + branch : '分支: ' + branch);
  if (g.root) tipParts.push('根目录: ' + g.root);
  if (g.workspace && g.workspace !== g.root) tipParts.push('工作目录: ' + g.workspace);

  const cls = 'git-chip' +
    (g.worktree ? ' git-chip-worktree' : '') +
    (g.detached ? ' git-chip-detached' : '');
  const label = g.worktree
    ? esc(g.worktree) + '<span class="git-chip-sep">·</span>' + esc(branch)
    : esc(branch);
  return '<span class="' + cls + '" title="' + escAttr(tipParts.join('\n')) + '">' +
      '<span class="git-chip-icon" aria-hidden="true">⑂</span>' +
      '<span class="git-chip-text">' + label + '</span>' +
    '</span>';
}

// gitStateCache holds the last resolved payload per sid(key, node). The header
// is rebuilt from scratch by renderMainShell on every rename / re-select, which
// wipes the chip node; repainting from cache keeps the chip from flickering
// out and back on each rebuild, and avoids a redundant fetch per repaint.
const gitStateCache = {};

// setHeaderGitChip writes (or clears) the header chip node. The node is built
// empty by renderMainShell, so absence = no-op rather than throw (mirrors
// setHeaderRunStats).
function setHeaderGitChip(html) {
  const el = document.getElementById('header-git');
  if (el) el.innerHTML = html || '';
}

// EFFORT_LABELS maps the thinking-effort tiers to a Chinese gloss for the
// tooltip. The tag itself keeps the CLI's raw lowercase token so what the
// dashboard shows matches what `/effort`, the CLIs' `--effort` and their
// settings files use — translating the tier names would break that
// mapping for the operator. Unlisted tiers still render (see effortTagHtml).
const EFFORT_LABELS = {
  low: '低 — 最快、最省，质量最弱',
  medium: '中',
  high: '高',
  xhigh: '极高 — 更慢、更贵',
  max: '最高 — 最慢、最贵',
};

// sessionEffort is a session row's tier: the running process's, else the one
// picked for its next start.
function sessionEffort(s) {
  return (s && (s.effort || s.tuning_effort)) || '';
}

// canPickEffort: the selected session's tier can be switched here. s is its
// row, undefined before the server lists it. False until the backends
// manifest lands, whose arrival repaints the tag.
function canPickEffort(s) {
  if ((selection.node || 'local') !== 'local' || isDiscoveredKey(selection.key)) return false;
  return featureForBackend((s && s.backend) || pendingBackendID(selection.key, selection.node), 'effort_tier');
}

// effortTagHtml renders the thinking-effort tier as a bare
// inline tag. Visually it joins the .model-label / .detail-turn-timer family
// (no border, no fill): the header's .detail row already carries two bordered
// chips (.sc-origin, .git-chip) and a third would outweigh the primary
// cli/model label.
//
// An unrecognised tier renders unstyled rather than being dropped — kiro owns
// this vocabulary, and silently hiding a tier naozhi hasn't heard of would
// misreport the session as having no effort at all (same reasoning as
// backendChipInfo's orphan-backend handling).
//
// s.effort can be a string the kiro process controls (_kiro.dev/metadata), so
// it is escaped on both the text and attribute paths.
//
// With no tier known (nothing sets one, or the process is gone) the tag reads
// 默认档位 where one can be picked: it is the only way to the picker.
function effortTagHtml(effort, canPick) {
  const raw = effort || '';
  if (!raw) {
    return canPick ? '<button type="button" class="effort-tag" title="未指定档位，由 CLI 与其配置决定 — 点击指定" data-action="tuning-effort">默认档位</button>' : '';
  }
  const gloss = EFFORT_LABELS[raw];
  const tip = 'thinking effort: ' + raw + (gloss ? ' — ' + gloss : '');
  // Only the two top tiers get emphasis: they are the first thing to check
  // when a turn was unusually slow or expensive. Emphasis is weight + full
  // text colour, never a warning hue — a high tier is a deliberate setting,
  // not a fault.
  const hot = raw === 'max' || raw === 'xhigh';
  // aria-label rather than the bare title the neighbouring chips rely on: read
  // aloud, a lone "max" carries no meaning, and the leading "·" separator would
  // be announced as "middle dot". Labelling the button supplies the context and
  // suppresses the decorative punctuation in one go.
  return '<button type="button" class="effort-tag' + (hot ? ' effort-hot' : '') +
      '" title="' + escAttr(tip + ' — 点击切换档位') + '" aria-label="' + escAttr(tip) + '"' +
      ' data-action="tuning-effort">' +
      esc(raw) + '</button>';
}

// setHeaderEffortChip repaints the header effort tag for the selected session.
// Called from two places, for two different reasons:
//   - after a header rebuild emptied the mount, with no argument: it reads the
//     cached sessionList.sessionsData, which a short-circuited poll leaves
//     stale, so the next fetch must bring a body rather than a 304;
//   - fetchSessions, BEFORE its version short-circuit (a tier change does not
//     advance stats.version), with the fresh response rows.
// docs/rfc/kiro-effort-visibility.md §5.1
function setHeaderEffortChip(sessions) {
  if (!sessions) sessionList.lastETag = null;
  const el = document.getElementById('header-effort');
  if (!el) return;
  let html = '';
  if (selection.key) {
    const cached = sessionList.sessionsData[sid(selection.key, selection.node)];
    const node = selection.node || 'local';
    // A poll that no longer lists the session (deleted / filtered) drops its
    // tier rather than leaving the previous session's behind.
    const row = sessions ? sessions.find(s => s && s.key === selection.key && (s.node || 'local') === node) : cached;
    html = effortTagHtml(sessionEffort(row || (cached ? null : perSession.pendingTuning[selection.key])), canPickEffort(row));
  }
  if (el.innerHTML !== html) el.innerHTML = html;
}

// spawnDiagChipHtml renders the "配置未生效" warning chip for a session whose
// spawn gates dropped or ignored configured input (#2532: --effort stripped
// for months with only a log line as evidence). Empty when everything took
// effect; the tooltip lists each ineffective item.
function spawnDiagChipHtml(diags) {
  if (!diags || !diags.length) return '';
  const lines = diags.map(function (d) {
    return d.key + ' (' + d.action + ')' + (d.reason ? ': ' + d.reason : '');
  });
  const tip = '以下配置未生效：\n' + lines.join('\n');
  return '<span class="spawn-diag-tag" title="' + escAttr(tip) + '" aria-label="' + escAttr(tip) + '">' +
      '⚠ 配置未生效</span>';
}

// setHeaderSpawnDiagChip mirrors setHeaderEffortChip — same two call sites,
// same "before the stats.version short-circuit" constraint: spawn_diags is a
// runtime observation on each /api/sessions row and never advances
// stats.version, so the poll path must repaint it unconditionally.
function setHeaderSpawnDiagChip(sessions) {
  const el = document.getElementById('header-spawndiag');
  if (!el) return;
  let diags = null;
  if (selection.key) {
    if (sessions) {
      const node = selection.node || 'local';
      const row = sessions.find(s => s && s.key === selection.key && (s.node || 'local') === node);
      diags = row ? row.spawn_diags : null;
    } else {
      diags = (sessionList.sessionsData[sid(selection.key, selection.node)] || {}).spawn_diags;
    }
  }
  const html = spawnDiagChipHtml(diags);
  if (el.innerHTML !== html) el.innerHTML = html;
}

// overlayDriftChipHtml renders the "配置漂移" chip for a session whose live
// argv no longer matches what a fresh spawn under the current config would
// use. The remedy is restarting the session — nothing auto-restarts
// a live session over drift.
function overlayDriftChipHtml(drift) {
  if (!drift || !drift.length) return '';
  const lines = drift.map(function (d) {
    return d.field + ': ' + (d.stored || '(空)') + ' → ' + (d.current || '(空)');
  });
  const tip = '配置漂移，重启会话以应用新配置：\n' + lines.join('\n');
  return '<span class="overlay-drift-tag" title="' + escAttr(tip) + '" aria-label="' + escAttr(tip) + '">' +
      '⟳ 配置漂移</span>';
}

// setHeaderOverlayDriftChip mirrors setHeaderSpawnDiagChip — same two call
// sites, same before-version-gate constraint: overlay_drift is refreshed by
// the 30s reconcile and never advances stats.version.
function setHeaderOverlayDriftChip(sessions) {
  const el = document.getElementById('header-overlaydrift');
  if (!el) return;
  let drift = null;
  if (selection.key) {
    if (sessions) {
      const node = selection.node || 'local';
      const row = sessions.find(s => s && s.key === selection.key && (s.node || 'local') === node);
      drift = row ? row.overlay_drift : null;
    } else {
      drift = (sessionList.sessionsData[sid(selection.key, selection.node)] || {}).overlay_drift;
    }
  }
  const html = overlayDriftChipHtml(drift);
  if (el.innerHTML !== html) el.innerHTML = html;
}

// ---- Code-change (PR) chip ----
//
// The pull/merge requests the session published or touched (code_changes,
// newest last, from the CLI's code_change_published frames). The CLI scrapes
// them from command output, so they are plain links: built with DOM APIs and
// shown only for an http(s) URL, never fetched from.
const PR_ACTION_LABELS = {
  created: '已创建', edited: '已编辑', merged: '已合并', commented: '已评论',
  closed: '已关闭', reopened: '已重开', ready: '待审', draft: '草稿',
  'auto-merge-enabled': '自动合并', 'auto-merge-disabled': '取消自动合并',
  pushed: '已推送', 'checked-out': '已检出', started: '进行中',
};
const PR_CHIP_LINKS = 3;

function prTitle(c) {
  const action = PR_ACTION_LABELS[c.action] || c.action;
  return [(c.repo || '') + '#' + c.identifier + (action ? ' · ' + action : ''),
    c.branch ? '分支: ' + c.branch : '', c.url].filter(Boolean).join('\n');
}

function prChipNode(changes) {
  const list = (Array.isArray(changes) ? changes : []).filter(c => c && /^https?:\/\//i.test(c.url || ''));
  if (!list.length) return null;
  const chip = document.createElement('span');
  chip.className = 'pr-chip';
  chip.append(Object.assign(document.createElement('span'), { className: 'pr-chip-icon', textContent: 'PR' }));
  const shown = list.slice(-PR_CHIP_LINKS).reverse();
  shown.forEach((c, i) => {
    const a = Object.assign(document.createElement('a'), {
      className: 'pr-chip-link pr-action-' + (c.action || 'none'), href: c.url, target: '_blank',
      rel: 'noopener noreferrer', textContent: '#' + (c.identifier || '?'), title: prTitle(c),
    });
    chip.append(a);
    // The newest PR carries its state in the text; older ones in the tooltip.
    if (i === 0 && PR_ACTION_LABELS[c.action]) {
      chip.append(Object.assign(document.createElement('span'), { className: 'pr-chip-action', textContent: PR_ACTION_LABELS[c.action] }));
    }
  });
  const rest = list.slice(0, -PR_CHIP_LINKS);
  if (rest.length) {
    chip.append(Object.assign(document.createElement('span'), {
      className: 'pr-chip-more', textContent: '+' + rest.length, title: rest.reverse().map(prTitle).join('\n\n'),
    }));
  }
  return chip;
}

// setHeaderPRChip mirrors setHeaderOverlayDriftChip — same two call sites,
// same before-version-gate constraint: a PR reported mid-turn bumps the
// session list without advancing stats.version.
function setHeaderPRChip(sessions) {
  const el = document.getElementById('header-pr');
  if (!el) return;
  let changes = null;
  if (selection.key) {
    const node = selection.node || 'local';
    const row = sessions
      ? sessions.find(s => s && s.key === selection.key && (s.node || 'local') === node)
      : sessionList.sessionsData[sid(selection.key, selection.node)];
    changes = row ? row.code_changes : null;
  }
  const sig = JSON.stringify(changes || []);
  if (el.dataset.sig === sig) return;
  el.dataset.sig = sig;
  const node = prChipNode(changes);
  el.replaceChildren(...(node ? [node] : []));
}


export {
  fetchSessionRuns,
  gitChipHtml,
  gitStateCache,
  renderSessionRunsPanel,
  sessionEffort,
  setHeaderEffortChip,
  setHeaderGitChip,
  setHeaderOverlayDriftChip,
  setHeaderPRChip,
  setHeaderRunStats,
  setHeaderSpawnDiagChip,
};

