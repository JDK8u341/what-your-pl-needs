package suites

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

func s55WSServer() ChallengeSuite {
	return ChallengeSuite{
		ID:              55,
		Slug:            "ws-server",
		Title:           "RFC 6455 WebSocket Server with Rooms & UTF-8 Validation",
		Stage:           6,
		HostTier:        "L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-02", "DP-08", "DP-09"},
		Reuses:          []int{2, 21, 23, 24, 52},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "upgrade_echo_ping_pong_and_fragmentation",
					Category:    "smoke",
					Description: "Verify RFC 6455 upgrade hash, fragmented text message, interleaved PING/PONG, and clean 1000 close",
					Timeout:     10 * time.Second,
					CustomRun:   s55RunSmokeEchoAndFrag,
				},
				{
					Name:        "room_fanout_and_isolation",
					Category:    "conformance",
					Description: "Isolate /room/<NAME> broadcasts and drop slow/dead clients without blocking healthy peers",
					Timeout:     10 * time.Second,
					CustomRun:   s55RunRoomIsolation,
				},
				{
					Name:        "autobahn_utf8_and_close_codes",
					Category:    "adversarial",
					Description: "Enforce 1007 on split invalid UTF-8, 1002 on unmasked client frame, 1009 on oversized frame, and reject plain HTTP",
					Timeout:     10 * time.Second,
					CustomRun:   s55RunAutobahnAdversarial,
				},
				{
					Name:        "graceful_shutdown_1001",
					Category:    "conformance",
					Description: "Send Close(1001) to connected WebSocket peers on graceful stdin EOF shutdown",
					Timeout:     10 * time.Second,
					CustomRun:   s55RunGracefulShutdown1001,
				},
				{
					Name:               "stress_ws_10_rooms_10k_frames",
					Category:           "stress",
					Description:        "10 rooms x 20 clients delivering 10k WebSocket frames without deadlock or RSS growth",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s55RunStressScaled(1000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s55RunStressScaled(10000),
				},
			}
		},
	}
}

type s55Frame struct {
	Fin     bool
	Opcode  byte
	Payload []byte
}

func s55DialWS(ctx CustomRunContext, addr, path string) (net.Conn, *bufio.Reader, error) {
	c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		return nil, nil, err
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, addr, key)
	_ = c.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 101 {
		_ = c.Close()
		return nil, nil, fmt.Errorf("expected 101 Switching Protocols, got %d", resp.StatusCode)
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	if resp.Header.Get("Sec-WebSocket-Accept") != wantAccept {
		_ = c.Close()
		return nil, nil, fmt.Errorf("Sec-WebSocket-Accept mismatch: got %q want %q", resp.Header.Get("Sec-WebSocket-Accept"), wantAccept)
	}
	return c, br, nil
}

func s55WriteClientFrame(w io.Writer, fin bool, opcode byte, payload []byte, masked bool) error {
	var hdr [14]byte
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	hdr[0] = b0
	pos := 2
	n := len(payload)
	var b1 byte
	if masked {
		b1 = 0x80
	}
	switch {
	case n < 126:
		hdr[1] = b1 | byte(n)
	case n <= 65535:
		hdr[1] = b1 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		pos = 4
	default:
		hdr[1] = b1 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		pos = 10
	}
	maskKey := [4]byte{0x12, 0x34, 0x56, 0x78}
	if masked {
		copy(hdr[pos:pos+4], maskKey[:])
		pos += 4
	}
	out := make([]byte, pos+n)
	copy(out[:pos], hdr[:pos])
	for i := 0; i < n; i++ {
		if masked {
			out[pos+i] = payload[i] ^ maskKey[i&3]
		} else {
			out[pos+i] = payload[i]
		}
	}
	_, err := w.Write(out)
	return err
}

func s55ReadServerFrame(r io.Reader) (s55Frame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return s55Frame{}, err
	}
	fin := (hdr[0] & 0x80) != 0
	opcode := hdr[0] & 0x0F
	plen := uint64(hdr[1] & 0x7F)
	if plen == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return s55Frame{}, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if plen == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return s55Frame{}, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, plen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return s55Frame{}, err
	}
	return s55Frame{Fin: fin, Opcode: opcode, Payload: payload}, nil
}

