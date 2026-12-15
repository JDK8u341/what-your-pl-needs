package suites

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite31GlobMatch() ChallengeSuite {
	return ChallengeSuite{
		ID:              31,
		Slug:            "glob-match",
		Title:           "Linear-Time Glob & .gitignore Matcher",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01"},
		Reuses:          []int{2, 7, 12},
		Cases:           buildCases31GlobMatch,
	}
}

// Reference linear-time glob & .gitignore evaluator for deterministic runner-side oracle generation.
type refGlobTokKind int

const (
	refTokLit refGlobTokKind = iota
	refTokAny
	refTokStar
	refTokClass
)

type refRuneRange struct {
	lo, hi rune
}

type refGlobTok struct {
	kind   refGlobTokKind
	ch     rune
	neg    bool
	ranges []refRuneRange
}

type refGlobSeg struct {
	doubleStar bool
	tokens     []refGlobTok
}

type refGlob struct {
	segs []refGlobSeg
}

func refCompileGlob(pattern string) (*refGlob, error) {
	if pattern == "" {
		return &refGlob{}, nil
	}
	rawSegs := strings.Split(pattern, "/")
	segs := make([]refGlobSeg, 0, len(rawSegs))
	for _, rs := range rawSegs {
		if rs == "**" {
			if len(segs) > 0 && segs[len(segs)-1].doubleStar {
				continue // collapse consecutive **/**
			}
			segs = append(segs, refGlobSeg{doubleStar: true})
			continue
		}
		toks, err := refCompileSegment(rs)
		if err != nil {
			return nil, err
		}
		segs = append(segs, refGlobSeg{tokens: toks})
	}
	return &refGlob{segs: segs}, nil
}

func refCompileSegment(s string) ([]refGlobTok, error) {
	runes := []rune(s)
	var toks []refGlobTok
	i := 0
	for i < len(runes) {
		switch runes[i] {
		case '*':
			if len(toks) == 0 || toks[len(toks)-1].kind != refTokStar {
				toks = append(toks, refGlobTok{kind: refTokStar})
			}
			i++
		case '?':
			toks = append(toks, refGlobTok{kind: refTokAny})
			i++
		case '\\':
			if i+1 >= len(runes) {
				return nil, fmt.Errorf("trailing backslash in glob")
			}
			toks = append(toks, refGlobTok{kind: refTokLit, ch: runes[i+1]})
			i += 2
		case '[':
			i++
			neg := false
			if i < len(runes) && (runes[i] == '!' || runes[i] == '^') {
				neg = true
				i++
			}
			var ranges []refRuneRange
			first := true
			closed := false
			for i < len(runes) {
				if runes[i] == ']' && !first {
					closed = true
					i++
					break
				}
				first = false
				var lo rune
				if runes[i] == '\\' {
					if i+1 >= len(runes) {
						return nil, fmt.Errorf("trailing escape in char class")
					}
					lo = runes[i+1]
					i += 2
				} else {
					lo = runes[i]
					i++
				}
				if i+1 < len(runes) && runes[i] == '-' && runes[i+1] != ']' {
					i++ // skip '-'
					var hi rune
					if runes[i] == '\\' {
						if i+1 >= len(runes) {
							return nil, fmt.Errorf("trailing escape in range")
						}
						hi = runes[i+1]
						i += 2
					} else {
						hi = runes[i]
						i++
					}
					if hi < lo {
						return nil, fmt.Errorf("reversed char class range")
					}
					ranges = append(ranges, refRuneRange{lo: lo, hi: hi})
				} else {
					ranges = append(ranges, refRuneRange{lo: lo, hi: lo})
				}
			}
			if !closed {
				return nil, fmt.Errorf("unclosed char class")
			}
			toks = append(toks, refGlobTok{kind: refTokClass, neg: neg, ranges: ranges})
		default:
			toks = append(toks, refGlobTok{kind: refTokLit, ch: runes[i]})
			i++
		}
	}
	return toks, nil
}

func refMatchOneRune(tok refGlobTok, r rune) bool {
	switch tok.kind {
	case refTokLit:
		return r == tok.ch
	case refTokAny:
		return true
	case refTokClass:
		hit := false
		for _, rg := range tok.ranges {
			if r >= rg.lo && r <= rg.hi {
				hit = true
				break
			}
		}
		if tok.neg {
			return !hit
		}
		return hit
	default:
		return false
	}
}

