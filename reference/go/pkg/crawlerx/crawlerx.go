package crawlerx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = logx.LevelInfo
	_, _ = globx.CompileGlob("*")
	_, _ = regexx.Compile("^/", false)
}

// Config configures a bounded-concurrency polite crawl.
type Config struct {
	Seed           string
	MaxConcurrency int
	MaxQueue       int
	DefaultDelayMs int64
	MaxPages       int
	StateDir       string
	Resume         bool
	RequestTimeout time.Duration
	OnStatus       func(fetched, inFlight, queued int)
}

// Edge represents a directed link from From to To.
type Edge struct {
	From string
	To   string
}

// CrawlResult holds the canonically sorted crawl graph and counters.
type CrawlResult struct {
	Seed               string
	Nodes              []string
	Edges              []Edge
	FetchedCount       int
	SkippedRobotsCount int
	Interrupted        bool
}

// ToJSON encodes r into canonical JSON.
func (r *CrawlResult) ToJSON() ([]byte, error) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("seed", jsonx.StringVal(r.Seed))
	nodesArr := make([]*jsonx.Value, len(r.Nodes))
	for i, n := range r.Nodes {
		nodesArr[i] = jsonx.StringVal(n)
	}
	obj.ObjSet("nodes", jsonx.ArrayVal(nodesArr))
	edgesArr := make([]*jsonx.Value, len(r.Edges))
	for i, e := range r.Edges {
		eo := jsonx.ObjectVal()
		eo.ObjSet("from", jsonx.StringVal(e.From))
		eo.ObjSet("to", jsonx.StringVal(e.To))
		edgesArr[i] = eo
	}
	obj.ObjSet("edges", jsonx.ArrayVal(edgesArr))
	obj.ObjSet("fetched_count", jsonx.IntVal(int64(r.FetchedCount)))
	obj.ObjSet("skipped_robots_count", jsonx.IntVal(int64(r.SkippedRobotsCount)))
	return jsonx.EncodeCanonicalJCS(obj)
}

