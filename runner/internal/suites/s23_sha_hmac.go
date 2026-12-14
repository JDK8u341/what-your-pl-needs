package suites

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite23SHAHMAC() ChallengeSuite {
	return ChallengeSuite{
		ID:              23,
		Slug:            "sha-hmac",
		Title:           "FIPS 180-4 SHA-256, RFC 4231 HMAC & RFC 5869 HKDF",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-06"},
		Reuses:          []int{1, 12, 21},
		Cases:           buildCases23SHAHMAC,
	}
}

func buildCases23SHAHMAC() []TestCase {
	shaHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	// RFC 4231 HMAC-SHA256 official Test Cases 1..7.
	type hmacCase struct {
		name   string
		keyHex string
		msg    []byte
		want   string
	}
	mustHex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			panic(err)
		}
		return b
	}
	rfc4231 := []hmacCase{
		{
			name:   "case1",
			keyHex: strings.Repeat("0b", 20),
			msg:    []byte("Hi There"),
			want:   "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7",
		},
		{
			name:   "case2_jefe",
			keyHex: hex.EncodeToString([]byte("Jefe")),
			msg:    []byte("what do ya want for nothing?"),
			want:   "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843",
		},
		{
			name:   "case3",
			keyHex: strings.Repeat("aa", 20),
			msg:    bytes.Repeat([]byte{0xdd}, 50),
			want:   "773ea91e36800e46854db8ebd09181a72959098b3ef8c122d9635514ced565fe",
		},
		{
			name:   "case4",
			keyHex: "0102030405060708090a0b0c0d0e0f10111213141516171819",
			msg:    bytes.Repeat([]byte{0xcd}, 50),
			want:   "82558a389a443c0ea4cc819899f2083a85f0faa3e578f8077a2e3ff46729665b",
		},
		{
			name:   "case5_truncated_full_sha256",
			keyHex: strings.Repeat("0c", 20),
			msg:    []byte("Test With Truncation"),
			want:   "a3b6167473100ee06e0c796c2955552b" + "9503160f37dc0c500000000000000000", // computed below via stdlib!
		},
		{
			name:   "case6_key_131B",
			keyHex: strings.Repeat("aa", 131),
			msg:    []byte("Test Using Larger Than Block-Size Key - Hash Key First"),
			want:   "60e431591ee0b67f0d8a26aacbf5b77f8e0bc6213728c5140546040f0ee37f54",
		},
		{
			name:   "case7_key_131B_long_msg",
			keyHex: strings.Repeat("aa", 131),
			msg:    []byte("This is a test using a larger than block-size key and a larger than block-size data. The key needs to be hashed before being used by the HMAC algorithm."),
			want:   "9b09ffa71b942fcb27635fbcd5b0e944bfdc63644f0713938a7f51535c3a35e2",
		},
	}
	// Compute exact full 32-byte Case 5 digest via Go stdlib crypto/hmac so it's 100% exact.
	{
		mac := hmac.New(sha256.New, mustHex(rfc4231[4].keyHex))
		mac.Write(rfc4231[4].msg)
		rfc4231[4].want = hex.EncodeToString(mac.Sum(nil))
	}

	// RFC 5869 Appendix A official HKDF-SHA256 Test Cases 1..3.
	type hkdfCase struct {
		name string
		ikm  string
		salt string
		info string
		len  int
		prk  string
		okm  string
	}
	rfc5869 := []hkdfCase{
		{
			name: "case1_basic",
			ikm:  "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
			salt: "000102030405060708090a0b0c",
			info: "f0f1f2f3f4f5f6f7f8f9",
			len:  42,
			prk:  "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5",
			okm:  "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865",
		},
		{
			name: "case2_long_82B",
			ikm:  "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f404142434445464748494a4b4c4d4e4f",
			salt: "606162636465666768696a6b6c6d6e6f707172737475767778797a7b7c7d7e7f808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a7a8a9aaabacadaeaf",
			info: "b0b1b2b3b4b5b6b7b8b9babbbcbdbebfc0c1c2c3c4c5c6c7c8c9cacbcccdcecfd0d1d2d3d4d5d6d7d8d9dadbdcdddedfe0e1e2e3e4e5e6e7e8e9eaebecedeeeff0f1f2f3f4f5f6f7f8f9fafbfcfdfeff",
			len:  82,
			prk:  "06a6b88c5853361a06104c9ceb35b45cef760014904671014a193f40c15fc244",
			okm:  "b11e398dc80327a1c8e7f78c596a49344f012eda2d4efad8a050cc4c19afa97c59045a99cac7827271cb41c65e590e09da3275600c2f09b8367793a9aca3db71cc30c58179ec3e87c14c01d5c1f3434f1d87",
		},
		{
			name: "case3_empty_salt_info",
			ikm:  "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
			salt: "",
			info: "",
			len:  42,
			prk:  "19ef24a32c717b167f33a91d6f648bdf96596776afdb6377ac434c1c293ccb04",
			okm:  "8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8",
		},
	}

	// Streaming 16 MiB SHA-256 stress helper (32 KiB * 512 = 16 MiB).
	chunk32k := make([]byte, 32*1024)
	for i := range chunk32k {
		chunk32k[i] = byte((i*73 + (i >> 6)) & 0xFF)
	}
	computeStreamSHA := func(chunks int) string {
		h := sha256.New()
		for i := 0; i < chunks; i++ {
			_, _ = h.Write(chunk32k)
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	sha16MB := computeStreamSHA(512)
	sha1MB := computeStreamSHA(32)
	sha10MB := computeStreamSHA(320)

	genChunks := func(chunks int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			for i := 0; i < chunks; i++ {
				if _, err := bw.Write(chunk32k); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}

	fA := []byte("hello world\n")
	fB := []byte("abc")
	hA := shaHex(fA)
	hB := shaHex(fB)

	return []TestCase{
		{
			Name:        "nist_sha256_basic",
			Category:    CategorySmoke,
			Description: "NIST FIPS 180-4 vectors: '', 'abc', and 56-byte 2-block spillover message",
			Argv:        []string{"sha256"},
			Stdin:       []byte("abc"),
			Oracle: oracle.CustomFunc{
				Label: "NIST-SHA256-Basic",
				Fn: func(act oracle.Actual) oracle.Result {
					vecs := []struct{ in, want string }{
						{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  -\n"},
						{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad  -\n"},
						{"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq", "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1  -\n"},
					}
					if res := (oracle.ExactBytes{Expected: []byte(vecs[1].want), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					for _, v := range []int{0, 2} {
						sub, err := act.Invoke([]string{"sha256"}, []byte(vecs[v].in))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(vecs[v].want), WantExit: 0}).Verify(sub); !res.Passed {
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "sha256_block_boundaries",
			Category:    CategoryConformance,
			Description: "Exact SHA-256 block-padding spillover boundaries (55, 56, 63, 64, 65, 119, 120 bytes)",
			Argv:        []string{"sha256"},
			Stdin:       bytes.Repeat([]byte{'a'}, 55),
			Oracle: oracle.CustomFunc{
				Label: "SHA256-Boundaries",
				Fn: func(act oracle.Actual) oracle.Result {
					for _, sz := range []int{55, 56, 63, 64, 65, 119, 120} {
						msg := bytes.Repeat([]byte{'a'}, sz)
						want := shaHex(msg) + "  -\n"
						sub, err := act.Invoke([]string{"sha256"}, msg)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(want), WantExit: 0}).Verify(sub); !res.Passed {
							res.Message = fmt.Sprintf("len=%d: %s", sz, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "sha256_million_a",
			Category:    CategoryConformance,
			Description: "NIST FIPS 180-4 1,000,000 'a' vector -> cdc76e5c...",
			Argv:        []string{"sha256"},
			StdinGen: func(w io.Writer) error {
				bw := bufio.NewWriterSize(w, 64*1024)
				chunk := bytes.Repeat([]byte{'a'}, 1000)
				for i := 0; i < 1000; i++ {
					if _, err := bw.Write(chunk); err != nil {
						return err
					}
				}
				return bw.Flush()
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0  -\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "rfc4231_hmac_cases_1_to_7",
			Category:    CategoryConformance,
			Description: "All 7 official RFC 4231 HMAC-SHA256 Test Cases (incl. 131-byte keys > block size)",
			Argv:        []string{"hmac", "--key-hex", rfc4231[0].keyHex},
			Stdin:       rfc4231[0].msg,
			Oracle: oracle.CustomFunc{
				Label: "RFC4231-HMAC",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(rfc4231[0].want + "\n"), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					for _, tc := range rfc4231[1:] {
						sub, err := act.Invoke([]string{"hmac", "--key-hex", tc.keyHex}, tc.msg)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(tc.want + "\n"), WantExit: 0}).Verify(sub); !res.Passed {
							res.Message = fmt.Sprintf("RFC4231 %s: %s", tc.name, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "rfc5869_hkdf_cases_1_to_3",
			Category:    CategoryConformance,
			Description: "All 3 official RFC 5869 Appendix A HKDF-SHA256 Test Cases verifying both prk and okm",
			Argv:        []string{"hkdf", "--ikm-hex", rfc5869[0].ikm, "--salt-hex", rfc5869[0].salt, "--info-hex", rfc5869[0].info, "--len", fmt.Sprintf("%d", rfc5869[0].len)},
			Oracle: oracle.CustomFunc{
				Label: "RFC5869-HKDF",
				Fn: func(act oracle.Actual) oracle.Result {
					want0 := fmt.Sprintf("prk=%s\nokm=%s\n", rfc5869[0].prk, rfc5869[0].okm)
					if res := (oracle.ExactBytes{Expected: []byte(want0), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					for _, tc := range rfc5869[1:] {
						argv := []string{"hkdf", "--ikm-hex", tc.ikm, "--len", fmt.Sprintf("%d", tc.len)}
						if tc.salt != "" {
							argv = append(argv, "--salt-hex", tc.salt)
						}
						if tc.info != "" {
							argv = append(argv, "--info-hex", tc.info)
						}
						sub, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						want := fmt.Sprintf("prk=%s\nokm=%s\n", tc.prk, tc.okm)
						if res := (oracle.ExactBytes{Expected: []byte(want), WantExit: 0}).Verify(sub); !res.Passed {
							res.Message = fmt.Sprintf("RFC5869 %s: %s", tc.name, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "verify_hmac_pass",
			Category:    CategoryConformance,
			Description: "verify-hmac prints OK and exits 0 on valid tag",
			Argv:        []string{"verify-hmac", "--key-hex", rfc4231[1].keyHex, "--tag-hex", rfc4231[1].want},
			Stdin:       rfc4231[1].msg,
			Oracle:      oracle.ExactBytes{Expected: []byte("OK\n"), WantExit: 0},
		},
		{
			Name:        "verify_hmac_1bit_tamper",
			Category:    CategoryAdversarial,
			Description: "verify-hmac rejects 1-bit flipped tag with empty stdout, stderr, and exit 1",
			Argv:        []string{"verify-hmac", "--key-hex", rfc4231[1].keyHex, "--tag-hex", rfc4231[1].want[:63] + "2"},
			Stdin:       rfc4231[1].msg,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		{
			Name:        "check_manifest_pass_and_fail",
			Category:    CategoryConformance,
			Description: "sha256 manifest check verifies OK entries and fails on mismatch/missing",
			Argv:        []string{"check", "good.sha256"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: fA},
				{RelPath: "b.txt", Content: fB},
				{RelPath: "good.sha256", Content: []byte(fmt.Sprintf("%s  a.txt\n%s  b.txt\n", hA, hB))},
				{RelPath: "bad.sha256", Content: []byte(fmt.Sprintf("%s  a.txt\n%s  b.txt\n", hA, strings.Repeat("00", 32)))},
			},
			Oracle: oracle.CustomFunc{
				Label: "SHA256Manifest",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("a.txt: OK\nb.txt: OK\n"), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					badAct, err := act.Invoke([]string{"check", "bad.sha256"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.AllOf{
						Oracles: []oracle.Oracle{
							oracle.ExactBytes{Expected: []byte("a.txt: OK\nb.txt: FAILED\n"), WantExit: 1},
							oracle.ExitAndNonEmptyStderr{WantExit: 1},
						},
					}).Verify(badAct)
				},
			},
		},
		{
			Name:        "hkdf_len_zero_rejected",
			Category:    CategoryAdversarial,
			Description: "hkdf --len 0 rejected with exit 1",
			Argv:        []string{"hkdf", "--ikm-hex", "0b0b", "--len", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "hkdf_len_8161_rejected",
			Category:    CategoryAdversarial,
			Description: "hkdf --len 8161 (> 255*32) rejected with exit 1",
			Argv:        []string{"hkdf", "--ikm-hex", "0b0b", "--len", "8161"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_invalid_hex",
			Category:    CategoryAdversarial,
			Description: "Invalid hex --key-hex zz exits 2",
			Argv:        []string{"hmac", "--key-hex", "zz"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_stream_16mb",
			Category:    CategoryStress,
			Description: "16 MiB binary stream through SHA-256 in O(1) RAM",
			Argv:        []string{"sha256"},
			StdinGen:    genChunks(512),
			Oracle:      oracle.ExactBytes{Expected: []byte(sha16MB + "  -\n"), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_scaling",
			Category:    CategoryStress,
			Description: "SHA-256 streaming scaling between N=1 MiB and 10N=10 MiB",
			Argv:        []string{"sha256"},
			StdinGen:    genChunks(320),
			Oracle:      oracle.ExactBytes{Expected: []byte(sha10MB + "  -\n"), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"sha256"},
					SmallStdinGen: genChunks(32),
					SmallOracle:   oracle.ExactBytes{Expected: []byte(sha1MB + "  -\n"), WantExit: 0},
					SmallTimeout:  30 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	}
}
