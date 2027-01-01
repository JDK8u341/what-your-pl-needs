package proxyx

import (
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
)

func TestProxyWeightedRRHopByHopAndHealth(t *testing.T) {
	var h1, h2 atomic.Int32
	var failB2 atomic.Bool

	startBackend := func(name string, cnt *atomic.Int32) (string, func()) {
		srv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
			if r.Path == "/health" {
				if name == "b2" && failB2.Load() {
					_ = w.WriteSimple(503, []byte("down"))
					return
				}
				_ = w.WriteSimple(200, []byte("ok"))
				return
			}
			cnt.Add(1)
			xff, _ := r.GetHeader("X-Forwarded-For")
			via, _ := r.GetHeader("Via")
			secret, hasSecret := r.GetHeader("X-Secret-Hop")
			_ = secret
			body := fmt.Sprintf("%s|xff=%s|via=%s|secret=%v", name, xff, via, hasSecret)
			_ = w.WriteSimple(200, []byte(body))
		}), http1x.ServerConfig{ReadTimeout: 2 * time.Second})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = srv.Serve(ln) }()
		return ln.Addr().String(), func() { srv.Shutdown(time.Second) }
	}

	a1, stop1 := startBackend("b1", &h1)
	defer stop1()
	a2, stop2 := startBackend("b2", &h2)
	defer stop2()

	tomlCfg := fmt.Sprintf(`
[health]
interval_ms = 50
timeout_ms = 100
fail_threshold = 2
pass_threshold = 1
path = "/health"

[[routes]]
host = ""
path_prefix = "/api"
strategy = "weighted-rr"
[[routes.backends]]
addr = "%s"
weight = 2
[[routes.backends]]
addr = "%s"
weight = 1
`, a1, a2)

	cfg, err := LoadConfig([]byte(tomlCfg))
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(cfg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.Start(ln) }()
	defer p.Close(time.Second)

	cl := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 2 * time.Second})
	defer cl.CloseIdleConnections()

	for i := 0; i < 6; i++ {
		resp, err := cl.Do(&httpclientx.Request{
			Method: "GET",
			URL:    "http://" + ln.Addr().String() + "/api/ping",
			Headers: []http1x.Header{
				{Name: "Connection", Value: "X-Secret-Hop"},
				{Name: "X-Secret-Hop", Value: "leak"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		s := string(b)
		if !strings.Contains(s, "xff=127.0.0.1") || !strings.Contains(s, "via=1.1 wypn-proxy") || !strings.Contains(s, "secret=false") {
			t.Fatalf("hop-by-hop/xff/via check failed: %q", s)
		}
	}
	if h1.Load() != 4 || h2.Load() != 2 {
		t.Fatalf("weighted-rr got %d/%d, want 4/2", h1.Load(), h2.Load())
	}

	// Eject b2 via health probe failure
	failB2.Store(true)
	time.Sleep(200 * time.Millisecond)
	before2 := h2.Load()
	for i := 0; i < 3; i++ {
		resp, err := cl.Do(&httpclientx.Request{
			Method: "GET",
			URL:    "http://" + ln.Addr().String() + "/api/ping",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if h2.Load() != before2 {
		t.Fatalf("ejected backend b2 still received traffic")
	}
}
