package backupx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/aeadx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/snapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

const (
	aeadMagic      = "WYPNBK01"
	aeadChunkCap   = 64 * 1024
	maxDecompBytes = uint64(2) << 30 // 2 GiB safety limit
)

// BackupOpts configures full backup creation.
type BackupOpts struct {
	SrcDir       string
	OutArchive   string
	ManifestPath string
	Encrypt      bool
	KeyHex       string
	NoIgnore     bool
}

// IncOpts configures incremental backup creation.
type IncOpts struct {
	SrcDir           string
	BaseManifestPath string
	OutArchive       string
	ManifestPath     string
	Encrypt          bool
	KeyHex           string
	NoIgnore         bool
}

// RestoreOpts configures backup restoration.
type RestoreOpts struct {
	ArchivePath     string
	BaseArchivePath string
	ManifestPath    string
	DestDir         string
	KeyHex          string
	RequireEncrypt  bool
}

// VerifyOpts configures backup verification.
type VerifyOpts struct {
	ArchivePath  string
	ManifestPath string
	KeyHex       string
}

// BackupSummary is emitted for create / incremental.
type BackupSummary struct {
	Mode         string
	Entries      int
	Packed       int
	Deleted      int
	ArchiveBytes int64
	MerkleRoot   string
}

// RestoreSummary is emitted for restore.
type RestoreSummary struct {
	Restored   int
	Deleted    int
	MerkleRoot string
}

type SignedManifest struct {
	Version         int
	Mode            string
	NoIgnore        bool
	MerkleRoot      string
	DeletedFromBase []string
	Snapshot        snapx.Snapshot
	MacAlg          string
	Mac             string
}

func parseKeyHex(hexStr string) ([aeadx.KeySize]byte, bool, error) {
	var key [aeadx.KeySize]byte
	if hexStr == "" {
		return key, false, nil
	}
	if len(hexStr) != 64 {
		return key, false, errors.New("backupx: --key must be 64 hex chars")
	}
	dec, err := binx.HexDecode(hexStr, false)
	if err != nil || len(dec) != aeadx.KeySize {
		return key, false, errors.New("backupx: invalid --key hex")
	}
	copy(key[:], dec)
	return key, true, nil
}

func snapshotToJSONValue(s snapx.Snapshot) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("version", jsonx.IntVal(int64(s.Version)))
	obj.ObjSet("merkle_root", jsonx.StringVal(s.MerkleRoot))
	arr := make([]*jsonx.Value, 0, len(s.Entries))
	for _, e := range s.Entries {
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
		arr = append(arr, eo)
	}
	obj.ObjSet("entries", jsonx.ArrayVal(arr))
	return obj
}

func jsonValueToSnapshot(v *jsonx.Value) (snapx.Snapshot, error) {
	raw, err := jsonx.EncodeCanonicalJCS(v)
	if err != nil {
		return snapx.Snapshot{}, err
	}
	return snapx.ParseSnapshotBytes(raw)
}

func buildManifestUnsignedObj(m SignedManifest) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("version", jsonx.IntVal(1))
	obj.ObjSet("mode", jsonx.StringVal(m.Mode))
	obj.ObjSet("no_ignore", jsonx.BoolVal(m.NoIgnore))
	obj.ObjSet("merkle_root", jsonx.StringVal(m.MerkleRoot))
	delArr := make([]*jsonx.Value, 0, len(m.DeletedFromBase))
	for _, p := range m.DeletedFromBase {
		delArr = append(delArr, jsonx.StringVal(p))
	}
	obj.ObjSet("deleted_from_base", jsonx.ArrayVal(delArr))
	obj.ObjSet("snapshot", snapshotToJSONValue(m.Snapshot))
	obj.ObjSet("mac_alg", jsonx.StringVal(m.MacAlg))
	return obj
}

