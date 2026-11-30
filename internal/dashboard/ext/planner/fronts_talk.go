package planner

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// The conversation of one line of work (planner RFC §15.24 ②, D145):
//
//	GET /api/planner/fronts/talk?id=<line>&before=&after=&hold=&limit=
//
// the milestones of the line's sessions (talk.go: what the user said, a
// dispatch's first message, each turn's last reply, the question cards, the
// reports, the Planner's notes) merged by time, each with its session's key
// and title, and with them what the user said to the line that went to the
// Planner because no session could take it (kind "handed", of no session)
// and the Planner's questions to the user about the line (kind "question",
// of no session: the inbox item, answered through POST /api/inbox/decide as
// the card in "要你处理" is). A session put away is read from the event log
// kept for it; one that is gone with no such record has nothing to read and
// is only listed.
//
//   - no cursor: the latest page, with the line's sessions and what each
//     is doing, and "mark" to ask the next news from;
//   - before=<ms>: the page before that time ("before" of an earlier
//     answer), has_more saying whether another remains;
//   - after=<ms>: what came from that mark on, oldest first, with the next
//     "mark" (a mark is 1 at least: after=0 is no way to read from the
//     start). The answer lists no sessions.
//
// A reply is a milestone only once its turn ended, and then at the time it
// was written, which a mark may have passed by then. So an answer that read
// a turn still running says where its last text so far is ("hold"), and the
// caller gives the latest hold back with after (hold=<ms>): the records are
// then read from there, and a reply before the mark whose turn ended since
// is given with the news. Asked without it, such a reply shows only on a
// fresh read. The mark itself is re-admitted and a late reply may come
// twice: a caller drops the entries it has already (by key and the event's
// uuid, the note's ID, or the time of words handed over). A question the
// caller has open comes again once it closed, as it then stands: the caller
// puts it in the open one's place (by the item's ID).
//
// It reads like the ledger does: to any caller past the page's auth, a
// primary's page through the node's `api` routes among them.

// Page sizes: the entries of one answer. A session event page is 500 at
// most; a conversation's page is milestones only and stays well under it.
const (
	talkLimit    = 100
	talkLimitMax = 200
)

// How much of a session's record one page reads: its latest talkDepth
// entries, four times deeper each time the page comes up short, up to
// talkDepthMax. Past it the conversation shows no further back; the
// session's own view has the rest.
const (
	talkDepth    = 250
	talkDepthMax = 4000
)

// talkSlack is how far behind the answer's start the mark stays: an entry
// is stamped a moment before it is appended, and one stamped just before
// the records were read may be appended just after. talkRecent is how long
// after its last activity a session out of the router is still read for
// news: one put away between two asks has its last turn to give.
const (
	talkSlack  = 2 * time.Second
	talkRecent = time.Minute
)

// SetTasks wires the 任务 board, which knows the sessions of a line and
// their state; nil lists a line's own keys with nothing known of them.
func (h *Handler) SetTasks(b *task.Board) { h.tasks = b }

// SetNotes wires the session side notes, for the Planner's in a line's
// conversation; nil shows none.
func (h *Handler) SetNotes(n *note.Notes) { h.notes = n }

// SetInbox wires the inbox, for the Planner's questions about a line in its
// conversation; nil shows none.
func (h *Handler) SetInbox(n *notify.Notifier) { h.inbox = n }

// SetSessions wires the router and the send engine (Sessions); nil reads no
// record and refuses a message to a line.
func (h *Handler) SetSessions(s Sessions) { h.sessions = s }

// board is the 任务 board, an empty one when none is wired.
func (h *Handler) board() *task.Board {
	if h.tasks != nil {
		return h.tasks
	}
	return task.New(task.Config{})
}

type talkResponse struct {
	Front front.Front `json:"front"`
	// Sessions are the line's sessions, the most recently active first,
	// each with what it is doing (task.FrontSession). Left out of an answer
	// to after: the ledger's own read lists them (GET /api/planner/fronts).
	Sessions []task.FrontSession `json:"sessions,omitempty"`
	Entries  []TalkEntry         `json:"entries"`
	// HasMore says an earlier page remains (a later one, for an answer to
	// after); Before is the cursor to ask the earlier one with.
	HasMore bool  `json:"has_more"`
	Before  int64 `json:"before,omitempty"`
	// Mark is what to ask the next news from (after=); 0 on a page asked
	// with before, which moves no mark.
	Mark int64 `json:"mark,omitempty"`
	// Hold is the time of the earliest reply not judged yet, its turn still
	// running; 0 for none. Given back with the next after (hold=), the
	// reply comes once the turn ends though the mark has moved past it.
	Hold int64 `json:"hold,omitempty"`
}

