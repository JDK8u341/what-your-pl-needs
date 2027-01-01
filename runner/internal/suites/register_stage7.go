package suites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/maelstrom"
)

func init() {
	RegisterStage7()
}

// RegisterStage7 registers Stage 7 challenges (#61-#70) into the global registry.
func RegisterStage7() {
	for _, s := range []ChallengeSuite{
		s61PoliteCrawler(),
		s62ResilGateway(),
		s63LeaseJobq(),
		s64CommitLog(),
		s65SuperviseTree(),
		s66SWIMGossip(),
		s67DeltaCRDT(),
		s68RaftKV(),
		s69MiniDynamo(),
		s70Sharded2PC(),
	} {
		Register(s)
	}
}

func s7CtxRemaining(ctx CustomRunContext, fallback time.Duration) time.Duration {
	if !ctx.Deadline.IsZero() {
		rem := time.Until(ctx.Deadline)
		if rem <= 0 {
			return 50 * time.Millisecond
		}
		return rem
	}
	if ctx.Timeout > 0 {
		return ctx.Timeout
	}
	return fallback
}

func s7DialContext(ctx CustomRunContext, network, addr string, perTry time.Duration) (net.Conn, error) {
	c := ctx.Ctx
	if c == nil {
		c = context.Background()
	}
	d := net.Dialer{Timeout: perTry}
	return d.DialContext(c, network, addr)
}

func s7ParseReadyAddr(line string) (string, error) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "READY ") {
		return "", fmt.Errorf("expected READY <addr> line, got %q", line)
	}
	addr := strings.TrimSpace(strings.TrimPrefix(line, "READY "))
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid READY address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("invalid READY port in %q", addr)
	}
	if host == "" {
		addr = net.JoinHostPort("127.0.0.1", portStr)
	}
	return addr, nil
}

func s7WaitReady(proc ManagedProc, timeout time.Duration) (string, error) {
	line, err := proc.WaitReadyLine("READY ", timeout)
	if err != nil {
		return "", err
	}
	return s7ParseReadyAddr(line)
}

func s7MaxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func s7CloseStdin(proc ManagedProc) {
	if proc != nil {
		if w := proc.Stdin(); w != nil {
			_ = w.Close()
		}
	}
}

func s7StopGracefully(proc ManagedProc, timeout time.Duration) SubprocessOutcome {
	if proc == nil {
		return SubprocessOutcome{ExitCode: -1, StartErr: errors.New("nil ManagedProc")}
	}
	_ = proc.SignalTerm()
	out := proc.Wait(timeout)
	if out.TimedOut {
		_ = proc.Kill()
	}
	return out
}

// --- Deterministic SplitMix64 ---

type s7SplitMix64 struct {
	state uint64
}

func s7NewSplitMix64(seed uint64) *s7SplitMix64 {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &s7SplitMix64{state: seed}
}

func (r *s7SplitMix64) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *s7SplitMix64) float64() float64 {
	return float64(r.next()>>11) / float64(uint64(1)<<53)
}

func (r *s7SplitMix64) durationBetween(minD, maxD time.Duration) time.Duration {
	if maxD <= minD {
		return minD
	}
	span := uint64(maxD - minD)
	return minD + time.Duration(r.next()%(span+1))
}

// --- FaultProxy with Byte Accounting & Synchronous InterceptRule ---

type s7InterceptRule struct {
	Direction  string // "", "c2s", or "s2c"
	MatchBytes []byte
	Once       bool
	DropMatch  bool
	OnMatch    func(dir string, payload []byte)
	fired      bool
}

type s7FaultProxyConfig struct {
	TargetAddr     string
	Seed           uint64
	DropRate       float64
	InterceptRules []s7InterceptRule
}

type s7FaultProxy struct {
	cfg      s7FaultProxyConfig
	mu       sync.Mutex
	rng      *s7SplitMix64
	paused   bool
	rules    []s7InterceptRule
	tcpLn    net.Listener
	addr     string
	stopCh   chan struct{}
	once     sync.Once
	wg       sync.WaitGroup
	connMu   sync.Mutex
	conns    map[net.Conn]struct{}
	c2sBytes atomic.Uint64
	s2cBytes atomic.Uint64
}

