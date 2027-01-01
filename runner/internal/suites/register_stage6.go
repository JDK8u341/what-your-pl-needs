package suites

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
)

func init() {
	RegisterStage6()
}

// RegisterStage6 registers Stage 6 challenges (#51-#60) into the global registry.
func RegisterStage6() {
	for _, s := range []ChallengeSuite{
		s51DNSWire(),
		s52HTTP1Server(),
		s53HTTP1Client(),
		s54RESPServer(),
		s55WSServer(),
		s56L7Proxy(),
		s57RUDPStream(),
		s58NoiseTunnel(),
		s59MQTTBroker(),
		s60BittorrentPeer(),
	} {
		Register(s)
	}
}

func s6Pass(dur time.Duration, peak uint64, inv int, msg string) CustomRunResult {
	return CustomRunResult{
		Passed:          true,
		Message:         msg,
		Duration:        dur,
		PeakRSSBytes:    peak,
		InvocationCount: inv,
		Notes:           []string{msg},
	}
}

func s6Fail(dur time.Duration, peak uint64, inv int, msg string) CustomRunResult {
	return CustomRunResult{
		Passed:          false,
		Message:         msg,
		Duration:        dur,
		PeakRSSBytes:    peak,
		InvocationCount: inv,
		Notes:           []string{msg},
	}
}

func s6FailErr(dur time.Duration, peak uint64, inv int, err error) CustomRunResult {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return s6Fail(dur, peak, inv, msg)
}

const (
	mib64 uint64 = 1024 * 1024
	kib64 uint64 = 1024
)

