package orbitops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testChunkID    = "0123456789abcdef0123456789abcdef"
	testChunkBytes = 512 << 10
)

func chunkRequest(key, id string, offset int, data []byte) *http.Request {
	url := fmt.Sprintf("http://localhost:17650/orbitops-api/upload/chunk?id=%s&offset=%d", id, offset)
	r := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Origin", "http://localhost:17650")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r
}

func checkChunkOffset(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	var out struct{ Offset *int }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Offset == nil || *out.Offset != want {
		t.Fatalf("expected offset %d, got HTTP %d %s", want, w.Code, w.Body.String())
	}
}

func TestUploadChunksRetry(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	const name = "巡检 数据.bin"
	first := bytes.Repeat([]byte{0, 1, 2, 255}, testChunkBytes/4)
	last := []byte("last chunk")
	size := len(first) + len(last)
	start := map[string]any{"id": testChunkID, "name": name, "directory": "ops/daily", "size": size}
	ref := map[string]string{"id": testChunkID}
	target := filepath.Join(s.uploadDir, "ops", "daily", name)
	post := func(offset int, data []byte) *httptest.ResponseRecorder {
		return serveUpload(s, chunkRequest(key, testChunkID, offset, data))
	}
	checkChunkOffset(t, call(s, "upload/start", key, start), 0)
	if w := post(len(first), last); w.Code != 409 {
		t.Fatalf("out of order: HTTP %d", w.Code)
	}
	checkChunkOffset(t, post(0, first), len(first))
	checkChunkOffset(t, call(s, "upload/start", key, start), len(first))
	checkChunkOffset(t, post(0, first), len(first))
	conflict := bytes.Clone(first)
	conflict[len(conflict)-1] ^= 1
	if w := post(0, conflict); w.Code != 409 {
		t.Fatalf("conflicting bytes: HTTP %d", w.Code)
	}
	mustCall(t, s, "upload/finish", key, ref, 409)
	checkChunkOffset(t, post(len(first), last), size)
	checkChunkOffset(t, post(len(first), last), size)
	checkChunkOffset(t, post(0, first), size)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("file published before finish", err)
	}

	// A lost response to finish must not cause a second commit or a name collision.
	for range 2 {
		body := mustCall(t, s, "upload/finish", key, ref, 200)
		var out struct {
			Name, Path string
			Size       int
		}
		if json.Unmarshal(body, &out) != nil || out.Name != name || out.Path != target || out.Size != size {
			t.Fatalf("finish metadata: %s", body)
		}
	}
	start["id"] = strings.Repeat("a", 32)
	mustCall(t, s, "upload/start", key, start, 409)
	if saved, err := os.ReadFile(target); err != nil || !bytes.Equal(saved, append(first, last...)) {
		t.Fatalf("incorrect file after retry: %d bytes, %v", len(saved), err)
	}
	if files, err := os.ReadDir(filepath.Dir(target)); err != nil || len(files) != 1 {
		t.Fatalf("unexpected files: %v %v", files, err)
	}
}

func TestUploadChunksBounds(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	for _, tc := range []struct {
		id, name, dir string
		size          int
	}{
		{"invalid", "f", "", 1},
		{strings.Repeat("A", 32), "f", "", 1},
		{testChunkID, "../f", "", 1},
		{testChunkID, "f", "../outside", 1},
		{testChunkID, "f", "", 0},
		{testChunkID, "f", "", (100 << 20) + 1},
	} {
		body := map[string]any{"id": tc.id, "name": tc.name, "directory": tc.dir, "size": tc.size}
		if w := call(s, "upload/start", key, body); w.Code/100 != 4 {
			t.Fatalf("accepted %+v: HTTP %d", tc, w.Code)
		}
	}
	start := map[string]any{"id": testChunkID, "name": "two.bin", "directory": "", "size": testChunkBytes + 2}
	checkChunkOffset(t, call(s, "upload/start", key, start), 0)
	chunk := make([]byte, testChunkBytes+1)
	for _, offset := range []int{-1, 1, testChunkBytes + 2} {
		if w := serveUpload(s, chunkRequest(key, testChunkID, offset, chunk[:testChunkBytes])); w.Code/100 != 4 {
			t.Fatalf("accepted invalid offset %d: HTTP %d", offset, w.Code)
		}
	}
	for _, n := range []int{0, 1, testChunkBytes - 1, testChunkBytes + 1} {
		if w := serveUpload(s, chunkRequest(key, testChunkID, 0, chunk[:n])); w.Code/100 != 4 {
			t.Fatalf("accepted first chunk length %d: HTTP %d", n, w.Code)
		}
	}
	checkChunkOffset(t, serveUpload(s, chunkRequest(key, testChunkID, 0, chunk[:testChunkBytes])), testChunkBytes)
	for _, n := range []int{1, 3} {
		if w := serveUpload(s, chunkRequest(key, testChunkID, testChunkBytes, chunk[:n])); w.Code/100 != 4 {
			t.Fatalf("accepted last chunk length %d: HTTP %d", n, w.Code)
		}
	}
	checkChunkOffset(t, call(s, "upload/start", key, start), testChunkBytes)
	mustCall(t, s, "upload/cancel", key, map[string]string{"id": testChunkID}, 200)
}

