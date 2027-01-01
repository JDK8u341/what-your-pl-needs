package supervisex

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonrpcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/procx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

func init() {
	_ = logx.LevelInfo
	_ = procx.DefaultGraceMS
}

// Strategy defines a supervisor restart strategy.
type Strategy string

const (
	OneForOne  Strategy = "one_for_one"
	OneForAll  Strategy = "one_for_all"
	RestForOne Strategy = "rest_for_one"
)

// OverflowPolicy defines bounded mailbox behavior when full.
type OverflowPolicy string

const (
	OverflowDropOldest OverflowPolicy = "drop_oldest"
	OverflowReject     OverflowPolicy = "reject"
)

// LifecycleEvent records a causal supervision tree event.
type LifecycleEvent struct {
	Seq    int64
	TsMs   int64
	Node   string
	Parent string
	Kind   string // "started"|"crashed"|"stopped"|"restarted"|"escalated"
}

// SupervisorSpec configures a supervisor node.
type SupervisorSpec struct {
	ID          string
	Parent      string
	Strategy    Strategy
	MaxRestarts int
	WindowMs    int64
}

// WorkerSpec configures a supervised worker node.
type WorkerSpec struct {
	ID         string
	Parent     string
	MailboxCap int
	Overflow   OverflowPolicy
	Mode       string // "inproc" | "subproc"
}

type mailboxMsg struct {
	op      string
	payload string
	delayMs int64
	replyCh chan mailboxReply
}

type mailboxReply struct {
	ok    bool
	reply string
	err   string
}

// BoundedMailbox is a thread-safe bounded queue supporting drop_oldest and reject overflow.
type BoundedMailbox struct {
	mu       sync.Mutex
	cap      int
	overflow OverflowPolicy
	items    []mailboxMsg
	notifyCh chan struct{}
	closed   bool
}

func NewBoundedMailbox(cap int, overflow OverflowPolicy) *BoundedMailbox {
	if cap < 1 {
		cap = 1
	}
	if overflow != OverflowDropOldest && overflow != OverflowReject {
		overflow = OverflowReject
	}
	return &BoundedMailbox{
		cap:      cap,
		overflow: overflow,
		notifyCh: make(chan struct{}, 1),
	}
}

func (m *BoundedMailbox) Push(msg mailboxMsg) (accepted bool, dropped int, rejected int) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false, 0, 1
	}
	if len(m.items) >= m.cap {
		if m.overflow == OverflowReject {
			m.mu.Unlock()
			return false, 0, 1
		}
		// drop_oldest
		oldest := m.items[0]
		copy(m.items, m.items[1:])
		m.items[len(m.items)-1] = msg
		m.mu.Unlock()
		if oldest.replyCh != nil {
			oldest.replyCh <- mailboxReply{ok: false, err: "dropped_oldest"}
		}
		select {
		case m.notifyCh <- struct{}{}:
		default:
		}
		return true, 1, 0
	}
	m.items = append(m.items, msg)
	m.mu.Unlock()
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
	return true, 0, 0
}

func (m *BoundedMailbox) Pop() (mailboxMsg, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.items) == 0 {
		return mailboxMsg{}, false
	}
	msg := m.items[0]
	copy(m.items, m.items[1:])
	m.items[len(m.items)-1] = mailboxMsg{}
	m.items = m.items[:len(m.items)-1]
	return msg, true
}

func (m *BoundedMailbox) Len() int {
	m.mu.Lock()
	l := len(m.items)
	m.mu.Unlock()
	return l
}

func (m *BoundedMailbox) Close() {
	m.mu.Lock()
	m.closed = true
	pending := m.items
	m.items = nil
	m.mu.Unlock()
	for _, it := range pending {
		if it.replyCh != nil {
			it.replyCh <- mailboxReply{ok: false, err: "stopped"}
		}
	}
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
}

