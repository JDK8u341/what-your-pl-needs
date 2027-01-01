package suites

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func suite44Minish() ChallengeSuite {
	return ChallengeSuite{
		ID:              44,
		Slug:            "minish",
		Title:           "POSIX-Subset Shell, Pipeline Process Groups & Broken-Pipe Cleanup",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "fs-sandbox+cli-stdio",
		DesignPressures: []string{"DP-07", "DP-08"},
		Reuses:          []int{3, 7, 31, 41, 43},
		Cases:           buildCases44Minish,
	}
}

const minishHelperC = `
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <io.h>
#include <fcntl.h>
#endif

int main(int argc, char **argv) {
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
    _setmode(_fileno(stderr), _O_BINARY);
#endif
    if (argc < 2) return 2;
    if (strcmp(argv[1], "upper") == 0) {
        unsigned char buf[16384];
        size_t n;
        while ((n = fread(buf, 1, sizeof(buf), stdin)) > 0) {
            for (size_t i = 0; i < n; i++) {
                if (buf[i] >= 'a' && buf[i] <= 'z') buf[i] -= 32;
            }
            fwrite(buf, 1, n, stdout);
        }
        return 0;
    }
    if (strcmp(argv[1], "xor") == 0 && argc >= 3) {
        unsigned char key = (unsigned char)(atoi(argv[2]) & 0xFF);
        unsigned char buf[32768];
        size_t n;
        while ((n = fread(buf, 1, sizeof(buf), stdin)) > 0) {
            for (size_t i = 0; i < n; i++) buf[i] ^= key;
            fwrite(buf, 1, n, stdout);
        }
        return 0;
    }
    if (strcmp(argv[1], "head") == 0 && argc >= 3) {
        int limit = atoi(argv[2]);
        int lines = 0;
        int ch;
        while (lines < limit && (ch = getchar()) != EOF) {
            putchar(ch);
            if (ch == '\n') lines++;
        }
        fflush(stdout);
        return 0;
    }
    if (strcmp(argv[1], "flood") == 0 && argc >= 3) {
        int count = atoi(argv[2]);
        for (int i = 1; i <= count; i++) {
            if (printf("line-%06d-payload-0123456789abcdef\n", i) < 0) return 0;
        }
        return 0;
    }
    if (strcmp(argv[1], "emit_both") == 0) {
        fprintf(stdout, "OUT\n");
        fflush(stdout);
        fprintf(stderr, "ERR\n");
        fflush(stderr);
        return 0;
    }
    if (strcmp(argv[1], "gen_bytes") == 0 && argc >= 3) {
        long total = atol(argv[2]);
        unsigned char blk[32768];
        for (int i = 0; i < 32768; i++) blk[i] = (unsigned char)('a' + (i % 26));
        while (total > 0) {
            size_t w = total > 32768 ? 32768 : (size_t)total;
            fwrite(blk, 1, w, stdout);
            total -= (long)w;
        }
        return 0;
    }
    return 2;
}
`