func s7StartFaultProxy(cfg s7FaultProxyConfig) (*s7FaultProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	rulesCopy := make([]s7InterceptRule, len(cfg.InterceptRules))
	copy(rulesCopy, cfg.InterceptRules)
	p := &s7FaultProxy{
		cfg:    cfg,
		rng:    s7NewSplitMix64(cfg.Seed),
		rules:  rulesCopy,
		tcpLn:  ln,
		addr:   ln.Addr().String(),
		stopCh: make(chan struct{}),
		conns:  make(map[net.Conn]struct{}),
	}
	p.wg.Add(1)
	go p.serve()
	return p, nil
}

func (p *s7FaultProxy) Addr() string       { return p.addr }
func (p *s7FaultProxy) TotalBytes() uint64 { return p.c2sBytes.Load() + p.s2cBytes.Load() }
func (p *s7FaultProxy) SetPaused(v bool)   { p.mu.Lock(); p.paused = v; p.mu.Unlock() }
func (p *s7FaultProxy) AddRule(r s7InterceptRule) {
	p.mu.Lock()
	p.rules = append(p.rules, r)
	p.mu.Unlock()
}

func (p *s7FaultProxy) Close() {
	p.once.Do(func() {
		close(p.stopCh)
		_ = p.tcpLn.Close()
		p.connMu.Lock()
		for c := range p.conns {
			_ = c.Close()
		}
		p.connMu.Unlock()
		p.wg.Wait()
	})
}

func (p *s7FaultProxy) track(c net.Conn) {
	p.connMu.Lock()
	p.conns[c] = struct{}{}
	p.connMu.Unlock()
}

func (p *s7FaultProxy) untrack(c net.Conn) {
	p.connMu.Lock()
	delete(p.conns, c)
	p.connMu.Unlock()
}

func (p *s7FaultProxy) evalIntercept(dir string, chunk []byte) bool {
	type hit struct {
		fn   func(string, []byte)
		drop bool
	}
	var hits []hit
	p.mu.Lock()
	for i := range p.rules {
		r := &p.rules[i]
		if r.Once && r.fired {
			continue
		}
		if r.Direction != "" && r.Direction != dir {
			continue
		}
		if len(r.MatchBytes) > 0 && bytes.Contains(chunk, r.MatchBytes) {
			r.fired = true
			hits = append(hits, hit{fn: r.OnMatch, drop: r.DropMatch})
		}
	}
	p.mu.Unlock()
	drop := false
	cp := append([]byte(nil), chunk...)
	for _, h := range hits {
		if h.fn != nil {
			h.fn(dir, cp)
		}
		if h.drop {
			drop = true
		}
	}
	return drop
}

func (p *s7FaultProxy) serve() {
	defer p.wg.Done()
	for {
		c, err := p.tcpLn.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		paused := p.paused
		p.mu.Unlock()
		if paused {
			_ = c.Close()
			continue
		}
		up, err := net.DialTimeout("tcp", p.cfg.TargetAddr, 2*time.Second)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.track(c)
		p.track(up)
		p.wg.Add(2)
		go p.pipe("c2s", c, up)
		go p.pipe("s2c", up, c)
	}
}

func (p *s7FaultProxy) pipe(dir string, src, dst net.Conn) {
	defer p.wg.Done()
	defer func() {
		p.untrack(src)
		p.untrack(dst)
		_ = src.Close()
		_ = dst.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if p.evalIntercept(dir, chunk) {
				return
			}
			p.mu.Lock()
			paused := p.paused
			drop := p.cfg.DropRate > 0 && p.rng.float64() < p.cfg.DropRate
			p.mu.Unlock()
			if paused || drop {
				return
			}
			if dir == "c2s" {
				p.c2sBytes.Add(uint64(n))
			} else {
				p.s2cBytes.Add(uint64(n))
			}
			for rem := chunk; len(rem) > 0; {
				wn, werr := dst.Write(rem)
				if werr != nil {
					return
				}
				rem = rem[wn:]
			}
		}
		if err != nil {
			return
		}
	}
}

// --- Maelstrom JSON-over-stdio Cluster (Mode A) ---

type s7MaelstromMsg = maelstrom.Message

// Message IDs are scoped to their sender, not globally unique across nodes.
type s7ClientReplyKey struct {
	client string
	id     int64
}

type s7NemesisCfg struct {
	MinLatency time.Duration
	MaxLatency time.Duration
	DropRate   float64
	DupRate    float64
	// DuplicateCopies is the total deliveries when duplication triggers; default two.
	DuplicateCopies int
}

