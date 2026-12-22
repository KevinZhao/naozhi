package subagent

import (
	"bytes"
	"errors"
	"io"
	"io/fs"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// TranscriptPos is a place between two entries of a transcript. The zero
// value is the start. It stays valid across Tail calls; once the file behind
// the path has been replaced it means the start of the new one.
type TranscriptPos struct {
	gen int   // the reader's gen the offset belongs to
	off int64 // start of a line
	idx int   // entries of that line that lie before the position
	// begun: a non-blank line lies before off.
	begun bool
}

// TranscriptEvent is one entry and the position right after it.
type TranscriptEvent struct {
	Entry clievent.EventEntry
	Next  TranscriptPos
}

// TranscriptPage is what Page read.
type TranscriptPage struct {
	Events []TranscriptEvent
	// Next is where the following page starts. It lies past the last event's
	// Next when lines that map to no entry follow it.
	Next  TranscriptPos
	Bytes int  // read from the file
	More  bool // lines Tail has read lie past Next
}

// Page returns up to maxEvents entries from pos on, out of the complete lines
// Tail has already read; it neither moves Tail nor opens a file. It reads
// about maxBytes, or as much as the line at pos takes. Bytes a truncated file
// no longer has are skipped. Several cursors can page one reader at once.
func (r *TranscriptReader) Page(pos TranscriptPos, maxEvents, maxBytes int) (TranscriptPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pos.gen != r.gen {
		pos = TranscriptPos{gen: r.gen}
	}
	page := TranscriptPage{Next: pos}
	end := r.offset - int64(len(r.tail))
	if pos.off >= end {
		return page, nil
	}
	page.More = true
	if r.f == nil {
		return page, fs.ErrNotExist
	}
	data, err := r.readLines(pos.off, end, maxBytes, &page.Bytes)
	if err != nil {
		return page, err
	}
	if len(data) == 0 {
		page.Next, page.More = TranscriptPos{gen: r.gen, off: end, begun: true}, false
		return page, nil
	}

	cur := pos
	for len(data) > 0 && len(page.Events) < maxEvents {
		nl := bytes.IndexByte(data, '\n')
		line := data[:nl]
		data = data[nl+1:]
		after := TranscriptPos{gen: r.gen, off: cur.off + int64(nl) + 1, begun: true}
		if len(bytes.TrimSpace(line)) == 0 {
			after.begun = cur.begun
			cur = after
			continue
		}
		ents, _ := mapJSONLLine(line, r.strip && !cur.begun)
		stampEntryUUIDs(ents, line)
		for cur.idx < len(ents) && len(page.Events) < maxEvents {
			e := ents[cur.idx]
			if cur.idx++; cur.idx == len(ents) {
				page.Events = append(page.Events, TranscriptEvent{Entry: e, Next: after})
				break
			}
			page.Events = append(page.Events, TranscriptEvent{Entry: e, Next: cur})
		}
		if cur.idx < len(ents) {
			break
		}
		cur = after
	}
	page.Next, page.More = cur, cur.off < end
	return page, nil
}

// readLines returns whole lines from [off, end) of r.f, which ends on a line
// boundary: those in the first maxBytes, or the first line alone when it is
// longer. Empty means the file no longer has them. The result aliases
// r.readBuf. Caller must hold r.mu.
func (r *TranscriptReader) readLines(off, end int64, maxBytes int, read *int) ([]byte, error) {
	buf := r.readBuf
	defer func() {
		if cap(buf) <= readBufRetainCap {
			r.readBuf = buf
		}
	}()
	for n := min(int64(maxBytes), end-off); ; n = min(n*4, end-off) {
		if int64(cap(buf)) < n {
			buf = make([]byte, n)
		}
		buf = buf[:n]
		got, err := r.f.ReadAt(buf, off)
		*read += got
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if cut := bytes.LastIndexByte(buf[:got], '\n') + 1; cut > 0 || int64(got) < n || n == end-off {
			return buf[:cut], nil
		}
	}
}
