package rudpx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/dnsx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

const (
	PacketMagic    uint16 = 0x5255 // "RU"
	HeaderSize            = 20
	MaxPayloadSize        = 1024
	DefaultWindow         = 32768

	TypeConnect uint8 = 1
	TypeData    uint8 = 2
	TypeACK     uint8 = 3
	TypeClose   uint8 = 4
	TypeReset   uint8 = 5

	FlagSYNACK uint8 = 0x01
	FlagFIN    uint8 = 0x01

	initialRTONs = int64(70 * time.Millisecond)
	maxRTONs     = int64(450 * time.Millisecond)
)

func init() {
	_ = dnsx.TypeA
}

// Packet represents a decoded RUDP wire datagram.
type Packet struct {
	Type       uint8
	Flags      uint8
	SessionID  uint32
	Offset     uint32
	Window     uint16
	PayloadLen uint16
	Payload    []byte
}

// EncodePacket encodes p with IEEE CRC-32 checksum.
func EncodePacket(p Packet) []byte {
	plen := len(p.Payload)
	if plen > MaxPayloadSize {
		plen = MaxPayloadSize
	}
	buf := make([]byte, HeaderSize+plen)
	cborx.WriteBE16(buf[0:2], PacketMagic)
	buf[2] = p.Type
	buf[3] = p.Flags
	cborx.WriteBE32(buf[4:8], p.SessionID)
	cborx.WriteBE32(buf[8:12], p.Offset)
	cborx.WriteBE16(buf[12:14], p.Window)
	cborx.WriteBE16(buf[14:16], uint16(plen))
	// bytes 16..20 zeroed for CRC computation
	copy(buf[HeaderSize:], p.Payload[:plen])
	crc := crcx.SumCRC32(buf)
	cborx.WriteBE32(buf[16:20], crc)
	return buf
}

// DecodePacket verifies Magic, length, and CRC-32 of a raw UDP datagram.
func DecodePacket(raw []byte) (Packet, error) {
	if len(raw) < HeaderSize {
		return Packet{}, errors.New("rudpx: packet too short")
	}
	if cborx.ReadBE16(raw[0:2]) != PacketMagic {
		return Packet{}, errors.New("rudpx: bad magic")
	}
	plen := int(cborx.ReadBE16(raw[14:16]))
	if plen > MaxPayloadSize || HeaderSize+plen != len(raw) {
		return Packet{}, errors.New("rudpx: invalid payload length")
	}
	gotCRC := cborx.ReadBE32(raw[16:20])
	// Verify CRC over copy with [16:20] zeroed
	tmp := make([]byte, len(raw))
	copy(tmp, raw)
	tmp[16], tmp[17], tmp[18], tmp[19] = 0, 0, 0, 0
	if crcx.SumCRC32(tmp) != gotCRC {
		return Packet{}, errors.New("rudpx: crc32 mismatch")
	}
	payload := make([]byte, plen)
	copy(payload, raw[HeaderSize:])
	return Packet{
		Type:       raw[2],
		Flags:      raw[3],
		SessionID:  cborx.ReadBE32(raw[4:8]),
		Offset:     cborx.ReadBE32(raw[8:12]),
		Window:     cborx.ReadBE16(raw[12:14]),
		PayloadLen: uint16(plen),
		Payload:    payload,
	}, nil
}

