package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
	var frames [][]byte
	for len(raw) > 0 {
		end := bytes.Index(raw, []byte("\r\n\r\n"))
		if end < 0 {
			return nil, fmt.Errorf("incomplete frame header")
		}
		n := -1
		for _, line := range strings.Split(string(raw[:end]), "\r\n") {
			name, val, ok := strings.Cut(line, ":")
			if !ok || name == "" {
				return nil, fmt.Errorf("invalid frame header")
			}
			if !strings.EqualFold(name, "Content-Length") {
				continue
			}
			if n != -1 {
				return nil, fmt.Errorf("duplicate Content-Length")
			}
			val = strings.Trim(val, " \t")
			if val == "" || strings.Trim(val, "0123456789") != "" {
				return nil, fmt.Errorf("invalid Content-Length")
			}
			var err error
			n, err = strconv.Atoi(val)
			if err != nil {
				return nil, fmt.Errorf("invalid Content-Length")
			}
		}
		raw = raw[end+4:]
		if n < 0 || n > len(raw) {
			return nil, fmt.Errorf("missing length or truncated frame")
		}
		frames = append(frames, raw[:n])
		raw = raw[n:]
	}
	return frames, nil
}

// Verify JSON semantics, not a serializer's choice of Unicode escapes,
// whitespace, or key order. Responses may arrive out of order: use the ID.
type rpcWant struct {
	id      any
	result  any
	code    int
	compact bool
}