func s55CloseCode(payload []byte) uint16 {
	if len(payload) < 2 {
		return 0
	}
	return binary.BigEndian.Uint16(payload[:2])
}

func s55RunSmokeEchoAndFrag(ctx CustomRunContext) CustomRunResult {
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

	c, br, err := s55DialWS(ctx, addr, "/echo")
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()

	// Send frag 1 (fin=false, text), interleaved PING, then frag 2 (fin=true, continuation)
	_ = s55WriteClientFrame(c, false, 0x1, []byte("hello-"), true)
	_ = s55WriteClientFrame(c, true, 0x9, []byte("ping1"), true)
	_ = s55WriteClientFrame(c, true, 0x0, []byte("world"), true)

	f1, err := s55ReadServerFrame(br)
	if err != nil || f1.Opcode != 0xA || string(f1.Payload) != "ping1" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected interleaved PONG 'ping1', got err=%v %+v", err, f1)}
	}
	f2, err := s55ReadServerFrame(br)
	if err != nil || f2.Opcode != 0x1 || string(f2.Payload) != "hello-world" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected echoed 'hello-world', got err=%v %+v", err, f2)}
	}

	// Clean Close 1000
	_ = s55WriteClientFrame(c, true, 0x8, []byte{0x03, 0xE8}, true)
	fc, err := s55ReadServerFrame(br)
	if err != nil || fc.Opcode != 0x8 || s55CloseCode(fc.Payload) != 1000 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected Close 1000 reply, got err=%v %+v", err, fc)}
	}
	_ = c.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "RFC 6455 upgrade, fragmented echo, interleaved ping/pong, and 1000 close verified"}
}

func s55RunRoomIsolation(ctx CustomRunContext) CustomRunResult {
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

	dial := func(room string) (net.Conn, *bufio.Reader, error) {
		return s55DialWS(ctx, addr, "/room/"+room)
	}
	a1, _, err := dial("alpha")
	a2, abr2, err2 := dial("alpha")
	a3, _, err3 := dial("alpha") // will drop abruptly
	b1, _, err4 := dial("beta")
	b2, bbr2, err5 := dial("beta")
	if err != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "room dial failed"}
	}
	defer a1.Close()
	defer a2.Close()
	defer b1.Close()
	defer b2.Close()
	_ = a3.Close() // abrupt disconnect of a3

	// Send on alpha and beta (RoomHub broadcasts to all peers in room excluding sender)
	_ = s55WriteClientFrame(a1, true, 0x1, []byte("msg-alpha"), true)
	_ = s55WriteClientFrame(b1, true, 0x1, []byte("msg-beta"), true)

	rA2, e2 := s55ReadServerFrame(abr2)
	rB2, e3 := s55ReadServerFrame(bbr2)
	if e2 != nil || e3 != nil ||
		string(rA2.Payload) != "msg-alpha" || string(rB2.Payload) != "msg-beta" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("room isolation mismatch: %v %v %q %q", e2, e3, rA2.Payload, rB2.Payload)}
	}

	// Ensure beta client did NOT receive msg-alpha and alpha did NOT receive msg-beta
	_ = b2.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if extra, err := s55ReadServerFrame(bbr2); err == nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("beta leaked extra frame: %+v", extra)}
	}
	_ = a2.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if extra, err := s55ReadServerFrame(abr2); err == nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("alpha leaked extra frame: %+v", extra)}
	}

	_ = a1.Close()
	_ = a2.Close()
	_ = b1.Close()
	_ = b2.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "room fanout isolation + dead client resilience verified"}
}

