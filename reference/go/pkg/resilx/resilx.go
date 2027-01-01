package resilx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/proxyx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func init() {
	_ = proxyx.Backend{}
}

// Clock abstracts monotonic milliseconds and deterministic sleep/timer waits.
type Clock interface {
	NowMs() int64
	WaitMs(ms int64, stop <-chan struct{}) bool
}

// RealClock uses monotonic wall-clock time.
type RealClock struct {
	start time.Time
}

func NewRealClock() *RealClock {
	return &RealClock{start: time.Now()}
}

func (c *RealClock) NowMs() int64 {
	return time.Since(c.start).Milliseconds()
}

func (c *RealClock) WaitMs(ms int64, stop <-chan struct{}) bool {
	if ms <= 0 {
		return true
	}
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-stop:
		return false
	}
}

type clockWaiter struct {
	deadline int64
	ch       chan struct{}
}

// VirtualClock provides deterministic externally-stepped monotonic milliseconds.
type VirtualClock struct {
	mu      sync.Mutex
	nowMs   int64
	waiters []*clockWaiter
}

func NewVirtualClock() *VirtualClock {
	return &VirtualClock{}
}

func (c *VirtualClock) NowMs() int64 {
	c.mu.Lock()
	v := c.nowMs
	c.mu.Unlock()
	return v
}

func (c *VirtualClock) Advance(deltaMs int64) (int64, error) {
	if deltaMs < 0 {
		return 0, errors.New("resilx: negative clock advance")
	}
	c.mu.Lock()
	c.nowMs += deltaMs
	now := c.nowMs
	var ready []*clockWaiter
	var keep []*clockWaiter
	for _, w := range c.waiters {
		if w.deadline <= now {
			ready = append(ready, w)
		} else {
			keep = append(keep, w)
		}
	}
	c.waiters = keep
	c.mu.Unlock()

	for _, w := range ready {
		close(w.ch)
	}
	return now, nil
}

func (c *VirtualClock) WaitMs(ms int64, stop <-chan struct{}) bool {
	if ms <= 0 {
		return true
	}
	c.mu.Lock()
	deadline := c.nowMs + ms
	if deadline <= c.nowMs {
		c.mu.Unlock()
		return true
	}
	w := &clockWaiter{deadline: deadline, ch: make(chan struct{})}
	c.waiters = append(c.waiters, w)
	c.mu.Unlock()

	select {
	case <-w.ch:
		return true
	case <-stop:
		return false
	}
}

// TokenBucket implements continuous-refill token bucket rate limiting.
type TokenBucket struct {
	capacity     float64
	refillPerSec float64
	tokens       float64
	lastRefillMs int64
}

func NewTokenBucket(capacity int64, refillPerSec float64, nowMs int64) *TokenBucket {
	return &TokenBucket{
		capacity:     float64(capacity),
		refillPerSec: refillPerSec,
		tokens:       float64(capacity),
		lastRefillMs: nowMs,
	}
}

func (tb *TokenBucket) PeekAllow(nowMs int64) bool {
	tb.refill(nowMs)
	return tb.tokens >= 1.0
}

func (tb *TokenBucket) Take(nowMs int64) bool {
	tb.refill(nowMs)
	if tb.tokens < 1.0 {
		return false
	}
	tb.tokens -= 1.0
	return true
}

func (tb *TokenBucket) refill(nowMs int64) {
	if nowMs > tb.lastRefillMs {
		elapsedSec := float64(nowMs-tb.lastRefillMs) / 1000.0
		tb.tokens += elapsedSec * tb.refillPerSec
		if tb.tokens > tb.capacity {
			tb.tokens = tb.capacity
		}
		tb.lastRefillMs = nowMs
	}
}

// SlidingWindow implements a timestamp-log sliding window rate limiter.
type SlidingWindow struct {
	windowMs   int64
	maxCount   int
	timestamps []int64
}

func NewSlidingWindow(windowMs int64, maxCount int) *SlidingWindow {
	return &SlidingWindow{windowMs: windowMs, maxCount: maxCount}
}

func (sw *SlidingWindow) prune(nowMs int64) {
	if sw.windowMs <= 0 {
		sw.timestamps = nil
		return
	}
	cutoff := nowMs - sw.windowMs
	idx := 0
	for idx < len(sw.timestamps) && sw.timestamps[idx] <= cutoff {
		idx++
	}
	if idx > 0 {
		sw.timestamps = sw.timestamps[idx:]
	}
}

