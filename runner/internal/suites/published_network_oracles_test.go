package suites

import (
	"encoding/binary"
	"testing"
)

func TestPublishedDNSFixture(t *testing.T) {
	// A ordinary query with one zero-terminated label and an A/IN question.
	req := make([]byte, 12)
	req[5] = 1
	req = append(req, 1, 'q', 0, 0, 1, 0, 1)
	packet, e := s51StressResponse(req, len(req))
	if e != nil {
		t.Fatal(e)
	}
	if binary.BigEndian.Uint16(packet[6:8]) != 100 || len(packet) <= 512 {
		t.Fatal("not a large TCP answer")
	}
	if s51CheckStress([]byte(`{"rcode_name":"NOERROR","answers":[{}]}`), "q", uint16(0)) == nil {
		t.Fatal("incorrect DNS results accepted")
	}
}
func TestPublishedRESPReplies(t *testing.T) {
	if s54MatchesReply(0, 2, s54Val{prefix: ':', num: 0}) || s54MatchesReply(0, 3, s54Val{prefix: '$', bytes: []byte("v:0:0")}) {
		t.Fatal("wrong value accepted")
	}
	if !s54MatchesReply(3, 7, s54Val{prefix: '$', bytes: []byte("v:3:5")}) {
		t.Fatal("expected value rejected")
	}
}
func TestPublishedAuditRejectsMissingSuccessfulRequests(t *testing.T) {
	if s98CheckAudit([]byte(`{"valid":true,"records":[]}`), 50) == nil {
		t.Fatal("self report without audit entries accepted")
	}
}
