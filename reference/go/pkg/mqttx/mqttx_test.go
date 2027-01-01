package mqttx

import (
	"net"
	"testing"
	"time"
)

func TestTopicTrieOASISRules(t *testing.T) {
	tr := NewTopicTrie()
	tr.Subscribe("a/b/+", "c1", 1)
	tr.Subscribe("a/#", "c2", 2)
	tr.Subscribe("#", "c_all", 0)
	tr.Subscribe("$SYS/#", "c_sys", 1)

	if m := tr.Match("a/b/"); len(m) != 3 {
		t.Fatalf("a/b/ expected 3 matches, got %+v", m)
	}
	if m := tr.Match("a"); len(m) != 2 {
		t.Fatalf("a expected 2 matches (a/# and #), got %+v", m)
	}
	if m := tr.Match("$SYS/stats"); len(m) != 1 || m[0].ClientID != "c_sys" {
		t.Fatalf("$SYS isolation failed: %+v", m)
	}
	if ValidateTopicFilter("a/#/b") || ValidateTopicFilter("a+b") {
		t.Fatal("invalid topic filters accepted")
	}
}

func TestBrokerQoS2ExactOnceAndLWT(t *testing.T) {
	dir := t.TempDir()
	brk, err := NewBroker(dir, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = brk.Serve(ln) }()
	defer brk.Shutdown(time.Second)

	// Connect subscriber
	subConn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer subConn.Close()
	b, _ := EncodePacket(Packet{Type: PktConnect, CleanSession: true, ClientID: "sub1"})
	_, _ = subConn.Write(b)
	_, _ = DecodePacket(subConn) // CONNACK
	b, _ = EncodePacket(Packet{Type: PktSubscribe, PacketID: 1, Filters: []SubFilter{{Filter: "sensors/#", QoS: 2}}})
	_, _ = subConn.Write(b)
	_, _ = DecodePacket(subConn) // SUBACK

	// Connect publisher with CleanSession=0 and LWT, send PUBLISH(QoS=2, pid=7), get PUBREC, disconnect, reconnect, send PUBREL!
	pub1, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = EncodePacket(Packet{
		Type: PktConnect, CleanSession: false, ClientID: "pub1",
		WillFlag: true, WillTopic: "sensors/lwt", WillMessage: []byte("bye"), WillQoS: 1,
	})
	_, _ = pub1.Write(b)
	_, _ = DecodePacket(pub1) // CONNACK
	b, _ = EncodePacket(Packet{
		Type: PktPublish, QoS: 2, PacketID: 7, Topic: "sensors/temp", Payload: []byte("25C"),
	})
	_, _ = pub1.Write(b)
	rec, err := DecodePacket(subConn)
	if err != nil || rec.Type != PktPublish || string(rec.Payload) != "25C" {
		t.Fatalf("sub expected 25C, got %+v err=%v", rec, err)
	}
	if rec.QoS == 2 {
		ack, _ := EncodePacket(Packet{Type: PktPubrec, PacketID: rec.PacketID})
		_, _ = subConn.Write(ack)
		rel, _ := DecodePacket(subConn)
		comp, _ := EncodePacket(Packet{Type: PktPubcomp, PacketID: rel.PacketID})
		_, _ = subConn.Write(comp)
	}

	pubRec, err := DecodePacket(pub1)
	if err != nil || pubRec.Type != PktPubrec || pubRec.PacketID != 7 {
		t.Fatalf("expected PUBREC(7), got %+v err=%v", pubRec, err)
	}
	_ = pub1.Close() // Abrupt drop -> LWT fires!

	lwtPkt, err := DecodePacket(subConn)
	if err != nil || lwtPkt.Topic != "sensors/lwt" || string(lwtPkt.Payload) != "bye" {
		t.Fatalf("expected LWT message, got %+v err=%v", lwtPkt, err)
	}

	// Reconnect pub1 with CleanSession=0 and send PUBREL(7) -> must get PUBCOMP(7) and NOT re-deliver 25C!
	pub2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pub2.Close()
	b, _ = EncodePacket(Packet{Type: PktConnect, CleanSession: false, ClientID: "pub1"})
	_, _ = pub2.Write(b)
	ca, _ := DecodePacket(pub2)
	if !ca.SessionPresent {
		t.Fatal("expected SessionPresent=true on CleanSession=0 reconnect")
	}
	b, _ = EncodePacket(Packet{Type: PktPubrel, PacketID: 7})
	_, _ = pub2.Write(b)
	comp, err := DecodePacket(pub2)
	if err != nil || comp.Type != PktPubcomp || comp.PacketID != 7 {
		t.Fatalf("expected PUBCOMP(7), got %+v err=%v", comp, err)
	}
}

func TestTopicMatchConsistency(t *testing.T) {
	if !TopicMatch("a/#", "a") || !TopicMatch("a/#", "a/b/c") {
		t.Fatal("expected TopicMatch('a/#', 'a') and ('a/#', 'a/b/c') to be true")
	}
	if TopicMatch("#", "$SYS/x") || TopicMatch("+/x", "$SYS/x") {
		t.Fatal("expected leading wildcard not to match $SYS topics")
	}
	if !TopicMatch("$SYS/#", "$SYS") || !TopicMatch("$SYS/#", "$SYS/stats") {
		t.Fatal("expected explicit $SYS/# to match $SYS and $SYS/stats")
	}
}
