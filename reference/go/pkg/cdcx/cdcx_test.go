package cdcx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func deterministicRandBytes(n int) []byte {
	out := make([]byte, n)
	x := uint64(0x123456789ABCDEF0)
	for i := 0; i < n; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		out[i] = byte(x >> 24)
	}
	return out
}

func TestFastCDCShiftInvariantAndInPlaceApply(t *testing.T) {
	dir := t.TempDir()
	orig := deterministicRandBytes(512 * 1024)
	oldP := filepath.Join(dir, "old.bin")
	newP := filepath.Join(dir, "new.bin")
	deltaP := filepath.Join(dir, "patch.cbor")
	targetP := filepath.Join(dir, "target.bin")

	_ = os.WriteFile(oldP, orig, 0o644)
	_ = os.WriteFile(targetP, orig, 0o644)

	// Insert 1 byte at offset 100
	edited := make([]byte, 0, len(orig)+1)
	edited = append(edited, orig[:100]...)
	edited = append(edited, 0xAA)
	edited = append(edited, orig[100:]...)
	_ = os.WriteFile(newP, edited, 0o644)

	cfg := CDCConfig{MinSize: 2048, AvgSize: 8192, MaxSize: 32768}
	st, err := BuildDelta(oldP, newP, deltaP, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if st.ReuseRatio < 0.90 {
		t.Fatalf("expected reuse_ratio >= 0.90 on 1-byte insert, got %.4f", st.ReuseRatio)
	}

	// In-place apply (--out == --old)
	res, err := ApplyDelta(targetP, deltaP, targetP)
	if err != nil || !res.OK {
		t.Fatalf("in-place ApplyDelta failed: %v", err)
	}
	got, _ := os.ReadFile(targetP)
	if !bytes.Equal(got, edited) {
		t.Fatalf("reconstructed mismatch")
	}

	// Corrupt delta -> fail closed leaving target untouched
	rawD, _ := os.ReadFile(deltaP)
	rawD[len(rawD)-3] ^= 0xFF
	badD := filepath.Join(dir, "bad.cbor")
	_ = os.WriteFile(badD, rawD, 0o644)
	if _, err := ApplyDelta(targetP, badD, targetP); err == nil {
		t.Fatalf("expected error on corrupt delta")
	}
	gotAfter, _ := os.ReadFile(targetP)
	if !bytes.Equal(gotAfter, edited) {
		t.Fatalf("target clobbered on corrupt delta")
	}
}
