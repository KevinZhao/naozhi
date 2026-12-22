package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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

	"github.com/naozhi/naozhi/internal/meeting"
	"github.com/naozhi/naozhi/internal/node"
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

	// slowSockBuf is small next to a slow download, and holds two loopback
	// segments so the transfer is paced by the reader, not by TCP timers.
	slowSockBuf = 128 << 10
)

type echoTranscriber struct{}

func (echoTranscriber) Transcribe(context.Context, []byte, string) (string, error) {
	return "transcribed", nil
}

// smallBufListener gives accepted connections a fixed send buffer, so a
// slow reader holds up the server's writes instead of draining kernel buffers.
type smallBufListener struct{ net.Listener }

func (l smallBufListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		_ = c.(*net.TCPConn).SetWriteBuffer(slowSockBuf)
	}
	return c, err
}

// startSlowTransferServer serves the full route table behind Start's
// middleware chain on a real listener with short timeouts, and returns its
// address and the directory of the one project, "proj". Node "self" is the
// server itself, reached over HTTP.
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = ln.Addr().String()
	router := session.NewRouter(session.RouterConfig{Workspace: root})
	router.SetWorkspace("dash:direct:alice", projDir)
	s := NewWithOptions(ServerOptions{
		Addr:           ":0",
		Router:         router,
		Platforms:      map[string]platform.Platform{"test": &mockPlatform{}},
		Backend:        "claude",
		DashboardToken: slowToken,
		ProjectManager: mgr,
		Transcriber:    echoTranscriber{},
		Meetings:       meeting.New(meeting.Config{Root: filepath.Join(root, ".meetings")}),
		Remote: RemoteOptions{Nodes: map[string]node.Conn{
			"self": node.NewHTTPClient("self", "http://"+addr, slowToken, "self"),
		}},
	})
	srv := &http.Server{
		Handler:      withTraceID(gzipMiddleware(s.mux)),
		ReadTimeout:  slowReadTimeout,
		WriteTimeout: slowWriteTimeout,
	}
	go func() { _ = srv.Serve(smallBufListener{ln}) }()
	t.Cleanup(func() { _ = srv.Close() })
	return addr, projDir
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

// TestSlowDownload_OutlastsServerTimeouts: a client that keeps reading gets
// the whole body, however long past the server-wide WriteTimeout it takes, on
// every route that streams a file and with either response writer.
func TestSlowDownload_OutlastsServerTimeouts(t *testing.T) {
	t.Parallel()
	addr, projDir := startSlowTransferServer(t)
	big := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\r"), bytes.Repeat([]byte("0123456789abcdef"), 256<<10)...)
	const rel = ".naozhi/attachments/2026-05-07/big.png"
	mt, err := (&meeting.Store{Root: filepath.Join(filepath.Dir(projDir), ".meetings")}).Create(meeting.Meeting{Started: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(projDir, "big.png"),
		filepath.Join(projDir, filepath.FromSlash(rel)),
		filepath.Join(filepath.Dir(projDir), ".meetings", mt.ID, "audio", "mic.m4a"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, big, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(projDir, "index.html"), []byte("<!doctype html><p>hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, a)
			if err == nil {
				_ = c.(*net.TCPConn).SetReadBuffer(slowSockBuf)
			}
			return c, err
		},
	}}
	do := func(t *testing.T, method, path, body string, hdr map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+slowToken)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	var link struct {
		URL string `json:"url"`
	}
	linkResp := do(t, http.MethodPost, "/api/preview", `{"project":"proj","path":"index.html"}`, nil)
	if err := json.NewDecoder(linkResp.Body).Decode(&link); err != nil || !strings.HasSuffix(link.URL, "/index.html") {
		t.Fatalf("preview link %q: %v", link.URL, err)
	}

	const from = 100_000
	ranged := map[string]string{"Range": fmt.Sprintf("bytes=%d-", from)}
	for _, tc := range []struct {
		name, path string
		hdr        map[string]string
		status     int
		want       []byte
	}{
		{name: "download", path: "/api/projects/file?project=proj&path=big.png&mode=download", status: http.StatusOK, want: big},
		{name: "download_range", path: "/api/projects/file?project=proj&path=big.png&mode=download", hdr: ranged,
			status: http.StatusPartialContent, want: big[from:]},
		{name: "raw", path: "/api/projects/file?project=proj&path=big.png&mode=raw", status: http.StatusOK, want: big},
		{name: "remote_node", path: "/api/projects/file?node=self&project=proj&path=big.png&mode=download", status: http.StatusOK, want: big},
		{name: "attachment", path: "/api/sessions/attachment?key=dash:direct:alice:general&path=" + rel, status: http.StatusOK, want: big},
		{name: "preview_asset", path: strings.TrimSuffix(link.URL, "index.html") + "big.png",
			hdr: map[string]string{"Sec-Fetch-Dest": "image"}, status: http.StatusOK, want: big},
		{name: "meeting_audio", path: "/api/meetings/" + mt.ID + "/audio/mic", status: http.StatusOK, want: big},
	} {
		for _, enc := range []string{"gzip", "identity"} {
			t.Run(tc.name+"/"+enc, func(t *testing.T) {
				t.Parallel()
				hdr := map[string]string{"Accept-Encoding": enc}
				for k, v := range tc.hdr {
					hdr[k] = v
				}
				resp := do(t, http.MethodGet, tc.path, "", hdr)
				if resp.StatusCode != tc.status || resp.ContentLength != int64(len(tc.want)) {
					t.Fatalf("status = %d, length %d; want %d, %d", resp.StatusCode, resp.ContentLength, tc.status, len(tc.want))
				}
				var got bytes.Buffer
				for {
					_, err := io.CopyN(&got, resp.Body, int64(len(tc.want)/10+1))
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatalf("cut after %d of %d bytes: %v", got.Len(), len(tc.want), err)
					}
					time.Sleep(slowTransfer / 9)
				}
				if !bytes.Equal(got.Bytes(), tc.want) {
					t.Fatalf("got %d bytes, want %d identical ones", got.Len(), len(tc.want))
				}
			})
		}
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
