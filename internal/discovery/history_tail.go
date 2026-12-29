package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/textutil"
)

// tailChunkSize is the reverse-read chunk size. 256KB balances syscall count
// against read-ahead amplification; most JSONL lines are 200-2000 bytes.
const tailChunkSize = 256 * 1024

// maxTailReadBytes caps how many trailing bytes parseTailOpts will scan, since
// stat.Size() is untrustworthy on FUSE / /proc mounts and a size=TB report
// would otherwise spin size/tailChunkSize iterations. The tail needs ~2MB
// worst-case, so 128MB is generous; beyond it a warning notes the truncation.
// A var (not const) so the budget-bounds regression test can dial it down.
var maxTailReadBytes int64 = 128 * 1024 * 1024

// LoadHistoryTailCtx reads up to `limit` recent user/assistant entries from a
// session JSONL by seeking from EOF backward and parsing only the tail (~30ms
// for a 50MB file at limit=500 versus ~1-2s for LoadHistory), returned in
// chronological order. `limit <= 0` falls back to LoadHistory. Cancellation
// is checked between chunks and lines so Shutdown can interrupt a hung NFS read.
func LoadHistoryTailCtx(ctx context.Context, claudeDir, sessionID, cwd string, limit int) ([]clievent.EventEntry, error) {
	return LoadHistoryTailBeforeCtx(ctx, claudeDir, sessionID, cwd, 0, limit)
}

// LoadHistoryTailBeforeCtx returns up to `limit` entries strictly older than
// `beforeMS` (unix ms) from the tail of the session JSONL, in chronological
// order, driving "load earlier" pagination once the in-memory ring lacks the
// page. beforeMS <= 0 means "no upper bound" (LoadHistoryTailCtx); limit <= 0
// falls back to the full-file LoadHistory.
func LoadHistoryTailBeforeCtx(ctx context.Context, claudeDir, sessionID, cwd string, beforeMS int64, limit int) ([]clievent.EventEntry, error) {
	if limit <= 0 {
		return LoadHistory(claudeDir, sessionID, cwd)
	}
	return loadTail(ctx, claudeDir, sessionID, cwd, beforeMS, limit, tailOpts{toolImages: true})
}

// LoadTurnsTailCtx is the reply search's tail read: like LoadHistoryTailCtx,
// but it stops once it has passed `turns` user entries and leaves out the
// tool_result screenshots. The search keeps only the text after the
// turns-th newest user entry, so neither the older lines nor the thumbnails
// (a full image decode each) change what it finds, and a tool-heavy
// transcript is no longer read back to its head.
func LoadTurnsTailCtx(ctx context.Context, claudeDir, sessionID, cwd string, limit, turns int) ([]clievent.EventEntry, error) {
	if limit <= 0 || turns <= 0 {
		return nil, nil
	}
	return loadTail(ctx, claudeDir, sessionID, cwd, 0, limit, tailOpts{maxUsers: turns})
}

func loadTail(ctx context.Context, claudeDir, sessionID, cwd string, beforeMS int64, limit int, opts tailOpts) ([]clievent.EventEntry, error) {
	path, err := resolveJSONLPath(claudeDir, sessionID, cwd)
	if err != nil || path == "" {
		return nil, err
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open session jsonl %s: %w", path, err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat session jsonl %s: %w", path, err)
	}
	size := stat.Size()
	if size == 0 {
		return nil, nil
	}
	// parseTailOpts's scanBudget bounds the work even when stat.Size() lies
	// (FUSE / /proc); the real size is still passed so the reverse read
	// seeks from genuine EOF. Warn so the operator sees the truncation.
	if size > maxTailReadBytes {
		slog.Warn("history tail: capping scan window on oversize file",
			"path", path, "size", size, "cap", maxTailReadBytes)
	}

	entries, err := parseTailOpts(ctx, f, size, beforeMS, limit, opts)
	if err != nil {
		return nil, fmt.Errorf("parse tail %s: %w", path, err)
	}
	return entries, nil
}

