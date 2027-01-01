package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

// MaelstromMessage represents the standard Maelstrom JSON-over-stdio message envelope.
type MaelstromMessage struct {
	Src  string         `json:"src"`
	Dest string         `json:"dest"`
	Body map[string]any `json:"body"`
}

// Message IDs are scoped to their sender, not globally unique across nodes.
type clientReplyKey struct {
	client string
	id     int64
}

// NemesisConfig configures deterministic network fault injection inside a Maelstrom Cluster.
type NemesisConfig struct {
	MinLatency time.Duration
	MaxLatency time.Duration
	DropRate   float64
	DupRate    float64
}

// ClusterConfig configures a Mode A Maelstrom JSON-over-stdio multi-node cluster.
type ClusterConfig struct {
	NodeIDs        []string
	NumNodes       int
	BaseCmd        []string
	NodeArgv       func(nodeID, nodeDir string) []string
	CommandBaseDir string
	WorkDir        string
	Env            map[string]string
	UnsetEnv       []string
	Seed           uint64
	SkipInit       bool
	InitTimeout    time.Duration
	StartManaged   func(spec suites.ManagedProcSpec) (suites.ManagedProc, error)
	Nemesis        NemesisConfig
}

// ClusterStats reports aggregate metrics for multi-node simulations.
type ClusterStats struct {
	MessagesSent      uint64
	MessagesDelivered uint64
	MessagesDropped   uint64
	MessagesDuped     uint64
	InvocationCount   int
	PeakRSSBytes      uint64
	WorkloadDuration  time.Duration
}

type simNode struct {
	id      string
	dir     string
	proc    suites.ManagedProc
	writeMu sync.Mutex
	alive   bool
	unsub   func()
}

// Cluster runs a Mode A deterministic Maelstrom JSON-over-stdio cluster.
type Cluster struct {
	cfg     ClusterConfig
	ctx     context.Context
	cancel  context.CancelFunc
	nodeIDs []string

	mu            sync.Mutex
	nodes         map[string]*simNode
	rng           *SplitMix64
	partitions    map[string]int // nodeID -> partition group index (when partitionActive)
	partActive    bool
	asymDrops     map[string]float64 // "src->dest" -> drop rate
	nemesis       NemesisConfig
	pendingRPCs   map[clientReplyKey]chan MaelstromMessage
	nextMsgID     atomic.Int64
	maxPeakRSS    uint64
	invocations   int
	workloadStart time.Time
	workloadEnd   time.Time
	closed        bool

	msgsSent      atomic.Uint64
	msgsDelivered atomic.Uint64
	msgsDropped   atomic.Uint64
	msgsDuped     atomic.Uint64

	wg sync.WaitGroup
}

// NewCluster initializes a Maelstrom cluster configuration (call Start to spawn nodes).
func NewCluster(ctx context.Context, cfg ClusterConfig) (*Cluster, error) {
	nodeIDs := append([]string(nil), cfg.NodeIDs...)
	if len(nodeIDs) == 0 {
		if cfg.NumNodes <= 0 {
			return nil, fmt.Errorf("ClusterConfig requires NodeIDs or NumNodes > 0")
		}
		nodeIDs = make([]string, cfg.NumNodes)
		for i := 0; i < cfg.NumNodes; i++ {
			nodeIDs[i] = fmt.Sprintf("n%d", i)
		}
	}
	if cfg.WorkDir == "" {
		return nil, fmt.Errorf("ClusterConfig requires WorkDir")
	}
	if cfg.InitTimeout <= 0 {
		cfg.InitTimeout = 5 * time.Second
	}

	cCtx, cancel := context.WithCancel(ctx)
	return &Cluster{
		cfg:         cfg,
		ctx:         cCtx,
		cancel:      cancel,
		nodeIDs:     nodeIDs,
		nodes:       make(map[string]*simNode, len(nodeIDs)),
		rng:         NewSplitMix64(cfg.Seed),
		partitions:  make(map[string]int),
		asymDrops:   make(map[string]float64),
		nemesis:     cfg.Nemesis,
		pendingRPCs: make(map[clientReplyKey]chan MaelstromMessage),
	}, nil
}

