package planner

import (
	"context"
	"net/http"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// Record is what was read of one session's record.
type Record struct {
	// Entries are oldest first.
	Entries []clievent.EventEntry
	// More says entries older than these remain.
	More bool
	// Running says a turn of the session runs now: the texts at the
	// record's end may not be its turn's last.
	Running bool
}

// Sessions is what the conversation of a line of work (fronts_talk.go,
// fronts_send.go) needs of the router and the send engine. The server
// implements it, as it does Files: this package knows neither.
type Sessions interface {
	// Record reads session key's record: its entries from since (unix ms)
	// on when since > 0, else its latest limit. A session in the router is
	// read there, one put away from the event log kept for it; false for a
	// key with neither.
	Record(ctx context.Context, key string, since int64, limit int) (Record, bool)
	// Reach is why a message cannot be sent to key now, nil when it can: a
	// session of this node in the router, not the Planner's own, a one-shot
	// run's, a cron run's or a daemon's.
	Reach(key string) error
	// Deliver sends text and the uploads fileIDs to session key as the
	// user's own message, the way a session send does but for one thing:
	// the text goes as the words it is, a leading slash command of the
	// gateway's (/new, /clear, /urgent) included — none of them resets or
	// jumps the queue of a session the gateway picked. What the CLI itself
	// makes of a leading slash (/compact, a skill's name) is the CLI's, as
	// it is for a message sent from the session's own view: the gateway
	// does not rewrite what the user said. It never creates a
	// session. sendID ("" for none) names the send in the frame that tells
	// of its failing after it was taken. status is the send's admission
	// ("accepted" or "queued"). On a refusal it has written the response
	// itself (status, error text and files_consumed as a session send writes
	// them) and reports ok=false.
	Deliver(w http.ResponseWriter, r *http.Request, key, text string, fileIDs []string, sendID string) (status string, ok bool)
}