func (sw *SlidingWindow) PeekAllow(nowMs int64) bool {
	if sw.maxCount <= 0 || sw.windowMs <= 0 {
		return true
	}
	sw.prune(nowMs)
	return len(sw.timestamps) < sw.maxCount
}

func (sw *SlidingWindow) Record(nowMs int64) {
	if sw.maxCount <= 0 || sw.windowMs <= 0 {
		return
	}
	sw.prune(nowMs)
	sw.timestamps = append(sw.timestamps, nowMs)
}

// CBState enumerates circuit breaker states.
type CBState uint8

const (
	CBClosed CBState = iota
	CBOpen
	CBHalfOpen
)

func (s CBState) String() string {
	switch s {
	case CBOpen:
		return "open"
	case CBHalfOpen:
		return "half_open"
	default:
		return "closed"
	}
}

// CircuitBreaker enforces Closed -> Open -> Half-Open with strict single-probe guard.
type CircuitBreaker struct {
	failureThreshold int
	openTimeoutMs    int64
	state            CBState
	consecFailures   int
	openedAtMs       int64
	probeInFlight    bool
}

func NewCircuitBreaker(failureThreshold int, openTimeoutMs int64) *CircuitBreaker {
	return &CircuitBreaker{
		failureThreshold: failureThreshold,
		openTimeoutMs:    openTimeoutMs,
		state:            CBClosed,
	}
}

func (cb *CircuitBreaker) Acquire(nowMs int64) (allowed bool, isProbe bool, stateAtReject CBState) {
	if cb.state == CBOpen {
		if nowMs-cb.openedAtMs < cb.openTimeoutMs {
			return false, false, CBOpen
		}
		cb.state = CBHalfOpen
		cb.probeInFlight = false
	}
	if cb.state == CBHalfOpen {
		if cb.probeInFlight {
			return false, false, CBHalfOpen
		}
		cb.probeInFlight = true
		return true, true, CBHalfOpen
	}
	return true, false, CBClosed
}

func (cb *CircuitBreaker) ReleaseAbortedProbe() {
	if cb.state == CBHalfOpen {
		cb.probeInFlight = false
	}
}

func (cb *CircuitBreaker) RecordResult(isProbe bool, success bool, nowMs int64) {
	if isProbe {
		cb.probeInFlight = false
		if success {
			cb.state = CBClosed
			cb.consecFailures = 0
		} else {
			cb.state = CBOpen
			cb.openedAtMs = nowMs
		}
		return
	}
	if cb.state == CBClosed {
		if success {
			cb.consecFailures = 0
		} else {
			cb.consecFailures++
			if cb.consecFailures >= cb.failureThreshold {
				cb.state = CBOpen
				cb.openedAtMs = nowMs
			}
		}
	}
}

// Bulkhead bounds concurrent active executions.
type Bulkhead struct {
	max    int
	active int
}

func NewBulkhead(max int) *Bulkhead {
	return &Bulkhead{max: max}
}

func (b *Bulkhead) TryAcquire() bool {
	if b.active >= b.max {
		return false
	}
	b.active++
	return true
}

func (b *Bulkhead) Release() {
	if b.active > 0 {
		b.active--
	}
}

// RoutePolicy configures one gateway route.
type RoutePolicy struct {
	Prefix             string
	Upstream           string
	RateCapacity       int64
	RateRefillPerSec   float64
	WindowMs           int64
	WindowMax          int
	BulkheadMax        int
	CBFailureThreshold int
	CBOpenTimeoutMs    int64
	MaxRetries         int
	RetryBaseMs        int64
	RetryMaxMs         int64
}

// PolicyConfig configures the resilience gateway.
type PolicyConfig struct {
	DefaultTimeoutMs int64
	PRNGSeed         uint64
	Routes           []RoutePolicy
}

func getTomlInt64(tbl *tomlx.TableNode, key string, def int64) (int64, error) {
	v, ok := tbl.Entries.Get(key)
	if !ok {
		return def, nil
	}
	if v.Kind != tomlx.KindInt {
		return 0, errors.New("resilx: expected integer for " + key)
	}
	return v.Int, nil
}

func getTomlFloat64(tbl *tomlx.TableNode, key string, def float64) (float64, error) {
	v, ok := tbl.Entries.Get(key)
	if !ok {
		return def, nil
	}
	switch v.Kind {
	case tomlx.KindFloat:
		return v.Float, nil
	case tomlx.KindInt:
		return float64(v.Int), nil
	default:
		return 0, errors.New("resilx: expected float/int for " + key)
	}
}

