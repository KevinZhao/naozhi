package wireup

import (
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// The Planner's snapshot mark relies on CompactedSince: a compaction the
// CLI reports (its stream-json frame, as the event log keeps it) after t
// counts, one before does not, and a log that does not reach back to t
// cannot rule one out.
func TestPlannerCompactedSince(t *testing.T) {
	r := session.NewRouter(session.RouterConfig{})
	t.Cleanup(r.Shutdown)
	proc := session.NewTestProcess()
	r.InjectSession(sessionkey.PlannerMainKey, proc)
	p := PlannerSessions{Router: r}

	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) int64 { return base.Add(d).UnixMilli() }
	proc.EventLog.Append(clievent.EventEntry{Type: clievent.KindText, Summary: "hi", Time: at(0)})
	if !p.CompactedSince(sessionkey.PlannerMainKey, base.Add(-time.Minute)) {
		t.Error("a log starting after t ruled a compaction out")
	}
	if p.CompactedSince(sessionkey.PlannerMainKey, base) {
		t.Error("compacted with none in the log")
	}

	evs, _, err := (&cli.ClaudeProtocol{}).ReadEvent(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto","pre_tokens":967190}}`)
	if err != nil || len(evs) != 1 {
		t.Fatalf("ReadEvent = %v, %v", evs, err)
	}
	entries := cli.EventEntriesFromEventAt(evs[0], at(10*time.Minute))
	if len(entries) != 1 {
		t.Fatalf("compact_boundary kept as %d entries", len(entries))
	}
	proc.EventLog.Append(entries[0])
	if !p.CompactedSince(sessionkey.PlannerMainKey, base.Add(5*time.Minute)) {
		t.Error("a compaction after t not seen")
	}
	if p.CompactedSince(sessionkey.PlannerMainKey, base.Add(20*time.Minute)) {
		t.Error("a compaction before t counted")
	}
	if !p.CompactedSince("dashboard:direct:none:general", base) {
		t.Error("no session ruled a compaction out")
	}
}

// The sessions the Planner dispatches report to the back: the cross-session
// messages counted are those the back's history took, none of the front's
// (which only notes them, and tells nothing of what they said).
func TestPlannerReportsReadTheBack(t *testing.T) {
	r := session.NewRouter(session.RouterConfig{})
	t.Cleanup(r.Shutdown)
	front, back := session.NewTestProcess(), session.NewTestProcess()
	r.InjectSession(sessionkey.PlannerMainKey, front)
	r.InjectSession(sessionkey.PlannerBgKey, back)
	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) int64 { return base.Add(d).UnixMilli() }
	front.EventLog.Append(clievent.EventEntry{Type: clievent.KindPeerMessage, PeerKey: "task:front", Time: at(time.Minute)})
	back.EventLog.Append(clievent.EventEntry{Type: clievent.KindPeerMessage, PeerKey: "task:back", Time: at(2 * time.Minute)})

	got := PlannerReports(r)(base, base.Add(10*time.Minute))
	if len(got) != 1 || got[0] != "task:back" {
		t.Errorf("reports = %q, want the back's only", got)
	}
	if ts := plannerReports(r, "task:back"); len(ts) != 1 {
		t.Errorf("task:back reported %d times, want 1", len(ts))
	}
	if ts := plannerReports(r, "task:front"); len(ts) != 0 {
		t.Errorf("task:front reported %d times to the back, want 0", len(ts))
	}
}

// The front has a shell: a background command of its own still running is
// what the Planner's lifecycle asks after before it restarts the process on
// a new scope, as the restart would end it.
func TestPlannerSessionsBackground(t *testing.T) {
	r := newDigestRouter(t)
	now := time.Now()
	_, proc := bgSession(r, sessionkey.PlannerMainKey, now.Add(-time.Hour),
		clievent.EventEntry{Type: clievent.KindToolUse, Tool: "Bash", Time: now.Add(-10 * time.Minute).UnixMilli()},
		taskStart("b1", "local_bash", "make test", now.Add(-10*time.Minute)),
		clievent.EventEntry{Type: clievent.KindResult, Time: now.Add(-9 * time.Minute).UnixMilli()})
	p := PlannerSessions{Router: r}
	if !p.Background(sessionkey.PlannerMainKey) {
		t.Error("Background = false with a background command running")
	}
	proc.EventLog.Append(taskDone("b1", now))
	if p.Background(sessionkey.PlannerMainKey) {
		t.Error("Background = true after the command ended")
	}
	if p.Background(sessionkey.PlannerBgKey) {
		t.Error("Background = true for a session the router does not have")
	}
}