func buildMinishEnvWithHelper(ctx CustomRunContext) (map[string]string, string, error) {
	helper, err := ctx.BuildCFixtureExec("msh_helper", map[string][]byte{
		"main.c": []byte(minishHelperC),
	})
	if err != nil {
		return nil, "", err
	}
	env := make(map[string]string, len(ctx.Env)+1)
	for k, v := range ctx.Env {
		env[k] = v
	}
	hDir := filepath.Dir(helper)
	if oldPath, ok := env["PATH"]; ok && oldPath != "" {
		env["PATH"] = hDir + string(os.PathListSeparator) + oldPath
	} else {
		env["PATH"] = hDir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	return env, filepath.Base(helper), nil
}

func buildCases44Minish() []TestCase {
	return []TestCase{
		{
			Name:     "quoting_vars_and_builtins",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				ws := filepath.Join(ctx.WorkDir, "q")
				_ = os.MkdirAll(filepath.Join(ws, "sub"), 0o755)
				script := "export GREET=\"hello\\ world\"\necho \"$GREET\" '$GREET' ${GREET}\nfalse || echo status:$?\ntrue && echo ok\ncd sub && pwd\n"
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", script), ws, ctx.Env, nil, ctx.Timeout)
				subAbs, _ := filepath.Abs(filepath.Join(ws, "sub"))
				wantSub := filepath.ToSlash(subAbs)
				got := string(res.Stdout)
				wantPrefix := "hello\\ world $GREET hello\\ world\nstatus:1\nok\n"
				// Note: double quotes preserve backslash before space in POSIX sh (`"\ "` stays `"\ "`)
				if res.ExitCode != 0 || !strings.HasPrefix(got, wantPrefix) || filepath.ToSlash(strings.TrimPrefix(got, wantPrefix)) != wantSub+"\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("quoting mismatch: code=%d got=%q wantPrefix=%q wantSub=%q stderr=%s", res.ExitCode, got, wantPrefix, wantSub, res.Stderr), ExitCode: res.ExitCode}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "redirections_order_and_globs",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				env, hName, err := buildMinishEnvWithHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "rg")
				_ = os.MkdirAll(ws, 0o755)
				_ = os.WriteFile(filepath.Join(ws, "b.dat"), []byte("1"), 0o644)
				_ = os.WriteFile(filepath.Join(ws, "a.dat"), []byte("1"), 0o644)
				_ = os.WriteFile(filepath.Join(ws, "in.txt"), []byte("hello"), 0o644)

				script := fmt.Sprintf(`
echo *.dat > out.log
echo '*.dat' >> out.log
echo *.nomatch >> out.log
%s upper < in.txt >> out.log
%s emit_both > order1.log 2>&1
%s emit_both 2>&1 > order2.log
`, hName, hName, hName)
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", script), ws, env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("exit=%d stderr=%s", res.ExitCode, res.Stderr)}
				}
				outLog, _ := os.ReadFile(filepath.Join(ws, "out.log"))
				wantOut := "a.dat b.dat\n*.dat\n*.nomatch\nHELLO"
				if string(outLog) != wantOut {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("out.log got=%q want=%q", outLog, wantOut)}
				}
				o1, _ := os.ReadFile(filepath.Join(ws, "order1.log"))
				o2, _ := os.ReadFile(filepath.Join(ws, "order2.log"))
				if string(o1) != "OUT\nERR\n" || string(o2) != "OUT\n" || string(res.Stdout) != "ERR\n" || string(res.Stderr) != "" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("redir order mismatch: o1=%q o2=%q stdout=%q stderr=%q", o1, o2, res.Stdout, res.Stderr)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "three_stage_pipeline_and_subshell_isolation",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				env, hName, err := buildMinishEnvWithHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "pipe3")
				_ = os.MkdirAll(filepath.Join(ws, "sub"), 0o755)
				script := fmt.Sprintf(`
export X=parent
echo "abc" | %s upper | %s head 1
cd sub | export X=mutated
echo "$X"
pwd
`, hName, hName)
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", script), ws, env, nil, ctx.Timeout)
				wsAbs, _ := filepath.Abs(ws)
				wantLines := "ABC\nparent\n" + filepath.ToSlash(wsAbs) + "\n"
				gotNorm := filepath.ToSlash(string(res.Stdout))
				if res.ExitCode != 0 || gotNorm != wantLines {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("pipe isolation mismatch: code=%d got=%q want=%q stderr=%s", res.ExitCode, gotNorm, wantLines, res.Stderr)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "broken_pipe_early_exit",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				env, hName, err := buildMinishEnvWithHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "sigpipe")
				_ = os.MkdirAll(ws, 0o755)
				// 180,000 lines (~6.3 MB) piped into head 5 -> upstream receives broken pipe & exits promptly
				script := fmt.Sprintf("%s flood 180000 | %s head 5\necho survived\n", hName, hName)
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", script), ws, env, nil, ctx.Timeout)
				want := "line-000001-payload-0123456789abcdef\nline-000002-payload-0123456789abcdef\nline-000003-payload-0123456789abcdef\nline-000004-payload-0123456789abcdef\nline-000005-payload-0123456789abcdef\nsurvived\n"
				if res.TimedOut || res.ExitCode != 0 || string(res.Stdout) != want {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("broken pipe mismatch: code=%d timedOut=%v got=%q", res.ExitCode, res.TimedOut, res.Stdout)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "syntax_and_missing_cmd_errors",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				rSyn := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", `echo "unterminated`), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rSyn.ExitCode != 2 || len(bytes.TrimSpace(rSyn.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("syntax expected exit 2, got %d", rSyn.ExitCode)}
				}
				rRedir := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", `echo hi < missing_input.txt`), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rRedir.ExitCode != 1 || len(bytes.TrimSpace(rRedir.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing redir expected exit 1, got %d", rRedir.ExitCode)}
				}
				r127 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", `definitely_no_such_cmd_xyz; echo code:$?`), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r127.ExitCode != 0 || len(bytes.TrimSpace(r127.Stderr)) == 0 || string(r127.Stdout) != "code:127\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing cmd expected code:127, got %q", r127.Stdout)}
				}
				missing := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", "definitely_no_such_cmd_xyz"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if missing.ExitCode != 127 || len(bytes.TrimSpace(missing.Stderr)) == 0 {
					return CustomRunResult{Message: "standalone missing command must exit 127 with diagnostic"}
				}
				return CustomRunResult{Passed: true, Duration: rSyn.Duration + rRedir.Duration + r127.Duration + missing.Duration}
			},
		},
		{
			Name:     "stress_5stage_5mb_pipeline",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makePipelineScalingRun(512 * 1024),
				},
			},
			CustomRun: makePipelineScalingRun(5 * 1024 * 1024),
		},
	}
}

func makePipelineScalingRun(totalBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		env, hName, err := buildMinishEnvWithHelper(ctx)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		// 5-stage pipeline: gen -> upper -> xor 0x15 -> xor 0x15 -> upper
		// Net transform over 'a'..'z' repeating payload is exact uppercase 'A'..'Z'!
		script := fmt.Sprintf("%s gen_bytes %d | %s upper | %s xor 21 | %s xor 21 | %s upper", hName, totalBytes, hName, hName, hName, hName)
		res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-c", script), ctx.WorkDir, env, nil, ctx.Timeout)
		if res.ExitCode != 0 || len(res.Stdout) != totalBytes {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("5stage %d exit=%d len=%d stderr=%s", totalBytes, res.ExitCode, len(res.Stdout), res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		exp := make([]byte, totalBytes)
		for i := 0; i < totalBytes; i++ {
			exp[i] = byte('A' + ((i % 32768) % 26))
		}
		h1 := sha256.Sum256(res.Stdout)
		h2 := sha256.Sum256(exp)
		if h1 != h2 {
			return CustomRunResult{Passed: false, Message: "5-stage SHA-256 mismatch", ExitCode: 1, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}
