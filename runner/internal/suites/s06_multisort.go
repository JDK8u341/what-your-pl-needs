package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite06MultiSort() ChallengeSuite {
	return ChallengeSuite{
		ID:              6,
		Slug:            "multisort",
		Title:           "Stable Multi-Key Comparator & Deduplication Sorter",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-01"},
		Reuses:          []int{1, 2, 5},
		Cases:           buildCases06MultiSort,
	}
}

func buildCases06MultiSort() []TestCase {
	// Conformance: strict stability across 30 equal-key rows sharing keys 1, 2, 3.
	var stabIn, stabOut bytes.Buffer
	var buckets [4][]string
	for i := 0; i < 30; i++ {
		k := (i % 3) + 1
		row := fmt.Sprintf("%d,seq-%02d\n", k, i)
		stabIn.WriteString(row)
		buckets[k] = append(buckets[k], row)
	}
	for k := 1; k <= 3; k++ {
		for _, row := range buckets[k] {
			stabOut.WriteString(row)
		}
	}

	// Stress 1: 150,000 rows combining organ-pipe (1..37500..1) + 50% equal keys (key=42)
	// with monotonically increasing input sequence IDs so we verify BOTH sortedness AND strict stability!
	const killerTotal = 150_000
	genKiller := func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64*1024)
		for seq := 0; seq < killerTotal; seq++ {
			var key int
			if seq%2 == 0 {
				key = 42 // 75,000 identical keys
			} else {
				idx := seq / 2 // 0..74999
				if idx < 37500 {
					key = idx + 1
				} else {
					key = 75000 - idx
				}
			}
			if _, err := fmt.Fprintf(bw, "%d,%06d\n", key, seq); err != nil {
				return err
			}
		}
		return bw.Flush()
	}
	verifyKiller := func(r io.Reader) error {
		br := bufio.NewReaderSize(r, 64*1024)
		prevKey := -1
		prevSeq := -1
		count := 0
		for {
			line, err := br.ReadString('\n')
			if err == io.EOF && line == "" {
				break
			}
			if err != nil && err != io.EOF {
				return fmt.Errorf("read error at row %d: %w", count+1, err)
			}
			trimmed := strings.TrimSuffix(line, "\n")
			comma := strings.IndexByte(trimmed, ',')
			if comma < 0 {
				return fmt.Errorf("row %d malformed: %q", count+1, trimmed)
			}
			key, err1 := strconv.Atoi(trimmed[:comma])
			seq, err2 := strconv.Atoi(trimmed[comma+1:])
			if err1 != nil || err2 != nil {
				return fmt.Errorf("row %d invalid numbers: %q", count+1, trimmed)
			}
			if count > 0 {
				if key < prevKey {
					return fmt.Errorf("row %d out of order: key %d < prev %d", count+1, key, prevKey)
				}
				if key == prevKey && seq <= prevSeq {
					return fmt.Errorf("row %d violated strict stability for key %d: seq %d <= prev %d", count+1, key, seq, prevSeq)
				}
			}
			prevKey = key
			prevSeq = seq
			count++
			if err == io.EOF {
				break
			}
		}
		if count != killerTotal {
			return fmt.Errorf("row count mismatch: got %d, want %d", count, killerTotal)
		}
		return nil
	}

	// Stress 2: Scaling N=15,000 vs 10N=150,000 multi-key (-t , -k 1n -k 2r).
	genScaleRows := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			var x uint64 = 0x9e3779b97f4a7c15
			for i := 0; i < n; i++ {
				// Deterministic xorshift64*
				x ^= x >> 12
				x ^= x << 25
				x ^= x >> 27
				v := x * 0x2545F4914F6CDD1D
				k1 := int(v % 5000)
				k2 := fmt.Sprintf("tag_%03d", (v>>16)%200)
				if _, err := fmt.Fprintf(bw, "%d,%s,%d\n", k1, k2, i); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyScaleRows := func(expected int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			prevK1 := -1
			prevK2 := ""
			prevSeq := -1
			count := 0
			for {
				line, err := br.ReadString('\n')
				if err == io.EOF && line == "" {
					break
				}
				if err != nil && err != io.EOF {
					return err
				}
				parts := strings.Split(strings.TrimSuffix(line, "\n"), ",")
				if len(parts) != 3 {
					return fmt.Errorf("row %d malformed: %q", count+1, line)
				}
				k1, err1 := strconv.Atoi(parts[0])
				k2 := parts[1]
				seq, err2 := strconv.Atoi(parts[2])
				if err1 != nil || err2 != nil {
					return fmt.Errorf("row %d bad fields: %q", count+1, line)
				}
				if count > 0 {
					if k1 < prevK1 || (k1 == prevK1 && k2 > prevK2) {
						return fmt.Errorf("row %d out of order: (%d,%s) after (%d,%s)", count+1, k1, k2, prevK1, prevK2)
					}
					if k1 == prevK1 && k2 == prevK2 && seq <= prevSeq {
						return fmt.Errorf("row %d stability violation on (%d,%s): seq %d <= %d", count+1, k1, k2, seq, prevSeq)
					}
				}
				prevK1, prevK2, prevSeq = k1, k2, seq
				count++
				if err == io.EOF {
					break
				}
			}
			if count != expected {
				return fmt.Errorf("row count = %d, want %d", count, expected)
			}
			return nil
		}
	}

	return []TestCase{
		{
			Name:        "empty_input",
			Category:    CategorySmoke,
			Description: "Empty stdin emits 0 bytes and exits 0",
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "lex_and_reverse",
			Category:    CategorySmoke,
			Description: "Reverse lexicographic sort",
			Argv:        []string{"-r"},
			Stdin:       []byte("banana\napple\ncherry\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("cherry\nbanana\napple\n"), WantExit: 0},
		},
		{
			Name:        "case_fold_stable",
			Category:    CategorySmoke,
			Description: "-f ASCII case-folding preserves input order of case-equivalent lines",
			Argv:        []string{"-f"},
			Stdin:       []byte("Beta\nalpha\nbeta\nAlpha\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("alpha\nAlpha\nBeta\nbeta\n"), WantExit: 0},
		},
		{
			Name:        "multi_key_numeric",
			Category:    CategorySmoke,
			Description: "-t , -k 2n -k 1r with negative ints, multi-digit ints, and equal-key stability",
			Argv:        []string{"-t", ",", "-k", "2n", "-k", "1r"},
			Stdin:       []byte("b,10,first\na,2,only\nb,10,second\nc,10,third\nz,-10,neg\ny,-2,neg2\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("z,-10,neg\ny,-2,neg2\na,2,only\nc,10,third\nb,10,first\nb,10,second\n"), WantExit: 0},
		},
		{
			Name:        "modifier_inheritance",
			Category:    CategoryConformance,
			Description: "Global -r inherited by -k 1 (no mods), overridden by -k 2n (explicit mod)",
			Argv:        []string{"-t", ",", "-r", "-k", "1", "-k", "2n"},
			Stdin:       []byte("a,20\nb,10\na,5\nb,2\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("b,2\nb,10\na,5\na,20\n"), WantExit: 0},
		},
		{
			Name:        "float_general",
			Category:    CategoryConformance,
			Description: "-g orders NaN < -Inf < finite < +Inf with -0.0 == +0.0 stability",
			Argv:        []string{"-g"},
			Stdin:       []byte("3.14\n-Inf\nNaN\n0.0\n-1e5\n-0.0\n+Inf\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("NaN\n-Inf\n-1e5\n0.0\n-0.0\n3.14\n+Inf\n"), WantExit: 0},
		},
		{
			Name:        "strict_stability",
			Category:    CategoryConformance,
			Description: "30 equal-key rows retain exact relative input order without whole-line tie-break",
			Argv:        []string{"-t", ",", "-k", "1n"},
			Stdin:       stabIn.Bytes(),
			Oracle:      oracle.ExactBytes{Expected: stabOut.Bytes(), WantExit: 0},
		},
		{
			Name:        "unique_keeps_first",
			Category:    CategoryConformance,
			Description: "-u retains strictly the earliest input line of each key equivalence class",
			Argv:        []string{"-t", ",", "-k", "1n", "-u"},
			Stdin:       []byte("2,first2\n1,first1\n2,second2\n1,second1\n3,only3\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("1,first1\n2,first2\n3,only3\n"), WantExit: 0},
		},
		{
			Name:        "check_sorted_pass",
			Category:    CategoryConformance,
			Description: "-c exits 0 with empty stdout and stderr when input is sorted",
			Argv:        []string{"-t", ",", "-k", "1n", "-c"},
			Stdin:       []byte("1,b\n1,a\n2,z\n"),
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0, RequireEmptyStderr: true},
		},
		{
			Name:        "check_sorted_fail",
			Category:    CategoryConformance,
			Description: "-c exits 1 and mentions out-of-order 1-based line number 3 on stderr",
			Argv:        []string{"-n", "-c"},
			Stdin:       []byte("1\n5\n3\n9\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"3"}, RequireEmptyStdout: true},
		},
		{
			Name:        "check_sorted_uniq_fail",
			Category:    CategoryConformance,
			Description: "-c -u rejects adjacent equal keys on line 2 with exit 1",
			Argv:        []string{"-t", ",", "-k", "1n", "-c", "-u"},
			Stdin:       []byte("1,first\n1,dup\n2,ok\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"2"}, RequireEmptyStdout: true},
		},
		{
			Name:        "empty_fields_and_range",
			Category:    CategoryAdversarial,
			Description: "-t , -k 2,3 handles empty/missing trailing columns and CRLF input",
			Argv:        []string{"-t", ",", "-k", "2,3"},
			Stdin:       []byte("r1,b,2\r\nr2,,z\r\nr3,b\r\nr4,a,9\r\n"),
			// Keys joined by ',': r2 -> ",z", r4 -> "a,9", r3 -> "b,", r1 -> "b,2"
			Oracle: oracle.ExactBytes{Expected: []byte("r2,,z\nr4,a,9\nr3,b\nr1,b,2\n"), WantExit: 0},
		},
		{
			Name:        "invalid_k_zero",
			Category:    CategoryAdversarial,
			Description: "-k 0 exits 2",
			Argv:        []string{"-k", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "invalid_k_inverted",
			Category:    CategoryAdversarial,
			Description: "-k 3,2 exits 2",
			Argv:        []string{"-k", "3,2"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "invalid_n_and_g",
			Category:    CategoryAdversarial,
			Description: "Combining -n and -g exits 2",
			Argv:        []string{"-n", "-g"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{Name: "invalid_sep_empty", Category: CategoryAdversarial, Description: "Empty -t separator exits 2", Argv: []string{"-t", ""}, Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 2}},
		{
			Name:        "invalid_sep_empty_and_multi",
			Category:    CategoryAdversarial,
			Description: "Multi-byte separator -t '::' exits 2",
			Argv:        []string{"-t", "::"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "invalid_k_mod",
			Category:    CategoryAdversarial,
			Description: "Unknown key modifier -k 1z exits 2",
			Argv:        []string{"-k", "1z"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:           "stress_quicksort_killers",
			Category:       CategoryStress,
			Description:    "150,000 organ-pipe + 50% equal-key rows verifying O(n log n) & strict stability",
			Argv:           []string{"-t", ",", "-k", "1n"},
			StdinGen:       genKiller,
			StdoutConsumer: verifyKiller,
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 64 * 1024 * 1024,
			},
		},
		{
			Name:           "stress_scaling",
			Category:       CategoryStress,
			Description:    "O(n log n) scaling ratio between N=15,000 and 10N=150,000 multi-key rows",
			Argv:           []string{"-t", ",", "-k", "1n", "-k", "2r"},
			StdinGen:       genScaleRows(150_000),
			StdoutConsumer: verifyScaleRows(150_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"-t", ",", "-k", "1n", "-k", "2r"},
					SmallStdinGen:       genScaleRows(15_000),
					SmallStdoutConsumer: verifyScaleRows(15_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
