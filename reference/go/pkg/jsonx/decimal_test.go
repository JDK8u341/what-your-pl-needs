package jsonx

import "testing"

func TestExactDecimalEqualityAndOrdering(t *testing.T) {
	eqCases := [][2]string{
		{"0", "-0"},
		{"0", "0.0"},
		{"-0.0", "0e9223372036854775808"},
		{"0.000e-9223372036854775809", "0"},
		{"1", "1.0"},
		{"1", "1e0"},
		{"100", "1e2"},
		{"1e9223372036854775808", "10e9223372036854775807"},
		{"1e-9223372036854775808", "0.1e-9223372036854775807"},
		{"1e999999999999999999999999999", "100e999999999999999999999999997"},
		{"-1.500", "-15e-1"},
	}
	for _, tc := range eqCases {
		if !EqualDecimal(tc[0], tc[1]) {
			t.Errorf("EqualDecimal(%q, %q) = false, want true", tc[0], tc[1])
		}
		if got := CompareDecimal(tc[0], tc[1]); got != 0 {
			t.Errorf("CompareDecimal(%q, %q) = %d, want 0", tc[0], tc[1], got)
		}
		ca := ParseExactDecimal(tc[0]).CanonicalString()
		cb := ParseExactDecimal(tc[1]).CanonicalString()
		if ca != cb {
			t.Errorf("CanonicalString(%q)=%q != CanonicalString(%q)=%q", tc[0], ca, tc[1], cb)
		}
	}

	ltCases := [][2]string{
		{"-1e400", "-9007199254740993"},
		{"-9007199254740993", "-9007199254740992"},
		{"-1e-400", "0"},
		{"0", "1e-9223372036854775808"},
		{"0", "1e-400"},
		{"1e-9223372036854775808", "1"},
		{"1", "1e9223372036854775808"},
		{"1.199", "1.2"},
		{"1.2", "1.20001"},
		{"9007199254740992", "9007199254740993"},
		{"9007199254740993", "1e400"},
		{"1e400", "1e9223372036854775808"},
		{"1e9223372036854775807", "1e9223372036854775808"},
	}
	for _, tc := range ltCases {
		if EqualDecimal(tc[0], tc[1]) {
			t.Errorf("EqualDecimal(%q, %q) = true, want false", tc[0], tc[1])
		}
		if got := CompareDecimal(tc[0], tc[1]); got >= 0 {
			t.Errorf("CompareDecimal(%q, %q) = %d, want < 0", tc[0], tc[1], got)
		}
		if got := CompareDecimal(tc[1], tc[0]); got <= 0 {
			t.Errorf("CompareDecimal(%q, %q) = %d, want > 0", tc[1], tc[0], got)
		}
	}
}

func TestExactDecimalIsIntegerAndMultipleOf(t *testing.T) {
	intCases := []struct {
		raw  string
		want bool
	}{
		{"0", true},
		{"-0.0", true},
		{"1.0", true},
		{"9007199254740993", true},
		{"1e400", true},
		{"1e9223372036854775808", true},
		{"0.1", false},
		{"1.5", false},
		{"1e-1", false},
		{"1e-400", false},
		{"1e-9223372036854775808", false},
	}
	for _, tc := range intCases {
		if got := ParseExactDecimal(tc.raw).IsInteger(); got != tc.want {
			t.Errorf("IsInteger(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	multCases := []struct {
		inst string
		mult string
		want bool
	}{
		{"0", "0.1", true},
		{"0.3", "0.1", true},
		{"0.35", "0.1", false},
		{"10", "2.5", true},
		{"9007199254740992", "2", true},
		{"9007199254740993", "2", false},
		{"1e400", "5", true},
		{"1e400", "25", true},
		{"1e400", "3", false},
		{"1e9223372036854775808", "5", true},
		{"1e9223372036854775808", "7", false},
		// >18-digit divisor fallback
		{"20000000000000000002", "10000000000000000001", true},
		{"20000000000000000003", "10000000000000000001", false},
		{"100000000000000000010", "10000000000000000001", true},
		{"10000000000000000001e50", "10000000000000000001", true},
		{"10000000000000000002e50", "10000000000000000001", false},
	}
	for _, tc := range multCases {
		if got := IsMultipleOfDecimal(tc.inst, tc.mult); got != tc.want {
			t.Errorf("IsMultipleOfDecimal(%q, %q) = %v, want %v", tc.inst, tc.mult, got, tc.want)
		}
	}
}
