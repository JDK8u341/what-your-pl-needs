package rudpx

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

func TestRUDPPacketCodecAndEchoSessions(t *testing.T) {
	pkt := Packet{
		Type:      TypeData,
		Flags:     0,
		SessionID: 42,
		Offset:    1024,
		Window:    32768,
		Payload:   []byte("hello-rudp"),
	}
	raw := EncodePacket(pkt)
	dec, err := DecodePacket(raw)
	if err != nil || dec.SessionID != 42 || !bytes.Equal(dec.Payload, pkt.Payload) {
		t.Fatalf("DecodePacket mismatch: err=%v dec=%+v", err, dec)
	}
	// Bitflip corrupts CRC
	raw[len(raw)-1] ^= 0x01
	if _, err := DecodePacket(raw); err == nil {
		t.Fatal("expected CRC32 failure on bitflip")
	}

	uaddr, _ := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	pc, err := net.ListenUDP("udp", uaddr)
	if err != nil {
		t.Fatal(err)
	}
	ln := NewListener(pc, 500*time.Millisecond, DefaultWindow)
	go func() { _ = ln.Serve() }()
	defer ln.Close()

	// Test 4 concurrent 32KB sessions
	payload := bytes.Repeat([]byte("RUDP-ECHO-BLOCK-0123456789ABCDEF"), 1024)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id uint32) {
			defer wg.Done()
			echoed, _, err := TransferSession(pc.LocalAddr().String(), 1000+id, payload, 5*time.Second)
			if err != nil {
				t.Errorf("session %d failed: %v", id, err)
				return
			}
			if !bytes.Equal(echoed, payload) {
				t.Errorf("session %d payload mismatch: got %d want %d", id, len(echoed), len(payload))
			}
		}(uint32(i))
	}
	wg.Wait()
}