// ToDOT encodes r as deterministic Graphviz DOT output.
func (r *CrawlResult) ToDOT() string {
	var b strings.Builder
	b.WriteString("digraph crawl {\n")
	for _, n := range r.Nodes {
		b.WriteString("  \"")
		b.WriteString(escapeDOT(n))
		b.WriteString("\";\n")
	}
	for _, e := range r.Edges {
		b.WriteString("  \"")
		b.WriteString(escapeDOT(e.From))
		b.WriteString("\" -> \"")
		b.WriteString(escapeDOT(e.To))
		b.WriteString("\";\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func escapeDOT(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

type robotsRule struct {
	allow  bool
	prefix string
}

// RobotsPolicy represents parsed robots.txt directives for one host.
type RobotsPolicy struct {
	rules      []robotsRule
	crawlDelay time.Duration
}

// ParseRobots parses robots.txt bytes, preferring User-agent: wypn-crawler over *.
func ParseRobots(raw []byte) *RobotsPolicy {
	type group struct {
		agents []string
		rules  []robotsRule
		delay  time.Duration
		hasDel bool
	}

	var groups []group
	var cur *group
	inRules := false

	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		if hash := strings.IndexByte(line, '#'); hash >= 0 {
			line = line[:hash]
		}
		line = coreio.TrimASCIIWhitespace(line)
		if line == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		field := coreio.ToLowerASCII(coreio.TrimASCIIWhitespace(line[:colon]))
		val := coreio.TrimASCIIWhitespace(line[colon+1:])

		switch field {
		case "user-agent":
			if cur == nil || inRules {
				groups = append(groups, group{})
				cur = &groups[len(groups)-1]
				inRules = false
			}
			cur.agents = append(cur.agents, coreio.ToLowerASCII(val))
		case "allow":
			if cur != nil {
				inRules = true
				if val != "" {
					cur.rules = append(cur.rules, robotsRule{allow: true, prefix: val})
				}
			}
		case "disallow":
			if cur != nil {
				inRules = true
				if val != "" {
					cur.rules = append(cur.rules, robotsRule{allow: false, prefix: val})
				}
			}
		case "crawl-delay":
			if cur != nil {
				inRules = true
				if f, err := strconv.ParseFloat(val, 64); err == nil && f >= 0 {
					cur.delay = time.Duration(f * float64(time.Second))
					cur.hasDel = true
				}
			}
		}
	}

	var specific, wildcard *group
	for i := range groups {
		g := &groups[i]
		for _, a := range g.agents {
			if a == "wypn-crawler" {
				specific = g
			} else if a == "*" && wildcard == nil {
				wildcard = g
			}
		}
	}

	chosen := wildcard
	if specific != nil {
		chosen = specific
	}
	if chosen == nil {
		return &RobotsPolicy{}
	}
	return &RobotsPolicy{
		rules:      chosen.rules,
		crawlDelay: chosen.delay,
	}
}

func matchRobotsPattern(path, pattern string) bool {
	if pattern == "" {
		return false
	}
	if !strings.ContainsAny(pattern, "*$") {
		return strings.HasPrefix(path, pattern)
	}
	anchoredEnd := strings.HasSuffix(pattern, "$")
	if anchoredEnd {
		pattern = pattern[:len(pattern)-1]
	}
	parts := strings.Split(pattern, "*")
	pos := 0
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 && !strings.HasPrefix(path, part) {
			return false
		}
		idx := strings.Index(path[pos:], part)
		if idx < 0 {
			return false
		}
		if i == 0 && idx != 0 {
			return false
		}
		pos += idx + len(part)
	}
	if anchoredEnd && !strings.HasSuffix(path, parts[len(parts)-1]) {
		return false
	}
	return true
}

// Allowed reports whether path is permitted by this policy.
// Longest matching pattern wins; ties favor Allow over Disallow.
func (p *RobotsPolicy) Allowed(path string) bool {
	if p == nil || len(p.rules) == 0 {
		return true
	}
	if path == "" {
		path = "/"
	}
	bestLen := -1
	bestAllow := true
	for _, r := range p.rules {
		if !matchRobotsPattern(path, r.prefix) {
			continue
		}
		l := len(r.prefix)
		if l > bestLen || (l == bestLen && r.allow && !bestAllow) {
			bestLen = l
			bestAllow = r.allow
		}
	}
	return bestAllow
}

// CrawlDelay returns the parsed Crawl-delay duration.
func (p *RobotsPolicy) CrawlDelay() time.Duration {
	if p == nil {
		return 0
	}
	return p.crawlDelay
}

// NormalizeURL resolves rawRef against baseURL per RFC 3986 and normalizes HTTP URLs.
func NormalizeURL(baseURL, rawRef string) (string, error) {
	rawRef = coreio.TrimASCIIWhitespace(rawRef)
	if rawRef == "" {
		return "", errors.New("empty reference")
	}
	ref, err := pathurl.ParseURL(rawRef)
	if err != nil {
		return "", err
	}
	var resolved pathurl.URL
	if baseURL != "" {
		base, berr := pathurl.ParseURL(baseURL)
		if berr != nil {
			return "", berr
		}
		resolved, err = pathurl.ResolveURL(base, ref)
		if err != nil {
			return "", err
		}
	} else {
		resolved = ref
		resolved.Path = pathurl.RemoveDotSegments(resolved.Path)
	}
	resolved.Scheme = coreio.ToLowerASCII(resolved.Scheme)
	if resolved.Scheme != "http" || !resolved.HasAuthority || resolved.Host == "" {
		return "", errors.New("unsupported non-http URL")
	}
	resolved.Host = coreio.ToLowerASCII(resolved.Host)
	if resolved.Port == "80" {
		resolved.Port = ""
	}
	if resolved.Path == "" {
		resolved.Path = "/"
	}
	resolved.HasFragment = false
	resolved.Fragment = ""
	if resolved.HasQuery && resolved.Query == "" {
		resolved.HasQuery = false
	}
	return pathurl.FormatURL(resolved), nil
}

func hostKeyOf(normURL string) (hostKey, pathWithQuery string, ok bool) {
	u, err := pathurl.ParseURL(normURL)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return "", "", false
	}
	port := u.Port
	if port == "" {
		port = "80"
	}
	hk := u.Scheme + "://" + u.Host
	if port != "80" {
		hk += ":" + port
	}
	pq := u.Path
	if pq == "" {
		pq = "/"
	}
	if u.HasQuery && u.Query != "" {
		pq += "?" + u.Query
	}
	return hk, pq, true
}

