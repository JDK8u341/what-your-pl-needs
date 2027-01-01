package suites

import (
	"bufio"
	"bytes"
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

func s54RESPServer() ChallengeSuite {
	return ChallengeSuite{
		ID:              54,
		Slug:            "resp-server",
		Title:           "RESP2/RESP3 In-Memory Store with WAL AOF & Pipelining",
		Stage:           6,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-02", "DP-08", "DP-09", "DP-11"},
		Reuses:          []int{4, 5, 12, 20, 47},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "resp2_resp3_core_commands",
					Category:    "smoke",
					Description: "Execute PING, ECHO, GET/SET/DEL/INCR/DECR, LPUSH/RPOP/LLEN, HSET/HGET/HDEL, HELLO 3, INFO",
					Timeout:     10 * time.Second,
					CustomRun:   s54RunCoreCommands,
				},
				{
					Name:        "binary_safe_bulk_and_1k_pipeline",
					Category:    "conformance",
					Description: "Handle NUL/CRLF binary bulk payloads and 1000-command TCP pipeline strictly in order",
					Timeout:     10 * time.Second,
					CustomRun:   s54RunBinaryAndPipeline,
				},
				{
					Name:        "multi_exec_discard_and_ttl",
					Category:    "conformance",
					Description: "Verify MULTI/EXEC/DISCARD transactions and PX/PTTL/active expiration",
					Timeout:     10 * time.Second,
					CustomRun:   s54RunMultiAndTTL,
				},
				{
					Name:        "20_clients_concurrent_incr_and_sigkill_aof",
					Category:    "conformance",
					Description: "20 concurrent clients INCR with fsync=always, kill process, and recover exact AOF state",
					Timeout:     15 * time.Second,
					CustomRun:   s54RunConcurrentAOFRecovery,
				},
				{
					Name:        "malformed_resp_and_ttl_no_stall",
					Category:    "adversarial",
					Description: "Reject malformed RESP frames cleanly and prevent event-loop stalls during mass TTL expiry",
					Timeout:     10 * time.Second,
					CustomRun:   s54RunAdversarial,
				},
				{
					Name:               "stress_pipeline_20k_ops_and_ttl",
					Category:           "stress",
					Description:        "20k pipelined SET/GET/INCR/LPUSH/HSET operations with active TTL eviction",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s54RunStressScaled(2000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s54RunStressScaled(20000),
				},
			}
		},
	}
}

func s54EncodeCmd(args ...[]byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n", len(a))
		b.Write(a)
		b.WriteString("\r\n")
	}
	return b.Bytes()
}

func s54EncodeCmdStr(args ...string) []byte {
	bs := make([][]byte, len(args))
	for i, s := range args {
		bs[i] = []byte(s)
	}
	return s54EncodeCmd(bs...)
}

type s54Val struct {
	prefix byte
	str    string
	num    int64
	bytes  []byte
	isNull bool
	arr    []s54Val
	pairs  [][2]s54Val
}

