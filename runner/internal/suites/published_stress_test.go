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

// Read the published Gate 2 rows and compare each exact case ID against
// the registered executable suite. Row order, split test cases, and omitted
// or added thresholds cannot silently hide drift.
func TestPublishedStressBoundsAll100(t *testing.T) {
	rss := regexp.MustCompile("M_base \\+ ([0-9]+) MiB")
	timeout := regexp.MustCompile("(?:timeout `?|wall time `<= )([0-9]+)s")
	ratio := regexp.MustCompile("ScalingRatio <= ([0-9]+(?:\\.[0-9]+)?)")
	for _, s := range DefaultRegistry().All() {
		t.Run(fmt.Sprintf("%02d-%s", s.ID, s.Slug), func(t *testing.T) {
			spec, err := os.ReadFile(filepath.Join("..", "..", "..", "challenges", fmt.Sprintf("%02d-%s", s.ID, s.Slug), "SPEC.md"))
			if err != nil {
				t.Fatal(err)
			}
			rows := map[string]string{}
			inGate2 := false
			for _, l := range strings.Split(string(spec), "\n") {
				if strings.HasPrefix(l, "### Gate 2") {
					inGate2 = true
					continue
				}
				if inGate2 && (strings.HasPrefix(l, "---") || strings.HasPrefix(l, "## ")) {
					break
				}
				if !inGate2 || !strings.HasPrefix(l, "| "+string(rune(96))+"stress_") {
					continue
				}
				// The Workload may contain vertical bars; the pass threshold
				// is the penultimate Markdown cell.
				cells := strings.Split(strings.TrimSuffix(l, " |"), " | ")
				if len(cells) < 4 {
					t.Fatalf("malformed Gate 2 row: %s", l)
				}
				name := strings.TrimPrefix(cells[0], "| "+string(rune(96)))
				name = strings.TrimSuffix(name, string(rune(96)))
				if _, dup := rows[name]; dup {
					t.Fatalf("duplicate published stress case %s", name)
				}
				rows[name] = cells[len(cells)-2]
			}
			count := 0
			for _, tc := range s.Cases() {
				if tc.Category != CategoryStress {
					continue
				}
				count++
				r, ok := rows[tc.Name]
				if !ok {
					t.Errorf("runner stress case %s not documented by exact ID", tc.Name)
					continue
				}
				delete(rows, tc.Name)
				var wantRSS uint64
				if m := rss.FindStringSubmatch(r); m != nil {
					n, e := strconv.ParseUint(m[1], 10, 64)
					if e != nil {
						t.Fatal(e)
					}
					wantRSS = n << 20
				} else if strings.Contains(r, "M_base +") {
					t.Errorf("%s: unparseable published RSS threshold", tc.Name)
				}
				if tc.EffectiveMaxWorkingRSSBytes() != wantRSS {
					t.Errorf("%s: RSS=%d want=%d", tc.Name, tc.EffectiveMaxWorkingRSSBytes(), wantRSS)
				}
				m := timeout.FindStringSubmatch(r)
				if m == nil {
					t.Errorf("%s: missing explicit published timeout", tc.Name)
				} else {
					d, e := strconv.Atoi(m[1])
					if e != nil {
						t.Fatal(e)
					}
					if tc.Timeout != time.Duration(d)*time.Second {
						t.Errorf("%s: timeout=%s want=%ds", tc.Name, tc.Timeout, d)
					}
				}
				m = ratio.FindStringSubmatch(r)
				var scaling *ScalingSpec
				if tc.Stress != nil {
					scaling = tc.Stress.Scaling
				}
				if m != nil {
					f, e := strconv.ParseFloat(m[1], 64)
					if e != nil {
						t.Fatal(e)
					}
					if scaling == nil || scaling.MaxRatio != f {
						t.Errorf("%s: ratio not %g", tc.Name, f)
					} else if scaling.SmallTimeout != 0 && scaling.SmallTimeout != tc.Timeout {
						t.Errorf("%s: small leg timeout %s differs from published %s", tc.Name, scaling.SmallTimeout, tc.Timeout)
					}
				} else if strings.Contains(r, "ScalingRatio") {
					t.Errorf("%s: unparseable published scaling threshold", tc.Name)
				} else if scaling != nil {
					t.Errorf("%s: undocumented scaling limit", tc.Name)
				}
			}
			if count == 0 || len(rows) > 0 {
				t.Errorf("missing executable Gate 2 cases: %v", rows)
			}
		})
	}
}
