package buildx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/snapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

func init() {
	// Keep explicit DAG link to #12 clispec.
	_ = clispec.FlagSpec{}
}

// SpawnSpec configures a direct argv subprocess invocation.
type SpawnSpec struct {
	Argv   []string
	Cwd    string
	Env    []string // "K=V" entries; nil inherits os.Environ()
	Stdin  []byte
	Stdout io.Writer
	Stderr io.Writer
}

// SpawnResult holds the outcome of RunSubprocess.
type SpawnResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Err      error
}

// ResolveExecutable resolves cmd0 without invoking a shell, handling relative paths against cwd.
func ResolveExecutable(cmd0, cwd string) (string, error) {
	if cmd0 == "" {
		return "", errors.New("buildx: empty executable name")
	}
	hasSep := coreio.IndexByteString(cmd0, '/') >= 0 || coreio.IndexByteString(cmd0, '\\') >= 0
	if hasSep {
		cand := cmd0
		if !filepath.IsAbs(cand) && cwd != "" {
			cand = filepath.Join(cwd, cand)
		}
		p, err := exec.LookPath(cand)
		if err != nil {
			return "", err
		}
		if abs, aerr := filepath.Abs(p); aerr == nil {
			return abs, nil
		}
		return p, nil
	}
	// Check cwd first if a local executable exists there, else PATH.
	if cwd != "" {
		localCand := filepath.Join(cwd, cmd0)
		if p, err := exec.LookPath(localCand); err == nil {
			if abs, aerr := filepath.Abs(p); aerr == nil {
				return abs, nil
			}
			return p, nil
		}
	}
	p, err := exec.LookPath(cmd0)
	if err != nil {
		return "", err
	}
	if abs, aerr := filepath.Abs(p); aerr == nil {
		return abs, nil
	}
	return p, nil
}

// RunSubprocess spawns a direct argv child process without any shell wrapper and reaps it synchronously (DP-07).
func RunSubprocess(spec SpawnSpec) (SpawnResult, error) {
	if len(spec.Argv) == 0 {
		err := errors.New("buildx: empty argv")
		return SpawnResult{ExitCode: 1, Err: err}, err
	}
	exePath, err := ResolveExecutable(spec.Argv[0], spec.Cwd)
	if err != nil {
		return SpawnResult{ExitCode: 127, Err: err}, err
	}

	cmd := exec.Command(exePath, spec.Argv[1:]...)
	if spec.Cwd != "" {
		cmd.Dir = spec.Cwd
	}
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	if len(spec.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(spec.Stdin)
	}
	var outBuf, errBuf bytes.Buffer
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	} else {
		cmd.Stdout = &outBuf
	}
	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	} else {
		cmd.Stderr = &errBuf
	}

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return SpawnResult{
				ExitCode: 1,
				Stdout:   outBuf.Bytes(),
				Stderr:   errBuf.Bytes(),
				Err:      runErr,
			}, runErr
		}
	}
	return SpawnResult{
		ExitCode: exitCode,
		Stdout:   outBuf.Bytes(),
		Stderr:   errBuf.Bytes(),
	}, nil
}

// Target represents one build target in build.toml.
type Target struct {
	Name    string
	Deps    []string
	Inputs  []string
	Outputs []string
	Cmd     []string
	Cwd     string
	Env     []envx.EnvEntry
	Phony   bool
	Default bool
}

// Manifest represents a parsed and validated build.toml.
type Manifest struct {
	Path      string
	Dir       string
	RawSource []byte
	Targets   *mapx.Map[string, Target]
	Order     []string // sorted target names
}

// BuildOpts configures ExecuteBuild.
type BuildOpts struct {
	DryRun    bool
	Explain   bool
	KeepGoing bool
	OutLog    io.Writer
	ErrLog    io.Writer
}

// BuildReport summarizes an ExecuteBuild run.
type BuildReport struct {
	OK       bool
	Executed []string
	Skipped  []string
	Failed   []string
	Reasons  []string // parallel or diagnostic lines
}

