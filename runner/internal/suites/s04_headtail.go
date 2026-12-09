package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite04HeadTail() ChallengeSuite {
	return ChallengeSuite{
		ID:              4,
		Slug:            "headtail",
		Title:           "Multi-File Windowing & Ring-Buffer CLI",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-06", "DP-07"},
		Reuses:          []int{1, 2},
		Cases:           buildCases04HeadTail,
	}
}

func buildCases04HeadTail() []TestCase {
	var twentyLines bytes.Buffer
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&twentyLines, "line-%02d\n", i)
	}
	twentyBytes := twentyLines.Bytes()

	firstN := func(n int) []byte {
		var b bytes.Buffer
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "line-%02d\n", i)
		}
		return b.Bytes()
	}
	fromLine := func(k int) []byte {
		var b bytes.Buffer
		for i := k; i <= 20; i++ {
			fmt.Fprintf(&b, "line-%02d\n", i)
		}
		return b.Bytes()
	}

	// Binary fixture for -c byte mode (64 bytes containing NUL, 0xFF, CRLF)
	binPayload := make([]byte, 64)
	for i := range binPayload {
		binPayload[i] = byte(i * 7)
	}
	binPayload[5] = 0x00
	binPayload[10] = '\r'
	binPayload[11] = '\n'
	binPayload[50] = 0xFF
	binPayload[55] = 0x00

	// 50 MB streaming pipe for tail -n 20 (~1,000,000 lines of 50 bytes each = 50 MB)
	const (
		tailPipeLines = 1_000_000
		tailLinePad   = "-0123456789abcdefghijklmnopqrstuvwxyz01234\n" // 43 bytes; prefix "L%06d" = 7 bytes -> 50 bytes total
	)
	genTailPipe := func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64*1024)
		for i := 1; i <= tailPipeLines; i++ {
			if _, err := fmt.Fprintf(bw, "L%06d%s", i, tailLinePad); err != nil {
				return err
			}
		}
		return bw.Flush()
	}
	var wantLast20 bytes.Buffer
	for i := tailPipeLines - 19; i <= tailPipeLines; i++ {
		fmt.Fprintf(&wantLast20, "L%06d%s", i, tailLinePad)
	}

	// Last 4096 bytes of the exact same 50 MB stream:
	// 4096 bytes = last 82 lines (82*50 = 4100 bytes), take trailing 4096 bytes!
	var tailChunkBuf bytes.Buffer
	for i := tailPipeLines - 81; i <= tailPipeLines; i++ {
		fmt.Fprintf(&tailChunkBuf, "L%06d%s", i, tailLinePad)
	}
	wantLast4096 := tailChunkBuf.Bytes()[tailChunkBuf.Len()-4096:]

	// 1,200 sequential files FD-cleanup stress test (argv length ~12 KB, safe on Windows/Unix).
	const numFDFiles = 1200
	fdArgv := make([]string, 0, numFDFiles+3)
	fdArgv = append(fdArgv, "head", "-n", "1")
	var fdWant bytes.Buffer
	for i := 0; i < numFDFiles; i++ {
		name := fmt.Sprintf("f%04d.txt", i)
		fdArgv = append(fdArgv, name)
		if i > 0 {
			fdWant.WriteByte('\n')
		}
		fmt.Fprintf(&fdWant, "==> %s <==\nfirst-%04d\n", name, i)
	}
	fdWantBytes := fdWant.Bytes()

	return []TestCase{
		{
			Name:        "head_default_10",
			Category:    CategorySmoke,
			Description: "head without -n defaults to 10 lines",
			Argv:        []string{"head"},
			Stdin:       twentyBytes,
			Oracle:      oracle.ExactBytes{Expected: firstN(10), WantExit: 0},
		},
		{
			Name:        "head_n_3",
			Category:    CategorySmoke,
			Description: "head -n 3 emits exact first 3 lines",
			Argv:        []string{"head", "-n", "3"},
			Stdin:       twentyBytes,
			Oracle:      oracle.ExactBytes{Expected: firstN(3), WantExit: 0},
		},
		{
			Name:        "head_n_0",
			Category:    CategorySmoke,
			Description: "head -n 0 emits 0 bytes",
			Argv:        []string{"head", "-n", "0"},
			Stdin:       twentyBytes,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "tail_n_3_no_nl",
			Category:    CategorySmoke,
			Description: "tail -n 3 preserves missing trailing newline",
			Argv:        []string{"tail", "-n", "3"},
			Stdin:       []byte("a\nb\nc\nd"),
			Oracle:      oracle.ExactBytes{Expected: []byte("b\nc\nd"), WantExit: 0},
		},
		{
			Name:        "tail_n_plus_18",
			Category:    CategorySmoke,
			Description: "tail -n +18 streams from 1-based line 18 to EOF",
			Argv:        []string{"tail", "-n", "+18"},
			Stdin:       twentyBytes,
			Oracle:      oracle.ExactBytes{Expected: fromLine(18), WantExit: 0},
		},
		{
			Name:        "tail_n_plus_0",
			Category:    CategorySmoke,
			Description: "tail -n +0 starts at line 1",
			Argv:        []string{"tail", "-n", "+0"},
			Stdin:       []byte("x\ny\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("x\ny\n"), WantExit: 0},
		},
		{
			Name:        "tail_n_plus_1",
			Category:    CategorySmoke,
			Description: "tail -n +1 starts at line 1 and emits all lines",
			Argv:        []string{"tail", "-n", "+1"},
			Stdin:       []byte("x\ny\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("x\ny\n"), WantExit: 0},
		},
		{
			Name:        "tail_n_0",
			Category:    CategorySmoke,
			Description: "tail -n 0 emits 0 bytes",
			Argv:        []string{"tail", "-n", "0"},
			Stdin:       twentyBytes,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "byte_mode_head_binary",
			Category:    CategoryConformance,
			Description: "head -c 13 on binary file preserves NUL, CRLF, and high bytes",
			Argv:        []string{"head", "-c", "13", "bin.dat"},
			Fixtures:    []FixtureFile{{RelPath: "bin.dat", Content: binPayload}},
			Oracle:      oracle.ExactBytes{Expected: binPayload[:13], WantExit: 0},
		},
		{
			Name:        "byte_mode_tail_binary",
			Category:    CategoryConformance,
			Description: "tail -c 17 on binary file preserves NUL, 0xFF, and exact tail bytes",
			Argv:        []string{"tail", "-c", "17", "bin.dat"},
			Fixtures:    []FixtureFile{{RelPath: "bin.dat", Content: binPayload}},
			Oracle:      oracle.ExactBytes{Expected: binPayload[len(binPayload)-17:], WantExit: 0},
		},
		{
			Name:        "multi_file_headers",
			Category:    CategoryConformance,
			Description: "Multiple files including '-' emit exact headers and blank-line separators",
			Argv:        []string{"head", "-n", "1", "a.txt", "sub/b.txt", "-"},
			Stdin:       []byte("from-stdin-1\nfrom-stdin-2\n"),
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: []byte("alpha-1\nalpha-2\n")},
				{RelPath: "sub/b.txt", Content: []byte("beta-1\nbeta-2\n")},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("==> a.txt <==\nalpha-1\n\n==> sub/b.txt <==\nbeta-1\n\n==> standard input <==\nfrom-stdin-1\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "missing_middle_file",
			Category:    CategoryAdversarial,
			Description: "Missing file emits diagnostic to stderr, skips header, continues remaining files, exits 1",
			Argv:        []string{"head", "-n", "1", "a.txt", "nonexistent.txt", "b.txt"},
			Fixtures: []FixtureFile{
				{RelPath: "a.txt", Content: []byte("one\ntwo\n")},
				{RelPath: "b.txt", Content: []byte("three\nfour\n")},
			},
			Oracle: oracle.AllOf{
				Oracles: []oracle.Oracle{
					oracle.ExactBytes{
						Expected: []byte("==> a.txt <==\none\n\n==> b.txt <==\nthree\n"),
						WantExit: 1,
					},
					oracle.ExitAndNonEmptyStderr{
						WantExit:       1,
						StderrContains: []string{"nonexistent.txt"},
					},
				},
			},
		},
		{
			Name:        "empty_and_short",
			Category:    CategoryAdversarial,
			Description: "Short file with -n 50 and -n +99 handles bounds without error",
			Argv:        []string{"tail", "-n", "+99", "short.txt"},
			Fixtures:    []FixtureFile{{RelPath: "short.txt", Content: []byte("only1\nonly2\n")}},
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "empty_file_tail",
			Category:    CategoryAdversarial,
			Description: "Empty file with tail -n 50 emits 0 bytes and exits 0",
			Argv:        []string{"tail", "-n", "50", "empty.txt"},
			Fixtures:    []FixtureFile{{RelPath: "empty.txt", Content: nil}},
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "bad_cli_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"middle", "-n", "5"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_negative_n",
			Category:    CategoryAdversarial,
			Description: "Negative -n count exits 2",
			Argv:        []string{"head", "-n", "-1"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_both_n_and_c",
			Category:    CategoryAdversarial,
			Description: "Mutually exclusive -n and -c together exits 2",
			Argv:        []string{"head", "-n", "5", "-c", "5"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_head_plus_k",
			Category:    CategoryAdversarial,
			Description: "head -n +2 is invalid and exits 2",
			Argv:        []string{"head", "-n", "+2"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_tail_pipe_50mb_lines",
			Category:    CategoryStress,
			Description: "50 MB non-seekable stdin pipe through tail -n 20 in O(K) RAM",
			Argv:        []string{"tail", "-n", "20"},
			StdinGen:    genTailPipe,
			Oracle:      oracle.ExactBytes{Expected: wantLast20.Bytes(), WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_tail_pipe_50mb_bytes",
			Category:    CategoryStress,
			Description: "50 MB non-seekable stdin pipe through tail -c 4096 in O(K) RAM",
			Argv:        []string{"tail", "-c", "4096"},
			StdinGen:    genTailPipe,
			Oracle:      oracle.ExactBytes{Expected: wantLast4096, WantExit: 0},
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:        "stress_fd_1200_files",
			Category:    CategoryStress,
			Description: "head -n 1 across 1,200 sequential files verifying deterministic FD cleanup",
			Argv:        fdArgv,
			SetupFS: func(dir string) error {
				for i := 0; i < numFDFiles; i++ {
					name := fmt.Sprintf("f%04d.txt", i)
					content := fmt.Sprintf("first-%04d\nsecond-%04d\n", i, i)
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
						return err
					}
				}
				return nil
			},
			Oracle:  oracle.ExactBytes{Expected: fdWantBytes, WantExit: 0},
			Timeout: 30 * time.Second,
			Stress:  &StressSpec{},
		},
	}
}
