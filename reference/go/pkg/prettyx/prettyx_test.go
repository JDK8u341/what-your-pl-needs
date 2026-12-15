package prettyx

import (
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func TestWadlerLindigWidthHardLineAndLookahead(t *testing.T) {
	smoke := Group(Concat(
		Text("outer("),
		Nest(2, Concat(
			SoftLine(),
			Text("head,"),
			Line(),
			Group(Concat(
				Text("inner("),
				Nest(2, Concat(
					SoftLine(),
					Text("a,"),
					Line(),
					Text("b"),
				)),
				SoftLine(),
				Text(")"),
			)),
		)),
		SoftLine(),
		Text(")"),
	))

	if got := Render(smoke, 80); got != "outer(head, inner(a, b))" {
		t.Errorf("width 80 got %q", got)
	}
	if got := Render(smoke, 20); got != "outer(\n  head,\n  inner(a, b)\n)" {
		t.Errorf("width 20 got %q", got)
	}
	if got := Render(smoke, 10); got != "outer(\n  head,\n  inner(\n    a,\n    b\n  )\n)" {
		t.Errorf("width 10 got %q", got)
	}

	// HardLine forces enclosing Group to break even at width 200.
	hl := Group(Concat(Text("a"), Line(), HardLine(), Text("b")))
	if got := Render(hl, 200); got != "a\n\nb" {
		t.Errorf("hardline got %q, want %q", got, "a\n\nb")
	}

	// Trailing text participates in fits() lookahead.
	la := Concat(Group(Concat(Text("aa"), Line(), Text("bb"))), Text("cccc"))
	if got := Render(la, 9); got != "aa bbcccc" {
		t.Errorf("lookahead w=9 got %q", got)
	}
	if got := Render(la, 8); got != "aa\nbbcccc" {
		t.Errorf("lookahead w=8 got %q", got)
	}
}

func TestUnicodeVisualWidth(t *testing.T) {
	// "日本語" (width 6) + " " (1) + "e\u0301ab" (width 3) = 10 visual columns.
	doc := Group(Concat(Text("日本語"), Line(), Text("e\u0301ab")))
	if got := Render(doc, 10); got != "日本語 e\u0301ab" {
		t.Errorf("unicode w=10 got %q", got)
	}
	if got := Render(doc, 9); got != "日本語\ne\u0301ab" {
		t.Errorf("unicode w=9 got %q", got)
	}
}

func TestDeepNestedGroups500AntiExponential(t *testing.T) {
	const depth = 500
	var b strings.Builder
	for i := 0; i < depth; i++ {
		b.WriteString(`{"op":"group","doc":{"op":"concat","items":[{"op":"text","s":"x"},{"op":"line"},`)
	}
	b.WriteString(`{"op":"text","s":"END"}`)
	for i := 0; i < depth; i++ {
		b.WriteString(`]}}`)
	}

	val, err := jsonx.Parse([]byte(b.String()), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatalf("jsonx.Parse 500-deep failed: %v", err)
	}
	doc, err := ParseDocJSON(val)
	if err != nil {
		t.Fatalf("ParseDocJSON 500-deep failed: %v", err)
	}
	out := Render(doc, 40)
	if !strings.HasSuffix(out, "END") {
		t.Fatalf("500-deep output did not end with END: %q", out[len(out)-20:])
	}
	lines := strings.Split(out, "\n")
	for idx, ln := range lines {
		if len(ln) > 40 {
			t.Fatalf("line %d exceeded width 40: len=%d %q", idx, len(ln), ln)
		}
	}
	// Last line should stay flat and pack as many "x " as fit within 40 cols with "END".
	last := lines[len(lines)-1]
	if len(last) < 35 {
		t.Fatalf("expected last line to flatten near width 40, got len=%d %q", len(last), last)
	}
}

func TestParseDocJSONValidation(t *testing.T) {
	badInputs := []string{
		`{"op":"unknown"}`,
		`{"op":"nest","n":-1,"doc":{"op":"nil"}}`,
		`{"op":"nest","n":1.5,"doc":{"op":"nil"}}`,
		`{"op":"text","s":"a\nb"}`,
		`{"op":"text","s":"a\rb"}`,
		`{"op":"group"}`,
		`{"op":"concat","items":123}`,
	}
	for _, raw := range badInputs {
		v, err := jsonx.Parse([]byte(raw), jsonx.DefaultMaxDepth)
		if err != nil {
			t.Fatalf("jsonx.Parse(%s): %v", raw, err)
		}
		if _, err := ParseDocJSON(v); err == nil {
			t.Errorf("expected ParseDocJSON(%s) to fail", raw)
		}
	}
}

func TestFormatJSONIdempotent(t *testing.T) {
	raw := `{"b":[1,2],"a":true}`
	v, err := jsonx.Parse([]byte(raw), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	got20 := FormatJSON(v, 20, 2)
	want20 := "{\n  \"a\": true,\n  \"b\": [1, 2]\n}\n"
	if got20 != want20 {
		t.Fatalf("FormatJSON w=20:\ngot:\n%s\nwant:\n%s", got20, want20)
	}
	// Idempotence check.
	v2, err := jsonx.Parse([]byte(got20), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	if again := FormatJSON(v2, 20, 2); again != got20 {
		t.Fatalf("FormatJSON not idempotent:\nfirst:\n%s\nsecond:\n%s", got20, again)
	}
	if got80 := FormatJSON(v, 80, 2); got80 != "{\"a\": true, \"b\": [1, 2]}\n" {
		t.Fatalf("FormatJSON w=80 got %q", got80)
	}
}

func TestFormatTOMLIdempotentAndExact(t *testing.T) {
	in := strings.Join([]string{
		`z = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]`,
		`"a b" = "hi"`,
		`mix = [{ b = 2, a = 1 }, "end"]`,
		``,
		`[empty_leaf]`,
		``,
		`[parent.child]`,
		`k = true`,
		``,
		`[[items]]`,
		`name = "first"`,
		`[[items]]`,
		`name = "second"`,
	}, "\n") + "\n"

	// Note: `mix = [{ a = 1, b = 2 }, "end"]` is 31 visual columns, so it stays flat at width 31
	// and wraps at width 30; `z = [1, 2, ..., 10]` is 35 visual columns, so it wraps at both!
	wantW31 := strings.Join([]string{
		`"a b" = "hi"`,
		`mix = [{ a = 1, b = 2 }, "end"]`,
		`z = [`,
		`  1,`,
		`  2,`,
		`  3,`,
		`  4,`,
		`  5,`,
		`  6,`,
		`  7,`,
		`  8,`,
		`  9,`,
		`  10`,
		`]`,
		``,
		`[[items]]`,
		`name = "first"`,
		``,
		`[[items]]`,
		`name = "second"`,
		``,
		`[empty_leaf]`,
		``,
		`[parent.child]`,
		`k = true`,
	}, "\n") + "\n"

	wantW30 := strings.Join([]string{
		`"a b" = "hi"`,
		`mix = [`,
		`  { a = 1, b = 2 },`,
		`  "end"`,
		`]`,
		`z = [`,
		`  1,`,
		`  2,`,
		`  3,`,
		`  4,`,
		`  5,`,
		`  6,`,
		`  7,`,
		`  8,`,
		`  9,`,
		`  10`,
		`]`,
		``,
		`[[items]]`,
		`name = "first"`,
		``,
		`[[items]]`,
		`name = "second"`,
		``,
		`[empty_leaf]`,
		``,
		`[parent.child]`,
		`k = true`,
	}, "\n") + "\n"

	tbl, err := tomlx.Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	got := FormatTOML(tbl, 31, 2)
	if got != wantW31 {
		t.Fatalf("FormatTOML w=31 mismatch:\ngot:\n%s\nwant:\n%s", got, wantW31)
	}
	if got30 := FormatTOML(tbl, 30, 2); got30 != wantW30 {
		t.Fatalf("FormatTOML w=30 mismatch:\ngot:\n%s\nwant:\n%s", got30, wantW30)
	}

	// Idempotence + tagged JSON equivalence.
	tbl2, err := tomlx.Parse([]byte(got))
	if err != nil {
		t.Fatalf("re-parse formatted TOML failed: %v", err)
	}
	if again := FormatTOML(tbl2, 31, 2); again != got {
		t.Fatalf("FormatTOML not idempotent:\n%s", again)
	}
	j1, _ := jsonx.EncodeCompact(tomlx.TableToTaggedJSON(tbl))
	j2, _ := jsonx.EncodeCompact(tomlx.TableToTaggedJSON(tbl2))
	if string(j1) != string(j2) {
		t.Fatalf("TOML semantic mismatch:\n%s\nvs\n%s", j1, j2)
	}

	// Empty TOML document -> empty string.
	emptyTbl, _ := tomlx.Parse([]byte(""))
	if gotEmpty := FormatTOML(emptyTbl, 80, 2); gotEmpty != "" {
		t.Fatalf("empty TOML got %q, want empty", gotEmpty)
	}
}
