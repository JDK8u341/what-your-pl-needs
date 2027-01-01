package resilx

import (
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenBucketAndCircuitBreakerHalfOpenSingleProbe(t *testing.T) {
	var upstreamHits atomic.Int64
	var failMode atomic.Bool
	failMode.Store(true)
	probeGate := make(chan struct{})

	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	upSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if r.URL.Path == "/api/probe" {
			<-probeGate
		}
		if failMode.Load() {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = upSrv.Serve(upLn) }()
	defer upSrv.Close()

	cfg := &PolicyConfig{
		DefaultTimeoutMs: 2000,
		PRNGSeed:         42,
		Routes: []RoutePolicy{
			{
				Prefix:             "/api/",
				Upstream:           upLn.Addr().String(),
				RateCapacity:       100,
				RateRefillPerSec:   100,
				BulkheadMax:        60,
				CBFailureThreshold: 3,
				CBOpenTimeoutMs:    5000,
				MaxRetries:         0,
			},
		},
	}

	gw := NewGateway(cfg, true)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gw.Serve(ln) }()
	defer gw.Close(time.Second)

	base := "http://" + ln.Addr().String()
	// Trip circuit breaker with 3 failures
	for i := 0; i < 3; i++ {
		resp, err := http.Get(base + "/api/x")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 503 {
			t.Fatalf("expected 503, got %d", resp.StatusCode)
		}
	}

	// Open state rejects with 0 upstream hits
	before := upstreamHits.Load()
	resp, err := http.Get(base + "/api/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || upstreamHits.Load() != before {
		t.Fatalf("expected open CB reject without hitting upstream")
	}

	// Advance virtual clock past 5000ms and fire 20 concurrent requests -> exactly 1 probe hits upstream
	_, _ = gw.vclock.Advance(5000)
	failMode.Store(false)
	upstreamHits.Store(0)

	var wg sync.WaitGroup
	var okCount, rejectCount atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := http.Get(base + "/api/probe")
			if err != nil {
				return
			}
			r.Body.Close()
			if r.StatusCode == 200 {
				okCount.Add(1)
			} else if r.StatusCode == 503 {
				rejectCount.Add(1)
			}
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for (rejectCount.Load() < 19 || upstreamHits.Load() < 1) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(probeGate)
	wg.Wait()

	if upstreamHits.Load() != 1 || okCount.Load() != 1 || rejectCount.Load() != 19 {
		t.Fatalf("half-open single-probe violation: hits=%d ok=%d rej=%d", upstreamHits.Load(), okCount.Load(), rejectCount.Load())
	}
	_ = strings.TrimSpace("")
}
