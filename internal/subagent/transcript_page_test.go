package subagent

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// pageAll reads r from pos in pages of maxEvents and maxBytes, returning the
// entries, where it ended and the bytes read.
func pageAll(t *testing.T, r *TranscriptReader, pos TranscriptPos, maxEvents, maxBytes int) ([]clievent.EventEntry, TranscriptPos, int) {
	t.Helper()
	var out []clievent.EventEntry
	read := 0
	for range 1000 {
		p, err := r.Page(pos, maxEvents, maxBytes)
		if err != nil {
			t.Fatalf("Page: %v", err)
		}
		if len(p.Events) > maxEvents {
			t.Fatalf("%d events, asked for %d", len(p.Events), maxEvents)
		}
		for _, e := range p.Events {
			out = append(out, e.Entry)
		}
		read += p.Bytes
		pos = p.Next
		if !p.More {
			return out, pos, read
		}
	}
	t.Fatal("pages never end")
	return nil, pos, read
}

func entrySums(ents []clievent.EventEntry) string {
	var b strings.Builder
	for _, e := range ents {
		b.WriteString(e.UUID + " " + e.Type + " " + e.Detail + "\n")
	}
	return b.String()
}

// Pages of any size yield what Tail returned: a record that maps to several
// entries is split between pages, one longer than a page is read whole, and
// blank, dropped and malformed lines cost nothing but their bytes.
func TestTranscriptReader_PageMatchesTail(t *testing.T) {
	t.Parallel()
	// Framed twice: only the first line's frame is stripped, on every page.
	framed := `{"type":"user","message":{"role":"user","content":"` + harnessMark + ` follows:\n  do it"},"timestamp":"2026-05-10T10:00:00Z"}` + "\n"
	body := "\n" + framed + framed +
		spanText("one", "2026-05-10T10:00:01Z") + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"text","text":"b"},{"type":"text","text":"c"}]},"timestamp":"2026-05-10T10:00:02Z"}` + "\n" +
		"not json\n\n" +
		spanText(strings.Repeat("x", 5000), "2026-05-10T10:00:03Z") + "\n" +
		`{"type":"progress"}` + "\n"
	path := tmpFile(t, body+`{"type":"assistant","mess`)
	open := func() (*os.File, error) { return os.Open(path) }
	r := NewTranscriptReaderFrom(path, nil, open, ReaderOpts{StripHarnessFraming: true})
	defer r.Close() //nolint:errcheck
	if p, err := r.Page(TranscriptPos{}, 10, 1<<20); err != nil || p.More || len(p.Events) != 0 {
		t.Fatalf("page before any Tail: %+v, %v", p, err)
	}
	want, err := r.Tail()
	if err != nil || len(want) != 7 || want[0].Detail != "do it" || want[1].Detail == "do it" {
		t.Fatalf("Tail: %+v, %v", want, err)
	}
	for _, maxEvents := range []int{1, 2, 4, 100} {
		for _, maxBytes := range []int{16, 700, 1 << 20} {
			got, _, _ := pageAll(t, r, TranscriptPos{}, maxEvents, maxBytes)
			if entrySums(got) != entrySums(want) {
				t.Errorf("events %d, bytes %d:\n%s\nwant\n%s", maxEvents, maxBytes, entrySums(got), entrySums(want))
			}
		}
	}
	// Resuming after any event yields the rest.
	all, err := r.Page(TranscriptPos{}, 100, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range all.Events {
		if got, _, _ := pageAll(t, r, e.Next, 2, 700); entrySums(got) != entrySums(want[i+1:]) {
			t.Errorf("after event %d:\n%s\nwant\n%s", i, entrySums(got), entrySums(want[i+1:]))
		}
	}
	if more, err := r.Tail(); err != nil || len(more) != 0 {
		t.Errorf("Tail after paging: %d entries, %v; want none", len(more), err)
	}
}

// A page reads about maxBytes of a long transcript, not the rest of it, and
// one that is at the end reads nothing.
func TestTranscriptReader_PageBytesBounded(t *testing.T) {
	t.Parallel()
	line := spanText(strings.Repeat("y", 900), "2026-05-10T10:00:00Z") + "\n"
	r := NewTranscriptReader(tmpFile(t, strings.Repeat(line, 2000)))
	defer r.Close() //nolint:errcheck
	if _, err := r.Tail(); err != nil {
		t.Fatal(err)
	}
	const maxBytes = 64 << 10
	p, err := r.Page(TranscriptPos{}, 1000, maxBytes)
	if err != nil || p.Bytes != maxBytes || len(p.Events) != maxBytes/len(line) {
		t.Fatalf("%d bytes, %d events, %v; want %d bytes and its whole lines", p.Bytes, len(p.Events), err, maxBytes)
	}
	got, end, read := pageAll(t, r, TranscriptPos{}, 1000, maxBytes)
	if total := 2000 * len(line); len(got) != 2000 || read > total*11/10 {
		t.Errorf("%d entries for %d bytes; want 2000 for about %d", len(got), read, total)
	}
	if p, err := r.Page(end, 1000, maxBytes); err != nil || p.Bytes != 0 || p.More {
		t.Errorf("page at the end: %+v, %v; want no read", p, err)
	}
}

// A position outlives a rotation as the new file's start, skips what a
// truncated file lost, and gets an error once the reader has no file.
func TestTranscriptReader_PageFileReplaced(t *testing.T) {
	t.Parallel()
	texts := func(ents []clievent.EventEntry) (out []string) {
		for _, e := range ents {
			out = append(out, e.Summary)
		}
		return out
	}
	path := tmpFile(t, spanText("old1", "")+"\n"+spanText("old2", "")+"\n")
	r := NewTranscriptReader(path)
	defer r.Close() //nolint:errcheck
	tail := func() {
		t.Helper()
		if _, err := r.Tail(); err != nil {
			t.Fatal(err)
		}
	}
	tail()
	_, end, _ := pageAll(t, r, TranscriptPos{}, 10, 1<<20)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(spanText("new1", "")+"\n"+spanText("new2", "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tail()
	got, _, _ := pageAll(t, r, end, 10, 1<<20)
	if !slices.Equal(texts(got), []string{"new1", "new2"}) {
		t.Errorf("after rotation %q, want the new file from its start", texts(got))
	}

	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := pageAll(t, r, TranscriptPos{}, 10, 1<<20); len(got) != 0 {
		t.Errorf("truncated file: %q", texts(got))
	}

	_ = r.Close()
	if p, err := r.Page(TranscriptPos{}, 10, 1<<20); err == nil || len(p.Events) != 0 {
		t.Errorf("closed reader: %+v, %v; want an error", p, err)
	}
}
