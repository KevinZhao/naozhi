package runhistory

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSweepStale(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := now.Add(-DefaultKeepWindow - time.Hour)
	// put makes key's directory with files, all of it dated at.
	put := func(name string, at time.Time, files ...string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(filepath.Join(dir, f), at, at); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	gone := put(dirHashFor("gone"), old, "a.json", "b.json.corrupt.1.x")
	empty := put(dirHashFor("empty"), old)
	fresh := put(dirHashFor("fresh"), now, "a.json")
	foreign := put(dirHashFor("foreign"), old, "notes.txt")
	other := put("not-a-session", old, "a.json")

	// The worker sweeps as it starts, before the first run it is handed.
	st := NewStore(root, 0, 0)
	st.Close()

	for dir, want := range map[string]bool{gone: false, empty: false, fresh: true, foreign: true, other: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Errorf("%s: there %v, want %v", filepath.Base(dir), err == nil, want)
		}
	}
	if _, err := os.Stat(filepath.Join(foreign, "notes.txt")); err != nil {
		t.Errorf("a file that is no record was removed: %v", err)
	}
}
