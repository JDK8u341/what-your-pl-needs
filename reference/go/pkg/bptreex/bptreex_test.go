package bptreex

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestBPTreeDifferential16PagePool(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.bpt")

	db, err := Open(dbPath, Options{PoolPages: 16})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	ref := make(map[string]string)
	rng := rand.New(rand.NewSource(71016))

	const totalOps = 12000
	for step := 1; step <= totalOps; step++ {
		op := rng.Intn(100)
		k := fmt.Sprintf("k%04d", rng.Intn(1500))
		if op < 50 {
			val := fmt.Sprintf("v-%06d-%04d", step, rng.Intn(10000))
			if err := db.Put([]byte(k), []byte(val)); err != nil {
				t.Fatalf("Put(%s): %v", k, err)
			}
			ref[k] = val
		} else if op < 75 {
			got, gerr := db.Get([]byte(k))
			want, ok := ref[k]
			if ok {
				if gerr != nil || string(got) != want {
					t.Fatalf("step %d Get(%s): got=(%q,%v) want=%q", step, k, got, gerr, want)
				}
			} else if gerr != ErrNotFound {
				t.Fatalf("step %d Get(%s): expected ErrNotFound, got (%q,%v)", step, k, got, gerr)
			}
		} else if op < 95 {
			derr := db.Delete([]byte(k))
			_, ok := ref[k]
			if ok {
				if derr != nil {
					t.Fatalf("step %d Delete(%s): %v", step, k, derr)
				}
				delete(ref, k)
			} else if derr != ErrNotFound {
				t.Fatalf("step %d Delete(%s): expected ErrNotFound, got %v", step, k, derr)
			}
		} else {
			lo := fmt.Sprintf("k%04d", rng.Intn(1400))
			hi := fmt.Sprintf("k%04d", rng.Intn(1500))
			got, serr := db.Scan([]byte(lo), []byte(hi))
			if serr != nil {
				t.Fatalf("Scan: %v", serr)
			}
			var wantKeys []string
			for rk := range ref {
				if rk >= lo && rk <= hi {
					wantKeys = append(wantKeys, rk)
				}
			}
			sort.Strings(wantKeys)
			if len(got) != len(wantKeys) {
				t.Fatalf("step %d Scan[%s..%s]: len=%d want=%d", step, lo, hi, len(got), len(wantKeys))
			}
			for i, wk := range wantKeys {
				if string(got[i].Key) != wk || string(got[i].Value) != ref[wk] {
					t.Fatalf("step %d Scan item %d mismatch", step, i)
				}
			}
		}

		if db.ActivePins() != 0 {
			t.Fatalf("step %d: pin leak detected: %d", step, db.ActivePins())
		}

		if step%3000 == 0 {
			rep, verr := db.Verify()
			if verr != nil || !rep.OK {
				t.Fatalf("step %d Verify: rep=%+v err=%v", step, rep, verr)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			db, err = Open(dbPath, Options{PoolPages: 16})
			if err != nil {
				t.Fatalf("Reopen: %v", err)
			}
		}
	}

	rep, err := db.Verify()
	if err != nil || !rep.OK || rep.Keys != len(ref) {
		t.Fatalf("final Verify: rep=%+v err=%v wantKeys=%d", rep, err, len(ref))
	}
	_ = db.Close()
}

func TestBPTreeFreelistReuseAndCRCCorruption(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "free.bpt")

	db, err := Open(dbPath, Options{PoolPages: 16})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	payload := bytes.Repeat([]byte("A"), 200)
	for i := 0; i < 5000; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key-%05d", i)), payload); err != nil {
			_ = db.Close()
			t.Fatalf("Put %d: %v", i, err)
		}
	}
	stFull, _ := db.Stats()
	if stFull.Height < 3 {
		_ = db.Close()
		t.Fatalf("expected height >= 3, got %d", stFull.Height)
	}
	for i := 0; i < 4500; i++ {
		if err := db.Delete([]byte(fmt.Sprintf("key-%05d", i))); err != nil {
			_ = db.Close()
			t.Fatalf("Delete %d: %v", i, err)
		}
	}
	rep, err := db.Verify()
	if err != nil || !rep.OK || rep.FreePages == 0 {
		_ = db.Close()
		t.Fatalf("after 90%% delete Verify: rep=%+v err=%v", rep, err)
	}
	for i := 6000; i < 10000; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key-%05d", i)), payload); err != nil {
			_ = db.Close()
			t.Fatalf("Reinsert %d: %v", i, err)
		}
	}
	stAfter, _ := db.Stats()
	if stAfter.PageCount > stFull.PageCount+5 {
		_ = db.Close()
		t.Fatalf("freelist reuse failed: pageCount grew from %d to %d", stFull.PageCount, stAfter.PageCount)
	}
	_ = db.Close()

	// Flip 1 byte in page 1 -> Open/Get/Verify detects CRC mismatch
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	raw[PageSize+40] ^= 0xFF
	if err := os.WriteFile(dbPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(dbPath, Options{PoolPages: 16})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := db2.Verify(); err == nil {
		t.Fatal("expected Verify to detect CRC corruption")
	}
	_ = db2.Close()
}
