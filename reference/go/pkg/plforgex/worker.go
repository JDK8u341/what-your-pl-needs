package plforgex

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wasmx"
)

// WorkerNode polls Core lease queues and executes user plugins in #91 wasmx sandboxes.
type WorkerNode struct {
	nodeID    string
	coreURLs  []string
	dataDir   string
	emitter   *SpanEmitter
	client    *httpclientx.Client
	httpSrv   *http1x.Server
	stderr    io.Writer
	stopCh    chan struct{}
	stopOnce  sync.Once
	loopWG    sync.WaitGroup
	jobsRun   atomic.Int64
	jobsTrap  atomic.Int64
	reqsTotal atomic.Int64
	coreIdx   atomic.Int64
}

// NewWorkerNode constructs a WorkerNode.
func NewWorkerNode(nodeID string, coreURLs []string, dataDir, obsURL string, stderr io.Writer) *WorkerNode {
	if nodeID == "" {
		nodeID = "worker-1"
	}
	if stderr == nil {
		stderr = io.Discard
	}
	var cleaned []string
	for _, u := range coreURLs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if !strings.HasPrefix(u, "http://") {
			u = "http://" + u
		}
		cleaned = append(cleaned, strings.TrimRight(u, "/"))
	}
	wn := &WorkerNode{
		nodeID:   nodeID,
		coreURLs: cleaned,
		dataDir:  dataDir,
		emitter:  NewSpanEmitter(obsURL),
		client:   httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second}),
		stderr:   stderr,
		stopCh:   make(chan struct{}),
	}
	wn.httpSrv = http1x.NewServer(wn, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		MaxBodyBytes:   4 * 1024 * 1024,
		ReadTimeout:    15 * time.Second,
	})
	return wn
}

// ServeHTTP serves /healthz and /metrics on the worker node.
func (wn *WorkerNode) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	wn.reqsTotal.Add(1)
	switch {
	case r.Path == "/healthz" && r.Method == "GET":
		obj := jsonx.ObjectVal()
		obj.ObjSet("status", jsonx.StringVal("ok"))
		obj.ObjSet("node_id", jsonx.StringVal(wn.nodeID))
		writeJSON(w, 200, obj)
	case r.Path == "/metrics" && r.Method == "GET":
		w.SetHeader("Content-Type", "text/plain; version=0.0.4")
		var sb strings.Builder
		sb.WriteString("# TYPE plforge_worker_jobs_total counter\n")
		sb.WriteString(fmt.Sprintf("plforge_worker_jobs_total{node=%q} %d\n", wn.nodeID, wn.jobsRun.Load()))
		sb.WriteString("# TYPE plforge_worker_traps_total counter\n")
		sb.WriteString(fmt.Sprintf("plforge_worker_traps_total{node=%q} %d\n", wn.nodeID, wn.jobsTrap.Load()))
		sb.WriteString("# TYPE plforge_http_requests_total counter\n")
		sb.WriteString(fmt.Sprintf("plforge_http_requests_total{service=\"worker\",node=%q} %d\n", wn.nodeID, wn.reqsTotal.Load()))
		_ = w.WriteSimple(200, []byte(sb.String()))
	default:
		writeErrJSON(w, 404, "not_found")
	}
}

// StartLoop starts background lease polling until Drain is called.
func (wn *WorkerNode) StartLoop() {
	wn.loopWG.Add(1)
	go wn.pollLoop()
}

// Drain stops polling, waits for any active Wasm execution + ack to finish, and flushes spans.
func (wn *WorkerNode) Drain() {
	wn.stopOnce.Do(func() {
		close(wn.stopCh)
	})
	wn.loopWG.Wait()
	wn.emitter.Close()
}

