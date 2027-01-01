// meetings.js — meeting recording in the dashboard (docs/rfc/meeting-notes.md §6, §7, §7.1):
//   - one small recording chip following meeting_state frames: a dot and the time while a
//     meeting or a manual recording records (停止 / 暂停我的声音 behind it), 会议 offering 录音 /
//     不录 for a meeting nothing records (not every meeting is to be recorded), and the faint mic
//     that starts a manual recording;
//   - the meetings panel: the list, and one meeting's summary and transcript (a timestamp plays
//     that moment of its track), with the audio's 30-day keep / delete;
//   - the 设置 section: the two macOS grants and the button that brings up their prompts;
//   - a "会议纪要" row on top of the 成品库.
import { NZ_CONTRACT } from './contract.js';
import { wsm } from './ws_manager.js';
import { esc, fetchJSON, nzBus, showToast, trapFocus } from './nz_util.js';
import { renderMd } from './render_md.js';

const API = NZ_CONTRACT.API;
const $ = (id) => document.getElementById(id);

const mt = {
  status: null, // meeting.Status
  timer: 0,
  meetings: [],
  offered: '', // the detected meeting (its since) whose offer opened by itself
  viewSeq: 0, // the latest list or meeting asked for: an answer to an earlier one is not painted
  openId: '', // the meeting the panel is on; '' for the list
};

const STAGES = { transcribing: '转写中', diarizing: '区分说话人', summarizing: '写纪要' };
const STATES = { recording: '录音中', processing: '处理中', done: '已完成', failed: '失败' };
const AUTH = { authorized: '已授权', denied: '已拒绝', not_determined: '未授权', unknown: '未知' };

function clock(sec) {
  sec = Math.max(0, Math.round(sec));
  const h = Math.floor(sec / 3600), m = Math.floor(sec / 60) % 60, s = sec % 60;
  const p = (n) => String(n).padStart(2, '0');
  return (h ? h + ':' : '') + p(m) + ':' + p(s);
}

function meetingPath(id, rest) {
  return API.meetings_id.replace('{id}', encodeURIComponent(id)) + (rest || '');
}

// ─── the recording indicator ─────────────────────────────────────
//
// One small chip, the same for a meeting's recording and a manual one: a dot and the time, in
// the rail's foot on a desktop and the middle of the header on a phone. While anything records it never
// goes (a recording must always be visible), and it sits above every dialog and the lightbox;
// it opens to the title, 暂停我的声音 and 停止. Offered a detected meeting it shows 会议 and opens
// by itself once, to 录音 / 不录. Otherwise (desktop, granted) it is a faint mic that opens to
// 手动录音. macOS's own microphone indicator is the system's and shows besides.

