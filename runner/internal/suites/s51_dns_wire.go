package suites

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s51DNSWire() ChallengeSuite {
	return ChallengeSuite{
		ID:              51,
		Slug:            "dns-wire",
		Title:           "Wire-Protocol DNS Stub Resolver",
		Stage:           6,
		HostTier:        "L2+L4",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-03", "DP-05", "DP-08"},
		Reuses:          []int{11, 12, 20, 24},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_a_and_aaaa",
					Category:    "smoke",
					Description: "Resolve A and AAAA records with RFC 1035 name compression pointers",
					Timeout:     8 * time.Second,
					CustomRun:   s51RunSmokeAAndAAAA,
				},
				{
					Name:        "cname_chain_and_compression",
					Category:    "conformance",
					Description: "Decode CNAME chain and multi-hop compression pointers cleanly",
					Timeout:     8 * time.Second,
					CustomRun:   s51RunCNAMEChain,
				},
				{
					Name:        "udp_drop_retry_and_tc_tcp_fallback",
					Category:    "conformance",
					Description: "Retry dropped UDP queries and automatically fall back to TCP on TC=1",
					Timeout:     10 * time.Second,
					CustomRun:   s51RunRetryAndTCFallback,
				},
				{
					Name:        "nxdomain_and_pointer_loop_rejection",
					Category:    "adversarial",
					Description: "Return NXDOMAIN cleanly, reject pointer-loop packets without hanging, and reject invalid CLI inputs",
					Timeout:     8 * time.Second,
					CustomRun:   s51RunAdversarial,
				},
				{
					Name:               "stress_chained_compression_and_large_tcp",
					Category:           "stress",
					Description:        "20 vs 200 TCP responses with 100 chained, compressed answer RRs; compare each field",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s51RunStressScaled(20),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s51RunStressScaled(200),
				},
			}
		},
	}
}

type s51JSONAnswer struct {
	Name string          `json:"name"`
	Type string          `json:"type"`
	TTL  uint32          `json:"ttl"`
	Data json.RawMessage `json:"data"`
}

func s51DataStr(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

type s51JSONOutput struct {
	RCode             int             `json:"rcode"`
	RCodeName         string          `json:"rcode_name"`
	Answers           []s51JSONAnswer `json:"answers"`
	Transport         string          `json:"transport"`
	TruncatedFallback bool            `json:"truncated_fallback"`
}

func s51EncodeName(name string) []byte {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return []byte{0}
	}
	parts := strings.Split(name, ".")
	out := make([]byte, 0, len(name)+2)
	for _, p := range parts {
		out = append(out, byte(len(p)))
		out = append(out, p...)
	}
	out = append(out, 0)
	return out
}

func s51DecodeQName(pkt []byte, off int) (string, int, error) {
	var labels []string
	cur := off
	for {
		if cur >= len(pkt) {
			return "", 0, errors.New("truncated qname")
		}
		l := int(pkt[cur])
		cur++
		if l == 0 {
			break
		}
		if l > 63 || cur+l > len(pkt) {
			return "", 0, errors.New("invalid label")
		}
		labels = append(labels, string(pkt[cur:cur+l]))
		cur += l
	}
	return strings.Join(labels, "."), cur, nil
}

func s51ParseQuestion(pkt []byte) (id uint16, qname string, qtype uint16, qend int, err error) {
	if len(pkt) < 12 {
		return 0, "", 0, 0, errors.New("short header")
	}
	id = binary.BigEndian.Uint16(pkt[0:2])
	qname, off, err := s51DecodeQName(pkt, 12)
	if err != nil || off+4 > len(pkt) {
		return 0, "", 0, 0, errors.New("invalid question")
	}
	qtype = binary.BigEndian.Uint16(pkt[off : off+2])
	return id, qname, qtype, off + 4, nil
}

type s51RR struct {
	NamePtr uint16 // if != 0, writes 2-byte pointer 0xC000|NamePtr; else encodes Name
	Name    string
	Type    uint16
	TTL     uint32
	RData   []byte
}

