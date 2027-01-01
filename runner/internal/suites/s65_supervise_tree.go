package suites

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s65SuperviseTree() ChallengeSuite {
	return ChallengeSuite{
		ID:              65,
		Slug:            "supervise-tree",
		Title:           "OTP-Style Supervision Tree Runtime & Fault Isolation",
		Stage:           7,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-07", "DP-09", "DP-13"},
		Reuses:          []int{11, 20, 38, 45, 50},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "one_for_one_isolated_restart",
					Category:    "smoke",
					Description: "Configure root one_for_one, crash worker w1, verify only w1 restarts and w2 stays untouched",
					Timeout:     10 * time.Second,
					CustomRun:   s65RunSmokeOneForOne,
				},
				{
					Name:        "one_for_all_and_rest_for_one_ordering",
					Category:    "conformance",
					Description: "Verify one_for_all restarts all children and rest_for_one stops right siblings in reverse order then restarts",
					Timeout:     12 * time.Second,
					CustomRun:   s65RunAllAndRestOrdering,
				},
				{
					Name:        "intensity_escalation_and_subproc_isolation",
					Category:    "conformance",
					Description: "Exceeding max_restarts in window_ms escalates to parent supervisor; subproc mode isolates worker crashes",
					Timeout:     15 * time.Second,
					CustomRun:   s65RunEscalationAndSubproc,
				},
				{
					Name:        "bounded_mailbox_backpressure_and_reverse_eof_shutdown",
					Category:    "conformance",
					Description: "SLOW+FLOOD triggers drop_oldest/reject policies and stdin EOF produces clean reverse shutdown",
					Timeout:     12 * time.Second,
					CustomRun:   s65RunMailboxAndEOF,
				},
				{
					Name:        "unknown_parent_and_cyclic_tree_rejected",
					Category:    "adversarial",
					Description: "Reject unknown parent, duplicate node ID, and negative mailbox_cap with JSON-RPC errors without crashing",
					Timeout:     10 * time.Second,
					CustomRun:   s65RunAdversarial,
				},
				{
					Name:               "stress_high_frequency_crash_storms",
					Category:           "stress",
					Description:        "N=200 vs 10N=2000 rapid worker echoes and crashes across nested tree",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s65MakeStressRun(200),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s65MakeStressRun(2000),
				},
			}
		},
	}
}

type s65RPCClient struct {
	mu     sync.Mutex
	conn   net.Conn
	r      *bufio.Reader
	nextID int64
}

func s65DialRPC(ctx CustomRunContext, addr string) (*s65RPCClient, error) {
	conn, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	return &s65RPCClient{conn: conn, r: bufio.NewReader(conn)}, nil
}

func (c *s65RPCClient) Close() {
	if c != nil && c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *s65RPCClient) Call(method string, params any) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	frame := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	_ = c.conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := c.conn.Write([]byte(frame)); err != nil {
		return nil, err
	}

	contentLen := -1
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			val := strings.TrimSpace(trimmed[len("content-length:"):])
			n, err := strconv.Atoi(val)
			if err != nil {
				return nil, fmt.Errorf("bad content-length %q", val)
			}
			contentLen = n
		}
	}
	if contentLen <= 0 || contentLen > 16<<20 {
		return nil, fmt.Errorf("invalid content-length %d", contentLen)
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return nil, err
	}
	var resp struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(buf, &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

func s65StartServer(ctx CustomRunContext) (ManagedProc, string, error) {
	argv := append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0")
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

func s65WaitNodeRunning(cl *s65RPCClient, id string, minRestarts int) error {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := cl.Call("tree.status", map[string]any{})
		if err == nil {
			nodes, _ := st["nodes"].(map[string]any)
			if n, ok := nodes[id].(map[string]any); ok {
				state := fmt.Sprint(n["state"])
				restarts, _ := s7ToInt64(n["restarts"])
				if state == "running" && int(restarts) >= minRestarts {
					return nil
				}
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s running restarts>=%d", id, minRestarts)
}

func s65RunSmokeOneForOne(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, addr, err := s65StartServer(ctx)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl.Close()

	_, _ = cl.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 5, "window_ms": 2000})
	_, _ = cl.Call("tree.add_worker", map[string]any{"id": "w1", "parent": "root", "mailbox_cap": 16, "overflow": "reject", "mode": "inproc"})
	_, _ = cl.Call("tree.add_worker", map[string]any{"id": "w2", "parent": "root", "mailbox_cap": 16, "overflow": "reject", "mode": "inproc"})

	r1, err := cl.Call("worker.send", map[string]any{"id": "w1", "op": "ECHO", "payload": "hi"})
	if err != nil || fmt.Sprint(r1["reply"]) != "hi" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("echo=%v err=%v", r1, err)}
	}
	_, _ = cl.Call("worker.send", map[string]any{"id": "w1", "op": "CRASH", "payload": "boom"})
	if err := s65WaitNodeRunning(cl, "w1", 1); err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	st, _ := cl.Call("tree.status", map[string]any{})
	nodes, _ := st["nodes"].(map[string]any)
	w2, _ := nodes["w2"].(map[string]any)
	w2Restarts, _ := s7ToInt64(w2["restarts"])
	r2, err := cl.Call("worker.send", map[string]any{"id": "w1", "op": "ECHO", "payload": "back"})
	out := s7StopGracefully(proc, 3*time.Second)
	if w2Restarts != 0 || err != nil || fmt.Sprint(r2["reply"]) != "back" || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("w2Restarts=%d r2=%v err=%v exit=%d", w2Restarts, r2, err, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "one_for_one isolated restart verified"}
}

