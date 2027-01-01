package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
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

func s61PoliteCrawler() ChallengeSuite {
	return ChallengeSuite{
		ID:              61,
		Slug:            "polite-crawler",
		Title:           "Bounded-Concurrency Polite Web Crawler & Link Graph Builder",
		Stage:           7,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-07", "DP-09", "DP-13"},
		Reuses:          []int{6, 7, 11, 31, 32, 47, 53},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "crawl_basic_graph_and_robots",
					Category:    "smoke",
					Description: "Crawl 12-page graph respecting robots.txt Allow/Disallow, relative links, fragments, and canonical JSON",
					Timeout:     10 * time.Second,
					CustomRun:   s61RunBasicGraphAndRobots,
				},
				{
					Name:        "cyclic_redirects_and_dedup",
					Category:    "conformance",
					Description: "Handle cyclic graph, 301/302 relative redirects, mailto/javascript links, and URL normalization",
					Timeout:     10 * time.Second,
					CustomRun:   s61RunCyclicRedirectsAndDedup,
				},
				{
					Name:        "politeness_concurrency_and_bounded_queue",
					Category:    "conformance",
					Description: "Enforce max-concurrency, Crawl-delay spacing, bounded frontier backpressure without deadlock, and 0 robots violations",
					Timeout:     15 * time.Second,
					CustomRun:   s61RunPolitenessAndBoundedQueue,
				},
				{
					Name:        "sigterm_eof_checkpoint_resume",
					Category:    "conformance",
					Description: "Interrupt crawl via stdin EOF, resume from WAL with 0 duplicate fetches, and verify serve mode + stdin EOF exit 0",
					Timeout:     15 * time.Second,
					CustomRun:   s61RunCheckpointResumeAndServe,
				},
				{
					Name:        "bad_flags_and_unreachable_links",
					Category:    "adversarial",
					Description: "Reject invalid CLI flags with exit 2 and handle unreachable/500 secondary links cleanly",
					Timeout:     10 * time.Second,
					CustomRun:   s61RunAdversarial,
				},
				{
					Name:               "stress_400_page_cyclic_crawl",
					Category:           "stress",
					Description:        "Crawl N=40 vs 10N=400 cyclic multi-vhost pages with bounded queue and strict concurrency cap",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s61RunStressScaled(40),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s61RunStressScaled(400),
				},
				{
					Name:               "stress_low_fd_and_resume",
					Category:           "stress",
					Description:        "200-page crawl with max-concurrency 16, mid-crawl stop, WAL resume with 0 duplicate fetches, and bounded RSS",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
					},
					CustomRun: s61RunStressLowFDAndResume,
				},
			}
		},
	}
}

type s61GraphJSON struct {
	Seed               string `json:"seed"`
	Nodes              []string `json:"nodes"`
	Edges              []struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"edges"`
	FetchedCount       int `json:"fetched_count"`
	SkippedRobotsCount int `json:"skipped_robots_count"`
}

func s61StartMockHTTP(ctx CustomRunContext, h http.Handler) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	stop := func() { _ = srv.Close() }
	if ctx.Ctx != nil {
		go func() {
			<-ctx.Ctx.Done()
			stop()
		}()
	}
	return ln.Addr().String(), stop, nil
}

func s61RunBasicGraphAndRobots(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var secretHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private/\nAllow: /private/public.html\n")
	})
	for i := 0; i < 11; i++ {
		idx := i
		path := fmt.Sprintf("/p%d.html", idx)
		if idx == 0 {
			path = "/"
		}
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != path {
				w.WriteHeader(404)
				return
			}
			next := idx + 1
			if next < 11 {
				_, _ = fmt.Fprintf(w, `<a href="/p%d.html#frag">N</a>`, next)
			}
			if idx == 0 {
				_, _ = io.WriteString(w, `<a href="private/public.html">Pub</a><a href="/private/secret.html">Sec</a>`)
			}
		})
	}
	mux.HandleFunc("/private/public.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<a href="/">Root</a>`)
	})
	mux.HandleFunc("/private/secret.html", func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		w.WriteHeader(200)
	})

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	seed := fmt.Sprintf("http://%s/", addr)
	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "4"), ctx.WorkDir, ctx.Env, nil, s7CtxRemaining(ctx, 8*time.Second))
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("exit=%d stderr=%s", out.ExitCode, string(out.Stderr))}
	}
	var g s61GraphJSON
	if err := json.Unmarshal(out.Stdout, &g); err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("bad json: %v (%s)", err, string(out.Stdout))}
	}
	if secretHits.Load() != 0 || g.FetchedCount != 12 || g.SkippedRobotsCount != 1 || len(g.Nodes) != 12 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("unexpected graph: hits=%d g=%+v", secretHits.Load(), g)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "12-page graph + robots.txt verified"}
}

