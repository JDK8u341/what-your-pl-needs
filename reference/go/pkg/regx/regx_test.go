package regx

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func startTestRegistry(t *testing.T, cfg Config) (*Registry, string, func()) {
	t.Helper()
	reg, err := OpenRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		reg.SyncAndClose()
		t.Fatal(err)
	}
	srv := http1x.NewServer(reg, http1x.ServerConfig{
		StreamBody:   true,
		MaxBodyBytes: 64 * 1024 * 1024,
		ReadTimeout:  10 * time.Second,
	})
	done := make(chan struct{})
	go func() {
		_ = srv.Serve(ln)
		close(done)
	}()
	stop := func() {
		srv.Shutdown(2 * time.Second)
		<-done
		_ = reg.SyncAndClose()
	}
	return reg, ln.Addr().String(), stop
}

func doReq(t *testing.T, addr, method, target string, hdrs []http1x.Header, body []byte) *http1x.Response {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	allHdrs := append([]http1x.Header{{Name: "Connection", Value: "close"}}, hdrs...)
	if err := http1x.WriteRequestHead(c, method, target, addr, allHdrs, int64(len(body)), false); err != nil {
		t.Fatalf("%s %s write head failed: %v", method, target, err)
	}
	if len(body) > 0 {
		if _, err := c.Write(body); err != nil {
			t.Fatalf("%s %s write body failed: %v", method, target, err)
		}
	}
	cb := http1x.NewConnBuffer(c)
	head, _, _, _, err := cb.ReadHead(64*1024, 5*time.Second)
	if err != nil {
		t.Fatalf("%s %s read head failed: %v", method, target, err)
	}
	rh, err := http1x.ParseResponseHead(head)
	if err != nil {
		t.Fatalf("%s %s parse head failed: %v", method, target, err)
	}
	var respBody []byte
	if method != "HEAD" && rh.StatusCode != 304 && rh.StatusCode != 204 {
		respBody, err = io.ReadAll(cb)
		if err != nil {
			t.Fatalf("%s %s read body failed: %v", method, target, err)
		}
	}
	return &http1x.Response{
		StatusCode: rh.StatusCode,
		Reason:     rh.Reason,
		Headers:    rh.Headers,
		Body:       respBody,
	}
}

func uploadChunkedBlob(t *testing.T, addr string, payload []byte, chunks int) (digestHex string) {
	t.Helper()
	r1 := doReq(t, addr, "POST", "/v2/blobs/uploads", nil, nil)
	if r1.StatusCode != 202 {
		t.Fatalf("POST upload got %d: %s", r1.StatusCode, string(r1.Body))
	}
	loc := ""
	for _, h := range r1.Headers {
		if coreio.ToLowerASCII(h.Name) == "location" {
			loc = h.Value
		}
	}
	if loc == "" {
		t.Fatalf("missing Location header")
	}

	step := len(payload) / chunks
	if step < 1 {
		step = 1
	}
	pos := 0
	for i := 0; i < chunks-1 && pos < len(payload); i++ {
		end := pos + step
		if end > len(payload) {
			end = len(payload)
		}
		rng := string(coreio.FormatIntDecimal(int64(pos))) + "-" + string(coreio.FormatIntDecimal(int64(end-1)))
		rp := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: rng}}, payload[pos:end])
		if rp.StatusCode != 202 {
			t.Fatalf("PATCH %s got %d: %s", rng, rp.StatusCode, string(rp.Body))
		}
		pos = end
	}

	sum := cryptox.SHA256Sum(payload)
	hex := binx.HexEncodeLower(sum[:])
	rPut := doReq(t, addr, "PUT", loc+"?digest=sha256:"+hex, nil, payload[pos:])
	if rPut.StatusCode != 201 {
		t.Fatalf("PUT finish got %d: %s", rPut.StatusCode, string(rPut.Body))
	}
	return hex
}