func rpcOK(id, result any) rpcWant    { return rpcWant{id: id, result: result} }
func rpcErr(id any, code int) rpcWant { return rpcWant{id: id, code: code} }
func rpcN(i int) float64              { return float64(i) } // All numeric IDs in these fixtures are exact small integers.
func rpcWriteOK() map[string]any      { return map[string]any{"ok": true} }
func rpcGetVal(s any) map[string]any  { return map[string]any{"found": s != nil, "value": s} }
func verifyRPCReplies(frames [][]byte, wants []rpcWant) error {
	if len(frames) != len(wants) {
		return fmt.Errorf("got %d replies, want %d", len(frames), len(wants))
	}
	// A pair can share a null ID (e.g. malformed JSON and the empty batch).
	byID := make(map[any][]rpcWant, len(wants))
	for _, w := range wants {
		byID[w.id] = append(byID[w.id], w)
	}
	for _, frame := range frames {
		var m map[string]any
		if err := json.Unmarshal(frame, &m); err != nil || !utf8.Valid(frame) || m["jsonrpc"] != "2.0" {
			return fmt.Errorf("invalid JSON-RPC response")
		}
		id, ok := m["id"]
		if !ok {
			return fmt.Errorf("missing id")
		}
		switch id.(type) {
		case string, float64, nil:
		default:
			return fmt.Errorf("invalid id type")
		}
		list := byID[id]
		hit := -1
		for i, w := range list {
			got, hasResult := m["result"]
			rawErr, hasErr := m["error"]
			if w.code != 0 {
				e, ok := rawErr.(map[string]any)
				if !hasErr || hasResult || !ok || e["code"] != float64(w.code) {
					continue
				}
				if _, ok := e["message"].(string); !ok {
					continue
				}
			} else {
				if !hasResult || hasErr {
					continue
				}
				if w.compact {
					obj, ok := got.(map[string]any)
					if !ok {
						continue
					}
					live, ok1 := obj["live_keys"].(float64)
					before, ok2 := obj["before_bytes"].(float64)
					after, ok3 := obj["after_bytes"].(float64)
					if !ok1 || !ok2 || !ok3 || live != 1 || before <= 0 || after <= 0 {
						continue
					}
				} else if !reflect.DeepEqual(got, w.result) {
					continue
				}
			}
			hit = i
			break
		}
		if hit < 0 {
			return fmt.Errorf("unexpected/incorrect response for id=%v", id)
		}
		byID[id] = append(list[:hit], list[hit+1:]...)
	}
	return nil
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

				okReply := rpcWriteOK()
				if err := verifyRPCReplies(frames1, []rpcWant{rpcOK(rpcN(1), okReply), rpcOK(rpcN(2), okReply), rpcOK(rpcN(3), okReply), rpcOK(rpcN(4), okReply), {id: rpcN(5), compact: true}, rpcOK(rpcN(6), okReply)}); err != nil {
					return CustomRunResult{Message: err.Error()}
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
				if err := verifyRPCReplies(frames2, []rpcWant{rpcOK(rpcN(10), rpcGetVal("v2")), rpcOK(rpcN(11), rpcGetVal(nil))}); err != nil {
					return CustomRunResult{Message: err.Error()}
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
				var single, batch [][]byte
				for _, frame := range frames {
					t := bytes.TrimSpace(frame)
					if len(t) > 0 && t[0] == '[' {
						if batch != nil {
							return CustomRunResult{Message: "duplicate batch"}
						}
						var a []json.RawMessage
						if err := json.Unmarshal(t, &a); err != nil {
							return CustomRunResult{Message: "invalid response batch"}
						}
						for _, v := range a {
							batch = append(batch, v)
						}
					} else {
						single = append(single, t)
					}
				}
				wants := []rpcWant{rpcOK("g1", rpcGetVal("posVal")), rpcErr(nil, -32700), rpcErr(rpcN(2), -32600), rpcErr(rpcN(3), -32601), rpcErr(rpcN(4), -32602), rpcErr(nil, -32600)}
				if err := verifyRPCReplies(single, wants); err != nil {
					// JSON-RPC permits null for an invalid request whose ID cannot be established.
					wants[2].id = nil
					if err := verifyRPCReplies(single, wants); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
				}
				if err := verifyRPCReplies(batch, []rpcWant{rpcOK(rpcN(5), map[string]any{"ok": rpcN(1)}), rpcErr(rpcN(6), -32601)}); err != nil {
					return CustomRunResult{Message: err.Error()}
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
				wants := []rpcWant{rpcOK(rpcN(1), map[string]any{"text": "café🚀"})}
				for id := 2; id <= 11; id++ {
					wants = append(wants, rpcOK(rpcN(id), rpcWriteOK()))
				}
				if err := verifyRPCReplies(frames, wants); err != nil {
					return CustomRunResult{Message: err.Error()}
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
		var wants []rpcWant
		for i := 0; i < n; i++ {
			if i%2 == 0 {
				wants = append(wants, rpcOK(rpcN(i+1), rpcWriteOK()))
				in.Write(makeLSPFrame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"k%d","value":"val_%d"},"id":%d}`, i%200, i, i+1)))
			} else {
				wants = append(wants, rpcOK(rpcN(i+1), rpcGetVal(fmt.Sprintf("val_%d", i-1))))
				in.Write(makeLSPFrame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"kv.get","params":{"key":"k%d"},"id":%d}`, (i-1)%200, i+1)))
			}
		}
		mp, err := ctx.StartManaged(ManagedProcSpec{Argv: append(append([]string(nil), ctx.BaseCmd...), "serve", "--db", db), CommandBaseDir: ctx.CommandBaseDir, WorkDir: ctx.WorkDir, Env: ctx.Env, Timeout: ctx.Timeout})
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		// Bound the writer as well as the reader if the child never consumes stdin.
		done := make(chan error, 1)
		go func() {
			w := mp.Stdin()
			defer w.Close()
			raw := in.Bytes()
			steps := []int{1, 17, 4093, 73, 8191}
			for i := 0; len(raw) > 0; i++ {
				n := min(len(raw), steps[i%len(steps)])
				k, e := w.Write(raw[:n])
				if e != nil {
					done <- e
					return
				}
				if k != n {
					done <- fmt.Errorf("short write")
					return
				}
				raw = raw[n:]
			}
			done <- nil
		}()
		res := mp.Wait(ctx.Timeout)
		if e := <-done; e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		if res.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("rpc scale %d exit=%d err=%s", n, res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		frames, err := readAllLSPFrames(res.Stdout)
		if err != nil || len(frames) != n {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("rpc scale %d frames=%d want=%d err=%v", n, len(frames), n, err)}
		}
		if err := verifyRPCReplies(frames, wants); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}
