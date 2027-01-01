package suites

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type s100Cluster struct {
	obs      ManagedProc
	obsAddr  string
	core1    ManagedProc
	core1Addr string
	core2    ManagedProc
	core2Addr string
	worker1  ManagedProc
	worker2  ManagedProc
	gw       ManagedProc
	gwAddr   string
	gwURL    string
	obsURL   string
}

func s100StartCluster(ctx CustomRunContext, dir string, timeout time.Duration) (*s100Cluster, error) {
	return s100StartClusterOpts(ctx, dir, timeout, true)
}

func s100StartClusterOpts(ctx CustomRunContext, dir string, timeout time.Duration, startWorker2 bool) (*s100Cluster, error) {
	c := &s100Cluster{}
	var err error
	killAll := func() {
		for _, p := range []ManagedProc{c.gw, c.worker1, c.worker2, c.core1, c.core2, c.obs} {
			if p != nil {
				_ = p.Kill()
			}
		}
	}

	c.obs, err = s8StartProc(ctx, dir, timeout, "obs", "--listen", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	c.obsAddr, err = s7WaitReady(c.obs, 10*time.Second)
	if err != nil {
		killAll()
		return nil, fmt.Errorf("obs ready: %w", err)
	}
	c.obsURL = "http://" + c.obsAddr

	c.core1, err = s8StartProc(ctx, dir, timeout, "core", "--listen", "127.0.0.1:0", "--data-dir", filepath.Join(dir, "c1"), "--node-id", "core-1", "--obs", c.obsURL)
	if err != nil {
		killAll()
		return nil, err
	}
	c.core1Addr, err = s7WaitReady(c.core1, 10*time.Second)
	if err != nil {
		killAll()
		return nil, fmt.Errorf("core1 ready: %w", err)
	}

	c.core2, err = s8StartProc(ctx, dir, timeout, "core", "--listen", "127.0.0.1:0", "--data-dir", filepath.Join(dir, "c2"), "--node-id", "core-2", "--obs", c.obsURL)
	if err != nil {
		killAll()
		return nil, err
	}
	c.core2Addr, err = s7WaitReady(c.core2, 10*time.Second)
	if err != nil {
		killAll()
		return nil, fmt.Errorf("core2 ready: %w", err)
	}

	coresCSV := "http://" + c.core1Addr + ",http://" + c.core2Addr
	c.worker1, err = s8StartProc(ctx, dir, timeout, "worker", "--listen", "127.0.0.1:0", "--core", coresCSV, "--data-dir", filepath.Join(dir, "w1"), "--node-id", "worker-1", "--obs", c.obsURL)
	if err != nil {
		killAll()
		return nil, err
	}
	if _, err = s7WaitReady(c.worker1, 10*time.Second); err != nil {
		killAll()
		return nil, fmt.Errorf("worker1 ready: %w", err)
	}

	if startWorker2 {
		c.worker2, err = s8StartProc(ctx, dir, timeout, "worker", "--listen", "127.0.0.1:0", "--core", coresCSV, "--data-dir", filepath.Join(dir, "w2"), "--node-id", "worker-2", "--obs", c.obsURL)
		if err != nil {
			killAll()
			return nil, err
		}
		if _, err = s7WaitReady(c.worker2, 10*time.Second); err != nil {
			killAll()
			return nil, fmt.Errorf("worker2 ready: %w", err)
		}
	}

	gwTOML := fmt.Sprintf(`
issuer = "https://auth.plforge.local"
audience = "plforge-api"
backends = ["http://%s", "http://%s"]

[[keys]]
kid = "ed-main"
alg = "EdDSA"
seed_hex = "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
active = true

[[users]]
username = "alice"
roles = ["admin", "user"]

[[users]]
username = "bob"
roles = ["user"]

[[routes]]
prefix = "/api"
roles = ["user"]

[[routes]]
prefix = "/ws"
roles = ["user"]

[[routes]]
prefix = "/admin"
roles = ["admin"]
`, c.core1Addr, c.core2Addr)
	gwPath := filepath.Join(dir, "gw.toml")
	_ = s8WriteFile(gwPath, []byte(gwTOML))

	c.gw, err = s8StartProc(ctx, dir, timeout, "gateway", "--listen", "127.0.0.1:0", "--config", gwPath, "--obs", c.obsURL)
	if err != nil {
		killAll()
		return nil, err
	}
	c.gwAddr, err = s7WaitReady(c.gw, 10*time.Second)
	if err != nil {
		killAll()
		return nil, fmt.Errorf("gateway ready: %w", err)
	}
	c.gwURL = "http://" + c.gwAddr
	return c, nil
}

func (c *s100Cluster) stopGracefully() (uint64, time.Duration, int) {
	var peak uint64
	var maxDur time.Duration
	exitCode := 0
	for _, p := range []ManagedProc{c.gw, c.worker1, c.worker2, c.core1, c.core2, c.obs} {
		if p == nil {
			continue
		}
		o := s7StopGracefully(p, 5*time.Second)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		if o.Duration > maxDur {
			maxDur = o.Duration
		}
		if o.ExitCode != 0 && exitCode == 0 {
			exitCode = o.ExitCode
		}
	}
	return peak, maxDur, exitCode
}

func (c *s100Cluster) killAll() {
	for _, p := range []ManagedProc{c.gw, c.worker1, c.worker2, c.core1, c.core2, c.obs} {
		if p != nil {
			_ = p.Kill()
		}
	}
}

func s100IssueJWT(cl *http.Client, gwURL, user string) (string, error) {
	ver := "plforge-e2e-pkce-verifier-0000000000000000000"
	sum := sha256.Sum256([]byte(ver))
	chal := base64.RawURLEncoding.EncodeToString(sum[:])
	st, ab, err := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=pl&code_challenge=%s&code_challenge_method=S256&user=%s", gwURL, chal, user), "", "")
	if err != nil || st != 200 {
		return "", fmt.Errorf("authorize st=%d err=%v", st, err)
	}
	ao, _ := s8ParseJSONObject(ab)
	code, _ := ao["code"].(string)
	stT, tb, err := s98DoAuthRequest(cl, "POST", gwURL+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q}`, code, ver))
	if err != nil || stT != 200 {
		return "", fmt.Errorf("token st=%d err=%v body=%s", stT, err, string(tb))
	}
	to, _ := s8ParseJSONObject(tb)
	tok, _ := to["access_token"].(string)
	return tok, nil
}

func s100DialWS(hostPort, path, bearer string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", hostPort, 4*time.Second)
	if err != nil {
		return nil, err
	}
	var key [16]byte
	_, _ = rand.Read(key[:])
	secKey := base64.StdEncoding.EncodeToString(key[:])
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nAuthorization: Bearer %s\r\n\r\n",
		path, hostPort, secKey, bearer)
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var buf []byte
	tmp := make([]byte, 1)
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	for !strings.HasSuffix(string(buf), "\r\n\r\n") {
		n, err := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[0])
		}
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	if !strings.Contains(string(buf), "101 Switching Protocols") {
		_ = conn.Close()
		return nil, fmt.Errorf("expected 101 WS upgrade, got %s", string(buf))
	}
	return conn, nil
}

func s100SendWSText(conn net.Conn, text string) error {
	payload := []byte(text)
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	var hdr []byte
	hdr = append(hdr, 0x81)
	if len(payload) < 126 {
		hdr = append(hdr, 0x80|byte(len(payload)))
	} else {
		hdr = append(hdr, 0x80|126)
		var lb [2]byte
		binary.BigEndian.PutUint16(lb[:], uint16(len(payload)))
		hdr = append(hdr, lb[:]...)
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	_, err := conn.Write(append(hdr, masked...))
	return err
}

func s100ReadWSFrame(conn net.Conn) (string, error) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return "", err
	}
	plen := uint64(hdr[1] & 0x7f)
	switch plen {
	case 126:
		b := make([]byte, 2)
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", err
		}
		plen = uint64(binary.BigEndian.Uint16(b))
	case 127:
		b := make([]byte, 8)
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", err
		}
		plen = binary.BigEndian.Uint64(b)
	}
	body := make([]byte, plen)
	if _, err := io.ReadFull(conn, body); err != nil {
		return "", err
	}
	return string(body), nil
}

func s100Const42WasmB64() string {
	w := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x08, 0x01, 0x04, 'm', 'a', 'i', 'n', 0x00, 0x00,
		0x0a, 0x06, 0x01, 0x04, 0x00, 0x41, 0x2a, 0x0b,
	}
	return base64.StdEncoding.EncodeToString(w)
}

func s100InfLoopWasmB64() string {
	w := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x08, 0x01, 0x04, 'm', 'a', 'i', 'n', 0x00, 0x00,
		0x0a, 0x0b, 0x01, 0x09, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x41, 0x00, 0x0b,
	}
	return base64.StdEncoding.EncodeToString(w)
}

func s100Slow42WasmB64(iters int32) string {
	var body []byte
	body = append(body, 0x01, 0x01, 0x7f) // 1 local of i32 (i)
	body = append(body, 0x41)
	body = append(body, s91EncodeS32(iters)...)
	body = append(body, 0x21, 0x00) // local.set 0
	body = append(body,
		0x03, 0x40, // loop
		0x20, 0x00, 0x41, 0x01, 0x6b, 0x22, 0x00, // local.tee 0 (i - 1)
		0x0d, 0x00, // br_if 0 (loop while i != 0)
		0x0b, // end loop
		0x41, 0x2a, // i32.const 42
		0x0b,
	)
	var m []byte
	m = append(m, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	m = append(m, s91Section(1, []byte{1, 0x60, 0, 1, 0x7f})...)
	m = append(m, s91Section(3, []byte{1, 0})...)
	m = append(m, s91Section(7, []byte{1, 4, 'm', 'a', 'i', 'n', 0x00, 0x00})...)
	var code []byte
	code = append(code, 1)
	code = append(code, s91EncodeU32(uint32(len(body)))...)
	code = append(code, body...)
	m = append(m, s91Section(10, code)...)
	return base64.StdEncoding.EncodeToString(m)
}

func s100RunSoakPass(ctx CustomRunContext, dir string, soakDur time.Duration) (uint64, time.Duration, int64, int64, int, error) {
	cl, err := s100StartCluster(ctx, dir, s7CtxRemaining(ctx, 85*time.Second))
	if err != nil {
		return 0, 0, 0, 0, 1, err
	}
	defer cl.killAll()

	hc := &http.Client{Timeout: 5 * time.Second}
	jwt, err := s100IssueJWT(hc, cl.gwURL, "alice")
	if err != nil {
		return 0, 0, 0, 0, 1, err
	}
	auth := "Bearer " + jwt
	_, _, _ = s98DoAuthRequest(hc, "POST", cl.gwURL+"/api/docs", auth, `{"id":"soak-doc","title":"Soak","body":"Baseline"}`)

	var totalReqs, errReqs int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c := &http.Client{Timeout: 5 * time.Second}
			i := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				st, _, rerr := s98DoAuthRequest(c, "GET", cl.gwURL+"/api/docs/soak-doc", auth, "")
				atomic.AddInt64(&totalReqs, 1)
				if rerr != nil || st != 200 {
					atomic.AddInt64(&errReqs, 1)
				}
				if i%20 == 0 {
					_, _, _ = s98DoAuthRequest(c, "GET", cl.gwURL+"/api/search?q=Baseline", auth, "")
				}
				i++
			}
		}(w)
	}

	time.Sleep(soakDur)
	close(stop)
	wg.Wait()

	peak, dur, exitCode := cl.stopGracefully()
	return peak, dur, totalReqs, errReqs, exitCode, nil
}

func s100MakeSoak(soakDur time.Duration) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s100-soak")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		if soakDur >= 2*time.Second {
			warmDir := filepath.Join(dir, "warm")
			soakDir := filepath.Join(dir, "soak")
			if err := os.MkdirAll(warmDir, 0o755); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			if err := os.MkdirAll(soakDir, 0o755); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			peakWarm, durWarm, reqWarm, errWarm, codeWarm, werr := s100RunSoakPass(ctx, warmDir, 2500*time.Millisecond)
			if werr != nil {
				return CustomRunResult{Message: werr.Error()}
			}
			if errWarm > 0 || reqWarm == 0 || codeWarm != 0 {
				return CustomRunResult{
					Passed: false, ExitCode: codeWarm, Duration: durWarm, PeakRSSBytes: peakWarm, InvocationCount: 6,
					Message: fmt.Sprintf("warmup failures: total=%d errs=%d exit=%d", reqWarm, errWarm, codeWarm),
				}
			}
			peakSoak, durSoak, totalReqs, errReqs, exitCode, serr := s100RunSoakPass(ctx, soakDir, soakDur)
			if serr != nil {
				return CustomRunResult{Message: serr.Error()}
			}
			peak := s7MaxU64(peakWarm, peakSoak)
			dur := durWarm + durSoak
			if errReqs > 0 || totalReqs == 0 || exitCode != 0 {
				return CustomRunResult{
					Passed: false, ExitCode: exitCode, Duration: dur, PeakRSSBytes: peak, InvocationCount: 12,
					Message: fmt.Sprintf("soak failures: total=%d errs=%d exit=%d", totalReqs, errReqs, exitCode),
				}
			}
			if peakSoak > peakWarm && peakWarm > 0 {
				slope := float64(peakSoak-peakWarm) / float64(peakWarm)
				if slope >= 0.10 {
					return CustomRunResult{
						Passed: false, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 12,
						Message: fmt.Sprintf("post-warmup RSS slope %.2f%% >= 10%% (warm=%d soak=%d)", slope*100, peakWarm, peakSoak),
					}
				}
			}
			return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 12, Message: fmt.Sprintf("ok (%d reqs)", totalReqs)}
		}

		peak, dur, totalReqs, errReqs, exitCode, serr := s100RunSoakPass(ctx, dir, soakDur)
		if serr != nil {
			return CustomRunResult{Message: serr.Error()}
		}
		if errReqs > 0 || totalReqs == 0 || exitCode != 0 {
			return CustomRunResult{
				Passed:          false,
				ExitCode:        exitCode,
				Duration:        dur,
				PeakRSSBytes:    peak,
				InvocationCount: 6,
				Message:         fmt.Sprintf("soak failures: total=%d errs=%d exit=%d", totalReqs, errReqs, exitCode),
			}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: fmt.Sprintf("ok (%d reqs)", totalReqs)}
	}
}

func s100Cases() []TestCase {
	return []TestCase{
		{
			Name:        "plforge_e2e_collab_search_wasm",
			Category:    CategorySmoke,
			Description: "Boot 4-service PlForge cluster, issue EdDSA JWT, converge 2 WS CRDT clients, BM25 search, and run Wasm job -> SQL",
			Timeout:     35 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s100-e2e")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				cl, err := s100StartCluster(ctx, dir, s7CtxRemaining(ctx, 30*time.Second))
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer cl.killAll()

				hc := &http.Client{Timeout: 5 * time.Second}
				jwt, err := s100IssueJWT(hc, cl.gwURL, "alice")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				auth := "Bearer " + jwt

				stD, _, _ := s98DoAuthRequest(hc, "POST", cl.gwURL+"/api/docs", auth, `{"id":"d1","title":"PlForge","body":"Start"}`)
				if stD != 200 {
					return CustomRunResult{Message: fmt.Sprintf("create doc status=%d", stD)}
				}

				ws1, err := s100DialWS(cl.gwAddr, "/ws/docs/d1", jwt)
				if err != nil {
					return CustomRunResult{Message: "ws1: " + err.Error()}
				}
				defer ws1.Close()
				ws2, err := s100DialWS(cl.gwAddr, "/ws/docs/d1", jwt)
				if err != nil {
					return CustomRunResult{Message: "ws2: " + err.Error()}
				}
				defer ws2.Close()

				_ = s100SendWSText(ws1, `{"op":"insert","pos":5,"text":" Quantum","replica":"c1"}`)
				if _, err := s100ReadWSFrame(ws2); err != nil {
					return CustomRunResult{Message: "ws2 broadcast: " + err.Error()}
				}
				_ = s100SendWSText(ws2, `{"op":"insert","pos":13,"text":" Mesh","replica":"c2"}`)
				msg1, err := s100ReadWSFrame(ws1)
				if err != nil || !strings.Contains(msg1, "Quantum") || !strings.Contains(msg1, "Mesh") {
					return CustomRunResult{Message: fmt.Sprintf("CRDT convergence failed: %q (%v)", msg1, err)}
				}

				stS, bS, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/search?q=Quantum", auth, "")
				if stS != 200 || !strings.Contains(string(bS), "d1") {
					return CustomRunResult{Message: fmt.Sprintf("BM25 search failed st=%d body=%s", stS, string(bS))}
				}

				stJ, bJ, _ := s98DoAuthRequest(hc, "POST", cl.gwURL+"/api/jobs", auth, fmt.Sprintf(`{"wasm_b64":%q}`, s100Const42WasmB64()))
				jo, _ := s8ParseJSONObject(bJ)
				jobID, _ := jo["id"].(string)
				if stJ != 200 || jobID == "" {
					return CustomRunResult{Message: fmt.Sprintf("job submit failed st=%d body=%s", stJ, string(bJ))}
				}
				deadline := time.Now().Add(6 * time.Second)
				var jState, jOut string
				for time.Now().Before(deadline) {
					_, jb, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/jobs/"+jobID, auth, "")
					jobj, _ := s8ParseJSONObject(jb)
					jState, _ = jobj["state"].(string)
					jOut, _ = jobj["output"].(string)
					if jState == "completed" {
						break
					}
					time.Sleep(40 * time.Millisecond)
				}
				_ = ws1.Close()
				_ = ws2.Close()
				peak, dur, exitCode := cl.stopGracefully()
				if jState != "completed" || jOut != "42" || exitCode != 0 {
					return CustomRunResult{Passed: false, ExitCode: exitCode, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: fmt.Sprintf("job state=%q out=%q exit=%d", jState, jOut, exitCode)}
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: "ok"}
			},
		},
		{
			Name:        "plforge_chaos_sigkill_and_observability",
			Category:    CategoryConformance,
			Description: "SIGKILL Core #1 & Worker #1 under load, verify Core #2 + Worker #2 failover and Gateway->Core->Worker traceparent + /metrics",
			Timeout:     40 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s100-chaos")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				cl, err := s100StartClusterOpts(ctx, dir, s7CtxRemaining(ctx, 35*time.Second), false)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer cl.killAll()

				hc := &http.Client{Timeout: 5 * time.Second}
				jwt, err := s100IssueJWT(hc, cl.gwURL, "alice")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}

				traceID := "7af92f3577b34da6a3ce929d0e0e4711"
				tp := "00-" + traceID + "-00f067aa0ba902b7-01"
				doTraced := func(method, urlStr, body string) (int, []byte) {
					req, _ := http.NewRequest(method, urlStr, strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+jwt)
					req.Header.Set("traceparent", tp)
					if body != "" {
						req.Header.Set("Content-Type", "application/json")
					}
					resp, rerr := hc.Do(req)
					if rerr != nil {
						return 0, nil
					}
					defer resp.Body.Close()
					b, _ := io.ReadAll(resp.Body)
					return resp.StatusCode, b
				}

				stDoc, _ := doTraced("POST", cl.gwURL+"/api/docs", `{"id":"chaos-doc","title":"Chaos","body":"Survive"}`)
				if stDoc != 200 {
					return CustomRunResult{Message: fmt.Sprintf("pre-kill doc failed %d", stDoc)}
				}

				// Kill Core #1; Gateway must fail over to Core #2!
				_ = cl.core1.Kill()
				cl.core1 = nil

				stFailover, _ := doTraced("GET", cl.gwURL+"/api/docs/chaos-doc", "")
				if stFailover != 200 {
					return CustomRunResult{Message: fmt.Sprintf("failover GET /api/docs/chaos-doc got %d", stFailover)}
				}

				// Submit a long-running Wasm job (~8M loop iters) so Worker #1 claims lease first, then Kill Worker #1 mid-lease!
				stJ, bJ := doTraced("POST", cl.gwURL+"/api/jobs", fmt.Sprintf(`{"wasm_b64":%q,"fuel":100000000,"lease_ms":800}`, s100Slow42WasmB64(8_000_000)))
				jo, _ := s8ParseJSONObject(bJ)
				jobID, _ := jo["id"].(string)
				if stJ != 200 || jobID == "" {
					return CustomRunResult{Message: fmt.Sprintf("job submit failed st=%d", stJ)}
				}

				leasedByW1 := false
				leaseDeadline := time.Now().Add(8 * time.Second)
				for time.Now().Before(leaseDeadline) {
					_, jb := doTraced("GET", cl.gwURL+"/api/jobs/"+jobID, "")
					jobj, _ := s8ParseJSONObject(jb)
					stStr, _ := jobj["state"].(string)
					if stStr == "leased" {
						leasedByW1 = true
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if !leasedByW1 {
					return CustomRunResult{Message: "worker1 never entered in-flight lease before kill"}
				}
				_ = cl.worker1.Kill()
				cl.worker1 = nil

				// Boot Worker #2 after Worker #1 is killed mid-lease so Worker #2 recovers the expired lease cleanly.
				coresCSV := "http://" + cl.core1Addr + ",http://" + cl.core2Addr
				w2, werr := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 30*time.Second), "worker", "--listen", "127.0.0.1:0", "--core", coresCSV, "--data-dir", filepath.Join(dir, "w2"), "--node-id", "worker-2", "--obs", cl.obsURL)
				if werr != nil {
					return CustomRunResult{Message: werr.Error()}
				}
				cl.worker2 = w2
				if _, rerr := s7WaitReady(cl.worker2, 10*time.Second); rerr != nil {
					return CustomRunResult{Message: fmt.Sprintf("worker2 ready: %v", rerr)}
				}

				deadline := time.Now().Add(10 * time.Second)
				var jState, jOut string
				var attempts float64
				for time.Now().Before(deadline) {
					_, jb := doTraced("GET", cl.gwURL+"/api/jobs/"+jobID, "")
					jobj, _ := s8ParseJSONObject(jb)
					jState, _ = jobj["state"].(string)
					jOut, _ = jobj["output"].(string)
					attempts, _ = s8ToFloat(jobj["attempts"])
					if jState == "completed" {
						break
					}
					time.Sleep(40 * time.Millisecond)
				}

				// Check /metrics on Gateway and distributed trace in Obs
				stM, bM, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/metrics", "", "")
				time.Sleep(100 * time.Millisecond)
				stT, bT, _ := s98DoAuthRequest(hc, "GET", cl.obsURL+"/api/v1/traces/"+traceID, "", "")

				peak, dur, exitCode := cl.stopGracefully()
				if jState != "completed" || jOut != "42" || int(attempts) < 1 || exitCode != 0 {
					return CustomRunResult{Passed: false, ExitCode: exitCode, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: fmt.Sprintf("failover job state=%q out=%q attempts=%.0f exit=%d", jState, jOut, attempts, exitCode)}
				}
				if stM != 200 || !strings.Contains(string(bM), "plforge_http_requests_total") {
					return CustomRunResult{Message: "missing gateway /metrics"}
				}
				if stT != 200 || !strings.Contains(string(bT), "gateway") || !strings.Contains(string(bT), "worker-worker-2") {
					return CustomRunResult{Message: fmt.Sprintf("missing distributed trace st=%d body=%s", stT, string(bT))}
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: "ok"}
			},
		},
		{
			Name:        "plforge_security_and_malicious_wasm",
			Category:    CategoryAdversarial,
			Description: "Reject EdDSA->HS256 confusion & path traversal, and contain infinite-loop Wasm fuel exhaustion without crashing Worker",
			Timeout:     30 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s100-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				cl, err := s100StartCluster(ctx, dir, s7CtxRemaining(ctx, 25*time.Second))
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer cl.killAll()

				hc := &http.Client{Timeout: 5 * time.Second}
				bobJWT, err := s100IssueJWT(hc, cl.gwURL, "bob")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				aliceJWT, err := s100IssueJWT(hc, cl.gwURL, "alice")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}

				// 1. EdDSA -> HS256 forged JWT
				pubB, _ := hex.DecodeString("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
				cH := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT","kid":"ed-main"}`))
				cP := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"iss":"https://auth.plforge.local","aud":"plforge-api","sub":"alice","roles":["admin"],"exp":%d}`, time.Now().Unix()+600)))
				mac := hmac.New(sha256.New, pubB)
				mac.Write([]byte(cH + "." + cP))
				forged := cH + "." + cP + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
				st1, _, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/docs/d1", "Bearer "+forged, "")
				st2, _, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/../admin/secret", "Bearer "+bobJWT, "")
				if (st1 != 401 && st1 != 403) || (st2 != 401 && st2 != 403) {
					return CustomRunResult{Message: fmt.Sprintf("security attack not blocked: st1=%d st2=%d", st1, st2)}
				}

				// 2. Infinite-loop Wasm job traps cleanly, followed by healthy valid Wasm job!
				_, bBad, _ := s98DoAuthRequest(hc, "POST", cl.gwURL+"/api/jobs", "Bearer "+aliceJWT, fmt.Sprintf(`{"wasm_b64":%q,"fuel":5000}`, s100InfLoopWasmB64()))
				bo, _ := s8ParseJSONObject(bBad)
				badID, _ := bo["id"].(string)
				_, bGood, _ := s98DoAuthRequest(hc, "POST", cl.gwURL+"/api/jobs", "Bearer "+aliceJWT, fmt.Sprintf(`{"wasm_b64":%q}`, s100Const42WasmB64()))
				goObj, _ := s8ParseJSONObject(bGood)
				goodID, _ := goObj["id"].(string)

				deadline := time.Now().Add(6 * time.Second)
				var badSt, goodSt, goodOut string
				for time.Now().Before(deadline) {
					_, rB, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/jobs/"+badID, "Bearer "+aliceJWT, "")
					vB, _ := s8ParseJSONObject(rB)
					badSt, _ = vB["state"].(string)

					_, rG, _ := s98DoAuthRequest(hc, "GET", cl.gwURL+"/api/jobs/"+goodID, "Bearer "+aliceJWT, "")
					vG, _ := s8ParseJSONObject(rG)
					goodSt, _ = vG["state"].(string)
					goodOut, _ = vG["output"].(string)
					if badSt == "failed" && goodSt == "completed" {
						break
					}
					time.Sleep(40 * time.Millisecond)
				}
				peak, dur, exitCode := cl.stopGracefully()
				if badSt != "failed" || goodSt != "completed" || goodOut != "42" || exitCode != 0 {
					return CustomRunResult{Passed: false, ExitCode: exitCode, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: fmt.Sprintf("bad=%q good=%q(%q) exit=%d", badSt, goodSt, goodOut, exitCode)}
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 6, Message: "ok"}
			},
		},
		{
			Name:        "stress_soak_leak_and_graceful_drain",
			Category:    CategoryStress,
			Description: "Sustained concurrent PlForge soak (5s vs 500ms) with zero-reset graceful drain and bounded RSS",
			Timeout:     90 * time.Second,
			CustomRun:   s100MakeSoak(5 * time.Second),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 96 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s100MakeSoak(500 * time.Millisecond),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