func s51BuildResp(req []byte, flags uint16, answers []s51RR) ([]byte, error) {
	id, _, _, qend, err := s51ParseQuestion(req)
	if err != nil {
		return nil, err
	}
	resp := make([]byte, qend)
	copy(resp, req[:qend])
	binary.BigEndian.PutUint16(resp[0:2], id)
	binary.BigEndian.PutUint16(resp[2:4], flags)
	binary.BigEndian.PutUint16(resp[4:6], 1)
	binary.BigEndian.PutUint16(resp[6:8], uint16(len(answers)))
	binary.BigEndian.PutUint16(resp[8:10], 0)
	binary.BigEndian.PutUint16(resp[10:12], 0)

	for _, rr := range answers {
		if rr.NamePtr != 0 {
			resp = append(resp, byte(0xC0|(rr.NamePtr>>8)), byte(rr.NamePtr&0xFF))
		} else {
			resp = append(resp, s51EncodeName(rr.Name)...)
		}
		var meta [10]byte
		binary.BigEndian.PutUint16(meta[0:2], rr.Type)
		binary.BigEndian.PutUint16(meta[2:4], 1) // IN
		binary.BigEndian.PutUint32(meta[4:8], rr.TTL)
		binary.BigEndian.PutUint16(meta[8:10], uint16(len(rr.RData)))
		resp = append(resp, meta[:]...)
		resp = append(resp, rr.RData...)
	}
	return resp, nil
}

func s51StartMockDNS(ctx context.Context, handler func(req []byte, isTCP bool, attempt int) (resp []byte, drop bool)) (string, func(), error) {
	var tcpLn net.Listener
	var udpLn net.PacketConn
	var addr string
	var lastErr error
	for tries := 0; tries < 64; tries++ {
		ul, uerr := net.ListenPacket("udp", "127.0.0.1:0")
		if uerr != nil {
			lastErr = uerr
			continue
		}
		a := ul.LocalAddr().String()
		tl, err := net.Listen("tcp", a)
		if err == nil {
			tcpLn = tl
			udpLn = ul
			addr = a
			break
		}
		_ = ul.Close()
		lastErr = err
	}
	if tcpLn == nil || udpLn == nil {
		return "", nil, fmt.Errorf("failed to bind matching UDP+TCP port: %w", lastErr)
	}

	var mu sync.Mutex
	counts := make(map[string]int)
	nextAttempt := func(req []byte) int {
		_, qname, qtype, _, err := s51ParseQuestion(req)
		if err != nil {
			return 1
		}
		key := fmt.Sprintf("%s/%d", strings.ToLower(qname), qtype)
		mu.Lock()
		counts[key]++
		c := counts[key]
		mu.Unlock()
		return c
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, raddr, err := udpLn.ReadFrom(buf)
			if err != nil {
				return
			}
			pkt := append([]byte(nil), buf[:n]...)
			go func() {
				att := nextAttempt(pkt)
				resp, drop := handler(pkt, false, att)
				if !drop && len(resp) > 0 {
					_, _ = udpLn.WriteTo(resp, raddr)
				}
			}()
		}
	}()

	go func() {
		defer wg.Done()
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(conn net.Conn) {
				defer wg.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				var lenBuf [2]byte
				if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
					return
				}
				ln := binary.BigEndian.Uint16(lenBuf[:])
				pkt := make([]byte, ln)
				if _, err := io.ReadFull(conn, pkt); err != nil {
					return
				}
				att := nextAttempt(pkt)
				resp, drop := handler(pkt, true, att)
				if drop || len(resp) == 0 {
					return
				}
				var outLen [2]byte
				binary.BigEndian.PutUint16(outLen[:], uint16(len(resp)))
				_, _ = conn.Write(append(outLen[:], resp...))
			}(c)
		}
	}()

	stop := func() {
		_ = udpLn.Close()
		_ = tcpLn.Close()
		wg.Wait()
	}
	go func() {
		if ctx != nil {
			<-ctx.Done()
			stop()
		}
	}()
	return addr, stop, nil
}

