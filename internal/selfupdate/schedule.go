package selfupdate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/osutil"
)

// savedSchedule is the on-disk form of Run's schedule. Without it every
// restart started the interval over, so an instance restarted more often
// than the interval (upgrades, config edits, a crash loop) never checked.
type savedSchedule struct {
	NextCheck time.Time `json:"next_check"`
	Failures  int       `json:"failures,omitempty"`
	// Newest is the highest release this instance ran or put on disk. Above
	// the running version it means the user rolled back from it.
	Newest string `json:"newest,omitempty"`
}

// loadSchedule reads the saved schedule; ok is false when there is none or
// it cannot be read, and Run then schedules as if freshly installed. Newest
// is filled in whenever the file parses.
func (c *Checker) loadSchedule() (savedSchedule, bool) {
	if c.cfg.StatePath == "" {
		return savedSchedule{}, false
	}
	data, err := os.ReadFile(c.cfg.StatePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("auto-update: read saved schedule failed", "path", c.cfg.StatePath, "err", err)
		}
		return savedSchedule{}, false
	}
	var s savedSchedule
	if err := json.Unmarshal(data, &s); err != nil || s.NextCheck.IsZero() || s.Failures < 0 {
		slog.Warn("auto-update: saved schedule unreadable, starting over", "path", c.cfg.StatePath, "err", err)
		return savedSchedule{Newest: s.Newest}, false
	}
	return s, true
}

// saveSchedule records the next check best-effort: a write failure only
// costs the schedule surviving a restart.
func (c *Checker) saveSchedule(next time.Time, failures int) {
	c.savedMu.Lock()
	defer c.savedMu.Unlock()
	c.saved.NextCheck, c.saved.Failures = next.UTC(), failures
	c.writeSavedLocked()
}

// noteNewest raises Newest to tag in memory; the next write saves it.
func (c *Checker) noteNewest(tag string) {
	c.savedMu.Lock()
	defer c.savedMu.Unlock()
	c.saved.Newest = laterRelease(c.saved.Newest, tag)
}

// noteInstalled records tag as on disk; callers hold installMu. It is saved
// at once: a new binary that never starts cannot record itself.
func (c *Checker) noteInstalled(tag string) {
	c.installed = tag
	c.noteNewest(tag)
	c.savedMu.Lock()
	defer c.savedMu.Unlock()
	c.writeSavedLocked()
}

// rolledBackFrom reports whether tag is no newer than a release this instance
// already left for the running, older one.
func (c *Checker) rolledBackFrom(tag string) bool {
	c.savedMu.Lock()
	defer c.savedMu.Unlock()
	return semverGreater(c.saved.Newest, c.cfg.CurrentVersion) && !semverGreater(tag, c.saved.Newest)
}

// laterRelease returns the higher of two release tags. Anything but a plain
// vX.Y.Z (a local build's git-describe version, "dev") counts as none: it
// must not hold back the release it is numbered after.
func laterRelease(a, b string) string {
	if _, ok := parseSemver(b); !ok || strings.Contains(b, "-") {
		return a
	}
	if _, ok := parseSemver(a); !ok || semverGreater(b, a) {
		return b
	}
	return a
}

func (c *Checker) writeSavedLocked() {
	if c.cfg.StatePath == "" {
		return
	}
	data, err := json.Marshal(c.saved)
	if err != nil {
		return
	}
	if err := osutil.WriteFileAtomic(c.cfg.StatePath, data, 0o600); err != nil {
		slog.Warn("auto-update: save schedule failed", "path", c.cfg.StatePath, "err", err)
	}
}
