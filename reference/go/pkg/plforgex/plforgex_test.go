package plforgex

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/authgwx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/obsx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

// Minimal valid Wasm 1.0 module helpers:
// 1. (func (export "main") (result i32) (i32.const 42))
func buildConst42Wasm() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f, // type 0: () -> i32
		0x03, 0x02, 0x01, 0x00, // func 0: type 0
		0x07, 0x08, 0x01, 0x04, 'm', 'a', 'i', 'n', 0x00, 0x00, // export "main"
		0x0a, 0x06, 0x01, 0x04, 0x00, 0x41, 0x2a, 0x0b, // i32.const 42; end
	}
}

// 2. Infinite loop Wasm 1.0 module: (func (export "main") (result i32) (loop (br 0)) (i32.const 0))
func buildInfiniteLoopWasm() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x08, 0x01, 0x04, 'm', 'a', 'i', 'n', 0x00, 0x00,
		0x0a, 0x0b, 0x01, 0x09, 0x00,
		0x03, 0x40, // loop void
		0x0c, 0x00, // br 0
		0x0b,       // end loop
		0x41, 0x00, // i32.const 0
		0x0b,
	}
}

func dialWSClient(t *testing.T, hostPort, path, bearer string) (net.Conn, *http1x.ConnBuffer) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", hostPort, 3*time.Second)
	if err != nil {
		t.Fatalf("ws dial %s: %v", hostPort, err)
	}
	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	secKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nAuthorization: Bearer %s\r\n\r\n",
		path, hostPort, secKey, bearer)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("ws write handshake: %v", err)
	}
	cb := http1x.NewConnBuffer(conn)
	// Read until \r\n\r\n
	var hdrBuf []byte
	tmp := make([]byte, 1)
	for !strings.HasSuffix(string(hdrBuf), "\r\n\r\n") {
		n, rerr := cb.Read(tmp)
		if n > 0 {
			hdrBuf = append(hdrBuf, tmp[0])
		}
		if rerr != nil {
			t.Fatalf("ws handshake read: %v (%s)", rerr, string(hdrBuf))
		}
	}
	if !strings.Contains(string(hdrBuf), "101 Switching Protocols") {
		t.Fatalf("expected 101 WS upgrade, got: %s", string(hdrBuf))
	}
	return conn, cb
}

