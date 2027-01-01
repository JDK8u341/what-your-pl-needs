package suites

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"time"
)

func s59MQTTBroker() ChallengeSuite {
	return ChallengeSuite{
		ID:              59,
		Slug:            "mqtt-broker",
		Title:           "MQTT 3.1.1 Broker with Topic Trie, QoS 0/1/2 & LWT",
		Stage:           6,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-08", "DP-09", "DP-11"},
		Reuses:          []int{20, 26, 40, 47, 54},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "connect_pub_sub_qos0_and_retained",
					Category:    "smoke",
					Description: "Connect MQTT 3.1.1 clients, deliver QoS 0 pub/sub, and store/clear retained messages",
					Timeout:     10 * time.Second,
					CustomRun:   s59RunSmokeAndRetained,
				},
				{
					Name:        "oasis_20_wildcard_and_sys_matrix",
					Category:    "conformance",
					Description: "Enforce OASIS §4.7 topic trie matching (+, #, a/# matching a, $SYS isolation) and reject invalid filters",
					Timeout:     10 * time.Second,
					CustomRun:   s59RunOASISMatrix,
				},
				{
					Name:        "qos2_disconnect_before_pubrel_exact_once",
					Category:    "conformance",
					Description: "Guarantee QoS 2 exact-once delivery across DUP retry + PUBREL + WAL restart recovery",
					Timeout:     12 * time.Second,
					CustomRun:   s59RunQoS2ExactOnce,
				},
				{
					Name:        "lwt_clean_disconnect_vs_drop_and_keepalive",
					Category:    "adversarial",
					Description: "Suppress LWT on clean DISCONNECT, fire LWT on abrupt drop and 1.5*KeepAlive timeout",
					Timeout:     10 * time.Second,
					CustomRun:   s59RunLWTAndKeepAlive,
				},
				{
					Name:               "stress_mqtt_fanout_10k_msgs",
					Category:           "stress",
					Description:        "10 publishers x 10 subscribers fanout (10k deliveries) with 0 lost messages",
					Timeout:            35 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s59RunStressScaled(1000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s59RunStressScaled(10000),
				},
			}
		},
	}
}

func s59EncodeStr(s string) []byte {
	b := make([]byte, 2+len(s))
	binary.BigEndian.PutUint16(b[:2], uint16(len(s)))
	copy(b[2:], s)
	return b
}

func s59EncodeVarLen(n int) []byte {
	var out []byte
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		out = append(out, d)
		if n == 0 {
			break
		}
	}
	return out
}

func s59BuildPacket(pktType byte, flags byte, body []byte) []byte {
	hdr := append([]byte{(pktType << 4) | (flags & 0x0F)}, s59EncodeVarLen(len(body))...)
	return append(hdr, body...)
}

type s59RawPkt struct {
	Type  byte
	Flags byte
	Body  []byte
}

func s59ReadPacket(br *bufio.Reader) (s59RawPkt, error) {
	b0, err := br.ReadByte()
	if err != nil {
		return s59RawPkt{}, err
	}
	mult := 1
	remLen := 0
	for i := 0; i < 4; i++ {
		b, err := br.ReadByte()
		if err != nil {
			return s59RawPkt{}, err
		}
		remLen += int(b&0x7F) * mult
		if (b & 0x80) == 0 {
			break
		}
		mult *= 128
	}
	body := make([]byte, remLen)
	if _, err := io.ReadFull(br, body); err != nil {
		return s59RawPkt{}, err
	}
	return s59RawPkt{Type: b0 >> 4, Flags: b0 & 0x0F, Body: body}, nil
}

func s59ConnectPacket(clientID string, cleanSession bool, keepAlive uint16, willTopic, willMsg string) []byte {
	var body bytes.Buffer
	body.Write(s59EncodeStr("MQTT"))
	body.WriteByte(4) // 3.1.1
	var cflags byte
	if cleanSession {
		cflags |= 0x02
	}
	if willTopic != "" {
		cflags |= 0x04 // will flag
	}
	body.WriteByte(cflags)
	var ka [2]byte
	binary.BigEndian.PutUint16(ka[:], keepAlive)
	body.Write(ka[:])
	body.Write(s59EncodeStr(clientID))
	if willTopic != "" {
		body.Write(s59EncodeStr(willTopic))
		body.Write(s59EncodeStr(willMsg))
	}
	return s59BuildPacket(1, 0, body.Bytes())
}

