package orbitops

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFrameAncestors(t *testing.T) {
	s := fixture(t)
	for _, tc := range []struct{ origin, want string }{
		{"", "'none'"}, {"http://office.example.com:8443", "'self'"},
	} {
		s.publicOrigins, _ = parsePublicOrigins(nil, tc.origin)
		req := httptest.NewRequest("GET", "http://localhost:17650/", nil)
		req.Header.Set("X-Forwarded-Host", "other.test")
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		policy := w.Header().Get("Content-Security-Policy")
		if w.Code != 200 || !strings.Contains(policy, "frame-ancestors "+tc.want+";") || !strings.Contains(policy, "object-src 'none'") {
			t.Fatal(w.Code, policy)
		}
	}
}

func TestCommandWarnings(t *testing.T) {
	for _, line := range []string{
		"df -h | head -n 5", "uptime && free -m", "docker ps --format '{{.Names}}'",
		"systemctl restart nginx", "sudo systemctl stop demo", "printf '%s' 'rm -rf /tmp/test'",
		"ps aux | grep -i 'rm'", "cd /tmp && pwd", "echo $(date)", "ls 2>/dev/null", "echo normal 2>&1",
		"echo 'hello'\necho 'world'", "find /var/log -name '*.log'", "docker logs --tail 50 app",
	} {
		if w := commandWarnings(line); len(w) > 0 {
			t.Errorf("ordinary %q: %v", line, w)
		}
	}
	for _, line := range []string{
		"docker 'rm' demo", "find ./demo \"-delete\"", "timeout 10 /bin/rm ./demo",
		"rm -rf ./sample", "sudo /bin/rm -fr ./sample", "env rm --recursive ./example",
		"true && (rm -f ./tmp)", "echo $(rm ./old)", "echo hello\nrm -r ./sample",
		"echo hi | xargs rm", "set -e; r'm' -r ./sample", "find ./old -delete",
		"sh -c 'rm -f ./sample'", "bash ./cleanup.sh", "mkfs.ext4 /dev/example", "dd if=/dev/zero of=./sample",
		"docker system prune -f", "docker volume rm test", "docker compose down --volumes",
		"kubectl delete pod sample", "shutdown -h now", "systemctl reboot",
		"echo test > ./sample", "sed -i 's/a/b/' ./sample", "cmd=rm; $cmd ./tmp", "echo 'unterminated",
	} {
		if w := commandWarnings(line); len(w) == 0 {
			t.Errorf("missing risk %q", line)
		}
	}
}

func sendCommand(t *testing.T, s *server, key, line string) response {
	t.Helper()
	var out response
	if e := json.Unmarshal(mustCall(t, s, "command", key, map[string]string{"command": line}, 200), &out); e != nil {
		t.Fatal(e)
	}
	return out
}

func TestManualWorkflow(t *testing.T) {
	s := fixture(t)
	key, other := signIn(t, s), signIn(t, s)
	// A configured model must not handle either command or its output.
	s.config = modelConfig{Enabled: true, Analyze: true}
	var runs []string
	s.run = func(_ context.Context, c command) result {
		if !c.Manual || !c.Write || c.Display != c.argv[len(c.argv)-1] {
			t.Fatalf("unexpected command %+v", c)
		}
		runs = append(runs, c.Display)
		return result{command: c, OK: true, Output: "local-output-only"}
	}
	for _, line := range []string{"", "  \n", "df\x00", strings.Repeat("a", 6001)} {
		mustCall(t, s, "command", key, map[string]string{"command": line}, 400)
	}
	mustCall(t, s, "command", key, map[string]any{"command": "rm file", "sensitive": false}, 400)
	const ordinary = "printf 'x' | head\n"
	got := sendCommand(t, s, key, ordinary)
	if got.ID != "" || len(got.Results) != 1 || got.Note != "" || len(runs) != 1 || runs[0] != ordinary {
		t.Fatal(got, runs)
	}
	const sensitive = "true && rm -rf -- ./demo"
	check := sendCommand(t, s, key, sensitive)
	if check.ID == "" || check.Plan == nil || !check.Plan.Sensitive || len(check.Results) != 0 || check.Plan.Steps[0].Display != sensitive {
		t.Fatal(check)
	}
	consent := map[string]any{"id": check.ID, "approve": true}
	mustCall(t, s, "confirm", key, consent, 400)
	consent["phrase"] = "yes"
	mustCall(t, s, "confirm", key, consent, 400)
	consent["phrase"] = "确认执行"
	mustCall(t, s, "confirm", other, consent, 409)
	if len(runs) != 1 {
		t.Fatalf("premature execution: %v", runs)
	}
	mustCall(t, s, "confirm", key, consent, 200)
	mustCall(t, s, "confirm", key, consent, 409)
	if len(runs) != 2 || runs[1] != sensitive {
		t.Fatal(runs)
	}
	cancel := sendCommand(t, s, key, "docker system prune -f")
	mustCall(t, s, "confirm", key, map[string]any{"id": cancel.ID, "approve": false}, 200)
	consent["id"] = cancel.ID
	mustCall(t, s, "confirm", key, consent, 409)
	expired := sendCommand(t, s, key, "reboot")
	p := s.pending[expired.ID]
	p.Until = time.Now().Add(-time.Second)
	s.pending[expired.ID] = p
	consent["id"] = expired.ID
	mustCall(t, s, "confirm", key, consent, 409)
	audit := string(mustCall(t, s, "audit", key, nil, 200))
	for _, want := range []string{"手动命令", "开始", "成功", "已取消", "待确认", "已确认", "rm -rf -- ./demo"} {
		if !strings.Contains(audit, want) {
			t.Errorf("missing %q in %s", want, audit)
		}
	}
	if strings.Contains(audit, "local-output-only") {
		t.Fatal(audit)
	}
	s.dir = filepath.Join(s.dir, "missing")
	mustCall(t, s, "command", key, map[string]string{"command": sensitive}, 500)
	if got := sendCommand(t, s, key, "uptime"); !strings.Contains(got.Text, "审计写入失败") || len(runs) != 2 {
		t.Fatal(got, runs)
	}
}

func TestSensitiveTask(t *testing.T) {
	s := fixture(t)
	s.tasks["cleanup"] = task{"清理临时目录", []string{"/bin/rm", "-r", "./sample"}}
	key := signIn(t, s)
	out := ask(t, s, key, "执行任务 cleanup")
	if out.Plan == nil || !out.Plan.Sensitive || out.ID == "" {
		t.Fatal("sensitive fixed task requires approval")
	}
	mustCall(t, s, "confirm", key, map[string]any{"id": out.ID, "approve": true}, 400)
	mustCall(t, s, "confirm", key, map[string]any{"id": out.ID, "approve": false}, 200)
}
