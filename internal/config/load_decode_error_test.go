package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestLoadDecodeErrorDoesNotEchoSecret is the reason the description is built
// from parts: yaml.v3 quotes a value's first 7 bytes, or all of a value of 10
// bytes or fewer, and after ${VAR} expansion that value can be a secret.
func TestLoadDecodeErrorDoesNotEchoSecret(t *testing.T) {
	cases := []struct {
		name, secret string
		forbidden    []string
	}{
		{name: "long value", secret: "sk-SECRET-VALUE-1234", forbidden: []string{"sk-SECRET-VALUE-1234", "sk-SECR"}},
		{name: "short value", secret: "sk-SHORT1", forbidden: []string{"sk-SHORT1", "sk-SHO"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NAOZHI_TEST_DECODE_SECRET", tc.secret)
			for _, field := range []string{"cron:\n  auto_pause_after_failures", "server:\n  trusted_proxy"} {
				_, err := Load(writeCfg(t, field+": ${NAOZHI_TEST_DECODE_SECRET}\n"))
				if err == nil {
					t.Fatalf("%s: Load succeeded, want a decode error", field)
				}
				if !strings.Contains(err.Error(), "line 2: cannot unmarshal !!str into") {
					t.Errorf("err = %q, want the line and target type", err)
				}
				for _, f := range tc.forbidden {
					if strings.Contains(err.Error(), f) {
						t.Errorf("err = %q echoes %q", err, f)
					}
				}
			}
		})
	}
}

// Shapes Load cannot easily produce: each must drop the file-derived text,
// which after ${VAR} expansion may be a secret.
func TestDescribeDecodeErrorDropsFileText(t *testing.T) {
	for _, err := range []error{
		&yaml.TypeError{Errors: []string{"line 5: cannot unmarshal !sk-TAG `v` into bool"}},
		&yaml.TypeError{Errors: []string{`line 9: mapping key "sk-KEY" already defined at line 7`}},
		&yaml.TypeError{Errors: []string{"line 6: something new `sk-NEW`"}},
		&yaml.TypeError{Errors: []string{"line 6: cannot unmarshal !!str `v` into sk-`BAD`"}},
		&yaml.TypeError{Errors: []string{"sk-NOLINE"}},
		errors.New("yaml: cannot decode !!str `sk-PLAIN` as a !!null"),
	} {
		if got := describeDecodeError(err); strings.Contains(got, "sk-") {
			t.Errorf("describeDecodeError(%q) = %q echoes file text", err, got)
		}
	}
}

// A syntax error names its line, and nothing else of the file: after ${VAR}
// expansion any of it may be a secret.
func TestLoadSyntaxErrorNamesLine(t *testing.T) {
	t.Setenv("NAOZHI_TEST_SYNTAX_SECRET", "sk-SECRET-VALUE-1234")
	for _, tc := range []struct{ name, body, want string }{
		{"bad indentation", "server:\n  addr: \"127.0.0.1:1\"\n  dashboard_token: ${NAOZHI_TEST_SYNTAX_SECRET}\n    trusted_proxy: true\n", "yaml syntax error near line "},
		{"tab", "server:\n\taddr: ${NAOZHI_TEST_SYNTAX_SECRET}\n", "yaml syntax error near line "},
		{"no line, echoes the anchor", "server:\n  addr: *sk-ANCHOR\n", "yaml syntax error"},
	} {
		_, err := Load(writeCfg(t, tc.body))
		if err == nil {
			t.Fatalf("%s: Load succeeded, want a syntax error", tc.name)
		}
		if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sk-") {
			t.Errorf("%s: err = %q, want %q and no file text", tc.name, err, tc.want)
		}
	}
}

// The path README walks a Feishu user through: copy the example, set the
// workspace, export exactly these variables.
func TestExampleConfigLoadsWithDocumentedVariables(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const placeholder = "/path/to/your/workspace"
	if !strings.Contains(string(data), placeholder) {
		t.Fatalf("config.example.yaml no longer has %s", placeholder)
	}
	for _, name := range []string{"FEISHU_VERIFICATION_TOKEN", "FEISHU_ENCRYPT_KEY"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "test-secret")
	t.Setenv("NAOZHI_DASHBOARD_TOKEN", "test-dashboard-token")
	if _, err := Load(writeCfg(t, strings.ReplaceAll(string(data), placeholder, t.TempDir()))); err != nil {
		t.Errorf("Load(config.example.yaml) = %v", err)
	}
}