// LoadManifest parses and validates build.toml at path.
func LoadManifest(path string) (Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}
	dir := filepath.Dir(absPath)

	tbl, err := tomlx.Parse(raw)
	if err != nil {
		return Manifest{}, errors.New("minibuild: invalid TOML: " + err.Error())
	}

	targetsVal, ok := tbl.Entries.Get("targets")
	if !ok || targetsVal.Kind != tomlx.KindTable || targetsVal.Table == nil {
		return Manifest{}, errors.New("minibuild: manifest must define [targets.<name>] tables")
	}

	targetsMap := mapx.NewStringMap[Target]()
	var names []string
	var parseErr error

	targetsVal.Table.Entries.ForEach(func(name string, tv *tomlx.TomlVal) {
		if parseErr != nil {
			return
		}
		if tv == nil || tv.Kind != tomlx.KindTable || tv.Table == nil {
			parseErr = errors.New("minibuild: target " + name + " must be a TOML table")
			return
		}
		t, err := parseTarget(name, tv.Table)
		if err != nil {
			parseErr = err
			return
		}
		targetsMap.Put(name, t)
		names = append(names, name)
	})
	if parseErr != nil {
		return Manifest{}, parseErr
	}
	if len(names) == 0 {
		return Manifest{}, errors.New("minibuild: manifest defines zero targets")
	}
	sortx.SortStable(names, coreio.CompareStrings)

	// Validate deps & actions statically.
	for _, name := range names {
		t, _ := targetsMap.Get(name)
		for _, dep := range t.Deps {
			if !targetsMap.Has(dep) {
				return Manifest{}, errors.New("minibuild: target " + name + " depends on unknown target " + dep)
			}
		}
		if len(t.Cmd) == 0 && len(t.Deps) == 0 && !t.Phony {
			return Manifest{}, errors.New("minibuild: target " + name + " has empty cmd and no deps")
		}
	}

	return Manifest{
		Path:      absPath,
		Dir:       dir,
		RawSource: raw,
		Targets:   targetsMap,
		Order:     names,
	}, nil
}

func parseStringSlice(t *tomlx.TableNode, key string, targetName string) ([]string, error) {
	v, ok := t.Entries.Get(key)
	if !ok {
		return nil, nil
	}
	if v.Kind != tomlx.KindArray {
		return nil, errors.New("minibuild: target " + targetName + " field " + key + " must be an array")
	}
	out := make([]string, len(v.Arr))
	for i, elem := range v.Arr {
		if elem == nil || elem.Kind != tomlx.KindString {
			return nil, errors.New("minibuild: target " + targetName + " field " + key + " elements must be strings")
		}
		out[i] = elem.Str
	}
	return out, nil
}

func parseTarget(name string, t *tomlx.TableNode) (Target, error) {
	deps, err := parseStringSlice(t, "deps", name)
	if err != nil {
		return Target{}, err
	}
	inputs, err := parseStringSlice(t, "inputs", name)
	if err != nil {
		return Target{}, err
	}
	outputs, err := parseStringSlice(t, "outputs", name)
	if err != nil {
		return Target{}, err
	}
	cmd, err := parseStringSlice(t, "cmd", name)
	if err != nil {
		return Target{}, err
	}

	cwd := "."
	if v, ok := t.Entries.Get("cwd"); ok {
		if v.Kind != tomlx.KindString {
			return Target{}, errors.New("minibuild: target " + name + " field cwd must be string")
		}
		cwd = v.Str
	}

	var envEntries []envx.EnvEntry
	if v, ok := t.Entries.Get("env"); ok {
		if v.Kind != tomlx.KindTable || v.Table == nil {
			return Target{}, errors.New("minibuild: target " + name + " field env must be table")
		}
		var envErr error
		v.Table.Entries.ForEach(func(k string, ev *tomlx.TomlVal) {
			if envErr != nil {
				return
			}
			if ev == nil || ev.Kind != tomlx.KindString {
				envErr = errors.New("minibuild: target " + name + " env." + k + " must be string")
				return
			}
			envEntries = append(envEntries, envx.EnvEntry{Key: k, Value: ev.Str})
		})
		if envErr != nil {
			return Target{}, envErr
		}
		sortx.SortStable(envEntries, func(a, b envx.EnvEntry) int {
			return coreio.CompareStrings(a.Key, b.Key)
		})
	}

	phony := false
	if v, ok := t.Entries.Get("phony"); ok {
		if v.Kind != tomlx.KindBool {
			return Target{}, errors.New("minibuild: target " + name + " field phony must be bool")
		}
		phony = v.Bool
	}
	def := false
	if v, ok := t.Entries.Get("default"); ok {
		if v.Kind != tomlx.KindBool {
			return Target{}, errors.New("minibuild: target " + name + " field default must be bool")
		}
		def = v.Bool
	}

	return Target{
		Name:    name,
		Deps:    deps,
		Inputs:  inputs,
		Outputs: outputs,
		Cmd:     cmd,
		Cwd:     cwd,
		Env:     envEntries,
		Phony:   phony,
		Default: def,
	}, nil
}

