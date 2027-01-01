package benchx

import (
	"bytes"
	"math"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/xmlx"
)

func TestBenchStatsQuantilesIQRAndJUnitXML(t *testing.T) {
	samples := []float64{10, 12, 11, 13, 12, 14, 100}
	st := ComputeStats(samples)
	if st.Count != 7 || st.Outliers != 1 || st.FilteredCount != 6 {
		t.Fatalf("unexpected outlier counts: %+v", st)
	}
	if math.Abs(st.MedianUS-12.0) > 1e-9 || math.Abs(st.MeanUS-24.5714285714) > 1e-6 {
		t.Fatalf("unexpected median/mean: %+v", st)
	}
	reg := CompareBaseline(st, 10.0, 15.0)
	if !reg.Regressed || math.Abs(reg.RegressionPct-20.0) > 1e-9 {
		t.Fatalf("expected regression at +20%%: %+v", reg)
	}

	rep := SuiteReport{
		Name:   `suite&<1>`,
		Total:  3,
		Passed: 1,
		Failed: 1,
		Skipped: 1,
		Cases: []CaseResult{
			{Name: "pass", Status: "passed", DurationMS: 12, Stdout: "ok"},
			{Name: `fail<"&'>`, Status: "failed", DurationMS: 5, Message: "bad<1>", Stdout: "a&b\x01c"},
			{Name: "skip", Status: "skipped", DurationMS: 1},
		},
	}
	xmlBytes := FormatJUnitXML(rep)
	pp := xmlx.NewPullParser(coreio.NewBufReader(bytes.NewReader(xmlBytes)), xmlx.Options{})
	for {
		_, eof, err := pp.NextEvent()
		if err != nil {
			t.Fatalf("generated JUnit XML invalid: %v\n%s", err, string(xmlBytes))
		}
		if eof {
			break
		}
	}
}
