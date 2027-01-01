package suites

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

func s99Build1000ShuffledSpans(traceID string) []byte {
	type spanObj struct {
		TraceID      string `json:"trace_id"`
		SpanID       string `json:"span_id"`
		ParentSpanID string `json:"parent_span_id,omitempty"`
		Service      string `json:"service"`
		Name         string `json:"name"`
		StartUs      int64  `json:"start_us"`
		EndUs        int64  `json:"end_us"`
	}
	services := []string{"edge", "auth", "api", "sql", "cache", "wasm"}
	var spans []spanObj
	spans = append(spans, spanObj{TraceID: traceID, SpanID: "0000000000000001", Service: "edge", Name: "root", StartUs: 0, EndUs: 1_000_000})
	spans = append(spans, spanObj{TraceID: traceID, SpanID: "0000000000000003", ParentSpanID: "0000000000000001", Service: "api", Name: "crit", StartUs: 100_000, EndUs: 950_000})
	// Missing parent "0000000000000002" -> orphan!
	spans = append(spans, spanObj{TraceID: traceID, SpanID: "0000000000000004", ParentSpanID: "0000000000000002", Service: "sql", Name: "orphan", StartUs: 200_000, EndUs: 500_000})
	for i := 5; i <= 1001; i++ {
		pid := "0000000000000005"
		begin, end := int64(200_000), int64(201_000+i)
		if i == 5 {
			pid = "0000000000000003"
			begin = 120_000
			end = 900_000
		}
		spans = append(spans, spanObj{
			TraceID: traceID, SpanID: fmt.Sprintf("%016x", i), ParentSpanID: pid,
			Service: services[i%len(services)], Name: "op",
			StartUs: begin, EndUs: end,
		})
	}
	rng := s7NewSplitMix64(99)
	for i := len(spans) - 1; i > 0; i-- {
		j := int(rng.next() % uint64(i+1))
		spans[i], spans[j] = spans[j], spans[i]
	}
	b, _ := json.Marshal(map[string]any{"spans": spans})
	return b
}

func s99MakeStress(numSeries int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s99-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 45*time.Second), "serve", "--listen", "127.0.0.1:0", "--max-series", "512")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		addr, err := s7WaitReady(proc, 8*time.Second)
		if err != nil {
			_ = proc.Kill()
			return CustomRunResult{Message: err.Error()}
		}
		base := "http://" + addr
		cl := &http.Client{Timeout: 10 * time.Second}

		// Ingest numSeries unique user_id metrics in chunks of 2,500
		for off := 0; off < numSeries; off += 2500 {
			var sb strings.Builder
			end := off + 2500
			if end > numSeries {
				end = numSeries
			}
			for i := off; i < end; i++ {
				sb.WriteString(fmt.Sprintf("user_req_total{user_id=\"u%d\"} 1\n", i))
			}
			st, b, perr := s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", sb.String())
			if perr != nil || st != 200 {
				_ = proc.Kill()
				return CustomRunResult{Message: fmt.Sprintf("ingest bomb failed st=%d err=%v body=%s", st, perr, string(b))}
			}
		}

		if e := s99CheckCardinality(cl, base, 512, numSeries); e != nil {
			_ = proc.Kill()
			return CustomRunResult{Message: e.Error()}
		}
		traceID := "4bf92f3577b34da6a3ce929d0e0e4799"
		fixture := s99Build1000ShuffledSpans(traceID)
		perr := s99IngestBatches(cl, base, fixture)
		if perr != nil {
			_ = proc.Kill()
			return CustomRunResult{Message: fmt.Sprintf("trace ingest failed: %v", perr)}
		}
		stG, bG, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/traces/"+traceID, "", "")
		out := s7StopGracefully(proc, 5*time.Second)
		checkErr := s99CheckTrace(fixture, bG, traceID)
		if stG != 200 || checkErr != nil || out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("trace st=%d err=%v exit=%d", stG, checkErr, out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
	}
}

