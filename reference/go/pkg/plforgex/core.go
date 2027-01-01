package plforgex

import (
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bm25x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crdtx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jobqx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mvccx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/noisex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sqlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

type wsPeer struct {
	id   int64
	conn net.Conn
	mu   sync.Mutex
}

func (p *wsPeer) sendText(payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return writeWSFrame(p.conn, wsx.OpText, payload)
}

func (p *wsPeer) close() {
	p.mu.Lock()
	_ = writeWSFrame(p.conn, wsx.OpClose, []byte{0x03, 0xe9}) // 1001 going away
	_ = p.conn.Close()
	p.mu.Unlock()
}

type docRecord struct {
	DocID   string
	RowID   int64
	Title   string
	Replica *crdtx.ReplicaState
	Peers   []*wsPeer
}

type jobOutcome struct {
	JobID      string
	DocID      string
	State      string
	Output     string
	Error      string
	TraceID    string
	ParentSpan string
}

// CoreNode hosts PlForge's MVCC SQL + Delta-CRDT WebSocket + BM25 Search + JobQx Broker.
type CoreNode struct {
	nodeID    string
	dataDir   string
	txm       *mvccx.TxManager
	broker    *jobqx.Broker
	emitter   *SpanEmitter
	noisePriv [32]byte
	noisePub  [32]byte

	mu        sync.Mutex
	docs      *mapx.Map[string, *docRecord]
	docOrder  []string
	nextDocID int64
	nextPeer  int64
	jobsMeta  *mapx.Map[string, *jobOutcome]
	bm25Dir   string
	bm25Ready bool

	reqsTotal  atomic.Int64
	docsTotal  atomic.Int64
	jobsTotal  atomic.Int64
	inFlight   atomic.Int64
	inFlightWG sync.WaitGroup
	httpSrv    *http1x.Server
}

// NewCoreNode opens MVCC WAL + JobQx broker in dataDir and initializes Core SQL schema.
func NewCoreNode(nodeID, dataDir, obsURL, noiseHex string) (*CoreNode, error) {
	if nodeID == "" {
		nodeID = "core-1"
	}
	if dataDir == "" {
		dataDir = filepath.Join(".", "plforge-"+nodeID)
	}
	txm, err := mvccx.OpenTxManager(filepath.Join(dataDir, "mvcc"), "none")
	if err != nil {
		return nil, err
	}
	// Ensure tables exist idempotently.
	_, _ = txm.ExecSQL(nil, `CREATE TABLE docs (id INTEGER PRIMARY KEY, doc_key TEXT, title TEXT, body TEXT)`)
	_, _ = txm.ExecSQL(nil, `CREATE TABLE job_results (id INTEGER PRIMARY KEY, job_key TEXT, status TEXT, output TEXT, err_msg TEXT)`)

	broker, err := jobqx.OpenBroker(filepath.Join(dataDir, "jobqx"), false)
	if err != nil {
		_ = txm.Close()
		return nil, err
	}

	var nPriv, nPub [32]byte
	if noiseHex != "" {
		b, err := binx.HexDecode(noiseHex, true)
		if err == nil && len(b) == 32 {
			copy(nPriv[:], b)
			nPub = noisex.X25519Raw(nPriv, noisex.Basepoint)
		}
	} else {
		nPriv, nPub, _ = noisex.GenerateKeypair()
	}

	cn := &CoreNode{
		nodeID:    nodeID,
		dataDir:   dataDir,
		txm:       txm,
		broker:    broker,
		emitter:   NewSpanEmitter(obsURL),
		noisePriv: nPriv,
		noisePub:  nPub,
		docs:      mapx.NewStringMap[*docRecord](),
		jobsMeta:  mapx.NewStringMap[*jobOutcome](),
		bm25Dir:   filepath.Join(dataDir, "bm25"),
	}
	cn.loadPersistedDocs()
	cn.httpSrv = http1x.NewServer(cn, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		MaxBodyBytes:   32 * 1024 * 1024,
		ReadTimeout:    30 * time.Second,
	})
	return cn, nil
}