func s59SubscribePacket(pid uint16, filters ...struct {
	Topic string
	QoS   byte
}) []byte {
	var body bytes.Buffer
	var idb [2]byte
	binary.BigEndian.PutUint16(idb[:], pid)
	body.Write(idb[:])
	for _, f := range filters {
		body.Write(s59EncodeStr(f.Topic))
		body.WriteByte(f.QoS)
	}
	return s59BuildPacket(8, 2, body.Bytes())
}

func s59PublishPacket(topic string, payload []byte, qos byte, retain, dup bool, pid uint16) []byte {
	var flags byte
	if dup {
		flags |= 0x08
	}
	flags |= (qos & 0x03) << 1
	if retain {
		flags |= 0x01
	}
	var body bytes.Buffer
	body.Write(s59EncodeStr(topic))
	if qos > 0 {
		var idb [2]byte
		binary.BigEndian.PutUint16(idb[:], pid)
		body.Write(idb[:])
	}
	body.Write(payload)
	return s59BuildPacket(3, flags, body.Bytes())
}

func s59ParsePublish(p s59RawPkt) (topic string, pid uint16, qos byte, retain bool, payload []byte, err error) {
	qos = (p.Flags >> 1) & 0x03
	retain = (p.Flags & 0x01) != 0
	if len(p.Body) < 2 {
		return "", 0, 0, false, nil, fmt.Errorf("short publish")
	}
	tlen := int(binary.BigEndian.Uint16(p.Body[:2]))
	off := 2 + tlen
	if off > len(p.Body) {
		return "", 0, 0, false, nil, fmt.Errorf("bad publish topic len")
	}
	topic = string(p.Body[2:off])
	if qos > 0 {
		if off+2 > len(p.Body) {
			return "", 0, 0, false, nil, fmt.Errorf("missing pid")
		}
		pid = binary.BigEndian.Uint16(p.Body[off : off+2])
		off += 2
	}
	payload = p.Body[off:]
	return topic, pid, qos, retain, payload, nil
}

func s59DialClient(ctx CustomRunContext, addr, cid string, clean bool, keepAlive uint16, willTopic, willMsg string) (net.Conn, *bufio.Reader, error) {
	c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		return nil, nil, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write(s59ConnectPacket(cid, clean, keepAlive, willTopic, willMsg)); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(c)
	ack, err := s59ReadPacket(br)
	if err != nil || ack.Type != 2 || len(ack.Body) < 2 || ack.Body[1] != 0 {
		_ = c.Close()
		return nil, nil, fmt.Errorf("CONNACK failed: err=%v pkt=%+v", err, ack)
	}
	return c, br, nil
}

func s59RunSmokeAndRetained(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	pub, _, err := s59DialClient(ctx, addr, "pub1", true, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer pub.Close()

	// Publish retained message before subscriber connects
	_, _ = pub.Write(s59PublishPacket("sensors/temp", []byte("22.5C"), 0, true, false, 0))
	time.Sleep(40 * time.Millisecond)

	sub, sbr, err := s59DialClient(ctx, addr, "sub1", true, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer sub.Close()
	_, _ = sub.Write(s59SubscribePacket(1, struct {
		Topic string
		QoS   byte
	}{"sensors/temp", 0}))
	sa, err := s59ReadPacket(sbr)
	if err != nil || sa.Type != 9 {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected SUBACK, got %v %+v", err, sa)}
	}
	retPkt, err := s59ReadPacket(sbr)
	topic, _, _, ret, payload, perr := s59ParsePublish(retPkt)
	if err != nil || perr != nil || topic != "sensors/temp" || !ret || string(payload) != "22.5C" {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("retained delivery mismatch: %v %v %q ret=%v", err, perr, string(payload), ret)}
	}

	// Clear retained with 0-byte payload -> late subscriber receives nothing
	_, _ = pub.Write(s59PublishPacket("sensors/temp", nil, 0, true, false, 0))
	time.Sleep(40 * time.Millisecond)
	sub2, sbr2, err := s59DialClient(ctx, addr, "sub2", true, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer sub2.Close()
	_, _ = sub2.Write(s59SubscribePacket(2, struct {
		Topic string
		QoS   byte
	}{"sensors/temp", 0}))
	_, _ = s59ReadPacket(sbr2) // SUBACK
	_ = sub2.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if extra, err := s59ReadPacket(sbr2); err == nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("cleared retained still delivered: %+v", extra)}
	}

	_ = pub.Close()
	_ = sub.Close()
	_ = sub2.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "QoS 0 pub/sub + retained set/clear verified"}
}