func u32Hash(v uint32) uint64 {
	x := uint64(v) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func u32Eq(a, b uint32) bool { return a == b }

type inflightSeg struct {
	offset  uint32
	data    []byte
	sentNs  int64
	rtoNs   int64
	retries int
}

// Session is the Sans-I/O RUDP sliding-window, out-of-order reassembly, and RTO state machine.
type Session struct {
	ID uint32

	// Handshake state
	connected       bool
	connectSentNs   int64
	connectRTONs    int64
	isInitiator     bool

	// Send state
	sndUna          uint32
	sndNxt          uint32
	peerWnd         uint32
	sendBuf         []byte // bytes from sndUna onward
	inflight        []inflightSeg
	lastAck         uint32
	dupAcks         int
	fastRetransAt   uint32
	hasFastRetrans  bool

	// Local close (FIN)
	localClosed     bool
	localFinOffset  uint32
	localFinSent    bool
	localFinSentNs  int64
	localFinRTONs   int64
	localFinAcked   bool

	// Receive state
	rcvNxt          uint32
	rcvWnd          uint32
	oooBuf          *mapx.Map[uint32, []byte]
	delivered       bytes.Buffer
	peerHasFin      bool
	peerFinOffset   uint32
	peerClosed      bool

	// Stats & activity
	LastActivityNs  int64
	Retransmits     uint64
	SentBytes       uint64
	ResetReceived   bool
}

// NewSession creates a Sans-I/O RUDP Session.
func NewSession(id uint32, initiator bool, rcvWnd int, nowNs int64) *Session {
	if rcvWnd <= 0 || rcvWnd > 65535 {
		rcvWnd = DefaultWindow
	}
	return &Session{
		ID:             id,
		isInitiator:    initiator,
		connected:      !initiator,
		connectRTONs:   initialRTONs,
		peerWnd:        DefaultWindow,
		rcvWnd:         uint32(rcvWnd),
		oooBuf:         mapx.New[uint32, []byte](u32Hash, u32Eq),
		localFinRTONs:  initialRTONs,
		LastActivityNs: nowNs,
	}
}

func (s *Session) IsConnected() bool    { return s.connected }
func (s *Session) PeerClosed() bool     { return s.peerClosed }
func (s *Session) LocalFinAcked() bool  { return s.localFinAcked }
func (s *Session) AvailableWnd() uint16 {
	if s.rcvWnd > 65535 {
		return 65535
	}
	return uint16(s.rcvWnd)
}

// QueueWrite appends outbound bytes to the send stream.
func (s *Session) QueueWrite(p []byte) {
	if len(p) == 0 || s.localClosed {
		return
	}
	s.sendBuf = append(s.sendBuf, p...)
}

// CloseWrite marks the local write stream as finished (FIN at current end offset).
func (s *Session) CloseWrite() {
	if s.localClosed {
		return
	}
	s.localClosed = true
	s.localFinOffset = s.sndUna + uint32(len(s.sendBuf))
}

// ReadDelivered drains all contiguous in-order received bytes.
func (s *Session) ReadDelivered() []byte {
	if s.delivered.Len() == 0 {
		return nil
	}
	out := append([]byte(nil), s.delivered.Bytes()...)
	s.delivered.Reset()
	return out
}

func (s *Session) insertOOO(offset uint32, payload []byte) {
	if len(payload) == 0 {
		return
	}
	if offset < s.rcvNxt {
		diff := s.rcvNxt - offset
		if int(diff) >= len(payload) {
			return
		}
		payload = payload[diff:]
		offset = s.rcvNxt
	}
	if offset >= s.rcvNxt+s.rcvWnd {
		return
	}
	maxKeep := int((s.rcvNxt + s.rcvWnd) - offset)
	if len(payload) > maxKeep {
		payload = payload[:maxKeep]
	}
	if existing, ok := s.oooBuf.Get(offset); ok && len(existing) >= len(payload) {
		return
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	s.oooBuf.Put(offset, cp)
}

func (s *Session) drainContiguous() {
	for {
		chunk, ok := s.oooBuf.Get(s.rcvNxt)
		if !ok {
			// Also check if an overlapping earlier segment wasn't trimmed—all inserts start >= rcvNxt,
			// but a segment at offset < rcvNxt could overlap if an earlier segment covered part of it!
			// Let's scan oooBuf only if needed? Better: check if any key < rcvNxt overlaps rcvNxt!
			var bestOff uint32
			var bestData []byte
			foundOverlap := false
			s.oooBuf.ForEach(func(k uint32, v []byte) {
				if k < s.rcvNxt && k+uint32(len(v)) > s.rcvNxt {
					if !foundOverlap || k < bestOff {
						bestOff = k
						bestData = v
						foundOverlap = true
					}
				} else if k < s.rcvNxt {
					// stale covered segment; clean after loop
				}
			})
			if !foundOverlap {
				break
			}
			s.oooBuf.Delete(bestOff)
			trim := s.rcvNxt - bestOff
			s.delivered.Write(bestData[trim:])
			s.rcvNxt += uint32(len(bestData) - int(trim))
			continue
		}
		s.oooBuf.Delete(s.rcvNxt)
		s.delivered.Write(chunk)
		s.rcvNxt += uint32(len(chunk))
	}
	if s.peerHasFin && s.rcvNxt >= s.peerFinOffset {
		s.peerClosed = true
	}
}

func (s *Session) advanceAck(ackOffset uint32) {
	if ackOffset <= s.sndUna {
		return
	}
	advance := int(ackOffset - s.sndUna)
	if advance > len(s.sendBuf) {
		advance = len(s.sendBuf)
	}
	if advance > 0 {
		rem := len(s.sendBuf) - advance
		if rem > 0 {
			copy(s.sendBuf, s.sendBuf[advance:])
		}
		s.sendBuf = s.sendBuf[:rem]
	}
	s.sndUna = ackOffset
	if s.sndNxt < s.sndUna {
		s.sndNxt = s.sndUna
	}
	kept := s.inflight[:0]
	for _, seg := range s.inflight {
		if seg.offset+uint32(len(seg.data)) > s.sndUna {
			kept = append(kept, seg)
		}
	}
	s.inflight = kept
	s.dupAcks = 0
}

// StepPacket processes a decoded RUDP packet and returns immediate response packets to send.
func (s *Session) StepPacket(pkt Packet, nowNs int64) []Packet {
	s.LastActivityNs = nowNs
	var out []Packet

	switch pkt.Type {
	case TypeConnect:
		if s.isInitiator && (pkt.Flags&FlagSYNACK) != 0 {
			s.connected = true
			if pkt.Window > 0 {
				s.peerWnd = uint32(pkt.Window)
			}
		} else if !s.isInitiator && (pkt.Flags&FlagSYNACK) == 0 {
			s.connected = true
			out = append(out, Packet{
				Type:      TypeConnect,
				Flags:     FlagSYNACK,
				SessionID: s.ID,
				Offset:    0,
				Window:    s.AvailableWnd(),
			})
		}

	case TypeData:
		wasClosed := s.peerClosed
		s.connected = true
		s.insertOOO(pkt.Offset, pkt.Payload)
		s.drainContiguous()
		if (pkt.Flags & FlagFIN) != 0 {
			s.peerHasFin = true
			s.peerFinOffset = pkt.Offset + uint32(len(pkt.Payload))
			if s.rcvNxt >= s.peerFinOffset {
				s.peerClosed = true
			}
		}
		if pkt.Window > 0 {
			s.peerWnd = uint32(pkt.Window)
		}
		out = append(out, Packet{
			Type:      TypeACK,
			Flags:     0,
			SessionID: s.ID,
			Offset:    s.rcvNxt,
			Window:    s.AvailableWnd(),
		})
		if !wasClosed && s.peerClosed {
			out = append(out, Packet{
				Type:      TypeClose,
				Flags:     FlagSYNACK,
				SessionID: s.ID,
				Offset:    s.rcvNxt,
				Window:    s.AvailableWnd(),
			})
		}

	case TypeACK:
		if pkt.Window > 0 {
			s.peerWnd = uint32(pkt.Window)
		}
		if pkt.Offset > s.sndUna {
			s.advanceAck(pkt.Offset)
		} else if pkt.Offset == s.lastAck && s.sndUna < s.sndNxt {
			s.dupAcks++
			// Anti-amplification storm guard (DP-10): at most 1 fast retransmit per sndUna epoch!
			if s.dupAcks == 3 && (!s.hasFastRetrans || s.fastRetransAt < s.sndUna) && len(s.inflight) > 0 {
				s.hasFastRetrans = true
				s.fastRetransAt = s.sndUna
				s.dupAcks = 0
				seg := &s.inflight[0]
				seg.sentNs = nowNs
				seg.retries++
				s.Retransmits++
				out = append(out, Packet{
					Type:      TypeData,
					SessionID: s.ID,
					Offset:    seg.offset,
					Window:    s.AvailableWnd(),
					Payload:   seg.data,
				})
			}
		}
		if pkt.Offset >= s.sndUna {
			s.lastAck = pkt.Offset
		}

	case TypeClose:
		if (pkt.Flags & FlagSYNACK) != 0 {
			if s.localClosed && pkt.Offset >= s.localFinOffset {
				s.localFinAcked = true
			}
		} else {
			s.peerHasFin = true
			s.peerFinOffset = pkt.Offset
			if s.rcvNxt >= s.peerFinOffset {
				s.peerClosed = true
				out = append(out, Packet{
					Type:      TypeClose,
					Flags:     FlagSYNACK,
					SessionID: s.ID,
					Offset:    s.rcvNxt,
					Window:    s.AvailableWnd(),
				})
			} else {
				// Still missing gaps before peerFinOffset -> ACK current rcvNxt so peer retransmits missing DATA!
				out = append(out, Packet{
					Type:      TypeACK,
					SessionID: s.ID,
					Offset:    s.rcvNxt,
					Window:    s.AvailableWnd(),
				})
			}
		}

	case TypeReset:
		s.ResetReceived = true
	}

	return out
}

// StepTick checks RTO timers and queues new window-permitted outbound segments.
func (s *Session) StepTick(nowNs int64) []Packet {
	var out []Packet

	if s.isInitiator && !s.connected {
		if s.connectSentNs == 0 || nowNs-s.connectSentNs >= s.connectRTONs {
			if s.connectSentNs != 0 {
				s.Retransmits++
				s.connectRTONs *= 2
				if s.connectRTONs > maxRTONs {
					s.connectRTONs = maxRTONs
				}
			}
			s.connectSentNs = nowNs
			out = append(out, Packet{
				Type:      TypeConnect,
				SessionID: s.ID,
				Window:    s.AvailableWnd(),
			})
		}
		return out
	}

	// 1. Retransmit timed-out inflight DATA segments
	for i := range s.inflight {
		seg := &s.inflight[i]
		if nowNs-seg.sentNs >= seg.rtoNs {
			seg.retries++
			seg.sentNs = nowNs
			seg.rtoNs *= 2
			if seg.rtoNs > maxRTONs {
				seg.rtoNs = maxRTONs
			}
			s.Retransmits++
			out = append(out, Packet{
				Type:      TypeData,
				SessionID: s.ID,
				Offset:    seg.offset,
				Window:    s.AvailableWnd(),
				Payload:   seg.data,
			})
		}
	}

	// 2. Send new DATA segments up to peerWnd
	wnd := s.peerWnd
	if wnd < MaxPayloadSize {
		wnd = MaxPayloadSize
	}
	for {
		unackedBytes := s.sndNxt - s.sndUna
		if unackedBytes >= wnd {
			break
		}
		bufIdx := int(s.sndNxt - s.sndUna)
		avail := len(s.sendBuf) - bufIdx
		if avail <= 0 {
			break
		}
		take := avail
		if take > MaxPayloadSize {
			take = MaxPayloadSize
		}
		if uint32(take) > wnd-unackedBytes {
			take = int(wnd - unackedBytes)
		}
		if take <= 0 {
			break
		}
		chunk := make([]byte, take)
		copy(chunk, s.sendBuf[bufIdx:bufIdx+take])
		off := s.sndNxt
		s.sndNxt += uint32(take)
		s.inflight = append(s.inflight, inflightSeg{
			offset: off,
			data:   chunk,
			sentNs: nowNs,
			rtoNs:  initialRTONs,
		})
		out = append(out, Packet{
			Type:      TypeData,
			SessionID: s.ID,
			Offset:    off,
			Window:    s.AvailableWnd(),
			Payload:   chunk,
		})
	}

	// 3. Send / retransmit CLOSE once all outbound data is sent and acknowledged (or sent)
	if s.localClosed && !s.localFinAcked && s.sndNxt == s.localFinOffset && s.sndUna == s.localFinOffset {
		if !s.localFinSent || nowNs-s.localFinSentNs >= s.localFinRTONs {
			if s.localFinSent {
				s.Retransmits++
				s.localFinRTONs *= 2
				if s.localFinRTONs > maxRTONs {
					s.localFinRTONs = maxRTONs
				}
			}
			s.localFinSent = true
			s.localFinSentNs = nowNs
			out = append(out, Packet{
				Type:      TypeClose,
				SessionID: s.ID,
				Offset:    s.localFinOffset,
				Window:    s.AvailableWnd(),
			})
		}
	}

	return out
}

type serverSessionEntry struct {
	sess *Session
	addr *net.UDPAddr
}

// Listener hosts multiplexed reliable RUDP echo sessions over a single UDP socket.
type Listener struct {
	pc          *net.UDPConn
	idleTimeout time.Duration
	windowBytes int

	mu       sync.Mutex
	sessions *mapx.Map[uint32, *serverSessionEntry]
	closing  atomic.Bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	once     sync.Once
}

// NewListener creates a Listener bound to pc.
func NewListener(pc *net.UDPConn, idleTimeout time.Duration, windowBytes int) *Listener {
	if idleTimeout <= 0 {
		idleTimeout = 5000 * time.Millisecond
	}
	if windowBytes <= 0 || windowBytes > 65535 {
		windowBytes = DefaultWindow
	}
	return &Listener{
		pc:          pc,
		idleTimeout: idleTimeout,
		windowBytes: windowBytes,
		sessions:    mapx.New[uint32, *serverSessionEntry](u32Hash, u32Eq),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
}

// Serve runs the UDP receive loop and RTO timer loop until Close is called.
func (l *Listener) Serve() error {
	defer close(l.doneCh)
	rxCh := make(chan struct {
		pkt  Packet
		addr *net.UDPAddr
	}, 1024)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, raddr, err := l.pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			pkt, derr := DecodePacket(buf[:n])
			if derr != nil {
				continue // drop corrupted packets silently!
			}
			select {
			case rxCh <- struct {
				pkt  Packet
				addr *net.UDPAddr
			}{pkt: pkt, addr: raddr}:
			case <-l.stopCh:
				return
			}
		}
	}()

	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()

	sendPkts := func(addr *net.UDPAddr, pkts []Packet) {
		for _, p := range pkts {
			raw := EncodePacket(p)
			_, _ = l.pc.WriteToUDP(raw, addr)
		}
	}

	for {
		select {
		case <-l.stopCh:
			return nil

		case item := <-rxCh:
			nowNs := time.Now().UnixNano()
			l.mu.Lock()
			ent, exists := l.sessions.Get(item.pkt.SessionID)
			if !exists {
				if item.pkt.Type == TypeConnect && (item.pkt.Flags&FlagSYNACK) == 0 {
					s := NewSession(item.pkt.SessionID, false, l.windowBytes, nowNs)
					ent = &serverSessionEntry{sess: s, addr: item.addr}
					l.sessions.Put(item.pkt.SessionID, ent)
				} else {
					l.mu.Unlock()
					continue
				}
			}
			ent.addr = item.addr
			resp := ent.sess.StepPacket(item.pkt, nowNs)
			if del := ent.sess.ReadDelivered(); len(del) > 0 {
				ent.sess.QueueWrite(del)
			}
			if ent.sess.PeerClosed() {
				ent.sess.CloseWrite()
			}
			tickOut := ent.sess.StepTick(nowNs)
			addr := ent.addr
			l.mu.Unlock()

			sendPkts(addr, resp)
			sendPkts(addr, tickOut)

		case <-ticker.C:
			nowNs := time.Now().UnixNano()
			type toSend struct {
				addr *net.UDPAddr
				pkts []Packet
			}
			var sends []toSend
			var evictIDs []uint32

			l.mu.Lock()
			l.sessions.ForEach(func(id uint32, ent *serverSessionEntry) {
				if nowNs-ent.sess.LastActivityNs >= int64(l.idleTimeout) {
					evictIDs = append(evictIDs, id)
					return
				}
				pkts := ent.sess.StepTick(nowNs)
				if len(pkts) > 0 {
					sends = append(sends, toSend{addr: ent.addr, pkts: pkts})
				}
			})
			for _, id := range evictIDs {
				l.sessions.Delete(id)
			}
			l.mu.Unlock()

			for _, ts := range sends {
				sendPkts(ts.addr, ts.pkts)
			}
		}
	}
}

// ActiveSessionCount returns the number of currently tracked sessions (for tests/monitoring).
func (l *Listener) ActiveSessionCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessions.Len()
}

