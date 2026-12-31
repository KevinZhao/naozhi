package merged

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// GapFill returns the fallback turns hidden behind local's persist_gap
// records, oldest first. persist writes a gap record (no UUID by design, see
// persist.gapEntryJSON; Time of the next stored batch) when it dropped
// batches, so the lost turns sit between the previous local entry and the
// record. A fallback row is returned when its Time lies in such a window
// widened by the content skew bounds, it has no UUID or content twin in local,
// and Time >= floor. local is in file order and may reach below floor so a
// record just under the caller's cut still counts.
// Without a gap record the fallback is not read; a failed read returns nil.
func (s *Source) GapFill(ctx context.Context, local []clievent.EventEntry, floor int64, limit int) []clievent.EventEntry {
	if s == nil || s.Fallback == nil || limit <= 0 {
		return nil
	}
	wins := gapWindows(local)
	if len(wins) == 0 {
		return nil
	}
	fb, err := s.Fallback.LoadBefore(ctx, 0, limit)
	if err != nil {
		slog.Warn("merged: gap fill fallback read failed", "err", err)
		return nil
	}
	return missingIn(wins, local, fb, floor)
}

// TailFill returns the fallback turns that came after local's newest entry
// and up to hiMS, oldest first: what the CLI wrote while nobody was logging
// it, which leaves no gap record. Twins are told as in GapFill, so the last
// turns local did log are not among them. An empty local yields nil, and so
// does a failed read.
func (s *Source) TailFill(ctx context.Context, local []clievent.EventEntry, hiMS int64, limit int) []clievent.EventEntry {
	if s == nil || s.Fallback == nil || limit <= 0 || len(local) == 0 {
		return nil
	}
	last := local[0].Time
	for _, e := range local {
		last = max(last, e.Time)
	}
	floor := last - contentSkewLagMS
	var fb []clievent.EventEntry
	var err error
	if ws, ok := s.Fallback.(windowSource); ok {
		fb, err = ws.LoadWindow(ctx, floor, 0, limit)
	} else {
		fb, err = s.Fallback.LoadBefore(ctx, 0, limit)
	}
	if err != nil {
		slog.Warn("merged: tail fill fallback read failed", "err", err)
		return nil
	}
	out := missingIn([]gapWindow{{lo: last, hi: hiMS}}, local, fb, floor)
	// The window's upper skew is for a gap record's Time; hiMS is the caller's
	// own clock.
	return slices.DeleteFunc(out, func(e clievent.EventEntry) bool { return e.Time > hiMS })
}

// missingIn returns the entries of fb inside wins with Time >= floor that have
// no UUID or content twin in local, by Time.
func missingIn(wins []gapWindow, local, fb []clievent.EventEntry, floor int64) []clievent.EventEntry {
	fb = slices.Clone(fb)
	slices.SortStableFunc(fb, func(a, b clievent.EventEntry) int { return cmp.Compare(a.Time, b.Time) })
	seen := make(map[string]struct{}, len(local))
	for _, e := range local {
		if e.UUID != "" {
			seen[e.UUID] = struct{}{}
		}
	}
	// pairContent must see exactly the local UUID set, so it runs before the
	// loop below records fallback UUIDs.
	twins := pairContent(local, fb, 0, seen)
	var out []clievent.EventEntry
	for i, f := range fb {
		if f.UUID != "" {
			if _, dup := seen[f.UUID]; dup {
				continue
			}
			seen[f.UUID] = struct{}{}
		}
		if _, twin := twins[i]; twin {
			continue
		}
		if f.Time >= floor && inGapWindow(wins, f) {
			out = append(out, f)
		}
	}
	return out
}

// gapWindow is the inclusive Time range the local copy of a dropped turn held.
type gapWindow struct{ lo, hi int64 }

// gapWindows derives one window per gap record: from the previous non-gap
// entry to the record. A record with nothing before it has no lower bound.
func gapWindows(local []clievent.EventEntry) []gapWindow {
	var out []gapWindow
	lo := int64(minTime)
	for _, e := range local {
		if e.Type != clievent.KindPersistGap {
			lo = e.Time
			continue
		}
		out = append(out, gapWindow{lo: lo, hi: e.Time})
	}
	return out
}

// minTime is the open lower bound of a window with no entry before it.
const minTime = -1 << 62

// inGapWindow reports whether f may be the twin of a turn dropped in one of
// wins, by the skew bounds of its Type.
func inGapWindow(wins []gapWindow, f clievent.EventEntry) bool {
	lead, lag := skewWindowFor(f.Type)
	for _, w := range wins {
		if f.Time >= w.lo-lag && f.Time <= w.hi+lead {
			return true
		}
	}
	return false
}
