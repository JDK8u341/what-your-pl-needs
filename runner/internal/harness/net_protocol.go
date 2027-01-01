package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const (
	maxManagedStdoutBytes      = 8 * 1024 * 1024
	maxManagedStderrBytes      = 4 * 1024 * 1024
	maxManagedLines            = 4096
	maxManagedLinePartialBytes = 1 * 1024 * 1024
)

type managedProcBackend interface {
	StdoutReader() io.ReadCloser
	StderrReader() io.ReadCloser
	StdinWriter() io.WriteCloser
	SignalTerm() error
	Kill() error
	WaitExit() (exitCode int, peakRSS uint64, err error)
}

type safeWriteCloser struct {
	mu        sync.Mutex
	f         io.WriteCloser
	closeOnce sync.Once
	closed    atomic.Bool
}

func (s *safeWriteCloser) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() || s.f == nil {
		return 0, io.ErrClosedPipe
	}
	return s.f.Write(p)
}

func (s *safeWriteCloser) Close() error {
	var err error
	s.closeOnce.Do(func() {
		// The underlying OS pipe supports concurrent Write/Close. Never take
		// the write lock here: Close must interrupt a write waiting for a reader.
		s.closed.Store(true)
		if s.f != nil {
			err = s.f.Close()
		}
	})
	return err
}

// ManagedProcess implements suites.ManagedProc with continuous non-blocking pipe draining,
// fast-fail WaitReadyLine, graceful SignalTerm (stdin EOF + SIGTERM), tree Kill, and PeakRSS collection.
type ManagedProcess struct {
	ctx     context.Context
	cancel  context.CancelFunc
	backend managedProcBackend
	start   time.Time

	mu          sync.Mutex
	stdoutBuf   bytes.Buffer
	stderrBuf   bytes.Buffer
	lines       []string
	lineBase    int
	linePartial []byte
	lineCursor  int
	stdoutEOF   bool
	stderrEOF   bool
	exited      bool
	exitCode    int
	peakRSS     uint64
	duration    time.Duration
	timedOut    bool
	changedCh   chan struct{}
	subscribers map[int]chan string
	nextSubID   int

	waitOnce    sync.Once
	waitOutcome suites.SubprocessOutcome

	stdoutDone chan struct{}
	stderrDone chan struct{}
	exitDone   chan struct{}
}

// StartManagedProc starts a long-lived managed subprocess with continuous stdout/stderr draining.
func StartManagedProc(ctx context.Context, spec suites.ManagedProcSpec) (*ManagedProcess, error) {
	var pCtx context.Context
	var cancel context.CancelFunc
	if spec.Timeout > 0 {
		pCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	} else {
		pCtx, cancel = context.WithCancel(ctx)
	}

	backend, err := startManagedPlatform(pCtx, spec)
	if err != nil {
		cancel()
		return nil, err
	}

	m := &ManagedProcess{
		ctx:         pCtx,
		cancel:      cancel,
		backend:     backend,
		start:       time.Now(),
		changedCh:   make(chan struct{}),
		subscribers: make(map[int]chan string),
		stdoutDone:  make(chan struct{}),
		stderrDone:  make(chan struct{}),
		exitDone:    make(chan struct{}),
	}

	go m.drainStdout()
	go m.drainStderr()
	go m.watchExit()
	go m.watchContext()

	return m, nil
}

func (m *ManagedProcess) broadcastLocked() {
	close(m.changedCh)
	m.changedCh = make(chan struct{})
}

func (m *ManagedProcess) emitLineLocked(line string) {
	m.lines = append(m.lines, line)
	if len(m.lines) > maxManagedLines {
		drop := len(m.lines) - maxManagedLines/2
		cp := make([]string, len(m.lines)-drop)
		copy(cp, m.lines[drop:])
		m.lines = cp
		m.lineBase += drop
		if m.lineCursor >= drop {
			m.lineCursor -= drop
		} else {
			m.lineCursor = 0
		}
	}
}

