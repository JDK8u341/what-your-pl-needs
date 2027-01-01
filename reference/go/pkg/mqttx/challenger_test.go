package mqttx

import (
	"io"
	"net"
	"testing"
	"time"
)

// Probe 9a: OASIS §4.7 wildcard boundary cases ("a/#" matching "a", $SYS isolation, trailing slash).
func TestChallengerOASISWildcardBoundaries(t *testing.T) {
	// "a/#" MUST match "a", "a/", "a/b", "a/b/c" in all matching APIs!
	for _, topic := range []string{"a", "a/", "a/b", "a/b/c"} {
		if !TopicMatch("a/#", topic) {
			t.Errorf("TopicMatch(\"a/#\", %q) = false, want true", topic)
		}
		if !TopicMatchOASIS("a/#", topic) {
			t.Errorf("TopicMatchOASIS(\"a/#\", %q) = false, want true", topic)
		}
		tr := NewTopicTrie()
		tr.Subscribe("a/#", "c1", 1)
		if res := tr.Match(topic); len(res) != 1 || res[0].ClientID != "c1" {
			t.Errorf("TopicTrie.Match(\"a/#\", %q) = %+v, want [c1]", topic, res)
		}
	}

	// "a/b/+" matches "a/b/" and "a/b/c", NOT "a/b" or "a/b/c/d"
	if !TopicMatch("a/b/+", "a/b/") || !TopicMatchOASIS("a/b/+", "a/b/") {
		t.Errorf("expected a/b/+ to match a/b/")
	}
	if TopicMatch("a/b/+", "a/b") || TopicMatchOASIS("a/b/+", "a/b") {
		t.Errorf("expected a/b/+ NOT to match a/b")
	}

	// $SYS isolation
	for _, f := range []string{"#", "+/x", "+/#"} {
		if TopicMatch(f, "$SYS/x") || TopicMatchOASIS(f, "$SYS/x") {
			t.Errorf("wildcard %q must not match $SYS/x", f)
		}
	}
	if !TopicMatch("$SYS/#", "$SYS") || !TopicMatchOASIS("$SYS/#", "$SYS") {
		t.Errorf("$SYS/# must match $SYS")
	}
}

func dialMQTTTest(t *testing.T, addr string, pkt Packet) (net.Conn, Packet) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(raw); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	ack, err := DecodePacket(c)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Time{})
	return c, ack
}

func sendMQTTPkt(t *testing.T, c net.Conn, pkt Packet) {
	t.Helper()
	raw, err := EncodePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(raw); err != nil {
		t.Fatal(err)
	}
}