func encodeAndSignManifest(m SignedManifest, key [32]byte, hasKey bool) ([]byte, error) {
	if hasKey {
		m.MacAlg = "hmac-sha256"
	} else {
		m.MacAlg = "sha256"
	}
	obj := buildManifestUnsignedObj(m)
	payload, err := jsonx.EncodeCanonicalJCS(obj)
	if err != nil {
		return nil, err
	}
	var sum [32]byte
	if hasKey {
		sum = cryptox.HMACSHA256(key[:], payload)
	} else {
		sum = cryptox.SHA256Sum(payload)
	}
	obj.ObjSet("mac", jsonx.StringVal(binx.HexEncodeLower(sum[:])))
	out, err := jsonx.EncodeCanonicalJCS(obj)
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func loadAndVerifyManifest(path string, key [32]byte, hasKey bool) (SignedManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SignedManifest{}, err
	}
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return SignedManifest{}, errors.New("backupx: invalid manifest JSON")
	}

	modeV, ok := v.ObjGet("mode")
	if !ok || modeV.Kind != jsonx.KindString {
		return SignedManifest{}, errors.New("backupx: manifest missing mode")
	}
	noIgnV, ok := v.ObjGet("no_ignore")
	noIgn := ok && noIgnV.Kind == jsonx.KindBool && noIgnV.Bool
	merkleV, ok := v.ObjGet("merkle_root")
	if !ok || merkleV.Kind != jsonx.KindString {
		return SignedManifest{}, errors.New("backupx: manifest missing merkle_root")
	}
	macAlgV, ok := v.ObjGet("mac_alg")
	if !ok || macAlgV.Kind != jsonx.KindString {
		return SignedManifest{}, errors.New("backupx: manifest missing mac_alg")
	}
	macV, ok := v.ObjGet("mac")
	if !ok || macV.Kind != jsonx.KindString {
		return SignedManifest{}, errors.New("backupx: manifest missing mac")
	}
	snapV, ok := v.ObjGet("snapshot")
	if !ok {
		return SignedManifest{}, errors.New("backupx: manifest missing snapshot")
	}
	snap, err := jsonValueToSnapshot(snapV)
	if err != nil {
		return SignedManifest{}, err
	}

	var deleted []string
	if delV, ok := v.ObjGet("deleted_from_base"); ok {
		if delV.Kind != jsonx.KindArray {
			return SignedManifest{}, errors.New("backupx: manifest deleted_from_base not array")
		}
		for _, item := range delV.Arr {
			if item.Kind != jsonx.KindString {
				return SignedManifest{}, errors.New("backupx: manifest deleted_from_base item not string")
			}
			deleted = append(deleted, item.Str)
		}
	}

	m := SignedManifest{
		Version:         1,
		Mode:            modeV.Str,
		NoIgnore:        noIgn,
		MerkleRoot:      merkleV.Str,
		DeletedFromBase: deleted,
		Snapshot:        snap,
		MacAlg:          macAlgV.Str,
		Mac:             macV.Str,
	}

	unsignedPayload, err := jsonx.EncodeCanonicalJCS(buildManifestUnsignedObj(m))
	if err != nil {
		return SignedManifest{}, err
	}
	gotMac, err := binx.HexDecode(m.Mac, false)
	if err != nil || len(gotMac) != 32 {
		return SignedManifest{}, errors.New("backupx: invalid manifest mac hex")
	}

	switch m.MacAlg {
	case "hmac-sha256":
		if !hasKey {
			return SignedManifest{}, errors.New("backupx: --key required to verify HMAC manifest")
		}
		exp := cryptox.HMACSHA256(key[:], unsignedPayload)
		if !cryptox.ConstantTimeEqual(exp[:], gotMac) {
			return SignedManifest{}, errors.New("backupx: manifest HMAC verification failed")
		}
	case "sha256":
		exp := cryptox.SHA256Sum(unsignedPayload)
		if !cryptox.ConstantTimeEqual(exp[:], gotMac) {
			return SignedManifest{}, errors.New("backupx: manifest SHA-256 verification failed")
		}
	default:
		return SignedManifest{}, errors.New("backupx: unknown manifest mac_alg")
	}

	if snap.MerkleRoot != m.MerkleRoot {
		return SignedManifest{}, errors.New("backupx: manifest merkle_root mismatch")
	}
	return m, nil
}

// buildSnapshotFromWalk constructs a snapx.Snapshot honoring NoIgnore consistently for both backup and restore verification.
func buildSnapshotFromWalk(srcDir string, noIgnore bool) (snapx.Snapshot, []walkx.Entry, error) {
	info, err := os.Lstat(srcDir)
	if err != nil {
		return snapx.Snapshot{}, nil, err
	}
	if !info.IsDir() {
		return snapx.Snapshot{}, nil, errors.New("backupx: source is not a directory")
	}

	res, err := walkx.Walk(srcDir, walkx.WalkOptions{
		MaxDepth:       -1,
		IncludeHidden:  true,
		NoIgnore:       noIgnore,
		FollowSymlinks: false,
	})
	if err != nil {
		return snapx.Snapshot{}, nil, err
	}

	nonEmptyDirs := mapx.NewStringMap[bool]()
	for _, ent := range res.Entries {
		p := parentSlash(ent.RelPath)
		if p != "" {
			nonEmptyDirs.Put(p, true)
		}
	}

	snapEntries := make([]snapx.SnapEntry, 0, len(res.Entries))
	packedEntries := make([]walkx.Entry, 0, len(res.Entries))
	for _, ent := range res.Entries {
		switch ent.Kind {
		case walkx.KindDir:
			if nonEmptyDirs.Has(ent.RelPath) {
				continue
			}
			snapEntries = append(snapEntries, snapx.SnapEntry{
				Path:   ent.RelPath,
				Type:   "dir",
				Mode:   "0755",
				SHA256: "",
			})
			packedEntries = append(packedEntries, ent)
		case walkx.KindSymlink:
			sum := cryptox.SHA256Sum([]byte(ent.Target))
			snapEntries = append(snapEntries, snapx.SnapEntry{
				Path:   ent.RelPath,
				Type:   "symlink",
				Size:   int64(len(ent.Target)),
				Mode:   "0777",
				Target: ent.Target,
				SHA256: binx.HexEncodeLower(sum[:]),
			})
			packedEntries = append(packedEntries, ent)
		case walkx.KindFile:
			sz, dig, herr := snapx.HashFileStreaming(filepath.FromSlash(ent.FullPath))
			if herr != nil {
				return snapx.Snapshot{}, nil, herr
			}
			mode := "0644"
			if ent.Executable {
				mode = "0755"
			} else if (ent.Mode & 0o200) == 0 {
				mode = "0444"
			}
			snapEntries = append(snapEntries, snapx.SnapEntry{
				Path:    ent.RelPath,
				Type:    "file",
				Size:    sz,
				Mode:    mode,
				MTimeNs: ent.MTimeNs,
				SHA256:  dig,
			})
			packedEntries = append(packedEntries, ent)
		}
	}

	sortx.SortStable(snapEntries, func(a, b snapx.SnapEntry) int {
		return coreio.CompareStrings(a.Path, b.Path)
	})
	sortx.SortStable(packedEntries, func(a, b walkx.Entry) int {
		return coreio.CompareStrings(a.RelPath, b.RelPath)
	})

	snap := snapx.Snapshot{
		Version:    1,
		MerkleRoot: snapx.ComputeMerkleRoot(snapEntries),
		Entries:    snapEntries,
	}
	return snap, packedEntries, nil
}

func parentSlash(rel string) string {
	idx := strings.LastIndexByte(rel, '/')
	if idx <= 0 {
		return ""
	}
	return rel[:idx]
}

