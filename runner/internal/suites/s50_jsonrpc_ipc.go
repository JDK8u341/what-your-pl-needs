package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func suite50JsonrpcIPC() ChallengeSuite {
	return ChallengeSuite{
		ID:              50,
		Slug:            "jsonrpc-ipc",
		Title:           "Content-Length Framed JSON-RPC 2.0 Local IPC Bridge",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "cli-stdio+fs-sandbox",
		DesignPressures: []string{"DP-07", "DP-08", "DP-15"},
		Reuses:          []int{1, 11, 12, 20, 45, 47},
		Cases:           buildCases50JsonrpcIPC,
	}
}

func makeLSPFrame(payload string) []byte {
	return []byte(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(payload), payload))
}

func readAllLSPFrames(raw []byte) ([][]byte, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	var frames [][]byte
	for {
		contentLen := -1
		for {
			line, err := br.ReadString('\n')
			if err == io.EOF && line == "" {
				if contentLen >= 0 {
					return nil, fmt.Errorf("unexpected EOF inside headers")
				}
				return frames, nil
			}
			if err != nil {
				return nil, err
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if idx := strings.IndexByte(line, ':'); idx > 0 {
				k := strings.ToLower(strings.TrimSpace(line[:idx]))
				v := strings.TrimSpace(line[idx+1:])
				if k == "content-length" {
					n, perr := strconv.Atoi(v)
					if perr != nil || n < 0 {
						return nil, fmt.Errorf("invalid Content-Length %q", v)
					}
					contentLen = n
				}
			}
		}
		if contentLen < 0 {
			return nil, fmt.Errorf("missing Content-Length")
		}
		body := make([]byte, contentLen)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, err
		}
		frames = append(frames, body)
	}
}

