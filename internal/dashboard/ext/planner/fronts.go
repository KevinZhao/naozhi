package planner

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/patrol"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// The ledger of the user's lines of work on the Planner page (planner RFC
// §15.19, D134; D153):
//
//	GET  /api/planner/fronts  the lines in progress, the latest updated
//	                          first, each with its sessions and what they
//	                          are doing ("members", §15.24 ②) and the
//	                          promises listed under it ("todos": the user's
//	                          to-dos and what the Planner took on, as the
//	                          任务 list rows them), the sessions
//	                          on no line ("loose"), the open items (§15.23,
//	                          D143) each with the line it shows under,
//	                          oldest first, the project patrol's findings
//	                          that wait on the user's say and are no open
//	                          item ("listed", §15.24: the medium and large
//	                          ones, oldest first), the findings those and
//	                          the items point at (by ref: kind, size,
//	                          evidence with its links, impact, fix, pull
//	                          request), and whether there is a ledger
//	                          to edit ("writable")
//	POST /api/planner/fronts  {"id", "name", "state", "next", "waiting",
//	                          "close"} — the user's own edit of one line
//	                          (a field left out stays, "" clears it);
//	                          {"item": {"text", "workspace", "front"}} —
//	                          an open item the user adds; {"item_done":
//	                          "<item id>"} — one the user strikes. One of
//	                          the three
//
// Both sit behind the /api/* auth like the rest of the page and are among a
// node's `api` routes (node.IsAPIRoute): whoever is signed in to a dashboard
// that shows this node's Planner — this machine's own page, one reached
// through a proxy, the primary's — reads and edits its ledger alike (D153).
// The edit is the user's by that sign-in, as a message to a session is.

// maxFrontBody caps an edit's body: a few short fields.
const maxFrontBody = 16 << 10

// SetFronts wires the ledger; nil (no Planner state root) lists none.
func (h *Handler) SetFronts(s *front.Store) { h.fronts = s }

// frontView is a line of work as the page lists it: the line, and Members,
// its sessions (the line's own keys together with the ones dispatched under
// it), the most recently active first, each with whether a message reaches
// it and what it is doing — the word the 任务 list says of it
// (task.FrontSession) — and Todos, the promises listed under it (§15.24:
// "你的待办" in the line's panel), the rows GET /api/tasks gives of them,
// in its order, the archived ones left out. The page marks one done and
// reopens it as it does any promise (POST /api/tasks/state).
type frontView struct {
	front.Front
	Members []task.FrontSession `json:"members"`
	Todos   []task.Task         `json:"todos"`
}

type frontsResponse struct {
	Fronts []frontView  `json:"fronts"`
	Items  []front.Item `json:"items"`
	// Loose are the sessions the 任务 list shows that are on no line in
	// progress, dispatched or opened by the user, in the list's order.
	Loose []task.FrontSession `json:"loose"`
	// Listed are the patrol findings that wait on the user's say and are
	// filed as no item (patrol.StateListed): the page lists them under 其他
	// · 巡查 beside the patrol's items. Left out with none.
	Listed []patrol.Listed `json:"listed,omitempty"`
	// Findings are the patrol findings the items point at (source
	// "patrol:<ref>") and the listed ones, by ref; left out with none.
	Findings map[string]patrol.Detail `json:"findings,omitempty"`
	// Writable is whether there is a ledger an edit would be taken into;
	// the page offers none otherwise (a node of an older version says
	// false to a request not straight from loopback, and takes none).
	Writable bool `json:"writable"`
}

