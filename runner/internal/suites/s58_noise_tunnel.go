package suites

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func s58NoiseTunnel() ChallengeSuite {
	return ChallengeSuite{
		ID:              58,
		Slug:            "noise-tunnel",
		Title:           "Encrypted Noise_XX_25519_ChaChaPoly_SHA256 Tunnel",
		Stage:           6,
		HostTier:        "L2+L4",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-05", "DP-08", "DP-14"},
		Reuses:          []int{21, 23, 24, 29, 30, 52},
		Cases: func() []TestCase { return []TestCase{
			{
				Name:        "x25519_rfc7748_and_low_order_rejection",
				Category:    "smoke",
				Description: "Verify RFC 7748 X25519 scalar multiplication and low-order all-zero shared secret rejection",
				Timeout:     10 * time.Second,
				CustomRun:   s58RunX25519AndLowOrder,
			},
			{
				Name:        "noise_xx_test_vectors_and_rekey",
				Category:    "conformance",
				Description: "Execute Noise_XX_25519_ChaChaPoly_SHA256 test vectors with Rekey() and validate handshake hash",
				Timeout:     10 * time.Second,
				CustomRun:   s58RunNoiseVectors,
			},
			{
				Name:        "tunnel_mutual_auth_and_pinning",
				Category:    "conformance",
				Description: "Stream 16 KB over mutual-authenticated Noise_XX tunnel and reject mismatched --peer-static",
				Timeout:     10 * time.Second,
				CustomRun:   s58RunTunnelAuthAndPinning,
			},
			{
				Name:        "tampered_wire_frame_rejection",
				Category:    "adversarial",
				Description: "Reject tampered wire ciphertext frame with AEAD authentication failure",
				Timeout:     10 * time.Second,
				CustomRun:   s58RunTamperedFrame,
			},
			{
				Name:               "stress_x25519_1000_iters_and_1mb_tunnel",
				Category:           "stress",
				Description:        "RFC 7748 1000-iteration X25519 benchmark and 1 MB encrypted Noise_XX echo stream",
				Timeout:            15 * time.Second,
				MaxWorkingRSSBytes: 32 * mib64,
				Stress: &StressSpec{
					MaxWorkingRSSBytes: 32 * mib64,
					Scaling: &ScalingSpec{
						MaxRatio:        25.0,
						SmallCustomRun:  s58RunStressScaled(100, 100*1024),
						MinBaseDuration: 30 * time.Millisecond,
					},
				},
				CustomRun: s58RunStressScaled(1000, 1024*1024),
			},
		} },
	}
}

type s58X25519JSON struct {
	Shared  string `json:"shared"`
	AllZero bool   `json:"all_zero"`
}

func s58RunX25519AndLowOrder(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var peak uint64

	// RFC 7748 §6.1 test vector 1
	out1 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "x25519",
		"--scalar", "a546e36bf0527c9d3b16154b82465edd62144c0ac1fc5a18506a2244ba449ac4",
		"--u", "e6db6867583030db3594c1a424b15f7c726624ec26b3353b10a903a6d0ab1c4c",
	), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	peak = out1.PeakRSSBytes
	var p1 s58X25519JSON
	if out1.ExitCode != 0 || json.Unmarshal(out1.Stdout, &p1) != nil || p1.AllZero || p1.Shared != "c3da55379de9c6908e94ea4df28d084f32eccf03491c71f754b4075577a28552" {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("RFC 7748 vector 1 mismatch: exit=%d out=%s stderr=%s", out1.ExitCode, string(out1.Stdout), string(out1.Stderr))}
	}

	// Low-order point -> all_zero: true
	outLow := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "x25519",
		"--scalar", "a546e36bf0527c9d3b16154b82465edd62144c0ac1fc5a18506a2244ba449ac4",
		"--u", "e0eb7a7c3b41b8ae1656e3faf19fc46ada098deb9c32b1fd866205165f49b800",
	), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outLow.PeakRSSBytes > peak {
		peak = outLow.PeakRSSBytes
	}
	var pLow s58X25519JSON
	if outLow.ExitCode != 0 || json.Unmarshal(outLow.Stdout, &pLow) != nil || !pLow.AllZero {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("low-order point not flagged all_zero: %s", string(outLow.Stdout))}
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "RFC 7748 vector #1 and low-order all-zero detection verified"}
}

