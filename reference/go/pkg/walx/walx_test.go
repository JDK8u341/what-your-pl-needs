package walx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWALPutGetTornTailCompactAndHint(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir, Options{MaxSegBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 60; i++ {
		k := "k" + string(rune('0'+i%10))
		v := "value-" + string(rune('a'+i%26))
		if err := db.Put(k, []byte(v), true); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Delete("k9", true)
	_ = db.Close()

	// Append 7-byte torn frame to active segment
	segs, err := listSegments(dir)
	if err != nil || len(segs) == 0 {
		t.Fatalf("listSegments: %v %v", segs, err)
	}
	lastSeg := walFilePath(dir, segs[len(segs)-1])
	f, err := os.OpenFile(lastSeg, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte{1, 2, 3, 4, 5, 6, 7})
	_ = f.Close()

	db2, err := Open(dir, Options{MaxSegBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Get("k9"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for k9, got %v", err)
	}
	val, err := db2.Get("k0")
	if err != nil || string(val) == "" {
		t.Fatalf("Get k0 failed: %v", err)
	}

	// Verify single-writer lock contention
	if _, err := Open(dir, Options{}); err != ErrLocked {
		t.Fatalf("expected ErrLocked, got %v", err)
	}

	cs, err := db2.Compact()
	if err != nil {
		t.Fatal(err)
	}
	if cs.AfterBytes >= cs.BeforeBytes || cs.LiveKeys != 9 {
		t.Fatalf("unexpected compact stats: %+v", cs)
	}
	_ = db2.Close()

	// Verify .hint exists and reload works cleanly
	hints, _ := filepath.Glob(filepath.Join(dir, "*.hint"))
	if len(hints) == 0 {
		t.Fatalf("expected .hint files after compaction")
	}
	db3, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	val3, err := db3.Get("k0")
	if err != nil || string(val3) != string(val) {
		t.Fatalf("reload mismatch: got %q want %q err=%v", val3, val, err)
	}
	_ = db3.Close()
}
