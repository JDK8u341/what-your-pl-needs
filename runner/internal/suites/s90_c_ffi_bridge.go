package suites

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/fixtures"
)

func s90CFfiBridge() ChallengeSuite {
	return ChallengeSuite{
		ID:              90,
		Slug:            "c-ffi-bridge",
		Title:           "C ABI / FFI Bridge & Native Dynamic Plugin Host",
		Stage:           9,
		HostTier:        "L6",
		HarnessMode:     "ffi-abi-fixture",
		DesignPressures: []string{"DP-07", "DP-15"},
		Reuses:          []int{11, 12, 88},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "ffi_all_12_contracts",
					Category:    "smoke",
					Description: "Compile wypn_ffi_fixture.{h,c} on demand, invoke all 12 contracts, verify exact outputs & active_allocs == 0",
					Timeout:     25 * time.Second,
					CustomRun:   s90RunSmoke,
				},
				{
					Name:        "ffi_padded_struct_and_callback_ctx",
					Category:    "conformance",
					Description: "Adversarial padded struct alignment, string cap truncation, and 1,000-item qsort_structs with distinct user_ctx modes",
					Timeout:     25 * time.Second,
					CustomRun:   s90RunConformance,
				},
				{
					Name:        "ffi_bad_lib_and_bad_task_json",
					Category:    "adversarial",
					Description: "Nonexistent --lib, missing symbol shlib, malformed JSON exit 1; missing --lib exits 2",
					Timeout:     20 * time.Second,
					CustomRun:   s90RunAdversarial,
				},
				{
					Name:               "stress_50k_alloc_free_and_1k_qsort",
					Category:           "stress",
					Description:        "N=5,000 vs 10N=50,000 alloc/free FFI roundtrips + 1,000-item qsort_structs callback sort within 32 MiB RSS",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s90MakeStress(5000),
							MinBaseDuration: 10 * time.Millisecond,
						},
					},
					CustomRun: s90MakeStress(50000),
				},
			}
		},
	}
}

func s90BuildFixtureLib(ctx CustomRunContext) (string, error) {
	return ctx.BuildCFixtureLib("wypn_ffi_fixture", map[string][]byte{
		"wypn_ffi_fixture.h": fixtures.WypnFFIFixtureH,
		"wypn_ffi_fixture.c": fixtures.WypnFFIFixtureC,
	})
}