func s6CtxRemaining(ctx CustomRunContext, fallback time.Duration) time.Duration {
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

func s6DialContext(ctx CustomRunContext, network, addr string, perTry time.Duration) (net.Conn, error) {
	c := ctx.Ctx
	if c == nil {
		c = context.Background()
	}
	d := net.Dialer{Timeout: perTry}
	return d.DialContext(c, network, addr)
}

func s6ParseReadyAddr(line string) (string, error) {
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

func s6WaitReady(proc ManagedProc, timeout time.Duration) (string, error) {
	line, err := proc.WaitReadyLine("READY ", timeout)
	if err != nil {
		return "", err
	}
	return s6ParseReadyAddr(line)
}

func s6StopGracefully(proc ManagedProc, timeout time.Duration) SubprocessOutcome {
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

func s6DripWrite(ctx context.Context, w io.Writer, data []byte, chunkSize int, delay time.Duration) error {
	if chunkSize <= 0 {
		chunkSize = 1
	}
	for off := 0; off < len(data); {
		if ctx != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
		}
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		if _, err := w.Write(data[off:end]); err != nil {
			return err
		}
		off = end
		if off < len(data) && delay > 0 {
			timer := time.NewTimer(delay)
			if ctx != nil {
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			} else {
				<-timer.C
			}
		}
	}
	return nil
}

func s6HalfCloseWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

type s6SplitMix64 struct {
	state uint64
}

func s6NewSplitMix64(seed uint64) *s6SplitMix64 {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &s6SplitMix64{state: seed}
}

func (r *s6SplitMix64) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *s6SplitMix64) float64() float64 {
	return float64(r.next()>>11) / float64(uint64(1)<<53)
}

func (r *s6SplitMix64) durationBetween(minD, maxD time.Duration) time.Duration {
	if maxD <= minD {
		return minD
	}
	span := uint64(maxD - minD)
	return minD + time.Duration(r.next()%(span+1))
}

type s6FaultConfig struct {
	Network     string // "udp" or "tcp"
	TargetAddr  string
	Seed        uint64
	DropRate    float64
	DupRate     float64
	ReorderRate float64
	CorruptRate float64
	MinJitter   time.Duration
	MaxJitter   time.Duration
	ByteLimit   int64
}

type s6FaultStats struct {
	ClientToTargetPkts   atomic.Int64
	ClientToTargetBytes  atomic.Int64
	TargetToClientPkts   atomic.Int64
	TargetToClientBytes  atomic.Int64
	DroppedPkts          atomic.Int64
	DuplicatedPkts       atomic.Int64
	ReorderedPkts        atomic.Int64
	CorruptedPkts        atomic.Int64
	ByteLimitTriggered   atomic.Bool
}

type s6FaultProxy struct {
	cfg    s6FaultConfig
	stats  s6FaultStats
	rngMu  sync.Mutex
	rng    *s6SplitMix64
	stopCh chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	udpFront  *net.UDPConn
	udpTarget *net.UDPAddr
	tcpLn     net.Listener
	listen    string
}

func s6StartFaultProxy(cfg s6FaultConfig) (*s6FaultProxy, error) {
	p := &s6FaultProxy{
		cfg:    cfg,
		rng:    s6NewSplitMix64(cfg.Seed),
		stopCh: make(chan struct{}),
	}
	switch strings.ToLower(cfg.Network) {
	case "udp":
		laddr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		raddr, err := net.ResolveUDPAddr("udp", cfg.TargetAddr)
		if err != nil {
			return nil, err
		}
		conn, err := net.ListenUDP("udp", laddr)
		if err != nil {
			return nil, err
		}
		p.udpFront = conn
		p.udpTarget = raddr
		p.listen = conn.LocalAddr().String()
		p.wg.Add(1)
		go p.runUDP()
	case "tcp":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		p.tcpLn = ln
		p.listen = ln.Addr().String()
		p.wg.Add(1)
		go p.runTCP()
	default:
		return nil, fmt.Errorf("unsupported proxy network %q", cfg.Network)
	}
	return p, nil
}

func (p *s6FaultProxy) Addr() string {
	return p.listen
}

func (p *s6FaultProxy) Close() {
	p.once.Do(func() {
		close(p.stopCh)
		if p.udpFront != nil {
			_ = p.udpFront.Close()
		}
		if p.tcpLn != nil {
			_ = p.tcpLn.Close()
		}
		p.wg.Wait()
	})
}

func (p *s6FaultProxy) nextDecision(pkt []byte) (drop, dup, reorder bool, delay time.Duration, out []byte) {
	p.rngMu.Lock()
	defer p.rngMu.Unlock()
	if p.cfg.DropRate > 0 && p.rng.float64() < p.cfg.DropRate {
		return true, false, false, 0, nil
	}
	out = append([]byte(nil), pkt...)
	if p.cfg.CorruptRate > 0 && len(out) > 0 && p.rng.float64() < p.cfg.CorruptRate {
		idx := int(p.rng.next() % uint64(len(out)))
		out[idx] ^= 0x5A
		p.stats.CorruptedPkts.Add(1)
	}
	dup = p.cfg.DupRate > 0 && p.rng.float64() < p.cfg.DupRate
	reorder = p.cfg.ReorderRate > 0 && p.rng.float64() < p.cfg.ReorderRate
	if p.cfg.MaxJitter > 0 {
		delay = p.rng.durationBetween(p.cfg.MinJitter, p.cfg.MaxJitter)
	}
	if reorder {
		delay += p.rng.durationBetween(15*time.Millisecond, 40*time.Millisecond)
	}
	return false, dup, reorder, delay, out
}

func (p *s6FaultProxy) runUDP() {
	defer p.wg.Done()
	type peerSess struct {
		clientAddr *net.UDPAddr
		upConn     *net.UDPConn
	}
	var mu sync.Mutex
	sessions := make(map[string]*peerSess)
	defer func() {
		mu.Lock()
		for _, s := range sessions {
			_ = s.upConn.Close()
		}
		mu.Unlock()
	}()

	buf := make([]byte, 65535)
	for {
		n, caddr, err := p.udpFront.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)
		p.stats.ClientToTargetPkts.Add(1)
		p.stats.ClientToTargetBytes.Add(int64(len(pkt)))

		key := caddr.String()
		mu.Lock()
		sess, ok := sessions[key]
		if !ok {
			upConn, err := net.DialUDP("udp", nil, p.udpTarget)
			if err != nil {
				mu.Unlock()
				continue
			}
			sess = &peerSess{clientAddr: caddr, upConn: upConn}
			sessions[key] = sess
			p.wg.Add(1)
			go func(s *peerSess) {
				defer p.wg.Done()
				rb := make([]byte, 65535)
				for {
					m, err := s.upConn.Read(rb)
					if err != nil {
						return
					}
					rpkt := append([]byte(nil), rb[:m]...)
					p.stats.TargetToClientPkts.Add(1)
					p.stats.TargetToClientBytes.Add(int64(len(rpkt)))
					drop, dup, reorder, delay, out := p.nextDecision(rpkt)
					if drop {
						p.stats.DroppedPkts.Add(1)
						continue
					}
					if dup {
						p.stats.DuplicatedPkts.Add(1)
					}
					if reorder {
						p.stats.ReorderedPkts.Add(1)
					}
					p.sendUDPDelayed(func() {
						_, _ = p.udpFront.WriteToUDP(out, s.clientAddr)
						if dup {
							_, _ = p.udpFront.WriteToUDP(out, s.clientAddr)
						}
					}, delay)
				}
			}(sess)
		}
		mu.Unlock()

		drop, dup, reorder, delay, out := p.nextDecision(pkt)
		if drop {
			p.stats.DroppedPkts.Add(1)
			continue
		}
		if dup {
			p.stats.DuplicatedPkts.Add(1)
		}
		if reorder {
			p.stats.ReorderedPkts.Add(1)
		}
		p.sendUDPDelayed(func() {
			_, _ = sess.upConn.Write(out)
			if dup {
				_, _ = sess.upConn.Write(out)
			}
		}, delay)
	}
}

