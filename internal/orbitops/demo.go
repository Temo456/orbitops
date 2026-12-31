package orbitops

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
)

var demoMu sync.Mutex
var demoStates = map[string]string{"redis": "running", "web": "running", "postgres": "running", "worker": "exited"}
var demoServices = map[string]string{}
var demoRules = []string{"22/tcp", "443/tcp"}

func simulate(_ context.Context, c command) result {
	demoMu.Lock()
	defer demoMu.Unlock()
	a := c.argv
	last := a[len(a)-1]
	r := result{command: c, OK: true, MS: 18, Output: "模拟执行完成"}
	if c.Manual {
		r.Output = "模拟模式，未在主机执行此命令。"
		return r
	}
	switch a[0] {
	case "uptime":
		r.Output = "14:25:00 up 7 days, 14:52,  1 user,  load average: 0.24, 0.31, 0.20"
	case "free":
		r.Output = "               total    used    free    available\nMem:            16Gi     6Gi     6Gi         10Gi\nSwap:          2.0Gi      0B   2.0Gi"
	case "df":
		r.Output = "Filesystem     Size  Used  Avail  Use%  Mounted on\n/dev/vda1      128G   52G    76G   41%  /"
	case "ss":
		r.Output = "Netid  State   Local Address:Port    Process\ntcp    LISTEN        0.0.0.0:22      sshd\ntcp    LISTEN        0.0.0.0:443     nginx\ntcp    LISTEN      127.0.0.1:6379    redis-server"
		if len(a) > 2 {
			lines := strings.Split(r.Output, "\n")
			r.Output = lines[0]
			for _, line := range lines[1:] {
				if strings.Contains(line, last+" ") {
					r.Output += "\n" + line
				}
			}
		}
	case "ps":
		r.Output = "PID   USER     %CPU  %MEM  COMMAND\n218   root      2.4   1.2  dockerd\n469   www-data  1.5   0.2  nginx"
	case "docker":
		switch a[1] {
		case "info":
			count := 0
			for _, st := range demoStates {
				if st == "running" {
					count++
				}
			}
			r.Output = fmt.Sprintf("Docker 27.5 · 共 4 个容器，运行中 %d 个，已暂停 0 个，已停止 %d 个。", count, 4-count)
		case "ps":
			r.Output = "NAMES       IMAGE               STATUS       PORTS"
			for _, v := range [][3]string{{"web", "nginx:alpine", "0.0.0.0:443->443/tcp"}, {"postgres", "postgres:16", "5432/tcp"}, {"redis", "redis:7", "127.0.0.1:6379->6379/tcp"}, {"worker", "worker:v1", ""}} {
				r.Output += fmt.Sprintf("\n%-12s%-20s%-13s%s", v[0], v[1], demoStates[v[0]], v[2])
			}
		case "stats":
			r.Output = "NAME       CPU %    MEM USAGE\nweb        0.1%     52MiB\nredis      0.3%     124MiB\npostgres   1.2%     832MiB"
		default:
			if _, ok := demoStates[last]; !ok {
				r.OK = false
				r.Output = "示例中没有这个容器，可尝试 web、postgres、redis 或 worker。"
				return r
			}
			switch a[1] {
			case "logs":
				r.Output = last + " | Service ready"
			case "inspect":
				r.Output = last + "  " + demoStates[last]
			case "stop":
				demoStates[last] = "exited"
			default:
				demoStates[last] = "running"
			}
		}
	case "systemctl":
		switch a[1] {
		case "show":
			status := demoServices[last]
			if status == "" {
				status = "active"
			}
			r.Output = "Id=" + last + "\nLoadState=loaded\nActiveState=" + status
		case "list-units":
			if last == "--failed" {
				r.Output = "0 loaded units listed."
			} else {
				r.Output = "UNIT              LOAD    ACTIVE\nnginx.service     loaded  active\ndocker.service    loaded  active\nssh.service       loaded  active"
			}
		default:
			if a[2] == "stop" {
				demoServices[last] = "inactive"
			} else {
				demoServices[last] = "active"
			}
		}
	case "journalctl":
		r.Output = "demo-linux systemd[1]: Started " + last
	case "ufw":
		switch a[1] {
		case "status":
			r.Output = "Status: active\nTo           Action    From"
			for _, p := range demoRules {
				r.Output += fmt.Sprintf("\n%-13sALLOW     Anywhere", p)
			}
		case "delete":
			demoRules = slices.DeleteFunc(demoRules, func(p string) bool { return p == last })
		case "allow":
			if !slices.Contains(demoRules, last) {
				demoRules = append(demoRules, last)
			}
		}
	}
	return r
}
