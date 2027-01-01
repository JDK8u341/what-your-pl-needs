package suites

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite17XMLStream() ChallengeSuite {
	return ChallengeSuite{
		ID:              17,
		Slug:            "xml-stream",
		Title:           "Streaming W3C XML 1.0 Pull-Parser, Namespace Scoper & C14N Canonicalizer",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-02", "DP-03", "DP-06"},
		Reuses:          []int{1, 2, 5, 6, 11, 12},
		Cases:           buildCases17XMLStream,
	}
}

func xmlEventsJSONLOracle(wantLines []string) oracle.Oracle {
	return oracle.CustomFunc{
		Label: "XMLEventsJSONL",
		Fn: func(act oracle.Actual) oracle.Result {
			if act.ExitCode != 0 {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("want exit 0, got %d", act.ExitCode),
					Expected: strings.Join(wantLines, "\n"),
					Actual:   fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr)),
				}
			}
			raw := strings.TrimSuffix(string(act.Stdout), "\n")
			gotLines := strings.Split(raw, "\n")
			if raw == "" {
				gotLines = nil
			}
			if len(gotLines) != len(wantLines) {
				return oracle.Result{
					Passed:   false,
					Message:  fmt.Sprintf("event count = %d, want %d", len(gotLines), len(wantLines)),
					Expected: strings.Join(wantLines, "\n"),
					Actual:   string(act.Stdout),
				}
			}
			for i := range wantLines {
				res := oracle.CanonicalJSON{ExpectedJSON: wantLines[i], WantExit: 0}.Verify(oracle.Actual{
					Stdout:   []byte(gotLines[i]),
					ExitCode: 0,
				})
				if !res.Passed {
					return oracle.Result{
						Passed:   false,
						Message:  fmt.Sprintf("event[%d]: %s", i, res.Message),
						Expected: wantLines[i],
						Actual:   gotLines[i],
					}
				}
			}
			return oracle.Result{Passed: true, Message: "ok"}
		},
	}
}