func (c *CoreNode) loadPersistedDocs() {
	res, err := c.txm.ExecSQL(nil, `SELECT id, doc_key, title, body FROM docs`)
	if err != nil {
		return
	}
	var maxID int64
	for _, row := range res.Rows {
		if len(row) < 4 {
			continue
		}
		rid := row[0].I64
		if rid > maxID {
			maxID = rid
		}
		dk := row[1].Str
		title := row[2].Str
		body := row[3].Str
		rep := crdtx.NewReplicaState(c.nodeID)
		if body != "" {
			rep.RGA.InsertAt(0, body, c.nodeID)
		}
		dr := &docRecord{DocID: dk, RowID: rid, Title: title, Replica: rep}
		c.docs.Put(dk, dr)
		c.docOrder = append(c.docOrder, dk)
	}
	c.nextDocID = maxID
	if len(c.docOrder) > 0 {
		_ = c.rebuildBM25Locked()
	}
}

func (c *CoreNode) rebuildBM25Locked() error {
	iw := bm25x.NewIndexWriter(16)
	for _, dk := range c.docOrder {
		if dr, ok := c.docs.Get(dk); ok {
			txt := dr.Title + " " + dr.Replica.RGA.String()
			_ = iw.AddDocument(uint32(dr.RowID), txt)
		}
	}
	if _, err := iw.WriteToDir(c.bm25Dir); err != nil {
		return err
	}
	c.bm25Ready = true
	return nil
}

func (c *CoreNode) persistDocLocked(dr *docRecord, isNew bool) error {
	tx, err := c.txm.Begin()
	if err != nil {
		return err
	}
	body := dr.Replica.RGA.String()
	var sqlText string
	if isNew {
		sqlText = fmt.Sprintf(`INSERT INTO docs VALUES (%d, '%s', '%s', '%s')`,
			dr.RowID, escapeSQLString(dr.DocID), escapeSQLString(dr.Title), escapeSQLString(body))
	} else {
		sqlText = fmt.Sprintf(`UPDATE docs SET title = '%s', body = '%s' WHERE id = %d`,
			escapeSQLString(dr.Title), escapeSQLString(body), dr.RowID)
	}
	if _, err := c.txm.ExecSQL(tx, sqlText); err != nil {
		_ = c.txm.Rollback(tx)
		return err
	}
	if err := c.txm.Commit(tx); err != nil {
		_ = c.txm.Rollback(tx)
		return err
	}
	return c.rebuildBM25Locked()
}

// Serve serves HTTP/WS endpoints on ln.
func (c *CoreNode) Serve(ln net.Listener) error {
	return c.httpSrv.Serve(ln)
}

// Drain gracefully finishes in-flight work, closes WS peers, flushes WAL/spans.
func (c *CoreNode) Drain() {
	c.inFlightWG.Wait()
	c.mu.Lock()
	for _, dk := range c.docOrder {
		if dr, ok := c.docs.Get(dk); ok {
			for _, p := range dr.Peers {
				p.close()
			}
			dr.Peers = nil
		}
	}
	c.mu.Unlock()
	c.broker.Close(2 * time.Second)
	_ = c.txm.Close()
	c.emitter.Close()
}

