package suites

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite32ThompsonRE() ChallengeSuite {
	return ChallengeSuite{
		ID:              32,
		Slug:            "thompson-re",
		Title:           "Linear-Time Thompson NFA / PikeVM Regex Engine",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03", "DP-13"},
		Reuses:          []int{1, 2, 11, 12, 19},
		Cases:           buildCases32ThompsonRE,
	}
}

func writeStressGrepLines(w io.Writer, n int) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	for i := 0; i < n; i++ {
		switch i % 5 {
		case 0:
			_, _ = fmt.Fprintf(bw, "2026-12-15T10:00:%02dZ ERROR  [auth_svc_%02d]: token expired for user_%06d\n", i%60, i%16, i)
		case 1:
			_, _ = fmt.Fprintf(bw, "2026-12-15T10:00:%02dZ INFO   [worker_%02d]: heartbeat ok seq=%06d payload=abcdefghijklmnop\n", i%60, i%16, i)
		case 2:
			_, _ = fmt.Fprintf(bw, "2026-12-15T10:00:%02dZ WARN   [db_pool_%02d]: slow query duration=%dms table=events\n", i%60, i%16, 100+(i%900))
		case 3:
			_, _ = fmt.Fprintf(bw, "2026-12-15T10:00:%02dZ DEBUG  [cache_%02d]: hit ratio=0.98 keys=%06d extra=0123456789\n", i%60, i%16, i)
		case 4:
			_, _ = fmt.Fprintf(bw, "2026-12-15T10:00:%02dZ INFO   [net_io_%02d]: bytes_tx=%07d bytes_rx=%07d status=healthy\n", i%60, i%16, i*13, i*7)
		}
	}
	return bw.Flush()
}

// verifyStressGrepStream checks exact byte length + exact SHA-256 of matching ERROR/WARN lines.
func verifyStressGrepStream(n int) func(r io.Reader) error {
	expHash := sha256.New()
	var expLen int64
	for i := 0; i < n; i++ {
		var line string
		switch i % 5 {
		case 0:
			line = fmt.Sprintf("2026-12-15T10:00:%02dZ ERROR  [auth_svc_%02d]: token expired for user_%06d\n", i%60, i%16, i)
		case 2:
			line = fmt.Sprintf("2026-12-15T10:00:%02dZ WARN   [db_pool_%02d]: slow query duration=%dms table=events\n", i%60, i%16, 100+(i%900))
		default:
			continue
		}
		expLen += int64(len(line))
		_, _ = expHash.Write([]byte(line))
	}
	var wantSHA [32]byte
	copy(wantSHA[:], expHash.Sum(nil))

	return func(r io.Reader) error {
		gotHash := sha256.New()
		gotLen, err := io.Copy(gotHash, r)
		if err != nil {
			return err
		}
		if gotLen != expLen {
			return fmt.Errorf("grep output byte length = %d, want %d", gotLen, expLen)
		}
		var gotSHA [32]byte
		copy(gotSHA[:], gotHash.Sum(nil))
		if gotSHA != wantSHA {
			return fmt.Errorf("grep output SHA-256 mismatch: got %x, want %x", gotSHA, wantSHA)
		}
		return nil
	}
}