func unescapeBasicHTML(s string) string {
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&#38;", "&")
	s = strings.ReplaceAll(s, "&#x26;", "&")
	return s
}

// ExtractLinks extracts and normalizes all <a href=...> and <link href=...> URLs from htmlBytes.
func ExtractLinks(baseURL string, htmlBytes []byte) []string {
	s := string(htmlBytes)
	n := len(s)
	seen := mapx.NewStringMap[bool]()
	var out []string

	i := 0
	for i < n {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			break
		}
		pos := i + lt
		if pos+4 <= n && s[pos:pos+4] == "<!--" {
			endC := strings.Index(s[pos+4:], "-->")
			if endC < 0 {
				break
			}
			i = pos + 4 + endC + 3
			continue
		}
		gt := findTagEnd(s, pos+1)
		if gt < 0 {
			break
		}
		tagBody := s[pos+1 : gt]
		i = gt + 1

		tagBodyTrim := coreio.TrimASCIIWhitespace(tagBody)
		if tagBodyTrim == "" || tagBodyTrim[0] == '/' || tagBodyTrim[0] == '!' || tagBodyTrim[0] == '?' {
			continue
		}
		sp := 0
		for sp < len(tagBodyTrim) && !isHTMLWS(tagBodyTrim[sp]) && tagBodyTrim[sp] != '/' {
			sp++
		}
		tagName := coreio.ToLowerASCII(tagBodyTrim[:sp])
		if tagName == "script" || tagName == "style" {
			closeTag := "</" + tagName
			remLow := coreio.ToLowerASCII(s[i:])
			if ci := strings.Index(remLow, closeTag); ci >= 0 {
				if cgt := strings.IndexByte(s[i+ci:], '>'); cgt >= 0 {
					i = i + ci + cgt + 1
				}
			}
			continue
		}
		if tagName != "a" && tagName != "link" {
			continue
		}
		href, ok := extractHrefAttr(tagBodyTrim[sp:])
		if !ok {
			continue
		}
		href = unescapeBasicHTML(coreio.TrimASCIIWhitespace(href))
		norm, err := NormalizeURL(baseURL, href)
		if err != nil {
			continue
		}
		if !seen.Has(norm) {
			seen.Put(norm, true)
			out = append(out, norm)
		}
	}
	return out
}

func isHTMLWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f'
}