func s59RunOASISMatrix(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	subHash, brHash, err := s59DialClient(ctx, addr, "sub_hash", true, 30, "", "")
	subPlus, brPlus, _ := s59DialClient(ctx, addr, "sub_plus", true, 30, "", "")
	subSYS, brSYS, _ := s59DialClient(ctx, addr, "sub_sys", true, 30, "", "")
	pub, _, _ := s59DialClient(ctx, addr, "pub_mat", true, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer subHash.Close()
	defer subPlus.Close()
	defer subSYS.Close()
	defer pub.Close()

	// Invalid filter "a+b" must return 0x80 in SUBACK; "#" must NOT match $SYS/status; "a/#" MUST match "a"
	_, _ = subHash.Write(s59SubscribePacket(1,
		struct {
			Topic string
			QoS   byte
		}{"#", 0},
		struct {
			Topic string
			QoS   byte
		}{"a+b", 0},
	))
	sa1, _ := s59ReadPacket(brHash)
	if len(sa1.Body) < 4 || sa1.Body[2] != 0x00 || sa1.Body[3] != 0x80 {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected SUBACK [0x00, 0x80], got %x", sa1.Body)}
	}
	_, _ = subPlus.Write(s59SubscribePacket(2, struct {
		Topic string
		QoS   byte
	}{"sport/+/player1", 0}, struct {
		Topic string
		QoS   byte
	}{"a/#", 0}))
	_, _ = s59ReadPacket(brPlus)
	_, _ = subSYS.Write(s59SubscribePacket(3, struct {
		Topic string
		QoS   byte
	}{"$SYS/#", 0}))
	_, _ = s59ReadPacket(brSYS)

	_, _ = pub.Write(s59PublishPacket("$SYS/status", []byte("sys1"), 0, false, false, 0))
	_, _ = pub.Write(s59PublishPacket("a", []byte("parent-match"), 0, false, false, 0))
	_, _ = pub.Write(s59PublishPacket("sport/tennis/player1", []byte("ace"), 0, false, false, 0))

	// subHash should get "a" and "sport/tennis/player1" (NOT "$SYS/status")
	p1, err := s59ReadPacket(brHash)
	p2, err2 := s59ReadPacket(brHash)
	if err != nil || err2 != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: "subHash missing expected deliveries"}
	}
	t1, _, _, _, _, _ := s59ParsePublish(p1)
	t2, _, _, _, _, _ := s59ParsePublish(p2)
	if t1 == "$SYS/status" || t2 == "$SYS/status" {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: "OASIS §4.7.2 violation: '#' received $SYS/status"}
	}
	// subPlus must get both "a" and "sport/tennis/player1"
	pp1, _ := s59ReadPacket(brPlus)
	pp2, _ := s59ReadPacket(brPlus)
	tp1, _, _, _, _, _ := s59ParsePublish(pp1)
	tp2, _, _, _, _, _ := s59ParsePublish(pp2)
	if tp1 != "a" || tp2 != "sport/tennis/player1" {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("wildcard mismatch: got %q and %q", tp1, tp2)}
	}
	// subSYS must get "$SYS/status"
	ps1, _ := s59ReadPacket(brSYS)
	ts1, _, _, _, _, _ := s59ParsePublish(ps1)
	if ts1 != "$SYS/status" {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("$SYS/# missed $SYS/status: got %q", ts1)}
	}

	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "OASIS §4.7 wildcard + $SYS isolation + bad filter rejection verified"}
}