func (m *ManagedProcess) drainStdout() {
	defer close(m.stdoutDone)
	r := m.backend.StdoutReader()
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			m.mu.Lock()
			if m.stdoutBuf.Len() < maxManagedStdoutBytes {
				remain := maxManagedStdoutBytes - m.stdoutBuf.Len()
				if len(chunk) > remain {
					m.stdoutBuf.Write(chunk[:remain])
				} else {
					m.stdoutBuf.Write(chunk)
				}
			}
			for _, b := range chunk {
				if b == '\n' {
					line := strings.TrimSuffix(string(m.linePartial), "\r")
					m.linePartial = m.linePartial[:0]
					m.emitLineLocked(line)
				} else if len(m.linePartial) < maxManagedLinePartialBytes {
					m.linePartial = append(m.linePartial, b)
				}
			}
			m.broadcastLocked()
			m.mu.Unlock()
		}
		if err != nil {
			m.mu.Lock()
			if len(m.linePartial) > 0 {
				line := strings.TrimSuffix(string(m.linePartial), "\r")
				m.linePartial = m.linePartial[:0]
				m.emitLineLocked(line)
			}
			m.stdoutEOF = true
			m.broadcastLocked()
			m.mu.Unlock()
			_ = r.Close()
			return
		}
	}
}

func (m *ManagedProcess) drainStderr() {
	defer close(m.stderrDone)
	r := m.backend.StderrReader()
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			m.mu.Lock()
			if m.stderrBuf.Len() < maxManagedStderrBytes {
				remain := maxManagedStderrBytes - m.stderrBuf.Len()
				if len(chunk) > remain {
					m.stderrBuf.Write(chunk[:remain])
				} else {
					m.stderrBuf.Write(chunk)
				}
			}
			m.broadcastLocked()
			m.mu.Unlock()
		}
		if err != nil {
			m.mu.Lock()
			m.stderrEOF = true
			m.broadcastLocked()
			m.mu.Unlock()
			_ = r.Close()
			return
		}
	}
}

func (m *ManagedProcess) watchExit() {
	defer close(m.exitDone)
	code, peak, _ := m.backend.WaitExit()
	dur := time.Since(m.start)
	m.mu.Lock()
	m.exitCode = code
	m.peakRSS = peak
	m.duration = dur
	m.exited = true
	m.broadcastLocked()
	m.mu.Unlock()
}

func (m *ManagedProcess) watchContext() {
	<-m.ctx.Done()
	m.mu.Lock()
	alreadyExited := m.exited
	if !alreadyExited && m.ctx.Err() != nil {
		m.timedOut = true
	}
	m.mu.Unlock()
	if !alreadyExited {
		_ = m.backend.Kill()
	}
}

// subscribeLines returns a channel receiving every future/unread stdout line until stdout EOF.
func (m *ManagedProcess) subscribeLines() (<-chan string, func()) {
	ch := make(chan string, 256)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	unsub := func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
	}

	m.mu.Lock()
	startAbs := m.lineBase + m.lineCursor
	m.lineCursor = len(m.lines)
	m.mu.Unlock()

	go m.pumpSubscriber(ch, stopCh, startAbs)
	return ch, unsub
}

func (m *ManagedProcess) pumpSubscriber(ch chan string, stopCh <-chan struct{}, nextAbs int) {
	defer close(ch)
	for {
		m.mu.Lock()
		if nextAbs < m.lineBase {
			nextAbs = m.lineBase
		}
		rel := nextAbs - m.lineBase
		var batch []string
		if rel < len(m.lines) {
			batch = make([]string, len(m.lines)-rel)
			copy(batch, m.lines[rel:])
			nextAbs += len(batch)
		}
		eof := m.stdoutEOF
		wch := m.changedCh
		m.mu.Unlock()

		for _, line := range batch {
			select {
			case ch <- line:
			case <-stopCh:
				return
			}
		}
		if len(batch) > 0 {
			continue
		}
		if eof {
			return
		}

		select {
		case <-wch:
		case <-stopCh:
			return
		}
	}
}

func (m *ManagedProcess) Stdin() io.WriteCloser {
	return m.backend.StdinWriter()
}

func (m *ManagedProcess) StdoutBytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.stdoutBuf.Bytes()...)
}

func (m *ManagedProcess) StderrBytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.stderrBuf.Bytes()...)
}

func (m *ManagedProcess) SignalTerm() error {
	return m.backend.SignalTerm()
}

func (m *ManagedProcess) Kill() error {
	return m.backend.Kill()
}

