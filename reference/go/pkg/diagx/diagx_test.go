package diagx

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestWorkedExampleCJKTabAndSARIF(t *testing.T) {
	// SPEC worked example: "\tlet 变量 = \"hi\""
	// Byte offsets: \t (0), let  (1..4), 变 (5..7), 量 (8..10), " = " (11..13), "\"hi\"" (14..18)
	srcText := "\tlet 变量 = \"hi\""
	sf, err := NewSourceFile("example.ml", []byte(srcText))
	if err != nil {
		t.Fatal(err)
	}
	diagJSON := `{
		"file": "example.ml",
		"diagnostics": [
			{
				"severity": "error",
				"code": "E0308",
				"message": "mismatched types",
				"spans": [
					{"start": 14, "end": 18, "label": "expected Int", "primary": true}
				]
			}
		]
	}`
	jv, err := jsonx.Parse([]byte(diagJSON), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ParseBundleJSON(jv, sf)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := RenderText(sf, bundle, TextOptions{Color: false, TabWidth: 4}, coreio.NewBufWriter(&out)); err != nil {
		t.Fatal(err)
	}
	want := "error[E0308]: mismatched types\n" +
		" --> example.ml:1:11\n" +
		"  |\n" +
		"1 |     let 变量 = \"hi\"\n" +
		"  |                ^^^^ expected Int\n"
	if out.String() != want {
		t.Fatalf("RenderText mismatch:\ngot:\n%s\nwant:\n%s", out.String(), want)
	}

	// Verify mid-UTF-8 byte offset rejection (byte 6 is continuation byte of '变')
	badJSON := `{"file":"example.ml","diagnostics":[{"severity":"error","message":"x","spans":[{"start":6,"end":8}]}]}`
	bjv, _ := jsonx.Parse([]byte(badJSON), jsonx.DefaultMaxDepth)
	if _, err := ParseBundleJSON(bjv, sf); err == nil {
		t.Fatalf("expected mid-UTF-8 span rejection")
	}

	// Verify SARIF 2.1.0 structure
	sarif := RenderSARIF(sf, bundle, 4)
	enc, _ := jsonx.EncodeCompact(sarif)
	if !strings.Contains(string(enc), `"version":"2.1.0"`) || !strings.Contains(string(enc), `"byteOffset":14`) {
		t.Fatalf("unexpected SARIF: %s", string(enc))
	}
}
