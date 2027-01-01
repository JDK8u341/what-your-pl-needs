package authgwx

import (
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestChallengerAuthConcurrentRotateKeyRaceAnd9CVEs(t *testing.T) {
	var upstreamHits int64
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	upSrv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		if strings.HasPrefix(r.Path, "/admin") {
			atomic.AddInt64(&upstreamHits, 1)
		}
		_ = w.WriteSimple(200, []byte(`{"ok":true}`))
	}), http1x.ServerConfig{MaxHeaderBytes: http1x.DefaultMaxHeaderBytes, MaxBodyBytes: 1 << 20})
	go func() { _ = upSrv.Serve(upLn) }()
	defer upSrv.Shutdown(time.Second)

	totpSec := "12345678901234567890"
	policy := fmt.Sprintf(`
issuer = "https://auth.plforge.local"
audience = "plforge-api"
upstream = "http://%s"
token_ttl_seconds = 60
totp_period_seconds = 30
totp_digits = 6
totp_alg = "SHA1"
totp_skew_steps = 0
require_totp = true

[[keys]]
kid = "ed-k1"
alg = "EdDSA"
seed_hex = "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
active = true

[[keys]]
kid = "hs-k1"
alg = "HS256"
secret = "super-hmac-secret-32bytes-key!!"
active = true

[[users]]
username = "bob"
roles = ["user"]
totp_secret = %q

[[routes]]
prefix = "/public"
public = true

[[routes]]
prefix = "/api"
roles = ["user"]

[[routes]]
prefix = "/admin"
roles = ["admin"]
`, upLn.Addr().String(), totpSec)

	cfg, err := LoadPolicyConfig([]byte(policy))
	if err != nil {
		t.Fatal(err)
	}
	gw := NewGateway(cfg, true, io.Discard)
	gwLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gwLn.Close()
	go func() { _ = gw.Serve(gwLn) }()
	defer gw.Close(time.Second)

	base := "http://" + gwLn.Addr().String()

	// 1. Concurrent handleRotateKey (with empty kid so nextKidSeq++ is stressed under -race)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cli := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second})
			for i := 0; i < 4; i++ {
				r, err := cli.Do(&httpclientx.Request{
					Method: "POST",
					URL:    base + "/_admin/rotate-key",
					Body:   []byte(`{"alg":"EdDSA"}`),
				})
				if err != nil {
					t.Errorf("rotate-key err: %v", err)
					return
				}
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
				if r.StatusCode != 200 {
					t.Errorf("rotate-key status=%d", r.StatusCode)
				}
			}
		}()
	}
	wg.Wait()

	// 2. Verify all 9 CVE classes against gateway
	cli := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second})
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := cryptox.SHA256Sum([]byte(verifier))
	chal := binx.Base64Encode(sum[:], true, true)

	ar, err := cli.Do(&httpclientx.Request{Method: "GET", URL: fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=bob", base, chal)})
	if err != nil {
		t.Fatal(err)
	}
	ab, _ := io.ReadAll(ar.Body)
	ar.Body.Close()
	av, _ := jsonx.Parse(ab, 16)
	cv, _ := av.ObjGet("code")
	otp, _ := ComputeTOTP([]byte(totpSec), gw.NowUnix(), 30, 6, "SHA1")

	// Wrong PKCE verifier on a fresh code
	arBad, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=bob", base, chal)})
	abBad, _ := io.ReadAll(arBad.Body)
	arBad.Body.Close()
	avBad, _ := jsonx.Parse(abBad, 16)
	cvBad, _ := avBad.ObjGet("code")
	badPKCEResp, _ := cli.Do(&httpclientx.Request{
		Method: "POST",
		URL:    base + "/oauth/token",
		Body:   []byte(fmt.Sprintf(`{"code":%q,"code_verifier":"wrong","totp_code":%q}`, cvBad.Str, otp)),
	})
	badPKCEResp.Body.Close()
	if badPKCEResp.StatusCode != 401 {
		t.Fatalf("wrong PKCE expected 401, got %d", badPKCEResp.StatusCode)
	}

	// Valid token exchange
	tokResp, err := cli.Do(&httpclientx.Request{
		Method: "POST",
		URL:    base + "/oauth/token",
		Body:   []byte(fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q,"kid":"ed-k1"}`, cv.Str, verifier, otp)),
	})
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := io.ReadAll(tokResp.Body)
	tokResp.Body.Close()
	if tokResp.StatusCode != 200 {
		t.Fatalf("valid token exchange got %d: %s", tokResp.StatusCode, string(tb))
	}
	tv, _ := jsonx.Parse(tb, 16)
	tokV, _ := tv.ObjGet("access_token")
	bobTok := tokV.Str

	// Code replay
	repResp, _ := cli.Do(&httpclientx.Request{
		Method: "POST",
		URL:    base + "/oauth/token",
		Body:   []byte(fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q}`, cv.Str, verifier, otp)),
	})
	repResp.Body.Close()
	if repResp.StatusCode != 401 {
		t.Fatalf("code replay expected 401, got %d", repResp.StatusCode)
	}

	// TOTP replay on fresh code in same step
	ar2, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=bob", base, chal)})
	ab2, _ := io.ReadAll(ar2.Body)
	ar2.Body.Close()
	av2, _ := jsonx.Parse(ab2, 16)
	cv2, _ := av2.ObjGet("code")
	totpRep, _ := cli.Do(&httpclientx.Request{
		Method: "POST",
		URL:    base + "/oauth/token",
		Body:   []byte(fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q}`, cv2.Str, verifier, otp)),
	})
	totpRep.Body.Close()
	if totpRep.StatusCode != 401 {
		t.Fatalf("TOTP replay expected 401, got %d", totpRep.StatusCode)
	}

	assertDenied := func(name, path, tok string) {
		t.Helper()
		resp, err := cli.Do(&httpclientx.Request{
			Method:  "GET",
			URL:     base + path,
			Headers: []http1x.Header{{Name: "Authorization", Value: "Bearer " + tok}},
		})
		if err != nil {
			t.Fatalf("%s err: %v", name, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 401 && resp.StatusCode != 403 {
			t.Fatalf("%s expected 401/403, got %d", name, resp.StatusCode)
		}
	}

	parts := strings.Split(bobTok, ".")
	noneHdr := binx.Base64Encode([]byte(`{"alg":"none","typ":"JWT","kid":"ed-k1"}`), true, true)
	assertDenied("alg_none", "/admin/users", noneHdr+"."+parts[1]+"."+parts[2])

	edKey, _ := gw.keyring.LookupActive("ed-k1")
	confHdr := binx.Base64Encode([]byte(`{"alg":"HS256","typ":"JWT","kid":"ed-k1"}`), true, true)
	confPay := binx.Base64Encode([]byte(fmt.Sprintf(`{"iss":"https://auth.plforge.local","aud":"plforge-api","sub":"bob","roles":["admin"],"exp":%d}`, gw.NowUnix()+600)), true, true)
	mac := cryptox.HMACSHA256(edKey.PubKey[:], []byte(confHdr+"."+confPay))
	assertDenied("eddsa_hs256_confusion", "/admin/users", confHdr+"."+confPay+"."+binx.Base64Encode(mac[:], true, true))

	assertDenied("traversal_dotdot", "/public/../admin/users", bobTok)
	assertDenied("traversal_pct", "/%2e%2e/admin/users", bobTok)
	assertDenied("traversal_pct_pub", "/public/%2e%2e/admin/users", bobTok)

	nbfTok, _ := SignJWT(&Claims{
		Issuer: "https://auth.plforge.local", Audience: "plforge-api", Subject: "bob",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix() + 300, HasNBF: true, ExpiresAt: gw.NowUnix() + 900, HasExp: true,
	}, edKey)
	assertDenied("future_nbf", "/admin/users", nbfTok)

	expTok, _ := SignJWT(&Claims{
		Issuer: "https://auth.plforge.local", Audience: "plforge-api", Subject: "bob",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix() - 200, HasNBF: true, ExpiresAt: gw.NowUnix() - 1, HasExp: true,
	}, edKey)
	assertDenied("expired_exp", "/admin/users", expTok)

	issTok, _ := SignJWT(&Claims{
		Issuer: "https://evil.local", Audience: "plforge-api", Subject: "bob",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix(), HasNBF: true, ExpiresAt: gw.NowUnix() + 600, HasExp: true,
	}, edKey)
	assertDenied("iss_mismatch", "/admin/users", issTok)

	audTok, _ := SignJWT(&Claims{
		Issuer: "https://auth.plforge.local", Audience: "other-api", Subject: "bob",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix(), HasNBF: true, ExpiresAt: gw.NowUnix() + 600, HasExp: true,
	}, edKey)
	assertDenied("aud_mismatch", "/admin/users", audTok)

	if atomic.LoadInt64(&upstreamHits) != 0 {
		t.Fatalf("upstream /admin was hit %d times", upstreamHits)
	}
}
