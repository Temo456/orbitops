package orbitops

import (
	"os"
	"runtime"
	"strings"
)

type host struct {
	Name      string `json:"name"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Cores     int    `json:"cores"`
	Load      string `json:"load"`
	Uptime    int64  `json:"uptime"`
	Memory    uint64 `json:"memory"`
	Available uint64 `json:"available"`
	Disk      uint64 `json:"disk"`
	Free      uint64 `json:"free"`
	User      string `json:"user"`
	Firewall  string `json:"firewall"`
}

func hostInfo(demo bool) host {
	if demo {
		return host{"demo-linux", "Ubuntu 24.04 LTS", "amd64", 8, "0.24 / 0.31 / 0.20", 658320, 16 << 30, 10 << 30, 128 << 30, 76 << 30, "demo", "ufw"}
	}
	h := host{Arch: runtime.GOARCH, Cores: runtime.NumCPU(), OS: "Linux", Firewall: firewallTool(false)}
	h.Name, _ = os.Hostname()
	b, _ := os.ReadFile("/etc/os-release")
	for _, line := range strings.Split(string(b), "\n") {
		if val, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			h.OS = strings.Trim(val, "\"")
		}
	}
	fillResources(&h)
	return h
}
