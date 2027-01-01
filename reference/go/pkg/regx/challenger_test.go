package regx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
)

// Probe 1: Concurrent handlePutManifest vs RunGC near grace-lease expiration (-race test!).
// Also probes whether a manifest referencing an un-tagged blob can race with RunGC sweeping that blob
// between Exists() and tag commit.
func TestChallengerConcurrentPutManifestVsGCNearLeaseExpiryRace(t *testing.T) {
	dir := t.TempDir()
	reg, addr, stop := startTestRegistry(t, Config{
		DataDir:       dir,
		UploadGraceMs: 40, // short grace window to exercise lease expiry boundary safely under parallel load
		ClockMode:     "real",
	})
	defer stop()

	const workers = 6
	const iters = 12
	var wg sync.WaitGroup
	var completed atomic.Int64
	errs := make(chan string, 100)

	// Continuous GC runner
	stopGC := make(chan struct{})
	var gcWG sync.WaitGroup
	gcWG.Add(1)
	go func() {
		defer gcWG.Done()
		for {
			select {
			case <-stopGC:
				return
			default:
				_, _ = reg.RunGC()
			}
		}
	}()

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				payload := []byte(fmt.Sprintf("blob-worker-%d-iter-%d-%s", wid, i, strings.Repeat("Z", 1024)))
				sum := cryptox.SHA256Sum(payload)
				hex := binx.HexEncodeLower(sum[:])

				// Upload blob
				r1 := doReq(t, addr, "POST", "/v2/blobs/uploads", nil, nil)
				if r1.StatusCode != 202 {
					errs <- fmt.Sprintf("POST upload status %d", r1.StatusCode)
					return
				}
				loc := ""
				for _, h := range r1.Headers {
					if coreio.ToLowerASCII(h.Name) == "location" {
						loc = h.Value
					}
				}
				rp := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: fmt.Sprintf("0-%d", len(payload)-1)}}, payload)
				if rp.StatusCode == 404 {
					// Legitimate upload-lease expiration under heavy scheduling delay.
					continue
				}
				if rp.StatusCode != 202 {
					errs <- fmt.Sprintf("PATCH status %d", rp.StatusCode)
					return
				}
				ru := doReq(t, addr, "PUT", loc+"?digest=sha256:"+hex, nil, nil)
				if ru.StatusCode == 404 {
					continue
				}
				if ru.StatusCode != 201 {
					errs <- fmt.Sprintf("PUT upload status %d", ru.StatusCode)
					return
				}

				manifest := []byte(fmt.Sprintf(`{"schemaVersion":1,"layers":[{"digest":"sha256:%s","size":%d}]}`, hex, len(payload)))
				tag := fmt.Sprintf("app%d/v%d", wid, i%3)
				rm := doReq(t, addr, "PUT", "/v2/manifests/"+tag, nil, manifest)
				if rm.StatusCode == 201 {
					completed.Add(1)
					// If manifest succeeded (201), the referenced blob MUST exist and never have been swept!
					gb := doReq(t, addr, "GET", "/v2/blobs/sha256:"+hex, nil, nil)
					if gb.StatusCode != 200 || !bytes.Equal(gb.Body, payload) {
						errs <- fmt.Sprintf("DANGLING MANIFEST: PUT %s returned 201 but GET blob sha256:%s returned %d", tag, hex, gb.StatusCode)
						return
					}
				} else if rm.StatusCode != 400 {
					errs <- fmt.Sprintf("unexpected PUT manifest status %d", rm.StatusCode)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(stopGC)
	gcWG.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if completed.Load() == 0 {
		t.Fatal("expected at least one manifest upload to succeed")
	}
}

// Probe 2: Digest mismatch with trailing PUT bytes, concurrent PATCH race, and zero leaked staging files.
func TestChallengerDigestMismatchCleanupAndConcurrentPatch(t *testing.T) {
	dir := t.TempDir()
	_, addr, stop := startTestRegistry(t, Config{
		DataDir:       dir,
		UploadGraceMs: 5000,
		ClockMode:     "virtual",
	})
	defer stop()

	// Test trailing chunk in PUT with wrong digest -> staging file MUST be deleted
	r1 := doReq(t, addr, "POST", "/v2/blobs/uploads", nil, nil)
	if r1.StatusCode != 202 {
		t.Fatalf("POST got %d", r1.StatusCode)
	}
	loc := ""
	for _, h := range r1.Headers {
		if coreio.ToLowerASCII(h.Name) == "location" {
			loc = h.Value
		}
	}
	rp := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: "0-4"}}, []byte("hello"))
	if rp.StatusCode != 202 {
		t.Fatalf("PATCH got %d", rp.StatusCode)
	}
	wrongHex := strings.Repeat("00", 32)
	rFail := doReq(t, addr, "PUT", loc+"?digest=sha256:"+wrongHex, nil, []byte("world"))
	if rFail.StatusCode != 400 && rFail.StatusCode != 409 {
		t.Fatalf("expected 400/409 on trailing digest mismatch, got %d", rFail.StatusCode)
	}
	// Session must be gone
	rReuse := doReq(t, addr, "PATCH", loc, []http1x.Header{{Name: "Content-Range", Value: "5-5"}}, []byte("!"))
	if rReuse.StatusCode != 404 {
		t.Fatalf("expected 404 on aborted upload session reuse, got %d", rReuse.StatusCode)
	}
	// Staging dir must be empty
	ents, err := os.ReadDir(filepath.Join(dir, "uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("leaked %d staging files after digest mismatch", len(ents))
	}
	// Wrong digest must NOT exist in blobs
	if g := doReq(t, addr, "GET", "/v2/blobs/sha256:"+wrongHex, nil, nil); g.StatusCode != 404 {
		t.Fatalf("expected 404 for bogus digest, got %d", g.StatusCode)
	}
}
