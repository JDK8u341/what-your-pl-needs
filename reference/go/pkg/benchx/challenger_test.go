package benchx

import (
	"fmt"
	"os"
	"testing"
)

func TestBenchxHelperProcess(t *testing.T) {
	mode := os.Getenv("BENCHX_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "tap-incomplete":
		fmt.Print("TAP version 14\n1..2\nok 1 - only one of two\n")
		os.Exit(0)
	case "tap-no-plan":
		fmt.Print("TAP version 14\nok 1 - missing plan\n")
		os.Exit(0)
	case "tap-bailout-zero":
		fmt.Print("TAP version 14\n1..2\nok 1 - first\nBail out! abort\n")
		os.Exit(0)
	case "tap-zero-skip":
		fmt.Print("TAP version 14\n1..0 # SKIP nothing to run\n")
		os.Exit(0)
	case "tap-all-skip":
		fmt.Print("TAP version 14\n1..2\nok 1 - a # SKIP\nok 2 - b # SKIP\n")
		os.Exit(0)
	case "tap-pass":
		fmt.Print("TAP version 14\n1..2\nok 1 - a\nok 2 - b\n")
		os.Exit(0)
	}
	os.Exit(1)
}

// Probe 3: TAP output exiting 0 with incomplete plan (1..2 with only ok 1) must NOT be classified as "passed".
func TestChallengerTAPIncompletePlanExitZeroNotPassed(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(mode string) CaseResult {
		t.Setenv("BENCHX_HELPER_MODE", mode)
		rep, rerr := RunTestSuite(SuiteSpec{
			Name:      "probe-" + mode,
			TimeoutMS: 5000,
			Cases: []TestCaseSpec{
				{
					Name: mode,
					Cmd:  []string{exe, "-test.run=^TestBenchxHelperProcess$"},
					Mode: "tap",
				},
			},
		})
		if rerr != nil {
			t.Fatalf("RunTestSuite(%s): %v", mode, rerr)
		}
		if len(rep.Cases) != 1 {
			t.Fatalf("expected 1 case, got %d", len(rep.Cases))
		}
		return rep.Cases[0]
	}

	inc := runCase("tap-incomplete")
	if inc.Status == "passed" {
		t.Fatalf("BUG: TAP output exiting 0 with incomplete plan (1..2 with only ok 1) was classified as %q (msg=%q)", inc.Status, inc.Message)
	}

	noPlan := runCase("tap-no-plan")
	if noPlan.Status == "passed" {
		t.Fatalf("BUG: TAP output exiting 0 with missing plan was classified as %q (msg=%q)", noPlan.Status, noPlan.Message)
	}

	bail := runCase("tap-bailout-zero")
	if bail.Status == "passed" {
		t.Fatalf("BUG: TAP output exiting 0 with Bail out! was classified as %q", bail.Status)
	}

	zskip := runCase("tap-zero-skip")
	if zskip.Status != "skipped" {
		t.Fatalf("expected 1..0 # SKIP to be skipped, got %q", zskip.Status)
	}

	askip := runCase("tap-all-skip")
	if askip.Status != "skipped" {
		t.Fatalf("expected all # SKIP to be skipped, got %q", askip.Status)
	}

	pass := runCase("tap-pass")
	if pass.Status != "passed" {
		t.Fatalf("expected complete 1..2 TAP to be passed, got %q (%s)", pass.Status, pass.Message)
	}
}

// Probe 3b: Boundary stats cases (n=1, identical samples IQR=0, baseline equality).
func TestChallengerBenchStatsBoundaries(t *testing.T) {
	st1 := ComputeStats([]float64{42.5})
	if st1.Count != 1 || st1.MedianUS != 42.5 || st1.StdDevUS != 0 || st1.IQRUS != 0 || st1.Outliers != 0 {
		t.Fatalf("unexpected n=1 stats: %+v", st1)
	}

	stFlat := ComputeStats([]float64{10, 10, 10, 10})
	if stFlat.IQRUS != 0 || stFlat.Outliers != 0 || stFlat.StdDevUS != 0 {
		t.Fatalf("unexpected flat stats: %+v", stFlat)
	}

	regEq := CompareBaseline(st1, 42.5, 0.0)
	if regEq.Regressed {
		t.Fatalf("exact equal median should not regress at 0%% threshold: %+v", regEq)
	}
}