func s99Cases() []TestCase {
	return []TestCase{
		{
			Name:        "obs_openmetrics_rate_reset_and_quantile",
			Category:    CategorySmoke,
			Description: "Ingest OpenMetrics with escaped labels, Counter Reset (9500->120), and verify rate() + histogram_quantile() accuracy < 1e-4",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s99-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 15*time.Second), "serve", "--listen", "127.0.0.1:0")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 5 * time.Second}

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
				st, _, _ := s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", payload)
				if st != 200 {
					_ = proc.Kill()
					return CustomRunResult{Message: fmt.Sprintf("ingest status=%d", st)}
				}

				qRate := url.QueryEscape(`rate(http_requests_total{method="GET",path="/api\"v1\"\n"}[60s])`)
				stR, bR, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/query?expr="+qRate, "", "")
				objR, _ := s8ParseJSONObject(bR)
				valR, _ := s8ToFloat(objR["value"])

				qHist := url.QueryEscape(`histogram_quantile(0.90, rate(req_dur_bucket[60s]))`)
				stH, bH, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/query?expr="+qHist, "", "")
				objH, _ := s8ParseJSONObject(bH)
				valH, _ := s8ToFloat(objH["value"])

				out := s7StopGracefully(proc, 5*time.Second)
				if stR != 200 || math.Abs(valR-25.5) > 1e-4 {
					return s8Fail(fmt.Sprintf("rate expected 25.5, got %v (%s)", valR, string(bR)), 1, out.PeakRSSBytes, out.Duration, out)
				}
				if stH != 200 || math.Abs(valH-0.9375) > 1e-4 {
					return s8Fail(fmt.Sprintf("quantile expected 0.9375, got %v (%s)", valH, string(bH)), 1, out.PeakRSSBytes, out.Duration, out)
				}
				if out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("shutdown exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "obs_w3c_trace_1000_shuffled_spans",
			Category:    CategoryConformance,
			Description: "Ingest 1,000 completely shuffled spans with 1 missing intermediate parent and verify orphan + critical_path_us",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s99-trace")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 18*time.Second), "serve", "--listen", "127.0.0.1:0")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 5 * time.Second}
				traceID := "4bf92f3577b34da6a3ce929d0e0e4736"

				fixture := s99Build1000ShuffledSpans(traceID)
				ingErr := s99IngestBatches(cl, base, fixture)
				stG, bG, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/traces/"+traceID, "", "")
				out := s7StopGracefully(proc, 5*time.Second)
				if ingErr != nil || stG != 200 || out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("trace query failed err=%v stG=%d exit=%d", ingErr, stG, out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				if e := s99CheckTrace(fixture, bG, traceID); e != nil {
					return s8Fail(e.Error(), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "obs_virtual_clock_alert_lifecycle",
			Category:    CategoryConformance,
			Description: "Drive Inactive -> Pending -> Firing -> Resolved transitions via virtual clock and verify webhook notifications",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s99-alert")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				var mu sync.Mutex
				var hooks []string
				wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var obj map[string]any
					_ = json.NewDecoder(r.Body).Decode(&obj)
					st, _ := obj["state"].(string)
					mu.Lock()
					hooks = append(hooks, st)
					mu.Unlock()
					_, _ = w.Write([]byte(`{"ok":true}`))
				}))
				defer wh.Close()

				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 18*time.Second), "serve", "--listen", "127.0.0.1:0", "--clock-mode", "virtual", "--webhook", wh.URL)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 5 * time.Second}

				_, _, _ = s98DoAuthRequest(cl, "POST", base+"/api/v1/alerts/rules", "", `{"name":"err_spike","expr":"err_rate","op":">","threshold":0.8,"for_ms":5000}`)
				_, _, _ = s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", "err_rate 0.95\n")
				_, b1, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/alerts", "", "")
				_, _, _ = s98DoAuthRequest(cl, "POST", base+"/_clock/advance", "", `{"ms":6000}`)
				_, b2, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/alerts", "", "")
				_, _, _ = s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", "err_rate 0.1\n")
				_, b3, _ := s98DoAuthRequest(cl, "GET", base+"/api/v1/alerts", "", "")
				out := s7StopGracefully(proc, 5*time.Second)

				mu.Lock()
				joined := strings.Join(hooks, ",")
				mu.Unlock()
				if !strings.Contains(string(b1), `"pending"`) || !strings.Contains(string(b2), `"firing"`) || !strings.Contains(string(b3), `"resolved"`) {
					return s8Fail(fmt.Sprintf("alert states mismatch: b1=%s b2=%s b3=%s", b1, b2, b3), 1, out.PeakRSSBytes, out.Duration, out)
				}
				if joined != "firing,resolved" || out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("webhook hooks=%q exit=%d", joined, out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "obs_bad_openmetrics_and_cardinality_guard",
			Category:    CategoryAdversarial,
			Description: "Reject malformed OpenMetrics/traceparent with 400 and cap 50,000 random user_id series within --max-series",
			Timeout:     30 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s99-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 25*time.Second), "serve", "--listen", "127.0.0.1:0", "--max-series", "512")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 8 * time.Second}

				stBad1, _, _ := s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", "bad{k=\"unterminated\n")
				stBad2, _, _ := s98DoAuthRequest(cl, "POST", base+"/api/v1/traces/ingest", "", `{"spans":[{"traceparent":"bad-traceparent","start_us":0,"end_us":1}]}`)
				if stBad1 != 400 || stBad2 != 400 {
					_ = proc.Kill()
					return CustomRunResult{Message: fmt.Sprintf("expected 400 on malformed inputs, got %d and %d", stBad1, stBad2)}
				}

				for off := 0; off < 10_000; off += 2500 {
					var sb strings.Builder
					for i := off; i < off+2500; i++ {
						sb.WriteString(fmt.Sprintf("bomb_total{user_id=\"u%d\"} 1\n", i))
					}
					st, b, perr := s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", sb.String())
					if perr != nil || st != 200 {
						_ = proc.Kill()
						return CustomRunResult{Message: fmt.Sprintf("bomb ingest failed st=%d body=%s", st, string(b))}
					}
				}
				if e := s99CheckCardinality(cl, base, 512, 10000); e != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: e.Error()}
				}
				stOk, _, _ := s98DoAuthRequest(cl, "GET", base+"/healthz", "", "")
				out := s7StopGracefully(proc, 5*time.Second)
				if stOk != 200 || out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("healthz=%d exit=%d", stOk, out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
			MaxWorkingRSSBytes: 48 * mib64,
		},
		{
			Name:        "stress_50k_cardinality_and_1k_spans",
			Category:    CategoryStress,
			Description: "Ingest 50,000 vs 5,000 unique user_id series with --max-series cap + 1,000 shuffled spans",
			Timeout:     45 * time.Second,
			CustomRun:   s99MakeStress(50_000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s99MakeStress(5_000),
					MaxRatio:       25.0,
				},
			},
		},
	}
}

