package planner

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// What the user says to a line of work (planner RFC §15.24 ②, D145):
//
//	POST /api/planner/fronts/send  {"id": "<line>", "text": "...",
//	                                "file_ids": [...]}
//	                               {"key": "<session>", "text": "...",
//	                                "file_ids": [...]}
//
// send_id, with either, names the message in the send_error frame that
// tells of its failing once it was taken.
//
// With id the gateway picks the session, with no model in between: the
// line's sessions the most recently active first, the first one a message
// reaches — in the router as it is, or put away with what resuming it
// needs, which is reopened first. With none, the words go to the Planner
// with the line named (agent.SendFront): the user's own message, on which
// it dispatches a session under the line or answers; the words are journaled
// under the line (front.Store.Handed), so its conversation keeps showing
// them. With key the words go
// to that session, one the Planner dispatched or one the user opened that
// the gateway observes (the reply box of a "要你处理" card), reopened first
// when put away; there is no line to hand to the Planner, so a session that
// cannot be reached is refused.
//
// A session marked done that the user speaks to is in progress again. The
// text goes as the words it is: a leading /new or /clear resets nothing.
// 202 {"status": "accepted" | "queued", "route": "sent" | "reopened" |
// "handed", "key": the session it went to (planner:main when handed)}.
//
// Like the ledger's edit it is taken from any page past the /api/* auth and
// is among a node's `api` routes (D153): the primary's page speaks to a
// node's line as that node's own does. The uploads a message names are in
// the store of the machine that took them, so one forwarded carries none
// (the primary refuses it, server.handleRemoteAPI).

// Routes of a message to a line: where it went.
const (
	routeSent     = "sent"     // to a session in the router
	routeReopened = "reopened" // to a session put away, reopened first
	routeHanded   = "handed"   // to the Planner, the line named
)

// maxFrontText caps the text, the session send's cap.
const maxFrontText = 1 << 20

// SetReopen wires what puts a session put away back under its key
// (planner/reap.Reaper.Reopen); nil leaves the ones put away unreachable.
func (h *Handler) SetReopen(reopen func(ctx context.Context, key string) error) { h.reopen = reopen }

// HandleFrontSend takes what the user says to a line of work, or to one
// session of the Planner's page.
func (h *Handler) HandleFrontSend(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var req struct {
		ID      string   `json:"id"`
		Key     string   `json:"key"`
		Text    string   `json:"text"`
		FileIDs []string `json:"file_ids"`
		SendID  string   `json:"send_id"`
	}
	if err := httputil.DecodeJSONBody(r, &req); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	switch {
	case (req.ID == "") == (req.Key == ""):
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "id 和 key 要给一个，也只给一个"})
		return
	case req.ID != "" && !front.ValidID(req.ID):
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "id 不是工作线的 id"})
		return
	case req.Key != "" && sessionkey.ValidateSessionKey(req.Key) != nil:
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid key"})
		return
	case req.SendID != "" && !node.ValidTurnID(req.SendID):
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid send_id"})
		return
	case strings.TrimSpace(req.Text) == "" && len(req.FileIDs) == 0:
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "text or files required"})
		return
	case len(req.Text) > maxFrontText:
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "text too long"})
		return
	}

	board := h.board()
	if req.Key != "" {
		if !board.IsSession(req.Key) {
			httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "这个会话不是 Planner 派出的，也不在观察中"})
			return
		}
		key, route := h.reach(r.Context(), board.Reach([]string{req.Key}))
		if key == "" {
			httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": "这个会话已经不在了，消息送不到"})
			return
		}
		h.deliver(w, r, board, key, route, req.Text, req.FileIDs, req.SendID)
		return
	}

	if h.fronts == nil {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "no ledger"})
		return
	}
	f, ok := h.fronts.Get(req.ID)
	if !ok {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "没有这条工作线"})
		return
	}
	if key, route := h.reach(r.Context(), board.FrontReach(f)); key != "" {
		h.deliver(w, r, board, key, route, req.Text, req.FileIDs, req.SendID)
		return
	}
	// None of its sessions takes a message: the Planner does, with the
	// line named.
	if h.agent == nil {
		writeErr(w, agent.ErrOff, false)
		return
	}
	images, rollback, consumed, ok := h.takeFiles(w, r, req.FileIDs)
	if !ok {
		return
	}
	if err := h.agent.SendFront(req.Text, agent.FrontRef{ID: f.ID, Name: f.Name}, images); err != nil {
		if rollback != nil {
			rollback()
		}
		writeErr(w, err, consumed)
		return
	}
	// No session's record holds these words: the line's own does.
	h.fronts.Handed(f.ID, req.Text)
	httputil.WriteJSONStatus(w, http.StatusAccepted, map[string]string{"status": "accepted", "route": routeHanded, "key": sessionkey.PlannerMainKey})
}

