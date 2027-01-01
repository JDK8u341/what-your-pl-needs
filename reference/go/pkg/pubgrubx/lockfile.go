package pubgrubx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

var _ = regx.NewBlobStore

// ManifestDep is a declared dependency in pkg.toml.
type ManifestDep struct {
	Name       string
	Constraint string
	Set        VersionSet
}

// Manifest represents pkg.toml.
type Manifest struct {
	Name    string
	Version SemVer
	Deps    []ManifestDep
}

// ParseManifest parses a pkg.toml file via #13 tomlx.
func ParseManifest(data []byte) (*Manifest, error) {
	tbl, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}
	pkgVal, ok := tbl.Entries.Get("package")
	if !ok || pkgVal.Kind != tomlx.KindTable || pkgVal.Table == nil {
		return nil, errors.New("pubgrubx: pkg.toml missing [package] table")
	}
	pkgTbl := pkgVal.Table
	nameV, ok := pkgTbl.Entries.Get("name")
	if !ok || nameV.Kind != tomlx.KindString || nameV.Str == "" {
		return nil, errors.New("pubgrubx: pkg.toml missing package.name")
	}
	verV, ok := pkgTbl.Entries.Get("version")
	if !ok || verV.Kind != tomlx.KindString {
		return nil, errors.New("pubgrubx: pkg.toml missing package.version")
	}
	sv, err := ParseSemVer(verV.Str)
	if err != nil {
		return nil, err
	}

	var deps []ManifestDep
	if depVal, ok := tbl.Entries.Get("dependencies"); ok && depVal.Kind == tomlx.KindTable && depVal.Table != nil {
		var keys []string
		depVal.Table.Entries.ForEach(func(k string, _ *tomlx.TomlVal) { keys = append(keys, k) })
		sortx.SortStable(keys, strings.Compare)
		for _, k := range keys {
			ch, _ := depVal.Table.Entries.Get(k)
			if ch == nil || ch.Kind != tomlx.KindString {
				return nil, errors.New("pubgrubx: invalid dependency constraint for " + k)
			}
			vs, err := ParseConstraint(ch.Str)
			if err != nil {
				return nil, err
			}
			deps = append(deps, ManifestDep{Name: k, Constraint: ch.Str, Set: vs})
		}
	}
	return &Manifest{Name: nameV.Str, Version: sv, Deps: deps}, nil
}

// LockEntry represents a single locked package in pkg.lock.
type LockEntry struct {
	Name         string
	Version      string
	SHA256       string
	TarballURL   string
	Dependencies []string
}

// Lockfile represents a deterministic pkg.lock file.
type Lockfile struct {
	RootName    string
	RootVersion string
	Packages    []LockEntry
}

// Encode serializes Lockfile deterministically sorted by package name.
func (l *Lockfile) Encode() []byte {
	pkgs := make([]LockEntry, len(l.Packages))
	copy(pkgs, l.Packages)
	sortx.SortStable(pkgs, func(a, b LockEntry) int { return strings.Compare(a.Name, b.Name) })

	var sb strings.Builder
	sb.WriteString("[root]\n")
	sb.WriteString("name = " + tomlx.FormatKey(l.RootName) + "\n")
	sb.WriteString("version = " + tomlx.FormatKey(l.RootVersion) + "\n")
	// Use quoted strings cleanly:
	sb.Reset()
	rootTbl := tomlx.NewTable(tomlx.OriginRoot)
	meta := tomlx.NewTable(tomlx.OriginExplicit)
	meta.Entries.Put("name", &tomlx.TomlVal{Kind: tomlx.KindString, Str: l.RootName})
	meta.Entries.Put("version", &tomlx.TomlVal{Kind: tomlx.KindString, Str: l.RootVersion})
	rootTbl.Entries.Put("root", &tomlx.TomlVal{Kind: tomlx.KindTable, Table: meta})
	sb.Write(tomlx.Encode(rootTbl))

	for _, p := range pkgs {
		pt := tomlx.NewTable(tomlx.OriginRoot)
		pt.Entries.Put("name", &tomlx.TomlVal{Kind: tomlx.KindString, Str: p.Name})
		pt.Entries.Put("version", &tomlx.TomlVal{Kind: tomlx.KindString, Str: p.Version})
		pt.Entries.Put("sha256", &tomlx.TomlVal{Kind: tomlx.KindString, Str: p.SHA256})
		if p.TarballURL != "" {
			pt.Entries.Put("url", &tomlx.TomlVal{Kind: tomlx.KindString, Str: p.TarballURL})
		}
		deps := make([]string, len(p.Dependencies))
		copy(deps, p.Dependencies)
		sortx.SortStable(deps, strings.Compare)
		depArr := make([]*tomlx.TomlVal, len(deps))
		for i, d := range deps {
			depArr[i] = &tomlx.TomlVal{Kind: tomlx.KindString, Str: d}
		}
		pt.Entries.Put("dependencies", &tomlx.TomlVal{Kind: tomlx.KindArray, Arr: depArr})
		sb.WriteString("\n[[package]]\n")
		sb.Write(tomlx.Encode(pt))
	}
	return []byte(sb.String())
}