func s59RunQoS2ExactOnce(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	walDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s59-wal-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(walDir, 0o755)
	defer os.RemoveAll(walDir)

	proc1, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--data-dir", walDir),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr1, err := s6WaitReady(proc1, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Persistent subscriber (CleanSession=0) subscribes QoS 2
	sub, sbr, err := s59DialClient(ctx, addr1, "durable_sub", false, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, _ = sub.Write(s59SubscribePacket(1, struct {
		Topic string
		QoS   byte
	}{"bank/tx", 2}))
	_, _ = s59ReadPacket(sbr) // SUBACK

	// Publisher sends PUBLISH QoS 2 (pid=77), gets PUBREC, then drops TCP BEFORE PUBREL!
	pub1, pbr1, err := s59DialClient(ctx, addr1, "qos2_pub", false, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, _ = pub1.Write(s59PublishPacket("bank/tx", []byte("transfer-$500"), 2, false, false, 77))
	rec1, err := s59ReadPacket(pbr1)
	if err != nil || rec1.Type != 5 { // PUBREC
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected PUBREC, got %v %+v", err, rec1)}
	}
	_ = pub1.Close() // drop before PUBREL!

	// Subscriber receives QoS 2 PUBLISH once and completes PUBREC->PUBREL->PUBCOMP
	deliv1, err := s59ReadPacket(sbr)
	if err != nil || deliv1.Type != 3 {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("subscriber missed QoS 2 publish: %v", err)}
	}
	_, spid, _, _, spayload, _ := s59ParsePublish(deliv1)
	var idb [2]byte
	binary.BigEndian.PutUint16(idb[:], spid)
	_, _ = sub.Write(s59BuildPacket(5, 0, idb[:])) // PUBREC
	relPkt, _ := s59ReadPacket(sbr)
	if relPkt.Type != 6 {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: "expected PUBREL to subscriber"}
	}
	_, _ = sub.Write(s59BuildPacket(7, 0, idb[:])) // PUBCOMP

	// Publisher reconnects with same ClientID, resends DUP PUBLISH(pid=77) -> must NOT duplicate to subscriber! Then sends PUBREL -> PUBCOMP!
	pub2, pbr2, err := s59DialClient(ctx, addr1, "qos2_pub", false, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, _ = pub2.Write(s59PublishPacket("bank/tx", []byte("transfer-$500"), 2, false, true, 77))
	rec2, _ := s59ReadPacket(pbr2)
	if rec2.Type != 5 {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: "expected PUBREC on DUP retry"}
	}
	var p77 [2]byte
	binary.BigEndian.PutUint16(p77[:], 77)
	_, _ = pub2.Write(s59BuildPacket(6, 2, p77[:])) // PUBREL
	comp2, _ := s59ReadPacket(pbr2)
	if comp2.Type != 7 {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: "expected PUBCOMP"}
	}

	_ = sub.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if dupDeliv, derr := s59ReadPacket(sbr); derr == nil {
		_ = s6StopGracefully(proc1, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("QoS 2 exact-once violated! duplicate delivery=%+v", dupDeliv)}
	}
	_ = sub.Close()
	_ = pub2.Close()

	// Graceful restart with same WAL dir -> publish while durable_sub is offline -> reconnect and verify persisted subscription receives it!
	out1 := s6StopGracefully(proc1, 3*time.Second)
	proc2, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--data-dir", walDir),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	addr2, err := s6WaitReady(proc2, 5*time.Second)
	if err != nil {
		_ = s6StopGracefully(proc2, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: err.Error()}
	}
	pub3, _, _ := s59DialClient(ctx, addr2, "pub_after_restart", true, 30, "", "")
	_, _ = pub3.Write(s59PublishPacket("bank/tx", []byte("offline-queued"), 1, false, false, 99))
	time.Sleep(50 * time.Millisecond)
	_ = pub3.Close()

	subBack, sbrBack, err := s59DialClient(ctx, addr2, "durable_sub", false, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc2, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: err.Error()}
	}
	offlinePkt, err := s59ReadPacket(sbrBack)
	_, _, _, _, offPay, _ := s59ParsePublish(offlinePkt)
	_ = subBack.Close()
	out2 := s6StopGracefully(proc2, 3*time.Second)
	peak := out1.PeakRSSBytes
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if string(spayload) != "transfer-$500" || err != nil || string(offPay) != "offline-queued" || out1.ExitCode != 0 || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("QoS2/WAL mismatch: p1=%q p2=%q err=%v", string(spayload), string(offPay), err)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "QoS 2 exact-once + CleanSession=0 WAL recovery verified"}
}