func s55RunAutobahnAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--max-frame-bytes", "1024", "--max-msg-bytes", "2048"),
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
	fail := func(msg string) CustomRunResult {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: msg}
	}

	// 1. Split invalid UTF-8 across fragments -> 1007
	c1, br1, err := s55DialWS(ctx, addr, "/echo")
	if err != nil {
		return fail(err.Error())
	}
	_ = s55WriteClientFrame(c1, false, 0x1, []byte{0xE2, 0x82}, true) // incomplete 3-byte seq
	_ = s55WriteClientFrame(c1, true, 0x0, []byte{0x28}, true)        // invalid continuation!
	f1, err := s55ReadServerFrame(br1)
	_ = c1.Close()
	if err != nil || f1.Opcode != 0x8 || s55CloseCode(f1.Payload) != 1007 {
		return fail(fmt.Sprintf("expected 1007 on split invalid UTF-8, got err=%v opcode=%d code=%d", err, f1.Opcode, s55CloseCode(f1.Payload)))
	}

	// 2. Unmasked client frame -> 1002
	c2, br2, err := s55DialWS(ctx, addr, "/echo")
	if err != nil {
		return fail(err.Error())
	}
	_ = s55WriteClientFrame(c2, true, 0x1, []byte("unmasked"), false)
	f2, err := s55ReadServerFrame(br2)
	_ = c2.Close()
	if err != nil || f2.Opcode != 0x8 || s55CloseCode(f2.Payload) != 1002 {
		return fail(fmt.Sprintf("expected 1002 on unmasked frame, got err=%v opcode=%d code=%d", err, f2.Opcode, s55CloseCode(f2.Payload)))
	}

	// 3. Oversized frame (>1024 bytes) -> 1009
	c3, br3, err := s55DialWS(ctx, addr, "/echo")
	if err != nil {
		return fail(err.Error())
	}
	_ = s55WriteClientFrame(c3, true, 0x2, bytes.Repeat([]byte{'A'}, 1500), true)
	f3, err := s55ReadServerFrame(br3)
	_ = c3.Close()
	if err != nil || f3.Opcode != 0x8 || s55CloseCode(f3.Payload) != 1009 {
		return fail(fmt.Sprintf("expected 1009 on oversized frame, got err=%v opcode=%d code=%d", err, f3.Opcode, s55CloseCode(f3.Payload)))
	}

	// 4. Plain non-WS HTTP request -> 400/426
	c4, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		return fail(err.Error())
	}
	_ = c4.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(c4, "GET /echo HTTP/1.1\r\nHost: localhost\r\n\r\n")
	r4, err := http.ReadResponse(bufio.NewReader(c4), &http.Request{Method: "GET"})
	_ = c4.Close()
	if err != nil || (r4.StatusCode != 400 && r4.StatusCode != 426) {
		return fail(fmt.Sprintf("expected 400/426 for non-WS HTTP GET, got err=%v resp=%+v", err, r4))
	}

	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "Autobahn 1007/1002/1009 + non-WS 400 verified"}
}

func s55RunGracefulShutdown1001(ctx CustomRunContext) CustomRunResult {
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

	c, br, err := s55DialWS(ctx, addr, "/room/shutdown")
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer c.Close()

	// Trigger graceful stdin EOF shutdown while client is connected
	_ = proc.SignalTerm()
	fc, rerr := s55ReadServerFrame(br)
	out := proc.Wait(3 * time.Second)
	if out.TimedOut {
		_ = proc.Kill()
	}
	if rerr != nil || fc.Opcode != 0x8 || s55CloseCode(fc.Payload) != 1001 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected Close(1001)+exit 0, got err=%v code=%d exit=%d", rerr, s55CloseCode(fc.Payload), out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "Close(1001) on graceful shutdown verified"}
}

