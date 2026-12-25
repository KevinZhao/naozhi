// Package merged implements history.Source as the composition of a "local"
// source (naozhilog) and a "fallback" source (claudejsonl), deduplicated.
//
// Both tiers are always consulted: after an upgrade events/ starts empty and
// Claude JSONL must fill the gap, while new events cover the recent range.
// A user message has one UUID in both: naozhi logs it under the uuid it writes
// to the CLI, whose transcript line repeats it. Everything else, and a user
// message logged before that was so, has DIFFERENT UUIDs (naozhi stamps
// crypto/rand UUIDs; Claude JSONL carries Claude's message uuid). So a fallback
// entry is dropped on EITHER an exact UUID match OR a matching content key
// (Type, Detail) whose timestamps sit inside a directional skew window — see
// contentKey, pairContent and skewWindowFor. The content key must NOT include
// Time: the tiers stamp the same turn at different pipeline points.
//
// The merged result is ordered by (Time, UUID) ascending, filtered to
// Time < beforeMS after the merge, and trimmed to the newest `limit`.
package merged

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"log/slog"
	"slices"
	"strings"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/history"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Source is the merged history.Source. Either Local or Fallback may
// be nil; a nil source is treated as "always returns empty".
type Source struct {
	Local    history.Source
	Fallback history.Source
}

var _ history.Source = (*Source)(nil)

// windowSource is a fallback that can save itself the entries LoadBefore's
// caller has no use for: LoadWindow may leave out those with Time < floorMS
// and otherwise returns what LoadBefore does. floorMS <= 0 is no floor.
type windowSource interface {
	LoadWindow(ctx context.Context, floorMS, beforeMS int64, limit int) ([]clievent.EventEntry, error)
}

// LoadBefore fans out to both sources, merges, dedups, and returns the newest
// `limit` entries with Time < beforeMS (beforeMS <= 0: no upper bound). An
// error from one source does not short-circuit: it is logged and the other
// tier's result is used. Only when both fail is the local error returned.
//
// The local twin of a message that waited in the CLI's queue may lie below the
// local rows that fill the page. Left unseen, the message would show here and
// once more on the page its local row is on, so both tiers are read further
// back while the page holds a row such a twin may exist for.
func (s *Source) LoadBefore(ctx context.Context, beforeMS int64, limit int) ([]clievent.EventEntry, error) {
	if s == nil || limit <= 0 {
		return nil, nil
	}
	for n := limit; ; n *= 4 {
		page, older, err := s.loadPage(ctx, beforeMS, limit, n)
		if !older || err != nil || ctx.Err() != nil {
			return page, err
		}
	}
}

// loadPage is LoadBefore over the newest n rows of each tier. older reports
// that the page has a fallback row whose local twin may be older than those.
func (s *Source) loadPage(ctx context.Context, beforeMS int64, limit, n int) (page []clievent.EventEntry, older bool, err error) {
	var local, fallback []clievent.EventEntry
	var localErr, fallbackErr error

	if s.Local != nil {
		local, localErr = s.Local.LoadBefore(ctx, beforeMS, n)
	}
	var floorMS int64
	if localErr == nil {
		floorMS = pageFloor(local, beforeMS, limit)
	}
	if ws, ok := s.Fallback.(windowSource); ok && floorMS > 0 {
		fallback, fallbackErr = ws.LoadWindow(ctx, floorMS, beforeMS, n)
	} else if s.Fallback != nil {
		fallback, fallbackErr = s.Fallback.LoadBefore(ctx, beforeMS, n)
	}

	switch {
	case localErr != nil && fallbackErr != nil:
		return nil, false, localErr
	case localErr != nil:
		slog.Warn("merged: local source failed; degrading to fallback", "err", localErr)
	case fallbackErr != nil:
		slog.Warn("merged: fallback source failed; degrading to local", "err", fallbackErr)
	}

	merged := mergeDedup(local, fallback, beforeMS)
	if len(merged) > limit {
		merged = merged[len(merged)-limit:]
	}
	return merged, len(local) >= n && twinMayBeOlder(merged, local), nil
}

// twinMayBeOlder reports whether page has a fallback row that would pair with a
// local row as old as the oldest of local, or older.
func twinMayBeOlder(page, local []clievent.EventEntry) bool {
	uuids := make(map[string]struct{}, len(local))
	oldest := local[0].Time
	for _, e := range local {
		uuids[e.UUID] = struct{}{}
		oldest = min(oldest, e.Time)
	}
	return slices.ContainsFunc(page, func(e clievent.EventEntry) bool {
		lead, _ := skewWindowFor(e.Type)
		_, isLocal := uuids[e.UUID]
		return !isLocal && e.Time-lead <= oldest
	})
}