type treeNode struct {
	id          string
	parentID    string
	isSup       bool
	strategy    Strategy
	maxRestarts int
	windowMs    int64
	children    []*treeNode
	restartTs   []int64

	// Worker fields
	mailboxCap int
	overflow   OverflowPolicy
	mode       string

	state    string // "running"|"stopped"|"failed"
	restarts int
	gen      uint64
	mailbox  *BoundedMailbox
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// SupervisorTree manages an Erlang/OTP-style supervision tree.
type SupervisorTree struct {
	mu         sync.Mutex
	nodes      *mapx.Map[string, *treeNode]
	root       *treeNode
	events     []LifecycleEvent
	nextSeq    int64
	startTime  time.Time
	subprocExe string
	crashCh    chan crashNotice
	stopCh     chan struct{}
	actorDone  chan struct{}
	closeOnce  sync.Once
}

type crashNotice struct {
	nodeID string
	gen    uint64
}

// NewSupervisorTree creates a supervision tree with a pre-initialized "root" supervisor.
func NewSupervisorTree() *SupervisorTree {
	exe, _ := os.Executable()
	root := &treeNode{
		id:          "root",
		isSup:       true,
		strategy:    OneForOne,
		maxRestarts: 5,
		windowMs:    5000,
		state:       "running",
	}
	nodes := mapx.NewStringMap[*treeNode]()
	nodes.Put("root", root)

	st := &SupervisorTree{
		nodes:      nodes,
		root:       root,
		startTime:  time.Now(),
		subprocExe: exe,
		crashCh:    make(chan crashNotice, 256),
		stopCh:     make(chan struct{}),
		actorDone:  make(chan struct{}),
	}
	go st.runCrashActor()
	return st
}

func (st *SupervisorTree) nowMs() int64 {
	return time.Since(st.startTime).Milliseconds()
}

func (st *SupervisorTree) emitEventLocked(nodeID, parentID, kind string) {
	st.nextSeq++
	st.events = append(st.events, LifecycleEvent{
		Seq:    st.nextSeq,
		TsMs:   st.nowMs(),
		Node:   nodeID,
		Parent: parentID,
		Kind:   kind,
	})
}

func (st *SupervisorTree) ConfigureRoot(strategy Strategy, maxRestarts int, windowMs int64) error {
	if strategy != OneForOne && strategy != OneForAll && strategy != RestForOne {
		return errors.New("invalid strategy")
	}
	if maxRestarts < 0 || windowMs <= 0 {
		return errors.New("invalid max_restarts or window_ms")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.root.strategy = strategy
	st.root.maxRestarts = maxRestarts
	st.root.windowMs = windowMs
	return nil
}

func (st *SupervisorTree) AddSupervisor(spec SupervisorSpec) error {
	if spec.ID == "" || spec.Parent == "" {
		return errors.New("id and parent are required")
	}
	if spec.Strategy == "" {
		spec.Strategy = OneForOne
	}
	if spec.Strategy != OneForOne && spec.Strategy != OneForAll && spec.Strategy != RestForOne {
		return errors.New("invalid strategy")
	}
	if spec.MaxRestarts <= 0 {
		spec.MaxRestarts = 3
	}
	if spec.WindowMs <= 0 {
		spec.WindowMs = 5000
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.nodes.Has(spec.ID) {
		return errors.New("duplicate node id: " + spec.ID)
	}
	parent, ok := st.nodes.Get(spec.Parent)
	if !ok || !parent.isSup {
		return errors.New("unknown or non-supervisor parent: " + spec.Parent)
	}
	// Validate acyclic tree topology via #38 graphx
	if err := st.verifyDAGLocked(spec.Parent, spec.ID); err != nil {
		return err
	}

	n := &treeNode{
		id:          spec.ID,
		parentID:    spec.Parent,
		isSup:       true,
		strategy:    spec.Strategy,
		maxRestarts: spec.MaxRestarts,
		windowMs:    spec.WindowMs,
		state:       "running",
	}
	st.nodes.Put(spec.ID, n)
	parent.children = append(parent.children, n)
	st.emitEventLocked(n.id, n.parentID, "started")
	return nil
}

func (st *SupervisorTree) verifyDAGLocked(parentID, newID string) error {
	g := graphx.NewEmptyGraph()
	st.nodes.ForEach(func(id string, _ *treeNode) {
		_ = g.AddNode(id, 1)
	})
	_ = g.AddNode(newID, 1)
	st.nodes.ForEach(func(_ string, n *treeNode) {
		if n.parentID != "" {
			_ = g.AddEdge(n.parentID, n.id)
		}
	})
	_ = g.AddEdge(parentID, newID)
	res := g.KahnTopoSort()
	if !res.IsDAG {
		return errors.New("cycle detected in supervision tree")
	}
	return nil
}

func (st *SupervisorTree) AddWorker(spec WorkerSpec) error {
	if spec.ID == "" || spec.Parent == "" {
		return errors.New("id and parent are required")
	}
	if spec.MailboxCap < 0 {
		return errors.New("mailbox_cap must be non-negative")
	}
	if spec.MailboxCap == 0 {
		spec.MailboxCap = 16
	}
	if spec.Overflow == "" {
		spec.Overflow = OverflowReject
	}
	if spec.Overflow != OverflowDropOldest && spec.Overflow != OverflowReject {
		return errors.New("invalid overflow policy")
	}
	if spec.Mode == "" {
		spec.Mode = "inproc"
	}
	if spec.Mode != "inproc" && spec.Mode != "subproc" {
		return errors.New("invalid worker mode")
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.nodes.Has(spec.ID) {
		return errors.New("duplicate node id: " + spec.ID)
	}
	parent, ok := st.nodes.Get(spec.Parent)
	if !ok || !parent.isSup {
		return errors.New("unknown or non-supervisor parent: " + spec.Parent)
	}

	w := &treeNode{
		id:         spec.ID,
		parentID:   spec.Parent,
		isSup:      false,
		mailboxCap: spec.MailboxCap,
		overflow:   spec.Overflow,
		mode:       spec.Mode,
		state:      "stopped",
	}
	st.nodes.Put(spec.ID, w)
	parent.children = append(parent.children, w)
	st.startNodeLocked(w, false)
	return nil
}

func (st *SupervisorTree) startNodeLocked(n *treeNode, isRestart bool) {
	if n.isSup {
		n.state = "running"
		if isRestart {
			n.restarts++
			st.emitEventLocked(n.id, n.parentID, "restarted")
		} else {
			st.emitEventLocked(n.id, n.parentID, "started")
		}
		for _, ch := range n.children {
			st.startNodeLocked(ch, isRestart)
		}
		return
	}

	n.gen++
	gen := n.gen
	n.state = "running"
	n.mailbox = NewBoundedMailbox(n.mailboxCap, n.overflow)
	n.stopCh = make(chan struct{})
	n.doneCh = make(chan struct{})
	if isRestart {
		n.restarts++
		st.emitEventLocked(n.id, n.parentID, "restarted")
	} else {
		st.emitEventLocked(n.id, n.parentID, "started")
	}

	if n.mode == "subproc" {
		go st.runSubprocWorker(n, gen, n.mailbox, n.stopCh, n.doneCh)
	} else {
		go st.runInprocWorker(n, gen, n.mailbox, n.stopCh, n.doneCh)
	}
}

func (st *SupervisorTree) stopNodeLocked(n *treeNode) {
	if n.state == "stopped" && !n.isSup {
		return
	}
	if n.isSup {
		for i := len(n.children) - 1; i >= 0; i-- {
			st.stopNodeLocked(n.children[i])
		}
		if n.state != "stopped" {
			n.state = "stopped"
			st.emitEventLocked(n.id, n.parentID, "stopped")
		}
		return
	}

	if n.state == "stopped" {
		return
	}
	stopCh := n.stopCh
	doneCh := n.doneCh
	mb := n.mailbox
	n.state = "stopped"
	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
	if mb != nil {
		mb.Close()
	}
	st.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
	st.mu.Lock()
	st.emitEventLocked(n.id, n.parentID, "stopped")
}

func (st *SupervisorTree) runInprocWorker(n *treeNode, gen uint64, mb *BoundedMailbox, stopCh, doneCh chan struct{}) {
	defer close(doneCh)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		msg, ok := mb.Pop()
		if !ok {
			select {
			case <-stopCh:
				return
			case <-mb.notifyCh:
				continue
			}
		}
		switch msg.op {
		case "ECHO":
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: true, reply: msg.payload}
			}
		case "SLOW":
			if msg.delayMs > 0 {
				t := time.NewTimer(time.Duration(msg.delayMs) * time.Millisecond)
				select {
				case <-stopCh:
					t.Stop()
					if msg.replyCh != nil {
						msg.replyCh <- mailboxReply{ok: false, err: "stopped"}
					}
					return
				case <-t.C:
				}
			}
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: true, reply: "slow_ok"}
			}
		case "FLOOD_ITEM":
			// No-op flood payload
		case "CRASH":
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: true, reply: "crashed"}
			}
			st.notifyCrash(n.id, gen)
			return
		default:
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: false, err: "unknown op"}
			}
		}
	}
}