func refMatchSegment(toks []refGlobTok, seg string) bool {
	runes := []rune(seg)
	pi, si := 0, 0
	starP, starS := -1, -1
	for si < len(runes) {
		if pi < len(toks) && toks[pi].kind == refTokStar {
			starP = pi
			starS = si
			pi++
		} else if pi < len(toks) && refMatchOneRune(toks[pi], runes[si]) {
			pi++
			si++
		} else if starP >= 0 {
			starS++
			si = starS
			pi = starP + 1
		} else {
			return false
		}
	}
	for pi < len(toks) && toks[pi].kind == refTokStar {
		pi++
	}
	return pi == len(toks)
}

func (g *refGlob) Match(path string) bool {
	if path == "" {
		return false
	}
	pathSegs := strings.Split(path, "/")
	m := len(g.segs)
	n := len(pathSegs)
	// Special case: trailing "**" (like "foo/**") matches 1+ nested entries under "foo", NOT bare "foo".
	// Check if pattern ends with a standalone DoubleStar preceded by non-DoubleStar:
	if m >= 2 && g.segs[m-1].doubleStar && !g.segs[m-2].doubleStar {
		// Match prefix pat[0..m-2] against pathSegs[0..k] for any k < n (at least 1 trailing segment).
		prefix := &refGlob{segs: g.segs[:m-1]}
		for k := 1; k < n; k++ {
			if prefix.matchSegSlice(pathSegs[:k]) {
				return true
			}
		}
		return false
	}
	return g.matchSegSlice(pathSegs)
}

func (g *refGlob) matchSegSlice(pathSegs []string) bool {
	m := len(g.segs)
	n := len(pathSegs)
	dp := make([]bool, n+1)
	dp[0] = true
	for i := 0; i < m; i++ {
		next := make([]bool, n+1)
		if g.segs[i].doubleStar {
			seen := false
			for j := 0; j <= n; j++ {
				if dp[j] {
					seen = true
				}
				next[j] = seen
			}
		} else {
			for j := 0; j < n; j++ {
				if dp[j] && refMatchSegment(g.segs[i].tokens, pathSegs[j]) {
					next[j+1] = true
				}
			}
		}
		dp = next
	}
	return dp[n]
}

type refIgnoreRule struct {
	negated  bool
	dirOnly  bool
	anchored bool
	glob     *refGlob
}

func refCompileGitignore(rulesText string) ([]refIgnoreRule, error) {
	var rules []refIgnoreRule
	for _, raw := range strings.Split(strings.ReplaceAll(rulesText, "\r\n", "\n"), "\n") {
		if raw == "" {
			continue
		}
		// Strip unescaped trailing ASCII spaces.
		line := refStripTrailingUnescapedSpaces(raw)
		if line == "" {
			continue
		}
		// Comment line (unescaped #)
		if strings.HasPrefix(line, "#") {
			continue
		}
		negated := false
		if strings.HasPrefix(line, "!") {
			negated = true
			line = line[1:]
		}
		if line == "" {
			continue
		}
		dirOnly := false
		if strings.HasSuffix(line, "/") {
			dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		if strings.HasPrefix(line, "/") {
			line = line[1:]
		}
		pat := line
		if !anchored {
			pat = "**/" + line
		}
		g, err := refCompileGlob(pat)
		if err != nil {
			return nil, err
		}
		rules = append(rules, refIgnoreRule{
			negated:  negated,
			dirOnly:  dirOnly,
			anchored: anchored,
			glob:     g,
		})
	}
	return rules, nil
}

func refStripTrailingUnescapedSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' {
		// Count preceding backslashes.
		bs := 0
		for j := end - 2; j >= 0 && s[j] == '\\'; j-- {
			bs++
		}
		if bs%2 == 1 {
			break // space is escaped
		}
		end--
	}
	return s[:end]
}

func refEvalGitignorePath(rules []refIgnoreRule, rawPath string) bool {
	p := strings.TrimPrefix(rawPath, "./")
	isDir := strings.HasSuffix(p, "/")
	clean := strings.TrimSuffix(p, "/")
	if clean == "" {
		return false
	}
	parts := strings.Split(clean, "/")
	// Check ancestor directories first (Parent-Directory-Ignored invariant).
	for depth := 1; depth < len(parts); depth++ {
		anc := strings.Join(parts[:depth], "/")
		if refMatchRulesSingle(rules, anc, true) {
			return true
		}
	}
	return refMatchRulesSingle(rules, clean, isDir)
}

func refMatchRulesSingle(rules []refIgnoreRule, path string, isDir bool) bool {
	ignored := false
	for _, r := range rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.glob.Match(path) {
			ignored = !r.negated
		}
	}
	return ignored
}