function pill() {
  let el = $('rec-pill');
  if (el) return el;
  el = document.createElement('div');
  el.id = 'rec-pill';
  el.className = 'rec-pill';
  el.hidden = true;
  el.innerHTML = '<button type="button" class="rec-pill-btn" id="rec-pill-btn" aria-haspopup="dialog" aria-expanded="false" aria-controls="rec-pop">' +
    '<span class="rec-dot" aria-hidden="true"></span><span class="rec-mic" aria-hidden="true">' +
    '<svg viewBox="0 0 24 24" focusable="false"><rect x="9" y="3" width="6" height="11" rx="3"/><path d="M5 11a7 7 0 0 0 14 0"/><path d="M12 18v3"/></svg></span>' +
    '<span class="rec-time" id="rec-time"></span></button>' +
    '<div class="rec-pop" id="rec-pop" role="dialog" aria-label="录音" hidden>' +
    '<div class="rec-pop-head"><span class="rec-kind" id="rec-kind"></span><button type="button" class="rec-pop-x" id="rec-pop-x" aria-label="收起">×</button></div>' +
    '<button type="button" class="rec-pop-title" id="rec-open" title="打开会议纪要"></button>' +
    '<div class="rec-pop-acts" id="rec-acts-rec">' +
    '<button type="button" id="rec-mine" title="只停你这一路，对方照录；暂停期间你的声音不转写、不保存">暂停我的声音</button>' +
    '<button type="button" class="rec-pop-stop" id="rec-stop">停止</button></div>' +
    '<div class="rec-pop-acts" id="rec-acts-offer"><button type="button" class="rec-pop-go" id="rec-start">● 录音</button>' +
    '<button type="button" id="rec-dismiss">不录</button></div>' +
    '<div class="rec-pop-acts" id="rec-acts-idle"><button type="button" class="rec-pop-go" id="rec-manual">● 手动录音</button>' +
    '<button type="button" id="rec-list">会议纪要 ›</button></div>' +
    '<p class="rec-pop-hint" id="rec-hint"></p></div>';
  document.body.appendChild(el);
  el.querySelector('#rec-pill-btn').addEventListener('click', () => togglePop());
  el.querySelector('#rec-pop-x').addEventListener('click', () => togglePop(false));
  el.querySelector('#rec-stop').addEventListener('click', stopRecording);
  el.querySelector('#rec-mine').addEventListener('click', () => {
    const btn = el.querySelector('#rec-mine');
    post(API.meetings_pause_mine, '操作失败', btn, { paused: btn.dataset.paused !== '1' });
  });
  el.querySelector('#rec-start').addEventListener('click', () => post(API.meetings_start, '开始录音失败', el.querySelector('#rec-start')));
  el.querySelector('#rec-dismiss').addEventListener('click', () => post(API.meetings_dismiss, '操作失败', el.querySelector('#rec-dismiss')));
  el.querySelector('#rec-manual').addEventListener('click', () => startManual(el.querySelector('#rec-manual')));
  el.querySelector('#rec-list').addEventListener('click', () => { togglePop(false); openPanel(); });
  el.querySelector('#rec-open').addEventListener('click', () => { togglePop(false); openPanel(); });
  el.addEventListener('keydown', (e) => { if (e.key === 'Escape') togglePop(false); });
  document.addEventListener('click', (e) => { if (!el.contains(e.target)) togglePop(false); });
  return el;
}

function togglePop(open) {
  const el = $('rec-pill');
  if (!el) return;
  const pop = el.querySelector('#rec-pop');
  const want = open === undefined ? pop.hidden : open;
  pop.hidden = !want;
  el.querySelector('#rec-pill-btn').setAttribute('aria-expanded', want ? 'true' : 'false');
}

function ready(st) {
  const a = (st && st.auth) || {};
  return !!(st && st.available) && a.microphone === 'authorized' && a.audio_capture === 'authorized';
}

function paintPill() {
  const st = mt.status;
  const rec = st && st.recording;
  const det = !rec && st && st.detected;
  const el = pill();
  const state = rec ? 'rec' : det ? 'offer' : ready(st) ? 'idle' : '';
  const was = el.dataset.state || '';
  el.dataset.state = state;
  el.hidden = !state;
  el.classList.toggle('rec-manual', !!(rec && rec.manual));
  el.querySelector('#rec-acts-rec').hidden = state !== 'rec';
  el.querySelector('#rec-acts-offer').hidden = state !== 'offer';
  el.querySelector('#rec-acts-idle').hidden = state !== 'idle';
  const kind = el.querySelector('#rec-kind');
  const title = el.querySelector('#rec-open');
  const hint = el.querySelector('#rec-hint');
  const btn = el.querySelector('#rec-pill-btn');
  const time = el.querySelector('#rec-time');
  clearInterval(mt.timer);
  if (!state) { togglePop(false); return; }
  if (state !== was && state !== 'offer') togglePop(false);
  if (state === 'offer') {
    kind.textContent = '检测到会议';
    title.textContent = det.title ? '「' + det.title + '」' : det.app + ' 会议';
    hint.textContent = '点了才录；不录就不用管。告知参会者由你负责。';
    time.textContent = '会议';
    btn.title = '检测到会议，要录音吗？';
    btn.setAttribute('aria-label', btn.title);
    // Shown once for each meeting offered: it waits on the user's say.
    if (mt.offered !== det.since) { mt.offered = det.since; togglePop(true); }
    return;
  }
  if (state === 'idle') {
    kind.textContent = '录音';
    title.textContent = '没有在录音';
    hint.textContent = '手动录音录这台 Mac 的麦克风，以及当时在放声音的会议软件和浏览器，点「停止」才结束；录完照会议一样转写、写纪要、提取待办。';
    time.textContent = '录音';
    btn.title = '录音';
    btn.setAttribute('aria-label', '录音：手动开始录音或查看会议纪要');
    return;
  }
  kind.textContent = rec.manual ? '手动录音中' : (rec.app ? rec.app + ' 会议录音中' : '录音中');
  title.textContent = rec.title;
  hint.textContent = rec.manual ? '点「停止」才结束。' : '会议软件释放麦克风 2 分钟后自动结束。';
  const spans = rec.mine_paused || [];
  const paused = spans.length > 0 && !spans[spans.length - 1].end;
  const mine = el.querySelector('#rec-mine');
  mine.dataset.paused = paused ? '1' : '0';
  mine.textContent = paused ? '恢复我的声音' : '暂停我的声音';
  mine.classList.toggle('rec-mine-paused', paused);
  el.classList.toggle('rec-paused', paused);
  const t0 = Date.parse(rec.started);
  const tick = () => {
    const c = clock((Date.now() - t0) / 1000);
    time.textContent = c;
    const label = kind.textContent + ' ' + c + '，点开可停止';
    btn.title = label;
    btn.setAttribute('aria-label', label);
  };
  tick();
  mt.timer = setInterval(tick, 1000);
}