type s7SimNode struct {
	id      string
	dir     string
	proc    ManagedProc
	writeMu sync.Mutex
	alive   bool
}

type s7ClusterStats struct {
	MessagesSent             uint64
	InterNodeMessagesSent    uint64
	MessagesDelivered        uint64
	MessagesDropped          uint64
	PartitionMessagesDropped uint64
	MessagesDuped            uint64
	InvocationCount          int
	PeakRSSBytes             uint64
	WorkloadDuration         time.Duration
}

type s7Cluster struct {
	ctx              CustomRunContext
	nodeIDs          []string
	nodeArgv         func(nodeID, nodeDir string) []string
	workDir          string
	mu               sync.Mutex
	nodes            map[string]*s7SimNode
	rng              *s7SplitMix64
	partitions       map[string]int
	partActive       bool
	asymDrops        map[string]float64
	nemesis          s7NemesisCfg
	pendingRPCs      map[s7ClientReplyKey]chan s7MaelstromMsg
	peerProbe        *s7PeerProbe
	nextMsgID        atomic.Int64
	maxPeakRSS       uint64
	invocations      int
	workloadStart    time.Time
	workloadEnd      time.Time
	closed           bool
	msgsSent         atomic.Uint64
	interNodeSent    atomic.Uint64
	msgsDelivered    atomic.Uint64
	msgsDropped      atomic.Uint64
	partitionDropped atomic.Uint64
	msgsDuped        atomic.Uint64
	wg               sync.WaitGroup
}

func s7NewCluster(ctx CustomRunContext, numNodes int, seed uint64, nodeArgv func(nodeID, nodeDir string) []string, nemesis s7NemesisCfg) (*s7Cluster, error) {
	ids := make([]string, numNodes)
	for i := 0; i < numNodes; i++ {
		ids[i] = fmt.Sprintf("n%d", i)
	}
	subDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("sim-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		return nil, err
	}
	return &s7Cluster{
		ctx:         ctx,
		nodeIDs:     ids,
		nodeArgv:    nodeArgv,
		workDir:     subDir,
		nodes:       make(map[string]*s7SimNode, numNodes),
		rng:         s7NewSplitMix64(seed),
		partitions:  make(map[string]int),
		asymDrops:   make(map[string]float64),
		nemesis:     nemesis,
		pendingRPCs: make(map[s7ClientReplyKey]chan s7MaelstromMsg),
	}, nil
}

func (c *s7Cluster) Start() error {
	for _, id := range c.nodeIDs {
		dir := filepath.Join(c.workDir, "node_"+id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			_ = c.Close()
			return err
		}
		c.mu.Lock()
		c.nodes[id] = &s7SimNode{id: id, dir: dir}
		c.mu.Unlock()
	}
	for _, id := range c.nodeIDs {
		if err := c.startSingleNode(id); err != nil {
			_ = c.Close()
			return err
		}
	}
	c.mu.Lock()
	c.workloadStart = time.Now()
	c.mu.Unlock()
	return nil
}

func (c *s7Cluster) startSingleNode(id string) error {
	c.mu.Lock()
	node := c.nodes[id]
	c.mu.Unlock()

	var argv []string
	if c.nodeArgv != nil {
		argv = append(append([]string(nil), c.ctx.BaseCmd...), c.nodeArgv(id, node.dir)...)
	} else {
		argv = append(append([]string(nil), c.ctx.BaseCmd...), "--node-id", id)
	}
	proc, err := c.ctx.StartManaged(ManagedProcSpec{
		Argv:           argv,
		CommandBaseDir: c.ctx.CommandBaseDir,
		WorkDir:        node.dir,
		Env:            c.ctx.Env,
		UnsetEnv:       c.ctx.UnsetEnv,
	})
	if err != nil {
		return err
	}
	if proc.Stdin() == nil {
		_ = proc.Kill()
		_ = proc.Wait(500 * time.Millisecond)
		return fmt.Errorf("node %s: stdin pipe unavailable", id)
	}
	c.mu.Lock()
	node.proc = proc
	node.alive = true
	c.invocations++
	c.mu.Unlock()

	c.wg.Add(1)
	go c.readLoop(id, proc)

	nodeIDsAny := make([]any, len(c.nodeIDs))
	for i, nid := range c.nodeIDs {
		nodeIDsAny[i] = nid
	}
	rep, err := c.SendClientRPC("c0", id, map[string]any{
		"type":     "init",
		"node_id":  id,
		"node_ids": nodeIDsAny,
	}, 5*time.Second)
	if err != nil {
		return fmt.Errorf("init %s: %w", id, err)
	}
	if typ, _ := rep.Body["type"].(string); typ != "init_ok" {
		return fmt.Errorf("init %s: got %q", id, typ)
	}
	return nil
}

