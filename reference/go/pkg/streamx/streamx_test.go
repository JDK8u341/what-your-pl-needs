package streamx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionBridgeMergeAndCheckpointResume(t *testing.T) {
	// 1. Session bridge merge test
	var out1 bytes.Buffer
	p := NewProcessor(Config{WindowKind: WindowSession, GapMs: 12000, MaxOOOMs: 10000}, &out1, nil, nil, nil)
	_ = p.ProcessLine([]byte(`{"key":"u1","ts":"2020-01-01T00:00:10Z","val":10}`))
	_ = p.ProcessLine([]byte(`{"key":"u1","ts":"2020-01-01T00:00:30Z","val":20}`))
	_ = p.ProcessLine([]byte(`{"key":"u1","ts":"2020-01-01T00:00:21Z","val":5}`))
	p.FlushEOF()
	lines := strings.Split(strings.TrimSpace(out1.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"count":3`) || !strings.Contains(lines[0], `"sum":35`) {
		t.Fatalf("expected single merged session, got %q", out1.String())
	}

	// 2. Late side-output + Checkpoint resume byte-for-byte match
	dir := t.TempDir()
	inPath := filepath.Join(dir, "events.jsonl")
	var evs strings.Builder
	for i := 0; i < 200; i++ {
		ts := 10000 + int64(i*100)
		if i%20 == 15 {
			ts -= 5000 // late event!
		}
		fmt.Fprintf(&evs, `{"key":"k%d","ts":%d,"val":1.5}`+"\n", i%4, ts)
	}
	if err := os.WriteFile(inPath, []byte(evs.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// Single-shot reference run
	refOut := filepath.Join(dir, "ref.out")
	refLate := filepath.Join(dir, "ref.late")
	rfOut, _ := os.OpenFile(refOut, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	rfLate, _ := os.OpenFile(refLate, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	pRef := NewProcessor(Config{WindowKind: WindowTumbling, SizeMs: 1000, MaxOOOMs: 500, AllowedLatenessMs: 200}, rfOut, rfLate, rfOut, rfLate)
	inf, _ := os.Open(inPath)
	if err := pRef.RunFileStream(inf, true); err != nil {
		t.Fatal(err)
	}
	_ = inf.Close()
	_ = rfOut.Close()
	_ = rfLate.Close()

	// Checkpoint at 75, append garbage after checkpoint, then resume!
	ckptDir := filepath.Join(dir, "ckpt")
	resOut := filepath.Join(dir, "res.out")
	resLate := filepath.Join(dir, "res.late")
	of1, _ := os.OpenFile(resOut, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	lf1, _ := os.OpenFile(resLate, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	p1 := NewProcessor(Config{WindowKind: WindowTumbling, SizeMs: 1000, MaxOOOMs: 500, AllowedLatenessMs: 200, CheckpointDir: ckptDir, CheckpointEvery: 25, StopAfter: 75}, of1, lf1, of1, lf1)
	inf1, _ := os.Open(inPath)
	if err := p1.RunFileStream(inf1, true); err != nil {
		t.Fatal(err)
	}
	// Simulate partial crash write after checkpoint!
	_, _ = of1.WriteString("PARTIAL_CRASH_GARBAGE")
	_ = inf1.Close()
	_ = of1.Close()
	_ = lf1.Close()

	// Resume
	of2, _ := os.OpenFile(resOut, os.O_CREATE|os.O_RDWR, 0o644)
	lf2, _ := os.OpenFile(resLate, os.O_CREATE|os.O_RDWR, 0o644)
	p2 := NewProcessor(Config{WindowKind: WindowTumbling, SizeMs: 1000, MaxOOOMs: 500, AllowedLatenessMs: 200, CheckpointDir: ckptDir, CheckpointEvery: 25, Resume: true}, of2, lf2, of2, lf2)
	if err := p2.LoadCheckpoint(); err != nil {
		t.Fatal(err)
	}
	inf2, _ := os.Open(inPath)
	if err := p2.RunFileStream(inf2, true); err != nil {
		t.Fatal(err)
	}
	_ = inf2.Close()
	_ = of2.Close()
	_ = lf2.Close()

	wantO, _ := os.ReadFile(refOut)
	gotO, _ := os.ReadFile(resOut)
	if !bytes.Equal(wantO, gotO) {
		t.Fatalf("out mismatch after resume:\ngot:\n%s\nwant:\n%s", gotO, wantO)
	}
	wantL, _ := os.ReadFile(refLate)
	gotL, _ := os.ReadFile(resLate)
	if !bytes.Equal(wantL, gotL) {
		t.Fatalf("late mismatch after resume:\ngot:\n%s\nwant:\n%s", gotL, wantL)
	}
}