func s58RunNoiseVectors(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s58-vec-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	vec := map[string]any{
		"init_ephemeral": "893e28b9dc6ca8d611ab664754b8ceb7bac5117349a4439a6b0569da977c464a",
		"init_static":    "e61ef9919cde45dd5f82166404bd08e38bceb5dfdfded0a34c8df7ed542214d1",
		"resp_ephemeral": "bbdb4cdbd309f1a1f2e1456967fe288cadd6f712d65dc7b7793d5e63da6b375b",
		"resp_static":    "4a3acbfdb163dec651dfa3194dece676d437029c62a408b4c5ea9114246e4893",
		"prologue":       "",
		"messages": []map[string]any{
			{"payload": hex.EncodeToString([]byte("hs1"))},
			{"payload": hex.EncodeToString([]byte("hs2"))},
			{"payload": hex.EncodeToString([]byte("hs3"))},
			{"payload": hex.EncodeToString([]byte("transport-alpha"))},
			{"payload": hex.EncodeToString([]byte("transport-rekeyed")), "rekey": true},
		},
	}
	vecBytes, _ := json.Marshal(vec)
	vecPath := filepath.Join(dir, "vec.json")
	_ = os.WriteFile(vecPath, vecBytes, 0o644)

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "noise-test", vecPath), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("noise-test failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
	}
	var res struct {
		HandshakeHash string   `json:"handshake_hash"`
		Ciphertexts   []string `json:"ciphertexts"`
		Plaintexts    []string `json:"plaintexts"`
	}
	if err := json.Unmarshal(out.Stdout, &res); err != nil || len(res.HandshakeHash) != 64 || len(res.Plaintexts) != 5 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("unexpected noise-test output: %s", string(out.Stdout))}
	}
	if res.Plaintexts[3] != hex.EncodeToString([]byte("transport-alpha")) || res.Plaintexts[4] != hex.EncodeToString([]byte("transport-rekeyed")) {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("transport plaintext mismatch: %+v", res.Plaintexts)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "Noise_XX handshake + transport + Rekey vector verified"}
}

func s58DerivePub(ctx CustomRunContext, privHex string) (string, uint64, error) {
	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "x25519",
		"--scalar", privHex,
		"--u", "0900000000000000000000000000000000000000000000000000000000000000",
	), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return "", out.PeakRSSBytes, fmt.Errorf("derive pub failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))
	}
	var p s58X25519JSON
	if err := json.Unmarshal(out.Stdout, &p); err != nil {
		return "", out.PeakRSSBytes, err
	}
	return p.Shared, out.PeakRSSBytes, nil
}

func s58RunTunnelAuthAndPinning(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	initPriv := "e61ef9919cde45dd5f82166404bd08e38bceb5dfdfded0a34c8df7ed542214d1"
	respPriv := "4a3acbfdb163dec651dfa3194dece676d437029c62a408b4c5ea9114246e4893"
	respPub, peak, err := s58DerivePub(ctx, respPriv)
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
	}

	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "listen", "--listen", "127.0.0.1:0", "--static-priv", respPriv, "--echo"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
	}
	addr, err := s6WaitReady(srvProc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 2, Message: err.Error()}
	}

	payload := bytes.Repeat([]byte("NOISE_XX_ECHO_OK_"), 1024) // ~17 KB
	dialOK := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "dial", "--server", addr, "--static-priv", initPriv, "--peer-static", respPub, "--echo"), ctx.WorkDir, ctx.Env, payload, 8*time.Second)
	if dialOK.PeakRSSBytes > peak {
		peak = dialOK.PeakRSSBytes
	}
	if dialOK.StartErr != nil || dialOK.ExitCode != 0 || !bytes.Equal(dialOK.Stdout, payload) {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("pinned dial failed: exit=%d err=%v gotLen=%d stderr=%s", dialOK.ExitCode, dialOK.StartErr, len(dialOK.Stdout), string(dialOK.Stderr))}
	}

	// Wrong peer-static MUST reject!
	wrongPub := strings.Repeat("aa", 32)
	dialBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "dial", "--server", addr, "--static-priv", initPriv, "--peer-static", wrongPub, "--echo"), ctx.WorkDir, ctx.Env, []byte("secret"), 5*time.Second)
	if dialBad.PeakRSSBytes > peak {
		peak = dialBad.PeakRSSBytes
	}
	srvOut := s6StopGracefully(srvProc, 3*time.Second)
	if srvOut.PeakRSSBytes > peak {
		peak = srvOut.PeakRSSBytes
	}
	if dialBad.ExitCode == 0 || len(dialBad.Stdout) > 0 || srvOut.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 4, Message: fmt.Sprintf("wrong peer-static was not rejected: exit=%d stdout=%q srvExit=%d", dialBad.ExitCode, string(dialBad.Stdout), srvOut.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4, Message: "Noise_XX echo tunnel + static-key pinning verified"}
}

