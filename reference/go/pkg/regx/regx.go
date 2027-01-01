package regx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/gitx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = tarx.BlockSize
	_ = deflatex.CompressRaw
	_ = walx.Open
	_ = gitx.ObjBlob
}

// Config configures a regx Registry instance.
type Config struct {
	DataDir       string
	HMACSecret    []byte
	UploadGraceMs int64
	ClockMode     string // "real" or "virtual"
}

// GCReport summarizes an online Mark-and-Sweep GC pass.
type GCReport struct {
	KeptBlobs      int
	DeletedBlobs   int
	ReclaimedBytes int64
}

// BlobStore manages content-addressed SHA-256 blobs under <dataDir>/blobs/sha256/.
type BlobStore struct {
	dir string
}

func NewBlobStore(dataDir string) (*BlobStore, error) {
	d := filepath.Join(dataDir, "blobs", "sha256")
	if err := os.MkdirAll(d, 0o755); err != nil {
		return nil, err
	}
	return &BlobStore{dir: d}, nil
}

func (b *BlobStore) Path(hexDigest string) string {
	return filepath.Join(b.dir, hexDigest)
}

func (b *BlobStore) Exists(hexDigest string) bool {
	if !isHex64(hexDigest) {
		return false
	}
	st, err := os.Stat(b.Path(hexDigest))
	return err == nil && !st.IsDir()
}

