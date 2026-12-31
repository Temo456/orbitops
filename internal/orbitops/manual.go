package orbitops

import (
	"net/http"
	"path"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Only the authenticated operator can submit shell text. No model action,
// decision, model history or client-supplied risk rating enters this path.
func (s *server) manual(w http.ResponseWriter, r *http.Request, key string) {
	var in struct {
		Command string `json:"command"`
	}
	if !parse(w, r, &in) {
		return
	}
	line := in.Command
	if strings.TrimSpace(line) == "" || len(line) > 6000 || strings.ContainsRune(line, 0) {
		fail(w, 400, "请输入有效命令，限 6000 字节")
		return
	}
	// Keep the exact submitted bytes for display, audit and execution.
	args := []string{"/bin/sh", "-c", "--", line}
	if bash := binary("bash"); bash != "" {
		args = []string{bash, "--noprofile", "--norc", "-o", "pipefail", "-c", "--", line}
	}
	c := command{Title: "手动命令", Display: line, Write: true, Manual: true, argv: args}
	p := plan{Steps: []command{c}}
	p.Warnings = commandWarnings(line)
	if len(p.Warnings) > 0 {
		p.Sensitive = true
		s.requestApproval(w, key, p)
		return
	}
	s.runChange(w, p)
}

const (
	deleteRisk    = "可能删除文件或清理数据，操作后可能无法恢复。"
	diskRisk      = "可能改写磁盘、文件系统或分区。"
	overwriteRisk = "可能覆盖文件内容，请核对写入目标。"
	systemRisk    = "可能中断主机、连接或关键进程。"
	indirectRisk  = "包含脚本、动态命令或间接执行，无法预先判断全部影响。"
)

var scriptTool = regexp.MustCompile("^(python([23]([.][0-9]+)?)?|perl|ruby|lua|node|php|[abdkz]?sh|bash|dash|fish|csh|busybox|.*[.](sh|py|pl|rb))$")

// This is an operator mistake guard, not a sandbox. Walk nested commands
// (including pipes, substitutions and subshells), not strings in echo/grep.
func commandWarnings(line string) []string {
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return []string{"无法完整解析命令，请检查语法及每一步操作。"}
	}
	var p plan
	syntax.Walk(file, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CallExpr:
			args := make([]string, len(x.Args))
			for i, arg := range x.Args {
				args[i] = literalParts(arg.Parts)
			}
			if warning := callWarning(args); warning != "" {
				p.warn(warning)
			}
		case *syntax.Redirect:
			target := literalParts(x.Word.Parts)
			switch x.Op {
			case syntax.RdrOut, syntax.RdrAll, syntax.ClbOut, syntax.DplOut:
				if target != "/dev/null" && !(x.Op == syntax.DplOut && (target == "1" || target == "2" || target == "-")) {
					p.warn(overwriteRisk)
				}
			case syntax.AppOut, syntax.AppAll, syntax.RdrInOut:
				if strings.HasPrefix(target, "/dev/") && target != "/dev/null" {
					p.warn(diskRisk)
				}
			}
		case *syntax.Stmt:
			if x.Background {
				p.warn(indirectRisk)
			}
		}
		return true
	})
	return p.Warnings
}

// Resolve simple shell quoting without expanding variables or running code.
// An empty result in command position requires an operator review.
func literalParts(parts []syntax.WordPart) string {
	var b strings.Builder
	for _, part := range parts {
		switch x := part.(type) {
		case *syntax.Lit:
			b.WriteString(x.Value)
		case *syntax.SglQuoted:
			if x.Dollar {
				return ""
			}
			b.WriteString(x.Value)
		case *syntax.DblQuoted:
			value := literalParts(x.Parts)
			if x.Dollar || value == "" {
				return ""
			}
			b.WriteString(value)
		default:
			return ""
		}
	}
	return b.String()
}

func callWarning(args []string) string {
	if len(args) == 0 {
		return ""
	}
	word := args[0]
	if word == "" || strings.ContainsAny(word, "\\*?[]{}") {
		return indirectRisk
	}
	name := path.Base(word)
	args = args[1:]
	switch name {
	case "rm", "rmdir", "unlink", "shred", "srm", "trash", "trash-put", "userdel", "groupdel", "deluser", "logrotate":
		return deleteRisk
	case "dd", "wipefs", "blkdiscard", "fdisk", "sfdisk", "cfdisk", "parted", "sgdisk", "gdisk", "mkswap", "pvremove", "vgremove", "lvremove", "badblocks", "cryptsetup":
		return diskRisk
	case "truncate", "tee", "mv", "cp", "install":
		return overwriteRisk
	case "shutdown", "reboot", "poweroff", "halt", "init", "telinit", "kexec", "kill", "killall", "pkill", "umount", "swapoff":
		return systemRisk
	case "eval", "source", ".", "trap", "xargs", "parallel", "su", "chroot", "watch", "at", "ssh", "make", "systemd-run", "runuser", "nsenter", "setsid", "unshare":
		return indirectRisk
	case "timeout":
		if len(args) < 2 || args[0] == "" || strings.HasPrefix(args[0], "-") {
			return indirectRisk
		}
		return callWarning(args[1:])
	case "sudo", "env", "command", "exec", "nohup", "nice", "time", "ionice", "doas":
		if len(args) > 0 && (strings.HasPrefix(args[0], "-") || strings.Contains(args[0], "=")) {
			return indirectRisk
		}
		return callWarning(args)
	}
	if strings.HasPrefix(name, "mkfs") || strings.HasPrefix(name, "mke2fs") {
		return diskRisk
	}
	if scriptTool.MatchString(name) {
		if len(args) == 1 && args[0] == "--version" {
			return ""
		}
		return indirectRisk
	}
	for i, a := range args {
		switch name {
		case "awk", "gawk", "mawk":
			if strings.Contains(a, "system") || strings.Contains(a, "getline") {
				return indirectRisk
			}
		case "find":
			switch a {
			case "-delete":
				return deleteRisk
			case "-exec", "-execdir", "-ok", "-okdir":
				return indirectRisk
			}
		case "docker", "docker-compose", "podman", "nerdctl", "kubectl", "helm", "apt", "apt-get", "yum", "dnf", "rpm", "git", "rsync", "redis-cli":
			if i == 0 && a == "" {
				return indirectRisk
			}
			switch strings.ToLower(a) {
			case "rm", "rmi", "prune", "down", "delete", "remove", "purge", "uninstall", "erase", "clean", "reset", "--delete", "flushall", "flushdb", "autoremove", "autopurge":
				return deleteRisk
			case "exec", "run", "attach", "apply":
				return indirectRisk
			}
		case "systemctl":
			if i == 0 && a == "" {
				return indirectRisk
			}
			switch a {
			case "reboot", "poweroff", "halt", "rescue", "emergency", "isolate", "kexec", "suspend", "hibernate":
				return systemRisk
			}
		case "sed":
			if strings.HasPrefix(a, "-i") || strings.HasPrefix(a, "--in-place") {
				return overwriteRisk
			}
		case "iptables", "ip6tables", "nft", "ufw", "firewall-cmd":
			switch a {
			case "-F", "--flush", "flush", "reset", "disable", "--complete-reload":
				return systemRisk
			}
		}
	}
	return ""
}
