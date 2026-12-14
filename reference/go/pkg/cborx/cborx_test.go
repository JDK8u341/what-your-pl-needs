package cborx

import (
	"math"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := binx.HexDecode(s, true)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

func TestRFC8949Float16Codec(t *testing.T) {
	vecs := []struct {
		hex  string
		want float64
		negZ bool
		nan  bool
	}{
		{"f90000", 0.0, false, false},
		{"f98000", 0.0, true, false},
		{"f93e00", 1.5, false, false},
		{"f97bff", 65504.0, false, false},
		{"f90001", 5.960464477539063e-8, false, false},
		{"f9c400", -4.0, false, false},
		{"f97c00", math.Inf(1), false, false},
		{"f9fc00", math.Inf(-1), false, false},
		{"f97e00", 0, false, true},
	}
	for _, tc := range vecs {
		v, err := Decode(mustHex(t, tc.hex))
		if err != nil {
			t.Fatalf("Decode(%s): %v", tc.hex, err)
		}
		if v.Kind != KindFloat || v.FloatBits != 16 {
			t.Fatalf("Decode(%s) kind=%v bits=%d", tc.hex, v.Kind, v.FloatBits)
		}
		if tc.nan {
			if !math.IsNaN(v.Float) {
				t.Fatalf("Decode(%s) = %v, want NaN", tc.hex, v.Float)
			}
		} else if tc.negZ {
			if v.Float != 0 || !math.Signbit(v.Float) {
				t.Fatalf("Decode(%s) = %v, want -0.0", tc.hex, v.Float)
			}
		} else if v.Float != tc.want {
			t.Fatalf("Decode(%s) = %g, want %g", tc.hex, v.Float, tc.want)
		}
		enc, err := EncodeCanonical(v)
		if err != nil {
			t.Fatalf("EncodeCanonical(%s): %v", tc.hex, err)
		}
		if binx.HexEncodeLower(enc) != tc.hex {
			t.Fatalf("EncodeCanonical(%s) = %s", tc.hex, binx.HexEncodeLower(enc))
		}
	}
}

func TestRFC8949CanonicalSortAndMalformed(t *testing.T) {
	// RFC 8949 §4.2.1 bytewise map key sort
	m := &Value{
		Kind: KindMap,
		Map: []MapPair{
			{&Value{Kind: KindBool, Bool: false}, &Value{Kind: KindUint, Uint: 1}},
			{&Value{Kind: KindArray, Array: []*Value{{Kind: KindNint, Uint: 0}}}, &Value{Kind: KindUint, Uint: 2}},
			{&Value{Kind: KindArray, Array: []*Value{{Kind: KindUint, Uint: 100}}}, &Value{Kind: KindUint, Uint: 3}},
			{&Value{Kind: KindText, Text: "aa"}, &Value{Kind: KindUint, Uint: 4}},
			{&Value{Kind: KindText, Text: "z"}, &Value{Kind: KindUint, Uint: 5}},
			{&Value{Kind: KindNint, Uint: 0}, &Value{Kind: KindUint, Uint: 6}},
			{&Value{Kind: KindUint, Uint: 100}, &Value{Kind: KindUint, Uint: 7}},
			{&Value{Kind: KindUint, Uint: 10}, &Value{Kind: KindUint, Uint: 8}},
		},
	}
	raw, err := EncodeCanonical(m)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Expected key order: 10, 100, -1, "z", "aa", [100], [-1], false
	if dec.Map[0].Val.Uint != 8 || dec.Map[1].Val.Uint != 7 || dec.Map[2].Val.Uint != 6 ||
		dec.Map[3].Val.Uint != 5 || dec.Map[4].Val.Uint != 4 || dec.Map[5].Val.Uint != 3 ||
		dec.Map[6].Val.Uint != 2 || dec.Map[7].Val.Uint != 1 {
		t.Fatalf("unexpected canonical map key sort order")
	}

	// Length bombs & malformed payloads
	badHex := []string{
		"5bffffffffffffffff",
		"9bffffffffffffffff",
		"bbffffffffffffffff",
		"f818",
		"1c",
		"ff",
		"62c0af", // invalid UTF-8
		"0000",   // trailing byte
		"bf01ff", // odd indefinite map
	}
	for _, bh := range badHex {
		if _, err := Decode(mustHex(t, bh)); err == nil {
			t.Fatalf("expected Decode(%s) to fail", bh)
		}
	}
}
