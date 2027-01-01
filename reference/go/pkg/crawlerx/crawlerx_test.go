package crawlerx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestRobotsAndNormalize(t *testing.T) {
	pol := ParseRobots([]byte(`
User-agent: *
Disallow: /private/
Allow: /private/public.html
Crawl-delay: 0.25
`))
	if pol.Allowed("/index.html") != true {
		t.Fatal("expected /index.html allowed")
	}
	if pol.Allowed("/private/secret.html") != false {
		t.Fatal("expected /private/secret.html disallowed")
	}
	if pol.Allowed("/private/public.html") != true {
		t.Fatal("expected /private/public.html allowed by longest match")
	}
	if pol.CrawlDelay() != 250*time.Millisecond {
		t.Fatalf("delay = %v, want 250ms", pol.CrawlDelay())
	}

	u, err := NormalizeURL("http://Example.COM:80/dir/sub/page.html", "../other.html?a=1#frag")
	if err != nil || u != "http://example.com/dir/other.html?a=1" {
		t.Fatalf("NormalizeURL = (%q, %v)", u, err)
	}
}

func TestCrawlCyclicAndRobotsAndResume(t *testing.T) {
	var secretHits atomic.Int64
	var pageAHits atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /private/\nAllow: /private/ok.html\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="/a">A</a><a href="/private/secret">S</a><a href="mailto:x@y.z">M</a>`))
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		pageAHits.Add(1)
		_, _ = w.Write([]byte(`<a href="/b#sec">B</a><a href="/">Home</a>`))
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="/a">A</a><a href="/private/ok.html">OK</a>`))
	})
	mux.HandleFunc("/private/ok.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="/">Back</a>`))
	})
	mux.HandleFunc("/private/secret", func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		w.WriteHeader(200)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	stateDir := t.TempDir()
	seed := fmt.Sprintf("http://%s/", ln.Addr().String())
	res, err := Crawl(context.Background(), Config{
		Seed:           seed,
		MaxConcurrency: 2,
		MaxQueue:       2,
		StateDir:       stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if secretHits.Load() != 0 {
		t.Fatalf("disallowed path hit %d times", secretHits.Load())
	}
	if res.FetchedCount != 4 || res.SkippedRobotsCount != 1 {
		t.Fatalf("unexpected counts: %+v", res)
	}

	beforeA := pageAHits.Load()
	res2, err := Crawl(context.Background(), Config{
		Seed:     seed,
		StateDir: stateDir,
		Resume:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pageAHits.Load() != beforeA || res2.FetchedCount != 4 {
		t.Fatalf("resume re-fetched pages: before=%d after=%d", beforeA, pageAHits.Load())
	}
}
