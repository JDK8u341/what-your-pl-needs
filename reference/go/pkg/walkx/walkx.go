package walkx

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

func init() {
	// Keep explicit DAG references to #07 pathurl and #12 clispec.
	_ = pathurl.URL{}
	_ = clispec.FlagSpec{}
}

// FileID uniquely identifies a filesystem object across symlinks/hardlinks.
type FileID struct {
	Dev uint64
	Ino uint64
}

// EntryKind classifies a filesystem entry.
type EntryKind uint8

const (
	KindFile EntryKind = iota
	KindDir
	KindSymlink
	KindOther
)

// Entry describes one visited filesystem entry.
type Entry struct {
	FullPath   string
	RelPath    string
	Name       string
	Kind       EntryKind
	Size       int64
	Mode       uint32
	Executable bool
	MTimeNs    int64
	Target     string
	FileID     FileID
	Depth      int
}

// WalkOptions configures Walk and WalkStream.
type WalkOptions struct {
	MaxDepth       int // < 0 = unlimited; 0 = root only; >= 1 = descend up to N levels
	IncludeHidden  bool
	NoIgnore       bool
	FollowSymlinks bool
	Types          []EntryKind
	Exts           []string
	Grep           *regexx.Regex
	OnWarn         func(msg string)
}

// WalkResult summarizes a completed traversal.
type WalkResult struct {
	Entries     []Entry
	HadWarnings bool
}

type scopedIgnoreRule struct {
	negated bool
	set     *globx.IgnoreSet
}

type ignoreScope struct {
	baseRel string
	rules   []scopedIgnoreRule
}

type resolvedDirItem struct {
	entry         Entry
	isSymlink     bool
	shouldDescend bool
	ancID         FileID
}

type dirFrame struct {
	dirPath   string
	relPrefix string
	depth     int
	items     []resolvedDirItem
	nextIdx   int
	hasIgnore bool
	ancPushed bool
}

// FileIdentity returns the cross-platform FileID and EntryKind for path.
func FileIdentity(path string, follow bool) (FileID, EntryKind, error) {
	var info os.FileInfo
	var err error
	if follow {
		info, err = os.Stat(path)
	} else {
		info, err = os.Lstat(path)
	}
	if err != nil {
		return FileID{}, KindOther, err
	}
	kind := classifyMode(info.Mode())
	fid := fileIDFromOS(path, info, follow)
	return fid, kind, nil
}

func classifyMode(m os.FileMode) EntryKind {
	if (m & os.ModeSymlink) != 0 {
		return KindSymlink
	}
	if m.IsDir() {
		return KindDir
	}
	if m.IsRegular() {
		return KindFile
	}
	return KindOther
}

func joinSlash(a, b string) string {
	if a == "" || a == "." {
		return b
	}
	if len(a) > 0 && a[len(a)-1] == '/' {
		return a + b
	}
	return a + "/" + b
}

func toSlash(p string) string {
	return filepath.ToSlash(p)
}

