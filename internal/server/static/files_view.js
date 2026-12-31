// files_view.js — dashboard "工作区文件" (workspace files) browser.
// Activity-Bar view (NOT a popup): the rail toggles body.nz-view-files, which
// swaps the chat sidebar/main for the files sidebar/main in place. Mirrors
// asset_browser.js' shell. Reads GET /api/projects (roots) +
// GET /api/projects/files/list (directory listing), serves file content via
// the existing GET /api/projects/file modes, and uploads via
// POST /api/projects/files/upload. The 成品库 chip lists every session's
// outputs (GET /api/sessions/outputs, docs/rfc/planner.md §10.2) by time.
//
// ES module (RFC docs/rfc/dashboard-es-modules.md): utilities and the
// file-ref helpers (fileApiUrl, renderSandboxedBlob) come in via explicit
// import. The view registers { show, hide } on nzViews.files, which the
// activity bar in dashboard.js calls.
// escAttr, not esc, for attribute-value context: nz_util's esc deliberately
// leaves quotes alone, so a file named `a"b` would truncate data-name="…" and
// the click handler navigated to the wrong path.
import { NZ_CONTRACT } from './contract.js';
import { selection, sessionList } from './state.js';
import { REMOTE_FILES_UNSUPPORTED, nodeServesFiles, sid } from './session_ident.js';
import { esc, escAttr, showToast, fetchJSON, nzBus, nzViews } from './nz_util.js';
import { fileApiUrl, followPreview, followScrollState, renderSandboxedBlob, resetFollowScroll } from './file_refs.js';
import { crumbsHtml, fileRowsHtml, isPreviewableOutput, outputRowsHtml, rowKeys } from './file_rows.js';
import { previewRef } from './workbench_panes.js';
import { renderRich, runPendingAsync } from './render_md.js';

