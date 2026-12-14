package bigintx

import (
	"math/big"
	"strings"
	"testing"
)

func TestSignedDivModAndCryptoPrimes(t *testing.T) {
	// Euclidean vs Truncated signed divmod
	n7, _ := Parse("-7")
	p7, _ := Parse("7")
	p3, _ := Parse("3")
	n3, _ := Parse("-3")

	q, r, _ := DivMod(n7, p3)
	if q.String() != "-3" || r.String() != "2" {
		t.Fatalf("divmod -7 3 = %s %s, want -3 2", q, r)
	}
	q, r, _ = DivMod(n7, n3)
	if q.String() != "3" || r.String() != "2" {
		t.Fatalf("divmod -7 -3 = %s %s, want 3 2", q, r)
	}
	q, r, _ = DivMod(p7, n3)
	if q.String() != "-2" || r.String() != "1" {
		t.Fatalf("divmod 7 -3 = %s %s, want -2 1", q, r)
	}
	q, r, _ = TDivMod(n7, p3)
	if q.String() != "-2" || r.String() != "-1" {
		t.Fatalf("tdivmod -7 3 = %s %s, want -2 -1", q, r)
	}
	q, r, _ = TDivMod(n7, n3)
	if q.String() != "2" || r.String() != "-1" {
		t.Fatalf("tdivmod -7 -3 = %s %s, want 2 -1", q, r)
	}

	// Curve25519 prime 2^255 - 19 modular inverse & Fermat little theorem
	p25519 := Sub(Shl(One(), 255), FromInt64(19))
	a, _ := Parse("0x123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	inv, err := ModInv(a, p25519)
	if err != nil {
		t.Fatal(err)
	}
	prod, _ := Mod(Mul(a, inv), p25519)
	if prod.String() != "1" {
		t.Fatalf("a * inv mod p = %s, want 1", prod)
	}
	exp := Sub(p25519, FromInt64(2))
	fermat, err := PowMod(a, exp, p25519)
	if err != nil {
		t.Fatal(err)
	}
	if Cmp(fermat, inv) != 0 {
		t.Fatalf("Fermat powmod != ModInv")
	}
}

func TestKaratsubaAndKnuthD5000DigitsAgainstStdlib(t *testing.T) {
	sa := strings.Repeat("9876543210", 500) // 5000 digits
	sb := strings.Repeat("1234567897", 250) // 2500 digits

	a, err := Parse(sa)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(sb)
	if err != nil {
		t.Fatal(err)
	}

	ba, _ := new(big.Int).SetString(sa, 10)
	bb, _ := new(big.Int).SetString(sb, 10)

	gotMul := Mul(a, b)
	wantMul := new(big.Int).Mul(ba, bb)
	if gotMul.String() != wantMul.String() {
		t.Fatalf("5000-digit Karatsuba mul mismatch")
	}

	gotQ, gotR, err := DivMod(gotMul, b)
	if err != nil {
		t.Fatal(err)
	}
	if gotQ.String() != sa || gotR.String() != "0" {
		t.Fatalf("Knuth D exact division mismatch")
	}

	// Knuth D D6 add-back trigger (classic adversarial divisor 0x80000000_FFFFFFFF...)
	uHex := "0x7fffffff80000000000000000000000000000000"
	vHex := "0x80000000ffffffffffffffff"
	u, _ := Parse(uHex)
	v, _ := Parse(vHex)
	bu, _ := new(big.Int).SetString(uHex[2:], 16)
	bv, _ := new(big.Int).SetString(vHex[2:], 16)
	q2, r2, _ := DivMod(u, v)
	bq, br := new(big.Int).QuoRem(bu, bv, new(big.Int))
	if q2.String() != bq.String() || r2.String() != br.String() {
		t.Fatalf("Knuth D6 add-back mismatch: got (%s,%s), want (%s,%s)", q2, r2, bq, br)
	}
}
