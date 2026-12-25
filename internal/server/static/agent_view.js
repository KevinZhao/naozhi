// agent_view.js — RFC v4 agent-team-ui frontend module.
//
// Phase 2.5: moved the 5 banner helpers out of dashboard.js.
// Phase 3: click-to-drill-in + WS agent_subscribe + tool_result folding +
//          auto-collapse + breadcrumb + HTTP poll fallback.
//
// ES module (RFC docs/rfc/dashboard-es-modules.md, D3 PR-B). Loaded AFTER
// dashboard.js via tag ordering (dashboard.html — order frozen). Utilities
// come in via import; shared state comes in via the state.js objects, read
// at the call site. Never snapshot a state field at top level — the owners
// reassign the primitives.
import { NZ_CONTRACT } from './contract.js';
import { perSession, selection, sessionList, transcript } from './state.js';
import { esc, escAttr, showToast, nzBus, nzViews } from './nz_util.js';
import { fetchEvents } from './event_stream.js';
import { eventHtml, renderEventsWithDividers } from './event_render.js';
import { wsm } from './ws_manager.js';
import { refreshBanner, saveScrollPos, turnState } from './running_banner.js';
import { sid } from './session_ident.js';

(function () {
  'use strict';

  // ─── Phase 2.5 banner helpers ─────────────────────────────────────────

  function fmtDuration(ms) {
    if (ms < 1000) return ms + 'ms';
    var s = ms / 1000;
    return s < 60 ? s.toFixed(1) + 's' : Math.floor(s / 60) + 'm' + Math.floor(s % 60) + 's';
  }

  function renderAgentRows() {
    var agents = turnState.agents;
    if (agents.length === 0) return '';

    // Separate solo subagents from team members.
    var solos = [];
    var teams = {}; // teamName -> [agent, ...]
    for (var i = 0; i < agents.length; i++) {
      var a = agents[i];
      if (a.teamName) {
        if (!teams[a.teamName]) teams[a.teamName] = [];
        teams[a.teamName].push(a);
      } else {
        solos.push(a);
      }
    }

    var html = '';
    // Solo subagents.
    for (var j = 0; j < solos.length; j++) {
      html += agentRowHtml(solos[j]);
    }
    // Team groups.
    var teamNames = Object.keys(teams);
    for (var k = 0; k < teamNames.length; k++) {
      var tn = teamNames[k];
      var members = teams[tn];
      html += '<div class="rb-team-header"><span class="team-icon">◆</span>' +
        esc(tn) + '<span class="team-count">' + members.length + ' agents</span></div>';
      for (var m = 0; m < members.length; m++) {
        html += agentRowHtml(members[m]);
      }
    }
    return html;
  }

  function agentRowHtml(a) {
    var isDone = a.status === 'completed' || a.status === 'error';
    var cls = 'rb-agent-row' + (isDone ? ' done' : '');
    // Phase 3: mark the currently-selected agent row when we have an active
    // drill-in view so the banner highlights which internal stream the main
    // event area is showing.
    if (state.activeTaskID && a.taskId && a.taskId === state.activeTaskID) {
      cls += ' active';
    }
    var label = a.name || a.description || 'agent';
    // Phase 3: clickable when we have a task_id. Pre-task_start agents
    // ("spawned" status without TaskID) have no internal view yet, so skip
    // the data-task to avoid a dead tap. No inline handler: the delegated
    // click listener below reads the task id from the attribute.
    var clickable = !!a.taskId;
    var parts = '<div class="' + cls + '" data-task="' + escAttr(a.taskId || '') + '"' +
      (clickable ? ' role="button" tabindex="0"' : '') + '>';
    parts += '<span class="sa-dot"></span>';
    if (a.background) parts += '<span class="sa-bg">[bg]</span>';
    parts += '<span class="sa-name">' + esc(label) + '</span>';
    // Detail: lastTool or description.
    var detail = '';
    if (a.lastTool) detail = a.lastTool;
    else if (a.description && a.name) detail = a.description;
    if (detail) parts += '<span class="sa-detail">· ' + esc(detail) + '</span>';
    // Stats.
    var stat = '';
    if (a.toolUses > 0) stat += a.toolUses + ' calls';
    if (a.durationMs > 0) stat += (stat ? ' · ' : '') + fmtDuration(a.durationMs);
    if (isDone) stat += (stat ? ' · ' : '') + '✓';
    if (stat) parts += '<span class="sa-stat">· ' + stat + '</span>';
    parts += '</div>';
    return parts;
  }

  // settledMs: a settled row's task_done duration, which stands over a tailer's (as in the server's enrich, #3646).
  function settledMs(a) { return a.status && a.status !== 'spawned' && a.status !== 'running' ? a.durationMs || 0 : 0; }

  function findAgentByToolUseId(tuid) {
    for (var i = 0; i < turnState.agents.length; i++) {
      if (turnState.agents[i].toolUseId === tuid) return turnState.agents[i];
    }
    return null;
  }

  function findAgentByTaskId(tid) {
    for (var i = 0; i < turnState.agents.length; i++) {
      if (turnState.agents[i].taskId === tid) return turnState.agents[i];
    }
    return null;
  }

  function initAgentsFromSession() {
    var sd = sessionList.sessionsData[sid(selection.key, selection.node || 'local')];
    if (sd && sd.subagents && sd.subagents.length > 0) {
      turnState.agents = sd.subagents.map(function (sa) {
        return {
          toolUseId: '', taskId: '', name: sa.name, teamName: '',
          description: sa.activity || '', background: !!sa.background,
          lastTool: '', toolUses: 0, totalTokens: 0, durationMs: 0, status: 'running'
        };
      });
    }
  }

  // ─── Phase 3: drill-in state ──────────────────────────────────────────
  //
  // `state` is the agent-view specific state kept independent of turnState
  // so turn-boundary resets (result / user events) don't nuke an open
  // drill-in view. The activeTaskID persists across turns until the user
  // Esc's back or switches sessions.

  var state = {
    activeKey: '',     // session key the active view belongs to
    activeTaskID: '',  // empty = parent view
    activeAgentName: '',
    activeTeamName: '',
    activeStatus: '',  // mirrors the tailer status for the breadcrumb stat
    fixedDur: '',      // a settled agent's own run time, formatted; beats the tailer's (#3646)
    switchSeq: 0,      // monotonic — lets async Resolve polls abandon stale switches
    retries: 0,        // 202 retry counter (bounded, §3.6.4)
    pollTimer: null,   // HTTP fallback interval ID
    pollCursor: null,  // replay dedup state (dedupAgentPollBatch); null = nothing rendered
  };

  var MAX_SWITCH_RETRIES = 20; // §R14: 5 s retry ceiling
  // the "no internal record" toast was copied verbatim at 3 call sites
  // (HTTP 202 ceiling / HTTP 404 / WS subscribe rejected). Single source of
  // truth so the wording can't drift between paths.
  var TOAST_NO_RECORD = '该 agent 暂无内部记录';
  // §#398-sibling: the agent drill-in panel renders ALL internal events
  // (tool_use / task_*), so its DOM grows even faster than the
  // main panel. Neither renderAgentEvents (reset render) nor appendAgentEvent
  // (WS live push + HTTP-poll fallback) bounded the node count, so a long
  // agent task could OOM the tab while drilled in. Cap higher than the
  // main panel (600) because internal events are denser. We do NOT reuse
  // event_stream.js trimEventsScroll: it mutates main-panel pagination state
  // (oldestFetchedEventTime) and mounts a "load earlier" button that the agent
  // panel has no backing fetch for. This is an agent-local top-trim, mirroring
  // the cron-live appendEventsToContainer cap.
  var MAX_AGENT_DOM_EVENTS = 800;
  function trimAgentEventsScroll(el) {
    if (!el) return;
    var bubbles = el.querySelectorAll(':scope > .event').length;
    if (bubbles <= MAX_AGENT_DOM_EVENTS) return;
    var node = el.firstChild;
    while (node && bubbles > MAX_AGENT_DOM_EVENTS) {
      var next = node.nextSibling;
      if (node.nodeType === 1 && node.classList && node.classList.contains('event')) bubbles--;
      el.removeChild(node);
      node = next;
    }
  }

  // switchTo(taskID, opts) — drill into a specific agent's internal transcript.
  // Called by:
  //   - banner row onclick (AgentView.switchTo)
  //   - a workflow panel row, with opts {label, crumb, duration}: its agent
  //     is not in turnState.agents, so the breadcrumb comes from the caller
  //   - WS agent_subscribe_rejected{reason:"capacity"} fallback path
  //   - Esc (via switchTo(null))
  // Every change of the drilled agent is announced on nzBus as 'agent:view'.
  function switchTo(taskID, opts) {
    var seq = ++state.switchSeq;
    // Unsubscribe the agent left, or its tailer keeps streaming here and holds
    // a Hub-wide slot until it ends. On the way in, snapshot the parent
    // pane: the way back and a switch away restore it, not the agent's.
    if (state.activeTaskID && state.activeTaskID !== (taskID || '')) unsubscribeCurrent();
    if (!state.activeTaskID && taskID) saveScrollPos(selection.key, selection.node);
    // Each drill-in gets the whole 202 budget; seq retires the old loop.
    state.retries = 0;
    state.activeKey = selection.key || '';
    state.activeTaskID = taskID || '';
    state.fixedDur = (opts && opts.duration) || '';
    announceView();
    // Opening a drill-in cancels any auto-collapse-in-progress on the banner
    // so the user's explicit click isn't immediately undone.
    if (turnState.collapsedByAuto !== undefined) {
      turnState.collapsedByAuto = false;
    }
    stopHttpPoll();
    state.pollCursor = null;
    refreshBanner();

    var el = document.getElementById('events-scroll');
    if (!el) return;

    if (!taskID) {
      hideBreadcrumb();
      // Back to parent view: re-render the ring-buffered parent events.
      el.innerHTML = '';
      transcript.lastEventTime = 0;
      fetchEvents(true);
      return;
    }

    // Found the row? Populate the breadcrumb with the best info we have.
    var row = findAgentByTaskId(taskID);
    if (opts) {
      state.activeAgentName = opts.label || '';
      state.activeTeamName = opts.crumb || '';
      state.activeStatus = '';
    } else if (row) {
      state.activeAgentName = row.name || '';
      state.activeTeamName = row.teamName || '';
      state.activeStatus = row.status || '';
      if (settledMs(row) > 0) state.fixedDur = fmtDuration(row.durationMs);
    }
    showBreadcrumb();
    el.innerHTML = '<div class="empty-state loading-indicator">加载中…</div>';

    // Fetch the initial event slice via HTTP; WS subscribe runs in parallel
    // and catches up afterwards. The HTTP path handles 202/404/tombstone.
    var dispatchKey = selection.key;
    var node = selection.node || 'local';
    fetchAgentEventsInitial(taskID, dispatchKey, node, seq);
  }

  function fetchAgentEventsInitial(taskID, dispatchKey, node, seq) {
    var qs = '?key=' + encodeURIComponent(dispatchKey) +
      '&node=' + encodeURIComponent(node) +
      '&task_id=' + encodeURIComponent(taskID) +
      '&limit=200';
    fetch(NZ_CONTRACT.API.sessions_agent_events + qs, { credentials: 'same-origin' })
      .then(function (r) {
        // Stale switch? Drop.
        if (seq !== state.switchSeq || selection.key !== dispatchKey) return;
        if (r.status === 202) {
          state.retries++;
          if (state.retries >= MAX_SWITCH_RETRIES) {
            showToast(TOAST_NO_RECORD, 'warning');
            switchTo(null);
            return;
          }
          // Tell the user we're polling so 5s of "正在加载…" doesn't feel
          // like the UI hung. Without this feedback, historical agent rows
          // (from sessions that predate the linker fix) look identical to
          // a truly loading view for the full retry window.
          if (state.retries >= 4) {
            var elLoad = document.getElementById('events-scroll');
            if (elLoad) {
              var loadDiv = elLoad.querySelector('.loading-indicator');
              if (loadDiv) {
                loadDiv.textContent = '等待 agent 内部事件… (' +
                  state.retries + '/' + MAX_SWITCH_RETRIES + ')';
              }
            }
          }
          setTimeout(function () {
            if (seq !== state.switchSeq) return;
            fetchAgentEventsInitial(taskID, dispatchKey, node, seq);
          }, 250);
          return;
        }
        if (r.status === 404) {
          showToast(TOAST_NO_RECORD, 'warning');
          switchTo(null);
          return;
        }
        if (!r.ok) {
          showToast('加载失败 (' + r.status + ')', 'error');
          switchTo(null);
          return;
        }
        return r.json();
      })
      .then(function (events) {
        if (!events || seq !== state.switchSeq) return;
        renderAgentEvents(events, /*reset=*/ true);
        // Seed the dedup cursor from what is on screen: neither the WS
        // tailer's replay nor a fallback poll tick may render it again.
        state.pollCursor = dedupAgentPollBatch(events, null).cursor;
        subscribeCurrent(taskID);
      })
      .catch(function (err) {
        if (seq !== state.switchSeq) return;
        console.warn('agent_events fetch failed', err);
        switchTo(null);
      });
  }

  function renderAgentEvents(events, reset) {
    var el = document.getElementById('events-scroll');
    if (!el) return;
    if (reset) el.innerHTML = '';
    if (!events || events.length === 0) {
      if (reset && el.innerHTML === '') {
        el.innerHTML = '<div class="empty-state">该 agent 暂无内部事件</div>';
      }
      return;
    }
    // Delegate to event_render.js's shared renderer so the sub-agent panel
    // and parent view stay visually identical (markdown, tool_result folding,
    // image thumbnails, time dividers). renderEventsWithDividers /
    // eventHtml are imported from event_render.js; fall back to a plain-text
    // stub only if both are somehow missing (unexpected — the static import
    // fails the module load first).
    // includeInternal=true keeps tool_use / task_* bubbles that
    // the parent view hides — for a sub-agent panel those ARE the content.
    var renderOpts = { includeInternal: true };
    var renderAll = renderEventsWithDividers;
    var renderOne = eventHtml;
    if (renderAll) {
      el.insertAdjacentHTML('beforeend', renderAll(events, 0, renderOpts));
    } else if (renderOne) {
      for (var i = 0; i < events.length; i++) {
        var html = renderOne(events[i], renderOpts);
        if (html) el.insertAdjacentHTML('beforeend', html);
      }
    } else {
      for (var j = 0; j < events.length; j++) {
        var ev = events[j];
        if (!ev) continue;
        var div = document.createElement('div');
        div.className = 'event event-' + (ev.type || 'unknown');
        div.textContent = '[' + (ev.type || '?') + '] ' + (ev.summary || '');
        el.appendChild(div);
      }
    }
    // Bound the live DOM before reading scroll geometry so a long agent task
    // can't grow #events-scroll without limit and OOM the tab (#398-sibling).
    trimAgentEventsScroll(el);
    // Track scroll position for perSession.scrollPos restore on next switch.
    var k = sid(selection.key, selection.node || 'local') + '|' + state.activeTaskID;
    var pos = perSession.scrollPos[k];
    if (pos && typeof pos.scrollTop === 'number') {
      el.scrollTop = pos.scrollTop;
    } else {
      el.scrollTop = 0;
    }
  }

  function appendAgentEvent(ev) {
    var el = document.getElementById('events-scroll');
    if (!el || !ev) return;
    var renderOne = eventHtml;
    if (renderOne) {
      var html = renderOne(ev, { includeInternal: true });
      if (!html) return;
      el.insertAdjacentHTML('beforeend', html);
    } else {
      var div = document.createElement('div');
      div.className = 'event event-' + (ev.type || 'unknown');
      div.textContent = '[' + (ev.type || '?') + '] ' + (ev.summary || '');
      el.appendChild(div);
    }
    // Sample nearBottom BEFORE trimming: removing top nodes shrinks
    // scrollHeight and would otherwise skew the stick-to-bottom decision.
    var nearBottom = (el.scrollHeight - el.scrollTop - el.clientHeight) < 80;
    trimAgentEventsScroll(el);
    if (nearBottom) el.scrollTop = el.scrollHeight;
  }

  // ─── WS subscribe / unsubscribe ────────────────────────────────────

  function subscribeCurrent(taskID) {
    if (!taskID) return;
    var msg = {
      type: NZ_CONTRACT.WS.agent_subscribe,
      key: selection.key,
      node: selection.node || 'local',
      task_id: taskID,
    };
    wsm.send(msg);
  }

  function unsubscribeCurrent() {
    var taskID = state.activeTaskID;
    if (!taskID) return;
    var msg = {
      type: NZ_CONTRACT.WS.agent_unsubscribe,
      key: state.activeKey || selection.key,
      node: selection.node || 'local',
      task_id: taskID,
    };
    wsm.send(msg);
  }

  // ─── Breadcrumb ────────────────────────────────────────────────────

  function ensureBreadcrumbEl() {
    var el = document.getElementById('agent-breadcrumb');
    if (el) return el;
    var host = document.getElementById('running-banner');
    if (!host) return null;
    el = document.createElement('div');
    el.className = 'agent-breadcrumb';
    el.id = 'agent-breadcrumb';
    el.style.display = 'none';
    // R247-SEC-4: built via DOM API so we don't open another inline-onclick
    // sink even with a hard-coded `null` argument (the lint/test that bans
    // the JS-string-in-attr pattern would otherwise need a hand-tuned
    // exception). The semantics are identical to the previous innerHTML.
    var btn = document.createElement('button');
    btn.className = 'bc-back';
    btn.type = 'button';
    btn.setAttribute('aria-label', '返回父会话');
    btn.textContent = '← 返回父会话';
    btn.addEventListener('click', function () { switchTo(null); });
    el.appendChild(btn);
    var tag = document.createElement('span');
    tag.className = 'bc-tag';
    tag.textContent = 'agent';
    el.appendChild(tag);
    var nm = document.createElement('span');
    nm.className = 'bc-name';
    nm.id = 'bc-agent-name';
    el.appendChild(nm);
    var tm = document.createElement('span');
    tm.className = 'bc-team';
    tm.id = 'bc-agent-team';
    el.appendChild(tm);
    var st = document.createElement('span');
    st.className = 'bc-stat';
    st.id = 'bc-agent-stat';
    el.appendChild(st);
    // Insert at the top of the events scroll container so it sits just
    // above the agent events, matching the RFC §3.6.5 mockup.
    var scroll = document.getElementById('events-scroll');
    if (scroll && scroll.parentNode) {
      scroll.parentNode.insertBefore(el, scroll);
    } else {
      host.appendChild(el);
    }
    return el;
  }

  // statusText words a sub-agent's status for the breadcrumb.
  var STATUS_TEXT = { spawned: '启动中', running: '运行中', completed: '完成', error: '出错', failed: '失败', stopped: '已停止', killed: '已停止' };
  function statusText(s) { return STATUS_TEXT[s] || s || ''; }

  function showBreadcrumb() {
    var el = ensureBreadcrumbEl();
    if (!el) return;
    el.style.display = '';
    var nm = document.getElementById('bc-agent-name');
    var tm = document.getElementById('bc-agent-team');
    var st = document.getElementById('bc-agent-stat');
    if (nm) nm.textContent = state.activeAgentName || '';
    if (tm) tm.textContent = state.activeTeamName || '';
    if (st) st.textContent = statusText(state.activeStatus) || state.fixedDur;
  }

  function hideBreadcrumb() {
    var el = document.getElementById('agent-breadcrumb');
    if (el) el.style.display = 'none';
  }

  function refreshBreadcrumbStat(patch) {
    if (!state.activeTaskID) return;
    var st = document.getElementById('bc-agent-stat');
    if (!st) return;
    var pieces = [];
    if (patch && patch.tool_uses > 0) pieces.push(patch.tool_uses + ' calls');
    var dur = state.fixedDur || (patch && patch.duration_ms > 0 ? fmtDuration(patch.duration_ms) : '');
    if (dur) pieces.push(dur);
    if (pieces.length > 0) st.textContent = pieces.join(' · ');
  }

  // ─── WS message dispatch entrypoints ───────────────────────────────
  // Registered with wsm.on (below, before the exports) for the four
  // "agent_*" frame types, so agent-view frames never touch the
  // dashboard.js receive table.

  // A tailer replays its buffer from the transcript's start, so events the
  // HTTP page already showed are dropped against the same watermark the
  // HTTP poll keeps.
  function onAgentEvent(msg) {
    if (!msg || !msg.event) return;
    if (msg.task_id !== state.activeTaskID) return;
    var batch = dedupAgentPollBatch([msg.event], state.pollCursor);
    state.pollCursor = batch.cursor;
    if (batch.events.length) appendAgentEvent(batch.events[0]);
  }

  function onAgentMeta(msg) {
    if (!msg || !msg.task_id) return;
    // Apply meta to the banner row so stat line stays fresh.
    var row = findAgentByTaskId(msg.task_id);
    if (row && msg.meta) {
      if (msg.meta.last_tool) row.lastTool = msg.meta.last_tool;
      if (msg.meta.tool_uses > 0) row.toolUses = msg.meta.tool_uses;
      if (msg.meta.duration_ms > 0 && !settledMs(row)) row.durationMs = msg.meta.duration_ms;
      refreshBanner();
    }
    if (msg.task_id === state.activeTaskID) {
      refreshBreadcrumbStat(msg.meta);
    }
  }

  function onAgentDone(msg) {
    if (!msg || !msg.task_id) return;
    var row = findAgentByTaskId(msg.task_id);
    if (row) {
      row.status = msg.status || 'completed';
      refreshBanner();
    }
    if (msg.task_id === state.activeTaskID) {
      state.activeStatus = msg.status || 'completed';
      var st = document.getElementById('bc-agent-stat');
      if (st) {
        var cur = st.textContent || '';
        st.textContent = cur ? cur + ' · ' + statusText(msg.status || 'completed')
          : statusText(msg.status || 'completed');
      }
    }
  }

  function onAgentSubscribeRejected(msg) {
    if (!msg) return;
    if (msg.task_id !== state.activeTaskID) return;
    switch (msg.reason) {
      case 'capacity':
        showToast('服务器繁忙，改用 HTTP 轮询 (3 秒/次)', 'info');
        startHttpPoll(msg.task_id);
        break;
      case 'remote_not_supported':
        showToast('跨节点 agent 视图暂不支持', 'warning');
        switchTo(null);
        break;
      case 'session_not_found':
        showToast('会话已关闭', 'warning');
        switchTo(null);
        break;
      case 'tombstone':
      case 'no_linker':
      case 'closed':
        showToast(TOAST_NO_RECORD, 'warning');
        switchTo(null);
        break;
      case 'pending':
        // The transcript went away between the HTTP page and the subscribe
        // (the HTTP 200 already showed it): follow it by HTTP poll.
        startHttpPoll(msg.task_id);
        break;
      default:
        showToast('agent 订阅被拒绝 (' + msg.reason + ')', 'warning');
        switchTo(null);
    }
  }

  // ─── HTTP poll fallback (capacity rejected path) ───────────────────

  // @contract-begin dedupAgentPollBatch
  // agentEventKey identifies a transcript entry for replay dedup: the uuid
  // the server's transcript reader derives from the jsonl line, else (an
  // entry without one) the full content tuple.
  function agentEventKey(ev) {
    if (ev.uuid) return 'u\u0001' + ev.uuid;
    return [ev.time || 0, ev.type || '', ev.tool || '', ev.summary || '',
      ev.detail || ''].join('\u0001');
  }

  // dedupAgentPollBatch filters a batch (an HTTP page, one WS agent_event)
  // against cursor (null = nothing rendered yet; the result supersedes it and
  // reuses its untimed set): the newest real time shown (afterMS), the keys
  // shown at that ms (seenKeys) and those of every entry shown with no time
  // (untimed), which passes every time filter. The server re-admits the
  // watermark ms and the WS tailer replays from the start.
  function dedupAgentPollBatch(events, cursor) {
    var afterMS = cursor ? cursor.afterMS : 0;
    var prev = cursor ? cursor.seenKeys : [];
    var seen = {};
    for (var i = 0; i < prev.length; i++) seen[prev[i]] = true;
    var untimed = (cursor && cursor.untimed) || {};
    var out = [];
    var maxT = afterMS;
    for (var j = 0; j < events.length; j++) {
      var ev = events[j];
      if (!ev) continue;
      var t = typeof ev.time === 'number' ? ev.time : 0;
      if (!t) {
        var uk = agentEventKey(ev);
        if (!untimed[uk]) out.push(ev);
        untimed[uk] = true;
        continue;
      }
      // Strictly older than the watermark: already on screen (mirrors the
      // main transcript's appendEvents rule).
      if (t < afterMS) continue;
      if (t === afterMS && seen[agentEventKey(ev)]) continue;
      out.push(ev);
      if (t > maxT) maxT = t;
    }
    var keys = maxT === afterMS ? prev.slice() : [];
    for (var m = 0; m < out.length; m++) {
      var t2 = typeof out[m].time === 'number' ? out[m].time : 0;
      if (t2 && t2 === maxT) keys.push(agentEventKey(out[m]));
    }
    return { events: out, cursor: { afterMS: maxT, seenKeys: keys, untimed: untimed } };
  }
  // @contract-end dedupAgentPollBatch

  // The watermark is NOT reset here: it was seeded by fetchAgentEventsInitial
  // for this drill-in and cleared by switchTo for the next one.
  function startHttpPoll(taskID) {
    stopHttpPoll();
    state.pollTimer = setInterval(function () {
      if (taskID !== state.activeTaskID) {
        stopHttpPoll();
        return;
      }
      var qs = '?key=' + encodeURIComponent(selection.key) +
        '&node=' + encodeURIComponent(selection.node || 'local') +
        '&task_id=' + encodeURIComponent(taskID) +
        '&after=' + (state.pollCursor ? state.pollCursor.afterMS : 0) +
        '&limit=200';
      fetch(NZ_CONTRACT.API.sessions_agent_events + qs, { credentials: 'same-origin' })
        .then(function (r) {
          if (taskID !== state.activeTaskID) return;
          // 202 = tailer still spinning up; no body to parse, wait next tick.
          if (r.status === 202) return;
          if (!r.ok) return;
          return r.json();
        })
        .then(function (events) {
          if (!events || !events.length) return;
          var batch = dedupAgentPollBatch(events, state.pollCursor);
          for (var i = 0; i < batch.events.length; i++) {
            appendAgentEvent(batch.events[i]);
          }
          state.pollCursor = batch.cursor;
        })
        .catch(function () { /* swallow; will retry */ });
    }, 3000);
  }

  function stopHttpPoll() {
    if (state.pollTimer) {
      clearInterval(state.pollTimer);
      state.pollTimer = null;
    }
  }

  // ─── Delegated click — agent row drill-in ─────────────────────────
  //
  // R247-SEC-4: replaces the per-row inline onclick attribute that fed
  // taskId through HTML-attr escape into a JS-string sink. We delegate
  // a single click listener at document level and pull taskId from the
  // row's data-task attribute via dataset.task — the browser already
  // decoded the HTML-attr escape, so the value is a plain JS string and
  // never crosses a JS-parse boundary.
  document.addEventListener('click', function (e) {
    var t = e.target;
    if (!t || typeof t.closest !== 'function') return;
    var row = t.closest('.rb-agent-row[data-task]');
    if (!row) return;
    var taskID = row.dataset ? row.dataset.task : row.getAttribute('data-task');
    if (!taskID) return; // pre-task_start agents (no taskId yet) — dead tap.
    e.preventDefault();
    switchTo(taskID);
  });

  // A focused row (role=button) opens on Enter or Space, as a click does.
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Enter' && e.key !== ' ') return;
    var row = e.target;
    if (!row || typeof row.matches !== 'function' || !row.matches('.rb-agent-row[data-task]')) return;
    var taskID = row.dataset ? row.dataset.task : row.getAttribute('data-task');
    if (!taskID) return;
    e.preventDefault();
    switchTo(taskID);
  });

  // ─── Esc key — back to parent ──────────────────────────────────────

  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    if (!state.activeTaskID) return;
    // Don't hijack Esc if the user is focused in a text input (the
    // dashboard's interrupt shortcut owns Esc there).
    var t = e.target;
    if (t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' ||
      t.isContentEditable)) {
      return;
    }
    e.preventDefault();
    switchTo(null);
  });

  // ─── Session change hook ───────────────────────────────────────────
  // Picking a session, the current one included, closes the drill-in: the
  // now-inactive task's agent_event messages would leak into the new list, and
  // selectSession rebuilds #main (pane and breadcrumb) either way.
  function onSessionSwitch() {
    if (!state.activeTaskID) return;
    unsubscribeCurrent();
    stopHttpPoll();
    state.activeTaskID = '';
    state.activeKey = '';
    state.activeAgentName = '';
    state.activeTeamName = '';
    state.activeStatus = '';
    hideBreadcrumb();
    announceView();
  }

  function announceView() {
    nzBus.dispatchEvent(new CustomEvent('agent:view', { detail: { taskID: state.activeTaskID } }));
  }

  // A fresh socket carries no agent subscription either. The tailer replays
  // from the start, which pollCursor drops what is shown of; with none yet the
  // first page is still out and subscribes when it lands. An agent that is
  // over, or one followed by HTTP poll, needs none.
  wsm.onReady(function () {
    var over = state.activeStatus && state.activeStatus !== 'spawned' && state.activeStatus !== 'running';
    if (state.activeTaskID && state.pollCursor && !state.pollTimer && !over) subscribeCurrent(state.activeTaskID);
  });
  wsm.on(NZ_CONTRACT.WS.agent_event, (msg) => onAgentEvent(msg));
  wsm.on(NZ_CONTRACT.WS.agent_meta, (msg) => onAgentMeta(msg));
  wsm.on(NZ_CONTRACT.WS.agent_done, (msg) => onAgentDone(msg));
  wsm.on(NZ_CONTRACT.WS.agent_subscribe_rejected, (msg) => onAgentSubscribeRejected(msg));
  // ─── Exports ───────────────────────────────────────────────────────

  // nz.views.agent — the view's public surface. dashboard
  // reaches it at call time; it cannot import this module (that would
  // create an import cycle and invert execution order).
  nzViews.agent = {
    renderAgentRows: renderAgentRows,
    agentRowHtml: agentRowHtml,
    findByToolUseId: findAgentByToolUseId,
    findByTaskId: findAgentByTaskId,
    initFromSession: initAgentsFromSession,

    // Phase 3 API.
    switchTo: switchTo,
    onSessionSwitch: onSessionSwitch,
    activeTaskID: function () { return state.activeTaskID; },
  };
})();
