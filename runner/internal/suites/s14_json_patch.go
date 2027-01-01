package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite14JSONPatch() ChallengeSuite {
	return ChallengeSuite{
		ID:              14,
		Slug:            "json-patch",
		Title:           "RFC 6901 JSON Pointer & RFC 6902 Atomic JSON Patch",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-04", "DP-13"},
		Reuses:          []int{11, 12},
		Cases:           buildCases14JSONPatch,
	}
}

func buildCases14JSONPatch() []TestCase {
	// RFC 6901 §5 canonical document (plus "~1" key to verify ~01 -> ~1 decoding order!).
	rfc6901Doc := []byte(`{
		"foo": ["bar", "baz"],
		"": 0,
		"a/b": 1,
		"c%d": 2,
		"e^f": 3,
		"g|h": 4,
		"i\\j": 5,
		"k\"l": 6,
		" ": 7,
		"m~n": 8,
		"~1": 9
	}`)

	// Conformance: all 6 RFC 6902 operations in one combined test.
	allOpsDoc := []byte(`{"a": 1, "b": [10, 20], "c": {"x": 1, "y": 2}, "del": "bye", "mv": {"k": "v"}}`)
	allOpsPatch := []byte(`[
		{"op": "test", "path": "/a", "value": 1.0},
		{"op": "test", "path": "/c", "value": {"y": 2, "x": 1e0}},
		{"op": "add", "path": "/b/-", "value": 30},
		{"op": "add", "path": "/b/1", "value": 15},
		{"op": "remove", "path": "/del"},
		{"op": "replace", "path": "/a", "value": 42},
		{"op": "move", "from": "/mv", "path": "/moved"},
		{"op": "move", "from": "/moved", "path": "/moved"},
		{"op": "copy", "from": "/c", "path": "/c_copy"}
	]`)
	allOpsWant := `{
		"a": 42,
		"b": [10, 15, 20, 30],
		"c": {"x": 1, "y": 2},
		"moved": {"k": "v"},
		"c_copy": {"x": 1, "y": 2}
	}`

	// Conformance: copy must deep-clone so mutating the copy never mutates the original.
	copyAliasDoc := []byte(`{"a": {"nested": [1, 2], "x": 10}}`)
	copyAliasPatch := []byte(`[
		{"op": "copy", "from": "/a", "path": "/b"},
		{"op": "replace", "path": "/b/x", "value": 99},
		{"op": "add", "path": "/b/nested/-", "value": 3}
	]`)
	copyAliasWant := `{"a": {"nested": [1, 2], "x": 10}, "b": {"nested": [1, 2, 3], "x": 99}}`

	// Conformance: diff round-trip (including keys with '/', '~', and "").
	diffFrom := []byte(`{"keep": 1, "drop": true, "a/b": "old", "c~d": [1, 2, 3], "nested": {"x": 1, "y": 2}, "": "empty0"}`)
	diffTo := []byte(`{"keep": 1, "added": [10, 20], "a/b": "new", "c~d": [1, 99], "nested": {"x": 1, "z": 3}, "": "empty1"}`)

	// Adversarial: 10-op patch failing on op 9 (index 9) under --in-place -> doc.json byte-unchanged!
	rollbackDoc := []byte("{\n  \"v\": 0,\n  \"arr\": [\"init\"]\n}\n")
	rollbackPatch := []byte(`[
		{"op": "replace", "path": "/v", "value": 1},
		{"op": "add", "path": "/arr/-", "value": "a"},
		{"op": "add", "path": "/arr/-", "value": "b"},
		{"op": "add", "path": "/k1", "value": 10},
		{"op": "add", "path": "/k2", "value": 20},
		{"op": "copy", "from": "/arr", "path": "/arr2"},
		{"op": "replace", "path": "/v", "value": 7},
		{"op": "remove", "path": "/k1"},
		{"op": "move", "from": "/k2", "path": "/k3"},
		{"op": "test", "path": "/v", "value": 999}
	]`)

	// Gate 2 Stress 1: 20,000-node document + 50-op patch failing at op #49 under --in-place.
	var bigDocBuf bytes.Buffer
	bigDocBuf.WriteString(`{"header":"original","items":[`)
	for i := 0; i < 5000; i++ {
		if i > 0 {
			bigDocBuf.WriteByte(',')
		}
		fmt.Fprintf(&bigDocBuf, `{"id":%d,"tag":"t%04d","ok":true}`, i, i)
	}
	bigDocBuf.WriteString("]}\n")
	bigDocBytes := bigDocBuf.Bytes()

	var bigRollbackPatch bytes.Buffer
	bigRollbackPatch.WriteByte('[')
	for i := 0; i < 49; i++ {
		fmt.Fprintf(&bigRollbackPatch, `{"op":"replace","path":"/items/%d/ok","value":false},`, i)
	}
	bigRollbackPatch.WriteString(`{"op":"test","path":"/header","value":"WRONG"}]`)
	bigRollbackPatchBytes := bigRollbackPatch.Bytes()

	// Gate 2 Stress 2: Scaling N=1,000 vs 10N=10,000 add/replace/test ops on an object document.
	setupScalingPatch := func(n int) func(dir string) error {
		return func(dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "doc.json"), []byte(`{"base":0}`), 0o644); err != nil {
				return err
			}
			f, err := os.Create(filepath.Join(dir, "patch.json"))
			if err != nil {
				return err
			}
			bw := bufio.NewWriterSize(f, 64*1024)
			_ = bw.WriteByte('[')
			// n/2 add ops + (n/2 - 1) replace ops + 1 test op = n ops total.
			half := n / 2
			opIdx := 0
			for i := 0; i < half; i++ {
				if opIdx > 0 {
					_ = bw.WriteByte(',')
				}
				_, _ = fmt.Fprintf(bw, `{"op":"add","path":"/k%05d","value":%d}`, i, i)
				opIdx++
			}
			for i := 0; i < half-1; i++ {
				_, _ = fmt.Fprintf(bw, `,{"op":"replace","path":"/k%05d","value":%d}`, i, i+1)
				opIdx++
			}
			_, _ = fmt.Fprintf(bw, `,{"op":"test","path":"/k%05d","value":%d}]`, half-2, half-1)
			if err := bw.Flush(); err != nil {
				_ = f.Close()
				return err
			}
			return f.Close()
		}
	}
	verifyScalingPatch := func(n int) oracle.Oracle {
		half := n / 2
		return oracle.CustomFunc{
			Label: fmt.Sprintf("jsonpatch-scaling-%d", n),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
				}
				var obj map[string]int
				if err := json.Unmarshal(act.Stdout, &obj); err != nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("invalid json: %v", err)}
				}
				if len(obj) != half+1 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("key count = %d, want %d", len(obj), half+1)}
				}
				if v, ok := obj["base"]; !ok || v != 0 {
					return oracle.Result{Message: "base missing or altered"}
				}
				for i := 0; i < half; i++ {
					k := fmt.Sprintf("k%05d", i)
					v, ok := obj[k]
					if !ok || v != min(i+1, half-1) {
						return oracle.Result{Message: fmt.Sprintf("incorrect patch result at %s", k)}
					}
				}
				return oracle.Result{Passed: true, Message: "ok"}
			},
		}
	}

	cases := []TestCase{}

	// Smoke: RFC 6901 §5 pointer examples.
	ptrVectors := []struct {
		name string
		ptr  string
		want string
	}{
		{"ptr_root", "", string(rfc6901Doc)},
		{"ptr_foo", "/foo", `["bar","baz"]`},
		{"ptr_foo_0", "/foo/0", `"bar"`},
		{"ptr_empty_key", "/", `0`},
		{"ptr_slash_escape", "/a~1b", `1`},
		{"ptr_percent", "/c%d", `2`},
		{"ptr_tilde_escape", "/m~0n", `8`},
		{"ptr_tilde01_order", "/~01", `9`},
	}
	for _, pv := range ptrVectors {
		cases = append(cases, TestCase{
			Name:        pv.name,
			Category:    CategorySmoke,
			Description: fmt.Sprintf("RFC 6901 pointer %q resolves accurately", pv.ptr),
			Argv:        []string{"get", "--pointer", pv.ptr},
			Stdin:       rfc6901Doc,
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: pv.want, WantExit: 0},
		})
	}

	cases = append(cases,
		TestCase{
			Name:        "rfc6902_all_ops",
			Category:    CategoryConformance,
			Description: "All 6 RFC 6902 ops including '-' append, numeric equality 1==1.0, move no-op, and copy",
			Argv:        []string{"apply", "--patch", "patch.json", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: allOpsDoc},
				{RelPath: "patch.json", Content: allOpsPatch},
			},
			Oracle: oracle.CanonicalJSON{ExpectedJSON: allOpsWant, WantExit: 0},
		},
		TestCase{
			Name:        "rfc6902_root_replace",
			Category:    CategoryConformance,
			Description: "add/replace at empty root pointer '' replaces entire document",
			Argv:        []string{"apply", "--patch", "patch.json"},
			Stdin:       []byte(`{"old": 1}`),
			Fixtures: []FixtureFile{
				{RelPath: "patch.json", Content: []byte(`[{"op": "replace", "path": "", "value": [1, 2, 3]}]`)},
			},
			Oracle: oracle.CanonicalJSON{ExpectedJSON: `[1, 2, 3]`, WantExit: 0},
		},
		TestCase{
			Name:        "copy_no_aliasing",
			Category:    CategoryConformance,
			Description: "Mutating a copied subtree does not alias or corrupt the original subtree",
			Argv:        []string{"apply", "--patch", "patch.json", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: copyAliasDoc},
				{RelPath: "patch.json", Content: copyAliasPatch},
			},
			Oracle: oracle.CanonicalJSON{ExpectedJSON: copyAliasWant, WantExit: 0},
		},
		TestCase{
			Name:        "diff_roundtrip",
			Category:    CategoryConformance,
			Description: "diff output fed back into apply transforms from.json into exact to.json (incl. '/' and '~' keys)",
			Argv:        []string{"diff", "from.json", "to.json"},
			Fixtures: []FixtureFile{
				{RelPath: "from.json", Content: diffFrom},
				{RelPath: "to.json", Content: diffTo},
			},
			Oracle: oracle.CustomFunc{
				Label: "JSONPatchDiffRoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("diff exited %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					var ops []any
					if err := json.Unmarshal(act.Stdout, &ops); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("diff stdout is not a JSON array: %v", err), Actual: string(act.Stdout)}
					}
					if act.Invoke == nil || act.WorkDir == "" {
						return oracle.Result{Passed: false, Message: "sandbox Invoke unavailable"}
					}
					patchPath := filepath.Join(act.WorkDir, "generated_patch.json")
					if err := os.WriteFile(patchPath, act.Stdout, 0o644); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("write patch: %v", err)}
					}
					applyAct, err := act.Invoke([]string{"apply", "--patch", "generated_patch.json", "from.json"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("apply invoke failed: %v", err)}
					}
					return oracle.CanonicalJSON{ExpectedJSON: string(diffTo), WantExit: 0}.Verify(applyAct)
				},
			},
		},
		TestCase{
			Name:        "atomic_rollback_inplace",
			Category:    CategoryAdversarial,
			Description: "10-op patch failing at op 9 under --in-place leaves doc.json 100% byte-unchanged",
			Argv:        []string{"apply", "--patch", "patch.json", "--in-place", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: rollbackDoc},
				{RelPath: "patch.json", Content: rollbackPatch},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"9"}, RequireEmptyStdout: true},
					oracle.CustomFunc{
						Label: "doc-byte-unchanged",
						Fn: func(act oracle.Actual) oracle.Result {
							got, err := os.ReadFile(filepath.Join(act.WorkDir, "doc.json"))
							if err != nil {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("read doc.json: %v", err)}
							}
							if !bytes.Equal(got, rollbackDoc) {
								return oracle.Result{
									Passed:   false,
									Message:  "doc.json was modified despite failed patch (atomicity violated!)",
									Expected: string(rollbackDoc),
									Actual:   string(got),
								}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
		},
		TestCase{
			Name:        "atomic_rollback_stdout",
			Category:    CategoryAdversarial,
			Description: "Failing patch in stdout mode emits 0 bytes to stdout and names failing op index on stderr",
			Argv:        []string{"apply", "--patch", "patch.json", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: rollbackDoc},
				{RelPath: "patch.json", Content: rollbackPatch},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"9"}, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "self_move_rejected",
			Category:    CategoryAdversarial,
			Description: "RFC 6902 §4.4 rejects moving a node into its own proper descendant (/a/b -> /a/b/c)",
			Argv:        []string{"apply", "--patch", "patch.json"},
			Stdin:       []byte(`{"a": {"b": {"x": 1}}}`),
			Fixtures: []FixtureFile{
				{RelPath: "patch.json", Content: []byte(`[{"op": "move", "from": "/a/b", "path": "/a/b/c"}]`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "bad_leading_zero_index",
			Category:    CategoryAdversarial,
			Description: "RFC 6901 rejects leading-zero array index /arr/01",
			Argv:        []string{"get", "--pointer", "/arr/01"},
			Stdin:       []byte(`{"arr": [10, 20]}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "bad_oob_add_index",
			Category:    CategoryAdversarial,
			Description: "Out-of-bounds array add /arr/99 rejected with exit 1",
			Argv:        []string{"apply", "--patch", "patch.json"},
			Stdin:       []byte(`{"arr": [1]}`),
			Fixtures: []FixtureFile{
				{RelPath: "patch.json", Content: []byte(`[{"op": "add", "path": "/arr/99", "value": 2}]`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "bad_dangling_tilde_pointer",
			Category:    CategoryAdversarial,
			Description: "Dangling '~' escape in RFC 6901 pointer rejected with exit 1",
			Argv:        []string{"get", "--pointer", "/~"},
			Stdin:       []byte(`{"~": 1}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "bad_cli_both_inplace_and_doc",
			Category:    CategoryAdversarial,
			Description: "Passing both --in-place and positional DOC.json exits 2",
			Argv:        []string{"apply", "--patch", "patch.json", "--in-place", "doc.json", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: []byte(`{}`)},
				{RelPath: "patch.json", Content: []byte(`[]`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:        "test_exponent_overflow_neq",
			Category:    CategoryAdversarial,
			Description: "RFC 6902 test op rejects 1 != 1e9223372036854775808 (huge exponent must not overflow to 0)",
			Argv:        []string{"apply", "--patch", "patch.json"},
			Stdin:       []byte(`1`),
			Fixtures: []FixtureFile{
				{RelPath: "patch.json", Content: []byte(`[{"op": "test", "path": "", "value": 1e9223372036854775808}]`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "test_exponent_overflow_eq",
			Category:    CategoryAdversarial,
			Description: "RFC 6902 test op accepts 1e9223372036854775808 == 10e9223372036854775807 (exact arbitrary-exponent equality)",
			Argv:        []string{"apply", "--patch", "patch.json"},
			Stdin:       []byte(`1e9223372036854775808`),
			Fixtures: []FixtureFile{
				{RelPath: "patch.json", Content: []byte(`[{"op": "test", "path": "", "value": 10e9223372036854775807}]`)},
			},
			Oracle: oracle.CanonicalJSON{ExpectedJSON: `1e9223372036854775808`, WantExit: 0},
		},
		TestCase{
			Name:        "stress_atomic_20k_rollback",
			Category:    CategoryStress,
			Description: "20,000-node document + 50-op patch failing at op #49 leaves --in-place file untouched",
			Argv:        []string{"apply", "--patch", "patch.json", "--in-place", "doc.json"},
			Fixtures: []FixtureFile{
				{RelPath: "doc.json", Content: bigDocBytes},
				{RelPath: "patch.json", Content: bigRollbackPatchBytes},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"49"}, RequireEmptyStdout: true},
					oracle.CustomFunc{
						Label: "20k-doc-unchanged",
						Fn: func(act oracle.Actual) oracle.Result {
							got, err := os.ReadFile(filepath.Join(act.WorkDir, "doc.json"))
							if err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							if !bytes.Equal(got, bigDocBytes) {
								return oracle.Result{Passed: false, Message: "20k doc.json mutated on failed patch"}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
			Timeout: 15 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
			},
		},
		TestCase{
			Name:        "stress_scaling_ops",
			Category:    CategoryStress,
			Description: "Scaling ratio applying N=1,000 vs 10N=10,000 add/replace/test ops",
			Argv:        []string{"apply", "--patch", "patch.json", "doc.json"},
			SetupFS:     setupScalingPatch(10_000),
			Oracle:      verifyScalingPatch(10_000),
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"apply", "--patch", "patch.json", "doc.json"},
					SmallSetupFS: setupScalingPatch(1_000),
					SmallOracle:  verifyScalingPatch(1_000),
					SmallTimeout: 30 * time.Second,
					MaxRatio:     25.0,
				},
			},
		},
	)

	return cases
}