async function startManual(btn) {
  if (btn) btn.disabled = true;
  try {
    await fetchJSON(API.meetings_start, { method: 'POST', body: JSON.stringify({ manual: true }) });
    togglePop(false);
  } catch (e) {
    showToast('开始录音失败：' + e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function post(url, what, btn, body) {
  if (btn) btn.disabled = true;
  try {
    await fetchJSON(url, body ? { method: 'POST', body: JSON.stringify(body) } : { method: 'POST' });
  } catch (e) {
    showToast(what + '：' + e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function stopRecording() {
  const btn = $('rec-stop');
  if (btn) btn.disabled = true;
  try {
    await fetchJSON(API.meetings_stop, { method: 'POST' });
  } catch (e) {
    showToast('停止失败：' + e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function onState(st) {
  mt.status = st;
  paintPill();
  paintSettings();
  if ($('mtg-panel')) refreshList();
}

async function loadStatus() {
  try {
    const res = await fetchJSON(API.meetings);
    mt.meetings = res.meetings || [];
    onState(res.status || null);
  } catch (_) { /* not available: nothing to show */ }
}

wsm.on(NZ_CONTRACT.WS.meeting_state, (msg) => {
  if (msg.state && typeof msg.state === 'object') onState(msg.state);
});
wsm.onReady(loadStatus);
loadStatus();

// ─── panel ───────────────────────────────────────────────────────

// The panel is in the page only while it is open: trapFocus takes any overlay it finds there for
// the dialog on top. Taken out, its audio stops with it (HTML: a removed media element pauses).
function panel() {
  let el = $('mtg-panel');
  if (el) return el;
  el = document.createElement('div');
  el.id = 'mtg-panel';
  el.className = 'mtg-overlay';
  el.innerHTML = '<div class="mtg-card" role="dialog" aria-modal="true" aria-label="会议纪要">' +
    '<div class="mtg-head"><button type="button" class="mtg-back" id="mtg-back" hidden>‹ 会议</button>' +
    '<h2 id="mtg-h">会议纪要</h2><button type="button" class="mtg-close" id="mtg-close" aria-label="关闭">×</button></div>' +
    '<div class="mtg-body" id="mtg-body"></div><audio id="mtg-audio" preload="none"></audio></div>';
  document.body.appendChild(el);
  el.addEventListener('click', (e) => { if (e.target === el) closePanel(); });
  el.querySelector('#mtg-close').addEventListener('click', closePanel);
  el.querySelector('#mtg-back').addEventListener('click', () => openPanel());
  el.querySelector('#mtg-body').addEventListener('click', onBodyClick);
  return el;
}

function closePanel() {
  $('mtg-panel')?.remove();
}

function openPanel(id) {
  trapFocus(panel());
  if (id) return openMeeting(id);
  $('mtg-back').hidden = true;
  $('mtg-h').textContent = '会议纪要';
  mt.openId = '';
  refreshList();
}

async function refreshList() {
  const back = $('mtg-back');
  // Before a number is taken: a background refresh must not drop the meeting being loaded.
  if (!back || !back.hidden) return;
  const seq = ++mt.viewSeq;
  const body = $('mtg-body');
  try {
    const res = await fetchJSON(API.meetings);
    mt.meetings = res.meetings || [];
  } catch (e) {
    if (seq !== mt.viewSeq) return;
    body.innerHTML = '<div class="files-empty">加载失败：' + esc(e.message) + '</div>';
    return;
  }
  if (seq !== mt.viewSeq) return;
  const head = ready(mt.status) && !mt.status.recording ?
    '<div class="mtg-actions"><button type="button" data-manual="1">● 手动录音</button><span class="mtg-keep">录麦克风和正在放声音的会议软件，点「停止」才结束</span></div>' : '';
  body.innerHTML = head + (mt.meetings.length ? mt.meetings.map(rowHtml).join('') :
    '<div class="files-empty">还没有会议。开启 meeting.enabled 并授权后，线上会议开始时会提示「录音」，点了才录；也可以随时手动录音。</div>');
}

// source is where a meeting's recording came from: the program, or 手动 (marked) for one the
// user started.
function source(m) {
  return m.manual ? '<span class="mtg-manual">手动录音</span>' : esc(m.app || '');
}

// gapMinutes is how much of the meeting was not recorded (the Mac slept, or the recorder had
// stopped taking audio in), in minutes; 0 for none.
function gapMinutes(m) {
  return Math.round((m.gaps || []).reduce((n, g) => n + g.seconds, 0) / 60);
}

function rowHtml(m) {
  const state = m.state === 'processing' && STAGES[m.stage] ? STAGES[m.stage] : (STATES[m.state] || m.state);
  const when = new Date(m.started).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  return '<button type="button" class="mtg-row" data-open="' + esc(m.id) + '">' +
    '<span class="mtg-row-title">' + esc(m.title) + '</span>' +
    '<span class="mtg-row-meta">' + esc(when) + ' · ' + esc(clock(m.seconds || 0)) + (gapMinutes(m) ? '（缺 ' + gapMinutes(m) + ' 分钟）' : '') + ' · ' + source(m) + '</span>' +
    '<span class="mtg-state mtg-' + esc(m.state) + '">' + esc(state) + '</span></button>';
}

async function openMeeting(id) {
  const body = $('mtg-body');
  if (!body) return; // closed while the change it follows was out
  const seq = ++mt.viewSeq;
  mt.openId = id;
  $('mtg-back').hidden = false;
  const h = $('mtg-h');
  body.innerHTML = '<div class="files-empty">加载中…</div>';
  let d;
  try {
    d = await fetchJSON(meetingPath(id));
  } catch (e) {
    if (seq !== mt.viewSeq) return;
    body.innerHTML = '<div class="files-empty">加载失败：' + esc(e.message) + '</div>';
    return;
  }
  if (seq !== mt.viewSeq) return;
  const m = d.meeting;
  h.textContent = m.title;
  const audio = d.audio || [];
  let actions = '';
  if (audio.length) {
    const exp = m.audio_expires ? new Date(m.audio_expires).toLocaleDateString('zh-CN') : '';
    actions += '<span class="mtg-keep">' + (m.keep_audio ? '音频永久保留' : (exp ? '音频保留到 ' + esc(exp) : '音频')) + '</span>' +
      '<button type="button" data-keep="' + (m.keep_audio ? '0' : '1') + '" data-id="' + esc(m.id) + '">' + (m.keep_audio ? '改为 30 天' : '永久保留') + '</button>' +
      (m.state === 'done' || m.state === 'failed' ? '<button type="button" data-delaudio="' + esc(m.id) + '">现在删除音频</button>' : '');
  } else if (m.audio_deleted) {
    actions += '<span class="mtg-keep">音频已删除</span>';
  }
  if (m.state === 'failed' && !m.audio_deleted) actions += '<button type="button" data-retry="' + esc(m.id) + '">重试</button>';
  if ((m.state === 'done' || m.state === 'failed') && audio.length) {
    actions += '<button type="button" data-relang="Chinese" data-id="' + esc(m.id) + '">按中文重新识别</button>' +
      '<button type="button" data-relang="English" data-id="' + esc(m.id) + '">按英文重新识别</button>';
  }
  let html = '<div class="mtg-meta">' + esc(new Date(m.started).toLocaleString('zh-CN')) + ' · ' + esc(clock(m.seconds || 0)) +
    ' · ' + source(m) + (m.engine ? ' · ' + esc(m.engine) : '') + '</div>';
  if (m.error) html += '<div class="mtg-err">' + esc(m.error) + '</div>';
  // A manual recording with nothing playing has a silent far end by design.
  if (m.silent && !m.manual) html += '<div class="mtg-err">对方那一轨全是静音：多半没有「屏幕与系统录音」授权（设置 → 会议录音）。</div>';
  if (gapMinutes(m)) {
    html += '<div class="mtg-err">中间约 ' + gapMinutes(m) + ' 分钟没有录到（电脑睡眠或录音中断）：' +
      m.gaps.map((g) => esc(clock(g.at)) + ' 处缺 ' + Math.round(g.seconds / 60) + ' 分钟').join('，') + '。</div>';
  }
  if (actions) html += '<div class="mtg-actions">' + actions + '</div>';
  html += d.summary ? '<div class="mtg-summary md">' + renderMd(d.summary) + '</div>' :
    '<div class="files-empty">' + (m.state === 'failed' ? '纪要没有做成' : '纪要还在做') + '</div>';
  if (d.transcript && d.transcript.length) {
    html += '<h3 class="mtg-sub">文字稿</h3><div class="mtg-lines">' + d.transcript.map(function (l) {
      const track = l.speaker === '你' ? 'mic' : 'remote';
      const play = audio.includes(track) ? ' data-play="' + esc(track) + '" data-at="' + l.start + '" data-id="' + esc(m.id) + '"' : '';
      return '<div class="mtg-line"><button type="button" class="mtg-ts"' + play + (play ? '' : ' disabled') + '>' + esc(clock(l.start)) + '</button>' +
        '<span class="mtg-spk mtg-spk-' + (l.speaker === '你' ? 'me' : 'other') + '">' + esc(l.speaker) + '</span>' +
        '<span class="mtg-txt">' + esc(l.text) + '</span></div>';
    }).join('') + '</div>';
  }
  body.innerHTML = html;
}

// reloadMeeting shows what a change did to a meeting, unless the user has gone elsewhere
// while the request was out.
function reloadMeeting(id) {
  if (mt.openId === id) return openMeeting(id);
}

async function onBodyClick(e) {
  const t = e.target.closest('button');
  if (!t) return;
  if (t.dataset.open) return openMeeting(t.dataset.open);
  if (t.dataset.manual) return startManual(t);
  if (t.dataset.play) {
    const a = $('mtg-audio');
    const src = meetingPath(t.dataset.id, '/audio/' + t.dataset.play);
    if (!a.src.endsWith(src)) a.src = src;
    a.currentTime = Math.max(0, Number(t.dataset.at) - 0.3);
    a.play().catch(() => {});
    return;
  }
  try {
    if (t.dataset.keep) {
      await fetchJSON(meetingPath(t.dataset.id, '/keep'), { method: 'POST', body: JSON.stringify({ keep: t.dataset.keep === '1' }) });
      return reloadMeeting(t.dataset.id);
    }
    if (t.dataset.delaudio) {
      if (!confirm('删除这场会议的音频？文字稿和纪要会保留。')) return;
      await fetchJSON(meetingPath(t.dataset.delaudio, '/audio'), { method: 'DELETE' });
      return reloadMeeting(t.dataset.delaudio);
    }
    if (t.dataset.relang) {
      // Answered only once the audio is decoded, which a busy machine can take past the default
      // 10s over, and giving up cancels the decoding. The server ends a request at 60s.
      await fetchJSON(meetingPath(t.dataset.id, '/retranscribe'), { method: 'POST', body: JSON.stringify({ language: t.dataset.relang }), timeoutMs: 50000 });
      showToast('正在重新识别，好了会推送', 'info');
      return reloadMeeting(t.dataset.id);
    }
    if (t.dataset.retry) {
      await fetchJSON(meetingPath(t.dataset.retry, '/retry'), { method: 'POST' });
      return reloadMeeting(t.dataset.retry);
    }
  } catch (err) {
    showToast(err.message);
  }
}

// ─── 设置 ────────────────────────────────────────────────────────

function paintSettings() {
  const sec = $('settings-meeting');
  if (!sec) return;
  const st = mt.status;
  if (!st) { sec.hidden = true; return; }
  sec.hidden = false;
  const a = st.auth || {};
  const row = (label, v) => '<div class="settings-about-line"><span class="settings-about-key">' + esc(label) + '</span><span class="mtg-auth-' + esc(v || 'unknown') + '">' + esc(AUTH[v] || v || '未知') + '</span></div>';
  const ready = a.microphone === 'authorized' && a.audio_capture === 'authorized';
  let html = '<h2>会议录音</h2>';
  if (!st.available) {
    html += '<div class="settings-about-line">' + esc(st.error || '没有找到 naozhi-audio') + '</div>';
  } else {
    html += row('麦克风', a.microphone) + row('屏幕与系统录音', a.audio_capture);
    if (st.error) html += '<div class="mtg-err">' + esc(st.error) + '</div>';
    if (!ready) {
      html += '<p class="mtg-hint">授权记在 naozhi-audio 这个文件上：移动 naozhi 的安装目录后要重新授权。点「授权」后，这台 Mac 上会依次弹出两个系统窗口，都点「允许」。如果跳到了系统设置，就在 隐私与安全性 → 屏幕与系统录音 里打开 naozhi-audio。拒绝过的只能在系统设置里改。</p>' +
        '<button type="button" class="settings-syslink-btn" id="mtg-authorize">授权</button>';
    } else {
      html += '<p class="mtg-hint">线上会议（Teams、Zoom、Webex、腾讯会议、浏览器…）一开始，角落的录音标记会提示「录音」，点了才录；会议软件释放麦克风 2 分钟后自动结束。现场会议或别的时候点「手动录音」，录麦克风和正在放声音的会议软件，点「停止」才结束。录音期间角落一直显示红点和时长，点开可以停止；会议软件里闭麦不影响这里录你的声音，不想被录时点开它选「暂停我的声音」。告知参会者由你负责。</p>';
      if (!st.recording) html += '<button type="button" class="settings-syslink-btn" id="mtg-manual">● 手动录音</button>';
    }
  }
  html += '<button type="button" class="settings-syslink-btn" id="mtg-open-list">会议纪要 ›</button>';
  sec.innerHTML = html;
  $('mtg-authorize')?.addEventListener('click', async (e) => {
    e.target.disabled = true;
    try {
      await fetchJSON(API.meetings_authorize, { method: 'POST' });
      showToast('请到这台 Mac 上点「允许」', 'info');
    } catch (err) {
      showToast(err.message);
      e.target.disabled = false;
    }
  });
  $('mtg-open-list')?.addEventListener('click', () => openPanel());
  $('mtg-manual')?.addEventListener('click', (e) => startManual(e.target));
}

nzBus.addEventListener('settings:rendered', paintSettings);

// ─── 成品库 ──────────────────────────────────────────────────────

nzBus.addEventListener('library:rendered', (e) => {
  const box = e.detail && e.detail.box;
  if (!box || !mt.status || box.querySelector('.mtg-libro')) return;
  const n = mt.meetings.length;
  const row = document.createElement('button');
  row.type = 'button';
  row.className = 'mtg-libro';
  row.textContent = '会议纪要 · ' + n + ' 场 ›';
  row.addEventListener('click', () => openPanel());
  box.prepend(row);
});

export { openPanel as openMeetings, startManual };
