package commitlogx

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSegmentsSparseIndexAndTornTailRecovery(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenBroker(Config{
		DataDir:            dir,
		SegmentBytes:       512,
		IndexIntervalBytes: 128,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.CreateTopic("events", 2); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 120; i++ {
		off, err := b.Append("events", 0, []byte(fmt.Sprintf("msg-%04d-payload", i)))
		if err != nil || off != uint64(i) {
			t.Fatalf("append %d: off=%d err=%v", i, off, err)
		}
	}
	if err := b.CommitOffset("g1", "events", 0, 55); err != nil {
		t.Fatal(err)
	}
	recs, err := b.Fetch("events", 0, 55, 10, 0)
	if err != nil || len(recs) != 10 || recs[0].Offset != 55 || string(recs[0].Payload) != "msg-0055-payload" {
		t.Fatalf("fetch mismatch: %v %+v", err, recs)
	}
	b.Close(time.Second)

	// Append torn garbage to active segment tail
	pDir := filepath.Join(dir, "events", "0")
	entries, _ := os.ReadDir(pDir)
	var lastLog string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".log" {
			lastLog = filepath.Join(pDir, e.Name())
		}
	}
	f, err := os.OpenFile(lastLog, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte{0, 0, 0, 0, 99, 99, 99, 99, 0, 0, 0, 20})
	_ = f.Close()

	// Reopen and verify torn tail truncated and offset resumes at 120
	b2, err := OpenBroker(Config{
		DataDir:            dir,
		SegmentBytes:       512,
		IndexIntervalBytes: 128,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close(time.Second)
	if got := b2.GetOffset("g1", "events", 0); got != 55 {
		t.Fatalf("recovered offset = %d, want 55", got)
	}
	offNext, err := b2.Append("events", 0, []byte("after-crash"))
	if err != nil || offNext != 120 {
		t.Fatalf("next offset = %d err=%v, want 120", offNext, err)
	}
}
