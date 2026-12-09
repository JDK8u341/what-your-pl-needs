package numx

import (
	"math"
	"testing"
)

func TestWelfordCancellationAndKahanSmallOnLarge(t *testing.T) {
	// 10,000 values 1e9 + {1, 2, 3, 4}: sample variance = 12500 / 9999 = 1.25012501250125...
	st := NewOnlineStats()
	for i := 0; i < 2500; i++ {
		st.Update(1e9 + 1)
		st.Update(1e9 + 2)
		st.Update(1e9 + 3)
		st.Update(1e9 + 4)
	}
	wantVar := 12500.0 / 9999.0
	if math.Abs(st.Variance()-wantVar) > 1e-10 {
		t.Fatalf("Welford variance = %.15f, want %.15f", st.Variance(), wantVar)
	}

	// Kahan/Neumaier: 1e16 + 100,000 * 1.0 - 1e16 == 100000
	ks := NewOnlineStats()
	ks.Update(1e16)
	for i := 0; i < 100000; i++ {
		ks.Update(1.0)
	}
	ks.Update(-1e16)
	if math.Abs(ks.Sum()-100000.0) > 1e-9 {
		t.Fatalf("Kahan sum = %.15g, want 100000", ks.Sum())
	}
}

func TestDecimal64HalfEvenAndOverflow(t *testing.T) {
	// 1,000 * 0.10 + 1,000 * 0.20 == exact 300.00
	var total int64
	for i := 0; i < 1000; i++ {
		d1, err := ParseDecimal64("0.10", 2)
		if err != nil {
			t.Fatal(err)
		}
		d2, err := ParseDecimal64("0.20", 2)
		if err != nil {
			t.Fatal(err)
		}
		total, err = CheckedAdd(total, d1.Scaled)
		if err != nil {
			t.Fatal(err)
		}
		total, err = CheckedAdd(total, d2.Scaled)
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := FormatDecimal64(total, 2); got != "300.00" {
		t.Fatalf("penny exact sum = %q, want 300.00", got)
	}

	// Banker's rounding ties for --scale 2 --rate-bps 500:
	// 0.10 -> 0.00, 0.30 -> 0.02, 0.50 -> 0.02, -0.30 -> -0.02
	tieCases := [][2]string{
		{"0.10", "0.00"},
		{"0.30", "0.02"},
		{"0.50", "0.02"},
		{"-0.30", "-0.02"},
		{"-0.10", "0.00"},
		{"-0.50", "-0.02"},
	}
	for _, tc := range tieCases {
		d, err := ParseDecimal64(tc[0], 2)
		if err != nil {
			t.Fatal(err)
		}
		tax, err := MulDivHalfEven(d.Scaled, 500, 10000)
		if err != nil {
			t.Fatal(err)
		}
		if got := FormatDecimal64(tax, 2); got != tc[1] {
			t.Fatalf("HALF_EVEN(%s * 5%%) = %q, want %q", tc[0], got, tc[1])
		}
	}

	// Overflow detection:
	dBig, err := ParseDecimal64("90000000000000000.00", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckedAdd(dBig.Scaled, dBig.Scaled); err == nil {
		t.Fatalf("expected int64 overflow error")
	}

	// Bad scale/syntax:
	for _, bad := range []string{"1.234", "1e2", ".", "", "+", "-"} {
		if _, err := ParseDecimal64(bad, 2); err == nil {
			t.Fatalf("expected ParseDecimal64(%q, 2) to fail", bad)
		}
	}
}
