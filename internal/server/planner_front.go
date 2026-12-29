// planner_front.go — what the conversation of a line of work
// (GET /api/planner/fronts/talk, POST /api/planner/fronts/send,
// internal/dashboard/ext/planner) needs of the router and the send engine.
package server

import (
	"context"
	"log/slog"
	"math"
	"net/http"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/ctxutil"
	dashplanner "github.com/naozhi/naozhi/internal/dashboard/ext/planner"
	dashsession "github.com/naozhi/naozhi/internal/dashboard/session"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// What a message to a session of a line is refused with: the session could
// not take it, or left the router after it was picked.
const (
	errFrontBusy = "会话忙或服务正在关闭，消息没有送达"
	errFrontGone = "这个会话刚刚不在了，消息没有送达"
)

// frontSessions is dashplanner.Sessions: the sessions of a line of work read
// from the router or, once put away, from the event log kept for them, and
// the user's words sent to one on the dashboard's own send path.
type frontSessions struct {
	s *Server
	// putAway reads the record of a session put away; nil reads none.
	putAway dashsession.PutAwaySource
}

// Record reads key's record. The latest entries of a session put away are
// asked for as the ones before the end of time: the paged read seeks by the
// log's index where the latest-N read scans the whole log.
func (f frontSessions) Record(ctx context.Context, key string, since int64, limit int) (dashplanner.Record, bool) {
	if f.s.router != nil {
		if sess := f.s.router.SessionFor(key); sess != nil {
			rec := dashplanner.Record{Running: sess.State() == cli.StateRunning.String()}
			if since > 0 {
				rec.Entries = sess.EventEntriesSince(clievent.SinceInclusive(since))
			} else {
				rec.Entries, rec.More = sess.EventPageBeforeCtx(ctx, 0, limit)
			}
			return rec, true
		}
	}
	if f.putAway == nil {
		return dashplanner.Record{}, false
	}
	entries, more, ok := f.putAway.Events(ctx, key, math.MaxInt64, limit)
	if !ok {
		return dashplanner.Record{}, false
	}
	if since > 0 {
		// A record put away no longer grows; what a caller catching up
		// has not seen of it is its tail.
		i := 0
		for i < len(entries) && entries[i].Time < since {
			i++
		}
		entries, more = entries[i:], false
	}
	return dashplanner.Record{Entries: entries, More: more}, true
}

// Reach is Server.RelayTarget: the sessions a relayed decision may reach are
// the ones the user's own words may.
func (f frontSessions) Reach(key string) error { return f.s.RelayTarget(key) }

// Deliver mirrors handleSend's local branch for a key the caller picked:
// the uploads taken and persisted into the session's workspace, then the
// send, its text plain (sendParams.Plain). One that names no send_id (made on
// a primary's page, which no send_error of this node reaches) is run as a
// relayed send (relaySendOnce): the session is started before the answer, its
// failure to start being the refusal, and a turn that fails is written in its
// record.
func (f frontSessions) Deliver(w http.ResponseWriter, r *http.Request, key, text string, fileIDs []string, sendID string) (string, bool) {
	s := f.s
	if s.hub == nil || s.hub.engine == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": errPlannerNoEngine.Error()})
		return "", false
	}
	e := s.hub.engine
	// Before the uploads are taken: a send to a key the router does not
	// hold would create an ordinary session under it, without its context.
	// RelayTarget's own words are written for the Planner; the user is told
	// in theirs.
	if err := s.RelayTarget(key); err != nil {
		slog.Info("front send: session not in reach", "key", sessionkey.SanitizeLogAttr(key), "err", err)
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": errFrontGone})
		return "", false
	}
	consumed := len(fileIDs) > 0
	var images []clievent.Attachment
	rollback := func() {}
	if consumed {
		taken, owner, ok := takeUploads(w, r, s.uploadStore, s.auth, s.auth.TrustedProxy, fileIDs)
		if !ok {
			return "", false
		}
		images = taken
		if hasPersistableAttachment(images) {
			ws, err := e.resolveAttachmentWorkspace(key, "")
			if err != nil {
				slog.Warn("front send: attachment workspace validation failed", "key", sessionkey.SanitizeLogAttr(key), "err", err)
				writeSendError(w, http.StatusBadRequest, "invalid workspace", true)
				return "", false
			}
			resolved, rb, perr := persistFileRefs(ws, images, key, owner)
			if perr != nil {
				writeSendError(w, perr.status, perr.msg, true)
				return "", false
			}
			images, rollback = resolved, rb
		}
	}
	p := sendParams{Key: key, Text: text, Images: images, Plain: true,
		TraceID: osutil.SanitizeForLog(ctxutil.TraceID(r.Context()), 128)}
	origin := e.httpOrigin(key, sendID)
	var err error
	if sendID == "" {
		origin = &relayOrigin{dashOrigin: dashOrigin{key: key, opts: e.sessionOptsFor}, sessions: e.router}
		_, _, err = e.router.GetOrCreate(r.Context(), key, e.sessionOptsFor(key))
	}
	var status sendAckStatus
	if err == nil {
		_, status, err = e.sessionSend(p, origin)
	}
	switch {
	case err != nil:
		rollback()
		slog.Warn("front send rejected", "key", sessionkey.SanitizeLogAttr(key), "err", err)
		writeSendError(w, http.StatusForbidden, asyncErrorMessage(err), consumed)
		return "", false
	case status == sendAckBusy:
		rollback()
		writeSendError(w, http.StatusServiceUnavailable, errFrontBusy, consumed)
		return "", false
	}
	return string(status), true
}