func findTagEnd(s string, start int) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func extractHrefAttr(attrs string) (string, bool) {
	i := 0
	n := len(attrs)
	for i < n {
		for i < n && (isHTMLWS(attrs[i]) || attrs[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && !isHTMLWS(attrs[i]) && attrs[i] != '=' && attrs[i] != '/' {
			i++
		}
		name := coreio.ToLowerASCII(attrs[nameStart:i])
		for i < n && isHTMLWS(attrs[i]) {
			i++
		}
		val := ""
		hasVal := false
		if i < n && attrs[i] == '=' {
			i++
			for i < n && isHTMLWS(attrs[i]) {
				i++
			}
			if i < n && (attrs[i] == '"' || attrs[i] == '\'') {
				q := attrs[i]
				i++
				vs := i
				for i < n && attrs[i] != q {
					i++
				}
				val = attrs[vs:i]
				if i < n {
					i++
				}
				hasVal = true
			} else {
				vs := i
				for i < n && !isHTMLWS(attrs[i]) {
					i++
				}
				val = attrs[vs:i]
				hasVal = true
			}
		}
		if name == "href" && hasVal {
			return val, true
		}
	}
	return "", false
}

type fetchOutcome struct {
	reqURL   string
	finalURL string
	status   int
	links    []string
	err      error
}

// fetchPageWithFinalURL uses #53 httpclientx with manual redirect resolution to capture finalURL.
func fetchPageWithFinalURL(client *httpclientx.Client, startURL string, robotsCheck func(targetURL string) bool) (finalURL string, status int, body []byte, skippedByRobots bool, err error) {
	cur := startURL
	for hops := 0; hops <= 10; hops++ {
		if hops > 0 && robotsCheck != nil && !robotsCheck(cur) {
			return cur, 0, nil, true, nil
		}
		var buf bytes.Buffer
		meta, derr := client.DoStream(&httpclientx.Request{
			Method: "GET",
			URL:    cur,
		}, &buf)
		if derr != nil {
			return cur, 0, nil, false, derr
		}
		if meta.StatusCode == 301 || meta.StatusCode == 302 || meta.StatusCode == 303 || meta.StatusCode == 307 || meta.StatusCode == 308 {
			var loc string
			for _, h := range meta.Headers {
				if coreio.ToLowerASCII(h.Name) == "location" {
					loc = h.Value
					break
				}
			}
			if loc != "" {
				if hops == 10 {
					return cur, meta.StatusCode, nil, false, errors.New("too many redirects")
				}
				nextURL, nerr := NormalizeURL(cur, loc)
				if nerr != nil {
					return cur, meta.StatusCode, nil, false, nerr
				}
				cur = nextURL
				continue
			}
		}
		return cur, meta.StatusCode, buf.Bytes(), false, nil
	}
	return cur, 0, nil, false, errors.New("too many redirects")
}

// Crawl executes a deadlock-free bounded-concurrency polite crawl.
func Crawl(ctx context.Context, cfg Config) (*CrawlResult, error) {
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 4
	}
	if cfg.MaxQueue <= 0 {
		cfg.MaxQueue = 1024
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 5 * time.Second
	}
	seedNorm, err := NormalizeURL("", cfg.Seed)
	if err != nil && !cfg.Resume {
		return nil, errors.New("crawlerx: invalid seed URL: " + err.Error())
	}

	var wal *walx.DB
	if cfg.StateDir != "" {
		walDir := filepath.Join(cfg.StateDir, "crawl.wal")
		db, werr := walx.Open(walDir, walx.Options{MaxSegBytes: 4 * 1024 * 1024})
		if werr != nil {
			return nil, werr
		}
		wal = db
		defer wal.Close()
	}

	seen := mapx.NewStringMap[bool]()
	fetched := mapx.NewStringMap[bool]()
	nodes := mapx.NewStringMap[bool]()
	edges := mapx.NewStringMap[bool]()
	robotsMap := mapx.NewStringMap[*RobotsPolicy]()
	hostNextAt := mapx.NewStringMap[time.Time]()
	hostBusy := mapx.NewStringMap[bool]()
	var robotsMu sync.Mutex

	var frontier []string
	var spill []string
	skippedRobots := 0
	var spillSeq uint64
	pendingKeys := mapx.NewStringMap[string]()

	pushFrontier := func(u string) {
		if len(frontier) < cfg.MaxQueue {
			frontier = append(frontier, u)
		} else {
			spill = append(spill, u)
		}
	}

	refillFrontier := func() {
		for len(frontier) < cfg.MaxQueue && len(spill) > 0 {
			frontier = append(frontier, spill[0])
			spill = spill[1:]
		}
	}

	if cfg.Resume && wal != nil {
		if seedBytes, gerr := wal.Get("meta:seed"); gerr == nil && len(seedBytes) > 0 {
			seedNorm = string(seedBytes)
		}
		if skipBytes, gerr := wal.Get("meta:skipped"); gerr == nil {
			if v, ok := coreio.ParseInt64(string(skipBytes)); ok {
				skippedRobots = int(v)
			}
		}
		if doneList, serr := wal.ScanPrefix("done:"); serr == nil {
			for _, ent := range doneList {
				u := strings.TrimPrefix(ent.Key, "done:")
				seen.Put(u, true)
				fetched.Put(u, true)
				if len(ent.Value) > 0 && ent.Value[0] == '1' {
					nodes.Put(u, true)
				}
			}
		}
		if nodeList, serr := wal.ScanPrefix("node:"); serr == nil {
			for _, ent := range nodeList {
				u := strings.TrimPrefix(ent.Key, "node:")
				nodes.Put(u, true)
				seen.Put(u, true)
			}
		}
		if edgeList, serr := wal.ScanPrefix("edge:"); serr == nil {
			for _, ent := range edgeList {
				ek := strings.TrimPrefix(ent.Key, "edge:")
				edges.Put(ek, true)
			}
		}
		if pendList, serr := wal.ScanPrefix("pending:"); serr == nil {
			for _, ent := range pendList {
				u := string(ent.Value)
				if u != "" && !fetched.Has(u) && !seen.Has(u) {
					seen.Put(u, true)
					pendingKeys.Put(u, ent.Key)
					pushFrontier(u)
				} else if u != "" && !fetched.Has(u) {
					pendingKeys.Put(u, ent.Key)
					pushFrontier(u)
				}
			}
		}
	}

	if !cfg.Resume {
		seen.Put(seedNorm, true)
		pushFrontier(seedNorm)
		if wal != nil {
			_ = wal.Put("meta:seed", []byte(seedNorm), false)
			k := "pending:00000000"
			pendingKeys.Put(seedNorm, k)
			_ = wal.Put(k, []byte(seedNorm), true)
		}
	} else if seedNorm != "" && !seen.Has(seedNorm) {
		seen.Put(seedNorm, true)
		pushFrontier(seedNorm)
	}

	client := httpclientx.NewClient(httpclientx.ClientOpts{
		Timeout:      cfg.RequestTimeout,
		MaxRedirects: 10,
	})
	defer client.CloseIdleConnections()

	getOrFetchRobots := func(hk string) *RobotsPolicy {
		robotsMu.Lock()
		pol, ok := robotsMap.Get(hk)
		robotsMu.Unlock()
		if ok {
			return pol
		}
		var buf bytes.Buffer
		meta, err := client.DoStream(&httpclientx.Request{
			Method: "GET",
			URL:    hk + "/robots.txt",
		}, &buf)
		if err != nil || meta.StatusCode < 200 || meta.StatusCode >= 300 {
			pol = &RobotsPolicy{}
		} else {
			pol = ParseRobots(buf.Bytes())
		}
		robotsMu.Lock()
		robotsMap.Put(hk, pol)
		robotsMu.Unlock()
		return pol
	}

	doneCh := make(chan fetchOutcome, cfg.MaxConcurrency*2+8)
	inFlight := 0
	stopping := false
	interrupted := false

	popReady := func(now time.Time, take bool) (url string, found bool, earliestWait time.Duration) {
		for idx, cand := range frontier {
			hk, _, ok := hostKeyOf(cand)
			if !ok {
				if take {
					frontier = append(frontier[:idx], frontier[idx+1:]...)
					refillFrontier()
				}
				return cand, true, 0
			}
			if hostBusy.Has(hk) {
				continue
			}
			if nextAt, has := hostNextAt.Get(hk); has && now.Before(nextAt) {
				d := nextAt.Sub(now)
				if earliestWait == 0 || d < earliestWait {
					earliestWait = d
				}
				continue
			}
			if take {
				frontier = append(frontier[:idx], frontier[idx+1:]...)
				refillFrontier()
			}
			return cand, true, 0
		}
		return "", false, earliestWait
	}

	reportStatus := func() {
		if cfg.OnStatus != nil {
			cfg.OnStatus(fetched.Len(), inFlight, len(frontier)+len(spill))
		}
	}

	for {
		if ctx != nil && ctx.Err() != nil {
			stopping = true
			interrupted = true
		}

		for !stopping && inFlight < cfg.MaxConcurrency {
			if cfg.MaxPages > 0 && fetched.Len()+inFlight >= cfg.MaxPages {
				break
			}
			now := time.Now()
			cand, found, _ := popReady(now, true)
			if !found {
				break
			}
			if fetched.Has(cand) {
				continue
			}

			hk, pq, ok := hostKeyOf(cand)
			if !ok {
				fetched.Put(cand, true)
				continue
			}

			pol := getOrFetchRobots(hk)
			if !pol.Allowed(pq) {
				skippedRobots++
				fetched.Put(cand, true)
				if wal != nil {
					if pk, hasPK := pendingKeys.Delete(cand); hasPK {
						_ = wal.Delete(pk, false)
					}
					_ = wal.Put("done:"+cand, []byte("0"), false)
					_ = wal.Put("meta:skipped", []byte(coreio.FormatIntDecimal(int64(skippedRobots))), false)
				}
				continue
			}

			delay := pol.CrawlDelay()
			defDelay := time.Duration(cfg.DefaultDelayMs) * time.Millisecond
			if defDelay > delay {
				delay = defDelay
			}
			if delay > 0 {
				// Reserve the host until the actual fetch finishes. Starting a timer at dispatch
				// can be too early when the worker has not yet started its HTTP request.
				hostBusy.Put(hk, true)
			}

			inFlight++
			reportStatus()
			target := cand
			go func() {
				finalU, st, body, skipped, err := fetchPageWithFinalURL(client, target, func(redirURL string) bool {
					rhk, rpq, ok := hostKeyOf(redirURL)
					if !ok {
						return false
					}
					rpol := getOrFetchRobots(rhk)
					return rpol.Allowed(rpq)
				})
				var links []string
				if err == nil && !skipped && st >= 200 && st < 300 {
					links = ExtractLinks(finalU, body)
				}
				if skipped {
					doneCh <- fetchOutcome{reqURL: target, finalURL: finalU, status: 451, err: errors.New("robots_redirect_skip")}
					return
				}
				doneCh <- fetchOutcome{reqURL: target, finalURL: finalU, status: st, links: links, err: err}
			}()
		}

		if inFlight == 0 && (stopping || len(frontier) == 0 || (cfg.MaxPages > 0 && fetched.Len() >= cfg.MaxPages)) {
			break
		}

		// Determine wait time if no worker is running or frontier has host-cooled URLs
		var waitTimer *time.Timer
		var timerC <-chan time.Time
		if !stopping && inFlight < cfg.MaxConcurrency && len(frontier) > 0 && (cfg.MaxPages == 0 || fetched.Len()+inFlight < cfg.MaxPages) {
			_, ready, waitDur := popReady(time.Now(), false)
			if ready {
				continue
			}
			if waitDur > 0 {
				waitTimer = time.NewTimer(waitDur)
				timerC = waitTimer.C
			}
		}

		var ctxDone <-chan struct{}
		if ctx != nil && !stopping {
			ctxDone = ctx.Done()
		}

		select {
		case res := <-doneCh:
			if waitTimer != nil {
				waitTimer.Stop()
			}
			inFlight--
			if hk, _, ok := hostKeyOf(res.reqURL); ok && hostBusy.Has(hk) {
				hostBusy.Delete(hk)
				pol := getOrFetchRobots(hk)
				delay := pol.CrawlDelay()
				if d := time.Duration(cfg.DefaultDelayMs) * time.Millisecond; d > delay {
					delay = d
				}
				hostNextAt.Put(hk, time.Now().Add(delay))
			}
			fetched.Put(res.reqURL, true)
			if res.status == 451 && res.err != nil && res.err.Error() == "robots_redirect_skip" {
				skippedRobots++
				if wal != nil {
					if pk, hasPK := pendingKeys.Delete(res.reqURL); hasPK {
						_ = wal.Delete(pk, false)
					}
					_ = wal.Put("done:"+res.reqURL, []byte("0"), false)
					_ = wal.Put("meta:skipped", []byte(coreio.FormatIntDecimal(int64(skippedRobots))), false)
				}
				reportStatus()
				continue
			}

			okPage := res.err == nil && res.status >= 200 && res.status < 400
			if okPage {
				nodes.Put(res.reqURL, true)
				if res.finalURL != "" && res.finalURL != res.reqURL {
					nodes.Put(res.finalURL, true)
				}
			}
			if wal != nil {
				if pk, hasPK := pendingKeys.Delete(res.reqURL); hasPK {
					_ = wal.Delete(pk, false)
				}
				flag := []byte("0")
				if okPage {
					flag = []byte("1")
				}
				_ = wal.Put("done:"+res.reqURL, flag, false)
				if okPage && res.finalURL != "" && res.finalURL != res.reqURL {
					_ = wal.Put("node:"+res.finalURL, []byte("1"), false)
				}
			}

			fromNode := res.reqURL
			if res.finalURL != "" {
				fromNode = res.finalURL
			}
			for _, link := range res.links {
				lhk, lpq, lok := hostKeyOf(link)
				if lok {
					if pol, hasPol := robotsMap.Get(lhk); hasPol && !pol.Allowed(lpq) {
						if !seen.Has(link) {
							seen.Put(link, true)
							fetched.Put(link, true)
							skippedRobots++
							if wal != nil {
								_ = wal.Put("done:"+link, []byte("0"), false)
								_ = wal.Put("meta:skipped", []byte(coreio.FormatIntDecimal(int64(skippedRobots))), false)
							}
						}
						continue
					}
				}
				ek := fromNode + "\x00" + link
				if !edges.Has(ek) {
					edges.Put(ek, true)
					if wal != nil {
						_ = wal.Put("edge:"+ek, []byte("1"), false)
					}
				}
				if !seen.Has(link) {
					seen.Put(link, true)
					pushFrontier(link)
					if wal != nil {
						spillSeq++
						pk := "pending:" + coreio.FormatUintDecimal(spillSeq)
						pendingKeys.Put(link, pk)
						_ = wal.Put(pk, []byte(link), false)
					}
				}
			}
			reportStatus()

		case <-timerC:
			// Wake up to dispatch cooled-down host URLs.

		case <-ctxDone:
			if waitTimer != nil {
				waitTimer.Stop()
			}
			stopping = true
			interrupted = true
		}
	}

	if wal != nil {
		_ = wal.Sync()
	}

	// Build canonically sorted nodes and edges (excluding skipped/unvisited target edges if target was skipped)
	nodeList := make([]string, 0, nodes.Len())
	nodes.ForEach(func(k string, _ bool) {
		nodeList = append(nodeList, k)
	})
	sortx.SortStable(nodeList, coreio.CompareStrings)

	edgeList := make([]Edge, 0, edges.Len())
	edges.ForEach(func(k string, _ bool) {
		sep := strings.IndexByte(k, 0)
		if sep > 0 {
			from := k[:sep]
			to := k[sep+1:]
			// Exclude edges pointing to robots-disallowed URLs
			if lhk, lpq, ok := hostKeyOf(to); ok {
				if pol, hasPol := robotsMap.Get(lhk); hasPol && !pol.Allowed(lpq) {
					return
				}
			}
			edgeList = append(edgeList, Edge{From: from, To: to})
		}
	})
	sortx.SortStable(edgeList, func(a, b Edge) int {
		if c := coreio.CompareStrings(a.From, b.From); c != 0 {
			return c
		}
		return coreio.CompareStrings(a.To, b.To)
	})

	return &CrawlResult{
		Seed:               seedNorm,
		Nodes:              nodeList,
		Edges:              edgeList,
		FetchedCount:       len(nodeList),
		SkippedRobotsCount: skippedRobots,
		Interrupted:        interrupted,
	}, nil
}

// CLI runs the polite-crawler command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: polite-crawler <crawl|serve> [flags]\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "crawl":
		return cliCrawl(rest, stdin, stdout, stderr)
	case "serve":
		return cliServe(rest, stdin, stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "polite-crawler: unknown subcommand: "+sub+"\n")
		return 2
	}
}

