package suites

import (
	"bufio"
	"bytes"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite21BinCodec() ChallengeSuite {
	return ChallengeSuite{
		ID:              21,
		Slug:            "bincodec",
		Title:           "RFC 4648 Base16/32/64 & Canonical Hexdump",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-02", "DP-05", "DP-06"},
		Reuses:          []int{1, 12},
		Cases:           buildCases21BinCodec,
	}
}

func buildCases21BinCodec() []TestCase {
	// All 7 RFC 4648 §10 test inputs across 4 algorithms = 28 official vectors (encode + decode).
	type vec struct {
		plain string
		enc   string
	}
	rfcSec10 := []struct {
		alg  string
		vecs []vec
	}{
		{
			alg: "hex",
			vecs: []vec{
				{"", ""},
				{"f", "66"},
				{"fo", "666F"},
				{"foo", "666F6F"},
				{"foob", "666F6F62"},
				{"fooba", "666F6F6261"},
				{"foobar", "666F6F626172"},
			},
		},
		{
			alg: "base32",
			vecs: []vec{
				{"", ""},
				{"f", "MY======"},
				{"fo", "MZXQ===="},
				{"foo", "MZXW6==="},
				{"foob", "MZXW6YQ="},
				{"fooba", "MZXW6YTB"},
				{"foobar", "MZXW6YTBOI======"},
			},
		},
		{
			alg: "base32hex",
			vecs: []vec{
				{"", ""},
				{"f", "CO======"},
				{"fo", "CPNG===="},
				{"foo", "CPNMU==="},
				{"foob", "CPNMUOG="},
				{"fooba", "CPNMUOJ1"},
				{"foobar", "CPNMUOJ1E8======"},
			},
		},
		{
			alg: "base64",
			vecs: []vec{
				{"", ""},
				{"f", "Zg=="},
				{"fo", "Zm8="},
				{"foo", "Zm9v"},
				{"foob", "Zm9vYg=="},
				{"fooba", "Zm9vYmE="},
				{"foobar", "Zm9vYmFy"},
			},
		},
	}

	// Full 0x00..0xFF sequence.
	all256 := make([]byte, 256)
	for i := 0; i < 256; i++ {
		all256[i] = byte(i)
	}
	all256B64 := base64.StdEncoding.EncodeToString(all256)
	all256B64WithWS := ""
	for i := 0; i < len(all256B64); i += 32 {
		end := i + 32
		if end > len(all256B64) {
			end = len(all256B64)
		}
		all256B64WithWS += " \t" + all256B64[i:end] + "\r\n"
	}

	// Hexdump W=16 multi-line fixture (37 bytes covering control, printable, DEL, high bytes).
	hexIn37 := make([]byte, 37)
	for i := 0; i < 37; i++ {
		hexIn37[i] = byte(i)
	}
	hexIn37[32] = 0x20
	hexIn37[33] = 0x7E
	hexIn37[34] = 0x7F
	hexIn37[35] = 0x80
	hexIn37[36] = 0xFF
	refHexdump := func(data []byte, width int) []byte {
		var out bytes.Buffer
		for off := 0; off < len(data); off += width {
			end := off + width
			if end > len(data) {
				end = len(data)
			}
			chunk := data[off:end]
			fmt.Fprintf(&out, "%08x  ", off)
			for i := 0; i < width; i++ {
				if i > 0 {
					out.WriteByte(' ')
				}
				if i < len(chunk) {
					fmt.Fprintf(&out, "%02x", chunk[i])
				} else {
					out.WriteString("  ")
				}
			}
			out.WriteString("  |")
			for _, b := range chunk {
				if b >= 0x20 && b <= 0x7E {
					out.WriteByte(b)
				} else {
					out.WriteByte('.')
				}
			}
			out.WriteString("|\n")
		}
		return out.Bytes()
	}

	// Streaming 16 MiB binary stress helpers (65,536 * 256B = 16 MiB).
	// Each 256-byte block is NOT a multiple of 3, so use 3*256 = 768-byte blocks (aligned to 3B for Base64).
	block768 := make([]byte, 768)
	for i := range block768 {
		block768[i] = byte(i & 0xFF)
	}
	block768B64 := []byte(base64.StdEncoding.EncodeToString(block768)) // exact 1024 bytes!

	// For Base32 scaling (aligned to 5B: 5*256 = 1280B -> 2048 Base32 chars!).
	block1280 := make([]byte, 1280)
	for i := range block1280 {
		block1280[i] = byte(i & 0xFF)
	}
	block1280B32 := []byte(base32.StdEncoding.EncodeToString(block1280)) // exact 2048 bytes!

	genRepeat := func(block []byte, reps int, tail []byte) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			for i := 0; i < reps; i++ {
				if _, err := bw.Write(block); err != nil {
					return err
				}
			}
			if _, err := bw.Write(tail); err != nil {
				return err
			}
			return bw.Flush()
		}
	}
	verifyRepeat := func(block []byte, reps int, tail []byte) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			buf := make([]byte, len(block))
			for i := 0; i < reps; i++ {
				if _, err := io.ReadFull(br, buf); err != nil {
					return fmt.Errorf("block %d: %w", i, err)
				}
				if !bytes.Equal(buf, block) {
					return fmt.Errorf("block %d mismatch", i)
				}
			}
			if _, err := io.ReadFull(br, buf[:len(tail)]); err != nil || !bytes.Equal(buf[:len(tail)], tail) {
				return fmt.Errorf("partial final block mismatch")
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("expected EOF after %d blocks, got err=%v", reps, err)
			}
			return nil
		}
	}

	cases := []TestCase{}

	// Smoke: All 28 RFC 4648 §10 vectors (encode + decode for hex, base32, base32hex, base64).
	for _, group := range rfcSec10 {
		g := group
		cases = append(cases, TestCase{
			Name:        "rfc4648_sec10_" + g.alg,
			Category:    CategorySmoke,
			Description: "All 7 RFC 4648 §10 encode & decode vectors for " + g.alg,
			Argv:        []string{"encode", "--alg", g.alg},
			Stdin:       []byte(g.vecs[len(g.vecs)-1].plain),
			Oracle: oracle.CustomFunc{
				Label: "RFC4648-" + g.alg,
				Fn: func(act oracle.Actual) oracle.Result {
					// Check the primary invocation ("foobar").
					if res := (oracle.ExactBytes{Expected: []byte(g.vecs[len(g.vecs)-1].enc), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "Invoke unavailable"}
					}
					for _, v := range g.vecs {
						encAct, err := act.Invoke([]string{"encode", "--alg", g.alg}, []byte(v.plain))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("encode %q invoke: %v", v.plain, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(v.enc), WantExit: 0}).Verify(encAct); !res.Passed {
							res.Message = fmt.Sprintf("encode %s %q: %s", g.alg, v.plain, res.Message)
							return res
						}
						decAct, err := act.Invoke([]string{"decode", "--alg", g.alg}, []byte(v.enc))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("decode %q invoke: %v", v.enc, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(v.plain), WantExit: 0}).Verify(decAct); !res.Passed {
							res.Message = fmt.Sprintf("decode %s %q: %s", g.alg, v.enc, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		})
	}

	// Conformance: base64url (+/- vs -/_) & --no-pad across all remainder lengths.
	urlPayload := []byte{0xFB, 0xEF, 0xFF, 0xFE, 0x00, 0x3F}
	urlStd := base64.StdEncoding.EncodeToString(urlPayload)
	urlSafe := base64.URLEncoding.EncodeToString(urlPayload)
	cases = append(cases,
		TestCase{
			Name:        "base64url_and_nopad",
			Category:    CategoryConformance,
			Description: "base64url emits -/_ instead of +/ and --no-pad round-trips across all mod 3 & mod 5 remainders",
			Argv:        []string{"encode", "--alg", "base64url"},
			Stdin:       urlPayload,
			Oracle: oracle.CustomFunc{
				Label: "Base64URLAndNoPad",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(urlSafe), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					if strings.ContainsAny(string(act.Stdout), "+/") || urlStd == urlSafe {
						return oracle.Result{Passed: false, Message: "base64url alphabet check failed"}
					}
					for n := 0; n <= 6; n++ {
						sample := all256[:n]
						for _, pair := range []struct {
							alg  string
							want string
						}{
							{"base64", base64.RawStdEncoding.EncodeToString(sample)},
							{"base64url", base64.RawURLEncoding.EncodeToString(sample)},
							{"base32", base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sample)},
							{"base32hex", base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(sample)},
						} {
							eAct, err := act.Invoke([]string{"encode", "--alg", pair.alg, "--no-pad"}, sample)
							if err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							if res := (oracle.ExactBytes{Expected: []byte(pair.want), WantExit: 0}).Verify(eAct); !res.Passed {
								res.Message = fmt.Sprintf("encode --no-pad %s len=%d: %s", pair.alg, n, res.Message)
								return res
							}
							dAct, err := act.Invoke([]string{"decode", "--alg", pair.alg, "--no-pad"}, []byte(pair.want))
							if err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							if res := (oracle.ExactBytes{Expected: sample, WantExit: 0}).Verify(dAct); !res.Passed {
								res.Message = fmt.Sprintf("decode --no-pad %s len=%d: %s", pair.alg, n, res.Message)
								return res
							}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		TestCase{
			Name:        "all_256_bytes_roundtrip",
			Category:    CategoryConformance,
			Description: "Full 0x00..0xFF byte sequence round-tripped through all 6 algorithms + --ignore-ws",
			Argv:        []string{"decode", "--alg", "base64", "--ignore-ws"},
			Stdin:       []byte(all256B64WithWS),
			Oracle: oracle.CustomFunc{
				Label: "All256RoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: all256, WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					algs := []struct {
						name string
						want string
					}{
						{"hex", strings.ToUpper(hex.EncodeToString(all256))},
						{"hex-lower", hex.EncodeToString(all256)},
						{"base32", base32.StdEncoding.EncodeToString(all256)},
						{"base32hex", base32.HexEncoding.EncodeToString(all256)},
						{"base64", base64.StdEncoding.EncodeToString(all256)},
						{"base64url", base64.URLEncoding.EncodeToString(all256)},
					}
					for _, a := range algs {
						eAct, err := act.Invoke([]string{"encode", "--alg", a.name}, all256)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(a.want), WantExit: 0}).Verify(eAct); !res.Passed {
							res.Message = fmt.Sprintf("encode %s: %s", a.name, res.Message)
							return res
						}
						dAct, err := act.Invoke([]string{"decode", "--alg", a.name}, []byte(a.want))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: all256, WantExit: 0}).Verify(dAct); !res.Passed {
							res.Message = fmt.Sprintf("decode %s: %s", a.name, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		TestCase{
			Name:        "hexdump_empty",
			Category:    CategoryConformance,
			Description: "hexdump on empty input emits 0 bytes",
			Argv:        []string{"hexdump"},
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		TestCase{
			Name:        "hexdump_width_8_spec_example",
			Category:    CategoryConformance,
			Description: "Exact SPEC.md hexdump --width 8 example",
			Argv:        []string{"hexdump", "--width", "8"},
			Stdin:       []byte{'H', 'i', 0x00, 0xFF, '!'},
			Oracle:      oracle.ExactBytes{Expected: []byte("00000000  48 69 00 ff 21           |Hi..!|\n"), WantExit: 0},
		},
		TestCase{
			Name:        "hexdump_width_16_multiline",
			Category:    CategoryConformance,
			Description: "Multi-line default width-16 hexdump with partial final line and non-printable dots",
			Argv:        []string{"hexdump"},
			Stdin:       hexIn37,
			Oracle:      oracle.ExactBytes{Expected: refHexdump(hexIn37, 16), WantExit: 0},
		},
	)

	// Adversarial: strict RFC 4648 §3.5 canonical pad-bit & syntax rejections.
	badDecodes := []struct {
		name string
		argv []string
		in   string
	}{
		{"b64_noncanonical_2char", []string{"decode", "--alg", "base64"}, "Zh=="},
		{"b64_noncanonical_3char", []string{"decode", "--alg", "base64"}, "Zm9="},
		{"b64_noncanonical_nopad", []string{"decode", "--alg", "base64", "--no-pad"}, "Zh"},
		{"b64_pad_in_nopad_mode", []string{"decode", "--alg", "base64", "--no-pad"}, "Zg=="},
		{"b64_midstream_pad", []string{"decode", "--alg", "base64"}, "Zg==Zg=="},
		{"b64_invalid_3pads", []string{"decode", "--alg", "base64"}, "X==="},
		{"b64_ws_without_flag", []string{"decode", "--alg", "base64"}, "Zg==\n"},
		{"b32_noncanonical_2char", []string{"decode", "--alg", "base32"}, "MN======"},
		{"b32_lowercase_rejected", []string{"decode", "--alg", "base32"}, "my======"},
		{"b32_invalid_2pads", []string{"decode", "--alg", "base32"}, "MZXW6Y=="},
		{"hex_odd_length", []string{"decode", "--alg", "hex"}, "abc"},
	}
	for _, b := range badDecodes {
		cases = append(cases, TestCase{
			Name:        "reject_" + b.name,
			Category:    CategoryAdversarial,
			Description: "Reject non-canonical/malformed " + b.name + " with exit 1",
			Argv:        b.argv,
			Stdin:       []byte(b.in),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		})
	}

	cases = append(cases,
		TestCase{
			Name:        "bad_cli_missing_alg",
			Category:    CategoryAdversarial,
			Description: "encode without --alg exits 2",
			Argv:        []string{"encode"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:        "bad_cli_unknown_alg",
			Category:    CategoryAdversarial,
			Description: "Unknown --alg base58 exits 2",
			Argv:        []string{"encode", "--alg", "base58"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:        "bad_cli_width_zero",
			Category:    CategoryAdversarial,
			Description: "hexdump --width 0 exits 2",
			Argv:        []string{"hexdump", "--width", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:        "missing_file_exits_1",
			Category:    CategoryAdversarial,
			Description: "Missing input file exits 1",
			Argv:        []string{"encode", "--alg", "hex", "no_such_file.bin"},
			Sandbox:     true,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		// Gate 2 Stress: 16 MiB streaming base64 encode (including final padded quantum)
		TestCase{
			Name:           "stress_stream_16mb_encode",
			Category:       CategoryStress,
			Description:    "16 MiB raw binary stream through base64 encode in O(1) RAM",
			Argv:           []string{"encode", "--alg", "base64"},
			StdinGen:       genRepeat(block768, (16<<20)/768, block768[:(16<<20)%768]),
			StdoutConsumer: verifyRepeat(block768B64, (16<<20)/768, []byte(base64.StdEncoding.EncodeToString(block768[:(16<<20)%768]))),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:           "stress_stream_16mb_decode",
			Category:       CategoryStress,
			Description:    "16 MiB raw binary payload decoded from base64 stream in O(1) RAM",
			Argv:           []string{"decode", "--alg", "base64"},
			StdinGen:       genRepeat(block768B64, (16<<20)/768, []byte(base64.StdEncoding.EncodeToString(block768[:(16<<20)%768]))),
			StdoutConsumer: verifyRepeat(block768, (16<<20)/768, block768[:(16<<20)%768]),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:           "stress_scaling_base32",
			Category:       CategoryStress,
			Description:    "Linear scaling ratio between N=1 MiB and 10N=10 MiB base32 encode",
			Argv:           []string{"encode", "--alg", "base32"},
			StdinGen:       genRepeat(block1280, 8192, nil), // 10 MiB exact!
			StdoutConsumer: verifyRepeat(block1280B32, 8192, nil),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{

				Scaling: &ScalingSpec{
					SmallArgv:           []string{"encode", "--alg", "base32"},
					SmallStdinGen:       genRepeat(block1280, 819, block1280[:(1<<20)%1280]), // exactly 1 MiB
					SmallStdoutConsumer: verifyRepeat(block1280B32, 819, []byte(base32.StdEncoding.EncodeToString(block1280[:(1<<20)%1280]))),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
		TestCase{
			Name: "stress_scaling_base64_decode", Category: CategoryStress,
			Description: "Decode a 1 MiB vs 10 MiB raw payload from base64",
			Argv:        []string{"decode", "--alg", "base64"}, Timeout: 30 * time.Second,
			StdinGen:       genRepeat(block768B64, (10<<20)/768, []byte(base64.StdEncoding.EncodeToString(block768[:(10<<20)%768]))),
			StdoutConsumer: verifyRepeat(block768, (10<<20)/768, block768[:(10<<20)%768]),
			Stress: &StressSpec{Scaling: &ScalingSpec{
				SmallArgv: []string{"decode", "--alg", "base64"}, SmallTimeout: 30 * time.Second, MaxRatio: 25,
				SmallStdinGen:       genRepeat(block768B64, (1<<20)/768, []byte(base64.StdEncoding.EncodeToString(block768[:(1<<20)%768]))),
				SmallStdoutConsumer: verifyRepeat(block768, (1<<20)/768, block768[:(1<<20)%768]),
			}},
		},
	)

	return cases
}
