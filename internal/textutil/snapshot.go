package textutil

import "strings"

// SnapshotOpen and SnapshotClose frame the block the gateway puts before a
// message to the Planner (planner/agent renderSnapshot); the open tag runs on
// with its time and `">`.
const (
	SnapshotOpen  = `<naozhi-snapshot at="`
	SnapshotClose = "</naozhi-snapshot>"
)

// snapshotElided stands for a snapshot's body where ElideSnapshots left it out.
const snapshotElided = "…（正文未记入日志）"

// ElideSnapshots is s with the body of every whole snapshot block left out:
// what a log entry keeps of a message to the Planner. The entry holds only
// the message's head (clievent.EventDetailMaxRunes), which a snapshot fills
// by itself, and the user's words come after it. A block cut short stays as
// it is, and so does text already elided.
func ElideSnapshots(s string) string {
	if !strings.Contains(s, SnapshotOpen) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, SnapshotOpen)
		if i < 0 {
			break
		}
		i += len(SnapshotOpen)
		end := strings.Index(s[i:], SnapshotClose)
		if end < 0 {
			break
		}
		// An open tag that ends past the close is not one: text naming it.
		if tag := strings.IndexByte(s[i:], '>'); tag < end {
			b.WriteString(s[:i+tag+1])
			b.WriteString("\n" + snapshotElided + "\n" + SnapshotClose)
			s = s[i+end+len(SnapshotClose):]
			continue
		}
		b.WriteString(s[:i])
		s = s[i:]
	}
	b.WriteString(s)
	return b.String()
}
