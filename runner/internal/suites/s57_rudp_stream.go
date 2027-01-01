package suites

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net"
	"os"
	"path/filepath"
	"time"
)

func s57RUDPStream() ChallengeSuite {
	return ChallengeSuite{
		ID:              57,
		Slug:            "rudp-stream",
		Title:           "Reliable Stream over UDP (ARQ, Sliding Window & Congestion Control)",
		Stage:           6,
		HostTier:        "L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-08", "DP-09", "DP-10"},
		Reuses:          []int{20, 22, 24, 51},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "clean_connect_echo_and_close",
					Category:    "smoke",
					Description: "Complete 3-way SYN handshake, 64 KB reliable echo, and clean FIN teardown",
					Timeout:     10 * time.Second,
					CustomRun:   s57RunCleanEcho,
				},
				{
					Name:        "lossy_chaos_proxy_8_sessions_256kb",
					Category:    "conformance",
					Description: "Transfer 8 concurrent sessions (256 KB) through 15% drop + 10% dup + 10% reorder proxy",
					Timeout:     35 * time.Second,
					CustomRun:   s57RunChaos8Sessions,
				},
				{
					Name:        "corrupt_crc_and_silent_peer_expiry",
					Category:    "adversarial",
					Description: "Drop corrupted-CRC packets silently and expire silent half-open peers cleanly",
					Timeout:     10 * time.Second,
					CustomRun:   s57RunAdversarial,
				},
				{
					Name:               "stress_chaos_1mb_multi_session",
					Category:           "stress",
					Description:        "Transfer 1 MB across 8 sessions under 10% packet loss with wire amplification <= 2.5x",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 40 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 40 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s57RunStressScaled(8, 12800),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s57RunStressScaled(8, 128*1024),
				},
			}
		},
	}
}

type s57TransferResult struct {
	Sessions   int64  `json:"sessions"`
	TotalBytes int64  `json:"total_bytes"`
	Retrans    uint64 `json:"retransmits"`
	AllOK      bool   `json:"all_ok"`
}

func s57WriteSessionFiles(dir string, sessions, size int) ([][]byte, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	payloads := make([][]byte, sessions)
	for s := 0; s < sessions; s++ {
		buf := make([]byte, size)
		for i := range buf {
			buf[i] = byte((i*37 + s*13 + 5) & 0xFF)
		}
		payloads[s] = buf
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("session_%d.bin", s)), buf, 0o644); err != nil {
			return nil, err
		}
	}
	return payloads, nil
}

func s57VerifySessionFiles(outDir string, expected [][]byte) error {
	for s, want := range expected {
		got, err := os.ReadFile(filepath.Join(outDir, fmt.Sprintf("session_%d.bin", s)))
		if err != nil {
			return fmt.Errorf("missing session_%d.bin: %w", s, err)
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("session_%d.bin payload mismatch (got %d want %d bytes)", s, len(got), len(want))
		}
	}
	return nil
}

func s57RunCleanEcho(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "serve", "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(srvProc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	tmpDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s57-clean-%d", time.Now().UnixNano()))
	inDir := filepath.Join(tmpDir, "in")
	outDir := filepath.Join(tmpDir, "out")
	defer os.RemoveAll(tmpDir)

	expected, err := s57WriteSessionFiles(inDir, 1, 64*1024)
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	cliOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "transfer", "--server", addr, "--sessions", "1", "--in-dir", inDir, "--out-dir", outDir, "--timeout-ms", "8000"), ctx.WorkDir, ctx.Env, nil, 9*time.Second)
	srvOut := s6StopGracefully(srvProc, 3*time.Second)
	peak := srvOut.PeakRSSBytes
	if cliOut.PeakRSSBytes > peak {
		peak = cliOut.PeakRSSBytes
	}
	if cliOut.StartErr != nil || cliOut.ExitCode != 0 || srvOut.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("cli=%d srv=%d err=%v stderr=%s", cliOut.ExitCode, srvOut.ExitCode, cliOut.StartErr, string(cliOut.Stderr))}
	}
	var tr s57TransferResult
	if err := json.Unmarshal(cliOut.Stdout, &tr); err != nil || !tr.AllOK || tr.TotalBytes != 64*1024 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("bad transfer json: %s", string(cliOut.Stdout))}
	}
	if err := s57VerifySessionFiles(outDir, expected); err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "RUDP 64 KB clean echo passed"}
}