// WaitReadyLine reads stdout line-by-line until a line starts with prefix (e.g. "READY ").
// Fast-fails immediately if the child exits or stdout hits EOF, reporting captured stderr and ExitCode.
// For "READY " lines, validates 1 <= port <= 65535.
func (m *ManagedProcess) WaitReadyLine(prefix string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	for {
		m.mu.Lock()
		for m.lineCursor < len(m.lines) {
			line := m.lines[m.lineCursor]
			m.lineCursor++
			if strings.HasPrefix(line, prefix) {
				m.mu.Unlock()
				if prefix == "READY " || strings.HasPrefix(line, "READY ") {
					if _, _, err := ParseReadyAddr(line, "READY "); err != nil {
						return "", fmt.Errorf("invalid READY line %q: %w", line, err)
					}
				}
				return line, nil
			}
		}
		exited := m.exited
		eof := m.stdoutEOF
		ch := m.changedCh
		m.mu.Unlock()

		if exited || eof {
			// Wait briefly for exit code and stderr pipe to finish flushing for diagnostic clarity.
			select {
			case <-m.exitDone:
			case <-time.After(100 * time.Millisecond):
			}
			select {
			case <-m.stderrDone:
			case <-time.After(50 * time.Millisecond):
			}
			m.mu.Lock()
			code := m.exitCode
			hasExited := m.exited
			stderrStr := strings.TrimSpace(m.stderrBuf.String())
			m.mu.Unlock()
			if hasExited {
				return "", fmt.Errorf("process exited with code %d before emitting %q (stderr: %s)", code, prefix, stderrStr)
			}
			return "", fmt.Errorf("stdout closed (EOF) before emitting %q (stderr: %s)", prefix, stderrStr)
		}

		rem := time.Until(deadline)
		if rem <= 0 || m.ctx.Err() != nil {
			m.mu.Lock()
			stderrStr := strings.TrimSpace(m.stderrBuf.String())
			m.mu.Unlock()
			return "", fmt.Errorf("timed out after %s waiting for %q (stderr: %s)", timeout, prefix, stderrStr)
		}

		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
		case <-m.ctx.Done():
			timer.Stop()
		}
	}
}

// Wait waits up to timeout for the process to exit and drain stdout/stderr, killing it if timeout elapses.
func (m *ManagedProcess) Wait(timeout time.Duration) suites.SubprocessOutcome {
	m.waitOnce.Do(func() {
		defer m.cancel()

		if timeout > 0 {
			timer := time.NewTimer(timeout)
			select {
			case <-m.exitDone:
				timer.Stop()
			case <-timer.C:
				m.mu.Lock()
				if !m.exited {
					m.timedOut = true
				}
				m.mu.Unlock()
				_ = m.backend.Kill()
				select {
				case <-m.exitDone:
				case <-time.After(2 * time.Second):
				}
			}
		} else {
			<-m.exitDone
		}

		// Wait briefly for stdout/stderr drainers to finish; close readers if an escaped grandchild holds them.
		drainWait := time.NewTimer(2 * time.Second)
		stdoutClosed := false
		stderrClosed := false
		for !stdoutClosed || !stderrClosed {
			var sOut <-chan struct{}
			if !stdoutClosed {
				sOut = m.stdoutDone
			}
			var sErr <-chan struct{}
			if !stderrClosed {
				sErr = m.stderrDone
			}
			select {
			case <-sOut:
				stdoutClosed = true
			case <-sErr:
				stderrClosed = true
			case <-drainWait.C:
				_ = m.backend.StdoutReader().Close()
				_ = m.backend.StderrReader().Close()
				stdoutClosed = true
				stderrClosed = true
			}
		}
		drainWait.Stop()

		m.mu.Lock()
		dur := m.duration
		if dur == 0 {
			dur = time.Since(m.start)
		}
		m.waitOutcome = suites.SubprocessOutcome{
			ExitCode:     m.exitCode,
			Stdout:       append([]byte(nil), m.stdoutBuf.Bytes()...),
			Stderr:       append([]byte(nil), m.stderrBuf.Bytes()...),
			Duration:     dur,
			PeakRSSBytes: m.peakRSS,
			TimedOut:     m.timedOut,
		}
		m.mu.Unlock()
	})
	return m.waitOutcome
}

