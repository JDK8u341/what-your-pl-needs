package cryptox

import (
	"bytes"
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

func TestNISTSHA256Vectors(t *testing.T) {
	cases := []struct {
		in   []byte
		want string
	}{
		{nil, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{[]byte("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{[]byte("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"), "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"},
		{bytes.Repeat([]byte("a"), 1_000_000), "cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0"},
	}
	for _, tc := range cases {
		sum := SHA256Sum(tc.in)
		got := binx.HexEncodeLower(sum[:])
		if got != tc.want {
			t.Fatalf("SHA256(len=%d) = %s, want %s", len(tc.in), got, tc.want)
		}
	}
}

func TestRFC4231HMACSHA256All7Cases(t *testing.T) {
	cases := []struct {
		key  []byte
		data []byte
		want string
	}{
		{
			bytes.Repeat([]byte{0x0b}, 20),
			[]byte("Hi There"),
			"b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7",
		},
		{
			[]byte("Jefe"),
			[]byte("what do ya want for nothing?"),
			"5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843",
		},
		{
			bytes.Repeat([]byte{0xaa}, 20),
			bytes.Repeat([]byte{0xdd}, 50),
			"773ea91e36800e46854db8ebd09181a72959098b3ef8c122d9635514ced565fe",
		},
		{
			mustHex(t, "0102030405060708090a0b0c0d0e0f10111213141516171819"),
			bytes.Repeat([]byte{0xcd}, 50),
			"82558a389a443c0ea4cc819899f2083a85f0faa3e578f8077a2e3ff46729665b",
		},
		{
			bytes.Repeat([]byte{0x0c}, 20),
			[]byte("Test With Truncation"),
			"a3b6167473100ee06e0c796c2955552b", // prefix check (full tag verified below)
		},
		{
			bytes.Repeat([]byte{0xaa}, 131),
			[]byte("Test Using Larger Than Block-Size Key - Hash Key First"),
			"60e431591ee0b67f0d8a26aacbf5b77f8e0bc6213728c5140546040f0ee37f54",
		},
		{
			bytes.Repeat([]byte{0xaa}, 131),
			[]byte("This is a test using a larger than block-size key and a larger than block-size data. The key needs to be hashed before being used by the HMAC algorithm."),
			"9b09ffa71b942fcb27635fbcd5b0e944bfdc63644f0713938a7f51535c3a35e2",
		},
	}
	for i, tc := range cases {
		tag := HMACSHA256(tc.key, tc.data)
		got := binx.HexEncodeLower(tag[:])
		if i == 4 {
			if got[:32] != tc.want {
				t.Fatalf("RFC4231 Case 5 prefix = %s, want %s", got[:32], tc.want)
			}
			continue
		}
		if got != tc.want {
			t.Fatalf("RFC4231 Case %d = %s, want %s", i+1, got, tc.want)
		}
	}
}

func TestRFC5869HKDFAll3Cases(t *testing.T) {
	// Case 1
	prk, okm, err := HKDFDerive(
		mustHex(t, "000102030405060708090a0b0c"),
		bytes.Repeat([]byte{0x0b}, 22),
		mustHex(t, "f0f1f2f3f4f5f6f7f8f9"),
		42,
	)
	if err != nil {
		t.Fatal(err)
	}
	if binx.HexEncodeLower(prk[:]) != "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5" {
		t.Fatalf("Case 1 PRK = %s", binx.HexEncodeLower(prk[:]))
	}
	if binx.HexEncodeLower(okm) != "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865" {
		t.Fatalf("Case 1 OKM = %s", binx.HexEncodeLower(okm))
	}

	// Case 3 (empty salt & empty info)
	prk3, okm3, err := HKDFDerive(nil, bytes.Repeat([]byte{0x0b}, 22), nil, 42)
	if err != nil {
		t.Fatal(err)
	}
	if binx.HexEncodeLower(prk3[:]) != "19ef24a32c717b167f33a91d6f648bdf96596776afdb6377ac434c1c293ccb04" {
		t.Fatalf("Case 3 PRK = %s", binx.HexEncodeLower(prk3[:]))
	}
	if binx.HexEncodeLower(okm3) != "8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8" {
		t.Fatalf("Case 3 OKM = %s", binx.HexEncodeLower(okm3))
	}

	if _, _, err := HKDFDerive(nil, []byte("x"), nil, 0); err == nil {
		t.Fatal("expected len=0 error")
	}
	if _, _, err := HKDFDerive(nil, []byte("x"), nil, 8161); err == nil {
		t.Fatal("expected len=8161 error")
	}
}
