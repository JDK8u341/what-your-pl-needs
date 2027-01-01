package tuix

import (
	"io"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// EventKind identifies a terminal input or resize event.
type EventKind uint8

const (
	EventNone EventKind = iota
	EventKey
	EventResize
	EventEOF
)

// KeyCode identifies logical keys decoded from raw terminal input.
type KeyCode uint8

const (
	KeyNone KeyCode = iota
	KeyRune
	KeyEnter
	KeyBackspace
	KeyTab
	KeyEsc
	KeyLeft
	KeyRight
	KeyUp
	KeyDown
	KeyHome
	KeyEnd
	KeyDelete
	KeyCtrlR
	KeyCtrlC
	KeyCtrlD
)

// Event represents one decoded input or window resize event.
type Event struct {
	Kind EventKind
	Key  KeyCode
	Rune rune
	Cols int
	Rows int
}

type escParseState uint8

const (
	escIdle escParseState = iota
	escGotEsc
	escCSI
	escSS3
)

// inputDecoder incrementally decodes UTF-8 runes and split ANSI escape sequences.
type inputDecoder struct {
	utf8Buf [4]byte
	utf8Len int

	escState escParseState
	csiBuf   []byte
	escSince time.Time
	queue    []Event
}

func (d *inputDecoder) hasPendingEsc() bool {
	return d.escState == escGotEsc
}

func (d *inputDecoder) flushEscIfExpired(now time.Time, escTimeout time.Duration) {
	if d.escState == escGotEsc && now.Sub(d.escSince) >= escTimeout {
		d.escState = escIdle
		d.queue = append(d.queue, Event{Kind: EventKey, Key: KeyEsc})
	}
}

func (d *inputDecoder) pop() (Event, bool) {
	if len(d.queue) == 0 {
		return Event{}, false
	}
	ev := d.queue[0]
	copy(d.queue, d.queue[1:])
	d.queue = d.queue[:len(d.queue)-1]
	return ev, true
}

func (d *inputDecoder) pushKey(k KeyCode, r rune) {
	d.queue = append(d.queue, Event{Kind: EventKey, Key: k, Rune: r})
}

func (d *inputDecoder) feedByte(b byte, now time.Time) {
	switch d.escState {
	case escGotEsc:
		if b == '[' {
			d.escState = escCSI
			d.csiBuf = d.csiBuf[:0]
			return
		}
		if b == 'O' {
			d.escState = escSS3
			return
		}
		// Standalone ESC followed immediately by another byte (e.g. "\x1b:wq").
		d.escState = escIdle
		d.pushKey(KeyEsc, 0)
		d.feedByte(b, now)
		return

	case escSS3:
		d.escState = escIdle
		switch b {
		case 'A':
			d.pushKey(KeyUp, 0)
		case 'B':
			d.pushKey(KeyDown, 0)
		case 'C':
			d.pushKey(KeyRight, 0)
		case 'D':
			d.pushKey(KeyLeft, 0)
		case 'H':
			d.pushKey(KeyHome, 0)
		case 'F':
			d.pushKey(KeyEnd, 0)
		default:
			d.pushKey(KeyEsc, 0)
			d.feedByte(b, now)
		}
		return

	case escCSI:
		if b == 0x1B {
			d.escState = escGotEsc
			d.escSince = now
			return
		}
		if b >= 0x40 && b <= 0x7E {
			d.escState = escIdle
			d.finishCSI(b)
			return
		}
		if len(d.csiBuf) < 32 {
			d.csiBuf = append(d.csiBuf, b)
		}
		return
	}

	// Ground state: handle UTF-8 continuation if inside multi-byte sequence.
	if d.utf8Len > 0 {
		if b >= 0x80 && b < 0xC0 {
			d.utf8Buf[d.utf8Len] = b
			d.utf8Len++
			r, w, ok := utf8x.DecodeNext(d.utf8Buf[:d.utf8Len])
			if ok && w == d.utf8Len {
				d.utf8Len = 0
				d.pushKey(KeyRune, rune(r))
				return
			}
			if d.utf8Len >= expectedUTF8Len(d.utf8Buf[0]) || d.utf8Len >= 4 {
				d.utf8Len = 0
			}
			return
		}
		// Invalid continuation; reset UTF-8 buffer and process current byte normally.
		d.utf8Len = 0
	}

	if b == 0x1B {
		d.escState = escGotEsc
		d.escSince = now
		return
	}
	if b == '\r' || b == '\n' {
		d.pushKey(KeyEnter, 0)
		return
	}
	if b == 0x7F || b == 0x08 {
		d.pushKey(KeyBackspace, 0)
		return
	}
	if b == '\t' {
		d.pushKey(KeyTab, 0)
		return
	}
	if b == 0x03 {
		d.pushKey(KeyCtrlC, 0)
		return
	}
	if b == 0x04 {
		d.pushKey(KeyCtrlD, 0)
		return
	}
	if b == 0x12 {
		d.pushKey(KeyCtrlR, 0)
		return
	}
	if b < 0x20 {
		return
	}
	if b < 0x80 {
		d.pushKey(KeyRune, rune(b))
		return
	}
	exp := expectedUTF8Len(b)
	if exp <= 1 {
		return
	}
	d.utf8Buf[0] = b
	d.utf8Len = 1
}

func expectedUTF8Len(b byte) int {
	switch {
	case b < 0x80:
		return 1
	case b >= 0xC2 && b <= 0xDF:
		return 2
	case b >= 0xE0 && b <= 0xEF:
		return 3
	case b >= 0xF0 && b <= 0xF4:
		return 4
	default:
		return 0
	}
}

func (d *inputDecoder) finishCSI(final byte) {
	params := string(d.csiBuf)
	switch final {
	case 'A':
		d.pushKey(KeyUp, 0)
	case 'B':
		d.pushKey(KeyDown, 0)
	case 'C':
		d.pushKey(KeyRight, 0)
	case 'D':
		d.pushKey(KeyLeft, 0)
	case 'H':
		d.pushKey(KeyHome, 0)
	case 'F':
		d.pushKey(KeyEnd, 0)
	case '~':
		switch params {
		case "1", "7":
			d.pushKey(KeyHome, 0)
		case "3":
			d.pushKey(KeyDelete, 0)
		case "4", "8":
			d.pushKey(KeyEnd, 0)
		}
	case 'R':
		// DSR cursor position reply (\x1b[row;colR) — ignore cleanly.
	}
}

// Terminal provides raw terminal I/O, resize detection, and unconditional mode restoration.
type Terminal struct {
	mu      sync.Mutex
	cols    int
	rows    int
	dec     inputDecoder
	backend termBackend
}

type termBackend interface {
	io.Writer
	Size() (cols, rows int)
	ReadEvent(dec *inputDecoder, timeout time.Duration) (Event, error)
	CloseRestore() error
}

// OpenRaw opens the process TTY/Console in raw mode and returns a Terminal controller.
func OpenRaw() (*Terminal, error) {
	b, cols, rows, err := openRawPlatform()
	if err != nil {
		return nil, err
	}
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return &Terminal{
		cols:    cols,
		rows:    rows,
		backend: b,
	}, nil
}

// NewStreamTerminal wraps an arbitrary io.Reader/io.Writer for deterministic unit testing.
func NewStreamTerminal(r io.Reader, w io.Writer, cols, rows int) *Terminal {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	b := newStreamBackend(r, w, cols, rows)
	return &Terminal{
		cols:    cols,
		rows:    rows,
		backend: b,
	}
}

// CloseRestore unconditionally restores the original terminal/console mode.
func (t *Terminal) CloseRestore() error {
	if t == nil || t.backend == nil {
		return nil
	}
	return t.backend.CloseRestore()
}

// Size returns the latest known terminal dimensions (cols, rows).
func (t *Terminal) Size() (int, int) {
	c, r := t.backend.Size()
	if c > 0 && r > 0 {
		t.mu.Lock()
		t.cols, t.rows = c, r
		t.mu.Unlock()
		return c, r
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cols, t.rows
}

// Write writes raw bytes (e.g. VT100 sequences) to terminal output.
func (t *Terminal) Write(p []byte) (int, error) {
	return t.backend.Write(p)
}

// ReadEvent waits up to timeout for a key, resize, or EOF event.
func (t *Terminal) ReadEvent(timeout time.Duration) (Event, error) {
	if ev, ok := t.dec.pop(); ok {
		return ev, nil
	}
	ev, err := t.backend.ReadEvent(&t.dec, timeout)
	if ev.Kind == EventResize && ev.Cols > 0 && ev.Rows > 0 {
		t.mu.Lock()
		t.cols, t.rows = ev.Cols, ev.Rows
		t.mu.Unlock()
	}
	return ev, err
}

type timedByte struct {
	b  byte
	at time.Time
}

type streamBackend struct {
	w      io.Writer
	cols   int
	rows   int
	byteCh chan timedByte
	errCh  chan error
}

func newStreamBackend(r io.Reader, w io.Writer, cols, rows int) *streamBackend {
	sb := &streamBackend{
		w:      w,
		cols:   cols,
		rows:   rows,
		byteCh: make(chan timedByte, 256),
		errCh:  make(chan error, 1),
	}
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := r.Read(buf)
			at := time.Now()
			for i := 0; i < n; i++ {
				sb.byteCh <- timedByte{b: buf[i], at: at}
			}
			if err != nil {
				sb.errCh <- err
				return
			}
		}
	}()
	return sb
}

func (s *streamBackend) Write(p []byte) (int, error) {
	return s.w.Write(p)
}

func (s *streamBackend) Size() (int, int) {
	return s.cols, s.rows
}

func (s *streamBackend) CloseRestore() error {
	return nil
}

func (s *streamBackend) ReadEvent(dec *inputDecoder, timeout time.Duration) (Event, error) {
	const escTimeout = 90 * time.Millisecond
	deadline := time.Now().Add(timeout)
	for {
		// Drain any already-buffered bytes first without blocking.
	preDrain:
		for {
			select {
			case tb := <-s.byteCh:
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
		case err := <-s.errCh:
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
		case tb := <-s.byteCh:
			t.Stop()
			dec.feedByte(tb.b, tb.at)
		drainLoop:
			for {
				select {
				case tb2 := <-s.byteCh:
					dec.feedByte(tb2.b, tb2.at)
				default:
					break drainLoop
				}
			}
		case err := <-s.errCh:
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