// msParam reads a unix-ms query parameter: its value, whether it was given,
// and false for one that is no such number.
func msParam(q url.Values, name string) (v int64, given, ok bool) {
	s := q.Get(name)
	if s == "" {
		return 0, false, true
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return v, true, err == nil && v >= 0
}

// HandleFrontTalk serves a page of a line's conversation.
func (h *Handler) HandleFrontTalk(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := q.Get("id")
	before, _, okBefore := msParam(q, "before")
	after, polling, okAfter := msParam(q, "after")
	hold, _, okHold := msParam(q, "hold")
	limit := talkLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = min(n, talkLimitMax)
	}
	if !front.ValidID(id) || !okBefore || !okAfter || !okHold || (polling && after == 0) {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "id、before、after 或 hold 不对"})
		return
	}
	if h.fronts == nil {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "no ledger"})
		return
	}
	f, ok := h.fronts.Get(id)
	if !ok {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "没有这条工作线"})
		return
	}
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	resp := talkResponse{Front: f, Entries: []TalkEntry{}}
	// News are asked every few seconds: which sessions to read is all they
	// need of the line's sessions, not what each is doing.
	var sessions []task.FrontSession
	if polling {
		sessions = h.board().FrontReach(f)
	} else {
		sessions = h.board().FrontSessions(f)
		resp.Sessions = sessions
	}
	keys := make([]string, len(sessions))
	for i, s := range sessions {
		keys[i] = s.Key
	}

	if polling {
		// The records are read from the mark, or from the reply held for
		// when that is earlier: what closes its turn comes after the mark,
		// the reply itself before it.
		from := after
		if hold > 0 && hold < after {
			from = hold
		}
		// News: the sessions in the router, and the ones that left it only
		// just now.
		var recs []talkRecord
		recent := time.UnixMilli(from).Add(-talkRecent)
		for _, s := range sessions {
			if !s.Live && s.LastActive.Before(recent) {
				continue
			}
			if rec, ok := h.record(r.Context(), s.Key, from, talkDepth); ok {
				recs = append(recs, talkRecord{key: s.Key, title: s.Title, Record: rec})
			}
		}
		notes, said := h.journaled(keys, f.ID, time.UnixMilli(after), now)
		v := mergeTalk(recs, notes, said, h.asked(f.ID))
		entries, more, next := pageAfter(v, after, limit)
		resp.Entries, resp.HasMore = append(lateReplies(v, after), entries...), more
		if resp.Mark = next; !more {
			resp.Mark = talkMark(now, after)
		}
		resp.Hold = v.pending
		h.writeTalk(w, resp)
		return
	}

	var recs []talkRecord
	var depth []int
	for _, s := range sessions {
		if rec, ok := h.record(r.Context(), s.Key, 0, talkDepth); ok {
			recs = append(recs, talkRecord{key: s.Key, title: s.Title, Record: rec})
			depth = append(depth, talkDepth)
		}
	}
	notes, said := h.journaled(keys, f.ID, time.Time{}, now)
	asked := h.asked(f.ID)
	var v talkView
	var p talkPage
	for {
		v = mergeTalk(recs, notes, said, asked)
		if p = pageBefore(v, before, limit); !p.short || r.Context().Err() != nil {
			break
		}
		// The records that hold the page back are the ones read in part
		// that start latest: read them deeper, or, at the deepest, take
		// what was read of them as all the conversation shows.
		for i := range recs {
			rec := &recs[i]
			if !rec.More || len(rec.Entries) == 0 || rec.Entries[0].Time != v.floor {
				continue
			}
			if depth[i] >= talkDepthMax {
				rec.More = false
				continue
			}
			depth[i] *= 4
			deeper, ok := h.record(r.Context(), rec.key, 0, depth[i])
			if !ok || len(deeper.Entries) <= len(rec.Entries) {
				// Gone meanwhile, or nothing more came of reading deeper:
				// what was read stands as all of it.
				rec.More = false
				continue
			}
			rec.Record = deeper
		}
	}
	resp.Entries, resp.HasMore = p.entries, p.more
	if p.more {
		resp.Before = p.before
	}
	if before == 0 {
		resp.Mark, resp.Hold = talkMark(now, 0), v.pending
	}
	h.writeTalk(w, resp)
}

// talkMark is what the next news is asked from, for an answer started at
// now: everything earlier is in an answer already, the replies not judged
// yet excepted, which the answer's hold is for. It never goes back behind
// the mark asked with.
func talkMark(now time.Time, asked int64) int64 {
	return max(now.Add(-talkSlack).UnixMilli(), asked, 1)
}

// record reads key's record, none without the router wired.
func (h *Handler) record(ctx context.Context, key string, since int64, limit int) (Record, bool) {
	if h.sessions == nil {
		return Record{}, false
	}
	return h.sessions.Record(ctx, key, since, limit)
}

// journaled is what line's conversation takes from the Planner journal from
// since on: the Planner's notes on the sessions keys, and the user's words
// to the line that were handed to the Planner.
func (h *Handler) journaled(keys []string, line string, since, now time.Time) ([]note.Note, []note.Said) {
	if h.notes == nil {
		return nil, nil
	}
	return h.notes.Talk(keys, line, since, now)
}

// asked are the Planner's questions to the user about line, open or still
// kept closed (the inbox keeps a closed item a week), the oldest first.
func (h *Handler) asked(line string) []notify.Item {
	if h.inbox == nil {
		return nil
	}
	return h.inbox.Sourced(front.AskSource(line))
}

// writeTalk writes resp, its events as the wire shows a record's entries
// (clievent.ForWire: no host paths, credential shapes redacted).
func (h *Handler) writeTalk(w http.ResponseWriter, resp talkResponse) {
	out := make([]TalkEntry, len(resp.Entries))
	for i, e := range resp.Entries {
		e.Event = clievent.ForWireOne(e.Event)
		out[i] = e
	}
	resp.Entries = out
	httputil.WriteJSON(w, resp)
}