// ParseReadyAddr extracts host:port and validates 1 <= port <= 65535 from a readiness line.
func ParseReadyAddr(line, prefix string) (string, int, error) {
	if prefix == "" {
		prefix = "READY "
	}
	if !strings.HasPrefix(line, prefix) {
		return "", 0, fmt.Errorf("line %q missing prefix %q", line, prefix)
	}
	addr := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, fmt.Errorf("invalid host:port %q: %w", addr, err)
	}
	if host == "" {
		return "", 0, fmt.Errorf("empty host in %q", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("port %q out of valid range [1, 65535]", portStr)
	}
	return addr, port, nil
}

// DripWrite writes data to conn in chunkSize slices separated by delay, testing incremental framing.
func DripWrite(conn net.Conn, data []byte, chunkSize int, delay time.Duration) error {
	if conn == nil {
		return fmt.Errorf("nil net.Conn")
	}
	if chunkSize <= 0 {
		chunkSize = 1
	}
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		for len(chunk) > 0 {
			n, err := conn.Write(chunk)
			if err != nil {
				return err
			}
			chunk = chunk[n:]
		}
		if delay > 0 && end < len(data) {
			time.Sleep(delay)
		}
	}
	return nil
}

// HalfCloseWrite shuts down the write half of a TCP connection (sending FIN while keeping reads open).
func HalfCloseWrite(conn net.Conn) error {
	if conn == nil {
		return fmt.Errorf("nil net.Conn")
	}
	type closeWriter interface {
		CloseWrite() error
	}
	if cw, ok := conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return fmt.Errorf("connection %T does not support HalfCloseWrite", conn)
}

// SplitMix64 is a deterministic 64-bit PRNG for reproducible fault injection and simulation.
type SplitMix64 struct {
	state uint64
}

// NewSplitMix64 creates a SplitMix64 PRNG seeded with seed.
func NewSplitMix64(seed uint64) *SplitMix64 {
	return &SplitMix64{state: seed}
}