func buildCases50JsonrpcIPC() []TestCase {
	return []TestCase{
		{
			Name:     "jsonrpc_kv_lifecycle_and_restart",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "rpc_db")
				var in1 bytes.Buffer
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"alpha","value":"v1"},"id":1}`))
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"alpha","value":"v2"},"id":2}`))
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"beta","value":"gone"},"id":3}`))
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.del","params":{"key":"beta"},"id":4}`))
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.compact","params":{},"id":5}`))
				in1.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"rpc.shutdown","params":{},"id":6}`))

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), ctx.WorkDir, ctx.Env, in1.Bytes(), ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("serve1 exit=%d err=%s", r1.ExitCode, r1.Stderr)}
				}
				frames1, err := readAllLSPFrames(r1.Stdout)
				if err != nil || len(frames1) != 6 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 6 frames, got %d err=%v", len(frames1), err)}
				}

				// Restart on same db (verifies LOCK released & WAL persistence!)
				var in2 bytes.Buffer
				in2.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.get","params":{"key":"alpha"},"id":10}`))
				in2.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.get","params":{"key":"beta"},"id":11}`))
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), ctx.WorkDir, ctx.Env, in2.Bytes(), ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("serve2 exit=%d err=%s", r2.ExitCode, r2.Stderr)}
				}
				frames2, err := readAllLSPFrames(r2.Stdout)
				if err != nil || len(frames2) != 2 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("serve2 frames=%d err=%v", len(frames2), err)}
				}
				if !strings.Contains(string(frames2[0]), `"value":"v2"`) || !strings.Contains(string(frames2[1]), `"found":false`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("restart state mismatch: %s / %s", frames2[0], frames2[1])}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
		{
			Name:     "jsonrpc20_spec_errors_notifications_batches",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "spec_db")
				var in bytes.Buffer
				// Notification (silent)
				in.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.put","params":["posKey","posVal"]}`))
				// Positional get
				in.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.get","params":["posKey"],"id":"g1"}`))
				// Parse error (-32700)
				in.Write(makeLSPFrame(`{broken json`))
				// Invalid request (-32600)
				in.Write(makeLSPFrame(`{"jsonrpc":"1.0","method":"rpc.echo","id":2}`))
				// Method not found (-32601)
				in.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"unknown.fn","id":3}`))
				// Invalid params (-32602)
				in.Write(makeLSPFrame(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":123},"id":4}`))
				// Empty batch (-32600)
				in.Write(makeLSPFrame(`[]`))
				// All-notification batch (0 bytes emitted!)
				in.Write(makeLSPFrame(`[{"jsonrpc":"2.0","method":"rpc.echo","params":{"a":1}},{"jsonrpc":"2.0","method":"unknown.notif"}]`))
				// Mixed batch
				in.Write(makeLSPFrame(`[{"jsonrpc":"2.0","method":"rpc.echo","params":{"ok":1},"id":5},{"jsonrpc":"2.0","method":"rpc.echo","params":{"silent":true}},{"jsonrpc":"2.0","method":"nope","id":6}]`))

				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), ctx.WorkDir, ctx.Env, in.Bytes(), ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("exit=%d err=%s", res.ExitCode, res.Stderr)}
				}
				frames, err := readAllLSPFrames(res.Stdout)
				if err != nil || len(frames) != 7 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 7 frames (silent notifs omitted), got %d err=%v", len(frames), err)}
				}
				if !strings.Contains(string(frames[0]), `"posVal"`) ||
					!strings.Contains(string(frames[1]), `-32700`) ||
					!strings.Contains(string(frames[2]), `-32600`) ||
					!strings.Contains(string(frames[3]), `-32601`) ||
					!strings.Contains(string(frames[4]), `-32602`) ||
					!strings.Contains(string(frames[5]), `-32600`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("error codes mismatch: %s | %s | %s | %s | %s", frames[1], frames[2], frames[3], frames[4], frames[5])}
				}
				var batchArr []any
				if err := json.Unmarshal(frames[6], &batchArr); err != nil || len(batchArr) != 2 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 2-element batch response, got %s", frames[6])}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "one_byte_drip_utf8_and_coalesced_half_close",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "drip_db")
				mp, err := ctx.StartManaged(ManagedProcSpec{
					Argv:           append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db),
					CommandBaseDir: ctx.CommandBaseDir,
					WorkDir:        ctx.WorkDir,
					Env:            ctx.Env,
					Timeout:        ctx.Timeout,
				})
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}

				// 1. Multi-byte UTF-8 Emoji payload ("café🚀") written 1 byte at a time!
				dripFrame := makeLSPFrame(`{"jsonrpc":"2.0","method":"rpc.echo","params":{"text":"café🚀"},"id":1}`)
				for i := 0; i < len(dripFrame); i++ {
					if _, werr := mp.Stdin().Write(dripFrame[i : i+1]); werr != nil {
						_ = mp.Kill()
						return CustomRunResult{Passed: false, Message: werr.Error()}
					}
				}

				// 2. 10 complete frames coalesced into a single Write(), followed by immediate Close()!
				var coal bytes.Buffer
				for i := 2; i <= 11; i++ {
					coal.Write(makeLSPFrame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"c%d","value":"v%d"},"id":%d}`, i, i, i)))
				}
				if _, werr := mp.Stdin().Write(coal.Bytes()); werr != nil {
					_ = mp.Kill()
					return CustomRunResult{Passed: false, Message: werr.Error()}
				}
				_ = mp.Stdin().Close()

				out := mp.Wait(ctx.Timeout)
				if out.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("half-close exit=%d err=%s", out.ExitCode, out.Stderr)}
				}
				frames, ferr := readAllLSPFrames(out.Stdout)
				if ferr != nil || len(frames) != 11 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 11 responses, got %d ferr=%v", len(frames), ferr)}
				}
				if !strings.Contains(string(frames[0]), "café🚀") {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("UTF-8 emoji corrupted: %s", frames[0])}
				}
				return CustomRunResult{Passed: true, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes}
			},
		},
		{
			Name:     "truncated_frame_and_oversized_length",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "trunc_db")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), ctx.WorkDir, ctx.Env, []byte("Content-Length: 50\r\n\r\npartial"), ctx.Timeout)
				if r1.ExitCode != 1 || len(bytes.TrimSpace(r1.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("truncated body expected exit 1, got %d", r1.ExitCode)}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db, "--max-frame-bytes", "64"), ctx.WorkDir, ctx.Env, []byte("Content-Length: 1024\r\n\r\n{}"), ctx.Timeout)
				if r2.ExitCode != 1 || len(bytes.TrimSpace(r2.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("oversized frame expected exit 1, got %d", r2.ExitCode)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration}
			},
		},
		{
			Name:     "stress_5k_coalesced_and_chunked_frames",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeJSONRPCStressRun(500),
				},
			},
			CustomRun: makeJSONRPCStressRun(5000),
		},
	}
}

func makeJSONRPCStressRun(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		db := filepath.Join(ctx.WorkDir, fmt.Sprintf("rpc_scale_%d", n))
		var in bytes.Buffer
		for i := 0; i < n; i++ {
			if i%2 == 0 {
				in.Write(makeLSPFrame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"k%d","value":"val_%d"},"id":%d}`, i%200, i, i+1)))
			} else {
				in.Write(makeLSPFrame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"kv.get","params":{"key":"k%d"},"id":%d}`, (i-1)%200, i+1)))
			}
		}
		res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), ctx.WorkDir, ctx.Env, in.Bytes(), ctx.Timeout)
		if res.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("rpc scale %d exit=%d err=%s", n, res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		frames, err := readAllLSPFrames(res.Stdout)
		if err != nil || len(frames) != n {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("rpc scale %d frames=%d want=%d err=%v", n, len(frames), n, err)}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}
