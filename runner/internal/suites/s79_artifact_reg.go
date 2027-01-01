package suites

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func s79ArtifactReg() ChallengeSuite {
	return ChallengeSuite{
		ID:              79,
		Slug:            "artifact-reg",
		Title:           "Content-Addressed Artifact Registry & Blob/Manifest Server",
		Stage:           8,
		HostTier:        "L1+L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-07", "DP-09", "DP-11"},
		Reuses:          []int{11, 23, 25, 27, 47, 52, 78},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "chunked_upload_manifest_etag",
					Category:    "smoke",
					Description: "3-chunk POST/PATCH/PUT?digest=, HMAC manifest, GET + If-None-Match 304, stdin EOF exits 0",
					Timeout:     18 * time.Second,
					CustomRun:   s79RunSmoke,
				},
				{
					Name:        "resumable_patch_gc_grace_and_restart",
					Category:    "conformance",
					Description: "5-chunk PATCH, tag flip v1->v2, unmanifested grace blob survives concurrent GC, virtual clock expiry reclaims it, restart persistence",
					Timeout:     25 * time.Second,
					CustomRun:   s79RunConformance,
				},
				{
					Name:        "digest_mismatch_bad_range_and_hmac",
					Category:    "adversarial",
					Description: "Tampered digest cleans staging file, bad Content-Range -> 416, bad HMAC -> 401/403, invalid flags -> exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s79RunAdversarial,
				},
				{
					Name:               "stress_10mb_chunked_concurrent_gc",
					Category:           "stress",
					Description:        "1 MiB vs 10 MiB concurrent multi-chunk uploads, rapid atomic tag flips, and concurrent online GC",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s79MakeStress(1),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s79MakeStress(10),
				},
			}
		},
	}
}

func s79StartReg(ctx CustomRunContext, dir, dataDir, secretHex string, graceMs int64, clockMode string) (ManagedProc, string, error) {
	args := []string{"--listen", "127.0.0.1:0", "--data-dir", dataDir, "--upload-grace-ms", fmt.Sprint(graceMs), "--clock-mode", clockMode}
	if secretHex != "" {
		args = append(args, "--hmac-secret", secretHex)
	}
	proc, err := s8StartProc(ctx, dir, 30*time.Second, args...)
	if err != nil {
		return nil, "", err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, "", err
	}
	return proc, addr, nil
}

func s79UploadBlob(cl *http.Client, base string, data []byte, chunks int) (string, error) {
	req1, _ := http.NewRequest("POST", base+"/v2/blobs/uploads", nil)
	r1, err := cl.Do(req1)
	if err != nil {
		return "", err
	}
	_ = r1.Body.Close()
	if r1.StatusCode != 202 {
		return "", fmt.Errorf("POST upload status %d", r1.StatusCode)
	}
	loc := r1.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("missing Location")
	}

	step := len(data) / chunks
	if step < 1 {
		step = 1
	}
	pos := 0
	for i := 0; i < chunks-1 && pos < len(data); i++ {
		end := pos + step
		if end > len(data) {
			end = len(data)
		}
		rp, _ := http.NewRequest("PATCH", base+loc, bytes.NewReader(data[pos:end]))
		rp.Header.Set("Content-Range", fmt.Sprintf("%d-%d", pos, end-1))
		resp, err := cl.Do(rp)
		if err != nil {
			return "", err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 202 {
			return "", fmt.Errorf("PATCH %d-%d status %d", pos, end-1, resp.StatusCode)
		}
		pos = end
	}

	sum := sha256.Sum256(data)
	hexDig := hex.EncodeToString(sum[:])
	rPut, _ := http.NewRequest("PUT", base+loc+"?digest=sha256:"+hexDig, bytes.NewReader(data[pos:]))
	respPut, err := cl.Do(rPut)
	if err != nil {
		return "", err
	}
	_ = respPut.Body.Close()
	if respPut.StatusCode != 201 {
		return "", fmt.Errorf("PUT complete status %d", respPut.StatusCode)
	}
	return hexDig, nil
}