// ParseLockfile parses a deterministic pkg.lock TOML document.
func ParseLockfile(data []byte) (*Lockfile, error) {
	tbl, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}
	lf := &Lockfile{}
	if rootV, ok := tbl.Entries.Get("root"); ok && rootV.Kind == tomlx.KindTable && rootV.Table != nil {
		if nn, ok := rootV.Table.Entries.Get("name"); ok {
			lf.RootName = nn.Str
		}
		if vn, ok := rootV.Table.Entries.Get("version"); ok {
			lf.RootVersion = vn.Str
		}
	}
	if pkgArr, ok := tbl.Entries.Get("package"); ok {
		var tables []*tomlx.TableNode
		if pkgArr.Kind == tomlx.KindArrayOfTables {
			tables = pkgArr.TableArr
		} else if pkgArr.Kind == tomlx.KindArray {
			for _, el := range pkgArr.Arr {
				if el != nil && el.Kind == tomlx.KindTable && el.Table != nil {
					tables = append(tables, el.Table)
				}
			}
		}
		for _, pt := range tables {
			var e LockEntry
			if n, ok := pt.Entries.Get("name"); ok {
				e.Name = n.Str
			}
			if v, ok := pt.Entries.Get("version"); ok {
				e.Version = v.Str
			}
			if s, ok := pt.Entries.Get("sha256"); ok {
				e.SHA256 = s.Str
			}
			if u, ok := pt.Entries.Get("url"); ok {
				e.TarballURL = u.Str
			}
			if d, ok := pt.Entries.Get("dependencies"); ok && d.Kind == tomlx.KindArray {
				for _, dv := range d.Arr {
					e.Dependencies = append(e.Dependencies, dv.Str)
				}
			}
			if e.Name == "" || e.Version == "" {
				return nil, errors.New("pubgrubx: invalid lockfile entry")
			}
			if _, verr := ParseSemVer(e.Version); verr != nil {
				return nil, verr
			}
			lf.Packages = append(lf.Packages, e)
		}
	}
	return lf, nil
}

// VerifyAgainstManifest verifies that Lockfile satisfies all constraints in Manifest (--frozen).
func (l *Lockfile) VerifyAgainstManifest(m *Manifest) error {
	if m == nil {
		return nil
	}
	if l.RootName != "" && l.RootName != m.Name {
		return errors.New("pubgrubx: lockfile root name mismatch")
	}
	byName := mapx.NewStringMap[SemVer]()
	for _, p := range l.Packages {
		sv, err := ParseSemVer(p.Version)
		if err != nil {
			return err
		}
		byName.Put(p.Name, sv)
	}
	for _, d := range m.Deps {
		sv, ok := byName.Get(d.Name)
		if !ok {
			return errors.New("pubgrubx: lockfile missing manifest dependency " + d.Name)
		}
		if !d.Set.Contains(sv) {
			return errors.New("pubgrubx: lockfile version " + sv.String() + " for " + d.Name + " violates " + d.Constraint)
		}
	}
	return nil
}

