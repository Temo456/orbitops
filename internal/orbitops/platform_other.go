//go:build !linux

package orbitops

import (
	"os"
	"os/exec"
)

func privateDir(info os.FileInfo) bool { return true }
func isolate(cmd *exec.Cmd)            {}
func fillResources(h *host)            {}
