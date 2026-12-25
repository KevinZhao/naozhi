package meeting

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// States of a meeting.
const (
	StateRecording  = "recording"
	StateProcessing = "processing"
	StateDone       = "done"
	StateFailed     = "failed"
)

// AudioRetention is how long the audio is kept after the summary (§6; a constant).
const AudioRetention = 30 * 24 * time.Hour

// Meeting is a meeting's meta.json.
type Meeting struct {
	ID string `json:"id"`
	// Title is the calendar event's, else "<app> 会议 HH:MM" ("手动录音 HH:MM" for a manual one).
	Title string `json:"title"`
	// App is the meeting program, "" for a manual recording.
	App string `json:"app"`
	// Manual is set on a recording the user started themselves (手动录音): the microphone and
	// whatever meeting program plays, until the user stops it.
	Manual   bool      `json:"manual,omitempty"`
	Bundles  []string  `json:"bundles,omitempty"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
	State    string    `json:"state"`
	Stage    string    `json:"stage,omitempty"`
	Error    string    `json:"error,omitempty"`
	StopBy   string    `json:"stop_by,omitempty"`
	Segments int       `json:"segments"`
	Seconds  float64   `json:"seconds"`
	Parts    int       `json:"parts"`
	// LastSegment is when the last segment was written: a recording a restarted gateway left
	// behind is resumed by the same meeting only shortly after it.
	LastSegment time.Time `json:"last_segment,omitzero"`
	// Gaps are the stretches of the meeting nothing was recorded in (addGap).
	Gaps      []Gap    `json:"gaps,omitempty"`
	Attendees []string `json:"attendees,omitempty"`
	// Silent is set when the far-end track never rose above silence: the usual sign of a missing
	// system-audio grant, which Core Audio answers with zeros rather than an error.
	Silent    bool `json:"silent,omitempty"`
	MicSilent bool `json:"mic_silent,omitempty"`
	// QuietSoFar and MicQuietSoFar are the running form of the two while the meeting records: every
	// segment so far was silent. They are kept so that a restarted gateway does not judge the
	// whole recording by the part it made itself. Unset means heard or not known: a track is
	// transcribed for nothing rather than left out.
	QuietSoFar    bool `json:"quiet_so_far,omitempty"`
	MicQuietSoFar bool `json:"mic_quiet_so_far,omitempty"`
	// RecordError is set when the recorder gave up before the meeting ended. Error is about the
	// last step and is cleared by a later one that goes through; this stays.
	RecordError  string    `json:"record_error,omitempty"`
	Todos        []Todo    `json:"todos,omitempty"`
	KeepAudio    bool      `json:"keep_audio,omitempty"`
	AudioDeleted bool      `json:"audio_deleted,omitempty"`
	AudioExpires time.Time `json:"audio_expires,omitzero"`
	Speakers     int       `json:"speakers,omitempty"`
	// MinePaused are the stretches of the recording (seconds into it) in which the user paused
	// their own track: that audio is silenced before anything reads it, so it is neither
	// transcribed nor kept. An open stretch (End 0) runs to the end.
	MinePaused []Span `json:"mine_paused,omitempty"`
	// Language is the recognition language the user chose ("" lets the engine pick per track).
	Language string `json:"language,omitempty"`
	Engine   string `json:"engine,omitempty"`
}

// Gap is a stretch of wall time missing from a recording: Seconds of it, At seconds into what
// was recorded.
type Gap struct {
	At      float64 `json:"at"`
	Seconds float64 `json:"seconds"`
}

// minGap is the shortest stretch told as missing: a new helper part, or the segment a stopped
// gateway left uncounted, takes less.
const minGap = time.Minute

// addGap notes what was not recorded between the last segment and from, when the next one
// starts (or the recording ends): the Mac slept, or the helper had stopped taking audio in.
// LastSegment and Started come from the file, so this is wall time: the monotonic clock stands
// still while a Mac sleeps.
func (m *Meeting) addGap(from time.Time) {
	last := m.LastSegment
	if last.IsZero() {
		last = m.Started
	}
	if d := from.Round(0).Sub(last.Round(0)); d >= minGap {
		m.Gaps = append(m.Gaps, Gap{At: m.Seconds, Seconds: d.Seconds()})
	}
}

// gapText says how much of the meeting was not recorded and where, "" for none.
func (m Meeting) gapText() string {
	if len(m.Gaps) == 0 {
		return ""
	}
	total, at := 0.0, make([]string, 0, len(m.Gaps))
	for _, g := range m.Gaps {
		total += g.Seconds
		at = append(at, fmt.Sprintf("%s 处缺 %.0f 分钟", Clock(g.At), g.Seconds/60))
	}
	return fmt.Sprintf("中间约 %.0f 分钟没有录到（电脑睡眠或录音中断；%s）", total/60, strings.Join(at, "，"))
}

// Span is a stretch of a recording, seconds from its start.
type Span struct {
	Start float64 `json:"start"`
	End   float64 `json:"end,omitempty"`
}

// Todo is one to-do the summary found. Mine are the user's own; they become promises.
type Todo struct {
	Owner   string `json:"owner"`
	Text    string `json:"text"`
	Due     string `json:"due,omitempty"`
	Mine    bool   `json:"mine"`
	Promise string `json:"promise,omitempty"`
	// Front is the line of work the summary put one of the user's own under (planner RFC
	// §15.24), by its ID; "" for none. The summary's word is checked against the lines in
	// progress before it is kept (process): what was said in a meeting is not the ledger's.
	Front string `json:"front,omitempty"`
	// Same is the promise of an earlier summary the new one says this to-do is (process); not
	// kept.
	Same string `json:"same,omitempty"`
}

var idRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-[0-9a-f]{6}$`)