func s99CheckCardinality(cl *http.Client, base string, cap, offered int) error {
	status, body, err := s98DoAuthRequest(cl, "POST", base+"/api/v1/metrics/ingest", "", "# EOF\n")
	if err != nil || status != 200 {
		return fmt.Errorf("cardinality statistics unavailable (status %d): %v", status, err)
	}
	var s struct {
		Count   *int `json:"series_count"`
		Dropped *int `json:"dropped_series_total"`
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return err
	}
	// Implementations may allocate one explicit overflow sentinel.
	if s.Count == nil || *s.Count < cap || *s.Count > cap+1 || s.Dropped == nil || *s.Dropped < offered-cap {
		return fmt.Errorf("cap %d on %d unique series not enforced: %s", cap, offered, body)
	}
	return nil
}

// Send the shuffled spans in independent requests so late parents must be linked
// to previously ingested children rather than sorted within a single batch.
func s99IngestBatches(cl *http.Client, base string, fixture []byte) error {
	var raw struct {
		Spans []json.RawMessage `json:"spans"`
	}
	if e := json.Unmarshal(fixture, &raw); e != nil {
		return e
	}
	for i := 0; i < len(raw.Spans); i += 100 {
		b, e := json.Marshal(map[string]any{"spans": raw.Spans[i : i+100]})
		if e != nil {
			return e
		}
		st, r, e := s98DoAuthRequest(cl, "POST", base+"/api/v1/traces/ingest", "", string(b))
		o, _ := s8ParseJSONObject(r)
		n, ok := s7ToInt64(o["ingested"])
		if e != nil || st != 200 || !ok || n != 100 {
			return fmt.Errorf("ingest batch %d status=%d count=%v err=%v", i, st, o, e)
		}
	}
	return nil
}

