package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/discovery"
	"github.com/naozhi/naozhi/internal/history/merged"
	"github.com/naozhi/naozhi/internal/shim"
	"github.com/naozhi/naozhi/internal/testhelper"
)

const (
	downtimeSID = "0f0e0d0c-0b0a-4908-8706-050403020100"
	downtimeWS  = "/work/downtime"
)

// transcriptSource reads a real Claude transcript, as claudejsonl.Source does
// (importing that would register its factory in this binary).
type transcriptSource struct{ dir string }

func (s transcriptSource) LoadBefore(ctx context.Context, before int64, limit int) ([]clievent.EventEntry, error) {
	return s.LoadWindow(ctx, 0, before, limit)
}

func (s transcriptSource) LoadWindow(ctx context.Context, floor, before int64, limit int) ([]clievent.EventEntry, error) {
	return discovery.LoadHistoryChainWindowCtx(ctx, s.dir, []string{downtimeSID}, downtimeWS, floor, before, limit), nil
}

func transcriptLine(typ, uuid string, at time.Time, text string) string {
	content := any(text)
	if typ == "assistant" {
		content = []map[string]string{{"type": "text", "text": text}}
	}
	b, _ := json.Marshal(map[string]any{
		"type": typ, "uuid": uuid, "sessionId": downtimeSID, "timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"),
		"message": map[string]any{"role": typ, "content": content},
	})
	return string(b)
}

func writeTranscript(t *testing.T, claudeDir string, lines ...string) {
	t.Helper()
	dir := filepath.Join(claudeDir, "projects", claudefs.ProjectSlug(downtimeWS))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for _, l := range lines {
		out = append(append(out, l...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, downtimeSID+".jsonl"), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func streamText(text string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, text)
}

const streamResult = `{"type":"result","subtype":"success","result":"","session_id":"` + downtimeSID + `"}`

// downtimeSession puts key's session, its event log and its transcript in r.
func downtimeSession(t *testing.T, r *Router, dir, key string) *ManagedSession {
	t.Helper()
	s := injectSession(r, key, nil)
	s.setSessionID(downtimeSID)
	s.setWorkspace(downtimeWS)
	s.SetHistorySource(&merged.Source{
		Local:    newEventLogLocalSource(filepath.Join(dir, "events"), key),
		Fallback: transcriptSource{filepath.Join(dir, "claude")},
	})
	return s
}

// shownDetails are the messages of s's first page, oldest first.
func shownDetails(s *ManagedSession) []string {
	page, _ := s.EventInitialPageCtx(context.Background(), DefaultVisibleTarget, 0)
	var out []string
	for _, e := range page {
		if e.Type == clievent.KindUser || e.Type == clievent.KindText {
			out = append(out, e.Detail)
		}
	}
	return out
}

func loggedDetails(t *testing.T, r *Router, key string) []string {
	t.Helper()
	var out []string
	for _, e := range r.hist.eventLogTail(context.Background(), key) {
		if e.Type == clievent.KindUser || e.Type == clievent.KindText {
			out = append(out, e.Detail)
		}
	}
	return out
}

// A turn that ended while naozhi was restarting is on the session's page once
// and in order: next to the replies logged before the stop, whose transcript
// copies have other UUIDs, and one that comes live after the reattach. It is
// still there, once, after another restart.
func TestReconnectShims_ShowsWhatWasSaidWhileDown(t *testing.T) {
	const key = "feishu:direct:down:general"
	for _, preloaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("preloaded=%v", preloaded), func(t *testing.T) {
			dir := t.TempDir()
			asked := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
			at := func(s int) time.Time { return asked.Add(time.Duration(s) * time.Second) }
			writeTranscript(t, filepath.Join(dir, "claude"),
				transcriptLine("user", "u-1", at(0), "question"),
				transcriptLine("assistant", "a-1", at(5), "done"),
				transcriptLine("assistant", "a-2", at(20), "done"), // the same words again
				transcriptLine("assistant", "a-3", at(21), "the answer"),
			)
			f := StartFakeShimForTest(t, key, 1, []string{streamText("done"), streamText("done"), streamText("the answer"), streamResult})
			cfg := f.Config
			cfg.ClaudeDir, cfg.EventLogDir = filepath.Join(dir, "claude"), filepath.Join(dir, "events")
			r := NewRouter(cfg)
			t.Cleanup(r.Shutdown)
			s := downtimeSession(t, r, dir, key)
			writeEventLog(t, r.hist.persister, key, []clievent.EventEntry{
				{UUID: "u1", Time: at(0).UnixMilli(), Type: clievent.KindUser, Summary: "question", Detail: "question"},
				{UUID: "l1", Time: at(5).UnixMilli() + 12, Type: clievent.KindText, Summary: "done", Detail: "done"},
			})
			if preloaded {
				r.startBackgroundHistoryLoaders(time.Millisecond)
				r.hist.wg.Wait()
			}
			var results atomic.Int32
			r.SetResultSink(func(string, string) { results.Add(1) })

			if n, _ := r.ReconnectShimsCtx(context.Background()); n != 1 {
				t.Fatalf("precondition: %d shims reconnected, want 1", n)
			}
			want := []string{"question", "done", "done", "the answer"}
			if got := shownDetails(s); !slices.Equal(got, want) {
				t.Fatalf("page after the restart = %q, want %q", got, want)
			}
			if got := loggedDetails(t, r, key); !slices.Equal(got, want) {
				t.Errorf("event log = %q, want %q", got, want)
			}
			if n := results.Load(); n != 0 {
				t.Errorf("%d results told of a turn that ended before the reattach", n)
			}

			f.Attached(t)
			f.Emit(t, streamText("said live"))
			want = append(want, "said live")
			testhelper.Eventually(t, func() bool { return slices.Equal(shownDetails(s), want) }, 5*time.Second, "the live reply after the restored ones")

			// The next restart, with nothing said in between.
			if got := loggedDetails(t, r, key); !slices.Equal(got, want) {
				t.Fatalf("event log = %q, want %q", got, want)
			}
			next := historyOrderRouter(t, dir, nil, &racingHistoryLoader{})
			s2 := downtimeSession(t, next, dir, key)
			next.startBackgroundHistoryLoaders(time.Millisecond)
			next.hist.wg.Wait()
			if got := shownDetails(s2); !slices.Equal(got, want) {
				t.Errorf("page after the second restart = %q, want %q", got, want)
			}
		})
	}
}

