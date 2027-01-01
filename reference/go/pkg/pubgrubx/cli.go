package pubgrubx

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

var _ = clispec.FlagSpec{}

// CLI executes the pubgrub-pkg command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: pubgrub-pkg <resolve|install|verify|tree> [FLAGS]\n")
		return 2
	}
	switch args[0] {
	case "resolve":
		return cliResolve(args[1:], stdout, stderr)
	case "install":
		return cliInstall(args[1:], stdout, stderr)
	case "verify":
		return cliVerify(args[1:], stdout, stderr)
	case "tree":
		return cliTree(args[1:], stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "pubgrub-pkg: unknown subcommand: "+args[0]+"\n")
		return 2
	}
}

func cliResolve(args []string, stdout, stderr io.Writer) int {
	manifestPath := "pkg.toml"
	indexPath := ""
	regURL := ""
	lockPath := "pkg.lock"
	asJSON := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--manifest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			manifestPath = args[i]
		case "--index":
			if i+1 >= len(args) {
				return 2
			}
			i++
			indexPath = args[i]
		case "--registry":
			if i+1 >= len(args) {
				return 2
			}
			i++
			regURL = args[i]
		case "--lockfile":
			if i+1 >= len(args) {
				return 2
			}
			i++
			lockPath = args[i]
		case "--json":
			asJSON = true
		default:
			_, _ = io.WriteString(stderr, "pubgrub-pkg: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	mRaw, err := os.ReadFile(manifestPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "pubgrub-pkg: "+err.Error()+"\n")
		return 1
	}
	m, err := ParseManifest(mRaw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}

	prov := NewIndexProvider(m, regURL)
	if indexPath != "" {
		idxRaw, err := os.ReadFile(indexPath)
		if err != nil {
			_, _ = io.WriteString(stderr, "pubgrub-pkg: "+err.Error()+"\n")
			return 1
		}
		if err := prov.LoadIndexJSON(idxRaw); err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 1
		}
	}

	res, err := Solve(m.Name, m.Version, prov)
	if err != nil {
		var cp *ConflictProof
		if errors.As(err, &cp) {
			if asJSON {
				o := jsonx.ObjectVal()
				o.ObjSet("ok", jsonx.BoolVal(false))
				rcArr := make([]*jsonx.Value, len(cp.RootCausePackages))
				for i, p := range cp.RootCausePackages {
					rcArr[i] = jsonx.StringVal(p)
				}
				o.ObjSet("root_cause_packages", jsonx.ArrayVal(rcArr))
				dArr := make([]*jsonx.Value, len(cp.Derivation))
				for i, d := range cp.Derivation {
					dArr[i] = jsonx.StringVal(d)
				}
				o.ObjSet("derivation", jsonx.ArrayVal(dArr))
				enc, _ := jsonx.EncodeCompact(o)
				_, _ = stdout.Write(append(enc, '\n'))
			} else {
				_, _ = io.WriteString(stderr, cp.Error()+"\n")
			}
			return 1
		}
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}

	lf := &Lockfile{
		RootName:    m.Name,
		RootVersion: m.Version.String(),
	}
	resObj := jsonx.ObjectVal()
	for _, rp := range res.Packages {
		sha, url := prov.LookupMeta(rp.Name, rp.Version)
		lf.Packages = append(lf.Packages, LockEntry{
			Name:         rp.Name,
			Version:      rp.Version.String(),
			SHA256:       sha,
			TarballURL:   url,
			Dependencies: rp.Deps,
		})
		resObj.ObjSet(rp.Name, jsonx.StringVal(rp.Version.String()))
	}

	if err := os.WriteFile(lockPath, lf.Encode(), 0o644); err != nil {
		_, _ = io.WriteString(stderr, "pubgrubx: write lockfile: "+err.Error()+"\n")
		return 1
	}

	if asJSON {
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		out.ObjSet("resolved", resObj)
		out.ObjSet("conflicts", jsonx.ArrayVal(nil))
		enc, _ := jsonx.EncodeCompact(out)
		_, _ = stdout.Write(append(enc, '\n'))
	} else {
		_, _ = io.WriteString(stdout, "resolved "+m.Name+" ("+m.Version.String()+")\n")
	}
	return 0
}

