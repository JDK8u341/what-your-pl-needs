package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite11JSONCodec() ChallengeSuite {
	return ChallengeSuite{
		ID:              11,
		Slug:            "jsoncodec",
		Title:           "Strict RFC 8259 JSON Codec & RFC 8785 JCS Canonicalizer",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-02", "DP-03", "DP-14"},
		Reuses:          []int{1, 2, 5, 6, 9},
		Cases:           buildCases11JSONCodec,
	}
}

func buildCases11JSONCodec() []TestCase {
	smokeInput := []byte(`{
  "z": [true, false, null, "hi\n\"\\"],
  "a": { "empty_arr": [], "empty_obj": {}, "n": 42 }
}`)
	smokeMinified := []byte("{\"a\":{\"empty_arr\":[],\"empty_obj\":{},\"n\":42},\"z\":[true,false,null,\"hi\\n\\\"\\\\\"]}\n")
	smokePretty := []byte("{\n" +
		"  \"a\": {\n" +
		"    \"empty_arr\": [],\n" +
		"    \"empty_obj\": {},\n" +
		"    \"n\": 42\n" +
		"  },\n" +
		"  \"z\": [\n" +
		"    true,\n" +
		"    false,\n" +
		"    null,\n" +
		"    \"hi\\n\\\"\\\\\"\n" +
		"  ]\n" +
		"}\n")

	// RFC 8785 §3.2.3 UTF-16 code-unit sort vector:
	// "\r"(0x000D) < "1"(0x0031) < "€"(0x20AC) < "😀"(0xD83D 0xDE00) < "\uE000"(0xE000) < "\uFB33"(0xFB33)
	jcsKeyInput := []byte("{\"\uFB33\":\"fb33\",\"\uE000\":\"e000\",\"\U0001F600\":\"emoji\",\"\u20AC\":\"euro\",\"1\":\"one\",\"\\r\":\"cr\"}")
	jcsKeyWant := []byte("{\"\\r\":\"cr\",\"1\":\"one\",\"\u20AC\":\"euro\",\"\U0001F600\":\"emoji\",\"\uE000\":\"e000\",\"\uFB33\":\"fb33\"}\n")

	// RFC 8785 §3.2.2.3 ES6 number serialization + §3.2.2.2 string escaping (unescaped '/')
	jcsNumInput := []byte(`{
		"a": -0,
		"b": -0.0,
		"c": 1e20,
		"d": 1e21,
		"e": 1e-6,
		"f": 1e-7,
		"g": 100.0,
		"h": 333333333.33333329,
		"i": 1E30,
		"j": 5e-324,
		"k": 4.50,
		"l": 1e00,
		"m": "a\/b\u0000\u001F\b\f\n\r\t\"\\"
	}`)
	jcsNumWant := []byte(`{"a":0,"b":0,"c":100000000000000000000,"d":1e+21,"e":0.000001,"f":1e-7,"g":100,"h":333333333.3333333,"i":1e+30,"j":5e-324,"k":4.5,"l":1,"m":"a/b\u0000\u001f\b\f\n\r\t\"\\"}` + "\n")

	// Deep nesting 2,500 levels (DP-03 explicit-stack proof)
	const deepN = 2500
	deepArr := []byte(strings.Repeat("[", deepN) + "1" + strings.Repeat("]", deepN))
	deepArrWant := append(append([]byte(nil), deepArr...), '\n')
	deepObj := []byte(strings.Repeat(`{"a":`, deepN) + "1" + strings.Repeat("}", deepN))
	deepObjWant := append(append([]byte(nil), deepObj...), '\n')

	// DoS 100,000 opening brackets (JSONTestSuite n_structure_100000_opening_arrays)
	dos100k := bytes.Repeat([]byte{'['}, 100_000)

	// Scaling stress: array of N=5,000 vs 10N=50,000 multi-field objects via canonical.
	genObjects := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			if err := bw.WriteByte('['); err != nil {
				return err
			}
			for i := 0; i < n; i++ {
				if i > 0 {
					if err := bw.WriteByte(','); err != nil {
						return err
					}
				}
				if _, err := fmt.Fprintf(bw, `{"z":%d,"a":"item_%06d","m":true,"b":[1,2.50,null]}`, i, i); err != nil {
					return err
				}
			}
			if _, err := bw.WriteString("]\n"); err != nil {
				return err
			}
			return bw.Flush()
		}
	}
	verifyCanonicalObjects := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			b, err := br.ReadByte()
			if err != nil || b != '[' {
				return fmt.Errorf("expected opening '[', got %q (err=%v)", b, err)
			}
			for i := 0; i < n; i++ {
				want := fmt.Sprintf(`{"a":"item_%06d","b":[1,2.5,null],"m":true,"z":%d}`, i, i)
				if i > 0 {
					want = "," + want
				}
				buf := make([]byte, len(want))
				if _, err := io.ReadFull(br, buf); err != nil {
					return fmt.Errorf("object %d read failed: %w", i, err)
				}
				if string(buf) != want {
					return fmt.Errorf("object %d mismatch: got %q, want %q", i, string(buf), want)
				}
			}
			tail, err := io.ReadAll(br)
			if err != nil {
				return err
			}
			if string(tail) != "]\n" {
				return fmt.Errorf("unexpected tail %q, want \"]\\n\"", string(tail))
			}
			return nil
		}
	}

	cases := []TestCase{
		{
			Name:        "smoke_validate",
			Category:    CategorySmoke,
			Description: "validate emits 0 bytes stdout and exits 0 on valid JSON",
			Argv:        []string{"validate"},
			Stdin:       smokeInput,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0, RequireEmptyStderr: true},
		},
		{
			Name:        "smoke_minify",
			Category:    CategorySmoke,
			Description: "minify outputs compact sorted single-line JSON + newline",
			Argv:        []string{"minify"},
			Stdin:       smokeInput,
			Oracle:      oracle.ExactBytes{Expected: smokeMinified, WantExit: 0},
		},
		{
			Name:        "smoke_pretty",
			Category:    CategorySmoke,
			Description: "pretty --indent 2 formats nested containers with inline empty []/{}",
			Argv:        []string{"pretty", "--indent", "2"},
			Stdin:       smokeInput,
			Oracle:      oracle.ExactBytes{Expected: smokePretty, WantExit: 0},
		},
		{
			Name:        "smoke_canonical",
			Category:    CategorySmoke,
			Description: "canonical emits compact JCS output",
			Argv:        []string{"canonical"},
			Stdin:       smokeInput,
			Oracle:      oracle.ExactBytes{Expected: smokeMinified, WantExit: 0},
		},
		{
			Name:        "jsontestsuite_y_valid",
			Category:    CategoryConformance,
			Description: "Curated JSONTestSuite y_* valid vectors including big raw int, escapes, and UTF-8",
			Argv:        []string{"minify"},
			Stdin:       []byte(" \t\r\n{\"raw_big\":123456789012345678901234567890,\"arr\":[[],{},0,-0,1e-5,\"\u6c49\u5b57\",\"\\b\\f\\n\\r\\t\\\"\\\\\\/\",\"\\u0041\"]}\r\n "),
			Oracle:      oracle.ExactBytes{Expected: []byte("{\"arr\":[[],{},0,-0,1e-5,\"\u6c49\u5b57\",\"\\b\\f\\n\\r\\t\\\"\\\\/\",\"A\"],\"raw_big\":123456789012345678901234567890}\n"), WantExit: 0},
		},
		{
			Name:        "surrogate_pair_valid",
			Category:    CategoryConformance,
			Description: "UTF-16 surrogate pair \\uD83D\\uDE00 decodes to 4-byte UTF-8 emoji",
			Argv:        []string{"canonical"},
			Stdin:       []byte(`"\uD83D\uDE00"`),
			Oracle:      oracle.ExactBytes{Expected: []byte("\"\U0001F600\"\n"), WantExit: 0},
		},
		{
			Name:        "rfc8785_jcs_utf16_key_sort",
			Category:    CategoryConformance,
			Description: "RFC 8785 §3.2.3 UTF-16 code-unit sort places astral U+1F600 before BMP U+E000/U+FB33",
			Argv:        []string{"canonical"},
			Stdin:       jcsKeyInput,
			Oracle:      oracle.ExactBytes{Expected: jcsKeyWant, WantExit: 0},
		},
		{
			Name:        "rfc8785_jcs_numbers_and_escapes",
			Category:    CategoryConformance,
			Description: "RFC 8785 §3.2.2.3 ES6 shortest round-trip numbers and §3.2.2.2 string escaping",
			Argv:        []string{"canonical"},
			Stdin:       jcsNumInput,
			Oracle:      oracle.ExactBytes{Expected: jcsNumWant, WantExit: 0},
		},
		{
			Name:        "duplicate_keys_last_wins",
			Category:    CategoryConformance,
			Description: "Duplicate object keys resolve deterministically with last-value-wins",
			Argv:        []string{"canonical"},
			Stdin:       []byte(`{"a":1,"b":2,"a":3}`),
			Oracle:      oracle.ExactBytes{Expected: []byte("{\"a\":3,\"b\":2}\n"), WantExit: 0},
		},
		{
			Name:        "nonfinite_valid_in_validate",
			Category:    CategoryAdversarial,
			Description: "1e400 is valid RFC 8259 syntax in validate",
			Argv:        []string{"validate"},
			Stdin:       []byte("1e400"),
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "nonfinite_rejected_in_canonical",
			Category:    CategoryAdversarial,
			Description: "1e400 overflows f64 to Inf and must be rejected in canonical",
			Argv:        []string{"canonical"},
			Stdin:       []byte("1e400"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "max_depth_enforced",
			Category:    CategoryAdversarial,
			Description: "--max-depth 2 rejects [[[1]]] cleanly with exit 1",
			Argv:        []string{"validate", "--max-depth", "2"},
			Stdin:       []byte("[[[1]]]"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_indent",
			Category:    CategoryAdversarial,
			Description: "pretty --indent 9 exits 2",
			Argv:        []string{"pretty", "--indent", "9"},
			Stdin:       []byte("{}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_indent_on_minify",
			Category:    CategoryAdversarial,
			Description: "Passing --indent to minify exits 2",
			Argv:        []string{"minify", "--indent", "2"},
			Stdin:       []byte("{}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
	}

	// Curated JSONTestSuite n_* invalid cases + lone surrogates + UTF-8 BOM.
	invalidCases := []struct {
		name  string
		input []byte
	}{
		{"invalid_empty", []byte("   \t\n")},
		{"invalid_leading_zero", []byte("01")},
		{"invalid_neg_leading_zero", []byte("-01")},
		{"invalid_plus_sign", []byte("+1")},
		{"invalid_leading_dot", []byte(".5")},
		{"invalid_trailing_dot", []byte("1.")},
		{"invalid_incomplete_exp", []byte("1e+")},
		{"invalid_nan_literal", []byte("NaN")},
		{"invalid_trailing_comma_arr", []byte("[1,2,]")},
		{"invalid_trailing_comma_obj", []byte(`{"a":1,}`)},
		{"invalid_single_quotes", []byte("'hello'")},
		{"invalid_unescaped_tab", []byte("\"a\tb\"")},
		{"invalid_unescaped_newline", []byte("\"a\nb\"")},
		{"invalid_escape_seq", []byte(`"\x20"`)},
		{"invalid_trailing_token", []byte("true false")},
		{"invalid_utf8_bom", []byte{0xEF, 0xBB, 0xBF, '{', '}'}},
		{"invalid_raw_utf8", []byte{'"', 0xC0, 0xAF, '"'}},
		{"invalid_lone_high_surrogate", []byte(`"\uD800"`)},
		{"invalid_lone_low_surrogate", []byte(`"\uDC00"`)},
		{"invalid_reversed_surrogates", []byte(`"\uDC00\uD800"`)},
	}
	for _, ic := range invalidCases {
		cases = append(cases, TestCase{
			Name:        ic.name,
			Category:    CategoryConformance,
			Description: "Reject invalid RFC 8259 JSON (" + ic.name + ") with exit 1",
			Argv:        []string{"validate"},
			Stdin:       ic.input,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		})
	}

	// Gate 2 Stress cases
	cases = append(cases,
		TestCase{
			Name:        "stress_deep_nesting_2500_arr",
			Category:    CategoryStress,
			Description: "2,500-deep nested array through canonical without stack overflow (DP-03)",
			Argv:        []string{"canonical"},
			Stdin:       deepArr,
			Oracle:      oracle.ExactBytes{Expected: deepArrWant, WantExit: 0},
			Timeout:     15 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
			},
		},
		TestCase{
			Name:        "stress_deep_nesting_2500_obj",
			Category:    CategoryStress,
			Description: "2,500-deep nested object through canonical without stack overflow (DP-03)",
			Argv:        []string{"canonical"},
			Stdin:       deepObj,
			Oracle:      oracle.ExactBytes{Expected: deepObjWant, WantExit: 0},
			Timeout:     15 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
			},
		},
		TestCase{
			Name:        "stress_dos_100k_brackets",
			Category:    CategoryStress,
			Description: "100,000 consecutive '[' rejected cleanly by max-depth guard without crashing",
			Argv:        []string{"validate"},
			Stdin:       dos100k,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     10 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
			},
		},
		TestCase{
			Name:           "stress_scaling_objects",
			Category:       CategoryStress,
			Description:    "Canonical serialization scaling over N=5,000 vs 10N=50,000 multi-field objects",
			Argv:           []string{"canonical"},
			StdinGen:       genObjects(50_000),
			StdoutConsumer: verifyCanonicalObjects(50_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 96 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"canonical"},
					SmallStdinGen:       genObjects(5_000),
					SmallStdoutConsumer: verifyCanonicalObjects(5_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	)

	return cases
}
