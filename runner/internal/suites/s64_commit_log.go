package suites

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s64CommitLog() ChallengeSuite {
	return ChallengeSuite{
		ID:              64,
		Slug:            "commit-log",
		Title:           "Segmented Append-Only Commit Log Broker with Sparse Index",
		Stage:           7,
		HostTier:        "L1+L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-06", "DP-09", "DP-11", "DP-12"},
		Reuses:          []int{22, 24, 41, 47, 54},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "create_produce_fetch_roundtrip",
					Category:    "smoke",
					Description: "CREATE topic, PRODUCE records, FETCH sequential payloads, INFO high watermark, stdin EOF shutdown",
					Timeout:     10 * time.Second,
					CustomRun:   s64RunSmoke,
				},
				{
					Name:        "segment_rolling_and_sparse_index_seek",
					Category:    "conformance",
					Description: "Small --segment-bytes rolls >=5 segments with 20-digit filenames and exact sparse index random seeks",
					Timeout:     12 * time.Second,
					CustomRun:   s64RunSegmentRollingAndIndex,
				},
				{
					Name:        "consumer_group_commit_offset_and_long_poll",
					Category:    "conformance",
					Description: "COMMIT/OFFSET group durability across restarts and FETCH wait_ms wakes immediately on PRODUCE",
					Timeout:     12 * time.Second,
					CustomRun:   s64RunConsumerGroupAndLongPoll,
				},
				{
					Name:        "crash_recovery_truncated_tail_and_retention",
					Category:    "conformance",
					Description: "Truncated CRC tail record on active segment repaired on restart and --retention-bytes drops oldest segment",
					Timeout:     15 * time.Second,
					CustomRun:   s64RunCrashTruncateAndRetention,
				},
				{
					Name:        "malformed_resp_and_out_of_range_offset",
					Category:    "adversarial",
					Description: "Reject OFFSET_OUT_OF_RANGE, unknown commands, and partial TCP close without crashing broker",
					Timeout:     10 * time.Second,
					CustomRun:   s64RunAdversarial,
				},
				{
					Name:               "stress_partition_throughput_and_recovery",
					Category:           "stress",
					Description:        "N=5000 vs 10N=50000 records across 4 partitions with rolling segments and restart read-back",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s64MakeStressRun(5000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s64MakeStressRun(50000),
				},
			}
		},
	}
}

type s64RESP struct {
	Kind byte // '+', '-', ':', '$', '*'
	Str  string
	Int  int64
	Arr  []s64RESP
}

func s64EncodeCmd(args ...string) []byte {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("*%d\r\n", len(args)))
	for _, a := range args {
		b.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(a), a))
	}
	return []byte(b.String())
}

func s64ReadRESP(r *bufio.Reader) (s64RESP, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return s64RESP{}, err
	}
	if len(line) < 3 || !strings.HasSuffix(line, "\r\n") {
		return s64RESP{}, fmt.Errorf("malformed resp line %q", line)
	}
	prefix := line[0]
	body := line[1 : len(line)-2]
	switch prefix {
	case '+', '-':
		return s64RESP{Kind: prefix, Str: body}, nil
	case ':':
		v, err := strconv.ParseInt(body, 10, 64)
		return s64RESP{Kind: ':', Int: v}, err
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil {
			return s64RESP{}, err
		}
		if n < 0 {
			return s64RESP{Kind: '$', Str: ""}, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return s64RESP{}, err
		}
		return s64RESP{Kind: '$', Str: string(buf[:n])}, nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil {
			return s64RESP{}, err
		}
		arr := make([]s64RESP, n)
		for i := 0; i < n; i++ {
			el, err := s64ReadRESP(r)
			if err != nil {
				return s64RESP{}, err
			}
			arr[i] = el
		}
		return s64RESP{Kind: '*', Arr: arr}, nil
	default:
		return s64RESP{}, fmt.Errorf("unknown resp prefix %q", prefix)
	}
}

func s64Do(conn net.Conn, r *bufio.Reader, args ...string) (s64RESP, error) {
	if _, err := conn.Write(s64EncodeCmd(args...)); err != nil {
		return s64RESP{}, err
	}
	return s64ReadRESP(r)
}

func s64StartServer(ctx CustomRunContext, dataDir string, extra ...string) (ManagedProc, string, error) {
	argv := append([]string{}, ctx.BaseCmd...)
	argv = append(argv, "--listen", "127.0.0.1:0", "--data-dir", dataDir)
	argv = append(argv, extra...)
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    argv,
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return nil, "", err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, "", err
	}
	return proc, addr, nil
}

