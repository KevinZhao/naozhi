package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/config"
	"github.com/naozhi/naozhi/internal/notify"
)

func TestUseConfiguredTimezone(t *testing.T) {
	system := time.Local
	t.Cleanup(func() { time.Local = system })
	time.Local = time.UTC

	night := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC) // 23:00 in Shanghai
	noon := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)   // 12:00 in Shanghai

	cfg := &config.Config{}
	useConfiguredTimezone(cfg)
	if time.Local != time.UTC {
		t.Fatalf("no cron.timezone: local time moved to %v", time.Local)
	}
	cfg.Cron.Timezone = "Asia/Shanghai"
	useConfiguredTimezone(cfg)
	if !notify.Quiet(night.Local()) || notify.Quiet(noon.Local()) {
		t.Errorf("quiet hours do not follow cron.timezone: 23:00 quiet=%v, 12:00 quiet=%v",
			notify.Quiet(night.Local()), notify.Quiet(noon.Local()))
	}
}

// TestGateway_RunsInConfiguredTimezone starts the gateway with no usable
// backend, so it exits right after its first log lines, and reads their zone.
func TestGateway_RunsInConfiguredTimezone(t *testing.T) {
	if os.Getenv("NAOZHI_TZ_TEST_CONFIG") != "" {
		os.Args = []string{"naozhi", "--config", os.Getenv("NAOZHI_TZ_TEST_CONFIG")}
		main()
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "schema_version: 2\ncli:\n  backend: claude\n  path: " + dir + "/none\n" +
		"session:\n  store_path: " + dir + "/sessions.json\n  cwd: " + dir + "\n" +
		"cron:\n  store_path: " + dir + "/cron.json\n  timezone: Asia/Shanghai\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGateway_RunsInConfiguredTimezone$")
	cmd.Env = append(os.Environ(), "TZ=UTC", "HOME="+dir, "NAOZHI_TZ_TEST_CONFIG="+path)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the gateway started without a backend:\n%s", out)
	}
	if !strings.Contains(string(out), "+08:00") {
		t.Errorf("log times are not in Asia/Shanghai:\n%s", out)
	}
}
