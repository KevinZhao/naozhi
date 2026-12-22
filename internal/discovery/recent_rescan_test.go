package discovery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rescanProject is a workspace with an empty project dir, and a scan over it.
func rescanProject(t *testing.T) (projDir string, scan func(exclude map[string]bool) map[string]RecentSession) {
	t.Helper()
	root, claudeDir, _, encodedDir := makeWorkspace(t)
	projDir = filepath.Join(claudeDir, "projects", encodedDir)
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return projDir, func(exclude map[string]bool) map[string]RecentSession {
		got := map[string]RecentSession{}
		for _, s := range recentSessionsUnder(context.Background(), root, claudeDir, 0, 30*24*time.Hour, exclude, nil) {
			got[s.SessionID] = s
		}
		return got
	}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRecentSessions_RescanWithUnmovedDirMtime: an append to a transcript and a
// transcript created within the directory mtime's granularity both leave the
// directory mtime where it was, and the next scan must still report them.
func TestRecentSessions_RescanWithUnmovedDirMtime(t *testing.T) {
	t.Parallel()
	projDir, scan := rescanProject(t)
	const continued, created = "abababab-0001-0001-0001-000000000001", "abababab-0001-0001-0001-000000000002"
	path := filepath.Join(projDir, continued+".jsonl")
	old := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
	writeJSONLFile(t, path, []string{userJSONLLine("user", "one")})
	for _, p := range []string{path, projDir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if got := scan(nil)[continued].LastActive; got != old.UnixMilli() {
		t.Fatalf("first scan: last active %d, want %d", got, old.UnixMilli())
	}

	appendLine(t, path, userJSONLLine("user", "two"))
	writeJSONLFile(t, filepath.Join(projDir, created+".jsonl"), []string{userJSONLLine("user", "new")})
	if err := os.Chtimes(projDir, old, old); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got := scan(nil)
	if la := got[continued].LastActive; la != fi.ModTime().UnixMilli() {
		t.Errorf("continued session: last active is %v behind its transcript", fi.ModTime().Sub(time.UnixMilli(la)))
	}
	if p := got[continued].LastPrompt; p != "one" {
		t.Errorf("continued session: prompt %q, want the first one", p)
	}
	if p := got[created].LastPrompt; p != "new" {
		t.Errorf("created session: prompt %q, want new (missing from the scan?)", p)
	}
}

// procReadBytes is the process's cumulative read(2) byte count.
func procReadBytes(t *testing.T) (n int64) {
	t.Helper()
	b, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Skip("needs /proc/self/io")
	}
	if _, err := fmt.Sscanf(string(b), "rchar: %d", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestRecentSessions_RescanDoesNotRereadTranscripts: only the first scan reads
// transcript bodies. A session that left the results in between (live, so
// excluded) and one that grew keep their prompt, and one with no prompt to find
// is not read again either. Not parallel: the byte count is process-wide.
func TestRecentSessions_RescanDoesNotRereadTranscripts(t *testing.T) {
	projDir, scan := rescanProject(t)
	pad := assistantJSONLLine(strings.Repeat("y", 100*1024))
	const n = 20
	sid := func(i int) string { return fmt.Sprintf("cdcdcdcd-0001-0001-0001-%012d", i) }
	path := func(i int) string { return filepath.Join(projDir, sid(i)+".jsonl") }
	for i := range n {
		lines := []string{pad, userJSONLLine("user", "hello")}
		if i == n-1 {
			lines = lines[:1]
		}
		writeJSONLFile(t, path(i), lines)
	}
	measure := func(exclude map[string]bool) (map[string]RecentSession, int64) {
		before := procReadBytes(t)
		got := scan(exclude)
		return got, procReadBytes(t) - before
	}
	check := func(name string, got map[string]RecentSession) {
		t.Helper()
		if len(got) != n {
			t.Fatalf("%s: %d sessions, want %d", name, len(got), n)
		}
		for i := range n - 1 {
			if p := got[sid(i)].LastPrompt; p != "hello" {
				t.Errorf("%s: session %d prompt %q, want hello", name, i, p)
			}
		}
	}

	got, first := measure(nil)
	check("first scan", got)
	if first < n*100*1024 {
		t.Fatalf("first scan read %d bytes, want every transcript read", first)
	}
	measure(map[string]bool{sid(0): true})
	appendLine(t, path(1), pad)
	got, again := measure(nil)
	check("rescan", got)
	if again > 50*1024 {
		t.Errorf("rescan read %d bytes (first scan %d); no transcript needs reading again", again, first)
	}
}

// TestFirstPromptMemo: a stored prompt holds until the file at the path is
// another one or has shrunk; an empty result until the file changes; a failed
// read is not stored.
func TestFirstPromptMemo(t *testing.T) {
	t.Parallel()
	m := &firstPromptMemo{entries: map[string]*firstPromptEntry{}}
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	want := func(step, prompt string) {
		t.Helper()
		if got := m.get(path); got != prompt {
			t.Errorf("%s: prompt %q, want %q", step, got, prompt)
		}
	}
	want("missing file", "")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	want("unreadable", "")
	if len(m.entries) != 0 {
		t.Errorf("a failed read was stored: %v", m.entries)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	writeJSONLFile(t, path, []string{assistantJSONLLine("no user turn yet")})
	want("no prompt yet", "")
	appendLine(t, path, userJSONLLine("user", "first"))
	want("prompt appended", "first")
	appendLine(t, path, userJSONLLine("user", "second"))
	want("grown", "first")

	writeJSONLFile(t, path, []string{userJSONLLine("user", "cut")})
	want("shrunk", "cut")

	other := filepath.Join(dir, "other")
	writeJSONLFile(t, other, []string{userJSONLLine("user", "a longer replacement prompt")})
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	want("replaced", "a longer replacement prompt")
}

// TestFirstPromptMemo_Trim: over the cap, only the entries looked up since the
// given instant stay; at or under it, all do.
func TestFirstPromptMemo_Trim(t *testing.T) {
	t.Parallel()
	since := time.Now()
	m := &firstPromptMemo{entries: map[string]*firstPromptEntry{"used": {used: since}}}
	for i := range firstPromptMemoCap - 1 {
		m.entries[fmt.Sprint(i)] = &firstPromptEntry{used: since.Add(-time.Second)}
	}
	m.trim(since)
	if len(m.entries) != firstPromptMemoCap {
		t.Fatalf("at the cap: %d entries left, want %d", len(m.entries), firstPromptMemoCap)
	}
	m.entries["one more"] = &firstPromptEntry{used: since.Add(-time.Second)}
	m.trim(since)
	if len(m.entries) != 1 || m.entries["used"] == nil {
		t.Errorf("over the cap: %d entries left, want only the used one", len(m.entries))
	}
}
