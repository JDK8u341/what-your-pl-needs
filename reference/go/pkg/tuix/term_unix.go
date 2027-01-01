//go:build !windows

package tuix

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type unixWinsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

type unixBackend struct {
	inFd        uintptr
	outFd       uintptr
	origTermios syscall.Termios
	haveTermios bool
	restoreOnce sync.Once

	byteCh chan timedByte
	errCh  chan error
	winCh  chan os.Signal
}

func openRawPlatform() (termBackend, int, int, error) {
	inFd := os.Stdin.Fd()
	outFd := os.Stdout.Fd()

	ub := &unixBackend{
		inFd:   inFd,
		outFd:  outFd,
		byteCh: make(chan timedByte, 512),
		errCh:  make(chan error, 1),
		winCh:  make(chan os.Signal, 8),
	}

	var oldT syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, inFd, ioctlGetTermios, uintptr(unsafe.Pointer(&oldT))); errno == 0 {
		ub.origTermios = oldT
		ub.haveTermios = true
		rawT := oldT
		makeRawTermios(&rawT)
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, inFd, ioctlSetTermios, uintptr(unsafe.Pointer(&rawT)))
	}

	signal.Notify(ub.winCh, syscall.SIGWINCH)

	go func() {
		buf := make([]byte, 256)
		for {
			n, err := os.Stdin.Read(buf)
			at := time.Now()
			for i := 0; i < n; i++ {
				ub.byteCh <- timedByte{b: buf[i], at: at}
			}
			if err != nil {
				ub.errCh <- err
				return
			}
		}
	}()

	cols, rows := ub.Size()
	return ub, cols, rows, nil
}

func (u *unixBackend) Write(p []byte) (int, error) {
	return os.Stdout.Write(p)
}

func (u *unixBackend) Size() (int, int) {
	var ws unixWinsize
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, u.outFd, ioctlGetWinsize, uintptr(unsafe.Pointer(&ws))); errno == 0 {
		if ws.Col > 0 && ws.Row > 0 {
			return int(ws.Col), int(ws.Row)
		}
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, u.inFd, ioctlGetWinsize, uintptr(unsafe.Pointer(&ws))); errno == 0 {
		if ws.Col > 0 && ws.Row > 0 {
			return int(ws.Col), int(ws.Row)
		}
	}
	return 80, 24
}

func (u *unixBackend) CloseRestore() error {
	u.restoreOnce.Do(func() {
		signal.Stop(u.winCh)
		if u.haveTermios {
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, u.inFd, ioctlSetTermios, uintptr(unsafe.Pointer(&u.origTermios)))
		}
	})
	return nil
}

func (u *unixBackend) ReadEvent(dec *inputDecoder, timeout time.Duration) (Event, error) {
	const escTimeout = 90 * time.Millisecond
	deadline := time.Now().Add(timeout)
	for {
	preDrain:
		for {
			select {
			case tb := <-u.byteCh:
				dec.feedByte(tb.b, tb.at)
			default:
				break preDrain
			}
		}
		if ev, ok := dec.pop(); ok {
			return ev, nil
		}
		now := time.Now()
		dec.flushEscIfExpired(now, escTimeout)
		if ev, ok := dec.pop(); ok {
			return ev, nil
		}
		select {
		case <-u.winCh:
			c, r := u.Size()
			return Event{Kind: EventResize, Cols: c, Rows: r}, nil
		case err := <-u.errCh:
			if dec.hasPendingEsc() {
				dec.escState = escIdle
				dec.pushKey(KeyEsc, 0)
				if ev, ok := dec.pop(); ok {
					return ev, nil
				}
			}
			return Event{Kind: EventEOF}, err
		default:
		}

		wait := time.Until(deadline)
		if wait <= 0 {
			return Event{Kind: EventNone}, nil
		}
		if dec.hasPendingEsc() {
			remEsc := escTimeout - now.Sub(dec.escSince)
			if remEsc < wait {
				wait = remEsc
			}
			if wait <= 0 {
				wait = time.Millisecond
			}
		}

		t := time.NewTimer(wait)
		select {
		case <-u.winCh:
			t.Stop()
			c, r := u.Size()
			return Event{Kind: EventResize, Cols: c, Rows: r}, nil
		case tb := <-u.byteCh:
			t.Stop()
			dec.feedByte(tb.b, tb.at)
		drainLoop:
			for {
				select {
				case tb2 := <-u.byteCh:
					dec.feedByte(tb2.b, tb2.at)
				default:
					break drainLoop
				}
			}
		case err := <-u.errCh:
			t.Stop()
			if dec.hasPendingEsc() {
				dec.escState = escIdle
				dec.pushKey(KeyEsc, 0)
				if ev, ok := dec.pop(); ok {
					return ev, nil
				}
			}
			return Event{Kind: EventEOF}, err
		case <-t.C:
		}
	}
}
