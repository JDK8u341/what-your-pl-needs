package suites

import (
	"bufio"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite33CommonMark() ChallengeSuite {
	return ChallengeSuite{
		ID:              33,
		Slug:            "commonmark",
		Title:           "Two-Phase CommonMark 0.31.2 Core Markdown Compiler",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03"},
		Reuses:          []int{2, 5, 7, 11, 12},
		Cases:           buildCases33CommonMark,
	}
}

func writeStressMarkdownSections(w io.Writer, n int) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	for i := 0; i < n; i++ {
		_, _ = fmt.Fprintf(bw, "## Section %d\n\nParagraph with *emph %d*, **strong**, and `code_%d` plus [link](https://example.com/%d).\n\n- item A%d\n- item B%d\n\n", i, i, i, i, i, i)
	}
	return bw.Flush()
}

func verifyStressMarkdownHTML(n int) func(r io.Reader) error {
	expHash := sha256.New()
	var expLen int64
	for i := 0; i < n; i++ {
		chunk := fmt.Sprintf(
			"<h2>Section %d</h2>\n<p>Paragraph with <em>emph %d</em>, <strong>strong</strong>, and <code>code_%d</code> plus <a href=\"https://example.com/%d\">link</a>.</p>\n<ul>\n<li>item A%d</li>\n<li>item B%d</li>\n</ul>\n",
			i, i, i, i, i, i,
		)
		expLen += int64(len(chunk))
		_, _ = expHash.Write([]byte(chunk))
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
			return fmt.Errorf("HTML output byte length = %d, want %d", gotLen, expLen)
		}
		var gotSHA [32]byte
		copy(gotSHA[:], gotHash.Sum(nil))
		if gotSHA != wantSHA {
			return fmt.Errorf("HTML output SHA-256 mismatch: got %x, want %x", gotSHA, wantSHA)
		}
		return nil
	}
}

