package binx

import (
	"bytes"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestRFC4648Sec10Vectors(t *testing.T) {
	inputs := []string{"", "f", "fo", "foo", "foob", "fooba", "foobar"}
	hexWant := []string{"", "66", "666F", "666F6F", "666F6F62", "666F6F6261", "666F6F626172"}
	b32Want := []string{"", "MY======", "MZXQ====", "MZXW6===", "MZXW6YQ=", "MZXW6YTB", "MZXW6YTBOI======"}
	b32HexWant := []string{"", "CO======", "CPNG====", "CPNMU===", "CPNMUOG=", "CPNMUOJ1", "CPNMUOJ1E8======"}
	b64Want := []string{"", "Zg==", "Zm8=", "Zm9v", "Zm9vYg==", "Zm9vYmE=", "Zm9vYmFy"}

	for i, s := range inputs {
		raw := []byte(s)
		if got := HexEncodeUpper(raw); got != hexWant[i] {
			t.Fatalf("hex(%q) = %q, want %q", s, got, hexWant[i])
		}
		if dec, err := HexDecode(hexWant[i], false); err != nil || string(dec) != s {
			t.Fatalf("hex decode(%q) = (%q, %v)", hexWant[i], dec, err)
		}
		if got := Base32Encode(raw, false, false); got != b32Want[i] {
			t.Fatalf("b32(%q) = %q, want %q", s, got, b32Want[i])
		}
		if dec, err := Base32Decode([]byte(b32Want[i]), false, false, false); err != nil || string(dec) != s {
			t.Fatalf("b32 decode(%q) = (%q, %v)", b32Want[i], dec, err)
		}
		if got := Base32Encode(raw, true, false); got != b32HexWant[i] {
			t.Fatalf("b32hex(%q) = %q, want %q", s, got, b32HexWant[i])
		}
		if dec, err := Base32Decode([]byte(b32HexWant[i]), true, false, false); err != nil || string(dec) != s {
			t.Fatalf("b32hex decode(%q) = (%q, %v)", b32HexWant[i], dec, err)
		}
		if got := Base64Encode(raw, false, false); got != b64Want[i] {
			t.Fatalf("b64(%q) = %q, want %q", s, got, b64Want[i])
		}
		if dec, err := Base64Decode([]byte(b64Want[i]), false, false, false); err != nil || string(dec) != s {
			t.Fatalf("b64 decode(%q) = (%q, %v)", b64Want[i], dec, err)
		}
	}
}

func TestNonCanonicalPadBitsRejected(t *testing.T) {
	badB64 := []struct {
		in    string
		noPad bool
	}{
		{"Zh==", false},
		{"Zm9=", false},
		{"Zh", true},
		{"Zm9", true},
		{"Zg==Zg==", false},
		{"====", false},
		{"Z===", false},
		{"Zg==", true},
		{"A", true},
		{"Zg", false},
	}
	for _, tc := range badB64 {
		if _, err := Base64Decode([]byte(tc.in), false, tc.noPad, false); err == nil {
			t.Fatalf("expected Base64Decode(%q, noPad=%v) to fail", tc.in, tc.noPad)
		}
	}

	badB32 := []struct {
		in    string
		noPad bool
	}{
		{"MN======", false}, // non-zero low 2 bits
		{"my======", false}, // lowercase
		{"MY======MY======", false},
		{"========", false},
		{"MZX=====", false}, // 5 pads invalid
		{"MY", false},       // missing pad
		{"MY======", true},  // pad in noPad
		{"MZX", true},       // mod 8 == 3 invalid
	}
	for _, tc := range badB32 {
		if _, err := Base32Decode([]byte(tc.in), false, tc.noPad, false); err == nil {
			t.Fatalf("expected Base32Decode(%q, noPad=%v) to fail", tc.in, tc.noPad)
		}
	}
}

func TestAll256BytesAndHexdump(t *testing.T) {
	all := make([]byte, 256)
	for i := 0; i < 256; i++ {
		all[i] = byte(i)
	}
	for _, urlSafe := range []bool{false, true} {
		for _, noPad := range []bool{false, true} {
			enc := Base64Encode(all, urlSafe, noPad)
			dec, err := Base64Decode([]byte(enc), urlSafe, noPad, false)
			if err != nil || !bytes.Equal(dec, all) {
				t.Fatalf("b64 roundtrip failed (url=%v noPad=%v): err=%v", urlSafe, noPad, err)
			}
		}
	}

	var out bytes.Buffer
	err := Hexdump(coreio.NewBufReader(bytes.NewReader([]byte("Hi\x00\xff!"))), coreio.NewBufWriter(&out), 8)
	if err != nil {
		t.Fatalf("Hexdump error: %v", err)
	}
	want := "00000000  48 69 00 ff 21           |Hi..!|\n"
	if out.String() != want {
		t.Fatalf("Hexdump mismatch:\ngot:  %q\nwant: %q", out.String(), want)
	}
}
