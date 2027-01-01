package hermesx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/buildx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/procx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

var _ = regx.NewBlobStore

// Target describes one build action in hermes.toml.
type Target struct {
	Name    string
	Inputs  []string
	Deps    []string
	Outputs []string
	Cmd     []string
}

// Manifest represents a parsed hermes.toml build manifest.
type Manifest struct {
	CacheDir string
	Targets  []Target
}

// BuildDAG validates and represents the acyclic dependency graph of targets.
type BuildDAG struct {
	Order   []string
	ByName  *mapx.Map[string, Target]
	Graph   *graphx.Graph
}

// BuildOpts configures a hermetic build execution.
type BuildOpts struct {
	ManifestPath string
	WorkDir      string
	Jobs         int
	RemoteCache  string
	TracePath    string
	Targets      []string
	Stdout       io.Writer
	Stderr       io.Writer
}

// BuildStats summarizes execution, cache hits, and early cutoffs.
type BuildStats struct {
	OK              bool
	TotalTargets    int
	ExecutedActions int
	LocalCacheHits  int
	RemoteCacheHits int
	EarlyCutoffs    int
}

// TraceEvent represents a Chrome Trace Event ("ph":"X").
type TraceEvent struct {
	Name string
	Cat  string
	TS   int64
	Dur  int64
	PID  int
	TID  int
}

// ChromeTraceWriter writes Chrome Trace Event JSON arrays.
type ChromeTraceWriter struct {
	Events []TraceEvent
}

func (w *ChromeTraceWriter) WriteFile(path string) error {
	arr := make([]*jsonx.Value, len(w.Events))
	for i, ev := range w.Events {
		o := jsonx.ObjectVal()
		o.ObjSet("name", jsonx.StringVal(ev.Name))
		o.ObjSet("cat", jsonx.StringVal(ev.Cat))
		o.ObjSet("ph", jsonx.StringVal("X"))
		o.ObjSet("ts", jsonx.IntVal(ev.TS))
		o.ObjSet("dur", jsonx.IntVal(ev.Dur))
		o.ObjSet("pid", jsonx.IntVal(int64(ev.PID)))
		o.ObjSet("tid", jsonx.IntVal(int64(ev.TID)))
		arr[i] = o
	}
	enc, err := jsonx.EncodeCompact(jsonx.ArrayVal(arr))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(enc, '\n'), 0o644)
}

func strSliceFromToml(v *tomlx.TomlVal) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	if v.Kind != tomlx.KindArray {
		return nil, errors.New("hermesx: expected TOML string array")
	}
	out := make([]string, len(v.Arr))
	for i, el := range v.Arr {
		if el.Kind != tomlx.KindString {
			return nil, errors.New("hermesx: expected string element in array")
		}
		out[i] = el.Str
	}
	return out, nil
}

// ParseManifest parses hermes.toml via #13 tomlx.
func ParseManifest(data []byte) (*Manifest, error) {
	tbl, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}
	m := &Manifest{CacheDir: ".hermes-cache"}
	if bv, ok := tbl.Entries.Get("build"); ok && bv.Kind == tomlx.KindTable && bv.Table != nil {
		if cd, ok := bv.Table.Entries.Get("cache_dir"); ok && cd.Kind == tomlx.KindString && cd.Str != "" {
			m.CacheDir = cd.Str
		}
	}
	tv, ok := tbl.Entries.Get("target")
	if !ok || tv.Kind != tomlx.KindArrayOfTables {
		return nil, errors.New("hermesx: manifest missing [[target]] entries")
	}
	for _, tn := range tv.TableArr {
		var t Target
		if nv, ok := tn.Entries.Get("name"); ok && nv.Kind == tomlx.KindString {
			t.Name = nv.Str
		}
		if t.Name == "" {
			return nil, errors.New("hermesx: target missing name")
		}
		if iv, ok := tn.Entries.Get("inputs"); ok {
			t.Inputs, err = strSliceFromToml(iv)
			if err != nil {
				return nil, err
			}
		}
		if dv, ok := tn.Entries.Get("deps"); ok {
			t.Deps, err = strSliceFromToml(dv)
			if err != nil {
				return nil, err
			}
		}
		if ov, ok := tn.Entries.Get("outputs"); ok {
			t.Outputs, err = strSliceFromToml(ov)
			if err != nil {
				return nil, err
			}
		}
		if cv, ok := tn.Entries.Get("cmd"); ok {
			t.Cmd, err = strSliceFromToml(cv)
			if err != nil {
				return nil, err
			}
		}
		if len(t.Cmd) == 0 {
			return nil, errors.New("hermesx: target " + t.Name + " missing cmd")
		}
		m.Targets = append(m.Targets, t)
	}
	return m, nil
}

