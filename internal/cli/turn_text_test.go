package cli

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/testhelper"
)

// TestChunkBackends_TextAroundTools: what a kiro or codex turn says before a
// tool call is logged before the call, once, and the result is the whole
// reply with the parts set apart, so a heading opening one renders.
func TestChunkBackends_TextAroundTools(t *testing.T) {
	for name, f := range chunkBackends() {
		t.Run(name, func(t *testing.T) {
			p, srv := shimTestPair(f.proto.Clone())
			go p.readLoop()
			defer srv.Close()
			results := make(chan clievent.SendResult, 2)
			p.SetOnResult(func(r clievent.SendResult) { results <- r })
			turn := func() string {
				for _, l := range f.lines(f.chunk("Let me "), f.chunk("look."), f.segEnd,
					f.tool, strings.Replace(f.tool, "c1", "c2", 1), f.chunk("## Done\n\n"), f.chunk("- a"), f.segEnd, f.end) {
					srv.SendStdout(l)
				}
				select {
				case r := <-results:
					return r.Text
				case <-time.After(5 * time.Second):
					t.Fatal("no result")
					return ""
				}
			}
			want := []string{"text:Let me look.", "tool_use:" + f.toolTitle, "tool_use:" + f.toolTitle, "text:## Done\n\n- a", "result:"}
			for range 2 { // the second turn starts from nothing
				if got := turn(); got != "Let me look.\n\n## Done\n\n- a" {
					t.Errorf("result = %q", got)
				}
			}
			waitForRows(t, p, 2*len(want))
			if got := loggedRows(p); !slices.Equal(got, append(slices.Clone(want), want...)) {
				t.Errorf("logged = %q, want %q twice", got, want)
			}
		})
	}
}

func waitForRows(t *testing.T, p *Process, n int) {
	t.Helper()
	testhelper.Eventually(t, func() bool { return len(loggedRows(p)) >= n }, 5*time.Second, "event log never got its rows")
}

// TestChunkBackends_RejectedTurnKeepsItsText: a backend error after half an
// answer leaves that half on the page, before the error.
func TestChunkBackends_RejectedTurnKeepsItsText(t *testing.T) {
	for name, f := range chunkBackends() {
		t.Run(name, func(t *testing.T) {
			p, srv := shimTestPair(f.proto.Clone())
			go p.readLoop()
			defer srv.Close()
			srv.SendStdout(f.chunk("half an answer"))
			srv.SendStdout(f.rejected)
			waitForRows(t, p, 3)
			entries := p.eventLog.Entries()
			if entries[0].Type != clievent.KindText || entries[0].Detail != "half an answer" ||
				entries[1].Type != clievent.KindSystem || !strings.Contains(entries[1].Summary, "rpc error") ||
				entries[2].Type != clievent.KindResult {
				t.Errorf("logged %+v; want the text, the error notice, the result", entries)
			}
		})
	}
}

// TestChunkBackends_ResultFallbackIsTheWholeTurn: when eventCh lost the
// result, Send rebuilds it from the log, where the reply is in several rows
// for these backends. Claude's result is its last text alone.
func TestChunkBackends_ResultFallbackIsTheWholeTurn(t *testing.T) {
	for want, proto := range map[string]Protocol{"one\n\ntwo": &ACPProtocol{}, "two": &ClaudeProtocol{}} {
		p, srv := shimTestPair(proto)
		defer srv.Close()
		for i, e := range []clievent.EventEntry{
			{Type: clievent.KindText, Detail: "previous"}, {Type: clievent.KindResult},
			{Type: clievent.KindText, Detail: "one"}, {Type: clievent.KindToolUse, Detail: "ls"},
			{Type: clievent.KindText, Detail: "two"}, {Type: clievent.KindResult},
		} {
			e.Time = int64(i + 1)
			p.eventLog.Append(e)
		}
		if r := p.findResultSince(0); r == nil || r.Text != want {
			t.Errorf("%s: findResultSince = %+v, want %q", proto.Name(), r, want)
		}
	}
}

// TestCodexInterrupt_StopsTheReattachedTurn: the turn id turn/interrupt needs
// comes from the replay when naozhi restarted mid-turn.
func TestCodexInterrupt_StopsTheReattachedTurn(t *testing.T) {
	fx := newReconnectFixture(t, "T", rvReplays(1,
		`{"method":"turn/started","params":{"threadId":"T","turn":{"id":"U"}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"T","turnId":"U","itemId":"m","delta":"hi"}}`))
	p, _, err := (&Wrapper{}).attachReconnected(context.Background(), fx.handle, "k", 0, &CodexProtocol{}, 0, 0, ReconnectHooks{})
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	go func() { _, _ = io.Copy(pw, fx.srv) }()
	defer p.Kill()
	errc := make(chan error, 1)
	go func() { errc <- p.InterruptViaControl() }()
	buf := make([]byte, 4096)
	n, _ := pr.Read(buf)
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	if err := <-errc; err != nil {
		t.Fatalf("InterruptViaControl: %v", err)
	}
	if !bytes.Contains(buf[:n], []byte(`turnId\":\"U`)) {
		t.Errorf("wrote %s, want turn/interrupt naming the replayed turn", buf[:n])
	}
}