// What a CLI said before its shim is shut down for an argv change is kept too.
func TestReconnectShims_DriftKeepsWhatWasSaidWhileDown(t *testing.T) {
	const key = "feishu:direct:down:general"
	dir := shortTempDir(t)
	mgr, err := shim.NewManager(shim.ManagerConfig{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	w := cli.NewWrapperLazy("/nonexistent/cli", &cli.ClaudeProtocol{}, "claude")
	w.ShimManager = mgr
	r := historyOrderRouter(t, dir, w, &racingHistoryLoader{})
	s := downtimeSession(t, r, dir, key)
	asked := time.Now().Add(-time.Minute)
	writeTranscript(t, filepath.Join(dir, "claude"),
		transcriptLine("user", "u-1", asked, "question"),
		transcriptLine("assistant", "a-1", asked.Add(20*time.Second), "the answer"))
	writeEventLog(t, r.hist.persister, key, []clievent.EventEntry{
		{UUID: "u1", Time: asked.UnixMilli(), Type: clievent.KindUser, Summary: "question", Detail: "question"},
		{UUID: "l1", Time: asked.UnixMilli() + 1000, Type: clievent.KindText, Summary: "working on it", Detail: "working on it"},
	})
	writeDriftedShim(t, dir, r, w, s)

	r.ReconnectShimsCtx(context.Background())
	if !r.drift.has(key) {
		t.Fatal("precondition: the shim was not shut down as drifted")
	}
	want := []string{"question", "working on it", "the answer"}
	if got := shownDetails(s); !slices.Equal(got, want) {
		t.Errorf("page = %q, want %q", got, want)
	}
	if got := s.Snapshot().LastResponse; got != "the answer" {
		t.Errorf("sidebar preview = %q, want the restored reply", got)
	}
	if got := loggedDetails(t, r, key); !slices.Equal(got, want) {
		t.Errorf("event log = %q, want %q", got, want)
	}
}

// Which transcript lines fillDowntime restores: the replies the shim replayed.
// One that may still come live, a line only the transcript has, a user
// message, and anything of a removed session or another backend are left out.
// With no replay to tell by, everything up to the dial is restored.
func TestFillDowntime_OnlyWhatCannotComeLive(t *testing.T) {
	const key = "feishu:direct:down:general"
	replays := []shim.ServerMsg{{Type: "replay", Line: streamText("before the dial")}, {Type: "replay", Line: streamText("replayed")}}
	for _, tc := range []struct {
		name    string
		backend string
		removed bool
		replays []shim.ServerMsg
		want    []string
	}{
		{"claude", "", false, replays, []string{"question", "before the dial", "replayed"}},
		{"no replay", "", false, nil, []string{"question", "transcript only", "before the dial"}},
		{"kiro", "kiro", false, replays, []string{"question"}},
		{"removed meanwhile", "", true, replays, []string{"question"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := historyOrderRouter(t, dir, nil, &racingHistoryLoader{})
			s := downtimeSession(t, r, dir, key)
			dialed := time.Now().Add(-10 * time.Second)
			at := func(s int) time.Time { return dialed.Add(time.Duration(s) * time.Second) }
			writeTranscript(t, filepath.Join(dir, "claude"),
				transcriptLine("user", "u-1", at(-9), "question"),
				transcriptLine("user", "u-2", at(-5), "not logged"),
				transcriptLine("assistant", "a-0", at(-5), "transcript only"),
				transcriptLine("assistant", "a-1", at(-4), "before the dial"),
				transcriptLine("assistant", "a-2", at(1), "replayed"),
				transcriptLine("assistant", "a-3", at(2), "live"))
			writeEventLog(t, r.hist.persister, key, []clievent.EventEntry{
				{UUID: "u1", Time: at(-9).UnixMilli(), Type: clievent.KindUser, Summary: "question", Detail: "question"},
			})
			tail := r.hist.eventLogTail(context.Background(), key)
			s.InjectHistory(tail)
			s.historyRetired = tc.removed

			r.hist.fillDowntime(context.Background(), s, key, tc.backend, tail, dialed, tc.replays, &cli.ClaudeProtocol{})
			if got := shownDetails(s); !slices.Equal(got, tc.want) {
				t.Errorf("page = %q, want %q", got, tc.want)
			}
			if got := loggedDetails(t, r, key); !slices.Equal(got, tc.want) {
				t.Errorf("event log = %q, want %q", got, tc.want)
			}
		})
	}
}
