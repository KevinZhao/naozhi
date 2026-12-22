package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/platform"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/session"
)

const (
	// The first two stand in for Start's 15s ReadTimeout and 60s WriteTimeout;
	// a slow transfer lasts at least slowTransfer.
	slowReadTimeout  = 1000 * time.Millisecond
	slowWriteTimeout = 1500 * time.Millisecond
	slowTransfer     = 2500 * time.Millisecond
	slowToken        = "slow-transfer-token"
)

type echoTranscriber struct{}

func (echoTranscriber) Transcribe(context.Context, []byte, string) (string, error) {
	return "transcribed", nil
}

// startSlowTransferServer serves the full route table behind Start's
// middleware chain on a real listener with short timeouts, and returns its
// address and the directory of the one project, "proj".
func startSlowTransferServer(t *testing.T) (addr, projDir string) {
	t.Helper()
	root := t.TempDir()
	projDir = filepath.Join(root, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr, err := project.NewManager(root, project.PlannerDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Scan(); err != nil {
		t.Fatal(err)
	}
	router := session.NewRouter(session.RouterConfig{Workspace: root})
	router.SetWorkspace("dash:direct:alice", root)
	s := NewWithOptions(ServerOptions{
		Addr:           ":0",
		Router:         router,
		Platforms:      map[string]platform.Platform{"test": &mockPlatform{}},
		Backend:        "claude",
		DashboardToken: slowToken,
		ProjectManager: mgr,
		Transcriber:    echoTranscriber{},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:      withTraceID(gzipMiddleware(s.mux)),
		ReadTimeout:  slowReadTimeout,
		WriteTimeout: slowWriteTimeout,
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String(), projDir
}

// drip yields data in ten slices spread over slowTransfer.
type drip struct {
	data  []byte
	slice int
}

func newDrip(data []byte) *drip { return &drip{data: data, slice: len(data)/10 + 1} }

func (d *drip) Read(p []byte) (int, error) {
	if len(d.data) == 0 {
		return 0, io.EOF
	}
	time.Sleep(slowTransfer / 9)
	n := copy(p[:min(len(p), d.slice)], d.data)
	d.data = d.data[n:]
	return n, nil
}

// TestSlowUpload_OutlastsServerTimeouts: an authenticated upload whose body
// takes longer than the server-wide ReadTimeout and WriteTimeout is read to
// the end and answered, with and without the gzip response writer.
func TestSlowUpload_OutlastsServerTimeouts(t *testing.T) {
	t.Parallel()
	addr, projDir := startSlowTransferServer(t)
	filler := bytes.Repeat([]byte("x"), 8<<10)
	pdf := append([]byte("%PDF-1.4\n"), filler...)
	ogg := append([]byte("OggS\x00\x00\x00\x00"), filler...)

	for _, tc := range []struct {
		name, path, field, ctype string
		values                   map[string]string
		body                     []byte
		status                   int
		want                     string
	}{
		{name: "attachment", path: "/api/sessions/upload", field: "file", ctype: "application/pdf", body: pdf,
			status: http.StatusOK, want: `"kind":"file_ref"`},
		// Without a key the handler stops right after it parsed the form.
		{name: "send", path: "/api/sessions/send", field: "other", ctype: "image/png", body: filler,
			status: http.StatusBadRequest, want: "key is required"},
		{name: "workspace", path: "/api/projects/files/upload", field: "file", ctype: "application/octet-stream", body: filler,
			values: map[string]string{"project": "proj"}, status: http.StatusOK},
		{name: "transcribe", path: "/api/transcribe", field: "audio", ctype: "audio/ogg", body: ogg,
			status: http.StatusOK, want: "transcribed"},
	} {
		for _, enc := range []string{"gzip", "identity"} {
			t.Run(tc.name+"/"+enc, func(t *testing.T) {
				t.Parallel()
				fileName := tc.name + "-" + enc + ".bin"
				var b bytes.Buffer
				mw := multipart.NewWriter(&b)
				for k, v := range tc.values {
					_ = mw.WriteField(k, v)
				}
				fw, err := mw.CreatePart(textproto.MIMEHeader{
					"Content-Disposition": {fmt.Sprintf(`form-data; name=%q; filename=%q`, tc.field, fileName)},
					"Content-Type":        {tc.ctype},
				})
				if err != nil {
					t.Fatal(err)
				}
				_, _ = fw.Write(tc.body)
				_ = mw.Close()

				req, err := http.NewRequest(http.MethodPost, "http://"+addr+tc.path, newDrip(b.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				req.ContentLength = int64(b.Len())
				req.Header.Set("Content-Type", mw.FormDataContentType())
				req.Header.Set("Authorization", "Bearer "+slowToken)
				// identity: a set header also keeps the transport from asking
				// for gzip and undoing it.
				req.Header.Set("Accept-Encoding", enc)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("upload: %v", err)
				}
				defer resp.Body.Close()
				got := readMaybeGzip(t, resp)
				if resp.StatusCode != tc.status || !strings.Contains(got, tc.want) {
					t.Fatalf("status = %d body = %q, want %d containing %q", resp.StatusCode, got, tc.status, tc.want)
				}
				if tc.name == "workspace" {
					if fi, err := os.Stat(filepath.Join(projDir, fileName)); err != nil || fi.Size() != int64(len(tc.body)) {
						t.Fatalf("uploaded file: %v, %v", fi, err)
					}
				}
			})
		}
	}
}

// TestSlowUpload_AnonymousKeepsServerTimeout: a client without credentials
// that stalls its upload body is dropped on the server-wide timeout.
func TestSlowUpload_AnonymousKeepsServerTimeout(t *testing.T) {
	t.Parallel()
	addr, _ := startSlowTransferServer(t)
	for _, path := range []string{
		"/api/sessions/upload", "/api/sessions/send", "/api/projects/files/upload", "/api/transcribe",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(20 * time.Second))
			fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nAccept-Encoding: gzip\r\n"+
				"Content-Type: multipart/form-data; boundary=b\r\nContent-Length: 1000\r\n\r\n--b\r\n", path)
			got, err := io.ReadAll(c)
			if err != nil {
				t.Fatalf("connection still open: %v", err)
			}
			if !strings.HasPrefix(string(got), "HTTP/1.1 401 ") {
				t.Fatalf("response = %.80q, want 401", got)
			}
		})
	}
}

func readMaybeGzip(t *testing.T, resp *http.Response) string {
	t.Helper()
	var r io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		r = zr
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return string(b)
}
