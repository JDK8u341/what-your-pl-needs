package suites

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite35MyersDiff() ChallengeSuite {
	return ChallengeSuite{
		ID:              35,
		Slug:            "myers-diff",
		Title:           "Myers O(ND) Diff & Atomic Unified Patch Engine",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-04", "DP-12"},
		Reuses:          []int{1, 2, 5, 12},
		Cases:           buildCases35MyersDiff,
	}
}

// buildLowEditPair constructs two deterministic n-line files differing at `edits` well-spaced
// positions (every spacing lines, unambiguous single-line delete / insert / replace so the
// minimal Myers edit script AND unified diff output are 100% deterministic!).
func buildLowEditPair(n, edits int) (fileA, fileB, expectedUnifiedDiff []byte) {
	linesA := make([]string, n)
	for i := 0; i < n; i++ {
		linesA[i] = fmt.Sprintf("line_%06d_payload_common_content_abcdef", i+1)
	}

	var bufA, bufB, diffBuf bytes.Buffer
	for _, l := range linesA {
		bufA.WriteString(l)
		bufA.WriteByte('\n')
	}

	// Place `edits` single-line modifications spaced at least 20 lines apart so `-U 3` hunks NEVER overlap.
	spacing := n / (edits + 1)
	if spacing < 20 {
		spacing = 20
	}
	diffBuf.WriteString("--- a.txt\n+++ b.txt\n")

	linesB := make([]string, 0, n+edits)
	curA := 0
	delta := 0 // len(B) - len(A) so far
	for e := 0; e < edits; e++ {
		pos := (e + 1) * spacing // 0-based index in A
		if pos >= n-5 {
			break
		}
		for curA < pos {
			linesB = append(linesB, linesA[curA])
			curA++
		}
		oldStart := pos - 3 + 1 // 1-based with 3 leading context lines
		newStart := oldStart + delta

		switch e % 3 {
		case 0: // single-line replacement
			mod := fmt.Sprintf("MODIFIED_%06d_new_value", pos+1)
			linesB = append(linesB, mod)
			fmt.Fprintf(&diffBuf, "@@ -%d,7 +%d,7 @@\n", oldStart, newStart)
			for c := pos - 3; c < pos; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			diffBuf.WriteString("-" + linesA[pos] + "\n")
			diffBuf.WriteString("+" + mod + "\n")
			for c := pos + 1; c <= pos+3; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			curA++
		case 1: // single-line deletion
			fmt.Fprintf(&diffBuf, "@@ -%d,7 +%d,6 @@\n", oldStart, newStart)
			for c := pos - 3; c < pos; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			diffBuf.WriteString("-" + linesA[pos] + "\n")
			for c := pos + 1; c <= pos+3; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			curA++
			delta--
		case 2: // single-line insertion BEFORE linesA[pos]
			ins := fmt.Sprintf("INSERTED_%06d_fresh_line", pos+1)
			linesB = append(linesB, ins)
			fmt.Fprintf(&diffBuf, "@@ -%d,6 +%d,7 @@\n", oldStart, newStart)
			for c := pos - 3; c < pos; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			diffBuf.WriteString("+" + ins + "\n")
			for c := pos; c < pos+3; c++ {
				diffBuf.WriteString(" " + linesA[c] + "\n")
			}
			delta++
		}
	}
	for curA < n {
		linesB = append(linesB, linesA[curA])
		curA++
	}
	for _, l := range linesB {
		bufB.WriteString(l)
		bufB.WriteByte('\n')
	}
	return bufA.Bytes(), bufB.Bytes(), diffBuf.Bytes()
}

