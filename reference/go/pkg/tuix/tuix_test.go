package tuix

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPieceTable100kHeadEdits(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 100000; i++ {
		sb.WriteString("line content number ")
		sb.WriteByte(byte('0' + (i % 10)))
		sb.WriteByte('\n')
	}
	pt := NewPieceTable([]byte(sb.String()))
	if pt.LineCount() != 100001 {
		t.Fatalf("LineCount=%d want 100001", pt.LineCount())
	}

	start := time.Now()
	var undos []UndoOp
	for i := 0; i < 200; i++ {
		op := pt.Insert(0, []byte("head-"))
		undos = append(undos, op)
	}
	for i := len(undos) - 1; i >= 0; i-- {
		pt.ApplyOp(undos[i], true)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("200 head edits took too long: %s", time.Since(start))
	}
	if string(pt.LineBytes(0)) != "line content number 0" {
		t.Fatalf("line 0 = %q", string(pt.LineBytes(0)))
	}
	if string(pt.LineBytes(99999)) != "line content number 9" {
		t.Fatalf("line 99999 = %q", string(pt.LineBytes(99999)))
	}
}

func TestStreamEditorGraphemeAndModal(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "doc.txt")

	pr, pw := io.Pipe()
	var out bytes.Buffer
	term := NewStreamTerminal(pr, &out, 80, 24)
	ed := NewEditor(nil, term, Options{FilePath: fp, TabWidth: 4})

	done := make(chan int, 1)
	go func() {
		done <- ed.Run()
	}()

	// Insert mixed ASCII + CJK + Emoji, backspace over Emoji, save and quit.
	_, _ = pw.Write([]byte("ia中文🚀b"))
	_, _ = pw.Write([]byte{0x1B, '[', 'D'}) // Left before 'b'
	_, _ = pw.Write([]byte{0x7F})           // Backspace deletes whole '🚀'
	_, _ = pw.Write([]byte{0x1B})           // Esc
	time.Sleep(120 * time.Millisecond)
	_, _ = pw.Write([]byte(":wq\r"))
	_ = pw.Close()

	code := <-done
	if code != 0 {
		t.Fatalf("editor exit code = %d, want 0", code)
	}
	got, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if string(got) != "a中文b" {
		t.Fatalf("saved = %q, want %q", string(got), "a中文b")
	}
}

func TestTUIXSplitEscAcrossZeroTimeoutRead(t *testing.T) {
	pr, pw := io.Pipe()
	var out bytes.Buffer
	term := NewStreamTerminal(pr, &out, 80, 24)
	defer term.CloseRestore()

	// Write lone 0x1B first, then poll with timeout 0 before 90ms escTimeout elapses.
	_, _ = pw.Write([]byte{0x1B})
	time.Sleep(15 * time.Millisecond)

	ev1, err := term.ReadEvent(0)
	if err != nil {
		t.Fatalf("ReadEvent(0) unexpected err: %v", err)
	}
	if ev1.Kind != EventNone {
		t.Fatalf("ReadEvent(0) prematurely flushed split ESC: got %+v, want EventNone", ev1)
	}

	// Complete CSI sequence "[D" -> must decode KeyLeft, NOT KeyEsc + '[' + 'D'.
	_, _ = pw.Write([]byte("[D"))
	ev2, err := term.ReadEvent(200 * time.Millisecond)
	if err != nil {
		t.Fatalf("ReadEvent unexpected err: %v", err)
	}
	if ev2.Kind != EventKey || ev2.Key != KeyLeft {
		t.Fatalf("expected KeyLeft from split ESC+CSI, got %+v", ev2)
	}

	// Lone 0x1B after >90ms MUST flush as KeyEsc even on ReadEvent(0).
	_, _ = pw.Write([]byte{0x1B})
	time.Sleep(110 * time.Millisecond)
	ev3, err := term.ReadEvent(0)
	if err != nil || ev3.Kind != EventKey || ev3.Key != KeyEsc {
		t.Fatalf("expected KeyEsc after real >90ms elapsed, got %+v err=%v", ev3, err)
	}
	_ = pw.Close()
}
