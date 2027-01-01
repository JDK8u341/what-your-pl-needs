package hermesx

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// CLI executes the hermetic-build command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: hermetic-build <build|clean|graph> [FLAGS]\n")
		return 2
	}
	switch args[0] {
	case "build":
		return cliBuild(args[1:], stdout, stderr)
	case "clean":
		return cliClean(args[1:], stdout, stderr)
	case "graph":
		return cliGraph(args[1:], stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "hermetic-build: unknown subcommand: "+args[0]+"\n")
		return 2
	}
}

func cliBuild(args []string, stdout, stderr io.Writer) int {
	manifest := "hermes.toml"
	jobs := 4
	remote := ""
	tracePath := ""
	asJSON := false
	var targets []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--manifest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			manifest = args[i]
		case "--jobs":
			if i+1 >= len(args) {
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "hermetic-build: invalid --jobs\n")
				return 2
			}
			jobs = int(v)
		case "--remote-cache":
			if i+1 >= len(args) {
				return 2
			}
			i++
			remote = args[i]
		case "--trace":
			if i+1 >= len(args) {
				return 2
			}
			i++
			tracePath = args[i]
		case "--json":
			asJSON = true
		default:
			if strings.HasPrefix(a, "-") {
				_, _ = io.WriteString(stderr, "hermetic-build: unknown flag: "+a+"\n")
				return 2
			}
			targets = append(targets, a)
		}
	}

	stats, err := RunHermeticBuild(BuildOpts{
		ManifestPath: manifest,
		WorkDir:      filepath.Dir(manifest),
		Jobs:         jobs,
		RemoteCache:  remote,
		TracePath:    tracePath,
		Targets:      targets,
		Stdout:       stdout,
		Stderr:       stderr,
	})
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}

	if asJSON {
		o := jsonx.ObjectVal()
		o.ObjSet("ok", jsonx.BoolVal(stats.OK))
		o.ObjSet("total_targets", jsonx.IntVal(int64(stats.TotalTargets)))
		o.ObjSet("executed_actions", jsonx.IntVal(int64(stats.ExecutedActions)))
		o.ObjSet("local_cache_hits", jsonx.IntVal(int64(stats.LocalCacheHits)))
		o.ObjSet("remote_cache_hits", jsonx.IntVal(int64(stats.RemoteCacheHits)))
		o.ObjSet("early_cutoffs", jsonx.IntVal(int64(stats.EarlyCutoffs)))
		enc, _ := jsonx.EncodeCompact(o)
		_, _ = stdout.Write(append(enc, '\n'))
	}
	return 0
}

func cliClean(args []string, stdout, stderr io.Writer) int {
	manifest := "hermes.toml"
	all := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--manifest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			manifest = args[i]
		case "--all":
			all = true
		default:
			return 2
		}
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	m, err := ParseManifest(raw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	wd := filepath.Dir(manifest)
	for _, t := range m.Targets {
		for _, o := range t.Outputs {
			if safe, err := safeRelPath(o); err == nil {
				_ = os.Remove(filepath.Join(wd, filepath.FromSlash(safe)))
			}
		}
	}
	if all {
		cd := m.CacheDir
		if !filepath.IsAbs(cd) {
			cd = filepath.Join(wd, cd)
		}
		_ = os.RemoveAll(cd)
	}
	_, _ = io.WriteString(stdout, "cleaned\n")
	return 0
}

func cliGraph(args []string, stdout, stderr io.Writer) int {
	manifest := "hermes.toml"
	for i := 0; i < len(args); i++ {
		if args[i] == "--manifest" && i+1 < len(args) {
			i++
			manifest = args[i]
		} else {
			return 2
		}
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	m, err := ParseManifest(raw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	dag, err := NewBuildDAG(m)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	for _, n := range dag.Order {
		_, _ = io.WriteString(stdout, n+"\n")
	}
	return 0
}