func (c *s7Cluster) readLoop(id string, proc ManagedProc) {
	defer c.wg.Done()
	for {
		if c.ctx.Ctx != nil && c.ctx.Ctx.Err() != nil {
			return
		}
		line, err := proc.WaitReadyLine("", 30*time.Second)
		if err != nil {
			return
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var msg s7MaelstromMsg
		if jerr := json.Unmarshal([]byte(trimmed), &msg); jerr != nil {
			continue
		}
		if msg.Src == "" {
			msg.Src = id
		}
		c.routeMessage(msg)
	}
}

type s7PeerProbe struct {
	from, to, typ string
	reply         chan s7MaelstromMsg
}

func (c *s7Cluster) routeMessage(msg s7MaelstromMsg) {
	c.msgsSent.Add(1)
	c.mu.Lock()
	probe := c.peerProbe
	if probe != nil && msg.Src == probe.from && msg.Dest == probe.to && msg.Body["type"] == probe.typ {
		c.peerProbe = nil
		c.mu.Unlock()
		select {
		case probe.reply <- msg:
		default:
		}
		return
	}
	c.mu.Unlock()
	if msg.Body != nil {
		if rawReplyTo, ok := msg.Body["in_reply_to"]; ok {
			if replyTo, okNum := s7ToInt64(rawReplyTo); okNum {
				c.mu.Lock()
				key := s7ClientReplyKey{client: msg.Dest, id: replyTo}
				ch, waiting := c.pendingRPCs[key]
				if waiting {
					delete(c.pendingRPCs, key)
				}
				c.mu.Unlock()
				if waiting {
					c.msgsDelivered.Add(1)
					select {
					case ch <- msg:
					default:
					}
					return
				}
			}
		}
	}

	c.mu.Lock()
	_, srcIsNode := c.nodes[msg.Src]
	destNode, destIsNode := c.nodes[msg.Dest]
	if srcIsNode && destIsNode {
		c.interNodeSent.Add(1)
	}
	if !destIsNode || !destNode.alive {
		c.mu.Unlock()
		c.msgsDropped.Add(1)
		return
	}
	if c.partActive && srcIsNode {
		g1, ok1 := c.partitions[msg.Src]
		g2, ok2 := c.partitions[msg.Dest]
		if !ok1 || !ok2 || g1 != g2 {
			c.partitionDropped.Add(1)
			c.mu.Unlock()
			c.msgsDropped.Add(1)
			return
		}
	}
	dropRate := c.nemesis.DropRate
	if asym, ok := c.asymDrops[msg.Src+"->"+msg.Dest]; ok && asym > dropRate {
		dropRate = asym
	}
	if dropRate > 0 && c.rng.float64() < dropRate {
		c.mu.Unlock()
		c.msgsDropped.Add(1)
		return
	}
	dup := c.nemesis.DupRate > 0 && c.rng.float64() < c.nemesis.DupRate
	copies := c.nemesis.DuplicateCopies
	if copies < 2 {
		copies = 2
	}
	var lat time.Duration
	if c.nemesis.MaxLatency > 0 {
		lat = c.rng.durationBetween(c.nemesis.MinLatency, c.nemesis.MaxLatency)
	}
	c.mu.Unlock()

	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	deliver := func() {
		c.writeToNode(destNode, raw)
		c.msgsDelivered.Add(1)
		if dup {
			for i := 1; i < copies; i++ {
				c.msgsDuped.Add(1)
				c.writeToNode(destNode, raw)
				c.msgsDelivered.Add(1)
			}
		}
	}
	if lat > 0 {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			t := time.NewTimer(lat)
			defer t.Stop()
			select {
			case <-t.C:
				deliver()
			case <-c.ctx.Ctx.Done():
			}
		}()
		return
	}
	deliver()
}