func s51RunSmokeAAndAAAA(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	addr, stop, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
		_, _, qtype, _, err := s51ParseQuestion(req)
		if err != nil {
			return nil, true
		}
		switch qtype {
		case 1: // A
			ip1 := net.ParseIP("93.184.216.34").To4()
			ip2 := net.ParseIP("93.184.216.35").To4()
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 1, TTL: 120, RData: ip1},
				{NamePtr: 12, Type: 1, TTL: 120, RData: ip2},
			})
			return resp, false
		case 28: // AAAA
			ip6 := net.ParseIP("2606:2800:220:1:248:1893:25c8:1946").To16()
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 28, TTL: 60, RData: ip6},
			})
			return resp, false
		case 16: // TXT ("v=spf1", "ok")
			var txt []byte
			for _, s := range []string{"v=spf1", "ok"} {
				txt = append(txt, byte(len(s)))
				txt = append(txt, s...)
			}
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 16, TTL: 90, RData: txt},
			})
			return resp, false
		case 15: // MX (10 mail.example.test)
			var mx [2]byte
			binary.BigEndian.PutUint16(mx[:], 10)
			rdata := append(mx[:], s51EncodeName("mail.example.test")...)
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 15, TTL: 180, RData: rdata},
			})
			return resp, false
		case 33: // SRV (5 20 8443 svc.example.test)
			var srv [6]byte
			binary.BigEndian.PutUint16(srv[0:2], 5)
			binary.BigEndian.PutUint16(srv[2:4], 20)
			binary.BigEndian.PutUint16(srv[4:6], 8443)
			rdata := append(srv[:], s51EncodeName("svc.example.test")...)
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 33, TTL: 60, RData: rdata},
			})
			return resp, false
		default:
			resp, _ := s51BuildResp(req, 0x8180, nil)
			return resp, false
		}
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	var peak uint64
	outA := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "example.test", "--type", "A"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outA.PeakRSSBytes > peak {
		peak = outA.PeakRSSBytes
	}
	if outA.StartErr != nil || outA.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("A query failed: code=%d err=%v stderr=%s", outA.ExitCode, outA.StartErr, string(outA.Stderr))}
	}
	var parsedA s51JSONOutput
	if err := json.Unmarshal(outA.Stdout, &parsedA); err != nil || parsedA.RCodeName != "NOERROR" || parsedA.Transport != "udp" || len(parsedA.Answers) != 2 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("unexpected A JSON: %s", string(outA.Stdout))}
	}
	if s51DataStr(parsedA.Answers[0].Data) != "93.184.216.34" || s51DataStr(parsedA.Answers[1].Data) != "93.184.216.35" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("unexpected A answers: %+v", parsedA.Answers)}
	}

	outAAAA := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "example.test", "--type", "AAAA"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outAAAA.PeakRSSBytes > peak {
		peak = outAAAA.PeakRSSBytes
	}
	if outAAAA.StartErr != nil || outAAAA.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("AAAA query failed: code=%d err=%v", outAAAA.ExitCode, outAAAA.StartErr)}
	}
	var parsedAAAA s51JSONOutput
	if err := json.Unmarshal(outAAAA.Stdout, &parsedAAAA); err != nil || parsedAAAA.RCodeName != "NOERROR" || len(parsedAAAA.Answers) != 1 || parsedAAAA.Answers[0].Type != "AAAA" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("unexpected AAAA JSON: %s", string(outAAAA.Stdout))}
	}
	if net.ParseIP(s51DataStr(parsedAAAA.Answers[0].Data)).String() != "2606:2800:220:1:248:1893:25c8:1946" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("unexpected AAAA data: %+v", parsedAAAA.Answers)}
	}

	// TXT conformance
	outTXT := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "example.test", "--type", "TXT"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outTXT.PeakRSSBytes > peak {
		peak = outTXT.PeakRSSBytes
	}
	var parsedTXT s51JSONOutput
	var txtVals []string
	if outTXT.ExitCode != 0 || json.Unmarshal(outTXT.Stdout, &parsedTXT) != nil || len(parsedTXT.Answers) != 1 || json.Unmarshal(parsedTXT.Answers[0].Data, &txtVals) != nil || len(txtVals) != 2 || txtVals[0] != "v=spf1" || txtVals[1] != "ok" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("TXT mismatch: exit=%d out=%s", outTXT.ExitCode, string(outTXT.Stdout))}
	}

	// MX conformance
	outMX := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "example.test", "--type", "MX"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outMX.PeakRSSBytes > peak {
		peak = outMX.PeakRSSBytes
	}
	var parsedMX s51JSONOutput
	var mxVal struct {
		Preference uint16 `json:"preference"`
		Exchange   string `json:"exchange"`
	}
	if outMX.ExitCode != 0 || json.Unmarshal(outMX.Stdout, &parsedMX) != nil || len(parsedMX.Answers) != 1 || json.Unmarshal(parsedMX.Answers[0].Data, &mxVal) != nil || mxVal.Preference != 10 || mxVal.Exchange != "mail.example.test" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 4, Message: fmt.Sprintf("MX mismatch: exit=%d out=%s", outMX.ExitCode, string(outMX.Stdout))}
	}

	// SRV conformance
	outSRV := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "_sip._tcp.example.test", "--type", "SRV"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outSRV.PeakRSSBytes > peak {
		peak = outSRV.PeakRSSBytes
	}
	var parsedSRV s51JSONOutput
	var srvVal struct {
		Priority uint16 `json:"priority"`
		Weight   uint16 `json:"weight"`
		Port     uint16 `json:"port"`
		Target   string `json:"target"`
	}
	if outSRV.ExitCode != 0 || json.Unmarshal(outSRV.Stdout, &parsedSRV) != nil || len(parsedSRV.Answers) != 1 || json.Unmarshal(parsedSRV.Answers[0].Data, &srvVal) != nil || srvVal.Priority != 5 || srvVal.Weight != 20 || srvVal.Port != 8443 || srvVal.Target != "svc.example.test" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 5, Message: fmt.Sprintf("SRV mismatch: exit=%d out=%s", outSRV.ExitCode, string(outSRV.Stdout))}
	}

	return CustomRunResult{
		Passed:          true,
		Duration:        time.Since(start),
		PeakRSSBytes:    peak,
		InvocationCount: 5,
		Message:         "A, AAAA, TXT, MX, and SRV resolved cleanly",
	}
}