// writeTarGz writes tar entries compressed with gzip directly into dstW in streaming fashion.
func writeTarGz(entries []walkx.Entry, dstW io.Writer) error {
	pr, pw := io.Pipe()
	tarErrCh := make(chan error, 1)

	go func() {
		bw := coreio.NewBufWriter(pw)
		tw := tarx.NewWriter(bw)
		var runErr error
		for _, ent := range entries {
			if runErr != nil {
				break
			}
			var hdr tarx.Header
			hdr.Path = ent.RelPath
			if ent.MTimeNs > 0 {
				hdr.MTime = uint64(ent.MTimeNs / 1_000_000_000)
			}
			switch ent.Kind {
			case walkx.KindDir:
				hdr.Typeflag = tarx.TypeDir
				hdr.Mode = 0o755
				if !strings.HasSuffix(hdr.Path, "/") {
					hdr.Path += "/"
				}
				runErr = tw.WriteHeader(&hdr)
			case walkx.KindSymlink:
				hdr.Typeflag = tarx.TypeSymlink
				hdr.Mode = 0o777
				hdr.Linkname = ent.Target
				runErr = tw.WriteHeader(&hdr)
			case walkx.KindFile:
				hdr.Typeflag = tarx.TypeReg
				var mode uint64 = 0o644
				if ent.Executable {
					mode = 0o755
				}
				hdr.Mode = mode
				info, serr := os.Stat(filepath.FromSlash(ent.FullPath))
				if serr != nil {
					runErr = serr
					break
				}
				hdr.Size = uint64(info.Size())
				if herr := tw.WriteHeader(&hdr); herr != nil {
					runErr = herr
					break
				}
				f, ferr := os.Open(filepath.FromSlash(ent.FullPath))
				if ferr != nil {
					runErr = ferr
					break
				}
				if perr := tw.WritePayload(coreio.NewBufReader(f)); perr != nil {
					_ = f.Close()
					runErr = perr
					break
				}
				_ = f.Close()
			}
		}
		if runErr == nil {
			runErr = tw.Close()
		}
		if runErr == nil {
			runErr = bw.Flush()
		}
		_ = pw.CloseWithError(runErr)
		tarErrCh <- runErr
	}()

	gzBW := coreio.NewBufWriter(dstW)
	gzErr := deflatex.CompressGzip(coreio.NewBufReader(pr), gzBW, 6)
	_ = pr.CloseWithError(gzErr)
	tarErr := <-tarErrCh
	if gzErr != nil {
		return gzErr
	}
	if tarErr != nil {
		return tarErr
	}
	return gzBW.Flush()
}

func makeChunkNonce(base [aeadx.NonceSize]byte, seq uint64) [aeadx.NonceSize]byte {
	var out [aeadx.NonceSize]byte
	copy(out[:], base[:])
	for k := 0; k < 8; k++ {
		out[4+k] ^= byte(seq >> uint((7-k)*8))
	}
	return out
}

func makeChunkAAD(seq uint64, isFinal bool) []byte {
	aad := make([]byte, 0, 8+8+1)
	aad = append(aad, aeadMagic...)
	aad = cborx.AppendBE64(aad, seq)
	if isFinal {
		aad = append(aad, 1)
	} else {
		aad = append(aad, 0)
	}
	return aad
}

type chunkedAEADWriter struct {
	w         io.Writer
	key       [aeadx.KeySize]byte
	baseNonce [aeadx.NonceSize]byte
	buf       []byte
	seq       uint64
}

func newChunkedAEADWriter(w io.Writer, key [aeadx.KeySize]byte) (*chunkedAEADWriter, error) {
	var baseNonce [aeadx.NonceSize]byte
	if err := (logx.SystemEntropy{}).ReadBytes(baseNonce[:]); err != nil {
		return nil, err
	}
	hdr := make([]byte, 0, 8+4+aeadx.NonceSize)
	hdr = append(hdr, aeadMagic...)
	hdr = cborx.AppendBE32(hdr, uint32(aeadChunkCap))
	hdr = append(hdr, baseNonce[:]...)
	if err := writeAll(w, hdr); err != nil {
		return nil, err
	}
	return &chunkedAEADWriter{
		w:         w,
		key:       key,
		baseNonce: baseNonce,
		buf:       make([]byte, 0, aeadChunkCap),
	}, nil
}

func (cw *chunkedAEADWriter) emitChunk(pt []byte, isFinal bool) error {
	nonce := makeChunkNonce(cw.baseNonce, cw.seq)
	aad := makeChunkAAD(cw.seq, isFinal)
	ct := aeadx.Seal(cw.key, nonce, pt, aad)
	cw.seq++
	var lenBuf [4]byte
	cborx.WriteBE32(lenBuf[:], uint32(len(ct)))
	if err := writeAll(cw.w, lenBuf[:]); err != nil {
		return err
	}
	return writeAll(cw.w, ct)
}

func (cw *chunkedAEADWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		avail := aeadChunkCap - len(cw.buf)
		if avail == 0 {
			if err := cw.emitChunk(cw.buf, false); err != nil {
				return written, err
			}
			cw.buf = cw.buf[:0]
			avail = aeadChunkCap
		}
		n := len(p)
		if n > avail {
			n = avail
		}
		cw.buf = append(cw.buf, p[:n]...)
		p = p[n:]
		written += n
	}
	return written, nil
}

