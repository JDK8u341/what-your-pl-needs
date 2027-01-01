package suites

import (
	"runtime"
	"strings"
	"testing"
)

func TestStage1SuitesStructuralIntegrity(t *testing.T) {
	all, err := DefaultRegistry().Select("1-10")
	if err != nil || len(all) != 10 {
		t.Fatalf("Select(1-10) = (%d suites, %v), want 10", len(all), err)
	}

	wantSlugs := []string{
		"mininl",
		"utf8check",
		"envsubst",
		"headtail",
		"freqcount",
		"multisort",
		"pathutil",
		"csvkit",
		"statcalc",
		"tap-check",
	}

	for i, s := range all {
		wantID := i + 1
		if s.ID != wantID {
			t.Fatalf("suite[%d].ID = %d, want %d", i, s.ID, wantID)
		}
		if s.Slug != wantSlugs[i] {
			t.Fatalf("suite #%02d slug = %q, want %q", s.ID, s.Slug, wantSlugs[i])
		}
		if s.Stage != 1 {
			t.Fatalf("suite #%02d stage = %d, want 1", s.ID, s.Stage)
		}
		if s.HostTier != "L0" && s.HostTier != "L1" {
			t.Fatalf("suite #%02d host tier = %q, want L0 or L1", s.ID, s.HostTier)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%02d missing DesignPressures", s.ID)
		}
		for _, dep := range s.Reuses {
			if dep >= s.ID || dep < 1 {
				t.Fatalf("suite #%02d has invalid forward/self dependency #%02d", s.ID, dep)
			}
		}
		if s.Cases == nil {
			t.Fatalf("suite #%02d has nil Cases func", s.ID)
		}

		cases := s.Cases()
		if len(cases) == 0 {
			t.Fatalf("suite #%02d returned 0 test cases", s.ID)
		}

		seenNames := make(map[string]bool)
		gate1Count, gate2Count := 0, 0
		for _, tc := range cases {
			if tc.Name == "" {
				t.Fatalf("suite #%02d has unnamed test case", s.ID)
			}
			if seenNames[tc.Name] {
				t.Fatalf("suite #%02d has duplicate test case name %q", s.ID, tc.Name)
			}
			seenNames[tc.Name] = true

			if tc.Category.Gate() == 1 {
				gate1Count++
			} else {
				gate2Count++
			}
			if tc.Oracle == nil && tc.StdoutConsumer == nil {
				t.Fatalf("suite #%02d/%s has neither Oracle nor StdoutConsumer", s.ID, tc.Name)
			}

			// Guard Windows CreateProcessW 32,767-char command-line limit (leave generous 6KB headroom).
			argvLen := len(strings.Join(tc.Argv, " "))
			platformSpecificDeepPath := s.ID == 7 && strings.HasPrefix(tc.Name, "stress_deep_dot_segments_") && runtime.GOOS != "windows"
			if !platformSpecificDeepPath && argvLen > 26000 {
				t.Fatalf("suite #%02d/%s argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, argvLen)
			}
		}
		if gate1Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 1 cases", s.ID)
		}
		if gate2Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 2 stress cases", s.ID)
		}
		t.Logf("#%02d %-10s tier=%s gate1=%2d gate2=%d total=%2d",
			s.ID, s.Slug, s.HostTier, gate1Count, gate2Count, len(cases))
	}

	// Verify selector works for ranges, comma lists, and hyphenated slug "tap-check".
	sel, err := DefaultRegistry().Select("1-10")
	if err != nil || len(sel) != 10 {
		t.Fatalf("Select(1-10) = (%d, %v), want 10", len(sel), err)
	}
	sel, err = DefaultRegistry().Select("tap-check,mininl")
	if err != nil || len(sel) != 2 || sel[0].ID != 1 || sel[1].ID != 10 {
		t.Fatalf("Select(tap-check,mininl) = (%+v, %v)", sel, err)
	}
}