func getTomlString(tbl *tomlx.TableNode, key string, def string) (string, error) {
	v, ok := tbl.Entries.Get(key)
	if !ok {
		return def, nil
	}
	if v.Kind != tomlx.KindString {
		return "", errors.New("resilx: expected string for " + key)
	}
	return v.Str, nil
}

// LoadPolicyConfig parses and validates a resil-gateway TOML config using #13 tomlx.
func LoadPolicyConfig(data []byte) (*PolicyConfig, error) {
	root, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}
	cfg := &PolicyConfig{
		DefaultTimeoutMs: 500,
		PRNGSeed:         42,
	}
	if gv, ok := root.Entries.Get("gateway"); ok {
		if gv.Kind != tomlx.KindTable || gv.Table == nil {
			return nil, errors.New("resilx: [gateway] must be a table")
		}
		to, err := getTomlInt64(gv.Table, "default_timeout_ms", 500)
		if err != nil || to <= 0 {
			return nil, errors.New("resilx: invalid gateway.default_timeout_ms")
		}
		seed, err := getTomlInt64(gv.Table, "prng_seed", 42)
		if err != nil || seed < 0 {
			return nil, errors.New("resilx: invalid gateway.prng_seed")
		}
		cfg.DefaultTimeoutMs = to
		cfg.PRNGSeed = uint64(seed)
	}

	rv, ok := root.Entries.Get("routes")
	if !ok || rv.Kind != tomlx.KindArrayOfTables || len(rv.TableArr) == 0 {
		return nil, errors.New("resilx: config must define at least one [[routes]]")
	}

	for _, rt := range rv.TableArr {
		prefix, err := getTomlString(rt, "prefix", "")
		if err != nil || prefix == "" || prefix[0] != '/' {
			return nil, errors.New("resilx: route missing valid prefix")
		}
		upstream, err := getTomlString(rt, "upstream", "")
		if err != nil || upstream == "" {
			return nil, errors.New("resilx: route missing valid upstream")
		}
		capVal, err := getTomlInt64(rt, "rate_capacity", 10)
		if err != nil || capVal <= 0 {
			return nil, errors.New("resilx: invalid rate_capacity")
		}
		refill, err := getTomlFloat64(rt, "rate_refill_per_sec", 1.0)
		if err != nil || refill < 0 {
			return nil, errors.New("resilx: invalid rate_refill_per_sec")
		}
		winMs, err := getTomlInt64(rt, "window_ms", 0)
		if err != nil || winMs < 0 {
			return nil, errors.New("resilx: invalid window_ms")
		}
		winMax, err := getTomlInt64(rt, "window_max", 0)
		if err != nil || winMax < 0 {
			return nil, errors.New("resilx: invalid window_max")
		}
		bhMax, err := getTomlInt64(rt, "bulkhead_max", 4)
		if err != nil || bhMax <= 0 {
			return nil, errors.New("resilx: invalid bulkhead_max")
		}
		cbThresh, err := getTomlInt64(rt, "cb_failure_threshold", 3)
		if err != nil || cbThresh <= 0 {
			return nil, errors.New("resilx: invalid cb_failure_threshold")
		}
		cbOpenMs, err := getTomlInt64(rt, "cb_open_timeout_ms", 5000)
		if err != nil || cbOpenMs <= 0 {
			return nil, errors.New("resilx: invalid cb_open_timeout_ms")
		}
		maxRetries, err := getTomlInt64(rt, "max_retries", 0)
		if err != nil || maxRetries < 0 {
			return nil, errors.New("resilx: invalid max_retries")
		}
		rBase, err := getTomlInt64(rt, "retry_base_ms", 50)
		if err != nil || rBase < 0 {
			return nil, errors.New("resilx: invalid retry_base_ms")
		}
		rMax, err := getTomlInt64(rt, "retry_max_ms", 500)
		if err != nil || rMax < 0 {
			return nil, errors.New("resilx: invalid retry_max_ms")
		}
		cfg.Routes = append(cfg.Routes, RoutePolicy{
			Prefix:             prefix,
			Upstream:           upstream,
			RateCapacity:       capVal,
			RateRefillPerSec:   refill,
			WindowMs:           winMs,
			WindowMax:          int(winMax),
			BulkheadMax:        int(bhMax),
			CBFailureThreshold: int(cbThresh),
			CBOpenTimeoutMs:    cbOpenMs,
			MaxRetries:         int(maxRetries),
			RetryBaseMs:        rBase,
			RetryMaxMs:         rMax,
		})
	}
	return cfg, nil
}

