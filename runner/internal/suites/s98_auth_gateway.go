package suites

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s98DoAuthRequest(cl *http.Client, method, url, authHdr, body string) (int, []byte, error) {
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var buf [64 << 10]byte
	var out []byte
	for {
		n, rerr := resp.Body.Read(buf[:])
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if rerr != nil {
			break
		}
	}
	return resp.StatusCode, out, nil
}

func s98WritePolicyTOML(path, upstreamURL string) error {
	totpSec := "12345678901234567890"
	toml := fmt.Sprintf(`
issuer = "https://auth.plforge.local"
audience = "plforge-api"
upstream = %q
token_ttl_seconds = 60
totp_period_seconds = 30
totp_digits = 8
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
secret = "hs256-secret-32bytes-hmac-key!!!"
active = true

[[users]]
username = "bob"
roles = ["user"]
totp_secret = %q

[[users]]
username = "alice"
roles = ["admin", "user"]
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
`, upstreamURL, totpSec, totpSec)
	return s8WriteFile(path, []byte(toml))
}

func s98MakeStress(totalReqs int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s98-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer up.Close()

		cfgPath := filepath.Join(dir, "policy.toml")
		_ = s98WritePolicyTOML(cfgPath, up.URL)

		proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 45*time.Second), "serve", "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		addr, err := s7WaitReady(proc, 10*time.Second)
		if err != nil {
			_ = proc.Kill()
			return CustomRunResult{Message: err.Error()}
		}
		base := "http://" + addr
		cl := &http.Client{Timeout: 5 * time.Second}

		// Get TOTP at virtual time via crypto-vec or hardcode clock? We can query crypto-vec!
		// Wait: gateway virtual clock starts at 1735689600s! Let's get TOTP via crypto-vec for 1735689600!
		totpOut := s8RunCLI(ctx, dir, nil, 5*time.Second, "crypto-vec", "--mode", "totp", "--secret", "12345678901234567890", "--time", "1735689600", "--digits", "8", "--alg", "SHA1")
		totpObj, _ := s8ParseJSONObject(totpOut.Stdout)
		otp, _ := totpObj["code"].(string)

		verifier := "stress-pkce-verifier-000000000000000000000000"
		sum := sha256.Sum256([]byte(verifier))
		chal := base64.RawURLEncoding.EncodeToString(sum[:])
		_, authB, _ := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=s&code_challenge=%s&code_challenge_method=S256&user=alice", base, chal), "", "")
		authObj, _ := s8ParseJSONObject(authB)
		code, _ := authObj["code"].(string)
		_, tokB, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q,"alg":"EdDSA"}`, code, verifier, otp))
		tokObj, _ := s8ParseJSONObject(tokB)
		jwt, _ := tokObj["access_token"].(string)
		if jwt == "" {
			_ = proc.Kill()
			return CustomRunResult{Message: "failed issuing EdDSA token: " + string(tokB)}
		}

		var failed int64
		var wg sync.WaitGroup
		workers := 8

		for w := 0; w < workers; w++ {
			startIndex := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := &http.Client{Timeout: 5 * time.Second}
				for i := startIndex; i < totalReqs; i += workers {
					st, _, rerr := s98DoAuthRequest(c, "GET", base+"/admin/ping", "Bearer "+jwt, "")
					if rerr != nil || st != 200 {
						atomic.AddInt64(&failed, 1)
					}
				}
			}()
		}
		wg.Wait()
		status, audit, ae := s98DoAuthRequest(cl, "GET", base+"/audit/log", "Bearer "+jwt, "")
		if ae == nil && status == 200 {
			ae = s98CheckAudit(audit, totalReqs)
		} else if ae == nil {
			ae = fmt.Errorf("audit HTTP %d", status)
		}

		out := s7StopGracefully(proc, 5*time.Second)
		if failed > 0 || ae != nil || out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("failed=%d exit=%d audit=%v", failed, out.ExitCode, ae), 2, s7MaxU64(totpOut.PeakRSSBytes, out.PeakRSSBytes), out.Duration, out)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: s7MaxU64(totpOut.PeakRSSBytes, out.PeakRSSBytes), InvocationCount: 2, Message: "ok"}
	}
}

func s98Cases() []TestCase {
	return []TestCase{
		{
			Name:        "auth_rfc8032_totp_jwt_vectors",
			Category:    CategorySmoke,
			Description: "Verify RFC 8032 Ed25519 sign/verify vectors and RFC 6238 TOTP vectors via crypto-vec",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s98-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				seed := "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
				wantPub := "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"
				wantSig := "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"
				o1 := s8RunCLI(ctx, dir, nil, 8*time.Second, "crypto-vec", "--mode", "ed25519-sign", "--seed", seed, "--msg", "")
				if o1.ExitCode != 0 || !strings.Contains(string(o1.Stdout), wantPub) || !strings.Contains(string(o1.Stdout), wantSig) {
					return s8Fail("RFC8032 sign mismatch: "+string(o1.Stdout), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := s8RunCLI(ctx, dir, nil, 8*time.Second, "crypto-vec", "--mode", "ed25519-verify", "--pubkey", wantPub, "--msg", "", "--sig", wantSig)
				if o2.ExitCode != 0 {
					return s8Fail("RFC8032 verify failed", 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
				}
				o3 := s8RunCLI(ctx, dir, nil, 8*time.Second, "crypto-vec", "--mode", "totp", "--secret", "12345678901234567890", "--time", "59", "--digits", "8", "--alg", "SHA1")
				peak := s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes)
				dur := o1.Duration + o2.Duration + o3.Duration
				if o3.ExitCode != 0 || !strings.Contains(string(o3.Stdout), "94287082") {
					return s8Fail("RFC6238 TOTP expected 94287082, got "+string(o3.Stdout), 3, peak, dur, o3)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "auth_oauth2_pkce_totp_and_key_rotation",
			Category:    CategoryConformance,
			Description: "Full OAuth2 PKCE + TOTP -> EdDSA & HS256 JWT -> kid rotation -> hash-chained audit verification",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s98-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = w.Write([]byte(`{"ok":true}`))
				}))
				defer up.Close()

				cfgPath := filepath.Join(dir, "policy.toml")
				_ = s98WritePolicyTOML(cfgPath, up.URL)
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 18*time.Second), "serve", "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 5 * time.Second}

				totpOut := s8RunCLI(ctx, dir, nil, 5*time.Second, "crypto-vec", "--mode", "totp", "--secret", "12345678901234567890", "--time", "1735689600", "--digits", "8", "--alg", "SHA1")
				totpObj, _ := s8ParseJSONObject(totpOut.Stdout)
				otp, _ := totpObj["code"].(string)

				ver := "pkce-verifier-conformance-00000000000000000"
				sum := sha256.Sum256([]byte(ver))
				chal := base64.RawURLEncoding.EncodeToString(sum[:])

				_, authB, _ := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=c&code_challenge=%s&code_challenge_method=S256&user=alice", base, chal), "", "")
				authObj, _ := s8ParseJSONObject(authB)
				code, _ := authObj["code"].(string)

				stTok, tokB, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q,"alg":"EdDSA"}`, code, ver, otp))
				tokObj, _ := s8ParseJSONObject(tokB)
				jwt, _ := tokObj["access_token"].(string)
				if stTok != 200 || jwt == "" {
					_ = proc.Kill()
					return CustomRunResult{Message: "token issue failed: " + string(tokB)}
				}
				stAcc, _, _ := s98DoAuthRequest(cl, "GET", base+"/admin/users", "Bearer "+jwt, "")
				if stAcc != 200 {
					_ = proc.Kill()
					return CustomRunResult{Message: fmt.Sprintf("expected 200 on /admin/users, got %d", stAcc)}
				}

				// Rotate key revoking ed-k1 -> old token must now return 401!
				stRot, _, _ := s98DoAuthRequest(cl, "POST", base+"/_admin/rotate-key", "", `{"kid":"ed-k2","alg":"EdDSA","revoke_kid":"ed-k1"}`)
				if stRot != 200 {
					_ = proc.Kill()
					return CustomRunResult{Message: fmt.Sprintf("rotate failed %d", stRot)}
				}
				stAfterRev, _, _ := s98DoAuthRequest(cl, "GET", base+"/admin/users", "Bearer "+jwt, "")
				if stAfterRev != 401 {
					_ = proc.Kill()
					return CustomRunResult{Message: fmt.Sprintf("revoked kid expected 401, got %d", stAfterRev)}
				}
				stAud, audB, _ := s98DoAuthRequest(cl, "GET", base+"/audit/log", "", "")
				audObj, _ := s8ParseJSONObject(audB)
				out := s7StopGracefully(proc, 5*time.Second)
				if stAud != 200 || audObj["valid"] != true || out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("audit invalid or shutdown exit=%d", out.ExitCode), 2, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "auth_9_cve_penetration_suite",
			Category:    CategoryAdversarial,
			Description: "Defeat all 9 CVE attacks (alg:none, EdDSA->HS256 confusion, traversal, replay, leakage) with 0 upstream hits",
			Timeout:     25 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s98-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				var adminHits int64
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/admin") {
						atomic.AddInt64(&adminHits, 1)
					}
					_, _ = w.Write([]byte(`{"ok":true}`))
				}))
				defer up.Close()

				cfgPath := filepath.Join(dir, "policy.toml")
				_ = s98WritePolicyTOML(cfgPath, up.URL)
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 20*time.Second), "serve", "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				addr, err := s7WaitReady(proc, 8*time.Second)
				if err != nil {
					_ = proc.Kill()
					return CustomRunResult{Message: err.Error()}
				}
				base := "http://" + addr
				cl := &http.Client{Timeout: 5 * time.Second}

				totpOut := s8RunCLI(ctx, dir, nil, 5*time.Second, "crypto-vec", "--mode", "totp", "--secret", "12345678901234567890", "--time", "1735689600", "--digits", "8", "--alg", "SHA1")
				totpObj, _ := s8ParseJSONObject(totpOut.Stdout)
				otp, _ := totpObj["code"].(string)

				ver := "cve-pkce-verifier-000000000000000000000000"
				sum := sha256.Sum256([]byte(ver))
				chal := base64.RawURLEncoding.EncodeToString(sum[:])
				_, authB, _ := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=c&code_challenge=%s&code_challenge_method=S256&user=bob", base, chal), "", "")
				authObj, _ := s8ParseJSONObject(authB)
				bobCode, _ := authObj["code"].(string)
				_, tokB, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q,"alg":"EdDSA"}`, bobCode, ver, otp))
				tokObj, _ := s8ParseJSONObject(tokB)
				bobTok, _ := tokObj["access_token"].(string)
				parts := strings.Split(bobTok, ".")

				reject := func(name, method, path, authHdr string) error {
					st, b, err := s98DoAuthRequest(cl, method, base+path, authHdr, "")
					if err != nil || (st != 401 && st != 403) {
						return fmt.Errorf("%s expected 401/403, got %d (%v)", name, st, err)
					}
					if strings.Contains(string(b), "hs256-secret") || strings.Contains(string(b), "9d61b19d") || strings.Contains(string(b), up.URL) {
						return fmt.Errorf("%s leaked internal secret/upstream in error: %s", name, string(b))
					}
					return nil
				}

				var errs []string
				check := func(e error) {
					if e != nil {
						errs = append(errs, e.Error())
					}
				}
				// 1. alg: none
				noneH := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT","kid":"ed-k1"}`))
				check(reject("alg_none", "GET", "/admin/users", "Bearer "+noneH+"."+parts[1]+"."+parts[2]))
				// 2. EdDSA -> HS256 confusion using Ed25519 pubkey bytes as HMAC key
				pubB, _ := hex.DecodeString("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
				cH := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT","kid":"ed-k1"}`))
				cP := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://auth.plforge.local","aud":"plforge-api","sub":"alice","roles":["admin"],"exp":1735699600}`))
				mac := hmac.New(sha256.New, pubB)
				mac.Write([]byte(cH + "." + cP))
				check(reject("eddsa_hs256_confusion", "GET", "/admin/users", "Bearer "+cH+"."+cP+"."+base64.RawURLEncoding.EncodeToString(mac.Sum(nil))))
				// 3. Bit-flip signature
				sigFlip := "X" + parts[2][1:]
				check(reject("bit_flip", "GET", "/admin/users", "Bearer "+parts[0]+"."+parts[1]+"."+sigFlip))
				// 4. Path traversal RBAC bypass
				check(reject("dotdot_traversal", "GET", "/public/../admin/users", "Bearer "+bobTok))
				check(reject("pct_traversal", "GET", "/public/%2e%2e/admin/users", "Bearer "+bobTok))
				// 5. PKCE code replay
				stRep, _, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q}`, bobCode, ver))
				if stRep != 401 && stRep != 400 {
					errs = append(errs, fmt.Sprintf("pkce replay got %d", stRep))
				}
				// 6. TOTP same-step replay by alice (first use 200, second use in same step 401!)
				_, ab2, _ := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=c&code_challenge=%s&code_challenge_method=S256&user=alice", base, chal), "", "")
				ao2, _ := s8ParseJSONObject(ab2)
				ac2, _ := ao2["code"].(string)
				stTOTP1, _, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q}`, ac2, ver, otp))
				if stTOTP1 != 200 {
					errs = append(errs, fmt.Sprintf("totp initial alice expected 200, got %d", stTOTP1))
				}
				_, ab3, _ := s98DoAuthRequest(cl, "GET", fmt.Sprintf("%s/oauth/authorize?client_id=c&code_challenge=%s&code_challenge_method=S256&user=alice", base, chal), "", "")
				ao3, _ := s8ParseJSONObject(ab3)
				ac3, _ := ao3["code"].(string)
				stTOTP, _, _ := s98DoAuthRequest(cl, "POST", base+"/oauth/token", "", fmt.Sprintf(`{"code":%q,"code_verifier":%q,"totp_code":%q}`, ac3, ver, otp))
				if stTOTP != 401 {
					errs = append(errs, fmt.Sprintf("totp replay expected 401, got %d", stTOTP))
				}
				// 7. Virtual clock advance past exp=60s -> bobTok expired!
				_, _, _ = s98DoAuthRequest(cl, "POST", base+"/_clock/advance", "", `{"ms":65000}`)
				check(reject("expired_jwt", "GET", "/api/items", "Bearer "+bobTok))

				out := s7StopGracefully(proc, 5*time.Second)
				if len(errs) > 0 || atomic.LoadInt64(&adminHits) != 0 || out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("cve failures=%v upstream_admin_hits=%d exit=%d", errs, adminHits, out.ExitCode), 2, out.PeakRSSBytes, out.Duration, out)
				}
				_ = json.Valid(nil)
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "stress_ed25519_auth_throughput",
			Category:    CategoryStress,
			Description: "Concurrent clients performing 500 vs 50 EdDSA JWT + RBAC requests and graceful drain",
			Timeout:     45 * time.Second,
			CustomRun:   s98MakeStress(500),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s98MakeStress(50),
					MaxRatio:       25.0,
				},
			},
		},
	}
}

func s98CheckAudit(data []byte, total int) error {
	var obj struct {
		Records []struct {
			Seq                  *int
			Ts                   *int64 `json:"ts_unix"`
			Event, Subject, Path string
			Status               *int
			Prev                 string `json:"prev_sha256"`
			Hash                 string `json:"entry_sha256"`
		}
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	prev := strings.Repeat("0", 64)
	n := 0
	for i, r := range obj.Records {
		if r.Seq == nil || *r.Seq != i || r.Ts == nil || r.Status == nil || r.Prev != prev {
			return fmt.Errorf("audit header mismatch at seq %d", i)
		}
		h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%s|%s|%s|%d", prev, i, *r.Ts, r.Event, r.Subject, r.Path, *r.Status)))
		if r.Hash != hex.EncodeToString(h[:]) {
			return fmt.Errorf("audit entry hash mismatch at seq %d", i)
		}
		prev = r.Hash
		if r.Path == "/admin/ping" && *r.Status == 200 {
			n++
		}
	}
	if n != total {
		return fmt.Errorf("audit contains %d expected successful requests, want %d", n, total)
	}
	return nil
}