func (s *SplitMix64) Next() uint64 {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (s *SplitMix64) Float64() float64 {
	return float64(s.Next()>>11) / float64(uint64(1)<<53)
}

func (s *SplitMix64) Intn(n int) int {
	if n <= 1 {
		return 0
	}
	return int(s.Next() % uint64(n))
}

func (s *SplitMix64) DurationBetween(minD, maxD time.Duration) time.Duration {
	if maxD <= minD {
		return minD
	}
	span := maxD - minD
	return minD + time.Duration(s.Next()%uint64(span+1))
}

// InterceptRule matches forwarded TCP/UDP payloads to fire deterministic synchronous callbacks
// (e.g., killing a target ManagedProc at an exact protocol state such as "PREPARE_OK").
type InterceptRule struct {
	Direction  string // "", "c2s", or "s2c"
	MatchBytes []byte
	MatchFn    func(dir string, payload []byte) bool
	Once       bool
	DropMatch  bool
	OnMatch    func(dir string, payload []byte)
	fired      bool
}

// FaultProxyConfig configures a deterministic TCP or UDP adversarial proxy.
type FaultProxyConfig struct {
	Network        string // "tcp" or "udp" (defaults to "tcp")
	ListenAddr     string // defaults to "127.0.0.1:0"
	TargetAddr     string
	Seed           uint64
	DropRate       float64
	DupRate        float64
	ReorderRate    float64
	MinJitter      time.Duration
	MaxJitter      time.Duration
	InterceptRules []InterceptRule
}

type udpReorderPacket struct {
	payload []byte
	writeFn func([]byte)
}

// FaultProxy proxies TCP or UDP traffic with deterministic seeded faults, byte counting, and synchronous intercept hooks.
type FaultProxy struct {
	cfg     FaultProxyConfig
	network string

	mu          sync.Mutex
	rng         *SplitMix64
	paused      bool
	dropRate    float64
	dupRate     float64
	reorderRate float64
	minJitter   time.Duration
	maxJitter   time.Duration
	rules       []InterceptRule
	reorderSlot *udpReorderPacket

	tcpLn   net.Listener
	udpConn *net.UDPConn
	addr    string

	closed    atomic.Bool
	closeOnce sync.Once
	wg        sync.WaitGroup

	connMu   sync.Mutex
	conns    map[net.Conn]struct{}
	udpPeers map[string]*udpProxySession

	c2sBytes  atomic.Uint64
	s2cBytes  atomic.Uint64
	forwarded atomic.Uint64
	dropped   atomic.Uint64
	duped     atomic.Uint64
	reordered atomic.Uint64
}

type udpProxySession struct {
	clientAddr *net.UDPAddr
	upstream   *net.UDPConn
}

// StartFaultProxy starts a TCP or UDP FaultProxy bound to cfg.ListenAddr (default 127.0.0.1:0).
func StartFaultProxy(cfg FaultProxyConfig) (*FaultProxy, error) {
	if cfg.TargetAddr == "" {
		return nil, fmt.Errorf("FaultProxy requires TargetAddr")
	}
	netw := strings.ToLower(strings.TrimSpace(cfg.Network))
	if netw == "" {
		netw = "tcp"
	}
	if netw != "tcp" && netw != "udp" {
		return nil, fmt.Errorf("unsupported FaultProxy network %q (want tcp or udp)", cfg.Network)
	}
	listenAddr := cfg.ListenAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}

	rulesCopy := make([]InterceptRule, len(cfg.InterceptRules))
	copy(rulesCopy, cfg.InterceptRules)

	p := &FaultProxy{
		cfg:         cfg,
		network:     netw,
		rng:         NewSplitMix64(cfg.Seed),
		dropRate:    cfg.DropRate,
		dupRate:     cfg.DupRate,
		reorderRate: cfg.ReorderRate,
		minJitter:   cfg.MinJitter,
		maxJitter:   cfg.MaxJitter,
		rules:       rulesCopy,
		conns:       make(map[net.Conn]struct{}),
		udpPeers:    make(map[string]*udpProxySession),
	}

	if netw == "tcp" {
		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			return nil, fmt.Errorf("FaultProxy tcp listen %q: %w", listenAddr, err)
		}
		p.tcpLn = ln
		p.addr = ln.Addr().String()
		p.wg.Add(1)
		go p.serveTCP()
	} else {
		laddr, err := net.ResolveUDPAddr("udp", listenAddr)
		if err != nil {
			return nil, fmt.Errorf("FaultProxy resolve listen %q: %w", listenAddr, err)
		}
		uc, err := net.ListenUDP("udp", laddr)
		if err != nil {
			return nil, fmt.Errorf("FaultProxy udp listen %q: %w", listenAddr, err)
		}
		p.udpConn = uc
		p.addr = uc.LocalAddr().String()
		p.wg.Add(1)
		go p.serveUDP()
	}

	return p, nil
}

func (p *FaultProxy) Addr() string                { return p.addr }
func (p *FaultProxy) ClientToServerBytes() uint64 { return p.c2sBytes.Load() }
func (p *FaultProxy) ServerToClientBytes() uint64 { return p.s2cBytes.Load() }
func (p *FaultProxy) TotalBytes() uint64          { return p.c2sBytes.Load() + p.s2cBytes.Load() }
func (p *FaultProxy) PacketsForwarded() uint64    { return p.forwarded.Load() }
func (p *FaultProxy) PacketsDropped() uint64      { return p.dropped.Load() }
func (p *FaultProxy) PacketsDuped() uint64        { return p.duped.Load() }
func (p *FaultProxy) PacketsReordered() uint64    { return p.reordered.Load() }

func (p *FaultProxy) SetPaused(paused bool) {
	p.mu.Lock()
	p.paused = paused
	p.mu.Unlock()
}

func (p *FaultProxy) SetDropRate(r float64) {
	p.mu.Lock()
	p.dropRate = r
	p.mu.Unlock()
}

func (p *FaultProxy) SetDupRate(r float64) {
	p.mu.Lock()
	p.dupRate = r
	p.mu.Unlock()
}

func (p *FaultProxy) SetReorderRate(r float64) {
	p.mu.Lock()
	p.reorderRate = r
	p.mu.Unlock()
}

func (p *FaultProxy) SetJitter(minD, maxD time.Duration) {
	p.mu.Lock()
	p.minJitter = minD
	p.maxJitter = maxD
	p.mu.Unlock()
}