func cliCrawl(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg := Config{
		MaxConcurrency: 4,
		MaxQueue:       1024,
	}
	format := "json"
	outPath := ""
	gracefulEOF := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--seed":
			i++
			if i >= len(args) {
				return 2
			}
			cfg.Seed = args[i]
		case "--max-concurrency":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "polite-crawler: invalid --max-concurrency\n")
				return 2
			}
			cfg.MaxConcurrency = int(v)
		case "--max-queue":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "polite-crawler: invalid --max-queue\n")
				return 2
			}
			cfg.MaxQueue = int(v)
		case "--default-delay-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "polite-crawler: invalid --default-delay-ms\n")
				return 2
			}
			cfg.DefaultDelayMs = v
		case "--max-pages":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "polite-crawler: invalid --max-pages\n")
				return 2
			}
			cfg.MaxPages = int(v)
		case "--state-dir":
			i++
			if i >= len(args) {
				return 2
			}
			cfg.StateDir = args[i]
		case "--resume":
			cfg.Resume = true
		case "--graceful-eof":
			gracefulEOF = true
		case "--format":
			i++
			if i >= len(args) {
				return 2
			}
			format = args[i]
			if format != "json" && format != "dot" {
				_, _ = io.WriteString(stderr, "polite-crawler: invalid --format\n")
				return 2
			}
		case "--out":
			i++
			if i >= len(args) {
				return 2
			}
			outPath = args[i]
		default:
			_, _ = io.WriteString(stderr, "polite-crawler: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if cfg.Seed == "" && !cfg.Resume {
		_, _ = io.WriteString(stderr, "polite-crawler: --seed is required\n")
		return 2
	}
	if cfg.Resume && cfg.StateDir == "" {
		_, _ = io.WriteString(stderr, "polite-crawler: --resume requires --state-dir\n")
		return 2
	}
	if cfg.Seed != "" {
		if _, err := NormalizeURL("", cfg.Seed); err != nil {
			_, _ = io.WriteString(stderr, "polite-crawler: invalid --seed URL\n")
			return 2
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	if gracefulEOF && stdin != nil {
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			cancel()
		}()
	}

	res, err := Crawl(ctx, cfg)
	if err != nil {
		_, _ = io.WriteString(stderr, "polite-crawler: "+err.Error()+"\n")
		return 1
	}

	var outBytes []byte
	if format == "dot" {
		outBytes = []byte(res.ToDOT())
	} else {
		outBytes, err = res.ToJSON()
		if err != nil {
			_, _ = io.WriteString(stderr, "polite-crawler: "+err.Error()+"\n")
			return 1
		}
		outBytes = append(outBytes, '\n')
	}

	if outPath != "" {
		if err := os.WriteFile(outPath, outBytes, 0o644); err != nil {
			_, _ = io.WriteString(stderr, "polite-crawler: "+err.Error()+"\n")
			return 1
		}
	} else {
		_, _ = stdout.Write(outBytes)
	}
	return 0
}