func s90RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	libPath, err := s90BuildFixtureLib(ctx)
	if err != nil {
		return CustomRunResult{Message: "build fixture lib: " + err.Error(), Duration: time.Since(start)}
	}
	dir, clean, err := s9MakeDir(ctx, "s90-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	task := `{
  "ops": [
    {"op": "scalar_arith", "a": 4, "b": 8, "c": 1.25},
    {"op": "u64_mix", "x": 123, "y": 456},
    {"op": "struct_eval_val", "tag": 3, "value": 10.0, "count": 4, "flag": 1},
    {"op": "struct_eval_ptr", "id": 99, "inner": {"tag": 3, "value": 10.0, "count": 4, "flag": 1}},
    {"op": "cstr_upper_len", "in": "Hello, FFI!", "cap": 64},
    {"op": "bytes_xor", "bytes": [1, 2, 3, 255], "key": 170},
    {"op": "alloc_roundtrip", "count": 100, "len": 64, "fill": 65},
    {"op": "out_param_div", "num": -17, "den": 5},
    {"op": "out_param_div", "num": 5, "den": 0},
    {"op": "qsort_structs", "order": "asc_key_desc_flags", "items": [{"key": 30, "flags": 1, "weight": 1.0}, {"key": 10, "flags": 2, "weight": 2.0}, {"key": 10, "flags": 9, "weight": 3.0}]},
    {"op": "fold_i64", "mode": "weighted_sum", "mul": 3, "init": 10, "vals": [1, 2, 3, 4]}
  ]
}`
	o := s9RunCLI(ctx, dir, []byte(task), 12*time.Second, "--lib", libPath, "--task", "-")
	if o.ExitCode != 0 {
		return s9Fail("c-ffi-bridge smoke failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	leaks, _ := s9ToInt64(m["active_allocs"])
	if leaks != 0 {
		return s9Fail(fmt.Sprintf("active_allocs=%d want 0", leaks), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	resArr, _ := m["results"].([]any)
	if len(resArr) != 11 {
		return s9Fail(fmt.Sprintf("expected 11 results, got %d", len(resArr)), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	// Check scalar_arith == 9.25, struct_eval_val == 15.0, struct_eval_ptr score == 30.0, cstr == "HELLO, FFI!", fold == 40
	r0 := resArr[0].(map[string]any)
	if v, _ := s9ToFloat(r0["result"]); math.Abs(v-9.25) > 1e-9 {
		return s9Fail(fmt.Sprintf("scalar_arith=%g want 9.25", v), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r2 := resArr[2].(map[string]any)
	if v, _ := s9ToFloat(r2["result"]); math.Abs(v-15.0) > 1e-9 {
		return s9Fail(fmt.Sprintf("struct_eval_val=%g want 15.0", v), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r3 := resArr[3].(map[string]any)
	if v, _ := s9ToFloat(r3["score"]); math.Abs(v-30.0) > 1e-9 {
		return s9Fail(fmt.Sprintf("struct_eval_ptr score=%g want 30.0", v), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r4 := resArr[4].(map[string]any)
	if r4["out"] != "HELLO, FFI!" {
		return s9Fail(fmt.Sprintf("cstr out=%v", r4["out"]), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r8 := resArr[8].(map[string]any)
	if rc, _ := s9ToInt64(r8["rc"]); rc != -1 {
		return s9Fail(fmt.Sprintf("div by 0 rc=%d want -1", rc), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r9 := resArr[9].(map[string]any)
	qItems := r9["items"].([]any)
	if k0, _ := s9ToInt64(qItems[0].(map[string]any)["key"]); k0 != 10 {
		return s9Fail(fmt.Sprintf("qsort first key=%d want 10", k0), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	if f0, _ := s9ToInt64(qItems[0].(map[string]any)["flags"]); f0 != 9 {
		return s9Fail(fmt.Sprintf("qsort first flags=%d want 9", f0), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	r10 := resArr[10].(map[string]any)
	if v, _ := s9ToInt64(r10["result"]); v != 40 {
		return s9Fail(fmt.Sprintf("fold_i64=%d want 40", v), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s90RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	libPath, err := s90BuildFixtureLib(ctx)
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	dir, clean, err := s9MakeDir(ctx, "s90-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	var itemsSB strings.Builder
	itemsSB.WriteString(`[`)
	for i := 0; i < 1000; i++ {
		if i > 0 {
			itemsSB.WriteByte(',')
		}
		key := (i * 37) % 100
		flags := (i * 13) % 50
		fmt.Fprintf(&itemsSB, `{"key":%d,"flags":%d,"weight":1.5}`, key, flags)
	}
	itemsSB.WriteString(`]`)

	task := fmt.Sprintf(`{
  "ops": [
    {"op": "struct_eval_val", "tag": 255, "value": 3.5, "count": -10, "flag": 0},
    {"op": "cstr_upper_len", "in": "abcdef", "cap": 4},
    {"op": "qsort_structs", "order": "asc_key_desc_flags", "items": %s},
    {"op": "qsort_structs", "order": "desc_key", "items": %s}
  ]
}`, itemsSB.String(), itemsSB.String())

	o := s9RunCLI(ctx, dir, []byte(task), 15*time.Second, "--lib", libPath)
	if o.ExitCode != 0 {
		return s9Fail("conformance failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	resArr := m["results"].([]any)
	// Truncated cstr_upper_len("abcdef", 4) -> rc=-1, out="ABC"
	r1 := resArr[1].(map[string]any)
	if rc, _ := s9ToInt64(r1["rc"]); rc != -1 || r1["out"] != "ABC" {
		return s9Fail(fmt.Sprintf("truncated cstr mismatch: %v", r1), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	ascItems := resArr[2].(map[string]any)["items"].([]any)
	descItems := resArr[3].(map[string]any)["items"].([]any)
	ak0, _ := s9ToInt64(ascItems[0].(map[string]any)["key"])
	akLast, _ := s9ToInt64(ascItems[999].(map[string]any)["key"])
	dk0, _ := s9ToInt64(descItems[0].(map[string]any)["key"])
	dkLast, _ := s9ToInt64(descItems[999].(map[string]any)["key"])
	if ak0 != 0 || akLast != 99 || dk0 != 99 || dkLast != 0 {
		return s9Fail(fmt.Sprintf("qsort ctx order mismatch: asc=(%d..%d) desc=(%d..%d)", ak0, akLast, dk0, dkLast), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s90RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	libPath, err := s90BuildFixtureLib(ctx)
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	emptyLib, err := ctx.BuildCFixtureLib("wypn_empty_shlib", map[string][]byte{
		"empty.c": []byte(`#ifdef _WIN32