// resolveJSONLPath locates the session JSONL (CWD-derived path first, then
// the projects scan); LoadHistory and the tail readers share it.
//
// Non-UUID sessionIDs are rejected up front so an attacker-controlled
// prev-session-id cannot produce a `filepath.Join(..., "../etc/passwd.jsonl")` escape.
func resolveJSONLPath(claudeDir, sessionID, cwd string) (string, error) {
	if !claudefs.IsValidSessionID(sessionID) {
		return "", nil
	}
	if cwd != "" {
		candidate := claudefs.SessionJSONL(claudeDir, cwd, sessionID)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	path, err := findSessionJSONL(claudeDir, sessionID)
	if err != nil {
		return "", err
	}
	return path, nil
}

// tailOpts narrows parseTailOpts for a caller that needs less than the display:
// toolImages keeps the tool_result screenshot entries (thumbnailed),
// maxUsers > 0 stops the read once that many user entries are collected, and
// floorMS > 0 once all that is left is older than it.
type tailOpts struct {
	toolImages bool
	maxUsers   int
	floorMS    int64
}

// tailBufPool holds parseTailOpts's buffers; one grown past tailBufPoolMax by
// a long line is left to the GC rather than pinned.
var tailBufPool = sync.Pool{New: func() any {
	b := make([]byte, tailChunkSize)
	return &b
}}

const tailBufPoolMax = 1024 * 1024

// parseTailOpts does the reverse chunked read + parse, accumulating lines from
// newest to oldest until `limit` entries are collected or the file head is
// reached; with beforeMS > 0, entries at Time >= beforeMS are skipped without
// counting and the read starts at tailStart instead of EOF. The result is
// reversed so callers see chronology.
//
// One buffer holds the bytes still to parse at buf[start:stop]: each older
// chunk is read in front of them at buf[start-chunk:start], so a line
// spanning chunks is never re-joined, and the buffer grows by doubling
// (copying only the unparsed carry) when a long line uses up the room.
// parseHistoryLine copies what it keeps out of the line, so the buffer is
// reused.
func parseTailOpts(ctx context.Context, f io.ReaderAt, size int64, beforeMS int64, limit int, opts tailOpts) ([]clievent.EventEntry, error) {
	// Over-collect slightly: assistant lines may contribute 0 text blocks
	// (tool_use / thinking filtered out), so a small cushion avoids a
	// second pass when the newest lines are tool-heavy.
	target := limit + limit/4
	if target < limit+8 {
		target = limit + 8
	}

	bp := tailBufPool.Get().(*[]byte)
	defer func() {
		if cap(*bp) <= tailBufPoolMax {
			tailBufPool.Put(bp)
		}
	}()
	buf := *bp

	offset, queued := tailStart(ctx, f, size, beforeMS)
	var (
		entries = make([]clievent.EventEntry, 0, target)
		// buf[start:stop] is the carry: the unterminated head fragment of a
		// line whose start lives in an older chunk.
		start, stop = len(buf), len(buf)
	)
	for i := len(queued) - 1; i >= 0; i-- {
		entries = append(entries, queued[i])
	}
	// scanBudget bounds the bytes touched when stat.Size() lies (FUSE / /proc)
	// or every line is rejected; normal paths stop via len(entries) >= target
	// long before an unbounded loop could spin ~4M iterations.
	scanBudget := offset
	if scanBudget > maxTailReadBytes {
		scanBudget = maxTailReadBytes
	}

	users, belowFloor := 0, false
	done := func() bool {
		return belowFloor || len(entries) >= target || (opts.maxUsers > 0 && users >= opts.maxUsers)
	}

	for offset > 0 && !done() && scanBudget > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Chunk edges sit at whole chunks from EOF wherever the read starts:
		// which lines just over maxCarryBytes are dropped depends on them.
		chunkSize := tailChunkSize - (size-offset)%tailChunkSize
		if offset < chunkSize {
			chunkSize = offset
		}
		offset -= chunkSize
		scanBudget -= chunkSize

		// Make room for the chunk in front of the carry: move the carry to
		// the buffer's end when both fit, else double the buffer.
		n := int(chunkSize)
		if start < n {
			carryLen := stop - start
			if carryLen+n > len(buf) {
				grownLen := 2 * len(buf)
				for grownLen < carryLen+n {
					grownLen *= 2
				}
				grown := make([]byte, grownLen)
				copy(grown[grownLen-carryLen:], buf[start:stop])
				buf = grown
				*bp = buf
			} else {
				copy(buf[len(buf)-carryLen:], buf[start:stop])
			}
			start, stop = len(buf)-carryLen, len(buf)
		}
		start -= n
		got, err := f.ReadAt(buf[start:start+n], offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("readAt offset=%d size=%d: %w", offset, chunkSize, err)
		}
		// A short read (the file shrank after Stat) leaves the rest of the
		// chunk unread; the pooled buffer may hold another transcript's lines
		// there, so zero it as a fresh buffer would be. Zeros hold no '\n',
		// so they only spoil the line they fall in.
		clear(buf[start+got : start+n])

		// This chunk followed by the carry from the newer chunk. When
		// offset > 0 the first line of `chunk` may be partial (its head lives
		// in an older chunk) and becomes the next carry.
		chunk := buf[start:stop]
		carried := false

		// Walk backward via LastIndexByte('\n') rather than bytes.Split, which
		// allocates a header for every line even when we exit after a few.
		end := len(chunk)
		for end > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			nl := bytes.LastIndexByte(chunk[:end], '\n')
			lineStart := nl + 1 // 0 when no newline left in remaining prefix
			// Before the file head, the prefix before the first '\n' is a partial
			// line whose head lives in an older chunk: keep it as carry, stop.
			if nl < 0 && offset > 0 {
				// Cap carry growth so a pathologically long line (corrupt JSONL
				// with MBs of base64 and no newline) cannot drive this to O(N)
				// RAM. Past the cap the prefix is dropped; it would fail
				// parseHistoryLine anyway.
				const maxCarryBytes = 4 * 1024 * 1024
				if end <= maxCarryBytes {
					stop = start + end
					carried = true
				}
				break
			}
			line := chunk[lineStart:end]
			end = nl // on next iter, walk backward past this newline
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			hl, ts, ok := decodeHistoryLine(line)
			if !ok || (beforeMS > 0 && ts >= beforeMS) {
				continue
			}
			if datesTranscript(hl) && ts < opts.floorMS-tailSlackMS {
				belowFloor = true
				break
			}
			lineEntries, ok := historyLineEntries(line, hl, ts, opts.toolImages)
			if !ok {
				continue
			}
			// parseHistoryLine returns a line's entries in chronological order;
			// walking newest→oldest, append them reversed.
			for j := len(lineEntries) - 1; j >= 0; j-- {
				entries = append(entries, lineEntries[j])
				if lineEntries[j].Type == clievent.KindUser {
					users++
				}
				if done() {
					break
				}
			}
			if done() {
				break
			}
		}
		if !carried {
			start, stop = len(buf), len(buf)
		}
	}

	if len(entries) == 0 {
		return nil, nil
	}

	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}

	// Trim to exact limit from the end (keep the newest `limit` entries).
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// userTypeGate / asstTypeGate are cheap byte substrings that reject lines
// which cannot be "user" / "assistant" records before paying for a
// json.Unmarshal (most of a multi-MB run log is tool_use / system / thinking).
// A pure fast-negative: a marker inside an unrelated string costs at most a
// wasted unmarshal, never a wrong result. Compact and spaced forms both match.
var (
	userTypeGate       = []byte(`"type":"user"`)
	userTypeGateSpaced = []byte(`"type": "user"`)
	asstTypeGate       = []byte(`"type":"assistant"`)
	asstTypeGateSpaced = []byte(`"type": "assistant"`)
	imageTypeGate      = []byte(`"type":"image"`)
	peerOriginGate     = []byte(`"kind":"peer"`)
	peerOriginSpaced   = []byte(`"kind": "peer"`)
	queuedCommandGate  = []byte(`"queued_command"`)
)

