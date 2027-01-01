package suites

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s94BigProgram(lines int) string {
	var sb strings.Builder
	// Deeply nested let/if blocks + comments matching SPEC.md stress_deep_nested_cst_formatting
	n := lines / 5
	if n < 10 {
		n = 10
	}
	blocks := n / 20
	if blocks < 1 {
		blocks = 1
	}
	for b := 0; b < blocks; b++ {
		sb.WriteString(fmt.Sprintf("(* block %d (* nested *) *)\nlet block_%d x =\n", b, b))
		for i := 0; i < 20; i++ {
			sb.WriteString(fmt.Sprintf("  let v%d = if x > %d then x + %d else x - 1 in\n", i, i, i))
		}
		sb.WriteString("  v19\n")
	}
	return sb.String()
}

func s94MakeStress(lines int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s94-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		p := filepath.Join(dir, "big.ml")
		_ = s8WriteFile(p, []byte(s94BigProgram(lines)))

		fOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "fmt", "--write", p)
		if fOut.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("fmt --write exit=%d", fOut.ExitCode), 1, fOut.PeakRSSBytes, fOut.Duration, fOut)
		}
		lOut := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "lint", "--json", p)
		peak := s7MaxU64(fOut.PeakRSSBytes, lOut.PeakRSSBytes)
		dur := fOut.Duration + lOut.Duration
		if lOut.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("lint exit=%d", lOut.ExitCode), 2, peak, dur, lOut)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
	}
}

func s94Cases() []TestCase {
	return []TestCase{
		{
			Name:        "cst_fmt_idempotent_and_comments",
			Category:    CategorySmoke,
			Description: "Format MiniML preserving nested comments across print widths 40/80/120 with strict idempotency",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s94-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				src := `(* outer (* nested *) comment *)
let   compute   a   b  =  (* inline *)  (a  +   b) * 2
(* trailing comment *)
`
				var peak uint64
				var dur time.Duration
				inv := 0
				for _, w := range []string{"40", "80", "120"} {
					p := filepath.Join(dir, "w"+w+".ml")
					_ = s8WriteFile(p, []byte(src))
					o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "fmt", "--print-width", w, "--write", p)
					inv++
					peak = s7MaxU64(peak, o1.PeakRSSBytes)
					dur += o1.Duration
					if o1.ExitCode != 0 {
						return s8Fail(fmt.Sprintf("fmt width %s exit=%d", w, o1.ExitCode), inv, peak, dur, o1)
					}
					got, _ := os.ReadFile(p)
					if !strings.Contains(string(got), "(* outer (* nested *) comment *)") || !strings.Contains(string(got), "(* inline *)") || !strings.Contains(string(got), "(* trailing comment *)") {
						return s8Fail("comment lost during formatting: "+string(got), inv, peak, dur, o1)
					}
					o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "fmt", "--print-width", w, "--check", p)
					inv++
					peak = s7MaxU64(peak, o2.PeakRSSBytes)
					dur += o2.Duration
					if o2.ExitCode != 0 {
						return s8Fail(fmt.Sprintf("fmt width %s not idempotent: %s", w, string(o2.Stdout)), inv, peak, dur, o2)
					}
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: inv, Message: "ok"}
			},
		},
		{
			Name:        "cst_lint_8_rules_and_fix",
			Category:    CategoryConformance,
			Description: "Exercise AST/CFG lint rules, JSON diagnostics, and conflict-free --fix rewrites",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s94-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				src := `let dead_cond x = if true then x else 0
let shadow_fn x =
  let x = x + 1 in
  let unused = 99 in
  x + 0
let eq_bool b = if b = true then ((1)) else 2
`
				p := filepath.Join(dir, "lint.ml")
				_ = s8WriteFile(p, []byte(src))
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "lint", "--json", p)
				if o1.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("lint --json exit=%d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				if !strings.Contains(string(o1.Stdout), "rule") {
					return s8Fail("expected rule diagnostics JSON, got "+string(o1.Stdout), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "lint", "--fix", "--json", p)
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("lint --fix exit=%d", o2.ExitCode), 2, peak, dur, o2)
				}
				// Ensure fixed file still parses and formats cleanly!
				o3 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "fmt", p)
				peak = s7MaxU64(peak, o3.PeakRSSBytes)
				dur += o3.Duration
				if o3.ExitCode != 0 {
					return s8Fail("post-fix file failed formatting: "+string(o3.Stderr), 3, peak, dur, o3)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "cst_malformed_input_and_check_diff",
			Category:    CategoryAdversarial,
			Description: "Return exit 1 with unified diff on unformatted --check, and cleanly error on malformed syntax",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s94-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				ugly := filepath.Join(dir, "ugly.ml")
				_ = s8WriteFile(ugly, []byte("let   x   =    1\n"))
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "fmt", "--check", ugly)
				if o1.ExitCode != 1 || !strings.Contains(string(o1.Stdout), "---") {
					return s8Fail(fmt.Sprintf("fmt --check expected exit 1 with unified diff, got exit=%d out=%q", o1.ExitCode, string(o1.Stdout)), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				bad := filepath.Join(dir, "bad.ml")
				_ = s8WriteFile(bad, []byte("let x = ((( 1 + \n"))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "fmt", bad)
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode == 0 {
					return s8Fail("expected non-zero exit on malformed syntax", 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "stress_deep_nested_cst_formatting",
			Category:    CategoryStress,
			Description: "Format and lint 5,000 vs 500 deeply nested MiniML lines with linear scaling and bounded RSS",
			Timeout:     30 * time.Second,
			CustomRun:   s94MakeStress(5_000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s94MakeStress(500),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
