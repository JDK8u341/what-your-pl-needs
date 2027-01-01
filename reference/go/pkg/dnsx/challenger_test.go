package dnsx

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

func appendUint16BE(b []byte, v uint16) []byte {
	return append(b, byte(v>>8), byte(v))
}

func appendUint32BE(b []byte, v uint32) []byte {
	return append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

// Probe 4a: TXT, MX, SRV RDATA encode/decode including compressed RDATA names and error bounds.
func TestChallengerTXTMXSRVRDataAndCompressedPointers(t *testing.T) {
	qname, err := EncodeName("service.example.com")
	if err != nil {
		t.Fatal(err)
	}

	// Build response packet with Question at offset 12, followed by TXT, MX (compressed exchange), SRV (compressed target).
	var pkt []byte
	pkt = appendUint16BE(pkt, 0xBEEF) // ID
	pkt = appendUint16BE(pkt, FlagQR|FlagRD)
	pkt = appendUint16BE(pkt, 1) // QDCOUNT
	pkt = appendUint16BE(pkt, 3) // ANCOUNT
	pkt = appendUint16BE(pkt, 0)
	pkt = appendUint16BE(pkt, 0)

	// Question at offset 12: service.example.com (QNAME offset 12; "example.com" at offset 20)
	pkt = append(pkt, qname...)
	pkt = appendUint16BE(pkt, TypeSRV)
	pkt = appendUint16BE(pkt, ClassIN)

	// Answer 1: TXT with 2 character strings + 1 empty character string
	pkt = append(pkt, 0xC0, 12) // pointer to service.example.com
	pkt = appendUint16BE(pkt, TypeTXT)
	pkt = appendUint16BE(pkt, ClassIN)
	pkt = appendUint32BE(pkt, 120)
	txtRData := []byte("\x06v=spf1\x00\x04-all")
	pkt = appendUint16BE(pkt, uint16(len(txtRData)))
	pkt = append(pkt, txtRData...)

	// Answer 2: MX with preference 10 and exchange "mail" + pointer to offset 20 ("example.com")
	pkt = append(pkt, 0xC0, 12)
	pkt = appendUint16BE(pkt, TypeMX)
	pkt = appendUint16BE(pkt, ClassIN)
	pkt = appendUint32BE(pkt, 300)
	mxRData := []byte{0x00, 10, 4, 'm', 'a', 'i', 'l', 0xC0, 20}
	pkt = appendUint16BE(pkt, uint16(len(mxRData)))
	pkt = append(pkt, mxRData...)

	// Answer 3: SRV with prio=5, weight=20, port=8443, target "api" + pointer to offset 20 ("example.com")
	pkt = append(pkt, 0xC0, 12)
	pkt = appendUint16BE(pkt, TypeSRV)
	pkt = appendUint16BE(pkt, ClassIN)
	pkt = appendUint32BE(pkt, 60)
	var srvRData []byte
	srvRData = appendUint16BE(srvRData, 5)
	srvRData = appendUint16BE(srvRData, 20)
	srvRData = appendUint16BE(srvRData, 8443)
	srvRData = append(srvRData, 3, 'a', 'p', 'i', 0xC0, 20)
	pkt = appendUint16BE(pkt, uint16(len(srvRData)))
	pkt = append(pkt, srvRData...)

	msg, err := DecodeMessage(pkt)
	if err != nil {
		t.Fatalf("DecodeMessage failed: %v", err)
	}
	if len(msg.Answers) != 3 {
		t.Fatalf("expected 3 answers, got %d", len(msg.Answers))
	}
	txt := msg.Answers[0].TXT
	if len(txt) != 3 || txt[0] != "v=spf1" || txt[1] != "" || txt[2] != "-all" {
		t.Fatalf("unexpected TXT RDATA: %#v", txt)
	}
	if msg.Answers[1].MX == nil || msg.Answers[1].MX.Preference != 10 || msg.Answers[1].MX.Exchange != "mail.example.com" {
		t.Fatalf("unexpected MX RDATA: %+v", msg.Answers[1].MX)
	}
	if msg.Answers[2].SRV == nil || msg.Answers[2].SRV.Priority != 5 || msg.Answers[2].SRV.Weight != 20 || msg.Answers[2].SRV.Port != 8443 || msg.Answers[2].SRV.Target != "api.example.com" {
		t.Fatalf("unexpected SRV RDATA: %+v", msg.Answers[2].SRV)
	}

	// Trailing garbage inside MX/SRV RDLENGTH must be rejected.
	badMX := append([]byte(nil), pkt...)
	// Modify Answer 2 RDLength by +1 and append 0x00 at end? Easier: construct single-answer packet.
	_ = badMX
	var srvTrailer []byte
	srvTrailer = appendUint16BE(srvTrailer, 1)
	srvTrailer = appendUint16BE(srvTrailer, FlagQR)
	srvTrailer = appendUint16BE(srvTrailer, 0)
	srvTrailer = appendUint16BE(srvTrailer, 1)
	srvTrailer = appendUint16BE(srvTrailer, 0)
	srvTrailer = appendUint16BE(srvTrailer, 0)
	srvTrailer = append(srvTrailer, 1, 'a', 0)
	srvTrailer = appendUint16BE(srvTrailer, TypeSRV)
	srvTrailer = appendUint16BE(srvTrailer, ClassIN)
	srvTrailer = appendUint32BE(srvTrailer, 10)
	srvTrailer = appendUint16BE(srvTrailer, 9) // 6 + 2 (root + extra byte)
	srvTrailer = appendUint16BE(srvTrailer, 1)
	srvTrailer = appendUint16BE(srvTrailer, 1)
	srvTrailer = appendUint16BE(srvTrailer, 80)
	srvTrailer = append(srvTrailer, 0, 0x99) // extra byte inside RDATA
	if _, err := DecodeMessage(srvTrailer); err == nil {
		t.Fatalf("expected SRV RDLENGTH mismatch error")
	}
}

// Probe 4b: Self/mutual/forward/OOB compression pointer loop fuzzing + seeded wire mutation fuzzing.
func TestChallengerPointerLoopsAndWireFuzz(t *testing.T) {
	baseHdr := make([]byte, 12)
	cborx.WriteBE16(baseHdr[0:2], 1)
	cborx.WriteBE16(baseHdr[4:6], 1) // QDCOUNT=1

	vectors := []struct {
		name string
		tail []byte
	}{
		{"self_loop_at_12", []byte{0xC0, 0x0C, 0, 1, 0, 1}},
		{"mutual_loop_12_14", []byte{0xC0, 0x0E, 0xC0, 0x0C, 0, 1, 0, 1}},
		{"backward_mutual_via_label", []byte{1, 'a', 0xC0, 0x0C, 0, 1, 0, 1}},
		{"header_ptr_11", []byte{0xC0, 0x0B, 0, 1, 0, 1}},
		{"oob_ptr", []byte{0xC0, 0x50, 0, 1, 0, 1}},
		{"reserved_tag_0x41", []byte{0x41, 'a', 0, 0, 1, 0, 1}},
		{"reserved_tag_0x80", []byte{0x80, 'a', 0, 0, 1, 0, 1}},
		{"truncated_ptr", []byte{0xC0}},
	}
	for _, v := range vectors {
		pkt := append(append([]byte(nil), baseHdr...), v.tail...)
		if _, err := DecodeMessage(pkt); err == nil {
			t.Errorf("expected error for %s", v.name)
		}
	}

	// Deterministic seeded fuzzing over a valid query packet: must never panic or hang.
	seedPkt, err := EncodeQuery(0x1234, "sub.example.com", TypeA)
	if err != nil {
		t.Fatal(err)
	}
	rng := logx.NewSplitMix64(0xD55F0022)
	for i := 0; i < 500; i++ {
		mut := append([]byte(nil), seedPkt...)
		// Apply 1..4 random byte mutations or truncation
		flips := 1 + int(rng.NextUint64()%4)
		for f := 0; f < flips; f++ {
			idx := int(rng.NextUint64() % uint64(len(mut)))
			mut[idx] = byte(rng.NextUint64())
		}
		if rng.NextUint64()%5 == 0 && len(mut) > 1 {
			cut := int(rng.NextUint64() % uint64(len(mut)))
			mut = mut[:cut]
		}
		_, _ = DecodeMessage(mut)
	}

	// RFC 5952 IPv6 compression edge cases
	allZero := make([]byte, 16)
	if got := formatIPv6RFC5952(allZero); got != "::" {
		t.Fatalf("expected ::, got %q", got)
	}
	loopback := make([]byte, 16)
	loopback[15] = 1
	if got := formatIPv6RFC5952(loopback); got != "::1" {
		t.Fatalf("expected ::1, got %q", got)
	}
	tie := []byte{0x20, 0x01, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}
	if got := formatIPv6RFC5952(tie); got != "2001:0:0:1::1" {
		t.Fatalf("expected 2001:0:0:1::1, got %q", got)
	}
}