func cliServe(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	stateDir := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				return 2
			}
			listenAddr = args[i]
		case "--state-dir":
			i++
			if i >= len(args) {
				return 2
			}
			stateDir = args[i]
		default:
			_, _ = io.WriteString(stderr, "polite-crawler serve: unknown flag: "+args[i]+"\n")
			return 2
		}
	}
	if listenAddr == "" {
		_, _ = io.WriteString(stderr, "polite-crawler serve: --listen required\n")
		return 2
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_, _ = io.WriteString(stderr, "polite-crawler serve: "+err.Error()+"\n")
		return 1
	}

	var fetchedStat, inFlightStat, queuedStat atomic.Int64
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	srv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		if r.Method == "GET" && r.Path == "/status" {
			obj := jsonx.ObjectVal()
			obj.ObjSet("fetched", jsonx.IntVal(fetchedStat.Load()))
			obj.ObjSet("in_flight", jsonx.IntVal(inFlightStat.Load()))
			obj.ObjSet("queued", jsonx.IntVal(queuedStat.Load()))
			b, _ := jsonx.EncodeCanonicalJCS(obj)
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(200, b)
			return
		}
		if r.Method == "POST" && r.Path == "/crawl" {
			v, perr := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
			if perr != nil || v.Kind != jsonx.KindObject {
				w.SetHeader("Content-Type", "application/json")
				_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
				return
			}
			cfg := Config{
				MaxConcurrency: 4,
				MaxQueue:       64,
				StateDir:       stateDir,
				OnStatus: func(f, inf, q int) {
					fetchedStat.Store(int64(f))
					inFlightStat.Store(int64(inf))
					queuedStat.Store(int64(q))
				},
			}
			if sv, ok := v.ObjGet("seed"); ok && sv.Kind == jsonx.KindString {
				cfg.Seed = sv.Str
			}
			if mc, ok := v.ObjGet("max_concurrency"); ok && mc.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseInt64(mc.NumRaw); okN && n >= 1 {
					cfg.MaxConcurrency = int(n)
				}
			}
			if mq, ok := v.ObjGet("max_queue"); ok && mq.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseInt64(mq.NumRaw); okN && n >= 1 {
					cfg.MaxQueue = int(n)
				}
			}
			if dm, ok := v.ObjGet("default_delay_ms"); ok && dm.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseInt64(dm.NumRaw); okN && n >= 0 {
					cfg.DefaultDelayMs = n
				}
			}
			if mp, ok := v.ObjGet("max_pages"); ok && mp.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseInt64(mp.NumRaw); okN && n >= 0 {
					cfg.MaxPages = int(n)
				}
			}
			if rv, ok := v.ObjGet("resume"); ok && rv.Kind == jsonx.KindBool {
				cfg.Resume = rv.Bool
			}
			res, cerr := Crawl(rootCtx, cfg)
			if cerr != nil {
				w.SetHeader("Content-Type", "application/json")
				_ = w.WriteSimple(400, []byte(`{"error":"crawl failed"}`))
				return
			}
			b, _ := res.ToJSON()
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(200, b)
			return
		}
		_ = w.WriteSimple(404, []byte("not found\n"))
	}), http1x.ServerConfig{ReadTimeout: 15 * time.Second})

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		rootCancel()
		srv.Shutdown(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "polite-crawler serve: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
