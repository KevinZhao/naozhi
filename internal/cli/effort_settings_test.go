package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A claude session's tier usually comes from a settings file, not `--effort`:
// without it the dashboard shows no tier and no way to change it.
func TestEffortFromSpawn(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	write := func(path, body string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, path, body)
		return path
	}
	dir := t.TempDir()
	high := write(filepath.Join(dir, "high.json"), `{"effortLevel":"high"}`)
	unset := write(filepath.Join(dir, "unset.json"), `{"model":"opus"}`)
	unknown := write(filepath.Join(dir, "unknown.json"), `{"effortLevel":"--ultra"}`)
	broken := write(filepath.Join(dir, "broken.json"), `{`)
	write(filepath.Join(home, ".claude", "settings.json"), `{"effortLevel":"low"}`)
	write(filepath.Join(cwd, ".claude", "settings.json"), `{"effortLevel":"medium"}`)
	bare := t.TempDir()

	cases := []struct {
		name string
		args []string
		cwd  string
		want string
	}{
		{"settings file", []string{"--setting-sources", "", "--settings", high}, cwd, "high"},
		{"flag outranks settings", []string{"--settings", high, "--effort", "max"}, cwd, "max"},
		{"settings file outranks project", []string{"--setting-sources", "project,local", "--settings", high}, cwd, "high"},
		{"project when the file is silent", []string{"--setting-sources", "project,local", "--settings", unset}, cwd, "medium"},
		{"project outranks user", []string{"--setting-sources", "user,project,local"}, cwd, "medium"},
		{"user", []string{"--setting-sources", "user,project,local"}, bare, "low"},
		{"sources not listed are not read", []string{"--setting-sources", "", "--settings", unset}, cwd, ""},
		{"unknown tier", []string{"--setting-sources", "user", "--settings", unknown}, cwd, ""},
		{"malformed file", []string{"--settings", broken}, cwd, ""},
		{"no settings in argv", []string{"acp"}, cwd, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effortFromSpawn(tc.args, tc.cwd); got != tc.want {
				t.Errorf("effortFromSpawn(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}

	// The argv BuildArgs emits, through the call the reconnect path makes.
	p, srv := shimTestPair(&ClaudeProtocol{})
	defer srv.conn.Close()
	p.SeedFromSpawnArgs((&ClaudeProtocol{}).BuildArgs(SpawnOptions{SettingsFile: unset, SessionSettingsFile: high}), unset, cwd)
	if got := p.Effort(); got != "high" {
		t.Errorf("Effort() = %q, want high from the per-session settings file", got)
	}
}