// NewBuildDAG validates target uniqueness and acyclic topological order via #38 graphx.
func NewBuildDAG(m *Manifest) (*BuildDAG, error) {
	byName := mapx.NewStringMap[Target]()
	g := graphx.NewEmptyGraph()
	for _, t := range m.Targets {
		if _, dup := byName.Get(t.Name); dup {
			return nil, errors.New("hermesx: duplicate target " + t.Name)
		}
		byName.Put(t.Name, t)
		_ = g.AddNode(t.Name, 1)
	}
	for _, t := range m.Targets {
		for _, dep := range t.Deps {
			if _, ok := byName.Get(dep); !ok {
				return nil, errors.New("hermesx: unknown dependency " + dep + " in target " + t.Name)
			}
			// Edge: dep -> t.Name
			if err := g.AddEdge(dep, t.Name); err != nil {
				return nil, err
			}
		}
	}
	topo := graphx.KahnTopoSort(g)
	if !topo.IsDAG {
		return nil, errors.New("hermesx: cyclic dependency detected")
	}
	return &BuildDAG{Order: topo.Order, ByName: byName, Graph: g}, nil
}

func safeRelPath(rel string) (string, error) {
	sl := filepath.ToSlash(rel)
	norm, err := pathurl.JailResolve("/ws", sl)
	if err != nil || norm == "/ws" {
		return "", errors.New("hermesx: unsafe relative path: " + rel)
	}
	return norm[len("/ws/"):], nil
}

func hashFileSHA256(path string) (string, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	sum := cryptox.SHA256Sum(raw)
	return binx.HexEncodeLower(sum[:]), raw, nil
}

func copyFile(src, dst string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, raw, 0o644)
}

