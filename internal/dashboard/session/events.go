package session

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	sessionpkg "github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/node"
)

// eventsBefore returns the entries strictly older than the `before` cursor
// (unix ms), preserving the input's chronological order. Always returns a
// non-nil slice so an exhausted page serialises as [] rather than null.
func eventsBefore(entries []clievent.EventEntry, before int64) []clievent.EventEntry {
	out := make([]clievent.EventEntry, 0, len(entries))
	for _, e := range entries {
		if e.Time < before {
			out = append(out, e)
		}
	}
	return out
}

// setHasMore writes the X-Events-Has-More header ("1"/"0"); an absent header
// means a legacy server or a relay path that cannot tell.
func setHasMore(w http.ResponseWriter, hasMore bool) {
	if hasMore {
		w.Header().Set("X-Events-Has-More", "1")
	} else {
		w.Header().Set("X-Events-Has-More", "0")
	}
}

// ignoredCursor reports whether a `before` answer holds an entry at or after
// the cursor: the peer served its memory log instead of a page, so history
// older than that log is on the node but out of reach through it.
func ignoredCursor(entries []clievent.EventEntry, before int64) bool {
	for _, e := range entries {
		if e.Time >= before {
			return true
		}
	}
	return false
}

// setMemoryOnly writes X-Events-Paging: memory-only, telling the client that
// has-more covers only the node's memory log and an upgraded node would page
// further.
func setMemoryOnly(w http.ResponseWriter) {
	w.Header().Set("X-Events-Paging", "memory-only")
}

// HandleEvents serves GET /api/sessions/events?key=&node=&after=&before=&limit=.
// `after` (ms) is an incremental fetch with Time >= after (watermark re-admitted,
// #2456; client dedups by uuid); `before` (ms) pages strictly older entries,
// newest `limit` of them in chronological order; `limit` alone sizes the
// initial page. The initial and `before` pages set X-Events-Has-More. `after`
// wins over `before`; no params returns full history.
func (h *Handlers) HandleEvents(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		http.Error(w, "missing key parameter", http.StatusBadRequest)
		return
	}
	// Same gate as the reverse-RPC fetch_events handler: rejects multi-KB or
	// control-byte keys before they reach slog attrs; also caps length at
	// MaxSessionKeyBytes.
	if err := sessionkey.ValidateSessionKey(key); err != nil {
		http.Error(w, "invalid key parameter", http.StatusBadRequest)
		return
	}

	q := r.URL.Query()
	afterStr := q.Get("after")
	beforeStr := q.Get("before")
	limitStr := q.Get("limit")

	var (
		after  int64
		before int64
		limit  int
	)
	if afterStr != "" {
		v, err := strconv.ParseInt(afterStr, 10, 64)
		if err != nil {
			http.Error(w, "invalid after parameter", http.StatusBadRequest)
			return
		}
		after = v
	}
	if beforeStr != "" {
		v, err := strconv.ParseInt(beforeStr, 10, 64)
		if err != nil {
			http.Error(w, "invalid before parameter", http.StatusBadRequest)
			return
		}
		before = v
	}
	if limitStr != "" {
		v, err := strconv.Atoi(limitStr)
		if err != nil || v < 0 {
			http.Error(w, "invalid limit parameter", http.StatusBadRequest)
			return
		}
		if v > maxEventsPageLimit {
			v = maxEventsPageLimit
		}
		limit = v
	}

	// Remote node proxy. The initial and `before` pages are asked of the node
	// as pages; an older peer answers with its whole log (no has-more), which
	// is paginated here as the local branch would.
	nodeID := q.Get("node")
	if nodeID != "" && nodeID != "local" {
		nc, ok := h.deps.NodeAccess.LookupNode(w, nodeID)
		if !ok {
			return
		}
		if afterStr == "" && (beforeStr != "" || limit > 0) {
			h.remoteEventsPage(w, r, nc, nodeID, key, before, limit, beforeStr != "")
			return
		}
		entries, err := nc.FetchEvents(r.Context(), key, after)
		if err != nil {
			slog.Warn("remote fetch events failed", "node", nodeID, "key", key, "err", err)
			http.Error(w, "upstream error", http.StatusBadGateway)
			return
		}
		// Page cap so legacy peers still yield a consistent-size payload.
		if limit > 0 && len(entries) > limit {
			entries = entries[len(entries)-limit:]
		}
		httputil.WriteJSON(w, clievent.ForWire(entries))
		return
	}

	// Local
	sess := h.deps.Router.SessionFor(key)
	if sess == nil && h.deps.Scheduler != nil && h.deps.Scheduler.EnsureStub(key) {
		// Cron stubs torn down by sidebar "×" are lazily rebuilt on next click so
		// polling (WS-down) clients don't get a permanent 404 until the next tick.
		sess = h.deps.Router.SessionFor(key)
	}
	if sess == nil {
		if h.putAwayEvents(w, r, key, afterStr != "", before, limit) {
			return
		}
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	var entries []clievent.EventEntry
	switch {
	case afterStr != "":
		entries = sess.EventEntriesSince(clievent.SinceInclusive(after))
		if limit > 0 && len(entries) > limit {
			// Preserve the newest on a full catch-up so the client doesn't
			// miss events it just streamed through.
			entries = entries[len(entries)-limit:]
		}
	case beforeStr == "" && limit > 0:
		// Initial page (limit only): visible-aware read mirroring the WS
		// subscribe handshake, so a tail-N of internal-only events (agent team)
		// doesn't render the blank "该会话最近仅有 agent 活动" placeholder.
		visTarget := limit
		if visTarget > sessionpkg.DefaultVisibleTarget {
			visTarget = sessionpkg.DefaultVisibleTarget
		}
		// maxTotal=0 lets the reader use its own ceiling (ring size) so visible
		// bubbles beyond `limit` under an internal flood still surface.
		// X-Events-Has-More mirrors the WS "history" has_more field; it rides a
		// header so the bare-array body contract holds. Always set ("0"/"1") on
		// this branch; an absent header means legacy server / remote relay.
		var hasMore bool
		entries, hasMore = sess.EventInitialPageCtx(r.Context(), visTarget, 0)
		setHasMore(w, hasMore)
	case beforeStr != "":
		pageLimit := limit
		if pageLimit == 0 {
			pageLimit = maxEventsPageLimit
		}
		// "Load earlier": a plain time-ordered page — the visible-aware reader
		// would skip internal events the operator is paging toward.
		// EventPageBeforeCtx falls back to the backend's history.Source
		// (JSONL for claude) when memory no longer holds entries older than
		// `before`; the request ctx lets a cancelled fetch unblock disk I/O.
		// X-Events-Has-More is always set, failing open on a degraded read.
		var hasMore bool
		entries, hasMore = sess.EventPageBeforeCtx(r.Context(), before, pageLimit)
		setHasMore(w, hasMore)
	default:
		entries = sess.EventEntries()
	}

	httputil.WriteJSON(w, clievent.ForWire(entries))
}

