package suites

import (
	"bufio"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"io"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite22Checksum() ChallengeSuite {
	return ChallengeSuite{
		ID:              22,
		Slug:            "checksum",
		Title:           "Streaming IEEE CRC-32, Castagnoli CRC-32C & Adler-32",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-06"},
		Reuses:          []int{1, 12, 21},
		Cases:           buildCases22Checksum,
	}
}

func buildCases22Checksum() []TestCase {
	castTable := crc32.MakeTable(crc32.Castagnoli)

	// 20,000-byte binary blob crossing Adler-32 NMAX=5552 modulo boundary (~3.6x NMAX) & full 0x00..0xFF.
	blob20k := make([]byte, 20000)
	for i := range blob20k {
		blob20k[i] = byte((i*37 + 13) & 0xFF)
	}
	wantCRC32Blob := fmt.Sprintf("%08x  -\n", crc32.ChecksumIEEE(blob20k))
	wantCRC32CBlob := fmt.Sprintf("%08x  -\n", crc32.Checksum(blob20k, castTable))
	wantAdlerBlob := fmt.Sprintf("%08x  -\n", adler32.Checksum(blob20k))

	// Multi-file manifest fixtures.
	f1 := []byte("alpha payload\n")
	f2 := []byte{0x00, 0x01, 0x02, 0xFE, 0xFF}
	f3 := []byte("123456789")
	c1 := fmt.Sprintf("%08x", crc32.ChecksumIEEE(f1))
	c2 := fmt.Sprintf("%08x", crc32.ChecksumIEEE(f2))
	c3 := fmt.Sprintf("%08x", crc32.ChecksumIEEE(f3))
	manifestPass := fmt.Sprintf("# Comment line\n\n%s  a.bin\n%s  sub/b.bin\n%s  c.txt\n",
		c1, fmt.Sprintf("%08X", crc32.ChecksumIEEE(f2)), c3)
	manifestFail := fmt.Sprintf("%s  a.bin\n00000000  sub/b.bin\n%s  missing.bin\n", c1, c3)

	// 32 MiB deterministic streaming block (32 KiB * 1024 = 32 MiB).
	chunk32k := make([]byte, 32*1024)
	for i := range chunk32k {
		chunk32k[i] = byte((i*131 + (i >> 8)) & 0xFF)
	}
	computeStreamDigests := func(chunks int) (uint32, uint32, uint32) {
		hIEEE := crc32.NewIEEE()
		hCast := crc32.New(castTable)
		hAdl := adler32.New()
		for i := 0; i < chunks; i++ {
			_, _ = hIEEE.Write(chunk32k)
			_, _ = hCast.Write(chunk32k)
			_, _ = hAdl.Write(chunk32k)
		}
		return hIEEE.Sum32(), hCast.Sum32(), hAdl.Sum32()
	}
	ieee32MB, _, adler32MB := computeStreamDigests(1024)
	_, cast2MB, _ := computeStreamDigests(64)
	_, cast20MB, _ := computeStreamDigests(640)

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

	return []TestCase{
		{
			Name:        "smoke_crc32_canonical",
			Category:    CategorySmoke,
			Description: "IEEE CRC-32 of empty and '123456789' -> cbf43926",
			Argv:        []string{"sum", "--alg", "crc32"},
			Stdin:       []byte("123456789"),
			Oracle: oracle.CustomFunc{
				Label: "CRC32Canonical",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("cbf43926  -\n"), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					emptyAct, err := act.Invoke([]string{"sum", "--alg", "crc32"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte("00000000  -\n"), WantExit: 0}).Verify(emptyAct)
				},
			},
		},
		{
			Name:        "smoke_crc32c_canonical",
			Category:    CategorySmoke,
			Description: "Castagnoli CRC-32C of empty and '123456789' -> e3069283",
			Argv:        []string{"sum", "--alg", "crc32c"},
			Stdin:       []byte("123456789"),
			Oracle: oracle.CustomFunc{
				Label: "CRC32CCanonical",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("e3069283  -\n"), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					emptyAct, err := act.Invoke([]string{"sum", "--alg", "crc32c"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte("00000000  -\n"), WantExit: 0}).Verify(emptyAct)
				},
			},
		},
		{
			Name:        "smoke_adler32_canonical",
			Category:    CategorySmoke,
			Description: "Adler-32 of '', '123456789' (091e01de), and 'Wikipedia' (11e60398)",
			Argv:        []string{"sum", "--alg", "adler32"},
			Stdin:       []byte("123456789"),
			Oracle: oracle.CustomFunc{
				Label: "Adler32Canonical",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte("091e01de  -\n"), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					for _, tc := range []struct{ in, want string }{
						{"", "00000001  -\n"},
						{"Wikipedia", "11e60398  -\n"},
					} {
						sub, err := act.Invoke([]string{"sum", "--alg", "adler32"}, []byte(tc.in))
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := (oracle.ExactBytes{Expected: []byte(tc.want), WantExit: 0}).Verify(sub); !res.Passed {
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "all_bytes_and_nmax_crc32",
			Category:    CategoryConformance,
			Description: "20,000-byte full-range binary blob verified for IEEE CRC-32",
			Argv:        []string{"sum", "--alg", "crc32"},
			Stdin:       blob20k,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantCRC32Blob), WantExit: 0},
		},
		{
			Name:        "all_bytes_and_nmax_crc32c",
			Category:    CategoryConformance,
			Description: "20,000-byte full-range binary blob verified for Castagnoli CRC-32C",
			Argv:        []string{"sum", "--alg", "crc32c"},
			Stdin:       blob20k,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantCRC32CBlob), WantExit: 0},
		},
		{
			Name:        "all_bytes_and_nmax_adler32",
			Category:    CategoryConformance,
			Description: "20,000-byte binary blob crossing Adler-32 NMAX=5552 deferred modulo boundary",
			Argv:        []string{"sum", "--alg", "adler32"},
			Stdin:       blob20k,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantAdlerBlob), WantExit: 0},
		},
		{
			Name:        "multi_file_sum",
			Category:    CategoryConformance,
			Description: "sum across 3 files preserves exact path arguments and two-space separator",
			Argv:        []string{"sum", "--alg", "crc32", "a.bin", "sub/b.bin", "c.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.bin", Content: f1},
				{RelPath: "sub/b.bin", Content: f2},
				{RelPath: "c.txt", Content: f3},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte(fmt.Sprintf("%s  a.bin\n%s  sub/b.bin\n%s  c.txt\n", c1, c2, c3)),
				WantExit: 0,
			},
		},
		{
			Name:        "manifest_check_pass",
			Category:    CategoryConformance,
			Description: "check accepts uppercase/lowercase hex digests and skips comments/blank lines",
			Argv:        []string{"check", "--alg", "crc32", "sums.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.bin", Content: f1},
				{RelPath: "sub/b.bin", Content: f2},
				{RelPath: "c.txt", Content: f3},
				{RelPath: "sums.txt", Content: []byte(manifestPass)},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("a.bin: OK\nsub/b.bin: OK\nc.txt: OK\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "manifest_check_corrupt_and_missing",
			Category:    CategoryAdversarial,
			Description: "check reports OK, FAILED, and MISSING and exits 1 with stderr summary",
			Argv:        []string{"check", "--alg", "crc32", "bad.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.bin", Content: f1},
				{RelPath: "sub/b.bin", Content: f2},
				{RelPath: "bad.txt", Content: []byte(manifestFail)},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExactBytes{
						Expected: []byte("a.bin: OK\nsub/b.bin: FAILED\nmissing.bin: MISSING\n"),
						WantExit: 1,
					},
					oracle.ExitAndNonEmptyStderr{WantExit: 1},
				},
			},
		},
		{
			Name:        "manifest_malformed_line",
			Category:    CategoryAdversarial,
			Description: "Malformed manifest line exits 1",
			Argv:        []string{"check", "--alg", "crc32", "-"},
			Stdin:       []byte("nothex  file.bin\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_unknown_alg",
			Category:    CategoryAdversarial,
			Description: "Unknown --alg md5 exits 2",
			Argv:        []string{"sum", "--alg", "md5"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_stream_32mb_crc32",
			Category:    CategoryStress,
			Description: "32 MiB binary stream through IEEE CRC-32 in O(1) RAM",
			Argv:        []string{"sum", "--alg", "crc32"},
			StdinGen:    genChunks(1024),
			Oracle:      oracle.ExactBytes{Expected: []byte(fmt.Sprintf("%08x  -\n", ieee32MB)), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_stream_32mb_adler32",
			Category:    CategoryStress,
			Description: "32 MiB binary stream through Adler-32 in O(1) RAM",
			Argv:        []string{"sum", "--alg", "adler32"},
			StdinGen:    genChunks(1024),
			Oracle:      oracle.ExactBytes{Expected: []byte(fmt.Sprintf("%08x  -\n", adler32MB)), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_scaling_crc32c",
			Category:    CategoryStress,
			Description: "Table-driven CRC-32C scaling between N=2 MiB and 10N=20 MiB",
			Argv:        []string{"sum", "--alg", "crc32c"},
			StdinGen:    genChunks(640),
			Oracle:      oracle.ExactBytes{Expected: []byte(fmt.Sprintf("%08x  -\n", cast20MB)), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"sum", "--alg", "crc32c"},
					SmallStdinGen: genChunks(64),
					SmallOracle:   oracle.ExactBytes{Expected: []byte(fmt.Sprintf("%08x  -\n", cast2MB)), WantExit: 0},
					SmallTimeout:  30 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	}
}
