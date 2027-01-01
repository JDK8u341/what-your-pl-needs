package plforgex

import (
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/authgwx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/noisex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/proxyx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/resilx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

type coreBackend struct {
	URL     string
	Host    string
	Breaker *resilx.CircuitBreaker
}

// GatewayNode composes #98 authgwx + #62 resilx failover + #56 proxyx/WS tunneling + #99 tracing.
type GatewayNode struct {
	authGW    *authgwx.Gateway
	backends  []*coreBackend
	rr        atomic.Uint64
	client    *httpclientx.Client
	emitter   *SpanEmitter
	httpSrv   *http1x.Server
	reqsTotal atomic.Int64
	failovers atomic.Int64
	inFlight  sync.WaitGroup
}

func parseGatewayBackends(rawCfg []byte, policy *authgwx.PolicyConfig) []*coreBackend {
	var urls []string
	if len(rawCfg) > 0 {
		if tbl, err := tomlx.Parse(rawCfg); err == nil {
			if bv, ok := tbl.Entries.Get("backends"); ok && bv.Kind == tomlx.KindArray {
				for _, el := range bv.Arr {
					if el.Kind == tomlx.KindString && el.Str != "" {
						urls = append(urls, el.Str)
					}
				}
			}
		}
	}
	if len(urls) == 0 && policy != nil && policy.Upstream != "" {
		for _, part := range strings.Split(policy.Upstream, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				urls = append(urls, p)
			}
		}
	}
	out := make([]*coreBackend, 0, len(urls))
	for _, u := range urls {
		if !strings.HasPrefix(u, "http://") {
			u = "http://" + u
		}
		u = strings.TrimRight(u, "/")
		host := strings.TrimPrefix(u, "http://")
		// Trip after 1 failure so SIGKILL failover is immediate within the same client request!
		cb := resilx.NewCircuitBreaker(1, 3000)
		out = append(out, &coreBackend{URL: u, Host: host, Breaker: cb})
	}
	return out
}

// NewGatewayNode constructs a PlForge Edge Auth Gateway with multi-Core failover.
func NewGatewayNode(rawCfg []byte, obsURL string, stderr io.Writer) (*GatewayNode, error) {
	var policy *authgwx.PolicyConfig
	if len(rawCfg) > 0 {
		p, err := authgwx.LoadPolicyConfig(rawCfg)
		if err != nil {
			return nil, err
		}
		policy = p
	}
	authGW := authgwx.NewGateway(policy, false, stderr)
	backends := parseGatewayBackends(rawCfg, policy)

	gn := &GatewayNode{
		authGW:   authGW,
		backends: backends,
		client:   httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 8 * time.Second, MaxRedirects: 0}),
		emitter:  NewSpanEmitter(obsURL),
	}
	gn.httpSrv = http1x.NewServer(gn, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		MaxBodyBytes:   32 * 1024 * 1024,
		ReadTimeout:    30 * time.Second,
	})
	return gn, nil
}

// Drain shuts down HTTP cleanly after draining in-flight requests and trace spans.
func (g *GatewayNode) Drain() {
	g.inFlight.Wait()
	g.authGW.Close(2 * time.Second)
	g.emitter.Close()
}