type indexVerEntry struct {
	Ver        SemVer
	SHA256     string
	TarballURL string
	Deps       []DepSpec
}

// IndexProvider implements PackageProvider over local JSON index or remote HTTP registry.
type IndexProvider struct {
	Manifest *Manifest
	RegURL   string
	Client   *httpclientx.Client
	Pkgs     *mapx.Map[string, []indexVerEntry]
}

func NewIndexProvider(m *Manifest, regURL string) *IndexProvider {
	return &IndexProvider{
		Manifest: m,
		RegURL:   strings.TrimRight(regURL, "/"),
		Client:   httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 10 * time.Second, MaxRedirects: 5}),
		Pkgs:     mapx.NewStringMap[[]indexVerEntry](),
	}
}

func (p *IndexProvider) LoadIndexJSON(raw []byte) error {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return errors.New("pubgrubx: invalid index JSON")
	}
	if pkgsV, ok := v.ObjGet("packages"); ok && pkgsV != nil && pkgsV.Kind == jsonx.KindObject {
		v = pkgsV
	}
	var parseErr error
	v.ObjForEach(func(pkgName string, versVal *jsonx.Value) {
		if parseErr != nil {
			return
		}
		var entries []indexVerEntry
		switch versVal.Kind {
		case jsonx.KindObject:
			versVal.ObjForEach(func(verStr string, metaVal *jsonx.Value) {
				if parseErr != nil {
					return
				}
				e, err := parseIndexEntry(verStr, metaVal)
				if err != nil {
					parseErr = err
					return
				}
				entries = append(entries, e)
			})
		case jsonx.KindArray:
			for _, item := range versVal.Arr {
				vv, _ := item.ObjGet("version")
				verStr := ""
				if vv != nil {
					verStr = vv.Str
				}
				e, err := parseIndexEntry(verStr, item)
				if err != nil {
					parseErr = err
					return
				}
				entries = append(entries, e)
			}
		}
		sortx.SortStable(entries, func(a, b indexVerEntry) int { return a.Ver.Compare(b.Ver) })
		p.Pkgs.Put(pkgName, entries)
	})
	return parseErr
}

func parseIndexEntry(verStr string, meta *jsonx.Value) (indexVerEntry, error) {
	sv, err := ParseSemVer(verStr)
	if err != nil {
		return indexVerEntry{}, err
	}
	var sha, url string
	var deps []DepSpec
	if meta != nil && meta.Kind == jsonx.KindObject {
		if svV, ok := meta.ObjGet("sha256"); ok {
			sha = strings.TrimPrefix(svV.Str, "sha256:")
		}
		if uv, ok := meta.ObjGet("url"); ok {
			url = uv.Str
		} else if uv, ok := meta.ObjGet("tarball_url"); ok {
			url = uv.Str
		}
		dv, ok := meta.ObjGet("dependencies")
		if !ok || dv.Kind != jsonx.KindObject {
			dv, ok = meta.ObjGet("deps")
		}
		if ok && dv.Kind == jsonx.KindObject {
			dv.ObjForEach(func(dk string, dval *jsonx.Value) {
				vs, cerr := ParseConstraint(dval.Str)
				if cerr != nil {
					err = cerr
					return
				}
				deps = append(deps, DepSpec{Pkg: dk, Set: vs})
			})
			if err != nil {
				return indexVerEntry{}, err
			}
			sortx.SortStable(deps, func(a, b DepSpec) int { return strings.Compare(a.Pkg, b.Pkg) })
		}
	}
	return indexVerEntry{Ver: sv, SHA256: sha, TarballURL: url, Deps: deps}, nil
}

