package agentevents

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/dashboard/contracts"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	dashproject "github.com/naozhi/naozhi/internal/dashboard/project"
	"github.com/naozhi/naozhi/internal/limits"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/session/agentlink"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/subagent"
)

// Agent-team dashboard endpoints (RFC v4 agent-team-ui §3.5), behind the same
// auth middleware and remote-node proxy fallback as /api/sessions/events.
//
//   GET /api/sessions/agent_events?key=&node=&task_id=&after=<ms>&limit=
//     → 200 [EventEntry...] (Time >= after) | 202 pending (linker not yet
//       resolved, or a workflow agent's transcript not there yet) | 404
//       unknown task | 400 bad param
//
// task_id is a Task tool id or a workflow agent's agentId; the session's
// workflow board is asked first, so a session without a live process can
// show its workflow agents.
//   GET /api/sessions/tool_result?key=&node=&path=tool-results/<id>.ext
//     → 200 text/plain | 404 no linker/file/traversal | 400 | 413 > cap

// taskIDRe bounds task_id to CLI's observed shapes (prefix + base36); the
// prefix is deliberately not enforced, length + alphabet suffice.
var taskIDRe = regexp.MustCompile(`^[a-z0-9]{1,32}$`)

// toolResultPathRe mirrors TranscriptReader.extractPersistedPath's
// "tool-results/<basename>" shape; the cli side re-enforces the alphabet.
var toolResultPathRe = regexp.MustCompile(`^tool-results/[A-Za-z0-9_-]{1,128}\.(txt|json|log)$`)

const (
	maxAgentEventsLimit = 500
	// toolResultMaxBytes caps a served tool-result file; it is one stream-json
	// line, so it shares the upstream line cap (#2084).
	toolResultMaxBytes = limits.MaxStreamJSONLine
)

// Handler hosts the agent-team endpoints, kept separate from SessionHandlers
// so the auth middleware wiring in dashboard.go stays grep-able. linkerFor
// (agentlink.AgentLinker) is injectable so tests stub the lookup without a
// live *cli.Process; production uses linkerForSession.
type Handler struct {
	router      SessionLookup
	nodeAccess  NodeAccessor
	linkerFor   func(key string) agentlink.AgentLinker
	workflowFor func(key, agentID string) (session.AgentTranscript, session.TranscriptStatus)
	allowedRoot string // EvalSymlinks-resolved ~/.claude/projects; set by New
}

// linkerForSession is the default lookup (ManagedSession → *cli.Process →
// SubagentLinker); nil when the session is missing, dead, or non-claude.
func (h *Handler) linkerForSession(key string) agentlink.AgentLinker {
	if h.linkerFor != nil {
		return h.linkerFor(key)
	}
	sess := h.router.SessionFor(key)
	if sess == nil {
		return nil
	}
	// A typed-nil concrete pointer would become a non-nil interface; guard it
	// first to keep the "no live linker → 404" contract.
	concrete := sess.SubagentLinker()
	if concrete == nil {
		return nil
	}
	return concrete
}

// workflowAgent is the board lookup, injectable like linkerFor; nil router
// means no board.
func (h *Handler) workflowAgent(key, agentID string) (session.AgentTranscript, session.TranscriptStatus) {
	if h.workflowFor != nil {
		return h.workflowFor(key, agentID)
	}
	if h.router == nil {
		return session.AgentTranscript{}, session.TranscriptNone
	}
	return WorkflowAgentTranscript(h.router, key, agentID)
}

