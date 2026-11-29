// Package planner hosts the dashboard endpoints of the global Planner
// (internal/planner/agent, docs/rfc/planner.md §15.1):
//
//	GET  /api/planner        status: planner.enabled, the stop switch, the session
//	POST /api/planner/state  {"stopped": bool} — the runtime "停用 Planner" switch
//	POST /api/planner/send   {"text": "...", "ref": "<session key>",
//	                         "file_ids": [...]} — a message to the Planner (ref:
//	                         a session handed over with it; file_ids: uploads
//	                         from /api/sessions/upload, as a session send's),
//	                         the gateway's snapshot before it and a receipt
//	GET  /api/planner/briefs the latest morning briefs, newest first (?limit=)
//	GET  /api/planner/notes  the gateway's journaled notes in the conversation
//	                         (due reminders, dispatch outcomes), oldest first
//	POST /api/planner/memory/forget {"workspace": "...", "name": "..."} —
//	                         takes back a memory a remember block kept
//	                         (§15.12 ⑧): its file and its MEMORY.md line
//	GET  /api/planner/lookup ?run=<id> — one web lookup's record (§15.12 ⑨):
//	                         the question, the answer with its sources, or
//	                         why it failed, for the query card
//	POST /api/planner/aside  {"key": "<dashboard session key>", "title": "..."} —
//	                         notes in the conversation that the user opened
//	                         that session as an aside chat (单独聊, §15.14 ⑥)
//	POST /api/planner/aside/end {"key": "<dashboard session key>"} — ends
//	                         that aside chat: put away to the history,
//	                         its event log kept (Router.Archive)
//	GET  /api/planner/fronts/talk ?id=<line> — the conversation of one
//	                         line of work: its sessions' milestones merged
//	                         by time (fronts_talk.go)
//	POST /api/planner/fronts/send {"id" | "key", "text", "file_ids"} — what
//	                         the user says to a line, or to one session of
//	                         the page, only straight from loopback
//	                         (fronts_send.go)
//	POST /api/scout/run      a scout run now, outside the schedule (§15.6);
//	                         202 with the run ID, the record lands in
//	                         <state root>/planner/scout/runs
//	POST /api/planner/patrol/run {"workspace": "<ID or name>"} — a deep
//	                         check of that workspace now (patrol.go)
//	POST /api/planner/patrol/decide {"ref", "choice"} or {"workspace",
//	                         "choice": "mute_ws"} — the user's say on a
//	                         finding or a workspace's patrol, only
//	                         straight from loopback (patrol.go)
//
// All sit behind the /api/* auth middleware.
package planner

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/brief"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/patrol"
	"github.com/naozhi/naozhi/internal/planner/reader"
	"github.com/naozhi/naozhi/internal/planner/scout"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// Handler serves the endpoints over an *agent.Agent; a nil agent answers
// every request as planner.enabled off. The briefs do not depend on the
// Planner: they are listed whether it is on or not.
type Handler struct {
	agent  *agent.Agent
	briefs *brief.Briefer
	scout  *scout.Scout
	files  Files
	// lookups are the Planner's web lookups (SetLookups).
	lookups *reader.Reader
	// archive puts a session away to the history (SetArchive).
	archive func(key string) bool
	// fronts is the ledger of the user's lines of work (SetFronts).
	fronts *front.Store
	// patrol is the project patrol (SetPatrol).
	patrol *patrol.Patrol
	// tasks, notes, sessions and reopen serve the conversation of a line
	// of work (SetTasks, SetNotes, SetSessions, SetReopen).
	tasks    *task.Board
	notes    *note.Notes
	sessions Sessions
	reopen   func(ctx context.Context, key string) error
	// now is the clock a line's conversation marks its answers by; nil is
	// time.Now.
	now func() time.Time
}

// New returns a Handler for a, b, sc and files (any nil when not built; with
// no files a message carrying file_ids is refused).
func New(a *agent.Agent, b *brief.Briefer, sc *scout.Scout, files Files) *Handler {
	return &Handler{agent: a, briefs: b, scout: sc, files: files}
}