// ServeHTTP dispatches Core API, WebSocket CRDT, BM25 Search, SQL, and JobQx routes.
func (c *CoreNode) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	c.reqsTotal.Add(1)
	c.inFlight.Add(1)
	c.inFlightWG.Add(1)
	defer func() {
		c.inFlight.Add(-1)
		c.inFlightWG.Done()
	}()

	startUs := time.Now().UnixMicro()
	tpHdr, _ := r.GetHeader("traceparent")
	traceID, parentSpanID, spanID, outTP := StartOrContinueTrace(tpHdr)
	w.SetHeader("traceparent", outTP)
	defer func() {
		if !strings.HasPrefix(r.Path, "/internal/") && r.Path != "/metrics" && r.Path != "/healthz" {
			c.emitter.Emit(SpanRecord{
				TraceID:      traceID,
				SpanID:       spanID,
				ParentSpanID: parentSpanID,
				Service:      "core-" + c.nodeID,
				Name:         r.Method + " " + r.Path,
				StartUs:      startUs,
				EndUs:        time.Now().UnixMicro(),
			})
		}
	}()

	p := r.Path
	switch {
	case p == "/healthz" && r.Method == "GET":
		obj := jsonx.ObjectVal()
		obj.ObjSet("status", jsonx.StringVal("ok"))
		obj.ObjSet("node_id", jsonx.StringVal(c.nodeID))
		obj.ObjSet("noise_pub", jsonx.StringVal(binx.HexEncodeLower(c.noisePub[:])))
		writeJSON(w, 200, obj)

	case p == "/metrics" && r.Method == "GET":
		c.handleMetrics(w)

	case p == "/api/docs" && r.Method == "POST":
		c.handleCreateDoc(w, r)

	case strings.HasPrefix(p, "/api/docs/") && r.Method == "GET":
		docID := strings.TrimPrefix(p, "/api/docs/")
		c.handleGetDoc(w, docID)

	case strings.HasPrefix(p, "/ws/docs/") && r.Method == "GET":
		docID := strings.TrimPrefix(p, "/ws/docs/")
		c.handleDocWS(w, r, docID)

	case p == "/api/search" && r.Method == "GET":
		c.handleSearch(w, r)

	case p == "/api/jobs" && r.Method == "POST":
		c.handleSubmitJob(w, r, outTP, traceID, spanID)

	case strings.HasPrefix(p, "/api/jobs/") && r.Method == "GET":
		jobID := strings.TrimPrefix(p, "/api/jobs/")
		c.handleGetJob(w, jobID)

	case p == "/internal/jobs/lease" && r.Method == "POST":
		c.handleInternalLease(w, r)

	case p == "/internal/jobs/ack" && r.Method == "POST":
		c.handleInternalAck(w, r)

	case p == "/internal/jobs/fail" && r.Method == "POST":
		c.handleInternalFail(w, r)

	default:
		writeErrJSON(w, 404, "not_found")
	}
}

func (c *CoreNode) handleMetrics(w *http1x.ResponseWriter) {
	w.SetHeader("Content-Type", "text/plain; version=0.0.4")
	var sb strings.Builder
	sb.WriteString("# TYPE plforge_http_requests_total counter\n")
	sb.WriteString(fmt.Sprintf("plforge_http_requests_total{service=\"core\",node=%q} %d\n", c.nodeID, c.reqsTotal.Load()))
	sb.WriteString("# TYPE plforge_docs_created_total counter\n")
	sb.WriteString(fmt.Sprintf("plforge_docs_created_total{node=%q} %d\n", c.nodeID, c.docsTotal.Load()))
	sb.WriteString("# TYPE plforge_jobs_completed_total counter\n")
	sb.WriteString(fmt.Sprintf("plforge_jobs_completed_total{node=%q} %d\n", c.nodeID, c.jobsTotal.Load()))
	sb.WriteString("# TYPE plforge_in_flight_requests gauge\n")
	sb.WriteString(fmt.Sprintf("plforge_in_flight_requests{service=\"core\",node=%q} %d\n", c.nodeID, c.inFlight.Load()))
	_ = w.WriteSimple(200, []byte(sb.String()))
}