// NormalizeDisplayPath converts OS paths to clean forward-slash paths without trailing slash.
func NormalizeDisplayPath(p string) string {
	s := filepath.ToSlash(p)
	for len(s) > 1 && s[len(s)-1] == '/' {
		// Preserve "C:/" root if Windows drive root.
		if len(s) == 3 && s[1] == ':' {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// readAndCloseDir reads all directory entry names and closes the directory handle IMMEDIATELY (DP-07).
func readAndCloseDir(dirPath string) ([]os.DirEntry, error) {
	f, err := os.Open(dirPath)
	if err != nil {
		return nil, err
	}
	entries, rerr := f.ReadDir(-1)
	_ = f.Close()
	if rerr != nil {
		return nil, rerr
	}
	return entries, nil
}

func parseGitignoreScope(dirPath, relPrefix string) (*ignoreScope, bool) {
	igPath := filepath.Join(dirPath, ".gitignore")
	linfo, err := os.Lstat(igPath)
	if err != nil || !linfo.Mode().IsRegular() {
		return nil, false
	}
	data, err := os.ReadFile(igPath)
	if err != nil {
		return nil, false
	}
	lines := splitLines(string(data))
	var rules []scopedIgnoreRule
	for _, rawLine := range lines {
		line := rawLine
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		trimmed := stripTrailingUnescapedSpaces(line)
		if len(trimmed) == 0 {
			continue
		}
		negated := false
		compileLine := trimmed
		if trimmed[0] == '!' {
			negated = true
			compileLine = trimmed[1:]
			if len(compileLine) == 0 {
				continue
			}
		}
		set, cerr := globx.CompileGitignore([]string{compileLine})
		if cerr != nil {
			continue
		}
		rules = append(rules, scopedIgnoreRule{
			negated: negated,
			set:     set,
		})
	}
	return &ignoreScope{baseRel: relPrefix, rules: rules}, true
}

func stripTrailingUnescapedSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' {
		bs := 0
		for j := end - 2; j >= 0 && s[j] == '\\'; j-- {
			bs++
		}
		if (bs & 1) == 1 {
			break
		}
		end--
	}
	return s[:end]
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func isIgnoredByStack(stack []ignoreScope, relPath string, isDir bool) bool {
	ignored := false
	for i := 0; i < len(stack); i++ {
		sc := &stack[i]
		relToScope := relPath
		if sc.baseRel != "" {
			prefix := sc.baseRel + "/"
			if len(relPath) <= len(prefix) || relPath[:len(prefix)] != prefix {
				continue
			}
			relToScope = relPath[len(prefix):]
		}
		for _, r := range sc.rules {
			if r.set.IsIgnored(relToScope, isDir) {
				ignored = !r.negated
			}
		}
	}
	return ignored
}

func containsFileID(anc []FileID, target FileID) bool {
	if target.Dev == 0 && target.Ino == 0 {
		return false
	}
	for i := 0; i < len(anc); i++ {
		if anc[i] == target {
			return true
		}
	}
	return false
}

func resolveEntry(dirPath, relPrefix string, depth int, de os.DirEntry, follow bool) resolvedDirItem {
	name := de.Name()
	fullOS := filepath.Join(dirPath, name)
	fullSlash := NormalizeDisplayPath(fullOS)
	rel := name
	if relPrefix != "" {
		rel = relPrefix + "/" + name
	}

	linfo, lerr := os.Lstat(fullOS)
	if lerr != nil {
		return resolvedDirItem{
			entry: Entry{
				FullPath: fullSlash,
				RelPath:  rel,
				Name:     name,
				Kind:     KindOther,
				Depth:    depth,
			},
		}
	}

	lkind := classifyMode(linfo.Mode())
	isSym := lkind == KindSymlink
	effInfo := linfo
	effKind := lkind
	var target string

	if isSym {
		if tgt, err := os.Readlink(fullOS); err == nil {
			target = filepath.ToSlash(tgt)
		}
		if follow {
			if sinfo, serr := os.Stat(fullOS); serr == nil {
				effInfo = sinfo
				effKind = classifyMode(sinfo.Mode())
			}
		}
	}

	fid := fileIDFromOS(fullOS, effInfo, follow && isSym && effKind != KindSymlink)
	perm := uint32(effInfo.Mode().Perm())
	if isSym && !follow {
		perm = 0o777
	}
	execBit := effKind == KindFile && isExecFile(name, effInfo)

	shouldDescend := effKind == KindDir && (!isSym || follow)
	var ancID FileID
	if shouldDescend {
		ancID = fid
	}

	return resolvedDirItem{
		entry: Entry{
			FullPath:   fullSlash,
			RelPath:    rel,
			Name:       name,
			Kind:       effKind,
			Size:       effInfo.Size(),
			Mode:       perm,
			Executable: execBit,
			MTimeNs:    effInfo.ModTime().UnixNano(),
			Target:     target,
			FileID:     fid,
			Depth:      depth,
		},
		isSymlink:     isSym,
		shouldDescend: shouldDescend,
		ancID:         ancID,
	}
}

func matchesExt(name string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	dot := -1
	for i := len(name) - 1; i > 0; i-- {
		if name[i] == '.' {
			dot = i
			break
		}
	}
	if dot < 0 || dot == len(name)-1 {
		return false
	}
	ext := name[dot+1:]
	for _, want := range exts {
		if ext == want {
			return true
		}
	}
	return false
}

func matchesTypes(k EntryKind, types []EntryKind) bool {
	if len(types) == 0 {
		return true
	}
	for _, t := range types {
		if k == t {
			return true
		}
	}
	return false
}

func fileMatchesRegex(fullPath string, re *regexx.Regex) bool {
	f, err := os.Open(fullPath)
	if err != nil {
		return false
	}
	defer f.Close()

	// Stream line-by-line or read whole file if moderate; chunked line check handles large files in bounded memory.
	br := coreio.NewBufReader(f)
	matcher := re.NewMatcher()
	var lineBuf []byte
	for {
		line, rerr := br.ReadLineInto(lineBuf)
		if len(line) > 0 {
			clean := coreio.StripEOL(line)
			if matcher.Match(clean) {
				return true
			}
			lineBuf = line[:0]
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return false
		}
	}
	return false
}

func matchesEntryFilters(ent Entry, opts WalkOptions) bool {
	if !matchesTypes(ent.Kind, opts.Types) {
		return false
	}
	if len(opts.Exts) > 0 {
		if ent.Kind != KindFile || !matchesExt(ent.Name, opts.Exts) {
			return false
		}
	}
	if opts.Grep != nil {
		if ent.Kind != KindFile || !fileMatchesRegex(filepath.FromSlash(ent.FullPath), opts.Grep) {
			return false
		}
	}
	return true
}

// Walk traverses root deterministically and returns all matching entries.
func Walk(root string, opts WalkOptions) (WalkResult, error) {
	var res WalkResult
	hadWarn, err := WalkStream(root, opts, func(ent Entry) error {
		res.Entries = append(res.Entries, ent)
		return nil
	})
	res.HadWarnings = hadWarn
	return res, err
}

// WalkStream traverses root deterministically using an explicit stack, closing every directory
// handle immediately after reading entries, and invoking fn in deterministic pre-order.
func WalkStream(root string, opts WalkOptions, fn func(Entry) error) (hadWarnings bool, err error) {
	if root == "" {
		root = "."
	}

	var rootInfo os.FileInfo
	var rerr error
	if opts.FollowSymlinks {
		rootInfo, rerr = os.Stat(root)
	} else {
		rootInfo, rerr = os.Lstat(root)
	}
	if rerr != nil {
		return false, rerr
	}

	rootKind := classifyMode(rootInfo.Mode())
	rootSlash := NormalizeDisplayPath(root)
	rootID := fileIDFromOS(root, rootInfo, opts.FollowSymlinks)

	if rootKind != KindDir || opts.MaxDepth == 0 {
		ent := Entry{
			FullPath:   rootSlash,
			RelPath:    rootSlash,
			Name:       filepath.Base(root),
			Kind:       rootKind,
			Size:       rootInfo.Size(),
			Mode:       uint32(rootInfo.Mode().Perm()),
			Executable: rootKind == KindFile && isExecFile(filepath.Base(root), rootInfo),
			MTimeNs:    rootInfo.ModTime().UnixNano(),
			FileID:     rootID,
			Depth:      0,
		}
		if rootKind == KindSymlink {
			if tgt, terr := os.Readlink(root); terr == nil {
				ent.Target = filepath.ToSlash(tgt)
			}
			if !opts.FollowSymlinks {
				ent.Mode = 0o777
			}
		}
		if matchesEntryFilters(ent, opts) {
			if cbErr := fn(ent); cbErr != nil {
				return false, cbErr
			}
		}
		return false, nil
	}

	var stack []dirFrame
	var igStack []ignoreScope
	var ancestors []FileID

	warn := func(msg string) {
		hadWarnings = true
		if opts.OnWarn != nil {
			opts.OnWarn(msg)
		}
	}

	pushDir := func(dirOSPath, relPrefix string, depth int, fid FileID) {
		rawEntries, derr := readAndCloseDir(dirOSPath)
		if derr != nil {
			warn("WARN unreadable: " + NormalizeDisplayPath(dirOSPath))
			return
		}
		sortx.SortStable(rawEntries, func(a, b os.DirEntry) int {
			return coreio.CompareStrings(a.Name(), b.Name())
		})

		items := make([]resolvedDirItem, len(rawEntries))
		for i, de := range rawEntries {
			items[i] = resolveEntry(dirOSPath, relPrefix, depth+1, de, opts.FollowSymlinks)
		}

		hasIg := false
		if !opts.NoIgnore {
			if sc, ok := parseGitignoreScope(dirOSPath, relPrefix); ok {
				igStack = append(igStack, *sc)
				hasIg = true
			}
		}

		ancPushed := false
		if fid.Dev != 0 || fid.Ino != 0 {
			ancestors = append(ancestors, fid)
			ancPushed = true
		}

		stack = append(stack, dirFrame{
			dirPath:   dirOSPath,
			relPrefix: relPrefix,
			depth:     depth,
			items:     items,
			nextIdx:   0,
			hasIgnore: hasIg,
			ancPushed: ancPushed,
		})
	}

	pushDir(root, "", 0, rootID)

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.nextIdx >= len(top.items) {
			popped := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if popped.hasIgnore {
				igStack = igStack[:len(igStack)-1]
			}
			if popped.ancPushed {
				ancestors = ancestors[:len(ancestors)-1]
			}
			continue
		}

		item := top.items[top.nextIdx]
		top.nextIdx++
		ent := item.entry

		if !opts.IncludeHidden && len(ent.Name) > 0 && ent.Name[0] == '.' {
			continue
		}

		isDirHint := ent.Kind == KindDir
		if !opts.NoIgnore && len(igStack) > 0 && isIgnoredByStack(igStack, ent.RelPath, isDirHint) {
			continue
		}

		if matchesEntryFilters(ent, opts) {
			if cbErr := fn(ent); cbErr != nil {
				return hadWarnings, cbErr
			}
		}

		if item.shouldDescend && (opts.MaxDepth < 0 || top.depth+1 < opts.MaxDepth) {
			if item.isSymlink && opts.FollowSymlinks {
				if containsFileID(ancestors, item.ancID) {
					warn("WARN loop: " + ent.FullPath)
					continue
				}
			}
			pushDir(filepath.FromSlash(ent.FullPath), ent.RelPath, top.depth+1, item.ancID)
		}
	}

	if hadWarnings {
		return true, errors.New("walkx: traversal completed with warnings")
	}
	return false, nil
}