// Close shuts down the listener cleanly.
func (l *Listener) Close() {
	l.once.Do(func() {
		l.closing.Store(true)
		close(l.stopCh)
		_ = l.pc.Close()
		<-l.doneCh
	})
}

// TransferSession runs a single reliable bidirectional echo session over UDP to serverAddr.
func TransferSession(serverAddr string, sessionID uint32, input []byte, timeout time.Duration) (echoed []byte, retransmits uint64, err error) {
	raddr, err := net.ResolveUDPAddr("udp", serverAddr)
	if err != nil {
		return nil, 0, err
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()

	nowNs := time.Now().UnixNano()
	sess := NewSession(sessionID, true, DefaultWindow, nowNs)
	sess.QueueWrite(input)
	sess.CloseWrite()

	rxCh := make(chan Packet, 256)
	readStop := make(chan struct{})
	defer close(readStop)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := conn.Read(buf)
			if rerr != nil {
				return
			}
			pkt, derr := DecodePacket(buf[:n])
			if derr != nil || pkt.SessionID != sessionID {
				continue
			}
			select {
			case rxCh <- pkt:
			case <-readStop:
				return
			}
		}
	}()

	sendAll := func(pkts []Packet) {
		for _, p := range pkts {
			raw := EncodePacket(p)
			_, _ = conn.Write(raw)
		}
	}

	// Send initial CONNECT
	sendAll(sess.StepTick(nowNs))

	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()

	var out bytes.Buffer
	for {
		if time.Now().After(deadline) {
			return nil, sess.Retransmits, errors.New("rudpx: transfer session timed out")
		}
		select {
		case pkt := <-rxCh:
			nowNs = time.Now().UnixNano()
			resp := sess.StepPacket(pkt, nowNs)
			if del := sess.ReadDelivered(); len(del) > 0 {
				out.Write(del)
			}
			sendAll(resp)
			sendAll(sess.StepTick(nowNs))
			if sess.PeerClosed() && sess.LocalFinAcked() {
				return out.Bytes(), sess.Retransmits, nil
			}
		case <-ticker.C:
			nowNs = time.Now().UnixNano()
			sendAll(sess.StepTick(nowNs))
			if sess.PeerClosed() && sess.LocalFinAcked() {
				return out.Bytes(), sess.Retransmits, nil
			}
		}
	}
}

