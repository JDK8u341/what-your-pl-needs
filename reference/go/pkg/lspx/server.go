package lspx

import (
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cstlintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonrpcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

const CodeRequestCancelled = -32800

// Config configures an LSP server instance.
type Config struct {
	SlowTestDelayMs int64
	RootDir         string
}

type lspSession struct {
	ws        *Workspace
	cfg       Config
	writeMu   sync.Mutex
	w         io.Writer
	stateMu   sync.Mutex
	shutDown  bool
	exited    bool
	exitCode  int
	inFlight  *mapx.Map[string, chan struct{}]
	wg        sync.WaitGroup
}

func newLSPSession(w io.Writer, cfg Config) *lspSession {
	return &lspSession{
		ws:       NewWorkspace(cfg.RootDir),
		cfg:      cfg,
		w:        w,
		inFlight: mapx.NewStringMap[chan struct{}](),
	}
}

func (s *lspSession) sendJSON(v *jsonx.Value) {
	raw, err := jsonx.EncodeCompact(v)
	if err != nil {
		return
	}
	s.writeMu.Lock()
	_ = jsonrpcx.WriteFrame(s.w, raw)
	s.writeMu.Unlock()
}

func (s *lspSession) sendResult(id *jsonx.Value, res *jsonx.Value) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("jsonrpc", jsonx.StringVal("2.0"))
	obj.ObjSet("id", id)
	if res == nil {
		res = jsonx.Null()
	}
	obj.ObjSet("result", res)
	s.sendJSON(obj)
}

func (s *lspSession) sendError(id *jsonx.Value, code int, msg string) {
	errObj := jsonx.ObjectVal()
	errObj.ObjSet("code", jsonx.IntVal(int64(code)))
	errObj.ObjSet("message", jsonx.StringVal(msg))
	obj := jsonx.ObjectVal()
	obj.ObjSet("jsonrpc", jsonx.StringVal("2.0"))
	if id != nil {
		obj.ObjSet("id", id)
	} else {
		obj.ObjSet("id", jsonx.Null())
	}
	obj.ObjSet("error", errObj)
	s.sendJSON(obj)
}

func (s *lspSession) sendNotification(method string, params *jsonx.Value) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("jsonrpc", jsonx.StringVal("2.0"))
	obj.ObjSet("method", jsonx.StringVal(method))
	obj.ObjSet("params", params)
	s.sendJSON(obj)
}

func (s *lspSession) publishDiagnostics(uri string, diags []LSPDiag) {
	arr := make([]*jsonx.Value, len(diags))
	for i, d := range diags {
		do := jsonx.ObjectVal()
		do.ObjSet("range", rangeToJSON(d.Range))
		do.ObjSet("severity", jsonx.IntVal(int64(d.Severity)))
		do.ObjSet("code", jsonx.StringVal(d.Code))
		do.ObjSet("source", jsonx.StringVal("miniml"))
		do.ObjSet("message", jsonx.StringVal(d.Message))
		arr[i] = do
	}
	p := jsonx.ObjectVal()
	p.ObjSet("uri", jsonx.StringVal(uri))
	p.ObjSet("diagnostics", jsonx.ArrayVal(arr))
	s.sendNotification("textDocument/publishDiagnostics", p)
}

func idKey(id *jsonx.Value) string {
	if id == nil {
		return ""
	}
	b, err := jsonx.EncodeCompact(id)
	if err != nil {
		return ""
	}
	return string(b)
}

