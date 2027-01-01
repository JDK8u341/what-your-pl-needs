package suites

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStage5SuitesStructuralIntegrity(t *testing.T) {
	all := DefaultRegistry().All()
	if len(all) < 50 {
		t.Fatalf("DefaultRegistry has %d suites, want at least 50 (#01-#50)", len(all))
	}

	stage5, err := DefaultRegistry().Select("41-50")
	if err != nil || len(stage5) != 10 {
		t.Fatalf("Select(41-50) = (%d, %v), want 10", len(stage5), err)
	}

	wantSlugs := []string{
		"fswalk",
		"fs-snap",
		"minibuild",
		"minish",
		"proc-supervise",
		"tarbackup",
		"wal-kv",
		"bench-tap",
		"cdc-sync",
		"jsonrpc-ipc",
	}

	totalG1, totalG2 := 0, 0
	for i, s := range stage5 {
		wantID := 41 + i
		if s.ID != wantID {
			t.Fatalf("suite[%d].ID = %d, want %d", i, s.ID, wantID)
		}
		if s.Slug != wantSlugs[i] {
			t.Fatalf("suite #%02d slug = %q, want %q", s.ID, s.Slug, wantSlugs[i])
		}
		if s.Stage != 5 {
			t.Fatalf("suite #%02d stage = %d, want 5", s.ID, s.Stage)
		}
		wantTier := "L3"
		if s.ID == 41 || s.ID == 42 {
			wantTier = "L1"
		} else if s.ID == 45 || s.ID == 48 {
			wantTier = "L2+L3"
		}
		if s.HostTier != wantTier {
			t.Fatalf("suite #%02d host tier = %q, want %q", s.ID, s.HostTier, wantTier)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%02d missing DesignPressures", s.ID)
		}
		for _, dep := range s.Reuses {
			if dep >= s.ID || dep < 1 {
				t.Fatalf("suite #%02d has invalid forward/self dependency #%02d", s.ID, dep)
			}
		}
		if s.Cases == nil {
			t.Fatalf("suite #%02d has nil Cases func", s.ID)
		}

		cases := s.Cases()
		if len(cases) == 0 {
			t.Fatalf("suite #%02d returned 0 test cases", s.ID)
		}

		seenNames := make(map[string]bool)
		gate1Count, gate2Count := 0, 0
		for _, tc := range cases {
			if tc.Name == "" {
				t.Fatalf("suite #%02d has unnamed test case", s.ID)
			}
			if seenNames[tc.Name] {
				t.Fatalf("suite #%02d has duplicate test case name %q", s.ID, tc.Name)
			}
			seenNames[tc.Name] = true
			if tc.Category.Gate() == 1 {
				gate1Count++
			} else {
				gate2Count++
			}
			if err := ValidateTestCase(s.ID, tc); err != nil {
				t.Fatal(err)
			}
		}
		if gate1Count < 4 {
			t.Fatalf("suite #%02d has %d Gate 1 cases, want >= 4", s.ID, gate1Count)
		}
		if gate2Count < 1 {
			t.Fatalf("suite #%02d has %d Gate 2 cases, want >= 1", s.ID, gate2Count)
		}
		totalG1 += gate1Count
		totalG2 += gate2Count
	}

	if totalG1 < 40 {
		t.Fatalf("Stage 5 total Gate 1 cases = %d, want >= 40", totalG1)
	}
	if totalG2 < 10 {
		t.Fatalf("Stage 5 total Gate 2 cases = %d, want >= 10", totalG2)
	}
}

