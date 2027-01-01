package sheetx

import (
	"fmt"
	"strings"
	"testing"
)

func TestDiamond40EarlyCutoffAndCycles(t *testing.T) {
	wb := NewWorkbook()
	_, _ = wb.SetCell("A1", "5")
	_, _ = wb.SetCell("B1", "=IF(A1>0, 1, 0)")
	prev := "B1"
	for i := 1; i <= 500; i++ {
		ref := fmt.Sprintf("C%d", i)
		_, _ = wb.SetCell(ref, "="+prev+"+1")
		prev = ref
	}

	// Change A1 from 5 to 6 -> B1 stays 1 -> Early Cutoff skips all 500 C1..C500!
	m, err := wb.SetCell("A1", "6")
	if err != nil {
		t.Fatal(err)
	}
	if m.RecalcCount != 1 || m.EarlyCutoffs != 500 {
		t.Fatalf("Early Cutoff failed: got recalc=%d cutoffs=%d, want recalc=1 cutoffs=500", m.RecalcCount, m.EarlyCutoffs)
	}

	// Flip A1 to -1 -> B1 becomes 0, C500 becomes 500
	m2, err := wb.SetCell("A1", "-1")
	if err != nil {
		t.Fatal(err)
	}
	if m2.RecalcCount != 501 {
		t.Fatalf("expected 501 recalcs on value change, got %d", m2.RecalcCount)
	}
	v500, _ := wb.GetCell("C500")
	if v500.Kind != ValNumber || v500.Num != 500 {
		t.Fatalf("C500 = %+v, want 500", v500)
	}

	// 40-layer diamond dependency chain: A0 -> (A1, B1) -> ... -> A40
	dwb := NewWorkbook()
	_, _ = dwb.SetCell("D1", "1")
	for layer := 2; layer <= 40; layer++ {
		pA := fmt.Sprintf("D%d", layer-1)
		pB := fmt.Sprintf("E%d", layer-1)
		if layer == 2 {
			_, _ = dwb.SetCell("D2", "=D1+1")
			_, _ = dwb.SetCell("E2", "=D1+1")
		} else {
			_, _ = dwb.SetCell(fmt.Sprintf("D%d", layer), fmt.Sprintf("=(%s+%s)/2", pA, pB))
			_, _ = dwb.SetCell(fmt.Sprintf("E%d", layer), fmt.Sprintf("=(%s+%s)/2", pA, pB))
		}
	}
	dm, _ := dwb.SetCell("D1", "10")
	if dm.RecalcCount > 80 {
		t.Fatalf("diamond recalc count %d > 80", dm.RecalcCount)
	}
	v40, _ := dwb.GetCell("D40")
	if v40.Kind != ValNumber || v40.Num != 11 {
		t.Fatalf("D40 = %+v, want 11", v40)
	}

	// Dynamic cycle introduction & recovery
	cwb := NewWorkbook()
	_, _ = cwb.SetCell("A1", "1")
	_, _ = cwb.SetCell("B1", "=A1+1")
	_, _ = cwb.SetCell("C1", "=B1+1")
	_, _ = cwb.SetCell("A1", "=C1+1")
	va, _ := cwb.GetCell("A1")
	vb, _ := cwb.GetCell("B1")
	vc, _ := cwb.GetCell("C1")
	if va.Err != "#CYCLE!" || vb.Err != "#CYCLE!" || vc.Err != "#CYCLE!" {
		t.Fatalf("expected #CYCLE! on A1/B1/C1, got %+v %+v %+v", va, vb, vc)
	}
	// Break cycle
	_, _ = cwb.SetCell("A1", "10")
	vc2, _ := cwb.GetCell("C1")
	if vc2.Kind != ValNumber || vc2.Num != 12 {
		t.Fatalf("expected C1=12 after breaking cycle, got %+v", vc2)
	}
	_ = strings.Builder{}
}

func TestSheetIFCycleRecovery(t *testing.T) {
	// 1. Self-referential IF cycle: D1 = IF(A1>0, D1, 5)
	wb := NewWorkbook()
	_, _ = wb.SetCell("A1", "1")
	_, _ = wb.SetCell("D1", "=IF(A1>0, D1, 5)")
	_, _ = wb.SetCell("E1", "=D1+1")
	vd, _ := wb.GetCell("D1")
	ve, _ := wb.GetCell("E1")
	if vd.Kind != ValError || vd.Err != "#CYCLE!" || ve.Kind != ValError || ve.Err != "#CYCLE!" {
		t.Fatalf("expected #CYCLE! when A1=1, got D1=%+v E1=%+v", vd, ve)
	}

	// Changing A1 to -1 must recover D1 to 5 and E1 to 6 cleanly.
	if _, err := wb.SetCell("A1", "-1"); err != nil {
		t.Fatal(err)
	}
	vd2, _ := wb.GetCell("D1")
	ve2, _ := wb.GetCell("E1")
	if vd2.Kind != ValNumber || vd2.Num != 5 || ve2.Kind != ValNumber || ve2.Num != 6 {
		t.Fatalf("expected recovery D1=5 E1=6 when A1=-1, got D1=%+v E1=%+v", vd2, ve2)
	}

	// 2. Mutual IF cycle: B1 = IF(A1>0, C1, 5), C1 = B1
	wb2 := NewWorkbook()
	_, _ = wb2.SetCell("A1", "1")
	_, _ = wb2.SetCell("B1", "=IF(A1>0, C1, 5)")
	_, _ = wb2.SetCell("C1", "=B1")
	vb1, _ := wb2.GetCell("B1")
	vc1, _ := wb2.GetCell("C1")
	if vb1.Err != "#CYCLE!" || vc1.Err != "#CYCLE!" {
		t.Fatalf("expected mutual #CYCLE!, got B1=%+v C1=%+v", vb1, vc1)
	}
	_, _ = wb2.SetCell("A1", "-1")
	vb2, _ := wb2.GetCell("B1")
	vc2, _ := wb2.GetCell("C1")
	if vb2.Kind != ValNumber || vb2.Num != 5 || vc2.Kind != ValNumber || vc2.Num != 5 {
		t.Fatalf("expected mutual recovery B1=5 C1=5, got B1=%+v C1=%+v", vb2, vc2)
	}
}