// historyPeerOrigin is the origin CC records on a cross-session message.
type historyPeerOrigin struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	FromMode string `json:"fromMode"`
	Body     string `json:"body"`
}

// historyPeerLine is the part of a transcript line that carries a
// cross-session message: an idle session's user line, or a busy one's
// queued_command attachment, whose source_uuid is the uuid the live stream
// gave the message.
type historyPeerLine struct {
	Origin     *historyPeerOrigin `json:"origin"`
	Attachment *struct {
		Type       string             `json:"type"`
		SourceUUID string             `json:"source_uuid"`
		Origin     *historyPeerOrigin `json:"origin"`
	} `json:"attachment"`
}

// peerHistoryEntry returns the peer_message entry of a transcript line that
// delivered a cross-session message; it mirrors cli.peerMessageEntry so the
// two tiers dedup by UUID.
func peerHistoryEntry(line []byte, hl claudefs.Line, ts int64) (clievent.EventEntry, bool) {
	var pl historyPeerLine
	if json.Unmarshal(line, &pl) != nil {
		return clievent.EventEntry{}, false
	}
	origin, uuid := pl.Origin, hl.UUID
	switch {
	case hl.Type == "user":
	case hl.Type == "attachment" && pl.Attachment != nil && pl.Attachment.Type == "queued_command":
		origin, uuid = pl.Attachment.Origin, pl.Attachment.SourceUUID
	default:
		return clievent.EventEntry{}, false
	}
	if origin == nil || origin.Kind != "peer" {
		return clievent.EventEntry{}, false
	}
	e := clievent.EventEntry{
		UUID:     normalizeClaudeUUID(uuid),
		Time:     ts,
		Type:     clievent.KindPeerMessage,
		Peer:     origin.Name,
		PeerMode: origin.FromMode,
	}
	e.Summary, e.Detail = textutil.TruncateRunesPair(origin.Body, 120, clievent.EventDetailMaxRunes)
	if e.UUID == "" {
		e.UUID = textutil.DeriveLegacyUUID(ts, e.Type, e.Summary, e.Detail)
	}
	return e, true
}

