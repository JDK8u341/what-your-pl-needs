package shmipcx

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChallengerMalformedHeadersAndCorruptCursors(t *testing.T) {
	writeRingFile := func(t *testing.T, name string, totalSize int, mutate func(buf []byte)) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		buf := make([]byte, totalSize)
		copy(buf[0:8], RingMagic)
		binary.LittleEndian.PutUint32(buf[8:12], RingVersion)
		binary.LittleEndian.PutUint32(buf[12:16], 0) // mmap-atomic
		binary.LittleEndian.PutUint64(buf[16:24], uint64(totalSize-HeaderSize))
		if mutate != nil {
			mutate(buf)
		}
		if err := os.WriteFile(p, buf, 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}

	cases := []struct {
		name   string
		size   int
		mode   SyncMode
		mutate func(buf []byte)
	}{
		{
			name: "cap_zero",
			size: TotalRingSize,
			mode: SyncMmapAtomic,
			mutate: func(buf []byte) {
				binary.LittleEndian.PutUint64(buf[16:24], 0)
			},
		},
		{
			name: "cap_four",
			size: TotalRingSize,
			mode: SyncMmapAtomic,
			mutate: func(buf []byte) {
				binary.LittleEndian.PutUint64(buf[16:24], 4)
			},
		},
		{
			name: "cap_1gib",
			size: TotalRingSize,
			mode: SyncMmapAtomic,
			mutate: func(buf []byte) {
				binary.LittleEndian.PutUint64(buf[16:24], 1<<30)
			},
		},
		{
			name: "bad_version",
			size: TotalRingSize,
			mode: SyncMmapAtomic,
			mutate: func(buf []byte) {
				binary.LittleEndian.PutUint32(buf[8:12], 99)
			},
		},
		{
			name: "sync_mode_mismatch",
			size: TotalRingSize,
			mode: SyncFileLock,
			mutate: func(buf []byte) {
				binary.LittleEndian.PutUint32(buf[12:16], 0)
			},
		},
		{
			name: "bad_magic",
			size: TotalRingSize,
			mode: SyncMmapAtomic,
			mutate: func(buf []byte) {
				copy(buf[0:8], "BADMAGIC")
			},
		},
	}

	for _, tc := range cases {
		t.Run("Open_"+tc.name, func(t *testing.T) {
			p := writeRingFile(t, tc.name+".dat", tc.size, tc.mutate)
			rb, err := Open(p, tc.mode, 150*time.Millisecond)
			if err == nil {
				_ = rb.Close()
				t.Fatalf("expected Open to reject %s, but succeeded", tc.name)
			}
		})
		t.Run("Create_"+tc.name, func(t *testing.T) {
			p := writeRingFile(t, tc.name+"_create.dat", tc.size, tc.mutate)
			rb, err := Create(p, tc.mode)
			if err == nil {
				_ = rb.Close()
				t.Fatalf("expected Create on existing corrupt %s to fail, but succeeded", tc.name)
			}
		})
	}

	// Probe head < tail and head - tail > capacity underflow in ReadFrame/WriteFrame.
	t.Run("head_lt_tail_read_underflow", func(t *testing.T) {
		for _, mode := range []SyncMode{SyncMmapAtomic, SyncFileLock} {
			t.Run(mode.String(), func(t *testing.T) {
				p := writeRingFile(t, "head_lt_tail.dat", TotalRingSize, func(buf []byte) {
					if mode == SyncFileLock {
						binary.LittleEndian.PutUint32(buf[12:16], FlagFileLock)
					}
					// head = 0, tail = 100 -> head - tail underflows to ~2^64!
					binary.LittleEndian.PutUint64(buf[24:32], 0)
					binary.LittleEndian.PutUint64(buf[32:40], 100)
				})
				rb, err := Open(p, mode, 500*time.Millisecond)
				if err != nil {
					return // rejecting at Open is also clean
				}
				defer rb.Close()
				// ReadFrame must NOT observe fake data and succeed or hang indefinitely, and must fail cleanly.
				data, err := rb.ReadFrame(nil, 100*time.Millisecond)
				if err == nil {
					t.Fatalf("ReadFrame succeeded with head < tail! got %d bytes", len(data))
				}
				// Crucially, it must report a cursor/corrupt error rather than treating underflowed (head-tail) as available frame data!
				if strings.Contains(err.Error(), "invalid frame length 0") || strings.Contains(err.Error(), "CRC-32 mismatch") {
					t.Fatalf("ReadFrame suffered uint64 underflow (head<tail treated as available data): %v", err)
				}
			})
		}
	})

	t.Run("head_minus_tail_gt_cap_write_underflow", func(t *testing.T) {
		for _, mode := range []SyncMode{SyncMmapAtomic, SyncFileLock} {
			t.Run(mode.String(), func(t *testing.T) {
				p := writeRingFile(t, "overflow_cursors.dat", TotalRingSize, func(buf []byte) {
					if mode == SyncFileLock {
						binary.LittleEndian.PutUint32(buf[12:16], FlagFileLock)
					}
					// head - tail = 2*TotalRingSize > capacity -> capacity - (head - tail) underflows!
					binary.LittleEndian.PutUint64(buf[24:32], uint64(2*TotalRingSize))
					binary.LittleEndian.PutUint64(buf[32:40], 0)
				})
				rb, err := Create(p, mode)
				if err != nil {
					return
				}
				defer rb.Close()
				if err := rb.WriteFrame([]byte("hello"), 100*time.Millisecond); err == nil {
					t.Fatalf("WriteFrame succeeded despite head - tail > capacity (uint64 underflow allowed overwriting unread ring data)")
				}
			})
		}
	})
}

func TestChallengerBoundariesAndConcurrency(t *testing.T) {
	t.Run("oversized_frame_rejected", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "ring.dat")
		rb, err := Create(p, SyncMmapAtomic)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		defer rb.Close()
		big := make([]byte, DefaultCapacity) // +8 header > DefaultCapacity
		if err := rb.WriteFrame(big, 100*time.Millisecond); err == nil {
			t.Fatal("expected WriteFrame to reject frame exceeding capacity")
		}
		// Idempotent Close
		if err := rb.Close(); err != nil {
			t.Fatalf("first Close: %v", err)
		}
		if err := rb.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})

	t.Run("concurrent_wraparound_race_stress", func(t *testing.T) {
		for _, mode := range []SyncMode{SyncMmapAtomic, SyncFileLock} {
			t.Run(mode.String(), func(t *testing.T) {
				p := filepath.Join(t.TempDir(), "stress.dat")
				const count = 4000
				var wg sync.WaitGroup
				var pSHA, cSHA string
				var pErr, cErr error
				wg.Add(2)
				go func() {
					defer wg.Done()
					pSHA, pErr = ProduceSeeded(p, mode, count, 777, 10*time.Second)
				}()
				go func() {
					defer wg.Done()
					cSHA, cErr = ConsumeAndVerify(p, mode, count, 10*time.Second)
				}()
				wg.Wait()
				if pErr != nil || cErr != nil {
					t.Fatalf("pErr=%v cErr=%v", pErr, cErr)
				}
				if pSHA != cSHA {
					t.Fatalf("SHA mismatch: %s vs %s", pSHA, cSHA)
				}
			})
		}
	})
}
