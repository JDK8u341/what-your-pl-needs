package snapx

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

func init() {
	// Keep explicit DAG link to #12 clispec.
	_ = clispec.FlagSpec{}
}

// SnapOptions configures CreateSnapshot.
type SnapOptions struct {
	Base         *Snapshot
	VerifyHashes bool
	IgnoreHidden bool
}

// SnapEntry represents one canonical entry in a Snapshot manifest.
type SnapEntry struct {
	Path    string
	Type    string // "file", "symlink", "dir"
	Size    int64
	Mode    string
	MTimeNs int64
	Target  string
	SHA256  string
}

// Snapshot is a deterministic content-addressed directory manifest.
type Snapshot struct {
	Version    int
	MerkleRoot string
	Entries    []SnapEntry
}

// RenamePair records a content-paired file rename/move between two snapshots.
type RenamePair struct {
	From   string
	To     string
	SHA256 string
}

// DiffReport describes differences between two Snapshots.
type DiffReport struct {
	OldRoot     string
	NewRoot     string
	Added       []string
	Deleted     []string
	Modified    []string
	ModeChanged []string
	Renamed     []RenamePair
}

// Mismatch records one discrepancy found by VerifySnapshot.
type Mismatch struct {
	Path   string
	Reason string // "corrupted", "missing", "unexpected", "mode_changed"
}

// VerifyReport describes the result of VerifySnapshot.
type VerifyReport struct {
	OK           bool
	ExpectedRoot string
	ActualRoot   string
	Mismatches   []Mismatch
}

func normalizeEntryMode(ent walkx.Entry) string {
	switch ent.Kind {
	case walkx.KindSymlink:
		return "0777"
	case walkx.KindDir:
		return "0755"
	default:
		if ent.Executable {
			return "0755"
		}
		if (ent.Mode & 0o200) == 0 {
			return "0444"
		}
		return "0644"
	}
}

// HashFileStreaming computes size and lowercase SHA-256 hex digest using a constant 64 KiB buffer (DP-06).
func HashFileStreaming(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()

	h := cryptox.NewSHA256()
	buf := make([]byte, 64*1024)
	var total int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Update(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, "", rerr
		}
	}
	sum := h.Final()
	return total, binx.HexEncodeLower(sum[:]), nil
}

// CreateSnapshot walks dir deterministically and constructs a Merkle-rooted Snapshot.
func CreateSnapshot(dir string, opts SnapOptions) (Snapshot, error) {
	if dir == "" {
		dir = "."
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return Snapshot{}, err
	}
	if !info.IsDir() {
		return Snapshot{}, errors.New("snapx: path is not a directory: " + dir)
	}

	var baseMap *mapx.Map[string, SnapEntry]
	if opts.Base != nil && !opts.VerifyHashes {
		baseMap = mapx.NewStringMapCap[SnapEntry](len(opts.Base.Entries))
		for _, e := range opts.Base.Entries {
			baseMap.Put(e.Path, e)
		}
	}

	walkRes, werr := walkx.Walk(dir, walkx.WalkOptions{
		MaxDepth:       -1,
		IncludeHidden:  !opts.IgnoreHidden,
		NoIgnore:       true,
		FollowSymlinks: false,
	})
	if werr != nil {
		return Snapshot{}, werr
	}

	// Track which directories have at least one child so only empty dirs become explicit "dir" entries.
	nonEmptyDirs := mapx.NewStringMap[bool]()
	for _, ent := range walkRes.Entries {
		parent := parentDirSlash(ent.RelPath)
		if parent != "" {
			nonEmptyDirs.Put(parent, true)
		}
	}

	entries := make([]SnapEntry, 0, len(walkRes.Entries))
	for _, ent := range walkRes.Entries {
		switch ent.Kind {
		case walkx.KindDir:
			if nonEmptyDirs.Has(ent.RelPath) {
				continue
			}
			entries = append(entries, SnapEntry{
				Path:    ent.RelPath,
				Type:    "dir",
				Size:    0,
				Mode:    normalizeEntryMode(ent),
				MTimeNs: 0,
				SHA256:  "",
			})

		case walkx.KindSymlink:
			sum := cryptox.SHA256Sum([]byte(ent.Target))
			entries = append(entries, SnapEntry{
				Path:    ent.RelPath,
				Type:    "symlink",
				Size:    int64(len(ent.Target)),
				Mode:    "0777",
				MTimeNs: 0,
				Target:  ent.Target,
				SHA256:  binx.HexEncodeLower(sum[:]),
			})

		case walkx.KindFile:
			var digest string
			size := ent.Size
			reused := false
			if baseMap != nil {
				if prev, ok := baseMap.Get(ent.RelPath); ok && prev.Type == "file" && prev.Size == ent.Size && prev.MTimeNs == ent.MTimeNs && len(prev.SHA256) == 64 {
					digest = prev.SHA256
					reused = true
				}
			}
			if !reused {
				sz, d, herr := HashFileStreaming(filepath.FromSlash(ent.FullPath))
				if herr != nil {
					return Snapshot{}, herr
				}
				size = sz
				digest = d
			}
			entries = append(entries, SnapEntry{
				Path:    ent.RelPath,
				Type:    "file",
				Size:    size,
				Mode:    normalizeEntryMode(ent),
				MTimeNs: ent.MTimeNs,
				SHA256:  digest,
			})
		}
	}

	sortx.SortStable(entries, func(a, b SnapEntry) int {
		return coreio.CompareStrings(a.Path, b.Path)
	})

	root := ComputeMerkleRoot(entries)
	return Snapshot{
		Version:    1,
		MerkleRoot: root,
		Entries:    entries,
	}, nil
}