func s51RunCNAMEChain(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	addr, stop, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
		_, _, _, qend, err := s51ParseQuestion(req)
		if err != nil {
			return nil, true
		}
		// Build CNAME chain: alias.example.test -> mid.example.test (with compression pointer to example.test!) -> target.example.test -> 10.20.30.40
		// In question: "alias.example.test": offset 12="alias" (6 bytes), offset 18="example.test"
		midRData := append([]byte{3}, []byte("mid")...)
		midRData = append(midRData, 0xC0, 18) // pointer to example.test
		// Answer 1 RR starts at qend. NamePtr=12, Meta=10 bytes, RData=6 bytes -> next RR starts at qend+18.
		// Target inside Answer 1 RData starts at qend + 2 + 10 = qend + 12.
		midOwnerOffset := uint16(qend + 12)
		targetRData := append([]byte{6}, []byte("target")...)
		targetRData = append(targetRData, 0xC0, 18)
		targetOwnerOffset := uint16(qend + 2 + 10 + len(midRData) + 2 + 10)

		ip := net.ParseIP("10.20.30.40").To4()
		resp, _ := s51BuildResp(req, 0x8180, []s51RR{
			{NamePtr: 12, Type: 5, TTL: 300, RData: midRData},
			{NamePtr: midOwnerOffset, Type: 5, TTL: 300, RData: targetRData},
			{NamePtr: targetOwnerOffset, Type: 1, TTL: 60, RData: ip},
		})
		return resp, false
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "alias.example.test", "--type", "A"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("cname query failed: code=%d err=%v", out.ExitCode, out.StartErr)}
	}
	var parsed s51JSONOutput
	if err := json.Unmarshal(out.Stdout, &parsed); err != nil || parsed.RCodeName != "NOERROR" || len(parsed.Answers) != 3 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 3 CNAME+A answers, got: %s", string(out.Stdout))}
	}
	if parsed.Answers[0].Type != "CNAME" || s51DataStr(parsed.Answers[0].Data) != "mid.example.test" ||
		parsed.Answers[1].Type != "CNAME" || s51DataStr(parsed.Answers[1].Data) != "target.example.test" ||
		parsed.Answers[2].Type != "A" || s51DataStr(parsed.Answers[2].Data) != "10.20.30.40" {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("wrong CNAME chain values: %+v", parsed.Answers)}
	}
	return CustomRunResult{
		Passed:          true,
		Duration:        time.Since(start),
		PeakRSSBytes:    out.PeakRSSBytes,
		InvocationCount: 1,
		Message:         "multi-hop CNAME chain with cross-RR compression pointers decoded",
	}
}