// Brief list sizes: the default and the most one request returns.
const (
	briefsDefault = 7
	briefsMax     = 14
)

// HandleBriefs lists the latest morning briefs, newest first.
func (h *Handler) HandleBriefs(w http.ResponseWriter, r *http.Request) {
	limit := briefsDefault
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = min(n, briefsMax)
	}
	out := []brief.Brief{}
	if h.briefs != nil {
		out = h.briefs.Recent(limit)
	}
	httputil.WriteJSON(w, map[string]any{"briefs": out})
}

// HandleNotes lists the gateway's notes in the Planner conversation; the
// page merges them into the event stream, whose history a restart drops.
func (h *Handler) HandleNotes(w http.ResponseWriter, _ *http.Request) {
	out := []agent.Note{}
	if h.agent != nil {
		var err error
		if out, err = h.agent.Notes(); err != nil {
			slog.Warn("planner notes: journal read incomplete", "err", err)
		}
	}
	httputil.WriteJSON(w, map[string]any{"notes": out})
}

// HandleStatus reports the Planner's switch and session.
func (h *Handler) HandleStatus(w http.ResponseWriter, _ *http.Request) {
	if h.agent == nil {
		httputil.WriteJSON(w, agent.Status{Key: agent.Key})
		return
	}
	httputil.WriteJSON(w, h.agent.Status())
}

// HandleState flips the runtime stop switch.
func (h *Handler) HandleState(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, httputil.MaxRequestBodyBytes)
	var req struct {
		Stopped *bool `json:"stopped"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil || req.Stopped == nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "stopped is required"})
		return
	}
	if h.agent == nil {
		writeErr(w, agent.ErrOff, false)
		return
	}
	if err := h.agent.SetStopped(*req.Stopped); err != nil {
		writeErr(w, err, false)
		return
	}
	httputil.WriteJSON(w, h.agent.Status())
}

// HandleSend takes a message to the Planner. 202 once the turn is accepted;
// the receipt and the answer arrive on the planner:main event stream.
func (h *Handler) HandleSend(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var req struct {
		Text string `json:"text"`
		// Ref is a local session key handed over with the text (交给 Planner).
		Ref string `json:"ref"`
		// FileIDs are the composer's uploads, as in a session send.
		FileIDs []string `json:"file_ids"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if req.Ref != "" && sessionkey.ValidateSessionKey(req.Ref) != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid ref"})
		return
	}
	if h.agent == nil {
		writeErr(w, agent.ErrOff, false)
		return
	}
	images, rollback, consumed, ok := h.takeFiles(w, r, req.FileIDs)
	if !ok {
		return
	}
	if err := h.agent.Send(req.Text, req.Ref, images); err != nil {
		if rollback != nil {
			rollback()
		}
		writeErr(w, err, consumed)
		return
	}
	httputil.WriteJSONStatus(w, http.StatusAccepted, map[string]string{"status": "accepted", "key": agent.Key})
}