func (p *FaultProxy) evalIntercept(dir string, payload []byte) (drop bool) {
	type matchedRule struct {
		fn   func(string, []byte)
		drop bool
	}
	var toFire []matchedRule

	p.mu.Lock()
	for i := range p.rules {
		r := &p.rules[i]
		if r.Once && r.fired {
			continue
		}
		if r.Direction != "" && r.Direction != dir {
			continue
		}
		matched := false
		if len(r.MatchBytes) > 0 && bytes.Contains(payload, r.MatchBytes) {
			matched = true
		}
		if !matched && r.MatchFn != nil && r.MatchFn(dir, payload) {
			matched = true
		}
		if matched {
			r.fired = true
			toFire = append(toFire, matchedRule{fn: r.OnMatch, drop: r.DropMatch})
		}
	}
	p.mu.Unlock()

	cp := append([]byte(nil), payload...)
	for _, m := range toFire {
		if m.fn != nil {
			m.fn(dir, cp)
		}
		if m.drop {
			drop = true
		}
	}
	return drop
}

func (p *FaultProxy) sampleFaults() (paused bool, drop bool, dup bool, reorder bool, jitter time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		return true, true, false, false, 0
	}
	if p.dropRate > 0 && p.rng.Float64() < p.dropRate {
		return false, true, false, false, 0
	}
	if p.dupRate > 0 && p.rng.Float64() < p.dupRate {
		dup = true
	}
	if p.reorderRate > 0 && p.rng.Float64() < p.reorderRate {
		reorder = true
	}
	if p.maxJitter > 0 {
		jitter = p.rng.DurationBetween(p.minJitter, p.maxJitter)
	}
	return false, false, dup, reorder, jitter
}

func (p *FaultProxy) trackConnPair(c1, c2 net.Conn) bool {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	if p.closed.Load() {
		return false
	}
	p.conns[c1] = struct{}{}
	p.conns[c2] = struct{}{}
	return true
}

func (p *FaultProxy) untrackConn(c net.Conn) {
	p.connMu.Lock()
	delete(p.conns, c)
	p.connMu.Unlock()
}

func (p *FaultProxy) serveTCP() {
	defer p.wg.Done()
	for {
		clientConn, err := p.tcpLn.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		isPaused := p.paused
		p.mu.Unlock()
		if isPaused {
			_ = clientConn.Close()
			p.dropped.Add(1)
			continue
		}

		serverConn, err := net.DialTimeout("tcp", p.cfg.TargetAddr, 3*time.Second)
		if err != nil {
			_ = clientConn.Close()
			continue
		}

		if !p.trackConnPair(clientConn, serverConn) {
			_ = clientConn.Close()
			_ = serverConn.Close()
			return
		}
		var pairActive atomic.Int32
		pairActive.Store(2)
		p.wg.Add(2)
		go p.proxyTCPStream("c2s", clientConn, serverConn, &pairActive)
		go p.proxyTCPStream("s2c", serverConn, clientConn, &pairActive)
	}
}

func (p *FaultProxy) proxyTCPStream(dir string, src, dst net.Conn, pairActive *atomic.Int32) {
	defer p.wg.Done()
	defer func() {
		if pairActive.Add(-1) == 0 {
			_ = src.Close()
			_ = dst.Close()
			p.untrackConn(src)
			p.untrackConn(dst)
		}
	}()

	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if p.evalIntercept(dir, chunk) {
				p.dropped.Add(1)
				_ = src.Close()
				_ = dst.Close()
				return
			}
			paused, drop, _, _, jitter := p.sampleFaults()
			if paused || drop {
				p.dropped.Add(1)
				_ = src.Close()
				_ = dst.Close()
				return
			}
			if jitter > 0 {
				time.Sleep(jitter)
			}
			if dir == "c2s" {
				p.c2sBytes.Add(uint64(n))
			} else {
				p.s2cBytes.Add(uint64(n))
			}
			p.forwarded.Add(1)
			rem := chunk
			for len(rem) > 0 {
				wn, werr := dst.Write(rem)
				if werr != nil {
					_ = src.Close()
					_ = dst.Close()
					return
				}
				rem = rem[wn:]
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				_ = HalfCloseWrite(dst)
			} else {
				_ = src.Close()
				_ = dst.Close()
			}
			return
		}
	}
}

