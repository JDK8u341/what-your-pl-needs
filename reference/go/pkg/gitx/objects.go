package gitx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

// ObjectType identifies Git object kinds matching Packfile v2 type codes.
type ObjectType uint8

const (
	ObjCommit ObjectType = 1
	ObjTree   ObjectType = 2
	ObjBlob   ObjectType = 3
	ObjTag    ObjectType = 4
)

func (t ObjectType) String() string {
	switch t {
	case ObjCommit:
		return "commit"
	case ObjTree:
		return "tree"
	case ObjBlob:
		return "blob"
	case ObjTag:
		return "tag"
	default:
		return "unknown"
	}
}

func ParseObjectType(s string) (ObjectType, error) {
	switch s {
	case "commit":
		return ObjCommit, nil
	case "tree":
		return ObjTree, nil
	case "blob":
		return ObjBlob, nil
	case "tag":
		return ObjTag, nil
	default:
		return 0, errors.New("gitx: invalid object type: " + s)
	}
}

// OID is a 20-byte SHA-1 Git object identifier.
type OID [20]byte

func (o OID) Hex() string {
	return binx.HexEncodeLower(o[:])
}

func (o OID) IsZero() bool {
	var z OID
	return o == z
}

func ParseOID(s string) (OID, error) {
	var o OID
	s = strings.TrimSpace(s)
	if len(s) != 40 {
		return o, errors.New("gitx: OID must be 40 hex chars")
	}
	b, err := binx.HexDecode(s, false)
	if err != nil || len(b) != 20 {
		return o, errors.New("gitx: invalid OID hex")
	}
	copy(o[:], b)
	return o, nil
}

// FrameObject prepends "<type> <size>\0" to body.
func FrameObject(typ ObjectType, body []byte) []byte {
	hdr := typ.String() + " " + string(coreio.FormatIntDecimal(int64(len(body)))) + "\x00"
	out := make([]byte, len(hdr)+len(body))
	copy(out, hdr)
	copy(out[len(hdr):], body)
	return out
}

// HashObject computes Git SHA-1 (<type> <len>\0<body>) via wsx.SHA1Sum.
func HashObject(typ ObjectType, body []byte) OID {
	framed := FrameObject(typ, body)
	return OID(wsx.SHA1Sum(framed))
}

// UnframeObject parses "<type> <size>\0<body>".
func UnframeObject(raw []byte) (ObjectType, []byte, error) {
	nul := bytes.IndexByte(raw, 0)
	if nul < 0 {
		return 0, nil, errors.New("gitx: missing NUL in object header")
	}
	hdr := string(raw[:nul])
	sp := strings.IndexByte(hdr, ' ')
	if sp <= 0 {
		return 0, nil, errors.New("gitx: malformed object header")
	}
	typ, err := ParseObjectType(hdr[:sp])
	if err != nil {
		return 0, nil, err
	}
	sz, ok := coreio.ParseInt64(hdr[sp+1:])
	if !ok || sz < 0 {
		return 0, nil, errors.New("gitx: invalid object size")
	}
	body := raw[nul+1:]
	if int64(len(body)) != sz {
		return 0, nil, errors.New("gitx: object body length mismatch")
	}
	return typ, body, nil
}

func compressZlib(raw []byte) ([]byte, error) {
	var out bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(raw))
	bw := coreio.NewBufWriter(&out)
	lvl := 6
	if len(raw) == 0 {
		lvl = 1
	}
	if err := deflatex.CompressZlib(br, bw, lvl); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decompressZlib(comp []byte) ([]byte, error) {
	var out bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(comp))
	bw := coreio.NewBufWriter(&out)
	if err := deflatex.DecompressZlib(br, bw, 512*1024*1024); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// TreeEntry represents one entry inside a canonical Git tree object.
type TreeEntry struct {
	Mode string // "40000" for directory, "100644" / "100755" / "120000" for files
	Name string
	OID  OID
}

func treeSortKey(e TreeEntry) string {
	if e.Mode == "40000" || e.Mode == "040000" {
		return e.Name + "/"
	}
	return e.Name
}

func normalizeTreeMode(mode string) string {
	if mode == "040000" {
		return "40000"
	}
	return mode
}