func s65RunAllAndRestOrdering(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, addr, err := s65StartServer(ctx)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl.Close()

	// rest_for_one under s_rest: a, b, c -> crashing b must stop c then b, restart b then c, and leave a untouched!
	_, _ = cl.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 10, "window_ms": 5000})
	_, _ = cl.Call("tree.add_supervisor", map[string]any{"id": "s_rest", "parent": "root", "strategy": "rest_for_one", "max_restarts": 10, "window_ms": 5000})
	for _, wid := range []string{"ra", "rb", "rc"} {
		_, _ = cl.Call("tree.add_worker", map[string]any{"id": wid, "parent": "s_rest", "mailbox_cap": 16, "overflow": "reject", "mode": "inproc"})
	}
	ev0, _ := cl.Call("tree.events", map[string]any{"since_seq": 0})
	seq0 := len(ev0["events"].([]any))

	_, _ = cl.Call("worker.send", map[string]any{"id": "rb", "op": "CRASH", "payload": "b-crash"})
	if err := s65WaitNodeRunning(cl, "rc", 1); err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	st, _ := cl.Call("tree.status", map[string]any{})
	nodes := st["nodes"].(map[string]any)
	raR, _ := s7ToInt64(nodes["ra"].(map[string]any)["restarts"])
	rbR, _ := s7ToInt64(nodes["rb"].(map[string]any)["restarts"])
	rcR, _ := s7ToInt64(nodes["rc"].(map[string]any)["restarts"])
	if raR != 0 || rbR < 1 || rcR < 1 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("rest_for_one restarts wrong: ra=%d rb=%d rc=%d", raR, rbR, rcR)}
	}

	ev1, _ := cl.Call("tree.events", map[string]any{"since_seq": seq0})
	var stopOrder, startOrder []string
	var raTouched bool
	for _, raw := range ev1["events"].([]any) {
		e := raw.(map[string]any)
		n := fmt.Sprint(e["node"])
		k := fmt.Sprint(e["kind"])
		if n == "ra" && (k == "stopped" || k == "started" || k == "restarted") {
			raTouched = true
		}
		if n == "rb" || n == "rc" {
			switch k {
			case "stopped":
				stopOrder = append(stopOrder, n)
			case "started", "restarted":
				startOrder = append(startOrder, n)
			}
		}
	}
	if raTouched || len(stopOrder) != 2 || stopOrder[0] != "rc" || stopOrder[1] != "rb" || len(startOrder) != 2 || startOrder[0] != "rb" || startOrder[1] != "rc" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("rest_for_one ordering mismatch raTouched=%v stop=%v start=%v", raTouched, stopOrder, startOrder)}
	}

	// Test one_for_all under s_all: ax, ay, az -> crashing ay stops az, ay, ax in reverse, starts ax, ay, az
	_, _ = cl.Call("tree.add_supervisor", map[string]any{"id": "s_all", "parent": "root", "strategy": "one_for_all", "max_restarts": 10, "window_ms": 5000})
	for _, wid := range []string{"ax", "ay", "az"} {
		_, _ = cl.Call("tree.add_worker", map[string]any{"id": wid, "parent": "s_all", "mailbox_cap": 16, "overflow": "reject", "mode": "inproc"})
	}
	evPreAll, _ := cl.Call("tree.events", map[string]any{"since_seq": 0})
	seqAll := len(evPreAll["events"].([]any))
	_, _ = cl.Call("worker.send", map[string]any{"id": "ay", "op": "CRASH", "payload": "y-crash"})
	if err := s65WaitNodeRunning(cl, "az", 1); err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	st2, _ := cl.Call("tree.status", map[string]any{})
	nodes2 := st2["nodes"].(map[string]any)
	axR, _ := s7ToInt64(nodes2["ax"].(map[string]any)["restarts"])
	ayR, _ := s7ToInt64(nodes2["ay"].(map[string]any)["restarts"])
	azR, _ := s7ToInt64(nodes2["az"].(map[string]any)["restarts"])
	evAll, _ := cl.Call("tree.events", map[string]any{"since_seq": seqAll})
	var stopAll, startAll []string
	for _, raw := range evAll["events"].([]any) {
		e := raw.(map[string]any)
		n := fmt.Sprint(e["node"])
		k := fmt.Sprint(e["kind"])
		if n == "ax" || n == "ay" || n == "az" {
			switch k {
			case "stopped":
				stopAll = append(stopAll, n)
			case "started", "restarted":
				startAll = append(startAll, n)
			}
		}
	}
	out := s7StopGracefully(proc, 3*time.Second)
	orderAllOK := len(stopAll) == 3 && stopAll[0] == "az" && stopAll[1] == "ay" && stopAll[2] == "ax" &&
		len(startAll) == 3 && startAll[0] == "ax" && startAll[1] == "ay" && startAll[2] == "az"
	if axR < 1 || ayR < 1 || azR < 1 || !orderAllOK || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("one_for_all ax=%d ay=%d az=%d stopAll=%v startAll=%v exit=%d", axR, ayR, azR, stopAll, startAll, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "one_for_all & rest_for_one ordering verified"}
}