// pageFloor returns the Time below which a fallback entry cannot change the
// page: with `limit` visible local entries, whatever is older than the oldest
// of them is trimmed, and pairs with none once it is past contentSkewLagMS, the
// most a fallback entry is older than its twin.
// 0 when local alone does not fill the page.
func pageFloor(local []clievent.EventEntry, beforeMS int64, limit int) int64 {
	visible, oldest := 0, int64(0)
	for _, e := range local {
		if beforeMS > 0 && e.Time >= beforeMS {
			continue
		}
		if visible == 0 || e.Time < oldest {
			oldest = e.Time
		}
		visible++
	}
	if visible < limit {
		return 0
	}
	return max(0, oldest-contentSkewLagMS)
}

// entryCmp is the canonical (Time, UUID) ordering of merged output.
func entryCmp(a, b clievent.EventEntry) int {
	if c := cmp.Compare(a.Time, b.Time); c != 0 {
		return c
	}
	return strings.Compare(a.UUID, b.UUID)
}

// contentKey is the cross-source identity that dedups a fallback entry
// against local when the tiers carry different UUIDs for the same turn.
// Keyed on (Type, Detail) — never Time (the tiers stamp one turn up to minutes
// apart; see skewWindowFor) and never Summary (local appends " [+N image(s)]"
// for attachments). Detail is normalised to the live tier's cap because the
// fallback readers truncate at the wider history.DetailMaxRunes. Returns ""
// (abstain; dedup by UUID only) when there is neither Detail nor Images.
// Image-only messages key on a length-prefixed SHA-256 of their thumbnails,
// which both tiers derive deterministically via cli.MakeThumbnail. A kind tag
// ("t"/"i") plus the 0x1f separator keep the encodings disjoint and unforgeable.
func contentKey(e clievent.EventEntry) string {
	if e.Detail == "" && len(e.Images) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(e.Type)
	b.WriteByte(0x1f)
	if e.Detail == "" {
		// Image-only identity.
		b.WriteString("i")
		b.WriteByte(0x1f)
		sum := sha256.New()
		var lenBuf [8]byte
		for _, img := range e.Images {
			binary.BigEndian.PutUint64(lenBuf[:], uint64(len(img)))
			sum.Write(lenBuf[:])
			sum.Write([]byte(img))
		}
		b.WriteString(hex.EncodeToString(sum.Sum(nil)))
		return b.String()
	}
	b.WriteString("t")
	b.WriteByte(0x1f)
	// Normalise to the live tier's cap; TruncateRunes is a no-op within the cap.
	b.WriteString(textutil.TruncateRunes(e.Detail, clievent.EventDetailMaxRunes))
	return b.String()
}

// loggedKey is the contentKey of a fallback user entry as the live tier logs
// a message to the Planner: its snapshot bodies left out before the cap
// (cli.loggedText), where the transcript has the message whole. "" when e
// has no snapshot to leave out. An entry the live tier logged as sent — any
// other session's, and the Planner's before it left the bodies out — pairs
// by contentKey, which is tried first.
func loggedKey(e clievent.EventEntry) string {
	if e.Type != clievent.KindUser {
		return ""
	}
	d := textutil.ElideSnapshots(e.Detail)
	if d == e.Detail {
		return ""
	}
	e.Detail = d
	return contentKey(e)
}

// Skew bounds: how far apart the two tiers' timestamps for the SAME turn may
// sit and still be recognised as duplicates. The skew is directional and
// causal — whichever side RECEIVES the message stamps it later:
//
//	user          naozhi → CLI   local earlier   milliseconds to minutes
//	text/others   CLI → naozhi   local later     measured 0..+19 ms
//
// Both hosts share one clock, so this is latency, not drift: naozhi logs a user
// message when it sends it, the CLI when it takes it from its queue, after the
// turn it was sent during. Sizing each bound for its own direction keeps
// assistant text from getting the window only a queued message needs.
const (
	// contentSkewLeadMS: how far local may lead (be older than) its twin — the
	// user direction. Only messages logged before they carried the uuid sent to
	// the CLI depend on it; one in ten of them was over 3 s apart, 0.4% over
	// this bound. So wide a window is safe because pairContent is one-to-one: it
	// never removes more copies of a sentence than local has.
	contentSkewLeadMS = 10 * 60 * 1000
	// contentSkewLagMS: how far local may lag (be newer) — the assistant
	// direction. Measured 19 ms; 500 stays far below the gap between real turns.
	contentSkewLagMS = 500
	// contentSkewEpsilonMS: slack AGAINST the causal direction for ms rounding.
	contentSkewEpsilonMS = 250
)