func cliInstall(args []string, stdout, stderr io.Writer) int {
	manifestPath := "pkg.toml"
	lockPath := "pkg.lock"
	regURL := ""
	cacheDir := ".pubgrub-cache"
	destDir := "vendor"
	frozen := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--manifest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			manifestPath = args[i]
		case "--lockfile":
			if i+1 >= len(args) {
				return 2
			}
			i++
			lockPath = args[i]
		case "--registry":
			if i+1 >= len(args) {
				return 2
			}
			i++
			regURL = args[i]
		case "--cache-dir":
			if i+1 >= len(args) {
				return 2
			}
			i++
			cacheDir = args[i]
		case "--dest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			destDir = args[i]
		case "--frozen":
			frozen = true
		default:
			_, _ = io.WriteString(stderr, "pubgrub-pkg: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	lRaw, err := os.ReadFile(lockPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "pubgrub-pkg: "+err.Error()+"\n")
		return 1
	}
	lf, err := ParseLockfile(lRaw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	if frozen {
		mRaw, err := os.ReadFile(manifestPath)
		if err != nil {
			_, _ = io.WriteString(stderr, "pubgrub-pkg: "+err.Error()+"\n")
			return 1
		}
		m, err := ParseManifest(mRaw)
		if err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 1
		}
		if err := lf.VerifyAgainstManifest(m); err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 1
		}
	}

	if err := InstallPackages(lf, regURL, cacheDir, destDir); err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	_, _ = io.WriteString(stdout, "installed\n")
	return 0
}

func cliVerify(args []string, stdout, stderr io.Writer) int {
	lockPath := "pkg.lock"
	destDir := "vendor"
	cacheDir := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--lockfile":
			if i+1 >= len(args) {
				return 2
			}
			i++
			lockPath = args[i]
		case "--dest":
			if i+1 >= len(args) {
				return 2
			}
			i++
			destDir = args[i]
		case "--cache-dir":
			if i+1 >= len(args) {
				return 2
			}
			i++
			cacheDir = args[i]
		default:
			return 2
		}
	}
	lRaw, err := os.ReadFile(lockPath)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	lf, err := ParseLockfile(lRaw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	for _, p := range lf.Packages {
		pkgDir := filepath.Join(destDir, p.Name)
		st, err := os.Stat(pkgDir)
		if err != nil || !st.IsDir() {
			_, _ = io.WriteString(stderr, "pubgrub-pkg: missing installed package "+p.Name+"\n")
			return 1
		}
		if cacheDir != "" && p.SHA256 != "" {
			want := strings.ToLower(strings.TrimPrefix(p.SHA256, "sha256:"))
			b, err := os.ReadFile(filepath.Join(cacheDir, want+".tar.gz"))
			if err != nil {
				_, _ = io.WriteString(stderr, "pubgrub-pkg: missing cached tarball for "+p.Name+"\n")
				return 1
			}
			sum := cryptox.SHA256Sum(b)
			if binx.HexEncodeLower(sum[:]) != want {
				_, _ = io.WriteString(stderr, "pubgrub-pkg: cache hash mismatch for "+p.Name+"\n")
				return 1
			}
		}
	}
	_, _ = io.WriteString(stdout, "verified\n")
	return 0
}

func cliTree(args []string, stdout, stderr io.Writer) int {
	lockPath := "pkg.lock"
	for i := 0; i < len(args); i++ {
		if args[i] == "--lockfile" && i+1 < len(args) {
			i++
			lockPath = args[i]
		} else {
			return 2
		}
	}
	lRaw, err := os.ReadFile(lockPath)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	lf, err := ParseLockfile(lRaw)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}

	byName := mapx.NewStringMap[LockEntry]()
	for _, p := range lf.Packages {
		byName.Put(p.Name, p)
	}
	_, _ = io.WriteString(stdout, lf.RootName+" "+lf.RootVersion+"\n")

	var printNode func(name string, prefix string, isLast bool, visited *mapx.Map[string, bool])
	printNode = func(name string, prefix string, isLast bool, visited *mapx.Map[string, bool]) {
		e, ok := byName.Get(name)
		if !ok {
			return
		}
		conn := "|-- "
		nextPrefix := prefix + "|   "
		if isLast {
			conn = "`-- "
			nextPrefix = prefix + "    "
		}
		_, seen := visited.Get(name)
		suffix := ""
		if seen {
			suffix = " (*)"
		}
		_, _ = io.WriteString(stdout, prefix+conn+e.Name+" "+e.Version+suffix+"\n")
		if seen {
			return
		}
		visited.Put(name, true)
		deps := make([]string, len(e.Dependencies))
		copy(deps, e.Dependencies)
		sortx.SortStable(deps, strings.Compare)
		for idx, d := range deps {
			printNode(d, nextPrefix, idx == len(deps)-1, visited)
		}
	}

	// Roots are all packages sorted lexicographically (or direct deps if tracked)
	var names []string
	for _, p := range lf.Packages {
		names = append(names, p.Name)
	}
	sortx.SortStable(names, strings.Compare)
	visited := mapx.NewStringMap[bool]()
	for i, n := range names {
		if _, done := visited.Get(n); !done {
			printNode(n, "", i == len(names)-1, visited)
		}
	}
	return 0
}