func (p *FaultProxy) serveUDP() {
	defer p.wg.Done()
	taddr, err := net.ResolveUDPAddr("udp", p.cfg.TargetAddr)
	if err != nil {
		return
	}
	buf := make([]byte, 64*1024)
	for {
		n, clientAddr, err := p.udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		payload := append([]byte(nil), buf[:n]...)
		sess := p.getOrCreateUDPSession(clientAddr, taddr)
		if sess == nil {
			continue
		}
		p.forwardUDP("c2s", payload, func(data []byte) {
			if wn, werr := sess.upstream.Write(data); werr == nil {
				p.c2sBytes.Add(uint64(wn))
				p.forwarded.Add(1)
			}
		})
	}
}

func (p *FaultProxy) getOrCreateUDPSession(clientAddr, targetAddr *net.UDPAddr) *udpProxySession {
	key := clientAddr.String()
	p.connMu.Lock()
	if sess, ok := p.udpPeers[key]; ok {
		p.connMu.Unlock()
		return sess
	}
	p.connMu.Unlock()

	up, err := net.DialUDP("udp", nil, targetAddr)
	if err != nil {
		return nil
	}

	p.connMu.Lock()
	if existing, ok := p.udpPeers[key]; ok {
		p.connMu.Unlock()
		_ = up.Close()
		return existing
	}
	sess := &udpProxySession{clientAddr: clientAddr, upstream: up}
	p.udpPeers[key] = sess
	p.connMu.Unlock()

	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		buf := make([]byte, 64*1024)
		for {
			n, err := up.Read(buf)
			if err != nil {
				return
			}
			payload := append([]byte(nil), buf[:n]...)
			p.forwardUDP("s2c", payload, func(data []byte) {
				if wn, werr := p.udpConn.WriteToUDP(data, clientAddr); werr == nil {
					p.s2cBytes.Add(uint64(wn))
					p.forwarded.Add(1)
				}
			})
		}
	}()
	return sess
}

func (p *FaultProxy) forwardUDP(dir string, payload []byte, writeFn func([]byte)) {
	if p.evalIntercept(dir, payload) {
		p.dropped.Add(1)
		return
	}
	paused, drop, dup, reorder, jitter := p.sampleFaults()
	if paused || drop {
		p.dropped.Add(1)
		return
	}
	if jitter > 0 {
		time.Sleep(jitter)
	}

	var delayed *udpReorderPacket
	p.mu.Lock()
	if reorder && p.reorderSlot == nil {
		p.reorderSlot = &udpReorderPacket{payload: payload, writeFn: writeFn}
		p.reordered.Add(1)
		p.mu.Unlock()
		return
	}
	if p.reorderSlot != nil {
		delayed = p.reorderSlot
		p.reorderSlot = nil
	}
	p.mu.Unlock()

	writeFn(payload)
	if dup {
		p.duped.Add(1)
		writeFn(payload)
	}
	if delayed != nil {
		delayed.writeFn(delayed.payload)
	}
}

// Close shuts down the FaultProxy and closes all active connections cleanly.
func (p *FaultProxy) Close() error {
	p.closeOnce.Do(func() {
		p.closed.Store(true)
		p.mu.Lock()
		delayed := p.reorderSlot
		p.reorderSlot = nil
		p.mu.Unlock()
		if delayed != nil {
			delayed.writeFn(delayed.payload)
		}

		if p.tcpLn != nil {
			_ = p.tcpLn.Close()
		}
		if p.udpConn != nil {
			_ = p.udpConn.Close()
		}
		p.connMu.Lock()
		toClose := make([]io.Closer, 0, len(p.conns)+len(p.udpPeers))
		for c := range p.conns {
			toClose = append(toClose, c)
		}
		for _, s := range p.udpPeers {
			toClose = append(toClose, s.upstream)
		}
		p.connMu.Unlock()
		for _, c := range toClose {
			_ = c.Close()
		}
		p.wg.Wait()
	})
	return nil
}

// ResourceSample snapshots this same running service. Peak RSS at exit is
// still obtained independently by the normal process accounting path.
func (m *ManagedProcess) ResourceSample() (rss uint64, handles int, err error) {
	if s, ok := m.backend.(interface{ ResourceSample() (uint64, int, error) }); ok {
		return s.ResourceSample()
	}
	return 0, 0, fmt.Errorf("live RSS and descriptor accounting unavailable on this platform")
}