func s51RunRetryAndTCFallback(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var sawTCP atomic.Bool
	addr, stop, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
		_, qname, _, _, err := s51ParseQuestion(req)
		if err != nil {
			return nil, true
		}
		if strings.HasPrefix(qname, "drop.") {
			if attempt == 1 {
				return nil, true // drop first UDP packet
			}
			resp, _ := s51BuildResp(req, 0x8180, []s51RR{
				{NamePtr: 12, Type: 1, TTL: 30, RData: net.ParseIP("192.0.2.10").To4()},
			})
			return resp, false
		}
		// TC=1 over UDP -> full answer over TCP
		if !isTCP {
			resp, _ := s51BuildResp(req, 0x8380, nil) // TC bit = 0x0200
			return resp, false
		}
		sawTCP.Store(true)
		resp, _ := s51BuildResp(req, 0x8180, []s51RR{
			{NamePtr: 12, Type: 1, TTL: 30, RData: net.ParseIP("198.51.100.77").To4()},
		})
		return resp, false
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	var peak uint64
	out1 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "drop.example.test", "--type", "A", "--timeout-ms", "150", "--retries", "2"), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	peak = out1.PeakRSSBytes
	if out1.StartErr != nil || out1.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("retry query failed: code=%d err=%v stderr=%s", out1.ExitCode, out1.StartErr, string(out1.Stderr))}
	}
	var p1 s51JSONOutput
	if err := json.Unmarshal(out1.Stdout, &p1); err != nil || p1.RCodeName != "NOERROR" || len(p1.Answers) != 1 || s51DataStr(p1.Answers[0].Data) != "192.0.2.10" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("retry wrong output: %s", string(out1.Stdout))}
	}

	out2 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "trunc.example.test", "--type", "A", "--timeout-ms", "300", "--retries", "1"), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if out2.StartErr != nil || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("tc fallback query failed: code=%d err=%v stderr=%s", out2.ExitCode, out2.StartErr, string(out2.Stderr))}
	}
	var p2 s51JSONOutput
	if err := json.Unmarshal(out2.Stdout, &p2); err != nil || p2.RCodeName != "NOERROR" || p2.Transport != "tcp" || !sawTCP.Load() || len(p2.Answers) != 1 || s51DataStr(p2.Answers[0].Data) != "198.51.100.77" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("tc fallback wrong output: %s (sawTCP=%v)", string(out2.Stdout), sawTCP.Load())}
	}

	return CustomRunResult{
		Passed:          true,
		Duration:        time.Since(start),
		PeakRSSBytes:    peak,
		InvocationCount: 2,
		Message:         "UDP retry on drop and automatic TCP fallback on TC=1 passed",
	}
}

