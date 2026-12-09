package sortx

import "math"

// SortStable sorts items in place using a guaranteed worst-case O(n log n),
// O(1)-call-stack, strictly stable bottom-up iterative merge sort.
// When cmp(a, b) == 0, the earlier element in items stays first.
func SortStable[T any](items []T, cmp func(a, b T) int) {
	n := len(items)
	if n <= 1 {
		return
	}
	src := items
	dst := make([]T, n)
	swapped := false

	for width := 1; width < n; width *= 2 {
		for left := 0; left < n; left += 2 * width {
			mid := left + width
			if mid > n {
				mid = n
			}
			right := left + 2*width
			if right > n {
				right = n
			}
			mergeRuns(src, dst, left, mid, right, cmp)
		}
		src, dst = dst, src
		swapped = !swapped
	}
	if swapped {
		copy(items, src)
	}
}

func mergeRuns[T any](src, dst []T, left, mid, right int, cmp func(a, b T) int) {
	i, j, k := left, mid, left
	for i < mid && j < right {
		// <= (NOT <) preserves strict stability!
		if cmp(src[i], src[j]) <= 0 {
			dst[k] = src[i]
			i++
		} else {
			dst[k] = src[j]
			j++
		}
		k++
	}
	for i < mid {
		dst[k] = src[i]
		i++
		k++
	}
	for j < right {
		dst[k] = src[j]
		j++
		k++
	}
}

// IsSorted verifies whether items are ordered according to cmp.
// If strict is true, adjacent elements must satisfy cmp(a, b) < 0 (no duplicates);
// otherwise cmp(a, b) <= 0.
// Returns (true, -1) if ordered, or (false, badIndex) with the 0-based index of
// the first element violating the order.
func IsSorted[T any](items []T, cmp func(a, b T) int, strict bool) (ok bool, badIndex int) {
	for i := 1; i < len(items); i++ {
		c := cmp(items[i-1], items[i])
		if c > 0 || (strict && c == 0) {
			return false, i
		}
	}
	return true, -1
}

// CompareFloatGeneral establishes a total order over IEEE-754 float64 values:
// NaN < -Inf < finite numbers < +Inf, with -0.0 == +0.0 and NaN == NaN.
func CompareFloatGeneral(a, b float64) int {
	aNaN := math.IsNaN(a)
	bNaN := math.IsNaN(b)
	if aNaN && bNaN {
		return 0
	}
	if aNaN {
		return -1
	}
	if bNaN {
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