// verifyUnifiedDiffStructure checks that diffBytes is a syntactically valid unified diff with
// exact file headers, valid hunk counts, and total edit lines <= maxEditLines.
func verifyUnifiedDiffStructure(diffBytes []byte, wantLabelA, wantLabelB string, maxEditLines int) error {
	text := string(diffBytes)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) < 3 {
		return fmt.Errorf("unified diff too short (%d lines)", len(lines))
	}
	if lines[0] != "--- "+wantLabelA || lines[1] != "+++ "+wantLabelB {
		return fmt.Errorf("unexpected diff headers: %q / %q", lines[0], lines[1])
	}
	hunks := 0
	editLines := 0
	for i := 2; i < len(lines); {
		hdr := lines[i]
		if !strings.HasPrefix(hdr, "@@ -") || !strings.HasSuffix(hdr, " @@") {
			return fmt.Errorf("expected hunk header at line %d, got %q", i+1, hdr)
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(hdr, "@@ "), " @@")
		parts := strings.Split(inner, " ")
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "-") || !strings.HasPrefix(parts[1], "+") {
			return fmt.Errorf("malformed hunk range %q", hdr)
		}
		parseCount := func(s string) (int, error) {
			if idx := strings.IndexByte(s, ','); idx >= 0 {
				return strconv.Atoi(s[idx+1:])
			}
			return 1, nil
		}
		wantOld, err1 := parseCount(parts[0][1:])
		wantNew, err2 := parseCount(parts[1][1:])
		if err1 != nil || err2 != nil {
			return fmt.Errorf("bad hunk counts in %q", hdr)
		}
		i++
		gotOld, gotNew := 0, 0
		for i < len(lines) && !strings.HasPrefix(lines[i], "@@ -") {
			l := lines[i]
			switch {
			case strings.HasPrefix(l, " "):
				gotOld++
				gotNew++
			case strings.HasPrefix(l, "-"):
				gotOld++
				editLines++
			case strings.HasPrefix(l, "+"):
				gotNew++
				editLines++
			case l == `\ No newline at end of file`:
			default:
				return fmt.Errorf("unexpected hunk line %q at line %d", l, i+1)
			}
			i++
		}
		if gotOld != wantOld || gotNew != wantNew {
			return fmt.Errorf("hunk %d line count mismatch: got (-%d,+%d), header wants (-%d,+%d)",
				hunks+1, gotOld, gotNew, wantOld, wantNew)
		}
		hunks++
	}
	if hunks == 0 {
		return fmt.Errorf("unified diff contains 0 hunks")
	}
	if maxEditLines > 0 && editLines > maxEditLines {
		return fmt.Errorf("non-minimal diff: %d edit lines exceeds bound %d", editLines, maxEditLines)
	}
	return nil
}

