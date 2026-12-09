package suites

import (
	"bufio"
	"fmt"
	"io"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite10TapCheck() ChallengeSuite {
	return ChallengeSuite{
		ID:              10,
		Slug:            "tap-check",
		Title:           "TAP v14 Test Protocol Parser, Aggregator & Assertion Base",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-04", "DP-15"},
		Reuses:          []int{1, 2, 5},
		Cases:           buildCases10TapCheck,
	}
}

func formatTAPSummary(files, total, passed, failed, skipped, todoFail, todoPass, subtests int, planOK, bailedOut bool, status string) []byte {
	return []byte(fmt.Sprintf(
		"files=%d\ntotal=%d\npassed=%d\nfailed=%d\nskipped=%d\ntodo_fail=%d\ntodo_pass=%d\nsubtests=%d\nplan_ok=%t\nbailed_out=%t\nstatus=%s\n",
		files, total, passed, failed, skipped, todoFail, todoPass, subtests, planOK, bailedOut, status,
	))
}

func buildCases10TapCheck() []TestCase {
	// Concrete example straight from SPEC.md.
	basicTAP := []byte(
		"TAP version 14\n" +
			"1..3\n" +
			"ok 1 - arithmetic\n" +
			"    # Subtest: parser\n" +
			"    1..2\n" +
			"    ok 1 - lex\n" +
			"    ok 2 - ast\n" +
			"ok 2 - parser\n" +
			"not ok 3 - edge case # TODO fix later\n" +
			"  ---\n" +
			"  severity: low\n" +
			"  ...\n",
	)

	// Conformance: 3-level nested 4-space subtests + 2-space YAML blocks.
	nested3TAP := []byte(
		"TAP version 14\n" +
			"1..2\n" +
			"    # Subtest: level1\n" +
			"    1..2\n" +
			"    ok 1 - l1-a\n" +
			"      ---\n" +
			"      note: level1-yaml\n" +
			"      ...\n" +
			"        # Subtest: level2\n" +
			"        1..1\n" +
			"            # Subtest: level3\n" +
			"            1..2\n" +
			"            ok 1 - deep-a\n" +
			"            ok 2 - deep-b\n" +
			"        ok 1 - level3\n" +
			"    ok 2 - level2\n" +
			"ok 1 - level1\n" +
			"ok 2 - standalone\n",
	)

	// Conformance: trailing plan + auto-numbering + SKIP + TODO (fail & pass).
	directivesTAP := []byte(
		"TAP version 14\n" +
			"ok - auto numbered pass\n" +
			"ok 2 - disabled test # SKIP no gpu\n" +
			"not ok 3 - known issue # TODO fix v2\n" +
			"ok 4 - surprise fix # TODO already works\n" +
			"1..4\n",
	)

	// Multi-file aggregate fixtures.
	tapFileA := []byte("TAP version 14\n1..2\nok 1 - a1\nok 2 - a2\n")
	tapFileB := []byte("TAP version 14\n1..0 # SKIP platform unsupported\n")
	tapFileC := []byte("TAP version 13\n1..2\nok 1 - c1 # SKIP later\nnot ok 2 - c2 # TODO wip\n")

	// Stress generator: topPoints top-level points + subCount nested 4-space subtests.
	// Every 50th top-level point has a 2-point nested subtest right before it!
	genStressTAP := func(topPoints int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			if _, err := fmt.Fprintf(bw, "TAP version 14\n1..%d\n", topPoints); err != nil {
				return err
			}
			for i := 1; i <= topPoints; i++ {
				if i%50 == 0 {
					if _, err := fmt.Fprintf(bw, "    # Subtest: group-%d\n    1..2\n    ok 1 - a\n    ok 2 - b\n", i); err != nil {
						return err
					}
				}
				if _, err := fmt.Fprintf(bw, "ok %d - point %d\n", i, i); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}

	return []TestCase{
		{
			Name:        "basic_pass_summary",
			Category:    CategorySmoke,
			Description: "Passing TAP v14 stream with subtest, TODO, and YAML block (--format summary)",
			Stdin:       basicTAP,
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 3, 2, 0, 0, 1, 0, 1, true, false, "PASS"),
				WantExit: 0,
			},
		},
		{
			Name:        "basic_pass_json",
			Category:    CategorySmoke,
			Description: "Passing TAP v14 stream emits exact 11-key JSON object (--format json)",
			Argv:        []string{"--format", "json"},
			Stdin:       basicTAP,
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{"files":1,"total":3,"passed":2,"failed":0,"skipped":0,"todo_fail":1,"todo_pass":0,"subtests":1,"plan_ok":true,"bailed_out":false,"status":"PASS"}`,
				WantExit:     0,
			},
		},
		{
			Name:        "failure_exit_one",
			Category:    CategorySmoke,
			Description: "Stream with failing test point exits 1 with status=FAIL",
			Stdin:       []byte("TAP version 14\n1..2\nok 1 - good\nnot ok 2 - broken\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 2, 1, 1, 0, 0, 0, 0, true, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "skip_plan_zero",
			Category:    CategoryConformance,
			Description: "1..0 # SKIP plan passes cleanly with total=0",
			Stdin:       []byte("TAP version 14\n1..0 # SKIP disabled\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 0, 0, 0, 0, 0, 0, 0, true, false, "PASS"),
				WantExit: 0,
			},
		},
		{
			Name:        "skip_todo_directives",
			Category:    CategoryConformance,
			Description: "Trailing plan, auto-numbering, SKIP, TODO fail (PASS), and TODO pass",
			Stdin:       directivesTAP,
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 4, 1, 0, 1, 1, 1, 0, true, false, "PASS"),
				WantExit: 0,
			},
		},
		{
			Name:        "nested_subtests_3_levels",
			Category:    CategoryConformance,
			Description: "3-level nested 4-space subtests + YAML blocks count subtests=3 without double-counting points",
			Stdin:       nested3TAP,
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 2, 2, 0, 0, 0, 0, 3, true, false, "PASS"),
				WantExit: 0,
			},
		},
		{
			Name:        "multi_file_aggregate",
			Category:    CategoryConformance,
			Description: "3 independent TAP files aggregated into combined verdict (files=3)",
			Argv:        []string{"a.tap", "b.tap", "c.tap"},
			Fixtures: []FixtureFile{
				{RelPath: "a.tap", Content: tapFileA},
				{RelPath: "b.tap", Content: tapFileB},
				{RelPath: "c.tap", Content: tapFileC},
			},
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(3, 4, 2, 0, 1, 1, 0, 0, true, false, "PASS"),
				WantExit: 0,
			},
		},
		{
			Name:        "plan_missing",
			Category:    CategoryAdversarial,
			Description: "Stream without any plan sets plan_ok=false and exits 1",
			Stdin:       []byte("TAP version 14\nok 1 - a\nok 2 - b\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 2, 2, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "plan_count_mismatch",
			Category:    CategoryAdversarial,
			Description: "Plan 1..5 with only 3 test points sets plan_ok=false and exits 1",
			Stdin:       []byte("TAP version 14\n1..5\nok 1\nok 2\nok 3\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 3, 3, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "plan_duplicate",
			Category:    CategoryAdversarial,
			Description: "Duplicate plan at same depth sets plan_ok=false and exits 1",
			Stdin:       []byte("1..1\nok 1\n1..1\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 1, 1, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "point_out_of_order",
			Category:    CategoryAdversarial,
			Description: "Out-of-sequence test point (ok 5 after ok 1) sets plan_ok=false and exits 1",
			Stdin:       []byte("1..2\nok 1\nok 5\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 2, 2, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "child_subtest_plan_mismatch",
			Category:    CategoryAdversarial,
			Description: "Nested subtest plan mismatch propagates plan_ok=false up to suite",
			Stdin:       []byte("TAP version 14\n1..1\n    # Subtest: broken-child\n    1..2\n    ok 1 - only-one\nok 1 - broken-child\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 1, 1, 0, 0, 0, 0, 1, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "bailout",
			Category:    CategoryAdversarial,
			Description: "Bail out! halts stream immediately with bailed_out=true, status=FAIL, exit 1",
			Stdin:       []byte("TAP version 14\n1..3\nok 1 - ok-so-far\nBail out! db crashed\nok 2 - unreachable\n"),
			Oracle: oracle.CustomFunc{
				Label: "tap-bailout-summary",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 1 {
						return oracle.Result{
							Passed:   false,
							Message:  fmt.Sprintf("want exit 1 on Bail out!, got %d", act.ExitCode),
							Expected: "exit=1 bailed_out=true status=FAIL",
							Actual:   string(act.Stdout),
						}
					}
					kv := oracle.ParseKV(string(act.Stdout))
					checks := map[string]string{
						"files":      "1",
						"total":      "1",
						"passed":     "1",
						"failed":     "0",
						"bailed_out": "true",
						"status":     "FAIL",
					}
					for k, want := range checks {
						if kv[k] != want {
							return oracle.Result{
								Passed:   false,
								Message:  fmt.Sprintf("key %s = %q, want %q", k, kv[k], want),
								Expected: fmt.Sprintf("%s=%s", k, want),
								Actual:   string(act.Stdout),
							}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "unclosed_yaml",
			Category:    CategoryAdversarial,
			Description: "Unclosed 2-space YAML diagnostic block sets plan_ok=false and exits 1",
			Stdin:       []byte("TAP version 14\n1..1\nok 1 - test\n  ---\n  key: val\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 1, 1, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "unsupported_tap_version",
			Category:    CategoryAdversarial,
			Description: "Unsupported TAP version 99 sets plan_ok=false and exits 1",
			Stdin:       []byte("TAP version 99\n1..1\nok 1\n"),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 1, 1, 0, 0, 0, 0, 0, false, false, "FAIL"),
				WantExit: 1,
			},
		},
		{
			Name:        "bad_cli_format",
			Category:    CategoryAdversarial,
			Description: "Unknown --format value exits 2",
			Argv:        []string{"--format", "xml"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "missing_file",
			Category:    CategoryAdversarial,
			Description: "Missing input file prints stderr diagnostic and exits 1",
			Argv:        []string{"does_not_exist.tap"},
			Sandbox:     true,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "stress_100k_points",
			Category:    CategoryStress,
			Description: "100,000 TAP points + 2,000 nested subtests (N=10k vs 10N=100k) streamed in O(1) RAM",
			StdinGen:    genStressTAP(100_000),
			Oracle: oracle.ExactBytes{
				Expected: formatTAPSummary(1, 100_000, 100_000, 0, 0, 0, 0, 2_000, true, false, "PASS"),
				WantExit: 0,
			},
			Timeout: 30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallStdinGen: genStressTAP(10_000),
					SmallOracle: oracle.ExactBytes{
						Expected: formatTAPSummary(1, 10_000, 10_000, 0, 0, 0, 0, 200, true, false, "PASS"),
						WantExit: 0,
					},
					SmallTimeout: 30 * time.Second,
					MaxRatio:     15.0,
				},
			},
		},
	}
}