func (c *s7Cluster) writeToNode(node *s7SimNode, line []byte) {
	c.mu.Lock()
	alive := node.alive
	proc := node.proc
	c.mu.Unlock()
	if !alive || proc == nil {
		return
	}
	node.writeMu.Lock()
	defer node.writeMu.Unlock()
	if st := proc.Stdin(); st != nil {
		_, _ = st.Write(line)
	}
}

func (c *s7Cluster) SetPartitions(groups [][]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.partitions = make(map[string]int)
	if len(groups) == 0 {
		c.partActive = false
		return
	}
	c.partActive = true
	for gi, grp := range groups {
		for _, id := range grp {
			c.partitions[id] = gi
		}
	}
}

func (c *s7Cluster) SetAsymmetricDrop(src, dest string, rate float64) {
	c.mu.Lock()
	if rate <= 0 {
		delete(c.asymDrops, src+"->"+dest)
	} else {
		c.asymDrops[src+"->"+dest] = rate
	}
	c.mu.Unlock()
}

func (c *s7Cluster) SetNemesis(cfg s7NemesisCfg) {
	c.mu.Lock()
	c.nemesis = cfg
	c.mu.Unlock()
}

// killNode records the actual managed-process exit. Merely marking a node
// unavailable in the router is not evidence that the tested process crashed.
func (c *s7Cluster) killNode(id string) (SubprocessOutcome, bool, error) {
	c.mu.Lock()
	node, ok := c.nodes[id]
	if !ok || !node.alive || node.proc == nil {
		c.mu.Unlock()
		return SubprocessOutcome{}, false, nil
	}
	node.alive = false
	proc := node.proc
	node.proc = nil
	c.mu.Unlock()

	killErr := proc.Kill()
	out := proc.Wait(2 * time.Second)
	c.mu.Lock()
	if out.PeakRSSBytes > c.maxPeakRSS {
		c.maxPeakRSS = out.PeakRSSBytes
	}
	c.mu.Unlock()
	return out, true, killErr
}

func (c *s7Cluster) KillNode(id string) error {
	_, _, err := c.killNode(id)
	return err
}

// CrashNode is the checked variant used when passing a test requires proof
// that a live node was killed and exited abnormally (SIGKILL on Unix,
// TerminateProcess on Windows), not a no-op or a graceful shutdown.
func (c *s7Cluster) CrashNode(id string) (SubprocessOutcome, error) {
	out, wasLive, err := c.killNode(id)
	if err != nil {
		return out, fmt.Errorf("kill %s: %w", id, err)
	}
	if !wasLive || out.StartErr != nil || out.TimedOut || out.ExitCode == 0 {
		return out, fmt.Errorf("crash %s not confirmed: live=%v exit=%d timeout=%v err=%v", id, wasLive, out.ExitCode, out.TimedOut, out.StartErr)
	}
	return out, nil
}

func (c *s7Cluster) RestartNode(id string) error {
	_ = c.KillNode(id)
	return c.startSingleNode(id)
}

func (c *s7Cluster) SendClientRPC(clientID, dest string, body map[string]any, timeout time.Duration) (s7MaelstromMsg, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	msgID := c.nextMsgID.Add(1)
	bodyCopy := make(map[string]any, len(body)+1)
	for k, v := range body {
		bodyCopy[k] = v
	}
	bodyCopy["msg_id"] = msgID

	ch := make(chan s7MaelstromMsg, 1)
	c.mu.Lock()
	node, ok := c.nodes[dest]
	if !ok || !node.alive {
		c.mu.Unlock()
		return s7MaelstromMsg{}, fmt.Errorf("node %q not alive", dest)
	}
	key := s7ClientReplyKey{client: clientID, id: msgID}
	c.pendingRPCs[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pendingRPCs, key)
		c.mu.Unlock()
	}()

	raw, err := json.Marshal(s7MaelstromMsg{Src: clientID, Dest: dest, Body: bodyCopy})
	if err != nil {
		return s7MaelstromMsg{}, err
	}
	raw = append(raw, '\n')
	c.msgsSent.Add(1)
	c.writeToNode(node, raw)
	c.msgsDelivered.Add(1)

	t := time.NewTimer(timeout)
	defer t.Stop()
	var ctxDone <-chan struct{}
	if c.ctx.Ctx != nil {
		ctxDone = c.ctx.Ctx.Done()
	}
	select {
	case rep := <-ch:
		return rep, nil
	case <-t.C:
		return s7MaelstromMsg{}, fmt.Errorf("RPC msg_id=%d to %s timed out", msgID, dest)
	case <-ctxDone:
		return s7MaelstromMsg{}, c.ctx.Ctx.Err()
	}
}

