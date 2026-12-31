package orbitops

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func uploadRequest(t *testing.T, session, directory string, data []byte, names ...string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if directory != "" {
		if err := form.WriteField("directory", directory); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		part, err := form.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost:17650/orbitops-api/upload", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.Header.Set("Origin", "http://localhost:17650")
	if session != "" {
		r.Header.Set("Authorization", "Bearer "+session)
	}
	return r
}

func serveUpload(s *server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func TestUploadAndAudit(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	const name = "巡检 报告.bin"
	const marker = "upload-private-content"
	// Cross the JSON endpoint's 64 KiB limit and preserve non-text bytes.
	data := append([]byte(marker), bytes.Repeat([]byte{0, 255, 10}, 32000)...)
	want := filepath.Join(s.dir, "uploads", "ops", "daily", name)
	w := serveUpload(s, uploadRequest(t, key, "ops/daily", data, name))
	var got struct {
		Name string
		Path string
		Size int64
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
		got.Name != name || got.Path != want || got.Size != int64(len(data)) {
		t.Fatalf("upload: HTTP %d %s", w.Code, w.Body.String())
	}
	audit := mustCall(t, s, "audit", key, nil, 200)
	var rows []auditRow
	if err := json.Unmarshal(audit, &rows); err != nil || len(rows) == 0 ||
		rows[0].State != "成功" || !strings.Contains(rows[0].Command, name) || bytes.Contains(audit, []byte(marker)) {
		t.Fatal("missing upload audit entry or leaked file contents")
	}
	repeat := uploadRequest(t, key, "ops/daily", bytes.Repeat([]byte("x"), 1<<20), name)
	w = serveUpload(s, repeat)
	if unused, err := io.Copy(io.Discard, repeat.Body); err != nil || unused != 0 {
		t.Fatalf("duplicate response left %d bytes for the proxy to send: %v", unused, err)
	}
	if w.Code != http.StatusConflict {
		t.Fatalf("duplicate: HTTP %d %s", w.Code, w.Body.String())
	}
	if saved, err := os.ReadFile(want); err != nil || !bytes.Equal(saved, data) {
		t.Fatalf("original content not preserved: %v", err)
	}
	r := uploadRequest(t, key, "", []byte("root"), "root.txt")
	r.URL.Path = "/api/upload"
	w = serveUpload(s, r)
	if saved, err := os.ReadFile(filepath.Join(s.uploadDir, "root.txt")); w.Code != 200 || err != nil || string(saved) != "root" {
		t.Fatalf("upload without directory: HTTP %d, %v", w.Code, err)
	}
	w = serveUpload(s, uploadRequest(t, key, "", nil, "empty.txt"))
	empty, err := os.Stat(filepath.Join(s.uploadDir, "empty.txt"))
	if w.Code != 200 || err != nil || empty.Size() != 0 || (runtime.GOOS == "linux" && empty.Mode().Perm() != 0600) {
		t.Fatalf("empty file: HTTP %d, stat %v, %v", w.Code, empty, err)
	}
}

func TestUploadRejections(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	data := []byte("sample")
	check := func(r *http.Request, want int) {
		t.Helper()
		w := serveUpload(s, r)
		if w.Code != want {
			t.Errorf("expected HTTP %d, got %d: %s", want, w.Code, w.Body.String())
		}
	}
	check(uploadRequest(t, "", "", data, "private.txt"), 401)
	foreign := uploadRequest(t, key, "", data, "foreign.txt")
	foreign.Header.Set("Origin", "https://untrusted.test")
	check(foreign, 403)
	oversize := uploadRequest(t, key, "", data, "large.bin")
	oversize.ContentLength = maxUploadBody + 1
	check(oversize, 413)
	invalid := uploadRequest(t, key, "", data, "invalid.txt")
	invalid.Header.Set("Content-Type", "application/json")
	check(invalid, 415)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check(uploadRequest(t, key, "", data, "canceled.txt").WithContext(ctx), 400)
	check(uploadRequest(t, key, "../outside", data, "bad.txt"), 400)
	check(uploadRequest(t, key, filepath.ToSlash(t.TempDir()), data, "bad.txt"), 400)
	check(uploadRequest(t, key, "", data, "../escape.txt"), 400)
	check(uploadRequest(t, key, "", data, "..\\escape.txt"), 400)
	check(uploadRequest(t, key, "", data), 400)
	check(uploadRequest(t, key, "", data, "one.txt", "two.txt"), 400)
	truncated := uploadRequest(t, key, "", data, "incomplete.txt")
	truncated.ContentLength -= 12
	truncated.Body = io.NopCloser(io.LimitReader(truncated.Body, truncated.ContentLength))
	check(truncated, 400)
	if files, err := os.ReadDir(s.uploadDir); len(files) != 0 || (err != nil && !os.IsNotExist(err)) {
		t.Fatalf("unexpected files after rejected requests: %v, %v", files, err)
	}
}

func TestUploadCapacity(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	for range cap(s.uploads) {
		s.uploads <- struct{}{}
	}
	w := serveUpload(s, uploadRequest(t, key, "", nil, "busy.txt"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("busy: HTTP %d", w.Code)
	}
	<-s.uploads
	w = serveUpload(s, uploadRequest(t, key, "", nil, "busy.txt"))
	if w.Code != 200 || len(s.uploads) != cap(s.uploads)-1 {
		t.Fatalf("retry: HTTP %d, slots used %d", w.Code, len(s.uploads))
	}
}

func TestUploadSymlinkEscape(t *testing.T) {
	s := fixture(t)
	if err := os.MkdirAll(s.uploadDir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(s.uploadDir, "link")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	w := serveUpload(s, uploadRequest(t, signIn(t, s), "link", []byte("data"), "outside.txt"))
	if files, err := os.ReadDir(outside); w.Code/100 != 4 || err != nil || len(files) != 0 {
		t.Fatalf("symlink escape: HTTP %d, files %v, err %v", w.Code, files, err)
	}
}

func TestUploadRequiresAudit(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	// A directory at the audit path reliably prevents appends even as root.
	if err := os.Mkdir(filepath.Join(s.dir, "audit.jsonl"), 0700); err != nil {
		t.Fatal(err)
	}
	w := serveUpload(s, uploadRequest(t, key, "", []byte("data"), "unaudited.txt"))
	if _, err := os.Stat(filepath.Join(s.uploadDir, "unaudited.txt")); w.Code/100 != 5 || !os.IsNotExist(err) {
		t.Fatalf("upload without audit: HTTP %d, stat err %v", w.Code, err)
	}
}

func TestUploadStopDuringTransfer(t *testing.T) {
	s := fixture(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	srv := httptest.NewUnstartedServer(s.handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	srv.Start()
	defer srv.Close()
	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Declare a longer body and then stall with a partial file on disk.
	req := uploadRequest(t, signIn(t, s), "", bytes.Repeat([]byte("x"), 32768), "interrupted.bin")
	req.Host = "localhost:17650"
	var wire bytes.Buffer
	if err := req.Write(&wire); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(wire.Bytes()[:wire.Len()-1024]); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		files, _ := os.ReadDir(s.uploadDir)
		if len(files) == 1 && strings.HasSuffix(files[0].Name(), ".part") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("upload did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	wait, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Config.Shutdown(wait); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(s.uploadDir); err != nil || len(files) != 0 {
		t.Fatalf("interrupted upload left files: %v, %v", files, err)
	}
}