// EncodeTree serializes entries using Git's trailing-'/' directory comparison rule and canonical mode "40000".
func EncodeTree(entries []TreeEntry) []byte {
	sorted := make([]TreeEntry, len(entries))
	for i, e := range entries {
		e.Mode = normalizeTreeMode(e.Mode)
		sorted[i] = e
	}
	sortx.SortStable(sorted, func(a, b TreeEntry) int {
		return coreio.CompareStrings(treeSortKey(a), treeSortKey(b))
	})
	var buf bytes.Buffer
	for _, e := range sorted {
		buf.WriteString(e.Mode)
		buf.WriteByte(' ')
		buf.WriteString(e.Name)
		buf.WriteByte(0)
		buf.Write(e.OID[:])
	}
	return buf.Bytes()
}

// ParseTree decodes canonical Git binary tree entries.
func ParseTree(data []byte) ([]TreeEntry, error) {
	var out []TreeEntry
	pos := 0
	for pos < len(data) {
		sp := bytes.IndexByte(data[pos:], ' ')
		if sp <= 0 {
			return nil, errors.New("gitx: malformed tree mode")
		}
		mode := normalizeTreeMode(string(data[pos : pos+sp]))
		pos += sp + 1
		nul := bytes.IndexByte(data[pos:], 0)
		if nul <= 0 {
			return nil, errors.New("gitx: malformed tree filename")
		}
		name := string(data[pos : pos+nul])
		pos += nul + 1
		if pos+20 > len(data) {
			return nil, errors.New("gitx: truncated tree entry OID")
		}
		var oid OID
		copy(oid[:], data[pos:pos+20])
		pos += 20
		out = append(out, TreeEntry{Mode: mode, Name: name, OID: oid})
	}
	return out, nil
}

// CommitData holds canonical Git commit object fields.
type CommitData struct {
	Tree      OID
	Parents   []OID
	Author    string
	Committer string
	Message   string
}

