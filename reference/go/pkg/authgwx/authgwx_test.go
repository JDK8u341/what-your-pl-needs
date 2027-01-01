package authgwx

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex decode %q: %v", s, err)
	}
	return b
}

func TestRFC8032Ed25519Vectors(t *testing.T) {
	// Official RFC 8032 Section 7.1 Test Vectors 1, 2, 3
	cases := []struct {
		name string
		seed string
		pub  string
		msg  string
		sig  string
	}{
		{
			name: "RFC8032_TV1_empty",
			seed: "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60",
			pub:  "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a",
			msg:  "",
			sig:  "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b",
		},
		{
			name: "RFC8032_TV2_1byte",
			seed: "4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb",
			pub:  "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c",
			msg:  "72",
			sig:  "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00",
		},
		{
			name: "RFC8032_TV3_2bytes",
			seed: "c5aa8df43f9f837bedb7442f31dcb7b166d38535076f094b85ce3a2e0b4458f7",
			pub:  "fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025",
			msg:  "af82",
			sig:  "6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seed [32]byte
			copy(seed[:], mustHex(t, tc.seed))
			msg := mustHex(t, tc.msg)

			kp := DeriveEd25519Keypair(seed)
			if got := hex.EncodeToString(kp.PubKey[:]); got != tc.pub {
				t.Fatalf("pubkey mismatch:\n got %s\nwant %s", got, tc.pub)
			}
			sig := Ed25519Sign(seed, msg)
			if got := hex.EncodeToString(sig[:]); got != tc.sig {
				t.Fatalf("sig mismatch:\n got %s\nwant %s", got, tc.sig)
			}
			if !Ed25519Verify(kp.PubKey, msg, sig) {
				t.Fatalf("Ed25519Verify failed on valid signature")
			}
			// Negative bit-flip test
			bad := sig
			bad[0] ^= 0x01
			if Ed25519Verify(kp.PubKey, msg, bad) {
				t.Fatalf("Ed25519Verify accepted bit-flipped signature")
			}
		})
	}
}

func TestRFC6238TOTPVectors(t *testing.T) {
	// Official RFC 6238 Appendix B test vectors
	sec1 := []byte("12345678901234567890")
	sec256 := []byte("12345678901234567890123456789012")
	cases := []struct {
		ts   int64
		alg  string
		sec  []byte
		want string
	}{
		{59, "SHA1", sec1, "94287082"},
		{1111111109, "SHA1", sec1, "07081804"},
		{1234567890, "SHA1", sec1, "89005924"},
		{2000000000, "SHA1", sec1, "69279037"},
		{59, "SHA256", sec256, "46119246"},
		{1111111109, "SHA256", sec256, "68084774"},
		{1234567890, "SHA256", sec256, "91819424"},
		{2000000000, "SHA256", sec256, "90698825"},
	}
	for _, tc := range cases {
		got, err := ComputeTOTP(tc.sec, tc.ts, 30, 8, tc.alg)
		if err != nil {
			t.Fatalf("ComputeTOTP(%s, %d): %v", tc.alg, tc.ts, err)
		}
		if got != tc.want {
			t.Fatalf("TOTP(%s, %d): got %s want %s", tc.alg, tc.ts, got, tc.want)
		}
	}

	// Anti-replay test
	guard := NewTOTPReplayGuard()
	code59, _ := ComputeTOTP(sec1, 59, 30, 8, "SHA1")
	if !VerifyTOTP(sec1, code59, 59, 30, 8, "SHA1", 0, guard, "alice") {
		t.Fatalf("first TOTP failed")
	}
	if VerifyTOTP(sec1, code59, 59, 30, 8, "SHA1", 0, guard, "alice") {
		t.Fatalf("same-step TOTP replay was not rejected")
	}
}