func s51RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	addr, stop, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
		_, qname, _, _, err := s51ParseQuestion(req)
		if err != nil {
			return nil, true
		}
		if strings.HasPrefix(qname, "nx.") {
			resp, _ := s51BuildResp(req, 0x8183, nil) // RCODE=3 (NXDOMAIN)
			return resp, false
		}
		// Self-referencing pointer loop inside Answer NAME (points back to itself!)
		id, _, _, qend, _ := s51ParseQuestion(req)
		pkt := make([]byte, qend+12)
		copy(pkt, req[:qend])
		binary.BigEndian.PutUint16(pkt[0:2], id)
		binary.BigEndian.PutUint16(pkt[2:4], 0x8180)
		binary.BigEndian.PutUint16(pkt[4:6], 1)
		binary.BigEndian.PutUint16(pkt[6:8], 1)
		ptr := uint16(qend) // points directly to itself!
		pkt[qend] = byte(0xC0 | (ptr >> 8))
		pkt[qend+1] = byte(ptr & 0xFF)
		binary.BigEndian.PutUint16(pkt[qend+2:qend+4], 1)
		binary.BigEndian.PutUint16(pkt[qend+4:qend+6], 1)
		binary.BigEndian.PutUint32(pkt[qend+6:qend+10], 60)
		binary.BigEndian.PutUint16(pkt[qend+10:qend+12], 4)
		pkt = append(pkt, 1, 2, 3, 4)
		return pkt, false
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	var peak uint64
	// 1. NXDOMAIN
	outNX := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "nx.example.test", "--type", "A"), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
	peak = outNX.PeakRSSBytes
	if outNX.StartErr != nil || outNX.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("NXDOMAIN exited %d: %v", outNX.ExitCode, outNX.StartErr)}
	}
	var pNX s51JSONOutput
	if err := json.Unmarshal(outNX.Stdout, &pNX); err != nil || pNX.RCodeName != "NXDOMAIN" || pNX.RCode != 3 || len(pNX.Answers) != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("wrong NXDOMAIN JSON: %s", string(outNX.Stdout))}
	}

	// 2. Pointer loop rejection (must exit non-zero quickly without timing out!)
	outLoop := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "loop.example.test", "--type", "A", "--timeout-ms", "200", "--retries", "0"), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
	if outLoop.PeakRSSBytes > peak {
		peak = outLoop.PeakRSSBytes
	}
	if outLoop.TimedOut || outLoop.ExitCode == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("pointer loop was not rejected cleanly: timedOut=%v exit=%d stdout=%s", outLoop.TimedOut, outLoop.ExitCode, string(outLoop.Stdout))}
	}

	// 3. Invalid CLI input -> exit 2
	outBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", "bad.test", "--timeout-ms", "0"), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
	if outBad.PeakRSSBytes > peak {
		peak = outBad.PeakRSSBytes
	}
	if outBad.ExitCode != 2 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("expected exit 2 on invalid CLI flag, got %d", outBad.ExitCode)}
	}

	return CustomRunResult{
		Passed:          true,
		Duration:        time.Since(start),
		PeakRSSBytes:    peak,
		InvocationCount: 3,
		Message:         "NXDOMAIN, compression pointer loop guard, and CLI validation verified",
	}
}