// PutAwaySource is the record of a dispatched session put away
// (wireup.PutAwayRecord): the page before beforeMS (0 for the latest), at
// most limit entries, whether older ones remain, and ok false for a key that
// is no session put away.
type PutAwaySource interface {
	Events(ctx context.Context, key string, beforeMS int64, limit int) (entries []clievent.EventEntry, more, ok bool)
}

// PutAway is the record source wired at build, for this node's reverse link to
// serve the same record (server.NodePlanner); nil when none is.
func (h *Handlers) PutAway() PutAwaySource { return h.deps.PutAway }

// putAwayEvents serves key's record when it is a dispatched session put
// away: the router has no session for it, its event log is kept. A done
// task's card opens on it (planner RFC D136). The record no longer grows, so
// a catch-up (`after`) is empty. false when key is no such session.
func (h *Handlers) putAwayEvents(w http.ResponseWriter, r *http.Request, key string, catchUp bool, before int64, limit int) bool {
	if h.deps.PutAway == nil {
		return false
	}
	if limit <= 0 || limit > maxEventsPageLimit {
		limit = maxEventsPageLimit
	}
	entries, more, ok := h.deps.PutAway.Events(r.Context(), key, before, limit)
	if !ok {
		return false
	}
	if catchUp {
		httputil.WriteJSON(w, []clievent.EventEntry{})
		return true
	}
	setHasMore(w, more)
	if entries == nil {
		entries = []clievent.EventEntry{}
	}
	httputil.WriteJSON(w, clievent.ForWire(entries))
	return true
}

// remoteEventsPage serves a node's initial or "load earlier" page. A node
// that reports has-more is passed through as-is. Otherwise the answer is
// paginated here: a `before` page asks for one entry more than it returns,
// so a peer that bounds the page without a has-more flag still yields one.
// The probe stays within the peer's own page cap, which would swallow it.
// A peer that ignored the cursor also gets X-Events-Paging: memory-only.
func (h *Handlers) remoteEventsPage(w http.ResponseWriter, r *http.Request, nc node.Conn, nodeID, key string, before int64, limit int, isBefore bool) {
	q := node.EventsQuery{Limit: limit}
	if isBefore {
		if q.Limit == 0 {
			q.Limit = maxEventsPageLimit
		}
		q.Before, q.Limit = before, min(q.Limit, maxEventsPageLimit-1)+1
	}
	page, err := nc.FetchEventsPage(r.Context(), key, q)
	if err != nil {
		slog.Warn("remote fetch events failed", "node", nodeID, "key", key, "err", err)
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	entries := page.Events
	switch {
	case page.HasMore != nil:
		setHasMore(w, *page.HasMore)
	case isBefore:
		// "Load earlier" page (#2433): strictly older than the cursor, newest
		// `limit` of those, plus an authoritative has-more flag. An empty page
		// is the client's stop signal, so it must be [] with has-more=0.
		if ignoredCursor(entries, before) {
			slog.Debug("remote events page from a node without paging", "node", nodeID, "key", key)
			setMemoryOnly(w)
		}
		pageLimit := q.Limit - 1
		entries = eventsBefore(entries, before)
		hasMore := len(entries) > pageLimit
		if hasMore {
			entries = entries[len(entries)-pageLimit:]
		}
		setHasMore(w, hasMore)
	case len(entries) > limit:
		// Page cap so legacy peers still yield a consistent-size payload.
		entries = entries[len(entries)-limit:]
	}
	if entries == nil {
		entries = []clievent.EventEntry{}
	}
	httputil.WriteJSON(w, clievent.ForWire(entries))
}