func renderCycleDiag(m Manifest, cycle []string) string {
	var msgBuf bytes.Buffer
	msgBuf.WriteString("cyclic target dependency: ")
	for i, c := range cycle {
		if i > 0 {
			msgBuf.WriteString(" -> ")
		}
		msgBuf.WriteString(c)
	}
	msg := msgBuf.String()

	sf, err := diagx.NewSourceFile(filepath.Base(m.Path), m.RawSource)
	if err != nil {
		return "error[MB001]: " + msg + "\n"
	}
	spanStart, spanEnd := 0, 0
	if len(cycle) > 0 {
		needle := []byte("targets." + cycle[0])
		if idx := bytes.Index(m.RawSource, needle); idx >= 0 {
			spanStart = idx
			spanEnd = idx + len(needle)
		}
	}
	if spanEnd == spanStart && len(m.RawSource) > 0 {
		spanEnd = 1
	}
	bundle := &diagx.DiagnosticBundle{
		File: filepath.Base(m.Path),
		Diagnostics: []diagx.Diagnostic{{
			Severity: "error",
			Code:     "MB001",
			Message:  msg,
			Note:     "break the dependency cycle in build.toml before running targets",
			Spans: []diagx.Span{{
				Start:   spanStart,
				End:     spanEnd,
				Label:   "cycle starts here",
				Primary: true,
			}},
		}},
	}
	var out bytes.Buffer
	bw := coreio.NewBufWriter(&out)
	if err := diagx.RenderText(sf, bundle, diagx.TextOptions{Color: false, TabWidth: 4}, bw); err != nil {
		return "error[MB001]: " + msg + "\n"
	}
	return out.String()
}

type cacheRecord struct {
	Fingerprint string
	RecipeHash  string
	InputsHash  string
	Outputs     *mapx.Map[string, string]
}

func loadCache(path string) *mapx.Map[string, cacheRecord] {
	out := mapx.NewStringMap[cacheRecord]()
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	v, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil || v == nil || v.Kind != jsonx.KindObject {
		return out
	}
	v.ObjForEach(func(k string, tv *jsonx.Value) {
		if tv == nil || tv.Kind != jsonx.KindObject {
			return
		}
		fpV, ok1 := tv.ObjGet("fingerprint")
		if !ok1 || fpV.Kind != jsonx.KindString {
			return
		}
		rec := cacheRecord{
			Fingerprint: fpV.Str,
			Outputs:     mapx.NewStringMap[string](),
		}
		if rv, ok := tv.ObjGet("recipe_hash"); ok && rv.Kind == jsonx.KindString {
			rec.RecipeHash = rv.Str
		}
		if iv, ok := tv.ObjGet("inputs_hash"); ok && iv.Kind == jsonx.KindString {
			rec.InputsHash = iv.Str
		}
		if ov, ok := tv.ObjGet("outputs"); ok && ov.Kind == jsonx.KindObject {
			ov.ObjForEach(func(okPath string, oh *jsonx.Value) {
				if oh != nil && oh.Kind == jsonx.KindString {
					rec.Outputs.Put(okPath, oh.Str)
				}
			})
		}
		out.Put(k, rec)
	})
	return out
}

