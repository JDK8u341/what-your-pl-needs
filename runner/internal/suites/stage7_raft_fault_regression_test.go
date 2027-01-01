package suites

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An in-memory managed-process fixture has instantaneous, linearizable
// client responses but sends no inter-node traffic. This is NOT a Raft
// implementation: it isolates the runner's fault-evidence check from
// network timing, election timing, and slow subprocess startup.
type s68FastFixture struct {
	mu sync.Mutex
	kv map[string]int64
}

type s68FastProc struct {
	node    string
	fixture *s68FastFixture
	lines   chan string
	done    chan struct{}
	stop    sync.Once
	exit    atomic.Int64
}

func (p *s68FastProc) WaitReadyLine(_ string, timeout time.Duration) (string, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case s := <-p.lines:
		return s, nil
	case <-p.done:
		return "", io.EOF
	case <-t.C:
		return "", context.DeadlineExceeded
	}
}
func (p *s68FastProc) Stdin() io.WriteCloser { return p }
func (p *s68FastProc) StdoutBytes() []byte   { return nil }
func (p *s68FastProc) StderrBytes() []byte   { return nil }
func (p *s68FastProc) SignalTerm() error     { p.stop.Do(func() { close(p.done) }); return nil }
func (p *s68FastProc) Kill() error           { p.exit.Store(1); return p.SignalTerm() }
func (p *s68FastProc) Close() error          { return p.SignalTerm() }
func (p *s68FastProc) Wait(time.Duration) SubprocessOutcome {
	return SubprocessOutcome{ExitCode: int(p.exit.Load())}
}
func (p *s68FastProc) Write(b []byte) (int, error) {
	var msg s7MaelstromMsg
	if err := json.Unmarshal(b, &msg); err != nil {
		return 0, err
	}
	reply := map[string]any{"in_reply_to": msg.Body["msg_id"]}
	p.fixture.mu.Lock()
	switch msg.Body["type"] {
	case "init":
		reply["type"] = "init_ok"
	case "tick":
		reply["type"] = "tick_ok"
	case "raft_status":
		reply["type"], reply["role"], reply["term"] = "raft_status_ok", "leader", int64(1)
	case "write":
		if msg.Src == "minority-probe" {
			// A plausible temporary-unavailable reply is not itself
			// evidence that the test actually dropped any network traffic.
			reply["type"], reply["code"] = "error", int64(11)
		} else {
			v, _ := s7ToInt64(msg.Body["value"])
			p.fixture.kv[msg.Body["key"].(string)] = v
			reply["type"] = "write_ok"
		}
	case "read":
		if v, ok := p.fixture.kv[msg.Body["key"].(string)]; ok {
			reply["type"], reply["value"] = "read_ok", v
		} else {
			reply["type"], reply["code"] = "error", int64(20)
		}
	case "cas":
		key := msg.Body["key"].(string)
		from, _ := s7ToInt64(msg.Body["from"])
		to, _ := s7ToInt64(msg.Body["to"])
		if v, ok := p.fixture.kv[key]; !ok {
			reply["type"], reply["code"] = "error", int64(20)
		} else if v != from {
			reply["type"], reply["code"] = "error", int64(22)
		} else {
			p.fixture.kv[key] = to
			reply["type"] = "cas_ok"
		}
	}
	p.fixture.mu.Unlock()
	raw, err := json.Marshal(s7MaelstromMsg{Src: p.node, Dest: msg.Src, Body: reply})
	if err != nil {
		return 0, err
	}
	select {
	case p.lines <- string(raw):
		return len(b), nil
	case <-p.done:
		return 0, io.ErrClosedPipe
	}
}

func TestRaftStressFastFixtureRequiresActualFaultTraffic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	fixture := &s68FastFixture{kv: make(map[string]int64)}
	res := s68MakeStressRun(80)(CustomRunContext{
		Ctx: ctx, Deadline: time.Now().Add(4 * time.Second), Timeout: 4 * time.Second,
		WorkDir: t.TempDir(), BaseCmd: []string{"fixture"},
		StartManaged: func(spec ManagedProcSpec) (ManagedProc, error) {
			return &s68FastProc{node: strings.TrimPrefix(filepath.Base(spec.WorkDir), "node_"), fixture: fixture, lines: make(chan string, 32), done: make(chan struct{})}, nil
		},
	})
	if res.Passed || !strings.Contains(res.Message, "partition dropped no inter-node traffic") {
		t.Fatalf("fast fixture with no real fault traffic must fail, got %+v", res)
	}
}
