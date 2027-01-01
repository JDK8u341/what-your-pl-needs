package wsx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const (
	OpCont   byte = 0x0
	OpText   byte = 0x1
	OpBinary byte = 0x2
	OpClose  byte = 0x8
	OpPing   byte = 0x9
	OpPong   byte = 0xA

	wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	DefaultMaxFrameBytes = 4 * 1024 * 1024
	DefaultMaxMsgBytes   = 16 * 1024 * 1024
)

func init() {
	_ = cryptox.SHA256Size
}

func rotl32(x uint32, n uint) uint32 {
	return (x << n) | (x >> (32 - n))
}

// SHA1Sum computes the clean-room RFC 3174 / FIPS 180-4 SHA-1 digest of data.
// Exported for reuse by #60 (btx) and #78 (gitx).
func SHA1Sum(data []byte) [20]byte {
	var h [5]uint32
	h[0] = 0x67452301
	h[1] = 0xEFCDAB89
	h[2] = 0x98BADCFE
	h[3] = 0x10325476
	h[4] = 0xC3D2E1F0

	totalBits := uint64(len(data)) * 8
	rem := len(data) % 64
	padZeros := 55 - rem
	if padZeros < 0 {
		padZeros += 64
	}
	totalLen := len(data) + 1 + padZeros + 8
	padded := make([]byte, totalLen)
	copy(padded, data)
	padded[len(data)] = 0x80
	cborx.WriteBE64(padded[totalLen-8:], totalBits)

	var w [80]uint32
	for off := 0; off < totalLen; off += 64 {
		blk := padded[off : off+64]
		for i := 0; i < 16; i++ {
			w[i] = cborx.ReadBE32(blk[4*i : 4*i+4])
		}
		for i := 16; i < 80; i++ {
			w[i] = rotl32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
		}
		a, b, c, d, e := h[0], h[1], h[2], h[3], h[4]
		for i := 0; i < 80; i++ {
			var f, k uint32
			switch {
			case i < 20:
				f = (b & c) | ((^b) & d)
				k = 0x5A827999
			case i < 40:
				f = b ^ c ^ d
				k = 0x6ED9EBA1
			case i < 60:
				f = (b & c) | (b & d) | (c & d)
				k = 0x8F1BBCDC
			default:
				f = b ^ c ^ d
				k = 0xCA62C1D6
			}
			tmp := rotl32(a, 5) + f + e + k + w[i]
			e = d
			d = c
			c = rotl32(b, 30)
			b = a
			a = tmp
		}
		h[0] += a
		h[1] += b
		h[2] += c
		h[3] += d
		h[4] += e
	}

	var out [20]byte
	for i := 0; i < 5; i++ {
		cborx.WriteBE32(out[4*i:4*i+4], h[i])
	}
	return out
}

// ComputeAccept computes the RFC 6455 Sec-WebSocket-Accept header value.
func ComputeAccept(secKey string) string {
	sum := SHA1Sum([]byte(secKey + wsGUID))
	return binx.Base64Encode(sum[:], false, false)
}

func isValidCloseCode(code uint16) bool {
	if code >= 1000 && code <= 1003 {
		return true
	}
	if code >= 1007 && code <= 1011 {
		return true
	}
	if code >= 3000 && code <= 4999 {
		return true
	}
	return false
}

func encodeServerFrame(fin bool, opcode byte, payload []byte) []byte {
	n := len(payload)
	hdrLen := 2
	if n >= 126 && n <= 65535 {
		hdrLen += 2
	} else if n > 65535 {
		hdrLen += 8
	}
	out := make([]byte, hdrLen+n)
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	out[0] = b0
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
	return out
}

func closePayload(code uint16, reason string) []byte {
	p := make([]byte, 2+len(reason))
	cborx.WriteBE16(p[0:2], code)
	copy(p[2:], reason)
	return p
}

