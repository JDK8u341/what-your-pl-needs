package httpclientx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/dnsx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
)

func init() {
	_ = clispec.FlagSpec{}
}

const (
	maxIdlePerOrigin = 4
	maxTotalIdle     = 16
)

// Request describes an outbound HTTP/1.1 client request.
type Request struct {
	Method  string
	URL     string
	Headers []http1x.Header
	Body    []byte
}

// Response represents a streamed HTTP/1.1 response returned by Client.Do.
type Response struct {
	StatusCode int
	Reason     string
	Headers    []http1x.Header
	Body       io.ReadCloser
}

// GetHeader returns the first header matching name (case-insensitive).
func (r *Response) GetHeader(name string) (string, bool) {
	low := coreio.ToLowerASCII(name)
	for _, h := range r.Headers {
		if coreio.ToLowerASCII(h.Name) == low {
			return h.Value, true
		}
	}
	return "", false
}

// ResponseMeta summarizes a streamed HTTP exchange.
type ResponseMeta struct {
	StatusCode int
	Headers    []http1x.Header
	BodyLen    int64
	BodySHA256 string
}

type pooledConn struct {
	key  string
	cb   *http1x.ConnBuffer
	seq  uint64
}

type cookieEntry struct {
	Name      string
	Value     string
	Domain    string
	HostOnly  bool
	Path      string
	HasMaxAge bool
	ExpiresAt time.Time
}

// ClientOpts configures an httpclientx.Client.
type ClientOpts struct {
	Timeout      time.Duration
	MaxRedirects int
	DNSServer    string
}

// Client is a pooled, streaming HTTP/1.1 client with RFC 6265 cookies and redirect handling.
type Client struct {
	timeout      time.Duration
	maxRedirects int
	dnsServer    string

	mu        sync.Mutex
	pool      *mapx.Map[string, []*pooledConn]
	idleOrder []*pooledConn
	nextSeq   uint64
	cookies   []cookieEntry
	dnsCache  *mapx.Map[string, string]
}

// NewClient creates a configured HTTP/1.1 Client.
func NewClient(opts ClientOpts) *Client {
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	if opts.MaxRedirects < 0 {
		opts.MaxRedirects = 10
	}
	return &Client{
		timeout:      opts.Timeout,
		maxRedirects: opts.MaxRedirects,
		dnsServer:    opts.DNSServer,
		pool:         mapx.NewStringMap[[]*pooledConn](),
		dnsCache:     mapx.NewStringMap[string](),
	}
}

// CloseIdleConnections closes all idle pooled TCP connections.
func (c *Client) CloseIdleConnections() {
	c.mu.Lock()
	conns := c.idleOrder
	c.idleOrder = nil
	c.pool = mapx.NewStringMap[[]*pooledConn]()
	c.mu.Unlock()
	for _, pc := range conns {
		if pc != nil && pc.cb != nil && pc.cb.Conn != nil {
			_ = pc.cb.Conn.Close()
		}
	}
}

func originKey(u pathurl.URL) (key, hostHdr, dialHost, port string, err error) {
	if u.Scheme != "http" || !u.HasAuthority || u.Host == "" {
		return "", "", "", "", errors.New("httpclientx: only http:// URLs with authority are supported")
	}
	port = u.Port
	if port == "" {
		port = "80"
	}
	hostLower := coreio.ToLowerASCII(u.Host)
	hostHdr = hostLower
	if u.Port != "" && u.Port != "80" {
		hostHdr = hostLower + ":" + u.Port
	}
	dialHost = hostLower
	if strings.HasPrefix(dialHost, "[") && strings.HasSuffix(dialHost, "]") {
		dialHost = dialHost[1 : len(dialHost)-1]
	}
	key = u.Scheme + "|" + hostLower + "|" + port
	return key, hostHdr, dialHost, port, nil
}