func TestRegxChunkedUploadManifestETagAndHMAC(t *testing.T) {
	dir := t.TempDir()
	secret := []byte("super-secret-hmac-key")
	_, addr, stop := startTestRegistry(t, Config{
		DataDir:       dir,
		HMACSecret:    secret,
		UploadGraceMs: 30000,
		ClockMode:     "virtual",
	})
	defer stop()

	blob := bytes.Repeat([]byte("artifact-layer-bytes-0123456789\n"), 2000)
	bHex := uploadChunkedBlob(t, addr, blob, 4)

	// Verify GET & ETag 304
	g1 := doReq(t, addr, "GET", "/v2/blobs/sha256:"+bHex, nil, nil)
	if g1.StatusCode != 200 || !bytes.Equal(g1.Body, blob) {
		t.Fatalf("GET blob mismatch: status=%d len=%d", g1.StatusCode, len(g1.Body))
	}
	g304 := doReq(t, addr, "GET", "/v2/blobs/sha256:"+bHex, []http1x.Header{{Name: "If-None-Match", Value: `"sha256:` + bHex + `"`}}, nil)
	if g304.StatusCode != 304 {
		t.Fatalf("expected 304, got %d", g304.StatusCode)
	}

	manifest := []byte(`{"schemaVersion":1,"layers":[{"digest":"sha256:` + bHex + `","size":64000}]}`)
	// Missing HMAC -> 401
	badM := doReq(t, addr, "PUT", "/v2/manifests/app/v1", nil, manifest)
	if badM.StatusCode != 401 {
		t.Fatalf("expected 401 on missing HMAC, got %d", badM.StatusCode)
	}
	// Invalid HMAC -> 403
	badM2 := doReq(t, addr, "PUT", "/v2/manifests/app/v1", []http1x.Header{{Name: "X-Signature-HMAC", Value: "sha256=" + strings.Repeat("00", 32)}}, manifest)
	if badM2.StatusCode != 403 {
		t.Fatalf("expected 403 on bad HMAC, got %d", badM2.StatusCode)
	}
	// Valid HMAC -> 201
	mac := cryptox.HMACSHA256(secret, manifest)
	okM := doReq(t, addr, "PUT", "/v2/manifests/app/v1", []http1x.Header{{Name: "X-Signature-HMAC", Value: "sha256=" + binx.HexEncodeLower(mac[:])}}, manifest)
	if okM.StatusCode != 201 {
		t.Fatalf("expected 201 on valid manifest, got %d: %s", okM.StatusCode, string(okM.Body))
	}

	gm := doReq(t, addr, "GET", "/v2/manifests/app/v1", nil, nil)
	if gm.StatusCode != 200 || !bytes.Equal(gm.Body, manifest) {
		t.Fatalf("GET manifest mismatch: status=%d", gm.StatusCode)
	}
}