func saveCache(path string, cache *mapx.Map[string, cacheRecord]) error {
	root := jsonx.ObjectVal()
	entries := cache.Entries()
	sortx.SortStable(entries, func(a, b mapx.Entry[string, cacheRecord]) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	for _, e := range entries {
		rec := e.Value
		to := jsonx.ObjectVal()
		to.ObjSet("fingerprint", jsonx.StringVal(rec.Fingerprint))
		to.ObjSet("recipe_hash", jsonx.StringVal(rec.RecipeHash))
		to.ObjSet("inputs_hash", jsonx.StringVal(rec.InputsHash))
		outs := jsonx.ObjectVal()
		if rec.Outputs != nil {
			outEntries := rec.Outputs.Entries()
			sortx.SortStable(outEntries, func(a, b mapx.Entry[string, string]) int {
				return coreio.CompareStrings(a.Key, b.Key)
			})
			for _, oe := range outEntries {
				outs.ObjSet(oe.Key, jsonx.StringVal(oe.Value))
			}
		}
		to.ObjSet("outputs", outs)
		root.ObjSet(e.Key, to)
	}
	encoded, err := jsonx.EncodeCanonicalJCS(root)
	if err != nil {
		return err
	}
	return snapx.WriteFileAtomic(path, append(encoded, '\n'))
}

func hasGlobMeta(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] == '*' || p[i] == '?' || p[i] == '[' {
			return true
		}
	}
	return false
}

