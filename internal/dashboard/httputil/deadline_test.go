package httputil

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// noReadFrom is a middleware wrapper that hides io.ReaderFrom.
type noReadFrom struct{ http.ResponseWriter }

func (n noReadFrom) Unwrap() http.ResponseWriter { return n.ResponseWriter }

// TestDownloadWriter_DropsStalledClient: a client that stops reading ends the
// handler's copy with a timeout after the stall window, long before the
// server's WriteTimeout, whichever way the bytes are copied.
func TestDownloadWriter_DropsStalledClient(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(http.ResponseWriter) http.ResponseWriter{
		"ReadFrom": func(w http.ResponseWriter) http.ResponseWriter { return w },
		"Write":    func(w http.ResponseWriter) http.ResponseWriter { return noReadFrom{w} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := bigFile(t, 64<<20)
			done := make(chan error, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := io.CopyN(&downloadWriter{ResponseWriter: wrap(w), stall: 300 * time.Millisecond}, f, 64<<20)
				done <- err
			}))
			srv.Config.WriteTimeout = 2 * time.Minute
			srv.Start()
			t.Cleanup(srv.Close)
			c, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("copy to a stalled client = %v, want a deadline error", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("handler still blocked on a client that reads nothing")
			}
		})
	}
}

// readFromSpy is a ResponseWriter with ReadFrom and SetWriteDeadline, as
// net/http's has.
type readFromSpy struct {
	*httptest.ResponseRecorder
	srcs      []io.Reader
	writes    int
	deadlines int
}

func (s *readFromSpy) ReadFrom(src io.Reader) (int64, error) {
	s.srcs = append(s.srcs, src)
	return s.Body.ReadFrom(src)
}

func (s *readFromSpy) Write(p []byte) (int, error) {
	s.writes++
	return s.Body.Write(p)
}

func (s *readFromSpy) SetWriteDeadline(time.Time) error {
	s.deadlines++
	return nil
}

// TestDownloadWriter_KeepsSendfile: http.ServeContent's copy reaches the
// connection's ReadFrom as one LimitedReader around the file itself, the only
// shape the net package sends with sendfile, one deadline per chunk.
func TestDownloadWriter_KeepsSendfile(t *testing.T) {
	t.Parallel()
	const size = 2*downloadChunk + 1000
	for _, tc := range []struct {
		rng    string
		want   int
		chunks int
	}{
		{want: size, chunks: 3},
		{rng: "bytes=500-999", want: 500, chunks: 1},
	} {
		f := bigFile(t, size)
		spy := &readFromSpy{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.rng != "" {
			r.Header.Set("Range", tc.rng)
		}
		http.ServeContent(DownloadWriter(spy), r, "big.bin", time.Time{}, f)
		if spy.Body.Len() != tc.want || spy.writes != 0 {
			t.Errorf("range %q: %d bytes, %d plain writes; want %d, 0", tc.rng, spy.Body.Len(), spy.writes, tc.want)
		}
		if len(spy.srcs) != tc.chunks || spy.deadlines != tc.chunks {
			t.Errorf("range %q: %d chunks, %d deadlines; want %d each", tc.rng, len(spy.srcs), spy.deadlines, tc.chunks)
		}
		for i, src := range spy.srcs {
			lr, ok := src.(*io.LimitedReader)
			if !ok || lr.R != io.Reader(f) {
				t.Errorf("range %q chunk %d: source %T, want a LimitedReader directly around the file", tc.rng, i, src)
			}
		}
	}
}

// TestDownloadWriter_Copies: every size and both copy paths pass the bytes
// through unchanged, including a source that ends before its limit.
func TestDownloadWriter_Copies(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, downloadChunk - 1, downloadChunk, downloadChunk + 1, 3 * downloadChunk} {
		data := bytes.Repeat([]byte("a1b2c3d"), n/7+1)[:n]
		for name, copyTo := range map[string]func(w http.ResponseWriter) (int64, error){
			"write": func(w http.ResponseWriter) (int64, error) { m, err := w.Write(data); return int64(m), err },
			"copy": func(w http.ResponseWriter) (int64, error) {
				return io.Copy(w, struct{ io.Reader }{bytes.NewReader(data)})
			},
			"short": func(w http.ResponseWriter) (int64, error) {
				return io.Copy(w, io.LimitReader(bytes.NewReader(data), int64(n)+10))
			},
		} {
			for _, hide := range []bool{false, true} {
				spy := &readFromSpy{ResponseRecorder: httptest.NewRecorder()}
				var w http.ResponseWriter = spy
				if hide {
					w = noReadFrom{spy}
				}
				m, err := copyTo(DownloadWriter(w))
				if err != nil || m != int64(n) || !bytes.Equal(spy.Body.Bytes(), data) {
					t.Errorf("%s of %d bytes (ReadFrom hidden %v): n=%d err=%v, body %d bytes", name, n, hide, m, err, spy.Body.Len())
				}
			}
		}
	}
}

// bigFile opens a sparse file of size bytes.
func bigFile(t *testing.T, size int64) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return f
}
