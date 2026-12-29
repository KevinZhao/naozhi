package scout

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/textutil"
)

// Sources a finding names.
const (
	SourceEmail    = "email"
	SourceCalendar = "calendar"
	SourceSlack    = "slack"
	SourceAsana    = "asana"
)

// Kinds of finding (§15.6).
const (
	KindReplyNeeded = "reply_needed"
	KindConflict    = "conflict"
	KindDeadline    = "deadline"
	KindMeeting     = "meeting"
	KindFYI         = "fyi"
)

var (
	sources = map[string]bool{SourceEmail: true, SourceCalendar: true, SourceSlack: true, SourceAsana: true}
	kinds   = map[string]bool{KindReplyNeeded: true, KindConflict: true, KindDeadline: true, KindMeeting: true, KindFYI: true}
)

// Limits on what one run's output may carry.
const (
	maxOutputBytes = 512 << 10
	maxFindings    = 100
	maxEvents      = 100
	maxAttendees   = 50
	idRunes        = 512
	fieldRunes     = 500
	// maxSlackConversations caps a Slack unread digest; the prompt asks
	// for at most 30.
	maxSlackConversations = 50
)

// Finding is one thing a scout run found that may need the user.
type Finding struct {
	Source string `json:"source"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	From   string `json:"from"`
	At     string `json:"at"`
	Due    string `json:"due"`
	Link   string `json:"link"`
	Why    string `json:"why"`
}

// key is the finding's dedup key: (source, ID, kind).
func (f Finding) key() string { return f.Source + "\x00" + f.ID + "\x00" + f.Kind }

// dedupState is what, beside its key, makes a finding worth reporting
// again: for an Asana deadline its due date and whether it is overdue as of
// now's day ("overdue:2026-09-30", "due:2026-11-16"), so a task overdue for
// weeks is reported once, and again only once its due date moves or it
// turns from due today to overdue. "" for any other finding, or a due date
// that does not parse.
func (f Finding) dedupState(now time.Time) string {
	if f.Source != SourceAsana || f.Kind != KindDeadline {
		return ""
	}
	due, ok := dueDay(f.Due, now.Location())
	if !ok {
		return ""
	}
	today := now.Format(time.DateOnly)
	if due < today {
		return "overdue:" + due
	}
	return "due:" + due
}

// dueDay is a due time as the scout writes it, RFC 3339 or a bare date, as
// a date in loc.
func dueDay(s string, loc *time.Location) (string, bool) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(loc).Format(time.DateOnly), true
	}
	if t, err := time.ParseInLocation(time.DateOnly, s, loc); err == nil {
		return t.Format(time.DateOnly), true
	}
	return "", false
}

// Cursors are where each source was last read up to: a time or an ID, as
// the scout session wrote it; "" is never read.
type Cursors struct {
	Email string `json:"email"`
	Slack string `json:"slack"`
	Asana string `json:"asana"`
}

// merge takes next's non-empty cursors over c's.
func (c Cursors) merge(next Cursors) Cursors {
	if next.Email != "" {
		c.Email = next.Email
	}
	if next.Slack != "" {
		c.Slack = next.Slack
	}
	if next.Asana != "" {
		c.Asana = next.Asana
	}
	return c
}

// Event is a calendar entry of the next 24 hours.
type Event struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Organizer string    `json:"organizer"`
	Attendees []string  `json:"attendees"`
	Online    bool      `json:"online"`
	Link      string    `json:"link"`
	// Prep marks a meeting the user should prepare for (speaks, brings
	// material, decides); only those get a pre-meeting brief. Broadcast
	// sessions and office hours do not.
	Prep bool `json:"prep,omitempty"`
}

// Kinds of Slack conversation in a digest.
const (
	SlackDM      = "dm"
	SlackGroup   = "group"
	SlackChannel = "channel"
	SlackThread  = "thread"
)

var slackKinds = map[string]bool{SlackDM: true, SlackGroup: true, SlackChannel: true, SlackThread: true}

// SlackUnread is the user's Slack unreads as one run saw them, for the
// morning brief: a snapshot of what is unread now, not what came after the
// cursor.
type SlackUnread struct {
	// Total is every unread conversation, more than Conversations when
	// the session listed only the highest ranked.
	Total         int                 `json:"total"`
	Conversations []SlackConversation `json:"conversations"`
}

// SlackConversation is one unread conversation in a digest: direct and
// group messages first, then those mentioning the user, then the rest by
// their newest message, as the session ranked them.
type SlackConversation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Mentions int    `json:"mentions"`
	// Summary is what it is about, in the session's words, not quoted.
	Summary string `json:"summary"`
}

// Output is a scout session's whole reply.
type Output struct {
	Findings []Finding `json:"findings"`
	Cursors  Cursors   `json:"cursors"`
	// Calendar is nil when the session did not read it (the key left out).
	Calendar *[]Event `json:"calendar"`
	// Slack is nil when the run was not asked for the digest or the session
	// could not read Slack (the key left out).
	Slack *SlackUnread `json:"slack_unread,omitempty"`
}

// events is the calendar read, none when it was not.
func (o Output) events() []Event {
	if o.Calendar == nil {
		return nil
	}
	return *o.Calendar
}

// errNoOutput is a reply with no JSON object in it.
var errNoOutput = errors.New("reply holds no JSON object")

// lastValid is the last JSON object of a scout session's reply that parse
// takes: a session may draft one, notice a mistake and give it again, or add
// a remark after it, and a brief gets no second try. Only an object with the
// key counts: with unknown fields dropped, any other (an event out of a
// broken reply) would pass for a run that found nothing.
func lastValid[T any](reply, key string, parse func([]byte) (T, error)) (T, error) {
	var none T
	if len(reply) > maxOutputBytes {
		return none, fmt.Errorf("reply is %d bytes, over %d", len(reply), maxOutputBytes)
	}
	objs, err := objects(reply, key)
	if err != nil {
		return none, err
	}
	for _, obj := range slices.Backward(objs) {
		v, perr := parse(obj)
		if perr == nil {
			return v, nil
		}
		if err == nil {
			err = perr
		}
	}
	return none, err
}

// objects is reply's outermost JSON objects that have key, in order; with
// none, the error is the first object's.
func objects(reply, key string) ([][]byte, error) {
	var objs [][]byte
	err := errNoOutput
	for rest := reply; ; {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			break
		}
		rest = rest[i:]
		dec := json.NewDecoder(strings.NewReader(rest))
		var raw json.RawMessage
		derr := dec.Decode(&raw)
		if derr == nil {
			rest = rest[dec.InputOffset():]
			var fields map[string]json.RawMessage
			if derr = json.Unmarshal(raw, &fields); derr == nil {
				if _, ok := fields[key]; ok {
					objs = append(objs, raw)
					continue
				}
				derr = fmt.Errorf("the JSON object has no %q", key)
			}
		} else {
			rest = rest[1:]
		}
		if errors.Is(err, errNoOutput) {
			err = derr
		}
		if errors.Is(derr, io.ErrUnexpectedEOF) {
			// Cut off: what is left is inside this object, and a related
			// item with a why of its own is no brief.
			break
		}
	}
	if len(objs) > 0 {
		return objs, nil
	}
	return nil, err
}

// parseOutput reads a scout session's reply: the last JSON object in it
// (lastValid) whose every finding names a known source and kind, an ID and a
// title, and every event an ID and its start and end; the calendar key is
// left out when the session did not read it. A field it does not know is
// dropped. A reply with no such object fails the run, which then leaves the
// cursors where they were.
func parseOutput(reply string) (Output, error) {
	return lastValid(reply, "findings", parseOutputObject)
}

func parseOutputObject(obj []byte) (Output, error) {
	var out Output
	if err := json.Unmarshal(obj, &out); err != nil {
		return Output{}, err
	}
	if len(out.Findings) > maxFindings || len(out.events()) > maxEvents {
		return Output{}, fmt.Errorf("%d findings, %d events: over %d / %d", len(out.Findings), len(out.events()), maxFindings, maxEvents)
	}
	for i := range out.Findings {
		f := &out.Findings[i]
		switch {
		case !sources[f.Source]:
			return Output{}, fmt.Errorf("finding %d: unknown source %q", i, f.Source)
		case !kinds[f.Kind]:
			return Output{}, fmt.Errorf("finding %d: unknown kind %q", i, f.Kind)
		case strings.TrimSpace(f.ID) == "" || strings.TrimSpace(f.Title) == "":
			return Output{}, fmt.Errorf("finding %d: no id or title", i)
		}
		f.ID = strings.TrimSpace(f.ID)
		if f.Kind == KindConflict {
			f.ID = conflictID(f.ID, f.At)
		}
		f.ID = textutil.TruncateRunes(f.ID, idRunes)
		for _, s := range []*string{&f.Title, &f.From, &f.At, &f.Due, &f.Link, &f.Why} {
			*s = textutil.TruncateRunes(strings.TrimSpace(*s), fieldRunes)
		}
	}
	for i := range out.events() {
		e := &(*out.Calendar)[i]
		if strings.TrimSpace(e.ID) == "" || e.Start.IsZero() || e.End.IsZero() {
			return Output{}, fmt.Errorf("event %d: no id, start or end", i)
		}
		e.ID = textutil.TruncateRunes(strings.TrimSpace(e.ID), idRunes)
		for _, s := range []*string{&e.Title, &e.Organizer, &e.Link} {
			*s = textutil.TruncateRunes(strings.TrimSpace(*s), fieldRunes)
		}
		if len(e.Attendees) > maxAttendees {
			e.Attendees = e.Attendees[:maxAttendees]
		}
	}
	for _, c := range []*string{&out.Cursors.Email, &out.Cursors.Slack, &out.Cursors.Asana} {
		*c = textutil.TruncateRunes(strings.TrimSpace(*c), idRunes)
	}
	if out.Slack != nil {
		out.Slack = cleanSlack(*out.Slack)
	}
	return out, nil
}

// cleanSlack trims a digest. Unlike a finding it is only shown, never acted
// on, so a malformed entry is dropped (no name) or mended (an unknown kind
// reads as a channel) rather than failing the run and its findings.
func cleanSlack(u SlackUnread) *SlackUnread {
	convs := make([]SlackConversation, 0, min(len(u.Conversations), maxSlackConversations))
	for _, c := range u.Conversations {
		if len(convs) == maxSlackConversations {
			break
		}
		c.Name = textutil.TruncateRunes(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.Name), "#")), fieldRunes)
		if c.Name == "" {
			continue
		}
		c.ID = textutil.TruncateRunes(strings.TrimSpace(c.ID), idRunes)
		c.Summary = textutil.TruncateRunes(strings.TrimSpace(c.Summary), fieldRunes)
		if c.Kind = strings.TrimSpace(c.Kind); !slackKinds[c.Kind] {
			c.Kind = SlackChannel
		}
		c.Mentions = max(c.Mentions, 0)
		convs = append(convs, c)
	}
	return &SlackUnread{Total: max(u.Total, len(convs)), Conversations: convs}
}

// conflictID is a conflict's dedup ID. A session copies the long Outlook
// meeting IDs it joins unreliably from run to run (a character dropped,
// another ID of the same meeting, a '+' inside the base64), so a conflict
// with a parseable start is known by that time; without one, by its
// meetings' IDs sorted, so either order dedups as one.
func conflictID(id, at string) string {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(at)); err == nil {
		return "at:" + t.UTC().Format(time.RFC3339)
	}
	parts := strings.Split(id, "+")
	for j := range parts {
		parts[j] = strings.TrimSpace(parts[j])
	}
	slices.Sort(parts)
	return strings.Join(parts, "+")
}