func (cw *chunkedAEADWriter) Close() error {
	return cw.emitChunk(cw.buf, true)
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if n > 0 {
			data = data[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func writeArchiveFile(entries []walkx.Entry, outArchive string, encrypt bool, key [aeadx.KeySize]byte) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(outArchive), 0o755); err != nil {
		return 0, err
	}
	tmpPath := outArchive + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	cleanTmp := true
	defer func() {
		if cleanTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	var targetW io.Writer = f
	var aeadW *chunkedAEADWriter
	if encrypt {
		aeadW, err = newChunkedAEADWriter(f, key)
		if err != nil {
			_ = f.Close()
			return 0, err
		}
		targetW = aeadW
	}

	if err := writeTarGz(entries, targetW); err != nil {
		_ = f.Close()
		return 0, err
	}
	if aeadW != nil {
		if err := aeadW.Close(); err != nil {
			_ = f.Close()
			return 0, err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, err
	}
	sz := st.Size()
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpPath, outArchive); err != nil {
		return 0, err
	}
	cleanTmp = false
	return sz, nil
}

// CreateBackup creates a full backup archive and signed manifest.
func CreateBackup(opts BackupOpts) (BackupSummary, error) {
	key, hasKey, err := parseKeyHex(opts.KeyHex)
	if err != nil {
		return BackupSummary{}, err
	}
	if opts.Encrypt && !hasKey {
		return BackupSummary{}, errors.New("backupx: --encrypt requires --key")
	}
	snap, entries, err := buildSnapshotFromWalk(opts.SrcDir, opts.NoIgnore)
	if err != nil {
		return BackupSummary{}, err
	}
	arcBytes, err := writeArchiveFile(entries, opts.OutArchive, opts.Encrypt, key)
	if err != nil {
		return BackupSummary{}, err
	}

	m := SignedManifest{
		Version:         1,
		Mode:            "full",
		NoIgnore:        opts.NoIgnore,
		MerkleRoot:      snap.MerkleRoot,
		DeletedFromBase: []string{},
		Snapshot:        snap,
	}
	rawMan, err := encodeAndSignManifest(m, key, hasKey)
	if err != nil {
		return BackupSummary{}, err
	}
	if err := snapx.WriteFileAtomic(opts.ManifestPath, rawMan); err != nil {
		return BackupSummary{}, err
	}
	return BackupSummary{
		Mode:         "full",
		Entries:      len(entries),
		ArchiveBytes: arcBytes,
		MerkleRoot:   snap.MerkleRoot,
	}, nil
}

// CreateIncremental creates an incremental backup archive relative to BaseManifestPath.
func CreateIncremental(opts IncOpts) (BackupSummary, error) {
	key, hasKey, err := parseKeyHex(opts.KeyHex)
	if err != nil {
		return BackupSummary{}, err
	}
	if opts.Encrypt && !hasKey {
		return BackupSummary{}, errors.New("backupx: --encrypt requires --key")
	}

	baseMan, err := loadAndVerifyManifest(opts.BaseManifestPath, key, hasKey)
	if err != nil {
		return BackupSummary{}, err
	}
	curSnap, allEntries, err := buildSnapshotFromWalk(opts.SrcDir, opts.NoIgnore)
	if err != nil {
		return BackupSummary{}, err
	}
	diff := snapx.DiffSnapshots(baseMan.Snapshot, curSnap)

	packSet := mapx.NewStringMap[bool]()
	for _, p := range diff.Added {
		packSet.Put(p, true)
	}
	for _, p := range diff.Modified {
		packSet.Put(p, true)
	}
	for _, p := range diff.ModeChanged {
		packSet.Put(p, true)
	}
	deleted := append([]string(nil), diff.Deleted...)
	for _, r := range diff.Renamed {
		packSet.Put(r.To, true)
		deleted = append(deleted, r.From)
	}

	packed := make([]walkx.Entry, 0, packSet.Len())
	for _, ent := range allEntries {
		if packSet.Has(ent.RelPath) {
			packed = append(packed, ent)
		}
	}

	sortx.SortStable(deleted, coreio.CompareStrings)

	if _, err := writeArchiveFile(packed, opts.OutArchive, opts.Encrypt, key); err != nil {
		return BackupSummary{}, err
	}

	m := SignedManifest{
		Version:         1,
		Mode:            "incremental",
		NoIgnore:        opts.NoIgnore,
		MerkleRoot:      curSnap.MerkleRoot,
		DeletedFromBase: deleted,
		Snapshot:        curSnap,
	}
	rawMan, err := encodeAndSignManifest(m, key, hasKey)
	if err != nil {
		return BackupSummary{}, err
	}
	if err := snapx.WriteFileAtomic(opts.ManifestPath, rawMan); err != nil {
		return BackupSummary{}, err
	}
	return BackupSummary{
		Mode:       "incremental",
		Packed:     len(packed),
		Deleted:    len(deleted),
		MerkleRoot: curSnap.MerkleRoot,
	}, nil
}

func isArchiveEncrypted(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var magic [8]byte
	n, err := io.ReadFull(f, magic[:])
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return n == 8 && string(magic[:]) == aeadMagic, nil
}

// decryptChunkedAEADToStream authenticates and decrypts archivePath into dstW in bounded memory.
func decryptChunkedAEADToStream(archivePath string, key [aeadx.KeySize]byte, dstW io.Writer) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	var hdr [24]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return errors.New("backupx: truncated encrypted header")
	}
	if string(hdr[0:8]) != aeadMagic {
		return errors.New("backupx: bad encrypted header magic")
	}
	chunkCap := cborx.ReadBE32(hdr[8:12])
	if chunkCap == 0 || chunkCap > 16*1024*1024 {
		return errors.New("backupx: invalid encrypted chunk_cap")
	}
	var baseNonce [aeadx.NonceSize]byte
	copy(baseNonce[:], hdr[12:24])

	var lenBuf [4]byte
	if _, err := io.ReadFull(f, lenBuf[:]); err != nil {
		return errors.New("backupx: encrypted archive missing chunk")
	}

	var seq uint64
	ctBuf := make([]byte, int(chunkCap)+aeadx.TagSize)
	var nextLenBuf [4]byte

	for {
		frameLen := cborx.ReadBE32(lenBuf[:])
		if int(frameLen) < aeadx.TagSize || int(frameLen) > len(ctBuf) {
			return errors.New("backupx: invalid AEAD frame length")
		}
		ctSlice := ctBuf[:int(frameLen)]
		if _, err := io.ReadFull(f, ctSlice); err != nil {
			return errors.New("backupx: truncated AEAD chunk")
		}

		// Peek next chunk length header to know definitively whether this chunk is final.
		_, nextErr := io.ReadFull(f, nextLenBuf[:])
		var isFinal bool
		if nextErr == io.EOF {
			isFinal = true
		} else if nextErr != nil {
			return errors.New("backupx: truncated trailing AEAD header")
		} else {
			isFinal = false
		}

		nonce := makeChunkNonce(baseNonce, seq)
		aad := makeChunkAAD(seq, isFinal)
		pt, openErr := aeadx.Open(key, nonce, ctSlice, aad)
		if openErr != nil {
			return errors.New("backupx: AEAD authentication failed")
		}
		if err := writeAll(dstW, pt); err != nil {
			return err
		}
		if isFinal {
			return nil
		}
		seq++
		lenBuf = nextLenBuf
	}
}

