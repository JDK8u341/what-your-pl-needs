package regexx

import (
	"strings"
	"testing"
)

func TestPikeVMGreedyLazyCapturesAndUTF8(t *testing.T) {
	// Greedy vs lazy
	reG, err := Compile("a+", false)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := reG.FindFirst([]byte("baaaac"))
	if !ok || m.Start != 1 || m.End != 5 {
		t.Fatalf("greedy a+: ok=%v m=%+v", ok, m)
	}

	reL, err := Compile("a+?", false)
	if err != nil {
		t.Fatal(err)
	}
	m, ok = reL.FindFirst([]byte("baaaac"))
	if !ok || m.Start != 1 || m.End != 2 {
		t.Fatalf("lazy a+?: ok=%v m=%+v", ok, m)
	}

	// Nested capturing + non-capturing + optional unmatched group
	reCap, err := Compile("(a(b)?|c)(?:d)", false)
	if err != nil {
		t.Fatal(err)
	}
	m, ok = reCap.FindFirst([]byte("xxad"))
	if !ok || m.Start != 2 || m.End != 4 || m.Groups[1] != [2]int{2, 3} || m.Groups[2] != [2]int{-1, -1} {
		t.Fatalf("nested capture unmatched opt: ok=%v m=%+v", ok, m)
	}
	m, ok = reCap.FindFirst([]byte("xxabd"))
	if !ok || m.Groups[1] != [2]int{2, 4} || m.Groups[2] != [2]int{3, 4} {
		t.Fatalf("nested capture matched opt: ok=%v m=%+v", ok, m)
	}

	// UTF-8 byte offsets
	reU, err := Compile(`(\d+)`, false)
	if err != nil {
		t.Fatal(err)
	}
	m, ok = reU.FindFirst([]byte("中文123"))
	if !ok || m.Start != 6 || m.End != 9 {
		t.Fatalf("utf8 offsets: ok=%v m=%+v", ok, m)
	}

	// Anchors & classes & dot not matching \n
	reDot, _ := Compile(`^a.b$`, false)
	if reDot.Match([]byte("a\nb")) || !reDot.Match([]byte("a🚀b")) {
		t.Fatalf("dot newline / scalar check failed")
	}

	// Case-insensitive literal and class
	reCI, _ := Compile(`^[a-c]+$`, true)
	if !reCI.Match([]byte("AbC")) || reCI.Match([]byte("AbD")) {
		t.Fatalf("case-insensitive class failed")
	}
}

func TestEmptyMatchSemanticsAndReplace(t *testing.T) {
	for _, pat := range []string{"a*", "(a*)*"} {
		re, err := Compile(pat, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(re.ReplaceAll([]byte("aba"), "X")); got != "XbX" {
			t.Fatalf("ReplaceAll(%q, aba, X) = %q, want XbX", pat, got)
		}
		if got := string(re.ReplaceAll([]byte("bb"), "X")); got != "XbXbX" {
			t.Fatalf("ReplaceAll(%q, bb, X) = %q, want XbXbX", pat, got)
		}
	}

	reKV, err := Compile(`(\w+)=(\d+)(opt)?`, false)
	if err != nil {
		t.Fatal(err)
	}
	got := string(reKV.ReplaceAll([]byte("k=42"), "${2}:$1($3)($$)"))
	if got != "42:k()($)" {
		t.Fatalf("replace template = %q, want 42:k()($)", got)
	}
}

func TestRussCoxReDoSAndDiagnostics(t *testing.T) {
	// a?^30 a^30 vs a^30
	pat := strings.Repeat("a?", 30) + strings.Repeat("a", 30)
	re, err := Compile(pat, false)
	if err != nil {
		t.Fatal(err)
	}
	if !re.Match([]byte(strings.Repeat("a", 30))) {
		t.Fatalf("expected Russ Cox a?^30 a^30 to match a^30")
	}
	if m, ok := re.FindFirst([]byte(strings.Repeat("a", 30))); !ok || m.Start != 0 || m.End != 30 {
		t.Fatalf("FindFirst Russ Cox failed: ok=%v m=%+v", ok, m)
	}

	// (a|aa)+b and (a+)+b vs a^40
	for _, redos := range []string{"(a|aa)+b", "(a+)+b"} {
		re2, err := Compile(redos, false)
		if err != nil {
			t.Fatal(err)
		}
		if re2.Match([]byte(strings.Repeat("a", 40))) {
			t.Fatalf("expected %q not to match a^40", redos)
		}
	}

	// Invalid patterns must produce SyntaxError with #19 diagx rendering
	for _, bad := range []string{"[z-a]", "(*abc)", "(unclosed", "a{5,2}", "a{9999}", `abc\`} {
		_, err := Compile(bad, false)
		se, ok := err.(*SyntaxError)
		if !ok {
			t.Fatalf("expected *SyntaxError for %q, got %v", bad, err)
		}
		rendered := se.RenderDiag()
		if !strings.Contains(rendered, "error[RE001]") || !strings.Contains(rendered, "^") {
			t.Fatalf("expected #19 diagx output for %q, got:\n%s", bad, rendered)
		}
	}
}
