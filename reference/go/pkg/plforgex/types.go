package plforgex

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/obsx"
)

// ClusterConfig summarizes multi-service PlForge endpoints for Progress = 100 cluster wiring.
type ClusterConfig struct {
	ObsURL       string
	GatewayAddr  string
	CoreAddrs    []string
	WorkerAddrs  []string
	SoakSeconds  int
	VirtualClock bool
}

func mustJSONCompact(v *jsonx.Value) []byte {
	b, _ := jsonx.EncodeCompact(v)
	return b
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_ = (logx.SystemEntropy{}).ReadBytes(b)
	return binx.HexEncodeLower(b)
}

// StartOrContinueTrace parses an incoming W3C traceparent or starts a fresh root trace.
func StartOrContinueTrace(incoming string) (traceID, parentSpanID, newSpanID, outboundTraceparent string) {
	newSpanID = randomHex(8)
	if incoming != "" {
		if tid, sid, _, ok := obsx.ParseTraceparent(incoming); ok {
			traceID = tid
			parentSpanID = sid
			outboundTraceparent = "00-" + traceID + "-" + newSpanID + "-01"
			return
		}
	}
	traceID = randomHex(16)
	parentSpanID = ""
	outboundTraceparent = "00-" + traceID + "-" + newSpanID + "-01"
	return
}

// SpanRecord captures one trace span to flush to Obs.
type SpanRecord struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
	Service      string
	Name         string
	StartUs      int64
	EndUs        int64
}

// SpanEmitter batches and asynchronously dispatches spans to Obs /api/v1/traces/ingest.
type SpanEmitter struct {
	obsURL string
	cli    *httpclientx.Client
	ch     chan SpanRecord
	wg     sync.WaitGroup
	closed atomic.Bool
}

// NewSpanEmitter starts a background span emitter if obsURL is non-empty.
func NewSpanEmitter(obsURL string) *SpanEmitter {
	se := &SpanEmitter{
		obsURL: strings.TrimRight(obsURL, "/"),
		cli:    httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 2 * time.Second}),
		ch:     make(chan SpanRecord, 512),
	}
	if se.obsURL != "" && !strings.HasPrefix(se.obsURL, "http://") {
		se.obsURL = "http://" + se.obsURL
	}
	se.wg.Add(1)
	go se.loop()
	return se
}

// Emit enqueues a span non-blockingly.
func (se *SpanEmitter) Emit(rec SpanRecord) {
	if se == nil || se.obsURL == "" || se.closed.Load() {
		return
	}
	select {
	case se.ch <- rec:
	default:
		// drop on overflow rather than blocking hot request path
	}
}

func (se *SpanEmitter) flushBatch(batch []SpanRecord) {
	if len(batch) == 0 || se.obsURL == "" {
		return
	}
	arr := make([]*jsonx.Value, len(batch))
	for i, s := range batch {
		obj := jsonx.ObjectVal()
		obj.ObjSet("trace_id", jsonx.StringVal(s.TraceID))
		obj.ObjSet("span_id", jsonx.StringVal(s.SpanID))
		if s.ParentSpanID != "" {
			obj.ObjSet("parent_span_id", jsonx.StringVal(s.ParentSpanID))
		}
		obj.ObjSet("service", jsonx.StringVal(s.Service))
		obj.ObjSet("name", jsonx.StringVal(s.Name))
		obj.ObjSet("start_us", jsonx.IntVal(s.StartUs))
		obj.ObjSet("end_us", jsonx.IntVal(s.EndUs))
		arr[i] = obj
	}
	root := jsonx.ObjectVal()
	root.ObjSet("spans", jsonx.ArrayVal(arr))
	resp, err := se.cli.Do(&httpclientx.Request{
		Method:  "POST",
		URL:     se.obsURL + "/api/v1/traces/ingest",
		Headers: []http1x.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:    mustJSONCompact(root),
	})
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func (se *SpanEmitter) loop() {
	defer se.wg.Done()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var batch []SpanRecord
	for {
		select {
		case rec, ok := <-se.ch:
			if !ok {
				se.flushBatch(batch)
				return
			}
			batch = append(batch, rec)
			if len(batch) >= 32 {
				se.flushBatch(batch)
				batch = batch[:0]
			}
		case <-ticker.C:
			if len(batch) > 0 {
				se.flushBatch(batch)
				batch = batch[:0]
			}
		}
	}
}

// Close drains all queued spans cleanly.
func (se *SpanEmitter) Close() {
	if se == nil {
		return
	}
	if se.closed.CompareAndSwap(false, true) {
		close(se.ch)
	}
	se.wg.Wait()
}

// StartObs launches an Observability Collector node until stdin EOF or SIGINT/SIGTERM.
func StartObs(listenAddr string, virtualClock bool, maxSeries int, stdin io.Reader, stdout, stderr io.Writer) int {
	if maxSeries < 1 {
		maxSeries = 4096
	}
	cfg := obsx.ServerConfig{
		MaxSeries:    maxSeries,
		VirtualClock: virtualClock,
		Stderr:       stderr,
	}
	return obsx.Serve(listenAddr, cfg, nil, stdin, stdout, stderr)
}

func runHTTPWithGracefulDrain(listenAddr string, role string, srv *http1x.Server, onDrain func(), stdin io.Reader, stdout, stderr io.Writer) int {
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(stderr, "plforge %s: listen %s: %v\n", role, listenAddr, err)
		return 1
	}

	var once sync.Once
	shutdownFn := func() {
		once.Do(func() {
			srv.Shutdown(500 * time.Millisecond)
			if onDrain != nil {
				onDrain()
			}
			_ = ln.Close()
		})
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		shutdownFn()
	}()
	go http1x.WaitGracefulShutdown(stdin, shutdownFn)

	fmt.Fprintf(stdout, "READY %s\n", ln.Addr().String())
	if f, ok := stdout.(interface{ Flush() error }); ok {
		_ = f.Flush()
	}

	err = srv.Serve(ln)
	signal.Stop(sigCh)
	shutdownFn()
	if err != nil && !strings.Contains(err.Error(), "closed") {
		fmt.Fprintf(stderr, "plforge %s: serve error: %v\n", role, err)
		return 1
	}
	return 0
}

func writeJSON(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, mustJSONCompact(v))
}

func writeErrJSON(w *http1x.ResponseWriter, status int, msg string) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("error", jsonx.StringVal(msg))
	obj.ObjSet("status", jsonx.IntVal(int64(status)))
	writeJSON(w, status, obj)
}

func escapeSQLString(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}