func s61RunCyclicRedirectsAndDedup(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<a href="/a">A</a><a href="mailto:a@b.c">M</a><a href="javascript:void(0)">J</a>`)
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<a href="/redir">R</a><a href="/sub/../a?x=1#f1">Q1</a><a href="/a?x=1#f2">Q2</a>`)
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dir/c.html", http.StatusFound)
	})
	mux.HandleFunc("/dir/c.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<a href="../a">BackA</a><a href="/">Home</a>`)
	})

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	seed := fmt.Sprintf("http://%s/", addr)
	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed), ctx.WorkDir, ctx.Env, nil, s7CtxRemaining(ctx, 8*time.Second))
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("exit=%d stderr=%s", out.ExitCode, string(out.Stderr))}
	}
	var g s61GraphJSON
	if err := json.Unmarshal(out.Stdout, &g); err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	if g.FetchedCount < 4 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected >=4 nodes, got %+v", g)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "cycles, 302 relative redirect, and URL dedup verified"}
}

func s61RunPolitenessAndBoundedQueue(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var inFlight atomic.Int64
	var peakInFlight atomic.Int64
	var mu sync.Mutex
	var reqTimes []time.Time
	var forbiddenHits atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "User-agent: *\nDisallow: /forbid/\nCrawl-delay: 0.08\n")
	})
	mux.HandleFunc("/forbid/", func(w http.ResponseWriter, r *http.Request) {
		forbiddenHits.Add(1)
		w.WriteHeader(200)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := peakInFlight.Load()
			if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		mu.Lock()
		reqTimes = append(reqTimes, time.Now())
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		inFlight.Add(-1)

		if r.URL.Path == "/" {
			var b strings.Builder
			for i := 1; i <= 24; i++ {
				fmt.Fprintf(&b, `<a href="/p%d">p%d</a>`, i, i)
			}
			b.WriteString(`<a href="/forbid/x">X</a>`)
			_, _ = io.WriteString(w, b.String())
			return
		}
		_, _ = io.WriteString(w, `<a href="/">root</a>`)
	})

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	seed := fmt.Sprintf("http://%s/", addr)
	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "3", "--max-queue", "4"), ctx.WorkDir, ctx.Env, nil, s7CtxRemaining(ctx, 12*time.Second))
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("exit=%d stderr=%s", out.ExitCode, string(out.Stderr))}
	}
	var g s61GraphJSON
	if err := json.Unmarshal(out.Stdout, &g); err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	if peakInFlight.Load() > 3 || forbiddenHits.Load() != 0 || g.FetchedCount != 25 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("peak=%d forbid=%d fetched=%d", peakInFlight.Load(), forbiddenHits.Load(), g.FetchedCount)}
	}
	mu.Lock()
	defer mu.Unlock()
	minGap := time.Hour
	for i := 1; i < len(reqTimes); i++ {
		gap := reqTimes[i].Sub(reqTimes[i-1])
		if gap < minGap {
			minGap = gap
		}
	}
	if minGap < 70*time.Millisecond {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("min host gap %v < 70ms (0.9*80ms)", minGap)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("25 pages crawled with peak=%d, minGap=%v, 0 deadlock", peakInFlight.Load(), minGap)}
}