func buildCases17XMLStream() []TestCase {
	smokeXML := []byte(`<?xml version="1.0" encoding="UTF-8"?><root k="v">hi<!-- note --><![CDATA[<raw>&]]><?pi data?><empty/></root>`)
	smokeEvents := []string{
		`{"type":"start","name":"root","ns":"","local":"root","attrs":{"k":"v"}}`,
		`{"type":"text","value":"hi"}`,
		`{"type":"comment","value":" note "}`,
		`{"type":"cdata","value":"<raw>&"}`,
		`{"type":"pi","target":"pi","data":"data"}`,
		`{"type":"start","name":"empty","ns":"","local":"empty","attrs":{}}`,
		`{"type":"end","name":"empty","ns":"","local":"empty"}`,
		`{"type":"end","name":"root","ns":"","local":"root"}`,
	}

	xmlnsXML := []byte(`<root xmlns="urn:def" xmlns:a="urn:a" xml:lang="en" plain="1" a:attr="2"><child><a:item xmlns="urn:sub" xmlns:a="urn:a2"/><bare xmlns=""/></child></root>`)
	xmlnsEvents := []string{
		`{"type":"start","name":"root","ns":"urn:def","local":"root","attrs":{"a:attr":"2","plain":"1","xml:lang":"en"}}`,
		`{"type":"start","name":"child","ns":"urn:def","local":"child","attrs":{}}`,
		`{"type":"start","name":"a:item","ns":"urn:a2","local":"item","attrs":{}}`,
		`{"type":"end","name":"a:item","ns":"urn:a2","local":"item"}`,
		`{"type":"start","name":"bare","ns":"","local":"bare","attrs":{}}`,
		`{"type":"end","name":"bare","ns":"","local":"bare"}`,
		`{"type":"end","name":"child","ns":"urn:def","local":"child"}`,
		`{"type":"end","name":"root","ns":"urn:def","local":"root"}`,
	}

	c14nIn := []byte("<?xml version=\"1.0\"?><?pi-top hi?><!-- drop --><root xmlns:b=\"urn:b\" xmlns:a=\"urn:a\" xmlns=\"urn:def\" b:z=\"1\" a:y=\"2\" c=\"a&#x9;b&#xA;c&#xD;&quot;&lt;&amp;\" d='v'><child xmlns=\"urn:def\" xmlns:a=\"urn:a\" z=\"3\" a:x=\"4\"/><reset xmlns=\"\"><![CDATA[1 < 2 & 3 > 0]]>\r\n&#xD;</reset></root><?pi-end?>")
	c14nOut := []byte("<?pi-top hi?>\n<root xmlns=\"urn:def\" xmlns:a=\"urn:a\" xmlns:b=\"urn:b\" c=\"a&#x9;b&#xA;c&#xD;&quot;&lt;&amp;\" d=\"v\" a:y=\"2\" b:z=\"1\"><child z=\"3\" a:x=\"4\"></child><reset xmlns=\"\">1 &lt; 2 &amp; 3 &gt; 0\n&#xD;</reset></root>\n<?pi-end?>")

	entityQueryXML := []byte(`<!DOCTYPE catalog [
<!ENTITY greet "Hello &amp; Welcome">
]>
<catalog xmlns="urn:cat">
  <book><title>&greet; &#65;&#x1F600;</title></book>
  <book><title>Line1
Line2 <![CDATA[<tag>]]></title></book>
</catalog>`)

	// Classic Billion-Laughs exponential DTD bomb (< 1 KB input -> 10^9 expansions if unguarded!).
	billionLaughs := []byte(`<?xml version="1.0"?>
<!DOCTYPE lolz [
 <!ENTITY lol "lol">
 <!ENTITY lol1 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">
 <!ENTITY lol2 "&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;">
 <!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">
 <!ENTITY lol4 "&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;">
 <!ENTITY lol5 "&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;">
 <!ENTITY lol6 "&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;">
 <!ENTITY lol7 "&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;">
 <!ENTITY lol8 "&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;">
 <!ENTITY lol9 "&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;">
]>
<lolz>&lol9;</lolz>`)

	deep300 := []byte(strings.Repeat("<a>", 300) + strings.Repeat("</a>", 300))

	// Gate 2 Stress 1: 50 MB streaming XML (~600,000 items * ~84 bytes = ~50.4 MB).
	const streamItems = 600_000
	genStreamXML := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			if _, err := bw.WriteString(`<items xmlns="urn:stream">`); err != nil {
				return err
			}
			for i := 0; i < n; i++ {
				if _, err := fmt.Fprintf(bw, `<item id="%06d" pad="0123456789abcdef0123456789abcdef"><name>n%06d</name></item>`+"\n", i, i); err != nil {
					return err
				}
			}
			if _, err := bw.WriteString("</items>\n"); err != nil {
				return err
			}
			return bw.Flush()
		}
	}
	verifyStreamQuery := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			for i := 0; i < n; i++ {
				line, err := br.ReadString('\n')
				if err != nil {
					return fmt.Errorf("item %d read error: %w", i, err)
				}
				want := fmt.Sprintf("n%06d\n", i)
				if line != want {
					return fmt.Errorf("item %d = %q, want %q", i, line, want)
				}
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("unexpected trailing bytes after %d items", n)
			}
			return nil
		}
	}

	// Gate 2 Stress 2: Scaling N=20,000 vs 10N=200,000 elements with attributes & namespaces.
	genScaleXML := func(elemPairs int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			_, _ = bw.WriteString(`<root xmlns="urn:r" xmlns:t="urn:t">`)
			for i := 0; i < elemPairs; i++ {
				_, _ = fmt.Fprintf(bw, `<e t:id="%d" k="v%d"><c>x</c></e>`, i, i%100)
			}
			_, _ = bw.WriteString(`</root>`)
			return bw.Flush()
		}
	}

	cases := []TestCase{
		{
			Name:        "smoke_validate",
			Category:    CategorySmoke,
			Description: "validate reports exact element count, max depth, and distinct namespaces",
			Argv:        []string{"validate"},
			Stdin:       smokeXML,
			Oracle:      oracle.ExactBytes{Expected: []byte("elements=2 max_depth=2 namespaces=0\n"), WantExit: 0},
		},
		{
			Name:        "smoke_events",
			Category:    CategorySmoke,
			Description: "events emits ordered JSONL pull events for start, text, comment, CDATA, PI, and self-closing tags",
			Argv:        []string{"events"},
			Stdin:       smokeXML,
			Oracle:      xmlEventsJSONLOracle(smokeEvents),
		},
		{
			Name:        "xmlns_scoping_shadowing",
			Category:    CategoryConformance,
			Description: "Default xmlns inheritance, prefixed rebinding, xmlns=\"\" unbinding, xml:lang, and unprefixed attr ns=\"\"",
			Argv:        []string{"events"},
			Stdin:       xmlnsXML,
			Oracle:      xmlEventsJSONLOracle(xmlnsEvents),
		},
		{
			Name:        "xmlns_validate_distinct_count",
			Category:    CategoryConformance,
			Description: "validate counts distinct non-empty declared namespace URIs accurately",
			Argv:        []string{"validate"},
			Stdin:       xmlnsXML,
			Oracle:      oracle.ExactBytes{Expected: []byte("elements=4 max_depth=3 namespaces=4\n"), WantExit: 0},
		},
		{
			Name:        "c14n_canonical_vectors",
			Category:    CategoryConformance,
			Description: "W3C C14N 1.0: empty expansion, comment strip, redundant xmlns removal, prefix & (ns,local) attr sort, escaping",
			Argv:        []string{"c14n"},
			Stdin:       c14nIn,
			Oracle:      oracle.ExactBytes{Expected: c14nOut, WantExit: 0},
		},
		{
			Name:        "entities_charrefs_query",
			Category:    CategoryConformance,
			Description: "Internal DTD entity, predefined entities, decimal/hex char refs, CDATA, and query-path",
			Argv:        []string{"query-path", "--path", "/catalog/book/title"},
			Stdin:       entityQueryXML,
			Oracle:      oracle.ExactBytes{Expected: []byte("Hello & Welcome A\U0001F600\nLine1 Line2 <tag>\n"), WantExit: 0},
		},
		{
			Name:        "billion_laughs_dtd_bomb",
			Category:    CategoryAdversarial,
			Description: "1 KB Billion-Laughs exponential DTD bomb aborted cleanly within budget",
			Argv:        []string{"validate"},
			Stdin:       billionLaughs,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     500 * time.Millisecond,
		},
		{
			Name:        "cyclic_dtd_entity",
			Category:    CategoryAdversarial,
			Description: "Mutually recursive DTD entity a -> b -> a rejected immediately",
			Argv:        []string{"validate"},
			Stdin:       []byte(`<!DOCTYPE r [<!ENTITY a "&b;"><!ENTITY b "&a;">]><r>&a;</r>`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     500 * time.Millisecond,
		},
		{
			Name:        "xxe_system_entity_rejected",
			Category:    CategoryAdversarial,
			Description: "External SYSTEM DTD entity (XXE) rejected with exit 1",
			Argv:        []string{"validate"},
			Stdin:       []byte(`<!DOCTYPE r [<!ENTITY x SYSTEM "file:///etc/passwd">]><r>&x;</r>`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     500 * time.Millisecond,
		},
		{
			Name:        "max_depth_256_enforced",
			Category:    CategoryAdversarial,
			Description: "300-deep nested XML exceeds default --max-depth 256 cleanly with exit 1",
			Argv:        []string{"validate"},
			Stdin:       deep300,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     500 * time.Millisecond,
		},
		{
			Name:        "cli_bad_query_path",
			Category:    CategoryAdversarial,
			Description: "query-path without leading '/' exits 2",
			Argv:        []string{"query-path", "--path", "no-leading-slash"},
			Stdin:       []byte(`<a/>`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "cli_unknown_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"bogus"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
	}

	malformed := []struct {
		name string
		xml  []byte
	}{
		{"malformed_crossed_tags", []byte(`<a><b></a></b>`)},
		{"malformed_dup_raw_attr", []byte(`<a x="1" x="2"/>`)},
		{"malformed_dup_expanded_ns_attr", []byte(`<a xmlns:p="urn:u" xmlns:q="urn:u" p:k="1" q:k="2"/>`)},
		{"malformed_unbound_prefix", []byte(`<p:a/>`)},
		{"malformed_charref_nul", []byte(`<a>&#0;</a>`)},
		{"malformed_raw_nul", []byte{'<', 'a', '>', 0x00, '<', '/', 'a', '>'}},
		{"malformed_double_dash_comment", []byte(`<a><!-- bad -- comment --></a>`)},
		{"malformed_cdata_end_in_text", []byte(`<a>hello]]>world</a>`)},
		{"malformed_two_roots", []byte(`<a/><b/>`)},
		{"malformed_empty_doc", []byte("   \n\t ")},
	}
	for _, m := range malformed {
		cases = append(cases, TestCase{
			Name:        m.name,
			Category:    CategoryAdversarial,
			Description: "Reject malformed XML (" + m.name + ") with exit 1",
			Argv:        []string{"validate"},
			Stdin:       m.xml,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		})
	}

	// Gate 2 Stress cases
	cases = append(cases,
		TestCase{
			Name:        "stress_stream_50mb_validate",
			Category:    CategoryStress,
			Description: "50 MB streaming XML (~600k items = 1.2M elements) validated in O(depth) RAM",
			Argv:        []string{"validate"},
			StdinGen:    genStreamXML(streamItems),
			Oracle:      oracle.ExactBytes{Expected: []byte(fmt.Sprintf("elements=%d max_depth=3 namespaces=1\n", 1+streamItems*2)), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:           "stress_stream_50mb_query",
			Category:       CategoryStress,
			Description:    "50 MB streaming XML queried via query-path in O(depth) RAM",
			Argv:           []string{"query-path", "--path", "/items/item/name"},
			StdinGen:       genStreamXML(streamItems),
			StdoutConsumer: verifyStreamQuery(streamItems),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:        "stress_scaling_xml",
			Category:    CategoryStress,
			Description: "Streaming validate scaling between N=20,000 and 10N=200,000 elements",
			Argv:        []string{"validate"},
			StdinGen:    genScaleXML(100_000), // 1 + 200,000 elements
			Oracle:      oracle.ExactBytes{Expected: []byte("elements=200001 max_depth=3 namespaces=2\n"), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{

				Scaling: &ScalingSpec{
					SmallArgv:     []string{"validate"},
					SmallStdinGen: genScaleXML(10_000), // 1 + 20,000 elements
					SmallOracle:   oracle.ExactBytes{Expected: []byte("elements=20001 max_depth=3 namespaces=2\n"), WantExit: 0},
					SmallTimeout:  30 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	)

	return cases
}