func (p *IndexProvider) ensurePkgLoaded(pkg string) error {
	if _, ok := p.Pkgs.Get(pkg); ok {
		return nil
	}
	if p.RegURL == "" {
		p.Pkgs.Put(pkg, nil)
		return nil
	}
	// Try <RegURL>/v1/index/<pkg>.json, then <RegURL>/index.json
	resp, err := p.Client.Do(&httpclientx.Request{Method: "GET", URL: p.RegURL + "/v1/index/" + pkg + ".json"})
	if err == nil && resp.StatusCode == 200 {
		raw, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr == nil {
			v, perr := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
			if perr == nil && v.Kind == jsonx.KindObject {
				// Could be {versions: {...}} or direct map
				if vers, ok := v.ObjGet("versions"); ok {
					w := jsonx.ObjectVal()
					w.ObjSet(pkg, vers)
					raw2, _ := jsonx.EncodeCompact(w)
					return p.LoadIndexJSON(raw2)
				}
				return p.LoadIndexJSON(raw)
			}
		}
	} else if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	resp2, err2 := p.Client.Do(&httpclientx.Request{Method: "GET", URL: p.RegURL + "/index.json"})
	if err2 != nil {
		return err2
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		return errors.New("pubgrubx: registry returned status for index")
	}
	raw2, err2 := io.ReadAll(resp2.Body)
	if err2 != nil {
		return err2
	}
	return p.LoadIndexJSON(raw2)
}

func (p *IndexProvider) Versions(pkg string) ([]SemVer, error) {
	if p.Manifest != nil && pkg == p.Manifest.Name {
		return []SemVer{p.Manifest.Version}, nil
	}
	if err := p.ensurePkgLoaded(pkg); err != nil {
		return nil, err
	}
	ents, _ := p.Pkgs.Get(pkg)
	out := make([]SemVer, len(ents))
	for i, e := range ents {
		out[i] = e.Ver
	}
	return out, nil
}

func (p *IndexProvider) Dependencies(pkg string, v SemVer) ([]DepSpec, error) {
	if p.Manifest != nil && pkg == p.Manifest.Name {
		deps := make([]DepSpec, len(p.Manifest.Deps))
		for i, d := range p.Manifest.Deps {
			deps[i] = DepSpec{Pkg: d.Name, Set: d.Set}
		}
		return deps, nil
	}
	if err := p.ensurePkgLoaded(pkg); err != nil {
		return nil, err
	}
	ents, _ := p.Pkgs.Get(pkg)
	for _, e := range ents {
		if e.Ver.Compare(v) == 0 {
			return e.Deps, nil
		}
	}
	return nil, nil
}

func (p *IndexProvider) LookupMeta(pkg string, v SemVer) (sha string, url string) {
	ents, _ := p.Pkgs.Get(pkg)
	for _, e := range ents {
		if e.Ver.Compare(v) == 0 {
			return e.SHA256, e.TarballURL
		}
	}
	return "", ""
}