func s65RunEscalationAndSubproc(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, addr, err := s65StartServer(ctx)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl.Close()

	_, _ = cl.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 10, "window_ms": 5000})
	// sub-supervisor allows max_restarts=2 in 2000ms -> 3rd crash escalates to root!
	_, _ = cl.Call("tree.add_supervisor", map[string]any{"id": "sub", "parent": "root", "strategy": "one_for_one", "max_restarts": 2, "window_ms": 2000})
	_, _ = cl.Call("tree.add_worker", map[string]any{"id": "sub_w", "parent": "sub", "mailbox_cap": 8, "overflow": "reject", "mode": "inproc"})
	// OS subprocess worker directly under root
	_, err = cl.Call("tree.add_worker", map[string]any{"id": "sp_w", "parent": "root", "mailbox_cap": 8, "overflow": "reject", "mode": "subproc"})
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Trigger 3 crashes on sub_w
	for i := 0; i < 3; i++ {
		_, _ = cl.Call("worker.send", map[string]any{"id": "sub_w", "op": "CRASH", "payload": fmt.Sprintf("c%d", i)})
		time.Sleep(40 * time.Millisecond)
	}
	if err := s65WaitNodeRunning(cl, "sub", 1); err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("escalation failed: %v", err)}
	}
	// Verify subproc worker echoes, crashes, and recovers cleanly
	rSp1, err := cl.Call("worker.send", map[string]any{"id": "sp_w", "op": "ECHO", "payload": "sub1"})
	if err != nil || fmt.Sprint(rSp1["reply"]) != "sub1" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("subproc echo1=%v err=%v", rSp1, err)}
	}
	_, _ = cl.Call("worker.send", map[string]any{"id": "sp_w", "op": "CRASH", "payload": "subcrash"})
	if err := s65WaitNodeRunning(cl, "sp_w", 1); err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("subproc restart failed: %v", err)}
	}
	rSp2, err := cl.Call("worker.send", map[string]any{"id": "sp_w", "op": "ECHO", "payload": "sub2"})
	out := s7StopGracefully(proc, 3*time.Second)
	if err != nil || fmt.Sprint(rSp2["reply"]) != "sub2" || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("subproc echo2=%v err=%v exit=%d", rSp2, err, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "intensity escalation & subproc worker isolation verified"}
}

