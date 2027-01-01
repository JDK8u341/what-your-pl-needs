package dnsx

import (
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func buildTestDNSResponse(id uint16, flags uint16, qname []byte, qtype uint16, answers [][]byte) []byte {
	var pkt []byte
	var hdr [12]byte
	binary.BigEndian.PutUint16(hdr[0:2], id)
	binary.BigEndian.PutUint16(hdr[2:4], flags)
	binary.BigEndian.PutUint16(hdr[4:6], 1)
	binary.BigEndian.PutUint16(hdr[6:8], uint16(len(answers)))
	pkt = append(pkt, hdr[:]...)
	pkt = append(pkt, qname...)
	var qt [4]byte
	binary.BigEndian.PutUint16(qt[0:2], qtype)
	binary.BigEndian.PutUint16(qt[2:4], ClassIN)
	pkt = append(pkt, qt[:]...)
	for _, a := range answers {
		pkt = append(pkt, a...)
	}
	return pkt
}

func TestDNSCodecAndPointerGuards(t *testing.T) {
	q, err := EncodeQuery(0x1234, "www.example.com", TypeA)
	if err != nil {
		t.Fatalf("EncodeQuery: %v", err)
	}
	msg, err := DecodeMessage(q)
	if err != nil {
		t.Fatalf("DecodeMessage(query): %v", err)
	}
	if msg.Header.ID != 0x1234 || len(msg.Questions) != 1 || msg.Questions[0].Name != "www.example.com" {
		t.Fatalf("unexpected decoded query: %+v", msg)
	}

	// Self-loop pointer at offset 12: 0xC0 0x0C
	selfLoop := []byte{
		0x12, 0x34, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0,
		0xC0, 0x0C, 0, 1, 0, 1,
	}
	if _, err := DecodeMessage(selfLoop); err == nil {
		t.Fatal("expected error for self-loop compression pointer")
	}

	// Mutual loop: offset 12 -> 14, offset 14 -> 12
	mutualLoop := []byte{
		0x12, 0x34, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0,
		0xC0, 0x0E, 0xC0, 0x0C, 0, 1, 0, 1,
	}
	if _, err := DecodeMessage(mutualLoop); err == nil {
		t.Fatal("expected error for mutual loop compression pointer")
	}

	// Out-of-bounds pointer
	oob := []byte{
		0x12, 0x34, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0,
		0xC0, 0x99, 0, 1, 0, 1,
	}
	if _, err := DecodeMessage(oob); err == nil {
		t.Fatal("expected error for OOB compression pointer")
	}

	// Reserved tag 0x40
	resTag := []byte{
		0x12, 0x34, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0,
		0x41, 'a', 0, 0, 1, 0, 1,
	}
	if _, err := DecodeMessage(resTag); err == nil {
		t.Fatal("expected error for reserved label tag")
	}

	// IPv6 RFC 5952 formatting
	ip6 := []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	if got := formatIPv6RFC5952(ip6); got != "2001:db8::1" {
		t.Fatalf("formatIPv6RFC5952 = %q, want 2001:db8::1", got)
	}
}

func TestDNSResolveRetryAndTCFallback(t *testing.T) {
	udpPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpPC.Close()
	addr := udpPC.LocalAddr().String()

	tcpLn, err := net.Listen("tcp", addr)
	if err != nil {
		// On some systems UDP port 0 and TCP same port may collide; use separate or retry
		t.Skipf("could not bind TCP on same UDP port %s: %v", addr, err)
	}
	defer tcpLn.Close()

	var udpCount atomic.Int32
	go func() {
		buf := make([]byte, 2048)
		for {
			n, raddr, rerr := udpPC.ReadFrom(buf)
			if rerr != nil {
				return
			}
			c := udpCount.Add(1)
			if c == 1 {
				continue // silently drop first UDP packet
			}
			req, derr := DecodeMessage(buf[:n])
			if derr != nil {
				continue
			}
			qname, _ := EncodeName(req.Questions[0].Name)
			// Return TC=1 truncated response
			resp := buildTestDNSResponse(req.Header.ID, FlagQR|FlagRD|FlagTC, qname, req.Questions[0].Type, nil)
			_, _ = udpPC.WriteTo(resp, raddr)
		}
	}()

	go func() {
		for {
			c, aerr := tcpLn.Accept()
			if aerr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var lbuf [2]byte
				if _, err := io.ReadFull(conn, lbuf[:]); err != nil {
					return
				}
				qlen := int(binary.BigEndian.Uint16(lbuf[:]))
				qbuf := make([]byte, qlen)
				if _, err := io.ReadFull(conn, qbuf); err != nil {
					return
				}
				req, err := DecodeMessage(qbuf)
				if err != nil {
					return
				}
				qname, _ := EncodeName(req.Questions[0].Name)
				// Answer pointing to offset 12 via 0xC0 0x0C
				ans := []byte{
					0xC0, 0x0C,
					0, 1, // A
					0, 1, // IN
					0, 0, 1, 44, // TTL 300
					0, 4, // RDLEN 4
					93, 184, 216, 34,
				}
				resp := buildTestDNSResponse(req.Header.ID, FlagQR|FlagRD, qname, req.Questions[0].Type, [][]byte{ans})
				var outLen [2]byte
				binary.BigEndian.PutUint16(outLen[:], uint16(len(resp)))
				_, _ = conn.Write(outLen[:])
				_, _ = conn.Write(resp)
			}(c)
		}
	}()

	msg, err := Resolve(addr, "example.com", TypeA, ResolveOpts{
		Timeout: 150 * time.Millisecond,
		Retries: 2,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if msg.Transport != "tcp" || !msg.TruncatedFallback {
		t.Fatalf("expected tcp fallback, got transport=%q fallback=%v", msg.Transport, msg.TruncatedFallback)
	}
	if len(msg.Answers) != 1 || msg.Answers[0].Addr != "93.184.216.34" {
		t.Fatalf("unexpected answers: %+v", msg.Answers)
	}
	j, err := jsonx.EncodeCompact(MessageToJSON(msg, "example.com", TypeA))
	if err != nil || len(j) == 0 {
		t.Fatalf("MessageToJSON failed: %v", err)
	}
}