// Start spawns all cluster nodes, optionally sends Maelstrom `init`, and begins the workload clock.
func (c *Cluster) Start(ctx context.Context) error {
	for _, id := range c.nodeIDs {
		nodeDir := filepath.Join(c.cfg.WorkDir, "node_"+id)
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			_ = c.Close()
			return fmt.Errorf("create node dir %q: %w", nodeDir, err)
		}
		c.mu.Lock()
		c.nodes[id] = &simNode{id: id, dir: nodeDir}
		c.mu.Unlock()
	}

	for _, id := range c.nodeIDs {
		if err := c.startSingleNode(ctx, id); err != nil {
			_ = c.Close()
			return err
		}
	}

	c.mu.Lock()
	c.workloadStart = time.Now()
	c.mu.Unlock()
	return nil
}

func (c *Cluster) startSingleNode(ctx context.Context, id string) error {
	c.mu.Lock()
	node, ok := c.nodes[id]
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown node %q", id)
	}

	var argv []string
	if c.cfg.NodeArgv != nil {
		argv = c.cfg.NodeArgv(id, node.dir)
	} else {
		argv = append(append([]string(nil), c.cfg.BaseCmd...), "--node-id", id)
	}

	spec := suites.ManagedProcSpec{
		Argv:           argv,
		CommandBaseDir: c.cfg.CommandBaseDir,
		WorkDir:        node.dir,
		Env:            c.cfg.Env,
		UnsetEnv:       c.cfg.UnsetEnv,
	}

	var proc suites.ManagedProc
	var err error
	if c.cfg.StartManaged != nil {
		proc, err = c.cfg.StartManaged(spec)
	} else {
		proc, err = StartManagedProc(c.ctx, spec)
	}
	if err != nil {
		return fmt.Errorf("start node %s: %w", id, err)
	}

	mp, ok := proc.(*ManagedProcess)
	if !ok {
		_ = proc.Kill()
		_ = proc.Wait(time.Second)
		return fmt.Errorf("node %s StartManaged did not return *ManagedProcess", id)
	}
	lineCh, unsub := mp.subscribeLines()

	c.mu.Lock()
	node.proc = proc
	node.alive = true
	node.unsub = unsub
	c.invocations++
	c.mu.Unlock()

	c.wg.Add(1)
	go c.readNodeLoop(id, node, lineCh)

	if !c.cfg.SkipInit {
		nodeIDsAny := make([]any, len(c.nodeIDs))
		for i, nid := range c.nodeIDs {
			nodeIDsAny[i] = nid
		}
		reply, err := c.SendClientRPC(ctx, "c0", id, map[string]any{
			"type":     "init",
			"node_id":  id,
			"node_ids": nodeIDsAny,
		}, c.cfg.InitTimeout)
		if err != nil {
			return fmt.Errorf("init node %s: %w", id, err)
		}
		if typ, _ := reply.Body["type"].(string); typ != "init_ok" {
			return fmt.Errorf("node %s replied %q to init, want init_ok", id, typ)
		}
	}
	return nil
}

func (c *Cluster) readNodeLoop(id string, node *simNode, lineCh <-chan string) {
	defer c.wg.Done()
	for line := range lineCh {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var msg MaelstromMessage
		if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
			continue
		}
		if msg.Src == "" {
			msg.Src = id
		}
		c.routeMessage(msg)
	}
}