func expandTargetEnv(baseEnv []string, overrides []envx.EnvEntry) ([]string, []envx.EnvEntry, error) {
	ov := envx.OverlayEnv(baseEnv, nil)
	expanded := make([]envx.EnvEntry, len(overrides))
	for i, e := range overrides {
		var out bytes.Buffer
		br := coreio.NewBufReader(bytes.NewReader([]byte(e.Value)))
		bw := coreio.NewBufWriter(&out)
		if err := envx.ExpandTemplate(br, bw, ov.Lookup, false); err != nil {
			return nil, nil, err
		}
		expanded[i] = envx.EnvEntry{Key: e.Key, Value: out.String()}
	}
	mergedMap := mapx.NewStringMap[string]()
	for _, raw := range baseEnv {
		eq := coreio.IndexByteString(raw, '=')
		if eq > 0 {
			mergedMap.Put(raw[:eq], raw[eq+1:])
		}
	}
	for _, e := range expanded {
		mergedMap.Put(e.Key, e.Value)
	}
	pairs := mergedMap.Entries()
	sortx.SortStable(pairs, func(a, b mapx.Entry[string, string]) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	envList := make([]string, len(pairs))
	for i, p := range pairs {
		envList[i] = p.Key + "=" + p.Value
	}
	return envList, expanded, nil
}

func resolveInputs(manifestDir string, patterns []string, allFiles []walkx.Entry) ([]string, error) {
	seen := mapx.NewStringMap[bool]()
	var rels []string

	for _, pat := range patterns {
		normPat := walkx.NormalizeDisplayPath(pat)
		if hasGlobMeta(normPat) {
			g, err := globx.CompileGlob(normPat)
			if err != nil {
				return nil, err
			}
			for _, f := range allFiles {
				if f.Kind == walkx.KindFile && g.Match(f.RelPath) {
					if !seen.Has(f.RelPath) {
						seen.Put(f.RelPath, true)
						rels = append(rels, f.RelPath)
					}
				}
			}
		} else {
			full := filepath.Join(manifestDir, filepath.FromSlash(normPat))
			info, err := os.Stat(full)
			if err != nil || info.IsDir() {
				return nil, errors.New("minibuild: missing input file: " + normPat)
			}
			if !seen.Has(normPat) {
				seen.Put(normPat, true)
				rels = append(rels, normPat)
			}
		}
	}
	sortx.SortStable(rels, coreio.CompareStrings)
	return rels, nil
}

func hashTargetRecipe(t Target, expEnv []envx.EnvEntry) string {
	h := cryptox.NewSHA256()
	h.Update([]byte("cmd:"))
	for _, c := range t.Cmd {
		h.Update([]byte(c))
		h.Update([]byte{0})
	}
	h.Update([]byte("env:"))
	for _, e := range expEnv {
		h.Update([]byte(e.Key))
		h.Update([]byte{'='})
		h.Update([]byte(e.Value))
		h.Update([]byte{0})
	}
	h.Update([]byte("cwd:"))
	h.Update([]byte(t.Cwd))
	sum := h.Final()
	return binx.HexEncodeLower(sum[:])
}

func hashTargetInputsAndDeps(manifestDir string, inputRels []string, deps []string, depFPs *mapx.Map[string, string]) (string, error) {
	h := cryptox.NewSHA256()
	h.Update([]byte("inputs:"))
	for _, rel := range inputRels {
		full := filepath.Join(manifestDir, filepath.FromSlash(rel))
		_, digest, err := snapx.HashFileStreaming(full)
		if err != nil {
			return "", err
		}
		h.Update([]byte(rel))
		h.Update([]byte{0})
		h.Update([]byte(digest))
		h.Update([]byte{0})
	}
	sortedDeps := append([]string(nil), deps...)
	sortx.SortStable(sortedDeps, coreio.CompareStrings)
	h.Update([]byte("deps:"))
	for _, d := range sortedDeps {
		fp, _ := depFPs.Get(d)
		h.Update([]byte(d))
		h.Update([]byte{0})
		h.Update([]byte(fp))
		h.Update([]byte{0})
	}
	sum := h.Final()
	return binx.HexEncodeLower(sum[:]), nil
}

func combineFingerprint(recipeHash, inputsHash string) string {
	h := cryptox.NewSHA256()
	h.Update([]byte(recipeHash))
	h.Update([]byte{0})
	h.Update([]byte(inputsHash))
	sum := h.Final()
	return binx.HexEncodeLower(sum[:])
}

func verifyAndHashOutputs(manifestDir string, outputs []string, cachedOutputs *mapx.Map[string, string]) (bool, *mapx.Map[string, string]) {
	newMap := mapx.NewStringMap[string]()
	allMatch := true
	for _, outRel := range outputs {
		norm := walkx.NormalizeDisplayPath(outRel)
		full := filepath.Join(manifestDir, filepath.FromSlash(norm))
		_, digest, err := snapx.HashFileStreaming(full)
		if err != nil {
			return false, nil
		}
		newMap.Put(norm, digest)
		if cachedOutputs != nil {
			prev, ok := cachedOutputs.Get(norm)
			if !ok || prev != digest {
				allMatch = false
			}
		} else {
			allMatch = false
		}
	}
	return allMatch, newMap
}

// ExecuteBuild validates the build DAG statically, computes fingerprints, and executes dirty targets sequentially.
func ExecuteBuild(m Manifest, requested []string, opts BuildOpts) (BuildReport, error) {
	rep := BuildReport{
		Executed: make([]string, 0),
		Skipped:  make([]string, 0),
		Failed:   make([]string, 0),
	}

	g := graphx.NewEmptyGraph()
	for _, name := range m.Order {
		if err := g.AddNode(name, 1); err != nil {
			return rep, err
		}
	}
	for _, name := range m.Order {
		t, _ := m.Targets.Get(name)
		for _, dep := range t.Deps {
			if err := g.AddEdge(dep, name); err != nil {
				return rep, err
			}
		}
	}

	topo := g.KahnTopoSort()
	if !topo.IsDAG {
		diag := renderCycleDiag(m, topo.Cycle)
		if opts.ErrLog != nil {
			_, _ = io.WriteString(opts.ErrLog, diag)
		}
		return rep, errors.New("minibuild: cyclic dependency graph")
	}

	// Determine roots.
	roots := append([]string(nil), requested...)
	if len(roots) == 0 {
		for _, name := range m.Order {
			t, _ := m.Targets.Get(name)
			if t.Default {
				roots = append(roots, name)
			}
		}
		if len(roots) == 0 {
			roots = append(roots, m.Order...)
		}
	}
	for _, r := range roots {
		if !m.Targets.Has(r) {
			return rep, errors.New("minibuild: unknown target: " + r)
		}
	}

	// Reverse reachable subgraph.
	needed := mapx.NewStringMap[bool]()
	queue := append([]string(nil), roots...)
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		if needed.Has(cur) {
			continue
		}
		needed.Put(cur, true)
		t, _ := m.Targets.Get(cur)
		for _, d := range t.Deps {
			if !needed.Has(d) {
				queue = append(queue, d)
			}
		}
	}

	plan := make([]string, 0, needed.Len())
	for _, name := range topo.Order {
		if needed.Has(name) {
			plan = append(plan, name)
		}
	}

	cachePath := filepath.Join(m.Dir, ".minibuild-cache.json")
	cache := loadCache(cachePath)

	dirtySet := mapx.NewStringMap[bool]()
	failedSet := mapx.NewStringMap[bool]()
	depFPs := mapx.NewStringMap[string]()
	baseEnv := os.Environ()

	// Walk directory lazily when needed for globs; refresh after a target executes.
	var cachedWalkFiles []walkx.Entry
	walkDirty := true
	getFiles := func() ([]walkx.Entry, error) {
		if !walkDirty {
			return cachedWalkFiles, nil
		}
		wr, err := walkx.Walk(m.Dir, walkx.WalkOptions{
			MaxDepth:      -1,
			IncludeHidden: true,
			NoIgnore:      true,
			Types:         []walkx.EntryKind{walkx.KindFile},
		})
		if err != nil {
			return nil, err
		}
		cachedWalkFiles = wr.Entries
		walkDirty = false
		return cachedWalkFiles, nil
	}

	hasGlobInputs := func(inputs []string) bool {
		for _, in := range inputs {
			if hasGlobMeta(in) {
				return true
			}
		}
		return false
	}

	emitDecision := func(verb, name, reason string) {
		line := verb + " " + name
		if opts.Explain {
			line += " (" + reason + ")"
		}
		rep.Reasons = append(rep.Reasons, line)
		if opts.OutLog != nil {
			_, _ = io.WriteString(opts.OutLog, line+"\n")
		}
	}

	for _, tName := range plan {
		t, _ := m.Targets.Get(tName)

		upstreamFailed := false
		for _, d := range t.Deps {
			if failedSet.Has(d) {
				upstreamFailed = true
				break
			}
		}
		if upstreamFailed {
			failedSet.Put(tName, true)
			rep.Failed = append(rep.Failed, tName)
			continue
		}

		anyDepDirty := false
		for _, d := range t.Deps {
			if dirtySet.Has(d) {
				anyDepDirty = true
				break
			}
		}

		envList, expEnv, err := expandTargetEnv(baseEnv, t.Env)
		if err != nil {
			failedSet.Put(tName, true)
			rep.Failed = append(rep.Failed, tName)
			if opts.ErrLog != nil {
				_, _ = io.WriteString(opts.ErrLog, "minibuild: env expansion for "+tName+": "+err.Error()+"\n")
			}
			if !opts.KeepGoing {
				return rep, err
			}
			continue
		}

		recipeHash := hashTargetRecipe(t, expEnv)
		var inputsHash string
		var fp string
		reason := "up_to_date"

		if t.Phony {
			reason = "phony"
		} else if anyDepDirty {
			reason = "dep_dirty"
		}

		if !(opts.DryRun && (t.Phony || anyDepDirty)) {
			var files []walkx.Entry
			if hasGlobInputs(t.Inputs) {
				files, err = getFiles()
				if err != nil {
					failedSet.Put(tName, true)
					rep.Failed = append(rep.Failed, tName)
					if !opts.KeepGoing {
						return rep, err
					}
					continue
				}
			}
			inRels, rerr := resolveInputs(m.Dir, t.Inputs, files)
			if rerr != nil {
				failedSet.Put(tName, true)
				rep.Failed = append(rep.Failed, tName)
				if opts.ErrLog != nil {
					_, _ = io.WriteString(opts.ErrLog, rerr.Error()+"\n")
				}
				if !opts.KeepGoing {
					return rep, rerr
				}
				continue
			}
			inputsHash, err = hashTargetInputsAndDeps(m.Dir, inRels, t.Deps, depFPs)
			if err != nil {
				failedSet.Put(tName, true)
				rep.Failed = append(rep.Failed, tName)
				if opts.ErrLog != nil {
					_, _ = io.WriteString(opts.ErrLog, err.Error()+"\n")
				}
				if !opts.KeepGoing {
					return rep, err
				}
				continue
			}
			fp = combineFingerprint(recipeHash, inputsHash)

			if reason == "up_to_date" {
				rec, hasRec := cache.Get(tName)
				if !hasRec {
					reason = "inputs_changed"
				} else if rec.Fingerprint != fp {
					if rec.RecipeHash != recipeHash {
						reason = "recipe_changed"
					} else {
						reason = "inputs_changed"
					}
				} else if len(t.Outputs) > 0 {
					okOut, _ := verifyAndHashOutputs(m.Dir, t.Outputs, rec.Outputs)
					if !okOut {
						reason = "missing_output"
					}
				}
			}
		} else {
			// DryRun with dirty upstream or phony: deterministic placeholder fp for downstream dry-run propagation.
			fp = combineFingerprint(recipeHash, "dry_run_dirty_"+tName)
		}

		if reason == "up_to_date" {
			rep.Skipped = append(rep.Skipped, tName)
			depFPs.Put(tName, fp)
			if opts.DryRun || opts.Explain {
				emitDecision("SKIP", tName, reason)
			}
			continue
		}

		if opts.DryRun {
			dirtySet.Put(tName, true)
			rep.Executed = append(rep.Executed, tName)
			depFPs.Put(tName, fp)
			emitDecision("RUN", tName, reason)
			continue
		}

		if opts.Explain {
			emitDecision("RUN", tName, reason)
		}

		if len(t.Cmd) > 0 {
			targetCwd := m.Dir
			if t.Cwd != "" && t.Cwd != "." {
				if filepath.IsAbs(t.Cwd) {
					targetCwd = t.Cwd
				} else {
					targetCwd = filepath.Join(m.Dir, filepath.FromSlash(t.Cwd))
				}
			}
			sres, serr := RunSubprocess(SpawnSpec{
				Argv:   t.Cmd,
				Cwd:    targetCwd,
				Env:    envList,
				Stdout: opts.OutLog,
				Stderr: opts.ErrLog,
			})
			if serr != nil || sres.ExitCode != 0 {
				failedSet.Put(tName, true)
				rep.Failed = append(rep.Failed, tName)
				if opts.ErrLog != nil {
					if serr != nil {
						_, _ = io.WriteString(opts.ErrLog, "minibuild: target "+tName+" failed: "+serr.Error()+"\n")
					} else {
						_, _ = io.WriteString(opts.ErrLog, "minibuild: target "+tName+" exited with code "+coreio.FormatIntDecimal(int64(sres.ExitCode))+"\n")
					}
				}
				_ = saveCache(cachePath, cache)
				if !opts.KeepGoing {
					return rep, errors.New("minibuild: target failed: " + tName)
				}
				continue
			}
			walkDirty = true
		}

		_, outHashes := verifyAndHashOutputs(m.Dir, t.Outputs, nil)
		if !t.Phony {
			cache.Put(tName, cacheRecord{
				Fingerprint: fp,
				RecipeHash:  recipeHash,
				InputsHash:  inputsHash,
				Outputs:     outHashes,
			})
			_ = saveCache(cachePath, cache)
		}
		dirtySet.Put(tName, true)
		rep.Executed = append(rep.Executed, tName)
		depFPs.Put(tName, fp)
	}

	rep.OK = len(rep.Failed) == 0
	if !rep.OK {
		return rep, errors.New("minibuild: one or more targets failed")
	}
	return rep, nil
}

// ToJSON converts BuildReport into a canonical jsonx.Value.
func (r BuildReport) ToJSON() *jsonx.Value {
	toArr := func(items []string) *jsonx.Value {
		arr := make([]*jsonx.Value, len(items))
		for i, s := range items {
			arr[i] = jsonx.StringVal(s)
		}
		return jsonx.ArrayVal(arr)
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("ok", jsonx.BoolVal(r.OK))
	obj.ObjSet("executed", toArr(r.Executed))
	obj.ObjSet("skipped", toArr(r.Skipped))
	obj.ObjSet("failed", toArr(r.Failed))
	return obj
}
