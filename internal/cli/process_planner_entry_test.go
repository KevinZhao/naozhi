package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/ctxutil"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/textutil"
)

// plannerMessage is a message to the Planner as the gateway sends it: a
// snapshot longer than an entry's detail, then the user's words.
func plannerMessage(words string) string {
	snap := textutil.SnapshotOpen + `2026-11-04 09:30 CST">` + "\n" +
		strings.Repeat("- [p-0001] 某个承诺（到期 11-05 10:00）\n", 150) + textutil.SnapshotClose
	return snap + "\n\n" + words
}

// tail is the end of s, short enough to print.
func tail(s string) string {
	r := []rune(s)
	return string(r[max(0, len(r)-20):])
}

// sendLogged sends text on key and returns what the CLI was written and the
// turn's user entry.
func sendLogged(t *testing.T, key, text string) (written string, entry clievent.EventEntry) {
	t.Helper()
	p, srv := shimTestPair(&ClaudeProtocol{})
	writes := startServerWriteTap(srv)
	p.startReadLoop()
	t.Cleanup(func() { p.Kill(); srv.Close() })
	errCh := make(chan error, 1)
	go func() {
		_, err := p.Send(ctxutil.WithSessionKey(context.Background(), key), text, nil, nil)
		errCh <- err
	}()
	var msg struct{ Message struct{ Content string } }
	if err := json.Unmarshal([]byte(awaitWrite(t, writes)), &msg); err != nil {
		t.Fatalf("user message written: %v", err)
	}
	srv.SendStdout(`{"type":"result","result":"done","session_id":"s1"}`)
	if err := awaitSendErr(t, errCh); err != nil {
		t.Fatal(err)
	}
	for _, e := range p.EventLastN(8) {
		if e.Type == clievent.KindUser {
			return msg.Message.Content, e
		}
	}
	t.Fatal("no user entry")
	return "", clievent.EventEntry{}
}

// The Planner's user entry holds the user's words whatever the snapshot's
// length: the entry keeps the message's head only, and the snapshot before
// the words is longer than that. The CLI still gets the snapshot whole.
func TestSend_PlannerEntryKeepsUserWords(t *testing.T) {
	const words = "现在都在干什么？"
	text := plannerMessage(words)
	if n := utf8.RuneCountInString(text) - utf8.RuneCountInString(words); n <= clievent.EventDetailMaxRunes {
		t.Fatalf("snapshot is %d runes, want one past the detail cap", n)
	}
	written, e := sendLogged(t, sessionkey.PlannerMainKey, text)
	if written != text {
		t.Errorf("CLI was written %d bytes, want the message whole (%d)", len(written), len(text))
	}
	// The rule history/merged pairs the transcript's copy by.
	if want := textutil.ElideSnapshots(text); e.Detail != want {
		t.Errorf("detail is %d runes ending %q, want ElideSnapshots of the message (%d runes)",
			utf8.RuneCountInString(e.Detail), tail(e.Detail), utf8.RuneCountInString(want))
	}
	if !strings.HasSuffix(e.Detail, words) || !strings.HasSuffix(e.Summary, words) {
		t.Errorf("detail ends %q, summary ends %q: the user's words are not in the entry", tail(e.Detail), tail(e.Summary))
	}
}

// The back Planner's turns carry the gateway's snapshot too (a wake is a block
// followed by one): its entry leaves the body out as the front's does.
func TestSend_PlannerBackEntryLeavesSnapshotsOut(t *testing.T) {
	const words = "现在都在干什么？"
	text := plannerMessage(words)
	if n := utf8.RuneCountInString(text) - utf8.RuneCountInString(words); n <= clievent.EventDetailMaxRunes {
		t.Fatalf("snapshot is %d runes, want one past the detail cap", n)
	}
	written, e := sendLogged(t, sessionkey.PlannerBgKey, text)
	if written != text {
		t.Errorf("CLI was written %d bytes, want the message whole (%d)", len(written), len(text))
	}
	// The rule history/merged pairs the transcript's copy by.
	if want := textutil.ElideSnapshots(text); e.Detail != want {
		t.Errorf("detail is %d runes ending %q, want ElideSnapshots of the message (%d runes)",
			utf8.RuneCountInString(e.Detail), tail(e.Detail), utf8.RuneCountInString(want))
	}
	if !strings.HasSuffix(e.Detail, words) || !strings.HasSuffix(e.Summary, words) {
		t.Errorf("detail ends %q, summary ends %q: the user's words are not in the entry", tail(e.Detail), tail(e.Summary))
	}
}

// Any other session's entry is the message as sent: a snapshot there is the
// user's own text.
func TestSend_OtherSessionEntryKeepsSnapshot(t *testing.T) {
	text := plannerMessage("这份快照为什么这么长？")
	_, e := sendLogged(t, "dashboard:direct:u1:general", text)
	if want := textutil.TruncateRunes(text, clievent.EventDetailMaxRunes); e.Detail != want {
		t.Errorf("detail is %d runes, want the message's head as sent (%d)", utf8.RuneCountInString(e.Detail), utf8.RuneCountInString(want))
	}
}
