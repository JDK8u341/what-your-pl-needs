package gitx

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diffx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/snapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

func init() {
	_ = snapx.SnapOptions{}
}

// IndexEntry represents one entry in Git DIRC v2 .git/index.
type IndexEntry struct {
	CTimeS  uint32
	CTimeNS uint32
	MTimeS  uint32
	MTimeNS uint32
	Dev     uint32
	Ino     uint32
	Mode    uint32 // 0100644 (0x81A4), 0100755 (0x81ED), 0120000 (0xA000)
	UID     uint32
	GID     uint32
	Size    uint32
	OID     OID
	Name    string
}

func (e IndexEntry) ModeString() string {
	switch e.Mode {
	case 0o100755:
		return "100755"
	case 0o120000:
		return "120000"
	default:
		return "100644"
	}
}

func modeFromString(s string) uint32 {
	switch s {
	case "100755":
		return 0o100755
	case "120000":
		return 0o120000
	default:
		return 0o100644
	}
}

// Repo represents an open Git working tree + .git database.
type Repo struct {
	WorkDir string
	GitDir  string
	Store   *ObjectStore
}

// InitRepo initializes a Git-compatible repository at dir.
func InitRepo(dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	gitDir := filepath.Join(abs, ".git")
	dirs := []string{
		filepath.Join(gitDir, "objects", "info"),
		filepath.Join(gitDir, "objects", "pack"),
		filepath.Join(gitDir, "refs", "heads"),
		filepath.Join(gitDir, "refs", "tags"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	headPath := filepath.Join(gitDir, "HEAD")
	if _, err := os.Stat(headPath); os.IsNotExist(err) {
		if err := os.WriteFile(headPath, []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			return nil, err
		}
	}
	cfgPath := filepath.Join(gitDir, "config")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		cfg := "[core]\n\trepositoryformatversion = 0\n\tfilemode = false\n\tbare = false\n"
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
			return nil, err
		}
	}
	return OpenRepo(abs)
}