// openVerifiedTarGzStage validates AEAD (if encrypted) into a temp .tar.gz or returns the plain .tar.gz path,
// plus a cleanup callback.
func stagePlainTarGz(archivePath string, key [aeadx.KeySize]byte, hasKey bool, requireEnc bool) (string, func(), error) {
	enc, err := isArchiveEncrypted(archivePath)
	if err != nil {
		return "", func() {}, err
	}
	if requireEnc && !enc {
		return "", func() {}, errors.New("backupx: archive is not encrypted")
	}
	if !enc {
		return archivePath, func() {}, nil
	}
	if !hasKey {
		return "", func() {}, errors.New("backupx: --key required for encrypted archive")
	}
	tmpF, err := os.CreateTemp("", "backupx-dec-*.tar.gz")
	if err != nil {
		return "", func() {}, err
	}
	tmpPath := tmpF.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if err := decryptChunkedAEADToStream(archivePath, key, tmpF); err != nil {
		_ = tmpF.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := tmpF.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return tmpPath, cleanup, nil
}

func validateArchiveEntryPathAndSymlinks(entryPath string, typeflag byte, linkname string, knownSymlinks *mapx.Map[string, bool]) (string, error) {
	if strings.ContainsRune(entryPath, '\x00') || strings.ContainsRune(linkname, '\x00') {
		return "", errors.New("backupx: NUL byte in tar entry")
	}
	if strings.Contains(entryPath, "\\") {
		return "", errors.New("backupx: backslash in tar path")
	}
	if strings.HasPrefix(entryPath, "/") {
		return "", errors.New("backupx: absolute path in tar")
	}
	// Trim trailing slash for dirs before checking segments
	trimmed := strings.TrimRight(entryPath, "/")
	if trimmed == "" {
		if typeflag == tarx.TypeDir {
			return "", nil
		}
		return "", errors.New("backupx: empty entry path")
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		return "", errors.New("backupx: drive prefix in tar path")
	}
	jailed, err := pathurl.JailResolve("/jail", trimmed)
	if err != nil || jailed == "/jail" {
		return "", errors.New("backupx: path traversal in tar entry")
	}
	cleanRel := strings.TrimPrefix(jailed, "/jail/")
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return "", errors.New("backupx: path traversal in tar entry")
	}

	// Ensure no parent segment matches an already-seen symlink in this archive
	parts := strings.Split(cleanRel, "/")
	cur := ""
	for i := 0; i < len(parts)-1; i++ {
		if cur == "" {
			cur = parts[i]
		} else {
			cur += "/" + parts[i]
		}
		if knownSymlinks.Has(cur) {
			return "", errors.New("backupx: two-step symlink traversal in archive")
		}
	}

	if _, err := tarx.VerifySafePath(cleanRel, typeflag, linkname); err != nil {
		return "", err
	}

	if typeflag == tarx.TypeSymlink || typeflag == tarx.TypeLink {
		if strings.Contains(linkname, "\\") || strings.HasPrefix(linkname, "/") || (len(linkname) >= 2 && linkname[1] == ':') {
			return "", errors.New("backupx: link target escapes destination root")
		}
		if typeflag == tarx.TypeSymlink {
			parentRel := parentSlash(cleanRel)
			joinedTarget := filepath.ToSlash(linkname)
			if parentRel != "" {
				joinedTarget = parentRel + "/" + joinedTarget
			}
			if _, rerr := pathurl.JailResolve("/jail", joinedTarget); rerr != nil {
				return "", errors.New("backupx: symlink target escapes destination root")
			}
			knownSymlinks.Put(cleanRel, true)
		} else {
			// tarx.TypeLink linkname resolves relative to archive root.
			jailedLink, lerr := pathurl.JailResolve("/jail", filepath.ToSlash(linkname))
			if lerr != nil || jailedLink == "/jail" {
				return "", errors.New("backupx: hardlink target escapes destination root")
			}
			cleanTarget := strings.TrimPrefix(jailedLink, "/jail/")
			tParts := strings.Split(cleanTarget, "/")
			tCur := ""
			for i := 0; i < len(tParts)-1; i++ {
				if tCur == "" {
					tCur = tParts[i]
				} else {
					tCur += "/" + tParts[i]
				}
				if knownSymlinks.Has(tCur) {
					return "", errors.New("backupx: hardlink target traverses symlink")
				}
			}
			if knownSymlinks.Has(cleanTarget) {
				knownSymlinks.Put(cleanRel, true)
			}
		}
	}

	return cleanRel, nil
}

