package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// countingReaderAt counts the bytes read through it.
type countingReaderAt struct {
	io.ReaderAt
	n int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// synthTranscript writes API rounds as the CLI does: a prompt now and then,
// a response's text and tool_use blocks, their results, and what was queued
// meanwhile under its queue time. Line sizes run from bytes to megabytes (one
// over the carry cap), some lines are undated, timestamps repeat, step back by
// up to 30 s and jump ahead over idle hours.
type synthTranscript struct {
	rnd   *rand.Rand
	now   int64 // unix ms
	lines []string
	times []int64
}

func (s *synthTranscript) add(typ string, ms int64, fields map[string]any) {
	fields["type"] = typ
	fields["uuid"] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", len(s.lines))
	if ms > 0 {
		fields["timestamp"] = time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
		s.times = append(s.times, ms)
	}
	b, _ := json.Marshal(fields)
	s.lines = append(s.lines, string(b))
}

// stamp advances the clock and returns it, at times up to 30 s behind.
func (s *synthTranscript) stamp() int64 {
	s.now += int64(s.rnd.Intn(3)) * int64(s.rnd.Intn(4000))
	if s.rnd.Intn(12) == 0 {
		return s.now - int64(s.rnd.Intn(30_001))
	}
	return s.now
}

func (s *synthTranscript) pad() string {
	n := s.rnd.Intn(6000)
	switch s.rnd.Intn(80) {
	case 0:
		n = s.rnd.Intn(1500 << 10)
	case 1, 2, 3:
		n = s.rnd.Intn(200 << 10)
	}
	return strings.Repeat("x", n)
}

func newSynthTranscript(seed int64, rounds int) *synthTranscript {
	s := &synthTranscript{rnd: rand.New(rand.NewSource(seed)), now: 1767225600000}
	for r := 0; r < rounds; r++ {
		if s.rnd.Intn(8) == 0 {
			s.now += int64(s.rnd.Intn(4 * 3600_000))
			s.add("user", s.stamp(), map[string]any{"message": map[string]any{"role": "user", "content": fmt.Sprintf("ask %d", r)}})
		}
		roundStart := s.now
		id := fmt.Sprintf("msg_%d", r)
		blocks := 1 + s.rnd.Intn(4)
		for b := 0; b < blocks; b++ {
			block := map[string]any{"type": "tool_use", "id": "t", "name": "Bash", "input": map[string]any{"command": s.pad()}}
			if s.rnd.Intn(3) == 0 {
				block = map[string]any{"type": "text", "text": fmt.Sprintf("say %d.%d", r, b)}
			}
			s.add("assistant", s.stamp(), map[string]any{"message": map[string]any{"id": id, "role": "assistant", "content": []any{block}}})
		}
		s.now += int64(s.rnd.Intn(2)) * int64(s.rnd.Intn(600_000)) // a slow tool
		for b := 0; b < blocks; b++ {
			body := s.pad()
			if r == rounds/2 && b == 0 {
				body = strings.Repeat("y", 5<<20)
			}
			s.add("user", s.stamp(), map[string]any{"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": body}}}})
		}
		if s.rnd.Intn(6) == 0 {
			queued := roundStart + s.rnd.Int63n(s.now-roundStart+1)
			msg := map[string]any{"type": "queued_command", "commandMode": "prompt", "prompt": fmt.Sprintf("queued %d", r),
				"source_uuid": fmt.Sprintf("%08x-1111-4000-8000-000000000000", r)}
			if s.rnd.Intn(2) == 0 {
				msg["origin"] = map[string]any{"kind": "peer", "name": "peer", "body": fmt.Sprintf("queued %d", r)}
			}
			s.add("attachment", queued, map[string]any{"attachment": msg})
		}
		for s.rnd.Intn(3) == 0 {
			s.add("file-history-snapshot", 0, map[string]any{"snapshot": s.pad()})
		}
		if s.rnd.Intn(10) == 0 {
			s.add("user", 0, map[string]any{"message": map[string]any{"role": "user", "content": "undated"}})
		}
	}
	return s
}

// forwardPage is the page LoadHistoryTailBeforeCtx must return, cut from the whole
// file read forward.
func forwardPage(all []clievent.EventEntry, beforeMS int64, limit int) []clievent.EventEntry {
	var out []clievent.EventEntry
	for _, e := range all {
		if beforeMS <= 0 || e.Time < beforeMS {
			out = append(out, e)
		}
	}
	return out[max(0, len(out)-limit):]
}