func parentDirSlash(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return ""
}

func baseNameSlash(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

type merkleChild struct {
	kindByte byte // 'F', 'L', 'D'
	name     string
	digest   [32]byte
}

// ComputeMerkleRoot computes the deterministic hierarchical SHA-256 Merkle root over entries.
func ComputeMerkleRoot(entries []SnapEntry) string {
	childrenByDir := mapx.NewStringMap[[]merkleChild]()
	dirExists := mapx.NewStringMap[bool]()
	dirExists.Put("", true)

	ensureDirChain := func(dir string) {
		cur := dir
		for cur != "" && !dirExists.Has(cur) {
			dirExists.Put(cur, true)
			par := parentDirSlash(cur)
			bname := baseNameSlash(cur)
			childrenByDir.Update(par, func(list []merkleChild, _ bool) []merkleChild {
				return append(list, merkleChild{kindByte: 'D', name: bname})
			})
			cur = par
		}
	}

	for _, e := range entries {
		par := parentDirSlash(e.Path)
		ensureDirChain(par)
		bname := baseNameSlash(e.Path)

		switch e.Type {
		case "file":
			rawHash, err := binx.HexDecode(e.SHA256, false)
			var hbytes [32]byte
			if err == nil && len(rawHash) == 32 {
				copy(hbytes[:], rawHash)
			}
			h := cryptox.NewSHA256()
			h.Update([]byte("blob\x00"))
			h.Update([]byte(coreio.FormatIntDecimal(e.Size)))
			h.Update([]byte{0})
			h.Update(hbytes[:])
			leaf := h.Final()
			childrenByDir.Update(par, func(list []merkleChild, _ bool) []merkleChild {
				return append(list, merkleChild{kindByte: 'F', name: bname, digest: leaf})
			})

		case "symlink":
			h := cryptox.NewSHA256()
			h.Update([]byte("link\x00"))
			h.Update([]byte(e.Target))
			leaf := h.Final()
			childrenByDir.Update(par, func(list []merkleChild, _ bool) []merkleChild {
				return append(list, merkleChild{kindByte: 'L', name: bname, digest: leaf})
			})

		case "dir":
			ensureDirChain(e.Path)
		}
	}

	// Collect all directories and sort deepest-first so bottom-up hashing is strictly iterative.
	allDirs := make([]string, 0, dirExists.Len())
	dirExists.ForEach(func(d string, _ bool) {
		allDirs = append(allDirs, d)
	})
	sortx.SortStable(allDirs, func(a, b string) int {
		da := slashDepth(a)
		db := slashDepth(b)
		if da != db {
			if da > db {
				return -1
			}
			return 1
		}
		return coreio.CompareStrings(a, b)
	})

	dirHashes := mapx.NewStringMap[[32]byte]()
	for _, d := range allDirs {
		kids, _ := childrenByDir.Get(d)
		sortx.SortStable(kids, func(a, b merkleChild) int {
			return coreio.CompareStrings(a.name, b.name)
		})
		h := cryptox.NewSHA256()
		h.Update([]byte("tree\x00"))
		for i := range kids {
			k := kids[i]
			if k.kindByte == 'D' {
				subPath := k.name
				if d != "" {
					subPath = d + "/" + k.name
				}
				k.digest, _ = dirHashes.Get(subPath)
			}
			h.Update([]byte{k.kindByte, ':'})
			h.Update([]byte(k.name))
			h.Update([]byte{0})
			h.Update(k.digest[:])
		}
		dirHashes.Put(d, h.Final())
	}

	rootSum, _ := dirHashes.Get("")
	return binx.HexEncodeLower(rootSum[:])
}

func slashDepth(p string) int {
	if p == "" {
		return 0
	}
	d := 1
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			d++
		}
	}
	return d
}

