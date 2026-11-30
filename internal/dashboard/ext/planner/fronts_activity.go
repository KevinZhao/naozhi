package planner

import (
	"net/http"
	"time"

	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/note"
)

// What was done for one line of work behind the user's back (planner RFC
// §15.24 第 2 期), the 活动 tab of the line's panel:
//
//	GET /api/planner/fronts/activity?id=<line>
//
// the latest first: the Planner's side notes on the line's sessions, the
// writes of the ledger about it (the line made, changed, ended; its open
// items filed and closed), the "要你处理" items of its sessions opening and
// closing, its sessions dispatched and reporting, what custody sent for
// the user, its tasks marked done and put away, and what the user said to
// it that the gateway handed to the Planner. All of it is read from the
// Planner journal by the line's sessions and the line's own unit
// (note.Notes.Activity): the last 30 days, at most 200. A line that is over
// answers too, while the ledger keeps it.
//
// It reads like the ledger does: to any caller past the page's auth, a
// primary's page through the node's `api` routes among them.

// activityEntry is one thing done, with how the user reads its session.
type activityEntry struct {
	note.Act
	// Title is the session's title, "" for an entry about the line itself
	// or a session nothing is known of.
	Title string `json:"title,omitempty"`
}

type activityResponse struct {
	Activity []activityEntry `json:"activity"`
}

// HandleFrontActivity lists what was done for a line of work.
func (h *Handler) HandleFrontActivity(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !front.ValidID(id) {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "id 不是工作线的 id"})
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
	resp := activityResponse{Activity: []activityEntry{}}
	if h.notes != nil {
		// Which sessions are the line's is all that is asked of them, not
		// what each is doing.
		sessions := h.board().FrontReach(f)
		keys := make([]string, len(sessions))
		titles := make(map[string]string, len(sessions))
		for i, s := range sessions {
			keys[i], titles[s.Key] = s.Key, s.Title
		}
		for _, a := range h.notes.Activity(keys, f.ID, now) {
			resp.Activity = append(resp.Activity, activityEntry{Act: a, Title: titles[a.Key]})
		}
	}
	httputil.WriteJSON(w, resp)
}