func buildStressGitignoreRules() string {
	var b strings.Builder
	b.WriteString("# Auto-generated 50-rule stress gitignore\n")
	b.WriteString("*.log\n*.tmp\n*.bak\n*.swp\n*.o\n*.obj\n*.a\n*.so\n*.dll\n*.exe\n")
	b.WriteString("build/\ndist/\nout/\ntarget/\ncache/\n")
	b.WriteString("/root_secret.key\n/local_*.cfg\n")
	b.WriteString("docs/generated/**\nassets/raw/**\nvendor/**/test_*.bin\n")
	b.WriteString("!important.log\n!keep_*.tmp\n!src/critical.o\n")
	b.WriteString("logs/*\n!logs/README.md\n")
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&b, "mod_%02d/gen_[0-9]*.dat\n", i)
	}
	return b.String()
}

func writeStressGitignoreCandidates(w io.Writer, n int) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	patterns := []string{
		"src/pkg_%02d/file_%05d.go",
		"src/pkg_%02d/debug_%05d.log",
		"src/pkg_%02d/important.log",
		"build/obj_%05d.o",
		"logs/app_%05d.txt",
		"logs/README.md",
		"mod_%02d/gen_%d.dat",
		"mod_%02d/src_%d.txt",
		"docs/generated/sub_%02d/page_%05d.html",
		"vendor/a/b/test_%05d.bin",
	}
	for i := 0; i < n; i++ {
		switch i % len(patterns) {
		case 0:
			_, _ = fmt.Fprintf(bw, "src/pkg_%02d/file_%05d.go\n", i%25, i)
		case 1:
			_, _ = fmt.Fprintf(bw, "src/pkg_%02d/debug_%05d.log\n", i%25, i)
		case 2:
			_, _ = fmt.Fprintf(bw, "src/pkg_%02d/important.log\n", i%25)
		case 3:
			_, _ = fmt.Fprintf(bw, "build/obj_%05d.o\n", i)
		case 4:
			_, _ = fmt.Fprintf(bw, "logs/app_%05d.txt\n", i)
		case 5:
			_, _ = bw.WriteString("logs/README.md\n")
		case 6:
			_, _ = fmt.Fprintf(bw, "mod_%02d/gen_%d.dat\n", i%25, i)
		case 7:
			_, _ = fmt.Fprintf(bw, "mod_%02d/src_%d.txt\n", i%25, i)
		case 8:
			_, _ = fmt.Fprintf(bw, "docs/generated/sub_%02d/page_%05d.html\n", i%10, i)
		case 9:
			_, _ = fmt.Fprintf(bw, "vendor/a/b/test_%05d.bin\n", i)
		}
	}
	return bw.Flush()
}

func verifyGitignoreStream(rules []refIgnoreRule, n int) func(r io.Reader) error {
	// Precompute exact expected byte length and SHA-256 digest deterministically.
	var candBuf bytes.Buffer
	_ = writeStressGitignoreCandidates(&candBuf, n)
	expHash := sha256.New()
	var expLen int64
	sc := bufio.NewScanner(&candBuf)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		status := "KEPT"
		if refEvalGitignorePath(rules, line) {
			status = "IGNORED"
		}
		rec := status + "\t" + line + "\n"
		expLen += int64(len(rec))
		_, _ = expHash.Write([]byte(rec))
	}
	var wantSHA [32]byte
	copy(wantSHA[:], expHash.Sum(nil))

	return func(r io.Reader) error {
		gotHash := sha256.New()
		gotLen, err := io.Copy(gotHash, r)
		if err != nil {
			return err
		}
		if gotLen != expLen {
			return fmt.Errorf("gitignore output byte length = %d, want %d", gotLen, expLen)
		}
		var gotSHA [32]byte
		copy(gotSHA[:], gotHash.Sum(nil))
		if gotSHA != wantSHA {
			return fmt.Errorf("gitignore output SHA-256 mismatch: got %x, want %x", gotSHA, wantSHA)
		}
		return nil
	}
}