func s79RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s79-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dataDir := filepath.Join(dir, "reg")
	secret := []byte("my-hmac-secret")
	secretHex := hex.EncodeToString(secret)

	proc, addr, err := s79StartReg(ctx, dir, dataDir, secretHex, 30000, "real")
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	cl := &http.Client{Timeout: 10 * time.Second}
	base := "http://" + addr

	blob := bytes.Repeat([]byte("smoke-artifact-payload\n"), 200)
	hDig, err := s79UploadBlob(cl, base, blob, 3)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
	}

	manifest := []byte(fmt.Sprintf(`{"schemaVersion":1,"layers":[{"digest":"sha256:%s","size":%d}]}`, hDig, len(blob)))
	mac := hmac.New(sha256.New, secret)
	mac.Write(manifest)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	rm, _ := http.NewRequest("PUT", base+"/v2/manifests/app/v1", bytes.NewReader(manifest))
	rm.Header.Set("X-Signature-HMAC", sig)
	resM, err := cl.Do(rm)
	if err != nil || resM.StatusCode != 201 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("PUT manifest failed: err=%v resp=%v", err, resM), Duration: time.Since(start), InvocationCount: 1}
	}
	_ = resM.Body.Close()

	// GET blob & If-None-Match -> 304
	gb, err := cl.Get(base + "/v2/blobs/sha256:" + hDig)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
	}
	got, _ := io.ReadAll(gb.Body)
	_ = gb.Body.Close()
	if gb.StatusCode != 200 || !bytes.Equal(got, blob) {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: "GET blob body mismatch", Duration: time.Since(start), InvocationCount: 1}
	}
	r304, _ := http.NewRequest("GET", base+"/v2/blobs/sha256:"+hDig, nil)
	r304.Header.Set("If-None-Match", `"sha256:`+hDig+`"`)
	res304, _ := cl.Do(r304)
	if res304 != nil {
		_ = res304.Body.Close()
	}
	if res304 == nil || res304.StatusCode != 304 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("expected 304, got %v", res304), Duration: time.Since(start), InvocationCount: 1}
	}

	cl.CloseIdleConnections()
	s7CloseStdin(proc)
	out := proc.Wait(3 * time.Second)
	if out.ExitCode != 0 {
		return s8Fail(fmt.Sprintf("stdin EOF exit=%d", out.ExitCode), 1, out.PeakRSSBytes, time.Since(start), out)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s79RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s79-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dataDir := filepath.Join(dir, "reg")

	proc, addr, err := s79StartReg(ctx, dir, dataDir, "", 5000, "virtual")
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	cl := &http.Client{Timeout: 10 * time.Second}
	base := "http://" + addr

	b1 := bytes.Repeat([]byte("blob-v1-"), 150)
	b2 := bytes.Repeat([]byte("blob-v2-"), 150)
	bGrace := bytes.Repeat([]byte("blob-grace-"), 150)

	h1, err := s79UploadBlob(cl, base, b1, 5)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
	}
	m1 := []byte(fmt.Sprintf(`{"schemaVersion":1,"layers":[{"digest":"sha256:%s","size":%d}]}`, h1, len(b1)))
	reqM1, _ := http.NewRequest("PUT", base+"/v2/manifests/app/v1", bytes.NewReader(m1))
	resM1, _ := cl.Do(reqM1)
	_ = resM1.Body.Close()

	_, _ = cl.Post(base+"/_clock/advance", "application/json", strings.NewReader(`{"ms":10000}`))

	h2, _ := s79UploadBlob(cl, base, b2, 2)
	m2 := []byte(fmt.Sprintf(`{"schemaVersion":1,"layers":[{"digest":"sha256:%s","size":%d}]}`, h2, len(b2)))
	reqM2, _ := http.NewRequest("PUT", base+"/v2/manifests/app/v1", bytes.NewReader(m2))
	resM2, _ := cl.Do(reqM2)
	_ = resM2.Body.Close()

	// Unmanifested bGrace inside grace window + concurrent GC!
	hGrace, _ := s79UploadBlob(cl, base, bGrace, 3)
	resGC, err := cl.Post(base+"/v2/_gc", "application/json", nil)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
	}
	_ = resGC.Body.Close()

	if g, _ := cl.Get(base + "/v2/blobs/sha256:" + hGrace); g == nil || g.StatusCode != 200 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: "grace-protected blob swept prematurely", Duration: time.Since(start), InvocationCount: 1}
	} else {
		_ = g.Body.Close()
	}
	if g, _ := cl.Get(base + "/v2/blobs/sha256:" + h1); g == nil || g.StatusCode != 404 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: "old v1 orphan blob not swept", Duration: time.Since(start), InvocationCount: 1}
	} else {
		_ = g.Body.Close()
	}

	// Expire virtual clock -> bGrace is now swept!
	_, _ = cl.Post(base+"/_clock/advance", "application/json", strings.NewReader(`{"ms":10000}`))
	resGC2, _ := cl.Post(base+"/v2/_gc", "application/json", nil)
	if resGC2 != nil {
		_ = resGC2.Body.Close()
	}
	if g, _ := cl.Get(base + "/v2/blobs/sha256:" + hGrace); g == nil || g.StatusCode != 404 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: "expired unmanifested blob not swept after clock advance", Duration: time.Since(start), InvocationCount: 1}
	} else {
		_ = g.Body.Close()
	}

	cl.CloseIdleConnections()
	out1 := s7StopGracefully(proc, 3*time.Second)
	peak := out1.PeakRSSBytes

	// Restart persistence check
	proc2, addr2, err := s79StartReg(ctx, dir, dataDir, "", 5000, "real")
	if err != nil {
		return CustomRunResult{Message: "restart failed: " + err.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: 2}
	}
	gPers, err := cl.Get("http://" + addr2 + "/v2/blobs/sha256:" + h2)
	if err != nil {
		_ = s7StopGracefully(proc2, 2*time.Second)
		return CustomRunResult{Message: err.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: 2}
	}
	got2, _ := io.ReadAll(gPers.Body)
	_ = gPers.Body.Close()
	cl.CloseIdleConnections()
	out2 := s7StopGracefully(proc2, 3*time.Second)
	peak = s7MaxU64(peak, out2.PeakRSSBytes)
	if !bytes.Equal(got2, b2) {
		return CustomRunResult{Message: "restart persistence blob mismatch", PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: 2}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s79RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s79-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dataDir := filepath.Join(dir, "reg")
	secretHex := hex.EncodeToString([]byte("secret"))

	proc, addr, err := s79StartReg(ctx, dir, dataDir, secretHex, 5000, "real")
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	cl := &http.Client{Timeout: 5 * time.Second}
	base := "http://" + addr

	r1, _ := http.NewRequest("POST", base+"/v2/blobs/uploads", nil)
	res1, _ := cl.Do(r1)
	_ = res1.Body.Close()
	loc := res1.Header.Get("Location")

	// Bad Content-Range -> 416
	rBadRng, _ := http.NewRequest("PATCH", base+loc, bytes.NewReader(make([]byte, 10)))
	rBadRng.Header.Set("Content-Range", "5-14")
	resBadRng, _ := cl.Do(rBadRng)
	_ = resBadRng.Body.Close()
	if resBadRng.StatusCode != 416 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("expected 416, got %d", resBadRng.StatusCode), Duration: time.Since(start), InvocationCount: 1}
	}

	// Bad PUT digest -> 400 AND zero leaked staging files in uploads/
	rBadDig, _ := http.NewRequest("PUT", base+loc+"?digest=sha256:"+strings.Repeat("00", 32), bytes.NewReader([]byte("tampered")))
	resBadDig, _ := cl.Do(rBadDig)
	_ = resBadDig.Body.Close()
	if resBadDig.StatusCode != 400 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("expected 400, got %d", resBadDig.StatusCode), Duration: time.Since(start), InvocationCount: 1}
	}
	if cnt := s8CountDirFiles(filepath.Join(dataDir, "uploads")); cnt != 0 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("leaked %d staging files after digest mismatch", cnt), Duration: time.Since(start), InvocationCount: 1}
	}

	// Invalid HMAC -> 401/403
	rm, _ := http.NewRequest("PUT", base+"/v2/manifests/app/v1", strings.NewReader(`{"schemaVersion":1,"layers":[]}`))
	rm.Header.Set("X-Signature-HMAC", "sha256="+strings.Repeat("aa", 32))
	resM, _ := cl.Do(rm)
	_ = resM.Body.Close()
	if resM.StatusCode != 401 && resM.StatusCode != 403 {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("expected 401/403 on bad HMAC, got %d", resM.StatusCode), Duration: time.Since(start), InvocationCount: 1}
	}

	cl.CloseIdleConnections()
	out := s7StopGracefully(proc, 3*time.Second)

	oBad := s8RunCLI(ctx, dir, nil, 5*time.Second, "--listen", "127.0.0.1:0")
	if oBad.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2 on missing --data-dir, got %d", oBad.ExitCode), 2, out.PeakRSSBytes, time.Since(start), oBad)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(out.PeakRSSBytes, oBad.PeakRSSBytes), InvocationCount: 2}
}

