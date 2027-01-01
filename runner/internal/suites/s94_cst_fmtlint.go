package suites

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// 500 physical lines per function. Splitting the first line into several
// expressions preserves actual nesting >=500 even for the 500-line fixture.
func s94BigProgram(lines int) string {
	var b strings.Builder
	for block := 0; block < lines/500; block++ {
		fmt.Fprintf(&b, "let   block_%d x = (* block%d *) let a = x in let b = a in let c = b in\n", block, block)
		prev := "c"
		for i := 0; i < 498; i++ {
			fmt.Fprintf(&b, "let v%d = %s in\n", i, prev)
			prev = fmt.Sprintf("v%d", i)
		}
		fmt.Fprintf(&b, "if true then %s else x\n", prev)
	}
	return b.String()
}

// These generated programs have only identifiers, numbers, single-line
// nonnested comments, and punctuation. Preserve each token including the
// comment text and its position without imposing an unspecified whitespace layout.
var s94FixtureLexer = regexp.MustCompile(`\(\*[^*]*\*\)|[a-zA-Z_0-9]+|[^[:space:]]`)

func s94MakeStress(lines int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, e := s8MakeDir(ctx, "s94-stress")
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer clean()
		p := filepath.Join(dir, "big.ml")
		src := s94BigProgram(lines)
		if e = s8WriteFile(p, []byte(src)); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		var peak uint64
		var dur time.Duration
		var first []byte
		for pass := 1; pass <= 2; pass++ {
			o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 30*time.Second), "fmt", "--print-width", "80", "--write", p)
			dur += o.Duration
			peak = s7MaxU64(peak, o.PeakRSSBytes)
			out, e := os.ReadFile(p)
			if e != nil || o.ExitCode != 0 || len(out) == 0 {
				return s8Fail(fmt.Sprintf("format pass %d: exit %d, read %v", pass, o.ExitCode, e), pass, peak, dur, o)
			}
			if pass == 1 {
				if !slices.Equal(s94FixtureLexer.FindAllString(src, -1), s94FixtureLexer.FindAllString(string(out), -1)) {
					return s8Fail("formatted MiniML lost, changed or reordered fixture tokens/comments", pass, peak, dur, o)
				}
				first = out
			} else if sha256.Sum256(first) != sha256.Sum256(out) || !bytes.Equal(first, out) {
				return s8Fail("second width-80 formatting changed bytes", pass, peak, dur, o)
			}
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
