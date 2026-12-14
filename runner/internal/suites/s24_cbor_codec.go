package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite24CBORCodec() ChallengeSuite {
	return ChallengeSuite{
		ID:              24,
		Slug:            "cbor-codec",
		Title:           "RFC 8949 CBOR Binary Codec & IEEE-754 Float16/32/64",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-05", "DP-08"},
		Reuses:          []int{9, 11, 12, 21},
		Cases:           buildCases24CBORCodec,
	}
}

func buildCases24CBORCodec() []TestCase {
	// Smoke: 11 RFC 8949 Appendix A ints & strings packed into a single CBOR array (0x8b = len 11).
	appAHex := "8b" +
		"00" + // 0
		"17" + // 23
		"1818" + // 24
		"1a000f4240" + // 1000000
		"1bffffffffffffffff" + // 18446744073709551615
		"20" + // -1
		"3903e7" + // -1000
		"3bffffffffffffffff" + // -18446744073709551616
		"60" + // ""
		"6449455446" + // "IETF"
		"4401020304" // h'01020304'
	appAWant := `{"t":"array","v":[
		{"t":"uint","v":"0"},
		{"t":"uint","v":"23"},
		{"t":"uint","v":"24"},
		{"t":"uint","v":"1000000"},
		{"t":"uint","v":"18446744073709551615"},
		{"t":"nint","v":"-1"},
		{"t":"nint","v":"-1000"},
		{"t":"nint","v":"-18446744073709551616"},
		{"t":"text","v":""},
		{"t":"text","v":"IETF"},
		{"t":"bytes","v":"01020304"}
	]}`

	// Conformance 1: 11 RFC 8949 Appendix A float16/32/64 vectors in one CBOR array (0x8b).
	floatsHex := "8b" +
		"f90000" + // f16 +0.0
		"f98000" + // f16 -0.0
		"f93e00" + // f16 1.5
		"f97bff" + // f16 65504.0
		"f90001" + // f16 smallest subnormal 2^-24 = 5.960464477539063e-8
		"f9c400" + // f16 -4.0
		"f97c00" + // f16 +Infinity
		"f9fc00" + // f16 -Infinity
		"f97e00" + // f16 NaN
		"fa47c35000" + // f32 100000.0
		"fb3ff199999999999a" // f64 1.1

	type floatExpect struct {
		bits    int
		val     float64
		negZero bool
		isNaN   bool
	}
	wantFloats := []floatExpect{
		{16, 0.0, false, false},
		{16, 0.0, true, false},
		{16, 1.5, false, false},
		{16, 65504.0, false, false},
		{16, math.Ldexp(1, -24), false, false},
		{16, -4.0, false, false},
		{16, math.Inf(1), false, false},
		{16, math.Inf(-1), false, false},
		{16, math.NaN(), false, true},
		{32, 100000.0, false, false},
		{64, 1.1, false, false},
	}

	// Conformance 2: Indefinite containers, semantic tags, non-string map keys, simple values.
	// Array of 7 items (0x87):
	// 0: indefinite bytes 5f42010243030405ff -> bytes 0102030405
	// 1: indefinite text 7f657374726561646d696e67ff -> "streaming"
	// 2: nested indefinite array 9f018202039f0405ffff -> [1, [2,3], [4,5]]
	// 3: indefinite map bf61610161629f0203ffff -> {"a":1, "b":[2,3]}
	// 4: semantic tag 1 c11a514b67b0 -> tag 1, uint 1363896240
	// 5: non-string map a201020304 -> {1:2, 3:4}
	// 6: simple values [false, true, null, undefined, simple(16)] -> 85f4f5f6f7f0
	indefHex := "87" +
		"5f42010243030405ff" +
		"7f657374726561646d696e67ff" +
		"9f018202039f0405ffff" +
		"bf61610161629f0203ffff" +
		"c11a514b67b0" +
		"a201020304" +
		"85f4f5f6f7f0"
	indefWant := `{"t":"array","v":[
		{"t":"bytes","v":"0102030405"},
		{"t":"text","v":"streaming"},
		{"t":"array","v":[
			{"t":"uint","v":"1"},
			{"t":"array","v":[{"t":"uint","v":"2"},{"t":"uint","v":"3"}]},
			{"t":"array","v":[{"t":"uint","v":"4"},{"t":"uint","v":"5"}]}
		]},
		{"t":"map","v":[
			[{"t":"text","v":"a"},{"t":"uint","v":"1"}],
			[{"t":"text","v":"b"},{"t":"array","v":[{"t":"uint","v":"2"},{"t":"uint","v":"3"}]}]
		]},
		{"t":"tag","tag":"1","v":{"t":"uint","v":"1363896240"}},
		{"t":"map","v":[
			[{"t":"uint","v":"1"},{"t":"uint","v":"2"}],
			[{"t":"uint","v":"3"},{"t":"uint","v":"4"}]
		]},
		{"t":"array","v":[
			{"t":"bool","v":false},
			{"t":"bool","v":true},
			{"t":"null"},
			{"t":"undefined"},
			{"t":"simple","v":16}
		]}
	]}`

	// Conformance 3: RFC 8949 §4.2.1 canonical map key sorting (given in scrambled order!):
	// Keys: 10 (0a) < 100 (1864) < -1 (20) < "z" (617a) < "aa" (626161) < [100] (811864) < [-1] (8120) < false (f4)
	canonMapIn := `{"t":"map","v":[
		[{"t":"bool","v":false},{"t":"uint","v":"8"}],
		[{"t":"text","v":"aa"},{"t":"uint","v":"5"}],
		[{"t":"array","v":[{"t":"nint","v":"-1"}]},{"t":"uint","v":"7"}],
		[{"t":"uint","v":"100"},{"t":"uint","v":"2"}],
		[{"t":"text","v":"z"},{"t":"uint","v":"4"}],
		[{"t":"nint","v":"-1"},{"t":"uint","v":"3"}],
		[{"t":"array","v":[{"t":"uint","v":"100"}]},{"t":"uint","v":"6"}],
		[{"t":"uint","v":"10"},{"t":"uint","v":"1"}]
	]}`
	canonMapWantHex := "a8" +
		"0a01" +
		"186402" +
		"2003" +
		"617a04" +
		"62616105" +
		"81186406" +
		"812007" +
		"f408" + "\n"

	// Gate 2 Stress: N=2,000 vs 10N=20,000 mixed maps via encode --canonical.
	genTaggedMaps := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			_, _ = bw.WriteString(`{"t":"array","v":[`)
			for i := 0; i < n; i++ {
				if i > 0 {
					_ = bw.WriteByte(',')
				}
				_, _ = fmt.Fprintf(bw, `{"t":"map","v":[[{"t":"text","v":"z"},{"t":"uint","v":"%d"}],[{"t":"text","v":"a"},{"t":"text","v":"v%d"}],[{"t":"text","v":"ok"},{"t":"bool","v":true}]]}`, i, i)
			}
			_, _ = bw.WriteString("]}\n")
			return bw.Flush()
		}
	}
	verifyCBORArrayHeader := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			// Verify deterministic array head (0x99 <u16>) + non-empty exact byte length > n*15
			br := bufio.NewReaderSize(r, 64*1024)
			var hdr [3]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				return fmt.Errorf("read cbor array head: %w", err)
			}
			if hdr[0] != 0x99 {
				return fmt.Errorf("expected 2-byte array head 0x99, got 0x%02x", hdr[0])
			}
			gotN := (int(hdr[1]) << 8) | int(hdr[2])
			if gotN != n {
				return fmt.Errorf("array len = %d, want %d", gotN, n)
			}
			rest, err := io.Copy(io.Discard, br)
			if err != nil {
				return err
			}
			if rest < int64(n*10) {
				return fmt.Errorf("cbor payload unexpectedly short (%d bytes)", rest)
			}
			return nil
		}
	}

	cases := []TestCase{
		{
			Name:        "rfc8949_app_a_ints_strings",
			Category:    CategorySmoke,
			Description: "RFC 8949 Appendix A unsigned/negative 64-bit ints, strings, and bytes decode & encode round-trip",
			Argv:        []string{"decode", "--hex"},
			Stdin:       []byte(appAHex + "\n"),
			Oracle: oracle.CustomFunc{
				Label: "CBOR-AppA-RoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: appAWant, WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					encAct, err := act.Invoke([]string{"encode", "--hex", "--canonical"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte(appAHex + "\n"), WantExit: 0}).Verify(encAct)
				},
			},
		},
		{
			Name:        "rfc8949_float16_32_64",
			Category:    CategoryConformance,
			Description: "Manual bit-level IEEE-754 float16 (incl. subnormal 2^-24, -0.0, ±Inf, NaN), float32, and float64",
			Argv:        []string{"decode", "--hex"},
			Stdin:       []byte(floatsHex + "\n"),
			Oracle: oracle.CustomFunc{
				Label: "CBOR-Float16-32-64",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					var doc struct {
						T string `json:"t"`
						V []struct {
							T    string `json:"t"`
							Bits int    `json:"bits"`
							V    string `json:"v"`
						} `json:"v"`
					}
					if err := json.Unmarshal(act.Stdout, &doc); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("invalid json: %v", err), Actual: string(act.Stdout)}
					}
					if doc.T != "array" || len(doc.V) != len(wantFloats) {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("got %d floats, want %d", len(doc.V), len(wantFloats)), Actual: string(act.Stdout)}
					}
					for i, w := range wantFloats {
						g := doc.V[i]
						if g.T != "float" || g.Bits != w.bits {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = (%s, %d bits), want (float, %d bits)", i, g.T, g.Bits, w.bits)}
						}
						switch {
						case w.isNaN:
							if g.V != "NaN" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = %q, want NaN", i, g.V)}
							}
						case math.IsInf(w.val, 1):
							if g.V != "Infinity" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = %q, want Infinity", i, g.V)}
							}
						case math.IsInf(w.val, -1):
							if g.V != "-Infinity" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = %q, want -Infinity", i, g.V)}
							}
						case w.negZero:
							if g.V != "-0" && g.V != "-0.0" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = %q, want -0", i, g.V)}
							}
						default:
							f, err := strconv.ParseFloat(g.V, 64)
							if err != nil {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] unparseable %q: %v", i, g.V, err)}
							}
							if w.val == 0 && strings.HasPrefix(g.V, "-") {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] expected +0, got %q", i, g.V)}
							}
							tol := 1e-14 * math.Max(1.0, math.Abs(w.val))
							if math.Abs(f-w.val) > tol {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("float[%d] = %g, want %g", i, f, w.val)}
							}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "indefinite_tags_maps",
			Category:    CategoryConformance,
			Description: "Indefinite bytes/text/array/map, semantic tag 1, non-string map keys, and simple values",
			Argv:        []string{"decode", "--hex"},
			Stdin:       []byte(indefHex + "\n"),
			Oracle:      oracle.CanonicalJSON{ExpectedJSON: indefWant, WantExit: 0},
		},
		{
			Name:        "canonical_sec42_map_sort",
			Category:    CategoryConformance,
			Description: "RFC 8949 §4.2.1 bytewise deterministic map-key sorting",
			Argv:        []string{"encode", "--hex", "--canonical"},
			Stdin:       []byte(canonMapIn),
			Oracle:      oracle.ExactBytes{Expected: []byte(canonMapWantHex), WantExit: 0},
		},
		{
			Name:        "canonical_sec42_preferred_floats",
			Category:    CategoryConformance,
			Description: "RFC 8949 §4.2.1 shrinks f64 1.5 -> f93e00, -0 -> f98000, NaN -> f97e00",
			Argv:        []string{"encode", "--hex", "--canonical"},
			Stdin:       []byte(`{"t":"array","v":[{"t":"float","bits":64,"v":"1.5"},{"t":"float","bits":64,"v":"-0"},{"t":"float","bits":64,"v":"NaN"}]}`),
			Oracle:      oracle.ExactBytes{Expected: []byte("83f93e00f98000f97e00\n"), WantExit: 0},
		},
		{
			Name:        "from_json_to_json_roundtrip",
			Category:    CategoryConformance,
			Description: "from-json --hex -> to-json --hex preserves exact JSON semantics",
			Argv:        []string{"from-json", "--hex"},
			Stdin:       []byte(`{"b":[1,-5,1.5,true,false,null,"汉字"],"a":"ok"}`),
			Oracle: oracle.CustomFunc{
				Label: "CBOR-JSON-RoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("from-json exited %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					back, err := act.Invoke([]string{"to-json", "--hex"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.CanonicalJSON{
						ExpectedJSON: `{"a":"ok","b":[1,-5,1.5,true,false,null,"汉字"]}`,
						WantExit:     0,
					}).Verify(back)
				},
			},
		},
		{
			Name:        "to_json_rejects_non_json_cbor",
			Category:    CategoryAdversarial,
			Description: "to-json rejects CBOR byte string / undefined / non-string map keys with exit 1",
			Argv:        []string{"to-json", "--hex"},
			Stdin:       []byte("4401020304\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "canonical_rejects_duplicate_map_key",
			Category:    CategoryAdversarial,
			Description: "encode --canonical rejects duplicate map keys with exit 1",
			Argv:        []string{"encode", "--hex", "--canonical"},
			Stdin:       []byte(`{"t":"map","v":[[{"t":"text","v":"a"},{"t":"uint","v":"1"}],[{"t":"text","v":"a"},{"t":"uint","v":"2"}]]}`),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
	}

	// Adversarial malformed & length-bomb CBOR payloads (all must exit 1 with minimal RAM!).
	malformedHex := []struct {
		name string
		hex  string
	}{
		{"bomb_bytes_u64max", "5bffffffffffffffff"},
		{"bomb_text_u64max", "7bffffffffffffffff"},
		{"bomb_array_u64max", "9bffffffffffffffff"},
		{"bomb_map_u64max", "bbffffffffffffffff"},
		{"illformed_2b_simple_24", "f818"},
		{"reserved_ai_28", "1c"},
		{"bare_break_ff", "ff"},
		{"invalid_utf8_major3", "62c0af"},
		{"trailing_extra_byte", "0000"},
		{"odd_indefinite_map", "bf6161016162ff"},
		{"wrong_chunk_in_indef_bytes", "5f6161ff"},
	}
	for _, m := range malformedHex {
		cases = append(cases, TestCase{
			Name:        "reject_" + m.name,
			Category:    CategoryAdversarial,
			Description: "Reject malformed/DoS CBOR " + m.name + " with exit 1",
			Argv:        []string{"decode", "--hex"},
			Stdin:       []byte(m.hex + "\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		})
	}

	// Gate 2 Stress cases
	deep1000CBOR := bytes.Repeat([]byte{0x81}, 1000)
	deep1000CBOR = append(deep1000CBOR, 0x00)
	cases = append(cases,
		TestCase{
			Name:        "stress_dos_depth_1000",
			Category:    CategoryStress,
			Description: "1,000-deep nested CBOR array rejected cleanly by depth-512 guard without stack overflow",
			Argv:        []string{"decode"},
			Stdin:       deep1000CBOR,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
			Timeout:     10 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:           "stress_scaling_20k",
			Category:       CategoryStress,
			Description:    "Canonical CBOR encoding scaling from N=2,000 to 10N=20,000 mixed maps",
			Argv:           []string{"encode", "--canonical"},
			StdinGen:       genTaggedMaps(20_000),
			StdoutConsumer: verifyCBORArrayHeader(20_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 64 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"encode", "--canonical"},
					SmallStdinGen:       genTaggedMaps(2_000),
					SmallStdoutConsumer: verifyCBORArrayHeader(2_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	)

	return cases
}