func (st *SupervisorTree) runSubprocWorker(n *treeNode, gen uint64, mb *BoundedMailbox, stopCh, doneCh chan struct{}) {
	defer close(doneCh)
	cmd := exec.Command(st.subprocExe, "--worker-subproc")
	inPipe, err := cmd.StdinPipe()
	if err != nil {
		st.notifyCrash(n.id, gen)
		return
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = inPipe.Close()
		st.notifyCrash(n.id, gen)
		return
	}
	if err := cmd.Start(); err != nil {
		_ = inPipe.Close()
		_ = outPipe.Close()
		st.notifyCrash(n.id, gen)
		return
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	br := bufio.NewReader(outPipe)

	cleanupChild := func() {
		_ = inPipe.Close()
		select {
		case <-waitDone:
			return
		case <-time.After(150 * time.Millisecond):
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-waitDone
	}

	for {
		select {
		case <-stopCh:
			cleanupChild()
			return
		default:
		}
		msg, ok := mb.Pop()
		if !ok {
			select {
			case <-stopCh:
				cleanupChild()
				return
			case <-mb.notifyCh:
				continue
			case <-waitDone:
				st.notifyCrash(n.id, gen)
				return
			}
		}

		switch msg.op {
		case "ECHO":
			_, _ = io.WriteString(inPipe, "ECHO "+msg.payload+"\n")
			line, rerr := br.ReadString('\n')
			if rerr != nil {
				if msg.replyCh != nil {
					msg.replyCh <- mailboxReply{ok: false, err: "subproc exited"}
				}
				cleanupChild()
				st.notifyCrash(n.id, gen)
				return
			}
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: true, reply: strings.TrimRight(line, "\r\n")}
			}
		case "SLOW":
			_, _ = io.WriteString(inPipe, "SLOW "+coreio.FormatIntDecimal(msg.delayMs)+"\n")
			lineCh := make(chan string, 1)
			errCh := make(chan error, 1)
			go func() {
				l, e := br.ReadString('\n')
				if e != nil {
					errCh <- e
				} else {
					lineCh <- l
				}
			}()
			select {
			case <-stopCh:
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				<-waitDone
				if msg.replyCh != nil {
					msg.replyCh <- mailboxReply{ok: false, err: "stopped"}
				}
				return
			case <-errCh:
				cleanupChild()
				st.notifyCrash(n.id, gen)
				return
			case <-lineCh:
				if msg.replyCh != nil {
					msg.replyCh <- mailboxReply{ok: true, reply: "slow_ok"}
				}
			}
		case "FLOOD_ITEM":
			// Fast local drain
		case "CRASH":
			_, _ = io.WriteString(inPipe, "CRASH\n")
			_ = inPipe.Close()
			<-waitDone
			if msg.replyCh != nil {
				msg.replyCh <- mailboxReply{ok: true, reply: "crashed"}
			}
			st.notifyCrash(n.id, gen)
			return
		}
	}
}

