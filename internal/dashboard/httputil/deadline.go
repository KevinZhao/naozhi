package httputil

import (
	"log/slog"
	"net/http"
	"time"
)

// UploadReplyGrace is the usual reply argument of AllowSlowUpload: what a
// handler that answers right after parsing the body needs to do so.
const UploadReplyGrace = time.Minute

// AllowSlowUpload replaces the http.Server's ReadTimeout and WriteTimeout for
// this request: body to receive the request body, then reply to write the
// response. Both deadlines are absolute, so a trickled body stays bounded, and
// net/http resets them for the connection's next request.
//
// Call it before reading the body, and only from a handler behind the auth
// middleware: an anonymous client must keep the server's short limits.
func AllowSlowUpload(w http.ResponseWriter, body, reply time.Duration) {
	rc := http.NewResponseController(w)
	readBy := time.Now().Add(body)
	if err := rc.SetReadDeadline(readBy); err != nil {
		warnDeadline("read", err)
	}
	if err := rc.SetWriteDeadline(readBy.Add(reply)); err != nil {
		warnDeadline("write", err)
	}
}

// warnDeadline reports a request left on the server-wide timeout. A
// http.ErrNotSupported here means a middleware's ResponseWriter wrapper has no
// Unwrap method.
func warnDeadline(which string, err error) {
	slog.Warn("http: per-request deadline not set", "deadline", which, "err", err)
}
