package wireup

import (
	"time"

	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/habit"
	"github.com/naozhi/naozhi/internal/planner/workspace"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// HabitAnswer is habit.Config.Answer over the Planner: the time the user
// picked for a standing task, as a turn they started whose words are the
// pick (agent.Pair.TellAnswerTo), so the routine block that follows is
// theirs. It goes to the front session: the dispatches counted were the
// front's, and only the front writes routine blocks (docs/rfc/planner.md
// §15.24, D152).
func HabitAnswer(a interface {
	TellAnswerTo(key, text string, w agent.Words) error
}, now func() time.Time) func(text, question, words string) error {
	if now == nil {
		now = time.Now
	}
	return func(text, question, words string) error {
		return a.TellAnswerTo(sessionkey.PlannerMainKey, text, agent.Words{Text: words, Question: question, At: now()})
	}
}

// HabitRoutines is habit.Config.Routines: the titles of the standing tasks
// there are, the user's own included. nil without a scheduler.
func HabitRoutines(sched *cron.Scheduler) func() []string {
	if sched == nil {
		return nil
	}
	return func() []string {
		var out []string
		for _, jw := range sched.ListAllJobsWithNextRun() {
			out = append(out, routineTitle(jw.Job))
		}
		return out
	}
}

// HabitWorkspace is habit.Config.Workspace: a workspace's name by its ID.
func HabitWorkspace(reg *workspace.Registry) func(id string) string {
	return func(id string) string {
		if reg == nil {
			return ""
		}
		w, _, _ := reg.Find(id)
		return w.Name
	}
}

// PlannerTopics feeds the Planner's snapshot the topics its dispatches
// lately named.
func PlannerTopics(h *habit.Habits) func() []agent.Topic {
	return func() []agent.Topic {
		var out []agent.Topic
		for _, u := range h.Recent() {
			out = append(out, agent.Topic{Name: u.Topic, Title: u.Title, N: u.N})
		}
		return out
	}
}