func (st *SupervisorTree) notifyCrash(nodeID string, gen uint64) {
	select {
	case st.crashCh <- crashNotice{nodeID: nodeID, gen: gen}:
	case <-st.stopCh:
	}
}

func (st *SupervisorTree) runCrashActor() {
	defer close(st.actorDone)
	for {
		select {
		case <-st.stopCh:
			return
		case cn := <-st.crashCh:
			st.mu.Lock()
			n, ok := st.nodes.Get(cn.nodeID)
			if ok && !n.isSup && n.gen == cn.gen && n.state == "running" {
				st.handleChildCrashLocked(n)
			}
			st.mu.Unlock()
		}
	}
}

func (st *SupervisorTree) handleChildCrashLocked(child *treeNode) {
	parent, ok := st.nodes.Get(child.parentID)
	if !ok {
		return
	}
	childIdx := -1
	for i, c := range parent.children {
		if c == child {
			childIdx = i
			break
		}
	}
	if childIdx < 0 {
		return
	}

	// Mark crashed node stopped/failed and wait its goroutine before emitting crashed
	doneCh := child.doneCh
	if child.mailbox != nil {
		child.mailbox.Close()
	}
	child.state = "failed"
	st.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
	st.mu.Lock()
	st.emitEventLocked(child.id, parent.id, "crashed")

	now := st.nowMs()
	cutoff := now - parent.windowMs
	keepIdx := 0
	for keepIdx < len(parent.restartTs) && parent.restartTs[keepIdx] < cutoff {
		keepIdx++
	}
	if keepIdx > 0 {
		parent.restartTs = parent.restartTs[keepIdx:]
	}
	parent.restartTs = append(parent.restartTs, now)

	if len(parent.restartTs) > parent.maxRestarts {
		for i := len(parent.children) - 1; i >= 0; i-- {
			st.stopNodeLocked(parent.children[i])
		}
		parent.state = "failed"
		st.emitEventLocked(parent.id, parent.parentID, "escalated")
		if parent.parentID != "" {
			st.escalateSupervisorLocked(parent)
		}
		return
	}

	switch parent.strategy {
	case OneForOne:
		st.emitEventLocked(child.id, parent.id, "stopped")
		child.state = "stopped"
		st.startNodeLocked(child, true)
	case OneForAll:
		for i := len(parent.children) - 1; i >= 0; i-- {
			c := parent.children[i]
			if c == child {
				c.state = "stopped"
				st.emitEventLocked(c.id, parent.id, "stopped")
			} else {
				st.stopNodeLocked(c)
			}
		}
		for i := 0; i < len(parent.children); i++ {
			st.startNodeLocked(parent.children[i], true)
		}
	case RestForOne:
		for i := len(parent.children) - 1; i >= childIdx; i-- {
			c := parent.children[i]
			if c == child {
				c.state = "stopped"
				st.emitEventLocked(c.id, parent.id, "stopped")
			} else {
				st.stopNodeLocked(c)
			}
		}
		for i := childIdx; i < len(parent.children); i++ {
			st.startNodeLocked(parent.children[i], true)
		}
	}
}

