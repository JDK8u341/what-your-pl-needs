package obsx

import (
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
)

// ServerConfig configures an obsx telemetry server.
type ServerConfig struct {
	MaxSeries      int
	VirtualClock   bool
	DefaultWebhook string
	Stderr         io.Writer
}

// CollectorServer hosts OpenMetrics ingestion/query, W3C trace ingestion/query, and virtual-clock alerts.
type CollectorServer struct {
	Metrics   *MetricsStore
	Traces    *TraceStore
	Alerts    *AlertEngine
	virtual   bool
	virtualMs int64
	clockMu   sync.Mutex
	httpSrv   *http1x.Server
	scrapeCli *httpclientx.Client
	stderr    io.Writer
	closed    int32
}

// NewCollectorServer constructs a CollectorServer.
func NewCollectorServer(cfg ServerConfig) *CollectorServer {
	if cfg.MaxSeries < 1 {
		cfg.MaxSeries = 4096
	}
	if cfg.Stderr == nil {
		cfg.Stderr = io.Discard
	}
	ms := NewMetricsStore(cfg.MaxSeries)
	ts := NewTraceStore()
	ae := NewAlertEngine(ms, cfg.DefaultWebhook, cfg.Stderr)
	cs := &CollectorServer{
		Metrics:   ms,
		Traces:    ts,
		Alerts:    ae,
		virtual:   cfg.VirtualClock,
		virtualMs: 1735689600 * 1000,
		scrapeCli: httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second}),
		stderr:    cfg.Stderr,
	}
	cs.httpSrv = http1x.NewServer(cs, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		MaxBodyBytes:   32 * 1024 * 1024,
		ReadTimeout:    30 * time.Second,
	})
	return cs
}

// NowMs returns virtual clock milliseconds or current wall clock milliseconds.
func (cs *CollectorServer) NowMs() int64 {
	if cs.virtual {
		cs.clockMu.Lock()
		defer cs.clockMu.Unlock()
		return cs.virtualMs
	}
	return time.Now().UnixMilli()
}

// AdvanceClock advances virtual clock by deltaMs and immediately evaluates alert rules.
func (cs *CollectorServer) AdvanceClock(deltaMs int64) (int64, []*AlertStatus) {
	cs.clockMu.Lock()
	cs.virtualMs += deltaMs
	now := cs.virtualMs
	cs.clockMu.Unlock()
	statuses := cs.Alerts.Step(now)
	return now, statuses
}

// Serve serves HTTP/1.1 requests on ln.
func (cs *CollectorServer) Serve(ln net.Listener) error {
	return cs.httpSrv.Serve(ln)
}

// Close shuts down the HTTP server gracefully.
func (cs *CollectorServer) Close(grace time.Duration) {
	if atomic.CompareAndSwapInt32(&cs.closed, 0, 1) {
		cs.httpSrv.Shutdown(grace)
	}
}

func writeJSON(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, mustJSONCompact(v))
}

func writeErr(w *http1x.ResponseWriter, status int, msg string) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("error", jsonx.StringVal(msg))
	obj.ObjSet("status", jsonx.IntVal(int64(status)))
	writeJSON(w, status, obj)
}

