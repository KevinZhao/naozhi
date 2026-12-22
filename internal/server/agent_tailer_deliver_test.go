package server

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/testhelper"
)

// longTranscript writes n records, "line-0" onwards, one second apart.
func longTranscript(t *testing.T, n int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-long.jsonl")
	appendLines(t, path, transcriptLines(0, n)...)
	return path
}

func transcriptLines(from, to int) []string {
	base := time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC)
	lines := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		lines = append(lines, textLine(fmt.Sprintf("line-%d", i), base.Add(time.Duration(i)*time.Second).Format(time.RFC3339)))
	}
	return lines
}

// queueClient is a wsClient whose send queue only the test reads.
func queueClient(t *testing.T, queue int) *wsClient {
	t.Helper()
	c := &wsClient{send: make(chan []byte, queue), done: make(chan struct{})}
	t.Cleanup(c.closeDone)
	return c
}

// readUntil reads c's queue until a frame satisfies last and returns every
// frame up to it, pausing for pause after each burst of 16.
func readUntil(t *testing.T, c *wsClient, pause time.Duration, last func(node.ServerMsg) bool) []node.ServerMsg {
	t.Helper()
	var got []node.ServerMsg
	deadline := time.After(20 * time.Second)
	for {
		select {
		case data := <-c.send:
			var m node.ServerMsg
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			if got = append(got, m); last(m) {
				return got
			}
			if len(got)%16 == 0 {
				time.Sleep(pause)
			}
		case <-c.done:
			t.Fatalf("client closed as too slow after %d frames (%d dropped)", len(got), c.dropped.Load())
		case <-deadline:
			t.Fatalf("last frame never came; got %d frames", len(got))
		}
	}
}

func isLine(i int) func(node.ServerMsg) bool {
	want := fmt.Sprintf("line-%d", i)
	return func(m node.ServerMsg) bool { return m.Event != nil && m.Event.Summary == want }
}

func isDone(m node.ServerMsg) bool { return m.Type == "agent_done" }

// wantLines checks that the agent_events of got are line-from to line-(to-1),
// each once and in order.
func wantLines(t *testing.T, got []node.ServerMsg, from, to int) {
	t.Helper()
	next := from
	for _, m := range got {
		if m.Type != "agent_event" {
			continue
		}
		if m.Event == nil || m.Event.Summary != fmt.Sprintf("line-%d", next) {
			t.Fatalf("agent_event %+v, want line-%d", m.Event, next)
		}
		next++
	}
	if next != to {
		t.Fatalf("events end before line-%d, want line-%d", next, to)
	}
}

func wantReleased(t *testing.T, r *tailerRegistry, path string) {
	t.Helper()
	testhelper.Eventually(t, func() bool { return r.count.Load() == 0 && countOpenFDsForPath(t, path) == 0 },
		3*time.Second, "tailer not released")
}

// A client that reads slower than the server marshals gets the whole
// transcript in order, then the live lines, without a dropped frame.
func TestTailer_SlowClientGetsEveryEvent(t *testing.T) {
	t.Parallel()
	const n = 1200
	path := longTranscript(t, n)
	r := newTailerRegistry("")
	defer r.Shutdown()
	r.ensureTailer("k", "t1", "", path, nil)
	c := queueClient(t, 64)
	if !r.attach(tailerKey{"k", "t1"}, c) {
		t.Fatal("attach failed")
	}
	wantLines(t, readUntil(t, c, 2*time.Millisecond, isLine(n-1)), 0, n)
	appendLines(t, path, transcriptLines(n, n+3)...)
	wantLines(t, readUntil(t, c, 0, isLine(n+2)), n, n+3)
	if d := c.dropped.Load(); d != 0 {
		t.Errorf("%d frames dropped, want 0", d)
	}
}

// A viewer joining a tailer that has read a long transcript gets it from the
// start, and one that does not read at all holds nobody up.
func TestTailer_LateAttacherGetsWholeTranscript(t *testing.T) {
	t.Parallel()
	const n = 1200
	path := longTranscript(t, n)
	r := newTailerRegistry("")
	defer r.Shutdown()
	tl, _ := r.ensureTailer("k", "t1", "", path, nil)
	stuck := queueClient(t, 256)
	r.attach(tailerKey{"k", "t1"}, stuck)
	testhelper.Eventually(t, func() bool { return tl.MetaSnapshot().DurationMS == (n-1)*1000 }, 3*time.Second, "transcript never read")

	late := queueClient(t, 4*n)
	if !r.attach(tailerKey{"k", "t1"}, late) {
		t.Fatal("attach failed")
	}
	wantLines(t, readUntil(t, late, 0, isLine(n-1)), 0, n)
	select {
	case <-stuck.done:
		t.Error("client that is not reading was closed")
	default:
	}
}