// Verify all 1,000 exact spans and their parent relationships independently of
// SUT tree order. The fixture has one unique longest dependency chain.
func s99CheckTrace(fixture, result []byte, traceID string) error {
	type span struct {
		TraceID  string `json:"trace_id"`
		ID       string `json:"span_id"`
		Parent   string `json:"parent_span_id"`
		Service  string `json:"service"`
		Name     string `json:"name"`
		Start    int64  `json:"start_us"`
		End      int64  `json:"end_us"`
		Orphan   bool   `json:"orphan"`
		Children []span `json:"children"`
	}
	var input struct {
		Spans []span `json:"spans"`
	}
	if e := json.Unmarshal(fixture, &input); e != nil {
		return e
	}
	var out struct {
		TraceID string   `json:"trace_id"`
		Count   int      `json:"span_count"`
		CP      int64    `json:"critical_path_us"`
		Path    []string `json:"critical_path_span_ids"`
		Roots   []span   `json:"roots"`
		Orphans []span   `json:"orphans"`
	}
	if e := json.Unmarshal(result, &out); e != nil {
		return e
	}
	want := map[string]span{}
	for _, s := range input.Spans {
		want[s.ID] = s
	}
	seen := map[string]bool{}
	var verify func(span, string, bool) error
	verify = func(g span, parent string, orphan bool) error {
		w, ok := want[g.ID]
		if !ok || seen[g.ID] || g.Parent != w.Parent || (!orphan && g.Parent != parent) || orphan != (g.ID == "0000000000000004") || g.Orphan != orphan || g.TraceID != traceID || g.Service != w.Service || g.Name != w.Name || g.Start != w.Start || g.End != w.End {
			return fmt.Errorf("invalid span or causal tree link %s parent=%s", g.ID, parent)
		}
		seen[g.ID] = true
		for _, ch := range g.Children {
			if e := verify(ch, g.ID, false); e != nil {
				return e
			}
		}
		return nil
	}
	if out.TraceID != traceID || out.Count != 1000 || out.CP != 1_000_000 || len(out.Roots) != 1 || len(out.Orphans) != 1 {
		return fmt.Errorf("trace summary invalid: count=%d cp=%d roots=%d orphan=%d", out.Count, out.CP, len(out.Roots), len(out.Orphans))
	}
	expectPath := []string{"0000000000000001", "0000000000000003", "0000000000000005", fmt.Sprintf("%016x", 1001)}
	if strings.Join(out.Path, ",") != strings.Join(expectPath, ",") {
		return fmt.Errorf("critical path %v want %v", out.Path, expectPath)
	}
	if e := verify(out.Roots[0], "", false); e != nil {
		return e
	}
	if e := verify(out.Orphans[0], "", true); e != nil {
		return e
	}
	if len(seen) != len(want) {
		return fmt.Errorf("tree presented %d of %d spans", len(seen), len(want))
	}
	return nil
}