// Conn represents an active RFC 6455 WebSocket connection.
type Conn struct {
	raw     net.Conn
	cb      *http1x.ConnBuffer
	path    string
	writeMu sync.Mutex
	closed  atomic.Bool

	maxFrameBytes int
	maxMsgBytes   int

	sendCh   chan []byte
	stopSend chan struct{}
	sendOnce sync.Once
}

func newConn(raw net.Conn, cb *http1x.ConnBuffer, path string, maxFrameBytes, maxMsgBytes int) *Conn {
	c := &Conn{
		raw:           raw,
		cb:            cb,
		path:          path,
		maxFrameBytes: maxFrameBytes,
		maxMsgBytes:   maxMsgBytes,
		sendCh:        make(chan []byte, 2048),
		stopSend:      make(chan struct{}),
	}
	go c.writePump()
	return c
}

func (c *Conn) writePump() {
	for {
		select {
		case <-c.stopSend:
			return
		case frame := <-c.sendCh:
			if err := c.writeRaw(frame); err != nil {
				_ = c.Close()
				return
			}
		}
	}
}

func (c *Conn) writeRaw(p []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return errors.New("wsx: connection closed")
	}
	_ = c.raw.SetWriteDeadline(time.Now().Add(5 * time.Second))
	for len(p) > 0 {
		n, err := c.raw.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			_ = c.raw.SetWriteDeadline(time.Time{})
			return err
		}
	}
	_ = c.raw.SetWriteDeadline(time.Time{})
	return nil
}

// EnqueueFrame queues a pre-encoded WebSocket frame for non-blocking room broadcast.
func (c *Conn) EnqueueFrame(frame []byte) bool {
	if c.closed.Load() {
		return false
	}
	select {
	case c.sendCh <- frame:
		return true
	default:
		// Slow client: drop/close to prevent blocking healthy room members
		_ = c.Close()
		return false
	}
}

// WriteMessage writes a single unmasked server WebSocket data message.
func (c *Conn) WriteMessage(opcode byte, payload []byte) error {
	return c.writeRaw(encodeServerFrame(true, opcode, payload))
}

// WriteControl writes a control frame (Ping, Pong, Close).
func (c *Conn) WriteControl(opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return c.writeRaw(encodeServerFrame(true, opcode, payload))
}

// Close closes the underlying connection.
func (c *Conn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	c.sendOnce.Do(func() { close(c.stopSend) })
	return c.raw.Close()
}

// CloseWithCode sends a Close control frame and closes the connection.
func (c *Conn) CloseWithCode(code uint16, reason string) {
	_ = c.WriteControl(OpClose, closePayload(code, reason))
	_ = c.Close()
}

type rawFrame struct {
	fin     bool
	rsv     byte
	opcode  byte
	masked  bool
	payload []byte
}

var (
	errWSProto = errors.New("wsx: protocol error")
	errWSSize  = errors.New("wsx: payload too large")
)

func (c *Conn) readFrame() (rawFrame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.cb, hdr[:]); err != nil {
		return rawFrame{}, err
	}
	fin := (hdr[0] & 0x80) != 0
	rsv := (hdr[0] >> 4) & 0x07
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	len7 := uint64(hdr[1] & 0x7F)

	if rsv != 0 || !masked {
		return rawFrame{}, errWSProto
	}
	if (opcode >= 3 && opcode <= 7) || opcode >= 11 {
		return rawFrame{}, errWSProto
	}

	var plen uint64
	switch len7 {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.cb, ext[:]); err != nil {
			return rawFrame{}, err
		}
		plen = uint64(cborx.ReadBE16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.cb, ext[:]); err != nil {
			return rawFrame{}, err
		}
		plen = cborx.ReadBE64(ext[:])
		if (plen >> 63) != 0 {
			return rawFrame{}, errWSProto
		}
	default:
		plen = len7
	}

	if opcode >= 0x8 {
		if !fin || plen > 125 {
			return rawFrame{}, errWSProto
		}
	}
	if c.maxFrameBytes > 0 && plen > uint64(c.maxFrameBytes) {
		return rawFrame{}, errWSSize
	}

	var mask [4]byte
	if _, err := io.ReadFull(c.cb, mask[:]); err != nil {
		return rawFrame{}, err
	}

	payload := make([]byte, plen)
	if plen > 0 {
		if _, err := io.ReadFull(c.cb, payload); err != nil {
			return rawFrame{}, err
		}
		for i := 0; i < len(payload); i++ {
			payload[i] ^= mask[i&3]
		}
	}

	return rawFrame{
		fin:     fin,
		rsv:     rsv,
		opcode:  opcode,
		masked:  masked,
		payload: payload,
	}, nil
}