// Peer RPCs need not use client in_reply_to. Observe the actual protocol
// response to a stopped, genuine cluster peer without imposing client framing.
func (c *s7Cluster) ProbePeerRPC(src, dest, replyType string, body map[string]any, timeout time.Duration) (s7MaelstromMsg, error) {
	c.mu.Lock()
	node := c.nodes[dest]
	source := c.nodes[src]
	if c.peerProbe != nil || node == nil || !node.alive || source == nil || source.alive {
		c.mu.Unlock()
		return s7MaelstromMsg{}, fmt.Errorf("probe requires one stopped source and live destination")
	}
	p := &s7PeerProbe{from: dest, to: src, typ: replyType, reply: make(chan s7MaelstromMsg, 1)}
	c.peerProbe = p
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.peerProbe == p {
			c.peerProbe = nil
		}
		c.mu.Unlock()
	}()
	raw, e := json.Marshal(s7MaelstromMsg{Src: src, Dest: dest, Body: body})
	if e != nil {
		return s7MaelstromMsg{}, e
	}
	c.writeToNode(node, append(raw, '\n'))
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var done <-chan struct{}
	if c.ctx.Ctx != nil {
		done = c.ctx.Ctx.Done()
	}
	select {
	case rep := <-p.reply:
		return rep, nil
	case <-timer.C:
		return s7MaelstromMsg{}, fmt.Errorf("no %s from %s", replyType, dest)
	case <-done:
		return s7MaelstromMsg{}, c.ctx.Ctx.Err()
	}
}

func (c *s7Cluster) MarkWorkloadStart() {
	c.mu.Lock()
	c.workloadStart = time.Now()
	c.workloadEnd = time.Time{}
	c.mu.Unlock()
}

func (c *s7Cluster) MarkWorkloadEnd() {
	c.mu.Lock()
	if !c.workloadStart.IsZero() && c.workloadEnd.IsZero() {
		c.workloadEnd = time.Now()
	}
	c.mu.Unlock()
}

func (c *s7Cluster) Stats() s7ClusterStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	var dur time.Duration
	if !c.workloadStart.IsZero() {
		end := c.workloadEnd
		if end.IsZero() {
			end = time.Now()
		}
		dur = end.Sub(c.workloadStart)
	}
	return s7ClusterStats{
		MessagesSent:             c.msgsSent.Load(),
		InterNodeMessagesSent:    c.interNodeSent.Load(),
		MessagesDelivered:        c.msgsDelivered.Load(),
		MessagesDropped:          c.msgsDropped.Load(),
		PartitionMessagesDropped: c.partitionDropped.Load(),
		MessagesDuped:            c.msgsDuped.Load(),
		InvocationCount:          c.invocations,
		PeakRSSBytes:             c.maxPeakRSS,
		WorkloadDuration:         dur,
	}
}

func (c *s7Cluster) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if !c.workloadStart.IsZero() && c.workloadEnd.IsZero() {
		c.workloadEnd = time.Now()
	}
	live := make([]*s7SimNode, 0, len(c.nodes))
	for _, n := range c.nodes {
		if n.alive && n.proc != nil {
			n.alive = false
			live = append(live, n)
		}
	}
	c.mu.Unlock()

	for _, n := range live {
		_ = n.proc.SignalTerm()
	}
	for _, n := range live {
		out := n.proc.Wait(1500 * time.Millisecond)
		c.mu.Lock()
		if out.PeakRSSBytes > c.maxPeakRSS {
			c.maxPeakRSS = out.PeakRSSBytes
		}
		c.mu.Unlock()
	}
	c.wg.Wait()
	_ = os.RemoveAll(c.workDir)
	return nil
}

func s7ToInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

// --- Exact Linearizability Checker (Wing & Gong / DFS on read/write/cas) ---

type s7HistoryOutcome string

const (
	s7OutcomeOK   s7HistoryOutcome = "ok"
	s7OutcomeFail s7HistoryOutcome = "fail"
	s7OutcomeInfo s7HistoryOutcome = "info"
)

type s7HistoryOp struct {
	ClientID  string
	Type      string // "read", "write", "cas"
	Key       string
	Value     int64
	HasValue  bool
	OldValue  int64
	NewValue  int64
	InvokeSeq int64
	ReturnSeq int64
	Outcome   s7HistoryOutcome
}

