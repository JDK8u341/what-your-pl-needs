package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite05FreqCount() ChallengeSuite {
	return ChallengeSuite{
		ID:              5,
		Slug:            "freqcount",
		Title:           "High-Cardinality Hash Frequency Aggregator & Top-K",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-01", "DP-12"},
		Reuses:          []int{1, 2},
		Cases:           buildCases05FreqCount,
	}
}

func buildCases05FreqCount() []TestCase {
	// Smoke: 20 equal-count keys in scrambled order -> strict ascending unsigned byte tie-break.
	tieKeys := []string{
		"zebra", "Alpha", "alpha", "09", "10", "beta", "Beta", "_under",
		"gamma", "delta", "epsilon", "zeta", "eta", "theta", "iota", "kappa",
		"lambda", "mu", "nu", "汉字",
	}
	var tieIn, tieOut bytes.Buffer
	for _, k := range tieKeys {
		tieIn.WriteString(k + "\n")
	}
	for i := len(tieKeys) - 1; i >= 0; i-- {
		tieIn.WriteString(tieKeys[i] + "\n")
	}
	sortedTie := append([]string(nil), tieKeys...)
	sort.Strings(sortedTie)
	for _, k := range sortedTie {
		fmt.Fprintf(&tieOut, "2\t%s\n", k)
	}

	// Stress: 100k unique keys (50k regular + 50k prefix-similar "user_000001"..) across 400k lines,
	// with 50 hot keys having distinct counts 150..101 so Top-50 is 100% deterministic.
	genHighCard := func(uniqueTotal int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			// 50 hot keys: hot_00 has 150 occurrences, hot_49 has 101 occurrences.
			for h := 0; h < 50; h++ {
				cnt := 150 - h
				line := fmt.Sprintf("hot_%02d\n", h)
				for c := 0; c < cnt; c++ {
					if _, err := bw.WriteString(line); err != nil {
						return err
					}
				}
			}
			// The first 50 counts sum to 6,275. Distribute all other rows
			// evenly, preserving 50,000 common-prefix keys at the 100k size.
			cold := uniqueTotal - 50
			remaining := 4*uniqueTotal - 6275
			for i := 0; i < cold; i++ {
				var line string
				if i < uniqueTotal/2 {
					line = fmt.Sprintf("user_%06d\n", i+1)
				} else {
					line = fmt.Sprintf("k%d_tail_%06d\n", i%97, i)
				}
				count := remaining / cold
				if i < remaining%cold {
					count++
				}
				for j := 0; j < count; j++ {
					if _, err := bw.WriteString(line); err != nil {
						return err
					}
				}
			}
			return bw.Flush()
		}
	}
	wantTop := func(k int) []byte {
		var b bytes.Buffer
		for h := 0; h < k; h++ {
			fmt.Fprintf(&b, "%d\thot_%02d\n", 150-h, h)
		}
		return b.Bytes()
	}

	return []TestCase{
		{
			Name:        "basic_lines",
			Category:    CategorySmoke,
			Description: "Whole-line frequency counting with CRLF/LF normalization",
			Stdin:       []byte("apple\r\nbanana\napple\ncherry\r\nbanana\napple\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("3\tapple\n2\tbanana\n1\tcherry\n"), WantExit: 0},
		},
		{
			Name:        "tie_break_order",
			Category:    CategorySmoke,
			Description: "20 keys with identical counts sorted strictly by ascending byte order",
			Stdin:       tieIn.Bytes(),
			Oracle:      oracle.ExactBytes{Expected: tieOut.Bytes(), WantExit: 0},
		},
		{
			Name:        "delim_and_field",
			Category:    CategoryConformance,
			Description: "-d , -f 2 preserves empty fields and skips short lines",
			Argv:        []string{"-d", ",", "-f", "2"},
			Stdin:       []byte("1,err,x\n2,,y\nshort_line\n3,err,z\n4,,w\n5,ok\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("2\t\n2\terr\n1\tok\n"), WantExit: 0},
		},
		{
			Name:        "whitespace_field",
			Category:    CategoryConformance,
			Description: "-f 2 without -d collapses runs of ASCII spaces and tabs",
			Argv:        []string{"-f", "2"},
			Stdin:       []byte("  a   foo   bar \n\tb\t\tfoo\nonlyone\n   \nc  bar\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("2\tfoo\n1\tbar\n"), WantExit: 0},
		},
		{
			Name:        "case_top_min",
			Category:    CategoryConformance,
			Description: "-i ASCII case-folding with --min-count and --top leaves UTF-8 untouched",
			Argv:        []string{"-d", ",", "-f", "2", "-i", "--min-count", "2", "--top", "3"},
			Stdin:       []byte("1,Error,a\n2,WARN,b\n3,error,c\n4,warn,d\n5,É,e\n6,é,f\n7,É,g\n8,info,h\n9,DEBUG,i\n10,debug,j\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("2\tdebug\n2\terror\n2\twarn\n"), WantExit: 0},
		},
		{
			Name:        "utf8_not_folded",
			Category:    CategoryConformance,
			Description: "-i folds ASCII A-Z only and does not fold non-ASCII UTF-8",
			Argv:        []string{"-i"},
			Stdin:       []byte("É\né\nÉ\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("2\tÉ\n1\té\n"), WantExit: 0},
		},
		{
			Name:        "empty_input",
			Category:    CategoryAdversarial,
			Description: "Empty stdin emits 0 bytes and exits 0",
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "zero_top",
			Category:    CategoryAdversarial,
			Description: "--top 0 emits 0 bytes and exits 0",
			Argv:        []string{"--top", "0"},
			Stdin:       []byte("a\nb\na\n"),
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "missing_file",
			Category:    CategoryAdversarial,
			Description: "Missing input file exits 1 with stderr diagnostic",
			Argv:        []string{"missing_freq_input.txt"},
			Sandbox:     true,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_f_zero",
			Category:    CategoryAdversarial,
			Description: "-f 0 exits 2",
			Argv:        []string{"-f", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_min_zero",
			Category:    CategoryAdversarial,
			Description: "--min-count 0 exits 2",
			Argv:        []string{"--min-count", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_empty_delim",
			Category:    CategoryAdversarial,
			Description: "-d \"\" exits 2",
			Argv:        []string{"-d", ""},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_100k_keys",
			Category:    CategoryStress,
			Description: "100,000 unique keys (incl. 50k prefix-similar) across exactly 400,000 lines, --top 50",
			Argv:        []string{"--top", "50"},
			StdinGen:    genHighCard(100_000),
			Oracle:      oracle.ExactBytes{Expected: wantTop(50), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 64 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_scaling",
			Category:    CategoryStress,
			Description: "Scaling ratio between N=10,000 and 10N=100,000 unique keys",
			Argv:        []string{"--top", "10"},
			StdinGen:    genHighCard(100_000),
			Oracle:      oracle.ExactBytes{Expected: wantTop(10), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"--top", "10"},
					SmallStdinGen: genHighCard(10_000),
					SmallOracle:   oracle.ExactBytes{Expected: wantTop(10), WantExit: 0},
					SmallTimeout:  30 * time.Second,
					MaxRatio:      18.0,
				},
			},
		},
	}
}
