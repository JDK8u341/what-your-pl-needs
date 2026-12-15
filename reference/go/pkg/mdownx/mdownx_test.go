package mdownx

import (
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestCommonMarkCoreVectors(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want string
	}{
		{
			"atx_setext_hr_breaks",
			"# H1 ##\n\nSub\n---\n\n---\n\nline1  \nline2\\\nline3\n",
			"<h1>H1</h1>\n<h2>Sub</h2>\n<hr />\n<p>line1<br />\nline2<br />\nline3</p>\n",
		},
		{
			"code_blocks_and_spans",
			"    indented()\n\n```go\nx := `a < b`\n```\n\n`` `foo` `` and *`a*b`*\n",
			"<pre><code>indented()\n</code></pre>\n<pre><code class=\"language-go\">x := `a &lt; b`\n</code></pre>\n<p><code>`foo`</code> and <em><code>a*b</code></em></p>\n",
		},
		{
			"lists_tight_loose_quotes",
			"- a\n- b\n+ c\n\n3. one\n\n4. two\n\n> quote\nlazy\n",
			"<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n<ul>\n<li>c</li>\n</ul>\n<ol start=\"3\">\n<li>\n<p>one</p>\n</li>\n<li>\n<p>two</p>\n</li>\n</ol>\n<blockquote>\n<p>quote\nlazy</p>\n</blockquote>\n",
		},
		{
			"emphasis_rule_of_3_and_ex517",
			"foo*bar*baz foo_bar_baz ***foo*** **foo*bar*** *foo [bar*](url)\n",
			"<p>foo<em>bar</em>baz foo_bar_baz <em><strong>foo</strong></em> <strong>foo<em>bar</em></strong> *foo <a href=\"url\">bar*</a></p>\n",
		},
		{
			"links_refs_images_autolinks",
			"[Foo][bar] [bar][] [bar]\n\n![alt *em*](img.png \"t\") <https://example.com/a b> <user@example.com>\n\n[BAR]: /u1 \"first\"\n[bar]: /u2 \"second\"\n",
			"<p><a href=\"/u1\" title=\"first\">Foo</a> <a href=\"/u1\" title=\"first\">bar</a> <a href=\"/u1\" title=\"first\">bar</a></p>\n<p><img src=\"img.png\" alt=\"alt em\" title=\"t\" /> &lt;https://example.com/a b&gt; <a href=\"mailto:user@example.com\">user@example.com</a></p>\n",
		},
		{
			"escapes_entities_safe_html_nul_nested_link",
			`\*hi\* &#x1F600; &#0; &copy; <script>x</script> [a [b](u1)](u2)` + "\x00\r\n",
			"<p>*hi* 😀 \uFFFD © &lt;script&gt;x&lt;/script&gt; [a <a href=\"u1\">b</a>](u2)\uFFFD</p>\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderHTML(Parse(tc.md))
			if got != tc.want {
				t.Fatalf("RenderHTML mismatch:\ngot:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}

	// Verify AST JSON shape per #106 (unordered list omits start, link/code_block keep title/info)
	ast := Parse("- a\n\n```go\nhi\n```\n\n[x](u)\n").ToJSON()
	enc, _ := jsonx.EncodeCompact(ast)
	s := string(enc)
	if strings.Contains(s, `"start"`) {
		t.Fatalf("unordered list AST must omit 'start': %s", s)
	}
	if !strings.Contains(s, `"title":""`) || !strings.Contains(s, `"info":"go"`) {
		t.Fatalf("expected title and info in AST: %s", s)
	}
}

func TestCommonMarkPathologicalQuadraticKillers(t *testing.T) {
	md := strings.Repeat("*a ", 5000) + "\n\n" +
		strings.Repeat("[", 5000) + "\n\n" +
		strings.Repeat("*_a ", 2000) + "\n\n" +
		strings.Repeat("> ", 200) + "deep\n"
	html := RenderHTML(Parse(md))
	if !strings.Contains(html, "<blockquote>") || !strings.Contains(html, "deep") {
		t.Fatalf("unexpected pathological render output len=%d", len(html))
	}
}