// DiffSnapshots compares oldSnap and newSnap with deterministic content-paired rename detection.
func DiffSnapshots(oldSnap, newSnap Snapshot) DiffReport {
	oldMap := mapx.NewStringMapCap[SnapEntry](len(oldSnap.Entries))
	for _, e := range oldSnap.Entries {
		oldMap.Put(e.Path, e)
	}
	newMap := mapx.NewStringMapCap[SnapEntry](len(newSnap.Entries))
	for _, e := range newSnap.Entries {
		newMap.Put(e.Path, e)
	}

	var unmatchedDel []SnapEntry
	var unmatchedAdd []SnapEntry
	modified := make([]string, 0)
	modeChanged := make([]string, 0)

	oldEntries := append([]SnapEntry(nil), oldSnap.Entries...)
	sortx.SortStable(oldEntries, func(a, b SnapEntry) int {
		return coreio.CompareStrings(a.Path, b.Path)
	})
	for _, oe := range oldEntries {
		ne, ok := newMap.Get(oe.Path)
		if !ok {
			unmatchedDel = append(unmatchedDel, oe)
			continue
		}
		if oe.Type != ne.Type || oe.SHA256 != ne.SHA256 || oe.Size != ne.Size || oe.Target != ne.Target {
			modified = append(modified, oe.Path)
		} else if oe.Mode != ne.Mode {
			modeChanged = append(modeChanged, oe.Path)
		}
	}

	newEntries := append([]SnapEntry(nil), newSnap.Entries...)
	sortx.SortStable(newEntries, func(a, b SnapEntry) int {
		return coreio.CompareStrings(a.Path, b.Path)
	})
	for _, ne := range newEntries {
		if !oldMap.Has(ne.Path) {
			unmatchedAdd = append(unmatchedAdd, ne)
		}
	}

	delByHash := mapx.NewStringMap[[]SnapEntry]()
	addByHash := mapx.NewStringMap[[]SnapEntry]()
	deleted := make([]string, 0)
	added := make([]string, 0)

	for _, oe := range unmatchedDel {
		if oe.Type == "file" {
			delByHash.Update(oe.SHA256, func(l []SnapEntry, _ bool) []SnapEntry {
				return append(l, oe)
			})
		} else {
			deleted = append(deleted, oe.Path)
		}
	}
	for _, ne := range unmatchedAdd {
		if ne.Type == "file" {
			addByHash.Update(ne.SHA256, func(l []SnapEntry, _ bool) []SnapEntry {
				return append(l, ne)
			})
		} else {
			added = append(added, ne.Path)
		}
	}

	renamed := make([]RenamePair, 0)
	delGroups := delByHash.Entries()
	sortx.SortStable(delGroups, func(a, b mapx.Entry[string, []SnapEntry]) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	for _, dg := range delGroups {
		h := dg.Key
		dList := dg.Value
		sortx.SortStable(dList, func(a, b SnapEntry) int {
			return coreio.CompareStrings(a.Path, b.Path)
		})
		aList, _ := addByHash.Get(h)
		sortx.SortStable(aList, func(a, b SnapEntry) int {
			return coreio.CompareStrings(a.Path, b.Path)
		})
		k := len(dList)
		if len(aList) < k {
			k = len(aList)
		}
		for i := 0; i < k; i++ {
			renamed = append(renamed, RenamePair{
				From:   dList[i].Path,
				To:     aList[i].Path,
				SHA256: h,
			})
		}
		for i := k; i < len(dList); i++ {
			deleted = append(deleted, dList[i].Path)
		}
		for i := k; i < len(aList); i++ {
			added = append(added, aList[i].Path)
		}
		if len(aList) > 0 {
			addByHash.Delete(h)
		}
	}

	// Remaining unmatched added files whose hash never appeared in deleted.
	addGroups := addByHash.Entries()
	for _, ag := range addGroups {
		for _, ne := range ag.Value {
			added = append(added, ne.Path)
		}
	}

	sortStringsASC(added)
	sortStringsASC(deleted)
	sortStringsASC(modified)
	sortStringsASC(modeChanged)
	sortx.SortStable(renamed, func(a, b RenamePair) int {
		if c := coreio.CompareStrings(a.From, b.From); c != 0 {
			return c
		}
		return coreio.CompareStrings(a.To, b.To)
	})

	return DiffReport{
		OldRoot:     oldSnap.MerkleRoot,
		NewRoot:     newSnap.MerkleRoot,
		Added:       added,
		Deleted:     deleted,
		Modified:    modified,
		ModeChanged: modeChanged,
		Renamed:     renamed,
	}
}

func sortStringsASC(s []string) {
	sortx.SortStable(s, coreio.CompareStrings)
}

// VerifySnapshot performs full-byte verification of dir against snap (ignoring mtime_ns fast path).
func VerifySnapshot(dir string, snap Snapshot) (VerifyReport, error) {
	actual, err := CreateSnapshot(dir, SnapOptions{
		VerifyHashes: true,
		IgnoreHidden: false,
	})
	if err != nil {
		return VerifyReport{}, err
	}

	expMap := mapx.NewStringMapCap[SnapEntry](len(snap.Entries))
	for _, e := range snap.Entries {
		expMap.Put(e.Path, e)
	}
	actMap := mapx.NewStringMapCap[SnapEntry](len(actual.Entries))
	for _, e := range actual.Entries {
		actMap.Put(e.Path, e)
	}

	mismatches := make([]Mismatch, 0)
	for _, oe := range snap.Entries {
		ae, ok := actMap.Get(oe.Path)
		if !ok {
			mismatches = append(mismatches, Mismatch{Path: oe.Path, Reason: "missing"})
			continue
		}
		if oe.Type != ae.Type || oe.SHA256 != ae.SHA256 || oe.Size != ae.Size || oe.Target != ae.Target {
			mismatches = append(mismatches, Mismatch{Path: oe.Path, Reason: "corrupted"})
		} else if oe.Mode != ae.Mode {
			mismatches = append(mismatches, Mismatch{Path: oe.Path, Reason: "mode_changed"})
		}
	}
	for _, ae := range actual.Entries {
		if !expMap.Has(ae.Path) {
			mismatches = append(mismatches, Mismatch{Path: ae.Path, Reason: "unexpected"})
		}
	}

	sortx.SortStable(mismatches, func(a, b Mismatch) int {
		return coreio.CompareStrings(a.Path, b.Path)
	})

	ok := len(mismatches) == 0 && actual.MerkleRoot == snap.MerkleRoot
	return VerifyReport{
		OK:           ok,
		ExpectedRoot: snap.MerkleRoot,
		ActualRoot:   actual.MerkleRoot,
		Mismatches:   mismatches,
	}, nil
}

// ToJSON converts Snapshot into a canonical jsonx.Value.
func (s Snapshot) ToJSON() *jsonx.Value {
	root := jsonx.ObjectVal()
	root.ObjSet("version", jsonx.IntVal(int64(s.Version)))
	root.ObjSet("merkle_root", jsonx.StringVal(s.MerkleRoot))
	arr := make([]*jsonx.Value, len(s.Entries))
	for i, e := range s.Entries {
		eo := jsonx.ObjectVal()
		eo.ObjSet("path", jsonx.StringVal(e.Path))
		eo.ObjSet("type", jsonx.StringVal(e.Type))
		eo.ObjSet("size", jsonx.IntVal(e.Size))
		eo.ObjSet("mode", jsonx.StringVal(e.Mode))
		eo.ObjSet("mtime_ns", jsonx.IntVal(e.MTimeNs))
		if e.Type == "symlink" {
			eo.ObjSet("target", jsonx.StringVal(e.Target))
		}
		eo.ObjSet("sha256", jsonx.StringVal(e.SHA256))
		arr[i] = eo
	}
	root.ObjSet("entries", jsonx.ArrayVal(arr))
	return root
}

// FromJSON parses a jsonx.Value into a Snapshot.
func FromJSON(v *jsonx.Value) (Snapshot, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Snapshot{}, errors.New("snapx: snapshot JSON must be an object")
	}
	verV, ok := v.ObjGet("version")
	if !ok || verV.Kind != jsonx.KindNumber {
		return Snapshot{}, errors.New("snapx: missing integer 'version'")
	}
	ver, okV := coreio.ParseInt64(verV.NumRaw)
	if !okV || ver != 1 {
		return Snapshot{}, errors.New("snapx: unsupported snapshot version")
	}
	mrV, ok := v.ObjGet("merkle_root")
	if !ok || mrV.Kind != jsonx.KindString {
		return Snapshot{}, errors.New("snapx: missing string 'merkle_root'")
	}
	entV, ok := v.ObjGet("entries")
	if !ok || entV.Kind != jsonx.KindArray {
		return Snapshot{}, errors.New("snapx: missing array 'entries'")
	}
	entries := make([]SnapEntry, 0, len(entV.Arr))
	for _, item := range entV.Arr {
		if item == nil || item.Kind != jsonx.KindObject {
			return Snapshot{}, errors.New("snapx: entry must be an object")
		}
		pathV, ok1 := item.ObjGet("path")
		typeV, ok2 := item.ObjGet("type")
		sizeV, ok3 := item.ObjGet("size")
		modeV, ok4 := item.ObjGet("mode")
		mtV, ok5 := item.ObjGet("mtime_ns")
		shaV, ok6 := item.ObjGet("sha256")
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 ||
			pathV.Kind != jsonx.KindString || typeV.Kind != jsonx.KindString ||
			sizeV.Kind != jsonx.KindNumber || modeV.Kind != jsonx.KindString ||
			mtV.Kind != jsonx.KindNumber || shaV.Kind != jsonx.KindString {
			return Snapshot{}, errors.New("snapx: malformed entry fields")
		}
		sz, okS := coreio.ParseInt64(sizeV.NumRaw)
		mt, okM := coreio.ParseInt64(mtV.NumRaw)
		if !okS || !okM {
			return Snapshot{}, errors.New("snapx: invalid numeric field in entry")
		}
		var target string
		if tv, okT := item.ObjGet("target"); okT && tv.Kind == jsonx.KindString {
			target = tv.Str
		}
		entries = append(entries, SnapEntry{
			Path:    pathV.Str,
			Type:    typeV.Str,
			Size:    sz,
			Mode:    modeV.Str,
			MTimeNs: mt,
			Target:  target,
			SHA256:  shaV.Str,
		})
	}
	return Snapshot{
		Version:    int(ver),
		MerkleRoot: mrV.Str,
		Entries:    entries,
	}, nil
}

