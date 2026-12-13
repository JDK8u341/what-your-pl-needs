package suites

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite20StructLog() ChallengeSuite {
	return ChallengeSuite{
		ID:              20,
		Slug:            "structlog",
		Title:           "Structured Logger, Injectable Clock/Entropy, UUIDv7 & Rotating Sink",
		Stage:           2,
		HostTier:        "L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-07", "DP-15"},
		Reuses:          []int{1, 3, 5, 11, 12, 13},
		Cases:           buildCases20StructLog,
	}
}

// Reference SplitMix64 + RFC 9562 UUIDv7 verifier matching SPEC.md §4 verbatim.
func refSplitMix64Next(state uint64) (uint64, uint64) {
	s := state + 0x9E3779B97F4A7C15
	z := s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	z = z ^ (z >> 31)
	return z, s
}

func refUUIDv7FromSeed(seed uint64, tsMS uint64) string {
	var r [10]byte
	w1, st := refSplitMix64Next(seed)
	w2, _ := refSplitMix64Next(st)
	binary.BigEndian.PutUint64(r[0:8], w1)
	r[8] = byte(w2 >> 56)
	r[9] = byte(w2 >> 48)
	seq := (uint16(r[0]&0x0F)<<8 | uint16(r[1])) & 0x07FF
	var b [16]byte
	b[0] = byte(tsMS >> 40)
	b[1] = byte(tsMS >> 32)
	b[2] = byte(tsMS >> 24)
	b[3] = byte(tsMS >> 16)
	b[4] = byte(tsMS >> 8)
	b[5] = byte(tsMS)
	b[6] = 0x70 | byte((seq>>8)&0x0F)
	b[7] = byte(seq & 0xFF)
	b[8] = 0x80 | (r[2] & 0x3F)
	copy(b[9:16], r[3:10])
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

func validateUUIDv7Syntax(u string) (uint64, error) {
	if len(u) != 36 {
		return 0, fmt.Errorf("uuid %q len=%d, want 36", u, len(u))
	}
	if u[8] != '-' || u[13] != '-' || u[18] != '-' || u[23] != '-' {
		return 0, fmt.Errorf("uuid %q bad hyphen positions", u)
	}
	if u[14] != '7' {
		return 0, fmt.Errorf("uuid %q version char = %c, want '7'", u, u[14])
	}
	switch u[19] {
	case '8', '9', 'a', 'b':
	default:
		return 0, fmt.Errorf("uuid %q variant char = %c, want [89ab]", u, u[19])
	}
	for i := 0; i < 36; i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := u[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return 0, fmt.Errorf("uuid %q has non-lowercase-hex char %q at %d", u, c, i)
		}
	}
	msHex := u[0:8] + u[9:13]
	ms, err := strconv.ParseUint(msHex, 16, 64)
	if err != nil {
		return 0, err
	}
	return ms, nil
}