func (c *CoreNode) handleCreateDoc(w *http1x.ResponseWriter, r *http1x.Request) {
	v, err := jsonx.Parse(r.Body, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		writeErrJSON(w, 400, "invalid_json")
		return
	}
	var docID, title, body string
	if dv, ok := v.ObjGet("id"); ok && dv.Kind == jsonx.KindString {
		docID = dv.Str
	}
	if tv, ok := v.ObjGet("title"); ok && tv.Kind == jsonx.KindString {
		title = tv.Str
	}
	if bv, ok := v.ObjGet("body"); ok && bv.Kind == jsonx.KindString {
		body = bv.Str
	}
	if docID == "" {
		docID = "doc-" + randomHex(6)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	dr, exists := c.docs.Get(docID)
	isNew := !exists
	if !exists {
		c.nextDocID++
		rep := crdtx.NewReplicaState(c.nodeID)
		if body != "" {
			rep.RGA.InsertAt(0, body, c.nodeID)
		}
		dr = &docRecord{
			DocID:   docID,
			RowID:   c.nextDocID,
			Title:   title,
			Replica: rep,
		}
		c.docs.Put(docID, dr)
		c.docOrder = append(c.docOrder, docID)
		c.docsTotal.Add(1)
	} else {
		if title != "" {
			dr.Title = title
		}
		if body != "" {
			dr.Replica.RGA = crdtx.NewRGAText()
			dr.Replica.RGA.InsertAt(0, body, c.nodeID)
		}
	}
	if err := c.persistDocLocked(dr, isNew); err != nil {
		writeErrJSON(w, 500, "sql_persist_failed")
		return
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("id", jsonx.StringVal(dr.DocID))
	obj.ObjSet("row_id", jsonx.IntVal(dr.RowID))
	obj.ObjSet("title", jsonx.StringVal(dr.Title))
	obj.ObjSet("content", jsonx.StringVal(dr.Replica.RGA.String()))
	writeJSON(w, 200, obj)
}

func (c *CoreNode) handleGetDoc(w *http1x.ResponseWriter, docID string) {
	c.mu.Lock()
	dr, ok := c.docs.Get(docID)
	if !ok {
		c.mu.Unlock()
		writeErrJSON(w, 404, "doc_not_found")
		return
	}
	rowID := dr.RowID
	title := dr.Title
	content := dr.Replica.RGA.String()
	// Also verify SQL visibility via MVCC read transaction.
	tx, err := c.txm.Begin()
	if err == nil {
		res, serr := c.txm.ExecSQL(tx, fmt.Sprintf(`SELECT title, body FROM docs WHERE id = %d`, rowID))
		if serr == nil && len(res.Rows) > 0 && len(res.Rows[0]) >= 2 {
			title = res.Rows[0][0].Str
			if res.Rows[0][1].Str != "" {
				content = res.Rows[0][1].Str
			}
		}
		_ = c.txm.Rollback(tx)
	}
	c.mu.Unlock()

	obj := jsonx.ObjectVal()
	obj.ObjSet("id", jsonx.StringVal(docID))
	obj.ObjSet("row_id", jsonx.IntVal(rowID))
	obj.ObjSet("title", jsonx.StringVal(title))
	obj.ObjSet("content", jsonx.StringVal(content))
	writeJSON(w, 200, obj)
}

func (c *CoreNode) handleDocWS(w *http1x.ResponseWriter, r *http1x.Request, docID string) {
	up, _ := r.GetHeader("Upgrade")
	key, hasKey := r.GetHeader("Sec-WebSocket-Key")
	if strings.ToLower(strings.TrimSpace(up)) != "websocket" || !hasKey {
		writeErrJSON(w, 400, "invalid_websocket_upgrade")
		return
	}
	accept := wsx.ComputeAccept(strings.TrimSpace(key))
	rawConn, cb, err := w.Hijack()
	if err != nil {
		return
	}

	c.mu.Lock()
	dr, exists := c.docs.Get(docID)
	if !exists {
		c.nextDocID++
		dr = &docRecord{
			DocID:   docID,
			RowID:   c.nextDocID,
			Title:   docID,
			Replica: crdtx.NewReplicaState(c.nodeID),
		}
		c.docs.Put(docID, dr)
		c.docOrder = append(c.docOrder, docID)
		_ = c.persistDocLocked(dr, true)
	}
	c.nextPeer++
	peer := &wsPeer{id: c.nextPeer, conn: rawConn}
	dr.Peers = append(dr.Peers, peer)
	c.mu.Unlock()

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rawConn.Write([]byte(resp)); err != nil {
		_ = rawConn.Close()
		return
	}

	defer func() {
		c.mu.Lock()
		for i, p := range dr.Peers {
			if p.id == peer.id {
				dr.Peers = append(dr.Peers[:i], dr.Peers[i+1:]...)
				break
			}
		}
		c.mu.Unlock()
		_ = rawConn.Close()
	}()

	for {
		op, data, err := readWSFrame(rawConn, cb)
		if err != nil {
			return
		}
		if op == wsx.OpClose {
			_ = writeWSFrame(rawConn, wsx.OpClose, []byte{0x03, 0xe8})
			return
		}
		if op == wsx.OpPing {
			_ = writeWSFrame(rawConn, wsx.OpPong, data)
			continue
		}
		if op != wsx.OpText && op != wsx.OpBinary {
			continue
		}

		// Parse CRDT edit operation or Delta state and merge deterministically.
		c.applyCRDTMessage(dr, peer, data)
	}
}

func (c *CoreNode) applyCRDTMessage(dr *docRecord, sender *wsPeer, msg []byte) {
	v, err := jsonx.Parse(msg, 64)
	c.mu.Lock()
	if err == nil && v.Kind == jsonx.KindObject {
		if dv, ok := v.ObjGet("delta"); ok && dv.Kind == jsonx.KindObject {
			if remote, derr := crdtx.DecodeReplicaStateJSON(dv); derr == nil {
				dr.Replica.Merge(remote)
			}
		} else {
			op := ""
			if ov, ok := v.ObjGet("op"); ok && ov.Kind == jsonx.KindString {
				op = ov.Str
			}
			txt := ""
			if tv, ok := v.ObjGet("text"); ok && tv.Kind == jsonx.KindString {
				txt = tv.Str
			}
			repID := c.nodeID
			if rv, ok := v.ObjGet("replica"); ok && rv.Kind == jsonx.KindString && rv.Str != "" {
				repID = rv.Str
			}
			pos := len(dr.Replica.RGA.String())
			if pv, ok := v.ObjGet("pos"); ok && pv.Kind == jsonx.KindNumber {
				if n, nerr := strconv.Atoi(pv.NumRaw); nerr == nil && n >= 0 {
					pos = n
				}
			}
			if op == "delete" {
				cnt := 1
				if cv, ok := v.ObjGet("count"); ok && cv.Kind == jsonx.KindNumber {
					if n, nerr := strconv.Atoi(cv.NumRaw); nerr == nil && n > 0 {
						cnt = n
					}
				}
				dr.Replica.RGA.DeleteAt(pos, cnt)
			} else if txt != "" {
				// Use deterministic replica-scoped insert; clamp pos to visible length.
				curLen := len([]rune(dr.Replica.RGA.String()))
				if pos > curLen {
					pos = curLen
				}
				dr.Replica.RGA.InsertAt(pos, txt, repID)
			}
		}
	} else if len(msg) > 0 {
		curLen := len([]rune(dr.Replica.RGA.String()))
		dr.Replica.RGA.InsertAt(curLen, string(msg), c.nodeID)
	}
	_ = c.persistDocLocked(dr, false)
	content := dr.Replica.RGA.String()
	deltaJSON := dr.Replica.EncodeDeltaJSON()
	peers := append([]*wsPeer(nil), dr.Peers...)
	c.mu.Unlock()

	out := jsonx.ObjectVal()
	out.ObjSet("doc_id", jsonx.StringVal(dr.DocID))
	out.ObjSet("content", jsonx.StringVal(content))
	out.ObjSet("state", deltaJSON)
	payload := mustJSONCompact(out)
	for _, p := range peers {
		if sender != nil && p.id == sender.id {
			continue
		}
		_ = p.sendText(payload)
	}
}

func (c *CoreNode) handleSearch(w *http1x.ResponseWriter, r *http1x.Request) {
	params, _ := pathurl.ParseQuery(r.RawQuery)
	q := ""
	for _, qp := range params {
		if qp.Key == "q" {
			q = qp.Value
			break
		}
	}
	if q == "" {
		writeErrJSON(w, 400, "missing_q")
		return
	}

	c.mu.Lock()
	ready := c.bm25Ready
	dir := c.bm25Dir
	rowToDoc := mapx.NewStringMap[*docRecord]()
	for _, dk := range c.docOrder {
		if dr, ok := c.docs.Get(dk); ok {
			rowToDoc.Put(strconv.FormatInt(dr.RowID, 10), dr)
		}
	}
	c.mu.Unlock()

	arr := make([]*jsonx.Value, 0)
	if ready {
		ir, err := bm25x.OpenIndex(dir)
		if err == nil {
			res, serr := ir.Search(q, 10, 1.2, 0.75)
			_ = ir.Close()
			if serr == nil {
				for _, hit := range res.Hits {
					ho := jsonx.ObjectVal()
					ho.ObjSet("row_id", jsonx.IntVal(int64(hit.DocID)))
					ho.ObjSet("score", jsonx.FloatVal(hit.Score))
					if dr, ok := rowToDoc.Get(strconv.FormatUint(uint64(hit.DocID), 10)); ok {
						ho.ObjSet("doc_id", jsonx.StringVal(dr.DocID))
						ho.ObjSet("title", jsonx.StringVal(dr.Title))
					}
					arr = append(arr, ho)
				}
			}
		}
	}
	resp := jsonx.ObjectVal()
	resp.ObjSet("query", jsonx.StringVal(q))
	resp.ObjSet("hits", jsonx.ArrayVal(arr))
	resp.ObjSet("total_hits", jsonx.IntVal(int64(len(arr))))
	writeJSON(w, 200, resp)
}

func (c *CoreNode) handleSubmitJob(w *http1x.ResponseWriter, r *http1x.Request, outTP, traceID, spanID string) {
	v, err := jsonx.Parse(r.Body, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		writeErrJSON(w, 400, "invalid_json")
		return
	}
	var wasmB64, wasmHex, docID, inputStr, funcName string
	if val, ok := v.ObjGet("wasm_b64"); ok && val.Kind == jsonx.KindString {
		wasmB64 = val.Str
	}
	if val, ok := v.ObjGet("wasm_hex"); ok && val.Kind == jsonx.KindString {
		wasmHex = val.Str
	}
	if wasmB64 == "" && wasmHex == "" {
		writeErrJSON(w, 400, "missing_wasm")
		return
	}
	if val, ok := v.ObjGet("doc_id"); ok && val.Kind == jsonx.KindString {
		docID = val.Str
	}
	if val, ok := v.ObjGet("input"); ok && val.Kind == jsonx.KindString {
		inputStr = val.Str
	}
	if val, ok := v.ObjGet("func"); ok && val.Kind == jsonx.KindString {
		funcName = val.Str
	}
	leaseMs := int64(1500)
	if val, ok := v.ObjGet("lease_ms"); ok && val.Kind == jsonx.KindNumber {
		if n, nerr := strconv.ParseInt(val.NumRaw, 10, 64); nerr == nil && n > 100 {
			leaseMs = n
		}
	}
	fuel := int64(100000)
	if val, ok := v.ObjGet("fuel"); ok && val.Kind == jsonx.KindNumber {
		if n, nerr := strconv.ParseInt(val.NumRaw, 10, 64); nerr == nil && n > 0 {
			fuel = n
		}
	}

	payloadObj := jsonx.ObjectVal()
	if wasmB64 != "" {
		payloadObj.ObjSet("wasm_b64", jsonx.StringVal(wasmB64))
	}
	if wasmHex != "" {
		payloadObj.ObjSet("wasm_hex", jsonx.StringVal(wasmHex))
	}
	payloadObj.ObjSet("doc_id", jsonx.StringVal(docID))
	payloadObj.ObjSet("input", jsonx.StringVal(inputStr))
	payloadObj.ObjSet("func", jsonx.StringVal(funcName))
	payloadObj.ObjSet("fuel", jsonx.IntVal(fuel))
	payloadObj.ObjSet("traceparent", jsonx.StringVal(outTP))

	job, _, err := c.broker.Enqueue("wasm", string(mustJSONCompact(payloadObj)), 0, 0, leaseMs, 3, 50, "")
	if err != nil {
		writeErrJSON(w, 500, "enqueue_failed")
		return
	}
	c.mu.Lock()
	c.jobsMeta.Put(job.ID, &jobOutcome{
		JobID:      job.ID,
		DocID:      docID,
		State:      string(job.State),
		TraceID:    traceID,
		ParentSpan: spanID,
	})
	c.mu.Unlock()

	resp := jsonx.ObjectVal()
	resp.ObjSet("id", jsonx.StringVal(job.ID))
	resp.ObjSet("state", jsonx.StringVal(string(job.State)))
	writeJSON(w, 200, resp)
}

func (c *CoreNode) handleGetJob(w *http1x.ResponseWriter, jobID string) {
	c.mu.Lock()
	meta, hasMeta := c.jobsMeta.Get(jobID)
	var metaCopy jobOutcome
	if hasMeta {
		metaCopy = *meta
	}
	c.mu.Unlock()

	job, ok := c.broker.GetJob(jobID)
	if !ok && !hasMeta {
		writeErrJSON(w, 404, "job_not_found")
		return
	}
	state := metaCopy.State
	attempts := 0
	lastErr := metaCopy.Error
	if ok && job != nil {
		attempts = job.Attempts
		if metaCopy.State != "failed" && metaCopy.State != "completed" {
			state = string(job.State)
		}
		if lastErr == "" {
			lastErr = job.LastError
		}
	}
	// Also query MVCC SQL for persisted job output
	sqlOut := metaCopy.Output
	tx, err := c.txm.Begin()
	if err == nil {
		res, serr := c.txm.ExecSQL(tx, fmt.Sprintf(`SELECT status, output, err_msg FROM job_results WHERE job_key = '%s'`, escapeSQLString(jobID)))
		if serr == nil && len(res.Rows) > 0 && len(res.Rows[0]) >= 3 {
			state = res.Rows[0][0].Str
			sqlOut = res.Rows[0][1].Str
			if res.Rows[0][2].Str != "" {
				lastErr = res.Rows[0][2].Str
			}
		}
		_ = c.txm.Rollback(tx)
	}

	resp := jsonx.ObjectVal()
	resp.ObjSet("id", jsonx.StringVal(jobID))
	resp.ObjSet("state", jsonx.StringVal(state))
	resp.ObjSet("output", jsonx.StringVal(sqlOut))
	resp.ObjSet("error", jsonx.StringVal(lastErr))
	resp.ObjSet("attempts", jsonx.IntVal(int64(attempts)))
	writeJSON(w, 200, resp)
}

func (c *CoreNode) handleInternalLease(w *http1x.ResponseWriter, r *http1x.Request) {
	v, err := jsonx.Parse(r.Body, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		writeErrJSON(w, 400, "invalid_json")
		return
	}
	workerID := "worker"
	if wv, ok := v.ObjGet("worker_id"); ok && wv.Kind == jsonx.KindString && wv.Str != "" {
		workerID = wv.Str
	}
	leaseMs := int64(0)
	if lv, ok := v.ObjGet("lease_ms"); ok && lv.Kind == jsonx.KindNumber {
		if n, nerr := strconv.ParseInt(lv.NumRaw, 10, 64); nerr == nil && n > 0 {
			leaseMs = n
		}
	}
	lease, ok, err := c.broker.LeaseNext("wasm", workerID, leaseMs)
	if err != nil {
		writeErrJSON(w, 500, err.Error())
		return
	}
	if !ok || lease == nil {
		_ = w.WriteSimple(204, nil)
		return
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("job_id", jsonx.StringVal(lease.JobID))
	obj.ObjSet("lease_token", jsonx.StringVal(lease.LeaseToken))
	obj.ObjSet("payload", jsonx.StringVal(lease.PayloadJSON))
	obj.ObjSet("attempt", jsonx.IntVal(int64(lease.Attempt)))
	writeJSON(w, 200, obj)
}

func (c *CoreNode) persistJobResultSQL(jobID, status, output, errMsg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextDocID++
	rowID := c.nextDocID + 100000
	tx, err := c.txm.Begin()
	if err != nil {
		return
	}
	sqlText := fmt.Sprintf(`INSERT INTO job_results VALUES (%d, '%s', '%s', '%s', '%s')`,
		rowID, escapeSQLString(jobID), escapeSQLString(status), escapeSQLString(output), escapeSQLString(errMsg))
	if _, err := c.txm.ExecSQL(tx, sqlText); err != nil {
		_ = c.txm.Rollback(tx)
		return
	}
	_ = c.txm.Commit(tx)
}

func (c *CoreNode) handleInternalAck(w *http1x.ResponseWriter, r *http1x.Request) {
	v, err := jsonx.Parse(r.Body, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		writeErrJSON(w, 400, "invalid_json")
		return
	}
	var jobID, token, output string
	if jv, ok := v.ObjGet("job_id"); ok && jv.Kind == jsonx.KindString {
		jobID = jv.Str
	}
	if tv, ok := v.ObjGet("lease_token"); ok && tv.Kind == jsonx.KindString {
		token = tv.Str
	}
	if ov, ok := v.ObjGet("output"); ok && ov.Kind == jsonx.KindString {
		output = ov.Str
	}
	okLease, err := c.broker.Ack(jobID, token)
	if err != nil {
		writeErrJSON(w, 500, err.Error())
		return
	}
	if !okLease {
		writeErrJSON(w, 409, "stale_lease_token")
		return
	}
	c.jobsTotal.Add(1)
	c.persistJobResultSQL(jobID, "completed", output, "")
	c.mu.Lock()
	if meta, exists := c.jobsMeta.Get(jobID); exists {
		meta.State = "completed"
		meta.Output = output
	} else {
		c.jobsMeta.Put(jobID, &jobOutcome{JobID: jobID, State: "completed", Output: output})
	}
	c.mu.Unlock()

	obj := jsonx.ObjectVal()
	obj.ObjSet("ok", jsonx.BoolVal(true))
	writeJSON(w, 200, obj)
}

func (c *CoreNode) handleInternalFail(w *http1x.ResponseWriter, r *http1x.Request) {
	v, err := jsonx.Parse(r.Body, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		writeErrJSON(w, 400, "invalid_json")
		return
	}
	var jobID, token, errMsg string
	if jv, ok := v.ObjGet("job_id"); ok && jv.Kind == jsonx.KindString {
		jobID = jv.Str
	}
	if tv, ok := v.ObjGet("lease_token"); ok && tv.Kind == jsonx.KindString {
		token = tv.Str
	}
	if ev, ok := v.ObjGet("error"); ok && ev.Kind == jsonx.KindString {
		errMsg = ev.Str
	}
	// Ack lease in broker so the deterministic Wasm trap is NOT infinitely retried, and record failed in SQL.
	okLease, err := c.broker.Ack(jobID, token)
	if err != nil {
		writeErrJSON(w, 500, err.Error())
		return
	}
	if !okLease {
		writeErrJSON(w, 409, "stale_lease_token")
		return
	}
	c.persistJobResultSQL(jobID, "failed", "", errMsg)
	c.mu.Lock()
	if meta, exists := c.jobsMeta.Get(jobID); exists {
		meta.State = "failed"
		meta.Error = errMsg
	} else {
		c.jobsMeta.Put(jobID, &jobOutcome{JobID: jobID, State: "failed", Error: errMsg})
	}
	c.mu.Unlock()

	obj := jsonx.ObjectVal()
	obj.ObjSet("ok", jsonx.BoolVal(true))
	writeJSON(w, 200, obj)
}

// StartCore boots a PlForge Core API node until stdin EOF or SIGINT/SIGTERM.
func StartCore(listenAddr, dataDir, nodeID, obsURL, noiseHex string, stdin io.Reader, stdout, stderr io.Writer) int {
	cn, err := NewCoreNode(nodeID, dataDir, obsURL, noiseHex)
	if err != nil {
		fmt.Fprintf(stderr, "plforge core: init failed: %v\n", err)
		return 1
	}
	return runHTTPWithGracefulDrain(listenAddr, "core", cn.httpSrv, cn.Drain, stdin, stdout, stderr)
}

// Minimal RFC 6455 frame reader/writer reusing http1x.ConnBuffer and cborx endian helpers.
func readWSFrame(conn net.Conn, cb *http1x.ConnBuffer) (byte, []byte, error) {
	readExact := func(n int) ([]byte, error) {
		buf := make([]byte, n)
		got := 0
		for got < n {
			k, err := cb.Read(buf[got:])
			if k > 0 {
				got += k
			}
			if err != nil && got < n {
				return nil, err
			}
		}
		return buf, nil
	}
	hdr, err := readExact(2)
	if err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	plen := uint64(hdr[1] & 0x7F)
	switch plen {
	case 126:
		b, err := readExact(2)
		if err != nil {
			return 0, nil, err
		}
		plen = uint64(cborx.ReadBE16(b))
	case 127:
		b, err := readExact(8)
		if err != nil {
			return 0, nil, err
		}
		plen = cborx.ReadBE64(b)
	}
	if plen > 8*1024*1024 {
		return 0, nil, fmt.Errorf("ws frame too large: %d", plen)
	}
	var mask [4]byte
	if masked {
		mb, err := readExact(4)
		if err != nil {
			return 0, nil, err
		}
		copy(mask[:], mb)
	}
	payload, err := readExact(int(plen))
	if err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	_ = conn
	return op, payload, nil
}

func writeWSFrame(w io.Writer, opcode byte, payload []byte) error {
	n := len(payload)
	hdrLen := 2
	if n >= 126 && n <= 65535 {
		hdrLen += 2
	} else if n > 65535 {
		hdrLen += 8
	}
	out := make([]byte, hdrLen+n)
	out[0] = 0x80 | (opcode & 0x0F)
	switch {
	case n < 126:
		out[1] = byte(n)
	case n <= 65535:
		out[1] = 126
		cborx.WriteBE16(out[2:4], uint16(n))
	default:
		out[1] = 127
		cborx.WriteBE64(out[2:10], uint64(n))
	}
	copy(out[hdrLen:], payload)
	_, err := w.Write(out)
	return err
}

var (
	_ = coreio.NewBufReader
	_ = sqlx.TypeNull
)