func TestUploadChunksSessionAndCleanup(t *testing.T) {
	for _, action := range []string{"upload/cancel", "logout"} {
		t.Run(action, func(t *testing.T) {
			s := fixture(t)
			key, other := signIn(t, s), signIn(t, s)
			start := map[string]any{"id": testChunkID, "name": "private.bin", "directory": "", "size": 1}
			ref := map[string]string{"id": testChunkID}
			post := func(session string) *httptest.ResponseRecorder {
				return serveUpload(s, chunkRequest(session, testChunkID, 0, []byte("x")))
			}
			mustCall(t, s, "upload/start", "", start, 401)
			if w := post(key); w.Code != 404 {
				t.Fatalf("unknown upload: HTTP %d", w.Code)
			}
			checkChunkOffset(t, call(s, "upload/start", key, start), 0)
			if w := post(""); w.Code != 401 {
				t.Fatalf("missing session: HTTP %d", w.Code)
			}
			foreign := chunkRequest(key, testChunkID, 0, []byte("x"))
			foreign.Header.Set("Origin", "https://untrusted.test")
			if w := serveUpload(s, foreign); w.Code != 403 {
				t.Fatalf("foreign origin: HTTP %d", w.Code)
			}
			if w := post(other); w.Code != 404 {
				t.Fatalf("other session: HTTP %d", w.Code)
			}
			checkChunkOffset(t, post(key), 1)
			mustCall(t, s, "upload/finish", other, ref, 404)
			mustCall(t, s, "upload/cancel", other, ref, 404)
			if action == "logout" {
				mustCall(t, s, action, key, nil, 200)
				if w := post(key); w.Code != 401 {
					t.Fatalf("logged out: HTTP %d", w.Code)
				}
			} else {
				mustCall(t, s, action, key, ref, 200)
				mustCall(t, s, "upload/finish", key, ref, 404)
			}
			if files, err := os.ReadDir(s.uploadDir); len(files) != 0 || (err != nil && !os.IsNotExist(err)) {
				t.Fatalf("leftover files: %v, %v", files, err)
			}
		})
	}
}

func TestUploadChunksExpireAndStop(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	defer s.stopTransfers("")
	start := func(id string, status int) {
		t.Helper()
		mustCall(t, s, "upload/start", key, map[string]any{"id": id, "name": id + ".bin", "size": 1}, status)
	}
	start(testChunkID, 200)
	start(strings.Repeat("a", 32), 200)
	start(strings.Repeat("b", 32), 429)
	// Advance the idle transfer's timestamp without sleeping for three minutes.
	table := &s.transfers
	k := uploadKey{key, testChunkID}
	table.mu.Lock()
	x := table.active[k]
	x.updated = time.Now().Add(-uploadIdle)
	x.timer.Reset(0)
	table.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		table.mu.Lock()
		expired := table.active[k] == nil
		table.mu.Unlock()
		if expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle upload was not discarded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start(strings.Repeat("b", 32), 200)
	s.stopTransfers("")
	if files, err := os.ReadDir(s.uploadDir); err != nil || len(files) != 0 {
		t.Fatalf("shutdown left files: %v %v", files, err)
	}
}
