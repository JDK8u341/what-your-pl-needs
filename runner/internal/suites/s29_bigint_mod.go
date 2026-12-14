package suites

import (
	"bytes"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite29BigIntMod() ChallengeSuite {
	return ChallengeSuite{
		ID:              29,
		Slug:            "bigint-mod",
		Title:           "Multi-Limb Arbitrary-Precision BigInt & Modular Arithmetic",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-05", "DP-14"},
		Reuses:          []int{9, 12, 21},
		Cases:           buildCases29BigIntMod,
	}
}

func refBigParse(s string) *big.Int {
	n, ok := new(big.Int).SetString(s, 0)
	if !ok {
		panic("invalid big.Int literal in suite29: " + s)
	}
	return n
}

func refBigFormat(n *big.Int, hexMode bool) string {
	if n.Sign() == 0 {
		if hexMode {
			return "0x0"
		}
		return "0"
	}
	if !hexMode {
		return n.String()
	}
	if n.Sign() < 0 {
		return "-0x" + new(big.Int).Abs(n).Text(16)
	}
	return "0x" + n.Text(16)
}

func refEuclidDivMod(a, b *big.Int) (q, r *big.Int) {
	q = new(big.Int)
	r = new(big.Int)
	q.DivMod(a, b, r)
	return q, r
}

func refTruncDivMod(a, b *big.Int) (q, r *big.Int) {
	q = new(big.Int)
	r = new(big.Int)
	q.QuoRem(a, b, r)
	return q, r
}

func refPowMod(a, e, m *big.Int) *big.Int {
	if m.Cmp(big.NewInt(1)) == 0 {
		return big.NewInt(0)
	}
	if e.Sign() == 0 {
		return big.NewInt(1)
	}
	// Euclidean non-negative base mod m so negative bases work cleanly.
	_, base := refEuclidDivMod(a, m)
	return new(big.Int).Exp(base, e, m)
}

func refModInv(a, m *big.Int) *big.Int {
	if m.Cmp(big.NewInt(1)) == 0 {
		return big.NewInt(0)
	}
	_, aMod := refEuclidDivMod(a, m)
	inv := new(big.Int).ModInverse(aMod, m)
	if inv == nil {
		panic("refModInv called on non-coprime inputs")
	}
	return inv
}

func refBigGCD(a, b *big.Int) *big.Int {
	return new(big.Int).GCD(nil, nil, new(big.Int).Abs(a), new(big.Int).Abs(b))
}

func refParseRat(tok string) *big.Rat {
	if idx := strings.IndexByte(tok, '/'); idx >= 0 {
		n := refBigParse(tok[:idx])
		d := refBigParse(tok[idx+1:])
		return new(big.Rat).SetFrac(n, d)
	}
	return new(big.Rat).SetInt(refBigParse(tok))
}

func refFormatRat(r *big.Rat) string {
	return r.Num().String() + "/" + r.Denom().String()
}

// refEvalBigScript evaluates a deterministic bigint-mod script (excluding egcd, which is verified
// algebraically via CustomFunc so any valid Bézout pair passes).
func refEvalBigScript(script string, hexMode bool) string {
	var out strings.Builder
	for _, rawLine := range strings.Split(script, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch f[0] {
		case "add":
			out.WriteString(refBigFormat(new(big.Int).Add(refBigParse(f[1]), refBigParse(f[2])), hexMode))
		case "sub":
			out.WriteString(refBigFormat(new(big.Int).Sub(refBigParse(f[1]), refBigParse(f[2])), hexMode))
		case "mul":
			out.WriteString(refBigFormat(new(big.Int).Mul(refBigParse(f[1]), refBigParse(f[2])), hexMode))
		case "divmod":
			q, r := refEuclidDivMod(refBigParse(f[1]), refBigParse(f[2]))
			out.WriteString(refBigFormat(q, hexMode) + " " + refBigFormat(r, hexMode))
		case "tdivmod":
			q, r := refTruncDivMod(refBigParse(f[1]), refBigParse(f[2]))
			out.WriteString(refBigFormat(q, hexMode) + " " + refBigFormat(r, hexMode))
		case "gcd":
			out.WriteString(refBigFormat(refBigGCD(refBigParse(f[1]), refBigParse(f[2])), hexMode))
		case "modinv":
			out.WriteString(refBigFormat(refModInv(refBigParse(f[1]), refBigParse(f[2])), hexMode))
		case "powmod":
			out.WriteString(refBigFormat(refPowMod(refBigParse(f[1]), refBigParse(f[2]), refBigParse(f[3])), hexMode))
		case "rat":
			r1 := refParseRat(f[2])
			r2 := refParseRat(f[3])
			res := new(big.Rat)
			switch f[1] {
			case "add":
				res.Add(r1, r2)
			case "sub":
				res.Sub(r1, r2)
			case "mul":
				res.Mul(r1, r2)
			case "div":
				res.Quo(r1, r2)
			default:
				panic("bad rat op: " + f[1])
			}
			out.WriteString(refFormatRat(res))
		default:
			panic("unsupported ref op: " + f[0])
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func makeDeterministicDigits(seed uint64, digits int) string {
	b := make([]byte, digits)
	s := seed
	for i := 0; i < digits; i++ {
		s ^= s << 13
		s ^= s >> 7
		s ^= s << 17
		d := byte(s % 10)
		if i == 0 && d == 0 {
			d = 7
		}
		b[i] = '0' + d
	}
	return string(b)
}

func makeDeterministicHex(seed uint64, hexDigits int) string {
	const hexChars = "0123456789abcdef"
	b := make([]byte, hexDigits)
	s := seed
	for i := 0; i < hexDigits; i++ {
		s ^= s << 13
		s ^= s >> 7
		s ^= s << 17
		idx := s & 15
		if i == 0 && idx < 8 {
			idx |= 8 // guarantee top bit is set for exact bit-width
		}
		b[i] = hexChars[idx]
	}
	return "0x" + string(b)
}

func buildBigBatchScript(totalCmds int) (script []byte, expected []byte) {
	var in bytes.Buffer
	var out bytes.Buffer
	for i := 0; i < totalCmds; i++ {
		seed := uint64(0x517CC1B727220A95) + uint64(i)*0x9E3779B97F4A7C15
		// 512-bit = 128 hex digits
		aHex := makeDeterministicHex(seed, 128)
		bHex := makeDeterministicHex(seed^0xA5A5A5A5A5A5A5A5, 128)
		a := refBigParse(aHex)
		b := refBigParse(bHex)
		switch i % 3 {
		case 0:
			fmt.Fprintf(&in, "mul %s %s\n", aHex, bHex)
			out.WriteString(new(big.Int).Mul(a, b).String())
			out.WriteByte('\n')
		case 1:
			// 1024-bit / 512-bit divmod
			uHex := makeDeterministicHex(seed^0x123456789ABCDEF0, 256)
			u := refBigParse(uHex)
			fmt.Fprintf(&in, "divmod %s %s\n", uHex, bHex)
			q, r := refEuclidDivMod(u, b)
			out.WriteString(q.String() + " " + r.String() + "\n")
		case 2:
			// 512-bit powmod with 128-bit exponent (fast across both native & interpreted PLs)
			eHex := makeDeterministicHex(seed^0xFEDCBA9876543210, 32)
			mHex := makeDeterministicHex(seed^0x0F0F0F0F0F0F0F0F, 128)
			e := refBigParse(eHex)
			m := refBigParse(mHex)
			fmt.Fprintf(&in, "powmod %s %s %s\n", aHex, eHex, mHex)
			out.WriteString(refPowMod(a, e, m).String())
			out.WriteByte('\n')
		}
	}
	return in.Bytes(), out.Bytes()
}

func buildCases29BigIntMod() []TestCase {
	// 1. Smoke script: basic ops, comments, blank lines, hex input
	smokeScript := strings.Join([]string{
		"# Smoke test with comments and blank lines",
		"",
		"add 123456789012345678901234567890 987654321098765432109876543210",
		"sub 100 250",
		"sub -42 -42",
		"mul -0x10 0x20",
		"divmod -7 3",
		"tdivmod -7 3",
		"gcd 48 18",
		"modinv 3 11",
		"powmod 2 10 1000",
		"powmod -2 3 5",
		"powmod 0 0 7",
		"powmod 999 123 1",
		"rat add 1/6 1/3",
	}, "\n") + "\n"
	wantSmokeDec := refEvalBigScript(smokeScript, false)

	// Hex output script (integer ops only)
	hexScript := strings.Join([]string{
		"add 0x0 0x0",
		"sub 0x10 0x25",
		"mul 0xFFFFFFFF 0xFFFFFFFF",
		"divmod -0x7 0x3",
		"tdivmod -0x7 0x3",
		"gcd -0x30 0x12",
		"modinv 0x3 0xB",
		"powmod 0x2 0x20 0x10001",
	}, "\n") + "\n"
	wantHexOut := refEvalBigScript(hexScript, true)

	// 2. Conformance: limb boundaries, Poly1305 & Curve25519 primes, Euclidean vs truncated signed divmod, -0 normalization
	p1305 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 130), big.NewInt(5))
	p25519 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	limbScript := strings.Join([]string{
		"add 4294967295 1",
		"sub 4294967296 1",
		"add 9223372036854775807 1",
		"sub -9223372036854775808 1",
		"add 18446744073709551615 1",
		"mul 0 -99999999999999999999999999",
		"sub 0 0",
		"divmod 0 -5",
		"tdivmod 0 -5",
		"divmod -7 3",
		"divmod -7 -3",
		"divmod 7 -3",
		"divmod -6 3",
		"divmod -6 -3",
		"tdivmod -7 3",
		"tdivmod -7 -3",
		"tdivmod 7 -3",
		"tdivmod -6 3",
		"tdivmod -6 -3",
		"gcd 0 0",
		"gcd -0 42",
		"gcd -1071 -462",
		"modinv 5 1",
		"modinv -3 11",
		// Poly1305 prime 2^130-5 & Curve25519 prime 2^255-19 Fermat little theorem checks!
		fmt.Sprintf("powmod 3 %s %s", new(big.Int).Sub(p1305, big.NewInt(1)).String(), p1305.String()),
		fmt.Sprintf("powmod 5 %s %s", new(big.Int).Sub(p25519, big.NewInt(1)).String(), p25519.String()),
		fmt.Sprintf("modinv 123456789012345678901234567890123456789 %s", p25519.String()),
	}, "\n") + "\n"
	wantLimbOut := refEvalBigScript(limbScript, false)

	// 3. Conformance: 2048-bit & 4096-bit mul, Knuth Algorithm D D3/D6 add-back triggers, powmod, modinv, and egcd
	bigA2048 := makeDeterministicHex(0x1111222233334444, 512)  // 2048-bit
	bigB2048 := makeDeterministicHex(0x5555666677778888, 512)  // 2048-bit
	bigA4096 := makeDeterministicHex(0x9999AAAABBBBCCCC, 1024) // 4096-bit
	bigB4096 := makeDeterministicHex(0xDDDDEEEEFFFF0123, 512)  // 2048-bit divisor
	// Exact Knuth TAOCP Algorithm D Step D6 add-back trigger for base 2^32 (and 64-bit scaled version):
	// u = 0x7fffffff_80000000_00000000_00000000, v = 0x80000000_00000000_ffffffff
	knuthD6U := "0x7fffffff800000000000000000000000"
	knuthD6V := "0x8000000000000000ffffffff"
	// And a 4096-bit scaled Knuth D6 trigger:
	knuthD6BigU := "0x7fffffff80000000" + strings.Repeat("0", 128)
	knuthD6BigV := "0x80000000" + strings.Repeat("0", 112) + "ffffffff"
	cryptoScript := strings.Join([]string{
		fmt.Sprintf("mul %s %s", bigA2048, bigB2048),
		fmt.Sprintf("divmod %s %s", bigA4096, bigB4096),
		fmt.Sprintf("tdivmod -%s %s", bigA4096, bigB4096),
		fmt.Sprintf("divmod %s %s", knuthD6U, knuthD6V),
		fmt.Sprintf("divmod %s %s", knuthD6BigU, knuthD6BigV),
		fmt.Sprintf("powmod %s %s %s", bigA2048, makeDeterministicHex(0xCAFEBABE, 64), bigB2048),
		fmt.Sprintf("modinv %s %s", bigA2048, p25519.String()),
	}, "\n") + "\n"
	wantCryptoOut := refEvalBigScript(cryptoScript, false)

	// Separate egcd pairs verified algebraically: g == gcd(|A|,|B|) >= 0 && A*x + B*y == g
	egcdPairs := [][2]string{
		{"0", "0"},
		{"0", "-42"},
		{"42", "0"},
		{"240", "46"},
		{"-240", "46"},
		{"240", "-46"},
		{"-240", "-46"},
		{bigA2048, p25519.String()},
		{"-" + bigA2048, bigB2048},
	}
	var egcdIn bytes.Buffer
	for _, p := range egcdPairs {
		fmt.Fprintf(&egcdIn, "egcd %s %s\n", p[0], p[1])
	}

	// 4. Conformance: exact rationals (negative denominators, huge GCD cancellation, bare ints, 0/1)
	hugeFactor := makeDeterministicDigits(0xFACEFEED, 120)
	hugeN1 := new(big.Int).Mul(big.NewInt(3), refBigParse(hugeFactor)).String()
	hugeD1 := new(big.Int).Mul(big.NewInt(7), refBigParse(hugeFactor)).String()
	hugeN2 := new(big.Int).Mul(big.NewInt(4), refBigParse(hugeFactor)).String()
	hugeD2 := new(big.Int).Mul(big.NewInt(7), refBigParse(hugeFactor)).String()
	ratScript := strings.Join([]string{
		"rat add 1/-2 1/2",
		"rat sub 3/-4 -5/-6",
		"rat mul -6/35 14/-9",
		"rat div 5 -10/3",
		"rat add 0/9 0/-7",
		fmt.Sprintf("rat add %s/%s %s/%s", hugeN1, hugeD1, hugeN2, hugeD2),
		fmt.Sprintf("rat mul %s/-%s -7/3", hugeN1, hugeD1),
	}, "\n") + "\n"
	wantRatOut := refEvalBigScript(ratScript, false)

	// 5. Gate 2 Stress A: 5,000-digit Karatsuba mul & Knuth Algorithm D divmod + two 2048-bit powmod ops
	d5000A := makeDeterministicDigits(0x1020304050607080, 5000)
	d5000B := makeDeterministicDigits(0x8070605040302010, 5000)
	d10000U := makeDeterministicDigits(0xA1B2C3D4E5F60718, 10000)
	d5000V := makeDeterministicDigits(0x1807F6E5D4C3B2A1, 5000)
	rsaBase1 := makeDeterministicHex(0x0123456789ABCDEF, 512)
	rsaExp1 := makeDeterministicHex(0xFEDCBA9876543210, 512)
	rsaMod1 := makeDeterministicHex(0x3141592653589793, 512)
	rsaBase2 := makeDeterministicHex(0x2718281828459045, 512)
	rsaExp2 := makeDeterministicHex(0x1414213562373095, 512)
	rsaMod2 := makeDeterministicHex(0x1618033988749895, 512)
	stress5kScript := strings.Join([]string{
		fmt.Sprintf("mul %s %s", d5000A, d5000B),
		fmt.Sprintf("divmod %s %s", d10000U, d5000V),
		fmt.Sprintf("powmod %s %s %s", rsaBase1, rsaExp1, rsaMod1),
		fmt.Sprintf("powmod %s %s %s", rsaBase2, rsaExp2, rsaMod2),
	}, "\n") + "\n"
	wantStress5k := refEvalBigScript(stress5kScript, false)

	// 6. Gate 2 Stress B: N=50 vs 10N=500 512-bit mul+divmod+powmod batch scaling
	smallBatchIn, smallBatchOut := buildBigBatchScript(50)
	largeBatchIn, largeBatchOut := buildBigBatchScript(500)

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "basic_ops_and_hex",
			Category:    CategorySmoke,
			Description: "Basic arithmetic, comments/blank lines, 0x hex inputs, and --hex canonical output",
			Argv:        []string{"eval"},
			Stdin:       []byte(smokeScript),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BasicOpsAndHex",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantSmokeDec)}).Verify(act); !res.Passed {
						res.Message = "decimal eval: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					hRes, err := act.Invoke([]string{"eval", "--hex"}, []byte(hexScript))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("--hex invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(wantHexOut)}).Verify(hRes); !res.Passed {
						res.Message = "--hex eval: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "decimal and --hex basic ops verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "limb_boundaries_and_signed_div",
			Category:    CategoryConformance,
			Description: "2^32/2^63/2^64 limb boundaries, Poly1305 (2^130-5) & Curve25519 (2^255-19) primes, Euclidean vs truncated signed divmod, and -0 normalization",
			Argv:        []string{"eval"},
			Stdin:       []byte(limbScript),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantLimbOut)},
		},
		{
			Name:        "crypto_scale_4096bit",
			Category:    CategoryConformance,
			Description: "2048/4096-bit mul, Knuth Algorithm D D6 add-back divmod, powmod, modinv (2^255-19), and algebraic egcd verification",
			Argv:        []string{"eval"},
			Stdin:       []byte(cryptoScript),
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CryptoScale4096AndEGCD",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(wantCryptoOut)}).Verify(act); !res.Passed {
						res.Message = "4096-bit arithmetic: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					egRes, err := act.Invoke([]string{"eval"}, egcdIn.Bytes())
					if err != nil || egRes.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd invoke failed: exit=%d err=%v stderr=%q", egRes.ExitCode, err, string(egRes.Stderr))}
					}
					lines := strings.Split(strings.TrimSuffix(string(egRes.Stdout), "\n"), "\n")
					if len(lines) != len(egcdPairs) {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd line count = %d, want %d", len(lines), len(egcdPairs))}
					}
					for i, pair := range egcdPairs {
						fields := strings.Fields(lines[i])
						if len(fields) != 3 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd[%d] expected 3 fields, got %q", i, lines[i])}
						}
						a := refBigParse(pair[0])
						b := refBigParse(pair[1])
						g, okG := new(big.Int).SetString(fields[0], 10)
						x, okX := new(big.Int).SetString(fields[1], 10)
						y, okY := new(big.Int).SetString(fields[2], 10)
						if !okG || !okX || !okY {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd[%d] invalid integer in %q", i, lines[i])}
						}
						if a.Sign() == 0 && b.Sign() == 0 {
							if lines[i] != "0 0 0" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd 0 0 = %q, want \"0 0 0\"", lines[i])}
							}
							continue
						}
						wantG := refBigGCD(a, b)
						if g.Cmp(wantG) != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd[%d] g=%s, want %s", i, g, wantG)}
						}
						lhs := new(big.Int).Add(new(big.Int).Mul(a, x), new(big.Int).Mul(b, y))
						if lhs.Cmp(g) != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("egcd[%d] Bezout identity failed: A*x + B*y != g", i)}
						}
					}
					return oracle.Result{Passed: true, Message: "4096-bit Knuth D6 + algebraic egcd verified"}
				},
			},
		},
		{
			Name:        "exact_rationals",
			Category:    CategoryConformance,
			Description: "Exact reduced rationals with negative denominators, 120-digit common-factor cancellation, bare integers, and 0/1",
			Argv:        []string{"eval"},
			Stdin:       []byte(ratScript),
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantRatOut)},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "math_errors_and_cli",
			Category:    CategoryAdversarial,
			Description: "Rejects divide-by-zero, negative exponent, non-positive modulus, non-coprime modinv, bad hex/rat (exit 1) and bad CLI (exit 2)",
			Argv:        []string{"eval"},
			Stdin:       []byte("divmod 1 0\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "MathErrorsAndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "divmod 1 0: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					badScripts := []struct {
						label string
						line  string
					}{
						{"tdivmod_zero", "tdivmod 1 0\n"},
						{"powmod_neg_exp", "powmod 2 -1 5\n"},
						{"powmod_zero_mod", "powmod 2 3 0\n"},
						{"powmod_neg_mod", "powmod 2 3 -5\n"},
						{"modinv_not_coprime", "modinv 6 9\n"},
						{"modinv_zero_mod", "modinv 3 0\n"},
						{"rat_zero_denom", "rat add 1/0 1/2\n"},
						{"rat_div_zero", "rat div 1/2 0/3\n"},
						{"invalid_hex", "add 0xGG 1\n"},
						{"unknown_op", "sqrt 16\n"},
					}
					for _, tc := range badScripts {
						r, err := act.Invoke([]string{"eval"}, []byte(tc.line))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					badCLI := []struct {
						label string
						argv  []string
					}{
						{"unknown_subcmd", []string{"calc"}},
						{"unknown_flag", []string{"eval", "--octal"}},
					}
					for _, tc := range badCLI {
						r, err := act.Invoke(tc.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 13 math & CLI error cases rejected"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_5000_digit_karatsuba_knuth",
			Category:    CategoryStress,
			Description: "5,000-digit Karatsuba mul + 10,000/5,000-digit Knuth Algorithm D divmod + two 2048-bit powmod ops (RSS <= M_base + 32 MiB, < 15s)",
			Argv:        []string{"eval"},
			Stdin:       []byte(stress5kScript),
			Timeout:     15 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantStress5k)},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:        "stress_batch_scaling",
			Category:    CategoryStress,
			Description: "Batch of N=50 vs 10N=500 512-bit mul/divmod/powmod commands (RSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"eval"},
			Stdin:       largeBatchIn,
			Timeout:     30 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: largeBatchOut},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"eval"},
					SmallStdin:   smallBatchIn,
					SmallTimeout: 15 * time.Second,
					SmallOracle:  oracle.ExactBytes{Expected: smallBatchOut},
					MaxRatio:     25.0,
				},
			},
		},
	}
}