func s59RunLWTAndKeepAlive(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--keepalive-grace-ms", "50"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	obs, obr, err := s59DialClient(ctx, addr, "lwt_obs", true, 30, "", "")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer obs.Close()
	_, _ = obs.Write(s59SubscribePacket(1, struct {
		Topic string
		QoS   byte
	}{"lwt/#", 0}))
	_, _ = s59ReadPacket(obr)

	// 1. Clean DISCONNECT must NOT fire LWT
	cClean, _, err := s59DialClient(ctx, addr, "clean_c", true, 30, "lwt/clean", "should-not-fire")
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, _ = cClean.Write(s59BuildPacket(14, 0, nil)) // DISCONNECT
	_ = cClean.Close()
	time.Sleep(80 * time.Millisecond)

	// 2. Abrupt TCP drop MUST fire LWT
	cDrop, _, _ := s59DialClient(ctx, addr, "drop_c", true, 30, "lwt/drop", "dropped!")
	if tc, ok := cDrop.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = cDrop.Close()
	pDrop, err := s59ReadPacket(obr)
	tDrop, _, _, _, mDrop, _ := s59ParsePublish(pDrop)
	if err != nil || tDrop != "lwt/drop" || string(mDrop) != "dropped!" {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: fmt.Sprintf("abrupt LWT mismatch: err=%v topic=%q msg=%q", err, tDrop, string(mDrop))}
	}

	// 3. KeepAlive=1s silent client MUST be dropped and fire LWT after ~1.55s
	cKA, _, _ := s59DialClient(ctx, addr, "ka_c", true, 1, "lwt/ka", "timed-out!")
	defer cKA.Close()
	_ = obs.SetReadDeadline(time.Now().Add(3 * time.Second))
	pKA, err := s59ReadPacket(obr)
	tKA, _, _, _, mKA, _ := s59ParsePublish(pKA)
	_ = obs.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	if err != nil || tKA != "lwt/ka" || string(mKA) != "timed-out!" || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("keepalive LWT mismatch: err=%v topic=%q msg=%q", err, tKA, string(mKA))}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "clean DISCONNECT LWT suppression + drop/keepalive LWT trigger verified"}
}

