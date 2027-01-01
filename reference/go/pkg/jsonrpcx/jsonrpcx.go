package jsonrpcx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/buildx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/procx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

const (
	DefaultMaxFrameBytes = 16 * 1024 * 1024

	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ErrorObj represents a JSON-RPC 2.0 error object.
type ErrorObj struct {
	Code    int
	Message string
	Data    *jsonx.Value
}

// Request represents a parsed JSON-RPC 2.0 request or notification.
type Request struct {
	Method string
	Params *jsonx.Value
	ID     *jsonx.Value
	HasID  bool
}

// Response represents a JSON-RPC 2.0 response.
type Response struct {
	Result *jsonx.Value
	Error  *ErrorObj
	ID     *jsonx.Value
}

// Handler processes a single JSON-RPC method invocation.
type Handler func(params *jsonx.Value) (*jsonx.Value, *ErrorObj)

type flusher interface {
	Flush() error
}

// ReadFrame reads a single Content-Length framed UTF-8 JSON message from r without
// reading ahead past the frame boundary (safe under 1-byte drips and coalesced frames).
// Returns (nil, io.EOF) strictly when EOF occurs cleanly at the boundary before any header byte.
func ReadFrame(r io.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFrameBytes
	}

	var one [1]byte
	var lineBuf []byte
	seenAnyByte := false
	contentLen := -1

	for {
		n, err := r.Read(one[:])
		if n > 0 {
			seenAnyByte = true
			b := one[0]
			if b == '\n' {
				if len(lineBuf) == 0 || lineBuf[len(lineBuf)-1] != '\r' {
					return nil, errors.New("jsonrpcx: header line missing CR before LF")
				}
				line := string(lineBuf[:len(lineBuf)-1])
				lineBuf = lineBuf[:0]
				if line == "" {
					break
				}
				colon := strings.IndexByte(line, ':')
				if colon <= 0 {
					return nil, errors.New("jsonrpcx: malformed header line")
				}
				name := coreio.ToLowerASCII(strings.TrimSpace(line[:colon]))
				val := strings.TrimSpace(line[colon+1:])
				if name == "content-length" {
					parsed, ok := coreio.ParseInt64(val)
					if !ok || parsed < 0 || parsed > int64(maxBytes) {
						return nil, errors.New("jsonrpcx: invalid or oversized Content-Length")
					}
					contentLen = int(parsed)
				}
			} else {
				if len(lineBuf) >= 8192 {
					return nil, errors.New("jsonrpcx: header line too long")
				}
				lineBuf = append(lineBuf, b)
			}
			continue
		}
		if err == io.EOF {
			if !seenAnyByte {
				return nil, io.EOF
			}
			return nil, errors.New("jsonrpcx: truncated header at EOF")
		}
		if err != nil {
			return nil, err
		}
	}

	if contentLen < 0 || contentLen > maxBytes {
		return nil, errors.New("jsonrpcx: missing or invalid Content-Length")
	}

	body := make([]byte, contentLen)
	if contentLen > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, errors.New("jsonrpcx: truncated body at EOF")
		}
	}
	return body, nil
}