func (h *Handler) HandleAgentEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("key")
	if err := sessionkey.ValidateSessionKey(key); err != nil {
		http.Error(w, "invalid key parameter", http.StatusBadRequest)
		return
	}
	taskID := q.Get("task_id")
	if !taskIDRe.MatchString(taskID) {
		http.Error(w, "invalid task_id parameter", http.StatusBadRequest)
		return
	}

	afterStr := q.Get("after")
	limitStr := q.Get("limit")

	var (
		after int64
		limit int = 200
	)
	if afterStr != "" {
		v, err := strconv.ParseInt(afterStr, 10, 64)
		if err != nil {
			http.Error(w, "invalid after parameter", http.StatusBadRequest)
			return
		}
		after = v
	}
	if limitStr != "" {
		v, err := strconv.Atoi(limitStr)
		if err != nil || v < 0 {
			http.Error(w, "invalid limit parameter", http.StatusBadRequest)
			return
		}
		if v == 0 || v > maxAgentEventsLimit {
			v = maxAgentEventsLimit
		}
		limit = v
	}

	// Remote node proxy parity with /api/sessions/events. A peer binary that
	// predates the feature returns "unknown method"; degrade to 404 so the UI
	// shows "no recorded internals" instead of a 502.
	if nodeID := q.Get("node"); nodeID != "" && nodeID != "local" {
		nc, ok := h.nodeAccess.LookupNode(w, nodeID)
		if !ok {
			return
		}
		entries, err := nc.FetchEvents(r.Context(), key, after)
		_ = entries
		if err != nil {
			if contracts.IsUnknownRPCMethodErr(err) {
				http.Error(w, "unknown task", http.StatusNotFound)
				return
			}
			slog.Warn("remote fetch agent_events failed", "node", nodeID, "key", key, "err", err)
			http.Error(w, "upstream error", http.StatusBadGateway)
			return
		}
		// Remote peers do not yet expose agent_events fan-out: graceful 404.
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}

	if tr, st := h.workflowAgent(key, taskID); st != session.TranscriptNone {
		h.serveWorkflowAgent(w, taskID, tr, st, after, limit)
		return
	}

	linker := h.linkerForSession(key)
	if linker == nil {
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}

	info, ok := linker.QueryOrResolveFast(taskID)
	if !ok {
		// Linker context not yet installed (awaiting first live init event):
		// tell the client to retry; switchAgentView bounds the retry loop.
		writePending(w)
		return
	}
	if info.InternalAgentID == "" || info.JSONLPath == "" {
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}

	// Defence in depth at the HTTP boundary: JSONLPath must be under the
	// allowed root (SeedFromHistory already validates cli-side). An empty
	// allowedRoot fails closed to 404: jsonlPathUnderAllowedRoot rejects it.
	if !jsonlPathUnderAllowedRoot(info.JSONLPath, h.allowedRoot) {
		slog.Warn("agent_events: JSONLPath outside allowed root, rejecting",
			"path", info.JSONLPath, "allowed_root", h.allowedRoot)
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}

	writeTranscriptPage(w, subagent.NewTranscriptReader(info.JSONLPath), info.JSONLPath, after, limit)
}

// serveWorkflowAgent answers for a workflow agent the board knows: 202
// until its run dir is resolved and its transcript has a first line, 404
// unless that is a regular file whose first line names the agent and the
// run dir's session; then a page read through the fd that was checked.
func (h *Handler) serveWorkflowAgent(w http.ResponseWriter, agentID string, tr session.AgentTranscript, st session.TranscriptStatus, after int64, limit int) {
	if st == session.TranscriptPending {
		writePending(w)
		return
	}
	if !jsonlPathUnderAllowedRoot(tr.Path, h.allowedRoot) {
		slog.Warn("agent_events: workflow transcript outside allowed root, rejecting", "path", tr.Path, "allowed_root", h.allowedRoot)
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}
	f, pending, err := subagent.OpenAgentTranscript(tr.Open, tr.RunSessionID, agentID)
	switch {
	case pending:
		writePending(w)
		return
	case err != nil:
		slog.Debug("agent_events: workflow transcript refused", "path", tr.Path, "err", err)
		http.Error(w, "unknown task", http.StatusNotFound)
		return
	}
	writeTranscriptPage(w, subagent.NewTranscriptReaderFrom(tr.Path, f, tr.Open, subagent.ReaderOpts{StripHarnessFraming: true}), tr.Path, after, limit)
}

// writePending is the 202 agent_view.js retries on, bounded.
func writePending(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(`{"status":"pending"}`))
}

// writeTranscriptPage writes the entries of reader (closed here) at or
// after the after millisecond, at most limit.
func writeTranscriptPage(w http.ResponseWriter, reader *subagent.TranscriptReader, path string, after int64, limit int) {
	defer reader.Close()
	// Re-admit the `after` millisecond (as /api/sessions/events): consecutive
	// transcript lines can share a timestamp, so a strict `>` cursor lost
	// siblings cut off by the previous limit; agent_view.js dedups (#2432).
	entries, err := reader.Read(clievent.SinceInclusive(after), limit)
	if err != nil {
		if os.IsNotExist(err) {
			// CLI may have pruned the jsonl (e.g. /new on the parent): 404 → "no record" toast.
			http.Error(w, "unknown task", http.StatusNotFound)
			return
		}
		slog.Warn("agent_events: transcript read failed", "path", path, "err", err)
		http.Error(w, "transcript read error", http.StatusInternalServerError)
		return
	}
	if entries == nil {
		// Must serialise as `[]`, not `null`: agent_view.js treats a falsy body
		// as "no data" and never subscribes to the live feed.
		entries = []clievent.EventEntry{}
	}
	httputil.WriteJSON(w, clievent.ForWire(entries))
}