func (c *Cluster) routeMessage(msg MaelstromMessage) {
	c.msgsSent.Add(1)

	// Check if destined for a pending client RPC (reply).
	if msg.Body != nil {
		if rawReplyTo, ok := msg.Body["in_reply_to"]; ok {
			if replyTo, okNum := toInt64(rawReplyTo); okNum {
				c.mu.Lock()
				key := clientReplyKey{client: msg.Dest, id: replyTo}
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
	destNode, isNode := c.nodes[msg.Dest]
	if !isNode || !destNode.alive {
		c.mu.Unlock()
		c.msgsDropped.Add(1)
		return
	}
	if !c.canCommunicateLocked(msg.Src, msg.Dest) {
		c.mu.Unlock()
		c.msgsDropped.Add(1)
		return
	}
	dropRate := c.nemesis.DropRate
	if asym, ok := c.asymDrops[msg.Src+"->"+msg.Dest]; ok && asym > dropRate {
		dropRate = asym
	}
	if dropRate > 0 && c.rng.Float64() < dropRate {
		c.mu.Unlock()
		c.msgsDropped.Add(1)
		return
	}
	dup := c.nemesis.DupRate > 0 && c.rng.Float64() < c.nemesis.DupRate
	var lat time.Duration
	if c.nemesis.MaxLatency > 0 {
		lat = c.rng.DurationBetween(c.nemesis.MinLatency, c.nemesis.MaxLatency)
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
			c.msgsDuped.Add(1)
			c.writeToNode(destNode, raw)
			c.msgsDelivered.Add(1)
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
			case <-c.ctx.Done():
			}
		}()
		return
	}
	deliver()
}

func (c *Cluster) canCommunicateLocked(src, dest string) bool {
	if !c.partActive {
		return true
	}
	_, srcIsNode := c.nodes[src]
	_, destIsNode := c.nodes[dest]
	if !srcIsNode || !destIsNode {
		return true
	}
	g1, ok1 := c.partitions[src]
	g2, ok2 := c.partitions[dest]
	return ok1 && ok2 && g1 == g2
}

func (c *Cluster) writeToNode(node *simNode, line []byte) {
	c.mu.Lock()
	alive := node.alive
	proc := node.proc
	c.mu.Unlock()
	if !alive || proc == nil {
		return
	}
	node.writeMu.Lock()
	defer node.writeMu.Unlock()
	_, _ = proc.Stdin().Write(line)
}

// SetPartitions isolates node groups (nodes in different groups drop each other's messages).
// Pass nil or empty slice to heal all partitions.
func (c *Cluster) SetPartitions(groups [][]string) {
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

func (c *Cluster) SetAsymmetricDrop(src, dest string, rate float64) {
	c.mu.Lock()
	if rate <= 0 {
		delete(c.asymDrops, src+"->"+dest)
	} else {
		c.asymDrops[src+"->"+dest] = rate
	}
	c.mu.Unlock()
}

func (c *Cluster) ClearAsymmetricDrops() {
	c.mu.Lock()
	c.asymDrops = make(map[string]float64)
	c.mu.Unlock()
}

func (c *Cluster) SetNemesis(cfg NemesisConfig) {
	c.mu.Lock()
	c.nemesis = cfg
	c.mu.Unlock()
}

// KillNode kills the specified node immediately while preserving its persistent node_<i>/ directory.
func (c *Cluster) KillNode(id string) error {
	c.mu.Lock()
	node, ok := c.nodes[id]
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("unknown node %q", id)
	}
	if !node.alive || node.proc == nil {
		c.mu.Unlock()
		return nil
	}
	node.alive = false
	proc := node.proc
	unsub := node.unsub
	node.proc = nil
	node.unsub = nil
	c.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	_ = proc.Kill()
	out := proc.Wait(2 * time.Second)
	c.mu.Lock()
	if out.PeakRSSBytes > c.maxPeakRSS {
		c.maxPeakRSS = out.PeakRSSBytes
	}
	c.mu.Unlock()
	return nil
}

// RestartNode starts a fresh process for node id using its preserved node_<i>/ directory.
func (c *Cluster) RestartNode(ctx context.Context, id string) error {
	if err := c.KillNode(id); err != nil {
		return err
	}
	return c.startSingleNode(ctx, id)
}

// SendClientRPC sends a Maelstrom message from clientID to dest and awaits its in_reply_to response.
func (c *Cluster) SendClientRPC(ctx context.Context, clientID, dest string, body map[string]any, timeout time.Duration) (MaelstromMessage, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	msgID := c.nextMsgID.Add(1)
	bodyCopy := make(map[string]any, len(body)+1)
	for k, v := range body {
		bodyCopy[k] = v
	}
	bodyCopy["msg_id"] = msgID

	ch := make(chan MaelstromMessage, 1)
	c.mu.Lock()
	node, ok := c.nodes[dest]
	if !ok || !node.alive {
		c.mu.Unlock()
		return MaelstromMessage{}, fmt.Errorf("destination node %q is not alive", dest)
	}
	key := clientReplyKey{client: clientID, id: msgID}
	c.pendingRPCs[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pendingRPCs, key)
		c.mu.Unlock()
	}()

	raw, err := json.Marshal(MaelstromMessage{
		Src:  clientID,
		Dest: dest,
		Body: bodyCopy,
	})
	if err != nil {
		return MaelstromMessage{}, err
	}
	raw = append(raw, '\n')
	c.msgsSent.Add(1)
	c.writeToNode(node, raw)
	c.msgsDelivered.Add(1)

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case rep := <-ch:
		return rep, nil
	case <-timer.C:
		return MaelstromMessage{}, fmt.Errorf("RPC msg_id=%d to %s timed out after %s", msgID, dest, timeout)
	case <-ctx.Done():
		return MaelstromMessage{}, ctx.Err()
	case <-c.ctx.Done():
		return MaelstromMessage{}, c.ctx.Err()
	}
}

