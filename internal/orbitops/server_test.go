package orbitops

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) *server {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	s, err := newServer(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func call(s *server, path, session string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "http://localhost:17650/api/"+path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+session)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}
func mustCall(t *testing.T, s *server, path, key string, in any, status int) []byte {
	t.Helper()
	r := call(s, path, key, in)
	if r.Code != status {
		t.Fatalf("%s: got %d, want %d: %s", path, r.Code, status, r.Body.String())
	}
	return r.Body.Bytes()
}
func signIn(t *testing.T, s *server) string {
	t.Helper()
	var out struct{ Session string }
	if json.Unmarshal(mustCall(t, s, "login", "", map[string]string{"token": s.token}, 200), &out) != nil || out.Session == "" {
		t.Fatal("no session")
	}
	return out.Session
}
func ask(t *testing.T, s *server, key, q string) response {
	t.Helper()
	var out response
	if e := json.Unmarshal(mustCall(t, s, "chat", key, chatInput{Message: q}, 200), &out); e != nil {
		t.Fatal(e)
	}
	return out
}
func TestAccess(t *testing.T) {
	s := fixture(t)
	for _, path := range []string{"state", "chat", "command", "audit", "confirm", "model/save", "model/test"} {
		mustCall(t, s, path, "", nil, 401)
	}
	mustCall(t, s, "login", "", map[string]string{"token": "wrong"}, 401)
	key := signIn(t, s)
	mustCall(t, s, "state", key, nil, 200)
	for _, addr := range []string{"http://localhost:17650/api/state", "http://other.test/api/state"} {
		r := httptest.NewRequest("POST", addr, strings.NewReader("{}"))
		r.Header.Set("Origin", "https://wrong.test")
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	mustCall(t, s, "logout", key, nil, 200)
	mustCall(t, s, "state", key, nil, 401)
}

func TestListenAddress(t *testing.T) {
	for _, tc := range []struct {
		addr, network string
		remote        bool
	}{
		{"127.0.0.1:17650", "tcp4", false},
		{"[::1]:17650", "tcp6", false},
		{"0.0.0.0:17650", "tcp4", true},
		{"192.0.2.25:17651", "tcp4", true},
		{"[::]:17650", "tcp6", true},
		{"[fd00::30]:443", "tcp6", true},
	} {
		network, remote, err := listenAddress(tc.addr)
		if err != nil || network != tc.network || remote != tc.remote {
			t.Errorf("%s: %q %v %v", tc.addr, network, remote, err)
		}
	}
	for _, addr := range []string{"localhost", "127.0.0.1:65536", "0.0.0.0:-1", ":17650", "http://192.0.2.20:17650"} {
		if _, _, err := listenAddress(addr); err == nil {
			t.Errorf("accepted invalid address %q", addr)
		}
	}
	urls := consoleURLs(&net.TCPAddr{IP: net.ParseIP("192.0.2.25"), Port: 17651}, "https")
	if len(urls) != 1 || urls[0] != "https://192.0.2.25:17651/" {
		t.Fatal(urls)
	}
}

func TestRemoteConsole(t *testing.T) {
	s := fixture(t)
	// Exercise the LAN Host and Origin over a real socket confined to loopback.
	const host = "192.0.2.20:17650"
	const origin = "http://" + host
	request := func(srv *httptest.Server, path, origin, key string, body any, status int) []byte {
		t.Helper()
		method := "POST"
		if path == "/" {
			method = "GET"
		}
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		if _, err := b.ReadFrom(resp.Body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("%s: %d, want %d: %s", path, resp.StatusCode, status, b.String())
		}
		return b.Bytes()
	}
	local := httptest.NewServer(s.handler())
	request(local, "/", "", "", nil, 403)
	local.Close()
	s.remote = true
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	if !bytes.Contains(request(srv, "/", "", "", nil, 200), []byte("OrbitOps")) {
		t.Fatal("missing console")
	}
	request(srv, "/api/state", origin, "", nil, 401)
	var login struct{ Session string }
	if err := json.Unmarshal(request(srv, "/api/login", origin, "", map[string]string{"token": s.token}, 200), &login); err != nil {
		t.Fatal(err)
	}
	request(srv, "/api/state", origin, login.Session, nil, 200)
	request(srv, "/api/state", "http://other.test", login.Session, nil, 403)
	var plan response
	if err := json.Unmarshal(request(srv, "/api/chat", origin, login.Session, chatInput{Message: "重启 nginx"}, 200), &plan); err != nil || plan.ID == "" || len(plan.Results) != 0 {
		t.Fatal("remote plan should wait for confirmation")
	}
	request(srv, "/api/confirm", origin, login.Session, map[string]any{"id": plan.ID, "approve": false}, 200)
}
func TestPublicOrigins(t *testing.T) {
	const lan = "http://office.example.com:8443"
	const public = "http://portal.example.org:8443"
	for _, tc := range []struct {
		flags []string
		env   string
	}{
		{nil, lan + ", " + public},
		{[]string{lan, public}, "https://ignored.test"},
		{[]string{lan + "/," + public, public}, ""},
	} {
		got, err := parsePublicOrigins(tc.flags, tc.env)
		if err != nil || len(got) != 2 || !got[lan] || !got[public] {
			t.Fatalf("flags=%v env=%q got=%v err=%v", tc.flags, tc.env, got, err)
		}
	}
	empty, err := parsePublicOrigins(nil, "")
	if err != nil || len(empty) != 0 {
		t.Fatal(empty, err)
	}
	got, err := parsePublicOrigins(nil, "https://Ops.Example.org:443/,http://[::1]:80,https://ops.example.org")
	if err != nil || len(got) != 2 || !got["https://ops.example.org"] || !got["http://[::1]"] ||
		!got.hasHost("OPS.EXAMPLE.ORG:443") || !got.hasHost("[::1]") || got.hasHost("ops.example.org:444") {
		t.Fatal(got, err)
	}
	for _, bad := range []string{lan + ",", lan + ",*", lan + ",https://ops.test/path", "https://test:0", "http://test:65536", "http://test:", ",https://test", lan + ";" + public} {
		if origins, err := parsePublicOrigins(nil, bad); err == nil || len(origins) != 0 {
			t.Errorf("accepted invalid list: %q", bad)
		}
	}
}

func TestProxyOriginAndPaths(t *testing.T) {
	for _, raw := range []string{"*", "https://*.example.org", "portal.test", "https://portal.test/ops/", "https://who@portal.test", "ftp://portal.test", "https://portal.test?x=y"} {
		if _, err := parsePublicOrigin(raw); err == nil {
			t.Errorf("invalid origin accepted: %q", raw)
		}
	}
	s := fixture(t)
	u, err := parsePublicOrigin("https://Ops.example.org:443/")
	if err != nil || u.String() != "https://ops.example.org" {
		t.Fatal(u, err)
	}
	s.publicOrigins, err = parsePublicOrigins([]string{"https://ops.example.org:9443", "http://office.example.com:8443,http://portal.example.org:8443"}, "")
	if err != nil {
		t.Fatal(err)
	}
	key := signIn(t, s)
	handler := s.handler()
	const origin = "https://ops.example.org:9443"
	const externalHost = "ops.example.org:9443"
	for _, tc := range []struct {
		host, origin, path string
		status             int
	}{
		{externalHost, origin, "/orbitops-api/state", 200},
		{"127.0.0.1:17650", origin, "/orbitops-api/state", 200},
		{externalHost, origin, "/api/state", 200},
		{"office.example.com:8443", "http://office.example.com:8443", "/orbitops-api/state", 200},
		{"portal.example.org:8443", "http://portal.example.org:8443", "/orbitops-api/state", 200},
		{"127.0.0.1:17650", "http://office.example.com:8443", "/orbitops-api/state", 200},
		{"127.0.0.1:17650", "http://portal.example.org:8443", "/orbitops-api/state", 200},
		{"127.0.0.1:17650", "http://portal.example.org:9444", "/orbitops-api/state", 403},
		{"portal.example.org:8443", "https://portal.example.org:8443", "/orbitops-api/state", 403},
		{"portal.example.org:8443", "http://other.test:8443", "/orbitops-api/state", 403},
		{externalHost, "https://ops.example.org", "/orbitops-api/state", 403},
		{externalHost, "http://ops.example.org:9443", "/orbitops-api/state", 403},
		{"127.0.0.1:17650", "https://other.test", "/orbitops-api/state", 403},
		{"other.test", origin, "/orbitops-api/state", 403},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+tc.path, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("X-Forwarded-Host", "other.test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || !json.Valid(w.Body.Bytes()) {
			t.Errorf("%+v got %d: %s", tc, w.Code, w.Body.String())
		}
	}
	for _, method := range []string{"GET", "POST"} {
		r := httptest.NewRequest(method, origin+"/orbitops-api/health", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"service":"OrbitOps","status":"ok"}` {
			t.Fatal(w.Body.String())
		}
	}
}

func TestParsing(t *testing.T) {
	s := fixture(t)
	for _, pair := range [][2]string{
		{"帮我查看Docker运行状态", "docker.list"}, {"查看 Docker 运行状态", "docker.list"}, {"查看 Docker 服务状态", "service.status"},
		{"查看容器 web 日志", "docker.logs"}, {"查看 nginx 服务状态", "service.status"}, {"重启 nginx", "service.restart"},
		{"启动容器 worker", "docker.start"}, {"帮我停止 redis 服务", "service.stop"}, {"查看系统服务列表", "service.list"},
		{"检查 CPU、内存和磁盘", "host.overview"}, {"放行 8080/tcp 端口", "firewall.open"}, {"撤销放行 8080/tcp 端口", "firewall.close"},
		{"开放端口 5432", "firewall.open"}, {"查看监听端口", "ports.list"},
		{"查看 CPU", "host.overview"}, {"开启 8080 端口", "firewall.open"}, {"重启 Docker", "service.restart"},
	} {
		d := s.builtin(pair[0])
		if len(d.Actions) != 1 || d.Actions[0].Op != pair[1] {
			t.Errorf("%s: %+v", pair[0], d)
			continue
		}
		if _, e := s.build(d.Actions); e != nil {
			t.Error(e)
		}
	}
	for _, q := range []string{"不要重启 nginx", "启动", "帮我关闭 SSH 端口了吗", "重启 nginx; echo hello", "请解释怎么放行80端口"} {
		d := s.builtin(q)
		if len(d.Actions) != 0 {
			p, _ := s.build(d.Actions)
			if len(p.Warnings) > 0 {
				t.Errorf("unsafe interpretation of %q", q)
			}
		}
	}
}
func TestPolicy(t *testing.T) {
	s := fixture(t)
	for _, op := range []action{
		{Op: "shell", Target: "echo test"}, {Op: "service.stop", Target: "--now"}, {Op: "service.restart", Target: "nginx\nother"},
		{Op: "docker.start", Target: "web; hostname"}, {Op: "docker.status", Target: "../name"}, {Op: "task.run", Target: "unknown"},
		{Op: "firewall.open", Port: -1}, {Op: "firewall.open", Port: 65536}, {Op: "firewall.close", Port: 22},
		{Op: "firewall.open", Port: 8888, Protocol: "any"}, {Op: "docker.list", Target: "ignored"},
	} {
		if _, e := s.build([]action{{Op: "docker.list"}, op}); e == nil {
			t.Errorf("accepted %+v", op)
		}
	}
	if _, err := parseDecision(`{"actions":[{"op":"service.start","target":"foo","extra":"--now"}]}`); err == nil {
		t.Fatal("accepted unknown argument")
	}
	s.tasks["report"] = task{"本地报告", []string{filepath.Join(t.TempDir(), "report"), "--daily"}}
	for _, op := range []action{
		{Op: "service.restart", Target: "nginx"}, {Op: "docker.stop", Target: "web"}, {Op: "firewall.open", Port: 80}, {Op: "task.run", Target: "report"},
	} {
		p, err := s.build([]action{op})
		if err != nil || len(p.Warnings) == 0 || !p.Steps[0].Write {
			t.Error("missing confirmation", op)
		}
	}
}
func TestConfirmation(t *testing.T) {
	s := fixture(t)
	key, other := signIn(t, s), signIn(t, s)
	var writes atomic.Int32
	s.run = func(ctx context.Context, c command) result {
		if c.Write {
			writes.Add(1)
		}
		return result{command: c, OK: true, Output: "private-output"}
	}
	ask(t, s, key, "查看 Docker 状态")
	plan := ask(t, s, key, "重启 nginx")
	if plan.ID == "" || writes.Load() != 0 {
		t.Fatal("unexpected changes")
	}
	consent := map[string]any{"id": plan.ID, "approve": true}
	mustCall(t, s, "confirm", other, consent, 409)
	mustCall(t, s, "confirm", key, map[string]any{"id": plan.ID, "approve": true, "command": "echo foo"}, 400)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); call(s, "confirm", key, consent) }()
	}
	wg.Wait()
	if writes.Load() != 1 {
		t.Fatal("repeated changes")
	}
	id := ask(t, s, key, "停止容器 web").ID
	consent["id"] = id
	consent["approve"] = false
	mustCall(t, s, "confirm", key, consent, 200)
	consent["approve"] = true
	mustCall(t, s, "confirm", key, consent, 409)
	id = ask(t, s, key, "开放端口 443").ID
	p := s.pending[id]
	p.Until = time.Now().Add(-time.Minute)
	s.pending[id] = p
	consent["id"] = id
	mustCall(t, s, "confirm", key, consent, 409)
	if writes.Load() != 1 {
		t.Fatal("executed after cancellation or expiry")
	}
	rows := string(mustCall(t, s, "audit", key, nil, 200))
	if !strings.Contains(rows, "已取消") || strings.Contains(rows, "private-output") {
		t.Fatal(rows)
	}
}
func TestExecutionStopsOnFailure(t *testing.T) {
	s := fixture(t)
	p, _ := s.build([]action{{Op: "docker.start", Target: "web"}, {Op: "service.stop", Target: "nginx"}})
	calls := 0
	s.run = func(ctx context.Context, c command) result { calls++; return result{command: c, OK: false} }
	s.execute(context.Background(), p)
	if calls != 1 {
		t.Fatal("unexpected command after error")
	}
	s.dir = filepath.Join(s.dir, "missing")
	s.execute(context.Background(), p)
	if calls != 1 {
		t.Fatal("ran without audit")
	}
}
func TestModelAPI(t *testing.T) {
	s := fixture(t)
	key := signIn(t, s)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Messages []message }
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-secret" || json.NewDecoder(r.Body).Decode(&input) != nil {
			t.Error("invalid model request")
		}
		calls.Add(1)
		answer := `{"actions":[{"op":"docker.list"}]}`
		if strings.Contains(input.Messages[0].Content, "不可信数据") {
			answer = "模型分析"
		}
		if strings.Contains(input.Messages[len(input.Messages)-1].Content, "变更") {
			answer = `{"actions":[{"op":"service.restart","target":"nginx"}]}`
		}
		send(w, 200, map[string]any{"choices": []any{map[string]any{"message": message{"assistant", answer}}}})
	}))
	defer fake.Close()
	cfg := modelConfig{Base: fake.URL, Key: "test-secret", Enabled: true, Model: "local-model"}
	mustCall(t, s, "model/test", key, cfg, 200)
	mustCall(t, s, "model/save", key, cfg, 200)
	if strings.Contains(string(mustCall(t, s, "state", key, nil, 200)), "test-secret") {
		t.Error("secret returned to browser")
	}
	if q := ask(t, s, key, "容器"); q.Note != "" || len(q.Results) == 0 || calls.Load() != 2 {
		t.Fatalf("analysis should be off: %+v", q)
	}
	cfg = cfg.public()
	cfg.Analyze = true
	mustCall(t, s, "model/save", key, cfg, 200)
	if ask(t, s, key, "容器").Note != "模型分析" {
		t.Fatal("missing analysis")
	}
	if p := ask(t, s, key, "变更"); p.ID == "" || len(p.Results) != 0 {
		t.Fatal("model bypassed confirmation")
	}
	cfg.Base += "/different"
	mustCall(t, s, "model/save", key, cfg, 400)
	again, e := newServer(s.dir, true)
	if e != nil || again.config.Key != "test-secret" || again.token != s.token {
		t.Fatal("config did not persist")
	}
}
func TestOutputLimit(t *testing.T) {
	b := &limitedBuffer{}
	n, e := b.Write(bytes.Repeat([]byte{'a'}, 24000))
	if e != nil || n != 24000 || !b.truncated || b.data.Len() != 12288 {
		t.Fatal("bad output limit")
	}

}
