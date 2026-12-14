package crcx

import "testing"

func TestCanonicalCheckValues(t *testing.T) {
	if got := FormatHex32(SumCRC32(nil)); got != "00000000" {
		t.Fatalf("crc32('') = %s, want 00000000", got)
	}
	if got := FormatHex32(SumCRC32([]byte("123456789"))); got != "cbf43926" {
		t.Fatalf("crc32('123456789') = %s, want cbf43926", got)
	}
	if got := FormatHex32(SumCRC32C(nil)); got != "00000000" {
		t.Fatalf("crc32c('') = %s, want 00000000", got)
	}
	if got := FormatHex32(SumCRC32C([]byte("123456789"))); got != "e3069283" {
		t.Fatalf("crc32c('123456789') = %s, want e3069283", got)
	}
	if got := FormatHex32(SumAdler32(nil)); got != "00000001" {
		t.Fatalf("adler32('') = %s, want 00000001", got)
	}
	if got := FormatHex32(SumAdler32([]byte("123456789"))); got != "091e01de" {
		t.Fatalf("adler32('123456789') = %s, want 091e01de", got)
	}
	if got := FormatHex32(SumAdler32([]byte("Wikipedia"))); got != "11e60398" {
		t.Fatalf("adler32('Wikipedia') = %s, want 11e60398", got)
	}
}

func TestIncrementalChunkBoundaryEquivalence(t *testing.T) {
	blob := make([]byte, 20000)
	for i := range blob {
		blob[i] = byte((i*37 + 13) & 0xFF)
	}
	// Crosses NMAX=5552 multiple times; split at odd chunk sizes.
	for _, pair := range []struct {
		name string
		h1   Hasher
		h2   Hasher
	}{
		{"crc32", NewCRC32(), NewCRC32()},
		{"crc32c", NewCRC32C(), NewCRC32C()},
		{"adler32", NewAdler32(), NewAdler32()},
	} {
		pair.h1.Update(blob)
		for pos := 0; pos < len(blob); {
			step := 173
			if pos+step > len(blob) {
				step = len(blob) - pos
			}
			pair.h2.Update(blob[pos : pos+step])
			pos += step
		}
		if pair.h1.Final() != pair.h2.Final() {
			t.Fatalf("%s chunk boundary mismatch: %08x vs %08x", pair.name, pair.h1.Final(), pair.h2.Final())
		}
	}
}