// reach picks from sessions, the most recently active first, the first one
// a message reaches, and says how: in the router (routeSent), or put away
// and reopened for it (routeReopened). One whose reopening fails keeps its
// record (planner/reap) and the next is tried. "" when none does.
//
// sessions were read before any of this: one listed as put away may be back
// in the router by now, reopened for another message to the line while this
// one waited its turn at the reaper. So a reopening that fails asks the
// router once more before the session is passed over — two messages said
// one after the other go to the same session.
func (h *Handler) reach(ctx context.Context, sessions []task.FrontSession) (key, route string) {
	if h.sessions == nil {
		return "", ""
	}
	for _, s := range sessions {
		switch {
		case s.Live:
			if h.sessions.Reach(s.Key) == nil {
				return s.Key, routeSent
			}
		case s.Reopen && h.reopen != nil:
			// Not the request's context: the reopening checks the session's
			// worktrees out again, and a page that gave up waiting must not
			// leave them half made under a session that is back.
			err := h.reopen(context.WithoutCancel(ctx), s.Key)
			back := h.sessions.Reach(s.Key) == nil
			switch {
			case err == nil && back:
				return s.Key, routeReopened
			case back:
				return s.Key, routeSent
			case err != nil:
				slog.Info("front send: put-away session not reopened", "key", sessionkey.SanitizeLogAttr(s.Key), "err", err)
			}
		}
	}
	return "", ""
}

// deliver sends the user's words to session key and answers by route. A
// task marked done goes back to 进行中 once the send is taken, not before:
// a send refused (uploads that expired, a session too busy) leaves the task
// as it was.
func (h *Handler) deliver(w http.ResponseWriter, r *http.Request, board *task.Board, key, route, text string, fileIDs []string, sendID string) {
	status, ok := h.sessions.Deliver(w, r, key, text, fileIDs, sendID)
	if !ok {
		return
	}
	if err := board.Spoken(key); err != nil {
		slog.Warn("front send: task not set back to doing", "key", sessionkey.SanitizeLogAttr(key), "err", err)
	}
	httputil.WriteJSONStatus(w, http.StatusAccepted, map[string]string{"status": status, "route": route, "key": key})
}

// takeFiles resolves a message to the Planner's file_ids (Files). A Planner
// switched off is refused before the uploads are consumed, so they stay for
// a retry; past the take a refusal says files_consumed and the page drops
// its chips. On ok=false the response is written.
func (h *Handler) takeFiles(w http.ResponseWriter, r *http.Request, ids []string) (images []clievent.Attachment, rollback func(), consumed, ok bool) {
	if len(ids) == 0 {
		return nil, nil, false, true
	}
	switch st := h.agent.Status(); {
	case !st.Enabled:
		writeErr(w, agent.ErrOff, false)
		return nil, nil, false, false
	case st.Stopped:
		writeErr(w, agent.ErrStopped, false)
		return nil, nil, false, false
	}
	if h.files == nil {
		httputil.WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "uploads not configured"})
		return nil, nil, false, false
	}
	images, rollback, ok = h.files.Take(w, r, ids)
	return images, rollback, true, ok
}