func s64RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s64_smoke")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, addr, err := s64StartServer(ctx, dataDir)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	conn, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer conn.Close()
	r := bufio.NewReader(conn)

	res, err := s64Do(conn, r, "CREATE", "events", "2")
	if err != nil || res.Kind != '+' || res.Str != "OK" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("CREATE=%v err=%v", res, err)}
	}
	for i := 0; i < 5; i++ {
		p, err := s64Do(conn, r, "PRODUCE", "events", "0", fmt.Sprintf("msg-%d", i))
		if err != nil || p.Kind != ':' || p.Int != int64(i) {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("PRODUCE %d=%v err=%v", i, p, err)}
		}
	}
	f, err := s64Do(conn, r, "FETCH", "events", "0", "2", "3")
	if err != nil || f.Kind != '*' || len(f.Arr) != 6 || f.Arr[0].Int != 2 || f.Arr[1].Str != "msg-2" || f.Arr[5].Str != "msg-4" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("FETCH=%v err=%v", f, err)}
	}
	info, _ := s64Do(conn, r, "INFO", "events", "0")
	if info.Kind != '*' || len(info.Arr) != 3 || info.Arr[1].Int != 5 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("INFO=%v", info)}
	}
	_ = conn.Close()
	s7CloseStdin(proc)
	out := proc.Wait(5 * time.Second)
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("EOF exit=%d err=%v", out.ExitCode, out.StartErr)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "CREATE/PRODUCE/FETCH/INFO + EOF OK"}
}

func s64RunSegmentRollingAndIndex(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s64_seg")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, addr, err := s64StartServer(ctx, dataDir, "--segment-bytes", "1024", "--index-interval-bytes", "128")
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	conn, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer conn.Close()
	r := bufio.NewReader(conn)

	_, _ = s64Do(conn, r, "CREATE", "logs", "1")
	payload := strings.Repeat("X", 100)
	const n = 60
	for i := 0; i < n; i++ {
		_, err := s64Do(conn, r, "PRODUCE", "logs", "0", fmt.Sprintf("%03d-%s", i, payload))
		if err != nil {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
	}
	info, _ := s64Do(conn, r, "INFO", "logs", "0")
	if info.Kind != '*' || info.Arr[2].Int < 5 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected >=5 segments, got %v", info)}
	}
	// Check 20-digit segment file names exist
	entries, _ := os.ReadDir(filepath.Join(dataDir, "logs", "0"))
	found20 := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".log") && len(e.Name()) == 24 {
			found20 = true
		}
	}
	// Random seeks across segments
	for _, off := range []int{0, 17, 35, 59} {
		f, err := s64Do(conn, r, "FETCH", "logs", "0", strconv.Itoa(off), "1")
		if err != nil || f.Kind != '*' || len(f.Arr) != 2 || f.Arr[0].Int != int64(off) || !strings.HasPrefix(f.Arr[1].Str, fmt.Sprintf("%03d-", off)) {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("seek off=%d got=%v err=%v", off, f, err)}
		}
	}
	out := s7StopGracefully(proc, 3*time.Second)
	if !found20 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("found20=%v exit=%d", found20, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d segments rolled & sparse index seek OK", info.Arr[2].Int)}
}

func s64RunConsumerGroupAndLongPoll(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s64_cg")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, addr, err := s64StartServer(ctx, dataDir)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	c1, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	r1 := bufio.NewReader(c1)
	_, _ = s64Do(c1, r1, "CREATE", "stream", "1")
	_, _ = s64Do(c1, r1, "PRODUCE", "stream", "0", "zero")
	_, _ = s64Do(c1, r1, "COMMIT", "g1", "stream", "0", "1")
	off, _ := s64Do(c1, r1, "OFFSET", "g1", "stream", "0")
	if off.Kind != ':' || off.Int != 1 {
		c1.Close()
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("OFFSET=%v", off)}
	}

	// Long-poll FETCH at offset 1 with wait_ms=2000 on separate connection
	c2, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		c1.Close()
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	r2 := bufio.NewReader(c2)
	var pollRes s64RESP
	var pollErr error
	var pollDur time.Duration
	done := make(chan struct{})
	go func() {
		t0 := time.Now()
		pollRes, pollErr = s64Do(c2, r2, "FETCH", "stream", "0", "1", "5", "2000")
		pollDur = time.Since(t0)
		close(done)
	}()
	time.Sleep(60 * time.Millisecond)
	_, _ = s64Do(c1, r1, "PRODUCE", "stream", "0", "woke-up")
	<-done
	c1.Close()
	c2.Close()

	// Restart to verify committed offset survived
	out1 := s7StopGracefully(proc, 3*time.Second)
	if pollErr != nil || pollRes.Kind != '*' || len(pollRes.Arr) != 2 || pollRes.Arr[1].Str != "woke-up" || pollDur > 1500*time.Millisecond {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("long-poll res=%v dur=%v err=%v", pollRes, pollDur, pollErr)}
	}
	proc2, addr2, err := s64StartServer(ctx, dataDir)
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: err.Error()}
	}
	c3, _ := s7DialContext(ctx, "tcp", addr2, 3*time.Second)
	off2, _ := s64Do(c3, bufio.NewReader(c3), "OFFSET", "g1", "stream", "0")
	c3.Close()
	out2 := s7StopGracefully(proc2, 3*time.Second)
	maxRSS := s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes)
	if off2.Kind != ':' || off2.Int != 1 || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("persisted OFFSET=%v exit=%d", off2, out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: maxRSS, InvocationCount: 2, Message: "consumer group durability & long-poll wakeup verified"}
}