// skewWindowFor returns the inclusive (lead, lag) bounds for an entry Type:
// `lead` is how far local may be OLDER than its fallback twin, `lag` how far
// NEWER. Only "user" gets the naozhi→CLI orientation.
func skewWindowFor(entryType string) (lead, lag int64) {
	if entryType == clievent.KindUser {
		return contentSkewLeadMS, contentSkewEpsilonMS
	}
	return contentSkewEpsilonMS, contentSkewLagMS
}

// dupSet holds the fallback indices pairContent decided are duplicates of a
// local entry. It is computed once for the whole page so the verdict is a
// fixed function of (local, fallback) — independent of walk order — and
// one-to-one, so exactly min(N, M) same-content copies are ever removed.
type dupSet map[int]struct{}

// pairContent computes a maximum one-to-one pairing between local and
// fallback entries sharing a contentKey inside the directional skew window
// and returns the paired fallback indices. Only entries below the beforeMS
// cutoff take part; fallback entries whose UUID is in localUUIDs are excluded
// because the UUID branch already drops them and letting them consume a slot
// would double-charge the local row. The local user row such an entry names is
// out too: a message is one transcript line, so another of the same text is a
// message sent again. (An assistant line's further blocks have UUIDs of their
// own, and still pair with its row.) Each bucket is solved by pairBucket,
// optimal on (1) maximum cardinality, then (2) minimum total |Δtime|. (1)
// bounds removals to min(N, M) so no tier loses a turn to over-collapsing;
// (2) decides which row survives so a Δ=0 twin never outlives a distinct
// turn beside it. Neither greedy alone delivers both.
func pairContent(local, fallback []clievent.EventEntry, beforeMS int64, localUUIDs map[string]struct{}) dupSet {
	visible := func(e clievent.EventEntry) bool {
		return beforeMS <= 0 || e.Time < beforeMS
	}

	// Bucket both sides by content key; buckets are sorted explicitly so the
	// pairing is independent of input order.
	type slot struct {
		idx  int
		time int64
	}
	fbUsers := make(map[string]struct{})
	for _, e := range fallback {
		if e.Type == clievent.KindUser && e.UUID != "" {
			fbUsers[e.UUID] = struct{}{}
		}
	}
	localBuckets := make(map[string][]int64)
	for _, e := range local {
		if !visible(e) {
			continue
		}
		if _, matched := fbUsers[e.UUID]; matched {
			continue
		}
		if k := contentKey(e); k != "" {
			localBuckets[k] = append(localBuckets[k], e.Time)
		}
	}
	if len(localBuckets) == 0 {
		return nil
	}
	fbBuckets := make(map[string][]slot)
	for i, e := range fallback {
		if !visible(e) {
			continue
		}
		// A fallback entry the UUID branch will drop must not consume a pairing
		// slot; otherwise a second same-content fallback record (e.g. the
		// rehashed uuid#N of a multi-block assistant line) would find nothing
		// to pair with and render.
		if e.UUID != "" {
			if _, dup := localUUIDs[e.UUID]; dup {
				continue
			}
		}
		// localBuckets holds no "" key, so an abstaining key pairs with nothing.
		k := contentKey(e)
		if _, ok := localBuckets[k]; !ok {
			k = loggedKey(e)
		}
		if _, ok := localBuckets[k]; ok {
			fbBuckets[k] = append(fbBuckets[k], slot{idx: i, time: e.Time})
		}
	}
	if len(fbBuckets) == 0 {
		return nil
	}

	dups := make(dupSet)
	for k, fbSlots := range fbBuckets {
		localTimes := localBuckets[k]
		slices.Sort(localTimes)
		slices.SortFunc(fbSlots, func(a, b slot) int {
			if c := cmp.Compare(a.time, b.time); c != 0 {
				return c
			}
			return cmp.Compare(a.idx, b.idx)
		})
		// Every entry in a bucket shares a Type, so the window is uniform.
		lead, lag := skewWindowFor(typeOfKey(k))
		fbTimes := make([]int64, len(fbSlots))
		for i, fs := range fbSlots {
			fbTimes[i] = fs.time
		}
		for _, fbPos := range pairBucket(localTimes, fbTimes, lead, lag) {
			dups[fbSlots[fbPos].idx] = struct{}{}
		}
	}
	return dups
}