func (st *SupervisorTree) escalateSupervisorLocked(sup *treeNode) {
	grand, ok := st.nodes.Get(sup.parentID)
	if !ok {
		return
	}
	supIdx := -1
	for i, c := range grand.children {
		if c == sup {
			supIdx = i
			break
		}
	}
	if supIdx < 0 {
		return
	}

	now := st.nowMs()
	cutoff := now - grand.windowMs
	keepIdx := 0
	for keepIdx < len(grand.restartTs) && grand.restartTs[keepIdx] < cutoff {
		keepIdx++
	}
	if keepIdx > 0 {
		grand.restartTs = grand.restartTs[keepIdx:]
	}
	grand.restartTs = append(grand.restartTs, now)

	if len(grand.restartTs) > grand.maxRestarts {
		for i := len(grand.children) - 1; i >= 0; i-- {
			st.stopNodeLocked(grand.children[i])
		}
		grand.state = "failed"
		st.emitEventLocked(grand.id, grand.parentID, "escalated")
		if grand.parentID != "" {
			st.escalateSupervisorLocked(grand)
		}
		return
	}

	sup.restartTs = nil
	switch grand.strategy {
	case OneForOne:
		st.emitEventLocked(sup.id, grand.id, "stopped")
		sup.state = "stopped"
		st.startNodeLocked(sup, true)
	case OneForAll:
		for i := len(grand.children) - 1; i >= 0; i-- {
			c := grand.children[i]
			if c == sup {
				c.state = "stopped"
				st.emitEventLocked(c.id, grand.id, "stopped")
			} else {
				st.stopNodeLocked(c)
			}
		}
		for i := 0; i < len(grand.children); i++ {
			st.startNodeLocked(grand.children[i], true)
		}
	case RestForOne:
		for i := len(grand.children) - 1; i >= supIdx; i-- {
			c := grand.children[i]
			if c == sup {
				c.state = "stopped"
				st.emitEventLocked(c.id, grand.id, "stopped")
			} else {
				st.stopNodeLocked(c)
			}
		}
		for i := supIdx; i < len(grand.children); i++ {
			st.startNodeLocked(grand.children[i], true)
		}
	}
}

