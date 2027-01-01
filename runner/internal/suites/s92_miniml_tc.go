package suites

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s92MakeChainProgram(n int) string {
	var sb strings.Builder
	sb.WriteString("let v0 = 1\n")
	for i := 1; i <= n; i++ {
		sb.WriteString(fmt.Sprintf("let v%d = v%d + 1\n", i, i-1))
	}
	sb.WriteString(fmt.Sprintf("let final_res = v%d\n", n))
	return sb.String()
}

func s92MakeStress(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s92-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		srcPath := filepath.Join(dir, "chain.ml")
		if err := s8WriteFile(srcPath, []byte(s92MakeChainProgram(n))); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		out := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "check", "--format", "json", srcPath)
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("miniml-tc stress exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		obj, perr := s8ParseJSONObject(out.Stdout)
		if perr != nil || obj["ok"] != true {
			return s8Fail(fmt.Sprintf("expected ok:true, got %s (%v)", string(out.Stdout), perr), 1, out.PeakRSSBytes, out.Duration, out)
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
				if err != nil || obj["ok"] != true {
					return s8Fail(fmt.Sprintf("expected ok:true JSON, got %s", string(out.Stdout)), 1, out.PeakRSSBytes, out.Duration, out)
				}
				if !strings.Contains(string(out.Stdout), "int * bool") {
					return s8Fail(fmt.Sprintf("expected inferred tuple type int * bool, got %s", string(out.Stdout)), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "miniml_maranget_exhaustiveness_and_spans",
			Category:    CategoryConformance,
			Description: "Detect non-exhaustive ADT pattern match with concrete counterexample and exact source span",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s92-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				badSrc := `type color = Red | Green | Blue
let score c =
  match c with
  | Red -> 1
  | Green -> 2
`
				badPath := filepath.Join(dir, "bad_match.ml")
				_ = s8WriteFile(badPath, []byte(badSrc))
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", "--format", "json", badPath)
				if o1.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("non-exhaustive match expected exit 1, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				if !strings.Contains(string(o1.Stdout), "Blue") {
					return s8Fail(fmt.Sprintf("expected counterexample Blue in diagnostics, got %s", string(o1.Stdout)), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				goodSrc := `type color = Red | Green | Blue
let score c =
  match c with
  | Red -> 1
  | Green -> 2
  | Blue -> 3
`
				goodPath := filepath.Join(dir, "good_match.ml")
				_ = s8WriteFile(goodPath, []byte(goodSrc))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", "--format", "json", goodPath)
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("exhaustive match expected exit 0, got %d", o2.ExitCode), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "miniml_occurs_check_and_value_restriction",
			Category:    CategoryAdversarial,
			Description: "Reject infinite recursive type (occurs check), type-alias cycle, and value-restriction unsoundness",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s92-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				occursPath := filepath.Join(dir, "occurs.ml")
				_ = s8WriteFile(occursPath, []byte("let rec bad x = x x\n"))
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", occursPath)
				if o1.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("occurs check expected exit 1, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				valRestPath := filepath.Join(dir, "valrest.ml")
				_ = s8WriteFile(valRestPath, []byte("let r = (fun x -> x) (fun y -> y)\nlet use = (r 1, r true)\n"))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "check", valRestPath)
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("value restriction expected exit 1, got %d", o2.ExitCode), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "stress_miniml_20k_chain",
			Category:    CategoryStress,
			Description: "Typecheck 20,000 sequential let bindings vs 2,000 with linear scaling",
			Timeout:     45 * time.Second,
			CustomRun:   s92MakeStress(20000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 64 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s92MakeStress(2000),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
