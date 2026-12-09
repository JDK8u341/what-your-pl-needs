package suites

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite08CSVKit() ChallengeSuite {
	return ChallengeSuite{
		ID:              8,
		Slug:            "csvkit",
		Title:           "Streaming RFC 4180 CSV/TSV Codec & Hash Joiner",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-01", "DP-06"},
		Reuses:          []int{1, 2, 5, 6},
		Cases:           buildCases08CSVKit,
	}
}

func buildCases08CSVKit() []TestCase {
	leftCSV := []byte("id,name,score\n1,Alice,10\n2,Bob,20\n3,Cara,30\n")
	rightCSV := []byte("id,name,dept\n2,R-Bob-1,eng\n2,R-Bob-2,ops\n1,R-Alice,sec\n")

	// Stress 1: 40 MB streaming CSV (~400,000 rows, ~100 bytes/row, incl. multi-line quoted cells).
	const selectStressRows = 400_000
	const padPayload = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // 64 bytes
	genSelectCSV := func(w io.Writer) error {
		bw := bufio.NewWriterSize(w, 64*1024)
		if _, err := bw.WriteString("id,pad,note\n"); err != nil {
			return err
		}
		for i := 1; i <= selectStressRows; i++ {
			if i%100 == 0 {
				if _, err := fmt.Fprintf(bw, "%d,%s,\"multi\nline \"\"%d\"\"\"\n", i, padPayload, i); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(bw, "%d,%s,ok_%d\n", i, padPayload, i); err != nil {
					return err
				}
			}
		}
		return bw.Flush()
	}
	verifySelectCSV := func(r io.Reader) error {
		br := bufio.NewReaderSize(r, 64*1024)
		hdr, err := br.ReadString('\n')
		if err != nil {
			return fmt.Errorf("read header: %w", err)
		}
		if hdr != "id,note\n" {
			return fmt.Errorf("header = %q, want %q", hdr, "id,note\n")
		}
		for i := 1; i <= selectStressRows; i++ {
			if i%100 == 0 {
				// Quoted field spans 2 lines in output!
				l1, err1 := br.ReadString('\n')
				if err1 != nil {
					return fmt.Errorf("row %d line1: %w", i, err1)
				}
				l2, err2 := br.ReadString('\n')
				if err2 != nil {
					return fmt.Errorf("row %d line2: %w", i, err2)
				}
				want := fmt.Sprintf("%d,\"multi\nline \"\"%d\"\"\"\n", i, i)
				if l1+l2 != want {
					return fmt.Errorf("row %d = %q, want %q", i, l1+l2, want)
				}
			} else {
				line, err := br.ReadString('\n')
				if err != nil {
					return fmt.Errorf("row %d: %w", i, err)
				}
				want := fmt.Sprintf("%d,ok_%d\n", i, i)
				if line != want {
					return fmt.Errorf("row %d = %q, want %q", i, line, want)
				}
			}
		}
		if _, err := br.ReadByte(); err != io.EOF {
			return fmt.Errorf("expected EOF after %d rows, got err=%v", selectStressRows, err)
		}
		return nil
	}

	// Stress 2: Hash join N=4,000 vs 10N=40,000 rows in fs-sandbox.
	setupJoinFiles := func(n int) func(dir string) error {
		return func(dir string) error {
			lf, err := os.Create(filepath.Join(dir, "left.csv"))
			if err != nil {
				return err
			}
			lbw := bufio.NewWriterSize(lf, 64*1024)
			_, _ = lbw.WriteString("id,lval\n")
			for i := 0; i < n; i++ {
				_, _ = fmt.Fprintf(lbw, "k%06d,L%d\n", i, i)
			}
			if err := lbw.Flush(); err != nil {
				_ = lf.Close()
				return err
			}
			if err := lf.Close(); err != nil {
				return err
			}

			rf, err := os.Create(filepath.Join(dir, "right.csv"))
			if err != nil {
				return err
			}
			rbw := bufio.NewWriterSize(rf, 64*1024)
			_, _ = rbw.WriteString("id,rval\n")
			// Write right table in reverse order so hash join must actually index it.
			for i := n - 1; i >= 0; i-- {
				_, _ = fmt.Fprintf(rbw, "k%06d,R%d\n", i, i)
			}
			if err := rbw.Flush(); err != nil {
				_ = rf.Close()
				return err
			}
			return rf.Close()
		}
	}
	verifyJoinStream := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			hdr, err := br.ReadString('\n')
			if err != nil {
				return fmt.Errorf("read join header: %w", err)
			}
			if hdr != "id,lval,rval\n" {
				return fmt.Errorf("join header = %q, want %q", hdr, "id,lval,rval\n")
			}
			for i := 0; i < n; i++ {
				line, err := br.ReadString('\n')
				if err != nil {
					return fmt.Errorf("join row %d: %w", i, err)
				}
				want := fmt.Sprintf("k%06d,L%d,R%d\n", i, i, i)
				if line != want {
					return fmt.Errorf("join row %d = %q, want %q", i, strings.TrimSpace(line), strings.TrimSpace(want))
				}
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("expected EOF after %d joined rows, got err=%v", n, err)
			}
			return nil
		}
	}

	multilineIn := []byte("\xef\xbb\xbfa,b,c\r\n\"line1\nline2\",\"he said \"\"hi\"\"\",\r\n\"x\r\ny\",plain,\"has,comma\"\r\n")
	multilineOut := []byte("a,b,c\n\"line1\nline2\",\"he said \"\"hi\"\"\",\n\"x\r\ny\",plain,\"has,comma\"\n")

	return []TestCase{
		{
			Name:        "validate_basic",
			Category:    CategorySmoke,
			Description: "validate reports exact rows and cols",
			Argv:        []string{"validate"},
			Stdin:       []byte("id,name,age\n1,Alice,30\n2,Bob,25\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("rows=3 cols=3\n"), WantExit: 0},
		},
		{
			Name:        "select_by_name",
			Category:    CategorySmoke,
			Description: "select projects named header columns in requested order",
			Argv:        []string{"select", "--cols", "name,age"},
			Stdin:       []byte("id,name,age\n1,Alice,30\n2,Bob,25\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("name,age\nAlice,30\nBob,25\n"), WantExit: 0},
		},
		{
			Name:        "select_no_header",
			Category:    CategorySmoke,
			Description: "select --no-header projects 1-based column indices with empty out-of-range cells",
			Argv:        []string{"select", "--no-header", "--cols", "3,1,5"},
			Stdin:       []byte("a,b,c\n1,2,3\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("c,a,\n3,1,\n"), WantExit: 0},
		},
		{
			Name:        "rfc4180_multiline_validate",
			Category:    CategoryConformance,
			Description: "UTF-8 BOM, embedded LF/CRLF inside quotes, doubled quotes, trailing empty field",
			Argv:        []string{"validate", "--strict-cols"},
			Stdin:       multilineIn,
			Oracle:      oracle.ExactBytes{Expected: []byte("rows=3 cols=3\n"), WantExit: 0},
		},
		{
			Name:        "rfc4180_multiline_select",
			Category:    CategoryConformance,
			Description: "select preserves embedded LF/CRLF/quotes verbatim and strips UTF-8 BOM",
			Argv:        []string{"select", "--cols", "a,b,c"},
			Stdin:       multilineIn,
			Oracle:      oracle.ExactBytes{Expected: multilineOut, WantExit: 0},
		},
		{
			Name:        "tsv_to_tsv",
			Category:    CategoryConformance,
			Description: "to-tsv escapes backslash, tab, LF, and CR losslessly",
			Argv:        []string{"to-tsv"},
			Stdin:       []byte("a,b\n\"x\ty\nz\rw\\v\",plain\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("a\tb\nx\\ty\\nz\\rw\\\\v\tplain\n"), WantExit: 0},
		},
		{
			Name:        "tsv_from_tsv",
			Category:    CategoryConformance,
			Description: "from-tsv unescapes sequences and emits minimal-quoted RFC 4180 CSV",
			Argv:        []string{"from-tsv"},
			Stdin:       []byte("a\tb\nx\\ty\\nz\\rw\\\\v\t\"quoted\"\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("a,b\n\"x\ty\nz\rw\\v\",\"\"\"quoted\"\"\"\n"), WantExit: 0},
		},
		{
			Name:        "hash_join_inner",
			Category:    CategoryConformance,
			Description: "join --how inner preserves left/right order, 1-to-many matches, and renames colliding column",
			Argv:        []string{"join", "--left", "left.csv", "--right", "right.csv", "--on", "id", "--how", "inner"},
			Fixtures: []FixtureFile{
				{RelPath: "left.csv", Content: leftCSV},
				{RelPath: "right.csv", Content: rightCSV},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("id,name,score,right_name,dept\n1,Alice,10,R-Alice,sec\n2,Bob,20,R-Bob-1,eng\n2,Bob,20,R-Bob-2,ops\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "hash_join_left",
			Category:    CategoryConformance,
			Description: "join --how left emits unmatched left rows padded with empty right columns",
			Argv:        []string{"join", "--left", "left.csv", "--right", "right.csv", "--on", "id", "--how", "left"},
			Fixtures: []FixtureFile{
				{RelPath: "left.csv", Content: leftCSV},
				{RelPath: "right.csv", Content: rightCSV},
			},
			Oracle: oracle.ExactBytes{
				Expected: []byte("id,name,score,right_name,dept\n1,Alice,10,R-Alice,sec\n2,Bob,20,R-Bob-1,eng\n2,Bob,20,R-Bob-2,ops\n3,Cara,30,,\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "malformed_unclosed_quote",
			Category:    CategoryAdversarial,
			Description: "Unclosed quoted field at EOF fails with exit 1",
			Argv:        []string{"validate"},
			Stdin:       []byte("a,b\n\"unclosed,val\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_bare_quote",
			Category:    CategoryAdversarial,
			Description: "Bare quote inside unquoted field fails with exit 1",
			Argv:        []string{"validate"},
			Stdin:       []byte("a\"b,c\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_trailing_after_quote",
			Category:    CategoryAdversarial,
			Description: "Garbage after closing quote fails with exit 1",
			Argv:        []string{"validate"},
			Stdin:       []byte("\"a\"b,c\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_strict_cols_ragged",
			Category:    CategoryAdversarial,
			Description: "validate --strict-cols rejects ragged row with exit 1",
			Argv:        []string{"validate", "--strict-cols"},
			Stdin:       []byte("a,b\n1,2,3\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_tsv_escape",
			Category:    CategoryAdversarial,
			Description: "from-tsv rejects unknown backslash escape with exit 1",
			Argv:        []string{"from-tsv"},
			Stdin:       []byte("a\tbad\\qesc\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "empty_validate",
			Category:    CategoryAdversarial,
			Description: "Empty CSV input validates as rows=0 cols=0",
			Argv:        []string{"validate"},
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: []byte("rows=0 cols=0\n"), WantExit: 0},
		},
		{
			Name:        "bad_cli_quote_delim",
			Category:    CategoryAdversarial,
			Description: "--delim '\"' is invalid and exits 2",
			Argv:        []string{"validate", "--delim", "\""},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"bogus"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:           "stress_select_40mb",
			Category:       CategoryStress,
			Description:    "40 MB CSV (400,000 rows incl. multi-line quoted cells) streamed through select in O(1) RAM",
			Argv:           []string{"select", "--cols", "id,note"},
			StdinGen:       genSelectCSV,
			StdoutConsumer: verifySelectCSV,
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:           "stress_hash_join_40k",
			Category:       CategoryStress,
			Description:    "Hash join scaling between N=4,000 and 10N=40,000 rows (kills O(n*m) nested loop)",
			Argv:           []string{"join", "--left", "left.csv", "--right", "right.csv", "--on", "id"},
			SetupFS:        setupJoinFiles(40_000),
			StdoutConsumer: verifyJoinStream(40_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"join", "--left", "left.csv", "--right", "right.csv", "--on", "id"},
					SmallSetupFS:        setupJoinFiles(4_000),
					SmallStdoutConsumer: verifyJoinStream(4_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            18.0,
				},
			},
		},
	}
}
