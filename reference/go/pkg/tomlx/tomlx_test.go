package tomlx

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestDecodeAllTypesAndEncodeRoundtrip(t *testing.T) {
	src := `
str = "hello\n\U0001F600"
ml = """
line1 \
   line2""quoted"""""
lit = '''
raw\n''quoted'''''
dec = 1_000
hex = 0xdead_beef
oct = 0o755
bin = 0b1010_0101
flt = 3.14
infv = +inf
ninf = -inf
nanv = nan
flag = true
dt = 2024-02-29 12:30:45.123z
dtl = 2024-02-29T12:30:45
dl = 2000-02-29
tl = 07:32:00

[a.b.c]
z = 1

[a.b]
y = 2

[[products]]
name = "hammer"
[[products.tags]]
k = "tool"
`
	tbl, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	tagged := TableToTaggedJSON(tbl)
	backTbl, err := FromTaggedJSON(tagged)
	if err != nil {
		t.Fatalf("FromTaggedJSON failed: %v", err)
	}
	enc := Encode(backTbl)
	reTbl, err := Parse(enc)
	if err != nil {
		t.Fatalf("Re-parse encoded TOML failed: %v\nTOML:\n%s", err, string(enc))
	}
	j1, _ := jsonx.EncodeCompact(tagged)
	j2, _ := jsonx.EncodeCompact(TableToTaggedJSON(reTbl))
	if string(j1) != string(j2) {
		t.Fatalf("roundtrip mismatch:\n1: %s\n2: %s", string(j1), string(j2))
	}
}

func TestConflictInvariantsAndBadLiterals(t *testing.T) {
	invalids := []string{
		"a = 1\na = 2\n",
		"[a]\nx = 1\n[a]\ny = 2\n",
		"a.b = 1\n[a]\nc = 2\n",
		"t = { a = 1 }\nt.b = 2\n",
		"t = { a = 1 }\n[t]\nb = 2\n",
		"a = []\n[[a]]\nx = 1\n",
		"t = {\na = 1\n}\n",
		"t = { a = 1, }\n",
		"n = 1__0\n",
		"n = 01\n",
		"d = 2023-02-29\n",
		"d = 1900-02-29\n",
	}
	for _, bad := range invalids {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatalf("expected invalid TOML rejected:\n%s", bad)
		}
	}
}

func TestLayeredMergeAndProvenance(t *testing.T) {
	base, err := Parse([]byte("[db]\nhost = \"localhost\"\nport = 5432\n[arr]\nv = [1, 2]\n"))
	if err != nil {
		t.Fatal(err)
	}
	ov, err := Parse([]byte("[db]\nport = 5433\n[arr]\nv = [3]\n"))
	if err != nil {
		t.Fatal(err)
	}
	setVal, err := ParseValueLiteral("true")
	if err != nil {
		t.Fatal(err)
	}
	merged, prov := MergeLayers(
		[]Layer{{Name: "base", Table: base}, {Name: "override", Table: ov}},
		"APP__",
		[]string{"APP__DB__PORT=6432"},
		[]SetOverride{{Path: []string{"debug"}, Value: setVal}},
	)
	if s, _ := prov.Get("db.host"); s != "base" {
		t.Fatalf("db.host prov = %q, want base", s)
	}
	if s, _ := prov.Get("db.port"); s != "env:APP__DB__PORT" {
		t.Fatalf("db.port prov = %q", s)
	}
	if s, _ := prov.Get("debug"); s != "cli" {
		t.Fatalf("debug prov = %q", s)
	}
	db, _ := merged.Entries.Get("db")
	port, _ := db.Table.Entries.Get("port")
	if port.Kind != KindInt || port.Int != 6432 {
		t.Fatalf("merged db.port = %+v, want int 6432", port)
	}
}
