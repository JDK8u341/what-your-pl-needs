package obsx

import (
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

func TestOpenMetricsRateResetAndQuantile(t *testing.T) {
	ms := NewMetricsStore(256)
	// Counter resets from 9500 -> 120 across 40s window:
	// [0s: 9000] -> [10s: 9500] (+500) -> [20s: 120] (reset +120) -> [40s: 520] (+400) => total 1020 / 40s = 25.5 req/s
	payload := `
# TYPE http_requests_total counter
http_requests_total{method="GET",path="/api\"v1\"\n"} 9000 1700000000000
http_requests_total{method="GET",path="/api\"v1\"\n"} 9500 1700000010000
http_requests_total{method="GET",path="/api\"v1\"\n"} 120 1700000020000
http_requests_total{method="GET",path="/api\"v1\"\n"} 520 1700000040000
# TYPE req_dur_bucket histogram
req_dur_bucket{le="0.1"} 10 1700000000000
req_dur_bucket{le="0.5"} 50 1700000000000
req_dur_bucket{le="1.0"} 90 1700000000000
req_dur_bucket{le="+Inf"} 100 1700000000000
req_dur_bucket{le="0.1"} 30 1700000020000
req_dur_bucket{le="0.5"} 150 1700000020000
req_dur_bucket{le="1.0"} 230 1700000020000
req_dur_bucket{le="+Inf"} 250 1700000020000
`
	if _, err := ms.IngestOpenMetrics(payload, 1700000040000); err != nil {
		t.Fatalf("IngestOpenMetrics: %v", err)
	}
	rateVal, err := ms.QueryExpr(`rate(http_requests_total{method="GET",path="/api\"v1\"\n"}[60s])`, 1700000040000)
	if err != nil {
		t.Fatalf("QueryRate: %v", err)
	}
	if math.Abs(rateVal-25.5) > 1e-4 {
		t.Fatalf("counter-reset rate got %.6f, want 25.5", rateVal)
	}
	// Histogram deltas over 20s: [20, 100, 140, 150] -> rates [1, 5, 7, 7.5]; rank=0.95*7.5=7.125 -> in (1.0, +Inf) => Prometheus spec returns 1.0!
	// Wait test 0.90 quantile inside (0.5, 1.0]: rank = 0.90 * 7.5 = 6.75 -> 0.5 + 0.5*(6.75-5)/(7-5) = 0.9375!
	q90, err := ms.QueryExpr(`histogram_quantile(0.90, rate(req_dur_bucket[60s]))`, 1700000040000)
	if err != nil {
		t.Fatalf("QueryQuantile: %v", err)
	}
	if math.Abs(q90-0.9375) > 1e-4 {
		t.Fatalf("histogram_quantile(0.90) got %.6f, want 0.9375", q90)
	}
}

func TestW3CTrace1000ShuffledSpansAndOrphan(t *testing.T) {
	ts := NewTraceStore()
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	var spans []*Span
	services := []string{"edge", "auth", "api", "sql", "cache", "wasm"}

	// Root span [0, 1_000_000], missing intermediate span "0000000000000002"
	spans = append(spans, &Span{
		TraceID: traceID, SpanID: "0000000000000001", Service: "edge", Name: "root", StartUs: 0, EndUs: 1_000_000,
	})
	// Critical child covering [100_000, 950_000]
	spans = append(spans, &Span{
		TraceID: traceID, SpanID: "0000000000000003", ParentSpanID: "0000000000000001",
		Service: "api", Name: "crit-child", StartUs: 100_000, EndUs: 950_000,
	})
	// Orphan child whose parent "0000000000000002" is missing
	spans = append(spans, &Span{
		TraceID: traceID, SpanID: "0000000000000004", ParentSpanID: "0000000000000002",
		Service: "sql", Name: "orphan-child", StartUs: 200_000, EndUs: 500_000,
	})
	for i := 5; i <= 1001; i++ {
		pid := "0000000000000003"
		if i > 20 {
			pid = fmt.Sprintf("%016x", 5+(i%15))
		}
		spans = append(spans, &Span{
			TraceID: traceID, SpanID: fmt.Sprintf("%016x", i), ParentSpanID: pid,
			Service: services[i%len(services)], Name: "work",
			StartUs: int64(110_000 + (i%50)*1000), EndUs: int64(110_000 + (i%50)*1000 + 500),
		})
	}
	// Deterministic shuffle via SplitMix64
	rng := logx.NewSplitMix64(42)
	for i := len(spans) - 1; i > 0; i-- {
		j := int(rng.NextUint64() % uint64(i+1))
		spans[i], spans[j] = spans[j], spans[i]
	}

	ts.IngestSpans(spans)
	tv, ok := ts.GetTraceTree(traceID)
	if !ok {
		t.Fatal("trace not found")
	}
	if tv.SpanCount != 1000 {
		t.Fatalf("span count got %d, want 1000", tv.SpanCount)
	}
	if len(tv.Orphans) != 1 || tv.Orphans[0].SpanID != "0000000000000004" || !tv.Orphans[0].Orphan {
		t.Fatalf("expected 1 orphan span 0000000000000004, got %d", len(tv.Orphans))
	}
	if tv.CriticalPathUs != 1_000_000 {
		t.Fatalf("critical_path_us got %d, want 1000000", tv.CriticalPathUs)
	}
	if len(tv.CriticalPathSpanIDs) < 2 || tv.CriticalPathSpanIDs[0] != "0000000000000001" || tv.CriticalPathSpanIDs[1] != "0000000000000003" {
		t.Fatalf("unexpected critical path span ids: %v", tv.CriticalPathSpanIDs)
	}
}

func TestVirtualClockAlertLifecycleAndCardinalityGuard(t *testing.T) {
	var whMu sync.Mutex
	var whEvents []string
	whLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer whLn.Close()
	whSrv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		v, _ := jsonx.Parse(r.Body, 16)
		st, _ := v.ObjGet("state")
		whMu.Lock()
		whEvents = append(whEvents, st.Str)
		whMu.Unlock()
		_ = w.WriteSimple(200, []byte(`{"ok":true}`))
	}), http1x.ServerConfig{MaxHeaderBytes: http1x.DefaultMaxHeaderBytes, MaxBodyBytes: 1 << 20})
	go func() { _ = whSrv.Serve(whLn) }()
	defer whSrv.Shutdown(time.Second)

	cs := NewCollectorServer(ServerConfig{
		MaxSeries:      100,
		VirtualClock:   true,
		DefaultWebhook: "http://" + whLn.Addr().String() + "/hook",
		Stderr:         io.Discard,
	})
	csLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer csLn.Close()
	go func() { _ = cs.Serve(csLn) }()
	defer cs.Close(time.Second)

	base := "http://" + csLn.Addr().String()
	cli := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second})

	// Register alert rule (for_ms = 5000)
	ruleObj := jsonx.ObjectVal()
	ruleObj.ObjSet("name", jsonx.StringVal("high_err"))
	ruleObj.ObjSet("expr", jsonx.StringVal("err_gauge"))
	ruleObj.ObjSet("op", jsonx.StringVal(">"))
	ruleObj.ObjSet("threshold", jsonx.FloatVal(0.8))
	ruleObj.ObjSet("for_ms", jsonx.IntVal(5000))
	rr, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/api/v1/alerts/rules", Body: mustJSONCompact(ruleObj)})
	rr.Body.Close()

	// 1. Ingest spike -> Pending
	ir1, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/api/v1/metrics/ingest", Body: []byte("err_gauge 0.95\n")})
	ir1.Body.Close()
	checkAlertState := func(want string) {
		t.Helper()
		gr, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: base + "/api/v1/alerts"})
		gb, _ := io.ReadAll(gr.Body)
		gr.Body.Close()
		gv, _ := jsonx.Parse(gb, 16)
		arr, _ := gv.ObjGet("alerts")
		st, _ := arr.Arr[0].ObjGet("state")
		if st.Str != want {
			t.Fatalf("alert state got %q, want %q (body=%s)", st.Str, want, string(gb))
		}
	}
	checkAlertState("pending")

	// 2. Advance 6000ms -> Firing + webhook
	adv := jsonx.ObjectVal()
	adv.ObjSet("ms", jsonx.IntVal(6000))
	ar, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/_clock/advance", Body: mustJSONCompact(adv)})
	ar.Body.Close()
	checkAlertState("firing")

	// 3. Recovery -> Resolved + webhook
	ir2, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/api/v1/metrics/ingest", Body: []byte("err_gauge 0.1\n")})
	ir2.Body.Close()
	checkAlertState("resolved")

	whMu.Lock()
	joined := strings.Join(whEvents, ",")
	whMu.Unlock()
	if joined != "firing,resolved" {
		t.Fatalf("webhooks got %q, want firing,resolved", joined)
	}

	// Cardinality guard + malformed rejection check
	badResp, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/api/v1/metrics/ingest", Body: []byte("bad_metric{unclosed=\"1\n")})
	badResp.Body.Close()
	if badResp.StatusCode != 400 {
		t.Fatalf("malformed openmetrics expected 400, got %d", badResp.StatusCode)
	}
	var bomb strings.Builder
	for i := 0; i < 500; i++ {
		bomb.WriteString("req_cnt{user_id=\"u")
		bomb.WriteString(strconv.Itoa(i))
		bomb.WriteString("\"} 1\n")
	}
	br, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/api/v1/metrics/ingest", Body: []byte(bomb.String())})
	bb, _ := io.ReadAll(br.Body)
	br.Body.Close()
	bv, _ := jsonx.Parse(bb, 16)
	sc, _ := bv.ObjGet("series_count")
	if sc.NumRaw != "100" {
		t.Fatalf("cardinality guard series_count got %s, want 100", sc.NumRaw)
	}
}

func TestTraceStoreBoundedFIFOEviction(t *testing.T) {
	ts := NewTraceStore()
	for i := 1; i <= 2500; i++ {
		tid := fmt.Sprintf("%032x", i)
		ts.IngestSpans([]*Span{{
			TraceID: tid,
			SpanID:  "0000000000000001",
			Service: "gw",
			Name:    "req",
			StartUs: 100,
			EndUs:   200,
		}})
	}
	if ts.traces.Len() > defaultMaxTraces {
		t.Fatalf("TraceStore retained %d traces, want <= %d", ts.traces.Len(), defaultMaxTraces)
	}
	oldest := fmt.Sprintf("%032x", 1)
	if _, ok := ts.GetTraceTree(oldest); ok {
		t.Fatalf("expected oldest trace %s to be evicted", oldest)
	}
	latest := fmt.Sprintf("%032x", 2500)
	if tv, ok := ts.GetTraceTree(latest); !ok || tv.SpanCount != 1 {
		t.Fatalf("expected latest trace %s to be retained (ok=%v)", latest, ok)
	}
}