// pairBucket solves one content bucket: given ascending local and fallback
// Times sharing a key, it returns the fallback positions that pair with a
// local entry, maximising pair count first and total |Δtime| second. It is an
// O(N*M) dynamic program over order-preserving pairings (best[i][j] = optimal
// pairing of localTimes[i:] against fbTimes[j:]; moves: skip local, skip
// fallback, or pair when the skew is admissible). Order-preservation loses
// nothing: admissible partners form a contiguous Time range on each side, so
// crossing pairs can be uncrossed without changing count or cost. N and M are
// 1 for essentially all real content and bounded by the page limit anyway.
func pairBucket(localTimes, fbTimes []int64, lead, lag int64) []int {
	n, m := len(localTimes), len(fbTimes)
	if n == 0 || m == 0 {
		return nil
	}
	type cell struct {
		pairs int
		cost  int64
	}
	better := func(a, b cell) bool {
		if a.pairs != b.pairs {
			return a.pairs > b.pairs
		}
		return a.cost < b.cost
	}
	// dp over suffixes so reconstruction walks forward and emits ascending positions.
	dp := make([][]cell, n+1)
	for i := range dp {
		dp[i] = make([]cell, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			best := dp[i+1][j] // skip this local row
			if c := dp[i][j+1]; better(c, best) {
				best = c // skip this fallback row
			}
			if delta := localTimes[i] - fbTimes[j]; delta <= lag && delta >= -lead {
				if delta < 0 {
					delta = -delta
				}
				c := dp[i+1][j+1]
				c.pairs++
				c.cost += delta
				if better(c, best) {
					best = c
				}
			}
			dp[i][j] = best
		}
	}
	out := make([]int, 0, min(n, m))
	for i, j := 0, 0; i < n && j < m; {
		if delta := localTimes[i] - fbTimes[j]; delta <= lag && delta >= -lead {
			abs := delta
			if abs < 0 {
				abs = -abs
			}
			c := dp[i+1][j+1]
			c.pairs++
			c.cost += abs
			if c == dp[i][j] {
				out = append(out, j)
				i++
				j++
				continue
			}
		}
		if dp[i+1][j] == dp[i][j] {
			i++
			continue
		}
		j++
	}
	return out
}

// typeOfKey recovers the Type prefix of a contentKey; contentKey writes Type
// first followed by 0x1f, which cannot appear in a Type.
func typeOfKey(k string) string {
	if i := strings.IndexByte(k, 0x1f); i >= 0 {
		return k[:i]
	}
	return k
}

// mergeDedup returns the deduped union of local and fallback, sorted by
// (Time, UUID): seed `seen` from visible local entries and emit them, append
// non-duplicate fallback entries, then stable-sort. Inputs need not be sorted.
//
// Dedup rule: on a shared UUID keep the LOCAL entry — it has full EventEntry
// fidelity (Images, AskQuestion, agent-team linkage…) where the JSONL
// fallback only has text. Entries without a UUID are never deduped by key:
// synthesising an identity risks collapsing unrelated events.
func mergeDedup(local, fallback []clievent.EventEntry, beforeMS int64) []clievent.EventEntry {
	if len(local) == 0 && len(fallback) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(local))
	out := make([]clievent.EventEntry, 0, len(local)+len(fallback))
	for _, e := range local {
		if beforeMS > 0 && e.Time >= beforeMS {
			continue
		}
		if e.UUID != "" {
			seen[e.UUID] = struct{}{}
		}
		out = append(out, e)
	}
	// contentDups pairs fallback entries whose UUID differs from their local
	// twin (see pairContent). Computed after the local loop so `seen` holds
	// exactly the visible-local UUID set, before any fallback UUID is
	// recorded; pairContent sorts each bucket, so the verdict does not depend
	// on walk order.
	contentDups := pairContent(local, fallback, beforeMS, seen)
	for i, e := range fallback {
		if beforeMS > 0 && e.Time >= beforeMS {
			continue
		}
		uuidDup := false
		if e.UUID != "" {
			_, uuidDup = seen[e.UUID]
			// Record whether or not we emit: a resume chain can surface the
			// SAME fallback record twice, and if the content pairing removed
			// the first copy the second would otherwise leak.
			seen[e.UUID] = struct{}{}
		}
		if uuidDup {
			continue
		}
		if _, dup := contentDups[i]; dup {
			continue
		}
		out = append(out, e)
	}
	// Stable sort preserves local-first ordering for empty-UUID entries that
	// tie on (Time, UUID).
	slices.SortStableFunc(out, entryCmp)
	return out
}
