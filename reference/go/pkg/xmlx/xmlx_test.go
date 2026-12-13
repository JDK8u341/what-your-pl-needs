package xmlx

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestC14NAndNamespaceScoping(t *testing.T) {
	src := "<?xml version=\"1.0\"?>\r\n<!-- drop me -->\r\n<root xmlns:b=\"urn:b\" xmlns=\"urn:def\" b:k=\"1\" z=\"2\" a=\"3\"><child xmlns=\"urn:def\" xmlns:a=\"urn:a\" b:x=\"v\" a:y=\"w\"/><raw><![CDATA[1 < 2 & 3]]></raw></root>"
	var out bytes.Buffer
	err := Canonicalize(coreio.NewBufReader(strings.NewReader(src)), coreio.NewBufWriter(&out), Options{})
	if err != nil {
		t.Fatalf("Canonicalize failed: %v", err)
	}
	want := `<root xmlns="urn:def" xmlns:b="urn:b" a="3" z="2" b:k="1"><child xmlns:a="urn:a" a:y="w" b:x="v"></child><raw>1 &lt; 2 &amp; 3</raw></root>`
	if out.String() != want {
		t.Fatalf("C14N mismatch:\ngot:  %s\nwant: %s", out.String(), want)
	}
}

func TestBillionLaughsXXEAndMalformedRejected(t *testing.T) {
	lol := `<!DOCTYPE lolz [
		<!ENTITY lol "lol">
		<!ENTITY lol2 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">
		<!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">
		<!ENTITY lol4 "&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;">
		<!ENTITY lol5 "&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;">
	]><root>&lol5;</root>`

	invalids := []string{
		lol,
		`<!DOCTYPE x [<!ENTITY a "&b;"><!ENTITY b "&a;">]><x>&a;</x>`,
		`<!DOCTYPE x [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><x>&xxe;</x>`,
		`<a><b></a></b>`,
		`<a x="1" x="2"/>`,
		`<a xmlns:p="urn:u" xmlns:q="urn:u" p:k="1" q:k="2"/>`,
		`<p:a/>`,
		`<a>&#0;</a>`,
		`<a><!-- bad -- comment --></a>`,
		`<a>]]></a>`,
		`<a/><b/>`,
		``,
	}
	for i, bad := range invalids {
		p := NewPullParser(coreio.NewBufReader(strings.NewReader(bad)), Options{MaxDepth: 16})
		failed := false
		for {
			_, eof, err := p.NextEvent()
			if err != nil {
				failed = true
				break
			}
			if eof {
				break
			}
		}
		if !failed {
			t.Fatalf("case %d: expected XML rejection for %q", i, bad)
		}
	}
}
