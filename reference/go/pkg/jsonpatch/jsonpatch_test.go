package jsonpatch

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestRFC6901PointersAndRFC6902Atomicity(t *testing.T) {
	doc, err := jsonx.Parse([]byte(`{"foo":["bar","baz"],"":0,"a/b":1,"c%d":2,"m~n":7,"~1":9}`), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	ptrs := [][2]string{
		{"/foo/0", `"bar"`},
		{"/", `0`},
		{"/a~1b", `1`},
		{"/c%d", `2`},
		{"/m~0n", `7`},
		{"/~01", `9`},
	}
	for _, tc := range ptrs {
		got, err := ResolvePointer(doc, tc[0])
		if err != nil {
			t.Fatalf("ResolvePointer(%q): %v", tc[0], err)
		}
		enc, _ := jsonx.EncodeCompact(got)
		if string(enc) != tc[1] {
			t.Fatalf("ResolvePointer(%q) = %s, want %s", tc[0], string(enc), tc[1])
		}
	}

	// Copy must deep-clone (no aliasing)
	orig, _ := jsonx.Parse([]byte(`{"a":{"x":1}}`), jsonx.DefaultMaxDepth)
	patch, _ := jsonx.Parse([]byte(`[
		{"op":"copy","from":"/a","path":"/b"},
		{"op":"replace","path":"/b/x","value":99},
		{"op":"test","path":"/a/x","value":1.0}
	]`), jsonx.DefaultMaxDepth)
	res, err := ApplyAtomic(orig, patch)
	if err != nil {
		t.Fatalf("copy/replace/test failed: %v", err)
	}
	ax, _ := ResolvePointer(res, "/a/x")
	bx, _ := ResolvePointer(res, "/b/x")
	if ax.NumRaw != "1" || bx.NumRaw != "99" {
		t.Fatalf("aliasing bug: ax=%s bx=%s", ax.NumRaw, bx.NumRaw)
	}

	// Self-move rejected
	badMove, _ := jsonx.Parse([]byte(`[{"op":"move","from":"/a","path":"/a/child"}]`), jsonx.DefaultMaxDepth)
	if _, err := ApplyAtomic(orig, badMove); err == nil {
		t.Fatalf("expected self-move rejection")
	}

	// Diff roundtrip with escaped keys
	from, _ := jsonx.Parse([]byte(`{"a/b":1,"c~d":[1,2,3],"drop":true}`), jsonx.DefaultMaxDepth)
	to, _ := jsonx.Parse([]byte(`{"a/b":2,"c~d":[1,9],"add":{"k":"v"}}`), jsonx.DefaultMaxDepth)
	ops := Diff(from, to)
	applied, err := ApplyAtomic(from, ops)
	if err != nil || !DeepEqual(applied, to) {
		t.Fatalf("diff roundtrip failed: err=%v", err)
	}
}

func TestNumericEqualityOverflowExponents(t *testing.T) {
	// Issue #7: overflowing int64 exponents must NOT collapse to 0.
	docOne, _ := jsonx.Parse([]byte(`{"x":1,"z":0,"big":1e9223372036854775808,"hi":9007199254740992}`), jsonx.DefaultMaxDepth)

	mustFail := []string{
		`[{"op":"test","path":"/x","value":1e9223372036854775808}]`,
		`[{"op":"test","path":"/x","value":1e-9223372036854775808}]`,
		`[{"op":"test","path":"/big","value":1}]`,
		`[{"op":"test","path":"/hi","value":9007199254740993}]`,
	}
	for _, p := range mustFail {
		patch, err := jsonx.Parse([]byte(p), jsonx.DefaultMaxDepth)
		if err != nil {
			t.Fatalf("parse patch %s: %v", p, err)
		}
		if _, err := ApplyAtomic(docOne, patch); err == nil {
			t.Fatalf("expected test op to fail for %s", p)
		}
	}

	mustPass := []string{
		`[{"op":"test","path":"/x","value":1.0},{"op":"test","path":"/x","value":1e0}]`,
		`[{"op":"test","path":"/z","value":-0.0},{"op":"test","path":"/z","value":0e9223372036854775808}]`,
		`[{"op":"test","path":"/big","value":10e9223372036854775807}]`,
	}
	for _, p := range mustPass {
		patch, err := jsonx.Parse([]byte(p), jsonx.DefaultMaxDepth)
		if err != nil {
			t.Fatalf("parse patch %s: %v", p, err)
		}
		if _, err := ApplyAtomic(docOne, patch); err != nil {
			t.Fatalf("expected test op to pass for %s, got %v", p, err)
		}
	}

	// Diff must detect difference between 1 and 1e9223372036854775808.
	a, _ := jsonx.Parse([]byte(`{"x":1}`), jsonx.DefaultMaxDepth)
	b, _ := jsonx.Parse([]byte(`{"x":1e9223372036854775808}`), jsonx.DefaultMaxDepth)
	diff := Diff(a, b)
	if len(diff.Arr) != 1 {
		t.Fatalf("expected 1 diff op between 1 and 1e9223372036854775808, got %d", len(diff.Arr))
	}
	res, err := ApplyAtomic(a, diff)
	if err != nil || !DeepEqual(res, b) {
		t.Fatalf("diff roundtrip failed: err=%v", err)
	}
}
