package suites

import (
	"context"
	"image"
	"strings"
	"testing"
	"time"
)

func TestStage9SuitesStructuralIntegrity(t *testing.T) {
	expectedSlugs := map[int]string{
		81: "pty-editor",
		82: "svg-raster",
		83: "bvh-ray",
		84: "wav-fft",
		85: "reactive-sheet",
		86: "physics2d",
		87: "rv32im-emu",
		88: "elf64-audit",
		89: "shm-ringbuf",
		90: "c-ffi-bridge",
	}

	for id, wantSlug := range expectedSlugs {
		s, ok := DefaultRegistry().Get(id)
		if !ok {
			t.Fatalf("Stage 9 suite #%d (%s) not registered", id, wantSlug)
		}
		if s.ID != id {
			t.Fatalf("suite #%d has ID=%d", id, s.ID)
		}
		if s.Slug != wantSlug {
			t.Fatalf("suite #%d slug = %q, want %q", id, s.Slug, wantSlug)
		}
		if s.Stage != 9 {
			t.Fatalf("suite #%d stage = %d, want 9", id, s.Stage)
		}
		if s.Title == "" || s.HostTier == "" || s.HarnessMode == "" {
			t.Fatalf("suite #%d missing metadata fields: %+v", id, s)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%d has empty DesignPressures", id)
		}

		cases := s.Cases()
		if len(cases) < 4 {
			t.Fatalf("suite #%d has %d cases, want >= 4", id, len(cases))
		}

		hasCategory := map[string]int{}
		for _, tc := range cases {
			if err := ValidateTestCase(id, tc); err != nil {
				t.Fatalf("suite #%d case %q invalid: %v", id, tc.Name, err)
			}
			if tc.Timeout <= 0 {
				t.Fatalf("suite #%d case %q timeout must be > 0", id, tc.Name)
			}
			hasCategory[string(tc.Category)]++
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
			if hasCategory[reqCat] == 0 {
				t.Fatalf("suite #%d missing %q category test case", id, reqCat)
			}
		}
	}
}

func TestStage9NegativeRejectionRegressions(t *testing.T) {
	noop := func(ctx CustomRunContext) CustomRunResult { return CustomRunResult{Passed: true} }

	// 1. ValidateTestCase rejects unnamed TestCase.
	if err := ValidateTestCase(81, TestCase{
		Category:  "smoke",
		CustomRun: noop,
	}); err == nil {
		t.Fatal("expected ValidateTestCase to reject unnamed TestCase")
	}

	// 2. ValidateTestCase rejects TestCase missing Oracle, StdoutConsumer, and CustomRun.
	if err := ValidateTestCase(82, TestCase{
		Name:     "missing-oracle",
		Category: "conformance",
	}); err == nil {
		t.Fatal("expected ValidateTestCase to reject TestCase without Oracle/StdoutConsumer/CustomRun")
	}

	// 3. ValidateTestCase rejects CustomRun + ScalingSpec without SmallCustomRun.
	if err := ValidateTestCase(83, TestCase{
		Name:      "missing-small-custom",
		Category:  "stress",
		CustomRun: noop,
		Stress: &StressSpec{
			Scaling: &ScalingSpec{MaxRatio: 20.0},
		},
	}); err == nil {
		t.Fatal("expected ValidateTestCase to reject CustomRun+ScalingSpec without SmallCustomRun")
	}

	// 4. ValidateTestCase rejects oversized Argv / SmallArgv (>26000 bytes).
	bigArg := strings.Repeat("x", 27000)
	if err := ValidateTestCase(84, TestCase{
		Name:      "oversized-argv",
		Category:  "smoke",
		Argv:      []string{bigArg},
		CustomRun: noop,
	}); err == nil {
		t.Fatal("expected ValidateTestCase to reject oversized Argv")
	}
	if err := ValidateTestCase(85, TestCase{
		Name:      "oversized-small-argv",
		Category:  "stress",
		CustomRun: noop,
		Stress: &StressSpec{
			Scaling: &ScalingSpec{
				MaxRatio:       20.0,
				SmallCustomRun: noop,
				SmallArgv:      []string{bigArg},
			},
		},
	}); err == nil {
		t.Fatal("expected ValidateTestCase to reject oversized SmallArgv")
	}

	// 5. Cancelled context must fail cleanly on Stage 9 CustomRun suites.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tmpDir := t.TempDir()
	for _, fn := range []struct {
		name string
		run  func(CustomRunContext) CustomRunResult
	}{
		{"s81RunSmoke", s81RunSmoke},
		{"s82RunSmoke", s82RunSmoke},
		{"s89RunSmoke", s89RunSmoke},
		{"s90RunSmoke", s90RunSmoke},
	} {
		res := fn.run(CustomRunContext{
			Ctx:     cancelledCtx,
			BaseCmd: []string{"nonexistent-binary-for-negative-test"},
			WorkDir: tmpDir,
			Timeout: 2 * time.Second,
		})
		if res.Passed {
			t.Errorf("%s unexpectedly passed with cancelled context", fn.name)
		}
		if !res.TimedOut && strings.TrimSpace(res.Message) == "" {
			t.Errorf("%s failed without Message or TimedOut on cancelled context: %+v", fn.name, res)
		}
	}

	// 6. Malformed JSON object rejection in s9ParseJSONObject.
	if _, err := s9ParseJSONObject([]byte("{bad json")); err == nil {
		t.Fatal("expected s9ParseJSONObject to fail on malformed JSON")
	}

	// 7. Mismatched image dimensions rejection in s9ImageMetrics.
	a := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	b := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	if _, _, _, err := s9ImageMetrics(a, b); err == nil {
		t.Fatal("expected s9ImageMetrics to fail on dimension mismatch")
	}
}