func (s *lspSession) runStream(r io.Reader) int {
	for {
		frame, err := jsonrpcx.ReadFrame(r, jsonrpcx.DefaultMaxFrameBytes)
		if err != nil {
			if err == io.EOF {
				break
			}
			return 1
		}
		v, perr := jsonx.Parse(frame, jsonx.DefaultMaxDepth)
		if perr != nil || v.Kind != jsonx.KindObject {
			s.sendError(nil, jsonrpcx.CodeParseError, "parse error")
			continue
		}
		methodV, _ := v.ObjGet("method")
		method := ""
		if methodV != nil {
			method = methodV.Str
		}
		params, _ := v.ObjGet("params")
		id, hasID := v.ObjGet("id")

		if method == "$/cancelRequest" {
			if params != nil {
				if cid, ok := params.ObjGet("id"); ok {
					k := idKey(cid)
					s.stateMu.Lock()
					if ch, okC := s.inFlight.Get(k); okC {
						select {
						case <-ch:
						default:
							close(ch)
						}
					}
					s.stateMu.Unlock()
				}
			}
			continue
		}

		if method == "exit" {
			s.stateMu.Lock()
			code := 1
			if s.shutDown {
				code = 0
			}
			s.exited = true
			s.exitCode = code
			s.stateMu.Unlock()
			s.wg.Wait()
			return code
		}

		s.stateMu.Lock()
		isShut := s.shutDown
		s.stateMu.Unlock()
		if isShut && hasID {
			s.sendError(id, jsonrpcx.CodeInvalidRequest, "server is shutting down")
			continue
		}

		switch method {
		case "initialize":
			s.handleInitialize(id)
		case "initialized":
			// notification
		case "shutdown":
			s.wg.Wait()
			s.stateMu.Lock()
			s.shutDown = true
			s.stateMu.Unlock()
			s.sendResult(id, jsonx.Null())
		case "textDocument/didOpen":
			s.handleDidOpen(params)
		case "textDocument/didChange":
			s.handleDidChange(params)
		case "textDocument/didClose":
			s.handleDidClose(params)
		case "textDocument/hover", "textDocument/definition", "textDocument/completion", "textDocument/formatting":
			if !hasID {
				continue
			}
			k := idKey(id)
			cancelCh := make(chan struct{})
			s.stateMu.Lock()
			s.inFlight.Put(k, cancelCh)
			s.stateMu.Unlock()
			s.wg.Add(1)
			go func(m string, reqID *jsonx.Value, p *jsonx.Value, key string, cch chan struct{}) {
				defer s.wg.Done()
				defer func() {
					s.stateMu.Lock()
					s.inFlight.Delete(key)
					s.stateMu.Unlock()
				}()
				if s.cfg.SlowTestDelayMs > 0 {
					t := time.NewTimer(time.Duration(s.cfg.SlowTestDelayMs) * time.Millisecond)
					select {
					case <-cch:
						t.Stop()
						s.sendError(reqID, CodeRequestCancelled, "RequestCancelled")
						return
					case <-t.C:
					}
				} else {
					select {
					case <-cch:
						s.sendError(reqID, CodeRequestCancelled, "RequestCancelled")
						return
					default:
					}
				}
				switch m {
				case "textDocument/hover":
					s.handleHover(reqID, p)
				case "textDocument/definition":
					s.handleDefinition(reqID, p)
				case "textDocument/completion":
					s.handleCompletion(reqID, p)
				case "textDocument/formatting":
					s.handleFormatting(reqID, p)
				}
			}(method, id, params, k, cancelCh)
		default:
			if hasID {
				s.sendError(id, jsonrpcx.CodeMethodNotFound, "method not found: "+method)
			}
		}
	}

	s.wg.Wait()
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.exited {
		return s.exitCode
	}
	return 0
}

func (s *lspSession) handleInitialize(id *jsonx.Value) {
	caps := jsonx.ObjectVal()
	caps.ObjSet("positionEncoding", jsonx.StringVal("utf-16"))
	caps.ObjSet("textDocumentSync", jsonx.IntVal(2)) // Incremental
	caps.ObjSet("hoverProvider", jsonx.BoolVal(true))
	caps.ObjSet("definitionProvider", jsonx.BoolVal(true))
	caps.ObjSet("documentFormattingProvider", jsonx.BoolVal(true))
	comp := jsonx.ObjectVal()
	comp.ObjSet("triggerCharacters", jsonx.ArrayVal([]*jsonx.Value{jsonx.StringVal(".")}))
	caps.ObjSet("completionProvider", comp)

	res := jsonx.ObjectVal()
	res.ObjSet("capabilities", caps)
	s.sendResult(id, res)
}

