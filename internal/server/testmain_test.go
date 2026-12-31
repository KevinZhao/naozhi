package server

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMain points HOME and CLAUDE_PROJECTS_DIR at an empty directory. Every
// Server a test builds warms the history cache from the claude directory
// under HOME; on a developer machine that read the operator's real sessions
// and scanned the filesystem for their workspaces, so the package depended on
// the host. Tests that need their own home still t.Setenv it.
//
// PATH is the system directories: every Server also probes each installed CLI
// for its version. node stays for palette_key_sanitize_parity_test.go.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	home, err := os.MkdirTemp("", "naozhi-server-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "server tests: temp HOME:", err)
		return 1
	}
	defer os.RemoveAll(home)
	os.Setenv("HOME", home)
	os.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(home, ".claude", "projects"))
	path := "/usr/bin:/bin:/usr/sbin:/sbin"
	if node, err := exec.LookPath("node"); err == nil {
		path += ":" + filepath.Dir(node)
	}
	os.Setenv("PATH", path)
	return m.Run()
}
