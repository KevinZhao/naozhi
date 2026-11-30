package claudefs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastContextTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5,"output_tokens":7}}}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":200000,"cache_creation_input_tokens":60000,"output_tokens":9}}}`,
		// A sub-agent's line and a trailing non-assistant line are skipped.
		`{"type":"assistant","isSidechain":true,"message":{"usage":{"input_tokens":1,"cache_read_input_tokens":1,"cache_creation_input_tokens":1}}}`,
		`{"type":"system","subtype":"turn_duration"}`,
		`{"type":"assistant","message":{"usage":`, // mid-write
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	n, found, err := LastContextTokens(path)
	if err != nil || !found || n != 260003 {
		t.Fatalf("LastContextTokens = %d, %v, %v; want 260003, true, nil", n, found, err)
	}
	// The first call's is what the conversation began with.
	if n, found, err := FirstContextTokens(path); err != nil || !found || n != 115 {
		t.Fatalf("FirstContextTokens = %d, %v, %v; want 115, true, nil", n, found, err)
	}

	// A call that failed before the model answered is no first call.
	failed := `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","usage":{"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`
	if err := os.WriteFile(path, []byte(failed+"\n"+strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, found, err := FirstContextTokens(path); err != nil || !found || n != 115 {
		t.Fatalf("FirstContextTokens past a failed call = %d, %v, %v; want 115, true, nil", n, found, err)
	}
	if err := os.WriteFile(path, []byte(failed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, found, err := FirstContextTokens(path); err != nil || found || n != 0 {
		t.Fatalf("only a failed call, first: %d, %v, %v", n, found, err)
	}

	if err := os.WriteFile(path, []byte(lines[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, found, err := LastContextTokens(path); err != nil || found || n != 0 {
		t.Fatalf("no assistant line: %d, %v, %v", n, found, err)
	}
	if n, found, err := FirstContextTokens(path); err != nil || found || n != 0 {
		t.Fatalf("no assistant line, first: %d, %v, %v", n, found, err)
	}
	if _, _, err := LastContextTokens(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("missing file: want an error")
	}
	if _, _, err := FirstContextTokens(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("missing file, first: want an error")
	}
}
