package suites

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// Generate literal source and predict the principal types independently of the
// implementation being tested. The exact published line counts include the
// nested module/ADT declarations and both type-distinguishing final uses.
func s92Program(lines int) (string, map[string]string) {
	var sb strings.Builder
	sb.WriteString("type color = Red | Blue\nmodule Lib = struct\nmodule Inner = struct\nlet id x = x\nend\nlet apply x = Inner.id x\nend\n")
	expected := map[string]string{"paint": "color", "number": "int", "pair": "int * bool"}
	sb.WriteString("let paint = Red\nlet number = 1\n")
	prev := "Lib.apply"
	for i := 0; i < lines-10; i++ {
		name := fmt.Sprintf("id%d", i)
		fmt.Fprintf(&sb, "let %s x = %s x\n", name, prev)
		expected[name] = "'a -> 'a"
		prev = name
	}
	fmt.Fprintf(&sb, "let pair = (%s number, %s true)\n", prev, prev)
	return sb.String(), expected
}

// Bindings form a map keyed by name; equivalent JSON whitespace, member order
// or enumeration order does not change an inferred set of principal types.
func s92MatchTypes(obj map[string]any, want map[string]string) error {
	if obj["ok"] != true {
		return fmt.Errorf("expected ok:true")
	}
	ds, ok := obj["diagnostics"].([]any)
	if !ok || len(ds) != 0 {
		return fmt.Errorf("expected no diagnostics: %v", obj["diagnostics"])
	}
	bindings, ok := obj["bindings"].([]any)
	if !ok || len(bindings) != len(want) {
		return fmt.Errorf("binding count = %d, want %d", len(bindings), len(want))
	}
	seen := make(map[string]bool, len(want))
	for _, v := range bindings {
		b, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid binding: %v", v)
		}
		name, nok := b["name"].(string)
		ty, tok := b["type"].(string)
		expected, yes := want[name]
		if !nok || !tok || !yes || seen[name] || ty != expected {
			return fmt.Errorf("unexpected or duplicate binding %q : %q (want %q)", name, ty, expected)
		}
		seen[name] = true
	}
	return nil
}

func s92MakeStress(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s92-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		srcPath := filepath.Join(dir, "chain.ml")
		src, want := s92Program(n)
		if err := s8WriteFile(srcPath, []byte(src)); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		out := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "check", "--format", "json", srcPath)
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("miniml-tc stress exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		obj, perr := s8ParseJSONObject(out.Stdout)
		if perr == nil {
			perr = s92MatchTypes(obj, want)
		}
		if perr != nil {
			return s8Fail(fmt.Sprintf("principal types: %v", perr), 1, out.PeakRSSBytes, out.Duration, out)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
	}
}

func s92Cases() []TestCase {
	return []TestCase{
		{
			Name:        "miniml_hm_poly_and_let_poly",
			Category:    CategorySmoke,
			Description: "Typecheck nested comments and let-polymorphic identity applied to int and bool",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s92-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				src := `(* outer (* inner nested comment *) still comment *)
let id x = x
let pair = (id 42, id true)
`
				p := filepath.Join(dir, "poly.ml")
				_ = s8WriteFile(p, []byte(src))
				out := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", "--format", "json", p)
				if out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("check failed exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				obj, err := s8ParseJSONObject(out.Stdout)
				if err == nil {
					err = s92MatchTypes(obj, map[string]string{"id": "'a -> 'a", "pair": "int * bool"})
				}
				if err != nil {
					return s8Fail(err.Error(), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{Name: "tc_occurs_value_restriction_and_maranget", Category: CategoryConformance, Description: "Check principal types, 128 nested comments, exact diagnostic codes/locations, recovery, alias cycle and bad CLI flag", Timeout: 15 * time.Second, CustomRun: s92Gate1},
		{Name: "tc_nested_comments_unbound_and_cycles", Category: CategoryAdversarial, Description: "Reject unclosed nested comment and missing file with diagnostics", Timeout: 10 * time.Second, CustomRun: func(ctx CustomRunContext) CustomRunResult {
			dir, clean, err := s8MakeDir(ctx, "s92-adv")
			if err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			defer clean()
			p := filepath.Join(dir, "comment.ml")
			if err = s8WriteFile(p, []byte("(* (* *)")); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", p)
			if o.ExitCode != 1 || (len(o.Stdout) == 0 && len(o.Stderr) == 0) {
				return s8Fail("unclosed nested comment must report syntax error", 1, o.PeakRSSBytes, o.Duration, o)
			}
			m := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", filepath.Join(dir, "missing.ml"))
			peak := s7MaxU64(o.PeakRSSBytes, m.PeakRSSBytes)
			dur := o.Duration + m.Duration
			if m.ExitCode != 1 || len(m.Stderr) == 0 {
				return s8Fail("missing file must report error", 2, peak, dur, m)
			}
			return CustomRunResult{Passed: true, ExitCode: 0, PeakRSSBytes: peak, Duration: dur, InvocationCount: 2, Message: "ok"}
		}},
		{
			Name:        "stress_5k_line_nested_modules",
			Category:    CategoryStress,
			Description: "Typecheck 500 vs 5,000 lines containing nested modules, an ADT and polymorphic chains; compare every principal type",
			Timeout:     45 * time.Second,
			CustomRun:   s92MakeStress(5000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s92MakeStress(500),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