// streamVerifyTarGz streams gz -> tarx, validating Gzip CRC-32, tar headers, and symlink/path containment.
func streamVerifyAndCountTarGz(gzPath string, sharedSymlinks *mapx.Map[string, bool]) (int, error) {
	f, err := os.Open(gzPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	pr, pw := io.Pipe()
	decompErrCh := make(chan error, 1)
	go func() {
		bw := coreio.NewBufWriter(pw)
		derr := deflatex.DecompressGzip(coreio.NewBufReader(f), bw, maxDecompBytes)
		if derr == nil {
			derr = bw.Flush()
		}
		_ = pw.CloseWithError(derr)
		decompErrCh <- derr
	}()

	tr := tarx.NewReader(coreio.NewBufReader(pr))
	knownSymlinks := sharedSymlinks
	if knownSymlinks == nil {
		knownSymlinks = mapx.NewStringMap[bool]()
	}
	count := 0
	var tarErr error
	for {
		hdr, herr := tr.NextHeader()
		if herr == io.EOF {
			break
		}
		if herr != nil {
			tarErr = herr
			break
		}
		cleanRel, verr := validateArchiveEntryPathAndSymlinks(hdr.Path, hdr.Typeflag, hdr.Linkname, knownSymlinks)
		if verr != nil {
			tarErr = verr
			break
		}
		if hdr.Typeflag == tarx.TypeReg {
			if serr := tr.SkipPayload(); serr != nil {
				tarErr = serr
				break
			}
		}
		if cleanRel != "" {
			count++
		}
	}
	_ = pr.CloseWithError(tarErr)
	derr := <-decompErrCh
	if tarErr != nil {
		return 0, tarErr
	}
	if derr != nil {
		return 0, derr
	}
	return count, nil
}

// checkLiveParentsNoSymlink walks each parent path component on disk via Lstat to stop symlink-escape traversal.
func checkLiveParentsNoSymlink(destRoot string, cleanRel string) error {
	parts := strings.Split(cleanRel, "/")
	cur := destRoot
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		st, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				if merr := os.Mkdir(cur, 0o755); merr != nil {
					return merr
				}
				continue
			}
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return errors.New("backupx: ancestor on disk is symlink")
		}
		if !st.IsDir() {
			return errors.New("backupx: ancestor on disk is not directory")
		}
	}
	return nil
}

func extractVerifiedTarGz(gzPath string, destRoot string) (int, error) {
	f, err := os.Open(gzPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	pr, pw := io.Pipe()
	decompErrCh := make(chan error, 1)
	go func() {
		bw := coreio.NewBufWriter(pw)
		derr := deflatex.DecompressGzip(coreio.NewBufReader(f), bw, maxDecompBytes)
		if derr == nil {
			derr = bw.Flush()
		}
		_ = pw.CloseWithError(derr)
		decompErrCh <- derr
	}()

	tr := tarx.NewReader(coreio.NewBufReader(pr))
	knownSymlinks := mapx.NewStringMap[bool]()
	restored := 0
	var tarErr error

	for {
		hdr, herr := tr.NextHeader()
		if herr == io.EOF {
			break
		}
		if herr != nil {
			tarErr = herr
			break
		}
		cleanRel, verr := validateArchiveEntryPathAndSymlinks(hdr.Path, hdr.Typeflag, hdr.Linkname, knownSymlinks)
		if verr != nil {
			tarErr = verr
			break
		}
		if cleanRel == "" {
			continue
		}
		if perr := checkLiveParentsNoSymlink(destRoot, cleanRel); perr != nil {
			tarErr = perr
			break
		}
		fullPath := filepath.Join(destRoot, filepath.FromSlash(cleanRel))
		if existing, lerr := os.Lstat(fullPath); lerr == nil && existing.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(fullPath)
		}

		switch hdr.Typeflag {
		case tarx.TypeDir:
			if merr := os.MkdirAll(fullPath, 0o755); merr != nil {
				tarErr = merr
			}
		case tarx.TypeSymlink:
			_ = os.Remove(fullPath)
			if serr := os.Symlink(filepath.FromSlash(hdr.Linkname), fullPath); serr != nil {
				tarErr = serr
			}
		case tarx.TypeReg:
			tmpF, terr := os.CreateTemp(filepath.Dir(fullPath), ".bk-part-*")
			if terr != nil {
				tarErr = terr
				break
			}
			tmpName := tmpF.Name()
			bw := coreio.NewBufWriter(tmpF)
			rerr := tr.ReadPayload(bw)
			if rerr == nil {
				rerr = bw.Flush()
			}
			if rerr == nil {
				rerr = tmpF.Sync()
			}
			cerr := tmpF.Close()
			if rerr == nil {
				rerr = cerr
			}
			if rerr != nil {
				_ = os.Remove(tmpName)
				tarErr = rerr
				break
			}
			_ = os.Chmod(tmpName, os.FileMode(hdr.Mode)&0o777)
			if rerr := os.Rename(tmpName, fullPath); rerr != nil {
				_ = os.Remove(tmpName)
				tarErr = rerr
			}
		case tarx.TypeLink:
			// Hardlink confined cleanly inside destRoot
			jailedLink, lperr := pathurl.JailResolve("/jail", filepath.ToSlash(hdr.Linkname))
			if lperr != nil || jailedLink == "/jail" {
				tarErr = errors.New("backupx: unsafe hardlink target")
				break
			}
			linkRel := strings.TrimPrefix(jailedLink, "/jail/")
			if err := checkLiveParentsNoSymlink(destRoot, linkRel); err != nil {
				tarErr = err
				break
			}
			_ = os.Remove(fullPath)
			if lerr := os.Link(filepath.Join(destRoot, filepath.FromSlash(linkRel)), fullPath); lerr != nil {
				tarErr = lerr
			}
		default:
			tarErr = errors.New("backupx: unsupported tar entry type")
		}

		if tarErr != nil {
			break
		}
		restored++
	}

	_ = pr.CloseWithError(tarErr)
	derr := <-decompErrCh
	if tarErr != nil {
		return 0, tarErr
	}
	if derr != nil {
		return 0, derr
	}
	return restored, nil
}

