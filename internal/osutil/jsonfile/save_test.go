package jsonfile

import (
	"os"
	"path/filepath"
	"testing"
)

// Save makes the directory a store's first write comes before, and writes
// indented JSON only the owner can read.
func TestSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "planner", "state.json")
	for _, v := range []int{1, 2} {
		if err := Save(path, map[string]int{"v": v}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "{\n  \"v\": 2\n}" {
		t.Errorf("file = %q, %v", data, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", fi.Mode(), err)
	}
	if err := Save(path, func() {}); err == nil {
		t.Error("a value JSON has no form for was saved")
	}
	if after, _ := os.ReadFile(path); string(after) != string(data) {
		t.Errorf("a failed save changed the file to %q", after)
	}
}
