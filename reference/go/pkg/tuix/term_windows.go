//go:build windows

package tuix

import (
	"errors"
	"io"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const (
	winEnableProcessedInput         = 0x0001
	winEnableLineInput              = 0x0002
	winEnableEchoInput              = 0x0004
	winEnableWindowInput            = 0x0008
	winEnableVirtualTerminalInput   = 0x0200
	winEnableProcessedOutput        = 0x0001
	winEnableVirtualTerminalProcess = 0x0004

	winKeyEvent              = 0x0001
	winWindowBufferSizeEvent = 0x0004

	winWaitObject0 = 0x00000000
	winWaitTimeout = 0x00000102
)

var (
	modKernel32                    = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode             = modKernel32.NewProc("GetConsoleMode")
	procSetConsoleMode             = modKernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = modKernel32.NewProc("GetConsoleScreenBufferInfo")
	procReadConsoleInputW          = modKernel32.NewProc("ReadConsoleInputW")
	procWaitForSingleObject        = modKernel32.NewProc("WaitForSingleObject")
)

type winSmallRect struct {
	Left, Top, Right, Bottom int16
}

type winCoord struct {
	X, Y int16
}

type winConsoleScreenBufferInfo struct {
	Size              winCoord
	CursorPosition    winCoord
	Attributes        uint16
	Window            winSmallRect
	MaximumWindowSize winCoord
}

type winInputRecord struct {
	EventType uint16
	Pad       uint16
	Data      [16]byte
}

type winKeyEventRecord struct {
	KeyDown         int32
	RepeatCount     uint16
	VirtualKeyCode  uint16
	VirtualScanCode uint16
	UnicodeChar     uint16
	ControlKeyState uint32
}

type winBackend struct {
	hIn           syscall.Handle
	hOut          syscall.Handle
	oldIn         uint32
	oldOut        uint32
	haveIn        bool
	haveOut       bool
	highSurrogate uint16
	restoreOnce   sync.Once
	pendingEvents []Event
}

func openRawPlatform() (termBackend, int, int, error) {
	hIn, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil || hIn == 0 || hIn == syscall.InvalidHandle {
		return nil, 0, 0, errors.New("tuix: invalid STD_INPUT_HANDLE")
	}
	hOut, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	if err != nil || hOut == 0 || hOut == syscall.InvalidHandle {
		return nil, 0, 0, errors.New("tuix: invalid STD_OUTPUT_HANDLE")
	}

	wb := &winBackend{hIn: hIn, hOut: hOut}

	var oldIn uint32
	if r1, _, _ := procGetConsoleMode.Call(uintptr(hIn), uintptr(unsafe.Pointer(&oldIn))); r1 != 0 {
		wb.oldIn = oldIn
		wb.haveIn = true
		newIn := (oldIn &^ (winEnableProcessedInput | winEnableLineInput | winEnableEchoInput)) |
			winEnableWindowInput | winEnableVirtualTerminalInput
		_, _, _ = procSetConsoleMode.Call(uintptr(hIn), uintptr(newIn))
	}

	var oldOut uint32
	if r1, _, _ := procGetConsoleMode.Call(uintptr(hOut), uintptr(unsafe.Pointer(&oldOut))); r1 != 0 {
		wb.oldOut = oldOut
		wb.haveOut = true
		newOut := oldOut | winEnableProcessedOutput | winEnableVirtualTerminalProcess
		_, _, _ = procSetConsoleMode.Call(uintptr(hOut), uintptr(newOut))
	}

	cols, rows := wb.Size()
	return wb, cols, rows, nil
}

func (w *winBackend) Write(p []byte) (int, error) {
	return os.Stdout.Write(p)
}

func (w *winBackend) Size() (int, int) {
	var csbi winConsoleScreenBufferInfo
	r1, _, _ := procGetConsoleScreenBufferInfo.Call(uintptr(w.hOut), uintptr(unsafe.Pointer(&csbi)))
	if r1 == 0 {
		return 0, 0
	}
	cols := int(csbi.Window.Right-csbi.Window.Left) + 1
	rows := int(csbi.Window.Bottom-csbi.Window.Top) + 1
	if cols <= 0 {
		cols = int(csbi.Size.X)
	}
	if rows <= 0 {
		rows = int(csbi.Size.Y)
	}
	return cols, rows
}

func (w *winBackend) CloseRestore() error {
	w.restoreOnce.Do(func() {
		if w.haveIn {
			_, _, _ = procSetConsoleMode.Call(uintptr(w.hIn), uintptr(w.oldIn))
		}
		if w.haveOut {
			_, _, _ = procSetConsoleMode.Call(uintptr(w.hOut), uintptr(w.oldOut))
		}
	})
	return nil
}

func (w *winBackend) popPending() (Event, bool) {
	if len(w.pendingEvents) == 0 {
		return Event{}, false
	}
	ev := w.pendingEvents[0]
	copy(w.pendingEvents, w.pendingEvents[1:])
	w.pendingEvents = w.pendingEvents[:len(w.pendingEvents)-1]
	return ev, true
}

func (w *winBackend) ReadEvent(dec *inputDecoder, timeout time.Duration) (Event, error) {
	const escTimeout = 90 * time.Millisecond
	if ev, ok := dec.pop(); ok {
		return ev, nil
	}
	if ev, ok := w.popPending(); ok {
		return ev, nil
	}

	deadline := time.Now().Add(timeout)
	polledZero := false
	for {
		if ev, ok := dec.pop(); ok {
			return ev, nil
		}
		if ev, ok := w.popPending(); ok {
			return ev, nil
		}
		now := time.Now()
		dec.flushEscIfExpired(now, escTimeout)
		if ev, ok := dec.pop(); ok {
			return ev, nil
		}
		rem := time.Until(deadline)
		var waitMs uint32
		if rem <= 0 {
			if polledZero {
				return Event{Kind: EventNone}, nil
			}
			polledZero = true
			waitMs = 0
		} else {
			if dec.hasPendingEsc() {
				remEsc := escTimeout - now.Sub(dec.escSince)
				if remEsc < rem {
					rem = remEsc
				}
				if rem <= 0 {
					rem = time.Millisecond
				}
			}
			waitMs = uint32(rem.Milliseconds())
			if waitMs == 0 {
				waitMs = 1
			}
		}
		wr, _, _ := procWaitForSingleObject.Call(uintptr(w.hIn), uintptr(waitMs))
		if wr == winWaitTimeout {
			if polledZero {
				return Event{Kind: EventNone}, nil
			}
			continue
		}
		if wr != winWaitObject0 {
			return Event{Kind: EventEOF}, io.EOF
		}

		var recs [32]winInputRecord
		var nRead uint32
		r1, _, callErr := procReadConsoleInputW.Call(
			uintptr(w.hIn),
			uintptr(unsafe.Pointer(&recs[0])),
			uintptr(len(recs)),
			uintptr(unsafe.Pointer(&nRead)),
		)
		if r1 == 0 {
			return Event{Kind: EventEOF}, callErr
		}
		if nRead == 0 {
			continue
		}
		now = time.Now()
		for i := uint32(0); i < nRead; i++ {
			rec := recs[i]
			switch rec.EventType {
			case winKeyEvent:
				ke := *(*winKeyEventRecord)(unsafe.Pointer(&rec.Data[0]))
				if ke.KeyDown == 0 {
					// Windows ConPTY synthesizes non-BMP surrogate code units via Alt+Numpad,
					// delivering the UTF-16 code unit on VK_MENU (0x12) key-up with uc != 0.
					if ke.VirtualKeyCode == 0x12 && ke.UnicodeChar != 0 {
						w.handleKeyEvent(dec, ke, now)
					}
					continue
				}
				rep := int(ke.RepeatCount)
				if rep <= 0 {
					rep = 1
				}
				for r := 0; r < rep; r++ {
					w.handleKeyEvent(dec, ke, now)
				}
			case winWindowBufferSizeEvent:
				sz := *(*winCoord)(unsafe.Pointer(&rec.Data[0]))
				cols, rows := w.Size()
				if cols <= 0 || rows <= 0 {
					cols = int(sz.X)
					rows = int(sz.Y)
				}
				if cols > 0 && rows > 0 {
					w.pendingEvents = append(w.pendingEvents, Event{
						Kind: EventResize,
						Cols: cols,
						Rows: rows,
					})
				}
			}
		}
	}
}

func (w *winBackend) handleKeyEvent(dec *inputDecoder, ke winKeyEventRecord, now time.Time) {
	uc := ke.UnicodeChar
	if uc != 0 {
		if uc >= 0xD800 && uc <= 0xDBFF {
			w.highSurrogate = uc
			return
		}
		var r rune
		if uc >= 0xDC00 && uc <= 0xDFFF && w.highSurrogate != 0 {
			r = 0x10000 + ((rune(w.highSurrogate) - 0xD800) << 10) + (rune(uc) - 0xDC00)
			w.highSurrogate = 0
		} else {
			w.highSurrogate = 0
			r = rune(uc)
		}
		if r < 0x80 {
			dec.feedByte(byte(r), now)
			return
		}
		var buf [4]byte
		n := utf8x.EncodeRune(uint32(r), buf[:])
		for i := 0; i < n; i++ {
			dec.feedByte(buf[i], now)
		}
		return
	}

	ctrlPressed := (ke.ControlKeyState & (0x0008 | 0x0004)) != 0
	switch ke.VirtualKeyCode {
	case 0x25:
		dec.pushKey(KeyLeft, 0)
	case 0x26:
		dec.pushKey(KeyUp, 0)
	case 0x27:
		dec.pushKey(KeyRight, 0)
	case 0x28:
		dec.pushKey(KeyDown, 0)
	case 0x24:
		dec.pushKey(KeyHome, 0)
	case 0x23:
		dec.pushKey(KeyEnd, 0)
	case 0x2E:
		dec.pushKey(KeyDelete, 0)
	case 0x08:
		dec.pushKey(KeyBackspace, 0)
	case 0x09:
		dec.pushKey(KeyTab, 0)
	case 0x0D:
		dec.pushKey(KeyEnter, 0)
	case 0x1B:
		dec.feedByte(0x1B, now)
	case 'R':
		if ctrlPressed {
			dec.pushKey(KeyCtrlR, 0)
		}
	case 'C':
		if ctrlPressed {
			dec.pushKey(KeyCtrlC, 0)
		}
	case 'D':
		if ctrlPressed {
			dec.pushKey(KeyCtrlD, 0)
		}
	}
}
