package mustachex

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestInterpolationSectionsDelimitersAndPartials(t *testing.T) {
	data, err := jsonx.Parse([]byte(`{
		"name": "<b>Bob & \"Co\"</b>",
		"zero": 0,
		"empty": "",
		"obj": {},
		"a": {"b": {"c": "deep"}},
		"items": [{"x": 1}, {"x": 2}],
		"node": {"v": "root", "child": {"v": "leaf"}}
	}`), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}

	tmpl, err := Compile("{{name}}|{{{name}}}|{{& name}}|{{#zero}}Z{{.}}{{/zero}}|{{^empty}}E{{/empty}}|{{#obj}}O{{/obj}}|{{a.b.c}}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Render(tmpl, data, nil, DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	want := `&lt;b&gt;Bob &amp; &quot;Co&quot;&lt;/b&gt;|<b>Bob & "Co"</b>|<b>Bob & "Co"</b>|Z0|E|O|deep`
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	// Standalone tags + dynamic delimiters + indented recursive partial
	src := "Begin\n  {{#items}}\n  {{> item}}\n  {{/items}}\n{{=<% %>=}}\n<%& name%>\nEnd\n"
	partials := map[string]string{
		"item": "val={{x}}\n",
	}
	loader := func(name string) (string, bool, error) {
		b, ok := partials[name]
		return b, ok, nil
	}
	t2, err := Compile(src)
	if err != nil {
		t.Fatal(err)
	}
	got2, err := Render(t2, data, loader, DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	want2 := "Begin\n  val=1\n  val=2\n<b>Bob & \"Co\"</b>\nEnd\n"
	if got2 != want2 {
		t.Fatalf("partial/delim mismatch:\ngot:  %q\nwant: %q", got2, want2)
	}

	// Infinite partial cycle guard
	cycLoader := func(name string) (string, bool, error) {
		return "{{> loop}}", true, nil
	}
	t3, _ := Compile("{{> loop}}")
	if _, err := Render(t3, data, cycLoader, 8); err == nil {
		t.Fatalf("expected max partial depth error")
	}

	// Path traversal guard
	t4, _ := Compile("{{> ../secret}}")
	if _, err := Render(t4, data, cycLoader, 8); err == nil {
		t.Fatalf("expected path traversal rejection")
	}
}