// agent_done and the final agent_meta follow a slow client's last event, and
// lines written just before the close are among its events.
func TestTailer_DoneWaitsForDrain(t *testing.T) {
	t.Parallel()
	const n = 1200
	path := longTranscript(t, n)
	r := newTailerRegistry("")
	defer r.Shutdown()
	r.ensureTailer("k", "t1", "", path, nil)
	c := queueClient(t, 64)
	r.attach(tailerKey{"k", "t1"}, c)
	head := readUntil(t, c, 0, isLine(40))
	appendLines(t, path, transcriptLines(n, n+5)...)
	r.closeTask("k", "t1", "error")
	got := append(head, readUntil(t, c, 2*time.Millisecond, isDone)...)
	wantLines(t, got, 0, n+5)
	if done := got[len(got)-1]; done.Status != "error" {
		t.Errorf("agent_done status %q, want error", done.Status)
	}
	if m := got[len(got)-2]; m.AgentMeta == nil || m.AgentMeta.DurationMS != (n+4)*1000 {
		t.Errorf("frame before agent_done %+v, want the final agent_meta", m)
	}
	wantReleased(t, r, path)
	if len(c.send) != 0 {
		t.Errorf("%d frames after agent_done", len(c.send))
	}
}

// Every way a client leaves a closed tailer it has not drained releases the
// tailer and sends it nothing more.
func TestTailer_LeaveWhileDraining(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*tailerRegistry, *wsClient){
		"detach":       func(r *tailerRegistry, c *wsClient) { r.detach(tailerKey{"k", "t1"}, c) },
		"detachClient": func(r *tailerRegistry, c *wsClient) { r.detachClient(c) },
		"disconnected": func(_ *tailerRegistry, c *wsClient) { c.closeDone() },
		"shutdown":     func(r *tailerRegistry, _ *wsClient) { r.Shutdown() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := longTranscript(t, 1200)
			r := newTailerRegistry("")
			defer r.Shutdown()
			r.ensureTailer("k", "t1", "", path, nil)
			c := queueClient(t, 64)
			r.attach(tailerKey{"k", "t1"}, c)
			testhelper.Eventually(t, func() bool { return len(c.send) > 0 }, 3*time.Second, "nothing delivered")
			r.closeTask("k", "t1", "completed")
			time.Sleep(60 * time.Millisecond) // the closed tailer keeps trying
			if name != "disconnected" && c.dropped.Load() != 0 {
				t.Fatalf("%d frames dropped on a client that is not reading", c.dropped.Load())
			}
			leave(r, c)
			if name == "disconnected" {
				wantReleased(t, r, path)
				return
			}
			if got := countOpenFDsForPath(t, path); got != 0 || r.count.Load() != 0 {
				t.Errorf("%d fds, %d tailers left; want 0, 0", got, r.count.Load())
			}
			for len(c.send) > 0 {
				var m node.ServerMsg
				if err := json.Unmarshal(<-c.send, &m); err != nil || isDone(m) {
					t.Fatalf("frame %+v (%v) for a client that has not drained", m, err)
				}
			}
			time.Sleep(60 * time.Millisecond)
			if len(c.send) != 0 {
				t.Errorf("%d frames after leaving", len(c.send))
			}
		})
	}
}

// Re-subscribing while the task's closed tailer still drains to the client
// starts over: one transcript, one agent_done.
func TestTailer_ReattachWhileDraining(t *testing.T) {
	t.Parallel()
	const n = 600
	path := longTranscript(t, n)
	r := newTailerRegistry("")
	defer r.Shutdown()
	tk := tailerKey{"k", "t1"}
	r.ensureTailer("k", "t1", "", path, nil)
	c := queueClient(t, 64)
	r.attach(tk, c)
	readUntil(t, c, 0, isLine(40))
	r.closeTask("k", "t1", "completed")
	r.ensureTailer("k", "t1", "", path, nil)
	if !r.attach(tk, c) {
		t.Fatal("attach failed")
	}
	old := readUntil(t, c, 0, isLine(0)) // the first tailer's queued frames, then the restart
	wantLines(t, append(old[len(old)-1:], readUntil(t, c, 0, isLine(n-1))...), 0, n)
	r.closeTask("k", "t1", "completed")
	readUntil(t, c, 0, isDone)
	wantReleased(t, r, path)
	if len(c.send) != 0 {
		t.Errorf("%d frames after agent_done", len(c.send))
	}
}