func TestRegxOnlineGCGraceWindowAndVirtualClock(t *testing.T) {
	dir := t.TempDir()
	_, addr, stop := startTestRegistry(t, Config{
		DataDir:       dir,
		UploadGraceMs: 5000,
		ClockMode:     "virtual",
	})
	defer stop()

	b1 := bytes.Repeat([]byte("old-v1-blob-"), 100)
	b2 := bytes.Repeat([]byte("new-v2-blob-"), 100)
	bGrace := bytes.Repeat([]byte("unmanifested-grace-blob-"), 100)

	h1 := uploadChunkedBlob(t, addr, b1, 2)
	m1 := []byte(`{"schemaVersion":1,"layers":[{"digest":"sha256:` + h1 + `","size":1200}]}`)
	if r := doReq(t, addr, "PUT", "/v2/manifests/app/v1", nil, m1); r.StatusCode != 201 {
		t.Fatalf("put m1: %d", r.StatusCode)
	}

	// Advance clock past grace so old v1's blob becomes sweepable once tag is overwritten
	_ = doReq(t, addr, "POST", "/_clock/advance", nil, []byte(`{"ms":10000}`))

	// Upload b2 and overwrite tag v1 -> m2
	h2 := uploadChunkedBlob(t, addr, b2, 2)
	m2 := []byte(`{"schemaVersion":1,"layers":[{"digest":"sha256:` + h2 + `","size":1200}]}`)
	if r := doReq(t, addr, "PUT", "/v2/manifests/app/v1", nil, m2); r.StatusCode != 201 {
		t.Fatalf("put m2: %d", r.StatusCode)
	}

	// Upload unmanifested bGrace inside grace window + run concurrent GC!
	hGrace := uploadChunkedBlob(t, addr, bGrace, 3)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rgc := doReq(t, addr, "POST", "/v2/_gc", nil, nil)
			if rgc.StatusCode != 200 {
				t.Errorf("GC status %d", rgc.StatusCode)
			}
		}()
	}
	wg.Wait()

	// bGrace MUST survive; h1 MUST be reclaimed; h2 MUST survive!
	if r := doReq(t, addr, "GET", "/v2/blobs/sha256:"+hGrace, nil, nil); r.StatusCode != 200 {
		t.Fatalf("grace-protected blob deleted prematurely: %d", r.StatusCode)
	}
	if r := doReq(t, addr, "GET", "/v2/blobs/sha256:"+h2, nil, nil); r.StatusCode != 200 {
		t.Fatalf("live blob h2 deleted: %d", r.StatusCode)
	}
	if r := doReq(t, addr, "GET", "/v2/blobs/sha256:"+h1, nil, nil); r.StatusCode != 404 {
		t.Fatalf("orphan h1 should be reclaimed (404), got %d", r.StatusCode)
	}

	// Advance clock past grace -> now hGrace IS swept
	_ = doReq(t, addr, "POST", "/_clock/advance", nil, []byte(`{"ms":10000}`))
	rgc2 := doReq(t, addr, "POST", "/v2/_gc", nil, nil)
	v, err := jsonx.Parse(rgc2.Body, 8)
	if err != nil {
		t.Fatal(err)
	}
	delV, _ := v.ObjGet("deleted_blobs")
	delCnt, _ := coreio.ParseInt64(delV.NumRaw)
	if delCnt < 1 {
		t.Fatalf("expected expired grace blob to be swept, got %s", string(rgc2.Body))
	}
	if r := doReq(t, addr, "GET", "/v2/blobs/sha256:"+hGrace, nil, nil); r.StatusCode != 404 {
		t.Fatalf("expired unmanifested blob should be 404, got %d", r.StatusCode)
	}
}

func TestRegxAdversarialCleanupAnd416(t *testing.T) {
	dir := t.TempDir()
	_, addr, stop := startTestRegistry(t, Config{DataDir: dir, UploadGraceMs: 5000})
	defer stop()

	r1 := doReq(t, addr, "POST", "/v2/blobs/uploads", nil, nil)
	loc := ""
	for _, h := range r1.Headers {
		if coreio.ToLowerASCII(h.Name) == "location" {
			loc = h.Value
		}
	}
	// Bad Content-Range (start != 0) -> 416
	rBad := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: "10-19"}}, make([]byte, 10))
	if rBad.StatusCode != 416 {
		t.Fatalf("expected 416, got %d", rBad.StatusCode)
	}

	// Good PATCH 0-9
	rPatch := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: "0-9"}}, []byte("0123456789"))
	if rPatch.StatusCode != 202 {
		t.Fatalf("expected 202, got %d", rPatch.StatusCode)
	}
	// Tampered PUT digest -> 400 AND staging file deleted!
	rFail := doReq(t, addr, "PUT", loc+"?digest=sha256:"+strings.Repeat("ab", 32), nil, nil)
	if rFail.StatusCode != 400 {
		t.Fatalf("expected 400 on digest mismatch, got %d", rFail.StatusCode)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "uploads"))
	if len(ents) != 0 {
		t.Fatalf("expected 0 leaked staging files in uploads/, got %d", len(ents))
	}
}
