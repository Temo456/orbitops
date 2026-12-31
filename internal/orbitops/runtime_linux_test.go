package orbitops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This test uses only standard read-only Linux tools and its own temporary files.
func TestLinuxRuntime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	s, e := newServer(dir, false)
	if e != nil {
		t.Fatal(e)
	}
	h := hostInfo(false)
	if h.Memory == 0 || h.Disk == 0 {
		t.Fatalf("missing resource information: %+v", h)
	}
	t.Logf("host %s (%s), %d cores, memory %d, disk %d", h.Name, h.Arch, h.Cores, h.Memory, h.Disk)
	path := filepath.Join(dir, "sample")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 24000), 0600); err != nil {
		t.Fatal(err)
	}
	cat := binary("cat")
	if cat == "" {
		t.Fatal("cat is missing")
	}
	s.tasks["sample"] = task{"read the test fixture", []string{cat, path}}
	key := signIn(t, s)
	outcome := sendCommand(t, s, key, "printf 'one\\ntwo\\n' | head -n 1 && pwd")
	if len(outcome.Results) != 1 || !outcome.Results[0].OK || outcome.Results[0].Output != "one\n/" {
		t.Fatalf("manual pipeline failed: %+v", outcome)
	}
	failed := sendCommand(t, s, key, "exit 7")
	if len(failed.Results) != 1 || failed.Results[0].OK || !strings.Contains(failed.Results[0].Output, "exit status 7") {
		t.Fatalf("manual failure not reported: %+v", failed)
	}
	// Check a real confirmation using only a new file in the test directory.
	target := filepath.Join(dir, "confirmed.txt")
	write := sendCommand(t, s, key, "printf verified > '"+strings.ReplaceAll(target, "'", "'\\''")+"'")
	if _, err := os.Stat(target); !os.IsNotExist(err) || write.ID == "" {
		t.Fatal("redirection executed before confirmation")
	}
	mustCall(t, s, "confirm", key, map[string]any{"id": write.ID, "approve": true, "phrase": "确认执行"}, 200)
	if data, err := os.ReadFile(target); err != nil || string(data) != "verified" {
		t.Fatalf("confirmed write failed: %v", err)
	}
	p := ask(t, s, key, "执行任务 sample")
	if p.ID == "" || len(p.Results) != 0 {
		t.Fatal("missing confirmation")
	}
	var out response
	raw := mustCall(t, s, "confirm", key, map[string]any{"id": p.ID, "approve": true}, 200)
	if e = json.Unmarshal(raw, &out); e != nil || len(out.Results) != 1 || !out.Results[0].OK || !strings.HasSuffix(out.Results[0].Output, "已截断") {
		t.Fatalf("output cap failed: %v", e)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := newServer(dir, false); err == nil {
		t.Fatal("unsafe directory accepted")
	}
}

func TestLinuxBinary(t *testing.T) {
	path := os.Getenv("ORBITOPS_TEST_BINARY")
	if path == "" {
		t.Skip("set ORBITOPS_TEST_BINARY to a newly built Linux binary to exercise HTTP startup")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "server")
	addr, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	host := addr.Addr().String()
	addr.Close()
	cmd := exec.CommandContext(ctx, path, "-data", dir, "-addr", host)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() }()
	client := &http.Client{Timeout: 2 * time.Second}
	var key string
	post := func(path string, body any) []byte {
		data, _ := json.Marshal(body)
		req, e := http.NewRequestWithContext(ctx, "POST", "http://"+host+"/api/"+path, bytes.NewReader(data))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %s", path, b)
		}
		return b
	}
	for {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		if r, e := client.Get("http://" + host + "/"); e == nil {
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if !bytes.Contains(b, []byte("OrbitOps")) {
				t.Fatal("UI could not be served")
			}
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	token, e := os.ReadFile(filepath.Join(dir, "token"))
	if e != nil {
		t.Fatal(e)
	}
	var login struct{ Session string }
	if e := json.Unmarshal(post("login", map[string]string{"token": strings.TrimSpace(string(token))}), &login); e != nil {
		t.Fatal(e)
	}
	key = login.Session
	if key == "" {
		t.Fatal("no session")
	}
	state := post("state", nil)
	t.Log(string(state))
	var out response
	if e := json.Unmarshal(post("chat", chatInput{Message: "查看内存和磁盘"}), &out); e != nil {
		t.Fatal(e)
	}
	if len(out.Results) == 0 {
		t.Fatal("missing results")
	}
	for _, r := range out.Results {
		t.Log(fmt.Sprintf("%s -> %s", r.Title, r.Output))
		if !r.OK {
			t.Error("query failed")
		}
	}
	if len(out.Results) != 3 {
		t.Error("incomplete system overview")
	}
	if binary("ss") != "" {
		_, port, _ := net.SplitHostPort(host)
		out = response{}
		if e := json.Unmarshal(post("chat", chatInput{Message: "检查端口 " + port + " 的监听情况"}), &out); e != nil {
			t.Fatal(e)
		}
		if len(out.Results) != 1 || !out.Results[0].OK || !strings.Contains(out.Results[0].Output, ":"+port) {
			t.Fatalf("port check: %+v", out)
		}
		t.Log(out.Results[0].Output)
	}
}