// HandleForget takes back a memory the Planner's remember block kept: 200
// once gone, 404 when there is none (taken back already, or never kept),
// 409 for one the gateway did not write.
func (h *Handler) HandleForget(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, httputil.MaxRequestBodyBytes)
	var req struct {
		Workspace string `json:"workspace"`
		Name      string `json:"name"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil || req.Workspace == "" || !agent.ValidMemoryName(req.Name) {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "workspace and a valid name are required"})
		return
	}
	if h.agent == nil || !h.agent.Enabled() {
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": agent.ErrOff.Error()})
		return
	}
	err := h.agent.Forget(req.Workspace, req.Name)
	switch {
	case err == nil:
		httputil.WriteJSON(w, map[string]string{"status": "forgotten"})
	case errors.Is(err, agent.ErrNoMemory):
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, agent.ErrNotPlanners):
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		slog.Warn("planner: take back a memory", "err", err)
		httputil.WriteJSONStatus(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	}
}

// HandleAside notes an aside chat (单独聊, §15.14 ⑥, D117) in the
// conversation: the line names the session for the page to open it again,
// and is never sent to the CLI, so the chat stays out of the Planner's
// context. Only a dashboard session can be one: the page opens it as an
// ordinary session (default workspace, agent and model), never a Planner,
// dispatched or IM one.
func (h *Handler) HandleAside(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, httputil.MaxRequestBodyBytes)
	var req struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !asideKey(req.Key) {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "单独聊只能是看板上的会话"})
		return
	}
	note := agent.AsideNote(req.Key, req.Title)
	if note == "" {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "title is required"})
		return
	}
	if h.agent == nil || !h.agent.Enabled() {
		writeErr(w, agent.ErrOff, false)
		return
	}
	h.agent.Note(note)
	httputil.WriteJSON(w, map[string]string{"status": "noted"})
}

// asideKey reports whether key can be an aside chat: only a dashboard
// session, the page opens it as an ordinary one.
func asideKey(key string) bool {
	return strings.HasPrefix(key, sessionkey.DashboardPlatform+":") && strings.Count(key, ":") == 3 && sessionkey.ValidateSessionKey(key) == nil
}

// SetArchive gives the handler what puts a session away to the history,
// keeping its event log so it resumes under its key (nil: 结束 is refused).
func (h *Handler) SetArchive(archive func(key string) bool) {
	if h != nil {
		h.archive = archive
	}
}

// HandleAsideEnd ends an aside chat (结束, §15.14 ⑥): put away to the
// history as planner/reap puts a task away, not removed as the sidebar's 移除
// does, so its images and question cards stay and it can be reopened from
// the history under its key, where the Planner's line about it points.
func (h *Handler) HandleAsideEnd(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, httputil.MaxRequestBodyBytes)
	var req struct {
		Key string `json:"key"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !asideKey(req.Key) {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "单独聊只能是看板上的会话"})
		return
	}
	if h.archive == nil {
		httputil.WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "不能收起会话"})
		return
	}
	if !h.archive(req.Key) {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "这个会话已不在会话列表里"})
		return
	}
	httputil.WriteJSON(w, map[string]string{"status": "ended"})
}

// HandleScoutRun starts a scout run now. 409 while one runs or when the
// scout is off.
func (h *Handler) HandleScoutRun(w http.ResponseWriter, _ *http.Request) {
	if h.scout == nil {
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": scout.ErrOff.Error()})
		return
	}
	id, err := h.scout.Trigger()
	if err != nil {
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	httputil.WriteJSONStatus(w, http.StatusAccepted, map[string]string{"status": "accepted", "run": id})
}

// SetLookups gives the handler the web lookups GET /api/planner/lookup
// reads (nil: none).
func (h *Handler) SetLookups(r *reader.Reader) {
	if h != nil {
		h.lookups = r
	}
}

// HandleLookup is one lookup's record (?run=<id>), for the query card: the
// question, the answer and its sources, or why it failed.
func (h *Handler) HandleLookup(w http.ResponseWriter, r *http.Request) {
	run, ok := h.lookups.Get(r.URL.Query().Get("run"))
	if !ok {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "没有这次查询的记录"})
		return
	}
	run.Why, run.Tools, run.Shift = "", nil, ""
	httputil.WriteJSON(w, run)
}

// writeErr maps the agent's errors to statuses; their text is user-facing.
// consumed says the message's uploads were already taken (files_consumed,
// as a session send reports it), so the page must not retry with them.
func writeErr(w http.ResponseWriter, err error, consumed bool) {
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, agent.ErrOff), errors.Is(err, agent.ErrStopped):
		status = http.StatusConflict
	case errors.Is(err, agent.ErrEmpty), errors.Is(err, agent.ErrTooLong):
		status = http.StatusBadRequest
	case errors.Is(err, agent.ErrNoRef):
		status = http.StatusNotFound
	case errors.Is(err, agent.ErrNotReady):
	default:
		slog.Warn("planner send failed", "err", err)
	}
	body := map[string]any{"error": err.Error()}
	if consumed {
		body["files_consumed"] = true
	}
	httputil.WriteJSONStatus(w, status, body)
}
