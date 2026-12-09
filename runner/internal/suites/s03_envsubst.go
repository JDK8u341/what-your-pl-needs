package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite03EnvSubst() ChallengeSuite {
	return ChallengeSuite{
		ID:              3,
		Slug:            "envsubst",
		Title:           "Environment Variable Template Substitutor",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-04"},
		Reuses:          []int{1, 2},
		Cases:           buildCases03EnvSubst,
	}
}

func buildCases03EnvSubst() []TestCase {
	// Stress helper: 100-byte template lines expanding ${WYPN_VAL} -> "expanded_value_0123456789"
	const (
		stressInLine  = "prefix-0123456789abcdef-0123456789abcdef-0123456789abcdef-key=${WYPN_VAL}-end-0123456789abcdef01234\n" // 100 bytes
		stressVal     = "expanded_value_0123456789"
		stressOutLine = "prefix-0123456789abcdef-0123456789abcdef-0123456789abcdef-key=expanded_value_0123456789-end-0123456789abcdef01234\n"
	)
	genTemplates := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			line := []byte(stressInLine)
			for i := 0; i < n; i++ {
				if _, err := bw.Write(line); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyExpanded := func(n int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			want := []byte(stressOutLine)
			buf := make([]byte, len(want))
			for i := 0; i < n; i++ {
				if _, err := io.ReadFull(br, buf); err != nil {
					return fmt.Errorf("line %d: %w", i+1, err)
				}
				if !bytes.Equal(buf, want) {
					return fmt.Errorf("line %d mismatch", i+1)
				}
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("expected EOF after %d lines, got err=%v", n, err)
			}
			return nil
		}
	}

	return []TestCase{
		{
			Name:        "basic_subst",
			Category:    CategorySmoke,
			Description: "Basic ${VAR} substitutions from process env",
			Env:         map[string]string{"WYPN_HOST": "db.local", "WYPN_PORT": "5432"},
			Stdin:       []byte("host=${WYPN_HOST}:${WYPN_PORT}\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("host=db.local:5432\n"), WantExit: 0},
		},
		{
			Name:        "override_flag",
			Category:    CategorySmoke,
			Description: "-e overrides process env, later -e wins, '=' in value & empty value work",
			Argv:        []string{"-e", "WYPN_HOST=first", "-e", "WYPN_HOST=second", "-e", "DSN=a=b=c", "-e", "EMPTY="},
			Env:         map[string]string{"WYPN_HOST": "from_env"},
			Stdin:       []byte("${WYPN_HOST}|${DSN}|[${EMPTY}]\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("second|a=b=c|[]\n"), WantExit: 0},
		},
		{
			Name:        "unset_vs_empty",
			Category:    CategoryConformance,
			Description: "Full POSIX modifier matrix (:-, -, :?, ?) across set, empty, and unset variables",
			Env:         map[string]string{"WYPN_SET": "val", "WYPN_EMPTY": ""},
			UnsetEnv:    []string{"WYPN_UNSET"},
			Stdin: []byte(
				"1=${WYPN_SET}|${WYPN_SET:-d}|${WYPN_SET-d}|${WYPN_SET:?m}|${WYPN_SET?m}\n" +
					"2=${WYPN_EMPTY}|${WYPN_EMPTY:-d}|${WYPN_EMPTY-d}|${WYPN_EMPTY?m}\n" +
					"3=${WYPN_UNSET}|${WYPN_UNSET:-d}|${WYPN_UNSET-d}\n" +
					"4=${WYPN_EMPTY:-}|${WYPN_UNSET:-a:b-c?d$1}\n",
			),
			Oracle: oracle.ExactBytes{
				Expected: []byte("1=val|val|val|val|val\n2=|d||\n3=|d|d\n4=|a:b-c?d$1\n"),
				WantExit: 0,
			},
		},
		{
			Name:        "escaping_dollars",
			Category:    CategoryConformance,
			Description: "$$ escaping, $${VAR}, $$$, bare $VAR, and trailing $ at EOF",
			Env:         map[string]string{"HOST": "db"},
			Stdin:       []byte("$$|$${HOST}|$$$$|$$$|$HOST|$1|$ |$"),
			Oracle:      oracle.ExactBytes{Expected: []byte("$|${HOST}|$$|$$|$HOST|$1|$ |$"), WantExit: 0},
		},
		{
			Name:        "no_rescan_utf8",
			Category:    CategoryConformance,
			Description: "Expanded values containing ${OTHER} are never re-scanned; CRLF & UTF-8 preserved",
			Env:         map[string]string{"WYPN_A": "${WYPN_B}", "WYPN_B": "BOOM", "WYPN_U": "汉字🚀"},
			Stdin:       []byte("${WYPN_A}\r\n${WYPN_U}\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("${WYPN_B}\r\n汉字🚀\n"), WantExit: 0},
		},
		{
			Name:        "strict_unset_err",
			Category:    CategoryAdversarial,
			Description: "--strict fails with exit 1 and names unset variable on stderr",
			Argv:        []string{"--strict"},
			UnsetEnv:    []string{"WYPN_MISSING_VAR"},
			Stdin:       []byte("x=${WYPN_MISSING_VAR}\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"WYPN_MISSING_VAR"}},
		},
		{
			Name:        "required_colon_q_err",
			Category:    CategoryAdversarial,
			Description: "${EMPTY:?msg} fails on empty variable and includes var name & msg on stderr",
			Env:         map[string]string{"WYPN_EMPTY": ""},
			Stdin:       []byte("${WYPN_EMPTY:?must set WYPN_EMPTY}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"WYPN_EMPTY", "must set WYPN_EMPTY"}},
		},
		{
			Name:        "required_q_unset_err",
			Category:    CategoryAdversarial,
			Description: "${UNSET?msg} fails on unset variable and includes var name & msg on stderr",
			UnsetEnv:    []string{"WYPN_UNSET_REQ"},
			Stdin:       []byte("${WYPN_UNSET_REQ?missing required var}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1, StderrContains: []string{"WYPN_UNSET_REQ", "missing required var"}},
		},
		{
			Name:        "malformed_unclosed",
			Category:    CategoryAdversarial,
			Description: "Unclosed ${ expression reaching EOF exits 1",
			Stdin:       []byte("hello ${UNCLOSED"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_empty_name",
			Category:    CategoryAdversarial,
			Description: "Empty variable name ${} exits 1",
			Stdin:       []byte("${}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_bad_name_and_op",
			Category:    CategoryAdversarial,
			Description: "Invalid identifier ${1BAD} exits 1",
			Stdin:       []byte("${1BAD}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "malformed_unsupported_op",
			Category:    CategoryAdversarial,
			Description: "Unsupported operator ${A+B} exits 1",
			Env:         map[string]string{"A": "1"},
			Stdin:       []byte("${A+B}"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_unknown_flag",
			Category:    CategoryAdversarial,
			Description: "Unknown CLI flag --nope exits 2",
			Argv:        []string{"--nope"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_e_no_equals",
			Category:    CategoryAdversarial,
			Description: "-e without '=' exits 2",
			Argv:        []string{"-e", "NOEQUALS"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:           "stress_rss_20mb",
			Category:       CategoryStress,
			Description:    "20 MB template with 200,000 substitutions streamed in bounded RAM",
			Env:            map[string]string{"WYPN_VAL": stressVal},
			StdinGen:       genTemplates(200_000),
			StdoutConsumer: verifyExpanded(200_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:           "stress_scaling",
			Category:       CategoryStress,
			Description:    "Linear scaling ratio between N=20,000 and 10N=200,000 substitutions",
			Env:            map[string]string{"WYPN_VAL": stressVal},
			StdinGen:       genTemplates(200_000),
			StdoutConsumer: verifyExpanded(200_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallStdinGen:       genTemplates(20_000),
					SmallStdoutConsumer: verifyExpanded(20_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            15.0,
				},
			},
		},
	}
}
