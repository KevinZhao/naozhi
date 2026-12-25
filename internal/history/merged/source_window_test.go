package merged

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/history"
	"github.com/naozhi/naozhi/internal/history/claudejsonl"
)

var _ windowSource = (*claudejsonl.Source)(nil)

// pageSource serves entries, in the order given, as a history.Source.
type pageSource struct {
	entries []clievent.EventEntry
	err     error
}

func (p pageSource) LoadBefore(_ context.Context, beforeMS int64, limit int) ([]clievent.EventEntry, error) {
	if p.err != nil {
		return nil, p.err
	}
	var out []clievent.EventEntry
	for _, e := range p.entries {
		if beforeMS <= 0 || e.Time < beforeMS {
			out = append(out, e)
		}
	}
	return out[max(0, len(out)-limit):], nil
}

// flooredSource also takes a floor, leaves out all below it and records it.
type flooredSource struct {
	pageSource
	floors      []int64
	loadBefores int
}

func (f *flooredSource) LoadBefore(ctx context.Context, beforeMS int64, limit int) ([]clievent.EventEntry, error) {
	f.loadBefores++
	return f.pageSource.LoadBefore(ctx, beforeMS, limit)
}

func (f *flooredSource) LoadWindow(ctx context.Context, floorMS, beforeMS int64, limit int) ([]clievent.EventEntry, error) {
	f.floors = append(f.floors, floorMS)
	out, err := f.pageSource.LoadBefore(ctx, beforeMS, limit)
	return slices.DeleteFunc(out, func(e clievent.EventEntry) bool { return e.Time < floorMS }), err
}

// TestMerged_FallbackFloorOnlyWithAFullLocalPage: the fallback learns how far
// back the page can reach when the local tier fills it, and is read without a
// floor when it must fill the page itself or a persist gap.
func TestMerged_FallbackFloorOnlyWithAFullLocalPage(t *testing.T) {
	const t0 = int64(1767225600000)
	var rows []clievent.EventEntry
	for i := int64(0); i < 10; i++ {
		rows = append(rows, clievent.EventEntry{UUID: fmt.Sprint("l", i), Time: t0 + i*10_000, Type: "text", Detail: fmt.Sprint(i)})
	}
	gap := clievent.EventEntry{Time: t0 + 200_000, Type: clievent.KindPersistGap}
	load := func(limit int) func(*Source) {
		return func(s *Source) { _, _ = s.LoadBefore(context.Background(), t0+90_000, limit) }
	}
	tests := []struct {
		name   string
		local  history.Source
		read   func(*Source)
		floors []int64
	}{
		{"full page", pageSource{entries: rows}, load(4), []int64{t0 + 50_000 - contentSkewLagMS}},
		{"exactly full", pageSource{entries: rows}, load(9), []int64{t0 - contentSkewLagMS}},
		{"short page", pageSource{entries: rows}, load(10), nil},
		{"local error", pageSource{err: errors.New("disk")}, load(4), nil},
		{"no local tier", nil, load(4), nil},
		{"gap fill", nil, func(s *Source) { s.GapFill(context.Background(), append(slices.Clone(rows), gap), 0, 4) }, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fb := &flooredSource{pageSource: pageSource{entries: rows}}
			tc.read(&Source{Local: tc.local, Fallback: fb})
			if !reflect.DeepEqual(fb.floors, tc.floors) || fb.loadBefores+len(fb.floors) != 1 {
				t.Errorf("floors %v and %d unbounded reads, want floors %v in one read", fb.floors, fb.loadBefores, tc.floors)
			}
		})
	}
}

// TestMerged_FloorDoesNotChangeThePage: pages over tiers that repeat a few
// texts within and around the skew bounds are the same whether or not the
// fallback takes the floor.
func TestMerged_FloorDoesNotChangeThePage(t *testing.T) {
	floored := 0
	for seed := int64(0); seed < 3000; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		var local, fallback []clievent.EventEntry
		now := int64(1767225600000)
		for i := 0; i < 60; i++ {
			now += int64(rnd.Intn([]int{1500, contentSkewLeadMS / 8}[rnd.Intn(2)]))
			typ := []string{clievent.KindUser, clievent.KindText}[rnd.Intn(2)]
			e := clievent.EventEntry{UUID: fmt.Sprint("t", i), Time: now, Type: typ, Detail: fmt.Sprint(rnd.Intn(4))}
			if rnd.Intn(3) > 0 {
				fallback = append(fallback, e)
			}
			if rnd.Intn(3) > 0 {
				l := e
				if rnd.Intn(4) > 0 {
					l.UUID = fmt.Sprint("l", i)
				}
				skew := int64(rnd.Intn(700))
				if typ == clievent.KindUser {
					skew = -int64(rnd.Intn([]int{3500, contentSkewLeadMS * 7 / 6}[rnd.Intn(2)]))
				}
				l.Time += skew
				local = append(local, l)
			}
		}
		slices.SortStableFunc(local, func(a, b clievent.EventEntry) int { return int(a.Time - b.Time) })
		before, limit := now-int64(rnd.Intn(contentSkewLeadMS*2)), 1+rnd.Intn(25)
		want, _ := (&Source{Local: pageSource{entries: local}, Fallback: pageSource{entries: fallback}}).LoadBefore(context.Background(), before, limit)
		fb := &flooredSource{pageSource: pageSource{entries: fallback}}
		got, _ := (&Source{Local: pageSource{entries: local}, Fallback: fb}).LoadBefore(context.Background(), before, limit)
		floored += len(fb.floors)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d before=%d limit=%d:\n got %+v\nwant %+v", seed, before, limit, got, want)
		}
	}
	if floored == 0 {
		t.Fatal("no page was read with a floor")
	}
}