func (st *SupervisorTree) SendWorker(id, op, payload string, delayMs int64, count int) (replyStr string, accepted, dropped, rejected int, triggered bool, err error) {
	st.mu.Lock()
	n, ok := st.nodes.Get(id)
	if !ok || n.isSup {
		st.mu.Unlock()
		return "", 0, 0, 0, false, errors.New("unknown worker: " + id)
	}
	if n.state != "running" || n.mailbox == nil {
		st.mu.Unlock()
		return "", 0, 0, 0, false, errors.New("worker not running: " + id)
	}
	mb := n.mailbox
	st.mu.Unlock()

	if op == "FLOOD" {
		if count < 1 {
			count = 1
		}
		for i := 0; i < count; i++ {
			acc, drp, rej := mb.Push(mailboxMsg{op: "FLOOD_ITEM"})
			if acc {
				accepted++
			}
			dropped += drp
			rejected += rej
		}
		return "", accepted, dropped, rejected, false, nil
	}

	if op == "CRASH" {
		acc, _, _ := mb.Push(mailboxMsg{op: "CRASH"})
		if !acc {
			return "", 0, 0, 1, false, errors.New("worker mailbox rejected CRASH")
		}
		return "", 0, 0, 0, true, nil
	}

	rch := make(chan mailboxReply, 1)
	acc, _, rej := mb.Push(mailboxMsg{op: op, payload: payload, delayMs: delayMs, replyCh: rch})
	if !acc || rej > 0 {
		return "", 0, 0, 1, false, errors.New("mailbox full")
	}
	select {
	case rep := <-rch:
		if !rep.ok {
			return "", 0, 0, 0, false, errors.New(rep.err)
		}
		return rep.reply, 1, 0, 0, false, nil
	case <-st.stopCh:
		return "", 0, 0, 0, false, errors.New("tree shutting down")
	}
}

func (st *SupervisorTree) Events(sinceSeq int64) []LifecycleEvent {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []LifecycleEvent
	for _, ev := range st.events {
		if ev.Seq > sinceSeq {
			out = append(out, ev)
		}
	}
	return out
}

type NodeStatus struct {
	ID         string
	Kind       string
	State      string
	Restarts   int
	MailboxLen int
}

func (st *SupervisorTree) Status() []NodeStatus {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []NodeStatus
	st.nodes.ForEach(func(id string, n *treeNode) {
		kind := "worker"
		mbLen := 0
		if n.isSup {
			kind = "supervisor"
		} else if n.mailbox != nil {
			mbLen = n.mailbox.Len()
		}
		out = append(out, NodeStatus{
			ID:         id,
			Kind:       kind,
			State:      n.state,
			Restarts:   n.restarts,
			MailboxLen: mbLen,
		})
	})
	sortx.SortStable(out, func(a, b NodeStatus) int {
		return coreio.CompareStrings(a.ID, b.ID)
	})
	return out
}

// Shutdown stops the entire tree in strict reverse declaration / children-before-parent order.
func (st *SupervisorTree) Shutdown() {
	st.closeOnce.Do(func() {
		close(st.stopCh)
		<-st.actorDone
		st.mu.Lock()
		for i := len(st.root.children) - 1; i >= 0; i-- {
			st.stopNodeLocked(st.root.children[i])
		}
		st.root.state = "stopped"
		st.emitEventLocked(st.root.id, "", "stopped")
		st.mu.Unlock()
	})
}