func s54ReadLine(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func s54ReadVal(br *bufio.Reader) (s54Val, error) {
	p, err := br.ReadByte()
	if err != nil {
		return s54Val{}, err
	}
	switch p {
	case '+', '-':
		line, err := s54ReadLine(br)
		return s54Val{prefix: p, str: line}, err
	case ':':
		line, err := s54ReadLine(br)
		if err != nil {
			return s54Val{}, err
		}
		n, err := strconv.ParseInt(line, 10, 64)
		return s54Val{prefix: ':', num: n}, err
	case '$':
		line, err := s54ReadLine(br)
		if err != nil {
			return s54Val{}, err
		}
		n, err := strconv.Atoi(line)
		if err != nil {
			return s54Val{}, err
		}
		if n < 0 {
			return s54Val{prefix: '$', isNull: true}, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return s54Val{}, err
		}
		return s54Val{prefix: '$', bytes: buf[:n]}, nil
	case '_':
		_, err := s54ReadLine(br)
		return s54Val{prefix: '_', isNull: true}, err
	case '*':
		line, err := s54ReadLine(br)
		if err != nil {
			return s54Val{}, err
		}
		n, err := strconv.Atoi(line)
		if err != nil {
			return s54Val{}, err
		}
		if n < 0 {
			return s54Val{prefix: '*', isNull: true}, nil
		}
		arr := make([]s54Val, n)
		for i := 0; i < n; i++ {
			v, err := s54ReadVal(br)
			if err != nil {
				return s54Val{}, err
			}
			arr[i] = v
		}
		return s54Val{prefix: '*', arr: arr}, nil
	case '%':
		line, err := s54ReadLine(br)
		if err != nil {
			return s54Val{}, err
		}
		n, err := strconv.Atoi(line)
		if err != nil {
			return s54Val{}, err
		}
		pairs := make([][2]s54Val, n)
		for i := 0; i < n; i++ {
			k, err := s54ReadVal(br)
			if err != nil {
				return s54Val{}, err
			}
			v, err := s54ReadVal(br)
			if err != nil {
				return s54Val{}, err
			}
			pairs[i] = [2]s54Val{k, v}
		}
		return s54Val{prefix: '%', pairs: pairs}, nil
	default:
		return s54Val{}, fmt.Errorf("unexpected RESP prefix %q", p)
	}
}

func s54Exec(conn net.Conn, br *bufio.Reader, args ...string) (s54Val, error) {
	if _, err := conn.Write(s54EncodeCmdStr(args...)); err != nil {
		return s54Val{}, err
	}
	return s54ReadVal(br)
}

func s54RunCoreCommands(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--fsync", "no"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)

	fail := func(msg string) CustomRunResult {
		_ = c.Close()
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: msg}
	}

	if v, err := s54Exec(c, br, "PING"); err != nil || v.prefix != '+' || v.str != "PONG" {
		return fail(fmt.Sprintf("PING: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "ECHO", "hello"); err != nil || string(v.bytes) != "hello" {
		return fail(fmt.Sprintf("ECHO: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "SET", "k1", "v1"); err != nil || v.str != "OK" {
		return fail(fmt.Sprintf("SET: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "GET", "k1"); err != nil || string(v.bytes) != "v1" {
		return fail(fmt.Sprintf("GET: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "EXISTS", "k1", "missing"); err != nil || v.num != 1 {
		return fail(fmt.Sprintf("EXISTS: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "INCR", "cnt"); err != nil || v.num != 1 {
		return fail(fmt.Sprintf("INCR: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "DECR", "cnt"); err != nil || v.num != 0 {
		return fail(fmt.Sprintf("DECR: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "DEL", "k1", "cnt"); err != nil || v.num != 2 {
		return fail(fmt.Sprintf("DEL: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "LPUSH", "list1", "a", "b"); err != nil || v.num != 2 {
		return fail(fmt.Sprintf("LPUSH: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "LLEN", "list1"); err != nil || v.num != 2 {
		return fail(fmt.Sprintf("LLEN: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "RPOP", "list1"); err != nil || string(v.bytes) != "a" {
		return fail(fmt.Sprintf("RPOP: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "HSET", "h1", "f1", "val1", "f2", "val2"); err != nil || v.num != 2 {
		return fail(fmt.Sprintf("HSET: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "HGET", "h1", "f1"); err != nil || string(v.bytes) != "val1" {
		return fail(fmt.Sprintf("HGET: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "HDEL", "h1", "f1", "nope"); err != nil || v.num != 1 {
		return fail(fmt.Sprintf("HDEL: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "HELLO", "3"); err != nil || v.prefix != '%' || len(v.pairs) == 0 {
		return fail(fmt.Sprintf("HELLO 3: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "GET", "missing_resp3"); err != nil || !v.isNull {
		return fail(fmt.Sprintf("GET missing resp3: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "INFO"); err != nil || v.prefix != '$' || len(v.bytes) == 0 {
		return fail(fmt.Sprintf("INFO: %v %+v", err, v))
	}

	_ = c.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "all RESP2+RESP3 core commands verified"}
}

func s54RunBinaryAndPipeline(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--fsync", "no"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(6 * time.Second))
	br := bufio.NewReaderSize(c, 64*1024)

	binPayload := []byte("alpha\x00\r\n$-1\r\n*3\r\n$0\r\nomega")
	if _, err := c.Write(s54EncodeCmd([]byte("SET"), []byte("bin\x00k"), binPayload)); err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	if v, err := s54ReadVal(br); err != nil || v.str != "OK" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("binary SET failed: %v %+v", err, v)}
	}
	if _, err := c.Write(s54EncodeCmd([]byte("GET"), []byte("bin\x00k"))); err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	if v, err := s54ReadVal(br); err != nil || !bytes.Equal(v.bytes, binPayload) {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("binary GET mismatch: %v %x", err, v.bytes)}
	}

	// 1000-command pipeline in a single write
	var pipe bytes.Buffer
	for i := 0; i < 1000; i++ {
		pipe.Write(s54EncodeCmdStr("INCR", "pipe_seq"))
	}
	if _, err := c.Write(pipe.Bytes()); err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	for i := 1; i <= 1000; i++ {
		v, err := s54ReadVal(br)
		if err != nil || v.prefix != ':' || v.num != int64(i) {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("pipeline %d mismatch: err=%v val=%+v", i, err, v)}
		}
	}

	_ = c.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "binary bulk safety + 1000-op pipeline verified"}
}

func s54RunMultiAndTTL(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--fsync", "no"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	fail := func(msg string) CustomRunResult {
		_ = c.Close()
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: msg}
	}

	// DISCARD
	if v, err := s54Exec(c, br, "MULTI"); err != nil || v.str != "OK" {
		return fail("MULTI failed")
	}
	if v, err := s54Exec(c, br, "SET", "discarded", "1"); err != nil || v.str != "QUEUED" {
		return fail("expected QUEUED")
	}
	if v, err := s54Exec(c, br, "DISCARD"); err != nil || v.str != "OK" {
		return fail("DISCARD failed")
	}
	if v, err := s54Exec(c, br, "GET", "discarded"); err != nil || !v.isNull {
		return fail("discarded key leaked")
	}

	// EXEC
	if v, err := s54Exec(c, br, "MULTI"); err != nil || v.str != "OK" {
		return fail("MULTI 2 failed")
	}
	_, _ = s54Exec(c, br, "SET", "txk", "10")
	_, _ = s54Exec(c, br, "INCR", "txk")
	execRes, err := s54Exec(c, br, "EXEC")
	if err != nil || execRes.prefix != '*' || len(execRes.arr) != 2 || execRes.arr[1].num != 11 {
		return fail(fmt.Sprintf("EXEC result mismatch: %v %+v", err, execRes))
	}

	// TTL PX + expiry
	if v, err := s54Exec(c, br, "SET", "ephem", "live", "PX", "120"); err != nil || v.str != "OK" {
		return fail(fmt.Sprintf("SET PX failed: %v %+v", err, v))
	}
	if v, err := s54Exec(c, br, "PTTL", "ephem"); err != nil || v.num <= 0 || v.num > 120 {
		return fail(fmt.Sprintf("unexpected PTTL: %v %+v", err, v))
	}
	time.Sleep(180 * time.Millisecond)
	if v, err := s54Exec(c, br, "GET", "ephem"); err != nil || !v.isNull {
		return fail(fmt.Sprintf("expired key still present: %v %+v", err, v))
	}

	_ = c.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "MULTI/EXEC/DISCARD and PX/PTTL expiry verified"}
}

func s54RunConcurrentAOFRecovery(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	aofDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s54-aof-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(aofDir, 0o755)
	defer os.RemoveAll(aofDir)

	proc1, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--aof-dir", aofDir, "--fsync", "always"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr1, err := s6WaitReady(proc1, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	const clients = 20
	const perClient = 200
	var wg sync.WaitGroup
	var failed atomic.Int64
	wg.Add(clients)
	for i := 0; i < clients; i++ {
		go func() {
			defer wg.Done()
			c, err := s6DialContext(ctx, "tcp", addr1, 3*time.Second)
			if err != nil {
				failed.Add(1)
				return
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			br := bufio.NewReader(c)
			for j := 0; j < perClient; j++ {
				v, err := s54Exec(c, br, "INCR", "durable_cnt")
				if err != nil || v.prefix != ':' {
					failed.Add(1)
					return
				}
			}
		}()
	}
	wg.Wait()
	if failed.Load() > 0 {
		out := s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d concurrent clients failed", failed.Load())}
	}

	// Abruptly kill proc1 (SIGKILL equivalent) to prove AOF durability!
	_ = proc1.Kill()
	out1 := proc1.Wait(3 * time.Second)
	peak := out1.PeakRSSBytes

	// Restart proc2 on the same --aof-dir
	proc2, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--aof-dir", aofDir, "--fsync", "always"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	addr2, err := s6WaitReady(proc2, 5*time.Second)
	if err != nil {
		out2 := s6StopGracefully(proc2, 2*time.Second)
		if out2.PeakRSSBytes > peak {
			peak = out2.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}

	c2, err := s6DialContext(ctx, "tcp", addr2, 3*time.Second)
	if err != nil {
		out2 := s6StopGracefully(proc2, 2*time.Second)
		if out2.PeakRSSBytes > peak {
			peak = out2.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	_ = c2.SetDeadline(time.Now().Add(3 * time.Second))
	v, err := s54Exec(c2, bufio.NewReader(c2), "GET", "durable_cnt")
	_ = c2.Close()
	out2 := s6StopGracefully(proc2, 3*time.Second)
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	want := strconv.Itoa(clients * perClient)
	if err != nil || string(v.bytes) != want || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("AOF recovery mismatch: want=%s got=%q err=%v exit2=%d", want, string(v.bytes), err, out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("20 clients x %d INCR recovered %s cleanly after Kill()", perClient, want)}
}

func s54RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--fsync", "no"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Malformed RESP
	badC, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	_ = badC.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(badC, "*notanumber\r\n")
	vBad, err := s54ReadVal(bufio.NewReader(badC))
	_ = badC.Close()
	if err != nil || vBad.prefix != '-' {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected RESP -ERR on malformed input, got %v %+v", err, vBad)}
	}

	// Mass TTL expiry must not stall PING
	c, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReaderSize(c, 64*1024)
	var batch bytes.Buffer
	const nTTL = 1500
	for i := 0; i < nTTL; i++ {
		batch.Write(s54EncodeCmdStr("SET", fmt.Sprintf("ttl:%d", i), "v", "PX", "80"))
	}
	_, _ = c.Write(batch.Bytes())
	for i := 0; i < nTTL; i++ {
		if _, err := s54ReadVal(br); err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
	}
	time.Sleep(120 * time.Millisecond)
	t0 := time.Now()
	p, err := s54Exec(c, br, "PING")
	lat := time.Since(t0)
	_ = c.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	if err != nil || p.str != "PONG" || lat > 200*time.Millisecond {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("PING stalled or failed after mass TTL: lat=%v err=%v", lat, err)}
	}
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "malformed RESP -ERR + non-stalling mass TTL verified"}
}

func s54RunStressScaled(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		proc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--fsync", "everysec"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addr, err := s6WaitReady(proc, 5*time.Second)
		if err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}

		const workers = 10
		opsPerWorker := totalOps / workers
		var failed atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func(wid int) {
				defer wg.Done()
				c, derr := s6DialContext(ctx, "tcp", addr, 3*time.Second)
				if derr != nil {
					failed.Add(1)
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 20*time.Second)))
				br := bufio.NewReaderSize(c, 64*1024)
				const batchSize = 100
				for off := 0; off < opsPerWorker; off += batchSize {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					n := batchSize
					if off+n > opsPerWorker {
						n = opsPerWorker - off
					}
					var reqBuf bytes.Buffer
					for i := 0; i < n; i++ {
						idx := off + i
						switch idx % 4 {
						case 0, 1:
							reqBuf.Write(s54EncodeCmdStr("SET", fmt.Sprintf("k:%d:%d", wid, idx), fmt.Sprintf("v:%d:%d", wid, idx), "PX", "300000"))
						case 2:
							reqBuf.Write(s54EncodeCmdStr("INCR", fmt.Sprintf("c:%d", wid)))
						case 3:
							reqBuf.Write(s54EncodeCmdStr("GET", fmt.Sprintf("k:%d:%d", wid, idx-2)))
						}
					}
					if _, werr := c.Write(reqBuf.Bytes()); werr != nil {
						failed.Add(1)
						return
					}
					for i := 0; i < n; i++ {
						idx := off + i
						v, rerr := s54ReadVal(br)
						if rerr != nil || !s54MatchesReply(wid, idx, v) {
							failed.Add(1)
							return
						}
					}
				}
				// Read back every TTL key and the final counter after pipelining.
				keys := make([]int, 0, opsPerWorker/2)
				for i := 0; i < opsPerWorker; i++ {
					if i%4 <= 1 {
						keys = append(keys, i)
					}
				}
				for i := 0; i < len(keys); i += 100 {
					end := min(i+100, len(keys))
					var req bytes.Buffer
					for _, k := range keys[i:end] {
						req.Write(s54EncodeCmdStr("GET", fmt.Sprintf("k:%d:%d", wid, k)))
					}
					if _, err := c.Write(req.Bytes()); err != nil {
						failed.Add(1)
						return
					}
					for _, k := range keys[i:end] {
						v, err := s54ReadVal(br)
						if err != nil || v.prefix != '$' || v.isNull || string(v.bytes) != fmt.Sprintf("v:%d:%d", wid, k) {
							failed.Add(1)
							return
						}
					}
				}
				if _, err := c.Write(s54EncodeCmdStr("GET", fmt.Sprintf("c:%d", wid))); err != nil {
					failed.Add(1)
					return
				}
				v, err := s54ReadVal(br)
				if err != nil || v.prefix != '$' || string(v.bytes) != fmt.Sprint(opsPerWorker/4) {
					failed.Add(1)
					return
				}

			}(w)
		}
		wg.Wait()
		out := s6StopGracefully(proc, 4*time.Second)
		if failed.Load() > 0 || out.ExitCode != 0 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("failed=%d exit=%d", failed.Load(), out.ExitCode)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d pipelined RESP ops + TTL passed", totalOps)}
	}
}

func s54MatchesReply(worker, i int, v s54Val) bool {
	switch i % 4 {
	case 0, 1:
		return v.prefix == '+' && v.str == "OK"
	case 2:
		return v.prefix == ':' && v.num == int64(i/4+1)
	default:
		return v.prefix == '$' && !v.isNull && string(v.bytes) == fmt.Sprintf("v:%d:%d", worker, i-2)
	}
}