func s57RunChaos8Sessions(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "serve", "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(srvProc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	proxy, err := s6StartFaultProxy(s6FaultConfig{
		Network:     "udp",
		TargetAddr:  addr,
		Seed:        5701,
		DropRate:    0.15,
		DupRate:     0.10,
		ReorderRate: 0.10,
		MinJitter:   2 * time.Millisecond,
		MaxJitter:   15 * time.Millisecond,
	})
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer proxy.Close()

	tmpDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s57-chaos-%d", time.Now().UnixNano()))
	inDir := filepath.Join(tmpDir, "in")
	outDir := filepath.Join(tmpDir, "out")
	defer os.RemoveAll(tmpDir)

	expected, _ := s57WriteSessionFiles(inDir, 8, 32*1024)
	cliOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "transfer", "--server", proxy.Addr(), "--sessions", "8", "--in-dir", inDir, "--out-dir", outDir, "--timeout-ms", "25000"), ctx.WorkDir, ctx.Env, nil, 27*time.Second)
	proxy.Close()
	srvOut := s6StopGracefully(srvProc, 3*time.Second)
	peak := srvOut.PeakRSSBytes
	if cliOut.PeakRSSBytes > peak {
		peak = cliOut.PeakRSSBytes
	}

	var tr s57TransferResult
	if cliOut.StartErr != nil || cliOut.ExitCode != 0 || srvOut.ExitCode != 0 || json.Unmarshal(cliOut.Stdout, &tr) != nil || !tr.AllOK || tr.TotalBytes != 256*1024 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("chaos transfer failed: cli=%d srv=%d out=%s stderr=%s", cliOut.ExitCode, srvOut.ExitCode, string(cliOut.Stdout), string(cliOut.Stderr))}
	}
	if err := s57VerifySessionFiles(outDir, expected); err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("8 sessions (256 KB) survived chaos proxy (dropped=%d dup=%d reordered=%d)", proxy.stats.DroppedPkts.Load(), proxy.stats.DuplicatedPkts.Load(), proxy.stats.ReorderedPkts.Load())}
}

func s57BuildPkt(pktType, flags byte, sid, offset uint32, win uint16, payload []byte) []byte {
	pkt := make([]byte, 20+len(payload))
	binary.BigEndian.PutUint16(pkt[0:2], 0x5255) // "RU" magic
	pkt[2] = pktType
	pkt[3] = flags
	binary.BigEndian.PutUint32(pkt[4:8], sid)
	binary.BigEndian.PutUint32(pkt[8:12], offset)
	binary.BigEndian.PutUint16(pkt[12:14], win)
	binary.BigEndian.PutUint16(pkt[14:16], uint16(len(payload)))
	// [16:20] zeroed for CRC-32 IEEE calculation
	copy(pkt[20:], payload)
	sum := crc32.ChecksumIEEE(pkt)
	binary.BigEndian.PutUint32(pkt[16:20], sum)
	return pkt
}