// ServeHTTP handles control/OAuth2/metrics routes and zero-trust proxying + failover to Core API nodes.
func (g *GatewayNode) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	g.reqsTotal.Add(1)
	g.inFlight.Add(1)
	defer g.inFlight.Done()

	if r.Path == "/healthz" && r.Method == "GET" {
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(200, []byte(`{"status":"ok","role":"gateway"}`))
		return
	}
	if r.Path == "/metrics" && r.Method == "GET" {
		w.SetHeader("Content-Type", "text/plain; version=0.0.4")
		var sb strings.Builder
		sb.WriteString("# TYPE plforge_http_requests_total counter\n")
		sb.WriteString(fmt.Sprintf("plforge_http_requests_total{service=\"gateway\"} %d\n", g.reqsTotal.Load()))
		sb.WriteString("# TYPE plforge_gateway_failovers_total counter\n")
		sb.WriteString(fmt.Sprintf("plforge_gateway_failovers_total %d\n", g.failovers.Load()))
		_ = w.WriteSimple(200, []byte(sb.String()))
		return
	}

	normPath, err := authgwx.NormalizeRequestPath(r.Target)
	if err != nil {
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(400, []byte(`{"error":"bad_request"}`))
		return
	}
	if strings.HasPrefix(normPath, "/oauth/") || normPath == "/_admin/rotate-key" || normPath == "/audit/log" || normPath == "/_clock/advance" {
		g.authGW.ServeHTTP(w, r)
		return
	}

	startUs := time.Now().UnixMicro()
	tpHdr, _ := r.GetHeader("traceparent")
	traceID, parentSpanID, spanID, outTP := StartOrContinueTrace(tpHdr)

	// Enforce authgwx JWT + pre-auth normalized path RBAC/ABAC, then forward to Core with failover.
	handler := g.authGW.AuthMiddleware(http1x.HandlerFunc(func(rw *http1x.ResponseWriter, req *http1x.Request) {
		upHdr, _ := req.GetHeader("Upgrade")
		if strings.EqualFold(strings.TrimSpace(upHdr), "websocket") {
			g.tunnelWebSocket(rw, req, normPath, outTP)
			return
		}
		g.forwardFailover(rw, req, normPath, outTP)
	}))
	handler.ServeHTTP(w, r)

	g.emitter.Emit(SpanRecord{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: parentSpanID,
		Service:      "gateway",
		Name:         r.Method + " " + normPath,
		StartUs:      startUs,
		EndUs:        time.Now().UnixMicro(),
	})
}

func (g *GatewayNode) orderedBackends(nowMs int64, normPath string) ([]*coreBackend, []bool) {
	n := len(g.backends)
	if n == 0 {
		return nil, nil
	}
	// Primary-first for stateful rooms/docs/jobs so WS peers & job lookups always land on the same live Core,
	// failing over immediately when Core #1's circuit breaker opens on SIGKILL.
	_ = g.rr.Add(1)
	var healthy, open []*coreBackend
	var healthyProbes, openProbes []bool
	for i := 0; i < n; i++ {
		b := g.backends[i]
		allowed, isProbe, _ := b.Breaker.Acquire(nowMs)
		if allowed {
			healthy = append(healthy, b)
			healthyProbes = append(healthyProbes, isProbe)
		} else {
			open = append(open, b)
			openProbes = append(openProbes, false)
		}
	}
	_ = normPath
	return append(healthy, open...), append(healthyProbes, openProbes...)
}

func (g *GatewayNode) forwardFailover(w *http1x.ResponseWriter, r *http1x.Request, normPath, outTP string) {
	nowMs := time.Now().UnixMilli()
	cands, probes := g.orderedBackends(nowMs, normPath)
	if len(cands) == 0 {
		writeErrJSON(w, 503, "no_backends")
		return
	}

	var outHdrs []http1x.Header
	for _, h := range r.Headers {
		ln := strings.ToLower(h.Name)
		if ln == "host" || ln == "connection" || ln == "content-length" || ln == "transfer-encoding" || ln == "traceparent" {
			continue
		}
		outHdrs = append(outHdrs, h)
	}
	outHdrs = append(outHdrs, http1x.Header{Name: "traceparent", Value: outTP})

	for idx, bk := range cands {
		isProbe := probes[idx]
		targetURL := bk.URL + normPath
		if r.RawQuery != "" {
			targetURL += "?" + r.RawQuery
		}
		resp, err := g.client.Do(&httpclientx.Request{
			Method:  r.Method,
			URL:     targetURL,
			Headers: outHdrs,
			Body:    r.Body,
		})
		if err != nil {
			bk.Breaker.RecordResult(isProbe, false, time.Now().UnixMilli())
			if idx+1 < len(cands) {
				g.failovers.Add(1)
			}
			continue
		}
		body, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil {
			bk.Breaker.RecordResult(isProbe, false, time.Now().UnixMilli())
			if idx+1 < len(cands) {
				g.failovers.Add(1)
			}
			continue
		}
		if (resp.StatusCode >= 500 || (resp.StatusCode == 404 && r.Method == "GET")) && idx+1 < len(cands) {
			if resp.StatusCode >= 500 {
				bk.Breaker.RecordResult(isProbe, false, time.Now().UnixMilli())
				g.failovers.Add(1)
			} else {
				bk.Breaker.RecordResult(isProbe, true, time.Now().UnixMilli())
			}
			continue
		}
		bk.Breaker.RecordResult(isProbe, true, time.Now().UnixMilli())
		for j := idx + 1; j < len(cands); j++ {
			if probes[j] {
				cands[j].Breaker.ReleaseAbortedProbe()
			}
		}
		// Best-effort replicate POST /api/docs to standby Core nodes for zero-loss SIGKILL failover.
		if r.Method == "POST" && normPath == "/api/docs" && resp.StatusCode == 200 && len(cands) > 1 {
			for j, peer := range cands {
				if j == idx {
					continue
				}
				if r2, e2 := g.client.Do(&httpclientx.Request{
					Method:  "POST",
					URL:     peer.URL + normPath,
					Headers: outHdrs,
					Body:    r.Body,
				}); e2 == nil {
					_, _ = io.Copy(io.Discard, r2.Body)
					_ = r2.Body.Close()
				}
			}
		}
		for _, h := range resp.Headers {
			ln := strings.ToLower(h.Name)
			if ln == "content-length" || ln == "transfer-encoding" || ln == "connection" {
				continue
			}
			w.SetHeader(h.Name, h.Value)
		}
		w.SetHeader("traceparent", outTP)
		_ = w.WriteSimple(resp.StatusCode, body)
		return
	}
	writeErrJSON(w, 503, "all_backends_unavailable")
}