func buildCases32ThompsonRE() []TestCase {
	grepInput := "Alpha one\nbeta two\nALPHA three\ngamma 42\n"
	fileA := "foo 1\nbar 2\n"
	fileB := "baz 3\nfoo 4\n"

	// Russ Cox ReDoS canonical vector: a?^30 + a^30 vs "a"^30 (must match!)
	redosPat30 := strings.Repeat("a?", 30) + strings.Repeat("a", 30)
	redosIn30 := strings.Repeat("a", 30)
	wantRedos30, _ := json.Marshal([]map[string]any{{
		"matched": true,
		"start":   0,
		"end":     30,
		"groups":  []string{redosIn30},
	}})

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "grep_flags_suite",
			Category:    CategorySmoke,
			Description: "grep with -i, -v, -n, -c, -o, multi-file prefix, and POSIX exit 0 vs 1 on 0 matches",
			Argv:        []string{"grep", "-i", "-n", "--pattern", "alpha"},
			Stdin:       []byte(grepInput),
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: []byte(fileA)},
				{RelPath: "b.txt", Content: []byte(fileB)},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "GrepFlagsSuite",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("1:Alpha one\n3:ALPHA three\n")}).Verify(act); !res.Passed {
						res.Message = "grep -i -n: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label    string
						argv     []string
						stdin    []byte
						want     string
						wantExit int
					}{
						{"invert", []string{"grep", "-i", "-v", "--pattern", "alpha"}, []byte(grepInput), "beta two\ngamma 42\n", 0},
						{"count_nonzero", []string{"grep", "-i", "-c", "--pattern", "alpha"}, []byte(grepInput), "2\n", 0},
						{"count_zero_exit1", []string{"grep", "-c", "--pattern", "zzz"}, []byte(grepInput), "0\n", 1},
						{"nomatch_exit1", []string{"grep", "--pattern", "zzz"}, []byte(grepInput), "", 1},
						{"only_matching", []string{"grep", "-o", "--pattern", `\w+`}, []byte("a=1, bb=22\n"), "a\n1\nbb\n22\n", 0},
						{"multifile_prefix", []string{"grep", "-n", "--pattern", "foo", "a.txt", "b.txt"}, nil, "a.txt:1:foo 1\nb.txt:2:foo 4\n", 0},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, c.stdin)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(c.want), WantExit: c.wantExit}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 7 grep flag & exit-code checks passed"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "captures_greedy_lazy",
			Category:    CategoryConformance,
			Description: "Greedy vs lazy quantifiers, nested capturing/non-capturing groups with null unmatched groups, {2,4}, leftmost-first alternation, and UTF-8 byte offsets",
			Argv:        []string{"match", "--pattern", `(a(b)?|c)(?:d)`},
			Stdin:       []byte("xxad\nxxabd\nxxcd\nnone\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CapturesGreedyLazy",
				Fn: func(act oracle.Actual) oracle.Result {
					wantNested := `[
						{"matched":true,"start":2,"end":4,"groups":["ad","a",null]},
						{"matched":true,"start":2,"end":5,"groups":["abd","ab","b"]},
						{"matched":true,"start":2,"end":4,"groups":["cd","c",null]},
						{"matched":false}
					]`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantNested}).Verify(act); !res.Passed {
						res.Message = "nested groups: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						pat   string
						in    string
						want  string
					}{
						{"greedy_plus", "a+", "xaaay\n", `[{"matched":true,"start":1,"end":4,"groups":["aaa"]}]`},
						{"lazy_plus", "a+?", "xaaay\n", `[{"matched":true,"start":1,"end":2,"groups":["a"]}]`},
						{"lazy_until_delim", `"(.+?)"`, `a="hi" b="there"` + "\n", `[{"matched":true,"start":2,"end":6,"groups":["\"hi\"","hi"]}]`},
						{"counted_bounds", "x{2,4}", "x\nxx\nxxxxx\n", `[{"matched":false},{"matched":true,"start":0,"end":2,"groups":["xx"]},{"matched":true,"start":0,"end":4,"groups":["xxxx"]}]`},
						{"leftmost_first_alt", "foo|foobar", "foobar\n", `[{"matched":true,"start":0,"end":3,"groups":["foo"]}]`},
						{"utf8_byte_offsets", `(\d+)`, "中文123\n", `[{"matched":true,"start":6,"end":9,"groups":["123","123"]}]`},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"match", "--pattern", c.pat}, []byte(c.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "greedy/lazy/nested/UTF-8 capture checks verified"}
				},
			},
		},
		{
			Name:        "empty_match_no_loop",
			Category:    CategoryConformance,
			Description: "grep -o & replace on (a*)* and a* obey RE2/PikeVM last_non_empty_end rule without infinite loop",
			Argv:        []string{"grep", "-o", "--pattern", "(a*)*"},
			Stdin:       []byte("aba\n"),
			Timeout:     5 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "EmptyMatchNoLoop",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("a\na\n"), WantExit: 0}).Verify(act); !res.Passed {
						res.Message = "grep -o (a*)* on aba: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// replace (a*)* on "aba" -> "XbX\n" (RE2 last_non_empty_end guard)
					rABA, err := act.Invoke([]string{"replace", "--pattern", "(a*)*", "--with", "X"}, []byte("aba\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("XbX\n"), WantExit: 0}).Verify(rABA); !res.Passed {
						res.Message = "replace (a*)* on aba: " + res.Message
						return res
					}
					// replace a* on "bb" -> "XbXbX\n"
					rBB, err := act.Invoke([]string{"replace", "--pattern", "a*", "--with", "X"}, []byte("bb\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("XbXbX\n"), WantExit: 0}).Verify(rBB); !res.Passed {
						res.Message = "replace a* on bb: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "RE2 empty-match termination verified"}
				},
			},
		},
		{
			Name:        "replace_templates",
			Category:    CategoryConformance,
			Description: "replace with $0..$9, ${N}, $$, and unmatched optional capture expanding to empty string",
			Argv:        []string{"replace", "--pattern", `(\w+)=(\d+)(?:\((\w+)\))?`, "--with", `${2}:$1($3)[$$]`},
			Stdin:       []byte("k1=10(tag) k2=20\n"),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte("10:k1(tag)[$] 20:k2()[$]\n")},
		},
		{
			Name:        "anchors_and_classes",
			Category:    CategoryConformance,
			Description: "^...$ anchors, \\d\\D\\w\\W\\s\\S shorthands, [a-z0-9_-], [^0-9], and case-insensitive -i",
			Argv:        []string{"match", "--pattern", `^[a-z0-9_-]+:\s+\d+$`},
			Stdin:       []byte("ok_1-a: \t 42\nbad: 42 extra\n123:  0\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "AnchorsAndClasses",
				Fn: func(act oracle.Actual) oracle.Result {
					want1 := `[
						{"matched":true,"start":0,"end":12,"groups":["ok_1-a: \t 42"]},
						{"matched":false},
						{"matched":true,"start":0,"end":7,"groups":["123:  0"]}
					]`
					if res := (oracle.CanonicalJSON{ExpectedJSON: want1}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r2, err := act.Invoke([]string{"match", "-i", "--pattern", `^[a-f]+\D\S\W$`}, []byte("DeF-X!\nDeF9X!\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					want2 := `[{"matched":true,"start":0,"end":6,"groups":["DeF-X!"]},{"matched":false}]`
					return (oracle.CanonicalJSON{ExpectedJSON: want2}).Verify(r2)
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "invalid_regex_diag",
			Category:    CategoryAdversarial,
			Description: "Invalid regex syntax ([z-a], (*abc), (unclosed, a{5,2}, a{9999}, trailing \\) and conflicting grep flags exit 2 with empty stdout and stderr diagnostic",
			Argv:        []string{"match", "--pattern", "[z-a]"},
			Stdin:       []byte("a\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InvalidRegexDiag",
				Fn: func(act oracle.Actual) oracle.Result {
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2, RequireEmptyStdout: true}
					if res := reject2.Verify(act); !res.Passed {
						res.Message = "[z-a]: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					badPats := []string{"(*abc)", "(unclosed", "a{5,2}", "a{1001}", `abc\`, "[unclosed"}
					for _, p := range badPats {
						r, err := act.Invoke([]string{"match", "--pattern", p}, []byte("a\n"))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("pat=%q: %s", p, res.Message)
							return res
						}
					}
					// Mutually exclusive grep -o -v and -o -c -> exit 2
					for _, argv := range [][]string{
						{"grep", "-o", "-v", "--pattern", "a"},
						{"grep", "-o", "-c", "--pattern", "a"},
						{"bogus"},
					} {
						r, err := act.Invoke(argv, []byte("a\n"))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 10 invalid regex & CLI checks exited 2 cleanly"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_redos_russ_cox",
			Category:    CategoryStress,
			Description: "Russ Cox ReDoS anti-backtracking suite: a?^30 a^30 vs a^30, (a|aa)+b vs a^40, (a+)+b vs a^40 (PeakRSS <= M_base + 24 MiB, < 5s)",
			Argv:        []string{"match", "--pattern", redosPat30},
			Stdin:       []byte(redosIn30 + "\n"),
			Timeout:     5 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RussCoxReDoS",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: string(wantRedos30)}).Verify(act); !res.Passed {
						res.Message = "a?^30 a^30: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					a40 := []byte(strings.Repeat("a", 40) + "\n")
					for _, pat := range []string{"(a|aa)+b", "(a+)+b"} {
						r, err := act.Invoke([]string{"match", "--pattern", pat}, a40)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", pat, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: `[{"matched":false}]`}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", pat, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 3 Russ Cox ReDoS killers passed in linear time"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 << 20,
			},
		},
		{
			Name:           "stress_scaling_grep",
			Category:       CategoryStress,
			Description:    "Streaming grep over N=10,000 vs 10N=100,000 log lines (~8 MiB) (exact SHA-256, PeakRSS <= M_base + 24 MiB, ratio <= 25)",
			Argv:           []string{"grep", "--pattern", `(ERROR|WARN)\s+\[([a-z0-9_]+)\]:\s+(.+)`},
			StdinGen:       func(w io.Writer) error { return writeStressGrepLines(w, 100_000) },
			StdoutConsumer: verifyStressGrepStream(100_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"grep", "--pattern", `(ERROR|WARN)\s+\[([a-z0-9_]+)\]:\s+(.+)`},
					SmallStdinGen:       func(w io.Writer) error { return writeStressGrepLines(w, 10_000) },
					SmallStdoutConsumer: verifyStressGrepStream(10_000),
					SmallTimeout:        15 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
