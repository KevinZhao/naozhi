package persist

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/eventlog/schema"
)

func mustFlush(t *testing.T, p *Persister) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), opGuard)
	defer cancel()
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

// TestRotate_KeepsRecordsWhenEveryFlushIsIndexed: a flush per record gives one
// idx slot per record, far denser than IdxStride; a rotate still keeps
// DefaultKeepRecords records.
func TestRotate_KeepsRecordsWhenEveryFlushIsIndexed(t *testing.T) {
	const stride, total = 32, DefaultKeepRecords + 400
	p, dir := newTestPersister(t, func(o *Options) {
		o.IdxStride = stride
		o.MaxFileBytes = 32 * 1024
	})
	sink := p.SinkFor("k")
	body := []byte(`{"type":"user","detail":"x"}`)
	var prev int64
	for i := 0; i < total; i++ {
		sink([]Entry{{JSON: body, TimeMS: int64(1700000000000 + i)}}, false)
		mustFlush(t, p)
		fi, err := os.Stat(LogPath(dir, "k"))
		if err != nil {
			t.Fatal(err)
		}
		// Only a rotate makes the log shorter; parsing it on every write is
		// quadratic.
		if fi.Size() <= prev {
			n := len(readAllRecords(t, LogPath(dir, "k"))) - 1
			if n < DefaultKeepRecords || n >= DefaultKeepRecords+stride {
				t.Fatalf("rotate kept %d of %d records, want %d..%d",
					n, i+1, DefaultKeepRecords, DefaultKeepRecords+stride-1)
			}
			return
		}
		prev = fi.Size()
	}
	t.Fatalf("no rotate in %d records", total)
}

// TestChooseCutIndex_KeepsAtLeastKeep walks the idx shapes selectForIdx
// produces for different flush sizes and checks what each cut leaves.
func TestChooseCutIndex_KeepsAtLeastKeep(t *testing.T) {
	const stride, keep = 32, 1000
	for _, perFlush := range []int{1, 2, 3, 31, 32, 33, 500} {
		for _, last := range []uint64{1, keep - 1, keep, keep + 1, keep + stride, 5000} {
			idx := []schema.IdxEntry{{}}
			var pending []schema.IdxEntry
			cursor := 1
			for seq := uint64(1); seq <= last; seq++ {
				pending = append(pending, schema.IdxEntry{Seq: seq})
				if len(pending) == perFlush || seq == last {
					idx = append(idx, selectForIdx(pending, stride, cursor, nil)...)
					cursor = (cursor + len(pending)) % stride
					pending = pending[:0]
				}
			}
			cut := chooseCutIndex(idx, keep)
			if cut == 0 {
				if last >= keep+stride {
					t.Errorf("perFlush=%d last=%d: nothing cut", perFlush, last)
				}
				continue
			}
			if kept := last - idx[cut].Seq + 1; kept < keep || kept >= keep+stride {
				t.Errorf("perFlush=%d last=%d: kept %d records, want %d..%d",
					perFlush, last, kept, keep, keep+stride-1)
			}
		}
	}
}

// TestRotate_OversizedTailIsNotRewrittenEveryBatch: when the records a rotate
// must keep are already larger than MaxFileBytes, later batches rewrite and
// fsync the log once per rotateSlack bytes of growth, not once each.
func TestRotate_OversizedTailIsNotRewrittenEveryBatch(t *testing.T) {
	var rewrites int
	rotateAfterCloseHook = func() error { rewrites++; return nil }
	t.Cleanup(func() { rotateAfterCloseHook = nil })

	const recordBytes, maxBytes, extra = 2048, 64 * 1024, 80
	p, dir := newTestPersister(t, func(o *Options) {
		o.IdxStride = 32
		o.MaxFileBytes = maxBytes
		o.FlushInterval = time.Hour // only rotate checks and mustFlush fsync
		o.IdleCloseAfter = time.Hour
	})
	sink := p.SinkFor("k")
	body := []byte(fmt.Sprintf(`{"detail":"%s"}`, strings.Repeat("x", recordBytes)))
	first := make([]Entry, DefaultKeepRecords)
	for i := range first {
		first[i] = Entry{JSON: body, TimeMS: int64(1700000000000 + i)}
	}
	sink(first, false)
	mustFlush(t, p)
	before := p.Stats().Fsyncs

	for i := 0; i < extra; i++ {
		sink([]Entry{{JSON: body, TimeMS: int64(1700000001000 + i)}}, false)
	}
	mustFlush(t, p)

	// Each record frame is at most recordBytes+128 bytes. Two fsyncs per
	// check, plus two for the final flush.
	checks := int64(extra*(recordBytes+128))/(maxBytes/4) + 1
	if int64(rewrites) > checks || rewrites == 0 {
		t.Errorf("%d single-record batches rewrote the log %d times, want 1..%d", extra, rewrites, checks)
	}
	if got := p.Stats().Fsyncs - before; got > 2*checks+2 {
		t.Errorf("%d single-record batches fsynced %d times, want at most %d", extra, got, 2*checks+2)
	}
	if n := len(readAllRecords(t, LogPath(dir, "k"))) - 1; n < DefaultKeepRecords {
		t.Errorf("%d records left, want at least %d", n, DefaultKeepRecords)
	}
}
