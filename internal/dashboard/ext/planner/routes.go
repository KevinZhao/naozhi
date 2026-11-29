// routes.go — the /api/planner surface this package owns (#2554).
package planner

import "github.com/naozhi/naozhi/internal/dashboard/httputil"

// Routes returns the endpoints this package owns: the global Planner's
// status, its runtime stop switch, its message entry, the morning briefs,
// the gateway's notes in its conversation, taking back a memory it kept, a
// web lookup's record, the ledger of the lines of work with each line's
// conversation and what the user says to it, a scout run, a project
// patrol's deep check on demand and the user's say on what it found.
//
// Patterns must stay string literals: routes_snapshot_test.go reads them from
// the AST as the anti-drift gate.
func (h *Handler) Routes() []httputil.Route {
	return []httputil.Route{
		{Pattern: "GET /api/planner", Handler: h.HandleStatus},
		{Pattern: "POST /api/planner/state", Handler: h.HandleState},
		{Pattern: "POST /api/planner/send", Handler: h.HandleSend},
		{Pattern: "GET /api/planner/briefs", Handler: h.HandleBriefs},
		{Pattern: "GET /api/planner/notes", Handler: h.HandleNotes},
		{Pattern: "POST /api/planner/memory/forget", Handler: h.HandleForget},
		{Pattern: "GET /api/planner/lookup", Handler: h.HandleLookup},
		{Pattern: "POST /api/planner/aside", Handler: h.HandleAside},
		{Pattern: "POST /api/planner/aside/end", Handler: h.HandleAsideEnd},
		{Pattern: "GET /api/planner/fronts", Handler: h.HandleFronts},
		{Pattern: "POST /api/planner/fronts", Handler: h.HandleFrontEdit},
		{Pattern: "GET /api/planner/fronts/talk", Handler: h.HandleFrontTalk},
		{Pattern: "POST /api/planner/fronts/send", Handler: h.HandleFrontSend},
		{Pattern: "POST /api/scout/run", Handler: h.HandleScoutRun},
		{Pattern: "POST /api/planner/patrol/run", Handler: h.HandlePatrolRun},
		{Pattern: "POST /api/planner/patrol/decide", Handler: h.HandlePatrolDecide},
	}
}