func buildCases31GlobMatch() []TestCase {
	// Ensure utf8 package reference is used (explicit check on 4-byte emoji scalar in test fixture).
	_ = utf8.RuneCountInString("🚀")

	anchorRules := strings.Join([]string{
		"# comment line",
		"",
		"*.log",
		"/root.txt",
		"doc/frotz",
		"build/",
		`\#keep`,
		`\!bang`,
		`trail\ `,
		`strip_spaces   `,
	}, "\n") + "\n"

	anchorCands := strings.Join([]string{
		"app.log",
		"sub/app.log",
		"root.txt",
		"sub/root.txt",
		"doc/frotz",
		"a/doc/frotz",
		"build",
		"build/",
		"./build/app.o",
		"#keep",
		"!bang",
		"trail ",
		"trail",
		"strip_spaces",
		"strip_spaces   ",
	}, "\n") + "\n"

	anchorWant := strings.Join([]string{
		"IGNORED\tapp.log",
		"IGNORED\tsub/app.log",
		"IGNORED\troot.txt",
		"KEPT\tsub/root.txt",
		"IGNORED\tdoc/frotz",
		"KEPT\ta/doc/frotz",
		"KEPT\tbuild",
		"IGNORED\tbuild/",
		"IGNORED\t./build/app.o",
		"IGNORED\t#keep",
		"IGNORED\t!bang",
		"IGNORED\ttrail ",
		"KEPT\ttrail",
		"IGNORED\tstrip_spaces",
		"KEPT\tstrip_spaces   ",
	}, "\n") + "\n"

	parentRules := strings.Join([]string{
		"dir/",
		"!dir/keep.txt",
		"open/*",
		"!open/keep.txt",
		"*.bin",
		"!special/*.bin",
		"special/secret.bin",
	}, "\n") + "\n"

	parentCands := strings.Join([]string{
		"dir/",
		"dir/keep.txt",
		"dir/sub/keep.txt",
		"open/",
		"open/drop.txt",
		"open/keep.txt",
		"a.bin",
		"special/ok.bin",
		"special/secret.bin",
	}, "\n") + "\n"

	parentWant := strings.Join([]string{
		"IGNORED\tdir/",
		"IGNORED\tdir/keep.txt",
		"IGNORED\tdir/sub/keep.txt",
		"KEPT\topen/",
		"IGNORED\topen/drop.txt",
		"KEPT\topen/keep.txt",
		"IGNORED\ta.bin",
		"KEPT\tspecial/ok.bin",
		"IGNORED\tspecial/secret.bin",
	}, "\n") + "\n"

	// Gate 2 pathological wildcard inputs
	patMultiStar := strings.Repeat("*a", 12) + "*b"
	var starInput bytes.Buffer
	for i := 0; i < 10; i++ {
		starInput.WriteString(strings.Repeat("a", 80) + "\n")
	}
	starControl := strings.Repeat("a", 80) + "b"
	starInput.WriteString(starControl + "\n")

	patMultiDStar := strings.Repeat("**/a/", 8) + "**/b"
	var dstarInput bytes.Buffer
	for i := 0; i < 10; i++ {
		dstarInput.WriteString(strings.Repeat("a/", 30) + "c\n")
	}
	dstarControl := strings.Repeat("a/", 30) + "b"
	dstarInput.WriteString(dstarControl + "\n")

	stressRulesText := buildStressGitignoreRules()
	stressRules, err := refCompileGitignore(stressRulesText)
	if err != nil {
		panic("compile stress gitignore: " + err.Error())
	}

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "basic_wildcards",
			Category:    CategorySmoke,
			Description: "Tests *, ? (incl. 4-byte emoji), [a-z], [!0-9], \\*, ** (**/a, a/**, a/**/b, standalone **, embedded a**b)",
			Argv:        []string{"match", "--pattern", "a/**/b"},
			Stdin:       []byte("a/b\na/x/b\na/x/y/b\na/x/c\nb\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BasicWildcards",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("a/b\na/x/b\na/x/y/b\n")}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					subChecks := []struct {
						label string
						pat   string
						in    string
						want  string
					}{
						{"leading_dstar", "**/foo", "foo\na/foo\na/b/foo\nfoobar\n", "foo\na/foo\na/b/foo\n"},
						{"trailing_dstar", "foo/**", "foo\nfoo/a\nfoo/a/b\nbar/foo/a\n", "foo/a\nfoo/a/b\n"},
						{"standalone_dstar", "**", "a\na/b/c\n", "a\na/b/c\n"},
						{"embedded_dstar", "a**b", "ab\naxxxb\na/b\n", "ab\naxxxb\n"},
						{"qmark_emoji", "f?o", "fao\nf🚀o\nf/o\nfo\nf12o\n", "fao\nf🚀o\n"},
						{"ranges_and_neg", "[a-z][!0-9]", "ax\na5\nZx\n", "ax\n"},
						{"escaped_star", `a\*b`, "a*b\naxb\n", "a*b\n"},
					}
					for _, c := range subChecks {
						r, err := act.Invoke([]string{"match", "--pattern", c.pat}, []byte(c.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(c.want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 8 glob wildcard specs verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "gitignore_anchoring_and_dir",
			Category:    CategoryConformance,
			Description: "Unanchored *.log, anchored /root.txt, internal doc/frotz, dir-only build/, ./ prefix, escaped \\# / \\! / \\ ",
			Argv:        []string{"gitignore", "--rules", ".gitignore"},
			Fixtures:    []FixtureFile{{RelPath: ".gitignore", Content: []byte(anchorRules)}},
			Stdin:       []byte(anchorCands),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(anchorWant)},
		},
		{
			Name:        "gitignore_parent_ignored_rule",
			Category:    CategoryConformance,
			Description: "Parent-directory-ignored invariant (dir/ + !dir/keep.txt -> IGNORED vs open/* + !open/keep.txt -> KEPT) + multi-level overrides",
			Argv:        []string{"gitignore", "--rules", ".gitignore"},
			Fixtures:    []FixtureFile{{RelPath: ".gitignore", Content: []byte(parentRules)}},
			Stdin:       []byte(parentCands),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(parentWant)},
		},
		{
			Name:        "unicode_and_charclasses",
			Category:    CategoryConformance,
			Description: "UTF-8 paths (中文/测试.go), literal ']' in []a], negated [^a-c], and escaped \\[",
			Argv:        []string{"match", "--pattern", "中文/测?.go"},
			Stdin:       []byte("中文/测试.go\n中文/测A.go\n中文/测试2.go\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "UnicodeAndCharClasses",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("中文/测试.go\n中文/测A.go\n")}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						pat, in, want string
					}{
						{"[]a]", "]\na\nb\n", "]\na\n"},
						{"[^a-c]", "a\nc\nd\n中\n", "d\n中\n"},
						{`\[x\]`, "[x]\nx\n", "[x]\n"},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"match", "--pattern", c.pat}, []byte(c.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(c.want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("pat=%q: %s", c.pat, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "unicode & charclass edge cases verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "bad_patterns_and_cli",
			Category:    CategoryAdversarial,
			Description: "Rejects unclosed [, reversed [z-a], trailing \\, missing flags (exit 2) and missing files (exit 1)",
			Argv:        []string{"match", "--pattern", "[abc"},
			Stdin:       []byte("a\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BadPatternsAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					if res := reject2.Verify(act); !res.Passed {
						res.Message = "unclosed [: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad2 := [][]string{
						{"match", "--pattern", "[z-a]"},
						{"match", "--pattern", `abc\`},
						{"match"},
						{"gitignore"},
						{"bogus"},
					}
					for _, argv := range bad2 {
						r, err := act.Invoke(argv, []byte("a\n"))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					rMiss, err := act.Invoke([]string{"gitignore", "--rules", "does_not_exist.gitignore"}, []byte("a\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := reject1.Verify(rMiss); !res.Passed {
						res.Message = "missing rules file: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "all 7 invalid pattern/CLI/file error checks passed"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_pathological_wildcards",
			Category:    CategoryStress,
			Description: "Kills exponential backtracking on multi-* (*a*a...*b vs 80 a's) and multi-** (**/a/.../b vs 30 a/ segments)",
			Argv:        []string{"match", "--pattern", patMultiStar},
			Stdin:       starInput.Bytes(),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "PathologicalWildcards",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(starControl + "\n")}).Verify(act); !res.Passed {
						res.Message = "multi-star killer: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r, err := act.Invoke([]string{"match", "--pattern", patMultiDStar}, dstarInput.Bytes())
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(dstarControl + "\n")}).Verify(r); !res.Passed {
						res.Message = "multi-dstar killer: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "linear-time wildcard killers verified"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 << 20,
			},
		},
		{
			Name:           "stress_scaling_gitignore",
			Category:       CategoryStress,
			Description:    "50 .gitignore rules evaluated against N=2,000 vs 10N=20,000 paths (exact SHA-256, RSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:           []string{"gitignore", "--rules", "stress.gitignore"},
			Fixtures:       []FixtureFile{{RelPath: "stress.gitignore", Content: []byte(stressRulesText)}},
			StdinGen:       func(w io.Writer) error { return writeStressGitignoreCandidates(w, 20_000) },
			StdoutConsumer: verifyGitignoreStream(stressRules, 20_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"gitignore", "--rules", "stress.gitignore"},
					SmallFixtures:       []FixtureFile{{RelPath: "stress.gitignore", Content: []byte(stressRulesText)}},
					SmallStdinGen:       func(w io.Writer) error { return writeStressGitignoreCandidates(w, 2_000) },
					SmallStdoutConsumer: verifyGitignoreStream(stressRules, 2_000),
					SmallTimeout:        15 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
