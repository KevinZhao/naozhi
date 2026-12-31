package selfupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// install.sh runs under `set -euo pipefail`, where a grep that finds nothing
// ends the script unless guarded. A release without the macOS audio helper
// must still finish, and one without the binary's checksum must say so.
func TestInstallScript_MissingChecksumEntries(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("no bash: %v", err)
	}
	const payload = "fake binary"
	cases := []struct {
		name, checksums, wantOut string
		wantOK                   bool
	}{
		{"no audio helper", sha256Hex([]byte(payload)) + "  naozhi-darwin-arm64\n", "naozhi v0.0.3 installed", true},
		{"no binary entry", "", "checksum entry for naozhi-darwin-arm64 missing", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, prefix := t.TempDir(), t.TempDir()
			fakes := map[string]string{
				"uname": `[ "$1" = -s ] && echo Darwin || echo arm64`,
				"xattr": "exit 0",
				// curl … -o <dest> <url>
				"curl": `while [ $# -gt 1 ]; do [ "$1" = -o ] && dest="$2"; shift; done
case "$1" in */checksums.txt) printf %s "$FAKE_CHECKSUMS" ;; *) printf %s "$FAKE_BINARY" ;; esac > "$dest"`,
			}
			for name, body := range fakes {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(bash, filepath.Join("..", "..", "install.sh"))
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+prefix,
				"NAOZHI_PREFIX="+prefix, "NAOZHI_VERSION=v0.0.3",
				"FAKE_BINARY="+payload, "FAKE_CHECKSUMS="+tc.checksums)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Errorf("install.sh exit = %v, want success %v", err, tc.wantOK)
			}
			if !strings.Contains(string(out), tc.wantOut) {
				t.Errorf("output lacks %q:\n%s", tc.wantOut, out)
			}
		})
	}
}