func s59RunStressScaled(total int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		proc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addr, err := s6WaitReady(proc, 5*time.Second)
		if err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}

		const pubs, subs = 10, 10
		msgsPerPub := total / pubs
		var conns []net.Conn
		stop := func() {
			for _, c := range conns {
				_ = c.Close()
			}
		}
		defer stop()
		failSetup := func(e error) CustomRunResult {
			stop()
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: e.Error(), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		type mqttConn struct {
			net.Conn
			br *bufio.Reader
		}
		clients := make([]mqttConn, 0, subs)
		type filter = struct {
			Topic string
			QoS   byte
		}
		for id := 0; id < subs; id++ {
			c, br, e := s59DialClient(ctx, addr, fmt.Sprintf("s%d", id), true, 30, "", "")
			if e != nil {
				return failSetup(e)
			}
			conns = append(conns, c)
			_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
			filters := make([]filter, 20)
			for k := range filters {
				filters[k] = filter{fmt.Sprintf("bench/%d/+/slot%d", id, k), 1}
			}
			sub := s59SubscribePacket(1, filters...)
			_, e = c.Write(sub)
			if e != nil {
				return failSetup(e)
			}
			ack, e := s59ReadPacket(br)
			if e != nil || ack.Type != 9 || len(ack.Body) != 22 || binary.BigEndian.Uint16(ack.Body) != 1 {
				return failSetup(fmt.Errorf("bad SUBACK %d: %v", id, e))
			}
			for _, rc := range ack.Body[2:] {
				if rc != 1 {
					return failSetup(fmt.Errorf("subscription denied QoS 1"))
				}
			}
			clients = append(clients, mqttConn{c, br})
		}
		var mu sync.Mutex
		var first error
		var wg sync.WaitGroup
		record := func(e error) {
			mu.Lock()
			if first == nil {
				first = e
			}
			mu.Unlock()
		}
		payload := func(pub, i int) string { return fmt.Sprintf("message:%d:%d:", pub, i) + strings.Repeat("x", 130) }
		for id, sub := range clients {
			wg.Add(1)
			go func(id int, s mqttConn) {
				defer wg.Done()
				seen := map[string]bool{}
				for len(seen) < total/subs {
					p, e := s59ReadPacket(s.br)
					if e != nil {
						record(e)
						return
					}
					topic, pid, qos, retain, body, e := s59ParsePublish(p)
					var pub, i int
					if e != nil || pid == 0 || qos != 1 || retain {
						record(fmt.Errorf("invalid QoS1 dispatch at sub %d", id))
						return
					}
					if _, e := fmt.Sscanf(string(body), "message:%d:%d:", &pub, &i); e != nil || pub < 0 || pub >= pubs || i < 0 || i >= msgsPerPub || i%subs != id || string(body) != payload(pub, i) || topic != fmt.Sprintf("bench/%d/p%d/slot%d", id, pub, (i/subs)%20) {
						record(fmt.Errorf("wrong topic or payload at subscriber %d", id))
						return
					}
					if seen[string(body)] && p.Flags&8 == 0 {
						record(fmt.Errorf("unmarked duplicate at subscriber %d", id))
						return
					}
					seen[string(body)] = true
					if _, e = s.Write(s59BuildPacket(4, 0, []byte{byte(pid >> 8), byte(pid)})); e != nil {
						record(e)
						return
					}
				}
			}(id, sub)
		}
		for id := 0; id < pubs; id++ {
			wg.Add(1)
			go func(pub int) {
				defer wg.Done()
				c, br, e := s59DialClient(ctx, addr, fmt.Sprintf("p%d", pub), true, 30, "", "")
				if e != nil {
					record(e)
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
				for i := 0; i < msgsPerPub; i++ {
					pid := uint16(i + 1)
					topic := fmt.Sprintf("bench/%d/p%d/slot%d", i%subs, pub, (i/subs)%20)
					p := s59PublishPacket(topic, []byte(payload(pub, i)), 1, false, false, pid)
					if i == 0 {
						for _, v := range p[:3] {
							if _, e = c.Write([]byte{v}); e != nil {
								record(e)
								return
							}
						}
						p = p[3:]
					}
					if _, e = c.Write(p); e != nil {
						record(e)
						return
					}
					ack, e := s59ReadPacket(br)
					if e != nil || ack.Type != 4 || len(ack.Body) != 2 || binary.BigEndian.Uint16(ack.Body) != pid {
						record(fmt.Errorf("PUBACK mismatch for %d:%d: %v", pub, i, e))
						return
					}
				}
			}(id)
		}
		wg.Wait()
		stop()
		out := s6StopGracefully(proc, 4*time.Second)
		if first != nil || out.ExitCode != 0 {
			return CustomRunResult{Message: fmt.Sprintf("MQTT fanout: %v; exit=%d", first, out.ExitCode), Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d QoS1 payloads, 20 clients / 200 wildcard filters", total)}
	}
}
