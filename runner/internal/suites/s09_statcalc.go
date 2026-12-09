package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite09StatCalc() ChallengeSuite {
	return ChallengeSuite{
		ID:              9,
		Slug:            "statcalc",
		Title:           "Numerically Stable Stats & 64-Bit Fixed-Decimal Ledger",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-14"},
		Reuses:          []int{1, 6, 8},
		Cases:           buildCases09StatCalc,
	}
}

func buildCases09StatCalc() []TestCase {
	// Checks exact 11 keys in fixed order on stdout alongside NumericTol values.
	statsOrderCheck := oracle.CustomFunc{
		Label: "stats-11-key-order",
		Fn: func(act oracle.Actual) oracle.Result {
			wantKeys := []string{
				"count", "skipped", "sum", "mean", "variance",
				"stddev", "min", "max", "median", "p95", "p99",
			}
			raw := strings.TrimSuffix(string(act.Stdout), "\n")
			lines := strings.Split(raw, "\n")
			if len(lines) != len(wantKeys) {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("stats must emit exactly %d lines, got %d", len(wantKeys), len(lines)),
					Expected: strings.Join(wantKeys, "\n"),
					Actual:   string(act.Stdout),
				}
			}
			for i, wk := range wantKeys {
				prefix := wk + "="
				if !strings.HasPrefix(lines[i], prefix) {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("line %d must start with %q, got %q", i+1, prefix, lines[i]),
						Expected: prefix + "<val>",
						Actual:   lines[i],
					}
				}
			}
			return oracle.Result{Passed: true, Message: "ok"}
		},
	}

	statsOracle := func(want map[string]float64, relTol, absTol float64) oracle.Oracle {
		return oracle.AllOf{
			Oracles: []oracle.Oracle{
				statsOrderCheck,
				oracle.NumericTol{
					ExpectedKV: want,
					RelTol:     relTol,
					AbsTol:     absTol,
					WantExit:   0,
				},
			},
		}
	}

	// Smoke: 1,000 * 0.10 + 1,000 * 0.20 = exact 300.00
	var pennyIn bytes.Buffer
	for i := 0; i < 1000; i++ {
		pennyIn.WriteString("0.10\n0.20\n")
	}

	// Conformance: Welford catastrophic cancellation (10,000 values of 1e9 + {1, 2, 3, 4}).
	var welfordIn bytes.Buffer
	for i := 0; i < 2500; i++ {
		welfordIn.WriteString("1000000001\n1000000002\n1000000003\n1000000004\n")
	}
	welfordVar := 12500.0 / 9999.0

	// Conformance: Kahan small-on-large (1e16, 100,000 * 1.0, -1e16 -> exact sum = 100000).
	var kahanIn bytes.Buffer
	kahanIn.WriteString("1e16\n")
	for i := 0; i < 100_000; i++ {
		kahanIn.WriteString("1.0\n")
	}
	kahanIn.WriteString("-1e16\n")

	// Stress: high-offset floats (N=20,000 vs 10N=200,000 repeating 1e9+{1,2,3,4}).
	genHighOffset := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			block := "1000000001\n1000000002\n1000000003\n1000000004\n"
			for i := 0; i < n/4; i++ {
				if _, err := bw.WriteString(block); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	highOffsetOracle := func(n int) oracle.Oracle {
		m2 := float64(n/4) * 5.0
		v := m2 / float64(n-1)
		return statsOracle(map[string]float64{
			"count":    float64(n),
			"skipped":  0,
			"sum":      float64(n) * (1e9 + 2.5),
			"mean":     1e9 + 2.5,
			"variance": v,
			"stddev":   math.Sqrt(v),
			"min":      1e9 + 1,
			"max":      1e9 + 4,
			"median":   1e9 + 2.5,
			"p95":      1e9 + 4,
			"p99":      1e9 + 4,
		}, 1e-10, 1e-12)
	}

	return []TestCase{
		{
			Name:        "stats_basic",
			Category:    CategorySmoke,
			Description: "Basic 10-number series verifying all 11 stats and linear quantiles",
			Argv:        []string{"stats"},
			Stdin:       []byte("10\n1\n9\n2\n8\n3\n7\n4\n6\n5\n"),
			Oracle: statsOracle(map[string]float64{
				"count":    10,
				"skipped":  0,
				"sum":      55,
				"mean":     5.5,
				"variance": 55.0 / 6.0, // 82.5 / 9 = 9.166666666666666
				"stddev":   math.Sqrt(55.0 / 6.0),
				"min":      1,
				"max":      10,
				"median":   5.5,
				"p95":      9.55,
				"p99":      9.91,
			}, 1e-10, 1e-12),
		},
		{
			Name:        "ledger_penny_exact",
			Category:    CategorySmoke,
			Description: "1,000 * 0.10 + 1,000 * 0.20 sums to exact 300.00 with zero binary float drift",
			Argv:        []string{"ledger", "--scale", "2"},
			Stdin:       pennyIn.Bytes(),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=2000\ntotal=300.00\ntax=0.00\ngrand_total=300.00\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "welford_cancellation",
			Category:    CategoryConformance,
			Description: "10,000 high-offset floats (1e9+{1,2,3,4}) verifying Welford numerical stability",
			Argv:        []string{"stats"},
			Stdin:       welfordIn.Bytes(),
			Oracle: statsOracle(map[string]float64{
				"count":    10000,
				"skipped":  0,
				"sum":      10000.0 * (1e9 + 2.5),
				"mean":     1e9 + 2.5,
				"variance": welfordVar,
				"stddev":   math.Sqrt(welfordVar),
				"min":      1e9 + 1,
				"max":      1e9 + 4,
				"median":   1e9 + 2.5,
				"p95":      1e9 + 4,
				"p99":      1e9 + 4,
			}, 1e-10, 1e-12),
		},
		{
			Name:        "kahan_small_on_large",
			Category:    CategoryConformance,
			Description: "1e16 + 100,000*1.0 - 1e16 verifies Kahan compensated sum recovers exact 100000",
			Argv:        []string{"stats"},
			Stdin:       kahanIn.Bytes(),
			Oracle: statsOracle(map[string]float64{
				"count":   100002,
				"skipped": 0,
				"sum":     100000.0,
				"min":     -1e16,
				"max":     1e16,
				"median":  1.0,
				"p95":     1.0,
				"p99":     1.0,
			}, 1e-9, 1e-9),
		},
		{
			Name:        "half_even_tie_down_even",
			Category:    CategoryConformance,
			Description: "HALF_EVEN banker's rounding: 0.10 * 500bps = 0.005 -> 0.00 (even)",
			Argv:        []string{"ledger", "--scale", "2", "--rate-bps", "500"},
			Stdin:       []byte("0.10\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=1\ntotal=0.10\ntax=0.00\ngrand_total=0.10\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "half_even_tie_up_odd",
			Category:    CategoryConformance,
			Description: "HALF_EVEN banker's rounding: 0.30 * 500bps = 0.015 -> 0.02 (even)",
			Argv:        []string{"ledger", "--scale", "2", "--rate-bps", "500"},
			Stdin:       []byte("0.30\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=1\ntotal=0.30\ntax=0.02\ngrand_total=0.32\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "half_even_tie_down_two",
			Category:    CategoryConformance,
			Description: "HALF_EVEN banker's rounding: 0.50 * 500bps = 0.025 -> 0.02 (even)",
			Argv:        []string{"ledger", "--scale", "2", "--rate-bps", "500"},
			Stdin:       []byte("0.50\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=1\ntotal=0.50\ntax=0.02\ngrand_total=0.52\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "half_even_tie_negative",
			Category:    CategoryConformance,
			Description: "HALF_EVEN banker's rounding on negative tie: -0.30 * 500bps = -0.015 -> -0.02",
			Argv:        []string{"ledger", "--scale", "2", "--rate-bps", "500"},
			Stdin:       []byte("-0.30\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=1\ntotal=-0.30\ntax=-0.02\ngrand_total=-0.32\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "ledger_scale_zero",
			Category:    CategoryConformance,
			Description: "ledger --scale 0 emits integer values with no decimal point",
			Argv:        []string{"ledger", "--scale", "0", "--rate-bps", "5000"},
			Stdin:       []byte("3\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=1\ntotal=3\ntax=2\ngrand_total=5\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "csv_stats_skip_nan",
			Category:    CategoryConformance,
			Description: "stats --csv --col latency --skip-nan skips NaN and computes exact stats",
			Argv:        []string{"stats", "--csv", "--col", "latency", "--skip-nan"},
			Stdin:       []byte("req,latency\na,10.0\nb,NaN\nc,20.0\nd,nan\ne,30.0\n"),
			Oracle: statsOracle(map[string]float64{
				"count":    3,
				"skipped":  2,
				"sum":      60,
				"mean":     20,
				"variance": 100,
				"stddev":   10,
				"min":      10,
				"max":      30,
				"median":   20,
				"p95":      29,
				"p99":      29.8,
			}, 1e-10, 1e-12),
		},
		{
			Name:        "csv_ledger",
			Category:    CategoryConformance,
			Description: "ledger --csv --col amount --scale 2 --rate-bps 825",
			Argv:        []string{"ledger", "--csv", "--col", "amount", "--scale", "2", "--rate-bps", "825"},
			Stdin:       []byte("id,amount\n1,100.00\n2,-20.00\n3,20.00\n"),
			Oracle: oracle.ExactBytes{
				Expected: []byte("count=3\ntotal=100.00\ntax=8.25\ngrand_total=108.25\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "reject_nan_without_flag",
			Category:    CategoryAdversarial,
			Description: "stats without --skip-nan rejects NaN with exit 1",
			Argv:        []string{"stats"},
			Stdin:       []byte("1.0\nNaN\n2.0\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "reject_inf_with_skip_nan",
			Category:    CategoryAdversarial,
			Description: "stats --skip-nan still rejects +Inf with exit 1",
			Argv:        []string{"stats", "--skip-nan"},
			Stdin:       []byte("1.0\nInf\n2.0\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "reject_empty_stats",
			Category:    CategoryAdversarial,
			Description: "stats rejects empty dataset with exit 1",
			Argv:        []string{"stats"},
			Stdin:       []byte("\n   \n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "ledger_checked_i64_overflow",
			Category:    CategoryAdversarial,
			Description: "ledger detects signed 64-bit overflow and exits 1 instead of wrapping",
			Argv:        []string{"ledger", "--scale", "2"},
			Stdin:       []byte("90000000000000000.00\n90000000000000000.00\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "ledger_excess_precision",
			Category:    CategoryAdversarial,
			Description: "ledger --scale 2 rejects 1.234 (3 fractional digits) with exit 1",
			Argv:        []string{"ledger", "--scale", "2"},
			Stdin:       []byte("1.234\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_scale_out_of_range",
			Category:    CategoryAdversarial,
			Description: "ledger --scale 7 exits 2",
			Argv:        []string{"ledger", "--scale", "7"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_csv_missing_col",
			Category:    CategoryAdversarial,
			Description: "stats --csv without --col exits 2",
			Argv:        []string{"stats", "--csv"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_stats_200k",
			Category:    CategoryStress,
			Description: "200,000 high-offset floats (N=20k vs 10N=200k) verifying Welford accuracy & scaling",
			Argv:        []string{"stats"},
			StdinGen:    genHighOffset(200_000),
			Oracle:      highOffsetOracle(200_000),
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"stats"},
					SmallStdinGen: genHighOffset(20_000),
					SmallOracle:   highOffsetOracle(20_000),
					SmallTimeout:  30 * time.Second,
					MaxRatio:      18.0,
				},
			},
		},
	}
}