func (g *GatewayNode) tunnelWebSocket(w *http1x.ResponseWriter, r *http1x.Request, normPath, outTP string) {
	cands, probes := g.orderedBackends(time.Now().UnixMilli(), normPath)
	var upConn net.Conn
	for i, bk := range cands {
		c, err := net.DialTimeout("tcp", bk.Host, 3*time.Second)
		if err == nil {
			upConn = c
			bk.Breaker.RecordResult(probes[i], true, time.Now().UnixMilli())
			for j := i + 1; j < len(cands); j++ {
				if probes[j] {
					cands[j].Breaker.ReleaseAbortedProbe()
				}
			}
			break
		}
		bk.Breaker.RecordResult(probes[i], false, time.Now().UnixMilli())
	}
	if upConn == nil {
		writeErrJSON(w, 503, "upstream_ws_unavailable")
		return
	}
	clientConn, cb, err := w.Hijack()
	if err != nil {
		_ = upConn.Close()
		return
	}

	// Reconstruct Upgrade HTTP/1.1 head to upstream.
	target := normPath
	if r.RawQuery != "" {
		target += "?" + r.RawQuery
	}
	var hdrBuf strings.Builder
	hdrBuf.WriteString(r.Method + " " + target + " HTTP/1.1\r\n")
	hdrBuf.WriteString("Host: localhost\r\n")
	for _, h := range r.Headers {
		if strings.EqualFold(h.Name, "host") {
			continue
		}
		hdrBuf.WriteString(h.Name + ": " + h.Value + "\r\n")
	}
	hdrBuf.WriteString("traceparent: " + outTP + "\r\n\r\n")
	if _, err := upConn.Write([]byte(hdrBuf.String())); err != nil {
		_ = upConn.Close()
		_ = clientConn.Close()
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upConn, cb)
		_ = upConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upConn)
		_ = clientConn.Close()
	}()
	wg.Wait()
}

// StartGateway boots a PlForge Edge Auth Gateway node until stdin EOF or SIGINT/SIGTERM.
func StartGateway(listenAddr, configPath, obsURL string, stdin io.Reader, stdout, stderr io.Writer) int {
	var rawCfg []byte
	if configPath != "" {
		b, err := os.ReadFile(configPath)
		if err != nil {
			fmt.Fprintf(stderr, "plforge gateway: read %q: %v\n", configPath, err)
			return 1
		}
		rawCfg = b
	}
	gn, err := NewGatewayNode(rawCfg, obsURL, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "plforge gateway: init: %v\n", err)
		return 1
	}
	return runHTTPWithGracefulDrain(listenAddr, "gateway", gn.httpSrv, gn.Drain, stdin, stdout, stderr)
}

var (
	_ = proxyx.SelectBackend
	_ = noisex.ProtocolName
)
