package harness

import (
	"strings"
	"testing"
)

func TestRSSQualificationUsesCertifiedIntervals(t *testing.T) {
	const mib = 1 << 20
	if rssLower(96, 95) != 96 || rssLower(96, 96) != 0 || rssLower(96, 97) != 0 {
		t.Fatal("pre-exec bound comparison is not strict")
	}
	// Calibration median is somewhere in 0–3 MiB. A 16 MiB budget
	// gives provably safe at <=16; provably too much at >19; between is unclear.
	zero := uint64(0)
	b := Baseline{MBaseBytes: 3 * mib, MBaseLowerBytes: &zero}
	for _, tc := range []struct {
		name          string
		lo, hi        uint64
		want          string
		indeterminate bool
	}{
		{"all feasible", 15 * mib, 16 * mib, "", false},
		{"straddles budget", 18 * mib, 18 * mib, "indeterminate", true},
		{"target floor ambiguous", 0, 20 * mib, "indeterminate", true},
		{"definite violation", 20 * mib, 21 * mib, "exceeded ceiling", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c CaseResult
			setCaseRSS(&c, tc.hi, tc.lo, b)
			msg := checkRSS(&c, b, 16*mib)
			if (tc.want == "" && msg != "") || (tc.want != "" && !strings.Contains(msg, tc.want)) || c.RSSIndeterminate != tc.indeterminate {
				t.Fatalf("qualification: %+v message=%q want=%q", c, msg, tc.want)
			}
		})
	}
}