func (b *BlobStore) WriteAtomic(hexDigest string, data []byte) error {
	if !isHex64(hexDigest) {
		return errors.New("regx: invalid sha256 hex digest")
	}
	dst := b.Path(hexDigest)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	tmp := dst + ".tmp." + string(coreio.FormatIntDecimal(time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Close()
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		if _, serr := os.Stat(dst); serr == nil {
			return nil
		}
		return err
	}
	return nil
}

func (b *BlobStore) List() ([]string, error) {
	ents, err := os.ReadDir(b.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() && isHex64(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

type uploadSession struct {
	mu          sync.Mutex
	uuid        string
	stagingPath string
	file        *os.File
	offset      int64
	hasher      *cryptox.SHA256
	expiresAt   int64
	closed      bool
}

// UploadManager tracks active resumable upload sessions and staging files.
type UploadManager struct {
	dir      string
	mu       sync.Mutex
	sessions *mapx.Map[string, *uploadSession]
	seq      atomic.Uint64
}

func NewUploadManager(dataDir string) (*UploadManager, error) {
	d := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(d, 0o755); err != nil {
		return nil, err
	}
	// Clean up any leftover staging files from previous runs
	if ents, err := os.ReadDir(d); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				_ = os.Remove(filepath.Join(d, e.Name()))
			}
		}
	}
	return &UploadManager{
		dir:      d,
		sessions: mapx.NewStringMap[*uploadSession](),
	}, nil
}

func (um *UploadManager) Create(expiresAt int64) (*uploadSession, error) {
	n := um.seq.Add(1)
	rawID := cryptox.SHA256Sum([]byte(string(coreio.FormatUintDecimal(n)) + "-" + string(coreio.FormatIntDecimal(time.Now().UnixNano()))))
	uuid := binx.HexEncodeLower(rawID[:16])
	sp := filepath.Join(um.dir, uuid+".part")
	f, err := os.OpenFile(sp, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	sess := &uploadSession{
		uuid:        uuid,
		stagingPath: sp,
		file:        f,
		offset:      0,
		hasher:      cryptox.NewSHA256(),
		expiresAt:   expiresAt,
	}
	um.mu.Lock()
	um.sessions.Put(uuid, sess)
	um.mu.Unlock()
	return sess, nil
}

func (um *UploadManager) Get(uuid string) (*uploadSession, bool) {
	um.mu.Lock()
	defer um.mu.Unlock()
	return um.sessions.Get(uuid)
}

func (um *UploadManager) Delete(uuid string) *uploadSession {
	um.mu.Lock()
	sess, ok := um.sessions.Get(uuid)
	if ok {
		um.sessions.Delete(uuid)
	}
	um.mu.Unlock()
	return sess
}

func (um *UploadManager) CleanExpired(nowMs int64) int {
	um.mu.Lock()
	var expired []*uploadSession
	um.sessions.ForEach(func(_ string, s *uploadSession) {
		s.mu.Lock()
		if !s.closed && s.expiresAt <= nowMs {
			expired = append(expired, s)
		}
		s.mu.Unlock()
	})
	for _, s := range expired {
		um.sessions.Delete(s.uuid)
	}
	um.mu.Unlock()

	for _, s := range expired {
		s.mu.Lock()
		if !s.closed {
			s.closed = true
			if s.file != nil {
				_ = s.file.Close()
				s.file = nil
			}
			_ = os.Remove(s.stagingPath)
		}
		s.mu.Unlock()
	}
	return len(expired)
}

func (um *UploadManager) CloseAll() {
	um.mu.Lock()
	var all []*uploadSession
	um.sessions.ForEach(func(_ string, s *uploadSession) {
		all = append(all, s)
	})
	um.sessions = mapx.NewStringMap[*uploadSession]()
	um.mu.Unlock()

	for _, s := range all {
		s.mu.Lock()
		if !s.closed {
			s.closed = true
			if s.file != nil {
				_ = s.file.Close()
				s.file = nil
			}
		}
		s.mu.Unlock()
	}
}

// Registry implements the OCI-style artifact registry and HTTP handler.
type Registry struct {
	cfg      Config
	Blobs    *BlobStore
	Uploads  *UploadManager
	tagsDir  string

	metaMu           sync.Mutex
	recentBlobLeases *mapx.Map[string, int64] // hexDigest -> graceUntilMs
	virtualNowMs     atomic.Int64
}

func OpenRegistry(cfg Config) (*Registry, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("regx: DataDir is required")
	}
	if cfg.UploadGraceMs <= 0 {
		cfg.UploadGraceMs = 30000
	}
	if cfg.ClockMode == "" {
		cfg.ClockMode = "real"
	}
	if cfg.ClockMode != "real" && cfg.ClockMode != "virtual" {
		return nil, errors.New("regx: invalid clock mode: " + cfg.ClockMode)
	}
	blobs, err := NewBlobStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	uploads, err := NewUploadManager(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	tagsDir := filepath.Join(cfg.DataDir, "tags")
	if err := os.MkdirAll(tagsDir, 0o755); err != nil {
		return nil, err
	}
	reg := &Registry{
		cfg:              cfg,
		Blobs:            blobs,
		Uploads:          uploads,
		tagsDir:          tagsDir,
		recentBlobLeases: mapx.NewStringMap[int64](),
	}
	reg.virtualNowMs.Store(1700000000000)
	return reg, nil
}

func (reg *Registry) NowMs() int64 {
	if reg.cfg.ClockMode == "virtual" {
		return reg.virtualNowMs.Load()
	}
	return time.Now().UnixMilli()
}

func (reg *Registry) AdvanceClock(ms int64) int64 {
	return reg.virtualNowMs.Add(ms)
}

func (reg *Registry) SyncAndClose() error {
	reg.Uploads.CloseAll()
	return nil
}

func (reg *Registry) addGraceLease(hexDigest string, untilMs int64) {
	reg.metaMu.Lock()
	if cur, ok := reg.recentBlobLeases.Get(hexDigest); !ok || untilMs > cur {
		reg.recentBlobLeases.Put(hexDigest, untilMs)
	}
	reg.metaMu.Unlock()
}

func (reg *Registry) collectReferencedDigestsLocked() (*mapx.Map[string, bool], error) {
	roots := mapx.NewStringMap[bool]()
	var walkErr error
	var visitDir func(dir string)
	visitDir = func(dir string) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				walkErr = err
			}
			return
		}
		for _, e := range ents {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				visitDir(p)
				continue
			}
			if strings.Contains(e.Name(), ".tmp.") {
				continue
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			mHex, ok := parseSHA256Ref(strings.TrimSpace(string(raw)))
			if !ok {
				continue
			}
			roots.Put(mHex, true)
			mRaw, err := os.ReadFile(reg.Blobs.Path(mHex))
			if err != nil {
				continue
			}
			if layers, lerr := extractManifestLayerDigests(mRaw); lerr == nil {
				for _, lh := range layers {
					roots.Put(lh, true)
				}
			}
		}
	}
	visitDir(reg.tagsDir)
	return roots, walkErr
}