func (h *Handler) HandleToolResult(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("key")
	if err := sessionkey.ValidateSessionKey(key); err != nil {
		http.Error(w, "invalid key parameter", http.StatusBadRequest)
		return
	}
	rel := q.Get("path")
	if !toolResultPathRe.MatchString(rel) {
		http.Error(w, "invalid path parameter", http.StatusBadRequest)
		return
	}

	if nodeID := q.Get("node"); nodeID != "" && nodeID != "local" {
		// Tool-result fetches do not cross nodes (file lives on the node that
		// ran the CLI); 404 is the contract.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	linker := h.linkerForSession(key)
	if linker == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	root := linker.ProjectSessionDir()
	if root == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	cleaned := filepath.Clean(rel)
	if !strings.HasPrefix(cleaned, "tool-results/") {
		http.Error(w, "invalid path parameter", http.StatusBadRequest)
		return
	}
	abs := filepath.Join(root, filepath.FromSlash(cleaned))
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Resolve root like the leaf so the prefix check is consistent (macOS /private).
	if resolvedRoot, err := filepath.EvalSymlinks(root); err == nil {
		root = resolvedRoot
	}
	toolResultsRoot := filepath.Join(root, "tool-results")
	if !strings.HasPrefix(resolved, toolResultsRoot+string(filepath.Separator)) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// O_NOFOLLOW open so the streamed bytes come from the inode validated via
	// Fstat below (closes the symlink-swap TOCTOU after EvalSymlinks). Every
	// open error folds to 404 so "missing" and "escape attempt" look identical.
	f, err := dashproject.OpenWorkspaceFile(resolved)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	// Fstat the fd so size/IsDir reflect the inode we read, not a swapped name.
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if info.Size() > toolResultMaxBytes {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.Copy(httputil.DownloadWriter(w), f); err != nil {
		slog.Debug("tool_result: copy truncated", "err", err)
	}
}

// Deps bundles all wiring for New.
type Deps struct {
	Router     SessionLookup
	NodeAccess NodeAccessor
	// ProjectsRoot is claudefs.ResolvedProjectsRoot of the server's Claude
	// dir, the same root the WS agent tailer checks against. There is no
	// default: "" makes every transcript read fail closed.
	ProjectsRoot string
}

// New constructs a Handler; every transcript path it serves must sit under
// d.ProjectsRoot.
func New(d Deps) *Handler {
	return &Handler{
		router:      d.Router,
		nodeAccess:  d.NodeAccess,
		allowedRoot: d.ProjectsRoot,
	}
}

// ProjectsRoot is the root transcript paths are checked against.
func (h *Handler) ProjectsRoot() string { return h.allowedRoot }

// jsonlPathUnderAllowedRoot checks that p is strictly beneath root after
// resolving p's nearest existing ancestor, by osutil.PathContainedInRoot —
// the verdict the WS agent tailer reaches, case-insensitive filesystems
// included. An empty root fails safe.
func jsonlPathUnderAllowedRoot(p, root string) bool {
	if root == "" {
		return false
	}
	abs := filepath.Clean(p)
	if !filepath.IsAbs(abs) {
		return false
	}
	// Resolve the nearest existing ancestor so a not-yet-written jsonl (CLI
	// emits the path before the first write) still resolves through symlinks.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	} else {
		cur := abs
		tail := ""
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				// Filesystem root reached: keep the unresolved lexical path.
				break
			}
			base := filepath.Base(cur)
			if tail == "" {
				tail = base
			} else {
				tail = filepath.Join(base, tail)
			}
			cur = parent
			if resolved, err2 := filepath.EvalSymlinks(cur); err2 == nil {
				abs = filepath.Join(resolved, tail)
				break
			}
		}
	}
	// Asking about the parent makes the check strict: root itself is
	// rejected, also when it is spelled in a different case.
	return osutil.PathContainedInRoot(filepath.Dir(abs), root)
}

// SessionLookup is the *session.Router surface agentevents reads: the live
// session behind a key.
type SessionLookup interface {
	SessionFor(key string) *session.ManagedSession
}
