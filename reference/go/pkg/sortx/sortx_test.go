package sortx

import (
	"math"
	"testing"
)

type taggedItem struct {
	key int
	seq int
}

func TestSortStableAndOrganPipe(t *testing.T) {
	const half = 10000
	items := make([]taggedItem, 0, half*2)
	for i := 0; i < half; i++ {
		items = append(items, taggedItem{key: i, seq: len(items)})
	}
	for i := half - 1; i >= 0; i-- {
		items = append(items, taggedItem{key: i, seq: len(items)})
	}

	cmp := func(a, b taggedItem) int {
		if a.key < b.key {
			return -1
		}
		if a.key > b.key {
			return 1
		}
		return 0
	}

	SortStable(items, cmp)

	if ok, bad := IsSorted(items, cmp, false); !ok {
		t.Fatalf("not sorted at index %d", bad)
	}
	if ok, _ := IsSorted(items, cmp, true); ok {
		t.Fatalf("expected strict IsSorted to fail on duplicate keys")
	}

	// Verify strict stability: for every key k, the two copies retain ascending seq order.
	for i := 0; i < len(items); i += 2 {
		if items[i].key != i/2 || items[i+1].key != i/2 {
			t.Fatalf("unexpected keys at %d: %+v %+v", i, items[i], items[i+1])
		}
		if items[i].seq >= items[i+1].seq {
			t.Fatalf("stability violated for key %d: seq %d >= %d", items[i].key, items[i].seq, items[i+1].seq)
		}
	}
}

func TestCompareFloatGeneral(t *testing.T) {
	vals := []float64{math.Inf(1), 3.14, 0.0, math.NaN(), math.Inf(-1), -1e5, math.Copysign(0, -1)}
	SortStable(vals, CompareFloatGeneral)
	if !math.IsNaN(vals[0]) {
		t.Fatalf("vals[0] = %v, want NaN", vals[0])
	}
	if !math.IsInf(vals[1], -1) {
		t.Fatalf("vals[1] = %v, want -Inf", vals[1])
	}
	if vals[2] != -1e5 {
		t.Fatalf("vals[2] = %v, want -1e5", vals[2])
	}
	if vals[3] != 0 || vals[4] != 0 {
		t.Fatalf("expected zeros at 3..4, got %v %v", vals[3], vals[4])
	}
	// Stability between +0.0 (appeared earlier) and -0.0 (appeared later):
	if math.Signbit(vals[3]) || !math.Signbit(vals[4]) {
		t.Fatalf("stability between +0.0 and -0.0 not preserved")
	}
	if vals[5] != 3.14 || !math.IsInf(vals[6], 1) {
		t.Fatalf("vals[5..6] = %v %v", vals[5], vals[6])
	}
}