// InstallPackages fetches tarballs from registry (or CAS cacheDir), verifies exact SHA-256
// BEFORE unpacking into destDir, and writes nothing to destDir if any package fails verification.
func InstallPackages(lf *Lockfile, regURL, cacheDir, destDir string) error {
	if lf == nil {
		return errors.New("pubgrubx: nil lockfile")
	}
	if cacheDir != "" {
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return err
		}
	}

	regURL = strings.TrimRight(regURL, "/")
	cl := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 10 * time.Second, MaxRedirects: 5})

	// Stage all packages in memory/temp first so destDir is untouched on ANY hash mismatch!
	type verifiedBlob struct {
		entry LockEntry
		raw   []byte
	}
	var verified []verifiedBlob

	for _, pkg := range lf.Packages {
		wantSHA := strings.ToLower(strings.TrimPrefix(pkg.SHA256, "sha256:"))
		if len(wantSHA) != 64 {
			return errors.New("pubgrubx: invalid sha256 in lockfile for " + pkg.Name)
		}

		var raw []byte
		var cachePath string
		if cacheDir != "" {
			cachePath = filepath.Join(cacheDir, wantSHA+".tar.gz")
			if b, err := os.ReadFile(cachePath); err == nil {
				sum := cryptox.SHA256Sum(b)
				gotHex := binx.HexEncodeLower(sum[:])
				if gotHex != wantSHA {
					return errors.New("pubgrubx: SHA-256 mismatch in cached tarball for " + pkg.Name)
				}
				raw = b
			}
		}

		if raw == nil {
			if regURL == "" && !strings.HasPrefix(pkg.TarballURL, "http://") && !strings.HasPrefix(pkg.TarballURL, "https://") {
				return errors.New("pubgrubx: missing --registry to fetch " + pkg.Name)
			}
			var urls []string
			if pkg.TarballURL != "" {
				if strings.HasPrefix(pkg.TarballURL, "http://") {
					urls = append(urls, pkg.TarballURL)
				} else {
					urls = append(urls, regURL+"/"+strings.TrimLeft(pkg.TarballURL, "/"))
				}
			}
			urls = append(urls,
				regURL+"/v2/blobs/sha256:"+wantSHA,
				regURL+"/v1/blobs/"+wantSHA,
				regURL+"/v1/packages/"+pkg.Name+"/"+pkg.Version+".tar.gz",
			)

			fetched := false
			for _, u := range urls {
				resp, err := cl.Do(&httpclientx.Request{Method: "GET", URL: u})
				if err != nil {
					continue
				}
				b, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == 200 && rerr == nil {
					sum := cryptox.SHA256Sum(b)
					gotHex := binx.HexEncodeLower(sum[:])
					if gotHex != wantSHA {
						return errors.New("pubgrubx: SHA-256 mismatch for " + pkg.Name + " (expected " + wantSHA + ", got " + gotHex + ")")
					}
					raw = b
					fetched = true
					break
				}
			}
			if !fetched {
				return errors.New("pubgrubx: failed to fetch " + pkg.Name + "@" + pkg.Version)
			}
			if cachePath != "" {
				_ = os.WriteFile(cachePath, raw, 0o644)
			}
		}
		verified = append(verified, verifiedBlob{entry: pkg, raw: raw})
	}

	// All SHA-256 hashes verified! Now decompress & unpack safely into destDir.
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for _, vb := range verified {
		var tarBuf bytes.Buffer
		br := coreio.NewBufReader(bytes.NewReader(vb.raw))
		bw := coreio.NewBufWriter(&tarBuf)
		if err := deflatex.DecompressGzip(br, bw, 64*1024*1024); err != nil {
			return errors.New("pubgrubx: gzip decompress failed for " + vb.entry.Name + ": " + err.Error())
		}
		_ = bw.Flush()

		pkgRoot := filepath.Join(destDir, vb.entry.Name)
		if err := os.MkdirAll(pkgRoot, 0o755); err != nil {
			return err
		}
		tr := tarx.NewReader(coreio.NewBufReader(bytes.NewReader(tarBuf.Bytes())))
		for {
			hdr, err := tr.NextHeader()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			safeRel, serr := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname)
			if serr != nil {
				return serr
			}
			target := filepath.Join(pkgRoot, filepath.FromSlash(safeRel))
			if hdr.Typeflag == tarx.TypeDir {
				if err := os.MkdirAll(target, 0o755); err != nil {
					return err
				}
				continue
			}
			if hdr.Typeflag == tarx.TypeReg || hdr.Typeflag == tarx.TypeRegA {
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return err
				}
				var fileBuf bytes.Buffer
				fbw := coreio.NewBufWriter(&fileBuf)
				if err := tr.ReadPayload(fbw); err != nil {
					return err
				}
				if err := os.WriteFile(target, fileBuf.Bytes(), 0o644); err != nil {
					return err
				}
			} else {
				_ = tr.SkipPayload()
			}
		}
	}
	return nil
}