// Probe 9b: QoS 2 reconnect deduplication across WAL restart + LWT abrupt vs clean DISCONNECT.
func TestChallengerQoS2WALRestartDedupAndLWT(t *testing.T) {
	walDir := t.TempDir()
	brk, err := NewBroker(walDir, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = brk.Serve(ln) }()

	addr := ln.Addr().String()

	// 1. Subscriber with CleanSession=0 subscribes to "orders/#" (matching "orders")
	sub, ack := dialMQTTTest(t, addr, Packet{Type: PktConnect, ClientID: "sub-1", CleanSession: false, KeepAlive: 10})
	if ack.ReturnCode != 0 {
		t.Fatalf("sub connack=%d", ack.ReturnCode)
	}
	sendMQTTPkt(t, sub, Packet{
		Type:     PktSubscribe,
		PacketID: 1,
		Filters:  []SubFilter{{Filter: "orders/#", QoS: 2}},
	})
	_ = sub.SetReadDeadline(time.Now().Add(2 * time.Second))
	suback, err := DecodePacket(sub)
	if err != nil || suback.Type != PktSuback {
		t.Fatalf("suback err=%v pkt=%+v", err, suback)
	}

	// 2. Publisher sends QoS 2 PUBLISH(pid=77) to "orders", receives PUBREC, then drops TCP abruptly!
	pub, _ := dialMQTTTest(t, addr, Packet{Type: PktConnect, ClientID: "pub-1", CleanSession: false, KeepAlive: 10})
	sendMQTTPkt(t, pub, Packet{
		Type:     PktPublish,
		QoS:      2,
		PacketID: 77,
		Topic:    "orders",
		Payload:  []byte("order-77"),
	})
	_ = pub.SetReadDeadline(time.Now().Add(2 * time.Second))
	rec, err := DecodePacket(pub)
	if err != nil || rec.Type != PktPubrec || rec.PacketID != 77 {
		t.Fatalf("expected PUBREC(77), got %+v err=%v", rec, err)
	}
	_ = pub.Close() // Abrupt drop before PUBREL!

	// Subscriber receives order-77 once and acks QoS 2
	_ = sub.SetReadDeadline(time.Now().Add(2 * time.Second))
	del1, err := DecodePacket(sub)
	if err != nil || del1.Type != PktPublish || string(del1.Payload) != "order-77" {
		t.Fatalf("expected delivered order-77, got %+v err=%v", del1, err)
	}
	sendMQTTPkt(t, sub, Packet{Type: PktPubrec, PacketID: del1.PacketID})
	rel, err := DecodePacket(sub)
	if err != nil || rel.Type != PktPubrel {
		t.Fatalf("expected PUBREL to sub, got %+v err=%v", rel, err)
	}
	sendMQTTPkt(t, sub, Packet{Type: PktPubcomp, PacketID: del1.PacketID})
	// Synchronize on PINGREQ/PINGRESP so the broker has processed PUBCOMP and persisted WAL removal before close/shutdown.
	sendMQTTPkt(t, sub, Packet{Type: PktPingreq})
	_ = sub.SetReadDeadline(time.Now().Add(2 * time.Second))
	pingResp, err := DecodePacket(sub)
	if err != nil || pingResp.Type != PktPingresp {
		t.Fatalf("expected PINGRESP after PUBCOMP, got %+v err=%v", pingResp, err)
	}

	// 3. Restart broker from the SAME WAL dir to verify inboundQoS2 survives restart!
	_ = sub.Close()
	brk.Shutdown(500 * time.Millisecond)

	brk2, err := NewBroker(walDir, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("restart broker: %v", err)
	}
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = brk2.Serve(ln2) }()
	defer brk2.Shutdown(500 * time.Millisecond)
	addr2 := ln2.Addr().String()

	sub2, ack2 := dialMQTTTest(t, addr2, Packet{Type: PktConnect, ClientID: "sub-1", CleanSession: false, KeepAlive: 10})
	defer sub2.Close()
	if !ack2.SessionPresent {
		t.Fatalf("expected SessionPresent=true after WAL restart")
	}

	pub2, pack2 := dialMQTTTest(t, addr2, Packet{Type: PktConnect, ClientID: "pub-1", CleanSession: false, KeepAlive: 10})
	defer pub2.Close()
	if !pack2.SessionPresent {
		t.Fatalf("expected pub SessionPresent=true after WAL restart")
	}
	// Resend duplicate PUBLISH(pid=77, DUP=true) -> must NOT redeliver!
	sendMQTTPkt(t, pub2, Packet{
		Type:     PktPublish,
		DUP:      true,
		QoS:      2,
		PacketID: 77,
		Topic:    "orders",
		Payload:  []byte("order-77"),
	})
	_ = pub2.SetReadDeadline(time.Now().Add(2 * time.Second))
	rec2, err := DecodePacket(pub2)
	if err != nil || rec2.Type != PktPubrec || rec2.PacketID != 77 {
		t.Fatalf("expected PUBREC(77) on dup publish, got %+v err=%v", rec2, err)
	}
	sendMQTTPkt(t, pub2, Packet{Type: PktPubrel, PacketID: 77})
	comp, err := DecodePacket(pub2)
	if err != nil || comp.Type != PktPubcomp || comp.PacketID != 77 {
		t.Fatalf("expected PUBCOMP(77), got %+v err=%v", comp, err)
	}

	_ = sub2.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if dup, derr := DecodePacket(sub2); derr == nil {
		t.Fatalf("QoS 2 duplicate delivered to subscriber across restart: %+v", dup)
	}

	// 4. LWT on clean DISCONNECT (must NOT fire) vs abrupt drop (MUST fire)
	lwtSub, _ := dialMQTTTest(t, addr2, Packet{Type: PktConnect, ClientID: "lwt-watch", CleanSession: true, KeepAlive: 10})
	defer lwtSub.Close()
	sendMQTTPkt(t, lwtSub, Packet{Type: PktSubscribe, PacketID: 9, Filters: []SubFilter{{Filter: "lwt/#", QoS: 0}}})
	_ = lwtSub.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = DecodePacket(lwtSub) // SUBACK

	cleanCli, _ := dialMQTTTest(t, addr2, Packet{
		Type: PktConnect, ClientID: "clean-cli", CleanSession: true, KeepAlive: 10,
		WillFlag: true, WillTopic: "lwt/clean", WillMessage: []byte("should-not-fire"),
	})
	sendMQTTPkt(t, cleanCli, Packet{Type: PktDisconnect})
	_ = cleanCli.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = DecodePacket(cleanCli) // Wait for broker to process DISCONNECT and close connection
	_ = cleanCli.Close()

	_ = lwtSub.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
	if unexpected, uerr := DecodePacket(lwtSub); uerr == nil {
		t.Fatalf("LWT fired on clean DISCONNECT: %+v", unexpected)
	}

	abruptCli, _ := dialMQTTTest(t, addr2, Packet{
		Type: PktConnect, ClientID: "abrupt-cli", CleanSession: true, KeepAlive: 10,
		WillFlag: true, WillTopic: "lwt/abrupt", WillMessage: []byte("died"),
	})
	_ = abruptCli.Close()

	_ = lwtSub.SetReadDeadline(time.Now().Add(2 * time.Second))
	lwtPkt, lerr := DecodePacket(lwtSub)
	if lerr != nil && lerr != io.EOF {
		t.Fatalf("expected LWT on abrupt drop, got err=%v", lerr)
	}
	if lwtPkt.Topic != "lwt/abrupt" || string(lwtPkt.Payload) != "died" {
		t.Fatalf("unexpected LWT packet: %+v", lwtPkt)
	}
}
