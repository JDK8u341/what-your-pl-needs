package jpathx

import (
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func evalJSON(t *testing.T, docStr, expr string, normPaths bool) string {
	t.Helper()
	doc, err := jsonx.Parse([]byte(docStr), 2048)
	if err != nil {
		t.Fatalf("parse json: %v", err)
	}
	q, err := Compile(expr)
	if err != nil {
		t.Fatalf("Compile(%q) err: %v", expr, err)
	}
	res := q.Eval(doc)
	arr := make([]*jsonx.Value, len(res))
	for i, m := range res {
		if normPaths {
			arr[i] = jsonx.StringVal(m.NormalizedPath)
		} else {
			arr[i] = m.Value
		}
	}
	b, _ := jsonx.EncodeCompact(jsonx.ArrayVal(arr))
	return string(b)
}

func TestRFC9535SelectorsSlicesFunctionsAndExactDecimal(t *testing.T) {
	store := `{
		"store": {
			"book": [
				{"title": "Sayings", "author": "Nigel", "price": 8.95},
				{"title": "Sword", "author": "Evelyn", "price": 12.99},
				{"title": "Moby", "author": "Herman", "price": 8.99}
			],
			"bicycle": {"color": "red", "price": 399}
		}
	}`
	if got := evalJSON(t, store, `$.store.book[*].author`, false); got != `["Nigel","Evelyn","Herman"]` {
		t.Fatalf("authors = %s", got)
	}
	if got := evalJSON(t, store, `$..book[?@.price < 10].title`, false); got != `["Sayings","Moby"]` {
		t.Fatalf("cheap = %s", got)
	}
	if got := evalJSON(t, store, `$.store.book[?@.price < 10].title`, true); got != `["$['store']['book'][0]['title']","$['store']['book'][2]['title']"]` {
		t.Fatalf("norm paths = %s", got)
	}

	// Slices including negative step and step 0
	arr := `[0,1,2,3,4,5]`
	if got := evalJSON(t, arr, `$[1:5:2]`, false); got != `[1,3]` {
		t.Fatalf("[1:5:2] = %s", got)
	}
	if got := evalJSON(t, arr, `$[5:1:-2]`, false); got != `[5,3]` {
		t.Fatalf("[5:1:-2] = %s", got)
	}
	if got := evalJSON(t, arr, `$[::-1]`, false); got != `[5,4,3,2,1,0]` {
		t.Fatalf("[::-1] = %s", got)
	}
	if got := evalJSON(t, arr, `$[0:5:0]`, false); got != `[]` {
		t.Fatalf("[0:5:0] = %s", got)
	}

	// All 5 standard functions + exact decimal beyond 2^53 + Nothing == Nothing
	items := `[
		{"s": "🚀", "arr": [1, 2], "n": 9007199254740992, "code": "AB-12"},
		{"s": "ab", "arr": [1],    "n": 9007199254740993, "code": "xxAB-12yy"}
	]`
	if got := evalJSON(t, items, `$[?length(@.s) == 1].s`, false); got != `["🚀"]` {
		t.Fatalf("length emoji = %s", got)
	}
	if got := evalJSON(t, items, `$[?count(@.arr[*]) == 2].s`, false); got != `["🚀"]` {
		t.Fatalf("count = %s", got)
	}
	if got := evalJSON(t, items, `$[?value(@.arr[*]) == 1].s`, false); got != `["ab"]` {
		t.Fatalf("value = %s", got)
	}
	if got := evalJSON(t, items, `$[?match(@.code, "[A-Z]{2}-[0-9]+")].s`, false); got != `["🚀"]` {
		t.Fatalf("match full = %s", got)
	}
	if got := evalJSON(t, items, `$[?search(@.code, "[A-Z]{2}-[0-9]+")].s`, false); got != `["🚀","ab"]` {
		t.Fatalf("search substr = %s", got)
	}
	if got := evalJSON(t, items, `$[?@.n > 9007199254740992].s`, false); got != `["ab"]` {
		t.Fatalf("exact 2^53 decimal compare = %s", got)
	}
	if got := evalJSON(t, items, `$[?@.missing1 == @.missing2].s`, false); got != `["🚀","ab"]` {
		t.Fatalf("Nothing == Nothing = %s", got)
	}

	// Normalized path escaping
	escDoc := `{"a'b":{"c\\d":1}}`
	if got := evalJSON(t, escDoc, `$["a'b"]['c\\d']`, true); got != `["$['a\\'b']['c\\\\d']"]` {
		t.Fatalf("escaped norm path = %s", got)
	}
}

func TestRFC9535StaticTypeRejections(t *testing.T) {
	badExprs := []string{
		`$[?true]`,
		`$[?1]`,
		`$[?!false]`,
		`$[?@.a[*] == 1]`,
		`$[?length(@.a)]`,
		`$[?count(@.a)]`,
		`$[?value(@.a)]`,
		`$[?match(@.a, "x") == true]`,
		`$[?search(@.a, "x") == false]`,
		`$[?length(@.a[*]) == 1]`,
		`$[?count(1) == 1]`,
		`$[-0]`,
		`$[01]`,
		`$.`,
		`a.b`,
	}
	for _, expr := range badExprs {
		_, err := Compile(expr)
		de, ok := err.(*DiagError)
		if !ok {
			t.Errorf("expected *DiagError for %q, got %v", expr, err)
			continue
		}
		rendered := de.RenderDiag()
		if !strings.Contains(rendered, "error[JP") || !strings.Contains(rendered, "^") {
			t.Errorf("expected #19 diagx output for %q, got:\n%s", expr, rendered)
		}
	}
}