// TestTailBefore_SeekMatchesForwardRead: a page read from the seeked start is
// the page a forward read of the whole file gives, for cursors all over the
// transcript, on and between its timestamps.
func TestTailBefore_SeekMatchesForwardRead(t *testing.T) {
	if testing.Short() {
		t.Skip("platform-neutral parsing; the Linux shards run it")
	}
	t.Parallel()
	for seed := int64(1); seed <= 2; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			claudeDir := makeClaudeDir(t)
			cwd := "/tmp/tail-seek"
			sessionID := "00000000-0000-0000-0000-000000004001"
			s := newSynthTranscript(seed, 100)
			_, path := makeSessionJSONL(t, claudeDir, claudefs.ProjectSlug(cwd), sessionID, nil)
			if err := os.WriteFile(path, []byte(strings.Join(s.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			all, err := LoadHistory(claudeDir, sessionID, cwd)
			if err != nil {
				t.Fatal(err)
			}
			cursors := []int64{0, 1, s.times[0], s.times[0] + 1, s.now - 60_000, s.now, s.now + 1, s.now + 120_000}
			for i := 0; i < 16; i++ {
				cursors = append(cursors, s.times[s.rnd.Intn(len(s.times))]+int64(s.rnd.Intn(3)-1)*int64(s.rnd.Intn(70_000)))
			}
			for _, e := range all {
				if e.Type == clievent.KindPeerMessage || strings.HasPrefix(e.Summary, "queued") {
					cursors = append(cursors, e.Time+1)
				}
			}
			for i, before := range cursors {
				limit := []int{1, 40}[i%2]
				got, err := LoadHistoryTailBeforeCtx(context.Background(), claudeDir, sessionID, cwd, before, limit)
				if err != nil {
					t.Fatal(err)
				}
				want := forwardPage(all, before, limit)
				if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
					t.Fatalf("before=%d limit=%d: %d entries differ from the forward read's %d", before, limit, len(got), len(want))
				}
			}
		})
	}
}

// evenTranscript is n rounds of about 4 KB, one a second from base on.
func evenTranscript(n int, base int64) string {
	var b strings.Builder
	pad := strings.Repeat("x", 4096)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","timestamp":%q,"uuid":"u%d","message":{"id":"m%d","role":"assistant","content":[{"type":"text","text":"say %d"}]},"pad":%q}`+"\n",
			time.UnixMilli(base+int64(i)*1000).UTC().Format(time.RFC3339), i, i, i, pad)
	}
	return b.String()
}

