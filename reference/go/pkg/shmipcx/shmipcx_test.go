package shmipcx

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRingBufferWraparoundBothModes(t *testing.T) {
	for _, mode := range []SyncMode{SyncMmapAtomic, SyncFileLock} {
		t.Run(mode.String(), func(t *testing.T) {
			ringFile := filepath.Join(t.TempDir(), "ring.dat")
			var wg sync.WaitGroup
			var prodSHA, consSHA string
			var prodErr, consErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				prodSHA, prodErr = ProduceSeeded(ringFile, mode, 1500, 99, 5*time.Second)
			}()
			go func() {
				defer wg.Done()
				consSHA, consErr = ConsumeAndVerify(ringFile, mode, 1500, 5*time.Second)
			}()
			wg.Wait()
			if prodErr != nil || consErr != nil {
				t.Fatalf("prodErr=%v consErr=%v", prodErr, consErr)
			}
			if prodSHA != consSHA || len(prodSHA) != 64 {
				t.Fatalf("SHA mismatch: prod=%q cons=%q", prodSHA, consSHA)
			}
		})
	}
}

func TestRingbufMalformedHeadTail(t *testing.T) {
	for _, mode := range []SyncMode{SyncMmapAtomic, SyncFileLock} {
		t.Run(mode.String(), func(t *testing.T) {
			ringFile := filepath.Join(t.TempDir(), "corrupt_ring.dat")
			prod, err := Create(ringFile, mode)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			cons, err := Open(ringFile, mode, time.Second)
			if err != nil {
				_ = prod.Close()
				t.Fatalf("Open: %v", err)
			}

			// Advance head/tail past 0 so local rb.tail > 10 as well.
			if err := prod.WriteFrame([]byte("warmup-payload-123456"), time.Second); err != nil {
				t.Fatal(err)
			}
			if _, err := cons.ReadFrame(nil, time.Second); err != nil {
				t.Fatal(err)
			}

			// Corrupt write_head < read_tail (tail=100, head=10) directly in backing file.
			f, err := os.OpenFile(ringFile, os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			var hb, tb [8]byte
			writeU64LE(hb[:], 10)
			writeU64LE(tb[:], 100)
			_ = pwriteAll(f, hb[:], 24)
			_ = pwriteAll(f, tb[:], 32)
			_ = f.Close()

			if _, err := cons.ReadFrame(nil, 200*time.Millisecond); err == nil {
				t.Fatalf("expected ReadFrame to reject head < tail")
			}
			if err := prod.WriteFrame([]byte("hello"), 200*time.Millisecond); err == nil {
				t.Fatalf("expected WriteFrame to reject head < tail")
			}
			_ = cons.Close()
			_ = prod.Close()

			// Open must also reject persisted head - tail > capacity.
			f2, err := os.OpenFile(ringFile, os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			writeU64LE(hb[:], DefaultCapacity+500)
			writeU64LE(tb[:], 0)
			_ = pwriteAll(f2, hb[:], 24)
			_ = pwriteAll(f2, tb[:], 32)
			_ = f2.Close()

			if _, err := Open(ringFile, mode, 200*time.Millisecond); err == nil {
				t.Fatalf("expected Open to reject head - tail > capacity")
			}
		})
	}
}
