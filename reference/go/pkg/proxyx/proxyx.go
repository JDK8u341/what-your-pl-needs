package proxyx

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func init() {
	_ = clispec.FlagSpec{}
	_ = logx.LevelInfo
	_ = httpclientx.ClientOpts{}
}

// HealthConfig configures active backend health probing.
type HealthConfig struct {
	Interval      time.Duration
	Timeout       time.Duration
	FailThreshold int
	PassThreshold int
	Path          string
}

// Backend represents a single upstream backend target.
type Backend struct {
	Addr          string
	Weight        int
	currentWeight int
	healthy       atomic.Bool
	activeConns   atomic.Int64

	probeMu    sync.Mutex
	consecFail int
	consecPass int
}

// IsHealthy reports the current health status of b.
func (b *Backend) IsHealthy() bool { return b.healthy.Load() }

// ActiveConns returns the current in-flight connection count of b.
func (b *Backend) ActiveConns() int64 { return b.activeConns.Load() }

// RouteConfig defines an L7 routing rule and its backend pool.
type RouteConfig struct {
	Host       string
	PathPrefix string
	Strategy   string // "weighted-rr" | "least-conn"
	Backends   []*Backend

	mu      sync.Mutex
	rrIndex int
}

// ProxyConfig holds the parsed TOML proxy configuration.
type ProxyConfig struct {
	Health HealthConfig
	Routes []*RouteConfig
}

func getTomlInt(tbl *tomlx.TableNode, key string, def int64) (int64, error) {
	v, ok := tbl.Entries.Get(key)
	if !ok {
		return def, nil
	}
	if v.Kind != tomlx.KindInt {
		return 0, errors.New("proxyx: expected integer for " + key)
	}
	return v.Int, nil
}

func getTomlStr(tbl *tomlx.TableNode, key string, def string) (string, error) {
	v, ok := tbl.Entries.Get(key)
	if !ok {
		return def, nil
	}
	if v.Kind != tomlx.KindString {
		return "", errors.New("proxyx: expected string for " + key)
	}
	return v.Str, nil
}