// ParseSnapshotBytes parses JSON bytes into a Snapshot.
func ParseSnapshotBytes(data []byte) (Snapshot, error) {
	v, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		return Snapshot{}, err
	}
	return FromJSON(v)
}

// ToJSON converts DiffReport into a canonical jsonx.Value.
func (d DiffReport) ToJSON() *jsonx.Value {
	toStrArr := func(items []string) *jsonx.Value {
		arr := make([]*jsonx.Value, len(items))
		for i, s := range items {
			arr[i] = jsonx.StringVal(s)
		}
		return jsonx.ArrayVal(arr)
	}
	renArr := make([]*jsonx.Value, len(d.Renamed))
	for i, r := range d.Renamed {
		ro := jsonx.ObjectVal()
		ro.ObjSet("from", jsonx.StringVal(r.From))
		ro.ObjSet("to", jsonx.StringVal(r.To))
		ro.ObjSet("sha256", jsonx.StringVal(r.SHA256))
		renArr[i] = ro
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("old_root", jsonx.StringVal(d.OldRoot))
	obj.ObjSet("new_root", jsonx.StringVal(d.NewRoot))
	obj.ObjSet("added", toStrArr(d.Added))
	obj.ObjSet("deleted", toStrArr(d.Deleted))
	obj.ObjSet("modified", toStrArr(d.Modified))
	obj.ObjSet("mode_changed", toStrArr(d.ModeChanged))
	obj.ObjSet("renamed", jsonx.ArrayVal(renArr))
	return obj
}

// ToJSON converts VerifyReport into a canonical jsonx.Value.
func (vr VerifyReport) ToJSON() *jsonx.Value {
	arr := make([]*jsonx.Value, len(vr.Mismatches))
	for i, m := range vr.Mismatches {
		mo := jsonx.ObjectVal()
		mo.ObjSet("path", jsonx.StringVal(m.Path))
		mo.ObjSet("reason", jsonx.StringVal(m.Reason))
		arr[i] = mo
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("ok", jsonx.BoolVal(vr.OK))
	obj.ObjSet("expected_root", jsonx.StringVal(vr.ExpectedRoot))
	obj.ObjSet("actual_root", jsonx.StringVal(vr.ActualRoot))
	obj.ObjSet("mismatches", jsonx.ArrayVal(arr))
	return obj
}

// WriteFileAtomic writes data atomically to dstPath via temp file + fsync + rename.
func WriteFileAtomic(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".wypn-snap-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	for off := 0; off < len(data); {
		n, werr := tmp.Write(data[off:])
		if werr != nil {
			_ = tmp.Close()
			return werr
		}
		off += n
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