func buildCases20StructLog() []TestCase {
	firstSeeded1234 := refUUIDv7FromSeed(0x1234, 1700000000000)

	// Conformance: filter precedence + recursive redaction + UTC ISO-8601
	logConfigTOML := []byte(`
filter = "app=error,warn"
redact = ["password", "api_key"]
`)
	logEventsInput := []byte(
		`{"level":"DEBUG","target":"app::db::pool","msg":"pool open","fields":{"size":8}}` + "\n" +
			`{"level":"debug","target":"app::http","msg":"filtered out"}` + "\n" +
			`{"level":"info","target":"app::http","msg":"login","fields":{"user":"alice","Password":"s3cr3t","nested":{"API_KEY":999,"arr":[{"Token":"tok123","keep":"yes"}]}}}` + "\n" +
			`{"level":"info","target":"other::svc","msg":"also filtered"}` + "\n" +
			`{"level":"WARN","target":"other::svc","msg":"disk low","fields":{}}` + "\n",
	)

	// Rotation fixture: 60 events streamed into --out app.log --max-bytes 600 --max-backups 3.
	genRotationEvents := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			for i := 0; i < n; i++ {
				if _, err := fmt.Fprintf(bw, `{"level":"info","target":"app::rot","msg":"ev-%05d","fields":{"seq":%d}}`+"\n", i, i); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}

	verifyRotatedLogs := func(maxBytes int, maxBackups int, wantTotalEvents int, baseMS int64, stepMS int64) oracle.Oracle {
		return oracle.CustomFunc{
			Label: fmt.Sprintf("structlog-rotate-%d", wantTotalEvents),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
				}
				// Verify bounded backup retention: app.log.(maxBackups+1) MUST NOT exist!
				excess := filepath.Join(act.WorkDir, fmt.Sprintf("app.log.%d", maxBackups+1))
				if _, err := os.Stat(excess); err == nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("retention limit violated: %s exists", excess)}
				}
				// Collect files from oldest (.maxBackups) to newest (app.log).
				paths := make([]string, 0, maxBackups+1)
				for i := maxBackups; i >= 1; i-- {
					p := filepath.Join(act.WorkDir, fmt.Sprintf("app.log.%d", i))
					if _, err := os.Stat(p); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("expected rotated backup %s to exist: %v", filepath.Base(p), err)}
					}
					paths = append(paths, p)
				}
				activePath := filepath.Join(act.WorkDir, "app.log")
				if _, err := os.Stat(activePath); err != nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("expected active app.log to exist: %v", err)}
				}
				paths = append(paths, activePath)

				prevID := ""
				prevTS := int64(-1)
				lastSeq := -1
				retainedCount := 0

				for _, p := range paths {
					data, err := os.ReadFile(p)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("read %s: %v", filepath.Base(p), err)}
					}
					if len(data) == 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("%s is unexpectedly empty", filepath.Base(p))}
					}
					if len(data) > maxBytes {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("%s size %d exceeds max_bytes %d", filepath.Base(p), len(data), maxBytes)}
					}
					if data[len(data)-1] != '\n' {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("%s ends mid-line (missing trailing newline)", filepath.Base(p))}
					}
					lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
					for li, line := range lines {
						var rec struct {
							ID     string `json:"id"`
							TSMS   int64  `json:"ts_ms"`
							TS     string `json:"ts"`
							Level  string `json:"level"`
							Fields struct {
								Seq int `json:"seq"`
							} `json:"fields"`
						}
						if err := json.Unmarshal([]byte(line), &rec); err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s line %d invalid JSON: %v", filepath.Base(p), li+1, err), Actual: line}
						}
						if _, err := validateUUIDv7Syntax(rec.ID); err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s line %d: %v", filepath.Base(p), li+1, err)}
						}
						if prevID != "" && rec.ID <= prevID {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("non-monotonic UUIDv7 across rotation: %s <= %s", rec.ID, prevID)}
						}
						if prevTS >= 0 && rec.TSMS <= prevTS {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("non-monotonic ts_ms across rotation: %d <= %d", rec.TSMS, prevTS)}
						}
						prevID = rec.ID
						prevTS = rec.TSMS
						lastSeq = rec.Fields.Seq
						retainedCount++
					}
				}

				if retainedCount == 0 {
					return oracle.Result{Passed: false, Message: "no records retained in rotated logs"}
				}
				if lastSeq != wantTotalEvents-1 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("last seq in app.log = %d, want %d", lastSeq, wantTotalEvents-1)}
				}
				wantLastTS := baseMS + int64(wantTotalEvents-1)*stepMS
				if prevTS != wantLastTS {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("last ts_ms = %d, want %d", prevTS, wantLastTS)}
				}
				return oracle.Result{Passed: true, Message: "ok"}
			},
		}
	}

	return []TestCase{
		{
			Name:        "uuidv7_rfc9562_appendix_a6",
			Category:    CategorySmoke,
			Description: "Bit-exact RFC 9562 Appendix A.6 UUIDv7 vector",
			Argv:        []string{"uuidv7", "--now-ms", "1645557742000", "--rand-hex", "0cc318c4dc0c0c07398f"},
			Oracle:      oracle.ExactBytes{Expected: []byte("017f22e2-79b0-7cc3-98c4-dc0c0c07398f\n"), WantExit: 0},
		},
		{
			Name:        "uuidv7_same_ms_monotonic_5000",
			Category:    CategoryConformance,
			Description: "5,000 UUIDv7s in the same millisecond stay strictly monotonic across 12-bit seq rollover & match pinned SplitMix64",
			Argv:        []string{"uuidv7", "--count", "5000", "--now-ms", "1700000000000", "--seed", "1234"},
			Oracle: oracle.CustomFunc{
				Label: "uuidv7-monotonic-5000",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					lines := strings.Split(strings.TrimSuffix(string(act.Stdout), "\n"), "\n")
					if len(lines) != 5000 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("line count = %d, want 5000", len(lines))}
					}
					if lines[0] != firstSeeded1234 {
						return oracle.Result{
							Passed:   false,
							Message:  fmt.Sprintf("first seeded SplitMix64 UUIDv7 = %q, want %q", lines[0], firstSeeded1234),
							Expected: firstSeeded1234,
							Actual:   lines[0],
						}
					}
					for i, u := range lines {
						if _, err := validateUUIDv7Syntax(u); err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d: %v", i+1, err)}
						}
						if i > 0 && u <= lines[i-1] {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("monotonicity broken at %d: %s <= %s", i, u, lines[i-1])}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "uuidv7_backward_clock_regression",
			Category:    CategoryConformance,
			Description: "UUIDv7 remains strictly monotonic under backward clock jump (--step-ms -5)",
			Argv:        []string{"uuidv7", "--count", "100", "--now-ms", "1700000000000", "--step-ms", "-5", "--seed", "deadbeef"},
			Oracle: oracle.CustomFunc{
				Label: "uuidv7-backward-clock",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					lines := strings.Split(strings.TrimSuffix(string(act.Stdout), "\n"), "\n")
					if len(lines) != 100 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("line count = %d, want 100", len(lines))}
					}
					for i, u := range lines {
						ms, err := validateUUIDv7Syntax(u)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if ms < 1700000000000 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("timestamp regressed to %d < 1700000000000", ms)}
						}
						if i > 0 && u <= lines[i-1] {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("monotonicity broken at %d: %s <= %s", i, u, lines[i-1])}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "uuidv7_live_l2_clock_and_csprng",
			Category:    CategoryConformance,
			Description: "Live L2 mode (no --now-ms / --seed) produces 5 distinct monotonic UUIDv7s with real epoch >= 2024",
			Argv:        []string{"uuidv7", "--count", "5"},
			UnsetEnv:    []string{"WYPN_NOW_MS", "WYPN_RNG_SEED"},
			Oracle: oracle.CustomFunc{
				Label: "uuidv7-live-l2",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					lines := strings.Split(strings.TrimSuffix(string(act.Stdout), "\n"), "\n")
					if len(lines) != 5 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("line count = %d, want 5", len(lines))}
					}
					const jan1_2024_ms = 1704067200000
					for i, u := range lines {
						ms, err := validateUUIDv7Syntax(u)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if ms < jan1_2024_ms {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 timestamp %d is before 2024", ms)}
						}
						if i > 0 && u <= lines[i-1] {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 monotonicity broken: %s <= %s", u, lines[i-1])}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "log_filter_precedence_and_redact",
			Category:    CategoryConformance,
			Description: "WYPN_LOG overrides TOML, longest-prefix module routing, recursive case-insensitive redaction, exact UTC ISO-8601",
			Argv:        []string{"log", "--config", "cfg.toml", "--redact", "token", "--now-ms", "1645557742000", "--step-ms", "1000", "--seed", "42"},
			Fixtures:    []FixtureFile{{RelPath: "cfg.toml", Content: logConfigTOML}},
			Env:         map[string]string{"WYPN_LOG": "app::db=debug,app=info,warn"},
			Stdin:       logEventsInput,
			Oracle: oracle.CustomFunc{
				Label: "structlog-filter-redact",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					lines := strings.Split(strings.TrimSuffix(string(act.Stdout), "\n"), "\n")
					if len(lines) != 3 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("emitted %d events, want 3", len(lines)), Actual: string(act.Stdout)}
					}
					wants := []string{
						`{"ts_ms":1645557742000,"ts":"2022-02-22T19:22:22.000Z","level":"debug","target":"app::db::pool","msg":"pool open","fields":{"size":8}}`,
						`{"ts_ms":1645557743000,"ts":"2022-02-22T19:22:23.000Z","level":"info","target":"app::http","msg":"login","fields":{"user":"alice","Password":"[REDACTED]","nested":{"API_KEY":"[REDACTED]","arr":[{"Token":"[REDACTED]","keep":"yes"}]}}}`,
						`{"ts_ms":1645557744000,"ts":"2022-02-22T19:22:24.000Z","level":"warn","target":"other::svc","msg":"disk low","fields":{}}`,
					}
					prevID := ""
					for i, line := range lines {
						var obj map[string]any
						if err := json.Unmarshal([]byte(line), &obj); err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d invalid JSON: %v", i+1, err), Actual: line}
						}
						idStr, ok := obj["id"].(string)
						if !ok {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d missing string 'id'", i+1), Actual: line}
						}
						if _, err := validateUUIDv7Syntax(idStr); err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d: %v", i+1, err)}
						}
						if prevID != "" && idStr <= prevID {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d non-monotonic id", i+1)}
						}
						prevID = idStr
						delete(obj, "id")
						stripped, _ := json.Marshal(obj)
						res := oracle.CanonicalJSON{ExpectedJSON: wants[i], WantExit: 0}.Verify(oracle.Actual{Stdout: stripped, ExitCode: 0})
						if !res.Passed {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("line %d: %s", i+1, res.Message), Expected: wants[i], Actual: line}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "log_cli_filter_overrides_env_and_off",
			Category:    CategoryConformance,
			Description: "--filter overrides WYPN_LOG and 'off' drops even error events",
			Argv:        []string{"log", "--config", "cfg.toml", "--filter", "app::db=off,error", "--now-ms", "1700000000000", "--seed", "1"},
			Fixtures:    []FixtureFile{{RelPath: "cfg.toml", Content: logConfigTOML}},
			Env:         map[string]string{"WYPN_LOG": "trace"},
			Stdin:       []byte(`{"level":"error","target":"app::db::pool","msg":"silenced"}` + "\n" + `{"level":"warn","target":"other","msg":"dropped"}` + "\n" + `{"level":"error","target":"other","msg":"kept"}` + "\n"),
			Oracle: oracle.CustomFunc{
				Label: "structlog-cli-off",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					lines := strings.Split(strings.TrimSuffix(string(act.Stdout), "\n"), "\n")
					if len(lines) != 1 || !strings.Contains(lines[0], `"kept"`) {
						return oracle.Result{Passed: false, Message: "expected exactly 1 emitted record ('kept')", Actual: string(act.Stdout)}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "log_size_rotation_integrity",
			Category:    CategoryConformance,
			Description: "60 events into --out app.log --max-bytes 600 --max-backups 3 rotates cleanly without split lines",
			Argv:        []string{"log", "--out", "app.log", "--max-bytes", "600", "--max-backups", "3", "--now-ms", "1700000000000", "--step-ms", "10", "--seed", "7"},
			Sandbox:     true,
			StdinGen:    genRotationEvents(60),
			Oracle:      verifyRotatedLogs(600, 3, 60, 1700000000000, 10),
		},
		{
			Name:        "invalid_jsonl_line",
			Category:    CategoryAdversarial,
			Description: "Malformed JSONL event line exits 1",
			Argv:        []string{"log"},
			Stdin:       []byte("{not json\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "invalid_log_level",
			Category:    CategoryAdversarial,
			Description: "Unknown event level 'fatal' exits 1",
			Argv:        []string{"log"},
			Stdin:       []byte(`{"level":"fatal","target":"app","msg":"boom"}` + "\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "invalid_toml_config",
			Category:    CategoryAdversarial,
			Description: "Malformed TOML --config exits 1",
			Argv:        []string{"log", "--config", "bad.toml"},
			Fixtures:    []FixtureFile{{RelPath: "bad.toml", Content: []byte("filter = [unterminated\n")}},
			Stdin:       []byte(`{"level":"info","target":"a","msg":"b"}` + "\n"),
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_rand_hex_length",
			Category:    CategoryAdversarial,
			Description: "--rand-hex wrong length exits 2",
			Argv:        []string{"uuidv7", "--now-ms", "1700000000000", "--rand-hex", "010203"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_rand_hex_with_count_2",
			Category:    CategoryAdversarial,
			Description: "--rand-hex combined with --count 2 exits 2",
			Argv:        []string{"uuidv7", "--now-ms", "1700000000000", "--count", "2", "--rand-hex", "0cc318c4dc0c0c07398f"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_negative_now_ms",
			Category:    CategoryAdversarial,
			Description: "Negative --now-ms exits 2",
			Argv:        []string{"uuidv7", "--now-ms", "-1"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_filter_level",
			Category:    CategoryAdversarial,
			Description: "Unknown level in --filter app=bogus exits 2",
			Argv:        []string{"log", "--filter", "app=bogus"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_rotation_fd_and_throughput",
			Category:    CategoryStress,
			Description: "Stream N=2,000 vs 10N=20,000 JSONL events through 250+ size-based rotations with zero FD leaks",
			Argv:        []string{"log", "--out", "app.log", "--max-bytes", "4096", "--max-backups", "5", "--now-ms", "1700000000000", "--step-ms", "1", "--seed", "99"},
			Sandbox:     true,
			StdinGen:    genRotationEvents(20_000),
			Oracle:      verifyRotatedLogs(4096, 5, 20_000, 1700000000000, 1),
			Timeout:     30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"log", "--out", "app.log", "--max-bytes", "4096", "--max-backups", "5", "--now-ms", "1700000000000", "--step-ms", "1", "--seed", "99"},
					SmallStdinGen: genRotationEvents(2_000),
					SmallOracle:   verifyRotatedLogs(4096, 5, 2_000, 1700000000000, 1),
					SmallTimeout:  30 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	}
}