// LoadConfig parses and validates a TOML routing configuration using #13 tomlx.
func LoadConfig(data []byte) (*ProxyConfig, error) {
	root, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}

	hcfg := HealthConfig{
		Interval:      100 * time.Millisecond,
		Timeout:       200 * time.Millisecond,
		FailThreshold: 2,
		PassThreshold: 1,
		Path:          "/health",
	}

	if hv, ok := root.Entries.Get("health"); ok {
		if hv.Kind != tomlx.KindTable || hv.Table == nil {
			return nil, errors.New("proxyx: [health] must be a table")
		}
		iv, err := getTomlInt(hv.Table, "interval_ms", 100)
		if err != nil || iv <= 0 {
			return nil, errors.New("proxyx: invalid health.interval_ms")
		}
		tv, err := getTomlInt(hv.Table, "timeout_ms", 200)
		if err != nil || tv <= 0 {
			return nil, errors.New("proxyx: invalid health.timeout_ms")
		}
		ft, err := getTomlInt(hv.Table, "fail_threshold", 2)
		if err != nil || ft <= 0 {
			return nil, errors.New("proxyx: invalid health.fail_threshold")
		}
		pt, err := getTomlInt(hv.Table, "pass_threshold", 1)
		if err != nil || pt <= 0 {
			return nil, errors.New("proxyx: invalid health.pass_threshold")
		}
		hp, err := getTomlStr(hv.Table, "path", "/health")
		if err != nil || hp == "" {
			return nil, errors.New("proxyx: invalid health.path")
		}
		hcfg.Interval = time.Duration(iv) * time.Millisecond
		hcfg.Timeout = time.Duration(tv) * time.Millisecond
		hcfg.FailThreshold = int(ft)
		hcfg.PassThreshold = int(pt)
		hcfg.Path = hp
	}

	rv, ok := root.Entries.Get("routes")
	if !ok || rv.Kind != tomlx.KindArrayOfTables || len(rv.TableArr) == 0 {
		return nil, errors.New("proxyx: configuration must define at least one [[routes]]")
	}

	var routes []*RouteConfig
	for _, rt := range rv.TableArr {
		host, err := getTomlStr(rt, "host", "")
		if err != nil {
			return nil, err
		}
		prefix, err := getTomlStr(rt, "path_prefix", "/")
		if err != nil {
			return nil, err
		}
		strategy, err := getTomlStr(rt, "strategy", "weighted-rr")
		if err != nil {
			return nil, err
		}
		if strategy != "weighted-rr" && strategy != "least-conn" {
			return nil, errors.New("proxyx: unknown strategy: " + strategy)
		}
		bv, bok := rt.Entries.Get("backends")
		if !bok || bv.Kind != tomlx.KindArrayOfTables || len(bv.TableArr) == 0 {
			return nil, errors.New("proxyx: route must define at least one [[routes.backends]]")
		}
		var backends []*Backend
		for _, bt := range bv.TableArr {
			addr, err := getTomlStr(bt, "addr", "")
			if err != nil || addr == "" {
				return nil, errors.New("proxyx: backend missing valid addr")
			}
			w, err := getTomlInt(bt, "weight", 1)
			if err != nil || w <= 0 {
				return nil, errors.New("proxyx: backend weight must be >= 1")
			}
			b := &Backend{
				Addr:   addr,
				Weight: int(w),
			}
			b.healthy.Store(true)
			backends = append(backends, b)
		}
		routes = append(routes, &RouteConfig{
			Host:       coreio.ToLowerASCII(host),
			PathPrefix: prefix,
			Strategy:   strategy,
			Backends:   backends,
		})
	}

	return &ProxyConfig{Health: hcfg, Routes: routes}, nil
}

// ProxyServer is an L7 HTTP/1.1 reverse proxy with load balancing, health probing, and bounded streaming.
type ProxyServer struct {
	cfg     *ProxyConfig
	httpSrv *http1x.Server

	stopCh    chan struct{}
	probeDone chan struct{}
	closeOnce sync.Once
}

// NewProxy constructs a ProxyServer from cfg.
func NewProxy(cfg *ProxyConfig) *ProxyServer {
	p := &ProxyServer{
		cfg:       cfg,
		stopCh:    make(chan struct{}),
		probeDone: make(chan struct{}),
	}
	p.httpSrv = http1x.NewServer(p, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
		StreamBody:     true,
	})
	return p
}

// Start starts active health probing and serves HTTP requests on ln.
func (p *ProxyServer) Start(ln net.Listener) error {
	go p.runHealthProbes()
	return p.httpSrv.Serve(ln)
}

// Close stops health probing and gracefully shuts down the proxy server.
func (p *ProxyServer) Close(grace time.Duration) {
	p.closeOnce.Do(func() {
		close(p.stopCh)
		p.httpSrv.Shutdown(grace)
		<-p.probeDone
	})
}

func (p *ProxyServer) runHealthProbes() {
	defer close(p.probeDone)
	ticker := time.NewTicker(p.cfg.Health.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.probeAllOnce()
		}
	}
}

func (p *ProxyServer) probeAllOnce() {
	var wg sync.WaitGroup
	for _, r := range p.cfg.Routes {
		for _, b := range r.Backends {
			wg.Add(1)
			go func(bk *Backend) {
				defer wg.Done()
				ok := p.probeBackend(bk.Addr)
				bk.probeMu.Lock()
				if ok {
					bk.consecFail = 0
					bk.consecPass++
					if bk.consecPass >= p.cfg.Health.PassThreshold {
						bk.healthy.Store(true)
					}
				} else {
					bk.consecPass = 0
					bk.consecFail++
					if bk.consecFail >= p.cfg.Health.FailThreshold {
						bk.healthy.Store(false)
					}
				}
				bk.probeMu.Unlock()
			}(b)
		}
	}
	wg.Wait()
}