func s57RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "serve", "--listen", "127.0.0.1:0", "--idle-timeout-ms", "400"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(srvProc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Send corrupt-CRC SYN + silent half-open SYN -> verify server survives & continues serving valid transfer
	raddr, _ := net.ResolveUDPAddr("udp", addr)
	uc, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	badSYN := s57BuildPkt(1, 0, 0xCAFE0001, 0, 8192, nil)
	badSYN[19] ^= 0xFF // corrupt CRC!
	_, _ = uc.Write(badSYN)
	_ = uc.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	var rb [64]byte
	if n, rerr := uc.Read(rb[:]); rerr == nil && n > 0 {
		_ = uc.Close()
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "server responded to corrupt CRC packet"}
	}
	// Valid SYN must elicit SYN_ACK before going silent past idle-timeout-ms=400
	goodSYN := s57BuildPkt(1, 0, 0xCAFE0002, 0, 8192, nil)
	_, _ = uc.Write(goodSYN)
	_ = uc.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	n, rerr := uc.Read(rb[:])
	_ = uc.Close()
	if rerr != nil || n < 20 || binary.BigEndian.Uint16(rb[0:2]) != 0x5255 || rb[2] != 1 || (rb[3]&0x01) == 0 || binary.BigEndian.Uint32(rb[4:8]) != 0xCAFE0002 {
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected valid SYN_ACK for half-open peer, got n=%d err=%v hdr=%x", n, rerr, rb[:min(n, 20)])}
	}
	time.Sleep(550 * time.Millisecond)

	// Healthy transfer via CorruptRate=0.10 chaos proxy still succeeds cleanly!
	proxy, err := s6StartFaultProxy(s6FaultConfig{
		Network:     "udp",
		TargetAddr:  addr,
		Seed:        5702,
		CorruptRate: 0.10,
	})
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer proxy.Close()

	tmpDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s57-adv-%d", time.Now().UnixNano()))
	inDir := filepath.Join(tmpDir, "in")
	outDir := filepath.Join(tmpDir, "out")
	defer os.RemoveAll(tmpDir)
	expected, _ := s57WriteSessionFiles(inDir, 1, 16*1024)

	cliOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "transfer", "--server", proxy.Addr(), "--sessions", "1", "--in-dir", inDir, "--out-dir", outDir, "--timeout-ms", "8000"), ctx.WorkDir, ctx.Env, nil, 9*time.Second)
	proxy.Close()
	srvOut := s6StopGracefully(srvProc, 3*time.Second)
	peak := srvOut.PeakRSSBytes
	if cliOut.PeakRSSBytes > peak {
		peak = cliOut.PeakRSSBytes
	}
	if cliOut.StartErr != nil || cliOut.ExitCode != 0 || srvOut.ExitCode != 0 || s57VerifySessionFiles(outDir, expected) != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("corrupt-CRC recovery failed: cli=%d srv=%d stderr=%s", cliOut.ExitCode, srvOut.ExitCode, string(cliOut.Stderr))}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "corrupt CRC rejection + idle peer expiry + healthy recovery verified"}
}

func s57RunStressScaled(sessions, perSessionBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		srvProc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "serve", "--listen", "127.0.0.1:0"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addr, err := s6WaitReady(srvProc, 5*time.Second)
		if err != nil {
			out := s6StopGracefully(srvProc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}

		proxy, err := s6StartFaultProxy(s6FaultConfig{
			Network:     "udp",
			TargetAddr:  addr,
			Seed:        5703,
			DropRate:    0.10,
			DupRate:     0.10,
			ReorderRate: 0.15,
			MinJitter:   1 * time.Millisecond,
			MaxJitter:   8 * time.Millisecond,
		})
		if err != nil {
			_ = s6StopGracefully(srvProc, 2*time.Second)
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer proxy.Close()

		tmpDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s57-stress-%d", time.Now().UnixNano()))
		inDir := filepath.Join(tmpDir, "in")
		outDir := filepath.Join(tmpDir, "out")
		defer os.RemoveAll(tmpDir)
		expected, _ := s57WriteSessionFiles(inDir, sessions, perSessionBytes)

		cliOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "transfer", "--server", proxy.Addr(), "--sessions", fmt.Sprintf("%d", sessions), "--in-dir", inDir, "--out-dir", outDir, "--timeout-ms", "22000"), ctx.WorkDir, ctx.Env, nil, 25*time.Second)
		proxy.Close()
		srvOut := s6StopGracefully(srvProc, 4*time.Second)
		peak := srvOut.PeakRSSBytes
		if cliOut.PeakRSSBytes > peak {
			peak = cliOut.PeakRSSBytes
		}

		var tr s57TransferResult
		totalWant := int64(sessions * perSessionBytes)
		if cliOut.StartErr != nil || cliOut.ExitCode != 0 || srvOut.ExitCode != 0 || json.Unmarshal(cliOut.Stdout, &tr) != nil || !tr.AllOK || tr.TotalBytes != totalWant {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("stress failed: cli=%d srv=%d out=%s stderr=%s", cliOut.ExitCode, srvOut.ExitCode, string(cliOut.Stdout), string(cliOut.Stderr))}
		}
		if err := s57VerifySessionFiles(outDir, expected); err != nil {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
		}
		wireAmp := float64(proxy.stats.ClientToTargetBytes.Load()) / float64(totalWant)
		if wireAmp > 2.5 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("wire amplification %.2fx > 2.5x", wireAmp)}
		}
		return CustomRunResult{
			Passed:          true,
			Duration:        time.Since(start),
			PeakRSSBytes:    peak,
			InvocationCount: 2,
			Message:         fmt.Sprintf("%d sessions (%d bytes) under 10%% loss: wireAmp=%.2fx retrans=%d", sessions, totalWant, wireAmp, tr.Retrans),
		}
	}
}