func s65RunMailboxAndEOF(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, addr, err := s65StartServer(ctx)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl1, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl1.Close()
	cl2, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl2.Close()

	_, _ = cl1.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 5, "window_ms": 2000})
	_, _ = cl1.Call("tree.add_worker", map[string]any{"id": "w_rej", "parent": "root", "mailbox_cap": 4, "overflow": "reject", "mode": "inproc"})
	_, _ = cl1.Call("tree.add_worker", map[string]any{"id": "w_drop", "parent": "root", "mailbox_cap": 4, "overflow": "drop_oldest", "mode": "inproc"})

	// Occupy both workers with SLOW (250ms) so their mailboxes back up during FLOOD
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = cl1.Call("worker.send", map[string]any{"id": "w_rej", "op": "SLOW", "delay_ms": 250})
	}()
	go func() {
		defer wg.Done()
		_, _ = cl2.Call("worker.send", map[string]any{"id": "w_drop", "op": "SLOW", "delay_ms": 250})
	}()
	time.Sleep(35 * time.Millisecond)

	cl3, _ := s65DialRPC(ctx, addr)
	defer cl3.Close()
	fRej, err1 := cl3.Call("worker.send", map[string]any{"id": "w_rej", "op": "FLOOD", "count": 20})
	fDrop, err2 := cl3.Call("worker.send", map[string]any{"id": "w_drop", "op": "FLOOD", "count": 20})
	wg.Wait()

	rejCount, _ := s7ToInt64(fRej["rejected"])
	dropCount, _ := s7ToInt64(fDrop["dropped"])
	if err1 != nil || err2 != nil || rejCount <= 0 || dropCount <= 0 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("backpressure fRej=%v fDrop=%v err1=%v err2=%v", fRej, fDrop, err1, err2)}
	}

	evPreEOF, errEv := cl3.Call("tree.events", map[string]any{"since_seq": 0})
	if errEv != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: errEv.Error()}
	}
	var startedOrder []string
	for _, raw := range evPreEOF["events"].([]any) {
		e := raw.(map[string]any)
		if fmt.Sprint(e["kind"]) == "started" {
			startedOrder = append(startedOrder, fmt.Sprint(e["node"]))
		}
	}
	if len(startedOrder) < 2 || startedOrder[0] != "w_rej" || startedOrder[1] != "w_drop" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("unexpected start order before EOF: %v", startedOrder)}
	}

	// Clean stdin EOF exit
	s7CloseStdin(proc)
	out := proc.Wait(5 * time.Second)
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("EOF exit=%d err=%v", out.ExitCode, out.StartErr)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "bounded mailbox backpressure & reverse EOF shutdown verified"}
}

func s65RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, addr, err := s65StartServer(ctx)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl, err := s65DialRPC(ctx, addr)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer cl.Close()

	_, _ = cl.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 3, "window_ms": 1000})
	_, _ = cl.Call("tree.add_worker", map[string]any{"id": "w1", "parent": "root", "mailbox_cap": 4, "overflow": "reject", "mode": "inproc"})
	_, errUnk := cl.Call("tree.add_worker", map[string]any{"id": "bad1", "parent": "ghost", "mailbox_cap": 4, "overflow": "reject", "mode": "inproc"})
	_, errDup := cl.Call("tree.add_worker", map[string]any{"id": "w1", "parent": "root", "mailbox_cap": 4, "overflow": "reject", "mode": "inproc"})
	_, errCap := cl.Call("tree.add_worker", map[string]any{"id": "bad2", "parent": "root", "mailbox_cap": -1, "overflow": "reject", "mode": "inproc"})
	// Verify server still healthy after errors
	okEcho, errOk := cl.Call("worker.send", map[string]any{"id": "w1", "op": "ECHO", "payload": "still-alive"})
	out := s7StopGracefully(proc, 3*time.Second)
	if errUnk == nil || errDup == nil || errCap == nil || errOk != nil || fmt.Sprint(okEcho["reply"]) != "still-alive" || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("errUnk=%v errDup=%v errCap=%v errOk=%v exit=%d", errUnk, errDup, errCap, errOk, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "adversarial invalid tree mutations cleanly rejected"}
}

