package bptreex

import (
	"bytes"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
)

// Probe 1: Delete 90% of keys (sequential, reverse, and random), run Verify(),
// inspect non-root leaf/internal node occupancy directly, and verify freelist reuse.
func TestChallenger90PctDeleteOccupancyAndFreelistReuse(t *testing.T) {
	for _, order := range []string{"sequential", "reverse", "random"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "del90.bpt")
			db, err := Open(dbPath, Options{PoolPages: 16})
			if err != nil {
				t.Fatal(err)
			}

			const total = 5000
			payload := bytes.Repeat([]byte("V"), 180)
			for i := 0; i < total; i++ {
				if err := db.Put([]byte(fmt.Sprintf("k-%06d", i)), payload); err != nil {
					db.Close()
					t.Fatalf("Put %d: %v", i, err)
				}
			}
			stFull, err := db.Stats()
			if err != nil || stFull.Height < 3 {
				db.Close()
				t.Fatalf("expected height >= 3, got %+v err=%v", stFull, err)
			}

			delIdxs := make([]int, total)
			for i := range delIdxs {
				delIdxs[i] = i
			}
			if order == "reverse" {
				for i, j := 0, len(delIdxs)-1; i < j; i, j = i+1, j-1 {
					delIdxs[i], delIdxs[j] = delIdxs[j], delIdxs[i]
				}
			} else if order == "random" {
				rng := rand.New(rand.NewSource(7190))
				rng.Shuffle(len(delIdxs), func(i, j int) { delIdxs[i], delIdxs[j] = delIdxs[j], delIdxs[i] })
			}

			// Delete 90% (4,500 keys)
			for i := 0; i < 4500; i++ {
				if err := db.Delete([]byte(fmt.Sprintf("k-%06d", delIdxs[i]))); err != nil {
					db.Close()
					t.Fatalf("Delete %d: %v", delIdxs[i], err)
				}
			}
			if db.ActivePins() != 0 {
				db.Close()
				t.Fatalf("pin leak after 90%% delete: %d", db.ActivePins())
			}

			rep, err := db.Verify()
			if err != nil || !rep.OK {
				db.Close()
				t.Fatalf("Verify after 90%% delete failed: rep=%+v err=%v", rep, err)
			}
			if rep.FreePages == 0 {
				db.Close()
				t.Fatalf("expected FreePages > 0 after 90%% delete, got 0")
			}

			// Directly audit every non-root page's byte occupancy (>= 50% unless single oversized entry)
			for pid := uint32(1); pid < db.pageCount; pid++ {
				f, ferr := db.pool.FetchPage(pid)
				if ferr != nil {
					db.Close()
					t.Fatalf("FetchPage(%d): %v", pid, ferr)
				}
				p := SlottedPage(f.data[:])
				pt := p.pageType()
				n := p.numSlots()
				used := p.usedBytes()
				db.pool.Unpin(f, false)
				if pid != db.rootPage && (pt == PageTypeLeaf || pt == PageTypeInternal) {
					if n > 1 && used < HalfFillBytes {
						db.Close()
						t.Fatalf("UNDERFILLED NON-ROOT PAGE (pid=%d type=%d slots=%d used=%d < HalfFillBytes=%d) undetected by Verify()!",
							pid, pt, n, used, HalfFillBytes)
					}
				}
			}

			// Reinsert 4,000 new keys and verify freelist reuse keeps pageCount bounded
			for i := 10000; i < 14000; i++ {
				if err := db.Put([]byte(fmt.Sprintf("k-%06d", i)), payload); err != nil {
					db.Close()
					t.Fatalf("Reinsert %d: %v", i, err)
				}
			}
			stAfter, err := db.Stats()
			if err != nil {
				db.Close()
				t.Fatal(err)
			}
			if stAfter.PageCount > stFull.PageCount+5 {
				db.Close()
				t.Fatalf("freelist reuse failed: pageCount grew from %d to %d (free=%d)", stFull.PageCount, stAfter.PageCount, stAfter.FreePages)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Probe 2: Verify() MUST reject an artificially underfilled non-root node (checks if Verify enforces occupancy).
func TestChallengerVerifyDetectsUnderfilledNonRootNode(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "underfill.bpt")
	db, err := Open(dbPath, Options{PoolPages: 8})
	if err != nil {
		t.Fatal(err)
	}

	// Build a 2-level tree (root internal + 2 leaves)
	val := bytes.Repeat([]byte("X"), 500)
	for i := 0; i < 20; i++ {
		if err := db.Put([]byte(fmt.Sprintf("k%03d", i)), val); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	st, err := db.Stats()
	if err != nil || st.Height < 2 {
		db.Close()
		t.Fatalf("expected height >= 2, got %+v err=%v", st, err)
	}

	// Manually shrink a non-root leaf page below 50% (leaving 2 tiny slots) without rebalancing,
	// while keeping keyCount & tree structure consistent!
	rf, err := db.pool.FetchPage(db.rootPage)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	rp := SlottedPage(rf.data[:])
	leftLeafID := rp.internalLeftChildAt(0)
	db.pool.Unpin(rf, false)

	lf, err := db.pool.FetchPage(leftLeafID)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	lp := SlottedPage(lf.data[:])
	origSlots := lp.numSlots()
	if origSlots <= 2 {
		db.pool.Unpin(lf, false)
		db.Close()
		t.Fatalf("expected > 2 slots in left leaf, got %d", origSlots)
	}
	// Delete slots 2..origSlots-1 directly, leaving only 2 small slots (~1024 bytes < 2032 HalfFillBytes)
	// Let's also shrink slot 0 and 1 values to 10 bytes so total usedBytes is ~40 bytes << 2032!
	k0 := append([]byte(nil), lp.leafKeyAt(0)...)
	k1 := append([]byte(nil), lp.leafKeyAt(1)...)
	nextL := lp.nextLeaf()
	prevL := lp.prevLeaf()
	initEmptyPage(lp, PageTypeLeaf)
	lp.setPrevLeaf(prevL)
	lp.setNextLeaf(nextL)
	lp.insertSlotRaw(0, encodeLeafCell(k0, []byte("tiny0")))
	lp.insertSlotRaw(1, encodeLeafCell(k1, []byte("tiny1")))
	db.keyCount -= uint64(origSlots - 2)
	used := lp.usedBytes()
	db.pool.Unpin(lf, true)

	if used >= HalfFillBytes {
		db.Close()
		t.Fatalf("test setup error: used=%d >= HalfFillBytes=%d", used, HalfFillBytes)
	}

	rep, verr := db.Verify()
	_ = db.Close()
	if verr == nil && rep.OK {
		t.Fatalf("VERIFY OCCUPANCY GAP: Verify() returned OK=true on a non-root leaf with 2 tiny entries totaling only %d bytes (< HalfFillBytes=%d)!", used, HalfFillBytes)
	}
}
