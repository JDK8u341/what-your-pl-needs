package globx

import (
	"strings"
	"testing"
)

func TestGlobWildcardsUnicodeAndClasses(t *testing.T) {
	cases := []struct {
		pat  string
		path string
		want bool
	}{
		{"*.go", "main.go", true},
		{"*.go", "a/main.go", false},
		{"?.txt", "🚀.txt", true},
		{"?.txt", "ab.txt", false},
		{"[a-z][!0-9].txt", "aZ.txt", true},
		{"[a-z][!0-9].txt", "a5.txt", false},
		{"[^a-c].txt", "d.txt", true},
		{"[^a-c].txt", "b.txt", false},
		{"[]a].txt", "].txt", true},
		{"[]a].txt", "a.txt", true},
		{"[!]]", "a", true},
		{"[!]]", "]", false},
		{`\[a\]\*`, `[a]*`, true},
		{"**/foo", "foo", true},
		{"**/foo", "a/foo", true},
		{"**/foo", "a/b/foo", true},
		{"foo/**", "foo", false},
		{"foo/**", "foo/a", true},
		{"foo/**", "foo/a/b", true},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"**", "a", true},
		{"**", "a/b/c", true},
		{"**", "", false},
		{"**/**", "a/b", true},
		{"a**b", "axxxb", true},
		{"a**b", "a/b", false},
		{"中文/*.go", "中文/测试.go", true},
	}
	for _, tc := range cases {
		g, err := CompileGlob(tc.pat)
		if err != nil {
			t.Fatalf("CompileGlob(%q) err=%v", tc.pat, err)
		}
		if got := g.Match(tc.path); got != tc.want {
			t.Errorf("Glob(%q).Match(%q) = %v, want %v", tc.pat, tc.path, got, tc.want)
		}
	}

	// Invalid patterns must fail cleanly.
	for _, bad := range []string{"[abc", "[z-a]", `foo\`, `[a-z\`, `[!`} {
		if _, err := CompileGlob(bad); err == nil {
			t.Errorf("expected CompileGlob(%q) to fail", bad)
		}
	}
}

func TestGlobPathologicalNonBacktracking(t *testing.T) {
	pat := strings.Repeat("*a", 20) + "*b"
	g, err := CompileGlob(pat)
	if err != nil {
		t.Fatal(err)
	}
	if g.Match(strings.Repeat("a", 200)) {
		t.Fatalf("expected false on non-matching pathological wildcard")
	}
	if !g.Match(strings.Repeat("a", 200) + "b") {
		t.Fatalf("expected true on matching control")
	}

	pat2 := strings.Repeat("**/a/", 15) + "**/b"
	g2, err := CompileGlob(pat2)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Match(strings.Repeat("a/", 30) + "c") {
		t.Fatalf("expected false on pathological **")
	}
	if !g2.Match(strings.Repeat("a/", 30) + "b") {
		t.Fatalf("expected true on control **")
	}
}

func TestGitignoreSemanticsAndParentInvariant(t *testing.T) {
	// Parent-directory ignored prevents re-inclusion
	s1, err := CompileGitignore([]string{
		"# comment",
		"*.log",
		"/root.txt",
		"doc/frotz",
		"build/",
		`\#keep`,
		`\!bang`,
		`trail\   `,
		"dir/",
		"!dir/keep.txt",
		"dir2/*",
		"!dir2/keep.txt",
	})
	if err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		path  string
		isDir bool
		want  bool
	}{
		{"a/b/app.log", false, true},
		{"root.txt", false, true},
		{"sub/root.txt", false, false},
		{"doc/frotz", false, true},
		{"sub/doc/frotz", false, false},
		{"build", false, false},
		{"build/", true, true},
		{"sub/build/", true, true},
		{"sub/build/a.o", false, true},
		{"#keep", false, true},
		{"!bang", false, true},
		{"trail ", false, true},
		{"trail", false, false},
		{"dir/keep.txt", false, true},   // parent dir/ ignored -> stays IGNORED!
		{"./dir2/keep.txt", false, false}, // dir2/* does not ignore dir2/ -> re-included KEPT!
		{"dir2/other.txt", false, true},
	}
	for _, tc := range checks {
		if got := s1.IsIgnored(tc.path, tc.isDir); got != tc.want {
			t.Errorf("IsIgnored(%q, dir=%v) = %v, want %v", tc.path, tc.isDir, got, tc.want)
		}
	}
}
