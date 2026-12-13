package suites

import (
	"bufio"
	"fmt"
	"io"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite16Mustache() ChallengeSuite {
	return ChallengeSuite{
		ID:              16,
		Slug:            "mustache",
		Title:           "Logic-Less Mustache Template Engine",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-03", "DP-04"},
		Reuses:          []int{1, 2, 11, 12},
		Cases:           buildCases16Mustache,
	}
}

func buildCases16Mustache() []TestCase {
	// Gate 2 Stress: N=5,000 vs 10N=50,000 JSON array items rendered with sections, escaping, dotted lookup, and partial.
	stressTmpl := []byte("BEGIN\n{{#items}}{{> row}}{{/items}}END\n")
	stressPartials := []byte(`{"row":"[{{meta.id}}] {{name}} <{{meta.tag}}>\n"}`)

	genStressData := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			_, _ = bw.WriteString(`{"items":[`)
			for i := 0; i < n; i++ {
				if i > 0 {
					_ = bw.WriteByte(',')
				}
				_, _ = fmt.Fprintf(bw, `{"name":"A&B_%d","meta":{"id":%d,"tag":"t%d"}}`, i, i, i%10)
			}
			_, _ = bw.WriteString("]}\n")
			return bw.Flush()
		}
	}
	verifyStressRender := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			first, err := br.ReadString('\n')
			if err != nil || first != "BEGIN\n" {
				return fmt.Errorf("first line = %q (err=%v), want BEGIN", first, err)
			}
			for i := 0; i < n; i++ {
				line, err := br.ReadString('\n')
				if err != nil {
					return fmt.Errorf("item %d read error: %w", i, err)
				}
				want := fmt.Sprintf("[%d] A&amp;B_%d <t%d>\n", i, i, i%10)
				if line != want {
					return fmt.Errorf("item %d = %q, want %q", i, line, want)
				}
			}
			end, err := br.ReadString('\n')
			if err != nil || end != "END\n" {
				return fmt.Errorf("last line = %q (err=%v), want END", end, err)
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("unexpected trailing bytes after END")
			}
			return nil
		}
	}

	return []TestCase{
		{
			Name:        "basic_interpolation_escape",
			Category:    CategorySmoke,
			Description: "HTML-escapes & < > \" (leaves ' unescaped), triple & ampersand raw, numbers/bools/missing",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("esc={{html}}|raw1={{{html}}}|raw2={{& html}}|n={{num}}|b={{flag}}|m={{missing}}|o={{obj}}\n")},
				{RelPath: "d.json", Content: []byte(`{"html":"<b>\"a&b\"'c'</b>","num":1.25,"flag":true,"obj":{"k":1}}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("esc=&lt;b&gt;&quot;a&amp;b&quot;'c'&lt;/b&gt;|raw1=<b>\"a&b\"'c'</b>|raw2=<b>\"a&b\"'c'</b>|n=1.25|b=true|m=|o=\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "dotted_names_and_shadowing",
			Category:    CategoryConformance,
			Description: "Dotted a.b.c lookup, implicit '.', outer shadowing by null/false, broken chain does not fall back",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("{{a.b.c}}|{{#inner}}[{{a.b.c}}][{{shadow}}][{{broken.x}}]{{/inner}}|{{#nums}}({{.}}){{/nums}}\n")},
				{RelPath: "d.json", Content: []byte(`{"a":{"b":{"c":"outer"}},"shadow":"outer-s","broken":{"x":"outer-x"},"inner":{"a":{"b":{}},"shadow":null,"broken":false},"nums":[1,2,3]}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("outer|[][][]|(1)(2)(3)\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "sections_and_inverted_truthiness",
			Category:    CategoryConformance,
			Description: "0 and empty {} are truthy; empty string, false, null, [] are falsy; inverted sections work",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("{{#zero}}Z={{.}}{{/zero}}{{^zero}}NOZ{{/zero}}|{{#empty_obj}}OBJ{{/empty_obj}}{{^empty_obj}}NOOBJ{{/empty_obj}}|{{#empty_str}}S{{/empty_str}}{{^empty_str}}NOS{{/empty_str}}|{{#empty_arr}}A{{/empty_arr}}{{^empty_arr}}NOA{{/empty_arr}}|{{#f}}F{{/f}}{{^f}}NOF{{/f}}|{{#n}}N{{/n}}{{^n}}NON{{/n}}\n")},
				{RelPath: "d.json", Content: []byte(`{"zero":0,"empty_obj":{},"empty_str":"","empty_arr":[],"f":false,"n":null}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("Z=0|OBJ|NOS|NOA|NOF|NON\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "standalone_lines_and_comments",
			Category:    CategoryConformance,
			Description: "Standalone #, ^, /, !, = strip horizontal whitespace + LF/CRLF while inline tags keep whitespace",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("|\r\n  {{#flag}}\r\n  !comment line\r\n  {{! multi\nline comment }}\n  OK\r\n  {{/flag}}\r\n| {{#flag}}inline{{/flag}} |\n")},
				{RelPath: "d.json", Content: []byte(`{"flag":true}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("|\r\n  !comment line\r\n  OK\r\n| inline |\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "dynamic_delimiters",
			Category:    CategoryConformance,
			Description: "{{=<% %>=}} switches delimiters mid-template, <%& x%> unescapes, partials stay on {{ }}",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json", "--partials-json", "p.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("{{a}}\n{{=<% %>=}}\n<%a%>|<%& raw%>|<%>" + " sub %>|{{literal}}\n<%={{ }}=%>\n{{a}}\n")},
				{RelPath: "p.json", Content: []byte(`{"sub":"P={{a}} {{=[ ]=}}[a]"}`)},
				{RelPath: "d.json", Content: []byte(`{"a":"val","raw":"<ok>"}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("val\nval|<ok>|P=val val|{{literal}}\nval\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "partials_indent_and_recursion",
			Category:    CategoryConformance,
			Description: "Standalone partial propagates indentation cumulatively across recursive tree partials; missing partial is empty",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json", "--partials", "partials"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("Tree:\n  {{> node}}\n{{> does_not_exist}}Done\n")},
				{RelPath: "partials/node.mustache", Content: []byte("- {{name}}\n{{#children}}\n  {{> node}}\n{{/children}}\n")},
				{RelPath: "d.json", Content: []byte(`{"name":"root","children":[{"name":"c1","children":[{"name":"leaf","children":[]}]},{"name":"c2","children":[]}]}`)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("Tree:\n  - root\n    - c1\n      - leaf\n    - c2\nDone\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "syntax_unclosed_section",
			Category:    CategoryAdversarial,
			Description: "Unclosed {{#a}} section exits 1",
			Argv:        []string{"--template", "-", "--data", "d.json"},
			Fixtures:    []FixtureFile{{RelPath: "d.json", Content: []byte(`{"a":true}`)}},
			Stdin:       []byte("{{#a}}hello"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "syntax_mismatched_section",
			Category:    CategoryAdversarial,
			Description: "Mismatched {{#a}}{{/b}} exits 1",
			Argv:        []string{"--template", "-", "--data", "d.json"},
			Fixtures:    []FixtureFile{{RelPath: "d.json", Content: []byte(`{"a":true}`)}},
			Stdin:       []byte("{{#a}}hello{{/b}}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "syntax_unclosed_tag",
			Category:    CategoryAdversarial,
			Description: "Unclosed {{a tag exits 1",
			Argv:        []string{"--template", "-", "--data", "d.json"},
			Fixtures:    []FixtureFile{{RelPath: "d.json", Content: []byte(`{"a":1}`)}},
			Stdin:       []byte("hi {{a"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "syntax_bad_delimiter",
			Category:    CategoryAdversarial,
			Description: "Invalid {{=a=}} delimiter tag exits 1",
			Argv:        []string{"--template", "-", "--data", "d.json"},
			Fixtures:    []FixtureFile{{RelPath: "d.json", Content: []byte(`{}`)}},
			Stdin:       []byte("{{=a=}}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "partial_cycle_guard",
			Category:    CategoryAdversarial,
			Description: "Self-recursive partial exceeds --max-depth 16 cleanly with exit 1",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json", "--partials-json", "p.json", "--max-depth", "16"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: []byte("{{> loop}}")},
				{RelPath: "p.json", Content: []byte(`{"loop":"x{{> loop}}"}`)},
				{RelPath: "d.json", Content: []byte(`{}`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "partial_path_traversal_rejected",
			Category:    CategoryAdversarial,
			Description: "Partial name '../secret' is rejected with exit 1",
			Argv:        []string{"--template", "t.mustache", "--data", "d.json", "--partials", "partials"},
			Fixtures: []FixtureFile{
				{RelPath: "secret.mustache", Content: []byte("TOPSECRET")},
				{RelPath: "partials/ok.mustache", Content: []byte("ok")},
				{RelPath: "t.mustache", Content: []byte("{{> ../secret}}")},
				{RelPath: "d.json", Content: []byte(`{}`)},
			},
			Oracle: oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_both_stdin",
			Category:    CategoryAdversarial,
			Description: "Passing '-' for both --template and --data exits 2",
			Argv:        []string{"--template", "-", "--data", "-"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_render_50k_items",
			Category:    CategoryStress,
			Description: "Render 5,000 vs 50,000 items with sections, escaping, dotted lookups, and partial",
			Argv:        []string{"--template", "t.mustache", "--data", "-", "--partials-json", "p.json"},
			Fixtures: []FixtureFile{
				{RelPath: "t.mustache", Content: stressTmpl},
				{RelPath: "p.json", Content: stressPartials},
			},
			StdinGen:       genStressData(50_000),
			StdoutConsumer: verifyStressRender(50_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv: []string{"--template", "t.mustache", "--data", "-", "--partials-json", "p.json"},
					SmallFixtures: []FixtureFile{
						{RelPath: "t.mustache", Content: stressTmpl},
						{RelPath: "p.json", Content: stressPartials},
					},
					SmallStdinGen:       genStressData(5_000),
					SmallStdoutConsumer: verifyStressRender(5_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
