//go:build !windows

package procx

import (
	"os/exec"
	"syscall"
)

type procGroupHandle struct {
	pgid int
}

func configureProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func attachProcGroup(cmd *exec.Cmd) *procGroupHandle {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return &procGroupHandle{pgid: cmd.Process.Pid}
}

func (h *procGroupHandle) sendGraceful() {
	if h == nil || h.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-h.pgid, syscall.SIGTERM)
}

func (h *procGroupHandle) sendHardKill() {
	if h == nil || h.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-h.pgid, syscall.SIGKILL)
}

func (h *procGroupHandle) closeHandle() {}