func EncodeCommit(c CommitData) []byte {
	var buf bytes.Buffer
	buf.WriteString("tree ")
	buf.WriteString(c.Tree.Hex())
	buf.WriteByte('\n')
	for _, p := range c.Parents {
		buf.WriteString("parent ")
		buf.WriteString(p.Hex())
		buf.WriteByte('\n')
	}
	author := c.Author
	if author == "" {
		author = "WYPN User <wypn@example.com> 1700000000 +0000"
	}
	committer := c.Committer
	if committer == "" {
		committer = author
	}
	buf.WriteString("author ")
	buf.WriteString(author)
	buf.WriteByte('\n')
	buf.WriteString("committer ")
	buf.WriteString(committer)
	buf.WriteByte('\n')
	buf.WriteByte('\n')
	buf.WriteString(c.Message)
	if !strings.HasSuffix(c.Message, "\n") {
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

func ParseCommit(data []byte) (CommitData, error) {
	var c CommitData
	s := string(data)
	sep := strings.Index(s, "\n\n")
	var hdrPart string
	if sep < 0 {
		hdrPart = s
	} else {
		hdrPart = s[:sep]
		c.Message = s[sep+2:]
	}
	lines := strings.Split(hdrPart, "\n")
	for _, ln := range lines {
		if strings.HasPrefix(ln, "tree ") {
			oid, err := ParseOID(ln[5:])
			if err != nil {
				return c, err
			}
			c.Tree = oid
		} else if strings.HasPrefix(ln, "parent ") {
			oid, err := ParseOID(ln[7:])
			if err != nil {
				return c, err
			}
			c.Parents = append(c.Parents, oid)
		} else if strings.HasPrefix(ln, "author ") {
			c.Author = ln[7:]
		} else if strings.HasPrefix(ln, "committer ") {
			c.Committer = ln[10:]
		}
	}
	if c.Tree.IsZero() {
		return c, errors.New("gitx: commit missing tree")
	}
	return c, nil
}

func PrettyPrintObject(typ ObjectType, data []byte) string {
	switch typ {
	case ObjBlob, ObjCommit, ObjTag:
		return string(data)
	case ObjTree:
		entries, err := ParseTree(data)
		if err != nil {
			return ""
		}
		var b strings.Builder
		for _, e := range entries {
			modeStr := e.Mode
			kind := "blob"
			if modeStr == "40000" {
				modeStr = "040000"
				kind = "tree"
			}
			b.WriteString(modeStr)
			b.WriteByte(' ')
			b.WriteString(kind)
			b.WriteByte(' ')
			b.WriteString(e.OID.Hex())
			b.WriteByte('\t')
			b.WriteString(e.Name)
			b.WriteByte('\n')
		}
		return b.String()
	default:
		return ""
	}
}

// ObjectStore manages loose objects and Packfile v2 pairs under <gitDir>/objects.
type ObjectStore struct {
	gitDir string
	objDir string
	packs  []*PackIndexPair
}

func OpenObjectStore(gitDir string) (*ObjectStore, error) {
	s := &ObjectStore{
		gitDir: gitDir,
		objDir: filepath.Join(gitDir, "objects"),
	}
	if err := s.ReloadPacks(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *ObjectStore) Close() {
	for _, p := range s.packs {
		p.Close()
	}
	s.packs = nil
}

func (s *ObjectStore) ReloadPacks() error {
	s.Close()
	packDir := filepath.Join(s.objDir, "pack")
	ents, err := os.ReadDir(packDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".idx") {
			names = append(names, e.Name())
		}
	}
	sortx.SortStable(names, coreio.CompareStrings)
	for _, idxName := range names {
		idxPath := filepath.Join(packDir, idxName)
		packPath := strings.TrimSuffix(idxPath, ".idx") + ".pack"
		pair, err := OpenPackIndexPair(packPath, idxPath)
		if err != nil {
			s.Close()
			return err
		}
		s.packs = append(s.packs, pair)
	}
	return nil
}

func (s *ObjectStore) loosePath(oid OID) string {
	h := oid.Hex()
	return filepath.Join(s.objDir, h[:2], h[2:])
}

func (s *ObjectStore) WriteLooseObject(typ ObjectType, body []byte) (OID, error) {
	framed := FrameObject(typ, body)
	oid := OID(wsx.SHA1Sum(framed))
	dst := s.loosePath(oid)
	if _, err := os.Stat(dst); err == nil {
		return oid, nil
	}
	comp, err := compressZlib(framed)
	if err != nil {
		return OID{}, err
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return OID{}, err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, comp, 0o444); err != nil {
		return OID{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		// Could be concurrent write / existing read-only file
		if _, serr := os.Stat(dst); serr == nil {
			return oid, nil
		}
		return OID{}, err
	}
	return oid, nil
}

func (s *ObjectStore) ReadObject(oid OID) (ObjectType, []byte, error) {
	lp := s.loosePath(oid)
	if rawComp, err := os.ReadFile(lp); err == nil {
		raw, err := decompressZlib(rawComp)
		if err != nil {
			return 0, nil, err
		}
		typ, body, err := UnframeObject(raw)
		if err != nil {
			return 0, nil, err
		}
		if HashObject(typ, body) != oid {
			return 0, nil, errors.New("gitx: loose object SHA-1 mismatch: " + oid.Hex())
		}
		return typ, body, nil
	}
	for _, p := range s.packs {
		typ, data, found, err := p.ReadByOID(oid)
		if err != nil {
			return 0, nil, err
		}
		if found {
			return typ, data, nil
		}
	}
	return 0, nil, errors.New("gitx: object not found: " + oid.Hex())
}

func (s *ObjectStore) HasObject(oid OID) bool {
	if _, err := os.Stat(s.loosePath(oid)); err == nil {
		return true
	}
	for _, p := range s.packs {
		if _, ok := p.lookupOID(oid); ok {
			return true
		}
	}
	return false
}

func (s *ObjectStore) ListLooseOIDs() ([]OID, error) {
	ents, err := os.ReadDir(s.objDir)
	if err != nil {
		return nil, err
	}
	var out []OID
	for _, fan := range ents {
		if !fan.IsDir() || len(fan.Name()) != 2 {
			continue
		}
		if _, err := binx.HexDecode(fan.Name(), false); err != nil {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(s.objDir, fan.Name()))
		if err != nil {
			continue
		}
		for _, f := range sub {
			if f.IsDir() || len(f.Name()) != 38 {
				continue
			}
			oid, err := ParseOID(fan.Name() + f.Name())
			if err == nil {
				out = append(out, oid)
			}
		}
	}
	return out, nil
}

func (s *ObjectStore) ListPackOIDs() []OID {
	seen := mapx.NewStringMap[bool]()
	var out []OID
	for _, p := range s.packs {
		for _, e := range p.entries {
			h := e.oid.Hex()
			if !seen.Has(h) {
				seen.Put(h, true)
				out = append(out, e.oid)
			}
		}
	}
	return out
}

func (s *ObjectStore) DeleteLooseObject(oid OID) error {
	lp := s.loosePath(oid)
	_ = os.Chmod(lp, 0o644)
	err := os.Remove(lp)
	if err != nil && !os.IsNotExist(err) && err != io.EOF {
		return err
	}
	return nil
}

func initGitxDeps() {
	_ = cryptox.SHA256Sum(nil)
}
