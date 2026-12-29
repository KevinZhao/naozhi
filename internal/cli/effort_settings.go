package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/tuningspec"
)

// effortFromSpawn is the tier a process launched with args in cwd starts on:
// the `--effort` pin, else the `effortLevel` of the settings files args names.
// "" when neither says, and the CLI's own default applies.
func effortFromSpawn(args []string, cwd string) string {
	if tier := effortFromArgs(args); tier != "" {
		return tier
	}
	return effortFromSettings(args, cwd)
}

// effortFromSettings reads `effortLevel` from the settings files args names, in
// claude's precedence: `--settings`, then the local, project and user files
// `--setting-sources` lists. The first file that sets the key decides; a value
// outside tuningspec's closed set yields "", since callers may hand the tier
// back to a spawn as `--effort`.
func effortFromSettings(args []string, cwd string) string {
	var file string
	var sources []string
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--settings":
			file = usableSettingsFile(args[i+1])
			i++
		case "--setting-sources":
			sources = strings.Split(args[i+1], ",")
			i++
		}
	}
	paths := []string{file}
	if filepath.IsAbs(cwd) {
		if slices.Contains(sources, "local") {
			paths = append(paths, filepath.Join(cwd, ".claude", "settings.local.json"))
		}
		if slices.Contains(sources, "project") {
			paths = append(paths, filepath.Join(cwd, ".claude", "settings.json"))
		}
	}
	if dir := claudefs.DefaultDir(); dir != "" && slices.Contains(sources, "user") {
		paths = append(paths, filepath.Join(dir, "settings.json"))
	}
	for _, path := range paths {
		tier := readEffortLevel(path)
		if tier == "" {
			continue
		}
		if tuningspec.ValidateEffort("effortLevel", tier) != nil {
			return ""
		}
		return tier
	}
	return ""
}

// readEffortLevel is one settings file's `effortLevel`; "" when the file is
// absent, malformed or does not set it.
func readEffortLevel(path string) string {
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var doc struct {
		EffortLevel string `json:"effortLevel"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return doc.EffortLevel
}