func (s *lspSession) handleDidOpen(params *jsonx.Value) {
	if params == nil {
		return
	}
	td, ok := params.ObjGet("textDocument")
	if !ok {
		return
	}
	uriV, _ := td.ObjGet("uri")
	txtV, _ := td.ObjGet("text")
	verV, _ := td.ObjGet("version")
	var ver int64
	if verV != nil {
		ver, _ = coreio.ParseInt64(verV.NumRaw)
	}
	diags, _ := s.ws.OpenDoc(uriV.Str, txtV.Str, ver)
	s.publishDiagnostics(uriV.Str, diags)
}

func (s *lspSession) handleDidChange(params *jsonx.Value) {
	if params == nil {
		return
	}
	td, ok := params.ObjGet("textDocument")
	if !ok {
		return
	}
	uriV, _ := td.ObjGet("uri")
	verV, _ := td.ObjGet("version")
	var ver int64
	if verV != nil {
		ver, _ = coreio.ParseInt64(verV.NumRaw)
	}
	ccV, ok := params.ObjGet("contentChanges")
	if !ok || ccV.Kind != jsonx.KindArray {
		return
	}
	var changes []ContentChange
	for _, el := range ccV.Arr {
		txtV, _ := el.ObjGet("text")
		ch := ContentChange{Text: txtV.Str}
		if rngV, hasR := el.ObjGet("range"); hasR && rngV.Kind == jsonx.KindObject {
			ch.HasRange = true
			ch.Range = parseRangeJSON(rngV)
		}
		changes = append(changes, ch)
	}
	diags, err := s.ws.ApplyIncrementalChange(uriV.Str, ver, changes)
	if err == nil {
		s.publishDiagnostics(uriV.Str, diags)
	}
}

func (s *lspSession) handleDidClose(params *jsonx.Value) {
	if params == nil {
		return
	}
	td, ok := params.ObjGet("textDocument")
	if !ok {
		return
	}
	uriV, _ := td.ObjGet("uri")
	s.ws.CloseDoc(uriV.Str)
	s.publishDiagnostics(uriV.Str, nil)
}

func (s *lspSession) handleHover(id *jsonx.Value, params *jsonx.Value) {
	uri, pos := parseTDPos(params)
	md, ok := s.ws.Hover(uri, pos)
	if !ok {
		s.sendResult(id, jsonx.Null())
		return
	}
	contents := jsonx.ObjectVal()
	contents.ObjSet("kind", jsonx.StringVal("markdown"))
	contents.ObjSet("value", jsonx.StringVal(md))
	res := jsonx.ObjectVal()
	res.ObjSet("contents", contents)
	s.sendResult(id, res)
}

func (s *lspSession) handleDefinition(id *jsonx.Value, params *jsonx.Value) {
	uri, pos := parseTDPos(params)
	loc, ok := s.ws.Definition(uri, pos)
	if !ok {
		s.sendResult(id, jsonx.Null())
		return
	}
	res := jsonx.ObjectVal()
	res.ObjSet("uri", jsonx.StringVal(loc.URI))
	res.ObjSet("range", rangeToJSON(loc.Range))
	s.sendResult(id, res)
}

func (s *lspSession) handleCompletion(id *jsonx.Value, params *jsonx.Value) {
	uri, pos := parseTDPos(params)
	items := s.ws.Complete(uri, pos)
	arr := make([]*jsonx.Value, len(items))
	for i, it := range items {
		o := jsonx.ObjectVal()
		o.ObjSet("label", jsonx.StringVal(it.Label))
		o.ObjSet("kind", jsonx.IntVal(int64(it.Kind)))
		o.ObjSet("detail", jsonx.StringVal(it.Detail))
		arr[i] = o
	}
	res := jsonx.ObjectVal()
	res.ObjSet("isIncomplete", jsonx.BoolVal(false))
	res.ObjSet("items", jsonx.ArrayVal(arr))
	s.sendResult(id, res)
}

