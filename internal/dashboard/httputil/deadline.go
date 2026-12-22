package httputil

import (
	"io"
	"log/slog"
	"math"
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

const (
	// downloadStall is how long a DownloadWriter waits for the client to take
	// the next downloadChunk bytes before the connection is dropped.
	downloadStall = time.Minute
	downloadChunk = 256 << 10
)

// DownloadWriter wraps w for a body whose duration depends on its size and the
// client's bandwidth. The write deadline moves forward with every chunk
// instead of cutting the whole response at the http.Server's WriteTimeout, so
// a client that keeps reading gets all of it and one that stalls is dropped.
//
// It keeps w's io.ReaderFrom, hence sendfile for a file served uncompressed.
func DownloadWriter(w http.ResponseWriter) http.ResponseWriter {
	return &downloadWriter{ResponseWriter: w, stall: downloadStall}
}

type downloadWriter struct {
	http.ResponseWriter
	stall  time.Duration
	warned bool
}

// Unwrap lets http.ResponseController reach the connection.
func (d *downloadWriter) Unwrap() http.ResponseWriter { return d.ResponseWriter }

func (d *downloadWriter) extend() {
	err := http.NewResponseController(d.ResponseWriter).SetWriteDeadline(time.Now().Add(d.stall))
	if err != nil && !d.warned {
		d.warned = true
		warnDeadline("write", err)
	}
}

func (d *downloadWriter) Write(p []byte) (n int, err error) {
	for {
		d.extend()
		m, err := d.ResponseWriter.Write(p[n:min(n+downloadChunk, len(p))])
		n += m
		if err != nil || n == len(p) {
			return n, err
		}
	}
}

// ReadFrom hands src to the wrapped writer's own ReadFrom chunk by chunk. A
// *io.LimitedReader (what io.CopyN passes) is taken apart first: sendfile
// looks through one LimitedReader, not two.
func (d *downloadWriter) ReadFrom(src io.Reader) (n int64, err error) {
	rf, ok := d.ResponseWriter.(io.ReaderFrom)
	if !ok {
		return io.Copy(writerOnly{d}, src)
	}
	lr, ok := src.(*io.LimitedReader)
	if !ok {
		lr = &io.LimitedReader{R: src, N: math.MaxInt64}
	}
	for lr.N > 0 {
		want := min(lr.N, downloadChunk)
		d.extend()
		m, err := rf.ReadFrom(&io.LimitedReader{R: lr.R, N: want})
		n += m
		lr.N -= m
		if err != nil || m < want {
			return n, err
		}
	}
	return n, nil
}

// writerOnly hides ReadFrom from io.Copy.
type writerOnly struct{ io.Writer }

// warnDeadline reports a request left on the server-wide timeout. A
// http.ErrNotSupported here means a middleware's ResponseWriter wrapper has no
// Unwrap method.
func warnDeadline(which string, err error) {
	slog.Warn("http: per-request deadline not set", "deadline", which, "err", err)
}
