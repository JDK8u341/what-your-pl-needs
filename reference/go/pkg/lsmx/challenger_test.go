package lsmx

import (
	"bytes"
	"fmt"
	"testing"
)

// Probe 1: Non-bottommost level compaction MUST retain tombstones so deleted keys in older levels do NOT resurrect,
// across Get, Scan, AND close/reopen, even when multiple keys and intermediate compactions occur!
func TestChallengerNonBottommostCompactionRetainsTombstonesMultiKey(t *testing.T) {
	dir := t.TempDir()
	eng, err := Open(dir, Options{MemTableBytes: 2048, L0Trigger: 2, BloomBitsPerKey: 10})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Insert 200 keys and push them down to L2 (so L2 holds old versions)
	for i := 0; i < 200; i++ {
		k := []byte(fmt.Sprintf("key-%04d", i))
		v := []byte(fmt.Sprintf("old-val-%04d-%s", i, bytes.Repeat([]byte("A"), 40)))
		if err := eng.Put(k, v, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := eng.Compact(); err != nil {
		t.Fatal(err)
	}
	// Move L1 -> L2 so L2 holds all 200 keys
	if err := eng.CompactLevel(1); err != nil {
		t.Fatal(err)
	}
	st, _ := eng.Stats()
	if st.Levels[2] == 0 {
		t.Fatalf("expected L2 to have SSTables, stats=%+v", st)
	}

	// 2. Delete even keys (0, 2, 4, ..., 198) and update odd keys divisible by 3 -> flush to L0 and compact L0 -> L1 ONLY!
	for i := 0; i < 200; i += 2 {
		if err := eng.Delete([]byte(fmt.Sprintf("key-%04d", i)), false); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < 200; i += 6 {
		if err := eng.Put([]byte(fmt.Sprintf("key-%04d", i)), []byte(fmt.Sprintf("new-val-%04d", i)), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := eng.CompactLevel(0); err != nil {
		t.Fatal(err)
	}

	stMid, _ := eng.Stats()
	if stMid.Levels[1] == 0 || stMid.Levels[2] == 0 {
		t.Fatalf("expected both L1 and L2 non-empty (non-bottommost L1), stats=%+v", stMid)
	}

	// 3. Verify NONE of the 100 deleted even keys resurrected via Get() or Scan()!
	for i := 0; i < 200; i++ {
		k := []byte(fmt.Sprintf("key-%04d", i))
		got, err := eng.Get(k)
		if i%2 == 0 {
			if err != ErrNotFound {
				t.Fatalf("TOMBSTONE RESURRECTION on Get(%s): got=(%q,%v)", k, got, err)
			}
		} else {
			if err != nil {
				t.Fatalf("Get(%s) failed: %v", k, err)
			}
			if i%6 == 1 && string(got) != fmt.Sprintf("new-val-%04d", i) {
				t.Fatalf("Get(%s) got stale %q", k, got)
			}
		}
	}

	scanEnts, err := eng.Scan([]byte("key-0000"), []byte("key-0199"))
	if err != nil {
		t.Fatal(err)
	}
	if len(scanEnts) != 100 {
		t.Fatalf("TOMBSTONE RESURRECTION IN SCAN: expected 100 live odd keys, got %d", len(scanEnts))
	}
	for _, se := range scanEnts {
		var idx int
		if _, err := fmt.Sscanf(string(se.Key), "key-%04d", &idx); err != nil || idx%2 == 0 {
			t.Fatalf("deleted even key resurrected in Scan: %q", se.Key)
		}
	}

	// 4. Close and reopen, re-verify Get and Scan!
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	eng2, err := Open(dir, Options{MemTableBytes: 2048, L0Trigger: 2, BloomBitsPerKey: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()

	for i := 0; i < 200; i += 2 {
		k := []byte(fmt.Sprintf("key-%04d", i))
		if got, err := eng2.Get(k); err != ErrNotFound {
			t.Fatalf("POST-REOPEN TOMBSTONE RESURRECTION on Get(%s): got=(%q,%v)", k, got, err)
		}
	}
	scanEnts2, err := eng2.Scan([]byte("key-0000"), []byte("key-0199"))
	if err != nil || len(scanEnts2) != 100 {
		t.Fatalf("post-reopen Scan expected 100 live keys, got %d err=%v", len(scanEnts2), err)
	}
}