func (s *lspSession) handleFormatting(id *jsonx.Value, params *jsonx.Value) {
	if params == nil {
		s.sendResult(id, jsonx.ArrayVal(nil))
		return
	}
	td, ok := params.ObjGet("textDocument")
	if !ok {
		s.sendResult(id, jsonx.ArrayVal(nil))
		return
	}
	uriV, _ := td.ObjGet("uri")
	txt, ok := s.ws.DocText(uriV.Str)
	if !ok {
		s.sendResult(id, jsonx.ArrayVal(nil))
		return
	}
	width := 80
	if opts, okO := params.ObjGet("options"); okO {
		_ = opts
	}
	fmted, err := cstlintx.FormatSource(txt, width)
	if err != nil {
		s.sendResult(id, jsonx.ArrayVal(nil))
		return
	}
	endPos := UTF8ToUTF16Pos(txt, len(txt))
	edit := jsonx.ObjectVal()
	edit.ObjSet("range", rangeToJSON(UTF16Range{Start: UTF16Pos{0, 0}, End: endPos}))
	edit.ObjSet("newText", jsonx.StringVal(fmted))
	s.sendResult(id, jsonx.ArrayVal([]*jsonx.Value{edit}))
}

func parseTDPos(params *jsonx.Value) (string, UTF16Pos) {
	if params == nil {
		return "", UTF16Pos{}
	}
	td, _ := params.ObjGet("textDocument")
	uri := ""
	if td != nil {
		if u, ok := td.ObjGet("uri"); ok {
			uri = u.Str
		}
	}
	pV, _ := params.ObjGet("position")
	return uri, parsePosJSON(pV)
}

func parsePosJSON(v *jsonx.Value) UTF16Pos {
	if v == nil || v.Kind != jsonx.KindObject {
		return UTF16Pos{}
	}
	lv, _ := v.ObjGet("line")
	cv, _ := v.ObjGet("character")
	var l, c int64
	if lv != nil {
		l, _ = coreio.ParseInt64(lv.NumRaw)
	}
	if cv != nil {
		c, _ = coreio.ParseInt64(cv.NumRaw)
	}
	return UTF16Pos{Line: int(l), Character: int(c)}
}

func parseRangeJSON(v *jsonx.Value) UTF16Range {
	sV, _ := v.ObjGet("start")
	eV, _ := v.ObjGet("end")
	return UTF16Range{Start: parsePosJSON(sV), End: parsePosJSON(eV)}
}

func posToJSON(p UTF16Pos) *jsonx.Value {
	o := jsonx.ObjectVal()
	o.ObjSet("line", jsonx.IntVal(int64(p.Line)))
	o.ObjSet("character", jsonx.IntVal(int64(p.Character)))
	return o
}

func rangeToJSON(r UTF16Range) *jsonx.Value {
	o := jsonx.ObjectVal()
	o.ObjSet("start", posToJSON(r.Start))
	o.ObjSet("end", posToJSON(r.End))
	return o
}

// ServeLSP runs the LSP 3.17 server over stdio streams.
func ServeLSP(stdin io.Reader, stdout io.Writer, cfg Config) int {
	sess := newLSPSession(stdout, cfg)
	return sess.runStream(stdin)
}

// CLI executes the lsp-server command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	useStdio := true
	listenAddr := ""
	var slowMs int64

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--stdio":
			useStdio = true
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "lsp-server: --listen requires an address\n")
				return 2
			}
			i++
			listenAddr = args[i]
			useStdio = false
		case "--slow-test-delay-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "lsp-server: --slow-test-delay-ms requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "lsp-server: invalid --slow-test-delay-ms\n")
				return 2
			}
			slowMs = v
		default:
			if strings.HasPrefix(a, "-") {
				_, _ = io.WriteString(stderr, "lsp-server: unknown flag: "+a+"\n")
				return 2
			}
		}
	}

	cfg := Config{SlowTestDelayMs: slowMs}
	if useStdio || listenAddr == "" {
		return ServeLSP(stdin, stdout, cfg)
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "lsp-server: listen failed: "+err.Error()+"\n")
		return 1
	}
	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	var closing atomic.Bool
	var wg sync.WaitGroup
	go http1x.WaitGracefulShutdown(stdin, func() {
		closing.Store(true)
		_ = ln.Close()
	})

	for {
		conn, err := ln.Accept()
		if err != nil {
			if closing.Load() {
				break
			}
			return 1
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer c.Close()
			sess := newLSPSession(c, cfg)
			_ = sess.runStream(c)
		}(conn)
	}
	wg.Wait()
	return 0
}
