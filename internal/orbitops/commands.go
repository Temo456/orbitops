package orbitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type action struct {
	Op       string `json:"op"`
	Target   string `json:"target,omitempty"`
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}
type task struct {
	Title string   `json:"title"`
	Argv  []string `json:"argv"`
}

func (s *server) taskTitles() map[string]string {
	m := map[string]string{}
	for id, t := range s.tasks {
		m[id] = t.Title
	}
	return m
}

type command struct {
	Title   string `json:"title"`
	Display string `json:"command"`
	Write   bool   `json:"write"`
	Manual  bool   `json:"manual,omitempty"`
	argv    []string
}
type result struct {
	command
	OK     bool   `json:"ok"`
	Output string `json:"output"`
	MS     int64  `json:"ms"`
}
type plan struct {
	Steps     []command `json:"steps"`
	Warnings  []string  `json:"warnings,omitempty"`
	Sensitive bool      `json:"sensitive,omitempty"`
}

func (p *plan) add(title string, write bool, args ...string) {
	var escaped []string
	for _, a := range args {
		if a == "" || strings.ContainsFunc(a, func(r rune) bool {
			return !strings.ContainsRune("_./:@=+-", r) && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			a = strconv.Quote(a)
		}
		escaped = append(escaped, a)
	}
	p.Steps = append(p.Steps, command{Title: title, Display: strings.Join(escaped, " "), Write: write, argv: args})
}
func (p *plan) warn(w string) {
	for _, m := range p.Warnings {
		if w == m {
			return
		}
	}
	p.Warnings = append(p.Warnings, w)
}

func (p plan) changesHost() bool {
	for _, c := range p.Steps {
		if c.Write {
			return true
		}
	}
	return false
}

var safeName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$")
var unitName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.@:-]{0,159}$")

const fixedPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func binary(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	for _, dir := range strings.Split(fixedPath, ":") {
		path := filepath.Join(dir, name)
		if st, e := os.Stat(path); e == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 {
			return path
		}
	}
	return ""
}
func firewallTool(demo bool) string {
	if demo {
		return "ufw"
	}
	if binary("firewall-cmd") != "" {
		if _, e := os.Stat("/run/firewalld"); e == nil || binary("ufw") == "" {
			return "firewalld"
		}
	}
	if binary("ufw") != "" {
		return "ufw"
	}
	return ""
}