func s51RunStressScaled(totalQueries int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		var ids sync.Map
		addr, stop, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
			id, q, typ, qend, err := s51ParseQuestion(req)
			if err != nil || !isTCP || typ != 1 {
				return nil, true
			}
			ids.Store(q, id)
			resp, err := s51StressResponse(req, qend)
			return resp, err != nil
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer stop()

		workers := 24
		if totalQueries < workers {
			workers = totalQueries
		}
		jobs := make(chan int, totalQueries)
		for i := 0; i < totalQueries; i++ {
			jobs <- i
		}
		close(jobs)

		var mu sync.Mutex
		var peak uint64
		var failedCount atomic.Int64
		var firstFail string
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for i := range jobs {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					domain := fmt.Sprintf("host-%d.stress.test", i)
					out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "query", "--server", addr, "--name", domain, "--type", "A", "--tcp", "--timeout-ms", "1500", "--retries", "0"), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
					mu.Lock()
					if out.PeakRSSBytes > peak {
						peak = out.PeakRSSBytes
					}
					if out.StartErr != nil || out.ExitCode != 0 {
						failedCount.Add(1)
						if firstFail == "" {
							firstFail = fmt.Sprintf("q=%s code=%d err=%v stderr=%s", domain, out.ExitCode, out.StartErr, string(out.Stderr))
						}
					} else {
						id, ok := ids.Load(domain)
						verr := s51CheckStress(out.Stdout, domain, id)
						if !ok || verr != nil {
							failedCount.Add(1)
							if firstFail == "" {
								firstFail = fmt.Sprintf("q=%s mismatching TCP answers: %v", domain, verr)
							}
						}
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		if failedCount.Load() > 0 {
			return CustomRunResult{
				Passed:          false,
				Duration:        time.Since(start),
				PeakRSSBytes:    peak,
				InvocationCount: totalQueries,
				Message:         fmt.Sprintf("%d/%d queries failed: %s", failedCount.Load(), totalQueries, firstFail),
			}
		}
		return CustomRunResult{
			Passed:          true,
			Duration:        time.Since(start),
			PeakRSSBytes:    peak,
			InvocationCount: totalQueries,
			Message:         fmt.Sprintf("%d large chained TCP DNS replies checked", totalQueries),
		}
	}
}

// Cross-RR chains are bounded (five links maximum), with nonconstant owner,
// TTL and address values. Decoding must follow both a label+suffix pointer
// in RDATA and pointers to earlier owner fields.
func s51StressResponse(req []byte, qend int) ([]byte, error) {
	nxt := qend
	var rrs []s51RR
	var owner uint16
	for i := 0; i < 100; i++ {
		if i%5 == 0 {
			data := []byte{2, 'n', byte('a' + i/5), 0xc0, 0x0c}
			rrs = append(rrs, s51RR{NamePtr: 12, Type: 5, TTL: uint32(300 + i), RData: data})
			owner = uint16(nxt + 12)
			nxt += 12 + len(data)
		} else {
			rrs = append(rrs, s51RR{NamePtr: owner, Type: 1, TTL: uint32(300 + i), RData: []byte{192, 0, 2, byte(i + 1)}})
			owner = uint16(nxt)
			nxt += 16
		}
	}
	return s51BuildResp(req, 0x8180, rrs)
}
func s51CheckStress(data []byte, domain string, wantID any) error {
	var p struct {
		ID        *uint16
		RCode     *int
		RCodeName string `json:"rcode_name"`
		Transport string
		Fallback  *bool `json:"truncated_fallback"`
		Question  struct{ Name, Type string }
		Answers   []s51JSONAnswer
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	if p.ID == nil || *p.ID != wantID || p.RCode == nil || *p.RCode != 0 || p.RCodeName != "NOERROR" || p.Transport != "tcp" || p.Fallback == nil || *p.Fallback || p.Question.Name != domain || p.Question.Type != "A" || len(p.Answers) != 100 {
		return fmt.Errorf("invalid envelope or answer count: %d", len(p.Answers))
	}
	for i, r := range p.Answers {
		alias := fmt.Sprintf("n%c.%s", 'a'+i/5, domain)
		owner, ty, rdata := alias, "A", fmt.Sprintf("192.0.2.%d", i+1)
		if i%5 == 0 {
			owner, ty, rdata = domain, "CNAME", alias
		}
		if r.Name != owner || r.Type != ty || r.TTL != uint32(300+i) || s51DataStr(r.Data) != rdata {
			return fmt.Errorf("answer %d: want %s %s %d %s", i, owner, ty, 300+i, rdata)
		}
	}
	return nil
}
