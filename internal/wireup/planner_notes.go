package wireup

import (
	"fmt"
	"slices"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/action"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// SessionNotes builds the session side notes (docs/rfc/planner.md §15.3 ③)
// over the journal, the inbox for item titles, the sidecars for dispatches
// and the latest report block, and planner:main's history for the reports
// sent by SendMessage. The Planner's own notes (§15.22 ②) follow the
// inbox's pause; tell sends the Planner the receipt of one the user marked
// useless, name being the session's name in it.
func SessionNotes(j *journal.Journal, inbox *notify.Notifier, sidecars *sidecar.Store, router *session.Router, tell func(string) error, name func(string) string) *note.Notes {
	return note.New(note.Config{
		Journal:     j,
		PausedUntil: inbox.PausedUntil,
		Tell:        tell,
		Name:        name,
		Item: func(id string) (string, bool) {
			it, ok := inbox.Item(id)
			return it.Title, ok
		},
		About: func(id string) string {
			it, _ := inbox.Item(id)
			return it.Task
		},
		Dispatched: func(key string) time.Time {
			m, ok := sidecars.Get(key)
			if !ok || !m.DispatchedByPlanner() {
				return time.Time{}
			}
			return m.Created
		},
		Reports: func(key string) []time.Time {
			m, ok := sidecars.Get(key)
			return sessionReports(m, ok, func() []time.Time { return plannerReports(router, key) })
		},
	})
}

// ProgressNotes is the health loop's minute for the gateway's progress notes
// (§15.22 ④): it hands notes the sessions progressList finds.
func ProgressNotes(notes *note.Notes, router *session.Router, watched func(key string) bool) func() {
	return func() { notes.Progress(progressList(router, watched)) }
}

// progressList are the sessions of this node whose turn is over with
// background work open (bgtask, the judgment 后台中 reads): those the
// Planner dispatched and those the user opened that the gateway observes
// (watched: planner/custody.Engine.Watched). The Planner's own, a one-shot
// run's, a cron run's, a daemon's and a scratch session are never the
// user's to follow, whatever watched says.
func progressList(router *session.Router, watched func(key string) bool) []note.Background {
	var out []note.Background
	for _, snap := range router.ListSessions() {
		key := snap.Key
		if snap.State == "running" || !health.UserSession(key, health.KindSession) || !sessionkey.IsTaskKey(key) && !watched(key) {
			continue
		}
		s := router.SessionFor(key)
		if s == nil {
			continue
		}
		if bg := background(s, snap); bg.Open() {
			out = append(out, note.Background{Key: key, Turn: unixMilli(snap.TurnAt), State: bg})
		}
	}
	return out
}

// NoteTarget is action.Config.NoteTarget over the router: a side note goes
// on a session of this node the user can open. One put away is not in the
// router, and a remote node's is its own Planner's (D96).
func NoteTarget(router *session.Router) func(key string) error {
	return func(key string) error {
		switch {
		case sessionkey.ValidateSessionKey(key) != nil:
			return fmt.Errorf("%q 不是合法的会话 key", key)
		case sessionkey.IsPlannerNSKey(key), sessionkey.IsOneShotKey(key):
			return fmt.Errorf("会话 %s 不能写旁注", key)
		case router == nil || router.SessionFor(key) == nil:
			return fmt.Errorf("找不到会话 %s（填 index.json 里本机会话的 key；远程节点的会话写不了旁注）", key)
		}
		return nil
	}
}

// sessionReports are the times session m reported to the Planner: its
// cross-session messages (peer) and the report block's line the gateway
// told, the latest of which its sidecar keeps. A session dispatched on the
// prompt with the report block (ReportBlock) SendMessages the Planner only
// to ask, so its messages are no reports, as action's receipts count them.
func sessionReports(m sidecar.Meta, ok bool, peer func() []time.Time) []time.Time {
	var out []time.Time
	if !ok || !m.ReportBlock {
		out = peer()
	}
	if ok && m.Report != nil && !slices.Contains(out, m.Report.At) {
		out = append(out, m.Report.At)
	}
	return out
}

// PlannerReports is action.Config.Reports over the router: the senders of
// the peer_message entries planner:bg's history took in (from, to]: the
// sessions dispatched are told to report to the back Planner.
func PlannerReports(router *session.Router) func(from, to time.Time) []string {
	return func(from, to time.Time) []string {
		s := router.SessionFor(sessionkey.PlannerBgKey)
		if s == nil {
			return nil
		}
		lo, hi := from.UnixMilli(), to.UnixMilli()
		var out []string
		for _, e := range s.EventEntriesSince(lo) {
			if e.Type == clievent.KindPeerMessage && e.PeerKey != "" && e.Time <= hi {
				out = append(out, e.PeerKey)
			}
		}
		return out
	}
}

// plannerReports are the times key's cross-session messages reached
// planner:bg: the peer_message entries of its history whose sender
// resolved to key on arrival.
func plannerReports(router *session.Router, key string) []time.Time {
	s := router.SessionFor(sessionkey.PlannerBgKey)
	if s == nil {
		return nil
	}
	var out []time.Time
	for _, e := range s.EventEntries() {
		if e.Type == clievent.KindPeerMessage && e.PeerKey == key {
			out = append(out, time.UnixMilli(e.Time))
		}
	}
	return out
}

// PlannerWords is action.Config.Words over the Planner: the user's words of
// the turn in flight on session key (agent.Pair.TurnWords) in the runner's
// terms.
func PlannerWords(a *agent.Pair) func(key string) []action.Words {
	return func(key string) []action.Words {
		var out []action.Words
		for _, w := range a.TurnWords(key) {
			out = append(out, action.Words(w))
		}
		return out
	}
}

// PlannerTellAnswer is action.Config.TellAnswer over the Planner
// (agent.Pair.TellAnswerTo): the answer goes to the session that asked.
func PlannerTellAnswer(a *agent.Pair) func(key, text string, w action.Words) error {
	return func(key, text string, w action.Words) error { return a.TellAnswerTo(key, text, agent.Words(w)) }
}