func (p *ProxyServer) probeBackend(addr string) bool {
	to := p.cfg.Health.Timeout
	c, err := net.DialTimeout("tcp", addr, to)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(to))
	if err := http1x.WriteRequestHead(c, "GET", p.cfg.Health.Path, addr, []http1x.Header{
		{Name: "Connection", Value: "close"},
	}, -1, false); err != nil {
		return false
	}
	cb := http1x.NewConnBuffer(c)
	head, _, _, _, err := cb.ReadHead(16384, to)
	if err != nil {
		return false
	}
	rh, err := http1x.ParseResponseHead(head)
	if err != nil {
		return false
	}
	return rh.StatusCode >= 200 && rh.StatusCode < 300
}

func stripPort(host string) string {
	h := coreio.ToLowerASCII(host)
	if strings.HasPrefix(h, "[") {
		if end := coreio.IndexByteString(h, ']'); end >= 0 {
			return h[1:end]
		}
	}
	if idx := coreio.IndexByteString(h, ':'); idx >= 0 {
		return h[:idx]
	}
	return h
}

func (p *ProxyServer) matchRoute(hostHdr, path string) *RouteConfig {
	reqHostLower := coreio.ToLowerASCII(hostHdr)
	reqHostNoPort := stripPort(hostHdr)

	var bestRoute *RouteConfig
	bestExactHost := false
	bestPrefixLen := -1

	for _, r := range p.cfg.Routes {
		hostMatch := false
		isExact := false
		if r.Host == "" {
			hostMatch = true
		} else if r.Host == reqHostLower || r.Host == reqHostNoPort {
			hostMatch = true
			isExact = true
		}
		if !hostMatch {
			continue
		}
		if r.PathPrefix != "" && !strings.HasPrefix(path, r.PathPrefix) {
			continue
		}
		plen := len(r.PathPrefix)
		if bestRoute == nil ||
			(isExact && !bestExactHost) ||
			(isExact == bestExactHost && plen > bestPrefixLen) {
			bestRoute = r
			bestExactHost = isExact
			bestPrefixLen = plen
		}
	}
	return bestRoute
}

// SelectBackend chooses a healthy backend from r according to r.Strategy, optionally excluding exclude.
func SelectBackend(r *RouteConfig, exclude *Backend) *Backend {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.Strategy == "least-conn" {
		n := len(r.Backends)
		var best *Backend
		var bestConns int64
		start := r.rrIndex % n
		for off := 0; off < n; off++ {
			b := r.Backends[(start+off)%n]
			if b == exclude || !b.healthy.Load() {
				continue
			}
			ac := b.activeConns.Load()
			if best == nil || ac < bestConns {
				best = b
				bestConns = ac
			}
		}
		if best != nil {
			r.rrIndex = (r.rrIndex + 1) % n
		}
		return best
	}

	// Smooth Weighted Round-Robin (Nginx algorithm)
	totalW := 0
	var best *Backend
	for _, b := range r.Backends {
		if b == exclude || !b.healthy.Load() {
			continue
		}
		b.currentWeight += b.Weight
		totalW += b.Weight
		if best == nil || b.currentWeight > best.currentWeight {
			best = b
		}
	}
	if best != nil {
		best.currentWeight -= totalW
	}
	return best
}

func splitCSVTokensLower(s string) []string {
	var out []string
	pos := 0
	for pos <= len(s) {
		rel := coreio.IndexByteString(s[pos:], ',')
		var part string
		done := false
		if rel < 0 {
			part = s[pos:]
			done = true
		} else {
			part = s[pos : pos+rel]
			pos += rel + 1
		}
		part = coreio.ToLowerASCII(coreio.TrimASCIISpace(part))
		if part != "" {
			out = append(out, part)
		}
		if done {
			break
		}
	}
	return out
}