// OpenRepo opens an existing repository containing .git.
func OpenRepo(dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cur := abs
	for {
		gd := filepath.Join(cur, ".git")
		if st, err := os.Stat(gd); err == nil && st.IsDir() {
			stObj, err := OpenObjectStore(gd)
			if err != nil {
				return nil, err
			}
			return &Repo{WorkDir: cur, GitDir: gd, Store: stObj}, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil, errors.New("gitx: not a git repository (missing .git)")
}

func (r *Repo) Close() {
	if r.Store != nil {
		r.Store.Close()
	}
}

// ---------- DIRC v2 Index ----------

func (r *Repo) ReadIndex() ([]IndexEntry, error) {
	idxPath := filepath.Join(r.GitDir, "index")
	raw, err := os.ReadFile(idxPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(raw) < 32 || string(raw[:4]) != "DIRC" {
		return nil, errors.New("gitx: invalid index magic")
	}
	ver := cborx.ReadBE32(raw[4:8])
	if ver != 2 && ver != 3 {
		return nil, errors.New("gitx: unsupported index version")
	}
	wantSHA := wsx.SHA1Sum(raw[:len(raw)-20])
	if !bytes.Equal(wantSHA[:], raw[len(raw)-20:]) {
		return nil, errors.New("gitx: index checksum mismatch")
	}
	cnt := int(cborx.ReadBE32(raw[8:12]))
	pos := 12
	bodyEnd := len(raw) - 20
	entries := make([]IndexEntry, 0, cnt)
	for i := 0; i < cnt; i++ {
		if pos+62 > bodyEnd {
			return nil, errors.New("gitx: truncated index entry")
		}
		entStart := pos
		var e IndexEntry
		e.CTimeS = cborx.ReadBE32(raw[pos : pos+4])
		e.CTimeNS = cborx.ReadBE32(raw[pos+4 : pos+8])
		e.MTimeS = cborx.ReadBE32(raw[pos+8 : pos+12])
		e.MTimeNS = cborx.ReadBE32(raw[pos+12 : pos+16])
		e.Dev = cborx.ReadBE32(raw[pos+16 : pos+20])
		e.Ino = cborx.ReadBE32(raw[pos+20 : pos+24])
		e.Mode = cborx.ReadBE32(raw[pos+24 : pos+28])
		e.UID = cborx.ReadBE32(raw[pos+28 : pos+32])
		e.GID = cborx.ReadBE32(raw[pos+32 : pos+36])
		e.Size = cborx.ReadBE32(raw[pos+36 : pos+40])
		copy(e.OID[:], raw[pos+40:pos+60])
		flags := cborx.ReadBE16(raw[pos+60 : pos+62])
		pos += 62
		if ver >= 3 && (flags&0x4000) != 0 {
			pos += 2
		}
		nul := bytes.IndexByte(raw[pos:bodyEnd], 0)
		if nul < 0 {
			return nil, errors.New("gitx: unterminated index path")
		}
		e.Name = string(raw[pos : pos+nul])
		pos += nul + 1
		// Pad to 8-byte alignment from entStart
		rem := (pos - entStart) % 8
		if rem != 0 {
			pos += 8 - rem
		}
		if pos > bodyEnd {
			return nil, errors.New("gitx: index entry padding out of bounds")
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func (r *Repo) WriteIndex(entries []IndexEntry) error {
	sorted := make([]IndexEntry, len(entries))
	copy(sorted, entries)
	sortx.SortStable(sorted, func(a, b IndexEntry) int {
		return coreio.CompareStrings(a.Name, b.Name)
	})

	var buf bytes.Buffer
	buf.WriteString("DIRC")
	buf.Write(cborx.AppendBE32(nil, 2))
	buf.Write(cborx.AppendBE32(nil, uint32(len(sorted))))

	for _, e := range sorted {
		entStart := buf.Len()
		buf.Write(cborx.AppendBE32(nil, e.CTimeS))
		buf.Write(cborx.AppendBE32(nil, e.CTimeNS))
		buf.Write(cborx.AppendBE32(nil, e.MTimeS))
		buf.Write(cborx.AppendBE32(nil, e.MTimeNS))
		buf.Write(cborx.AppendBE32(nil, e.Dev))
		buf.Write(cborx.AppendBE32(nil, e.Ino))
		buf.Write(cborx.AppendBE32(nil, e.Mode))
		buf.Write(cborx.AppendBE32(nil, e.UID))
		buf.Write(cborx.AppendBE32(nil, e.GID))
		buf.Write(cborx.AppendBE32(nil, e.Size))
		buf.Write(e.OID[:])
		nlen := len(e.Name)
		if nlen > 0x0FFF {
			nlen = 0x0FFF
		}
		buf.Write(cborx.AppendBE16(nil, uint16(nlen)))
		buf.WriteString(e.Name)
		buf.WriteByte(0)
		for (buf.Len()-entStart)%8 != 0 {
			buf.WriteByte(0)
		}
	}

	sum := wsx.SHA1Sum(buf.Bytes())
	buf.Write(sum[:])

	idxPath := filepath.Join(r.GitDir, "index")
	tmp := idxPath + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, idxPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------- Refs & HEAD ----------

func (r *Repo) HeadRef() (refName string, directOID OID, detached bool, err error) {
	raw, err := os.ReadFile(filepath.Join(r.GitDir, "HEAD"))
	if err != nil {
		return "", OID{}, false, err
	}
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, "ref: ") {
		return strings.TrimSpace(s[5:]), OID{}, false, nil
	}
	oid, err := ParseOID(s)
	if err != nil {
		return "", OID{}, false, err
	}
	return "", oid, true, nil
}

func (r *Repo) readPackedRefs() *mapx.Map[string, OID] {
	m := mapx.NewStringMap[OID]()
	raw, err := os.ReadFile(filepath.Join(r.GitDir, "packed-refs"))
	if err != nil {
		return m
	}
	for _, ln := range strings.Split(string(raw), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") || strings.HasPrefix(ln, "^") {
			continue
		}
		sp := strings.IndexByte(ln, ' ')
		if sp != 40 {
			continue
		}
		if oid, err := ParseOID(ln[:40]); err == nil {
			m.Put(strings.TrimSpace(ln[sp+1:]), oid)
		}
	}
	return m
}

func (r *Repo) ResolveRef(refName string) (OID, bool, error) {
	p := filepath.Join(r.GitDir, filepath.FromSlash(refName))
	raw, err := os.ReadFile(p)
	if err == nil {
		oid, perr := ParseOID(string(raw))
		if perr != nil {
			return OID{}, false, perr
		}
		return oid, true, nil
	}
	if !os.IsNotExist(err) {
		return OID{}, false, err
	}
	packed := r.readPackedRefs()
	if oid, ok := packed.Get(refName); ok {
		return oid, true, nil
	}
	return OID{}, false, nil
}

func (r *Repo) WriteRef(refName string, oid OID) error {
	p := filepath.Join(r.GitDir, filepath.FromSlash(refName))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(oid.Hex()+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (r *Repo) ResolveHeadOID() (OID, bool, error) {
	refName, direct, detached, err := r.HeadRef()
	if err != nil {
		return OID{}, false, err
	}
	if detached {
		return direct, !direct.IsZero(), nil
	}
	return r.ResolveRef(refName)
}

func (r *Repo) ResolveRev(rev string) (OID, error) {
	if rev == "HEAD" {
		oid, ok, err := r.ResolveHeadOID()
		if err != nil {
			return OID{}, err
		}
		if !ok {
			return OID{}, errors.New("gitx: HEAD has no commits yet")
		}
		return oid, nil
	}
	if oid, ok, err := r.ResolveRef("refs/heads/" + rev); err == nil && ok {
		return oid, nil
	}
	if oid, ok, err := r.ResolveRef("refs/tags/" + rev); err == nil && ok {
		return oid, nil
	}
	if oid, ok, err := r.ResolveRef(rev); err == nil && ok {
		return oid, nil
	}
	oid, err := ParseOID(rev)
	if err != nil {
		return OID{}, errors.New("gitx: cannot resolve revision: " + rev)
	}
	if !r.Store.HasObject(oid) {
		return OID{}, errors.New("gitx: object not found: " + rev)
	}
	return oid, nil
}

// ---------- Ignore & Add ----------

func (r *Repo) loadRootIgnore() *globx.IgnoreSet {
	raw, err := os.ReadFile(filepath.Join(r.WorkDir, ".gitignore"))
	if err != nil {
		return nil
	}
	lines := strings.Split(string(raw), "\n")
	ig, err := globx.CompileGitignore(lines)
	if err != nil {
		return nil
	}
	return ig
}

func (r *Repo) isGitInternal(relSlash string) bool {
	return relSlash == ".git" || strings.HasPrefix(relSlash, ".git/")
}

func (r *Repo) Add(paths []string) error {
	if len(paths) == 0 {
		return errors.New("gitx: nothing specified, nothing added")
	}
	entries, err := r.ReadIndex()
	if err != nil {
		return err
	}
	idxMap := mapx.NewStringMap[IndexEntry]()
	for _, e := range entries {
		idxMap.Put(e.Name, e)
	}
	rootIg := r.loadRootIgnore()

	stageFile := func(relSlash string, fullPath string) error {
		if r.isGitInternal(relSlash) {
			return nil
		}
		info, err := os.Lstat(fullPath)
		if err != nil {
			return err
		}
		var data []byte
		var mode uint32
		if info.Mode()&os.ModeSymlink != 0 {
			tgt, err := os.Readlink(fullPath)
			if err != nil {
				return err
			}
			data = []byte(filepath.ToSlash(tgt))
			mode = 0o120000
		} else {
			data, err = os.ReadFile(fullPath)
			if err != nil {
				return err
			}
			if info.Mode().Perm()&0o111 != 0 {
				mode = 0o100755
			} else {
				mode = 0o100644
			}
		}
		oid, err := r.Store.WriteLooseObject(ObjBlob, data)
		if err != nil {
			return err
		}
		mt := info.ModTime().UnixNano()
		sec := uint32(mt / 1_000_000_000)
		nsec := uint32(mt % 1_000_000_000)
		idxMap.Put(relSlash, IndexEntry{
			CTimeS:  sec,
			CTimeNS: nsec,
			MTimeS:  sec,
			MTimeNS: nsec,
			Mode:    mode,
			Size:    uint32(len(data)),
			OID:     oid,
			Name:    relSlash,
		})
		return nil
	}

	for _, p := range paths {
		target := p
		if !filepath.IsAbs(target) {
			target = filepath.Join(r.WorkDir, p)
		}
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			rel, rerr := filepath.Rel(r.WorkDir, target)
			if rerr != nil {
				return rerr
			}
			relSlash := filepath.ToSlash(rel)
			if err := stageFile(relSlash, target); err != nil {
				return err
			}
			continue
		}
		wres, err := walkx.Walk(target, walkx.WalkOptions{
			MaxDepth:      -1,
			IncludeHidden: true,
			NoIgnore:      false,
		})
		if err != nil {
			return err
		}
		for _, ent := range wres.Entries {
			if ent.Kind == walkx.KindDir {
				continue
			}
			full := filepath.FromSlash(ent.FullPath)
			if !filepath.IsAbs(full) {
				full = filepath.Join(r.WorkDir, full)
			}
			rel, rerr := filepath.Rel(r.WorkDir, full)
			if rerr != nil {
				continue
			}
			relSlash := filepath.ToSlash(rel)
			if r.isGitInternal(relSlash) {
				continue
			}
			if rootIg != nil && rootIg.IsIgnored(relSlash, false) {
				continue
			}
			if err := stageFile(relSlash, full); err != nil {
				return err
			}
		}
	}

	var next []IndexEntry
	idxMap.ForEach(func(_ string, v IndexEntry) {
		next = append(next, v)
	})
	return r.WriteIndex(next)
}

// ---------- WriteTree & Commit ----------

type treeNode struct {
	files []TreeEntry
	dirs  *mapx.Map[string, *treeNode]
}

func newTreeNode() *treeNode {
	return &treeNode{dirs: mapx.NewStringMap[*treeNode]()}
}

func (r *Repo) writeTreeNode(n *treeNode) (OID, error) {
	entries := make([]TreeEntry, 0, len(n.files)+n.dirs.Len())
	entries = append(entries, n.files...)
	var dirErr error
	n.dirs.ForEach(func(name string, sub *treeNode) {
		if dirErr != nil {
			return
		}
		subOID, err := r.writeTreeNode(sub)
		if err != nil {
			dirErr = err
			return
		}
		entries = append(entries, TreeEntry{
			Mode: "40000",
			Name: name,
			OID:  subOID,
		})
	})
	if dirErr != nil {
		return OID{}, dirErr
	}
	raw := EncodeTree(entries)
	return r.Store.WriteLooseObject(ObjTree, raw)
}

func (r *Repo) WriteTree() (OID, error) {
	entries, err := r.ReadIndex()
	if err != nil {
		return OID{}, err
	}
	root := newTreeNode()
	for _, e := range entries {
		parts := strings.Split(e.Name, "/")
		cur := root
		for i := 0; i < len(parts)-1; i++ {
			dname := parts[i]
			sub, ok := cur.dirs.Get(dname)
			if !ok {
				sub = newTreeNode()
				cur.dirs.Put(dname, sub)
			}
			cur = sub
		}
		cur.files = append(cur.files, TreeEntry{
			Mode: e.ModeString(),
			Name: parts[len(parts)-1],
			OID:  e.OID,
		})
	}
	return r.writeTreeNode(root)
}

func (r *Repo) CommitTree(treeOID OID, parents []OID, message string) (OID, error) {
	c := CommitData{
		Tree:    treeOID,
		Parents: parents,
		Message: message,
	}
	raw := EncodeCommit(c)
	return r.Store.WriteLooseObject(ObjCommit, raw)
}

func (r *Repo) Commit(message string) (OID, error) {
	treeOID, err := r.WriteTree()
	if err != nil {
		return OID{}, err
	}
	var parents []OID
	if headOID, ok, err := r.ResolveHeadOID(); err == nil && ok {
		parents = append(parents, headOID)
	}
	cOID, err := r.CommitTree(treeOID, parents, message)
	if err != nil {
		return OID{}, err
	}
	refName, _, detached, err := r.HeadRef()
	if err != nil {
		return OID{}, err
	}
	if detached {
		if err := os.WriteFile(filepath.Join(r.GitDir, "HEAD"), []byte(cOID.Hex()+"\n"), 0o644); err != nil {
			return OID{}, err
		}
	} else {
		if err := r.WriteRef(refName, cOID); err != nil {
			return OID{}, err
		}
	}
	return cOID, nil
}

// ---------- Tree Flattening, Status, Diff, Checkout ----------

type flatTreeEntry struct {
	Mode string
	OID  OID
}

func (r *Repo) flattenTree(treeOID OID, prefix string, out *mapx.Map[string, flatTreeEntry]) error {
	typ, data, err := r.Store.ReadObject(treeOID)
	if err != nil {
		return err
	}
	if typ != ObjTree {
		return errors.New("gitx: expected tree object")
	}
	entries, err := ParseTree(data)
	if err != nil {
		return err
	}
	for _, e := range entries {
		full := e.Name
		if prefix != "" {
			full = prefix + "/" + e.Name
		}
		if e.Mode == "40000" {
			if err := r.flattenTree(e.OID, full, out); err != nil {
				return err
			}
		} else {
			out.Put(full, flatTreeEntry{Mode: e.Mode, OID: e.OID})
		}
	}
	return nil
}

type StatusReport struct {
	Branch    string
	Staged    []string
	Modified  []string
	Untracked []string
}

func (r *Repo) Status() (StatusReport, error) {
	var rep StatusReport
	refName, oid, detached, err := r.HeadRef()
	if err == nil {
		if detached {
			rep.Branch = oid.Hex()[:7]
		} else {
			rep.Branch = strings.TrimPrefix(refName, "refs/heads/")
		}
	}

	headMap := mapx.NewStringMap[flatTreeEntry]()
	if headOID, ok, err := r.ResolveHeadOID(); err == nil && ok {
		typ, cdata, rerr := r.Store.ReadObject(headOID)
		if rerr == nil && typ == ObjCommit {
			if c, perr := ParseCommit(cdata); perr == nil {
				_ = r.flattenTree(c.Tree, "", headMap)
			}
		}
	}

	idxEntries, err := r.ReadIndex()
	if err != nil {
		return rep, err
	}
	idxMap := mapx.NewStringMap[IndexEntry]()
	for _, e := range idxEntries {
		idxMap.Put(e.Name, e)
		if hEnt, ok := headMap.Get(e.Name); !ok {
			rep.Staged = append(rep.Staged, "new file: "+e.Name)
		} else if hEnt.OID != e.OID || hEnt.Mode != e.ModeString() {
			rep.Staged = append(rep.Staged, "modified: "+e.Name)
		}
	}
	headMap.ForEach(func(k string, _ flatTreeEntry) {
		if !idxMap.Has(k) {
			rep.Staged = append(rep.Staged, "deleted:  "+k)
		}
	})

	rootIg := r.loadRootIgnore()
	wres, err := walkx.Walk(r.WorkDir, walkx.WalkOptions{MaxDepth: -1, IncludeHidden: true, NoIgnore: false})
	if err != nil {
		return rep, err
	}
	workSeen := mapx.NewStringMap[bool]()
	for _, ent := range wres.Entries {
		if ent.Kind == walkx.KindDir {
			continue
		}
		full := filepath.FromSlash(ent.FullPath)
		if !filepath.IsAbs(full) {
			full = filepath.Join(r.WorkDir, full)
		}
		rel, rerr := filepath.Rel(r.WorkDir, full)
		if rerr != nil {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		if r.isGitInternal(relSlash) {
			continue
		}
		workSeen.Put(relSlash, true)
		if ie, ok := idxMap.Get(relSlash); ok {
			var data []byte
			if ent.Kind == walkx.KindSymlink {
				data = []byte(filepath.ToSlash(ent.Target))
			} else {
				data, _ = os.ReadFile(full)
			}
			if HashObject(ObjBlob, data) != ie.OID {
				rep.Modified = append(rep.Modified, "modified: "+relSlash)
			}
		} else {
			if rootIg != nil && rootIg.IsIgnored(relSlash, false) {
				continue
			}
			rep.Untracked = append(rep.Untracked, relSlash)
		}
	}
	idxMap.ForEach(func(k string, _ IndexEntry) {
		if !workSeen.Has(k) {
			rep.Modified = append(rep.Modified, "deleted:  "+k)
		}
	})

	sortx.SortStable(rep.Staged, coreio.CompareStrings)
	sortx.SortStable(rep.Modified, coreio.CompareStrings)
	sortx.SortStable(rep.Untracked, coreio.CompareStrings)
	return rep, nil
}

func (r *Repo) Diff() (string, error) {
	idxEntries, err := r.ReadIndex()
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, e := range idxEntries {
		_, oldData, err := r.Store.ReadObject(e.OID)
		if err != nil {
			continue
		}
		full := filepath.Join(r.WorkDir, filepath.FromSlash(e.Name))
		newData, err := os.ReadFile(full)
		if err != nil {
			if os.IsNotExist(err) {
				newData = nil
			} else {
				continue
			}
		}
		if bytes.Equal(oldData, newData) {
			continue
		}
		u, changed := diffx.FormatUnified("a/"+e.Name, "b/"+e.Name, diffx.SplitLines(oldData), diffx.SplitLines(newData), 3)
		if changed {
			out.WriteString(u)
		}
	}
	return out.String(), nil
}

type LogEntry struct {
	OID     OID
	Commit  CommitData
}

func (r *Repo) Log() ([]LogEntry, error) {
	curOID, ok, err := r.ResolveHeadOID()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var entries []LogEntry
	seen := mapx.NewStringMap[bool]()
	for !curOID.IsZero() && !seen.Has(curOID.Hex()) {
		seen.Put(curOID.Hex(), true)
		typ, raw, err := r.Store.ReadObject(curOID)
		if err != nil {
			return nil, err
		}
		if typ != ObjCommit {
			return nil, errors.New("gitx: expected commit object in log")
		}
		c, err := ParseCommit(raw)
		if err != nil {
			return nil, err
		}
		entries = append(entries, LogEntry{OID: curOID, Commit: c})
		if len(c.Parents) > 0 {
			curOID = c.Parents[0]
		} else {
			curOID = OID{}
		}
	}
	return entries, nil
}

func (r *Repo) ListBranches() ([]string, string, error) {
	headsDir := filepath.Join(r.GitDir, "refs", "heads")
	seen := mapx.NewStringMap[bool]()
	var branches []string
	addB := func(name string) {
		if !seen.Has(name) {
			seen.Put(name, true)
			branches = append(branches, name)
		}
	}
	wres, err := walkx.Walk(headsDir, walkx.WalkOptions{MaxDepth: -1, IncludeHidden: true, NoIgnore: true})
	if err == nil {
		for _, e := range wres.Entries {
			if e.Kind == walkx.KindFile {
				full := filepath.FromSlash(e.FullPath)
				if !filepath.IsAbs(full) {
					full = filepath.Join(headsDir, full)
				}
				if rel, rerr := filepath.Rel(headsDir, full); rerr == nil {
					addB(filepath.ToSlash(rel))
				}
			}
		}
	}
	r.readPackedRefs().ForEach(func(refName string, _ OID) {
		if strings.HasPrefix(refName, "refs/heads/") {
			addB(strings.TrimPrefix(refName, "refs/heads/"))
		}
	})
	sortx.SortStable(branches, coreio.CompareStrings)
	refName, _, detached, _ := r.HeadRef()
	cur := ""
	if !detached {
		cur = strings.TrimPrefix(refName, "refs/heads/")
	}
	return branches, cur, nil
}

func (r *Repo) CreateBranch(name string) error {
	headOID, ok, err := r.ResolveHeadOID()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("gitx: cannot branch before first commit")
	}
	return r.WriteRef("refs/heads/"+name, headOID)
}

func (r *Repo) Checkout(target string) error {
	var newHeadContent string
	var commitOID OID
	if oid, ok, err := r.ResolveRef("refs/heads/" + target); err == nil && ok {
		commitOID = oid
		newHeadContent = "ref: refs/heads/" + target + "\n"
	} else {
		oid, err := r.ResolveRev(target)
		if err != nil {
			return err
		}
		commitOID = oid
		newHeadContent = oid.Hex() + "\n"
	}
	typ, cRaw, err := r.Store.ReadObject(commitOID)
	if err != nil {
		return err
	}
	if typ != ObjCommit {
		return errors.New("gitx: checkout target is not a commit")
	}
	c, err := ParseCommit(cRaw)
	if err != nil {
		return err
	}
	targetFiles := mapx.NewStringMap[flatTreeEntry]()
	if err := r.flattenTree(c.Tree, "", targetFiles); err != nil {
		return err
	}

	// Remove files currently tracked in index that are absent from targetFiles
	oldIdx, _ := r.ReadIndex()
	for _, oe := range oldIdx {
		if !targetFiles.Has(oe.Name) {
			_ = os.Remove(filepath.Join(r.WorkDir, filepath.FromSlash(oe.Name)))
		}
	}

	var newIdx []IndexEntry
	var writeErr error
	targetFiles.ForEach(func(pathSlash string, fe flatTreeEntry) {
		if writeErr != nil {
			return
		}
		bTyp, data, err := r.Store.ReadObject(fe.OID)
		if err != nil {
			writeErr = err
			return
		}
		if bTyp != ObjBlob {
			writeErr = errors.New("gitx: expected blob in tree for " + pathSlash)
			return
		}
		dst := filepath.Join(r.WorkDir, filepath.FromSlash(pathSlash))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			writeErr = err
			return
		}
		perm := os.FileMode(0o644)
		if fe.Mode == "100755" {
			perm = 0o755
		}
		if fe.Mode == "120000" {
			_ = os.Remove(dst)
			if serr := os.Symlink(string(data), dst); serr != nil {
				if err := os.WriteFile(dst, data, 0o644); err != nil {
					writeErr = err
					return
				}
			}
		} else {
			if err := os.WriteFile(dst, data, perm); err != nil {
				writeErr = err
				return
			}
		}
		st, _ := os.Lstat(dst)
		var sec, nsec uint32
		if st != nil {
			mt := st.ModTime().UnixNano()
			sec = uint32(mt / 1_000_000_000)
			nsec = uint32(mt % 1_000_000_000)
		}
		newIdx = append(newIdx, IndexEntry{
			CTimeS:  sec,
			CTimeNS: nsec,
			MTimeS:  sec,
			MTimeNS: nsec,
			Mode:    modeFromString(fe.Mode),
			Size:    uint32(len(data)),
			OID:     fe.OID,
			Name:    pathSlash,
		})
	})
	if writeErr != nil {
		return writeErr
	}
	if err := r.WriteIndex(newIdx); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.GitDir, "HEAD"), []byte(newHeadContent), 0o644)
}

// MergeBase finds the Lowest Common Ancestor (LCA) of two commits via iterative BFS.
func (r *Repo) MergeBase(oid1, oid2 OID) (OID, bool, error) {
	ancDist := func(start OID) (*mapx.Map[string, int], error) {
		dist := mapx.NewStringMap[int]()
		type qitem struct {
			oid OID
			d   int
		}
		queue := []qitem{{oid: start, d: 0}}
		dist.Put(start.Hex(), 0)
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			typ, raw, err := r.Store.ReadObject(cur.oid)
			if err != nil {
				return nil, err
			}
			if typ != ObjCommit {
				return nil, errors.New("gitx: merge-base expects commit")
			}
			c, err := ParseCommit(raw)
			if err != nil {
				return nil, err
			}
			for _, p := range c.Parents {
				ph := p.Hex()
				if !dist.Has(ph) {
					dist.Put(ph, cur.d+1)
					queue = append(queue, qitem{oid: p, d: cur.d + 1})
				}
			}
		}
		return dist, nil
	}

	d1, err := ancDist(oid1)
	if err != nil {
		return OID{}, false, err
	}
	d2, err := ancDist(oid2)
	if err != nil {
		return OID{}, false, err
	}

	bestScore := int(1 << 30)
	var bestOID OID
	found := false
	d1.ForEach(func(h string, v1 int) {
		if v2, ok := d2.Get(h); ok {
			score := v1 + v2
			if !found || score < bestScore || (score == bestScore && h < bestOID.Hex()) {
				if oid, perr := ParseOID(h); perr == nil {
					bestScore = score
					bestOID = oid
					found = true
				}
			}
		}
	})
	return bestOID, found, nil
}

// ---------- Reachability & Repack ----------

func (r *Repo) collectAllRefTips() []OID {
	seen := mapx.NewStringMap[bool]()
	var tips []OID
	add := func(oid OID) {
		if oid.IsZero() {
			return
		}
		h := oid.Hex()
		if !seen.Has(h) {
			seen.Put(h, true)
			tips = append(tips, oid)
		}
	}
	if h, ok, err := r.ResolveHeadOID(); err == nil && ok {
		add(h)
	}
	r.readPackedRefs().ForEach(func(_ string, oid OID) {
		add(oid)
	})
	refsDir := filepath.Join(r.GitDir, "refs")
	if wres, err := walkx.Walk(refsDir, walkx.WalkOptions{MaxDepth: -1, IncludeHidden: true, NoIgnore: true}); err == nil {
		for _, e := range wres.Entries {
			if e.Kind == walkx.KindFile {
				full := filepath.FromSlash(e.FullPath)
				if !filepath.IsAbs(full) {
					full = filepath.Join(refsDir, full)
				}
				if raw, rerr := os.ReadFile(full); rerr == nil {
					if oid, perr := ParseOID(string(raw)); perr == nil {
						add(oid)
					}
				}
			}
		}
	}
	return tips
}

func (r *Repo) collectReachable() ([]PackObjectInput, error) {
	tips := r.collectAllRefTips()
	seen := mapx.NewStringMap[bool]()
	var out []PackObjectInput
	queue := make([]OID, 0, len(tips))
	for _, t := range tips {
		h := t.Hex()
		if !seen.Has(h) {
			seen.Put(h, true)
			queue = append(queue, t)
		}
	}
	// If there are no refs at all, pack loose/existing objects directly
	if len(queue) == 0 {
		loose, _ := r.Store.ListLooseOIDs()
		for _, o := range loose {
			h := o.Hex()
			if !seen.Has(h) {
				seen.Put(h, true)
				queue = append(queue, o)
			}
		}
		for _, o := range r.Store.ListPackOIDs() {
			h := o.Hex()
			if !seen.Has(h) {
				seen.Put(h, true)
				queue = append(queue, o)
			}
		}
	}

	for head := 0; head < len(queue); head++ {
		oid := queue[head]
		typ, data, err := r.Store.ReadObject(oid)
		if err != nil {
			return nil, err
		}
		out = append(out, PackObjectInput{OID: oid, Type: typ, Data: data})
		switch typ {
		case ObjCommit:
			c, err := ParseCommit(data)
			if err != nil {
				return nil, err
			}
			enq := func(o OID) {
				h := o.Hex()
				if !seen.Has(h) {
					seen.Put(h, true)
					queue = append(queue, o)
				}
			}
			enq(c.Tree)
			for _, p := range c.Parents {
				enq(p)
			}
		case ObjTree:
			ents, err := ParseTree(data)
			if err != nil {
				return nil, err
			}
			for _, e := range ents {
				h := e.OID.Hex()
				if !seen.Has(h) {
					seen.Put(h, true)
					queue = append(queue, e.OID)
				}
			}
		}
	}
	return out, nil
}

func (r *Repo) Repack(prune bool) (packPath, idxPath string, count int, err error) {
	objs, err := r.collectReachable()
	if err != nil {
		return "", "", 0, err
	}
	if len(objs) == 0 {
		return "", "", 0, nil
	}
	packDir := filepath.Join(r.GitDir, "objects", "pack")
	var oldFiles []string
	if ents, derr := os.ReadDir(packDir); derr == nil {
		for _, e := range ents {
			if !e.IsDir() && (strings.HasSuffix(e.Name(), ".pack") || strings.HasSuffix(e.Name(), ".idx")) {
				oldFiles = append(oldFiles, filepath.Join(packDir, e.Name()))
			}
		}
	}

	packPath, idxPath, err = WritePackfile(packDir, objs)
	if err != nil {
		return "", "", 0, err
	}

	r.Store.Close()
	if prune {
		for _, of := range oldFiles {
			if of != packPath && of != idxPath {
				_ = os.Chmod(of, 0o644)
				_ = os.Remove(of)
			}
		}
		for _, obj := range objs {
			_ = r.Store.DeleteLooseObject(obj.OID)
		}
	}
	if err := r.Store.ReloadPacks(); err != nil {
		return "", "", 0, err
	}
	return packPath, idxPath, len(objs), nil
}