// ReadMessage reads the next complete data message (answering Ping/Close control frames automatically,
// including interleaved control frames inside fragmented messages, and validating UTF-8 incrementally).
func (c *Conn) ReadMessage() (opcode byte, data []byte, err error) {
	msgActive := false
	var msgOp byte
	var msgBuf bytes.Buffer
	var san *utf8x.StreamSanitizer

	for {
		fr, ferr := c.readFrame()
		if ferr != nil {
			if ferr == errWSProto {
				c.CloseWithCode(1002, "protocol error")
			} else if ferr == errWSSize {
				c.CloseWithCode(1009, "message too large")
			}
			return 0, nil, ferr
		}

		if fr.opcode >= 0x8 {
			switch fr.opcode {
			case OpPing:
				if werr := c.WriteControl(OpPong, fr.payload); werr != nil {
					return 0, nil, werr
				}
			case OpPong:
				// ignore
			case OpClose:
				if len(fr.payload) == 1 {
					c.CloseWithCode(1002, "invalid close payload")
					return 0, nil, io.EOF
				}
				replyCode := uint16(1000)
				if len(fr.payload) >= 2 {
					code := cborx.ReadBE16(fr.payload[0:2])
					if !isValidCloseCode(code) {
						c.CloseWithCode(1002, "invalid close code")
						return 0, nil, io.EOF
					}
					if !utf8x.Validate(fr.payload[2:]) {
						c.CloseWithCode(1007, "invalid close reason utf-8")
						return 0, nil, io.EOF
					}
					replyCode = code
				}
				c.CloseWithCode(replyCode, "")
				return 0, nil, io.EOF
			}
			continue
		}

		// Data frame: OpCont, OpText, OpBinary
		if fr.opcode == OpCont {
			if !msgActive {
				c.CloseWithCode(1002, "unexpected continuation")
				return 0, nil, errWSProto
			}
		} else {
			if msgActive {
				c.CloseWithCode(1002, "expected continuation")
				return 0, nil, errWSProto
			}
			msgActive = true
			msgOp = fr.opcode
			msgBuf.Reset()
			if msgOp == OpText {
				san = utf8x.NewStreamSanitizer()
			} else {
				san = nil
			}
		}

		if c.maxMsgBytes > 0 && msgBuf.Len()+len(fr.payload) > c.maxMsgBytes {
			c.CloseWithCode(1009, "message too large")
			return 0, nil, errWSSize
		}

		if msgOp == OpText {
			_ = san.FeedChunk(fr.payload, nil)
			if san.Stats().Invalid > 0 {
				c.CloseWithCode(1007, "invalid utf-8")
				return 0, nil, errors.New("wsx: invalid utf-8 in text frame")
			}
			if fr.fin {
				_ = san.Finish(nil)
				if san.Stats().Invalid > 0 {
					c.CloseWithCode(1007, "incomplete utf-8 at fin")
					return 0, nil, errors.New("wsx: incomplete utf-8 at fin")
				}
			}
		}

		msgBuf.Write(fr.payload)
		if fr.fin {
			out := append([]byte(nil), msgBuf.Bytes()...)
			return msgOp, out, nil
		}
	}
}

// RoomHub manages isolated WebSocket broadcast rooms.
type RoomHub struct {
	mu    sync.Mutex
	rooms *mapx.Map[string, []*Conn]
}

