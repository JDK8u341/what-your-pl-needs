//go:build !windows && !(linux && (amd64 || arm64))

package harness

import (
	"context"
	"math"
	"os"
	"runtime"
	"syscall"
)

func unixRSSBoundForCustom() uint64 {
	if runtime.GOOS == "linux" {
		return math.MaxUint64
	}
	return 0
}
func startUnixChild(ctx context.Context, exe string, args []string, dir string, env []string, files []*os.File, pty bool) (*unixChild, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sys := &syscall.SysProcAttr{Setpgid: true}
	if pty {
		sys = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	}
	p, err := os.StartProcess(exe, append([]string{exe}, args...), &os.ProcAttr{Dir: dir, Env: env, Files: files, Sys: sys})
	if err != nil {
		return nil, err
	}
	return &unixChild{process: p, preExecBound: unixRSSBoundForCustom()}, nil
}