func (c *Client) resolveHost(dialHost string) (string, error) {
	if net.ParseIP(dialHost) != nil || c.dnsServer == "" {
		return dialHost, nil
	}
	c.mu.Lock()
	if cached, ok := c.dnsCache.Get(dialHost); ok {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()

	msg, err := dnsx.Resolve(c.dnsServer, dialHost, dnsx.TypeA, dnsx.ResolveOpts{
		Timeout: c.timeout,
		Retries: 2,
	})
	if err != nil {
		return "", err
	}
	for _, ans := range msg.Answers {
		if ans.Type == dnsx.TypeA && ans.Addr != "" {
			c.mu.Lock()
			c.dnsCache.Put(dialHost, ans.Addr)
			c.mu.Unlock()
			return ans.Addr, nil
		}
	}
	return "", errors.New("httpclientx: DNS returned no A record for " + dialHost)
}

func (c *Client) acquireConn(key, dialHost, port string) (*http1x.ConnBuffer, bool, error) {
	c.mu.Lock()
	if list, ok := c.pool.Get(key); ok && len(list) > 0 {
		pc := list[len(list)-1]
		list = list[:len(list)-1]
		if len(list) == 0 {
			c.pool.Delete(key)
		} else {
			c.pool.Put(key, list)
		}
		for i, item := range c.idleOrder {
			if item == pc {
				c.idleOrder = append(c.idleOrder[:i], c.idleOrder[i+1:]...)
				break
			}
		}
		c.mu.Unlock()
		return pc.cb, true, nil
	}
	c.mu.Unlock()

	ipOrHost, err := c.resolveHost(dialHost)
	if err != nil {
		return nil, false, err
	}
	addr := net.JoinHostPort(ipOrHost, port)
	conn, err := net.DialTimeout("tcp", addr, c.timeout)
	if err != nil {
		return nil, false, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return http1x.NewConnBuffer(conn), false, nil
}

func (c *Client) releaseConn(key string, cb *http1x.ConnBuffer) {
	if cb == nil || cb.Conn == nil {
		return
	}
	var toClose []*pooledConn
	c.mu.Lock()
	c.nextSeq++
	pc := &pooledConn{key: key, cb: cb, seq: c.nextSeq}
	list, _ := c.pool.Get(key)
	if len(list) >= maxIdlePerOrigin {
		ev := list[0]
		list = list[1:]
		toClose = append(toClose, ev)
		for i, item := range c.idleOrder {
			if item == ev {
				c.idleOrder = append(c.idleOrder[:i], c.idleOrder[i+1:]...)
				break
			}
		}
	}
	list = append(list, pc)
	c.pool.Put(key, list)
	c.idleOrder = append(c.idleOrder, pc)

	for len(c.idleOrder) > maxTotalIdle {
		ev := c.idleOrder[0]
		c.idleOrder = c.idleOrder[1:]
		if l, ok := c.pool.Get(ev.key); ok {
			for i, item := range l {
				if item == ev {
					l = append(l[:i], l[i+1:]...)
					break
				}
			}
			if len(l) == 0 {
				c.pool.Delete(ev.key)
			} else {
				c.pool.Put(ev.key, l)
			}
		}
		toClose = append(toClose, ev)
	}
	c.mu.Unlock()

	for _, ev := range toClose {
		if ev != nil && ev.cb != nil && ev.cb.Conn != nil {
			_ = ev.cb.Conn.Close()
		}
	}
}

func stripPortFromHost(host string) string {
	h := coreio.ToLowerASCII(host)
	if strings.HasPrefix(h, "[") {
		if end := coreio.IndexByteString(h, ']'); end >= 0 {
			return h[1:end]
		}
	}
	if idx := coreio.IndexByteString(h, ':'); idx >= 0 {
		return h[:idx]
	}
	return h
}

func defaultCookiePath(reqPath string) string {
	if reqPath == "" || reqPath[0] != '/' {
		return "/"
	}
	last := strings.LastIndexByte(reqPath, '/')
	if last <= 0 {
		return "/"
	}
	return reqPath[:last]
}

func domainMatches(reqHost, cookieDom string, hostOnly bool) bool {
	if hostOnly {
		return reqHost == cookieDom
	}
	if reqHost == cookieDom {
		return true
	}
	if net.ParseIP(reqHost) != nil {
		return false
	}
	return strings.HasSuffix(reqHost, "."+cookieDom)
}

func pathMatches(reqPath, cookiePath string) bool {
	if reqPath == "" {
		reqPath = "/"
	}
	if reqPath == cookiePath {
		return true
	}
	if strings.HasPrefix(reqPath, cookiePath) {
		if strings.HasSuffix(cookiePath, "/") || reqPath[len(cookiePath)] == '/' {
			return true
		}
	}
	return false
}

func (c *Client) attachCookies(u pathurl.URL, hdrs []http1x.Header) []http1x.Header {
	reqHost := stripPortFromHost(u.Host)
	reqPath := u.Path
	if reqPath == "" {
		reqPath = "/"
	}
	now := time.Now()
	c.mu.Lock()
	var parts []string
	for _, ck := range c.cookies {
		if ck.HasMaxAge && now.After(ck.ExpiresAt) {
			continue
		}
		if domainMatches(reqHost, ck.Domain, ck.HostOnly) && pathMatches(reqPath, ck.Path) {
			parts = append(parts, ck.Name+"="+ck.Value)
		}
	}
	c.mu.Unlock()
	if len(parts) > 0 {
		hdrs = append(hdrs, http1x.Header{Name: "Cookie", Value: strings.Join(parts, "; ")})
	}
	return hdrs
}

func (c *Client) storeSetCookies(u pathurl.URL, respHdrs []http1x.Header) {
	reqHost := stripPortFromHost(u.Host)
	defPath := defaultCookiePath(u.Path)
	now := time.Now()

	for _, h := range respHdrs {
		if coreio.ToLowerASCII(h.Name) != "set-cookie" {
			continue
		}
		parts := strings.Split(h.Value, ";")
		if len(parts) == 0 {
			continue
		}
		nv := coreio.TrimASCIISpace(parts[0])
		eq := coreio.IndexByteString(nv, '=')
		if eq <= 0 {
			continue
		}
		name := coreio.TrimASCIISpace(nv[:eq])
		val := coreio.TrimASCIISpace(nv[eq+1:])
		ck := cookieEntry{
			Name:     name,
			Value:    val,
			Domain:   reqHost,
			HostOnly: true,
			Path:     defPath,
		}
		invalidDomain := false
		for _, attr := range parts[1:] {
			attr = coreio.TrimASCIISpace(attr)
			if attr == "" {
				continue
			}
			aeq := coreio.IndexByteString(attr, '=')
			var ak, av string
			if aeq >= 0 {
				ak = coreio.ToLowerASCII(coreio.TrimASCIISpace(attr[:aeq]))
				av = coreio.TrimASCIISpace(attr[aeq+1:])
			} else {
				ak = coreio.ToLowerASCII(attr)
			}
			switch ak {
			case "domain":
				av = strings.TrimPrefix(coreio.ToLowerASCII(av), ".")
				if av == "" || !domainMatches(reqHost, av, false) {
					invalidDomain = true
				} else {
					ck.Domain = av
					ck.HostOnly = false
				}
			case "path":
				if strings.HasPrefix(av, "/") {
					ck.Path = av
				}
			case "max-age":
				if sec, ok := coreio.ParseInt64(av); ok {
					ck.HasMaxAge = true
					if sec <= 0 {
						ck.ExpiresAt = now.Add(-time.Second)
					} else {
						ck.ExpiresAt = now.Add(time.Duration(sec) * time.Second)
					}
				}
			}
		}
		if invalidDomain {
			continue
		}

		c.mu.Lock()
		replaced := false
		deleteMe := ck.HasMaxAge && !ck.ExpiresAt.After(now)
		for i := 0; i < len(c.cookies); i++ {
			cur := c.cookies[i]
			if cur.Name == ck.Name && cur.Domain == ck.Domain && cur.Path == ck.Path {
				if deleteMe {
					c.cookies = append(c.cookies[:i], c.cookies[i+1:]...)
				} else {
					c.cookies[i] = ck
				}
				replaced = true
				break
			}
		}
		if !replaced && !deleteMe {
			c.cookies = append(c.cookies, ck)
		}
		c.mu.Unlock()
	}
}

func isIdempotentMethod(m string) bool {
	switch coreio.ToLowerASCII(m) {
	case "get", "head", "put", "delete", "options":
		return true
	}
	return false
}

func buildTarget(u pathurl.URL) string {
	t := u.Path
	if t == "" {
		t = "/"
	}
	if u.HasQuery {
		t += "?" + u.Query
	}
	return t
}

func isRedirectStatus(code int) bool {
	return code == 301 || code == 302 || code == 303 || code == 307 || code == 308
}

func (c *Client) execHop(method string, u pathurl.URL, reqHeaders []http1x.Header, reqBody []byte) (*http1x.ResponseHead, io.Reader, func(drainOK bool), error) {
	key, hostHdr, dialHost, port, err := originKey(u)
	if err != nil {
		return nil, nil, nil, err
	}
	target := buildTarget(u)

	hdrs := make([]http1x.Header, 0, len(reqHeaders)+3)
	hasAE := false
	hasConn := false
	for _, h := range reqHeaders {
		low := coreio.ToLowerASCII(h.Name)
		if low == "accept-encoding" {
			hasAE = true
		} else if low == "connection" {
			hasConn = true
		} else if low == "host" || low == "cookie" {
			continue
		}
		hdrs = append(hdrs, h)
	}
	if !hasAE {
		hdrs = append(hdrs, http1x.Header{Name: "Accept-Encoding", Value: "gzip"})
	}
	if !hasConn {
		hdrs = append(hdrs, http1x.Header{Name: "Connection", Value: "keep-alive"})
	}
	hdrs = c.attachCookies(u, hdrs)

	bodyLen := int64(-1)
	if len(reqBody) > 0 || method == "POST" || method == "PUT" {
		bodyLen = int64(len(reqBody))
	}

	for attempt := 0; attempt < 2; attempt++ {
		cb, fromPool, err := c.acquireConn(key, dialHost, port)
		if err != nil {
			return nil, nil, nil, err
		}

		_ = cb.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
		werr := http1x.WriteRequestHead(cb.Conn, method, target, hostHdr, hdrs, bodyLen, false)
		if werr == nil && len(reqBody) > 0 {
			for rem := reqBody; len(rem) > 0; {
				n, err2 := cb.Conn.Write(rem)
				if n > 0 {
					rem = rem[n:]
				}
				if err2 != nil {
					werr = err2
					break
				}
			}
		}
		_ = cb.Conn.SetWriteDeadline(time.Time{})
		if werr != nil {
			_ = cb.Conn.Close()
			if fromPool && attempt == 0 && isIdempotentMethod(method) {
				continue
			}
			return nil, nil, nil, werr
		}

		head, hasBytes, _, _, herr := cb.ReadHead(http1x.DefaultMaxHeaderBytes, c.timeout)
		if herr != nil {
			_ = cb.Conn.Close()
			if ne, ok := herr.(net.Error); !(ok && ne.Timeout()) && fromPool && attempt == 0 && !hasBytes && isIdempotentMethod(method) {
				continue
			}
			return nil, nil, nil, herr
		}

		rh, perr := http1x.ParseResponseHead(head)
		if perr != nil {
			_ = cb.Conn.Close()
			return nil, nil, nil, perr
		}

		c.storeSetCookies(u, rh.Headers)

		var rawBody io.Reader
		canPool := !rh.ConnectionClose
		if method == "HEAD" || rh.StatusCode == 204 || rh.StatusCode == 304 {
			rawBody = bytes.NewReader(nil)
		} else if rh.Chunked {
			rawBody = http1x.NewChunkedReader(cb)
		} else if rh.ContentLength >= 0 {
			rawBody = io.LimitReader(cb, rh.ContentLength)
		} else {
			rawBody = cb
			canPool = false
		}

		var finishOnce sync.Once
		finish := func(drainOK bool) {
			finishOnce.Do(func() {
				if drainOK && canPool {
					c.releaseConn(key, cb)
				} else {
					_ = cb.Conn.Close()
				}
			})
		}
		return rh, rawBody, finish, nil
	}

	return nil, nil, nil, errors.New("httpclientx: request failed after stale retry")
}

type sha256CountWriter struct {
	h     *cryptox.SHA256
	dst   io.Writer
	count int64
}

func (w *sha256CountWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.h.Update(p)
	w.count += int64(len(p))
	if w.dst != nil {
		for rem := p; len(rem) > 0; {
			n, err := w.dst.Write(rem)
			if err != nil {
				return 0, err
			}
			rem = rem[n:]
		}
	}
	return len(p), nil
}

func streamDecodeBody(rh *http1x.ResponseHead, raw io.Reader, dst io.Writer) (int64, string, error) {
	sw := &sha256CountWriter{h: cryptox.NewSHA256(), dst: dst}
	ce, _ := rh.GetHeader("Content-Encoding")
	if coreio.ToLowerASCII(coreio.TrimASCIISpace(ce)) == "gzip" && rh.StatusCode != 204 && rh.StatusCode != 304 {
		br := coreio.NewBufReader(raw)
		bw := coreio.NewBufWriter(sw)
		if err := deflatex.DecompressGzip(br, bw, 0); err != nil {
			return 0, "", err
		}
		if err := bw.Flush(); err != nil {
			return 0, "", err
		}
	} else {
		var buf [64 * 1024]byte
		for {
			n, err := raw.Read(buf[:])
			if n > 0 {
				if _, werr := sw.Write(buf[:n]); werr != nil {
					return 0, "", werr
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return 0, "", err
			}
		}
	}
	sum := sw.h.Final()
	return sw.count, binx.HexEncodeLower(sum[:]), nil
}

// DoStream executes req (following redirects up to MaxRedirects) and streams the decoded response
// body directly into dst (which may be nil to hash only) in constant memory.
func (c *Client) DoStream(req *Request, dst io.Writer) (*ResponseMeta, error) {
	method := strings.ToUpper(coreio.TrimASCIISpace(req.Method))
	if method == "" {
		method = "GET"
	}
	curURL, err := pathurl.ParseURL(req.URL)
	if err != nil {
		return nil, err
	}
	curBody := req.Body

	for hops := 0; ; hops++ {
		rh, rawBody, finish, err := c.execHop(method, curURL, req.Headers, curBody)
		if err != nil {
			return nil, err
		}

		if isRedirectStatus(rh.StatusCode) {
			loc, hasLoc := rh.GetHeader("Location")
			if hasLoc && loc != "" {
				// Drain redirect body before closing/reusing conn
				_, _, drainErr := streamDecodeBody(rh, rawBody, io.Discard)
				finish(drainErr == nil)
				if hops >= c.maxRedirects {
					return nil, errors.New("too_many_redirects")
				}
				refURL, perr := pathurl.ParseURL(loc)
				if perr != nil {
					return nil, perr
				}
				nextURL, rerr := pathurl.ResolveURL(curURL, refURL)
				if rerr != nil {
					return nil, rerr
				}
				if rh.StatusCode == 303 || ((rh.StatusCode == 301 || rh.StatusCode == 302) && method == "POST") {
					method = "GET"
					curBody = nil
				}
				curURL = nextURL
				continue
			}
		}

		bodyLen, shaHex, serr := streamDecodeBody(rh, rawBody, dst)
		finish(serr == nil)
		if serr != nil {
			return nil, serr
		}
		return &ResponseMeta{
			StatusCode: rh.StatusCode,
			Headers:    rh.Headers,
			BodyLen:    bodyLen,
			BodySHA256: shaHex,
		}, nil
	}
}

type streamedReadCloser struct {
	pr        *io.PipeReader
	doneCh    chan error
	closeFn   func()
	closeOnce sync.Once
	closeErr  error
}

func (s *streamedReadCloser) Read(p []byte) (int, error) {
	return s.pr.Read(p)
}

func (s *streamedReadCloser) Close() error {
	s.closeOnce.Do(func() {
		_ = s.pr.Close()
		if s.closeFn != nil {
			s.closeFn()
		}
		s.closeErr = <-s.doneCh
	})
	return s.closeErr
}

// Do executes req (following redirects) and returns a streaming Response.
func (c *Client) Do(req *Request) (*Response, error) {
	method := strings.ToUpper(coreio.TrimASCIISpace(req.Method))
	if method == "" {
		method = "GET"
	}
	curURL, err := pathurl.ParseURL(req.URL)
	if err != nil {
		return nil, err
	}
	curBody := req.Body

	for hops := 0; ; hops++ {
		rh, rawBody, finish, err := c.execHop(method, curURL, req.Headers, curBody)
		if err != nil {
			return nil, err
		}

		if isRedirectStatus(rh.StatusCode) {
			loc, hasLoc := rh.GetHeader("Location")
			if hasLoc && loc != "" {
				_, _, drainErr := streamDecodeBody(rh, rawBody, io.Discard)
				finish(drainErr == nil)
				if hops >= c.maxRedirects {
					return nil, errors.New("too_many_redirects")
				}
				refURL, perr := pathurl.ParseURL(loc)
				if perr != nil {
					return nil, perr
				}
				nextURL, rerr := pathurl.ResolveURL(curURL, refURL)
				if rerr != nil {
					return nil, rerr
				}
				if rh.StatusCode == 303 || ((rh.StatusCode == 301 || rh.StatusCode == 302) && method == "POST") {
					method = "GET"
					curBody = nil
				}
				curURL = nextURL
				continue
			}
		}

		pr, pw := io.Pipe()
		doneCh := make(chan error, 1)
		go func() {
			_, _, serr := streamDecodeBody(rh, rawBody, pw)
			finish(serr == nil)
			if serr != nil {
				_ = pw.CloseWithError(serr)
			} else {
				_ = pw.Close()
			}
			doneCh <- serr
		}()
		return &Response{
			StatusCode: rh.StatusCode,
			Reason:     rh.Reason,
			Headers:    rh.Headers,
			Body: &streamedReadCloser{
				pr:     pr,
				doneCh: doneCh,
			},
		}, nil
	}
}

func metaToJSON(m *ResponseMeta, includeHeaders bool) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("status", jsonx.IntVal(int64(m.StatusCode)))
	if includeHeaders {
		hObj := jsonx.ObjectVal()
		for _, h := range m.Headers {
			hObj.ObjSet(coreio.ToLowerASCII(h.Name), jsonx.StringVal(h.Value))
		}
		obj.ObjSet("headers", hObj)
	}
	obj.ObjSet("body_len", jsonx.IntVal(m.BodyLen))
	obj.ObjSet("body_sha256", jsonx.StringVal(m.BodySHA256))
	return obj
}

func validateHTTPURL(raw string) error {
	u, err := pathurl.ParseURL(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" || !u.HasAuthority || u.Host == "" {
		return errors.New("unsupported URL scheme or missing host")
	}
	return nil
}

// CLI runs the http1-client command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: http1-client <request|batch> ...\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "request":
		method := "GET"
		var headers []http1x.Header
		bodySpec := ""
		outPath := ""
		maxRedirects := int64(10)
		timeoutMs := int64(5000)
		dnsServer := ""
		targetURL := ""

		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch a {
			case "--method":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --method requires a value\n")
					return 2
				}
				i++
				method = rest[i]
			case "--header":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --header requires a value\n")
					return 2
				}
				i++
				col := coreio.IndexByteString(rest[i], ':')
				if col <= 0 {
					_, _ = io.WriteString(stderr, "http1-client: invalid --header format\n")
					return 2
				}
				headers = append(headers, http1x.Header{
					Name:  coreio.TrimASCIISpace(rest[i][:col]),
					Value: coreio.TrimASCIISpace(rest[i][col+1:]),
				})
			case "--body":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --body requires a value\n")
					return 2
				}
				i++
				bodySpec = rest[i]
			case "--out":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --out requires a value\n")
					return 2
				}
				i++
				outPath = rest[i]
			case "--max-redirects":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --max-redirects requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v < 0 {
					_, _ = io.WriteString(stderr, "http1-client: invalid --max-redirects\n")
					return 2
				}
				maxRedirects = v
			case "--timeout-ms":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --timeout-ms requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "http1-client: invalid --timeout-ms\n")
					return 2
				}
				timeoutMs = v
			case "--dns-server":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --dns-server requires a value\n")
					return 2
				}
				i++
				dnsServer = rest[i]
			default:
				if strings.HasPrefix(a, "-") {
					_, _ = io.WriteString(stderr, "http1-client: unknown flag: "+a+"\n")
					return 2
				}
				if targetURL != "" {
					_, _ = io.WriteString(stderr, "http1-client: unexpected positional argument: "+a+"\n")
					return 2
				}
				targetURL = a
			}
		}

		if targetURL == "" {
			_, _ = io.WriteString(stderr, "http1-client: missing <URL>\n")
			return 2
		}
		if err := validateHTTPURL(targetURL); err != nil {
			_, _ = io.WriteString(stderr, "http1-client: "+err.Error()+"\n")
			return 2
		}

		var bodyBytes []byte
		if bodySpec == "-" {
			b, err := io.ReadAll(stdin)
			if err != nil {
				_, _ = io.WriteString(stderr, "http1-client: read stdin body: "+err.Error()+"\n")
				return 1
			}
			bodyBytes = b
		} else if bodySpec != "" {
			b, err := os.ReadFile(bodySpec)
			if err != nil {
				_, _ = io.WriteString(stderr, "http1-client: read body file: "+err.Error()+"\n")
				return 1
			}
			bodyBytes = b
		}

		client := NewClient(ClientOpts{
			Timeout:      time.Duration(timeoutMs) * time.Millisecond,
			MaxRedirects: int(maxRedirects),
			DNSServer:    dnsServer,
		})
		defer client.CloseIdleConnections()

		var dst io.Writer = stdout
		var outFile *os.File
		if outPath != "" {
			f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				_, _ = io.WriteString(stderr, "http1-client: open --out: "+err.Error()+"\n")
				return 1
			}
			outFile = f
			dst = f
		}

		meta, err := client.DoStream(&Request{
			Method:  method,
			URL:     targetURL,
			Headers: headers,
			Body:    bodyBytes,
		}, dst)
		if outFile != nil {
			_ = outFile.Close()
		}
		if err != nil {
			_, _ = io.WriteString(stderr, "ERR "+err.Error()+"\n")
			return 1
		}
		if outPath != "" {
			enc, _ := jsonx.EncodeCompact(metaToJSON(meta, false))
			enc = append(enc, '\n')
			_, _ = stdout.Write(enc)
		}
		return 0

	case "batch":
		reqPath := ""
		maxRedirects := int64(10)
		timeoutMs := int64(5000)
		dnsServer := ""

		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch a {
			case "--requests":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --requests requires a value\n")
					return 2
				}
				i++
				reqPath = rest[i]
			case "--max-redirects":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --max-redirects requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v < 0 {
					_, _ = io.WriteString(stderr, "http1-client: invalid --max-redirects\n")
					return 2
				}
				maxRedirects = v
			case "--timeout-ms":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --timeout-ms requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "http1-client: invalid --timeout-ms\n")
					return 2
				}
				timeoutMs = v
			case "--dns-server":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "http1-client: --dns-server requires a value\n")
					return 2
				}
				i++
				dnsServer = rest[i]
			default:
				_, _ = io.WriteString(stderr, "http1-client: unknown flag: "+a+"\n")
				return 2
			}
		}

		if reqPath == "" {
			_, _ = io.WriteString(stderr, "http1-client: --requests is required\n")
			return 2
		}
		raw, err := os.ReadFile(reqPath)
		if err != nil {
			_, _ = io.WriteString(stderr, "http1-client: read --requests: "+err.Error()+"\n")
			return 1
		}
		jval, err := jsonx.Parse(raw, 64)
		if err != nil || jval.Kind != jsonx.KindArray {
			_, _ = io.WriteString(stderr, "http1-client: invalid batch JSON array\n")
			return 1
		}

		client := NewClient(ClientOpts{
			Timeout:      time.Duration(timeoutMs) * time.Millisecond,
			MaxRedirects: int(maxRedirects),
			DNSServer:    dnsServer,
		})
		defer client.CloseIdleConnections()

		results := make([]*jsonx.Value, 0, len(jval.Arr))
		for _, item := range jval.Arr {
			if item.Kind != jsonx.KindObject {
				_, _ = io.WriteString(stderr, "http1-client: batch item must be object\n")
				return 1
			}
			uVal, ok := item.ObjGet("url")
			if !ok || uVal.Kind != jsonx.KindString {
				_, _ = io.WriteString(stderr, "http1-client: batch item missing url\n")
				return 1
			}
			if err := validateHTTPURL(uVal.Str); err != nil {
				_, _ = io.WriteString(stderr, "http1-client: "+err.Error()+"\n")
				return 2
			}
			method := "GET"
			if mv, ok := item.ObjGet("method"); ok && mv.Kind == jsonx.KindString && mv.Str != "" {
				method = mv.Str
			}
			var bodyBytes []byte
			if bv, ok := item.ObjGet("body"); ok && bv.Kind == jsonx.KindString {
				bodyBytes = []byte(bv.Str)
			}
			var hdrs []http1x.Header
			if hv, ok := item.ObjGet("headers"); ok && hv.Kind == jsonx.KindObject {
				hv.ObjForEach(func(k string, v *jsonx.Value) {
					if v != nil && v.Kind == jsonx.KindString {
						hdrs = append(hdrs, http1x.Header{Name: k, Value: v.Str})
					}
				})
			}

			var dst io.Writer
			var outF *os.File
			if ov, ok := item.ObjGet("out"); ok && ov.Kind == jsonx.KindString && ov.Str != "" {
				f, ferr := os.OpenFile(ov.Str, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if ferr != nil {
					_, _ = io.WriteString(stderr, "http1-client: open out: "+ferr.Error()+"\n")
					return 1
				}
				outF = f
				dst = f
			}

			meta, derr := client.DoStream(&Request{
				Method:  method,
				URL:     uVal.Str,
				Headers: hdrs,
				Body:    bodyBytes,
			}, dst)
			if outF != nil {
				_ = outF.Close()
			}
			if derr != nil {
				_, _ = io.WriteString(stderr, "ERR "+derr.Error()+"\n")
				return 1
			}
			results = append(results, metaToJSON(meta, true))
		}

		enc, err := jsonx.EncodeCompact(jsonx.ArrayVal(results))
		if err != nil {
			_, _ = io.WriteString(stderr, "http1-client: "+err.Error()+"\n")
			return 1
		}
		enc = append(enc, '\n')
		_, _ = stdout.Write(enc)
		return 0

	default:
		_, _ = io.WriteString(stderr, "http1-client: unknown subcommand: "+sub+"\n")
		return 2
	}
}
