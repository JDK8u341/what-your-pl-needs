package diffx

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestDiffPatchRoundTripAndNoNewline(t *testing.T) {
	pairs := []struct {
		name string
		a    string
		b    string
		ctx  int
	}{
		{"identical", "a\nb\nc\n", "a\nb\nc\n", 3},
		{"basic_edit", "a\nb\nc\nd\n", "a\nB\nc\nd\ne\n", 3},
		{"u0_multi", "1\n2\n3\n4\n5\n6\n7\n8\n", "1\nX\n3\n4\n5\n6\nY\n8\n", 0},
		// With zero-context hunks, the second "same" is also a valid match.
		// Searching the original using *output* coordinates edits the wrong line.
		{"repeat_after_insertion", "head\nsame\nsame\nend\n", "new\nhead\nchanged\nsame\nend\n", 0},
		{"large_first_hunk", "head\na\ntail\n", strings.Repeat("new\n", 60) + "head\nb\ntail\n", 0},
		{"empty_to_nonempty", "", "a\nb\nc\n", 3},
		{"nonempty_to_empty", "a\nb\nc\n", "", 3},
		{"no_nl_a_only", "a\nb", "a\nb\n", 3},
		{"no_nl_b_only", "a\nb\n", "a\nb", 3},
		{"no_nl_both_diff", "a\nb", "a\nc", 3},
		{"no_nl_append", "a\nb", "a\nb\nc", 3},
		{"no_nl_delete_tail", "a\nb", "a\n", 3},
		{"crlf_preserved", "a\r\nb\r\n", "a\r\nB\r\n", 3},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			u, hasDiff := FormatUnified("a", "b", SplitLines([]byte(tc.a)), SplitLines([]byte(tc.b)), tc.ctx)
			if tc.a == tc.b {
				if hasDiff || u != "" {
					t.Fatalf("expected identical, got diff=%v %q", hasDiff, u)
				}
				return
			}
			if !hasDiff {
				t.Fatalf("expected diff")
			}
			p, err := ParseUnifiedPatch([]byte(u))
			if err != nil {
				t.Fatalf("ParseUnifiedPatch failed: %v\ndiff:\n%s", err, u)
			}
			fwd, err := ApplyPatch([]byte(tc.a), p, false)
			if err != nil || string(fwd) != tc.b {
				t.Fatalf("forward patch mismatch: err=%v got=%q want=%q\ndiff:\n%s", err, string(fwd), tc.b, u)
			}
			rev, err := ApplyPatch([]byte(tc.b), p, true)
			if err != nil || string(rev) != tc.a {
				t.Fatalf("reverse patch mismatch: err=%v got=%q want=%q\ndiff:\n%s", err, string(rev), tc.a, u)
			}
		})
	}
}

func TestMyers20KLowEditsAndShiftedOffset(t *testing.T) {
	var sbA, sbB strings.Builder
	for i := 0; i < 20000; i++ {
		line := fmt.Sprintf("line-%05d-payload-data\n", i)
		sbA.WriteString(line)
		if i%500 == 123 {
			sbB.WriteString(fmt.Sprintf("MODIFIED-%05d-payload-data\n", i))
		} else {
			sbB.WriteString(line)
		}
	}
	rawA := []byte(sbA.String())
	rawB := []byte(sbB.String())

	u, hasDiff := FormatUnified("a", "b", SplitLines(rawA), SplitLines(rawB), 3)
	if !hasDiff {
		t.Fatal("expected diff on 20k files")
	}
	p, err := ParseUnifiedPatch([]byte(u))
	if err != nil {
		t.Fatal(err)
	}
	fwd, err := ApplyPatch(rawA, p, false)
	if err != nil || !bytes.Equal(fwd, rawB) {
		t.Fatalf("20k forward patch failed: err=%v", err)
	}
	rev, err := ApplyPatch(rawB, p, true)
	if err != nil || !bytes.Equal(rev, rawA) {
		t.Fatalf("20k reverse patch failed: err=%v", err)
	}

	// Shifted offset (+5 lines)
	orig := "1\n2\n3\n4\n5\n6\n7\n"
	mod := "1\n2\n3\nFOUR\n5\n6\n7\n"
	uShift, _ := FormatUnified("a", "b", SplitLines([]byte(orig)), SplitLines([]byte(mod)), 2)
	pShift, err := ParseUnifiedPatch([]byte(uShift))
	if err != nil {
		t.Fatal(err)
	}
	shiftedTarget := "p1\np2\np3\np4\np5\n" + orig
	gotShifted, err := ApplyPatch([]byte(shiftedTarget), pShift, false)
	if err != nil || string(gotShifted) != "p1\np2\np3\np4\np5\n"+mod {
		t.Fatalf("shifted patch failed: err=%v got=%q", err, string(gotShifted))
	}

	// Conflict must fail atomically
	if _, err := ApplyPatch([]byte("totally\ndifferent\nfile\n"), pShift, false); err == nil {
		t.Fatalf("expected conflict failure")
	}
}
