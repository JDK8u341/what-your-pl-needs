package jsonx

import (
	"strings"
	"testing"
)

func TestStrictRFC8259AndSurrogates(t *testing.T) {
	// Valid surrogate pair -> 4-byte UTF-8 emoji
	v, err := Parse([]byte(`"\uD83D\uDE00"`), DefaultMaxDepth)
	if err != nil {
		t.Fatalf("surrogate pair parse failed: %v", err)
	}
	if v.Kind != KindString || v.Str != "😀" {
		t.Fatalf("got %q, want 😀", v.Str)
	}

	// Lone & reversed surrogates rejected
	for _, bad := range []string{`"\uD800"`, `"\uDC00"`, `"\uDC00\uD800"`, `"\uD83D\u0041"`, `"\u12"`} {
		if _, err := Parse([]byte(bad), DefaultMaxDepth); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}

	// Strict RFC 8259 invalid inputs
	invalids := []string{
		"",
		"   ",
		"\xEF\xBB\xBF{}",
		"01",
		"-01",
		"+1",
		".5",
		"1.",
		"1e",
		"1e+",
		"NaN",
		"Infinity",
		"[1,]",
		`{"a":1,}`,
		`'single'`,
		"\"\t\"",
		"\"\n\"",
		`{} []`,
		`{"a":1} trailing`,
	}
	for _, bad := range invalids {
		if _, err := Parse([]byte(bad), DefaultMaxDepth); err == nil {
			t.Fatalf("expected invalid JSON rejected: %q", bad)
		}
	}

	// Duplicate keys: last-value-wins
	v, err = Parse([]byte(`{"a":1,"b":2,"a":3}`), DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	out, err := EncodeCanonicalJCS(v)
	if err != nil || string(out) != `{"a":3,"b":2}` {
		t.Fatalf("duplicate key canonical = (%q, %v)", string(out), err)
	}
}

func TestRFC8785JCSSortAndNumbers(t *testing.T) {
	// Official RFC 8785 §3.2.3 UTF-16 code-unit sort vector:
	// "\r" (000D) < "1" (0031) < "€" (20AC) < "😀" (D83D DE00) < "\uE000" (E000) < "\uFB33" (FB33)
	raw := `{"\uFB33":1,"\uE000":2,"😀":3,"€":4,"1":5,"\r":6}`
	v, err := Parse([]byte(raw), DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	got, err := EncodeCanonicalJCS(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"\r":6,"1":5,"€":4,"😀":3,"` + "\uE000" + `":2,"` + "\uFB33" + `":1}`
	if string(got) != want {
		t.Fatalf("JCS sort mismatch:\ngot:  %s\nwant: %s", string(got), want)
	}

	// RFC 8785 §3.2.2.3 ES6 number vectors
	numCases := [][2]string{
		{"-0", "0"},
		{"-0.0", "0"},
		{"100.0", "100"},
		{"1e20", "100000000000000000000"},
		{"1e21", "1e+21"},
		{"1e-6", "0.000001"},
		{"1e-7", "1e-7"},
		{"333333333.33333329", "333333333.3333333"},
		{"1E30", "1e+30"},
		{"5e-324", "5e-324"},
	}
	for _, tc := range numCases {
		gotN, err := FormatJCSNumber(tc[0])
		if err != nil || gotN != tc[1] {
			t.Fatalf("FormatJCSNumber(%s) = (%q, %v), want %q", tc[0], gotN, err, tc[1])
		}
	}

	// Non-finite overflow valid in Parse, rejected in JCS
	bigV, err := Parse([]byte(`1e400`), DefaultMaxDepth)
	if err != nil {
		t.Fatalf("1e400 should parse in RFC 8259 validate mode: %v", err)
	}
	if _, err := EncodeCanonicalJCS(bigV); err == nil {
		t.Fatalf("1e400 must fail in JCS canonical mode")
	}
}

func TestDeepNesting2500AndDoSGuard(t *testing.T) {
	deepArr := strings.Repeat("[", 2500) + "1" + strings.Repeat("]", 2500)
	v, err := Parse([]byte(deepArr), DefaultMaxDepth)
	if err != nil {
		t.Fatalf("2500-deep array failed: %v", err)
	}
	enc, err := EncodeCanonicalJCS(v)
	if err != nil || string(enc) != deepArr {
		t.Fatalf("2500-deep encode mismatch: err=%v len=%d", err, len(enc))
	}

	dos := strings.Repeat("[", 100000)
	if _, err := Parse([]byte(dos), DefaultMaxDepth); err == nil {
		t.Fatalf("100k brackets must be rejected by max-depth")
	}
}
