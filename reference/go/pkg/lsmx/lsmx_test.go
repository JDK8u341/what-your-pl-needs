package lsmx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLSMBasicTombstoneAndBloom(t *testing.T) {
	dir := t.TempDir()
	eng, err := Open(dir, Options{MemTableBytes: 2048, L0Trigger: 2, BloomBitsPerKey: 10})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer eng.Close()

	// Write 500 keys triggering flushes & L0->L1 compaction
	for i := 0; i < 500; i++ {
		k := []byte(fmt.Sprintf("k%05d", i))
		v := []byte(fmt.Sprintf("val-%05d-%s", i, bytes.Repeat([]byte("X"), 32)))
		if err := eng.Put(k, v, false); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	for i := 0; i < 500; i++ {
		k := []byte(fmt.Sprintf("k%05d", i))
		got, err := eng.Get(k)
		if err != nil {
			t.Fatalf("Get(%s): %v", k, err)
		}
		if !bytes.HasPrefix(got, []byte(fmt.Sprintf("val-%05d-", i))) {
			t.Fatalf("Get(%s) bad val", k)
		}
	}

	// Query 2000 absent keys within [min, max] -> verify Bloom FP < 2%
	stBefore, _ := eng.Stats()
	for i := 0; i < 2000; i++ {
		k := []byte(fmt.Sprintf("k%05d-miss-%d", i%500, i))
		if _, err := eng.Get(k); err != ErrNotFound {
			t.Fatalf("expected ErrNotFound for %s, got %v", k, err)
		}
	}
	stAfter, _ := eng.Stats()
	checks := stAfter.BloomChecks - stBefore.BloomChecks
	fps := stAfter.BloomFalsePositives - stBefore.BloomFalsePositives
	if checks == 0 {
		t.Fatal("expected bloom checks > 0")
	}
	fpRate := float64(fps) / float64(checks)
	if fpRate >= 0.02 {
		t.Fatalf("Bloom FP rate too high: %d/%d = %.4f", fps, checks, fpRate)
	}

	// Compact and test reopen
	if err := eng.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	_ = eng.Close()

	// Create orphan .tmp file & verify clean recovery
	_ = os.WriteFile(filepath.Join(dir, "999999.sst.tmp"), []byte("junk"), 0o644)
	eng2, err := Open(dir, Options{MemTableBytes: 2048, L0Trigger: 2, BloomBitsPerKey: 10})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer eng2.Close()
	if _, err := os.Stat(filepath.Join(dir, "999999.sst.tmp")); !os.IsNotExist(err) {
		t.Fatal("expected orphan .tmp to be cleaned on recovery")
	}
	ents, err := eng2.Scan([]byte("k00010"), []byte("k00020"))
	if err != nil || len(ents) != 11 {
		t.Fatalf("Scan got %d err=%v", len(ents), err)
	}
}

func TestLSMTombstoneNoResurrection(t *testing.T) {
	dir := t.TempDir()
	eng, err := Open(dir, Options{MemTableBytes: 1024, L0Trigger: 2, BloomBitsPerKey: 10})
	if err != nil {
		t.Fatal(err)
	}
	// Put k="v1" and compact down to L2 explicitly
	if err := eng.Put([]byte("k"), []byte("v1"), true); err != nil {
		t.Fatal(err)
	}
	if err := eng.Compact(); err != nil {
		t.Fatal(err)
	}
	// Push k's table down to L2 so L2 has "k=v1"
	if err := eng.CompactLevel(1); err != nil {
		t.Fatal(err)
	}

	// Now delete k (goes into MemTable -> L0) and compact L0 -> L1 ONLY (NOT L2!)
	if err := eng.Delete([]byte("k"), true); err != nil {
		t.Fatal(err)
	}
	if err := eng.CompactLevel(0); err != nil {
		t.Fatal(err)
	}
	// Must STILL be ErrNotFound (tombstone preserved in L1 because L2 has files!)
	if got, err := eng.Get([]byte("k")); err != ErrNotFound {
		t.Fatalf("tombstone resurrected! got=(%q,%v)", got, err)
	}

	// Now full Compact() -> L2 absorbs tombstone & drops it
	if err := eng.Compact(); err != nil {
		t.Fatal(err)
	}
	if got, err := eng.Get([]byte("k")); err != ErrNotFound {
		t.Fatalf("after full compact expected ErrNotFound, got=(%q,%v)", got, err)
	}
	_ = eng.Close()
}