func s64RunCrashTruncateAndRetention(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s64_trunc")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc1, addr1, err := s64StartServer(ctx, dataDir, "--segment-bytes", "512", "--retention-bytes", "1500")
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	c1, _ := s7DialContext(ctx, "tcp", addr1, 3*time.Second)
	r1 := bufio.NewReader(c1)
	_, _ = s64Do(c1, r1, "CREATE", "t", "1")
	big := strings.Repeat("Z", 120)
	for i := 0; i < 30; i++ {
		_, _ = s64Do(c1, r1, "PRODUCE", "t", "0", fmt.Sprintf("%02d-%s", i, big))
	}
	info1, _ := s64Do(c1, r1, "INFO", "t", "0")
	c1.Close()
	_ = proc1.Kill()
	out1 := proc1.Wait(3 * time.Second)
	if info1.Kind != '*' || info1.Arr[0].Int == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected retention base_offset > 0, got %v", info1)}
	}

	// Corrupt/append partial record bytes to newest .log file
	partDir := filepath.Join(dataDir, "t", "0")
	entries, _ := os.ReadDir(partDir)
	var newestLog string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".log") && e.Name() > newestLog {
			newestLog = e.Name()
		}
	}
	f, err := os.OpenFile(filepath.Join(partDir, newestLog), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	_, _ = f.Write([]byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0x01, 0x02})
	f.Close()

	// Restart -> truncated tail discarded cleanly, previous records intact, new produce gets offset 30
	proc2, addr2, err := s64StartServer(ctx, dataDir, "--segment-bytes", "512", "--retention-bytes", "1500")
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: fmt.Sprintf("restart after tail corruption failed: %v", err)}
	}
	c2, _ := s7DialContext(ctx, "tcp", addr2, 3*time.Second)
	r2 := bufio.NewReader(c2)
	fetched, _ := s64Do(c2, r2, "FETCH", "t", "0", "29", "1")
	pNext, _ := s64Do(c2, r2, "PRODUCE", "t", "0", "after-crash")
	c2.Close()
	out2 := s7StopGracefully(proc2, 3*time.Second)
	maxRSS := s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes)
	if fetched.Kind != '*' || len(fetched.Arr) != 2 || !strings.HasPrefix(fetched.Arr[1].Str, "29-") || pNext.Kind != ':' || pNext.Int != 30 || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("recovery mismatch fetched=%v pNext=%v exit=%d", fetched, pNext, out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: maxRSS, InvocationCount: 2, Message: "truncated tail repair & retention drop verified"}
}

func s64RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s64_adv")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, addr, err := s64StartServer(ctx, dataDir)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	// Send partial RESP frame and abruptly drop connection
	badConn, err := s7DialContext(ctx, "tcp", addr, 2*time.Second)
	if err == nil {
		_, _ = badConn.Write([]byte("*3\r\n$6\r\nCREAT"))
		badConn.Close()
	}

	c, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	r := bufio.NewReader(c)
	_, _ = s64Do(c, r, "CREATE", "a", "1")
	oor, _ := s64Do(c, r, "FETCH", "a", "0", "99", "1")
	unk, _ := s64Do(c, r, "BOGUSCMD", "1")
	c.Close()
	out := s7StopGracefully(proc, 3*time.Second)
	if oor.Kind != '-' || !strings.Contains(oor.Str, "OFFSET_OUT_OF_RANGE") || unk.Kind != '-' || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("oor=%v unk=%v exit=%d", oor, unk, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "adversarial RESP & OFFSET_OUT_OF_RANGE verified"}
}