type rateLimiterEntry struct {
	tb *TokenBucket
	sw *SlidingWindow
}

type routeRuntime struct {
	policy  RoutePolicy
	mu      sync.Mutex
	buckets *mapx.Map[string, *rateLimiterEntry]
	cb      *CircuitBreaker
	bh      *Bulkhead
}

// Gateway is the HTTP/1.1 resilience reverse proxy.
type Gateway struct {
	cfg       *PolicyConfig
	clock     Clock
	vclock    *VirtualClock
	rngMu     sync.Mutex
	rng       *logx.SplitMix64
	routes    []*routeRuntime
	httpSrv   *http1x.Server
	stopCh    chan struct{}
	closeOnce sync.Once
	closed    atomic.Bool
}

// NewGateway constructs a resilience Gateway with either real or virtual clock.
func NewGateway(cfg *PolicyConfig, virtualClock bool) *Gateway {
	var clk Clock
	var vclk *VirtualClock
	if virtualClock {
		vclk = NewVirtualClock()
		clk = vclk
	} else {
		clk = NewRealClock()
	}

	routes := make([]*routeRuntime, len(cfg.Routes))
	for i, rp := range cfg.Routes {
		routes[i] = &routeRuntime{
			policy:  rp,
			buckets: mapx.NewStringMap[*rateLimiterEntry](),
			cb:      NewCircuitBreaker(rp.CBFailureThreshold, rp.CBOpenTimeoutMs),
			bh:      NewBulkhead(rp.BulkheadMax),
		}
	}

	g := &Gateway{
		cfg:    cfg,
		clock:  clk,
		vclock: vclk,
		rng:    logx.NewSplitMix64(cfg.PRNGSeed),
		routes: routes,
		stopCh: make(chan struct{}),
	}
	g.httpSrv = http1x.NewServer(g, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
	})
	return g
}

func (g *Gateway) Serve(ln net.Listener) error {
	return g.httpSrv.Serve(ln)
}

func (g *Gateway) Close(grace time.Duration) {
	g.closeOnce.Do(func() {
		g.closed.Store(true)
		close(g.stopCh)
		g.httpSrv.Shutdown(grace)
	})
}

func (g *Gateway) matchRoute(path string) *routeRuntime {
	var best *routeRuntime
	for _, rt := range g.routes {
		if strings.HasPrefix(path, rt.policy.Prefix) {
			if best == nil || len(rt.policy.Prefix) > len(best.policy.Prefix) {
				best = rt
			}
		}
	}
	return best
}

func (g *Gateway) nextJitteredBackoff(baseMs, maxMs int64, attempt int) int64 {
	if baseMs <= 0 {
		return 0
	}
	shift := attempt
	if shift > 16 {
		shift = 16
	}
	exp := baseMs << uint(shift)
	if maxMs > 0 && exp > maxMs {
		exp = maxMs
	}
	g.rngMu.Lock()
	w := g.rng.NextUint64()
	g.rngMu.Unlock()
	rand01 := float64(w>>11) / float64(uint64(1)<<53)
	val := int64(float64(exp) * (0.5 + 0.5*rand01))
	if val < 1 {
		val = 1
	}
	return val
}

func isIdempotentRetryMethod(m string) bool {
	switch strings.ToUpper(m) {
	case "GET", "HEAD", "PUT", "DELETE":
		return true
	}
	return false
}