// WriteFrame writes payload with exact UTF-8 byte Content-Length header and flushes if supported.
func WriteFrame(w io.Writer, payload []byte) error {
	hdr := "Content-Length: " + coreio.FormatIntDecimal(int64(len(payload))) + "\r\n\r\n"
	frame := make([]byte, 0, len(hdr)+len(payload))
	frame = append(frame, hdr...)
	frame = append(frame, payload...)
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if n > 0 {
			frame = frame[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	if f, ok := w.(flusher); ok {
		return f.Flush()
	}
	return nil
}

// Server is a transport-agnostic JSON-RPC 2.0 dispatcher over Content-Length streams.
type Server struct {
	handlers       *mapx.Map[string, Handler]
	MaxFrameBytes  int
	shutdownSignal bool
}

// NewServer creates an empty JSON-RPC 2.0 Server.
func NewServer(maxFrameBytes int) *Server {
	if maxFrameBytes <= 0 {
		maxFrameBytes = DefaultMaxFrameBytes
	}
	return &Server{
		handlers:      mapx.NewStringMap[Handler](),
		MaxFrameBytes: maxFrameBytes,
	}
}

// Register binds a JSON-RPC method name to fn.
func (s *Server) Register(method string, fn Handler) {
	s.handlers.Put(method, fn)
}

// RequestShutdown marks the server to exit cleanly after sending the current response.
func (s *Server) RequestShutdown() {
	s.shutdownSignal = true
}

func makeErrorResponse(id *jsonx.Value, code int, msg string) *jsonx.Value {
	if id == nil {
		id = jsonx.Null()
	}
	errObj := jsonx.ObjectVal()
	errObj.ObjSet("code", jsonx.IntVal(int64(code)))
	errObj.ObjSet("message", jsonx.StringVal(msg))
	resp := jsonx.ObjectVal()
	resp.ObjSet("jsonrpc", jsonx.StringVal("2.0"))
	resp.ObjSet("error", errObj)
	resp.ObjSet("id", id)
	return resp
}

func makeResultResponse(id *jsonx.Value, result *jsonx.Value) *jsonx.Value {
	if result == nil {
		result = jsonx.Null()
	}
	resp := jsonx.ObjectVal()
	resp.ObjSet("jsonrpc", jsonx.StringVal("2.0"))
	resp.ObjSet("result", result)
	resp.ObjSet("id", id)
	return resp
}

func isValidID(v *jsonx.Value) bool {
	if v == nil {
		return false
	}
	return v.Kind == jsonx.KindString || v.Kind == jsonx.KindNumber || v.Kind == jsonx.KindNull
}

func (s *Server) dispatchOne(v *jsonx.Value) *jsonx.Value {
	if v == nil || v.Kind != jsonx.KindObject {
		return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request")
	}

	idVal, hasID := v.ObjGet("id")
	if hasID && !isValidID(idVal) {
		return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request: invalid id")
	}

	verV, okVer := v.ObjGet("jsonrpc")
	if !okVer || verV.Kind != jsonx.KindString || verV.Str != "2.0" {
		if !hasID {
			return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request")
		}
		return makeErrorResponse(idVal, CodeInvalidRequest, "Invalid Request")
	}

	methV, okMeth := v.ObjGet("method")
	if !okMeth || methV.Kind != jsonx.KindString || methV.Str == "" {
		if !hasID {
			return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request")
		}
		return makeErrorResponse(idVal, CodeInvalidRequest, "Invalid Request")
	}

	var params *jsonx.Value
	if pV, okP := v.ObjGet("params"); okP {
		if pV.Kind != jsonx.KindObject && pV.Kind != jsonx.KindArray {
			if !hasID {
				return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request")
			}
			return makeErrorResponse(idVal, CodeInvalidRequest, "Invalid Request: params must be object or array")
		}
		params = pV
	}

	fn, found := s.handlers.Get(methV.Str)
	if !found {
		if !hasID {
			return nil
		}
		return makeErrorResponse(idVal, CodeMethodNotFound, "Method not found")
	}

	res, rpcErr := fn(params)
	if !hasID {
		return nil
	}
	if rpcErr != nil {
		return makeErrorResponse(idVal, rpcErr.Code, rpcErr.Message)
	}
	return makeResultResponse(idVal, res)
}

// DispatchMessage parses and executes one raw UTF-8 JSON message, returning nil if zero bytes should be sent.
func (s *Server) DispatchMessage(raw []byte) *jsonx.Value {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil {
		return makeErrorResponse(jsonx.Null(), CodeParseError, "Parse error")
	}
	if v.Kind == jsonx.KindArray {
		if len(v.Arr) == 0 {
			return makeErrorResponse(jsonx.Null(), CodeInvalidRequest, "Invalid Request: empty batch")
		}
		out := make([]*jsonx.Value, 0, len(v.Arr))
		for _, elem := range v.Arr {
			if resp := s.dispatchOne(elem); resp != nil {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return jsonx.ArrayVal(out)
	}
	return s.dispatchOne(v)
}

// Serve loops reading framed JSON-RPC 2.0 requests from r and writing framed responses to w.
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	_ = logx.LevelInfo
	_ = clispec.FlagSpec{}
	var tmp []int
	sortx.SortStable(tmp, func(a, b int) int { return a - b })

	for {
		frame, err := ReadFrame(r, s.MaxFrameBytes)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		respVal := s.DispatchMessage(frame)
		if respVal != nil {
			payload, jerr := jsonx.EncodeCanonicalJCS(respVal)
			if jerr != nil {
				return jerr
			}
			if werr := WriteFrame(w, payload); werr != nil {
				return werr
			}
		}
		if s.shutdownSignal {
			return nil
		}
	}
}

func extractKeyParam(params *jsonx.Value) (string, bool) {
	if params == nil {
		return "", false
	}
	if params.Kind == jsonx.KindObject {
		kv, ok := params.ObjGet("key")
		if !ok || kv.Kind != jsonx.KindString {
			return "", false
		}
		return kv.Str, true
	}
	if params.Kind == jsonx.KindArray && len(params.Arr) == 1 && params.Arr[0].Kind == jsonx.KindString {
		return params.Arr[0].Str, true
	}
	return "", false
}

func extractKeyValParams(params *jsonx.Value) (string, string, bool) {
	if params == nil {
		return "", "", false
	}
	if params.Kind == jsonx.KindObject {
		kv, ok1 := params.ObjGet("key")
		vv, ok2 := params.ObjGet("value")
		if !ok1 || !ok2 || kv.Kind != jsonx.KindString || vv.Kind != jsonx.KindString {
			return "", "", false
		}
		return kv.Str, vv.Str, true
	}
	if params.Kind == jsonx.KindArray && len(params.Arr) == 2 &&
		params.Arr[0].Kind == jsonx.KindString && params.Arr[1].Kind == jsonx.KindString {
		return params.Arr[0].Str, params.Arr[1].Str, true
	}
	return "", "", false
}

// RegisterWALHandlers binds rpc.echo, rpc.shutdown, and kv.* handlers backed by db.
func RegisterWALHandlers(srv *Server, db *walx.DB) {
	srv.Register("rpc.echo", func(params *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		if params == nil {
			return jsonx.Null(), nil
		}
		return params, nil
	})
	srv.Register("rpc.shutdown", func(_ *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		srv.RequestShutdown()
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})
	srv.Register("kv.put", func(params *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		k, v, ok := extractKeyValParams(params)
		if !ok {
			return nil, &ErrorObj{Code: CodeInvalidParams, Message: "Invalid params: expected key and value strings"}
		}
		if err := db.Put(k, []byte(v), true); err != nil {
			return nil, &ErrorObj{Code: CodeInternalError, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})
	srv.Register("kv.get", func(params *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		k, ok := extractKeyParam(params)
		if !ok {
			return nil, &ErrorObj{Code: CodeInvalidParams, Message: "Invalid params: expected key string"}
		}
		val, err := db.Get(k)
		if errors.Is(err, walx.ErrNotFound) {
			out := jsonx.ObjectVal()
			out.ObjSet("found", jsonx.BoolVal(false))
			out.ObjSet("value", jsonx.Null())
			return out, nil
		}
		if err != nil {
			return nil, &ErrorObj{Code: CodeInternalError, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("found", jsonx.BoolVal(true))
		out.ObjSet("value", jsonx.StringVal(string(val)))
		return out, nil
	})
	srv.Register("kv.del", func(params *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		k, ok := extractKeyParam(params)
		if !ok {
			return nil, &ErrorObj{Code: CodeInvalidParams, Message: "Invalid params: expected key string"}
		}
		if err := db.Delete(k, true); err != nil {
			return nil, &ErrorObj{Code: CodeInternalError, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		return out, nil
	})
	srv.Register("kv.compact", func(params *jsonx.Value) (*jsonx.Value, *ErrorObj) {
		if params != nil {
			if params.Kind == jsonx.KindArray && len(params.Arr) > 0 {
				return nil, &ErrorObj{Code: CodeInvalidParams, Message: "Invalid params: kv.compact takes no args"}
			}
		}
		cs, err := db.Compact()
		if err != nil {
			return nil, &ErrorObj{Code: CodeInternalError, Message: err.Error()}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("before_bytes", jsonx.IntVal(cs.BeforeBytes))
		out.ObjSet("after_bytes", jsonx.IntVal(cs.AfterBytes))
		out.ObjSet("live_keys", jsonx.IntVal(int64(cs.LiveKeys)))
		return out, nil
	})
}

// CLI implements the `jsonrpc-ipc` command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = procx.DefaultGraceMS
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "jsonrpc-ipc: missing subcommand\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "serve":
		var dbDir string
		maxBytes := DefaultMaxFrameBytes
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--db":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "jsonrpc-ipc serve: missing --db value\n")
					return 2
				}
				dbDir = rest[i]
			case "--max-frame-bytes":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "jsonrpc-ipc serve: missing --max-frame-bytes value\n")
					return 2
				}
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "jsonrpc-ipc: invalid --max-frame-bytes\n")
					return 2
				}
				maxBytes = int(v)
			default:
				_, _ = io.WriteString(stderr, "jsonrpc-ipc serve: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if dbDir == "" {
			_, _ = io.WriteString(stderr, "jsonrpc-ipc serve: --db required\n")
			return 2
		}

		db, err := walx.Open(dbDir, walx.Options{})
		if err != nil {
			_, _ = io.WriteString(stderr, "jsonrpc-ipc: "+err.Error()+"\n")
			return 1
		}
		srv := NewServer(maxBytes)
		RegisterWALHandlers(srv, db)
		serveErr := srv.Serve(stdin, stdout)
		_ = db.Close()
		if serveErr != nil {
			_, _ = io.WriteString(stderr, "jsonrpc-ipc: "+serveErr.Error()+"\n")
			return 1
		}
		return 0

	case "call":
		var cmdArgs []string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--cmd" {
				cmdArgs = rest[i+1:]
				break
			}
			_, _ = io.WriteString(stderr, "jsonrpc-ipc call: expected --cmd <SERVER_CMD...>\n")
			return 2
		}
		if len(cmdArgs) == 0 {
			_, _ = io.WriteString(stderr, "jsonrpc-ipc call: missing server command after --cmd\n")
			return 2
		}
		cwd, _ := os.Getwd()
		exe, err := buildx.ResolveExecutable(cmdArgs[0], cwd)
		if err != nil {
			_, _ = io.WriteString(stderr, "jsonrpc-ipc call: "+err.Error()+"\n")
			return 1
		}
		c := exec.Command(exe, cmdArgs[1:]...)
		c.Stdin = stdin
		c.Stdout = stdout
		c.Stderr = stderr
		if err := c.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() != 0 {
				return ee.ExitCode()
			}
			return 1
		}
		return 0

	default:
		_, _ = io.WriteString(stderr, "jsonrpc-ipc: unknown subcommand: "+sub+"\n")
		return 2
	}
}

var _ = bytes.Compare
