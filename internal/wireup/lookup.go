package wireup

import (
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/reader"
)

// LookupDeliver is reader.Config.Deliver over the Planner: a lookup's
// answer as a turn of its own from agent.SourceLookup, which may only
// notify, promise and ask. It is outside content, so the turn is the back's
// whoever by names (agent.HomeOf): the front's lookup blocks are not run.
func LookupDeliver(p *agent.Pair) func(by, block string) error {
	return func(by, block string) error { return p.WakeFor(by, agent.SourceLookup, nil, block) }
}

// PlannerLookup is action.Config.Lookup over the readers. A question asked
// today, or running, starts no run; its answer still comes as a turn of its
// own, which says so, so the receipt says nothing of it.
func PlannerLookup(r *reader.Reader) func(q, why, by string) error {
	return func(q, why, by string) error {
		_, err := r.Lookup(q, why, by)
		return err
	}
}
