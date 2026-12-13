package suites

import (
	"strings"
	"testing"
)

func TestStage2SuitesStructuralIntegrity(t *testing.T) {
	all := DefaultRegistry().All()
	if len(all) != 20 {
		t.Fatalf("DefaultRegistry has %d suites, want 20 (#01-#20)", len(all))
	}

	stage2, err := DefaultRegistry().Select("11-20")
	if err != nil || len(stage2) != 10 {
		t.Fatalf("Select(11-20) = (%d, %v), want 10", len(stage2), err)
	}

	wantSlugs := []string{
		"jsoncodec",
		"cli-spec",
		"toml-cfg",
		"json-patch",
		"json-schema",
		"mustache",
		"xml-stream",
		"grapheme-fmt",
		"errdiag",
		"structlog",
	}

	for i, s := range stage2 {
		wantID := 11 + i
		if s.ID != wantID {
			t.Fatalf("suite[%d].ID = %d, want %d", i, s.ID, wantID)
		}
		if s.Slug != wantSlugs[i] {
			t.Fatalf("suite #%02d slug = %q, want %q", s.ID, s.Slug, wantSlugs[i])
		}
		if s.Stage != 2 {
			t.Fatalf("suite #%02d stage = %d, want 2", s.ID, s.Stage)
		}
		wantTier := "L1"
		if s.ID == 20 {
			wantTier = "L2"
		}
		if s.HostTier != wantTier {
			t.Fatalf("suite #%02d host tier = %q, want %q", s.ID, s.HostTier, wantTier)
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
			if argvLen > 26000 {
				t.Fatalf("suite #%02d/%s argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, argvLen)
			}
		}
		if gate1Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 1 cases", s.ID)
		}
		if gate2Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 2 stress cases", s.ID)
		}
		t.Logf("#%02d %-12s tier=%s gate1=%2d gate2=%d total=%2d",
			s.ID, s.Slug, s.HostTier, gate1Count, gate2Count, len(cases))
	}

	// Verify hyphenated Stage 2 slugs resolve cleanly without range misparsing.
	sel, err := DefaultRegistry().Select("cli-spec,toml-cfg,json-patch,json-schema,xml-stream,grapheme-fmt")
	if err != nil || len(sel) != 6 {
		t.Fatalf("Select hyphenated Stage 2 slugs = (%d, %v), want 6", len(sel), err)
	}
}
