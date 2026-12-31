package session

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/testhelper"
)

const (
	kiroTool = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"ls"}}}`
	kiroEnd  = `{"jsonrpc":"2.0","result":{"stopReason":"end_turn"},"id":2}`
)

func kiroText(text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`, text)
}

// A kiro reply is logged part by part. The parts it finished while naozhi was
// restarting are on the page once and in order, between those logged before
// the stop and those that come live, and the result is still the whole reply.
func TestReconnectShims_ShowsWhatAChunkedReplySaidWhileDown(t *testing.T) {
	const key = "feishu:direct:kiro:general"
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended=%v", ended), func(t *testing.T) {
			dir := t.TempDir()
			backlog := []string{kiroText("earlier answer"), kiroEnd,
				kiroText("one"), kiroTool, kiroText("two"), kiroTool, kiroText("three")}
			if ended {
				backlog = append(backlog, kiroEnd)
			}
			f := StartFakeShimForTest(t, key, 1, backlog)
			f.Config.Wrapper.Protocol = &cli.ACPProtocol{}
			cfg := f.Config
			cfg.EventLogDir = filepath.Join(dir, "events")
			r := NewRouter(cfg)
			t.Cleanup(r.Shutdown)
			s := downtimeSession(t, r, dir, key)
			at := time.Now().Add(-time.Minute).UnixMilli()
			writeEventLog(t, r.hist.persister, key, []clievent.EventEntry{
				{UUID: "u0", Time: at, Type: clievent.KindUser, Detail: "hello"},
				{UUID: "t0", Time: at + 1, Type: clievent.KindText, Detail: "earlier answer"},
				{UUID: "r0", Time: at + 2, Type: clievent.KindResult},
				{UUID: "u1", Time: at + 3, Type: clievent.KindUser, Detail: "question"},
				{UUID: "t1", Time: at + 4, Type: clievent.KindText, Detail: "one"},
			})
			results := make(chan string, 1)
			r.SetResultSink(func(_, text string) { results <- text })

			if n, _ := r.ReconnectShimsCtx(context.Background()); n != 1 {
				t.Fatalf("precondition: %d shims reconnected, want 1", n)
			}
			want := []string{"hello", "earlier answer", "question", "one", "two"}
			if ended {
				want = append(want, "three")
			}
			if got := shownDetails(s); !slices.Equal(got, want) {
				t.Fatalf("page after the restart = %q, want %q", got, want)
			}
			if !ended {
				f.Attached(t)
				f.Emit(t, kiroText(" more"))
				f.Emit(t, kiroEnd)
				want = append(want, "three more")
				testhelper.Eventually(t, func() bool { return slices.Equal(shownDetails(s), want) }, 5*time.Second, "the rest of the reply after the restored parts")
				if got := <-results; got != "one\n\ntwo\n\nthree more" {
					t.Errorf("result = %q, want the whole reply", got)
				}
			}
			if got := loggedDetails(t, r, key); !slices.Equal(got, want) {
				t.Errorf("event log = %q, want %q", got, want)
			}
		})
	}
}

// notLogged tells which parts of the last replayed turn the log lacks.
func TestNotLogged(t *testing.T) {
	e := func(kind, detail string) clievent.EventEntry { return clievent.EventEntry{Type: kind, Detail: detail} }
	user, result := e(clievent.KindUser, "q"), e(clievent.KindResult, "")
	text := func(s string) clievent.EventEntry { return e(clievent.KindText, s) }
	turn := []clievent.EventEntry{text("ok"), text("b"), text("ok")}
	for _, tc := range []struct {
		name  string
		tail  []clievent.EventEntry
		ended bool
		want  int // how many of turn's last parts
	}{
		{"nothing of it logged", []clievent.EventEntry{user, text("ok"), result, user}, false, 3},
		{"the same words later in the turn", []clievent.EventEntry{user, text("ok")}, false, 2},
		{"all logged", []clievent.EventEntry{user, text("ok"), text("b"), text("ok")}, false, 0},
		{"ended live", []clievent.EventEntry{user, text("okbok"), result}, true, 0},
		{"ended while down", []clievent.EventEntry{user, text("x"), result, user, text("ok")}, true, 2},
		{"the turn before the last message", []clievent.EventEntry{user, text("ok"), text("b"), text("ok"), result, user}, true, 0},
		{"that turn, logged in one piece by an older naozhi", []clievent.EventEntry{user, text("okbok"), result, user}, true, 0},
		{"began before the tail", []clievent.EventEntry{e(clievent.KindToolUse, "ls")}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := notLogged(turn, tc.tail, tc.ended); len(got) != tc.want {
				t.Errorf("notLogged = %+v, want the last %d", got, tc.want)
			}
		})
	}
}