// TestTailBefore_BytesReadDoNotGrowTowardsTheHead: a page costs about the same
// wherever its cursor is, not the bytes between the cursor and EOF.
func TestTailBefore_BytesReadDoNotGrowTowardsTheHead(t *testing.T) {
	t.Parallel()
	const rounds, limit, base = 4000, 100, 1767225600000
	text := evenTranscript(rounds, base)
	size := int64(len(text))
	for _, at := range []int{3900, 2000, 400, 101} {
		r := &countingReaderAt{ReaderAt: strings.NewReader(text)}
		got, err := parseTailOpts(context.Background(), r, size, int64(base+at*1000), limit, tailOpts{toolImages: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != limit || got[limit-1].Summary != fmt.Sprintf("say %d", at-1) {
			t.Fatalf("cursor at round %d: %d entries", at, len(got))
		}
		t.Logf("cursor at round %d of %d: read %d KB of %d KB", at, rounds, r.n>>10, size>>10)
		if r.n > 2<<20 {
			t.Errorf("cursor at round %d: read %d bytes of %d, want at most 2 MiB", at, r.n, size)
		}
	}
}

// TestTailBefore_FindsLineSteppedBack30s: a line written 30 s behind the ones
// before it is still on the page whose cursor is just past it.
func TestTailBefore_FindsLineSteppedBack30s(t *testing.T) {
	t.Parallel()
	const base = 1767225600000
	rounds := strings.SplitAfter(evenTranscript(1000, base), "\n")
	var b strings.Builder
	for i, line := range rounds {
		b.WriteString(line)
		if i%50 == 40 {
			b.WriteString(userJSONLLineAt(fmt.Sprintf("late %d", i), base/1000+int64(i)-30) + "\n")
		}
	}
	text := b.String()
	for i := 40; i < 1000; i += 50 {
		got, err := parseTailOpts(context.Background(), strings.NewReader(text), int64(len(text)), base+int64(i-30)*1000+1, 1, tailOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("late %d", i); len(got) != 1 || got[0].Summary != want {
			t.Errorf("page before round %d = %+v, want %q", i-30, got, want)
		}
	}
}

// TestTailBefore_FindsMessageQueuedDuringASlowTool: a cross-session message
// that waited ten minutes for a tool lies behind lines ten minutes newer and
// is still the newest entry of the page just past it.
func TestTailBefore_FindsMessageQueuedDuringASlowTool(t *testing.T) {
	t.Parallel()
	const rounds, base = 600, 1767225600000
	at := func(sec int64) string { return time.UnixMilli(base + sec*1000).UTC().Format(time.RFC3339) }
	text := evenTranscript(rounds, base) +
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"uuid":"a","message":{"id":"slow","role":"assistant","content":[{"type":"tool_use","id":"t","name":"Bash","input":{}}]}}`+"\n", at(rounds)) +
		fmt.Sprintf(`{"type":"user","timestamp":%q,"uuid":"b","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"done"}]}}`+"\n", at(rounds+600)) +
		fmt.Sprintf(`{"type":"attachment","timestamp":%q,"uuid":"c","attachment":{"type":"queued_command","source_uuid":"d","origin":{"kind":"peer","name":"p","body":"queued"}}}`+"\n", at(rounds+1)) +
		evenTranscript(rounds, base+(rounds+601)*1000)
	got, err := parseTailOpts(context.Background(), strings.NewReader(text), int64(len(text)), base+(rounds+1)*1000+1, 2, tailOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Summary != fmt.Sprintf("say %d", rounds-1) || got[1].Summary != "queued" {
		t.Fatalf("got %+v, want the last text before the tool and the queued message", got)
	}
}

// TestTailBefore_SameLinesOverTheCarryCap: whether a line just over the carry
// cap is dropped depends on where the chunk edges fall, so a seeked read must
// keep the edges of a read from EOF.
func TestTailBefore_SameLinesOverTheCarryCap(t *testing.T) {
	if testing.Short() {
		t.Skip("platform-neutral parsing; the Linux shards run it")
	}
	t.Parallel()
	const base = 1767225600000
	later := evenTranscript(400, base+3600_000)
	big := userJSONLLineAt("big "+strings.Repeat("x", 4<<20+tailChunkSize/2), base/1000) + "\n"
	kept := 0
	for shift := 0; shift < 4; shift++ {
		text := big + later + strings.Repeat(" ", shift*tailChunkSize/4) + "\n"
		read := func(size, before int64) []clievent.EventEntry {
			got, err := parseTailOpts(context.Background(), strings.NewReader(text), size, before, 500, tailOpts{})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		size := int64(len(text))
		want := forwardPage(read(size, 0), base+1, 500)
		if got := read(size, base+1); len(got) != len(want) {
			t.Errorf("shift %d: seeked read kept %d big lines, a read from EOF %d", shift, len(got), len(want))
		}
		kept += len(want)
	}
	if kept == 0 || kept == 4 {
		t.Fatalf("big line kept in %d of 4 layouts; the test needs both outcomes", kept)
	}
}

// TestTailBefore_LongUndatedRunFallsBack: a run of undated lines longer than a
// probe leaves the read starting later and loses nothing.
func TestTailBefore_LongUndatedRunFallsBack(t *testing.T) {
	t.Parallel()
	claudeDir := makeClaudeDir(t)
	cwd := "/tmp/tail-undated"
	sessionID := "00000000-0000-0000-0000-000000004003"
	lines := []string{userJSONLLineAt("first", 1767225600), userJSONLLineAt("second", 1767225601)}
	snapshot := `{"type":"file-history-snapshot","pad":"` + strings.Repeat("x", 1<<20) + `"}`
	for i := 0; i < 24; i++ {
		lines = append(lines, snapshot)
	}
	lines = append(lines, userJSONLLineAt("last", 1767229200))
	makeSessionJSONL(t, claudeDir, claudefs.ProjectSlug(cwd), sessionID, lines)
	got, err := LoadHistoryTailBeforeCtx(context.Background(), claudeDir, sessionID, cwd, 1767225602000, 10)
	if err != nil || len(got) != 2 || got[0].Summary != "first" || got[1].Summary != "second" {
		t.Fatalf("got %+v, %v; want first, second", got, err)
	}
}

// TestTailWindow_StopsAtTheFloor: in a tool-heavy transcript, whose few texts
// would take the read back to its head, the floor bounds the bytes read.
func TestTailWindow_StopsAtTheFloor(t *testing.T) {
	t.Parallel()
	const lines, base = 4000, 1767225600000
	pad := strings.Repeat("x", 4096)
	var b strings.Builder
	for i := 0; i < lines; i++ {
		block := fmt.Sprintf(`{"type":"tool_use","id":"t","name":"Bash","input":{"command":"%s"}}`, pad)
		if i%100 == 0 {
			block = fmt.Sprintf(`{"type":"text","text":"say %d"}`, i)
		}
		fmt.Fprintf(&b, `{"type":"assistant","timestamp":%q,"uuid":"u%d","message":{"id":"m%d","role":"assistant","content":[%s]}}`+"\n",
			time.UnixMilli(base+int64(i)*1000).UTC().Format(time.RFC3339), i, i, block)
	}
	size := int64(b.Len())
	r := &countingReaderAt{ReaderAt: strings.NewReader(b.String())}
	got, err := parseTailOpts(context.Background(), r, size, base+3000_000, 100, tailOpts{floorMS: base + 2800_000})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 || got[len(got)-1].Summary != "say 2900" || got[len(got)-2].Summary != "say 2800" {
		t.Fatalf("entries = %+v, want say 2800 and say 2900 last", got)
	}
	t.Logf("read %d KB of %d KB", r.n>>10, size>>10)
	if r.n > 3<<20 {
		t.Errorf("read %d bytes of %d, want at most 3 MiB", r.n, size)
	}
}

// TestTailWindow_ReadsPastALineSteppedBack: a line below the floor does not
// end the read while the ones written before it may still be above.
func TestTailWindow_ReadsPastALineSteppedBack(t *testing.T) {
	t.Parallel()
	const base = 1767225600
	text := userJSONLLineAt("above", base+100) + "\n" + userJSONLLineAt("below", base+70) + "\n"
	got, err := parseTailOpts(context.Background(), strings.NewReader(text), int64(len(text)), 0, 10, tailOpts{floorMS: (base + 90) * 1000})
	if err != nil || len(got) == 0 || got[0].Summary != "above" {
		t.Fatalf("got %+v, %v; want the entry above the floor", got, err)
	}
}

// TestLoadHistoryChainWindow_OnlyLeavesOutBelowTheFloor: against the read
// without a floor, a chain loses only entries older than it, also where a
// resumed transcript repeats and overlaps the one it came from.
func TestLoadHistoryChainWindow_OnlyLeavesOutBelowTheFloor(t *testing.T) {
	if testing.Short() {
		t.Skip("platform-neutral parsing; the Linux shards run it")
	}
	t.Parallel()
	claudeDir := makeClaudeDir(t)
	cwd := "/tmp/tail-window"
	s := newSynthTranscript(7, 36)
	n := len(s.lines)
	files := [][]string{s.lines[:n/3], s.lines[n/4 : n*2/3], append(append([]string(nil), s.lines[n/3:n/2]...), s.lines[n*2/3:]...)}
	ids := make([]string, len(files))
	for i, lines := range files {
		ids[i] = fmt.Sprintf("00000000-0000-0000-0000-00000000500%d", i)
		_, path := makeSessionJSONL(t, claudeDir, claudefs.ProjectSlug(cwd), ids[i], nil)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var hl claudefs.Line
		for k := len(lines) - 1; hl.Timestamp == ""; k-- {
			_ = json.Unmarshal([]byte(lines[k]), &hl)
		}
		written := time.UnixMilli(claudefs.TimestampMillis(hl.Timestamp) + 30_000)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
	}
	ids = append([]string{"00000000-0000-0000-0000-00000000dead"}, ids...)
	ctx := context.Background()
	shorter := 0
	for i := 0; i < 24; i++ {
		before := s.times[s.rnd.Intn(len(s.times))]
		floor := before - int64(s.rnd.Intn(4*3600_000))
		limit := 1 + s.rnd.Intn(60)
		all := LoadHistoryChainBeforeCtx(ctx, claudeDir, ids, cwd, before, limit)
		got := LoadHistoryChainWindowCtx(ctx, claudeDir, ids, cwd, floor, before, limit)
		if len(got) < len(all) {
			shorter++
		}
		if a, b := fromFloor(all, floor), fromFloor(got, floor); !reflect.DeepEqual(a, b) {
			t.Fatalf("before=%d floor=%d limit=%d: %d entries from the floor on, want %d", before, floor, limit, len(b), len(a))
		}
	}
	if shorter == 0 {
		t.Fatal("the floor never left anything out")
	}
}

func fromFloor(entries []clievent.EventEntry, floor int64) []clievent.EventEntry {
	var out []clievent.EventEntry
	for _, e := range entries {
		if e.Time >= floor {
			out = append(out, e)
		}
	}
	return out
}
