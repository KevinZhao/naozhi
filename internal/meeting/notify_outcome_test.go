package meeting

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
)

type dayClock struct{}

func (dayClock) Now() time.Time      { return time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local) }
func (dayClock) Mono() time.Duration { return 0 }

// inbox is a real notify inbox wired to the manager the way wireup does, with
// the system pushes recorded by title.
type inbox struct {
	n      *notify.Notifier
	mu     sync.Mutex
	pushed []string
}

func newInbox() *inbox {
	b := &inbox{}
	b.n = notify.New(notify.Config{Clock: dayClock{}, System: func(title, _ string) error {
		b.mu.Lock()
		b.pushed = append(b.pushed, title)
		b.mu.Unlock()
		return nil
	}})
	return b
}

func (b *inbox) wire(c *Config) {
	c.Notify = func(key, title, body string) {
		b.n.Add(notify.Item{Kind: notify.KindNotice, Level: notify.LevelTimely, Uncapped: true, Source: key, Title: title, Why: body})
	}
	c.Unnotify = func(key string) { b.n.CloseSource(key, notify.ClosedByAuto) }
}

func (b *inbox) open(source string) []string {
	open, _ := b.n.List(0)
	var out []string
	for _, it := range open {
		if it.Source == source {
			out = append(out, it.Title)
		}
	}
	return out
}

func (b *inbox) pushes(title string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, p := range b.pushed {
		if p == title {
			n++
		}
	}
	return n
}

// TestRetryReplacesTheFailureNotice pins that a retry that succeeds leaves
// one open "纪要好了" in the inbox, pushed, and not the failure notice: the
// inbox keeps one open item per source, so a stale one would swallow it.
func TestRetryReplacesTheFailureNotice(t *testing.T) {
	b := newInbox()
	var mu sync.Mutex
	fail := true
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		b.wire(c)
		c.Summarize = func(context.Context, string, string, string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return "", errors.New("model down")
			}
			return "纪要正文", nil
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "failed", func() bool { return x.only(t).State == StateFailed })
	mt := x.only(t)
	src := "meeting:" + mt.ID
	failed, done := "会议「"+mt.Title+"」的纪要没有做成", "会议「"+mt.Title+"」的纪要好了"
	waitFor(t, "failure pushed", func() bool { return b.pushes(failed) == 1 })
	mu.Lock()
	fail = false
	mu.Unlock()
	if err := x.m.Retry(mt.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	waitFor(t, "done pushed", func() bool { return b.pushes(done) == 1 })
	if got := b.open(src); len(got) != 1 || got[0] != done {
		t.Fatalf("open items of %s = %q, want only %q", src, got, done)
	}

	// Retranscribing twice: each run's done notice replaces the one before
	// and is pushed.
	for i := 2; i <= 3; i++ {
		if err := x.m.Retranscribe(context.Background(), mt.ID, "English"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "done pushed again", func() bool { return b.pushes(done) == i })
		waitFor(t, "done again", func() bool { return x.only(t).State == StateDone })
		if got := b.open(src); len(got) != 1 || got[0] != done {
			t.Fatalf("retranscribe %d: open items of %s = %q, want only %q", i-1, src, got, done)
		}
	}
}