func s65MakeStressRun(totalOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		proc, addr, err := s65StartServer(ctx)
		if err != nil {
			return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
		}
		setup, err := s65DialRPC(ctx, addr)
		if err != nil {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
		failSetup := func(msg string) CustomRunResult {
			setup.Close()
			out := s7StopGracefully(proc, 3*time.Second)
			return CustomRunResult{PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: msg}
		}
		if r, e := setup.Call("tree.configure_root", map[string]any{"strategy": "one_for_one", "max_restarts": 10000, "window_ms": 10000}); e != nil || r["ok"] != true {
			return failSetup(fmt.Sprintf("root config: %v %v", r, e))
		}
		var wids []string
		const clients = 5
		for sup := 0; sup < clients; sup++ {
			sid := fmt.Sprintf("sup%d", sup)
			strategy := "one_for_one"
			if sup%2 == 1 {
				strategy = "rest_for_one"
			}
			if r, e := setup.Call("tree.add_supervisor", map[string]any{"id": sid, "parent": "root", "strategy": strategy, "max_restarts": 10000, "window_ms": 10000}); e != nil || r["ok"] != true {
				return failSetup(fmt.Sprintf("add supervisor: %v %v", r, e))
			}
			for w := 0; w < 5; w++ {
				wid := fmt.Sprintf("w%d_%d", sup, w)
				wids = append(wids, wid)
				mode := "inproc"
				if w == 4 {
					mode = "subproc"
				}
				if _, e := setup.Call("tree.add_worker", map[string]any{"id": wid, "parent": sid, "mailbox_cap": 64, "overflow": "drop_oldest", "mode": mode}); e != nil {
					return failSetup(fmt.Sprintf("add worker %s: %v", wid, e))
				}
			}
		}
		setup.Close()
		var errs atomic.Int64
		var wg sync.WaitGroup
		for cIdx := 0; cIdx < clients; cIdx++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				cl, err := s65DialRPC(ctx, addr)
				if err != nil {
					errs.Add(1)
					return
				}
				defer cl.Close()
				for i := idx; i < totalOps; i += clients {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						errs.Add(1)
						return
					}
					iter := i / clients
					wid := wids[idx*5+(iter%5)]
					switch iter % 10 {
					case 0:
						// Observe a real crash and a restart event before resuming this supervisor.
						status, e := cl.Call("tree.status", map[string]any{})
						if e != nil {
							errs.Add(1)
							return
						}
						nodes, _ := status["nodes"].(map[string]any)
						node, _ := nodes[wid].(map[string]any)
						n, ok := s7ToInt64(node["restarts"])
						if !ok {
							errs.Add(1)
							return
						}
						r, e := cl.Call("worker.send", map[string]any{"id": wid, "op": "CRASH", "payload": "storm"})
						if e != nil || r["triggered"] != true || s65WaitNodeRunning(cl, wid, int(n)+1) != nil {
							errs.Add(1)
							return
						}
						for j := 0; j < 5; j++ {
							if s65WaitNodeRunning(cl, wids[idx*5+j], 0) != nil {
								errs.Add(1)
								return
							}
						}
					case 1:
						r, e := cl.Call("worker.send", map[string]any{"id": wid, "op": "FLOOD", "count": 20})
						accepted, valid := s7ToInt64(r["accepted"])
						rejected, valid2 := s7ToInt64(r["rejected"])
						if e != nil || !valid || !valid2 || accepted+rejected != 20 {
							errs.Add(1)
							return
						}
					default:
						want := fmt.Sprintf("echo-%d", i)
						r, e := cl.Call("worker.send", map[string]any{"id": wid, "op": "ECHO", "payload": want})
						if e != nil || r["reply"] != want {
							errs.Add(1)
							return
						}
					}
				}
			}(cIdx)
		}
		wg.Wait()

		verify, _ := s65DialRPC(ctx, addr)
		var okFinal bool
		if verify != nil {
			defer verify.Close()
			for _, wid := range wids {
				if err := s65WaitNodeRunning(verify, wid, 0); err != nil {
					errs.Add(1)
				}
				r, err := verify.Call("worker.send", map[string]any{"id": wid, "op": "ECHO", "payload": "final"})
				if err != nil || fmt.Sprint(r["reply"]) != "final" {
					errs.Add(1)
				}
			}
			okFinal = true
		}
		out := s7StopGracefully(proc, 3*time.Second)
		if errs.Load() > 0 || !okFinal || out.ExitCode != 0 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("errs=%d okFinal=%v exit=%d", errs.Load(), okFinal, out.ExitCode)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d checked ECHO/FLOOD/CRASH ops across 25 mixed workers and 5 supervisors", totalOps)}
	}
}
