package rudpx

import (
	"bytes"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
)

// Probe 7a: Canonical 20B 0x5255 header layout & exhaustive 1-bit CRC-32 corruption rejection.
func TestChallengerHeaderCRC32EveryBitFlipRejected(t *testing.T) {
	pkt := Packet{
		Type:      TypeData,
		Flags:     FlagFIN,
		SessionID: 0x11223344,
		Offset:    0x00001000,
		Window:    32768,
		Payload:   []byte("rudp-integrity-probe-payload"),
	}
	wire := EncodePacket(pkt)
	if len(wire) != 20+len(pkt.Payload) {
		t.Fatalf("expected 20B header + payload, got %d bytes", len(wire))
	}
	if cborx.ReadBE16(wire[0:2]) != 0x5255 {
		t.Fatalf("expected magic 0x5255, got 0x%04x", cborx.ReadBE16(wire[0:2]))
	}
	if cborx.ReadBE32(wire[4:8]) != 0x11223344 || cborx.ReadBE32(wire[8:12]) != 0x1000 {
		t.Fatalf("canonical big-endian SessionID/Offset mismatch")
	}

	// Flip every single bit in header and payload -> every mutation must be rejected.
	for byteIdx := 0; byteIdx < len(wire); byteIdx++ {
		for bit := uint(0); bit < 8; bit++ {
			corrupt := append([]byte(nil), wire...)
			corrupt[byteIdx] ^= 1 << bit
			if _, err := DecodePacket(corrupt); err == nil {
				t.Fatalf("corrupted bit (%d, %d) was NOT rejected by DecodePacket", byteIdx, bit)
			}
		}
	}

	// Truncated header & mismatched payload length must be rejected.
	if _, err := DecodePacket(wire[:19]); err == nil {
		t.Fatalf("expected short packet rejection")
	}
	if _, err := DecodePacket(append(append([]byte(nil), wire...), 0x00)); err == nil {
		t.Fatalf("expected trailing byte length mismatch rejection")
	}
}

// Probe 7b: Half-open idle session expiry on Listener + anti-amplification dup-ACK storm guard.
func TestChallengerHalfOpenIdleExpiryAndAntiStorm(t *testing.T) {
	uaddr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenUDP("udp", uaddr)
	if err != nil {
		t.Fatal(err)
	}
	ln := NewListener(pc, 120*time.Millisecond, DefaultWindow)
	go func() { _ = ln.Serve() }()
	defer ln.Close()

	c, err := net.DialUDP("udp", nil, pc.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Send CONNECT and also inject garbage CRC packet; verify garbage ignored & session expires when idle.
	_, _ = c.Write([]byte("BADMAGIC_CORRUPT_CRC_PACKET_0123456789"))
	_, _ = c.Write(EncodePacket(Packet{Type: TypeConnect, SessionID: 0xDEAD0001, Window: DefaultWindow}))

	buf := make([]byte, 2048)
	_ = c.SetReadDeadline(time.Now().Add(1 * time.Second))
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("expected SYN_ACK: %v", err)
	}
	ackPkt, err := DecodePacket(buf[:n])
	if err != nil || ackPkt.Type != TypeConnect || (ackPkt.Flags&FlagSYNACK) == 0 {
		t.Fatalf("unexpected SYN_ACK packet: %+v err=%v", ackPkt, err)
	}
	if ln.ActiveSessionCount() != 1 {
		t.Fatalf("expected 1 active session, got %d", ln.ActiveSessionCount())
	}

	// Wait past idleTimeout (120ms) and verify half-open session is evicted.
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ln.ActiveSessionCount() == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ln.ActiveSessionCount() != 0 {
		t.Fatalf("half-open idle session did not expire: count=%d", ln.ActiveSessionCount())
	}

	// Sans-I/O anti-amplification dup-ACK storm guard: 12 dup ACKs must trigger at most 1 fast retransmit.
	s := NewSession(77, false, DefaultWindow, 1000)
	s.QueueWrite(make([]byte, 2048))
	pkts := s.StepTick(1000)
	if len(pkts) != 2 {
		t.Fatalf("expected 2 initial segments, got %d", len(pkts))
	}
	for i := 0; i < 12; i++ {
		_ = s.StepPacket(Packet{Type: TypeACK, SessionID: 77, Offset: 0, Window: DefaultWindow}, int64(1100+i))
	}
	if s.Retransmits != 1 {
		t.Fatalf("expected exactly 1 fast retransmit under dup-ACK storm, got %d", s.Retransmits)
	}
}

// Probe 7c: Server must NOT prematurely evict a session at 500ms after LocalFinAcked
// when Server->Client TypeClose(FlagSYNACK) is lost and client retries past 650ms.
func TestChallengerFinAckDropPast650msStillCompletes(t *testing.T) {
	srvPC, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	ln := NewListener(srvPC, 2*time.Second, DefaultWindow)
	go func() { _ = ln.Serve() }()
	defer ln.Close()

	relayFront, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer relayFront.Close()

	relayBack, err := net.DialUDP("udp", nil, srvPC.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer relayBack.Close()

	var mu sync.Mutex
	var cliAddr *net.UDPAddr
	var cliFinAckSeenAt time.Time
	var droppedFinAcks atomic.Int64

	var wg sync.WaitGroup
	wg.Add(2)
	// Client -> Server
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, raddr, rerr := relayFront.ReadFromUDP(buf)
			if rerr != nil {
				return
			}
			raw := append([]byte(nil), buf[:n]...)
			if pkt, derr := DecodePacket(raw); derr == nil && pkt.Type == TypeClose && (pkt.Flags&FlagSYNACK) != 0 {
				mu.Lock()
				if cliFinAckSeenAt.IsZero() {
					cliFinAckSeenAt = time.Now()
				}
				mu.Unlock()
			}
			mu.Lock()
			cliAddr = raddr
			mu.Unlock()
			_, _ = relayBack.Write(raw)
		}
	}()
	// Server -> Client: drop TypeClose(FlagSYNACK) until >700ms after client acked server FIN
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, rerr := relayBack.Read(buf)
			if rerr != nil {
				return
			}
			raw := append([]byte(nil), buf[:n]...)
			if pkt, derr := DecodePacket(raw); derr == nil && pkt.Type == TypeClose && (pkt.Flags&FlagSYNACK) != 0 {
				mu.Lock()
				tAck := cliFinAckSeenAt
				mu.Unlock()
				if tAck.IsZero() || time.Since(tAck) < 700*time.Millisecond {
					droppedFinAcks.Add(1)
					continue
				}
			}
			mu.Lock()
			ca := cliAddr
			mu.Unlock()
			if ca != nil {
				_, _ = relayFront.WriteToUDP(raw, ca)
			}
		}
	}()

	payload := []byte("rudp-fin-ack-drop-recovery-payload")
	echoed, _, err := TransferSession(relayFront.LocalAddr().String(), 0xCAFE5701, payload, 4*time.Second)
	_ = relayFront.Close()
	_ = relayBack.Close()
	wg.Wait()

	if err != nil {
		t.Fatalf("TransferSession failed when Server->Client FIN_ACK was dropped >700ms: %v (dropped=%d)", err, droppedFinAcks.Load())
	}
	if !bytes.Equal(echoed, payload) {
		t.Fatalf("echoed payload mismatch: got %q want %q", echoed, payload)
	}
	if droppedFinAcks.Load() < 1 {
		t.Fatalf("expected at least 1 dropped Server->Client FIN_ACK, got %d", droppedFinAcks.Load())
	}
}
