package suites

import "testing"

func TestTransferBalanceRejectsMissingAndInvalidReads(t *testing.T) {
	for _, m := range []map[string]any{
		nil,
		{"found": false},
		{"found": true},
		{"found": false, "value": float64(0)},
		{"found": true, "value": "0"},
		{"found": true, "value": float64(0.5)},
	} {
		if n, ok := s70Balance(m); ok {
			t.Fatalf("invalid read accepted as %d: %v", n, m)
		}
	}
	for _, want := range []int64{-10, 0, 990} {
		if got, ok := s70Balance(map[string]any{"found": true, "value": float64(want)}); !ok || got != want {
			t.Fatalf("valid read %d rejected: %d %v", want, got, ok)
		}
	}
}
