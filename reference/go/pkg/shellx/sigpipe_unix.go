//go:build !windows

package shellx

import (
	"os"
	"os/signal"
	"syscall"
)

// KeepShellAliveOnSIGPIPE registers a Go signal handler (NOT SIG_IGN) so the shell
// survives broken pipes while exec'd children still receive default SIG_DFL on execve.
func KeepShellAliveOnSIGPIPE() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
}
