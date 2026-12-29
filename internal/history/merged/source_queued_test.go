package merged

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/history/claudejsonl"
)

// A message sent while a turn runs waits in the CLI's queue: the event log has
// it at the time it was sent, the transcript at the time it was taken up.

func userRow(uuid string, t int64, text string) clievent.EventEntry {
	return clievent.EventEntry{UUID: uuid, Time: t, Type: clievent.KindUser, Detail: text}
}

// pageBack reads src as the dashboard and its export do, from the newest page
// on: each page is asked for with before = the oldest Time held + 1, and what
// is held already is dropped by UUID.
func pageBack(t *testing.T, src *Source, limit int) []string {
	t.Helper()
	held := map[string]bool{}
	var out []string
	before := int64(0)
	for range 1000 {
		page, err := src.LoadBefore(context.Background(), before, limit)
		if err != nil {
			t.Fatal(err)
		}
		fresh := false
		for _, e := range page {
			if !held[e.UUID] {
				held[e.UUID], fresh = true, true
				out = append(out, e.UUID)
			}
		}
		if !fresh {
			return out
		}
		before = page[0].Time + 1
	}
	t.Fatal("paging does not end")
	return nil
}

// TestMerged_QueuedMessageOnceAcrossPages: a message's two copies may sit on
// two pages, the transcript's on the newer one. It is still shown once, and so
// is every other row.
func TestMerged_QueuedMessageOnceAcrossPages(t *testing.T) {
	const t0 = int64(1767225600000)
	for _, queued := range []int64{4_000, 90_000, contentSkewLeadMS} {
		for _, limit := range []int{3, 10, 40, 500} {
			local := []clievent.EventEntry{userRow("first", t0-5_000, "跑测试"), userRow("queued", t0, "继续")}
			fallback := []clievent.EventEntry{userRow("c-first", t0-4_990, "跑测试")}
			// The turn it waited for, 60 tool rows no transcript entry pairs with.
			for i := range int64(60) {
				local = append(local, clievent.EventEntry{
					UUID: fmt.Sprint("tool", i), Time: t0 + 1 + i*(queued-2)/60, Type: "tool_use", Detail: fmt.Sprint("Bash ", i),
				})
			}
			fallback = append(fallback, userRow("c-queued", t0+queued, "继续"))
			want := make([]string, 0, len(local))
			for _, e := range local {
				want = append(want, e.UUID)
			}
			got := pageBack(t, &Source{Local: pageSource{entries: local}, Fallback: &flooredSource{pageSource: pageSource{entries: fallback}}}, limit)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				extra := slices.DeleteFunc(slices.Clone(got), func(u string) bool { return slices.Contains(want, u) })
				t.Errorf("queued %d ms, pages of %d: %d rows, want %d; not in the event log: %v", queued, limit, len(got), len(want), extra)
			}
		}
	}
}

// TestMerged_RepeatedSentenceKeepsItsCount: the same sentence sent twice while
// a turn runs is two rows, and one more the transcript alone has (typed in a
// terminal) is a third, whichever way the local rows pair.
func TestMerged_RepeatedSentenceKeepsItsCount(t *testing.T) {
	const t0 = int64(1767225600000)
	twice := []clievent.EventEntry{userRow("l1", t0, "继续"), userRow("l2", t0+2_000, "继续")}
	tests := []struct {
		name            string
		local, fallback []clievent.EventEntry
		want            []string
	}{
		{"both copies queued", twice,
			[]clievent.EventEntry{userRow("c1", t0+60_000, "继续"), userRow("c2", t0+61_000, "继续")},
			[]string{"l1", "l2"}},
		{"a third in the transcript alone", twice,
			[]clievent.EventEntry{userRow("c1", t0+60_000, "继续"), userRow("c2", t0+61_000, "继续"), userRow("c3", t0+90_000, "继续")},
			[]string{"l1", "l2", "c3"}},
		{"another text between", []clievent.EventEntry{userRow("l1", t0, "继续"), userRow("l2", t0+1_000, "停")},
			[]clievent.EventEntry{userRow("c1", t0+60_000, "继续"), userRow("c2", t0+61_000, "停下")},
			[]string{"l1", "l2", "c2"}},
		{"its own copy matched by UUID", twice[:1],
			[]clievent.EventEntry{userRow("l1", t0+60_000, "继续"), userRow("c2", t0+90_000, "继续")},
			[]string{"l1", "c2"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&Source{Local: pageSource{entries: tc.local}, Fallback: pageSource{entries: tc.fallback}}).LoadBefore(context.Background(), 0, 100)
			if err != nil || !slices.Equal(uuids(got), tc.want) {
				t.Errorf("got %v, %v, want %v", uuids(got), err, tc.want)
			}
		})
	}
}

// TestMerged_QueuedAttachmentShownOnce: the transcript has a queued message as
// a queued_command attachment. With the event log's copy it shows once, whether
// that copy has the uuid sent to the CLI or, logged by an older version, one of
// its own; without an event log the transcript's shows.
func TestMerged_QueuedAttachmentShownOnce(t *testing.T) {
	const cwd, sid = "/tmp/queued-once", "00000000-0000-0000-0000-000000004003"
	const t0 = int64(1767225600000) // 2026-01-01T00:00:00Z
	claudeDir := t.TempDir()
	path := claudefs.SessionJSONL(claudeDir, cwd, sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"继续","source_uuid":"8bd2fc7b-a013-49d9-8152-22b5a1bdcc9b"},"uuid":"aaf266c9-af6e-4188-9e13-451bd145d56d","timestamp":"2026-01-01T00:00:00.005Z"}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const sent = "8bd2fc7ba01349d9815222b5a1bdcc9b"
	for name, tc := range map[string]struct {
		local []clievent.EventEntry
		want  string
	}{
		"same uuid":    {[]clievent.EventEntry{userRow(sent, t0, "继续")}, sent},
		"own uuid":     {[]clievent.EventEntry{userRow("l1", t0, "继续")}, "l1"},
		"no event log": {nil, sent},
	} {
		src := &Source{Local: pageSource{entries: tc.local}, Fallback: claudejsonl.New(claudeDir, cwd, func() []string { return []string{sid} })}
		got, err := src.LoadBefore(context.Background(), 0, 100)
		if err != nil || !slices.Equal(uuids(got), []string{tc.want}) {
			t.Errorf("%s: %v, %v, want %s once", name, uuids(got), err, tc.want)
		}
	}
}
