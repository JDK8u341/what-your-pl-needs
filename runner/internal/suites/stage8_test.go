package suites

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStage8SuitesStructuralIntegrity(t *testing.T) {
	expectedSlugs := map[int]string{
		71: "bptree-store",
		72: "lsm-store",
		73: "bm25-search",
		74: "columnar-ts",
		75: "minisql",
		76: "mvcc-aries",
		77: "stream-window",
		78: "git-pack",
		79: "artifact-reg",
		80: "prop-graph",
	}

	for id, wantSlug := range expectedSlugs {
		s, ok := DefaultRegistry().Get(id)
		if !ok {
			t.Fatalf("Stage 8 suite #%d (%s) not registered", id, wantSlug)
		}
		if s.ID != id {
			t.Fatalf("suite #%d has ID=%d", id, s.ID)
		}
		if s.Slug != wantSlug {
			t.Fatalf("suite #%d has Slug=%q want %q", id, s.Slug, wantSlug)
		}
		if s.Stage != 8 {
			t.Fatalf("suite #%d has Stage=%d want 8", id, s.Stage)
		}
		if s.Title == "" || s.HostTier == "" || s.HarnessMode == "" {
			t.Fatalf("suite #%d missing metadata fields: %+v", id, s)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%d has empty DesignPressures", id)
		}

		cases := s.Cases()
		if len(cases) < 4 {
			t.Fatalf("suite #%d expected >= 4 test cases, got %d", id, len(cases))
		}

		cats := map[string]int{}
		for _, tc := range cases {
			if err := ValidateTestCase(id, tc); err != nil {
				t.Fatalf("ValidateTestCase failed for #%d/%s: %v", id, tc.Name, err)
			}
			if tc.Timeout <= 0 {
				t.Fatalf("suite #%d/%s missing positive Timeout", id, tc.Name)
			}
			cats[string(tc.Category)]++
			if tc.Category == "stress" {
				if tc.Stress == nil || tc.Stress.Scaling == nil || tc.Stress.Scaling.SmallCustomRun == nil {
					t.Fatalf("suite #%d/%s stress case missing StressSpec.Scaling.SmallCustomRun", id, tc.Name)
				}
				if tc.Stress.MaxWorkingRSSBytes == 0 {
					t.Fatalf("suite #%d/%s missing MaxWorkingRSSBytes", id, tc.Name)
				}
			}
		}

		for _, reqCat := range []string{"smoke", "conformance", "adversarial", "stress"} {
			if cats[reqCat] == 0 {
				t.Fatalf("suite #%d missing %q category case", id, reqCat)
			}
		}
	}
}

func TestStage8NegativeRejectionRegressions(t *testing.T) {
	noop := func(CustomRunContext) CustomRunResult { return CustomRunResult{Passed: true} }

	// 1. Unnamed test case must fail validation
	if err := ValidateTestCase(71, TestCase{Name: "", CustomRun: noop}); err == nil {
		t.Fatalf("expected error for unnamed test case")
	}

	// 2. Test case with neither Oracle, StdoutConsumer, nor CustomRun must fail validation
	if err := ValidateTestCase(72, TestCase{Name: "no_oracle"}); err == nil {
		t.Fatalf("expected error when neither Oracle, StdoutConsumer, nor CustomRun is provided")
	}

	// 3. CustomRun + ScalingSpec without SmallCustomRun must fail validation
	err := ValidateTestCase(75, TestCase{
		Name:      "missing_small_run",
		CustomRun: noop,
		Stress: &StressSpec{
			Scaling: &ScalingSpec{
				MaxRatio: 20.0,
			},
		},
	})
	if err == nil {
		t.Fatalf("expected error when CustomRun + ScalingSpec omits SmallCustomRun")
	}

	// 4. Argv exceeding safe Windows command-line budget must fail validation
	bigArg := strings.Repeat("a", 27000)
	if err := ValidateTestCase(78, TestCase{
		Name:      "oversize_argv",
		Argv:      []string{bigArg},
		CustomRun: noop,
	}); err == nil {
		t.Fatalf("expected error for oversize Argv")
	}
	if err := ValidateTestCase(80, TestCase{
		Name:      "oversize_small_argv",
		CustomRun: noop,
		Stress: &StressSpec{
			Scaling: &ScalingSpec{
				MaxRatio:       20.0,
				SmallCustomRun: noop,
				SmallArgv:      []string{bigArg},
			},
		},
	}); err == nil {
		t.Fatalf("expected error for oversize SmallArgv")
	}

	// 5. Cancelled context is respected cleanly by Stage 8 CustomRun helpers
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := s71RunSmoke(CustomRunContext{Ctx: cctx, BaseCmd: []string{"true"}})
	if res.Passed {
		t.Fatalf("expected cancelled context not to report Passed=true")
	}
	if res.TimedOut != true && res.Message == "" {
		t.Fatalf("expected failure message or TimedOut on cancelled context, got %+v", res)
	}

	// 6. s78 pure-Go Packfile v2 checker rejects corrupt/short packfile
	if err := s78VerifyPackV2PureGo("nonexistent.pack", "nonexistent.idx"); err == nil {
		t.Fatalf("expected error verifying nonexistent pack")
	}

	// 7. s8ParseJSONObject rejects malformed JSON
	if _, err := s8ParseJSONObject([]byte("{not-json")); err == nil {
		t.Fatalf("expected error on invalid JSON object")
	}

	_ = time.Second
}
