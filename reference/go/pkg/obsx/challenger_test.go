package obsx

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestChallengerObs50kCardinalityAndCounterReset(t *testing.T) {
	ms := NewMetricsStore(4096)

	// Counter reset: 1000 -> 5000 (+4000) -> 50 (reset +50) -> 250 (+200) over 50s => 4250/50 = 85.0
	om := `
# TYPE jobs_total counter
jobs_total{env="prod"} 1000 1000000
jobs_total{env="prod"} 5000 1020000
jobs_total{env="prod"} 50 1030000
jobs_total{env="prod"} 250 1050000
`
	if _, err := ms.IngestOpenMetrics(om, 1050000); err != nil {
		t.Fatalf("IngestOpenMetrics: %v", err)
	}
	r, err := ms.QueryExpr(`rate(jobs_total{env="prod"}[60s])`, 1050000)
	if err != nil {
		t.Fatalf("QueryExpr rate: %v", err)
	}
	if math.Abs(r-85.0) > 1e-4 {
		t.Fatalf("rate got %.6f, want 85.0", r)
	}

	// 50,000 high-cardinality user_id bomb in batches
	var sb strings.Builder
	for i := 0; i < 50000; i++ {
		sb.WriteString(`http_req{user_id="u`)
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\"} 1 1050000\n")
		if (i+1)%5000 == 0 {
			if _, err := ms.IngestOpenMetrics(sb.String(), 1050000); err != nil {
				t.Fatalf("cardinality batch ingest err: %v", err)
			}
			sb.Reset()
		}
	}
	if ms.SeriesCount() != 4096 {
		t.Fatalf("SeriesCount got %d, want 4096", ms.SeriesCount())
	}
	if ms.DroppedSeriesTotal() != 50000-4095 {
		t.Fatalf("DroppedSeriesTotal got %d, want %d", ms.DroppedSeriesTotal(), 50000-4095)
	}
}

func TestChallengerObsOutOfOrderTraceAndConcurrentVirtualAlerts(t *testing.T) {
	ts := NewTraceStore()
	traceID := "0af7651916cd43dd8448eb211c80319c"
	// Out-of-order spans with W3C traceparent and a missing intermediate span "bbbbbbbbbbbbbbbb"
	jsonPayload := fmt.Sprintf(`{"spans":[
		{"traceparent":"00-%s-cccccccccccccccc-01","parent_span_id":"bbbbbbbbbbbbbbbb","service":"db","name":"query","start_us":300,"end_us":700},
		{"traceparent":"00-%s-dddddddddddddddd-01","parent_span_id":"aaaaaaaaaaaaaaaa","service":"api","name":"handle","start_us":100,"end_us":900},
		{"traceparent":"00-%s-aaaaaaaaaaaaaaaa-01","service":"edge","name":"ingress","start_us":0,"end_us":1000}
	]}`, traceID, traceID, traceID)
	spans, err := ParseSpansJSON([]byte(jsonPayload))
	if err != nil {
		t.Fatalf("ParseSpansJSON: %v", err)
	}
	ts.IngestSpans(spans)
	tv, ok := ts.GetTraceTree(traceID)
	if !ok {
		t.Fatal("GetTraceTree returned false")
	}
	if len(tv.Orphans) != 1 || !tv.Orphans[0].Orphan || tv.Orphans[0].SpanID != "cccccccccccccccc" {
		t.Fatalf("expected orphan cccccccccccccccc, got %+v", tv.Orphans)
	}
	if tv.CriticalPathUs != 1000 {
		t.Fatalf("CriticalPathUs = %d, want 1000", tv.CriticalPathUs)
	}
	if len(tv.CriticalPathSpanIDs) != 2 || tv.CriticalPathSpanIDs[0] != "aaaaaaaaaaaaaaaa" || tv.CriticalPathSpanIDs[1] != "dddddddddddddddd" {
		t.Fatalf("CriticalPathSpanIDs = %v, want [aaaaaaaaaaaaaaaa dddddddddddddddd]", tv.CriticalPathSpanIDs)
	}

	// Concurrent ingest + query + virtual-clock alert transitions under -race
	cs := NewCollectorServer(ServerConfig{MaxSeries: 512, VirtualClock: true, Stderr: io.Discard})
	_ = cs.Alerts.AddRule(AlertRule{
		Name:      "cpu_high",
		Expr:      "cpu_load",
		Op:        ">",
		Threshold: 0.9,
		ForMs:     5000,
	})
	_, _ = cs.Metrics.IngestOpenMetrics("cpu_load 0.95\n", cs.NowMs())
	cs.Alerts.Step(cs.NowMs())
	if st := cs.Alerts.Snapshot()[0].State; st != AlertPending {
		t.Fatalf("expected pending, got %s", st)
	}
	_, statuses := cs.AdvanceClock(5000)
	if statuses[0].State != AlertFiring {
		t.Fatalf("expected firing after 5000ms, got %s", statuses[0].State)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				_, _ = cs.Metrics.IngestOpenMetrics(fmt.Sprintf("cpu_load{w=\"%d\"} 0.99\n", id), cs.NowMs())
				_, _ = cs.AdvanceClock(100)
				_, _ = cs.Metrics.QueryExpr("cpu_load", cs.NowMs())
				_, _ = cs.Traces.GetTraceTree(traceID)
			}
		}(g)
	}
	wg.Wait()
}
