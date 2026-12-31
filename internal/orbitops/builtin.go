package orbitops

import (
	"regexp"
	"strconv"
	"strings"
)

var portRequest = regexp.MustCompile("^(?:请|帮我|请帮我)?(开放|放行|打开|开启|关闭|撤销放行)(?:防火墙)?(tcp|udp)?(?:端口)?([0-9]{1,6})/?(tcp|udp)?(?:端口)?$")
var portNumber = regexp.MustCompile("[0-9]+")
var namedRequest = regexp.MustCompile("^(?:请|帮我|请帮我)?(启动|开启|停止|关闭|重启|重载|查看|查询|检查|启用开机启动|禁用开机启动) *(?:(docker容器|容器|服务) *)?([A-Za-z0-9][a-zA-Z0-9_.@:-]*) *(容器|服务)? *(的)?(运行状态|状态|日志)?$")

func reply(text string) decision        { return decision{Message: text} }
func choose(op, target string) decision { return decision{Actions: []action{{Op: op, Target: target}}} }
func (s *server) builtin(query string) decision {
	q := strings.TrimSpace(strings.TrimRight(query, "。！?？"))
	if name, ok := strings.CutPrefix(q, "执行任务 "); ok {
		return choose("task.run", strings.TrimSpace(name))
	}
	flat := strings.ToLower(strings.ReplaceAll(q, " ", ""))
	if m := portRequest.FindStringSubmatch(flat); m != nil {
		port, _ := strconv.Atoi(m[3])
		protocol := m[2] + m[4]
		op := "firewall.open"
		if m[1] == "关闭" || m[1] == "撤销放行" {
			op = "firewall.close"
		}
		return decision{Actions: []action{{Op: op, Port: port, Protocol: protocol}}}
	}
	if strings.Contains(flat, "配置端口") || strings.Contains(flat, "修改端口") {
		return reply("要检查监听情况，还是增删防火墙放行规则？可以输入「检查 8080 端口」「放行 8080/tcp 端口」或「撤销放行 8080/tcp 端口」。修改应用端口和 Docker 映射需要单独登记任务。")
	}
	if m := namedRequest.FindStringSubmatch(q); m != nil {
		verb := map[string]string{"查看": "status", "查询": "status", "检查": "status", "启动": "start", "开启": "start", "停止": "stop", "关闭": "stop", "重启": "restart", "重载": "reload", "启用开机启动": "enable", "禁用开机启动": "disable"}[m[1]]
		target := m[3]
		kind := "service."
		if strings.Contains(m[2]+m[4], "容器") {
			kind = "docker."
		}
		if kind == "service." && strings.EqualFold(target, "docker") {
			target = "docker"
		}
		if verb == "status" {
			if m[6] == "日志" {
				verb = "logs"
			}
			if strings.EqualFold(target, "docker") && m[4] == "" && m[2] == "" && verb == "status" {
				return choose("docker.list", "")
			}
			if strings.EqualFold(target, "cpu") && m[4] == "" && m[2] == "" && verb == "status" {
				return choose("host.overview", "")
			}
		} else if m[6] != "" {
			return reply("请明确要查询状态还是修改运行状态。")
		}
		return choose(kind+verb, target)
	}
	has := func(words ...string) bool {
		for _, v := range words {
			if strings.Contains(flat, v) {
				return true
			}
		}
		return false
	}
	switch {
	case has("防火墙", "ufw", "firewalld"):
		return choose("firewall.status", "")
	case has("端口", "监听"):
		if nums := portNumber.FindAllString(flat, -1); len(nums) == 1 {
			n, e := strconv.Atoi(nums[0])
			if e != nil || n < 1 || n > 65535 {
				return reply("请填写 1–65535 之间的端口号。")
			}
			return decision{Actions: []action{{Op: "ports.list", Port: n}}}
		}
		return choose("ports.list", "")
	case has("容器", "docker"):
		if has("资源", "占用", "stats") {
			return choose("docker.stats", "")
		}
		return choose("docker.list", "")
	case has("失败", "异常服务", "异常的服务", "故障"):
		return choose("service.failed", "")
	case has("服务", "systemd"):
		return choose("service.list", "")
	case has("进程"):
		return choose("host.processes", "")
	case has("内存", "负载", "磁盘", "cpu", "资源", "概况", "体检", "巡检", "系统状态"):
		return choose("host.overview", "")
	}
	return reply("要直接运行 Linux 命令，请点击输入框下方的「命令」，或输入 /cmd df -h。内置指令支持「查看 Docker 状态」「查看监听端口」「重启 nginx」「查看容器 web 日志」「放行 8080/tcp 端口」等。")
}