func newJSONRPCServer(st *SupervisorTree) *jsonrpcx.Server {
	srv := jsonrpcx.NewServer(jsonrpcx.DefaultMaxFrameBytes)

	srv.Register("tree.configure_root", func(params *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		if params == nil || params.Kind != jsonx.KindObject {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: "expected object params"}
		}
		strat := OneForOne
		if sv, ok := params.ObjGet("strategy"); ok && sv.Kind == jsonx.KindString {
			strat = Strategy(sv.Str)
		}
		maxR := 5
		if mv, ok := params.ObjGet("max_restarts"); ok && mv.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(mv.NumRaw); okN {
				maxR = int(n)
			}
		}
		winMs := int64(5000)
		if wv, ok := params.ObjGet("window_ms"); ok && wv.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(wv.NumRaw); okN {
				winMs = n
			}
		}
		if err := st.ConfigureRoot(strat, maxR, winMs); err != nil {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})

	srv.Register("tree.add_supervisor", func(params *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		if params == nil || params.Kind != jsonx.KindObject {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: "expected object params"}
		}
		spec := SupervisorSpec{Parent: "root", Strategy: OneForOne, MaxRestarts: 3, WindowMs: 5000}
		if v, ok := params.ObjGet("id"); ok && v.Kind == jsonx.KindString {
			spec.ID = v.Str
		}
		if v, ok := params.ObjGet("parent"); ok && v.Kind == jsonx.KindString {
			spec.Parent = v.Str
		}
		if v, ok := params.ObjGet("strategy"); ok && v.Kind == jsonx.KindString {
			spec.Strategy = Strategy(v.Str)
		}
		if v, ok := params.ObjGet("max_restarts"); ok && v.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(v.NumRaw); okN {
				spec.MaxRestarts = int(n)
			}
		}
		if v, ok := params.ObjGet("window_ms"); ok && v.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(v.NumRaw); okN {
				spec.WindowMs = n
			}
		}
		if err := st.AddSupervisor(spec); err != nil {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})

	srv.Register("tree.add_worker", func(params *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		if params == nil || params.Kind != jsonx.KindObject {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: "expected object params"}
		}
		spec := WorkerSpec{Parent: "root", MailboxCap: 16, Overflow: OverflowReject, Mode: "inproc"}
		if v, ok := params.ObjGet("id"); ok && v.Kind == jsonx.KindString {
			spec.ID = v.Str
		}
		if v, ok := params.ObjGet("parent"); ok && v.Kind == jsonx.KindString {
			spec.Parent = v.Str
		}
		if v, ok := params.ObjGet("mailbox_cap"); ok && v.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(v.NumRaw); okN {
				spec.MailboxCap = int(n)
			}
		}
		if v, ok := params.ObjGet("overflow"); ok && v.Kind == jsonx.KindString {
			spec.Overflow = OverflowPolicy(v.Str)
		}
		if v, ok := params.ObjGet("mode"); ok && v.Kind == jsonx.KindString {
			spec.Mode = v.Str
		}
		if err := st.AddWorker(spec); err != nil {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})

	srv.Register("worker.send", func(params *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		if params == nil || params.Kind != jsonx.KindObject {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: "expected object params"}
		}
		var id, op, payload string
		var delayMs int64
		count := 1
		if v, ok := params.ObjGet("id"); ok && v.Kind == jsonx.KindString {
			id = v.Str
		}
		if v, ok := params.ObjGet("op"); ok && v.Kind == jsonx.KindString {
			op = v.Str
		}
		if v, ok := params.ObjGet("payload"); ok && v.Kind == jsonx.KindString {
			payload = v.Str
		}
		if v, ok := params.ObjGet("delay_ms"); ok && v.Kind == jsonx.KindNumber {
			delayMs, _ = coreio.ParseInt64(v.NumRaw)
		}
		if v, ok := params.ObjGet("count"); ok && v.Kind == jsonx.KindNumber {
			if n, okN := coreio.ParseInt64(v.NumRaw); okN {
				count = int(n)
			}
		}
		rep, acc, drp, rej, trig, err := st.SendWorker(id, op, payload, delayMs, count)
		if err != nil {
			return nil, &jsonrpcx.ErrorObj{Code: jsonrpcx.CodeInvalidParams, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		switch op {
		case "FLOOD":
			out.ObjSet("accepted", jsonx.IntVal(int64(acc)))
			out.ObjSet("dropped", jsonx.IntVal(int64(drp)))
			out.ObjSet("rejected", jsonx.IntVal(int64(rej)))
		case "CRASH":
			out.ObjSet("triggered", jsonx.BoolVal(trig))
		default:
			out.ObjSet("ok", jsonx.BoolVal(true))
			out.ObjSet("reply", jsonx.StringVal(rep))
		}
		return out, nil
	})

	srv.Register("tree.events", func(params *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		var sinceSeq int64
		if params != nil && params.Kind == jsonx.KindObject {
			if v, ok := params.ObjGet("since_seq"); ok && v.Kind == jsonx.KindNumber {
				sinceSeq, _ = coreio.ParseInt64(v.NumRaw)
			}
		}
		evs := st.Events(sinceSeq)
		arr := make([]*jsonx.Value, len(evs))
		for i, ev := range evs {
			o := jsonx.ObjectVal()
			o.ObjSet("seq", jsonx.IntVal(ev.Seq))
			o.ObjSet("ts_ms", jsonx.IntVal(ev.TsMs))
			o.ObjSet("node", jsonx.StringVal(ev.Node))
			o.ObjSet("parent", jsonx.StringVal(ev.Parent))
			o.ObjSet("kind", jsonx.StringVal(ev.Kind))
			arr[i] = o
		}
		out := jsonx.ObjectVal()
		out.ObjSet("events", jsonx.ArrayVal(arr))
		return out, nil
	})

	srv.Register("tree.status", func(_ *jsonx.Value) (*jsonx.Value, *jsonrpcx.ErrorObj) {
		stats := st.Status()
		nodesObj := jsonx.ObjectVal()
		for _, ns := range stats {
			o := jsonx.ObjectVal()
			o.ObjSet("kind", jsonx.StringVal(ns.Kind))
			o.ObjSet("state", jsonx.StringVal(ns.State))
			o.ObjSet("restarts", jsonx.IntVal(int64(ns.Restarts)))
			o.ObjSet("mailbox_len", jsonx.IntVal(int64(ns.MailboxLen)))
			nodesObj.ObjSet(ns.ID, o)
		}
		out := jsonx.ObjectVal()
		out.ObjSet("nodes", nodesObj)
		return out, nil
	})

	return srv
}