(function () {
  'use strict';

  function toast(m, type) { showToast(m, type); }
  function $(id) { return document.getElementById(id); }

  // state.project: the current browse root's project name. Initialised to the
  // workspace root (is_root) so the operator lands at the top of the tree and
  // navigates DOWN into subdirectories — no project dropdown. A quick-jump
  // chip reassigns it to that project (the chosen project then BECOMES the
  // browse root, and the breadcrumb's leading segment shows its name — so the
  // breadcrumb is project-relative, not always workspace-relative). state.dir:
  // dir relative to state.project ("" = its root). state.rootName: cached name
  // of the is_root project, used to exclude the root from the quick-jump chips.
  // state.root: a "session:<key>" root when browsing a session's working tree
  // (the 本会话 chip), '' when browsing state.project; state.rootLabel names it
  // in the breadcrumb, state.rootNode the node it lives on (a remote
  // session's tree is read from that node). state.library: the 成品库 list is
  // showing instead of a directory; state.outputs holds its rows.
  var state = { roots: [], project: '', rootName: '', root: '', rootLabel: '', rootNode: 'local', dir: '', library: false, outputs: [], loaded: false, wired: false };

  // cur is the browse root the file API calls take: the session root when
  // set, else the project name (fileApiUrl maps "session:" to root=).
  function cur() { return state.root || state.project; }
  // curNode is the node cur() lives on; projects are local only.
  function curNode() { return state.root ? state.rootNode : 'local'; }

  // activeSessionRoot returns the selected session's root ref, label and
  // node, or null when no session with a workspace is selected.
  function activeSessionRoot() {
    if (!selection.key) return null;
    var node = selection.node || 'local';
    var sd = sessionList.sessionsData[sid(selection.key, node)];
    if (!sd || !sd.workspace) return null;
    return { ref: 'session:' + selection.key, node: node, label: sd.workspace.split('/').filter(Boolean).pop() || sd.workspace, path: sd.workspace };
  }

  // Recent browse roots (favorite/recent quick-jump panel). master had no
  // recent-projects store, so this view owns its own localStorage key. Each
  // entry is a project name; most-recent first, capped.
  var RECENT_KEY = 'nz_files_recent';
  var RECENT_MAX = 8;

  function loadRecent() {
    try {
      var raw = window.localStorage.getItem(RECENT_KEY);
      var arr = raw ? JSON.parse(raw) : [];
      return Array.isArray(arr) ? arr.filter(function (n) { return typeof n === 'string'; }) : [];
    } catch (e) { return []; }
  }
  function saveRecent(arr) {
    try {
      window.localStorage.setItem(RECENT_KEY, JSON.stringify(arr.slice(0, RECENT_MAX)));
    } catch (e) { /* storage unavailable — quick-jump just won't persist */ }
  }
  function pushRecent(name) {
    if (!name) return;
    var arr = loadRecent().filter(function (n) { return n !== name; });
    arr.unshift(name);
    saveRecent(arr);
  }

  // ---- roots (projects) ----
  function loadRoots() {
    return fetchJSON(NZ_CONTRACT.API.projects).then(function (list) {
      // Local, path-bearing projects only — remote nodes have no readable FS.
      // Array.isArray guards against a non-array error body ({error:…}) which
      // would otherwise throw on .filter and surface a confusing message.
      state.roots = (Array.isArray(list) ? list : []).filter(function (p) {
        return p && p.path && (!p.node || p.node === 'local');
      });
      // Find the workspace root (include_root). When present, default the
      // browse root to it so the operator starts at the workspace top and
      // navigates down. Without include_root there is no real workspace
      // root, so fall back to roots[0] — the operator's first-configured
      // project — rather than a shortest-path heuristic. The old heuristic
      // (shortest .path wins) could pick an unrelated short-path project
      // (e.g. "/x" beating "/home/user/workspace"), landing the operator in
      // the wrong tree on multi-project deployments.
      var root = null;
      state.roots.forEach(function (p) {
        if (p.is_root) root = p;
      });
      if (!root && state.roots.length) {
        root = state.roots[0];
      }
      state.rootName = root ? root.name : '';
      if (!state.project) state.project = state.rootName || (state.roots[0] && state.roots[0].name) || '';
      buildQuickJump();
    });
  }

  // buildQuickJump renders the favorite + recent quick-jump chips. Replaces
  // the old project <select>: the primary flow is navigate-down from the
  // workspace root, with these chips as a shortcut to a known project.
  function buildQuickJump() {
    var wrap = $('files-quickjump');
    if (!wrap) return;
    var byName = {};
    state.roots.forEach(function (p) { byName[p.name] = p; });
    // Favorites (from /api/projects), then recent names that still exist and
    // aren't already shown as favorites. Exclude the workspace root itself —
    // jumping there is redundant when it's already the default browse root.
    var seen = {};
    var chips = [];
    // While a session root is open the workspace root is no longer the
    // current root, so it gets a chip back.
    if (state.root && state.rootName) {
      seen[state.rootName] = 1; chips.push({ name: state.rootName, fav: false });
    }
    state.roots.forEach(function (p) {
      if (p.favorite && p.name !== state.rootName && !seen[p.name]) {
        seen[p.name] = 1; chips.push({ name: p.name, fav: true });
      }
    });
    // Prune recents that no longer resolve to a known project (deleted /
    // renamed) so stale names don't accumulate in localStorage indefinitely.
    var recent = loadRecent();
    var live = recent.filter(function (n) { return byName[n]; });
    if (live.length !== recent.length) saveRecent(live);
    live.forEach(function (n) {
      if (n !== state.rootName && !seen[n]) {
        seen[n] = 1; chips.push({ name: n, fav: false });
      }
    });
    var sess = activeSessionRoot();
    wrap.hidden = false;
    var libChip = '<button type="button" class="files-qj' + (state.library ? ' files-qj-on' : '') +
      '" data-library="1" title="所有会话的产出，按时间排列">成品库</button>';
    // 本会话 leads: the selected session's working tree (its git root when
    // the workspace is in a repo, resolved server-side).
    var sessChip = sess ? '<button type="button" class="files-qj" data-root="' + escAttr(sess.ref) +
      '" data-node="' + escAttr(sess.node) + '" data-label="' + escAttr(sess.label) + '" title="' + escAttr(sess.path) + '">本会话 · ' + esc(sess.label) + '</button>' : '';
    wrap.innerHTML = '<span class="files-qj-label">快速跳转</span>' + libChip + sessChip + chips.map(function (c) {
      return '<button type="button" class="files-qj" data-project="' + escAttr(c.name) + '" title="' +
        escAttr(byName[c.name].path || c.name) + '">' + (c.fav ? '★ ' : '') + esc(c.name) + '</button>';
    }).join('');
  }

  // sessionLabel names an output's session in the 成品库 rows: its title
  // while it is listed, else its key's last segment.
  function sessionLabel(o) {
    var sd = sessionList.sessionsData[sid(o.key, 'local')];
    var t = (sd && (sd.user_label || sd.last_prompt)) || o.key.split(':').pop() || o.key;
    return t.length > 24 ? t.slice(0, 23) + '…' : t;
  }

  // listSeq names the latest listing asked for (a directory or the 成品库):
  // an answer to an earlier one must not paint under the current breadcrumb.
  var listSeq = 0;

  // openLibrary lists every session's outputs, newest first.
  function openLibrary() {
    var seq = ++listSeq;
    state.library = true;
    syncUploadBtn();
    buildQuickJump();
    renderCrumbs();
    var box = $('files-list');
    if (box) box.innerHTML = '<div class="files-empty">加载中…</div>';
    fetchJSON(NZ_CONTRACT.API.sessions_outputs).then(function (res) {
      if (seq !== listSeq) return;
      state.outputs = (res && Array.isArray(res.outputs)) ? res.outputs : [];
      if (box) box.innerHTML = outputRowsHtml(state.outputs, sessionLabel) || '<div class="files-empty">会话还没有产出：写出的文档、网页、图片和 PR 会出现在这里</div>';
      // meetings.js puts its "会议纪要" row on top.
      if (box) nzBus.dispatchEvent(new CustomEvent('library:rendered', { detail: { box } }));
    }).catch(function (e) {
      if (seq === listSeq && box) box.innerHTML = '<div class="files-empty">加载失败：' + esc(e.message) + '</div>';
    });
  }

  // jumpToSession switches the browse root to a session's working tree.
  // Upload stays project-only, so its button hides while a session root is open.
  function jumpToSession(ref, label, node) {
    if (!ref) return;
    state.root = ref;
    state.rootNode = node || 'local';
    state.rootLabel = label || '';
    syncUploadBtn();
    buildQuickJump();
    loadDir('');
  }

  // syncSessionRoot keeps an open session root on the selected session: the
  // 本会话 chip follows selection, so a root left over from a previously
  // selected session moves to the current one (or back to the project root
  // when none is selected) and restarts at its top.
  function syncSessionRoot() {
    if (!state.root) return;
    var sess = activeSessionRoot();
    if (sess && sess.ref === state.root && sess.node === state.rootNode) return;
    listSeq++; // a listing still out is the old root's
    state.root = sess ? sess.ref : '';
    state.rootNode = sess ? sess.node : 'local';
    state.rootLabel = sess ? sess.label : '';
    state.dir = '';
    syncUploadBtn();
  }

  function syncUploadBtn() {
    var btn = $('files-upload-btn');
    if (btn) btn.hidden = !!state.root || state.library;
  }

  // jumpToProject switches the browse root to a named project (quick-jump
  // chip) and resets to its root dir. Only accepts a name that resolves to a
  // known local project — chips are built from state.roots, but validate here
  // too so a stale chip (roots refreshed since render) can't drive a request
  // for a vanished project.
  function jumpToProject(name) {
    if (!name) return;
    var known = state.roots.some(function (p) { return p.name === name; });
    if (!known) { buildQuickJump(); return; }
    var leavingSession = !!state.root;
    state.root = ''; state.rootLabel = ''; state.rootNode = 'local';
    syncUploadBtn();
    if (name === state.project) {
      if (leavingSession) buildQuickJump();
      loadDir('');
      return;
    }
    state.project = name;
    pushRecent(name);
    buildQuickJump();
    loadDir('');
  }

  // ---- directory listing ----
  function loadDir(dir) {
    var seq = ++listSeq;
    if (state.library) { state.library = false; syncUploadBtn(); buildQuickJump(); }
    if (!cur()) { renderEmpty('没有可浏览的工作区'); return; }
    state.dir = dir || '';
    var node = curNode();
    if (!nodeServesFiles(node)) { renderEmpty(REMOTE_FILES_UNSUPPORTED); return; }
    var box = $('files-list');
    if (box) box.innerHTML = '<div class="files-empty">加载中…</div>';
    var qs = (state.root ? 'root=' : 'project=') + encodeURIComponent(cur()) +
      (state.dir ? '&dir=' + encodeURIComponent(state.dir) : '') +
      (node !== 'local' ? '&node=' + encodeURIComponent(node) : '');
    fetchJSON(NZ_CONTRACT.API.projects_files_list + '?' + qs).then(function (res) {
      if (seq !== listSeq) return;
      state.loaded = true;
      // The server names the tree a session root resolved to (its git root
      // can sit above the session's cwd).
      if (state.root && res && res.root_name) state.rootLabel = res.root_name;
      renderCrumbs();
      renderList(res);
    }).catch(function (e) {
      if (seq !== listSeq) return;
      renderEmpty(e.status === 501 ? REMOTE_FILES_UNSUPPORTED : '加载失败：' + e.message);
    });
  }

  function renderEmpty(msg) {
    var box = $('files-list');
    if (box) box.innerHTML = '<div class="files-empty">' + esc(msg) + '</div>';
    renderCrumbs();
  }

  function renderCrumbs() {
    var wrap = $('files-crumbs');
    if (!wrap) return;
    if (state.library) { wrap.innerHTML = '<span class="files-crumb">成品库</span>'; return; }
    var head = state.root ? '会话 · ' + (state.rootLabel || '工作目录') : (state.project || '项目');
    wrap.innerHTML = crumbsHtml(head, state.dir);
  }

  function renderList(res) {
    var box = $('files-list');
    if (!box) return;
    // No per-row action buttons: clicking the row previews (and the preview
    // pane header carries the 下载 button). Keeps the narrow sidebar to
    // icon + name + size.
    box.innerHTML = fileRowsHtml(res, state.dir);
  }

  // ---- relative path helpers ----
  function relOf(name) { return state.dir ? state.dir + '/' + name : name; }
  function parentDir() {
    if (!state.dir) return '';
    var i = state.dir.lastIndexOf('/');
    return i < 0 ? '' : state.dir.slice(0, i);
  }

  // ---- preview / download (reuse the existing /api/projects/file modes) ----
  // download(rel, name): rel is workspace-relative (so the header button works
  // regardless of the current dir). When called with one arg it downloads the
  // currently-previewed file.
  function download(rel, name) {
    var root = cur(), node = curNode();
    if (rel == null) { rel = state.previewRel; name = state.previewName; root = state.previewRoot; node = state.previewNode; }
    if (!rel) return;
    var url = fileApiUrl(root, node, rel, 'download');
    var a = document.createElement('a');
    a.href = url; a.download = name || (rel.split('/').pop() || 'file'); a.rel = 'noopener';
    document.body.appendChild(a); a.click(); a.remove();
  }

  // Markdown preview renders through renderRich (the chat renderer: tables,
  // mermaid, KaTeX) by default; the header toggle flips to the raw source.
  // state.md holds the fetched preview so toggling never refetches.
  function renderMarkdown() {
    var md = state.md, btn = $('files-md-toggle');
    if (!md) return;
    var body = $('files-main-body');
    if (md.raw) {
      body.innerHTML = md.note + '<pre class="files-raw">' + esc(md.content) + '</pre>';
    } else {
      body.innerHTML = md.note + '<div class="fv-rich">' + renderRich(md.content) + '</div>';
      runPendingAsync();
    }
    btn.textContent = md.raw ? '渲染' : '原文';
    btn.setAttribute('aria-pressed', md.raw ? 'true' : 'false');
  }

  function preview(name) {
    previewAt(cur(), relOf(name), name, curNode());
  }

  // previewAt previews rel under root (a project name or a session: root)
  // on node and follows it (file_refs.js); follow (a follow refresh)
  // re-renders in place, keeping the scroll or, for a growing log, its end.
  function previewAt(root, rel, name, node, follow) {
    var body = $('files-main-body');
    if (follow) {
      if (state.previewRel !== rel || state.previewRoot !== root || state.previewNode !== node || !document.body.classList.contains('files-reading')) return;
    } else {
      state.previewRoot = root; state.previewRel = rel; state.previewName = name; state.previewNode = node;
      state.md = null;
      $('files-md-toggle').hidden = true;
      document.body.classList.add('files-reading');
      $('files-main-head').hidden = false;
      $('files-main-title').textContent = name;
      $('files-main-sub').textContent = rel;
      body.innerHTML = '<div class="files-empty">加载中…</div>';
      resetFollowScroll(body);
      followPreview('files', { root: root, node: node, path: rel }, function () { previewAt(root, rel, name, node, true); });
    }

    // Decide render mode by extension; the server re-validates and pins MIME.
    var ext = (name.split('.').pop() || '').toLowerCase();
    var imgExt = { png: 1, jpg: 1, jpeg: 1, gif: 1, webp: 1, bmp: 1, ico: 1 };
    if (ext === 'svg') {
      body.innerHTML = '';
      renderSandboxedBlob(root, node, rel, body, 'image/svg+xml');
      return;
    }
    if (imgExt[ext]) {
      body.innerHTML = '';
      var img = document.createElement('img');
      img.src = fileApiUrl(root, node, rel, 'raw') + (follow ? '&t=' + Date.now() : '');
      img.alt = name; img.loading = 'lazy';
      body.appendChild(img);
      return;
    }
    if (ext === 'pdf') {
      body.innerHTML = '';
      var frame = document.createElement('iframe');
      // No sandbox attribute: the browsers' PDF viewers refuse a sandboxed
      // frame. serveRaw answers a frame's request with a CSP sandbox instead
      // (an opaque origin) and downloads the file on any other navigation.
      frame.src = fileApiUrl(root, node, rel, 'raw');
      frame.title = name;
      body.appendChild(frame);
      return;
    }
    if (ext === 'html' || ext === 'htm' || ext === 'xhtml') {
      body.innerHTML = '';
      renderSandboxedBlob(root, node, rel, body, 'text/html');
      return;
    }
    // Text / unknown → preview JSON {content, truncated, size, mime}. A
    // follow refresh revalidates past the response's max-age.
    fetchJSON(fileApiUrl(root, node, rel, 'preview'), follow ? { cache: 'no-cache' } : {}).then(function (res) {
      // A slower fetch for a file the operator already left must not paint.
      if (state.previewRel !== rel || state.previewRoot !== root || state.previewNode !== node) return;
      // Server shape for non-text files is {content:"", binary:true}.
      if (res && res.binary) {
        body.innerHTML = '<div class="files-empty">该文件不可预览，请下载查看。</div>';
        return;
      }
      var keep = followScrollState(body, (res && res.size) || 0);
      var note = (res && res.truncated) ? '<div class="files-note">文件过大，仅显示前一部分。</div>' : '';
      if (ext === 'md' || ext === 'markdown') {
        state.md = { content: (res && res.content) || '', note: note, raw: !!(follow && state.md && state.md.raw) };
        $('files-md-toggle').hidden = false;
        renderMarkdown();
      } else {
        body.innerHTML = note + '<pre class="files-raw">' + esc((res && res.content) || '') + '</pre>';
      }
      if (follow) keep(rel);
    }).catch(function (e) {
      if (follow) return; // keep what is shown
      if (state.previewRel !== rel || state.previewRoot !== root || state.previewNode !== node) return;
      body.innerHTML = '<div class="files-empty">' + (e.status === 501 ? REMOTE_FILES_UNSUPPORTED : '不可预览（' + esc(e.message) + '），可尝试下载。') + '</div>';
    });
  }

  // ---- upload (XHR for progress) ----
  function uploadFiles(fileList) {
    // Drag-drop still reaches here while the upload button is hidden.
    if (state.root) { toast('会话工作目录不支持上传'); return; }
    if (state.library) { toast('成品库不支持上传，请先进入一个目录'); return; }
    if (!state.project) { toast('没有可浏览的工作区'); return; }
    var files = Array.prototype.slice.call(fileList || []);
    if (!files.length) return;
    // The batch goes where it was dropped, however the view moves meanwhile.
    var project = state.project, dir = state.dir;
    var i = 0;
    function next() {
      if (i >= files.length) {
        if (!state.root && !state.library && state.project === project && state.dir === dir) loadDir(dir);
        return;
      }
      var f = files[i++];
      uploadOne(f, project, dir, false, next);
    }
    next();
  }

  function uploadOne(file, project, dir, overwrite, done) {
    var fd = new FormData();
    fd.append('project', project);
    if (dir) fd.append('dir', dir);
    fd.append('file', file, file.name);
    var url = NZ_CONTRACT.API.projects_files_upload + (overwrite ? '?overwrite=1' : '');
    var bar = showProgress(file.name);
    var xhr = new XMLHttpRequest();
    xhr.open('POST', url);
    xhr.withCredentials = true;
    if (xhr.upload) {
      xhr.upload.onprogress = function (e) {
        if (e.lengthComputable) bar.set(e.loaded / e.total);
      };
    }
    xhr.onload = function () {
      bar.done();
      if (xhr.status >= 200 && xhr.status < 300) {
        toast('已上传 ' + file.name);
        done();
        return;
      }
      if (xhr.status === 409) {
        if (window.confirm('“' + (dir ? dir + '/' : '') + file.name + '” 已存在，覆盖？')) {
          uploadOne(file, project, dir, true, done);
          return;
        }
        done();
        return;
      }
      if (xhr.status === 413) { toast('文件过大：' + file.name, 'error'); done(); return; }
      if (xhr.status === 403) { toast('该文件名不允许上传：' + file.name, 'error'); done(); return; }
      if (xhr.status === 429) { toast('上传过于频繁，请稍后重试'); done(); return; }
      toast('上传失败（' + xhr.status + '）：' + file.name, 'error');
      done();
    };
    xhr.onerror = function () { bar.done(); toast('上传出错：' + file.name, 'error'); done(); };
    xhr.send(fd);
  }

  function showProgress(name) {
    var wrap = $('files-progress');
    if (!wrap) return { set: function () {}, done: function () {} };
    var row = document.createElement('div');
    row.className = 'files-prow';
    row.innerHTML = '<span class="files-pname">' + esc(name) + '</span><span class="files-pbar"><i></i></span>';
    wrap.appendChild(row);
    var fill = row.querySelector('.files-pbar > i');
    return {
      set: function (frac) { if (fill) fill.style.width = Math.round(frac * 100) + '%'; },
      done: function () { setTimeout(function () { if (row.parentNode) row.parentNode.removeChild(row); }, 800); }
    };
  }

  function previewOutput(o) {
    if (!o || !isPreviewableOutput(o)) return;
    var ref = previewRef(o);
    if (!ref) { toast('这个产出所在的目录已不在可浏览范围，无法预览'); return; }
    previewAt(ref.project, ref.path, o.path.split('/').pop() || o.path, 'local');
  }

  function backToList() {
    document.body.classList.remove('files-reading');
    followPreview('files', null);
  }

  // ---- wiring ----
  function wire() {
    if (state.wired) return; state.wired = true;

    // Quick-jump chips (favorite + recent) replace the old project <select>.
    var qj = $('files-quickjump');
    if (qj) qj.addEventListener('click', function (e) {
      var b = e.target.closest('.files-qj'); if (!b) return;
      if (b.dataset.library) { openLibrary(); return; }
      if (b.dataset.root) { jumpToSession(b.dataset.root, b.dataset.label, b.dataset.node); return; }
      jumpToProject(b.dataset.project || '');
    });

    var crumbs = $('files-crumbs');
    if (crumbs) crumbs.addEventListener('click', function (e) {
      var b = e.target.closest('.files-crumb'); if (!b) return;
      loadDir(b.dataset.dir || '');
    });

    var list = $('files-list');
    if (list) list.addEventListener('click', function (e) {
      var row = e.target.closest('.files-row'); if (!row) return;
      var kind = row.dataset.kind;
      if (kind === 'up') { loadDir(parentDir()); return; }
      if (kind === 'dir') { loadDir(relOf(row.dataset.name)); return; }
      if (kind === 'file') { preview(row.dataset.name); return; }
      if (kind === 'output') { previewOutput(state.outputs[+row.dataset.i]); }
      // symlink rows are inert; PR rows are links.
    });
    rowKeys(list);

    var dl = $('files-download'); if (dl) dl.addEventListener('click', function () { download(); });
    var mt = $('files-md-toggle');
    if (mt) mt.addEventListener('click', function () {
      if (state.md) { state.md.raw = !state.md.raw; renderMarkdown(); }
    });
    var bk = $('files-back'); if (bk) bk.addEventListener('click', backToList);
    var rf = $('files-refresh'); if (rf) rf.addEventListener('click', function () {
      if (state.library) openLibrary(); else loadDir(state.dir);
    });

    // Upload button → hidden input.
    var btn = $('files-upload-btn'), input = $('files-upload-input');
    if (btn && input) {
      btn.addEventListener('click', function () { input.value = ''; input.click(); });
      input.addEventListener('change', function () { uploadFiles(input.files); });
    }

    // Drag-drop onto the list pane.
    var drop = $('files-droparea');
    if (drop) {
      ['dragenter', 'dragover'].forEach(function (ev) {
        drop.addEventListener(ev, function (e) { e.preventDefault(); drop.classList.add('files-dragover'); });
      });
      ['dragleave', 'drop'].forEach(function (ev) {
        drop.addEventListener(ev, function (e) { e.preventDefault(); if (ev === 'dragleave' && e.target !== drop) return; drop.classList.remove('files-dragover'); });
      });
      drop.addEventListener('drop', function (e) {
        e.preventDefault(); drop.classList.remove('files-dragover');
        if (e.dataTransfer && e.dataTransfer.files) uploadFiles(e.dataTransfer.files);
      });
    }
  }

  // ---- view show/hide, driven by the activity bar ----
  function show() {
    wire();
    $('files-sidebar').hidden = false;
    $('files-main').hidden = false;
    document.body.classList.add('nz-view-files');
    syncSessionRoot();
    loadRoots().then(function () { if (state.library) openLibrary(); else loadDir(state.loaded ? state.dir : ''); })
      .catch(function (e) { renderEmpty('加载项目失败：' + e.message); });
  }
  function hide() {
    document.body.classList.remove('nz-view-files');
    document.body.classList.remove('files-reading');
    followPreview('files', null);
  }

  nzViews.files = { show: show, hide: hide };
})();
