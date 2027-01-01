package sheetx

import "testing"

// TestChallengerSheetIFCycleRecovery probes dynamic cycle recovery when
// `B1 = IF(A1>0, C1, 5)` / `C1 = B1` (or self-cycle `D = IF(A1>0, D, 5)`)
// initially evaluates to `#CYCLE!` while A1=1, and then A1 flips `1 -> -1`.
// Even though the old dependency graph has a cycle edge on the untaken branch,
// re-evaluating B1/D must switch to the else-branch `5` and recover from `#CYCLE!`.
func TestChallengerSheetIFCycleRecovery(t *testing.T) {
	// Case 1: Self-referential conditional `D1 = =IF(A1>0, D1, 5)`
	wb1 := NewWorkbook()
	_, _ = wb1.SetCell("A1", "1")
	_, _ = wb1.SetCell("D1", "=IF(A1>0, D1, 5)")
	v1, _ := wb1.GetCell("D1")
	if v1.Kind != ValError || v1.Err != "#CYCLE!" {
		t.Fatalf("initial D1 with A1=1 got %+v, want #CYCLE!", v1)
	}
	_, _ = wb1.SetCell("A1", "-1")
	v2, _ := wb1.GetCell("D1")
	if v2.Kind != ValNumber || v2.Num != 5 {
		t.Fatalf("D1 after A1 flips 1 -> -1 got %+v, want 5 (stuck in stale #CYCLE!)", v2)
	}

	// Case 2: Mutual conditional cycle `B1 = =IF(A1>0, C1, 5)`, `C1 = =B1`
	wb2 := NewWorkbook()
	_, _ = wb2.SetCell("A1", "1")
	_, _ = wb2.SetCell("B1", "=IF(A1>0, C1, 5)")
	_, _ = wb2.SetCell("C1", "=B1")
	vb1, _ := wb2.GetCell("B1")
	vc1, _ := wb2.GetCell("C1")
	if vb1.Err != "#CYCLE!" || vc1.Err != "#CYCLE!" {
		t.Fatalf("initial B1/C1 with A1=1 got %+v / %+v, want #CYCLE!", vb1, vc1)
	}
	_, _ = wb2.SetCell("A1", "-1")
	vb2, _ := wb2.GetCell("B1")
	vc2, _ := wb2.GetCell("C1")
	if vb2.Kind != ValNumber || vb2.Num != 5 || vc2.Kind != ValNumber || vc2.Num != 5 {
		t.Fatalf("B1/C1 after A1 flips 1 -> -1 got %+v / %+v, want 5 / 5", vb2, vc2)
	}
}
