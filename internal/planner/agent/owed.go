package agent

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/textutil"
)

var (
	// ErrDropped is the turn end of a message that never got a turn: it was
	// thrown out of the queue.
	ErrDropped = errors.New("消息未被处理")
	// ErrAborted is the turn end of one that was interrupted: somebody
	// stopped it, so it is not sent again.
	ErrAborted = errors.New("回合被中断")
)

// answerTries bounds the turns a user's answer is given, the first included.
const answerTries = 7

// answerWait is how long an answer waits before its next turn after n that
// failed: 1, 4, 16 minutes, then an hour, some three hours in all — an API
// or a network that is out for a while, not one retried without end.
func answerWait(n int) time.Duration { return min(time.Minute<<(2*min(n-1, 3)), time.Hour) }

// resentText follows an answer sent again. The turn before may have got
// somewhere before it failed, and the Planner's conversation shows how far.
// It starts as the gateway's other sentences after an answer do, by which
// the page tells the answer from the rest.
const resentText = "。网关重送：上次送到时那一轮没有正常结束；其中已经做了的不要重做，没做的接着做。"

// owedAnswer is an answer of the user's whose turn failed, waiting in the
// session's state file to be sent again: its card closed as they picked, so
// nobody else knows of it.
type owedAnswer struct {
	Text  string    `json:"text"`
	Words Words     `json:"words"`
	Tries int       `json:"tries"`
	Next  time.Time `json:"next"`
}

// TellAnswer is Tell for the user's answer to a question: a turn the user
// started, w its words, so the Planner may pass the answer on (D98). One
// whose turn fails is sent again (sendOwed).
func (a *Agent) TellAnswer(text string, w Words) error {
	return a.sendAnswer(owedAnswer{Text: strings.TrimSpace(text), Words: w})
}

func (a *Agent) sendAnswer(o owedAnswer) error {
	text, w := o.Text, o.Words
	if o.Tries > 0 {
		text = strings.TrimSuffix(text, "。") + resentText
	}
	return a.submit(SourceAnswer, &w, receiptBlock(text), func(_ string, err error) { a.answered(o, err) })
}

// answered is told how the turn an answer went in ended.
func (a *Agent) answered(o owedAnswer, err error) {
	if err == nil || errors.Is(err, ErrAborted) || a.carriedOver(err) {
		return
	}
	o.Tries++
	if o.Tries >= answerTries {
		slog.Warn("planner: the user's answer given up", "key", a.key, "tries", o.Tries, "err", err)
		// The front's conversation is the one the user reads.
		cmp.Or(a.cfg.Leader, a).Note(fmt.Sprintf("你的回答「%s」送了 %d 次，Planner 那一轮都没有正常结束。要它接着办，请在这里再说一次。",
			textutil.TruncateRunes(o.Words.Text, 100), o.Tries))
		return
	}
	wait := answerWait(o.Tries)
	slog.Warn("planner: the turn the user's answer went in failed; sending it again", "key", a.key, "tries", o.Tries, "retry_in", wait, "err", err)
	o.Next = a.cfg.Now().Add(wait)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Owed = append(a.state.Owed, o)
	a.saveLocked()
}

// sendOwed sends the answers whose wait is over, each in a turn of its own.
func (a *Agent) sendOwed(now time.Time) {
	a.mu.Lock()
	var due []owedAnswer
	a.state.Owed = slices.DeleteFunc(a.state.Owed, func(o owedAnswer) bool {
		if now.Before(o.Next) {
			return false
		}
		due = append(due, o)
		return true
	})
	a.mu.Unlock()
	if len(due) == 0 {
		return
	}
	var kept []owedAnswer
	for _, o := range due {
		if err := a.sendAnswer(o); err != nil {
			slog.Warn("planner: the user's answer not taken; it waits", "key", a.key, "err", err)
			kept = append(kept, o)
		}
	}
	// Saved only now: a crash in between sends one twice rather than never.
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Owed = append(a.state.Owed, kept...)
	a.saveLocked()
}

// carriedOver reports whether err, a turn's end, is only this run of naozhi
// ending: a turn begun finishes on the CLI its shim holds and the next run
// takes it up, so what went in it was not lost. A message still in the
// queue (ErrDropped) was.
func (a *Agent) carriedOver(err error) bool {
	if err == nil || errors.Is(err, ErrDropped) {
		return false
	}
	a.mu.Lock()
	done := a.done
	a.mu.Unlock()
	select {
	case <-done:
		return true
	default:
		return false
	}
}