func (c *Cluster) MarkWorkloadStart() {
	c.mu.Lock()
	c.workloadStart = time.Now()
	c.workloadEnd = time.Time{}
	c.mu.Unlock()
}

func (c *Cluster) MarkWorkloadEnd() {
	c.mu.Lock()
	if !c.workloadStart.IsZero() && c.workloadEnd.IsZero() {
		c.workloadEnd = time.Now()
	}
	c.mu.Unlock()
}

// Stats returns current message counters, max PeakRSSBytes across all nodes, InvocationCount, and WorkloadDuration.
func (c *Cluster) Stats() ClusterStats {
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
	return ClusterStats{
		MessagesSent:      c.msgsSent.Load(),
		MessagesDelivered: c.msgsDelivered.Load(),
		MessagesDropped:   c.msgsDropped.Load(),
		MessagesDuped:     c.msgsDuped.Load(),
		InvocationCount:   c.invocations,
		PeakRSSBytes:      c.maxPeakRSS,
		WorkloadDuration:  dur,
	}
}

// Close gracefully terminates all live nodes, collects PeakRSSBytes, and waits for router teardown.
func (c *Cluster) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if !c.workloadStart.IsZero() && c.workloadEnd.IsZero() {
		c.workloadEnd = time.Now()
	}
	live := make([]*simNode, 0, len(c.nodes))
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
		if n.unsub != nil {
			n.unsub()
		}
		c.mu.Lock()
		if out.PeakRSSBytes > c.maxPeakRSS {
			c.maxPeakRSS = out.PeakRSSBytes
		}
		c.mu.Unlock()
	}
	c.cancel()
	c.wg.Wait()
	return nil
}