// HandleFronts lists the lines of work in progress.
func (h *Handler) HandleFronts(w http.ResponseWriter, r *http.Request) {
	resp := frontsResponse{Fronts: []frontView{}, Items: []front.Item{}, Loose: []task.FrontSession{}, Writable: h.fronts != nil}
	var open []front.Front
	if h.fronts != nil {
		open = h.fronts.Open()
		if items := h.fronts.Items(); items != nil {
			resp.Items = items
		}
		// A nil patrol lists none.
		resp.Listed = h.patrol.Listed()
		resp.Findings = h.findingDetails(resp.Items, resp.Listed)
	}
	// One read of the sidecars and the 任务 list for every line, and for
	// the sessions on none.
	board := h.board()
	members, loose := board.Fronts(open)
	todos := board.Todos(open)
	for _, f := range open {
		v := frontView{Front: f, Members: members[f.ID], Todos: todos[f.ID]}
		if v.Todos == nil {
			v.Todos = []task.Task{}
		}
		resp.Fronts = append(resp.Fronts, v)
	}
	if loose != nil {
		resp.Loose = loose
	}
	httputil.WriteJSONTagged(w, r, resp)
}

// frontEdit is the user's edit of one line: what a front block may write,
// but for its sessions and decisions, which stay the Planner's record. Or
// it is an open item the user adds (Item), or strikes (ItemDone).
type frontEdit struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	State    *string   `json:"state"`
	Next     *string   `json:"next"`
	Waiting  *string   `json:"waiting"`
	Close    bool      `json:"close"`
	Item     *itemEdit `json:"item"`
	ItemDone string    `json:"item_done"`
}

// itemEdit is an open item as the user adds it in the left column: under a
// line, or under a workspace's loose ones.
type itemEdit struct {
	Text      string `json:"text"`
	Workspace string `json:"workspace"`
	Front     string `json:"front"`
}

// line reports whether e edits a line of work.
func (e frontEdit) line() bool {
	return e.ID != "" || e.Name != "" || e.State != nil || e.Next != nil || e.Waiting != nil || e.Close
}

// workspaceIDRE is a workspace ID (workspace.Registry's). Whether it is
// registered is not asked: the page offers the ones it lists.
var workspaceIDRE = regexp.MustCompile(`^ws_[a-z0-9]{8}$`)

// HandleFrontEdit applies the user's edit of one line.
func (h *Handler) HandleFrontEdit(w http.ResponseWriter, r *http.Request) {
	if h.fronts == nil {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "no ledger"})
		return
	}
	var e frontEdit
	dec := json.NewDecoder(httputil.WithMaxBytes(w, r, maxFrontBody).Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if e.Item != nil || e.ItemDone != "" {
		if e.line() || e.Item != nil && e.ItemDone != "" {
			httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "一次只做一件事：改工作线、加一条或划掉一条"})
			return
		}
		h.itemEdit(w, e)
		return
	}
	u := front.Update{ID: e.ID, Name: e.Name, State: e.State, Next: e.Next, Waiting: e.Waiting, Close: e.Close, By: front.ByUser}
	if err := u.Validate(); err != nil {
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// The page edits the lines it lists: an unknown ID is a stale page, not
	// a new line (those the Planner makes).
	if !h.fronts.Has(u.ID) {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "没有这条工作线"})
		return
	}
	f, err := h.fronts.Apply(u)
	switch {
	case errors.Is(err, front.ErrTooMany):
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	case err != nil:
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	httputil.WriteJSON(w, f)
}

// itemEdit adds the open item the user wrote, theirs by where it came from
// (the page, past its sign-in), or strikes the one they clicked.
func (h *Handler) itemEdit(w http.ResponseWriter, e frontEdit) {
	var (
		it  front.Item
		err error
	)
	if e.Item != nil {
		if e.Item.Workspace != "" && !workspaceIDRE.MatchString(e.Item.Workspace) {
			httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "workspace 要是工作区的 ID"})
			return
		}
		it, _, err = h.fronts.AddItem(front.Item{Text: e.Item.Text, Workspace: e.Item.Workspace, Front: e.Item.Front, From: front.FromUser})
	} else {
		it, err = h.fronts.CloseItem(e.ItemDone, front.ByUser)
	}
	switch {
	case errors.Is(err, front.ErrNoItem), errors.Is(err, front.ErrNoFront):
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, front.ErrItemsFull):
		httputil.WriteJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		httputil.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		httputil.WriteJSON(w, it)
	}
}