func s79MakeStress(totalMB int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s79-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dataDir := filepath.Join(dir, "reg")

		proc, addr, err := s79StartReg(ctx, dir, dataDir, "", 30000, "real")
		if err != nil {
			return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
		}
		base := "http://" + addr
		cl := &http.Client{Timeout: 30 * time.Second}

		// Stream totalMB blobs (1 MiB each) concurrently alongside GC sweeps & tag flips!
		var wg sync.WaitGroup
		errCh := make(chan error, totalMB+4)
		for i := 0; i < totalMB; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				payload := bytes.Repeat([]byte{byte('A' + idx%26)}, 1024*1024)
				dig, err := s79UploadBlob(cl, base, payload, 5)
				if err != nil {
					errCh <- err
					return
				}
				man := []byte(fmt.Sprintf(`{"schemaVersion":1,"layers":[{"digest":"sha256:%s","size":1048576}]}`, dig))
				// Keep a stable manifest per blob in addition to racing mutable tags.
				pin, _ := http.NewRequest("PUT", base+fmt.Sprintf("/v2/manifests/stress/pin-%d", idx), bytes.NewReader(man))
				pr, e := cl.Do(pin)
				if e != nil {
					errCh <- e
					return
				}
				_ = pr.Body.Close()
				if pr.StatusCode != 201 {
					errCh <- fmt.Errorf("pin status %d", pr.StatusCode)
					return
				}
				rm, _ := http.NewRequest("PUT", base+fmt.Sprintf("/v2/manifests/stress/tag-%d", idx%2), bytes.NewReader(man))
				resp, err := cl.Do(rm)
				if err != nil {
					errCh <- err
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != 201 {
					errCh <- fmt.Errorf("manifest PUT status %d", resp.StatusCode)
				}
			}(i)
		}
		// Concurrent GC worker
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				time.Sleep(15 * time.Millisecond)
				r, err := cl.Post(base+"/v2/_gc", "application/json", nil)
				if err != nil {
					errCh <- err
					return
				}
				_ = r.Body.Close()
				if r.StatusCode != 200 {
					errCh <- fmt.Errorf("GC status %d", r.StatusCode)
					return
				}
			}
		}()
		wg.Wait()
		close(errCh)
		for e := range errCh {
			if e != nil {
				cl.CloseIdleConnections()
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Message: e.Error(), Duration: time.Since(start), InvocationCount: 1}
			}
		}

		for i := 0; i < totalMB; i++ {
			payload := bytes.Repeat([]byte{byte('A' + i%26)}, 1<<20)
			want := sha256.Sum256(payload)
			resp, err := cl.Get(fmt.Sprintf("%s/v2/blobs/sha256:%x", base, want))
			if err != nil {
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Message: err.Error()}
			}
			hash := sha256.New()
			n, re := io.Copy(hash, resp.Body)
			resp.Body.Close()
			if re != nil || resp.StatusCode != 200 || n != int64(len(payload)) || !bytes.Equal(hash.Sum(nil), want[:]) {
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Message: fmt.Sprintf("reachable blob %d corrupted by concurrent publish/GC", i)}
			}
		}
		if cnt := s8CountDirFiles(filepath.Join(dataDir, "uploads")); cnt != 0 {
			cl.CloseIdleConnections()
			_ = s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: fmt.Sprintf("leaked %d staging files", cnt), Duration: time.Since(start), InvocationCount: 1}
		}
		cl.CloseIdleConnections()
		out := s7StopGracefully(proc, 3*time.Second)
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
	}
}