// VerifyBackup validates archive (and optional manifest) integrity without writing destination files.
func VerifyBackup(opts VerifyOpts) (int, error) {
	key, hasKey, err := parseKeyHex(opts.KeyHex)
	if err != nil {
		return 0, err
	}
	if opts.ManifestPath != "" {
		if _, err := loadAndVerifyManifest(opts.ManifestPath, key, hasKey); err != nil {
			return 0, err
		}
	}
	gzPath, cleanup, err := stagePlainTarGz(opts.ArchivePath, key, hasKey, false)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	return streamVerifyAndCountTarGz(gzPath, nil)
}

// RestoreBackup validates everything fail-closed BEFORE touching DestDir, then restores atomically.
func RestoreBackup(opts RestoreOpts) (RestoreSummary, error) {
	key, hasKey, err := parseKeyHex(opts.KeyHex)
	if err != nil {
		return RestoreSummary{}, err
	}

	var hasMan bool
	var man SignedManifest
	if opts.ManifestPath != "" {
		man, err = loadAndVerifyManifest(opts.ManifestPath, key, hasKey)
		if err != nil {
			return RestoreSummary{}, err
		}
		hasMan = true
	}

	knownSyms := mapx.NewStringMap[bool]()
	var baseGZ string
	var baseCleanup func()
	if opts.BaseArchivePath != "" {
		baseGZ, baseCleanup, err = stagePlainTarGz(opts.BaseArchivePath, key, hasKey, opts.RequireEncrypt)
		if err != nil {
			return RestoreSummary{}, err
		}
		defer baseCleanup()
		if _, err := streamVerifyAndCountTarGz(baseGZ, knownSyms); err != nil {
			return RestoreSummary{}, err
		}
	}

	arcGZ, arcCleanup, err := stagePlainTarGz(opts.ArchivePath, key, hasKey, opts.RequireEncrypt)
	if err != nil {
		return RestoreSummary{}, err
	}
	defer arcCleanup()
	if _, err := streamVerifyAndCountTarGz(arcGZ, knownSyms); err != nil {
		return RestoreSummary{}, err
	}

	if hasMan {
		for _, delRel := range man.DeletedFromBase {
			jailedDel, verr := pathurl.JailResolve("/jail", delRel)
			if verr != nil || jailedDel == "/jail" {
				return RestoreSummary{}, errors.New("backupx: unsafe deleted_from_base path")
			}
		}
	}

	_, destStatErr := os.Lstat(opts.DestDir)
	destExisted := destStatErr == nil
	if err := os.MkdirAll(opts.DestDir, 0o755); err != nil {
		return RestoreSummary{}, err
	}
	destAbs, err := filepath.Abs(opts.DestDir)
	if err != nil {
		if !destExisted {
			_ = os.RemoveAll(opts.DestDir)
		}
		return RestoreSummary{}, err
	}
	rollbackDest := func() {
		if !destExisted {
			_ = os.RemoveAll(destAbs)
		}
	}

	restored := 0
	if baseGZ != "" {
		n, err := extractVerifiedTarGz(baseGZ, destAbs)
		if err != nil {
			rollbackDest()
			return RestoreSummary{}, err
		}
		restored += n
	}

	n, err := extractVerifiedTarGz(arcGZ, destAbs)
	if err != nil {
		rollbackDest()
		return RestoreSummary{}, err
	}
	restored += n

	deletedCount := 0
	if hasMan {
		for _, delRel := range man.DeletedFromBase {
			jailedDel, _ := pathurl.JailResolve("/jail", delRel)
			cleanRel := strings.TrimPrefix(jailedDel, "/jail/")
			if err := checkLiveParentsNoSymlink(destAbs, cleanRel); err != nil {
				return RestoreSummary{}, err
			}
			full := filepath.Join(destAbs, filepath.FromSlash(cleanRel))
			if err := os.RemoveAll(full); err != nil {
				return RestoreSummary{}, err
			}
			deletedCount++
		}
		// Prune empty parent directories left behind by deleted files if they aren't listed in manifest.Snapshot.
		snapMap := mapx.NewStringMap[bool]()
		for _, e := range man.Snapshot.Entries {
			snapMap.Put(e.Path, true)
		}
		for _, delRel := range man.DeletedFromBase {
			p := parentSlash(delRel)
			for p != "" {
				if snapMap.Has(p) {
					break
				}
				fullP := filepath.Join(destAbs, filepath.FromSlash(p))
				if rerr := os.Remove(fullP); rerr != nil {
					break
				}
				p = parentSlash(p)
			}
		}

		actualSnap, _, err := buildSnapshotFromWalk(destAbs, man.NoIgnore)
		if err != nil {
			return RestoreSummary{}, err
		}
		if actualSnap.MerkleRoot != man.MerkleRoot {
			return RestoreSummary{}, errors.New("backupx: restored merkle_root mismatch")
		}
		return RestoreSummary{
			Restored:   restored,
			Deleted:    deletedCount,
			MerkleRoot: actualSnap.MerkleRoot,
		}, nil
	}

	actualSnap, _, err := buildSnapshotFromWalk(destAbs, false)
	if err != nil {
		return RestoreSummary{}, err
	}
	return RestoreSummary{
		Restored:   restored,
		Deleted:    deletedCount,
		MerkleRoot: actualSnap.MerkleRoot,
	}, nil
}