// RunWorkerSubproc runs the child worker stdio loop for mode=="subproc".
func RunWorkerSubproc(stdin io.Reader, stdout io.Writer) int {
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.HasPrefix(line, "ECHO ") {
			_, _ = io.WriteString(stdout, strings.TrimPrefix(line, "ECHO ")+"\n")
		} else if strings.HasPrefix(line, "SLOW ") {
			ms, _ := coreio.ParseInt64(strings.TrimPrefix(line, "SLOW "))
			if ms > 0 {
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			_, _ = io.WriteString(stdout, "slow_ok\n")
		} else if line == "CRASH" {
			return 1
		}
	}
	return 0
}

// CLI runs the supervise-tree command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--worker-subproc" {
		return RunWorkerSubproc(stdin, stdout)
	}

	listenAddr := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "supervise-tree: --listen requires value\n")
				return 2
			}
			listenAddr = args[i]
		default:
			_, _ = io.WriteString(stderr, "supervise-tree: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" {
		_, _ = io.WriteString(stderr, "usage: supervise-tree --listen <HOST:PORT>\n")
		return 2
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "supervise-tree: "+err.Error()+"\n")
		return 1
	}

	tree := NewSupervisorTree()
	rpcSrv := newJSONRPCServer(tree)

	var closing atomic.Bool
	var connMu sync.Mutex
	var active []net.Conn
	var wg sync.WaitGroup

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	acceptDone := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if closing.Load() {
					acceptDone <- nil
				} else {
					acceptDone <- err
				}
				return
			}
			connMu.Lock()
			active = append(active, c)
			connMu.Unlock()
			wg.Add(1)
			go func(conn net.Conn) {
				defer wg.Done()
				defer func() {
					conn.Close()
					connMu.Lock()
					for i, ac := range active {
						if ac == conn {
							last := len(active) - 1
							active[i] = active[last]
							active[last] = nil
							active = active[:last]
							break
						}
					}
					connMu.Unlock()
				}()
				_ = rpcSrv.Serve(conn, conn)
			}(c)
		}
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	eofCh := make(chan struct{})
	go func() {
		if stdin != nil {
			_, _ = io.Copy(io.Discard, stdin)
		}
		close(eofCh)
	}()

	select {
	case <-eofCh:
	case <-sigCh:
	}
	signal.Stop(sigCh)

	closing.Store(true)
	_ = ln.Close()
	connMu.Lock()
	conns := append([]net.Conn(nil), active...)
	connMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	wg.Wait()
	tree.Shutdown()

	if aerr := <-acceptDone; aerr != nil {
		_, _ = io.WriteString(stderr, "supervise-tree: "+aerr.Error()+"\n")
		return 1
	}
	return 0
}