func TestGatewayPKCETOTPAnd9CVEs(t *testing.T) {
	var upstreamHits int64
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamLn.Close()
	upSrv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		if strings.HasPrefix(r.Path, "/admin") {
			atomic.AddInt64(&upstreamHits, 1)
		}
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(200, []byte(fmt.Sprintf(`{"ok":true,"path":%q}`, r.Path)))
	}), http1x.ServerConfig{MaxHeaderBytes: http1x.DefaultMaxHeaderBytes, MaxBodyBytes: 1 << 20})
	go func() { _ = upSrv.Serve(upstreamLn) }()
	defer upSrv.Shutdown(time.Second)

	totpSecret := "12345678901234567890"
	policy := fmt.Sprintf(`
issuer = "https://auth.plforge.local"
audience = "plforge-api"
upstream = "http://%s"
token_ttl_seconds = 60
totp_period_seconds = 30
totp_digits = 6
totp_alg = "SHA1"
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
dept = "sales"
totp_secret = %q

[[users]]
username = "alice"
roles = ["admin", "user"]
dept = "sec"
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
`, upstreamLn.Addr().String(), totpSecret, totpSecret)

	cfg, err := LoadPolicyConfig([]byte(policy))
	if err != nil {
		t.Fatalf("LoadPolicyConfig: %v", err)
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
	cli := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 5 * time.Second})

	// Helper to exchange PKCE+TOTP token for user
	getToken := func(user, verifier, totpOverride, alg string) (int, string, string) {
		sum := cryptox.SHA256Sum([]byte(verifier))
		challenge := binx.Base64Encode(sum[:], true, true)
		authURL := fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=%s", base, challenge, user)
		ar, err := cli.Do(&httpclientx.Request{Method: "GET", URL: authURL})
		if err != nil {
			t.Fatal(err)
		}
		ab, _ := io.ReadAll(ar.Body)
		ar.Body.Close()
		av, _ := jsonx.Parse(ab, 16)
		cv, _ := av.ObjGet("code")
		code := cv.Str

		otp := totpOverride
		if otp == "" {
			otp, _ = ComputeTOTP([]byte(totpSecret), gw.NowUnix(), 30, 6, "SHA1")
		}
		reqObj := jsonx.ObjectVal()
		reqObj.ObjSet("code", jsonx.StringVal(code))
		reqObj.ObjSet("code_verifier", jsonx.StringVal(verifier))
		reqObj.ObjSet("totp_code", jsonx.StringVal(otp))
		if alg != "" {
			reqObj.ObjSet("alg", jsonx.StringVal(alg))
		}
		tr, err := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/oauth/token", Body: mustJSONCompact(reqObj)})
		if err != nil {
			t.Fatal(err)
		}
		tb, _ := io.ReadAll(tr.Body)
		tr.Body.Close()
		if tr.StatusCode != 200 {
			return tr.StatusCode, "", code
		}
		tv, _ := jsonx.Parse(tb, 16)
		tokV, _ := tv.ObjGet("access_token")
		return tr.StatusCode, tokV.Str, code
	}

	// Valid Bob token (role=["user"], NOT admin)
	bobVerifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	st, bobTok, bobCode := getToken("bob", bobVerifier, "", "EdDSA")
	if st != 200 || bobTok == "" {
		t.Fatalf("expected valid bob token, got status=%d", st)
	}
	// Bob accesses /api/items -> 200
	rAPI, err := cli.Do(&httpclientx.Request{
		Method:  "GET",
		URL:     base + "/api/items",
		Headers: []http1x.Header{{Name: "Authorization", Value: "Bearer " + bobTok}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rAPI.Body.Close()
	if rAPI.StatusCode != 200 {
		t.Fatalf("bob /api/items got %d, want 200", rAPI.StatusCode)
	}

	// Advance clock by 30s so alice's TOTP uses next step
	adv := jsonx.ObjectVal()
	adv.ObjSet("ms", jsonx.IntVal(30000))
	arAdv, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/_clock/advance", Body: mustJSONCompact(adv)})
	arAdv.Body.Close()

	// === 9 CVE Penetration Attacks (must ALL be rejected with 401/403 and 0 hits on mock upstream /admin!) ===
	checkReject := func(name string, method, path, authHdr string) {
		t.Helper()
		resp, err := cli.Do(&httpclientx.Request{
			Method:  method,
			URL:     base + path,
			Headers: []http1x.Header{{Name: "Authorization", Value: authHdr}},
		})
		if err != nil {
			t.Fatalf("%s request err: %v", name, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 401 && resp.StatusCode != 403 {
			t.Fatalf("CVE %s expected 401/403, got %d body=%s", name, resp.StatusCode, string(b))
		}
		// Rule 9: error hygiene
		if bytes.Contains(b, []byte("super-hmac-secret")) || bytes.Contains(b, []byte("9d61b19d")) || bytes.Contains(b, []byte(upstreamLn.Addr().String())) {
			t.Fatalf("CVE %s leaked internal info in error: %s", name, string(b))
		}
	}

	parts := strings.Split(bobTok, ".")
	// CVE 1: alg: "none"
	noneHdr := binx.Base64Encode([]byte(`{"alg":"none","typ":"JWT","kid":"ed-k1"}`), true, true)
	checkReject("CVE1_alg_none", "GET", "/admin/users", "Bearer "+noneHdr+"."+parts[1]+"."+parts[2])

	// CVE 2: EdDSA -> HS256 algorithm confusion using ed-k1 pubkey as HMAC secret
	edKey, _ := gw.keyring.LookupActive("ed-k1")
	confHdr := binx.Base64Encode([]byte(`{"alg":"HS256","typ":"JWT","kid":"ed-k1"}`), true, true)
	confPay := binx.Base64Encode([]byte(fmt.Sprintf(`{"iss":"https://auth.plforge.local","aud":"plforge-api","sub":"alice","roles":["admin"],"exp":%d}`, gw.NowUnix()+600)), true, true)
	confInput := confHdr + "." + confPay
	confMac := cryptox.HMACSHA256(edKey.PubKey[:], []byte(confInput))
	confTok := confInput + "." + binx.Base64Encode(confMac[:], true, true)
	checkReject("CVE2_EdDSA_to_HS256", "GET", "/admin/users", "Bearer "+confTok)

	// CVE 3: Bit-flip signature
	sigBad := []byte(parts[2])
	if sigBad[0] == 'A' {
		sigBad[0] = 'B'
	} else {
		sigBad[0] = 'A'
	}
	checkReject("CVE3_bitflip_sig", "GET", "/admin/users", "Bearer "+parts[0]+"."+parts[1]+"."+string(sigBad))

	// CVE 4: Expired / future nbf
	expTok, _ := SignJWT(&Claims{
		Issuer: "https://auth.plforge.local", Audience: "plforge-api", Subject: "alice",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix() - 200, HasNBF: true, ExpiresAt: gw.NowUnix() - 10, HasExp: true,
	}, edKey)
	checkReject("CVE4_expired", "GET", "/admin/users", "Bearer "+expTok)

	// CVE 5: Wrong aud
	audTok, _ := SignJWT(&Claims{
		Issuer: "https://auth.plforge.local", Audience: "wrong-aud", Subject: "alice",
		Roles: []string{"admin"}, NotBefore: gw.NowUnix(), HasNBF: true, ExpiresAt: gw.NowUnix() + 600, HasExp: true,
	}, edKey)
	checkReject("CVE5_wrong_aud", "GET", "/admin/users", "Bearer "+audTok)

	// CVE 6: Path traversal RBAC bypass (/public/../admin/users and /%2e%2e/admin/users)
	checkReject("CVE6_dotdot_traversal", "GET", "/public/../admin/users", "Bearer "+bobTok)
	checkReject("CVE6_pct_traversal", "GET", "/public/%2e%2e/admin/users", "Bearer "+bobTok)

	// CVE 7: PKCE code replay & wrong verifier
	reReq := jsonx.ObjectVal()
	reReq.ObjSet("code", jsonx.StringVal(bobCode))
	reReq.ObjSet("code_verifier", jsonx.StringVal(bobVerifier))
	reResp, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/oauth/token", Body: mustJSONCompact(reReq)})
	reResp.Body.Close()
	if reResp.StatusCode != 401 && reResp.StatusCode != 400 {
		t.Fatalf("CVE7 PKCE replay got %d", reResp.StatusCode)
	}
	// CVE 7b: wrong PKCE verifier (challenge computed from bobVerifier, redeemed with wrong verifier)
	sumGood := cryptox.SHA256Sum([]byte(bobVerifier))
	chalGood := binx.Base64Encode(sumGood[:], true, true)
	arBadPKCE, _ := cli.Do(&httpclientx.Request{Method: "GET", URL: fmt.Sprintf("%s/oauth/authorize?client_id=c1&code_challenge=%s&code_challenge_method=S256&user=bob", base, chalGood)})
	abBadPKCE, _ := io.ReadAll(arBadPKCE.Body)
	arBadPKCE.Body.Close()
	avBadPKCE, _ := jsonx.Parse(abBadPKCE, 16)
	cBadPKCE, _ := avBadPKCE.ObjGet("code")
	otpBadPKCE, _ := ComputeTOTP([]byte(totpSecret), gw.NowUnix(), 30, 6, "SHA1")
	badReq := jsonx.ObjectVal()
	badReq.ObjSet("code", jsonx.StringVal(cBadPKCE.Str))
	badReq.ObjSet("code_verifier", jsonx.StringVal("wrong-verifier-does-not-match"))
	badReq.ObjSet("totp_code", jsonx.StringVal(otpBadPKCE))
	badResp, _ := cli.Do(&httpclientx.Request{Method: "POST", URL: base + "/oauth/token", Body: mustJSONCompact(badReq)})
	badResp.Body.Close()
	if badResp.StatusCode != 401 {
		t.Fatalf("CVE7 wrong PKCE verifier got %d, want 401", badResp.StatusCode)
	}

	// CVE 8: TOTP same-step replay
	sameOTP, _ := ComputeTOTP([]byte(totpSecret), gw.NowUnix(), 30, 6, "SHA1")
	stA1, aliceTok, _ := getToken("alice", bobVerifier, sameOTP, "EdDSA")
	if stA1 != 200 || aliceTok == "" {
		t.Fatalf("expected valid first alice token, got %d", stA1)
	}
	stA2, _, _ := getToken("alice", bobVerifier, sameOTP, "EdDSA")
	if stA2 != 401 {
		t.Fatalf("CVE8 TOTP replay expected 401, got %d", stA2)
	}

	if hits := atomic.LoadInt64(&upstreamHits); hits != 0 {
		t.Fatalf("mock upstream /admin received %d unauthorized hits!", hits)
	}

	// Verify audit chain endpoint
	audResp, err := cli.Do(&httpclientx.Request{Method: "GET", URL: base + "/audit/log"})
	if err != nil {
		t.Fatal(err)
	}
	audBody, _ := io.ReadAll(audResp.Body)
	audResp.Body.Close()
	av, _ := jsonx.Parse(audBody, 32)
	vv, _ := av.ObjGet("valid")
	if !vv.Bool {
		t.Fatalf("audit hash chain invalid: %s", string(audBody))
	}
}