__declspec(dllexport)
#endif
int dummy_fn(void) { return 1; }
`),
	})
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}

	dir, clean, err := s9MakeDir(ctx, "s90-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// 1. Nonexistent --lib -> exit 1
	o1 := s9RunCLI(ctx, dir, []byte(`{"ops":[]}`), 8*time.Second, "--lib", filepath.Join(dir, "nope.dll"))
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on missing lib, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	// 2. Shared library missing fixture symbols -> exit 1
	o2 := s9RunCLI(ctx, dir, []byte(`{"ops":[]}`), 8*time.Second, "--lib", emptyLib)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on missing symbols, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}
	// 3. Malformed task JSON -> exit 1
	o3 := s9RunCLI(ctx, dir, []byte(`{bad`), 8*time.Second, "--lib", libPath)
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 1 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on malformed task JSON, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	// 4. Missing --lib flag -> exit 2
	o4 := s9RunCLI(ctx, dir, []byte(`{"ops":[]}`), 8*time.Second)
	peak = s7MaxU64(peak, o4.PeakRSSBytes)
	if o4.ExitCode != 2 || len(strings.TrimSpace(string(o4.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on missing --lib, got %d", o4.ExitCode), 4, peak, time.Since(start), o4)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s90MakeStress(allocCount int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		libPath, err := s90BuildFixtureLib(ctx)
		if err != nil {
			return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s90-stress-%d", allocCount))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var itemsSB strings.Builder
		itemsSB.WriteString(`[`)
		for i := 0; i < 1000; i++ {
			if i > 0 {
				itemsSB.WriteByte(',')
			}
			fmt.Fprintf(&itemsSB, `{"key":%d,"flags":%d,"weight":1.0}`, (1000-i)%127, i)
		}
		itemsSB.WriteString(`]`)

		task := fmt.Sprintf(`{"ops":[{"op":"alloc_roundtrip","count":%d,"len":64,"fill":65},{"op":"qsort_structs","order":"asc_key_desc_flags","items":%s}]}`,
			allocCount, itemsSB.String())

		o := s9RunCLI(ctx, dir, []byte(task), 25*time.Second, "--lib", libPath)
		if o.ExitCode != 0 {
			return s9Fail("stress FFI failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		m, err := s9ParseJSONObject(o.Stdout)
		if err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		leaks, ok := s9ToInt64(m["active_allocs"])
		if !ok || leaks != 0 {
			return s9Fail(fmt.Sprintf("FFI leak audit failed: active_allocs=%d", leaks), 1, o.PeakRSSBytes, o.Duration, o)
		}
		if err := s90StressResults(m, allocCount); err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}

func s90StressResults(m map[string]any, alloc int) error {
	results, _ := m["results"].([]any)
	if len(results) != 2 {
		return fmt.Errorf("expected allocation and sort results")
	}
	a, _ := results[0].(map[string]any)
	checked, ok := s9ToInt64(a["verified"])
	if !ok || checked != int64(alloc) {
		return fmt.Errorf("allocation verification count: want %d", alloc)
	}
	r, _ := results[1].(map[string]any)
	items, _ := r["items"].([]any)
	if len(items) != 1000 {
		return fmt.Errorf("expected 1000 sorted records, got %d", len(items))
	}
	var seen [1000]bool
	prevK, prevF := int64(-1), int64(0)
	for _, entry := range items {
		v, _ := entry.(map[string]any)
		k, ko := s9ToInt64(v["key"])
		f, fo := s9ToInt64(v["flags"])
		w, wo := s9ToFloat(v["weight"])
		if !ko || !fo || !wo || f < 0 || f >= 1000 || seen[f] || w != 1 || k != (1000-f)%127 || k < prevK || (k == prevK && f >= prevF) {
			return fmt.Errorf("invalid or unsorted item key=%d flags=%d weight=%g", k, f, w)
		}
		seen[f] = true
		prevK, prevF = k, f
	}
	return nil
}