func s64MakeStressRun(total int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dataDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s64_stress_%d", total))
		_ = os.RemoveAll(dataDir)
		defer os.RemoveAll(dataDir)

		proc, addr, err := s64StartServer(ctx, dataDir, "--segment-bytes", "262144", "--index-interval-bytes", "512")
		if err != nil {
			return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
		}

		c0, _ := s7DialContext(ctx, "tcp", addr, 3*time.Second)
		_, _ = s64Do(c0, bufio.NewReader(c0), "CREATE", "bench", "4")
		c0.Close()

		var errs atomic.Int64
		var wg sync.WaitGroup
		parts := 4
		perP := total / parts
		pad := strings.Repeat("p", 1200)
		payload := func(part, i int) string { return fmt.Sprintf("p%d-%05d-%s", part, i, pad) }
		for p := 0; p < parts; p++ {
			wg.Add(1)
			go func(part int) {
				defer wg.Done()
				c, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
				if err != nil {
					errs.Add(1)
					return
				}
				defer c.Close()
				r := bufio.NewReader(c)
				ps := strconv.Itoa(part)
				for i := 0; i < perP; i++ {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					res, err := s64Do(c, r, "PRODUCE", "bench", ps, payload(part, i))
					if err != nil || res.Kind != ':' || res.Int != int64(i) {
						errs.Add(1)
						return
					}
				}
			}(p)
		}
		wg.Wait()

		// Run concurrent fast, slow (throttled), and offset-0 replay consumers on partition 0
		var consErrs atomic.Int64
		var consWG sync.WaitGroup
		consumeAll := func(part, delayEvery int) {
			defer consWG.Done()
			c, cerr := s7DialContext(ctx, "tcp", addr, 3*time.Second)
			if cerr != nil {
				consErrs.Add(1)
				return
			}
			defer c.Close()
			r := bufio.NewReader(c)
			off := 0
			for off < perP {
				if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
					return
				}
				f, ferr := s64Do(c, r, "FETCH", "bench", strconv.Itoa(part), strconv.Itoa(off), "64")
				if ferr != nil || f.Kind != '*' || len(f.Arr) == 0 || len(f.Arr)%2 != 0 {
					consErrs.Add(1)
					return
				}
				for j := 0; j < len(f.Arr); j += 2 {
					if f.Arr[j].Int != int64(off) || f.Arr[j+1].Str != payload(part, off) {
						consErrs.Add(1)
						return
					}
					off++
				}
				if delayEvery > 0 {
					time.Sleep(time.Duration(delayEvery) * time.Millisecond)
				}
			}
		}
		for part := 0; part < parts; part++ {
			consWG.Add(3)
			go consumeAll(part, 0)
			go consumeAll(part, 2)
			go consumeAll(part, 0)
		}
		consWG.Wait()

		out1 := s7StopGracefully(proc, 3*time.Second)
		if errs.Load() > 0 || consErrs.Load() > 0 {
			return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("produce errs=%d consErrs=%d", errs.Load(), consErrs.Load())}
		}

		// Restart and verify random tail read on every partition
		proc2, addr2, err := s64StartServer(ctx, dataDir, "--segment-bytes", "262144", "--index-interval-bytes", "512")
		if err != nil {
			return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: err.Error()}
		}
		c2, _ := s7DialContext(ctx, "tcp", addr2, 3*time.Second)
		r2 := bufio.NewReader(c2)
		for p := 0; p < parts; p++ {
			info, err := s64Do(c2, r2, "INFO", "bench", strconv.Itoa(p))
			if err != nil || info.Kind != '*' || len(info.Arr) < 3 || info.Arr[2].Int < 6 {
				c2.Close()
				out2 := s7StopGracefully(proc2, 2*time.Second)
				return CustomRunResult{PeakRSSBytes: s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes), InvocationCount: 2, Message: fmt.Sprintf("partition %d did not roll five times: %v %v", p, info, err)}
			}
			last := perP - 1
			f, err := s64Do(c2, r2, "FETCH", "bench", strconv.Itoa(p), strconv.Itoa(last), "1")
			if err != nil || f.Kind != '*' || len(f.Arr) != 2 || f.Arr[1].Str != payload(p, last) {
				c2.Close()
				out2 := s7StopGracefully(proc2, 2*time.Second)
				return CustomRunResult{Passed: false, PeakRSSBytes: s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes), InvocationCount: 2, Message: fmt.Sprintf("tail verify p=%d got=%v err=%v", p, f, err)}
			}
		}
		c2.Close()
		out2 := s7StopGracefully(proc2, 3*time.Second)
		maxRSS := s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes)
		if out2.ExitCode != 0 {
			return CustomRunResult{Passed: false, PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("exit2=%d", out2.ExitCode)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("%d records across 4 partitions + recovery verified", parts*perP)}
	}
}
