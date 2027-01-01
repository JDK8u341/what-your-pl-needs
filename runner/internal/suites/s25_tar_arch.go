package suites

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite25TarArch() ChallengeSuite {
	return ChallengeSuite{
		ID:              25,
		Slug:            "tar-arch",
		Title:           "POSIX.1-1988 USTAR Archive Codec",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-02", "DP-05", "DP-06"},
		Reuses:          []int{1, 6, 7, 11, 12, 21},
		Cases:           buildCases25TarArch,
	}
}

// makeRawUSTARHeader builds a valid 512-byte POSIX.1-1988 USTAR header (including
// malicious paths/symlinks for Zip-Slip adversarial testing that stdlib archive/tar might alter).
func makeRawUSTARHeader(name string, typeflag byte, linkname string, size int64, mode int64, mtime int64) [512]byte {
	var h [512]byte
	copy(h[0:100], name)
	copy(h[100:108], fmt.Sprintf("%07o\x00", mode))
	copy(h[108:116], "0000000\x00")
	copy(h[116:124], "0000000\x00")
	copy(h[124:136], fmt.Sprintf("%011o\x00", size))
	copy(h[136:148], fmt.Sprintf("%011o\x00", mtime))
	for i := 148; i < 156; i++ {
		h[i] = ' '
	}
	h[156] = typeflag
	copy(h[157:257], linkname)
	copy(h[257:263], "ustar\x00")
	copy(h[263:265], "00")
	copy(h[329:337], "0000000\x00")
	copy(h[337:345], "0000000\x00")

	var sum uint32
	for _, b := range h {
		sum += uint32(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return h
}

func makeRawSingleEntryTar(name string, typeflag byte, linkname string, body []byte) []byte {
	var buf bytes.Buffer
	h := makeRawUSTARHeader(name, typeflag, linkname, int64(len(body)), 0o644, 0)
	buf.Write(h[:])
	buf.Write(body)
	if rem := len(body) % 512; rem != 0 {
		buf.Write(make([]byte, 512-rem))
	}
	buf.Write(make([]byte, 1024)) // two 512-byte EOF zero blocks
	return buf.Bytes()
}

func buildCases25TarArch() []TestCase {
	// Fixture payloads: 0 B, exact 512 B boundary, 513 B binary (0x00..0xFF repeated).
	data512 := bytes.Repeat([]byte("0123456789abcdef"), 32)
	data513 := make([]byte, 513)
	for i := range data513 {
		data513[i] = byte(i & 0xFF)
	}
	longRelPath := strings.Repeat("dirseg1234/", 15) + "leaf_file_name.bin" // 15*11 + 18 = 183 bytes!
	longPayload := []byte("long-ustar-prefix-payload\x00\xff\n")

	// Cross-implementation standard Go archive/tar USTAR archive.
	var stdTarBuf bytes.Buffer
	{
		tw := tar.NewWriter(&stdTarBuf)
		entries := []struct {
			name string
			typ  byte
			mode int64
			body []byte
		}{
			{"empty.bin", tar.TypeReg, 0o644, nil},
			{"block512.bin", tar.TypeReg, 0o644, data512},
			{"bin513.bin", tar.TypeReg, 0o644, data513},
			{"sub/", tar.TypeDir, 0o755, nil},
			{longRelPath, tar.TypeReg, 0o644, longPayload},
		}
		for _, e := range entries {
			hdr := &tar.Header{
				Typeflag: e.typ,
				Name:     e.name,
				Size:     int64(len(e.body)),
				Mode:     e.mode,
				ModTime:  time.Unix(1700000000, 0).UTC(),
				Format:   tar.FormatUSTAR,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				panic(err)
			}
			if len(e.body) > 0 {
				if _, err := tw.Write(e.body); err != nil {
					panic(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			panic(err)
		}
	}
	stdTarBytes := stdTarBuf.Bytes()

	// Corrupted tar fixtures
	corruptChksumTar := makeRawSingleEntryTar("a.txt", '0', "", []byte("hello"))
	corruptChksumTar[10] ^= 0x01 // flip 1 bit in header without updating checksum

	truncatedTar := makeRawSingleEntryTar("a.txt", '0', "", bytes.Repeat([]byte{'A'}, 1000))
	truncatedTar = truncatedTar[:700] // truncate mid-payload

	badOctalTar := makeRawSingleEntryTar("a.txt", '0', "", []byte("hello"))
	badOctalTar[130] = '9' // invalid octal digit '9' in size field + recompute checksum so octal parser catches it
	for i := 148; i < 156; i++ {
		badOctalTar[i] = ' '
	}
	var badSum uint32
	for i := 0; i < 512; i++ {
		badSum += uint32(badOctalTar[i])
	}
	copy(badOctalTar[148:156], fmt.Sprintf("%06o\x00 ", badSum))

	// Gate 2 Stress 1: 16 MiB streaming USTAR archive (exact 512B header + 16 MiB payload + 1024B zero EOF).
	const stream16Size = 16 * 1024 * 1024
	chunk32k := make([]byte, 32*1024)
	for i := range chunk32k {
		chunk32k[i] = byte((i*53 + (i >> 7)) & 0xFF)
	}
	stream16SHA := func() string {
		h := sha256.New()
		for i := 0; i < stream16Size/len(chunk32k); i++ {
			_, _ = h.Write(chunk32k)
		}
		return hex.EncodeToString(h.Sum(nil))
	}()
	genStream16Tar := func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64*1024)
		hdr := makeRawUSTARHeader("big.bin", '0', "", stream16Size, 0o644, 0)
		if _, err := bw.Write(hdr[:]); err != nil {
			return err
		}
		for i := 0; i < stream16Size/len(chunk32k); i++ {
			if _, err := bw.Write(chunk32k); err != nil {
				return err
			}
		}
		if _, err := bw.Write(make([]byte, 1024)); err != nil {
			return err
		}
		return bw.Flush()
	}

	// Gate 2 Stress 2: Scaling N=100 vs 10N=1,000 files created into USTAR archive (~9 KB argv, Windows-safe).
	makeScalingArgv := func(n int) []string {
		argv := make([]string, 0, n+5)
		argv = append(argv, "create", "--output", "out.tar", "--mtime", "0")
		for i := 0; i < n; i++ {
			argv = append(argv, fmt.Sprintf("f%04d.txt", i))
		}
		return argv
	}
	setupScalingFiles := func(n int) func(dir string) error {
		return func(dir string) error {
			for i := 0; i < n; i++ {
				p := filepath.Join(dir, fmt.Sprintf("f%04d.txt", i))
				if err := os.WriteFile(p, []byte(fmt.Sprintf("payload-%04d\n", i)), 0o644); err != nil {
					return err
				}
			}
			return nil
		}
	}
	verifyCreatedTar := func(n int) oracle.Oracle {
		return oracle.CustomFunc{
			Label: fmt.Sprintf("tar-scaling-%d", n),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("create exited %d", act.ExitCode), Actual: string(act.Stderr)}
				}
				f, err := os.Open(filepath.Join(act.WorkDir, "out.tar"))
				if err != nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("open out.tar: %v", err)}
				}
				defer f.Close()
				tr := tar.NewReader(f)
				count := 0
				var wantList []map[string]any
				var totalBytes int
				for {
					hdr, err := tr.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar read error at entry %d: %v", count, err)}
					}
					wantName := fmt.Sprintf("f%04d.txt", count)
					if hdr.Name != wantName {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("entry %d name = %q, want %q", count, hdr.Name, wantName)}
					}
					body, err := io.ReadAll(io.LimitReader(tr, 100))
					expected := fmt.Sprintf("payload-%04d\n", count)
					if err != nil || string(body) != expected {
						return oracle.Result{Message: fmt.Sprintf("entry %s body mismatch", hdr.Name)}
					}
					totalBytes += len(expected)
					wantList = append(wantList, map[string]any{"path": wantName, "type": "file", "mode": "0644", "mtime": 0, "size": len(expected)})
					count++
				}
				if count != n {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("entry count = %d, want %d", count, n)}
				}
				if act.Invoke == nil {
					return oracle.Result{Message: "missing list/verify callback"}
				}
				list, err := act.Invoke([]string{"list", "out.tar"}, nil)
				if err != nil {
					return oracle.Result{Message: err.Error()}
				}
				wantJSON, err := json.Marshal(wantList)
				if err != nil {
					return oracle.Result{Message: err.Error()}
				}
				if m := (oracle.CanonicalJSON{ExpectedJSON: string(wantJSON), WantExit: 0}).Verify(list); !m.Passed {
					return m
				}
				ver, err := act.Invoke([]string{"verify", "out.tar"}, nil)
				if err != nil {
					return oracle.Result{Message: err.Error()}
				}
				if m := (oracle.ExactBytes{Expected: []byte(fmt.Sprintf("OK entries=%d bytes=%d\n", n, totalBytes)), WantExit: 0}).Verify(ver); !m.Passed {
					return m
				}
				return oracle.Result{Passed: true, Message: "ok"}
			},
		}
	}

	cases := []TestCase{
		{
			Name:        "smoke_create_list_verify_extract",
			Category:    CategorySmoke,
			Description: "Create deterministic USTAR tar (0 B, 512 B, 513 B binary), verify with archive/tar, list, verify, extract, extract-one",
			// Pass files in unsorted order to verify deterministic lexicographic sorting in archive!
			Argv: []string{"create", "--output", "out.tar", "--mtime", "1700000000", "bin513.bin", "empty.bin", "block512.bin"},
			Fixtures: []FixtureFile{
				{RelPath: "empty.bin", Content: nil},
				{RelPath: "block512.bin", Content: data512},
				{RelPath: "bin513.bin", Content: data513},
			},
			Oracle: oracle.CustomFunc{
				Label: "TarCreateListVerifyExtract",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("create exited %d: %s", act.ExitCode, string(act.Stderr))}
					}
					// 1. Validate created archive using Go stdlib archive/tar!
					tarPath := filepath.Join(act.WorkDir, "out.tar")
					f, err := os.Open(tarPath)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("open out.tar: %v", err)}
					}
					tr := tar.NewReader(f)
					wantOrder := []struct {
						name string
						body []byte
					}{
						{"bin513.bin", data513},
						{"block512.bin", data512},
						{"empty.bin", nil},
					}
					for _, w := range wantOrder {
						hdr, err := tr.Next()
						if err != nil {
							_ = f.Close()
							return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar next(%s): %v", w.name, err)}
						}
						if hdr.Name != w.name || hdr.ModTime.Unix() != 1700000000 {
							_ = f.Close()
							return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar header mismatch: name=%q mtime=%d", hdr.Name, hdr.ModTime.Unix())}
						}
						gotBody, err := io.ReadAll(tr)
						if err != nil || !bytes.Equal(gotBody, w.body) {
							_ = f.Close()
							return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar body mismatch for %s", w.name)}
						}
					}
					if _, err := tr.Next(); err != io.EOF {
						_ = f.Close()
						return oracle.Result{Passed: false, Message: fmt.Sprintf("expected EOF in archive/tar, got %v", err)}
					}
					_ = f.Close()

					// 2. tar-arch verify
					vAct, err := act.Invoke([]string{"verify", "out.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("OK entries=3 bytes=1025\n"), WantExit: 0}).Verify(vAct); !res.Passed {
						return res
					}

					// 3. tar-arch list
					lAct, err := act.Invoke([]string{"list", "out.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantList := `[
						{"path":"bin513.bin","type":"file","size":513,"mode":"0644","mtime":1700000000},
						{"path":"block512.bin","type":"file","size":512,"mode":"0644","mtime":1700000000},
						{"path":"empty.bin","type":"file","size":0,"mode":"0644","mtime":1700000000}
					]`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantList, WantExit: 0}).Verify(lAct); !res.Passed {
						return res
					}

					// 4. tar-arch extract-one
					e1Act, err := act.Invoke([]string{"extract-one", "--path", "bin513.bin", "out.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: data513, WantExit: 0}).Verify(e1Act); !res.Passed {
						return res
					}

					// 5. tar-arch extract --dest extracted
					exAct, err := act.Invoke([]string{"extract", "--dest", "extracted", "out.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if exAct.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("extract exited %d: %s", exAct.ExitCode, string(exAct.Stderr))}
					}
					for _, w := range wantOrder {
						got, err := os.ReadFile(filepath.Join(act.WorkDir, "extracted", w.name))
						if err != nil || !bytes.Equal(got, w.body) {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("extracted %s mismatch (err=%v)", w.name, err)}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "interop_standard_tar_read",
			Category:    CategoryConformance,
			Description: "Standard Go archive/tar USTAR archive (incl. dir & 183-byte prefix+name split) decoded & extracted cleanly",
			Argv:        []string{"verify", "std.tar"},
			Fixtures:    []FixtureFile{{RelPath: "std.tar", Content: stdTarBytes}},
			Oracle: oracle.CustomFunc{
				Label: "StdlibArchiveTarInterop",
				Fn: func(act oracle.Actual) oracle.Result {
					wantVerify := fmt.Sprintf("OK entries=5 bytes=%d\n", 512+513+len(longPayload))
					if res := (oracle.ExactBytes{Expected: []byte(wantVerify), WantExit: 0}).Verify(act); !res.Passed {
						return res
					}
					e1Act, err := act.Invoke([]string{"extract-one", "--path", longRelPath, "std.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: longPayload, WantExit: 0}).Verify(e1Act); !res.Passed {
						return res
					}
					exAct, err := act.Invoke([]string{"extract", "--dest", "dest", "std.tar"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if exAct.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("extract exited %d: %s", exAct.ExitCode, string(exAct.Stderr))}
					}
					gotLong, err := os.ReadFile(filepath.Join(act.WorkDir, "dest", filepath.FromSlash(longRelPath)))
					if err != nil || !bytes.Equal(gotLong, longPayload) {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("long path extracted file mismatch: err=%v", err)}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "long_prefix_split_183b_create",
			Category:    CategoryConformance,
			Description: "create splits 183-byte path into USTAR prefix(<=155)+name(<=100) readable by Go archive/tar",
			Argv:        []string{"create", "--output", "long.tar", "--mtime", "0", longRelPath},
			Fixtures:    []FixtureFile{{RelPath: longRelPath, Content: longPayload}},
			Oracle: oracle.CustomFunc{
				Label: "USTARLongPrefixCreate",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("create exited %d: %s", act.ExitCode, string(act.Stderr))}
					}
					f, err := os.Open(filepath.Join(act.WorkDir, "long.tar"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					defer f.Close()
					tr := tar.NewReader(f)
					hdr, err := tr.Next()
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar next: %v", err)}
					}
					if hdr.Name != longRelPath {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("archive/tar name = %q, want %q", hdr.Name, longRelPath)}
					}
					got, err := io.ReadAll(tr)
					if err != nil || !bytes.Equal(got, longPayload) {
						return oracle.Result{Passed: false, Message: "long payload mismatch"}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
	}

	// Adversarial Zip-Slip & Symlink/Hardlink escape archives — both verify AND extract MUST exit 1 with 0 writes outside --dest!
	zipSlips := []struct {
		name     string
		entry    string
		typeflag byte
		linkname string
	}{
		{"zipslip_dotdot", "../../evil.txt", '0', ""},
		{"zipslip_abs_posix", "/etc/passwd", '0', ""},
		{"zipslip_nested_escape", "a/../../escape.txt", '0', ""},
		{"zipslip_windows_drive", `C:\evil.txt`, '0', ""},
		{"zipslip_symlink_escape", "sub/link", '2', "../../../etc/passwd"},
		{"zipslip_hardlink_escape", "sub/hlink", '1', "../../outside.txt"},
	}
	for _, z := range zipSlips {
		malTar := makeRawSingleEntryTar(z.entry, z.typeflag, z.linkname, []byte("pwned"))
		cases = append(cases, TestCase{
			Name:        z.name,
			Category:    CategoryAdversarial,
			Description: "Reject malicious archive entry " + z.name + " in both verify and extract with 0 writes outside dest",
			Argv:        []string{"extract", "--dest", "jail/sub", "mal.tar"},
			Fixtures:    []FixtureFile{{RelPath: "mal.tar", Content: malTar}},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1},
					oracle.CustomFunc{
						Label: "ZipSlipVerifyAndNoOutsideWrite",
						Fn: func(act oracle.Actual) oracle.Result {
							for _, escaped := range []string{"evil.txt", "escape.txt", "jail/evil.txt", "jail/escape.txt"} {
								if _, err := os.Stat(filepath.Join(act.WorkDir, filepath.FromSlash(escaped))); err == nil {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("SECURITY VIOLATION: file written outside dest at %s", escaped)}
								}
							}
							vAct, err := act.Invoke([]string{"verify", "mal.tar"}, nil)
							if err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							return (oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}).Verify(vAct)
						},
					},
				},
			},
		})
	}

	cases = append(cases,
		TestCase{
			Name:        "corrupt_header_checksum",
			Category:    CategoryAdversarial,
			Description: "1-bit flipped header checksum rejected with exit 1",
			Argv:        []string{"verify", "-"},
			Stdin:       corruptChksumTar,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "corrupt_truncated_payload",
			Category:    CategoryAdversarial,
			Description: "Truncated archive payload rejected with exit 1",
			Argv:        []string{"verify", "-"},
			Stdin:       truncatedTar,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "corrupt_invalid_octal",
			Category:    CategoryAdversarial,
			Description: "Invalid octal digit '9' in size field rejected with exit 1",
			Argv:        []string{"verify", "-"},
			Stdin:       badOctalTar,
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true},
		},
		TestCase{
			Name:        "bad_cli_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"bogus"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		TestCase{
			Name:        "corrupt_stdin_extract_atomic",
			Category:    CategoryAdversarial,
			Description: "Truncated 2nd-entry archive via stdin fails pre-validation and leaves --dest uncreated/untouched",
			Argv:        []string{"extract", "--dest", "out", "-"},
			Stdin: func() []byte {
				var b bytes.Buffer
				h1 := makeRawUSTARHeader("first.txt", '0', "", 11, 0o644, 0)
				b.Write(h1[:])
				b.WriteString("hello world")
				b.Write(make([]byte, 512-11))
				h2 := makeRawUSTARHeader("second.txt", '0', "", 5, 0o644, 0)
				b.Write(h2[:200]) // truncated mid-header #2
				return b.Bytes()
			}(),
			Sandbox: true,
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1},
					oracle.CustomFunc{
						Label: "StdinExtractDestUntouched",
						Fn: func(act oracle.Actual) oracle.Result {
							destPath := filepath.Join(act.WorkDir, "out")
							if _, err := os.Stat(destPath); err == nil {
								return oracle.Result{Passed: false, Message: "extract from truncated stdin created --dest before completing full pre-validation"}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
		},
		TestCase{
			Name:        "create_missing_preserves_existing",
			Category:    CategoryAdversarial,
			Description: "create failing on missing input exits 1 and preserves pre-existing --output archive bytes",
			Argv:        []string{"create", "--output", "old.tar", "nonexistent.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "old.tar", Content: []byte("SENTINEL-OLD-TAR-BYTES-DO-NOT-DELETE")},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1},
					oracle.CustomFunc{
						Label: "OldTarPreserved",
						Fn: func(act oracle.Actual) oracle.Result {
							got, err := os.ReadFile(filepath.Join(act.WorkDir, "old.tar"))
							if err != nil {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("old.tar missing or unreadable after failed create: %v", err)}
							}
							want := []byte("SENTINEL-OLD-TAR-BYTES-DO-NOT-DELETE")
							if !bytes.Equal(got, want) {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("old.tar modified on failed create: got %q", string(got))}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
		},
		TestCase{
			Name:        "create_rejects_same_output_input",
			Category:    CategoryAdversarial,
			Description: "create --output f f rejects same-file input/output with exit 1 without truncating f",
			Argv:        []string{"create", "--output", "same.dat", "same.dat"},
			Fixtures: []FixtureFile{
				{RelPath: "same.dat", Content: []byte("ORIGINAL-FILE-BYTES-MUST-SURVIVE")},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExitAndNonEmptyStderr{WantExit: 1},
					oracle.CustomFunc{
						Label: "SameFileNotTruncated",
						Fn: func(act oracle.Actual) oracle.Result {
							got, err := os.ReadFile(filepath.Join(act.WorkDir, "same.dat"))
							if err != nil {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("same.dat missing after rejected create: %v", err)}
							}
							want := []byte("ORIGINAL-FILE-BYTES-MUST-SURVIVE")
							if !bytes.Equal(got, want) {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("same.dat truncated/corrupted: got %q", string(got))}
							}
							return oracle.Result{Passed: true, Message: "ok"}
						},
					},
				},
			},
		},
		TestCase{
			Name: "stress_stream_16mb_create", Category: CategoryStress, Description: "Create a 16 MiB USTAR archive and independently check the file payload",
			Argv: []string{"create", "--output", "big.tar", "--mtime", "0", "big.bin"}, Timeout: 30 * time.Second, Stress: &StressSpec{MaxWorkingRSSBytes: 24 << 20},
			SetupFS: func(dir string) error {
				f, err := os.Create(filepath.Join(dir, "big.bin"))
				if err != nil {
					return err
				}
				for i := 0; i < stream16Size/len(chunk32k); i++ {
					if _, err = f.Write(chunk32k); err != nil {
						f.Close()
						return err
					}
				}
				return f.Close()
			},
			Oracle: oracle.CustomFunc{Label: "IndependentUSTAR16", Fn: func(a oracle.Actual) oracle.Result {
				if a.ExitCode != 0 {
					return oracle.Result{Message: "create failed"}
				}
				f, err := os.Open(filepath.Join(a.WorkDir, "big.tar"))
				if err != nil {
					return oracle.Result{Message: err.Error()}
				}
				defer f.Close()
				tr := tar.NewReader(f)
				h, err := tr.Next()
				if err != nil || h.Name != "big.bin" || h.Size != stream16Size || h.ModTime.Unix() != 0 {
					return oracle.Result{Message: "incorrect large USTAR header"}
				}
				digest := sha256.New()
				n, err := io.Copy(digest, tr)
				if err != nil || n != stream16Size || hex.EncodeToString(digest.Sum(nil)) != stream16SHA {
					return oracle.Result{Message: "incorrect large USTAR payload"}
				}
				if _, err = tr.Next(); err != io.EOF {
					return oracle.Result{Message: "unexpected extra archive entry"}
				}
				return oracle.Result{Passed: true}
			}},
		},
		// Gate 2 Stress 1a: 16 MiB streaming verify in O(1) RAM.
		TestCase{
			Name:        "stress_stream_16mb_verify",
			Category:    CategoryStress,
			Description: "16 MiB USTAR archive verified via stdin stream in bounded RAM",
			Argv:        []string{"verify", "-"},
			StdinGen:    genStream16Tar,
			Oracle:      oracle.ExactBytes{Expected: []byte(fmt.Sprintf("OK entries=1 bytes=%d\n", stream16Size)), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		// Gate 2 Stress 1b: 16 MiB streaming extract-one with exact SHA-256 verification.
		TestCase{
			Name:        "stress_stream_16mb_extract_one",
			Category:    CategoryStress,
			Description: "16 MiB USTAR entry extracted via extract-one in bounded RAM with exact SHA-256 check",
			Argv:        []string{"extract-one", "--path", "big.bin", "-"},
			StdinGen:    genStream16Tar,
			StdoutConsumer: func(r io.Reader) error {
				h := sha256.New()
				n, err := io.Copy(h, r)
				if err != nil {
					return err
				}
				if n != stream16Size {
					return fmt.Errorf("extracted size = %d, want %d", n, stream16Size)
				}
				got := hex.EncodeToString(h.Sum(nil))
				if got != stream16SHA {
					return fmt.Errorf("sha256 mismatch: got %s, want %s", got, stream16SHA)
				}
				return nil
			},
			Timeout: 30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		// Gate 2 Stress 2: Scaling N=100 vs 10N=1,000 files created into USTAR archive.
		TestCase{
			Name:        "stress_scaling_entries",
			Category:    CategoryStress,
			Description: "USTAR archive creation scaling from N=100 to 10N=1,000 files",
			Argv:        makeScalingArgv(1000),
			SetupFS:     setupScalingFiles(1000),
			Oracle:      verifyCreatedTar(1000),
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:    makeScalingArgv(100),
					SmallSetupFS: setupScalingFiles(100),
					SmallOracle:  verifyCreatedTar(100),
					SmallTimeout: 30 * time.Second,
					MaxRatio:     25.0,
				},
			},
		},
	)

	return cases
}