func (p *s6FaultProxy) sendUDPDelayed(fn func(), delay time.Duration) {
	if delay <= 0 {
		fn()
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-p.stopCh:
			return
		case <-t.C:
			fn()
		}
	}()
}

func (p *s6FaultProxy) runTCP() {
	defer p.wg.Done()
	for {
		c, err := p.tcpLn.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		go func(down net.Conn) {
			defer p.wg.Done()
			defer down.Close()
			up, err := net.DialTimeout("tcp", p.cfg.TargetAddr, 3*time.Second)
			if err != nil {
				return
			}
			defer up.Close()

			var totalBytes atomic.Int64
			var inner sync.WaitGroup
			inner.Add(2)
			copyDir := func(dst, src net.Conn, toTarget bool) {
				defer inner.Done()
				buf := make([]byte, 32*1024)
				for {
					select {
					case <-p.stopCh:
						return
					default:
					}
					n, err := src.Read(buf)
					if n > 0 {
						chunk := buf[:n]
						cur := totalBytes.Add(int64(n))
						if toTarget {
							p.stats.ClientToTargetBytes.Add(int64(n))
						} else {
							p.stats.TargetToClientBytes.Add(int64(n))
						}
						if p.cfg.ByteLimit > 0 && cur > p.cfg.ByteLimit {
							p.stats.ByteLimitTriggered.Store(true)
							_ = down.Close()
							_ = up.Close()
							return
						}
						if _, werr := dst.Write(chunk); werr != nil {
							return
						}
					}
					if err != nil {
						_ = s6HalfCloseWrite(dst)
						return
					}
				}
			}
			go copyDir(up, down, true)
			go copyDir(down, up, false)
			done := make(chan struct{})
			go func() {
				inner.Wait()
				close(done)
			}()
			select {
			case <-p.stopCh:
			case <-done:
			}
		}(c)
	}
}

func s6BytesEqual(a, b []byte) bool {
	return bytes.Equal(a, b)
}