func buildCases35MyersDiff() []TestCase {
	// Smoke files
	basicA := []byte("alpha\nbeta\ngamma\ndelta\n")
	basicB := []byte("alpha\nBETA\ngamma\ndelta\nepsilon\n")
	wantBasicDiff := "--- a.txt\n+++ b.txt\n@@ -1,4 +1,5 @@\n alpha\n-beta\n+BETA\n gamma\n delta\n+epsilon\n"

	// Context merge & -U 0 files (2 distant edits + 2 close edits)
	ctxA := []byte("l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nl12\nl13\nl14\nl15\n")
	ctxB := []byte("l1\nL2\nl3\nl4\nl5\nL6\nl7\nl8\nl9\nl10\nl11\nl12\nl13\nL14\nl15\n")
	wantCtxU3 := strings.Join([]string{
		"--- a.txt",
		"+++ b.txt",
		"@@ -1,9 +1,9 @@",
		" l1",
		"-l2",
		"+L2",
		" l3",
		" l4",
		" l5",
		"-l6",
		"+L6",
		" l7",
		" l8",
		" l9",
		"@@ -11,5 +11,5 @@",
		" l11",
		" l12",
		" l13",
		"-l14",
		"+L14",
		" l15",
	}, "\n") + "\n"
	wantCtxU0 := strings.Join([]string{
		"--- a.txt",
		"+++ b.txt",
		"@@ -2 +2 @@",
		"-l2",
		"+L2",
		"@@ -6 +6 @@",
		"-l6",
		"+L6",
		"@@ -14 +14 @@",
		"-l14",
		"+L14",
	}, "\n") + "\n"

	// No trailing newline vectors
	noNLA := []byte("alpha\nbeta")    // lacks \n
	yesNLB := []byte("alpha\nbeta\n") // has \n
	wantNoNLDiff := "--- a.txt\n+++ b.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n\\ No newline at end of file\n+beta\n"

	bothNoNLA := []byte("one\ntwo")
	bothNoNLB := []byte("one\nTWO")
	wantBothNoNLDiff := "--- a2.txt\n+++ b2.txt\n@@ -1,2 +1,2 @@\n one\n-two\n\\ No newline at end of file\n+TWO\n\\ No newline at end of file\n"

	// Shifted offset patch (+5 lines at top)
	shiftedTarget := []byte("p1\np2\np3\np4\np5\nhead\nold\ntail\n")
	shiftedPatch := []byte("--- orig.txt\n+++ new.txt\n@@ -1,3 +1,3 @@\n head\n-old\n+NEW\n tail\n")
	wantShiftedOut := []byte("p1\np2\np3\np4\np5\nhead\nNEW\ntail\n")

	// Atomic conflict rollback: hunk 1 matches, hunk 2 conflicts!
	rollbackTarget := []byte("l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n")
	conflictPatch := []byte(strings.Join([]string{
		"--- target.txt",
		"+++ target.txt",
		"@@ -1,3 +1,3 @@",
		" l1",
		"-l2",
		"+L2_CHANGED",
		" l3",
		"@@ -8,3 +8,3 @@",
		" l8",
		"-WRONG_CONTEXT_LINE",
		"+L9_CHANGED",
		" l10",
	}, "\n") + "\n")

	// Gate 2 Stress A: 20,000-line files with 40 scattered unambiguous edits
	big20kA, big20kB, big20kDiff := buildLowEditPair(20_000, 40)
	big20kASHA := sha256.Sum256(big20kA)
	big20kBSHA := sha256.Sum256(big20kB)
	big20kDiffSHA := sha256.Sum256(big20kDiff)

	// Gate 2 Stress B: N=2,000 vs 10N=20,000 lines with 20 scattered edits (symmetric diff+patch round-trip!)
	scaleSmallA, scaleSmallB, scaleSmallDiff := buildLowEditPair(2_000, 20)
	scaleLargeA, scaleLargeB, scaleLargeDiff := buildLowEditPair(20_000, 20)
	scaleSmallDiffSHA := sha256.Sum256(scaleSmallDiff)
	scaleLargeDiffSHA := sha256.Sum256(scaleLargeDiff)
	scaleSmallBSHA := sha256.Sum256(scaleSmallB)
	scaleLargeBSHA := sha256.Sum256(scaleLargeB)

	verifyScalingDiffAndPatch := func(wantDiff []byte, wantDiffSHA, wantBSHA [32]byte) oracle.Oracle {
		return oracle.CustomFunc{
			Label: "ScalingDiffAndPatch",
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 1 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("diff exited %d, want 1 (stderr=%q)", act.ExitCode, string(act.Stderr))}
				}
				if len(act.Stdout) != len(wantDiff) || sha256.Sum256(act.Stdout) != wantDiffSHA {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("unified diff exact SHA mismatch (got %dB want %dB)", len(act.Stdout), len(wantDiff))}
				}
				if act.Invoke == nil || act.WorkDir == "" {
					return oracle.Result{Passed: false, Message: "missing sandbox Invoke"}
				}
				if err := os.WriteFile(filepath.Join(act.WorkDir, "out.patch"), act.Stdout, 0o644); err != nil {
					return oracle.Result{Passed: false, Message: err.Error()}
				}
				pRes, err := act.Invoke([]string{"patch", "--patch", "out.patch", "a.txt"}, nil)
				if err != nil || pRes.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("patch failed: exit=%d err=%v stderr=%q", pRes.ExitCode, err, string(pRes.Stderr))}
				}
				if sha256.Sum256(pRes.Stdout) != wantBSHA {
					return oracle.Result{Passed: false, Message: "patched output SHA-256 mismatch"}
				}
				return oracle.Result{Passed: true, Message: "exact unified diff + patch round-trip verified"}
			},
		}
	}

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "identical_and_basic_diff",
			Category:    CategorySmoke,
			Description: "Identical files exit 0 (0B stdout), differing files exit 1 with exact unified diff, and patch round-trips forward & reverse",
			Argv:        []string{"diff", "a.txt", "a.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: basicA},
				{RelPath: "b.txt", Content: basicB},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "IdenticalAndBasicDiff",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte{}, WantExit: 0}).Verify(act); !res.Passed {
						res.Message = "identical files: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					dRes, err := act.Invoke([]string{"diff", "a.txt", "b.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantBasicDiff), WantExit: 1}).Verify(dRes); !res.Passed {
						res.Message = "basic unified diff: " + res.Message
						return res
					}
					// Custom labels --label-a / --label-b
					lblRes, err := act.Invoke([]string{"diff", "--label-a", "old/f", "--label-b", "new/f", "a.txt", "b.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantLbl := strings.Replace(strings.Replace(wantBasicDiff, "--- a.txt", "--- old/f", 1), "+++ b.txt", "+++ new/f", 1)
					if res := (oracle.ExactBytes{Expected: []byte(wantLbl), WantExit: 1}).Verify(lblRes); !res.Passed {
						res.Message = "custom labels diff: " + res.Message
						return res
					}
					// Forward patch & reverse patch
					if err := os.WriteFile(filepath.Join(act.WorkDir, "p.diff"), dRes.Stdout, 0o644); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					fwd, err := act.Invoke([]string{"patch", "--patch", "p.diff", "a.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: basicB, WantExit: 0}).Verify(fwd); !res.Passed {
						res.Message = "forward patch: " + res.Message
						return res
					}
					rev, err := act.Invoke([]string{"patch", "-R", "--patch", "p.diff", "b.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: basicA, WantExit: 0}).Verify(rev); !res.Passed {
						res.Message = "reverse patch: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "identical, basic diff, custom labels, forward & reverse patch verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "multihunk_input_coordinates",
			Category:    CategoryConformance,
			Description: "Apply an insertion followed by a zero-context replacement at a repeated line in original-file coordinates",
			Argv:        []string{"patch", "--patch", "-", "a.txt"},
			Stdin:       []byte("--- a.txt\n+++ b.txt\n@@ -0,0 +1 @@\n+new\n@@ -2 +3 @@\n-same\n+changed\n"),
			Fixtures:    []FixtureFile{{RelPath: "a.txt", Content: []byte("head\nsame\nsame\nend\n")}},
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte("new\nhead\nchanged\nsame\nend\n"), WantExit: 0},
		},
		{
			Name:        "context_merge_and_u0",
			Category:    CategoryConformance,
			Description: "-U 3 merges overlapping/touching context windows & splits distant edits; -U 0 emits minimal zero-context hunks; both round-trip via patch",
			Argv:        []string{"diff", "-U", "3", "a.txt", "b.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: ctxA},
				{RelPath: "b.txt", Content: ctxB},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "ContextMergeAndU0",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantCtxU3), WantExit: 1}).Verify(act); !res.Passed {
						res.Message = "-U 3 diff: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					u0, err := act.Invoke([]string{"diff", "-U", "0", "a.txt", "b.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantCtxU0), WantExit: 1}).Verify(u0); !res.Passed {
						res.Message = "-U 0 diff: " + res.Message
						return res
					}
					// Patch with -U 0 via stdin patch (`--patch -`)
					pRes, err := act.Invoke([]string{"patch", "--patch", "-", "a.txt"}, u0.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: ctxB, WantExit: 0}).Verify(pRes); !res.Passed {
						res.Message = "-U 0 patch: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "-U 3 merge & -U 0 diff/patch verified"}
				},
			},
		},
		{
			Name:        "no_trailing_newline",
			Category:    CategoryConformance,
			Description: "Exact '\\ No newline at end of file' handling (A only, B only, both) + forward & -R reverse patch round-trip",
			Argv:        []string{"diff", "a.txt", "b.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: noNLA},
				{RelPath: "b.txt", Content: yesNLB},
				{RelPath: "a2.txt", Content: bothNoNLA},
				{RelPath: "b2.txt", Content: bothNoNLB},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "NoTrailingNewline",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantNoNLDiff), WantExit: 1}).Verify(act); !res.Passed {
						res.Message = "A-no-NL diff: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Forward patch: A (no NL) -> B (has NL)
					fwd, err := act.Invoke([]string{"patch", "--patch", "-", "a.txt"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: yesNLB, WantExit: 0}).Verify(fwd); !res.Passed {
						res.Message = "A-no-NL forward patch: " + res.Message
						return res
					}
					// Reverse patch: B (has NL) -> A (no NL)
					rev, err := act.Invoke([]string{"patch", "-R", "--patch", "-", "b.txt"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: noNLA, WantExit: 0}).Verify(rev); !res.Passed {
						res.Message = "A-no-NL reverse patch: " + res.Message
						return res
					}
					// Both lack trailing NL
					d2, err := act.Invoke([]string{"diff", "a2.txt", "b2.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantBothNoNLDiff), WantExit: 1}).Verify(d2); !res.Passed {
						res.Message = "both-no-NL diff: " + res.Message
						return res
					}
					p2, err := act.Invoke([]string{"patch", "--patch", "-", "a2.txt"}, d2.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: bothNoNLB, WantExit: 0}).Verify(p2); !res.Passed {
						res.Message = "both-no-NL patch: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "all no-trailing-newline diff/patch/reverse cases verified"}
				},
			},
		},
		{
			Name:        "empty_and_offset_patch",
			Category:    CategoryConformance,
			Description: "Empty-to-nonempty (@@ -0,0 +1,3 @@), nonempty-to-empty (@@ -1,3 +0,0 @@), shifted-offset (+5 lines) patch, and --in-place success",
			Argv:        []string{"diff", "empty.txt", "three.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "empty.txt", Content: []byte{}},
				{RelPath: "three.txt", Content: []byte("one\ntwo\nthree\n")},
				{RelPath: "shifted.txt", Content: shiftedTarget},
				{RelPath: "shifted.patch", Content: shiftedPatch},
				{RelPath: "empty.patch", Content: []byte{}},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "EmptyAndOffsetPatch",
				Fn: func(act oracle.Actual) oracle.Result {
					wantAdd := "--- empty.txt\n+++ three.txt\n@@ -0,0 +1,3 @@\n+one\n+two\n+three\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantAdd), WantExit: 1}).Verify(act); !res.Passed {
						res.Message = "empty->three diff: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Reverse diff: three -> empty
					delDiff, err := act.Invoke([]string{"diff", "three.txt", "empty.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantDel := "--- three.txt\n+++ empty.txt\n@@ -1,3 +0,0 @@\n-one\n-two\n-three\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantDel), WantExit: 1}).Verify(delDiff); !res.Passed {
						res.Message = "three->empty diff: " + res.Message
						return res
					}
					// Patch empty -> three, then -R back to empty
					pAdd, err := act.Invoke([]string{"patch", "--patch", "-", "empty.txt"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("one\ntwo\nthree\n"), WantExit: 0}).Verify(pAdd); !res.Passed {
						res.Message = "patch empty->three: " + res.Message
						return res
					}
					pRev, err := act.Invoke([]string{"patch", "-R", "--patch", "-", "three.txt"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte{}, WantExit: 0}).Verify(pRev); !res.Passed {
						res.Message = "reverse patch three->empty: " + res.Message
						return res
					}
					// Empty patch leaves file unchanged
					pNoop, err := act.Invoke([]string{"patch", "--patch", "empty.patch", "three.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("one\ntwo\nthree\n"), WantExit: 0}).Verify(pNoop); !res.Passed {
						res.Message = "empty patch: " + res.Message
						return res
					}
					// Shifted offset (+5 lines) with --in-place
					pShift, err := act.Invoke([]string{"patch", "--patch", "shifted.patch", "--in-place", "shifted.txt"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte{}, WantExit: 0}).Verify(pShift); !res.Passed {
						res.Message = "shifted --in-place: " + res.Message
						return res
					}
					gotShifted, err := os.ReadFile(filepath.Join(act.WorkDir, "shifted.txt"))
					if err != nil || !bytes.Equal(gotShifted, wantShiftedOut) {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("shifted --in-place content mismatch (err=%v)", err)}
					}
					return oracle.Result{Passed: true, Message: "empty/delete/noop/shifted --in-place patches verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "atomic_conflict_rollback",
			Category:    CategoryAdversarial,
			Description: "2-hunk patch failing at hunk 2 under --in-place exits 1, emits 0B stdout, names hunk 2 on stderr, and leaves target.txt byte-unchanged",
			Argv:        []string{"patch", "--patch", "conflict.patch", "--in-place", "target.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "target.txt", Content: rollbackTarget},
				{RelPath: "conflict.patch", Content: conflictPatch},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"2"}, RequireEmptyStdout: true},
					oracle.CustomFunc{
						Label: "TargetUnchangedOnConflict",
						Fn: func(act oracle.Actual) oracle.Result {
							got, err := os.ReadFile(filepath.Join(act.WorkDir, "target.txt"))
							if err != nil {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("read target.txt: %v", err)}
							}
							if !bytes.Equal(got, rollbackTarget) {
								return oracle.Result{Passed: false, Message: "target.txt was mutated despite hunk 2 conflict (atomicity violated!)"}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
		},
		{
			Name:        "malformed_patch_same_file",
			Category:    CategoryAdversarial,
			Description: "Rejects malformed hunk headers, count mismatch, same-file --patch/--in-place without truncation, missing files, and CLI errors",
			Argv:        []string{"patch", "--patch", "same.txt", "--in-place", "same.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "same.txt", Content: []byte("DO-NOT-TRUNCATE-SAME-FILE\n")},
				{RelPath: "good.txt", Content: []byte("a\nb\n")},
				{RelPath: "bad_hdr.patch", Content: []byte("--- a\n+++ b\n@@ -bad +1 @@\n a\n")},
				{RelPath: "bad_cnt.patch", Content: []byte("--- a\n+++ b\n@@ -1,5 +1,5 @@\n a\n")},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "MalformedPatchSameFileAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2, RequireEmptyStdout: true}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "same-file --patch/--in-place: " + res.Message
						return res
					}
					gotSame, err := os.ReadFile(filepath.Join(act.WorkDir, "same.txt"))
					if err != nil || string(gotSame) != "DO-NOT-TRUNCATE-SAME-FILE\n" {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("same.txt modified/truncated: err=%v got=%q", err, string(gotSame))}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, pf := range []string{"bad_hdr.patch", "bad_cnt.patch", "nonexistent.patch"} {
						r, err := act.Invoke([]string{"patch", "--patch", pf, "good.txt"}, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("patch %s: %s", pf, res.Message)
							return res
						}
					}
					// diff missing file -> exit 2; invalid -U 101 -> exit 2; both --in-place and positional -> exit 2
					bad2 := [][]string{
						{"diff", "missing_a.txt", "good.txt"},
						{"diff", "-U", "101", "good.txt", "good.txt"},
						{"patch", "--patch", "bad_hdr.patch", "--in-place", "good.txt", "good.txt"},
						{"bogus"},
					}
					for _, argv := range bad2 {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 8 malformed/same-file/CLI rejection checks passed"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_20k_low_edits",
			Category:    CategoryStress,
			Description: "20,000-line low-edit (40 edits) Myers diff (minimal <= 80 edit lines) + bidirectional patch (== B) & patch -R (== A) exact SHA-256 (PeakRSS <= M_base + 32 MiB, < 15s)",
			Argv:        []string{"diff", "a.txt", "b.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: big20kA},
				{RelPath: "b.txt", Content: big20kB},
			},
			Timeout: 15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "Myers20kBidirectional",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 1 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("20k diff exited %d, want 1 (stderr=%q)", act.ExitCode, string(act.Stderr))}
					}
					if err := verifyUnifiedDiffStructure(act.Stdout, "a.txt", "b.txt", 80); err != nil {
						return oracle.Result{Passed: false, Message: "20k diff structure: " + err.Error()}
					}
					if sha256.Sum256(act.Stdout) != big20kDiffSHA {
						return oracle.Result{Passed: false, Message: "20k unified diff exact SHA-256 mismatch"}
					}
					if act.Invoke == nil || act.WorkDir == "" {
						return oracle.Result{Passed: false, Message: "missing sandbox Invoke"}
					}
					if err := os.WriteFile(filepath.Join(act.WorkDir, "out.patch"), act.Stdout, 0o644); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					fwd, err := act.Invoke([]string{"patch", "--patch", "out.patch", "a.txt"}, nil)
					if err != nil || fwd.ExitCode != 0 || sha256.Sum256(fwd.Stdout) != big20kBSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("20k forward patch mismatch (exit=%d err=%v)", fwd.ExitCode, err)}
					}
					rev, err := act.Invoke([]string{"patch", "-R", "--patch", "out.patch", "b.txt"}, nil)
					if err != nil || rev.ExitCode != 0 || sha256.Sum256(rev.Stdout) != big20kASHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("20k reverse patch mismatch (exit=%d err=%v)", rev.ExitCode, err)}
					}
					return oracle.Result{Passed: true, Message: "20k Myers diff + bidirectional forward/reverse patch exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:        "stress_scaling_diff",
			Category:    CategoryStress,
			Description: "Myers diff + patch scaling from N=2,000 to 10N=20,000 lines with 20 scattered edits (exact SHA-256, PeakRSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"diff", "a.txt", "b.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: scaleLargeA},
				{RelPath: "b.txt", Content: scaleLargeB},
			},
			Timeout: 30 * time.Second,
			Oracle:  verifyScalingDiffAndPatch(scaleLargeDiff, scaleLargeDiffSHA, scaleLargeBSHA),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv: []string{"diff", "a.txt", "b.txt"},
					SmallFixtures: []FixtureFile{
						{RelPath: "a.txt", Content: scaleSmallA},
						{RelPath: "b.txt", Content: scaleSmallB},
					},
					SmallOracle:  verifyScalingDiffAndPatch(scaleSmallDiff, scaleSmallDiffSHA, scaleSmallBSHA),
					SmallTimeout: 30 * time.Second,
					MaxRatio:     25.0,
				},
			},
		},
	}
}