func isStdHopByHop(low string) bool {
	switch low {
	case "connection", "keep-alive", "proxy-connection", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

func filterHopByHop(hdrs []http1x.Header) []http1x.Header {
	var connListed []string
	for _, h := range hdrs {
		if coreio.ToLowerASCII(h.Name) == "connection" {
			connListed = append(connListed, splitCSVTokensLower(h.Value)...)
		}
	}
	out := make([]http1x.Header, 0, len(hdrs))
	for _, h := range hdrs {
		low := coreio.ToLowerASCII(h.Name)
		if isStdHopByHop(low) {
			continue
		}
		listed := false
		for _, cl := range connListed {
			if cl == low {
				listed = true
				break
			}
		}
		if listed {
			continue
		}
		out = append(out, h)
	}
	return out
}

func isIdempotent(m string) bool {
	switch coreio.ToLowerASCII(m) {
	case "get", "head", "options":
		return true
	}
	return false
}

// ServeHTTP handles incoming proxy requests with bounded 32 KiB streaming and immediate abort on RST.
func (p *ProxyServer) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	hostHdr, _ := r.GetHeader("Host")
	route := p.matchRoute(hostHdr, r.Path)
	if route == nil {
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(404, []byte("No matching route\n"))
		return
	}

	reqHdrs := filterHopByHop(r.Headers)
	clientIP := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		clientIP = host
	}
	// Update X-Forwarded-For and Via
	xffUpdated := false
	viaUpdated := false
	for i := range reqHdrs {
		low := coreio.ToLowerASCII(reqHdrs[i].Name)
		if low == "x-forwarded-for" {
			if clientIP != "" {
				reqHdrs[i].Value += ", " + clientIP
			}
			xffUpdated = true
		} else if low == "via" {
			reqHdrs[i].Value += ", 1.1 wypn-proxy"
			viaUpdated = true
		}
	}
	if !xffUpdated && clientIP != "" {
		reqHdrs = append(reqHdrs, http1x.Header{Name: "X-Forwarded-For", Value: clientIP})
	}
	if !viaUpdated {
		reqHdrs = append(reqHdrs, http1x.Header{Name: "Via", Value: "1.1 wypn-proxy"})
	}
	reqHdrs = append(reqHdrs, http1x.Header{Name: "Connection", Value: "close"})

	var tried *Backend
	maxAttempts := 1
	if isIdempotent(r.Method) && !r.Chunked && r.ContentLength <= 0 {
		maxAttempts = 2
	}

	var upConn net.Conn
	var upCB *http1x.ConnBuffer
	var upHead *http1x.ResponseHead
	var chosen *Backend

	for attempt := 0; attempt < maxAttempts; attempt++ {
		bk := SelectBackend(route, tried)
		if bk == nil {
			if attempt == 0 {
				w.SetHeader("Content-Type", "text/plain")
				_ = w.WriteSimple(503, []byte("Service Unavailable\n"))
				return
			}
			break
		}
		bk.activeConns.Add(1)
		c, err := net.DialTimeout("tcp", bk.Addr, 3*time.Second)
		if err != nil {
			bk.activeConns.Add(-1)
			bk.healthy.Store(false)
			tried = bk
			continue
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}

		// Write request head + stream request body
		werr := http1x.WriteRequestHead(c, r.Method, r.Target, hostHdr, reqHdrs, r.ContentLength, r.Chunked)
		if werr == nil && (r.Chunked || r.ContentLength > 0) && r.BodyReader != nil {
			buf := make([]byte, 32*1024)
			for {
				rn, rerr := r.BodyReader.Read(buf)
				if rn > 0 {
					if r.Chunked {
						werr = http1x.WriteChunk(c, buf[:rn])
					} else {
						for rem := buf[:rn]; len(rem) > 0; {
							wn, we := c.Write(rem)
							if wn > 0 {
								rem = rem[wn:]
							}
							if we != nil {
								werr = we
								break
							}
						}
					}
					if werr != nil {
						break
					}
				}
				if rerr == io.EOF {
					if r.Chunked {
						werr = http1x.WriteChunkedEnd(c, nil)
					}
					break
				}
				if rerr != nil {
					werr = rerr
					break
				}
			}
		}
		if werr != nil {
			_ = c.Close()
			bk.activeConns.Add(-1)
			tried = bk
			continue
		}

		cb := http1x.NewConnBuffer(c)
		head, _, _, _, herr := cb.ReadHead(http1x.DefaultMaxHeaderBytes, 15*time.Second)
		if herr != nil {
			_ = c.Close()
			bk.activeConns.Add(-1)
			tried = bk
			continue
		}
		rh, perr := http1x.ParseResponseHead(head)
		if perr != nil {
			_ = c.Close()
			bk.activeConns.Add(-1)
			tried = bk
			continue
		}

		upConn = c
		upCB = cb
		upHead = rh
		chosen = bk
		break
	}

	if upConn == nil {
		w.SetHeader("Content-Type", "text/plain")
		_ = w.WriteSimple(502, []byte("Bad Gateway\n"))
		return
	}
	defer func() {
		_ = upConn.Close()
		chosen.activeConns.Add(-1)
	}()

	respHdrs := filterHopByHop(upHead.Headers)
	for _, h := range respHdrs {
		w.AddHeader(h.Name, h.Value)
	}

	streamLen := upHead.ContentLength
	if upHead.Chunked {
		streamLen = -1
	} else if upHead.ContentLength < 0 && r.Method != "HEAD" && upHead.StatusCode != 204 && upHead.StatusCode != 304 {
		// Upstream EOF-delimited body -> proxy uses chunked or closes downstream
		streamLen = -1
	}
	if err := w.WriteStreamHead(upHead.StatusCode, streamLen); err != nil {
		return
	}

	if r.Method == "HEAD" || upHead.StatusCode == 204 || upHead.StatusCode == 304 {
		return
	}

	var upBody io.Reader
	if upHead.Chunked {
		upBody = http1x.NewChunkedReader(upCB)
	} else if upHead.ContentLength >= 0 {
		upBody = io.LimitReader(upCB, upHead.ContentLength)
	} else {
		upBody = upCB
	}

	// Fixed 32 KiB bounded backpressure splice (DP-06 + DP-07)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := upBody.Read(buf)
		if n > 0 {
			if werr := w.WriteStreamChunk(buf[:n]); werr != nil {
				// Downstream RST / error: close upstream immediately via defer and stop reading!
				return
			}
		}
		if rerr == io.EOF {
			_ = w.FinishStream()
			return
		}
		if rerr != nil {
			return
		}
	}
}

// CLI runs the l7-proxy command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	configPath := ""

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "l7-proxy: --listen requires a value\n")
				return 2
			}
			i++
			listenAddr = args[i]
		case "--config":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "l7-proxy: --config requires a value\n")
				return 2
			}
			i++
			configPath = args[i]
		default:
			_, _ = io.WriteString(stderr, "l7-proxy: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || configPath == "" {
		_, _ = io.WriteString(stderr, "usage: l7-proxy --listen <HOST:PORT> --config <PROXY_TOML>\n")
		return 2
	}

	cfgBytes, err := os.ReadFile(configPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "l7-proxy: read config: "+err.Error()+"\n")
		return 1
	}
	cfg, err := LoadConfig(cfgBytes)
	if err != nil {
		_, _ = io.WriteString(stderr, "l7-proxy: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "l7-proxy: listen failed: "+err.Error()+"\n")
		return 1
	}

	p := NewProxy(cfg)
	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- p.Start(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		p.Close(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "l7-proxy: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