func (wn *WorkerNode) pollLoop() {
	defer wn.loopWG.Done()
	for {
		select {
		case <-wn.stopCh:
			return
		default:
		}
		worked := wn.pollOnce()
		if !worked {
			select {
			case <-wn.stopCh:
				return
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
}

func (wn *WorkerNode) pollOnce() bool {
	if len(wn.coreURLs) == 0 {
		return false
	}
	reqObj := jsonx.ObjectVal()
	reqObj.ObjSet("worker_id", jsonx.StringVal(wn.nodeID))
	reqBody := mustJSONCompact(reqObj)

	startIdx := int(wn.coreIdx.Load())
	for off := 0; off < len(wn.coreURLs); off++ {
		idx := (startIdx + off) % len(wn.coreURLs)
		base := wn.coreURLs[idx]
		resp, err := wn.client.Do(&httpclientx.Request{
			Method:  "POST",
			URL:     base + "/internal/jobs/lease",
			Headers: []http1x.Header{{Name: "Content-Type", Value: "application/json"}},
			Body:    reqBody,
		})
		if err != nil {
			continue
		}
		body, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil || resp.StatusCode >= 500 {
			continue
		}
		if resp.StatusCode == 204 {
			if off != 0 {
				wn.coreIdx.Store(int64(idx))
			}
			return false
		}
		if resp.StatusCode != 200 {
			continue
		}
		if off != 0 {
			wn.coreIdx.Store(int64(idx))
		}
		v, perr := jsonx.Parse(body, 16)
		if perr != nil || v.Kind != jsonx.KindObject {
			return false
		}
		wn.executeLease(base, v)
		return true
	}
	return false
}

func (wn *WorkerNode) executeLease(coreURL string, leaseObj *jsonx.Value) {
	var jobID, token, payloadStr string
	if val, ok := leaseObj.ObjGet("job_id"); ok && val.Kind == jsonx.KindString {
		jobID = val.Str
	}
	if val, ok := leaseObj.ObjGet("lease_token"); ok && val.Kind == jsonx.KindString {
		token = val.Str
	}
	if val, ok := leaseObj.ObjGet("payload"); ok && val.Kind == jsonx.KindString {
		payloadStr = val.Str
	}
	if jobID == "" || token == "" {
		return
	}

	var wasmBytes []byte
	var funcName, traceparent string
	fuel := int64(100000)

	pv, err := jsonx.Parse([]byte(payloadStr), 16)
	if err != nil || pv.Kind != jsonx.KindObject {
		wn.reportFail(coreURL, jobID, token, "invalid job payload json")
		return
	}
	if bv, ok := pv.ObjGet("wasm_b64"); ok && bv.Kind == jsonx.KindString && bv.Str != "" {
		decoded, berr := binx.Base64Decode([]byte(strings.TrimRight(bv.Str, "=")), false, true, true)
		if berr != nil {
			decoded, berr = binx.Base64Decode([]byte(strings.TrimRight(bv.Str, "=")), true, true, true)
		}
		if berr != nil {
			wn.reportFail(coreURL, jobID, token, "invalid wasm_b64: "+berr.Error())
			return
		}
		wasmBytes = decoded
	} else if hv, ok := pv.ObjGet("wasm_hex"); ok && hv.Kind == jsonx.KindString && hv.Str != "" {
		decoded, herr := binx.HexDecode(hv.Str, true)
		if herr != nil {
			wn.reportFail(coreURL, jobID, token, "invalid wasm_hex: "+herr.Error())
			return
		}
		wasmBytes = decoded
	}
	if fv, ok := pv.ObjGet("func"); ok && fv.Kind == jsonx.KindString {
		funcName = fv.Str
	}
	if tpv, ok := pv.ObjGet("traceparent"); ok && tpv.Kind == jsonx.KindString {
		traceparent = tpv.Str
	}
	if flv, ok := pv.ObjGet("fuel"); ok && flv.Kind == jsonx.KindNumber {
		if n, nerr := strconv.ParseInt(flv.NumRaw, 10, 64); nerr == nil && n > 0 {
			fuel = n
		}
	}

	startUs := time.Now().UnixMicro()
	traceID, parentSpanID, spanID, _ := StartOrContinueTrace(traceparent)

	output, execErr := runSandboxedWasm(wasmBytes, funcName, fuel)
	wn.jobsRun.Add(1)

	wn.emitter.Emit(SpanRecord{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: parentSpanID,
		Service:      "worker-" + wn.nodeID,
		Name:         "wasm.exec",
		StartUs:      startUs,
		EndUs:        time.Now().UnixMicro(),
	})

	if execErr != nil {
		wn.jobsTrap.Add(1)
		wn.reportFail(coreURL, jobID, token, execErr.Error())
		return
	}
	wn.reportAck(coreURL, jobID, token, output)
}

func runSandboxedWasm(wasmBytes []byte, funcName string, fuel int64) (string, error) {
	if len(wasmBytes) == 0 {
		return "", fmt.Errorf("trap: empty wasm binary")
	}
	mod, err := wasmx.DecodeModule(wasmBytes)
	if err != nil {
		return "", fmt.Errorf("trap: decode failed: %w", err)
	}
	if err := wasmx.ValidateModule(mod); err != nil {
		return "", fmt.Errorf("trap: validation failed: %w", err)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	inst, err := wasmx.Instantiate(mod, wasmx.Config{
		FuelLimit:   fuel,
		EnableFuel:  true,
		MaxDepth:    256,
		MaxMemPages: 64,
		Stdout:      &stdoutBuf,
		Stderr:      &stderrBuf,
		EnableWASI:  true,
	})
	if err != nil {
		return "", fmt.Errorf("trap: instantiate failed: %w", err)
	}

	if funcName == "" {
		// Prefer WASI _start, then main, then run, then first exported function.
		if _, ok := inst.ExportFuncType("_start"); ok {
			_, err = inst.RunWASI()
			if err != nil {
				return "", fmt.Errorf("trap: %w", err)
			}
			return stdoutBuf.String(), nil
		}
		for _, cand := range []string{"main", "run"} {
			if _, ok := inst.ExportFuncType(cand); ok {
				funcName = cand
				break
			}
		}
		if funcName == "" {
			for _, ex := range mod.Exports {
				if ex.Kind == wasmx.KindFunc {
					funcName = ex.Name
					break
				}
			}
		}
	}
	if funcName == "_start" {
		_, err = inst.RunWASI()
		if err != nil {
			return "", fmt.Errorf("trap: %w", err)
		}
		return stdoutBuf.String(), nil
	}
	if funcName == "" {
		return "", fmt.Errorf("trap: no exported function")
	}
	ft, ok := inst.ExportFuncType(funcName)
	if !ok {
		return "", fmt.Errorf("trap: exported func %q not found", funcName)
	}
	args := make([]wasmx.Value, len(ft.Params))
	for i, pt := range ft.Params {
		switch pt {
		case wasmx.ValI32:
			args[i] = wasmx.I32Val(0)
		case wasmx.ValI64:
			args[i] = wasmx.I64Val(0)
		case wasmx.ValF32:
			args[i] = wasmx.F32Val(0)
		case wasmx.ValF64:
			args[i] = wasmx.F64Val(0)
		}
	}
	res, err := inst.Call(funcName, args)
	if err != nil {
		return "", fmt.Errorf("trap: %w", err)
	}
	if stdoutBuf.Len() > 0 {
		return stdoutBuf.String(), nil
	}
	var parts []string
	for _, r := range res {
		switch r.Type {
		case wasmx.ValI32:
			parts = append(parts, strconv.FormatInt(int64(r.AsI32()), 10))
		case wasmx.ValI64:
			parts = append(parts, strconv.FormatInt(r.AsI64(), 10))
		case wasmx.ValF32:
			parts = append(parts, strconv.FormatFloat(float64(r.AsF32()), 'g', -1, 32))
		case wasmx.ValF64:
			parts = append(parts, strconv.FormatFloat(r.AsF64(), 'g', -1, 64))
		}
	}
	return strings.Join(parts, ","), nil
}

func (wn *WorkerNode) postWithFailover(primaryCore, path string, body []byte) {
	// Try primary core first (the one holding the lease), then fall back to others.
	urls := make([]string, 0, len(wn.coreURLs)+1)
	if primaryCore != "" {
		urls = append(urls, primaryCore)
	}
	for _, u := range wn.coreURLs {
		if u != primaryCore {
			urls = append(urls, u)
		}
	}
	for _, u := range urls {
		resp, err := wn.client.Do(&httpclientx.Request{
			Method:  "POST",
			URL:     u + path,
			Headers: []http1x.Header{{Name: "Content-Type", Value: "application/json"}},
			Body:    body,
		})
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == 200 || resp.StatusCode == 409 {
			return
		}
	}
}

func (wn *WorkerNode) reportAck(coreURL, jobID, token, output string) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("job_id", jsonx.StringVal(jobID))
	obj.ObjSet("lease_token", jsonx.StringVal(token))
	obj.ObjSet("output", jsonx.StringVal(output))
	wn.postWithFailover(coreURL, "/internal/jobs/ack", mustJSONCompact(obj))
}

func (wn *WorkerNode) reportFail(coreURL, jobID, token, errMsg string) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("job_id", jsonx.StringVal(jobID))
	obj.ObjSet("lease_token", jsonx.StringVal(token))
	obj.ObjSet("error", jsonx.StringVal(errMsg))
	wn.postWithFailover(coreURL, "/internal/jobs/fail", mustJSONCompact(obj))
}

// StartWorker boots a PlForge Wasm Worker node until stdin EOF or SIGINT/SIGTERM.
func StartWorker(listenAddr string, coreURLs []string, dataDir, nodeID, obsURL string, stdin io.Reader, stdout, stderr io.Writer) int {
	wn := NewWorkerNode(nodeID, coreURLs, dataDir, obsURL, stderr)
	wn.StartLoop()
	return runHTTPWithGracefulDrain(listenAddr, "worker", wn.httpSrv, wn.Drain, stdin, stdout, stderr)
}