func TestStage5NegativeRejectionRegressions(t *testing.T) {
	// 1. #50 readAllLSPFrames must accept valid UTF-8 coalesced frames and reject corrupted framing.
	f1 := makeLSPFrame(`{"jsonrpc":"2.0","result":{"msg":"café🚀"},"id":1}`)
	f2 := makeLSPFrame(`{"jsonrpc":"2.0","result":null,"id":2}`)
	gotFrames, err := readAllLSPFrames(append(append([]byte(nil), f1...), f2...))
	if err != nil || len(gotFrames) != 2 {
		t.Fatalf("readAllLSPFrames rejected valid frames: len=%d err=%v", len(gotFrames), err)
	}
	badFramings := [][]byte{
		[]byte("Content-Length: 20\r\n\r\nshort"),
		[]byte("Content-Type: application/json\r\n\r\n{}"),
		[]byte("Content-Length: -5\r\n\r\n"),
		[]byte("Content-Length: abc\r\n\r\n"),
		[]byte("Content-Length: 4\r\n"),
	}
	for i, bad := range badFramings {
		if _, berr := readAllLSPFrames(bad); berr == nil {
			t.Fatalf("readAllLSPFrames accepted malformed frame #%d: %q", i, bad)
		}
	}

	// 2. Verify Stage 5 CustomRun test cases fail closed when fed a bogus stub RunProcess.
	stubCtx := func(name string, exitCode int, stdout, stderr []byte) CustomRunContext {
		dir := filepath.Join(t.TempDir(), name)
		_ = os.MkdirAll(dir, 0o755)
		return CustomRunContext{
			Ctx:     context.Background(),
			BaseCmd: []string{"bogus-stub"},
			WorkDir: dir,
			Timeout: 5 * time.Second,
			RunProcess: func(_ []string, _ string, _ map[string]string, _ []byte, _ time.Duration) SubprocessOutcome {
				return SubprocessOutcome{
					ExitCode: exitCode,
					Stdout:   stdout,
					Stderr:   stderr,
					Duration: time.Millisecond,
				}
			},
		}
	}

	// #41 fswalk rejects wrong path list
	cases41 := suite41Fswalk().Cases()
	if res := cases41[0].CustomRun(stubCtx("41", 0, []byte("wrong.txt\n"), nil)); res.Passed {
		t.Fatal("#41 basic_walk_sort_and_filters accepted bogus stdout!")
	}
	if res := cases41[4].CustomRun(stubCtx("41_cli", 0, nil, nil)); res.Passed {
		t.Fatal("#41 cli_errors_and_missing_root accepted exit 0!")
	}

	// #42 fs-snap rejects invalid merkle / exit 0 on tampered verify
	cases42 := suite42FsSnap().Cases()
	if res := cases42[0].CustomRun(stubCtx("42", 0, []byte(`{"merkle_root":"short"}`), nil)); res.Passed {
		t.Fatal("#42 create_and_verify_roundtrip accepted short merkle_root!")
	}
	if res := cases42[2].CustomRun(stubCtx("42_tamp", 0, []byte(`{"ok":true}`), nil)); res.Passed {
		t.Fatal("#42 verify_tamper accepted ok:true!")
	}

	// #46 tarbackup adversarial cases reject exit 0 / missing stderr on tampered or symlink-escape archive
	cases46 := suite46Tarbackup().Cases()
	if res := cases46[3].CustomRun(stubCtx("46_tamp", 0, nil, nil)); res.Passed {
		t.Fatal("#46 aead_one_bit_tamper_fail_closed accepted exit 0!")
	}
	if res := cases46[4].CustomRun(stubCtx("46_sym", 0, nil, nil)); res.Passed {
		t.Fatal("#46 two_step_symlink_escape_blocked accepted exit 0!")
	}

	// #47 wal-kv rejects missing value / exit 0 on lock or torn write
	cases47 := suite47WalKV().Cases()
	if res := cases47[0].CustomRun(stubCtx("47", 0, []byte("stale\n"), nil)); res.Passed {
		t.Fatal("#47 put_get_del_restart_roundtrip accepted wrong value!")
	}

	// #48 bench-tap rejects inaccurate median/iqr statistics
	cases48 := suite48BenchTap().Cases()
	bogusStats := []byte(`{"outliers":0,"filtered_count":7,"median_us":99.0,"iqr_us":0.0,"filtered_mean_us":1.0,"mean_us":1.0,"p95_us":1.0}`)
	if res := cases48[1].CustomRun(stubCtx("48_stats", 0, bogusStats, nil)); res.Passed {
		t.Fatal("#48 bench_samples_json_quantiles_and_iqr accepted inaccurate stats!")
	}

	// #49 cdc-sync rejects invalid bounds exit 0 and wrong chunk sum
	cases49 := suite49CdcSync().Cases()
	if res := cases49[0].CustomRun(stubCtx("49_chunk", 0, []byte(`{"file_size":1,"chunks":[]}`), nil)); res.Passed {
		t.Fatal("#49 chunk_bounds_and_determinism accepted wrong chunk sum!")
	}
	if res := cases49[4].CustomRun(stubCtx("49_cli", 0, nil, nil)); res.Passed {
		t.Fatal("#49 invalid_bounds_and_cli_errors accepted exit 0!")
	}

	// #50 jsonrpc-ipc rejects truncated/oversized exit 0 and missing error codes
	cases50 := suite50JsonrpcIPC().Cases()
	if res := cases50[1].CustomRun(stubCtx("50_spec", 0, makeLSPFrame(`{"jsonrpc":"2.0","id":1,"result":{}}`), nil)); res.Passed {
		t.Fatal("#50 jsonrpc20_spec_errors_notifications_batches accepted missing frames!")
	}
	if res := cases50[3].CustomRun(stubCtx("50_trunc", 0, nil, nil)); res.Passed {
		t.Fatal("#50 truncated_frame_and_oversized_length accepted exit 0!")
	}
}