// RunGC performs concurrent-safe online Mark-and-Sweep GC respecting upload & post-commit grace leases.
func (reg *Registry) RunGC() (GCReport, error) {
	var rep GCReport
	now := reg.NowMs()

	reg.Uploads.CleanExpired(now)

	reg.metaMu.Lock()
	roots, err := reg.collectReferencedDigestsLocked()
	if err != nil {
		reg.metaMu.Unlock()
		return rep, err
	}
	var expiredLeases []string
	reg.recentBlobLeases.ForEach(func(d string, until int64) {
		if until > now {
			roots.Put(d, true)
		} else {
			expiredLeases = append(expiredLeases, d)
		}
	})
	for _, d := range expiredLeases {
		reg.recentBlobLeases.Delete(d)
	}
	blobHexes, err := reg.Blobs.List()
	reg.metaMu.Unlock()
	if err != nil {
		return rep, err
	}

	for _, hex := range blobHexes {
		if roots.Has(hex) {
			rep.KeptBlobs++
			continue
		}
		// Re-check tags + grace leases atomically right before unlinking!
		reg.metaMu.Lock()
		now2 := reg.NowMs()
		protected := false
		if until, ok := reg.recentBlobLeases.Get(hex); ok && until > now2 {
			protected = true
		}
		if !protected {
			if freshRoots, rerr := reg.collectReferencedDigestsLocked(); rerr == nil && freshRoots.Has(hex) {
				protected = true
			}
		}
		if protected {
			reg.metaMu.Unlock()
			rep.KeptBlobs++
			continue
		}
		bp := reg.Blobs.Path(hex)
		st, serr := os.Stat(bp)
		var sz int64
		if serr == nil {
			sz = st.Size()
		}
		rerr := os.Remove(bp)
		reg.metaMu.Unlock()
		if rerr == nil {
			rep.DeletedBlobs++
			rep.ReclaimedBytes += sz
		}
	}
	return rep, nil
}

// ---------- HTTP Handler ----------

func drainRequestBody(r *http1x.Request) {
	if r.BodyReader == nil {
		return
	}
	var buf [32 * 1024]byte
	for {
		_, err := r.BodyReader.Read(buf[:])
		if err != nil {
			break
		}
	}
}