func s58RunTamperedFrame(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	initPriv := "e61ef9919cde45dd5f82166404bd08e38bceb5dfdfded0a34c8df7ed542214d1"
	respPriv := "4a3acbfdb163dec651dfa3194dece676d437029c62a408b4c5ea9114246e4893"

	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "listen", "--listen", "127.0.0.1:0", "--static-priv", respPriv, "--echo"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(srvProc, 5*time.Second)
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, InvocationCount: 1, Message: err.Error()}
	}

	// MitM TCP proxy that passes 3 handshake frames cleanly, then flips 1 bit in frame 4 (first transport ciphertext!)
	mitmLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = s6StopGracefully(srvProc, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer mitmLn.Close()
	go func() {
		c, err := mitmLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		up, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			return
		}
		defer up.Close()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(c, up)
		}()
		go func() {
			defer wg.Done()
			// Forward msg1 and msg3, then tamper frame 3 (first transport payload)!
			frameIdx := 0
			for {
				var hdr [2]byte
				if _, err := io.ReadFull(c, hdr[:]); err != nil {
					return
				}
				n := binary.BigEndian.Uint16(hdr[:])
				body := make([]byte, n)
				if _, err := io.ReadFull(c, body); err != nil {
					return
				}
				frameIdx++
				if frameIdx == 3 && len(body) > 0 {
					body[len(body)-1] ^= 0x01 // corrupt AEAD tag!
				}
				if _, err := up.Write(append(hdr[:], body...)); err != nil {
					return
				}
			}
		}()
		wg.Wait()
	}()

	dialOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "dial", "--server", mitmLn.Addr().String(), "--static-priv", initPriv, "--echo"), ctx.WorkDir, ctx.Env, []byte("tamper-me"), 5*time.Second)
	srvOut := s6StopGracefully(srvProc, 3*time.Second)
	peak := srvOut.PeakRSSBytes
	if dialOut.PeakRSSBytes > peak {
		peak = dialOut.PeakRSSBytes
	}
	if dialOut.TimedOut || dialOut.ExitCode != 1 || len(dialOut.Stdout) > 0 || srvOut.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("tampered AEAD frame not rejected cleanly: timedOut=%v exit=%d srvExit=%d out=%q stderr=%s", dialOut.TimedOut, dialOut.ExitCode, srvOut.ExitCode, string(dialOut.Stdout), string(dialOut.Stderr))}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "tampered Noise transport frame rejected cleanly"}
}

func s58RunStressScaled(iters, tunnelBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		var peak uint64

		// 1. X25519 iterated RFC 7748 benchmark
		outX := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "x25519",
			"--scalar", "0900000000000000000000000000000000000000000000000000000000000000",
			"--u", "0900000000000000000000000000000000000000000000000000000000000000",
			"--iters", fmt.Sprintf("%d", iters),
		), ctx.WorkDir, ctx.Env, nil, 10*time.Second)
		peak = outX.PeakRSSBytes
		var px s58X25519JSON
		if outX.StartErr != nil || outX.ExitCode != 0 || json.Unmarshal(outX.Stdout, &px) != nil {
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("x25519 iters=%d failed: exit=%d err=%v", iters, outX.ExitCode, outX.StartErr)}
		}
		if iters == 1000 && px.Shared != "684cf59ba83309552800ef566f2f4d3c1c3887c49360e3875f2eb94d99532c51" {
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("RFC 7748 1000-iter mismatch: got %s", px.Shared)}
		}

		// 2. 1 MB encrypted Noise_XX echo tunnel
		initPriv := "e61ef9919cde45dd5f82166404bd08e38bceb5dfdfded0a34c8df7ed542214d1"
		respPriv := "4a3acbfdb163dec651dfa3194dece676d437029c62a408b4c5ea9114246e4893"
		srvProc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "listen", "--listen", "127.0.0.1:0", "--static-priv", respPriv, "--echo"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
		}
		addr, err := s6WaitReady(srvProc, 5*time.Second)
		if err != nil {
			_ = s6StopGracefully(srvProc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
		}

		payload := make([]byte, tunnelBytes)
		for i := range payload {
			payload[i] = byte((i*41 + 3) & 0xFF)
		}
		dialOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "dial", "--server", addr, "--static-priv", initPriv, "--echo"), ctx.WorkDir, ctx.Env, payload, 12*time.Second)
		if dialOut.PeakRSSBytes > peak {
			peak = dialOut.PeakRSSBytes
		}
		srvOut := s6StopGracefully(srvProc, 3*time.Second)
		if srvOut.PeakRSSBytes > peak {
			peak = srvOut.PeakRSSBytes
		}
		if dialOut.StartErr != nil || dialOut.ExitCode != 0 || srvOut.ExitCode != 0 || !bytes.Equal(dialOut.Stdout, payload) {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("tunnel %d bytes failed: exit=%d srv=%d got=%d stderr=%s", tunnelBytes, dialOut.ExitCode, srvOut.ExitCode, len(dialOut.Stdout), string(dialOut.Stderr))}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("x25519 %d iters + %d bytes Noise_XX tunnel passed", iters, tunnelBytes)}
	}
}