func toInt64(v any) (int64, bool) {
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

// --- Exact Linearizability Checker (Wing & Gong / Porcupine DFS on read/write/cas) ---

type HistoryOutcome string

const (
	OutcomeOK   HistoryOutcome = "ok"
	OutcomeFail HistoryOutcome = "fail"
	OutcomeInfo HistoryOutcome = "info"
)

type HistoryOp struct {
	ClientID  string
	Type      string // "read", "write", "cas"
	Key       string
	Value     int64
	HasValue  bool
	OldValue  int64
	NewValue  int64
	InvokeSeq int64
	ReturnSeq int64
	Outcome   HistoryOutcome
}

type linMemoKey struct {
	mask   string
	hasVal bool
	val    int64
}

// CheckLinearizability performs an exact per-key linearizability check for concurrent
// read/write/cas histories (including indeterminate OutcomeInfo operations).
func CheckLinearizability(ops []HistoryOp) error {
	if len(ops) == 0 {
		return nil
	}
	byKey := make(map[string][]HistoryOp)
	keys := make([]string, 0)
	for _, op := range ops {
		if _, exists := byKey[op.Key]; !exists {
			keys = append(keys, op.Key)
		}
		byKey[op.Key] = append(byKey[op.Key], op)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := checkSingleKeyLinearizability(k, byKey[k]); err != nil {
			return err
		}
	}
	return nil
}

func checkSingleKeyLinearizability(key string, ops []HistoryOp) error {
	n := len(ops)
	if n == 0 {
		return nil
	}
	// Normalize deterministic ordering for search pruning.
	sorted := make([]HistoryOp, n)
	copy(sorted, ops)
	for i := range sorted {
		if sorted[i].Outcome == OutcomeInfo && sorted[i].ReturnSeq <= sorted[i].InvokeSeq {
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
	visited := make(map[linMemoKey]bool)

	var dfs func(hasVal bool, val int64) bool
	dfs = func(hasVal bool, val int64) bool {
		minReqRet := int64(math.MaxInt64)
		for i := 0; i < n; i++ {
			if used[i] == '0' && sorted[i].Outcome != OutcomeInfo {
				if sorted[i].ReturnSeq < minReqRet {
					minReqRet = sorted[i].ReturnSeq
				}
			}
		}
		if minReqRet == math.MaxInt64 {
			return true
		}

		mKey := linMemoKey{mask: string(used), hasVal: hasVal, val: val}
		if visited[mKey] {
			return false
		}
		visited[mKey] = true

		for i := 0; i < n; i++ {
			if used[i] != '0' {
				continue
			}
			op := sorted[i]
			// Any linearized operation MUST precede or overlap the earliest unlinearized returned required op.
			if op.InvokeSeq >= minReqRet {
				continue
			}

			var ok bool
			var nextHas bool
			var nextVal int64

			switch op.Type {
			case "read":
				switch op.Outcome {
				case OutcomeOK:
					ok = (hasVal == op.HasValue) && (!hasVal || val == op.Value)
					nextHas, nextVal = hasVal, val
				case OutcomeFail:
					ok = true
					nextHas, nextVal = hasVal, val
				case OutcomeInfo:
					// An indeterminate read has no observable effect on state; skip branching.
					continue
				}
			case "write":
				switch op.Outcome {
				case OutcomeOK, OutcomeInfo:
					ok = true
					nextHas, nextVal = true, op.Value
				case OutcomeFail:
					ok = true
					nextHas, nextVal = hasVal, val
				}
			case "cas":
				switch op.Outcome {
				case OutcomeOK, OutcomeInfo:
					if hasVal && val == op.OldValue {
						ok = true
						nextHas, nextVal = true, op.NewValue
					}
				case OutcomeFail:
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
		return fmt.Errorf("history on key %q (%d ops) is NOT linearizable", key, n)
	}
	return nil
}

// --- Mode B — Multi-Process Proxy Cluster ---

// ProxyCluster manages N independent SUT processes connected via FaultProxy links,
// aggregating max PeakRSSBytes, total InvocationCount, and SUT workload Duration.
type ProxyCluster struct {
	mu            sync.Mutex
	nodes         map[string]suites.ManagedProc
	proxies       map[string]*FaultProxy
	maxPeakRSS    uint64
	invocations   int
	workloadStart time.Time
	workloadEnd   time.Time
	startManaged  func(suites.ManagedProcSpec) (suites.ManagedProc, error)
}

func NewProxyCluster(startManaged func(suites.ManagedProcSpec) (suites.ManagedProc, error)) *ProxyCluster {
	return &ProxyCluster{
		nodes:        make(map[string]suites.ManagedProc),
		proxies:      make(map[string]*FaultProxy),
		startManaged: startManaged,
	}
}

func (pc *ProxyCluster) StartNode(ctx context.Context, id string, spec suites.ManagedProcSpec) (suites.ManagedProc, error) {
	var proc suites.ManagedProc
	var err error
	if pc.startManaged != nil {
		proc, err = pc.startManaged(spec)
	} else {
		proc, err = StartManagedProc(ctx, spec)
	}
	if err != nil {
		return nil, err
	}
	pc.mu.Lock()
	pc.nodes[id] = proc
	pc.invocations++
	pc.mu.Unlock()
	return proc, nil
}

func (pc *ProxyCluster) KillNode(id string) error {
	pc.mu.Lock()
	proc, ok := pc.nodes[id]
	if ok {
		delete(pc.nodes, id)
	}
	pc.mu.Unlock()
	if !ok || proc == nil {
		return nil
	}
	_ = proc.Kill()
	out := proc.Wait(2 * time.Second)
	pc.mu.Lock()
	if out.PeakRSSBytes > pc.maxPeakRSS {
		pc.maxPeakRSS = out.PeakRSSBytes
	}
	pc.mu.Unlock()
	return nil
}

func (pc *ProxyCluster) AddProxy(name string, cfg FaultProxyConfig) (*FaultProxy, error) {
	fp, err := StartFaultProxy(cfg)
	if err != nil {
		return nil, err
	}
	pc.mu.Lock()
	pc.proxies[name] = fp
	pc.mu.Unlock()
	return fp, nil
}

func (pc *ProxyCluster) MarkWorkloadStart() {
	pc.mu.Lock()
	pc.workloadStart = time.Now()
	pc.workloadEnd = time.Time{}
	pc.mu.Unlock()
}

func (pc *ProxyCluster) MarkWorkloadEnd() {
	pc.mu.Lock()
	if !pc.workloadStart.IsZero() && pc.workloadEnd.IsZero() {
		pc.workloadEnd = time.Now()
	}
	pc.mu.Unlock()
}

func (pc *ProxyCluster) ActiveNodeCount() int {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return len(pc.nodes)
}

func (pc *ProxyCluster) Shutdown(grace time.Duration) error {
	if grace <= 0 {
		grace = 2 * time.Second
	}
	pc.MarkWorkloadEnd()

	pc.mu.Lock()
	nodes := make([]suites.ManagedProc, 0, len(pc.nodes))
	for id, p := range pc.nodes {
		nodes = append(nodes, p)
		delete(pc.nodes, id)
	}
	proxies := make([]*FaultProxy, 0, len(pc.proxies))
	for name, fp := range pc.proxies {
		proxies = append(proxies, fp)
		delete(pc.proxies, name)
	}
	pc.mu.Unlock()

	for _, fp := range proxies {
		_ = fp.Close()
	}
	for _, p := range nodes {
		_ = p.SignalTerm()
	}
	for _, p := range nodes {
		out := p.Wait(grace)
		pc.mu.Lock()
		if out.PeakRSSBytes > pc.maxPeakRSS {
			pc.maxPeakRSS = out.PeakRSSBytes
		}
		pc.mu.Unlock()
	}
	return nil
}

func (pc *ProxyCluster) Stats() ClusterStats {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	var dur time.Duration
	if !pc.workloadStart.IsZero() {
		end := pc.workloadEnd
		if end.IsZero() {
			end = time.Now()
		}
		dur = end.Sub(pc.workloadStart)
	}
	return ClusterStats{
		InvocationCount:  pc.invocations,
		PeakRSSBytes:     pc.maxPeakRSS,
		WorkloadDuration: dur,
	}
}