func randomSessionID() uint32 {
	var b [4]byte
	var ent logx.SystemEntropy
	_ = ent.ReadBytes(b[:])
	id := cborx.ReadBE32(b[:])
	if id == 0 {
		id = 1
	}
	return id
}

// CLI runs the rudp-stream command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: rudp-stream <serve|transfer> ...\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "serve":
		listenAddr := ""
		idleTimeoutMs := int64(5000)
		windowBytes := int64(DefaultWindow)

		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--listen":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --listen requires a value\n")
					return 2
				}
				i++
				listenAddr = rest[i]
			case "--idle-timeout-ms":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --idle-timeout-ms requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "rudp-stream: invalid --idle-timeout-ms\n")
					return 2
				}
				idleTimeoutMs = v
			case "--window-bytes":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --window-bytes requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 || v > 65535 {
					_, _ = io.WriteString(stderr, "rudp-stream: invalid --window-bytes\n")
					return 2
				}
				windowBytes = v
			default:
				_, _ = io.WriteString(stderr, "rudp-stream: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}

		if listenAddr == "" {
			_, _ = io.WriteString(stderr, "rudp-stream: --listen is required\n")
			return 2
		}
		uaddr, err := net.ResolveUDPAddr("udp", listenAddr)
		if err != nil {
			_, _ = io.WriteString(stderr, "rudp-stream: resolve listen: "+err.Error()+"\n")
			return 1
		}
		pc, err := net.ListenUDP("udp", uaddr)
		if err != nil {
			_, _ = io.WriteString(stderr, "rudp-stream: listen failed: "+err.Error()+"\n")
			return 1
		}

		ln := NewListener(pc, time.Duration(idleTimeoutMs)*time.Millisecond, int(windowBytes))
		_, _ = io.WriteString(stdout, "READY "+pc.LocalAddr().String()+"\n")
		if f, ok := stdout.(*os.File); ok {
			_ = f.Sync()
		}

		errCh := make(chan error, 1)
		go func() {
			errCh <- ln.Serve()
		}()

		http1x.WaitGracefulShutdown(stdin, func() {
			ln.Close()
		})
		if serr := <-errCh; serr != nil {
			_, _ = io.WriteString(stderr, "rudp-stream: "+serr.Error()+"\n")
			return 1
		}
		return 0

	case "transfer":
		serverAddr := ""
		sessions := int64(1)
		inDir := ""
		outDir := ""
		timeoutMs := int64(15000)

		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--server":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --server requires a value\n")
					return 2
				}
				i++
				serverAddr = rest[i]
			case "--sessions":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --sessions requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "rudp-stream: invalid --sessions\n")
					return 2
				}
				sessions = v
			case "--in-dir":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --in-dir requires a value\n")
					return 2
				}
				i++
				inDir = rest[i]
			case "--out-dir":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --out-dir requires a value\n")
					return 2
				}
				i++
				outDir = rest[i]
			case "--timeout-ms":
				if i+1 >= len(rest) {
					_, _ = io.WriteString(stderr, "rudp-stream: --timeout-ms requires a value\n")
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "rudp-stream: invalid --timeout-ms\n")
					return 2
				}
				timeoutMs = v
			default:
				_, _ = io.WriteString(stderr, "rudp-stream: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}

		if serverAddr == "" || inDir == "" || outDir == "" {
			_, _ = io.WriteString(stderr, "rudp-stream: --server, --in-dir, and --out-dir are required\n")
			return 2
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			_, _ = io.WriteString(stderr, "rudp-stream: mkdir out-dir: "+err.Error()+"\n")
			return 1
		}

		baseSID := randomSessionID()
		var wg sync.WaitGroup
		var totalBytes atomic.Int64
		var totalRetrans atomic.Uint64
		var firstErrMu sync.Mutex
		var firstErr error

		for k := int64(0); k < sessions; k++ {
			wg.Add(1)
			go func(idx int64) {
				defer wg.Done()
				name := "session_" + coreio.FormatIntDecimal(idx) + ".bin"
				inData, rerr := os.ReadFile(filepath.Join(inDir, name))
				if rerr != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = rerr
					}
					firstErrMu.Unlock()
					return
				}
				echoed, retx, terr := TransferSession(serverAddr, baseSID+uint32(idx), inData, time.Duration(timeoutMs)*time.Millisecond)
				if terr != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = terr
					}
					firstErrMu.Unlock()
					return
				}
				if !coreio.EqualBytes(inData, echoed) {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = errors.New("rudpx: echoed payload mismatch on " + name)
					}
					firstErrMu.Unlock()
					return
				}
				if werr := os.WriteFile(filepath.Join(outDir, name), echoed, 0o644); werr != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = werr
					}
					firstErrMu.Unlock()
					return
				}
				totalBytes.Add(int64(len(echoed)))
				totalRetrans.Add(retx)
			}(k)
		}
		wg.Wait()

		if firstErr != nil {
			_, _ = io.WriteString(stderr, "rudp-stream: "+firstErr.Error()+"\n")
			return 1
		}

		obj := jsonx.ObjectVal()
		obj.ObjSet("sessions", jsonx.IntVal(sessions))
		obj.ObjSet("total_bytes", jsonx.IntVal(totalBytes.Load()))
		obj.ObjSet("retransmits", jsonx.UintVal(totalRetrans.Load()))
		obj.ObjSet("all_ok", jsonx.BoolVal(true))
		enc, _ := jsonx.EncodeCompact(obj)
		enc = append(enc, '\n')
		_, _ = stdout.Write(enc)
		return 0

	default:
		_, _ = io.WriteString(stderr, "rudp-stream: unknown subcommand: "+sub+"\n")
		return 2
	}
}