// NewRoomHub creates a RoomHub.
func NewRoomHub() *RoomHub {
	return &RoomHub{
		rooms: mapx.NewStringMap[[]*Conn](),
	}
}

// Join adds c to room.
func (h *RoomHub) Join(room string, c *Conn) {
	h.mu.Lock()
	list, _ := h.rooms.Get(room)
	list = append(list, c)
	h.rooms.Put(room, list)
	h.mu.Unlock()
}

// Leave removes c from room.
func (h *RoomHub) Leave(room string, c *Conn) {
	h.mu.Lock()
	if list, ok := h.rooms.Get(room); ok {
		for i, peer := range list {
			if peer == c {
				last := len(list) - 1
				list[i] = list[last]
				list[last] = nil
				list = list[:last]
				break
			}
		}
		if len(list) == 0 {
			h.rooms.Delete(room)
		} else {
			h.rooms.Put(room, list)
		}
	}
	h.mu.Unlock()
}

// Broadcast sends a message to all peers in room (excluding sender if sender != nil).
func (h *RoomHub) Broadcast(room string, sender *Conn, opcode byte, payload []byte) {
	frame := encodeServerFrame(true, opcode, payload)
	h.mu.Lock()
	list, _ := h.rooms.Get(room)
	peers := append([]*Conn(nil), list...)
	h.mu.Unlock()

	for _, peer := range peers {
		if peer == sender {
			continue
		}
		peer.EnqueueFrame(frame)
	}
}

// CloseAll sends Close(1001) to all active peers.
func (h *RoomHub) CloseAll() {
	h.mu.Lock()
	var all []*Conn
	h.rooms.ForEach(func(_ string, list []*Conn) {
		all = append(all, list...)
	})
	h.rooms = mapx.NewStringMap[[]*Conn]()
	h.mu.Unlock()

	for _, c := range all {
		c.CloseWithCode(1001, "going away")
	}
}

// Server is an RFC 6455 WebSocket server supporting /echo and /room/<NAME>.
type Server struct {
	hub           *RoomHub
	httpSrv       *http1x.Server
	maxFrameBytes int
	maxMsgBytes   int
	echoMu        sync.Mutex
	echoConns     []*Conn
}

func containsHeaderTokenCI(vals []string, token string) bool {
	want := coreio.ToLowerASCII(token)
	for _, v := range vals {
		pos := 0
		for pos <= len(v) {
			rel := coreio.IndexByteString(v[pos:], ',')
			var part string
			done := false
			if rel < 0 {
				part = v[pos:]
				done = true
			} else {
				part = v[pos : pos+rel]
				pos += rel + 1
			}
			if coreio.ToLowerASCII(coreio.TrimASCIISpace(part)) == want {
				return true
			}
			if done {
				break
			}
		}
	}
	return false
}

