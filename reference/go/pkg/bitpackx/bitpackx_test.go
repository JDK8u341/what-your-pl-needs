package bitpackx

import (
	"bytes"
	"math"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestVarintsAndWasmOverlongRejection(t *testing.T) {
	u64s := []uint64{0, 1, 127, 128, 16383, 16384, math.MaxUint32, math.MaxUint64}
	for _, v := range u64s {
		enc := EncodeULEB128(nil, v)
		got, pos, err := DecodeULEB64(enc, 0)
		if err != nil || pos != len(enc) || got != v {
			t.Fatalf("ULEB64(%d): got (%d,%d,%v)", v, got, pos, err)
		}
	}
	i64s := []int64{0, -1, 1, 63, 64, -64, -65, math.MinInt32, math.MaxInt32, math.MinInt64, math.MaxInt64}
	for _, v := range i64s {
		enc := EncodeSLEB128(nil, v)
		got, pos, err := DecodeSLEB64(enc, 0)
		if err != nil || pos != len(enc) || got != v {
			t.Fatalf("SLEB64(%d): got (%d,%d,%v)", v, got, pos, err)
		}
		zz := ZigZag64Encode(v)
		if back := ZigZag64Decode(zz); back != v {
			t.Fatalf("ZigZag64(%d) -> %d -> %d", v, zz, back)
		}
	}

	// Wasm 1.0 §5.2.2 invalid overlong/unused-bit vectors
	if _, _, err := DecodeULEB32([]byte{0x80, 0x80, 0x80, 0x80, 0x10}, 0); err == nil {
		t.Fatal("expected 5th byte 0x10 ULEB32 failure")
	}
	if _, _, err := DecodeSLEB32([]byte{0x80, 0x80, 0x80, 0x80, 0x08}, 0); err == nil {
		t.Fatal("expected 5th byte 0x08 SLEB32 failure")
	}
	if _, _, err := DecodeSLEB32([]byte{0x80, 0x80, 0x80, 0x80, 0x77}, 0); err == nil {
		t.Fatal("expected 5th byte 0x77 SLEB32 failure")
	}
	if _, _, err := DecodeULEB64([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02}, 0); err == nil {
		t.Fatal("expected 10th byte 0x02 ULEB64 failure")
	}
	if _, _, err := DecodeSLEB64([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, 0); err == nil {
		t.Fatal("expected 10th byte 0x01 SLEB64 failure")
	}
	if _, _, err := DecodeSLEB64([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x7E}, 0); err == nil {
		t.Fatal("expected 10th byte 0x7E SLEB64 failure")
	}
}

func TestRFC1951CanonicalCodesAndHUF1EdgeCases(t *testing.T) {
	// RFC 1951 §3.2.2 example
	lens := []uint8{3, 3, 3, 3, 3, 2, 4, 4}
	codes, err := BuildCanonicalCodes(lens, 15)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint32{0b010, 0b011, 0b100, 0b101, 0b110, 0b00, 0b1110, 0b1111}
	for i := range want {
		if codes[i] != want[i] {
			t.Fatalf("sym %d: got %b, want %b", i, codes[i], want[i])
		}
	}
	if _, err := BuildCanonicalCodes([]uint8{1, 1, 1}, 15); err == nil {
		t.Fatal("expected over-subscribed Kraft error")
	}

	// HUF1: empty, single-symbol 64KB, Fibonacci-frequency (>15-bit raw tree)
	var fib []byte
	a, b := 1, 1
	for s := 0; s < 22; s++ {
		for k := 0; k < a; k++ {
			fib = append(fib, byte(s))
		}
		a, b = b, a+b
	}
	payloads := [][]byte{
		nil,
		[]byte("X"),
		bytes.Repeat([]byte("A"), 65536),
		fib,
	}
	for idx, src := range payloads {
		var enc bytes.Buffer
		if err := EncodeHUF1(src, coreio.NewBufWriter(&enc)); err != nil {
			t.Fatalf("case %d EncodeHUF1: %v", idx, err)
		}
		if len(src) == 0 && enc.Len() != 12 {
			t.Fatalf("empty HUF1 len = %d, want 12", enc.Len())
		}
		var dec bytes.Buffer
		if err := DecodeHUF1(coreio.NewBufReader(bytes.NewReader(enc.Bytes())), coreio.NewBufWriter(&dec)); err != nil {
			t.Fatalf("case %d DecodeHUF1: %v", idx, err)
		}
		if !bytes.Equal(dec.Bytes(), src) {
			t.Fatalf("case %d round-trip mismatch (got %d bytes, want %d)", idx, dec.Len(), len(src))
		}
	}
}
