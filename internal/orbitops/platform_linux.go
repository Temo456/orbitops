package orbitops

import (
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

func privateDir(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && info.Mode().Perm()&0077 == 0
}
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
func fillResources(h *host) {
	if u, e := user.Current(); e == nil {
		h.User = u.Username
	}
	b, _ := os.ReadFile("/proc/uptime")
	if parts := strings.Fields(string(b)); len(parts) > 0 {
		v, _ := strconv.ParseFloat(parts[0], 64)
		h.Uptime = int64(v)
	}
	b, _ = os.ReadFile("/proc/loadavg")
	if parts := strings.Fields(string(b)); len(parts) >= 3 {
		h.Load = strings.Join(parts[:3], " / ")
	}
	b, _ = os.ReadFile("/proc/meminfo")
	for _, row := range strings.Split(string(b), "\n") {
		parts := strings.Fields(row)
		if len(parts) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(parts[1], 10, 64)
		switch parts[0] {
		case "MemTotal:":
			h.Memory = n * 1024
		case "MemAvailable:":
			h.Available = n * 1024
		}
	}
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		h.Disk = st.Blocks * uint64(st.Bsize)
		h.Free = st.Bavail * uint64(st.Bsize)
	}
}