// NewServer creates a WebSocket server over http1x.
func NewServer(maxFrameBytes, maxMsgBytes int) *Server {
	if maxFrameBytes <= 0 {
		maxFrameBytes = DefaultMaxFrameBytes
	}
	if maxMsgBytes <= 0 {
		maxMsgBytes = DefaultMaxMsgBytes
	}
	ws := &Server{
		hub:           NewRoomHub(),
		maxFrameBytes: maxFrameBytes,
		maxMsgBytes:   maxMsgBytes,
	}

	ws.httpSrv = http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		if r.Method != "GET" {
			_ = w.WriteSimple(400, []byte("Bad Request\n"))
			return
		}
		up, _ := r.GetHeader("Upgrade")
		ver, _ := r.GetHeader("Sec-WebSocket-Version")
		key, hasKey := r.GetHeader("Sec-WebSocket-Key")
		if coreio.ToLowerASCII(coreio.TrimASCIISpace(up)) != "websocket" ||
			!containsHeaderTokenCI(r.AllHeaders("Connection"), "upgrade") ||
			coreio.TrimASCIISpace(ver) != "13" || !hasKey {
			_ = w.WriteSimple(400, []byte("Invalid WebSocket Upgrade\n"))
			return
		}
		decodedKey, err := binx.Base64Decode([]byte(coreio.TrimASCIISpace(key)), false, false, false)
		if err != nil || len(decodedKey) != 16 {
			_ = w.WriteSimple(400, []byte("Invalid Sec-WebSocket-Key\n"))
			return
		}

		accept := ComputeAccept(coreio.TrimASCIISpace(key))
		rawConn, cb, err := w.Hijack()
		if err != nil {
			return
		}

		wsConn := newConn(rawConn, cb, r.Path, ws.maxFrameBytes, ws.maxMsgBytes)
		room := ""
		if strings.HasPrefix(r.Path, "/room/") {
			room = strings.TrimPrefix(r.Path, "/room/")
		}
		if room != "" {
			ws.hub.Join(room, wsConn)
		} else {
			ws.addEchoConn(wsConn)
		}

		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
		if _, err := rawConn.Write([]byte(resp)); err != nil {
			if room != "" {
				ws.hub.Leave(room, wsConn)
			} else {
				ws.removeEchoConn(wsConn)
			}
			_ = rawConn.Close()
			return
		}

		go func() {
			defer func() {
				if room != "" {
					ws.hub.Leave(room, wsConn)
				} else {
					ws.removeEchoConn(wsConn)
				}
				_ = wsConn.Close()
			}()
			for {
				op, data, rerr := wsConn.ReadMessage()
				if rerr != nil {
					return
				}
				if room != "" {
					ws.hub.Broadcast(room, wsConn, op, data)
				} else {
					if werr := wsConn.WriteMessage(op, data); werr != nil {
						return
					}
				}
			}
		}()
	}), http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    10 * time.Second,
	})

	return ws
}

func (s *Server) addEchoConn(c *Conn) {
	s.echoMu.Lock()
	s.echoConns = append(s.echoConns, c)
	s.echoMu.Unlock()
}

func (s *Server) removeEchoConn(c *Conn) {
	s.echoMu.Lock()
	for i, ec := range s.echoConns {
		if ec == c {
			last := len(s.echoConns) - 1
			s.echoConns[i] = s.echoConns[last]
			s.echoConns[last] = nil
			s.echoConns = s.echoConns[:last]
			break
		}
	}
	s.echoMu.Unlock()
}

// Serve accepts connections on ln until Shutdown.
func (s *Server) Serve(ln net.Listener) error {
	return s.httpSrv.Serve(ln)
}

// Shutdown closes the listener and sends Close(1001) to active WebSocket connections.
func (s *Server) Shutdown(grace time.Duration) {
	s.hub.CloseAll()
	s.echoMu.Lock()
	echos := append([]*Conn(nil), s.echoConns...)
	s.echoConns = nil
	s.echoMu.Unlock()
	for _, c := range echos {
		c.CloseWithCode(1001, "going away")
	}
	s.httpSrv.Shutdown(grace)
}

// CLI runs the ws-server command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	maxFrameBytes := int64(DefaultMaxFrameBytes)
	maxMsgBytes := int64(DefaultMaxMsgBytes)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "ws-server: --listen requires a value\n")
				return 2
			}
			i++
			listenAddr = args[i]
		case "--max-frame-bytes":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "ws-server: --max-frame-bytes requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "ws-server: invalid --max-frame-bytes\n")
				return 2
			}
			maxFrameBytes = v
		case "--max-msg-bytes":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "ws-server: --max-msg-bytes requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "ws-server: invalid --max-msg-bytes\n")
				return 2
			}
			maxMsgBytes = v
		default:
			_, _ = io.WriteString(stderr, "ws-server: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" {
		_, _ = io.WriteString(stderr, "usage: ws-server --listen <HOST:PORT> [--max-frame-bytes <N>] [--max-msg-bytes <M>]\n")
		return 2
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "ws-server: listen failed: "+err.Error()+"\n")
		return 1
	}

	srv := NewServer(int(maxFrameBytes), int(maxMsgBytes))
	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		srv.Shutdown(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "ws-server: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