// ServeHTTP dispatches observability API routes.
func (cs *CollectorServer) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	p := r.Path
	switch {
	case p == "/healthz" && r.Method == "GET":
		obj := jsonx.ObjectVal()
		obj.ObjSet("status", jsonx.StringVal("ok"))
		writeJSON(w, 200, obj)

	case p == "/_clock/advance" && r.Method == "POST":
		if !cs.virtual {
			writeErr(w, 404, "virtual_clock_disabled")
			return
		}
		v, err := jsonx.Parse(r.Body, 16)
		if err != nil || v.Kind != jsonx.KindObject {
			writeErr(w, 400, "invalid_json")
			return
		}
		mv, ok := v.ObjGet("ms")
		if !ok || mv.Kind != jsonx.KindNumber {
			writeErr(w, 400, "missing_ms")
			return
		}
		delta, err := strconv.ParseInt(mv.NumRaw, 10, 64)
		if err != nil || delta < 0 {
			writeErr(w, 400, "invalid_ms")
			return
		}
		nowMs, statuses := cs.AdvanceClock(delta)
		resp := AlertsToJSON(statuses)
		resp.ObjSet("now_ms", jsonx.IntVal(nowMs))
		writeJSON(w, 200, resp)

	case p == "/api/v1/metrics/ingest" && r.Method == "POST":
		n, err := cs.Metrics.IngestOpenMetrics(string(r.Body), cs.NowMs())
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cs.Alerts.Step(cs.NowMs())
		obj := jsonx.ObjectVal()
		obj.ObjSet("ingested", jsonx.IntVal(int64(n)))
		obj.ObjSet("series_count", jsonx.IntVal(int64(cs.Metrics.SeriesCount())))
		obj.ObjSet("dropped_series_total", jsonx.IntVal(cs.Metrics.DroppedSeriesTotal()))
		writeJSON(w, 200, obj)

	case p == "/api/v1/scrape" && r.Method == "POST":
		v, err := jsonx.Parse(r.Body, 16)
		if err != nil || v.Kind != jsonx.KindObject {
			writeErr(w, 400, "invalid_json")
			return
		}
		tv, ok := v.ObjGet("target")
		if !ok || tv.Kind != jsonx.KindString || tv.Str == "" {
			writeErr(w, 400, "missing_target")
			return
		}
		resp, err := cs.scrapeCli.Do(&httpclientx.Request{Method: "GET", URL: tv.Str})
		if err != nil {
			writeErr(w, 502, err.Error())
			return
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			writeErr(w, 502, fmt.Sprintf("scrape failed status=%d", resp.StatusCode))
			return
		}
		n, err := cs.Metrics.IngestOpenMetrics(string(body), cs.NowMs())
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cs.Alerts.Step(cs.NowMs())
		obj := jsonx.ObjectVal()
		obj.ObjSet("ingested", jsonx.IntVal(int64(n)))
		obj.ObjSet("series_count", jsonx.IntVal(int64(cs.Metrics.SeriesCount())))
		obj.ObjSet("dropped_series_total", jsonx.IntVal(cs.Metrics.DroppedSeriesTotal()))
		writeJSON(w, 200, obj)

	case p == "/api/v1/query" && r.Method == "GET":
		params, err := pathurl.ParseQuery(r.RawQuery)
		if err != nil {
			writeErr(w, 400, "invalid_query")
			return
		}
		expr := ""
		for _, qp := range params {
			if qp.Key == "expr" || qp.Key == "query" {
				expr = qp.Value
				break
			}
		}
		if expr == "" {
			writeErr(w, 400, "missing_expr")
			return
		}
		val, err := cs.Metrics.QueryExpr(expr, cs.NowMs())
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("expr", jsonx.StringVal(expr))
		if math.IsNaN(val) || math.IsInf(val, 0) {
			obj.ObjSet("value", jsonx.StringVal(fmt.Sprintf("%v", val)))
		} else {
			obj.ObjSet("value", jsonx.FloatVal(val))
		}
		obj.ObjSet("series_count", jsonx.IntVal(int64(cs.Metrics.SeriesCount())))
		obj.ObjSet("dropped_series_total", jsonx.IntVal(cs.Metrics.DroppedSeriesTotal()))
		writeJSON(w, 200, obj)

	case p == "/api/v1/traces/ingest" && r.Method == "POST":
		spans, err := ParseSpansJSON(r.Body)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cs.Traces.IngestSpans(spans)
		obj := jsonx.ObjectVal()
		obj.ObjSet("ingested", jsonx.IntVal(int64(len(spans))))
		writeJSON(w, 200, obj)

	case strings.HasPrefix(p, "/api/v1/traces/") && r.Method == "GET":
		traceID := strings.TrimPrefix(p, "/api/v1/traces/")
		tv, ok := cs.Traces.GetTraceTree(traceID)
		if !ok {
			writeErr(w, 404, "trace_not_found")
			return
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("trace_id", jsonx.StringVal(tv.TraceID))
		obj.ObjSet("span_count", jsonx.IntVal(int64(tv.SpanCount)))
		obj.ObjSet("critical_path_us", jsonx.IntVal(tv.CriticalPathUs))
		critArr := make([]*jsonx.Value, len(tv.CriticalPathSpanIDs))
		for i, id := range tv.CriticalPathSpanIDs {
			critArr[i] = jsonx.StringVal(id)
		}
		obj.ObjSet("critical_path_span_ids", jsonx.ArrayVal(critArr))
		rootsArr := make([]*jsonx.Value, len(tv.Roots))
		for i, rn := range tv.Roots {
			rootsArr[i] = SpanToJSON(rn)
		}
		obj.ObjSet("roots", jsonx.ArrayVal(rootsArr))
		orphArr := make([]*jsonx.Value, len(tv.Orphans))
		for i, on := range tv.Orphans {
			orphArr[i] = SpanToJSON(on)
		}
		obj.ObjSet("orphans", jsonx.ArrayVal(orphArr))
		writeJSON(w, 200, obj)

	case p == "/api/v1/alerts/rules" && r.Method == "POST":
		v, err := jsonx.Parse(r.Body, 16)
		if err != nil || v.Kind != jsonx.KindObject {
			writeErr(w, 400, "invalid_json")
			return
		}
		rule := AlertRule{
			Name:    jsonStrField(v, "name"),
			Expr:    jsonStrField(v, "expr"),
			Op:      jsonStrField(v, "op"),
			Webhook: jsonStrField(v, "webhook"),
		}
		if tv, ok := v.ObjGet("threshold"); ok && tv.Kind == jsonx.KindNumber {
			f, err := strconv.ParseFloat(tv.NumRaw, 64)
			if err != nil {
				writeErr(w, 400, "invalid_threshold")
				return
			}
			rule.Threshold = f
		}
		if fv, ok := v.ObjGet("for_ms"); ok && fv.Kind == jsonx.KindNumber {
			n, err := strconv.ParseInt(fv.NumRaw, 10, 64)
			if err != nil {
				writeErr(w, 400, "invalid_for_ms")
				return
			}
			rule.ForMs = n
		}
		if err := cs.Alerts.AddRule(rule); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("ok", jsonx.BoolVal(true))
		obj.ObjSet("name", jsonx.StringVal(rule.Name))
		writeJSON(w, 200, obj)

	case p == "/api/v1/alerts" && r.Method == "GET":
		statuses := cs.Alerts.Snapshot()
		writeJSON(w, 200, AlertsToJSON(statuses))

	default:
		writeErr(w, 404, "not_found")
	}
}