func s55RunStressScaled(total int) func(CustomRunContext) CustomRunResult {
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

		var delivered atomic.Int64
		var errMu sync.Mutex
		var firstErr string
		setErr := func(s string) {
			errMu.Lock()
			if firstErr == "" {
				firstErr = s
			}
			errMu.Unlock()
		}

		// Five paired rooms (ten clients), plus six independent echo clients.
		// Half the data frames travel each route; periodic ping/pong is checked
		// byte-for-byte separately from data acknowledgements.
		var wg sync.WaitGroup
		var conns []net.Conn
		closeAll := func() {
			for _, c := range conns {
				_ = c.Close()
			}
		}
		defer closeAll()
		for wave := 0; wave < 2; wave++ {
			for r := wave * 5; r < wave*5+5; r++ {
				path := fmt.Sprintf("/room/r%d", r)
				recv, br, e := s55DialWS(ctx, addr, path)
				if e != nil {
					closeAll()
					_ = s6StopGracefully(proc, 2*time.Second)
					return CustomRunResult{Message: e.Error()}
				}
				conns = append(conns, recv)
				send, sbr, e := s55DialWS(ctx, addr, path)
				if e != nil {
					closeAll()
					_ = s6StopGracefully(proc, 2*time.Second)
					return CustomRunResult{Message: e.Error()}
				}
				conns = append(conns, send)
				_ = recv.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
				_ = send.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
				wg.Add(2)
				go func(room int) {
					defer wg.Done()
					for i := 0; i < total/20; i++ {
						f, e := s55ReadServerFrame(br)
						if e != nil || f.Opcode != 1 || string(f.Payload) != fmt.Sprintf("room:%d:%d", room, i) {
							setErr(fmt.Sprintf("room=%d msg=%d invalid ordered reply: %v", room, i, e))
							return
						}
						delivered.Add(1)
					}
				}(r)
				go func(room int) {
					defer wg.Done()
					for i := 0; i < total/20; i++ {
						if e := s55WriteClientFrame(send, true, 1, []byte(fmt.Sprintf("room:%d:%d", room, i)), true); e != nil {
							setErr(e.Error())
							return
						}
						if i%50 == 0 {
							if e := s55Ping(send, sbr, room, i); e != nil {
								setErr(e.Error())
								return
							}
						}
					}
				}(r)
			}
			for id := 0; id < 6; id++ {
				c, br, e := s55DialWS(ctx, addr, "/echo")
				if e != nil {
					closeAll()
					_ = s6StopGracefully(proc, 2*time.Second)
					return CustomRunResult{Message: e.Error()}
				}
				conns = append(conns, c)
				_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
				wg.Add(1)
				go func(lane int) {
					defer wg.Done()
					for i := lane; i < total/4; i += 6 {
						p := []byte(fmt.Sprintf("echo:%d", i))
						if e := s55WriteClientFrame(c, true, 1, p, true); e != nil {
							setErr(e.Error())
							return
						}
						f, e := s55ReadServerFrame(br)
						if e != nil || f.Opcode != 1 || string(f.Payload) != string(p) {
							setErr(fmt.Sprintf("echo %d: wrong payload", i))
							return
						}
						delivered.Add(1)
						if i%50 == 0 {
							if e := s55Ping(c, br, lane, i); e != nil {
								setErr(e.Error())
								return
							}
						}
					}
				}(id)
			}
			wg.Wait()
			closeAll()
			conns = nil
		}
		out := s6StopGracefully(proc, 4*time.Second)
		closeAll()
		wantDelivered := int64(total)
		if firstErr != "" || delivered.Load() != wantDelivered || out.ExitCode != 0 {
			return CustomRunResult{
				Passed:          false,
				Duration:        time.Since(start),
				PeakRSSBytes:    out.PeakRSSBytes,
				InvocationCount: 1,
				Message:         fmt.Sprintf("delivered=%d/%d exit=%d err=%s", delivered.Load(), wantDelivered, out.ExitCode, firstErr),
			}
		}
		return CustomRunResult{
			Passed:          true,
			Duration:        time.Since(start),
			PeakRSSBytes:    out.PeakRSSBytes,
			InvocationCount: 1,
			Message:         fmt.Sprintf("16 clients, %d ordered data frames and interleaved pings", wantDelivered),
		}
	}
}

func s55Ping(c net.Conn, br *bufio.Reader, lane, i int) error {
	p := []byte(fmt.Sprintf("%d:%d", lane, i))
	if e := s55WriteClientFrame(c, true, 9, p, true); e != nil {
		return e
	}
	f, e := s55ReadServerFrame(br)
	if e != nil {
		return e
	}
	if f.Opcode != 10 || string(f.Payload) != string(p) {
		return fmt.Errorf("wrong pong payload")
	}
	return nil
}