// queuedPrompt returns the content and the message uuid of a message the user
// sent while a turn ran: the CLI took it into that turn, and this attachment is
// the only line the transcript has of it. source_uuid is the uuid naozhi sent
// it under, so the event log's copy dedups by it. ok is false for any other
// line, one the CLI queued itself (a task notification, a cross-session
// message) included.
func queuedPrompt(line []byte) (prompt json.RawMessage, uuid string, ok bool) {
	if !bytes.Contains(line, queuedCommandGate) {
		return nil, "", false
	}
	var ql struct {
		Type       string `json:"type"`
		IsMeta     bool   `json:"isMeta"`
		Attachment struct {
			Type        string             `json:"type"`
			CommandMode string             `json:"commandMode"`
			Prompt      json.RawMessage    `json:"prompt"`
			SourceUUID  string             `json:"source_uuid"`
			IsMeta      bool               `json:"isMeta"`
			Origin      *historyPeerOrigin `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &ql) != nil {
		return nil, "", false
	}
	a := &ql.Attachment
	// The CLI marks what is typed in a terminal "human"; what naozhi sends has
	// no origin.
	users := a.Origin == nil || a.Origin.Kind == "human"
	if ql.Type != "attachment" || a.Type != "queued_command" || a.CommandMode != "prompt" ||
		ql.IsMeta || a.IsMeta || !users {
		return nil, "", false
	}
	return a.Prompt, a.SourceUUID, true
}

// parseHistoryLine decodes a single JSONL line into zero or more EventEntry
// values. Returns ok=false for malformed lines so callers can skip them
// silently (matches parseJSONL's tolerance for partially-flushed tails), and
// for a line at or after beforeMS (> 0), which is newer than the pagination
// cursor: it is rejected before any image is thumbnailed, so paging back does
// not re-decode every screenshot past the cursor. toolImages=false skips the
// tool_result screenshots, which a whole-file read would otherwise thumbnail
// without bound.
func parseHistoryLine(line []byte, beforeMS int64, toolImages bool) ([]clievent.EventEntry, bool) {
	hl, ts, ok := decodeHistoryLine(line)
	if !ok || (beforeMS > 0 && ts >= beforeMS) {
		return nil, false
	}
	return historyLineEntries(line, hl, ts, toolImages)
}

// isPeerLine is the byte gate for lines that may carry a cross-session message.
func isPeerLine(line []byte) bool {
	return bytes.Contains(line, peerOriginGate) || bytes.Contains(line, peerOriginSpaced)
}

// decodeHistoryLine decodes a transcript line that can hold history entries
// and its timestamp in unix ms. ok is false for any other line, a malformed
// one and one without a usable timestamp.
func decodeHistoryLine(line []byte) (hl claudefs.Line, ts int64, ok bool) {
	// Fast-negative byte gate; see userTypeGate.
	if !isPeerLine(line) && !bytes.Contains(line, queuedCommandGate) && !bytes.Contains(line, userTypeGate) && !bytes.Contains(line, userTypeGateSpaced) &&
		!bytes.Contains(line, asstTypeGate) && !bytes.Contains(line, asstTypeGateSpaced) {
		return claudefs.Line{}, 0, false
	}

	if err := json.Unmarshal(line, &hl); err != nil {
		slog.Debug("skip malformed tail history line", "err", err)
		return claudefs.Line{}, 0, false
	}
	ts = claudefs.TimestampMillis(hl.Timestamp)
	// Drop records with a missing/unparseable timestamp: a Time=0 entry
	// survives the strict-< pagination filter and pins the LoadBefore cursor
	// at before=0, which degrades to a newest-tail read repeating seen
	// entries. codexjsonl/kirojsonl drop ts<=0 for the same reason.
	return hl, ts, ts > 0
}

// historyLineEntries builds the entries of a line decodeHistoryLine accepted;
// see parseHistoryLine for toolImages and ok.
func historyLineEntries(line []byte, hl claudefs.Line, ts int64, toolImages bool) ([]clievent.EventEntry, bool) {
	if isPeerLine(line) {
		if e, ok := peerHistoryEntry(line, hl, ts); ok {
			return []clievent.EventEntry{e}, true
		}
	}

	switch hl.Type {
	case "user":
		var msg historyMessage
		if err := json.Unmarshal(hl.Message, &msg); err != nil {
			return nil, false
		}
		text, images := extractTextAndImages(msg.Content)
		// Images a tool returned ride inside tool_result blocks; the byte gate
		// keeps the second decode off every other user record.
		var toolImageEntries []clievent.EventEntry
		if toolImages && bytes.Contains(line, imageTypeGate) {
			toolImageEntries = toolResultImageEntries(hl, ts, msg.Content)
		}
		// Drop only when there is nothing of the user's to show; an image-only
		// turn is still surfaced, and the injected-tag check only applies when
		// text exists. A cross-session message, injected too, was taken above.
		if hl.Injected() || (text == "" && len(images) == 0) || (text != "" && IsClaudeSystemInjectedText(text)) {
			return toolImageEntries, len(toolImageEntries) > 0
		}
		return append([]clievent.EventEntry{userHistoryEntry(hl.UUID, ts, text, images)}, toolImageEntries...), true

	case "attachment":
		prompt, uuid, ok := queuedPrompt(line)
		if !ok {
			return nil, false
		}
		text, images := extractTextAndImages(prompt)
		if (text == "" && len(images) == 0) || IsClaudeSystemInjectedText(text) {
			return nil, false
		}
		return []clievent.EventEntry{userHistoryEntry(uuid, ts, text, images)}, true

	case "assistant":
		var msg historyMessage
		if err := json.Unmarshal(hl.Message, &msg); err != nil {
			return nil, false
		}
		var blocks []historyBlock
		if err := json.Unmarshal(msg.Content, &blocks); err != nil {
			return nil, false
		}
		out := make([]clievent.EventEntry, 0, len(blocks))
		for idx, b := range blocks {
			if b.Type != "text" || strings.TrimSpace(b.Text) == "" {
				continue
			}
			summary := textutil.TruncateRunes(b.Text, 120)
			detail := textutil.TruncateRunes(b.Text, 16000)
			out = append(out, clievent.EventEntry{
				UUID:    uuidFromClaudeBlock(hl, idx, ts, "text", summary, detail),
				Time:    ts,
				Type:    clievent.KindText,
				Summary: summary,
				Detail:  detail,
			})
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	}
	return nil, false
}

// userHistoryEntry is the entry of a message the user sent, uuid being the
// transcript's for it.
func userHistoryEntry(uuid string, ts int64, text string, images []string) clievent.EventEntry {
	summary := textutil.TruncateRunes(text, 120)
	detail := textutil.TruncateRunes(text, 2000)
	return clievent.EventEntry{
		UUID:    uuidFromClaudeLine(uuid, ts, clievent.KindUser, summary, detail),
		Time:    ts,
		Type:    clievent.KindUser,
		Summary: summary,
		Detail:  detail,
		// ImagePaths stays empty: the Claude JSONL carries no workspace-relative
		// path, so the lightbox falls back to the thumbnail data URI. Images are
		// not part of the UUID key, so MergedSource still prefers the local copy.
		Images: images,
	}
}

// LoadHistoryChainTailCtx walks a prev-session-ID chain (stored oldest →
// newest) from newest to oldest and collects up to `limit` entries total,
// returning chronological order. A long-lived chat's chain can be 32 IDs;
// the reverse walk typically opens only 1-2 files instead of loading every
// JSONL to discard all but the last 500 entries.
func LoadHistoryChainTailCtx(ctx context.Context, claudeDir string, ids []string, cwd string, limit int) []clievent.EventEntry {
	if limit <= 0 || len(ids) == 0 || claudeDir == "" {
		return nil
	}

	type bucket struct {
		id      string
		entries []clievent.EventEntry
	}
	var buckets []bucket
	remaining := limit

	for i := len(ids) - 1; i >= 0 && remaining > 0; i-- {
		if err := ctx.Err(); err != nil {
			break
		}
		id := ids[i]
		if id == "" {
			continue
		}
		// Reject non-UUID IDs here too (resolveJSONLPath also does) to skip
		// the file-open path and keep the attack surface narrow.
		if !claudefs.IsValidSessionID(id) {
			continue
		}
		entries, err := LoadHistoryTailCtx(ctx, claudeDir, id, cwd, remaining)
		if err != nil {
			slog.Debug("chain tail load failed", "id", id, "err", err)
			continue
		}
		if len(entries) == 0 {
			continue
		}
		buckets = append(buckets, bucket{id: id, entries: entries})
		remaining -= len(entries)
	}

	if len(buckets) == 0 {
		return nil
	}

	// Flatten buckets oldest-first so the result is chronological.
	totalLen := 0
	for _, b := range buckets {
		totalLen += len(b.entries)
	}
	out := make([]clievent.EventEntry, 0, totalLen)
	for i := len(buckets) - 1; i >= 0; i-- {
		out = append(out, buckets[i].entries...)
	}
	return out
}

// LoadHistoryChainBeforeCtx walks the chain newest→oldest and collects up to
// `limit` entries strictly older than beforeMS, for dashboard "load earlier"
// pagination once the in-memory ring is exhausted. beforeMS <= 0 degenerates
// to LoadHistoryChainTailCtx; limit <= 0 or empty ids yields nil. Entries are
// chronological within a bucket and buckets are concatenated oldest chain ID
// first; cross-bucket re-sorting across branched sessions is the caller's job.
func LoadHistoryChainBeforeCtx(ctx context.Context, claudeDir string, ids []string, cwd string, beforeMS int64, limit int) []clievent.EventEntry {
	if limit <= 0 || len(ids) == 0 || claudeDir == "" {
		return nil
	}
	if beforeMS <= 0 {
		return LoadHistoryChainTailCtx(ctx, claudeDir, ids, cwd, limit)
	}
	return LoadHistoryChainWindowCtx(ctx, claudeDir, ids, cwd, 0, beforeMS, limit)
}

// LoadHistoryChainWindowCtx is LoadHistoryChainBeforeCtx for a caller with no
// use for entries older than floorMS: it may leave those out, and returns
// everything else LoadHistoryChainBeforeCtx does. floorMS <= 0 leaves out
// nothing.
func LoadHistoryChainWindowCtx(ctx context.Context, claudeDir string, ids []string, cwd string, floorMS, beforeMS int64, limit int) []clievent.EventEntry {
	if limit <= 0 || len(ids) == 0 || claudeDir == "" {
		return nil
	}
	// The files older than ids[first] hold nothing from floorMS on. Only the
	// read of ids[first] stops at the floor: stopping in a newer one would let
	// the next file add entries the limit keeps out.
	first := 0
	if floorMS > 0 {
		first = chainEndedBefore(claudeDir, ids, cwd, floorMS)
	}

	type bucket struct {
		id      string
		entries []clievent.EventEntry
	}
	var buckets []bucket
	remaining := limit

	for i := len(ids) - 1; i >= first && remaining > 0; i-- {
		if err := ctx.Err(); err != nil {
			break
		}
		id := ids[i]
		if id == "" {
			continue
		}
		if !claudefs.IsValidSessionID(id) {
			continue
		}
		opts := tailOpts{toolImages: true}
		if i == first {
			opts.floorMS = floorMS
		}
		entries, err := loadTail(ctx, claudeDir, id, cwd, beforeMS, remaining, opts)
		if err != nil {
			slog.Debug("chain tail before load failed", "id", id, "err", err)
			continue
		}
		if len(entries) == 0 {
			continue
		}
		buckets = append(buckets, bucket{id: id, entries: entries})
		remaining -= len(entries)
	}

	if len(buckets) == 0 {
		return nil
	}

	totalLen := 0
	for _, b := range buckets {
		totalLen += len(b.entries)
	}
	out := make([]clievent.EventEntry, 0, totalLen)
	for i := len(buckets) - 1; i >= 0; i-- {
		out = append(out, buckets[i].entries...)
	}
	return out
}

// chainEndedBefore counts the ids, from the oldest on, whose transcript is
// gone or was last written before ms, up to the first that is not. A line's timestamp is
// never later than its write, up to the file system's clock granularity, which
// tailSlackMS covers.
func chainEndedBefore(claudeDir string, ids []string, cwd string, ms int64) int {
	for i, id := range ids {
		path, err := resolveJSONLPath(claudeDir, id, cwd)
		if err == nil && path == "" {
			continue
		}
		if err != nil {
			return i
		}
		if st, err := os.Stat(path); err != nil || st.ModTime().UnixMilli()+tailSlackMS >= ms {
			return i
		}
	}
	return len(ids)
}
