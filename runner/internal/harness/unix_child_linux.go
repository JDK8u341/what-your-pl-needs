//go:build linux && (amd64 || arm64)

package harness

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const maxLauncherVAS uint64 = 8 << 20 // native launcher checks this before every clone
func unixRSSBoundForCustom() uint64   { return maxLauncherVAS }

// The tiny ELF is placed in a private, unlinked, executable fd. The
// embedded machine code means end users only need Go to build WYPN.
var launcherFile = sync.OnceValues(func() (*os.File, error) {
	name, _ := syscall.BytePtrFromString("wypn-rss-launcher")
	fd, _, errno := syscall.Syscall(memfdCreateSyscall, uintptr(unsafe.Pointer(name)), 0x0011, 0) // CLOEXEC|EXEC (new kernels)
	if errno == syscall.EINVAL {
		fd, _, errno = syscall.Syscall(memfdCreateSyscall, uintptr(unsafe.Pointer(name)), 1, 0) // older kernels
	}
	var f *os.File
	if errno == 0 {
		f = os.NewFile(fd, "wypn-rss-launcher")
	} else {
		var err error
		f, err = os.CreateTemp("", "wypn-rss-launcher-*")
		if err != nil {
			return nil, fmt.Errorf("create RSS launcher: %w", err)
		}
		if err = os.Remove(f.Name()); err != nil {
			f.Close()
			return nil, err
		}
	}
	if _, err := f.Write(nativeRSSLauncher); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Chmod(0700); err != nil {
		f.Close()
		return nil, err
	}
	// For the file-backed fallback, close the writable description to
	// avoid ETXTBSY. Reopen the private inode read-only on either path.
	readOnly, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("open executable RSS launcher: %w", err)
	}
	return readOnly, nil
})

func startUnixChild(ctx context.Context, exe string, args []string, dir string, env []string, files []*os.File, pty bool) (*unixChild, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	launcher, err := launcherFile()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	mode := "p"
	if pty {
		mode = "t"
	}
	argv := append([]string{"wypn-rss-launcher", mode, exe}, args...)
	inherited := append(append([]*os.File(nil), files...), w, launcher)
	helper, err := os.StartProcess("/proc/self/fd/4", argv, &os.ProcAttr{Dir: dir, Env: env, Files: inherited})
	_ = w.Close()
	if err != nil {
		return nil, fmt.Errorf("start Linux RSS launcher: %w", err)
	}
	// Both the helper and actual child report the target PID. The child
	// descriptor is CLOEXEC, so EOF is the exec handshake (not SUT exit).
	// Drain before Wait; do not wait for the SUT or consume its stdout here.
	type event struct {
		typ, val, bound uint64
		err             error
	}
	events := make(chan event, 4)
	go func() {
		defer close(events)
		var data [24]byte
		for i := 0; i < 4; i++ { // normal=2 events; failed exec=3
			_, e := io.ReadFull(r, data[:])
			if e == io.EOF {
				return
			}
			if e != nil {
				events <- event{err: e}
				return
			}
			events <- event{typ: binary.LittleEndian.Uint64(data[:]), val: binary.LittleEndian.Uint64(data[8:]), bound: binary.LittleEndian.Uint64(data[16:])}
		}
		events <- event{err: fmt.Errorf("too many Linux RSS launcher events")}
	}()
	var childPID int
	var bound uint64
	var childSeen, parentSeen bool
	var launchErr error
	stop := ctx.Done()
	killRequested := false
	killDuringLaunch := func() {
		if childPID != 0 {
			// The child has not been reaped, so its PID cannot have been reused.
			_ = syscall.Kill(-childPID, syscall.SIGKILL)
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
	}
	for events != nil {
		select {
		case <-stop:
			killRequested = true
			stop = nil
			launchErr = ctx.Err()
			killDuringLaunch()
		case ev, ok := <-events:
			if !ok {
				events = nil
				break
			}
			if ev.err != nil {
				launchErr = ev.err
				continue
			}
			switch ev.typ {
			case 1, 4:
				if ev.val == 0 || ev.val > 1<<31-1 || ev.bound == 0 || ev.bound > maxLauncherVAS {
					launchErr = fmt.Errorf("invalid Linux RSS launcher handshake")
					continue
				}
				if childPID != 0 && (childPID != int(ev.val) || bound != ev.bound) {
					launchErr = fmt.Errorf("inconsistent Linux RSS launcher handshake")
					continue
				}
				childPID = int(ev.val)
				bound = ev.bound
				if ev.typ == 1 {
					childSeen = true
				} else {
					parentSeen = true
				}
				if killRequested {
					killDuringLaunch()
				}
			case 2:
				launchErr = fmt.Errorf("exec %q: %w", exe, syscall.Errno(ev.val))
			case 3:
				launchErr = fmt.Errorf("Linux RSS launcher setup: %w", syscall.Errno(ev.val))
			default:
				launchErr = fmt.Errorf("unexpected Linux RSS launcher record %d", ev.typ)
			}
		}
	}
	state, waitErr := helper.Wait()
	if launchErr == nil && (!childSeen || !parentSeen || waitErr != nil || state == nil || !state.Success()) {
		launchErr = fmt.Errorf("incomplete Linux RSS launcher handshake (wait=%v, state=%v)", waitErr, state)
	}
	// A deadline might become ready at the same time as the final event.
	if ctx.Err() != nil {
		launchErr = ctx.Err()
	}

	var p *os.Process
	if childPID != 0 {
		p, err = os.FindProcess(childPID)
		if err != nil && launchErr == nil {
			launchErr = err
		}
	}
	if launchErr != nil {
		if p != nil {
			(&unixChild{process: p}).kill()
			_, _ = p.Wait() // CLONE_PARENT: the runner, not helper, owns this wait.
		}
		return nil, launchErr
	}
	return &unixChild{process: p, preExecBound: bound}, nil
}