func collectSubgraph(dag *BuildDAG, requested []string) ([]string, error) {
	if len(requested) == 0 {
		return dag.Order, nil
	}
	need := mapx.NewStringMap[bool]()
	var dfs func(string) error
	dfs = func(name string) error {
		if _, seen := need.Get(name); seen {
			return nil
		}
		t, ok := dag.ByName.Get(name)
		if !ok {
			return errors.New("hermesx: unknown target " + name)
		}
		need.Put(name, true)
		for _, d := range t.Deps {
			if err := dfs(d); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range requested {
		if err := dfs(r); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, n := range dag.Order {
		if _, ok := need.Get(n); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// RunHermeticBuild runs the hermetic DAG build with sandboxing, early cutoff, and optional remote cache.
func RunHermeticBuild(opts BuildOpts) (BuildStats, error) {
	if opts.Jobs <= 0 {
		opts.Jobs = 4
	}
	if cur := runtime.GOMAXPROCS(0); opts.Jobs < cur {
		prev := runtime.GOMAXPROCS(opts.Jobs)
		defer runtime.GOMAXPROCS(prev)
	}
	if opts.ManifestPath == "" {
		opts.ManifestPath = "hermes.toml"
	}
	if opts.WorkDir == "" {
		opts.WorkDir = filepath.Dir(opts.ManifestPath)
	}
	absWork, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return BuildStats{}, err
	}
	raw, err := os.ReadFile(opts.ManifestPath)
	if err != nil {
		return BuildStats{}, err
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return BuildStats{}, err
	}
	dag, err := NewBuildDAG(m)
	if err != nil {
		return BuildStats{}, err
	}
	selected, err := collectSubgraph(dag, opts.Targets)
	if err != nil {
		return BuildStats{}, err
	}

	cacheRoot := m.CacheDir
	if !filepath.IsAbs(cacheRoot) {
		cacheRoot = filepath.Join(absWork, cacheRoot)
	}
	actionsDir := filepath.Join(cacheRoot, "actions")
	blobsDir := filepath.Join(cacheRoot, "blobs")
	if err := os.MkdirAll(actionsDir, 0o755); err != nil {
		return BuildStats{}, err
	}
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		return BuildStats{}, err
	}

	selectedSet := mapx.NewStringMap[bool]()
	for _, n := range selected {
		selectedSet.Put(n, true)
	}

	inDeg := mapx.NewStringMap[int]()
	revDeps := mapx.NewStringMap[[]string]()
	for _, n := range selected {
		t, _ := dag.ByName.Get(n)
		deg := 0
		for _, d := range t.Deps {
			if _, ok := selectedSet.Get(d); ok {
				deg++
				cur, _ := revDeps.Get(d)
				revDeps.Put(d, append(cur, n))
			}
		}
		inDeg.Put(n, deg)
	}

	var ready []string
	for _, n := range selected {
		if d, _ := inDeg.Get(n); d == 0 {
			ready = append(ready, n)
		}
	}
	sortx.SortStable(ready, strings.Compare)

	var remoteCl *httpclientx.Client
	remoteURL := strings.TrimRight(opts.RemoteCache, "/")
	if remoteURL != "" {
		remoteCl = httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 10 * time.Second, MaxRedirects: 3})
	}

	// Sanitized env: keep only PATH for tool resolution + TZ=UTC + LC_ALL=C.UTF-8.
	sanitizedEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"TZ=UTC",
		"LC_ALL=C.UTF-8",
	}
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		sanitizedEnv = append(sanitizedEnv, "SystemRoot="+sysRoot)
	}

	var mu sync.Mutex
	var logMu sync.Mutex
	executedMap := mapx.NewStringMap[bool]()
	upstreamExec := mapx.NewStringMap[bool]()
	depOutHashes := mapx.NewStringMap[[]string]() // target -> ["path:sha256", ...]
	var stats BuildStats
	stats.TotalTargets = len(selected)
	var seqCounter atomic.Uint64
	buildStart := time.Now()
	var traceEvents []TraceEvent

	type doneMsg struct {
		name     string
		workerID int
		tsUS     int64
		durUS    int64
		outPairs []string
		executed bool
		err      error
	}

	doneCh := make(chan doneMsg, len(selected)+opts.Jobs)
	freeWorkers := make(chan int, opts.Jobs)
	for w := 1; w <= opts.Jobs; w++ {
		freeWorkers <- w
	}

	inFlight := 0
	var firstErr error

	runTarget := func(t Target, workerID int, depPairs []string, upExec bool) doneMsg {
		t0 := time.Now()
		tsUS := t0.Sub(buildStart).Microseconds()

		// Compute deterministic ActionKey
		h := cryptox.NewSHA256()
		h.Update([]byte("TARGET:" + t.Name + "\x00"))
		for _, c := range t.Cmd {
			h.Update([]byte("CMD:" + c + "\x00"))
		}
		for _, ev := range sanitizedEnv {
			h.Update([]byte("ENV:" + ev + "\x00"))
		}
		sortedIn := append([]string(nil), t.Inputs...)
		sortx.SortStable(sortedIn, strings.Compare)
		for _, inRel := range sortedIn {
			safe, serr := safeRelPath(inRel)
			if serr != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: serr}
			}
			fhash, _, ferr := hashFileSHA256(filepath.Join(absWork, filepath.FromSlash(safe)))
			if ferr != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: ferr}
			}
			h.Update([]byte("IN:" + safe + ":" + fhash + "\x00"))
		}
		sortedDepPairs := append([]string(nil), depPairs...)
		sortx.SortStable(sortedDepPairs, strings.Compare)
		for _, dp := range sortedDepPairs {
			h.Update([]byte("DEP:" + dp + "\x00"))
		}
		sum := h.Final()
		actionKey := binx.HexEncodeLower(sum[:])

		// 1. Check local CAS cache
		actFile := filepath.Join(actionsDir, actionKey+".json")
		if actRaw, err := os.ReadFile(actFile); err == nil {
			if outPairs, ok := restoreFromActionJSON(actRaw, blobsDir, absWork); ok {
				mu.Lock()
				stats.LocalCacheHits++
				if upExec {
					stats.EarlyCutoffs++
				}
				mu.Unlock()
				return doneMsg{
					name: t.Name, workerID: workerID, tsUS: tsUS,
					durUS: time.Since(t0).Microseconds(), outPairs: outPairs,
				}
			}
		}

		// 2. Check remote cache
		if remoteCl != nil {
			if outPairs, ok := tryFetchRemote(remoteCl, remoteURL, actionKey, actionsDir, blobsDir, absWork); ok {
				mu.Lock()
				stats.RemoteCacheHits++
				if upExec {
					stats.EarlyCutoffs++
				}
				mu.Unlock()
				return doneMsg{
					name: t.Name, workerID: workerID, tsUS: tsUS,
					durUS: time.Since(t0).Microseconds(), outPairs: outPairs,
				}
			}
		}

		// 3. Cache miss -> Hermetic Sandbox Execution
		sbID := seqCounter.Add(1)
		sbDir, err := os.MkdirTemp("", "hermes-sb-"+strconv.FormatUint(sbID, 10)+"-")
		if err != nil {
			return doneMsg{name: t.Name, workerID: workerID, err: err}
		}
		defer func() { _ = os.RemoveAll(sbDir) }()

		for _, inRel := range t.Inputs {
			safe, _ := safeRelPath(inRel)
			src := filepath.Join(absWork, filepath.FromSlash(safe))
			dst := filepath.Join(sbDir, filepath.FromSlash(safe))
			if err := copyFile(src, dst); err != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: err}
			}
		}
		for _, depName := range t.Deps {
			dt, _ := dag.ByName.Get(depName)
			for _, outRel := range dt.Outputs {
				safe, serr := safeRelPath(outRel)
				if serr != nil {
					return doneMsg{name: t.Name, workerID: workerID, err: serr}
				}
				src := filepath.Join(absWork, filepath.FromSlash(safe))
				dst := filepath.Join(sbDir, filepath.FromSlash(safe))
				if err := copyFile(src, dst); err != nil {
					return doneMsg{name: t.Name, workerID: workerID, err: err}
				}
			}
		}
		for _, outRel := range t.Outputs {
			safe, serr := safeRelPath(outRel)
			if serr != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: serr}
			}
			_ = os.MkdirAll(filepath.Dir(filepath.Join(sbDir, filepath.FromSlash(safe))), 0o755)
		}

		cmdCopy := append([]string(nil), t.Cmd...)
		if !filepath.IsAbs(cmdCopy[0]) {
			if resolvedExe, rerr := buildx.ResolveExecutable(cmdCopy[0], absWork); rerr == nil {
				cmdCopy[0] = resolvedExe
			}
		}

		rep, serr := procx.Supervise(procx.SuperviseSpec{
			Cmd:           cmdCopy,
			Cwd:           sbDir,
			Env:           sanitizedEnv,
			TimeoutMS:     30000,
			CaptureOutput: true,
		})

		// Flush action stdout/stderr atomically (zero interleaving!).
		if len(rep.Stdout) > 0 || len(rep.Stderr) > 0 {
			logMu.Lock()
			if opts.Stdout != nil && len(rep.Stdout) > 0 {
				_, _ = opts.Stdout.Write(rep.Stdout)
			}
			if opts.Stderr != nil && len(rep.Stderr) > 0 {
				_, _ = opts.Stderr.Write(rep.Stderr)
			}
			logMu.Unlock()
		}

		if serr != nil || !rep.OK || rep.ExitCode != 0 {
			return doneMsg{
				name:     t.Name,
				workerID: workerID,
				err:      errors.New("hermesx: action failed for target " + t.Name),
			}
		}

		// Store outputs into CAS and promote to workspace
		var outPairs []string
		outArr := make([]*jsonx.Value, 0, len(t.Outputs))
		for _, outRel := range t.Outputs {
			safe, serr := safeRelPath(outRel)
			if serr != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: serr}
			}
			sbOut := filepath.Join(sbDir, filepath.FromSlash(safe))
			shaHex, outBytes, herr := hashFileSHA256(sbOut)
			if herr != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: errors.New("hermesx: missing declared output " + safe)}
			}
			blobPath := filepath.Join(blobsDir, shaHex)
			if _, stErr := os.Stat(blobPath); stErr != nil {
				_ = os.WriteFile(blobPath, outBytes, 0o644)
			}
			wsOut := filepath.Join(absWork, filepath.FromSlash(safe))
			_ = os.MkdirAll(filepath.Dir(wsOut), 0o755)
			if err := os.WriteFile(wsOut, outBytes, 0o644); err != nil {
				return doneMsg{name: t.Name, workerID: workerID, err: err}
			}
			if remoteCl != nil {
				uploadBlobRemote(remoteCl, remoteURL, shaHex, outBytes)
			}
			outPairs = append(outPairs, safe+":"+shaHex)
			eo := jsonx.ObjectVal()
			eo.ObjSet("path", jsonx.StringVal(safe))
			eo.ObjSet("sha256", jsonx.StringVal(shaHex))
			outArr = append(outArr, eo)
		}

		actObj := jsonx.ObjectVal()
		actObj.ObjSet("outputs", jsonx.ArrayVal(outArr))
		if actBytes, jerr := jsonx.EncodeCompact(actObj); jerr == nil {
			_ = os.WriteFile(actFile, actBytes, 0o644)
			if remoteCl != nil {
				uploadActionRemote(remoteCl, remoteURL, actionKey, actBytes)
			}
		}

		if seqCounter.Load()%4 == 0 {
			runtime.GC()
		}
		mu.Lock()
		stats.ExecutedActions++
		mu.Unlock()
		return doneMsg{
			name: t.Name, workerID: workerID, tsUS: tsUS,
			durUS: time.Since(t0).Microseconds(), outPairs: outPairs, executed: true,
		}
	}

	for len(ready) > 0 || inFlight > 0 {
		for len(ready) > 0 && inFlight < opts.Jobs && firstErr == nil {
			name := ready[0]
			ready = ready[1:]
			t, _ := dag.ByName.Get(name)
			wid := <-freeWorkers

			var depPairs []string
			upExec := false
			mu.Lock()
			for _, d := range t.Deps {
				if ps, ok := depOutHashes.Get(d); ok {
					depPairs = append(depPairs, ps...)
				}
				if ex, ok := executedMap.Get(d); ok && ex {
					upExec = true
				}
				if ue, ok := upstreamExec.Get(d); ok && ue {
					upExec = true
				}
			}
			mu.Unlock()

			inFlight++
			go func(tgt Target, wID int, dp []string, ue bool) {
				doneCh <- runTarget(tgt, wID, dp, ue)
			}(t, wid, depPairs, upExec)
		}

		if inFlight == 0 {
			break
		}
		res := <-doneCh
		inFlight--
		freeWorkers <- res.workerID

		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}

		mu.Lock()
		depOutHashes.Put(res.name, res.outPairs)
		executedMap.Put(res.name, res.executed)
		tObj, _ := dag.ByName.Get(res.name)
		upEx := false
		for _, d := range tObj.Deps {
			if ex, _ := executedMap.Get(d); ex {
				upEx = true
			}
			if ue, _ := upstreamExec.Get(d); ue {
				upEx = true
			}
		}
		upstreamExec.Put(res.name, upEx)
		traceEvents = append(traceEvents, TraceEvent{
			Name: res.name,
			Cat:  "build",
			TS:   res.tsUS,
			Dur:  res.durUS,
			PID:  1,
			TID:  res.workerID,
		})
		mu.Unlock()

		if firstErr == nil {
			children, _ := revDeps.Get(res.name)
			for _, ch := range children {
				d, _ := inDeg.Get(ch)
				d--
				inDeg.Put(ch, d)
				if d == 0 {
					ready = append(ready, ch)
				}
			}
			sortx.SortStable(ready, strings.Compare)
		}
	}

	_ = os.RemoveAll(filepath.Join(absWork, ".hermes-sandboxes"))

	if firstErr != nil {
		return stats, firstErr
	}
	stats.OK = true

	if opts.TracePath != "" {
		tw := &ChromeTraceWriter{Events: traceEvents}
		if err := tw.WriteFile(opts.TracePath); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func restoreFromActionJSON(actRaw []byte, blobsDir, absWork string) ([]string, bool) {
	v, err := jsonx.Parse(actRaw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, false
	}
	outsV, ok := v.ObjGet("outputs")
	if !ok || outsV.Kind != jsonx.KindArray {
		return nil, false
	}
	var pairs []string
	for _, el := range outsV.Arr {
		pv, _ := el.ObjGet("path")
		sv, _ := el.ObjGet("sha256")
		if pv == nil || sv == nil {
			return nil, false
		}
		safeOut, serr := safeRelPath(pv.Str)
		if serr != nil {
			return nil, false
		}
		blobRaw, berr := os.ReadFile(filepath.Join(blobsDir, sv.Str))
		if berr != nil {
			return nil, false
		}
		sum := cryptox.SHA256Sum(blobRaw)
		if binx.HexEncodeLower(sum[:]) != sv.Str {
			return nil, false
		}
		wsOut := filepath.Join(absWork, filepath.FromSlash(safeOut))
		_ = os.MkdirAll(filepath.Dir(wsOut), 0o755)
		if werr := os.WriteFile(wsOut, blobRaw, 0o644); werr != nil {
			return nil, false
		}
		pairs = append(pairs, safeOut+":"+sv.Str)
	}
	return pairs, true
}

func tryFetchRemote(cl *httpclientx.Client, base, actionKey, actionsDir, blobsDir, absWork string) ([]string, bool) {
	resp, err := cl.Do(&httpclientx.Request{Method: "GET", URL: base + "/v1/actions/" + actionKey})
	if err != nil || resp.StatusCode != 200 {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, false
	}
	actRaw, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, false
	}
	v, err := jsonx.Parse(actRaw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, false
	}
	outsV, ok := v.ObjGet("outputs")
	if !ok || outsV.Kind != jsonx.KindArray {
		return nil, false
	}
	for _, el := range outsV.Arr {
		sv, _ := el.ObjGet("sha256")
		if sv == nil {
			return nil, false
		}
		blobPath := filepath.Join(blobsDir, sv.Str)
		if _, stErr := os.Stat(blobPath); stErr == nil {
			continue
		}
		bResp, bErr := cl.Do(&httpclientx.Request{Method: "GET", URL: base + "/v1/blobs/" + sv.Str})
		if bErr != nil || bResp.StatusCode != 200 {
			if bResp != nil && bResp.Body != nil {
				_ = bResp.Body.Close()
			}
			return nil, false
		}
		bData, brErr := io.ReadAll(bResp.Body)
		_ = bResp.Body.Close()
		if brErr != nil {
			return nil, false
		}
		sum := cryptox.SHA256Sum(bData)
		if binx.HexEncodeLower(sum[:]) != sv.Str {
			return nil, false
		}
		_ = os.WriteFile(blobPath, bData, 0o644)
	}
	_ = os.WriteFile(filepath.Join(actionsDir, actionKey+".json"), actRaw, 0o644)
	return restoreFromActionJSON(actRaw, blobsDir, absWork)
}

func uploadBlobRemote(cl *httpclientx.Client, base, sha string, data []byte) {
	resp, err := cl.Do(&httpclientx.Request{
		Method: "PUT",
		URL:    base + "/v1/blobs/" + sha,
		Body:   bytes.Clone(data),
	})
	if err == nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}

func uploadActionRemote(cl *httpclientx.Client, base, key string, data []byte) {
	resp, err := cl.Do(&httpclientx.Request{
		Method: "PUT",
		URL:    base + "/v1/actions/" + key,
		Body:   bytes.Clone(data),
	})
	if err == nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}