func (s *server) build(actions []action) (plan, error) {
	var p plan
	if len(actions) == 0 || len(actions) > 5 {
		return p, errors.New("请将一次请求控制在 1 到 5 个操作")
	}
	for _, a := range actions {
		domain, verb, _ := strings.Cut(a.Op, ".")
		needsName := domain == "task" || domain == "docker" && verb != "list" && verb != "stats" || domain == "service" && verb != "list" && verb != "failed"
		needsPort := domain == "firewall" && verb != "status" || a.Op == "ports.list"
		if !needsName && a.Target != "" || !needsPort && (a.Port != 0 || a.Protocol != "") {
			return plan{}, fmt.Errorf("操作 %s 包含不支持的参数，请明确操作目标", a.Op)
		}
		switch a.Op {
		case "host.overview":
			p.add("负载和运行时长", false, "uptime")
			p.add("内存使用", false, "free", "-h")
			p.add("磁盘使用", false, "df", "-h", "-x", "tmpfs", "-x", "devtmpfs")
		case "host.processes":
			p.add("进程资源占用", false, "ps", "-eo", "pid,user,pcpu,pmem,comm", "--sort=-pcpu")
		case "ports.list":
			if a.Port < 0 || a.Port > 65535 || a.Protocol != "" {
				return plan{}, errors.New("端口检查支持 1–65535 之间的端口号")
			}
			args := []string{"ss", "-lntup"}
			if a.Port != 0 {
				args = append(args, "sport", "=", ":"+strconv.Itoa(a.Port))
			}
			p.add("监听端口", false, args...)
		case "docker.list":
			p.add("Docker 引擎", false, "docker", "info", "--format", "Docker {{.ServerVersion}} · 共 {{.Containers}} 个容器，运行中 {{.ContainersRunning}} 个，已暂停 {{.ContainersPaused}} 个，已停止 {{.ContainersStopped}} 个。")
			p.add("Docker 容器", false, "docker", "ps", "-a", "--format", "table {{.Names}}\t{{.Image}}\t{{.Status}}\t{{.Ports}}")
		case "docker.stats":
			p.add("容器资源占用", false, "docker", "stats", "--no-stream")
		case "docker.logs", "docker.status", "docker.start", "docker.stop", "docker.restart":
			if !safeName.MatchString(a.Target) {
				return plan{}, errors.New("请提供一个有效的容器名称或 ID")
			}
			if verb == "logs" {
				p.add("容器日志 · "+a.Target, false, "docker", "logs", "--tail", "80", a.Target)
				continue
			}
			if verb != "status" {
				p.warn("将改变容器运行状态，可能中断业务。")
				p.add(verbs[verb]+"容器 · "+a.Target, true, "docker", verb, a.Target)
			}
			p.add("容器状态 · "+a.Target, false, "docker", "inspect", "--type", "container", "--format", "{{.Name}}  {{.State.Status}}  restarts={{.RestartCount}}", a.Target)
		case "service.list", "service.failed":
			args := []string{"systemctl", "list-units", "--type=service", "--no-pager", "--plain", "--all"}
			if verb == "failed" {
				args = append(args, "--failed")
			}
			p.add(map[bool]string{true: "异常服务", false: "系统服务"}[verb == "failed"], false, args...)
		case "service.logs", "service.status", "service.start", "service.stop", "service.restart", "service.reload", "service.enable", "service.disable":
			unit := strings.TrimSuffix(a.Target, ".service")
			if !unitName.MatchString(unit) {
				return plan{}, errors.New("请提供一个有效的 systemd 服务名")
			}
			unit += ".service"
			if verb == "logs" {
				p.add("服务日志 · "+unit, false, "journalctl", "--no-pager", "-n", "80", "-u", unit)
				continue
			}
			if verb != "status" {
				if unit == "orbitops.service" {
					return plan{}, errors.New("请通过主机终端管理 OrbitOps 自身，避免中断控制台")
				}
				p.warn("将修改系统服务，可能影响业务或远程连接。请核对目标和当前主机。")
				p.add(verbs[verb]+" · "+unit, true, "systemctl", "--no-ask-password", verb, unit)
			}
			p.add("服务状态 · "+unit, false, "systemctl", "show", "--no-pager", "-p", "Id,LoadState,ActiveState,SubState,UnitFileState,MainPID", unit)
		case "firewall.status", "firewall.open", "firewall.close":
			fw := firewallTool(s.demo)
			if fw == "" {
				return plan{}, errors.New("没有检测到 ufw 或 firewalld，请确认主机使用的防火墙")
			}
			if verb != "status" {
				if a.Protocol == "" {
					a.Protocol = "tcp"
				}
				if a.Port < 1 || a.Port > 65535 || a.Protocol != "tcp" && a.Protocol != "udp" {
					return plan{}, errors.New("仅允许 1–65535 之间的端口和 tcp、udp 协议")
				}
				port := strconv.Itoa(a.Port) + "/" + a.Protocol
				if verb == "close" && a.Port == 22 && a.Protocol == "tcp" {
					return plan{}, errors.New("已保护 SSH 的 22/tcp 端口，请通过主机控制台手动处理")
				}
				if verb == "open" {
					p.warn("将添加入站放行规则。请核对来源范围，新规则可能让服务对外可达。")
				} else {
					p.warn("将移除对应的放行规则，可能中断远程连接。其他规则仍可能允许流量。")
				}
				p.warn("此操作只修改防火墙规则，应用监听地址和 Docker 映射保持不变。")
				if fw == "ufw" {
					p.warn("UFW 未启用时，新增规则会保留，当前流量不受影响。")
					args := []string{"ufw"}
					if verb == "close" {
						args = append(args, "delete")
					}
					args = append(args, "allow", port)
					p.add(verbs[verb]+" · "+port, true, args...)
				} else {
					opt := map[bool]string{true: "--add-port=", false: "--remove-port="}[verb == "open"] + port
					p.add(verbs[verb]+" · 默认区域（运行时）", true, "firewall-cmd", opt)
					p.add(verbs[verb]+" · 默认区域（永久）", true, "firewall-cmd", "--permanent", opt)
				}
			}
			if fw == "ufw" {
				p.add("防火墙规则", false, "ufw", "status", "verbose")
			} else {
				p.add("默认区域规则", false, "firewall-cmd", "--list-all")
			}
		case "task.run":
			t, ok := s.tasks[a.Target]
			if !ok {
				return plan{}, errors.New("此自定义操作尚未在服务器上登记")
			}
			p.warn("将用当前进程权限执行服务器上登记的自定义操作。请确认脚本内容和影响。")
			if warning := callWarning(t.Argv); warning != "" {
				p.Sensitive = true
				p.warn(warning)
			}
			p.add(t.Title, true, t.Argv...)
		default:
			return plan{}, fmt.Errorf("不支持操作 %q，请使用已登记的运维功能", a.Op)
		}
	}
	return p, nil
}

var verbs = map[string]string{"start": "启动", "stop": "停止", "restart": "重启", "reload": "重载", "enable": "启用开机启动", "disable": "禁用开机启动", "open": "放行端口", "close": "撤销放行"}

type limitedBuffer struct {
	data      bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	n := len(data)
	if remaining := 12288 - b.data.Len(); n > remaining {
		data = data[:remaining]
		b.truncated = true
	}
	_, _ = b.data.Write(data)
	return n, nil
}

func runCommand(ctx context.Context, c command) result {
	start := time.Now()
	res := result{command: c}
	path := binary(c.argv[0])
	if path == "" {
		res.Output = "找不到 " + c.argv[0] + "，请检查依赖是否已安装。"
		return res
	}
	timeout := 12 * time.Second
	if c.Write {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, c.argv[1:]...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + fixedPath, "LANG=C.UTF-8", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER=cat", "DOCKER_HOST=unix:///var/run/docker.sock"}
	if home, e := os.UserHomeDir(); e == nil {
		cmd.Env = append(cmd.Env, "HOME="+home)
	}
	isolate(cmd)
	cmd.WaitDelay = time.Second
	buf := &limitedBuffer{}
	cmd.Stdout, cmd.Stderr = buf, buf
	err := cmd.Run()
	res.MS = time.Since(start).Milliseconds()
	res.OK = err == nil
	out := strings.TrimSpace(strings.ToValidUTF8(buf.data.String(), "�"))
	if buf.truncated {
		out += "\n… 输出超过 12 KiB，已截断"
	}
	if ctx.Err() != nil {
		out += "\n任务超时或被取消，请重新查询实际状态。"
		res.OK = false
	} else if err != nil {
		out += "\n" + err.Error()
		if strings.Contains(strings.ToLower(out), "denied") || strings.Contains(out, "authentication") {
			out += "\n请核对 OrbitOps 运行账户的权限。"
		}
	}
	if out == "" {
		out = "命令已完成，无输出。"
	}
	res.Output = strings.TrimSpace(out)
	return res
}