func readAllBody(r *http1x.Request, maxBytes int64) ([]byte, error) {
	if r.BodyReader == nil {
		return r.Body, nil
	}
	var out bytes.Buffer
	var buf [32 * 1024]byte
	var total int64
	for {
		n, err := r.BodyReader.Read(buf[:])
		if n > 0 {
			total += int64(n)
			if total > maxBytes {
				drainRequestBody(r)
				return nil, errors.New("regx: request body too large")
			}
			out.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func (reg *Registry) writeJSONError(w *http1x.ResponseWriter, status int, msg string) {
	w.SetHeader("Content-Type", "application/json")
	obj := jsonx.ObjectVal()
	obj.ObjSet("error", jsonx.StringVal(msg))
	b, _ := jsonx.EncodeCompact(obj)
	_ = w.WriteSimple(status, append(b, '\n'))
}

func (reg *Registry) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	path := r.Path
	if path == "" {
		path = r.Target
		if q := strings.IndexByte(path, '?'); q >= 0 {
			path = path[:q]
		}
	}

	switch {
	case r.Method == "POST" && (path == "/v2/blobs/uploads" || path == "/v2/blobs/uploads/"):
		reg.handleStartUpload(w, r)
	case r.Method == "PATCH" && strings.HasPrefix(path, "/v2/blobs/uploads/"):
		uuid := strings.TrimPrefix(path, "/v2/blobs/uploads/")
		reg.handlePatchUpload(w, r, uuid)
	case r.Method == "PUT" && strings.HasPrefix(path, "/v2/blobs/uploads/"):
		uuid := strings.TrimPrefix(path, "/v2/blobs/uploads/")
		reg.handleCompleteUpload(w, r, uuid)
	case (r.Method == "GET" || r.Method == "HEAD") && strings.HasPrefix(path, "/v2/blobs/"):
		digestRef := strings.TrimPrefix(path, "/v2/blobs/")
		reg.handleGetBlob(w, r, digestRef)
	case r.Method == "PUT" && strings.HasPrefix(path, "/v2/manifests/"):
		reg.handlePutManifest(w, r, strings.TrimPrefix(path, "/v2/manifests/"))
	case (r.Method == "GET" || r.Method == "HEAD") && strings.HasPrefix(path, "/v2/manifests/"):
		reg.handleGetManifest(w, r, strings.TrimPrefix(path, "/v2/manifests/"))
	case r.Method == "POST" && path == "/v2/_gc":
		drainRequestBody(r)
		reg.handleGC(w)
	case r.Method == "POST" && path == "/_clock/advance":
		reg.handleClockAdvance(w, r)
	default:
		drainRequestBody(r)
		reg.writeJSONError(w, 404, "not found")
	}
}

func (reg *Registry) handleStartUpload(w *http1x.ResponseWriter, r *http1x.Request) {
	drainRequestBody(r)
	sess, err := reg.Uploads.Create(reg.NowMs() + reg.cfg.UploadGraceMs)
	if err != nil {
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	w.SetHeader("Location", "/v2/blobs/uploads/"+sess.uuid)
	w.SetHeader("Docker-Upload-UUID", sess.uuid)
	w.SetHeader("Range", "0-0")
	_ = w.WriteSimple(202, nil)
}

func parseContentRange(hdr string) (start, end int64, ok bool) {
	hdr = strings.TrimSpace(hdr)
	if strings.HasPrefix(coreio.ToLowerASCII(hdr), "bytes ") {
		hdr = strings.TrimSpace(hdr[6:])
	}
	dash := strings.IndexByte(hdr, '-')
	if dash <= 0 {
		return 0, 0, false
	}
	sVal, ok1 := coreio.ParseInt64(strings.TrimSpace(hdr[:dash]))
	rest := strings.TrimSpace(hdr[dash+1:])
	if sl := strings.IndexByte(rest, '/'); sl >= 0 {
		rest = rest[:sl]
	}
	eVal, ok2 := coreio.ParseInt64(strings.TrimSpace(rest))
	if !ok1 || !ok2 || sVal < 0 || eVal < sVal {
		return 0, 0, false
	}
	return sVal, eVal, true
}

func (reg *Registry) handlePatchUpload(w *http1x.ResponseWriter, r *http1x.Request, uuid string) {
	sess, ok := reg.Uploads.Get(uuid)
	if !ok {
		drainRequestBody(r)
		reg.writeJSONError(w, 404, "upload session not found")
		return
	}
	cr, _ := r.GetHeader("Content-Range")
	start, end, ok := parseContentRange(cr)
	if !ok {
		drainRequestBody(r)
		reg.writeJSONError(w, 416, "invalid Content-Range")
		return
	}
	expectedLen := end - start + 1

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed || sess.file == nil {
		drainRequestBody(r)
		reg.writeJSONError(w, 404, "upload session closed")
		return
	}
	if start != sess.offset {
		drainRequestBody(r)
		reg.writeJSONError(w, 416, "range start does not match current offset")
		return
	}
	if !r.Chunked && r.ContentLength >= 0 && r.ContentLength != expectedLen {
		drainRequestBody(r)
		reg.writeJSONError(w, 416, "Content-Length does not match Content-Range")
		return
	}

	var buf [64 * 1024]byte
	var written int64
	for {
		n, rerr := r.BodyReader.Read(buf[:])
		if n > 0 {
			if written+int64(n) > expectedLen {
				drainRequestBody(r)
				_ = sess.file.Truncate(sess.offset)
				_, _ = sess.file.Seek(sess.offset, io.SeekStart)
				reg.writeJSONError(w, 416, "body exceeds Content-Range")
				return
			}
			if _, werr := sess.file.Write(buf[:n]); werr != nil {
				drainRequestBody(r)
				reg.writeJSONError(w, 500, werr.Error())
				return
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = sess.file.Truncate(sess.offset)
			_, _ = sess.file.Seek(sess.offset, io.SeekStart)
			reg.writeJSONError(w, 400, rerr.Error())
			return
		}
	}
	if written != expectedLen {
		_ = sess.file.Truncate(sess.offset)
		_, _ = sess.file.Seek(sess.offset, io.SeekStart)
		reg.writeJSONError(w, 416, "body shorter than Content-Range")
		return
	}

	// Update running SHA-256 over the committed chunk from file (so failed attempts never corrupt hasher)
	if _, serr := sess.file.Seek(sess.offset, io.SeekStart); serr != nil {
		reg.writeJSONError(w, 500, serr.Error())
		return
	}
	var rem int64 = written
	for rem > 0 {
		toRead := int64(len(buf))
		if rem < toRead {
			toRead = rem
		}
		nr, rerr := io.ReadFull(sess.file, buf[:toRead])
		if nr > 0 {
			sess.hasher.Update(buf[:nr])
			rem -= int64(nr)
		}
		if rerr != nil {
			reg.writeJSONError(w, 500, rerr.Error())
			return
		}
	}

	sess.offset += written
	sess.expiresAt = reg.NowMs() + reg.cfg.UploadGraceMs

	w.SetHeader("Location", "/v2/blobs/uploads/"+sess.uuid)
	w.SetHeader("Docker-Upload-UUID", sess.uuid)
	w.SetHeader("Range", "0-"+string(coreio.FormatIntDecimal(end)))
	_ = w.WriteSimple(202, nil)
}

func (reg *Registry) handleCompleteUpload(w *http1x.ResponseWriter, r *http1x.Request, uuid string) {
	sess := reg.Uploads.Delete(uuid)
	if sess == nil {
		drainRequestBody(r)
		reg.writeJSONError(w, 404, "upload session not found")
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed || sess.file == nil {
		drainRequestBody(r)
		reg.writeJSONError(w, 404, "upload session closed")
		return
	}

	abortCleanup := func() {
		sess.closed = true
		if sess.file != nil {
			_ = sess.file.Close()
			sess.file = nil
		}
		_ = os.Remove(sess.stagingPath)
	}

	digestParam := queryParam(r.RawQuery, "digest")
	wantHex, ok := parseSHA256Ref(digestParam)
	if !ok {
		drainRequestBody(r)
		abortCleanup()
		reg.writeJSONError(w, 400, "invalid or missing digest query parameter")
		return
	}

	// Stream optional trailing body bytes
	var buf [64 * 1024]byte
	for {
		n, rerr := r.BodyReader.Read(buf[:])
		if n > 0 {
			if _, werr := sess.file.Write(buf[:n]); werr != nil {
				drainRequestBody(r)
				abortCleanup()
				reg.writeJSONError(w, 500, werr.Error())
				return
			}
			sess.hasher.Update(buf[:n])
			sess.offset += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			abortCleanup()
			reg.writeJSONError(w, 400, rerr.Error())
			return
		}
	}

	sum := sess.hasher.Final()
	gotHex := binx.HexEncodeLower(sum[:])
	if gotHex != wantHex {
		abortCleanup()
		reg.writeJSONError(w, 400, "digest mismatch: got sha256:"+gotHex)
		return
	}

	if err := sess.file.Sync(); err != nil {
		abortCleanup()
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	sess.closed = true
	_ = sess.file.Close()
	sess.file = nil

	// Record post-commit grace lease under metaMu BEFORE moving blob into blobs/sha256/
	// so concurrent online GC can never sweep a freshly committed blob!
	reg.metaMu.Lock()
	until := reg.NowMs() + reg.cfg.UploadGraceMs
	if cur, ok := reg.recentBlobLeases.Get(gotHex); !ok || until > cur {
		reg.recentBlobLeases.Put(gotHex, until)
	}
	dst := reg.Blobs.Path(gotHex)
	if _, err := os.Stat(dst); err == nil {
		_ = os.Remove(sess.stagingPath)
	} else {
		if err := os.Rename(sess.stagingPath, dst); err != nil {
			_ = os.Remove(sess.stagingPath)
			if _, serr := os.Stat(dst); serr != nil {
				reg.metaMu.Unlock()
				reg.writeJSONError(w, 500, err.Error())
				return
			}
		}
	}
	reg.metaMu.Unlock()

	w.SetHeader("Docker-Content-Digest", "sha256:"+gotHex)
	w.SetHeader("Location", "/v2/blobs/sha256:"+gotHex)
	_ = w.WriteSimple(201, nil)
}

func (reg *Registry) handleGetBlob(w *http1x.ResponseWriter, r *http1x.Request, digestRef string) {
	drainRequestBody(r)
	hex, ok := parseSHA256Ref(digestRef)
	if !ok {
		reg.writeJSONError(w, 400, "invalid blob digest")
		return
	}
	bp := reg.Blobs.Path(hex)
	f, err := os.Open(bp)
	if err != nil {
		reg.writeJSONError(w, 404, "blob not found")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		reg.writeJSONError(w, 404, "blob stat error")
		return
	}

	etag := `"sha256:` + hex + `"`
	w.SetHeader("ETag", etag)
	w.SetHeader("Docker-Content-Digest", "sha256:"+hex)
	w.SetHeader("Content-Type", "application/octet-stream")
	inm, _ := r.GetHeader("If-None-Match")
	if ifNoneMatchMatches(inm, etag, "sha256:"+hex) {
		_ = w.WriteSimple(304, nil)
		return
	}

	if err := w.WriteStreamHead(200, st.Size()); err != nil {
		return
	}
	if r.Method == "HEAD" {
		_ = w.FinishStream()
		return
	}
	var buf [64 * 1024]byte
	for {
		n, rerr := f.Read(buf[:])
		if n > 0 {
			if werr := w.WriteStreamChunk(buf[:n]); werr != nil {
				return
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return
		}
	}
	_ = w.FinishStream()
}

func splitManifestNameRef(rest string) (name, ref string, ok bool) {
	rest = strings.Trim(rest, "/")
	slash := strings.LastIndexByte(rest, '/')
	if slash <= 0 || slash == len(rest)-1 {
		return "", "", false
	}
	name = rest[:slash]
	ref = rest[slash+1:]
	if strings.Contains(name, "..") || strings.Contains(ref, "..") {
		return "", "", false
	}
	return name, ref, true
}

func (reg *Registry) handlePutManifest(w *http1x.ResponseWriter, r *http1x.Request, rest string) {
	name, tag, ok := splitManifestNameRef(rest)
	if !ok {
		drainRequestBody(r)
		reg.writeJSONError(w, 400, "invalid manifest path")
		return
	}
	raw, err := readAllBody(r, 4*1024*1024)
	if err != nil {
		reg.writeJSONError(w, 400, err.Error())
		return
	}
	if len(reg.cfg.HMACSecret) > 0 {
		rawSig, _ := r.GetHeader("X-Signature-HMAC")
		sigHdr := strings.TrimSpace(rawSig)
		if !strings.HasPrefix(sigHdr, "sha256=") {
			reg.writeJSONError(w, 401, "missing or malformed X-Signature-HMAC")
			return
		}
		gotMac, herr := binx.HexDecode(sigHdr[7:], false)
		if herr != nil || len(gotMac) != 32 {
			reg.writeJSONError(w, 401, "invalid X-Signature-HMAC hex")
			return
		}
		wantMac := cryptox.HMACSHA256(reg.cfg.HMACSecret, raw)
		if !cryptox.ConstantTimeEqual(gotMac, wantMac[:]) {
			reg.writeJSONError(w, 403, "HMAC signature mismatch")
			return
		}
	}

	layers, err := extractManifestLayerDigests(raw)
	if err != nil {
		reg.writeJSONError(w, 400, err.Error())
		return
	}

	sum := cryptox.SHA256Sum(raw)
	mHex := binx.HexEncodeLower(sum[:])

	reg.metaMu.Lock()
	for _, lh := range layers {
		if !reg.Blobs.Exists(lh) {
			reg.metaMu.Unlock()
			reg.writeJSONError(w, 400, "referenced layer blob missing: sha256:"+lh)
			return
		}
	}
	if err := reg.Blobs.WriteAtomic(mHex, raw); err != nil {
		reg.metaMu.Unlock()
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	tagPath := filepath.Join(reg.tagsDir, filepath.FromSlash(name), tag)
	if err := os.MkdirAll(filepath.Dir(tagPath), 0o755); err != nil {
		reg.metaMu.Unlock()
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	tmpTag := tagPath + ".tmp." + string(coreio.FormatIntDecimal(time.Now().UnixNano()))
	tf, err := os.OpenFile(tmpTag, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		reg.metaMu.Unlock()
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	_, werr := tf.Write([]byte("sha256:" + mHex + "\n"))
	serr := tf.Sync()
	_ = tf.Close()
	if werr != nil || serr != nil {
		_ = os.Remove(tmpTag)
		reg.metaMu.Unlock()
		reg.writeJSONError(w, 500, "failed to write tag file")
		return
	}
	if err := os.Rename(tmpTag, tagPath); err != nil {
		_ = os.Remove(tmpTag)
		reg.metaMu.Unlock()
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	reg.metaMu.Unlock()

	w.SetHeader("Docker-Content-Digest", "sha256:"+mHex)
	w.SetHeader("ETag", `"sha256:`+mHex+`"`)
	_ = w.WriteSimple(201, nil)
}

func (reg *Registry) handleGetManifest(w *http1x.ResponseWriter, r *http1x.Request, rest string) {
	drainRequestBody(r)
	name, ref, ok := splitManifestNameRef(rest)
	if !ok {
		reg.writeJSONError(w, 400, "invalid manifest path")
		return
	}
	var mHex string
	if h, isDig := parseSHA256Ref(ref); isDig {
		mHex = h
	} else {
		tagPath := filepath.Join(reg.tagsDir, filepath.FromSlash(name), ref)
		rawTag, err := os.ReadFile(tagPath)
		if err != nil {
			reg.writeJSONError(w, 404, "manifest tag not found")
			return
		}
		h, ok := parseSHA256Ref(strings.TrimSpace(string(rawTag)))
		if !ok {
			reg.writeJSONError(w, 500, "corrupt tag pointer")
			return
		}
		mHex = h
	}

	raw, err := os.ReadFile(reg.Blobs.Path(mHex))
	if err != nil {
		reg.writeJSONError(w, 404, "manifest blob not found")
		return
	}

	etag := `"sha256:` + mHex + `"`
	w.SetHeader("ETag", etag)
	w.SetHeader("Docker-Content-Digest", "sha256:"+mHex)
	w.SetHeader("Content-Type", "application/json")
	inm, _ := r.GetHeader("If-None-Match")
	if ifNoneMatchMatches(inm, etag, "sha256:"+mHex) {
		_ = w.WriteSimple(304, nil)
		return
	}
	_ = w.WriteSimple(200, raw)
}

func (reg *Registry) handleGC(w *http1x.ResponseWriter) {
	rep, err := reg.RunGC()
	if err != nil {
		reg.writeJSONError(w, 500, err.Error())
		return
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("kept_blobs", jsonx.IntVal(int64(rep.KeptBlobs)))
	obj.ObjSet("deleted_blobs", jsonx.IntVal(int64(rep.DeletedBlobs)))
	obj.ObjSet("reclaimed_bytes", jsonx.IntVal(rep.ReclaimedBytes))
	b, _ := jsonx.EncodeCompact(obj)
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(200, append(b, '\n'))
}

func (reg *Registry) handleClockAdvance(w *http1x.ResponseWriter, r *http1x.Request) {
	raw, err := readAllBody(r, 64*1024)
	if err != nil {
		reg.writeJSONError(w, 400, err.Error())
		return
	}
	if reg.cfg.ClockMode != "virtual" {
		reg.writeJSONError(w, 400, "clock mode is not virtual")
		return
	}
	v, err := jsonx.Parse(raw, 8)
	if err != nil || v.Kind != jsonx.KindObject {
		reg.writeJSONError(w, 400, "invalid JSON")
		return
	}
	msVal, ok := v.ObjGet("ms")
	if !ok || msVal.Kind != jsonx.KindNumber {
		reg.writeJSONError(w, 400, "missing ms")
		return
	}
	ms, ok := coreio.ParseInt64(msVal.NumRaw)
	if !ok || ms < 0 {
		reg.writeJSONError(w, 400, "invalid ms")
		return
	}
	now := reg.AdvanceClock(ms)
	obj := jsonx.ObjectVal()
	obj.ObjSet("now_ms", jsonx.IntVal(now))
	b, _ := jsonx.EncodeCompact(obj)
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(200, append(b, '\n'))
}

// ---------- Helpers ----------

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func parseSHA256Ref(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "sha256:") {
		return "", false
	}
	h := coreio.ToLowerASCII(s[7:])
	if !isHex64(h) {
		return "", false
	}
	return h, true
}

func extractManifestLayerDigests(raw []byte) ([]string, error) {
	v, err := jsonx.Parse(raw, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("regx: manifest must be a JSON object")
	}
	layersVal, ok := v.ObjGet("layers")
	if !ok {
		return nil, nil
	}
	if layersVal.Kind != jsonx.KindArray {
		return nil, errors.New("regx: manifest layers must be an array")
	}
	var out []string
	for _, lv := range layersVal.Arr {
		if lv.Kind != jsonx.KindObject {
			return nil, errors.New("regx: layer entry must be an object")
		}
		dv, ok := lv.ObjGet("digest")
		if !ok || dv.Kind != jsonx.KindString {
			return nil, errors.New("regx: layer missing digest")
		}
		h, ok := parseSHA256Ref(dv.Str)
		if !ok {
			return nil, errors.New("regx: invalid layer digest: " + dv.Str)
		}
		out = append(out, h)
	}
	return out, nil
}

func queryParam(rawQuery, key string) string {
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			continue
		}
		if part[:eq] == key {
			return part[eq+1:]
		}
	}
	return ""
}

func ifNoneMatchMatches(hdr, quotedETag, unquotedETag string) bool {
	if hdr == "" {
		return false
	}
	for _, tok := range strings.Split(hdr, ",") {
		t := strings.TrimSpace(tok)
		if t == "*" || t == quotedETag || t == unquotedETag {
			return true
		}
	}
	return false
}
