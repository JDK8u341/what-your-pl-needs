package harness

import "fmt"

// The kernel high-water result m is max(pre-exec RSS, target RSS). If m
// exceeds the entire pre-exec virtual address space bound, it is attributable
// to the SUT (under the platform's kernel RSS accounting). Otherwise only
// the interval [0,m] is certified. nil lower-bound pointers mean exact.
func rssLower(upper, preExecBound uint64) uint64 {
	if upper > preExecBound {
		return upper
	}
	return 0
}

func lowerIfUncertain(lower, upper uint64) *uint64 {
	if lower == upper {
		return nil
	}
	return &lower
}

func rssLowerValue(lower *uint64, upper uint64) uint64 {
	if lower == nil {
		return upper
	}
	return *lower
}

func backendRSSBound(backend any) uint64 {
	if b, ok := backend.(interface{ PreExecRSSBound() uint64 }); ok {
		return b.PreExecRSSBound()
	}
	return 0
}

func setCaseRSS(cr *CaseResult, upper, lower uint64, baseline Baseline) {
	cr.PeakRSSBytes = upper
	cr.PeakRSSLowerBytes = lowerIfUncertain(lower, upper)
	cr.WorkingRSSBytes = workingRSS(upper, rssLowerValue(baseline.MBaseLowerBytes, baseline.MBaseBytes))
	workLower := workingRSS(lower, baseline.MBaseBytes)
	cr.WorkingRSSLowerBytes = lowerIfUncertain(workLower, cr.WorkingRSSBytes)
}

// A pass requires that every possible working RSS satisfy the budget. A fail
// is a measured violation only when every possible working RSS exceeds it.
// In between, refuse to qualify the gate and explicitly mark it indeterminate.
func checkRSS(cr *CaseResult, baseline Baseline, budget uint64) string {
	if budget == 0 || cr.WorkingRSSBytes <= budget {
		return ""
	}
	lower := rssLowerValue(cr.WorkingRSSLowerBytes, cr.WorkingRSSBytes)
	if lower <= budget {
		cr.RSSIndeterminate = true
		return formatRSSIndeterminate(lower, cr.WorkingRSSBytes, budget)
	}
	if cr.PeakRSSLowerBytes != nil || baseline.MBaseLowerBytes != nil {
		return fmt.Sprintf("peak RSS exceeded ceiling: working RSS in [%.3f, %.3f] MiB, entire interval above limit %.3f MiB",
			bytesToMiB(lower), bytesToMiB(cr.WorkingRSSBytes), bytesToMiB(budget))
	}
	return formatRSSFailure(cr.PeakRSSBytes, cr.WorkingRSSBytes, baseline.MBaseBytes+budget, baseline.MBaseBytes, budget)
}

func formatRSSIndeterminate(lower, upper, budget uint64) string {
	return fmt.Sprintf("RSS measurement indeterminate: working RSS in [%.3f, %.3f] MiB overlaps limit %.3f MiB; gate not qualified",
		bytesToMiB(lower), bytesToMiB(upper), bytesToMiB(budget))
}