func buildCases33CommonMark() []TestCase {
	// Smoke: headings, setext, thematic break, hard breaks + ast check
	smokeMD := strings.Join([]string{
		"# H1",
		"## H2 ##",
		"###### H6",
		"",
		"Setext One",
		"===",
		"",
		"Setext Two",
		"---",
		"",
		"---",
		"",
		"line1  ",
		`line2\`,
		"line3",
	}, "\n") + "\n"
	smokeHTML := strings.Join([]string{
		"<h1>H1</h1>",
		"<h2>H2</h2>",
		"<h6>H6</h6>",
		"<h1>Setext One</h1>",
		"<h2>Setext Two</h2>",
		"<hr />",
		"<p>line1<br />",
		"line2<br />",
		"line3</p>",
	}, "\n") + "\n"

	astMD := "# Hi\n\nA *b* [L](https://ex.com)\n\n- x\n\n```go\nfmt\n```\n"
	wantAST := `{
		"type": "document",
		"children": [
			{"type": "heading", "level": 1, "children": [{"type": "text", "literal": "Hi"}]},
			{"type": "paragraph", "children": [
				{"type": "text", "literal": "A "},
				{"type": "emph", "children": [{"type": "text", "literal": "b"}]},
				{"type": "text", "literal": " "},
				{"type": "link", "destination": "https://ex.com", "title": "", "children": [{"type": "text", "literal": "L"}]}
			]},
			{"type": "list", "ordered": false, "tight": true, "children": [
				{"type": "list_item", "children": [{"type": "paragraph", "children": [{"type": "text", "literal": "x"}]}]}
			]},
			{"type": "code_block", "info": "go", "literal": "fmt\n"}
		]
	}`

	// Conformance 1: Indented & fenced code blocks + code spans
	codeMD := strings.Join([]string{
		"    x < y & z",
		"",
		"```go extra",
		`fmt.Println("hi")`,
		"```",
		"",
		"~~~",
		"raw",
		"~~~",
		"",
		"Use `foo`, `` ` ``, `*not emph*`, and `a",
		"b`.",
	}, "\n") + "\n"
	codeHTML := strings.Join([]string{
		"<pre><code>x &lt; y &amp; z",
		"</code></pre>",
		`<pre><code class="language-go">fmt.Println(&quot;hi&quot;)`,
		"</code></pre>",
		"<pre><code>raw",
		"</code></pre>",
		"<p>Use <code>foo</code>, <code>`</code>, <code>*not emph*</code>, and <code>a b</code>.</p>",
	}, "\n") + "\n"

	// Conformance 2: Tight vs loose lists, ordered start="3", marker-change split, nested blockquotes w/ lazy cont
	listsQuotesMD := strings.Join([]string{
		"- a",
		"- b",
		"",
		"* c",
		"",
		"* d",
		"",
		"3. one",
		"4. two",
		"",
		"- m1",
		"+ m2",
		"",
		"> > hello",
		"lazy",
	}, "\n") + "\n"
	listsQuotesHTML := strings.Join([]string{
		"<ul>",
		"<li>a</li>",
		"<li>b</li>",
		"</ul>",
		"<ul>",
		"<li>",
		"<p>c</p>",
		"</li>",
		"<li>",
		"<p>d</p>",
		"</li>",
		"</ul>",
		`<ol start="3">`,
		"<li>one</li>",
		"<li>two</li>",
		"</ol>",
		"<ul>",
		"<li>m1</li>",
		"</ul>",
		"<ul>",
		"<li>m2</li>",
		"</ul>",
		"<blockquote>",
		"<blockquote>",
		"<p>hello",
		"lazy</p>",
		"</blockquote>",
		"</blockquote>",
	}, "\n") + "\n"

	// Conformance 3: CommonMark §6.2 Emphasis & Rule of 3 + Example 517 link precedence
	emphMD := strings.Join([]string{
		"foo*bar*baz",
		"",
		"foo_bar_baz",
		"",
		"***foo***",
		"",
		"**foo*bar***",
		"",
		"*foo [bar*](url)",
	}, "\n") + "\n"
	emphHTML := strings.Join([]string{
		"<p>foo<em>bar</em>baz</p>",
		"<p>foo_bar_baz</p>",
		"<p><em><strong>foo</strong></em></p>",
		"<p><strong>foo<em>bar</em></strong></p>",
		`<p>*foo <a href="url">bar*</a></p>`,
	}, "\n") + "\n"

	// Conformance 4: Links, references (first-def-wins, case-folded), images w/ nested emph alt, autolinks, URL %-encoding
	linksMD := strings.Join([]string{
		`[foo]: https://first.example "First"`,
		`[FOO]: https://second.example "Second"`,
		"",
		`[inline](https://example.com/a%20b "T") and [sp](<https://ex.com/a b>)`,
		"",
		`[click][Foo], [Foo][], [Foo]`,
		"",
		`![alt *em*](img.png "Pic")`,
		"",
		`<https://example.com/x?a=1&b=2> and <user@example.com>`,
	}, "\n") + "\n"
	linksHTML := strings.Join([]string{
		`<p><a href="https://example.com/a%20b" title="T">inline</a> and <a href="https://ex.com/a%20b">sp</a></p>`,
		`<p><a href="https://first.example" title="First">click</a>, <a href="https://first.example" title="First">Foo</a>, <a href="https://first.example" title="First">Foo</a></p>`,
		`<p><img src="img.png" alt="alt em" title="Pic" /></p>`,
		`<p><a href="https://example.com/x?a=1&amp;b=2">https://example.com/x?a=1&amp;b=2</a> and <a href="mailto:user@example.com">user@example.com</a></p>`,
	}, "\n") + "\n"

	// Conformance 5: Escapes, numeric char refs, pinned named entities, Safe-HTML XSS escaping
	escMD := strings.Join([]string{
		`\*not em\* &amp; &#65; &#x1F600; &#0; &copy; &mdash; &ndash; &hellip; &nbsp;`,
		"",
		`<script>alert("x")</script>`,
	}, "\n") + "\n"
	escHTML := strings.Join([]string{
		"<p>*not em* &amp; A \U0001F600 \uFFFD \u00A9 \u2014 \u2013 \u2026 \u00A0</p>",
		`<p>&lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt;</p>`,
	}, "\n") + "\n"

	// Gate 2 Pathological delimiter killers (exact expected HTML verified via SHA-256!)
	pathStarIn := []byte(strings.Repeat("*a ", 5000) + "\n")
	pathStarWant := []byte("<p>" + strings.TrimRight(strings.Repeat("*a ", 5000), " ") + "</p>\n")
	pathStarSHA := sha256.Sum256(pathStarWant)

	pathBrackIn := []byte(strings.Repeat("[", 5000) + "\n")
	pathBrackWant := []byte("<p>" + strings.Repeat("[", 5000) + "</p>\n")
	pathBrackSHA := sha256.Sum256(pathBrackWant)

	pathMixIn := []byte(strings.Repeat("*_a ", 2000) + "\n")
	pathMixWant := []byte("<p>" + strings.TrimRight(strings.Repeat("*_a ", 2000), " ") + "</p>\n")
	pathMixSHA := sha256.Sum256(pathMixWant)

	pathQuoteIn := []byte(strings.Repeat("> ", 200) + "deep\n")
	pathQuoteWant := []byte(strings.Repeat("<blockquote>\n", 200) + "<p>deep</p>\n" + strings.Repeat("</blockquote>\n", 200))
	pathQuoteSHA := sha256.Sum256(pathQuoteWant)

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "headings_paragraphs_breaks",
			Category:    CategorySmoke,
			Description: "ATX/Setext headings, thematic break, hard breaks, plus `ast` JSON verification",
			Argv:        []string{"render"},
			Stdin:       []byte(smokeMD),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "HeadingsAndAST",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(smokeHTML)}).Verify(act); !res.Passed {
						res.Message = "render: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					astAct, err := act.Invoke([]string{"ast"}, []byte(astMD))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.CanonicalJSON{ExpectedJSON: wantAST}).Verify(astAct)
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "code_blocks_and_spans",
			Category:    CategoryConformance,
			Description: "Indented code, backtick/tilde fenced code with language-go, and code spans stripping outer spaces",
			Argv:        []string{"render"},
			Stdin:       []byte(codeMD),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(codeHTML)},
		},
		{
			Name:        "lists_tight_loose_quotes",
			Category:    CategoryConformance,
			Description: "Tight vs loose ul, ol start=3, marker-change list split, and nested blockquotes with lazy continuation",
			Argv:        []string{"render"},
			Stdin:       []byte(listsQuotesMD),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(listsQuotesHTML)},
		},
		{
			Name:        "emphasis_rule_of_3",
			Category:    CategoryConformance,
			Description: "CommonMark §6.2 intraword _, Rule of 3 (**foo*bar***), ***foo***, and Example 517 link precedence (*foo [bar*](url))",
			Argv:        []string{"render"},
			Stdin:       []byte(emphMD),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(emphHTML)},
		},
		{
			Name:        "links_refs_images_auto",
			Category:    CategoryConformance,
			Description: "Inline, full/collapsed/shortcut ref links (first-def-wins, case-folded), images w/ emph alt, URI/email autolinks, URL %-encoding",
			Argv:        []string{"render"},
			Stdin:       []byte(linksMD),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(linksHTML)},
		},
		{
			Name:        "escapes_entities_safe_html",
			Category:    CategoryConformance,
			Description: "Punctuation escapes, decimal/hex/NUL char refs, pinned named entities, and XSS-safe HTML escaping",
			Argv:        []string{"render"},
			Stdin:       []byte(escMD),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(escHTML)},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "empty_nul_crlf_cli",
			Category:    CategoryAdversarial,
			Description: "Empty input, CRLF normalization, NUL->U+FFFD, nested links (inner wins), missing file (exit 1), and bad CLI (exit 2)",
			Argv:        []string{"render"},
			Stdin:       []byte{},
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "EmptyNulCRLFAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte{}}).Verify(act); !res.Passed {
						res.Message = "empty input: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					rNul, err := act.Invoke([]string{"render"}, []byte("a\r\nb\x00c\r\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("<p>a\nb\uFFFDc</p>\n")}).Verify(rNul); !res.Passed {
						res.Message = "CRLF & NUL: " + res.Message
						return res
					}
					rNested, err := act.Invoke([]string{"render"}, []byte("[a [b](u1)](u2)\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte(`<p>[a <a href="u1">b</a>](u2)</p>` + "\n")}).Verify(rNested); !res.Passed {
						res.Message = "nested links: " + res.Message
						return res
					}
					rMiss, err := act.Invoke([]string{"render", "missing.md"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(rMiss); !res.Passed {
						res.Message = "missing file: " + res.Message
						return res
					}
					rBad, err := act.Invoke([]string{"bogus"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 2}).Verify(rBad); !res.Passed {
						res.Message = "bad subcmd: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "empty/CRLF/NUL/nested-link/CLI checks verified"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_pathological_delims",
			Category:    CategoryStress,
			Description: "CommonMark quadratic killers (5k *a , 5k [, 2k *_a , 200-deep blockquotes) exact HTML SHA-256 (RSS <= M_base + 32 MiB, < 10s)",
			Argv:        []string{"render"},
			Stdin:       pathStarIn,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "PathologicalDelims",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 || len(act.Stdout) != len(pathStarWant) || sha256.Sum256(act.Stdout) != pathStarSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("5k *a mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(pathStarWant))}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					subs := []struct {
						label string
						in    []byte
						wantL int
						sha   [32]byte
					}{
						{"5k_brackets", pathBrackIn, len(pathBrackWant), pathBrackSHA},
						{"2k_mixed_delims", pathMixIn, len(pathMixWant), pathMixSHA},
						{"200_blockquotes", pathQuoteIn, len(pathQuoteWant), pathQuoteSHA},
					}
					for _, sub := range subs {
						r, err := act.Invoke([]string{"render"}, sub.in)
						if err != nil || r.ExitCode != 0 || len(r.Stdout) != sub.wantL || sha256.Sum256(r.Stdout) != sub.sha {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s mismatch: exit=%d err=%v len=%d/%d", sub.label, r.ExitCode, err, len(r.Stdout), sub.wantL)}
						}
					}
					return oracle.Result{Passed: true, Message: "all 4 CommonMark pathological killer workloads verified"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:           "stress_scaling_doc",
			Category:       CategoryStress,
			Description:    "Rich CommonMark rendering scaling from N=200 to 10N=2,000 sections (exact HTML SHA-256, RSS <= M_base + 48 MiB, ratio <= 25)",
			Argv:           []string{"render"},
			StdinGen:       func(w io.Writer) error { return writeStressMarkdownSections(w, 2_000) },
			StdoutConsumer: verifyStressMarkdownHTML(2_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"render"},
					SmallStdinGen:       func(w io.Writer) error { return writeStressMarkdownSections(w, 200) },
					SmallStdoutConsumer: verifyStressMarkdownHTML(200),
					SmallTimeout:        15 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
