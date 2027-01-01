package suites

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Check the actual registered cases rather than a second table of intended
// budgets. Case order is unambiguous for #53 and #61 (the two multirow tables).
func TestPublishedStressBounds51Through100(t *testing.T) {
	rss := regexp.MustCompile("M_base \\+ ([0-9]+) MiB")
	timeout := regexp.MustCompile("timeout `?([0-9]+)s")
	ratio := regexp.MustCompile("ScalingRatio <= ([0-9]+(?:\\.[0-9]+)?)")
	for _, s := range DefaultRegistry().All() {
		if s.ID < 51 || s.ID > 100 {
			continue
		}
		t.Run(fmt.Sprintf("%02d-%s", s.ID, s.Slug), func(t *testing.T) {
			spec, err := os.ReadFile(filepath.Join("..", "..", "..", "challenges", fmt.Sprintf("%02d-%s", s.ID, s.Slug), "SPEC.md"))
			if err != nil {
				t.Fatal(err)
			}
			var rows []string
			for _, l := range strings.Split(string(spec), "\n") {
				if strings.HasPrefix(l, "| `stress_") && rss.MatchString(l) {
					rows = append(rows, l)
				}
			}
			var cases []TestCase
			for _, tc := range s.Cases() {
				if tc.Category == CategoryStress {
					cases = append(cases, tc)
				}
			}
			if len(rows) == 0 || len(rows) != len(cases) {
				t.Fatalf("Gate 2 rows: SPEC %d, runner %d", len(rows), len(cases))
			}
			for i, r := range rows {
				tc := cases[i]
				n, _ := strconv.ParseUint(rss.FindStringSubmatch(r)[1], 10, 64)
				if tc.Stress == nil {
					t.Fatal("missing StressSpec")
				}
				if tc.Stress.MaxWorkingRSSBytes != n<<20 || (tc.MaxWorkingRSSBytes != 0 && tc.MaxWorkingRSSBytes != n<<20) {
					t.Errorf("%s: RSS not %d MiB", tc.Name, n)
				}
				if m := timeout.FindStringSubmatch(r); m != nil {
					d, _ := strconv.Atoi(m[1])
					if tc.Timeout != time.Duration(d)*time.Second {
						t.Errorf("%s: timeout %s, want %ds", tc.Name, tc.Timeout, d)
					}
				}
				m := ratio.FindStringSubmatch(r)
				if m != nil {
					f, _ := strconv.ParseFloat(m[1], 64)
					if tc.Stress.Scaling == nil || tc.Stress.Scaling.MaxRatio != f {
						t.Errorf("%s: ratio not %g", tc.Name, f)
					}
				} else if tc.Stress.Scaling != nil {
					t.Errorf("%s: undocumented scaling limit", tc.Name)
				}
			}
		})
	}
}
