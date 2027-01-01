package tuix

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// TestChallengerTUIXSplitEscAcrossZeroTimeoutRead probes ReadEvent(0) when ESC [ A
// arrives split across separate reads: ReadEvent(0) must NOT prematurely flush ESC
// as standalone KeyEsc before escTimeout has elapsed!
func TestChallengerTUIXSplitEscAcrossZeroTimeoutRead(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	term := NewStreamTerminal(pr, &out, 80, 24)

	// Send only 0x1B
	_, _ = pw.Write([]byte{0x1B})
	time.Sleep(10 * time.Millisecond)

	// Polling with ReadEvent(5ms) reads 0x1B into the decoder and must NOT flush KeyEsc before 90ms escTimeout!
	ev0, err := term.ReadEvent(5 * time.Millisecond)
	if err != nil {
		t.Fatalf("ReadEvent(5ms) err: %v", err)
	}
	if ev0.Kind != EventNone {
		t.Fatalf("ReadEvent(5ms) prematurely flushed split ESC sequence as %+v (expected EventNone)", ev0)
	}

	// Polling with ReadEvent(0) while 0x1B is pending in decoder must also NOT flush KeyEsc!
	evZero, err := term.ReadEvent(0)
	if err != nil {
		t.Fatalf("ReadEvent(0) err: %v", err)
	}
	if evZero.Kind != EventNone {
		t.Fatalf("ReadEvent(0) prematurely flushed pending ESC as %+v (expected EventNone)", evZero)
	}

	// Now send '[' and 'A'
	_, _ = pw.Write([]byte{'['})
	ev1, _ := term.ReadEvent(5 * time.Millisecond)
	if ev1.Kind != EventNone {
		t.Fatalf("after '[' expected EventNone, got %+v", ev1)
	}
	_, _ = pw.Write([]byte{'A'})
	ev2, err := term.ReadEvent(100 * time.Millisecond)
	if err != nil {
		t.Fatalf("ReadEvent after 'A' err: %v", err)
	}
	if ev2.Kind != EventKey || ev2.Key != KeyUp {
		t.Fatalf("expected KeyUp from split ESC [ A, got %+v", ev2)
	}
}