// CLI implements the `tarbackup` command entrypoint.
func CLI(args []string, stdout, stderr io.Writer) int {
	_ = globx.CompileGlob // explicit #31 dependency link if filters added
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "tarbackup: missing subcommand\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "create":
		var opts BackupOpts
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--src":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup: missing --src value\n")
					return 2
				}
				opts.SrcDir = rest[i]
			case "--out":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup: missing --out value\n")
					return 2
				}
				opts.OutArchive = rest[i]
			case "--manifest":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup: missing --manifest value\n")
					return 2
				}
				opts.ManifestPath = rest[i]
			case "--key":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup: missing --key value\n")
					return 2
				}
				opts.KeyHex = rest[i]
			case "--encrypt":
				opts.Encrypt = true
			case "--no-ignore":
				opts.NoIgnore = true
			default:
				_, _ = io.WriteString(stderr, "tarbackup: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if opts.SrcDir == "" || opts.OutArchive == "" || opts.ManifestPath == "" {
			_, _ = io.WriteString(stderr, "tarbackup create: --src, --out, and --manifest required\n")
			return 2
		}
		if _, _, kerr := parseKeyHex(opts.KeyHex); kerr != nil || (opts.Encrypt && opts.KeyHex == "") {
			_, _ = io.WriteString(stderr, "tarbackup create: invalid or missing --key\n")
			return 2
		}
		sum, err := CreateBackup(opts)
		if err != nil {
			_, _ = io.WriteString(stderr, "tarbackup: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("mode", jsonx.StringVal("full"))
		obj.ObjSet("entries", jsonx.IntVal(int64(sum.Entries)))
		obj.ObjSet("archive_bytes", jsonx.IntVal(sum.ArchiveBytes))
		obj.ObjSet("merkle_root", jsonx.StringVal(sum.MerkleRoot))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "incremental":
		var opts IncOpts
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--src":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup incremental: missing --src value\n")
					return 2
				}
				opts.SrcDir = rest[i]
			case "--base":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup incremental: missing --base value\n")
					return 2
				}
				opts.BaseManifestPath = rest[i]
			case "--out":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup incremental: missing --out value\n")
					return 2
				}
				opts.OutArchive = rest[i]
			case "--manifest":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup incremental: missing --manifest value\n")
					return 2
				}
				opts.ManifestPath = rest[i]
			case "--key":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup incremental: missing --key value\n")
					return 2
				}
				opts.KeyHex = rest[i]
			case "--encrypt":
				opts.Encrypt = true
			case "--no-ignore":
				opts.NoIgnore = true
			default:
				_, _ = io.WriteString(stderr, "tarbackup: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if opts.SrcDir == "" || opts.BaseManifestPath == "" || opts.OutArchive == "" || opts.ManifestPath == "" {
			_, _ = io.WriteString(stderr, "tarbackup incremental: --src, --base, --out, --manifest required\n")
			return 2
		}
		if _, _, kerr := parseKeyHex(opts.KeyHex); kerr != nil || (opts.Encrypt && opts.KeyHex == "") {
			_, _ = io.WriteString(stderr, "tarbackup incremental: invalid or missing --key\n")
			return 2
		}
		sum, err := CreateIncremental(opts)
		if err != nil {
			_, _ = io.WriteString(stderr, "tarbackup: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("mode", jsonx.StringVal("incremental"))
		obj.ObjSet("packed", jsonx.IntVal(int64(sum.Packed)))
		obj.ObjSet("deleted", jsonx.IntVal(int64(sum.Deleted)))
		obj.ObjSet("merkle_root", jsonx.StringVal(sum.MerkleRoot))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "restore":
		var opts RestoreOpts
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--archive":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup restore: missing --archive value\n")
					return 2
				}
				opts.ArchivePath = rest[i]
			case "--base-archive":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup restore: missing --base-archive value\n")
					return 2
				}
				opts.BaseArchivePath = rest[i]
			case "--manifest":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup restore: missing --manifest value\n")
					return 2
				}
				opts.ManifestPath = rest[i]
			case "--dest":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup restore: missing --dest value\n")
					return 2
				}
				opts.DestDir = rest[i]
			case "--key":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup restore: missing --key value\n")
					return 2
				}
				opts.KeyHex = rest[i]
			case "--encrypt":
				opts.RequireEncrypt = true
			default:
				_, _ = io.WriteString(stderr, "tarbackup: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if opts.ArchivePath == "" || opts.DestDir == "" {
			_, _ = io.WriteString(stderr, "tarbackup restore: --archive and --dest required\n")
			return 2
		}
		if _, _, kerr := parseKeyHex(opts.KeyHex); kerr != nil {
			_, _ = io.WriteString(stderr, "tarbackup restore: invalid --key\n")
			return 2
		}
		sum, err := RestoreBackup(opts)
		if err != nil {
			_, _ = io.WriteString(stderr, "tarbackup: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("restored", jsonx.IntVal(int64(sum.Restored)))
		obj.ObjSet("deleted", jsonx.IntVal(int64(sum.Deleted)))
		obj.ObjSet("merkle_root", jsonx.StringVal(sum.MerkleRoot))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "verify":
		var opts VerifyOpts
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--archive":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup verify: missing --archive value\n")
					return 2
				}
				opts.ArchivePath = rest[i]
			case "--manifest":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup verify: missing --manifest value\n")
					return 2
				}
				opts.ManifestPath = rest[i]
			case "--key":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "tarbackup verify: missing --key value\n")
					return 2
				}
				opts.KeyHex = rest[i]
			default:
				_, _ = io.WriteString(stderr, "tarbackup: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if opts.ArchivePath == "" {
			_, _ = io.WriteString(stderr, "tarbackup verify: --archive required\n")
			return 2
		}
		if _, _, kerr := parseKeyHex(opts.KeyHex); kerr != nil {
			_, _ = io.WriteString(stderr, "tarbackup verify: invalid --key\n")
			return 2
		}
		n, err := VerifyBackup(opts)
		if err != nil {
			_, _ = io.WriteString(stderr, "tarbackup: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("ok", jsonx.BoolVal(true))
		obj.ObjSet("entries", jsonx.IntVal(int64(n)))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	default:
		_, _ = io.WriteString(stderr, "tarbackup: unknown subcommand: "+sub+"\n")
		return 2
	}
}

var _ = bytes.Compare