func sendMaskedWSText(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	n := len(payload)
	var hdr []byte
	hdr = append(hdr, 0x81)
	if n < 126 {
		hdr = append(hdr, 0x80|byte(n))
	} else {
		hdr = append(hdr, 0x80|126)
		var lenB [2]byte
		binary.BigEndian.PutUint16(lenB[:], uint16(n))
		hdr = append(hdr, lenB[:]...)
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := conn.Write(append(hdr, masked...)); err != nil {
		t.Fatalf("ws send frame: %v", err)
	}
}

func TestPlForgeFourServiceIntegrationAndFailover(t *testing.T) {
	// 1. Start Obs
	obs := obsx.NewCollectorServer(obsx.ServerConfig{MaxSeries: 1024, Stderr: io.Discard})
	obsLn, _ := net.Listen("tcp", "127.0.0.1:0")
	defer obsLn.Close()
	go func() { _ = obs.Serve(obsLn) }()
	defer obs.Close(time.Second)
	obsURL := "http://" + obsLn.Addr().String()

	// 2. Start Core #1 and Core #2
	core1, err := NewCoreNode("core-1", t.TempDir(), obsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	core1Ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer core1Ln.Close()
	go func() { _ = core1.Serve(core1Ln) }()
	defer core1.Drain()

	core2, err := NewCoreNode("core-2", t.TempDir(), obsURL, "")
	if err != nil {
		t.Fatal(err)
	}
	core2Ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer core2Ln.Close()
	go func() { _ = core2.Serve(core2Ln) }()
	defer core2.Drain()

	c1URL := "http://" + core1Ln.Addr().String()
	c2URL := "http://" + core2Ln.Addr().String()

	// 3. Start Worker #1 polling Core #1 and Core #2
	worker1 := NewWorkerNode("worker-1", []string{c1URL, c2URL}, t.TempDir(), obsURL, io.Discard)
	wLn, _ := net.Listen("tcp", "127.0.0.1:0")
	defer wLn.Close()
	go func() { _ = worker1.httpSrv.Serve(wLn) }()
	worker1.StartLoop()
	defer worker1.Drain()

	// 4. Start Gateway backed by Core #1 and Core #2
	gwTOML := fmt.Sprintf(`
issuer = "https://auth.plforge.local"
audience = "plforge-api"
backends = [%q, %q]

[[keys]]
kid = "ed-main"
alg = "EdDSA"
seed_hex = "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
active = true

[[users]]
username = "alice"
roles = ["admin", "user"]

[[routes]]
prefix = "/api"
roles = ["user"]

[[routes]]
prefix = "/ws"
roles = ["user"]
`, c1URL, c2URL)
	gw, err := NewGatewayNode([]byte(gwTOML), obsURL, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	gwLn, _ := net.Listen("tcp", "127.0.0.1:0")
	defer gwLn.Close()
	go func() { _ = gw.httpSrv.Serve(gwLn) }()
	defer gw.Drain()
	gwURL := "http://" + gwLn.Addr().String()

	cli := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second})

	// Issue EdDSA JWT via OAuth2 PKCE
	verifier := "plforge-integration-pkce-verifier-0000000000000"
	sum := cryptox.SHA256Sum([]byte(verifier))
	chal := binx.Base64Encode(sum[:], true, true)
	ar, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=alice", gwURL, chal)})
	ab, _ := io.ReadAll(ar.Body)
	ar.Body.Close()
	av, _ := jsonx.Parse(ab, 16)
	codeV, _ := av.ObjGet("code")

	trObj := jsonx.ObjectVal()
	trObj.ObjSet("code", jsonx.StringVal(codeV.Str))
	trObj.ObjSet("code_verifier", jsonx.StringVal(verifier))
	tr, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: gwURL + "/oauth/token", Body: mustJSONCompact(trObj)})
	tb, _ := io.ReadAll(tr.Body)
	tr.Body.Close()
	tv, _ := jsonx.Parse(tb, 16)
	tokV, _ := tv.ObjGet("access_token")
	jwtTok := tokV.Str

	authHdr := []http1x.Header{
		{Name: "Authorization", Value: "Bearer " + jwtTok},
		{Name: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
	}

	// Create document via Gateway -> Core
	docReq := jsonx.ObjectVal()
	docReq.ObjSet("id", jsonx.StringVal("spec-doc"))
	docReq.ObjSet("title", jsonx.StringVal("PlForge Architecture"))
	docReq.ObjSet("body", jsonx.StringVal("Initial"))
	dr, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: gwURL + "/api/docs", Headers: authHdr, Body: mustJSONCompact(docReq)})
	dr.Body.Close()
	if dr.StatusCode != 200 {
		t.Fatalf("create doc got %d", dr.StatusCode)
	}

	// 2 WebSocket clients connect via Gateway to Core's /ws/docs/spec-doc and converge via CRDT!
	ws1, cb1 := dialWSClient(t, gwLn.Addr().String(), "/ws/docs/spec-doc", jwtTok)
	defer ws1.Close()
	ws2, cb2 := dialWSClient(t, gwLn.Addr().String(), "/ws/docs/spec-doc", jwtTok)
	defer ws2.Close()

	sendMaskedWSText(t, ws1, []byte(`{"op":"insert","pos":7,"text":" Quantum","replica":"c1"}`))
	// Read broadcast on ws2
	_, b1, err := readWSFrame(ws2, cb2)
	if err != nil {
		t.Fatalf("ws2 read broadcast: %v", err)
	}
	sendMaskedWSText(t, ws2, []byte(`{"op":"insert","pos":15,"text":" Ledger","replica":"c2"}`))
	_, b2, err := readWSFrame(ws1, cb1)
	if err != nil {
		t.Fatalf("ws1 read broadcast: %v", err)
	}
	_, _ = b1, b2
	if !strings.Contains(string(b2), "Quantum") || !strings.Contains(string(b2), "Ledger") {
		t.Fatalf("CRDT convergence missing expected terms: %s", string(b2))
	}

	// BM25 Search hits "Quantum"
	sr, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: gwURL + "/api/search?q=Quantum", Headers: authHdr})
	sb, _ := io.ReadAll(sr.Body)
	sr.Body.Close()
	if sr.StatusCode != 200 || !strings.Contains(string(sb), "spec-doc") {
		t.Fatalf("BM25 search failed status=%d body=%s", sr.StatusCode, string(sb))
	}

	// Submit valid .wasm job + malicious infinite-loop .wasm job
	goodB64 := base64.StdEncoding.EncodeToString(buildConst42Wasm())
	jReq := jsonx.ObjectVal()
	jReq.ObjSet("wasm_b64", jsonx.StringVal(goodB64))
	jr, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: gwURL + "/api/jobs", Headers: authHdr, Body: mustJSONCompact(jReq)})
	jb, _ := io.ReadAll(jr.Body)
	jr.Body.Close()
	jv, _ := jsonx.Parse(jb, 16)
	jobIDVal, _ := jv.ObjGet("id")
	goodJobID := jobIDVal.Str

	badB64 := base64.StdEncoding.EncodeToString(buildInfiniteLoopWasm())
	bReq := jsonx.ObjectVal()
	bReq.ObjSet("wasm_b64", jsonx.StringVal(badB64))
	bReq.ObjSet("fuel", jsonx.IntVal(5000))
	bjr, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: gwURL + "/api/jobs", Headers: authHdr, Body: mustJSONCompact(bReq)})
	bjb, _ := io.ReadAll(bjr.Body)
	bjr.Body.Close()
	bjv, _ := jsonx.Parse(bjb, 16)
	badIDVal, _ := bjv.ObjGet("id")
	badJobID := badIDVal.Str

	// Poll until both jobs finish
	deadline := time.Now().Add(5 * time.Second)
	var goodState, goodOut, badState, badErr string
	for time.Now().Before(deadline) {
		r1, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: gwURL + "/api/jobs/" + goodJobID, Headers: authHdr})
		b1j, _ := io.ReadAll(r1.Body)
		r1.Body.Close()
		v1, _ := jsonx.Parse(b1j, 16)
		if sv, ok := v1.ObjGet("state"); ok {
			goodState = sv.Str
		}
		if ov, ok := v1.ObjGet("output"); ok {
			goodOut = ov.Str
		}

		r2, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: gwURL + "/api/jobs/" + badJobID, Headers: authHdr})
		b2j, _ := io.ReadAll(r2.Body)
		r2.Body.Close()
		v2, _ := jsonx.Parse(b2j, 16)
		if sv, ok := v2.ObjGet("state"); ok {
			badState = sv.Str
		}
		if ev, ok := v2.ObjGet("error"); ok {
			badErr = ev.Str
		}
		if goodState == "completed" && badState == "failed" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if goodState != "completed" || goodOut != "42" {
		t.Fatalf("good wasm job state=%q output=%q", goodState, goodOut)
	}
	if badState != "failed" || !strings.Contains(badErr, "fuel") {
		t.Fatalf("infinite-loop wasm job state=%q err=%q", badState, badErr)
	}

	// Simulate Core #1 crash -> Gateway fails over cleanly to Core #2!
	_ = core1Ln.Close()
	failoverReq := jsonx.ObjectVal()
	failoverReq.ObjSet("id", jsonx.StringVal("failover-doc"))
	failoverReq.ObjSet("title", jsonx.StringVal("Failover"))
	failoverReq.ObjSet("body", jsonx.StringVal("Survived"))
	fr, err := cli.Do(&httpclientx.Request{Method: "POST", URL: gwURL + "/api/docs", Headers: authHdr, Body: mustJSONCompact(failoverReq)})
	if err != nil {
		t.Fatalf("failover request err: %v", err)
	}
	fr.Body.Close()
	if fr.StatusCode != 200 {
		t.Fatalf("expected 200 failover to Core #2, got %d", fr.StatusCode)
	}

	// Verify Obs collected distributed trace tree
	time.Sleep(100 * time.Millisecond)
	trResp, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: obsURL + "/api/v1/traces/4bf92f3577b34da6a3ce929d0e0e4736"})
	trBody, _ := io.ReadAll(trResp.Body)
	trResp.Body.Close()
	if trResp.StatusCode != 200 || !strings.Contains(string(trBody), "gateway") || !strings.Contains(string(trBody), "worker-worker-1") {
		t.Fatalf("expected full Gateway->Core->Worker trace in Obs, got status=%d body=%s", trResp.StatusCode, string(trBody))
	}

	var _ = authgwx.VerifyJWT
	var _ = wsx.OpText
}