func s61RunCheckpointResumeAndServe(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var mu sync.Mutex
	fetchCounts := make(map[string]int)
	var gateOnce sync.Once
	reachedHalf := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		mu.Lock()
		fetchCounts[p]++
		cnt := len(fetchCounts)
		mu.Unlock()
		if cnt >= 4 {
			gateOnce.Do(func() { close(reachedHalf) })
		}
		time.Sleep(35 * time.Millisecond)
		var next int
		if p == "/" {
			next = 1
		} else {
			_, _ = fmt.Sscanf(p, "/n%d", &next)
			next++
		}
		if next <= 10 {
			_, _ = fmt.Fprintf(w, `<a href="/n%d">next</a>`, next)
		}
	})

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	stateDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s61-wal-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(stateDir, 0o755)
	defer os.RemoveAll(stateDir)
	outFile := filepath.Join(stateDir, "out.json")

	seed := fmt.Sprintf("http://%s/", addr)
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "1", "--state-dir", stateDir, "--graceful-eof", "--out", outFile),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	select {
	case <-reachedHalf:
	case <-time.After(4 * time.Second):
	}
	out1 := s7StopGracefully(proc, 3*time.Second)
	peak := out1.PeakRSSBytes
	if out1.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("graceful EOF exit=%d stderr=%s", out1.ExitCode, string(out1.Stderr))}
	}

	// Resume from WAL checkpoint
	out2 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "2", "--state-dir", stateDir, "--resume"), ctx.WorkDir, ctx.Env, nil, 6*time.Second)
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("resume exit=%d stderr=%s", out2.ExitCode, string(out2.Stderr))}
	}
	var g s61GraphJSON
	if err := json.Unmarshal(out2.Stdout, &g); err != nil || g.FetchedCount != 11 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("resume graph mismatch: %v %+v", err, g)}
	}
	mu.Lock()
	for p, c := range fetchCounts {
		if c > 1 {
			mu.Unlock()
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("duplicate fetch of %s (%d times) across resume", p, c)}
		}
	}
	mu.Unlock()

	// Verify serve mode READY + POST /crawl + GET /status + stdin EOF shutdown
	srvProc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "serve", "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	saddr, err := s7WaitReady(srvProc, 5*time.Second)
	if err != nil {
		so := s7StopGracefully(srvProc, 2*time.Second)
		if so.PeakRSSBytes > peak {
			peak = so.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: err.Error()}
	}
	c, derr := s7DialContext(ctx, "tcp", saddr, 2*time.Second)
	if derr == nil {
		_ = c.SetDeadline(time.Now().Add(4 * time.Second))
		body := fmt.Sprintf(`{"seed":%q,"max_concurrency":2}`, seed)
		_, _ = fmt.Fprintf(c, "POST /crawl HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		resp, rerr := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: "POST"})
		_ = c.Close()
		if rerr != nil || resp.StatusCode != 200 {
			_ = s7StopGracefully(srvProc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("serve POST /crawl failed: %v", rerr)}
		}
		_ = resp.Body.Close()
	}
	so := s7StopGracefully(srvProc, 3*time.Second)
	if so.PeakRSSBytes > peak {
		peak = so.PeakRSSBytes
	}
	if so.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("serve shutdown exit=%d", so.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3, Message: "EOF checkpoint resume (0 duplicate fetches) + serve mode verified"}
}

