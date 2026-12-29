package discovery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
)

const (
	// tailSlackMS is how far a user/assistant line's timestamp may lie behind
	// that of one written before it. The CLI appends them in time order; the
	// steps back seen in real transcripts are a few ms, 30 s at the most.
	tailSlackMS = 60_000
	// maxSeekProbe bounds one forward read of tailStart, which settles for a
	// later start when a run of lines without what it looks for is longer.
	maxSeekProbe = 8 << 20
	// seekProbeBuf is a probe's read size; most lines fit several times over.
	seekProbeBuf = 32 * 1024
)

// tailStart returns the offset the reverse read for entries older than
// beforeMS starts at, size or a line start, and the only such entries behind
// it, in file order (queuedBefore). It bisects by user/assistant timestamps
// for a line tailSlackMS past the cursor, down to tailChunkSize. Whatever a
// probe cannot tell (undated lines, a read error) makes the start later than
// it could be: more to read, the same entries.
func tailStart(ctx context.Context, f io.ReaderAt, size, beforeMS int64) (int64, []clievent.EventEntry) {
	if beforeMS <= 0 {
		return size, nil
	}
	// past is the earliest line found past the cursor; lo and hi bound the
	// bytes still undecided, which are all a probe reads.
	past := size
	lo, hi := int64(0), size
	for hi-lo > tailChunkSize && ctx.Err() == nil {
		mid := lo + (hi-lo)/2
		at, ts := firstDatedLine(f, mid, min(hi, mid+maxSeekProbe))
		if ts == 0 && hi-mid > maxSeekProbe {
			break
		}
		switch {
		case ts >= beforeMS+tailSlackMS:
			past, hi = at, mid
		case ts > 0:
			lo = at
		default:
			hi = mid
		}
	}
	if past == size {
		return size, nil
	}
	queued, ok := queuedBefore(f, past, size, beforeMS)
	if !ok {
		return size, nil
	}
	return past, queued
}

// firstDatedLine finds the first user/assistant line with a timestamp among
// the lines whole in f's bytes from..to, not counting the one at from, which
// is taken as cut: its offset and unix ms, or 0, 0 when there is none.
func firstDatedLine(f io.ReaderAt, from, to int64) (at, ts int64) {
	forEachLine(f, from, to, func(off int64, line []byte) bool {
		if off == from {
			return true
		}
		if hl, ms, ok := decodeHistoryLine(line); ok && datesTranscript(hl) {
			at, ts = off, ms
			return false
		}
		return true
	})
	return at, ts
}

// datesTranscript reports whether hl is a line whose timestamp tailSlackMS
// holds for; an attachment carries the time its message was queued.
func datesTranscript(hl claudefs.Line) bool {
	return hl.Type == "user" || hl.Type == "assistant"
}

// queuedBefore returns the queued messages (the user's and cross-session ones)
// older than beforeMS that lie behind from, a user/assistant line past the
// cursor. A message queued while a round runs is written behind the round's tool
// results with the time it was queued, minutes older than its neighbours; the
// queue is drained before the next request, so the search ends where the second
// API response from there on begins. ok is false when that is not within maxSeekProbe, or a read failed.
func queuedBefore(f io.ReaderAt, from, size, beforeMS int64) (queued []clievent.EventEntry, ok bool) {
	response, next := "", false
	end := forEachLine(f, from, min(size, from+maxSeekProbe), func(_ int64, line []byte) bool {
		if !isPeerLine(line) && !bytes.Contains(line, queuedCommandGate) && !bytes.Contains(line, asstTypeGate) && !bytes.Contains(line, asstTypeGateSpaced) {
			return true
		}
		hl, ts, ok := decodeHistoryLine(line)
		if !ok {
			return true
		}
		if hl.Type == "assistant" {
			id := responseID(hl)
			next = response != "" && id != response
			response = id
			return !next
		}
		if ts < beforeMS {
			entries, _ := historyLineEntries(line, hl, ts, false)
			queued = append(queued, entries...)
		}
		return true
	})
	return queued, next || end == size
}

// responseID identifies the API response an assistant line is a block of.
func responseID(hl claudefs.Line) string {
	var msg struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(hl.Message, &msg) != nil || msg.ID == "" {
		return hl.UUID
	}
	return msg.ID
}

// forEachLine calls fn with the offset and bytes of each newline-terminated
// line in f's bytes from..to, until fn returns false or a read fails. It
// returns the offset of the first byte fn was not called with.
func forEachLine(f io.ReaderAt, from, to int64, fn func(off int64, line []byte) bool) int64 {
	r := bufio.NewReaderSize(io.NewSectionReader(f, from, to-from), seekProbeBuf)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return from
		}
		from += int64(len(line))
		if !fn(from-int64(len(line)), line) {
			return from
		}
	}
}