type s7LinMemoKey struct {
	mask   string
	hasVal bool
	val    int64
}

func s7CheckLinearizability(ops []s7HistoryOp) error {
	if len(ops) == 0 {
		return nil
	}
	byKey := make(map[string][]s7HistoryOp)
	var keys []string
	for _, op := range ops {
		if _, exists := byKey[op.Key]; !exists {
			keys = append(keys, op.Key)
		}
		byKey[op.Key] = append(byKey[op.Key], op)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := s7CheckSingleKeyLin(k, byKey[k]); err != nil {
			return err
		}
	}
	return nil
}

func s7CheckSingleKeyLin(key string, ops []s7HistoryOp) error {
	n := len(ops)
	if n == 0 {
		return nil
	}
	sorted := make([]s7HistoryOp, n)
	copy(sorted, ops)
	for i := range sorted {
		if sorted[i].Outcome == s7OutcomeInfo && sorted[i].ReturnSeq <= sorted[i].InvokeSeq {
			sorted[i].ReturnSeq = math.MaxInt64
		}
		if sorted[i].ReturnSeq <= sorted[i].InvokeSeq {
			sorted[i].ReturnSeq = sorted[i].InvokeSeq + 1
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].ReturnSeq != sorted[j].ReturnSeq {
			return sorted[i].ReturnSeq < sorted[j].ReturnSeq
		}
		return sorted[i].InvokeSeq < sorted[j].InvokeSeq
	})

	used := make([]byte, n)
	for i := range used {
		used[i] = '0'
	}
	visited := make(map[s7LinMemoKey]bool)

	var dfs func(hasVal bool, val int64) bool
	dfs = func(hasVal bool, val int64) bool {
		minReqRet := int64(math.MaxInt64)
		for i := 0; i < n; i++ {
			if used[i] == '0' && sorted[i].Outcome != s7OutcomeInfo {
				if sorted[i].ReturnSeq < minReqRet {
					minReqRet = sorted[i].ReturnSeq
				}
			}
		}
		if minReqRet == math.MaxInt64 {
			return true
		}

		mKey := s7LinMemoKey{mask: string(used), hasVal: hasVal, val: val}
		if visited[mKey] {
			return false
		}
		visited[mKey] = true

		for i := 0; i < n; i++ {
			if used[i] != '0' {
				continue
			}
			op := sorted[i]
			if op.InvokeSeq >= minReqRet {
				continue
			}
			var ok, nextHas bool
			var nextVal int64
			switch op.Type {
			case "read":
				switch op.Outcome {
				case s7OutcomeOK:
					ok = (hasVal == op.HasValue) && (!hasVal || val == op.Value)
					nextHas, nextVal = hasVal, val
				case s7OutcomeFail:
					ok = true
					nextHas, nextVal = hasVal, val
				case s7OutcomeInfo:
					continue
				}
			case "write":
				switch op.Outcome {
				case s7OutcomeOK, s7OutcomeInfo:
					ok = true
					nextHas, nextVal = true, op.Value
				case s7OutcomeFail:
					ok = true
					nextHas, nextVal = hasVal, val
				}
			case "cas":
				switch op.Outcome {
				case s7OutcomeOK, s7OutcomeInfo:
					if hasVal && val == op.OldValue {
						ok = true
						nextHas, nextVal = true, op.NewValue
					}
				case s7OutcomeFail:
					if !hasVal || val != op.OldValue {
						ok = true
						nextHas, nextVal = hasVal, val
					}
				}
			default:
				return false
			}
			if !ok {
				continue
			}
			used[i] = '1'
			if dfs(nextHas, nextVal) {
				return true
			}
			used[i] = '0'
		}
		return false
	}

	if !dfs(false, 0) {
		var sb strings.Builder
		limit := n
		if limit > 25 {
			limit = 25
		}
		for i := 0; i < limit; i++ {
			o := sorted[i]
			fmt.Fprintf(&sb, "[%d..%d %s out=%s has=%v v=%d %d->%d] ", o.InvokeSeq, o.ReturnSeq, o.Type, o.Outcome, o.HasValue, o.Value, o.OldValue, o.NewValue)
		}
		return fmt.Errorf("history on key %q (%d ops) is NOT linearizable: %s", key, n, sb.String())
	}
	return nil
}