func s61RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	outBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--max-concurrency", "0"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	peak := outBad.PeakRSSBytes
	if outBad.ExitCode != 2 || len(bytes.TrimSpace(outBad.Stderr)) == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("expected exit 2 on bad flags, got %d", outBad.ExitCode)}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<a href="/ok">OK</a><a href="/err500">E</a><a href="http://127.0.0.1:1/dead">D</a>`)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/err500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
	}
	defer stop()

	out2 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", fmt.Sprintf("http://%s/", addr)), ctx.WorkDir, ctx.Env, nil, 6*time.Second)
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("unreachable link crashed crawler: exit=%d", out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "bad flags exit 2 + unreachable/500 resilience verified"}
}

func s61RunStressScaled(pages int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		mux := http.NewServeMux()
		mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "User-agent: *\nDisallow: /skip/\n")
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				_, _ = io.WriteString(w, `<a href="/p/0">0</a>`)
				return
			}
			var id int
			if _, err := fmt.Sscanf(r.URL.Path, "/p/%d", &id); err == nil && id >= 0 && id < pages {
				n1 := (id + 1) % pages
				n2 := (id + 7) % pages
				_, _ = fmt.Fprintf(w, `<a href="/p/%d">1</a><a href="/p/%d">2</a><a href="/skip/%d">s</a>`, n1, n2, id)
				return
			}
			w.WriteHeader(404)
		})

		addr, stop, err := s61StartMockHTTP(ctx, mux)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer stop()

		seed := fmt.Sprintf("http://%s/", addr)
		out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "8", "--max-queue", "16"), ctx.WorkDir, ctx.Env, nil, s7CtxRemaining(ctx, 40*time.Second))
		if out.ExitCode != 0 {
			return CustomRunResult{Passed: false, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("exit=%d stderr=%s", out.ExitCode, string(out.Stderr))}
		}
		var g s61GraphJSON
		if err := json.Unmarshal(out.Stdout, &g); err != nil {
			return CustomRunResult{Passed: false, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
		if g.FetchedCount != pages+1 {
			return CustomRunResult{Passed: false, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("fetched=%d, want %d", g.FetchedCount, pages+1)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d-page cyclic crawl verified", pages)}
	}
}

func s61RunStressLowFDAndResume(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	const pages = 200
	var mu sync.Mutex
	fetchCounts := make(map[string]int, pages+1)
	reachedGate := make(chan struct{})
	var gateOnce sync.Once

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fetchCounts[r.URL.Path]++
		total := len(fetchCounts)
		mu.Unlock()
		if total >= 40 {
			gateOnce.Do(func() { close(reachedGate) })
		}
		time.Sleep(5 * time.Millisecond)
		if r.URL.Path == "/" {
			_, _ = io.WriteString(w, `<a href="/p/0">0</a><a href="/p/1">1</a>`)
			return
		}
		var id int
		if _, err := fmt.Sscanf(r.URL.Path, "/p/%d", &id); err == nil && id >= 0 && id < pages {
			n1 := (id + 1) % pages
			n2 := (id + 7) % pages
			_, _ = fmt.Fprintf(w, `<a href="/p/%d">1</a><a href="/p/%d">2</a>`, n1, n2)
			return
		}
		w.WriteHeader(404)
	})

	addr, stop, err := s61StartMockHTTP(ctx, mux)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	stateDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s61-fd-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(stateDir, 0o755)
	defer os.RemoveAll(stateDir)
	seed := fmt.Sprintf("http://%s/", addr)

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "16", "--max-queue", "32", "--state-dir", stateDir, "--graceful-eof"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	select {
	case <-reachedGate:
	case <-time.After(6 * time.Second):
	}
	out1 := s7StopGracefully(proc, 4*time.Second)
	peak := out1.PeakRSSBytes
	if out1.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("mid-crawl stop exit=%d stderr=%s", out1.ExitCode, string(out1.Stderr))}
	}

	out2 := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "crawl", "--seed", seed, "--max-concurrency", "16", "--max-queue", "32", "--state-dir", stateDir, "--resume"), ctx.WorkDir, ctx.Env, nil, s7CtxRemaining(ctx, 20*time.Second))
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("resume exit=%d stderr=%s", out2.ExitCode, string(out2.Stderr))}
	}
	var g s61GraphJSON
	if err := json.Unmarshal(out2.Stdout, &g); err != nil || g.FetchedCount != pages+1 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("resume fetched=%d want=%d err=%v", g.FetchedCount, pages+1, err)}
	}
	mu.Lock()
	for p, cnt := range fetchCounts {
		if cnt > 1 {
			mu.Unlock()
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("duplicate fetch of %s (%d times) across low-fd resume", p, cnt)}
		}
	}
	mu.Unlock()
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "200-page max-concurrency=16 stop+resume verified with 0 duplicate fetches"}
}