func (g *Gateway) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	if r.Method == "POST" && r.Path == "/_clock/advance" {
		if g.vclock == nil {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"not in virtual clock mode"}`))
			return
		}
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
			return
		}
		mv, ok := v.ObjGet("ms")
		if !ok || mv.Kind != jsonx.KindNumber {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"missing ms"}`))
			return
		}
		ms, okMs := coreio.ParseInt64(mv.NumRaw)
		if !okMs || ms < 0 {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"negative or invalid ms"}`))
			return
		}
		nowMs, err := g.vclock.Advance(ms)
		if err != nil {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"advance failed"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("now_ms", jsonx.IntVal(nowMs))
		b, _ := jsonx.EncodeCanonicalJCS(out)
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(200, b)
		return
	}

	if r.Method == "GET" && r.Path == "/_resil/status" {
		arr := make([]*jsonx.Value, len(g.routes))
		for i, rt := range g.routes {
			rt.mu.Lock()
			obj := jsonx.ObjectVal()
			obj.ObjSet("prefix", jsonx.StringVal(rt.policy.Prefix))
			obj.ObjSet("cb_state", jsonx.StringVal(rt.cb.state.String()))
			obj.ObjSet("consecutive_failures", jsonx.IntVal(int64(rt.cb.consecFailures)))
			obj.ObjSet("probe_in_flight", jsonx.BoolVal(rt.cb.probeInFlight))
			obj.ObjSet("bulkhead_active", jsonx.IntVal(int64(rt.bh.active)))
			rt.mu.Unlock()
			arr[i] = obj
		}
		root := jsonx.ObjectVal()
		root.ObjSet("routes", jsonx.ArrayVal(arr))
		b, _ := jsonx.EncodeCanonicalJCS(root)
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(200, b)
		return
	}

	rt := g.matchRoute(r.Path)
	if rt == nil {
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(404, []byte("Not Found\n"))
		return
	}

	rateKey, hasRK := r.GetHeader("X-Rate-Key")
	if !hasRK || rateKey == "" {
		host := r.RemoteAddr
		if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			host = h
		}
		rateKey = host
	}

	nowMs := g.clock.NowMs()

	rt.mu.Lock()
	lim, ok := rt.buckets.Get(rateKey)
	if !ok {
		lim = &rateLimiterEntry{
			tb: NewTokenBucket(rt.policy.RateCapacity, rt.policy.RateRefillPerSec, nowMs),
			sw: NewSlidingWindow(rt.policy.WindowMs, rt.policy.WindowMax),
		}
		rt.buckets.Put(rateKey, lim)
	}
	if !lim.tb.PeekAllow(nowMs) || !lim.sw.PeekAllow(nowMs) {
		rt.mu.Unlock()
		w.SetHeader("Retry-After", "1")
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(429, []byte("Too Many Requests\n"))
		return
	}

	allowed, isProbe, rejectState := rt.cb.Acquire(nowMs)
	if !allowed {
		rt.mu.Unlock()
		w.SetHeader("X-Circuit-State", rejectState.String())
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(503, []byte("Service Unavailable (Circuit Open)\n"))
		return
	}

	if !rt.bh.TryAcquire() {
		if isProbe {
			rt.cb.ReleaseAbortedProbe()
		}
		rt.mu.Unlock()
		w.SetHeader("X-Bulkhead-Rejected", "true")
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(503, []byte("Service Unavailable (Bulkhead Full)\n"))
		return
	}

	_ = lim.tb.Take(nowMs)
	lim.sw.Record(nowMs)
	rt.mu.Unlock()

	defer func() {
		rt.mu.Lock()
		rt.bh.Release()
		rt.mu.Unlock()
	}()

	maxAttempts := 1
	if isIdempotentRetryMethod(r.Method) && !isProbe {
		maxAttempts += rt.policy.MaxRetries
	}

	var lastStatus int
	var lastHeaders []http1x.Header
	var lastBody []byte
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			// Stop retrying immediately if circuit breaker opened.
			rt.mu.Lock()
			cbOpen := rt.cb.state == CBOpen
			rt.mu.Unlock()
			if cbOpen {
				break
			}
			backoff := g.nextJitteredBackoff(rt.policy.RetryBaseMs, rt.policy.RetryMaxMs, attempt-1)
			if !g.clock.WaitMs(backoff, g.stopCh) {
				break
			}
			// Re-check circuit breaker after wakeup.
			rt.mu.Lock()
			cbOpen = rt.cb.state == CBOpen
			rt.mu.Unlock()
			if cbOpen {
				break
			}
		}

		st, hdrs, body, err := g.forwardOnce(rt.policy.Upstream, r)
		lastStatus, lastHeaders, lastBody, lastErr = st, hdrs, body, err
		success := err == nil && st < 500

		nowAfter := g.clock.NowMs()
		rt.mu.Lock()
		rt.cb.RecordResult(isProbe, success, nowAfter)
		cbIsOpen := rt.cb.state == CBOpen
		rt.mu.Unlock()

		if success {
			for _, h := range hdrs {
				low := coreio.ToLowerASCII(h.Name)
				if low == "connection" || low == "transfer-encoding" || low == "content-length" {
					continue
				}
				w.AddHeader(h.Name, h.Value)
			}
			_ = w.WriteSimple(st, body)
			return
		}
		if isProbe || cbIsOpen {
			break
		}
	}

	if lastErr != nil {
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(502, []byte("Bad Gateway\n"))
		return
	}
	for _, h := range lastHeaders {
		low := coreio.ToLowerASCII(h.Name)
		if low == "connection" || low == "transfer-encoding" || low == "content-length" {
			continue
		}
		w.AddHeader(h.Name, h.Value)
	}
	_ = w.WriteSimple(lastStatus, lastBody)
}

func (g *Gateway) forwardOnce(upstream string, r *http1x.Request) (int, []http1x.Header, []byte, error) {
	timeout := time.Duration(g.cfg.DefaultTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	c, err := net.DialTimeout("tcp", upstream, timeout)
	if err != nil {
		return 0, nil, nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))

	var fwdHdrs []http1x.Header
	hostHdr, _ := r.GetHeader("Host")
	for _, h := range r.Headers {
		low := coreio.ToLowerASCII(h.Name)
		if low == "connection" || low == "transfer-encoding" || low == "content-length" || low == "host" {
			continue
		}
		fwdHdrs = append(fwdHdrs, h)
	}
	fwdHdrs = append(fwdHdrs, http1x.Header{Name: "Connection", Value: "close"})

	bodyLen := int64(-1)
	if len(r.Body) > 0 || r.Method == "POST" || r.Method == "PUT" {
		bodyLen = int64(len(r.Body))
	}
	if err := http1x.WriteRequestHead(c, r.Method, r.Target, hostHdr, fwdHdrs, bodyLen, false); err != nil {
		return 0, nil, nil, err
	}
	if len(r.Body) > 0 {
		for rem := r.Body; len(rem) > 0; {
			n, werr := c.Write(rem)
			if werr != nil {
				return 0, nil, nil, werr
			}
			rem = rem[n:]
		}
	}

	cb := http1x.NewConnBuffer(c)
	head, _, _, _, err := cb.ReadHead(http1x.DefaultMaxHeaderBytes, timeout)
	if err != nil {
		return 0, nil, nil, err
	}
	rh, err := http1x.ParseResponseHead(head)
	if err != nil {
		return 0, nil, nil, err
	}
	var body []byte
	if r.Method != "HEAD" && rh.StatusCode != 204 && rh.StatusCode != 304 {
		if rh.Chunked {
			b, _, berr := http1x.ReadChunkedBody(cb, 64*1024*1024)
			if berr != nil {
				return 0, nil, nil, berr
			}
			body = b
		} else if rh.ContentLength >= 0 {
			b := make([]byte, rh.ContentLength)
			if _, berr := io.ReadFull(cb, b); berr != nil {
				return 0, nil, nil, berr
			}
			body = b
		} else {
			var buf bytes.Buffer
			_, _ = io.Copy(&buf, cb)
			body = buf.Bytes()
		}
	}
	return rh.StatusCode, rh.Headers, body, nil
}

// CLI runs the resil-gateway command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	configPath := ""
	clockMode := "real"

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "resil-gateway: --listen requires value\n")
				return 2
			}
			listenAddr = args[i]
		case "--config":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "resil-gateway: --config requires value\n")
				return 2
			}
			configPath = args[i]
		case "--clock-mode":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "resil-gateway: --clock-mode requires value\n")
				return 2
			}
			clockMode = args[i]
			if clockMode != "real" && clockMode != "virtual" {
				_, _ = io.WriteString(stderr, "resil-gateway: invalid --clock-mode\n")
				return 2
			}
		default:
			_, _ = io.WriteString(stderr, "resil-gateway: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || configPath == "" {
		_, _ = io.WriteString(stderr, "usage: resil-gateway --listen <ADDR> --config <TOML> [--clock-mode real|virtual]\n")
		return 2
	}

	raw, err := os.ReadFile(configPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "resil-gateway: "+err.Error()+"\n")
		return 1
	}
	cfg, err := LoadPolicyConfig(raw)
	if err != nil {
		_, _ = io.WriteString(stderr, "resil-gateway: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "resil-gateway: "+err.Error()+"\n")
		return 1
	}

	gw := NewGateway(cfg, clockMode == "virtual")
	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- gw.Serve(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		gw.Close(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "resil-gateway: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