var segmentRE = regexp.MustCompile(`^\d{6}\.wav$`)

// ValidID reports whether id names a meeting directory.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Store is the meetings directory: one directory per meeting, meta.json written atomically.
type Store struct {
	Root string
	mu   sync.Mutex
}

func newID(t time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return t.Format("2006-01-02") + "-" + hex.EncodeToString(b[:])
}

// Dir is a meeting's directory.
func (s *Store) Dir(id string) string { return filepath.Join(s.Root, id) }

// Create makes the directory of a new meeting started at t.
func (s *Store) Create(m Meeting) (Meeting, error) {
	if s.Root == "" {
		return Meeting{}, errors.New("no state root")
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return Meeting{}, err
	}
	for range 5 {
		m.ID = newID(m.Started)
		if err := os.Mkdir(s.Dir(m.ID), 0o700); err == nil {
			return m, s.Save(m)
		} else if !os.IsExist(err) {
			return Meeting{}, err
		}
	}
	return Meeting{}, errors.New("no free meeting ID")
}

// Save writes meta.json.
func (s *Store) Save(m Meeting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSON(filepath.Join(s.Dir(m.ID), "meta.json"), m)
}

// Get reads one meeting.
func (s *Store) Get(id string) (Meeting, error) {
	if !ValidID(id) {
		return Meeting{}, os.ErrNotExist
	}
	b, err := os.ReadFile(filepath.Join(s.Dir(id), "meta.json"))
	if err != nil {
		return Meeting{}, err
	}
	var m Meeting
	return m, json.Unmarshal(b, &m)
}

// Update reads, changes and writes a meeting under the store's lock.
func (s *Store) Update(id string, fn func(*Meeting)) (Meeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(s.Dir(id), "meta.json"))
	if err != nil {
		return Meeting{}, err
	}
	var m Meeting
	if err := json.Unmarshal(b, &m); err != nil {
		return Meeting{}, err
	}
	fn(&m)
	return m, writeJSON(filepath.Join(s.Dir(id), "meta.json"), m)
}

// List is every meeting, newest first.
func (s *Store) List() []Meeting {
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		return nil
	}
	var out []Meeting
	for _, e := range ents {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		if m, err := s.Get(e.Name()); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

// segments lists a track's complete segments in order.
func (s *Store) segments(id, track string) []string {
	ents, err := os.ReadDir(filepath.Join(s.Dir(id), "audio", track))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		// Only closed segments: the helper writes part-NNNNNN.wav and renames it on close.
		if segmentRE.MatchString(e.Name()) {
			out = append(out, filepath.Join(s.Dir(id), "audio", track, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// recount takes the length of a recording the last run of the gateway left from its segments (as
// joinTracks will: one that a track lacks counts with the other's length). A segment written as
// that run died — the helper closes it when its stdin does — was never counted, and what is
// placed on the timeline from here on, the user's pauses, would sit too early by its length.
func (s *Store) recount(m *Meeting) {
	lens := map[string]float64{}
	for _, track := range []string{"mic", "remote"} {
		for _, p := range s.segments(m.ID, track) {
			secs, _ := WAVSeconds(p)
			lens[filepath.Base(p)] = max(lens[filepath.Base(p)], secs)
		}
	}
	if len(lens) > m.Segments {
		// Nobody read those segments' levels.
		m.QuietSoFar, m.MicQuietSoFar = false, false
	}
	m.Segments, m.Seconds = len(lens), 0
	for _, secs := range lens {
		m.Seconds += secs
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
