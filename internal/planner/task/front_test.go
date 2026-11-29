package task

import (
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
)

// A line's sessions are the ones it keeps together with the ones dispatched
// under it, each once, the most recently active first; each says whether a
// message still reaches it, whether it can be reopened, and when it was
// last active.
func TestFrontSessions(t *testing.T) {
	side := sidecar.Open("", func() time.Time { return t0 })
	put := func(m sidecar.Meta) {
		t.Helper()
		if err := side.Put(m); err != nil {
			t.Fatal(err)
		}
	}
	// In the router, dispatched under the line and kept by it.
	put(sidecar.Meta{Key: "task:live", Purpose: sidecar.PurposeTask, Title: "查账单", Front: "cost", Created: t0.Add(-5 * time.Hour),
		Turn: &sidecar.Turn{Ended: t0.Add(-4 * time.Hour)}})
	// Put away an hour ago, last active three hours ago; the line's own
	// list no longer keeps it.
	put(sidecar.Meta{Key: "task:away", Purpose: sidecar.PurposeTask, Title: "对账", Front: "cost", Created: t0.Add(-9 * time.Hour),
		Turn: &sidecar.Turn{Ended: t0.Add(-3 * time.Hour)}, Report: &sidecar.Report{State: "done", At: t0.Add(-3 * time.Hour)},
		Reap: &sidecar.Reap{At: t0.Add(-time.Hour), SessionID: "11111111-2222-3333-4444-555555555555"}})
	// Put away with no session to resume: gone.
	put(sidecar.Meta{Key: "task:lost", Purpose: sidecar.PurposeTask, Title: "旧的", Front: "cost", Created: t0.Add(-20 * time.Hour),
		Reap: &sidecar.Reap{At: t0.Add(-10 * time.Hour)}})
	// Dispatched under another line.
	put(sidecar.Meta{Key: "task:other", Purpose: sidecar.PurposeTask, Title: "别的事", Front: "dev", Created: t0})
	router := map[string]time.Time{
		"task:live":                  t0.Add(-2 * time.Hour),
		"dashboard:direct:a:general": t0.Add(-30 * time.Minute),
		"task:other":                 t0,
	}
	b := New(Config{Sessions: side, Now: func() time.Time { return t0 }, LastActive: func(key string) (time.Time, bool) {
		at, ok := router[key]
		return at, ok
	}})
	// The line keeps a session the user opened (no sidecar), the live task,
	// and a key that is no session here.
	f := front.Front{ID: "cost", Name: "费用跟踪", Sessions: []string{"task:live", "dashboard:direct:a:general", "feishu:direct:gone:general"}}

	got := b.FrontSessions(f)
	want := []FrontSession{
		{Key: "dashboard:direct:a:general", Live: true, LastActive: t0.Add(-30 * time.Minute)},
		{Key: "task:live", Title: "查账单", Live: true, LastActive: t0.Add(-2 * time.Hour)},
		{Key: "task:away", Title: "对账", Reopen: true, LastActive: t0.Add(-3 * time.Hour)},
		{Key: "task:lost", Title: "旧的", LastActive: t0.Add(-10 * time.Hour)},
		{Key: "feishu:direct:gone:general"},
	}
	if len(got) != len(want) {
		t.Fatalf("sessions = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		if g := got[i]; g.Key != w.Key || g.Title != w.Title || g.Live != w.Live || g.Reopen != w.Reopen || !g.LastActive.Equal(w.LastActive) {
			t.Errorf("session %d = %+v, want %+v", i, g, w)
		}
	}

	// A line with none, and a Board with no router to ask.
	if got := b.FrontSessions(front.Front{ID: "empty"}); len(got) != 0 {
		t.Errorf("a line with no session: %+v", got)
	}
	for _, s := range New(Config{Sessions: side}).FrontSessions(f) {
		if s.Live {
			t.Errorf("no router wired, yet live: %+v", s)
		}
	}
}
