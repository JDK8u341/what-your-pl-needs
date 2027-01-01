package walx

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

const (
	DefaultMaxSegBytes int64 = 1048576
	walHeaderSize            = 21
	hintHeaderSize           = 25
	flagPut            byte  = 0x00
	flagTombstone      byte  = 0x01
	maxOpenReaders           = 8
)

var (
	ErrLocked   = errors.New("locked")
	ErrNotFound = errors.New("not found")
	ErrClosed   = errors.New("db closed")
)

// Options configures a Bitcask WAL KV database.
type Options struct {
	MaxSegBytes int64
}

// KeydirEntry records the exact location of a live key's value on disk.
type KeydirEntry struct {
	SegID     uint32
	ValOffset int64
	ValSize   uint32
	Timestamp uint64
}

// CompactStats reports compaction space reclamation.
type CompactStats struct {
	BeforeBytes int64
	AfterBytes  int64
	LiveKeys    int
}

// Stats reports current DB segment & key counts.
type Stats struct {
	Segments   int
	TotalBytes int64
	LiveKeys   int
}

// KVEntry is returned by ScanPrefix.
type KVEntry struct {
	Key   string
	Value []byte
}

// DB is a crash-safe Bitcask append-only WAL KV engine.
type DB struct {
	mu          sync.Mutex
	dir         string
	maxSegBytes int64
	lock        *fileLock
	keydir      *mapx.Map[string, KeydirEntry]
	activeSeg   uint32
	activeFile  *os.File
	activeSize  int64
	readHandles *mapx.Map[uint32, *os.File]
	readOrder   []uint32
	segSizes    *mapx.Map[uint32, int64]
	closed      bool
	lastTS      uint64
}

func formatSegBase(segID uint32) string {
	s := coreio.FormatUintDecimal(uint64(segID))
	for len(s) < 8 {
		s = "0" + s
	}
	return s
}

func walFilePath(dir string, segID uint32) string {
	return filepath.Join(dir, formatSegBase(segID)+".wal")
}

func hintFilePath(dir string, segID uint32) string {
	return filepath.Join(dir, formatSegBase(segID)+".hint")
}

func parseSegFilename(name string, suffix string) (uint32, bool) {
	if !strings.HasSuffix(name, suffix) {
		return 0, false
	}
	stem := strings.TrimSuffix(name, suffix)
	if len(stem) == 0 {
		return 0, false
	}
	v, ok := coreio.ParseUint64(stem)
	if !ok || v == 0 || v > 0xFFFFFFFF {
		return 0, false
	}
	return uint32(v), true
}

func uint32Hash(k uint32) uint64 {
	x := uint64(k) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func uint32Eq(a, b uint32) bool { return a == b }

func listSegments(dir string) ([]uint32, error) {
	res, err := walkx.Walk(dir, walkx.WalkOptions{
		NoIgnore: true,
		MaxDepth: 1,
	})
	if err != nil {
		return nil, err
	}
	var segs []uint32
	for _, ent := range res.Entries {
		if ent.Kind != walkx.KindFile {
			continue
		}
		if id, ok := parseSegFilename(ent.RelPath, ".wal"); ok {
			segs = append(segs, id)
		}
	}
	sortx.SortStable(segs, func(a, b uint32) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	return segs, nil
}

// Open initializes or recovers a Bitcask DB at dir.
func Open(dir string, opts Options) (*DB, error) {
	_ = logx.LevelInfo
	_ = binx.HexEncodeLower
	if dir == "" {
		return nil, errors.New("walx: empty db dir")
	}
	if opts.MaxSegBytes <= 0 {
		opts.MaxSegBytes = DefaultMaxSegBytes
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	lock, err := acquireLock(filepath.Join(dir, "LOCK"))
	if err != nil {
		return nil, err
	}

	segs, err := listSegments(dir)
	if err != nil {
		_ = lock.release()
		return nil, err
	}

	kd := mapx.NewStringMap[KeydirEntry]()
	segSizes := mapx.New[uint32, int64](uint32Hash, uint32Eq)

	for idx, segID := range segs {
		walPath := walFilePath(dir, segID)
		hintPath := hintFilePath(dir, segID)
		isLast := idx == len(segs)-1

		st, serr := os.Stat(walPath)
		if serr != nil {
			_ = lock.release()
			return nil, serr
		}
		segSizes.Put(segID, st.Size())

		if !isLast {
			if _, herr := os.Stat(hintPath); herr == nil {
				if lerr := loadHintIntoKeydir(hintPath, segID, kd); lerr == nil {
					continue
				}
			}
		}

		validEnd, rerr := recoverWALSegment(walPath, segID, kd)
		if rerr != nil {
			_ = lock.release()
			return nil, rerr
		}
		if validEnd < st.Size() {
			if terr := truncateAndSync(walPath, validEnd); terr != nil {
				_ = lock.release()
				return nil, terr
			}
			segSizes.Put(segID, validEnd)
		}
	}

	var activeSeg uint32 = 1
	if len(segs) > 0 {
		activeSeg = segs[len(segs)-1]
	} else {
		segSizes.Put(activeSeg, 0)
	}

	activePath := walFilePath(dir, activeSeg)
	af, err := os.OpenFile(activePath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		_ = lock.release()
		return nil, err
	}
	ast, err := af.Stat()
	if err != nil {
		_ = af.Close()
		_ = lock.release()
		return nil, err
	}

	return &DB{
		dir:         dir,
		maxSegBytes: opts.MaxSegBytes,
		lock:        lock,
		keydir:      kd,
		activeSeg:   activeSeg,
		activeFile:  af,
		activeSize:  ast.Size(),
		readHandles: mapx.New[uint32, *os.File](uint32Hash, uint32Eq),
		segSizes:    segSizes,
	}, nil
}

func truncateAndSync(path string, sz int64) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if err := f.Truncate(sz); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func loadHintIntoKeydir(hintPath string, segID uint32, kd *mapx.Map[string, KeydirEntry]) error {
	f, err := os.Open(hintPath)
	if err != nil {
		return err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return err
	}
	fileLen := st.Size()
	var pos int64
	var hdr [hintHeaderSize]byte

	for pos < fileLen {
		if pos+hintHeaderSize > fileLen {
			return errors.New("walx: truncated hint header")
		}
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			return err
		}
		ts := cborx.ReadBE64(hdr[0:8])
		klen := cborx.ReadBE32(hdr[8:12])
		vsize := cborx.ReadBE32(hdr[12:16])
		flags := hdr[16]
		valOffset := cborx.ReadBE64(hdr[17:25])

		if pos+hintHeaderSize+int64(klen) > fileLen {
			return errors.New("walx: truncated hint key")
		}
		kbuf := make([]byte, klen)
		if _, err := io.ReadFull(f, kbuf); err != nil {
			return err
		}
		key := string(kbuf)
		if flags == flagPut {
			kd.Put(key, KeydirEntry{
				SegID:     segID,
				ValOffset: int64(valOffset),
				ValSize:   vsize,
				Timestamp: ts,
			})
		} else if flags == flagTombstone {
			kd.Delete(key)
		}
		pos += hintHeaderSize + int64(klen)
	}
	return nil
}

func recoverWALSegment(walPath string, segID uint32, kd *mapx.Map[string, KeydirEntry]) (int64, error) {
	f, err := os.Open(walPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	fileLen := st.Size()
	var pos int64
	var validEnd int64
	var hdr [walHeaderSize]byte

	for pos+walHeaderSize <= fileLen {
		if _, err := f.ReadAt(hdr[:], pos); err != nil {
			break
		}
		expCRC := cborx.ReadBE32(hdr[0:4])
		ts := cborx.ReadBE64(hdr[4:12])
		klen := cborx.ReadBE32(hdr[12:16])
		vlen := cborx.ReadBE32(hdr[16:20])
		flags := hdr[20]

		if flags != flagPut && flags != flagTombstone {
			break
		}
		frameEnd := pos + walHeaderSize + int64(klen) + int64(vlen)
		if frameEnd < pos || frameEnd > fileLen {
			break
		}

		// Compute IEEE CRC-32 over bytes [Timestamp .. end of Value] in bounded buffer if large
		crc := crcx.NewCRC32()
		crc.Update(hdr[4:walHeaderSize])

		keyBuf := make([]byte, klen)
		if klen > 0 {
			if _, err := f.ReadAt(keyBuf, pos+walHeaderSize); err != nil {
				break
			}
			crc.Update(keyBuf)
		}

		valOffset := pos + walHeaderSize + int64(klen)
		if vlen > 0 {
			rem := int64(vlen)
			vpos := valOffset
			var scratch [32 * 1024]byte
			readFail := false
			for rem > 0 {
				chunk := len(scratch)
				if int64(chunk) > rem {
					chunk = int(rem)
				}
				n, rerr := f.ReadAt(scratch[:chunk], vpos)
				if n > 0 {
					crc.Update(scratch[:n])
					vpos += int64(n)
					rem -= int64(n)
				}
				if rerr != nil && rem > 0 {
					readFail = true
					break
				}
			}
			if readFail {
				break
			}
		}

		if crc.Final() != expCRC {
			break
		}

		key := string(keyBuf)
		if flags == flagPut {
			kd.Put(key, KeydirEntry{
				SegID:     segID,
				ValOffset: valOffset,
				ValSize:   vlen,
				Timestamp: ts,
			})
		} else {
			kd.Delete(key)
		}
		pos = frameEnd
		validEnd = pos
	}

	return validEnd, nil
}

func (db *DB) nextTS() uint64 {
	now := uint64(time.Now().UnixNano())
	if now <= db.lastTS {
		now = db.lastTS + 1
	}
	db.lastTS = now
	return now
}

func encodeWALFrame(ts uint64, flags byte, key string, val []byte) []byte {
	klen := uint32(len(key))
	vlen := uint32(len(val))
	total := walHeaderSize + len(key) + len(val)
	buf := make([]byte, total)
	cborx.WriteBE64(buf[4:12], ts)
	cborx.WriteBE32(buf[12:16], klen)
	cborx.WriteBE32(buf[16:20], vlen)
	buf[20] = flags
	copy(buf[walHeaderSize:], key)
	copy(buf[walHeaderSize+len(key):], val)
	crc := crcx.SumCRC32(buf[4:])
	cborx.WriteBE32(buf[0:4], crc)
	return buf
}

func (db *DB) rotateActiveLocked(needed int64) error {
	if db.activeSize > 0 && db.activeSize+needed > db.maxSegBytes {
		if err := db.activeFile.Sync(); err != nil {
			return err
		}
		if err := db.activeFile.Close(); err != nil {
			return err
		}
		db.activeSeg++
		newPath := walFilePath(db.dir, db.activeSeg)
		af, err := os.OpenFile(newPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		db.activeFile = af
		db.activeSize = 0
		db.segSizes.Put(db.activeSeg, 0)
	}
	return nil
}

func writeAllBytes(f *os.File, data []byte) error {
	for len(data) > 0 {
		n, err := f.Write(data)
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

// Put writes a key-value pair to the WAL and optionally fsyncs immediately.
func (db *DB) Put(key string, val []byte, doSync bool) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	ts := db.nextTS()
	frame := encodeWALFrame(ts, flagPut, key, val)
	if err := db.rotateActiveLocked(int64(len(frame))); err != nil {
		return err
	}
	offset := db.activeSize
	if err := writeAllBytes(db.activeFile, frame); err != nil {
		return err
	}
	db.activeSize += int64(len(frame))
	db.segSizes.Put(db.activeSeg, db.activeSize)
	if doSync {
		if err := db.activeFile.Sync(); err != nil {
			return err
		}
	}
	db.keydir.Put(key, KeydirEntry{
		SegID:     db.activeSeg,
		ValOffset: offset + walHeaderSize + int64(len(key)),
		ValSize:   uint32(len(val)),
		Timestamp: ts,
	})
	return nil
}

// Delete appends a tombstone for key and fsyncs (unless doSync is false).
func (db *DB) Delete(key string, doSync bool) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	ts := db.nextTS()
	frame := encodeWALFrame(ts, flagTombstone, key, nil)
	if err := db.rotateActiveLocked(int64(len(frame))); err != nil {
		return err
	}
	if err := writeAllBytes(db.activeFile, frame); err != nil {
		return err
	}
	db.activeSize += int64(len(frame))
	db.segSizes.Put(db.activeSeg, db.activeSize)
	if doSync {
		if err := db.activeFile.Sync(); err != nil {
			return err
		}
	}
	db.keydir.Delete(key)
	return nil
}

func (db *DB) getReaderLocked(segID uint32) (*os.File, error) {
	if segID == db.activeSeg {
		return db.activeFile, nil
	}
	if f, ok := db.readHandles.Get(segID); ok {
		return f, nil
	}
	if db.readHandles.Len() >= maxOpenReaders && len(db.readOrder) > 0 {
		evict := db.readOrder[0]
		db.readOrder = db.readOrder[1:]
		if oldF, ok := db.readHandles.Delete(evict); ok {
			_ = oldF.Close()
		}
	}
	f, err := os.Open(walFilePath(db.dir, segID))
	if err != nil {
		return nil, err
	}
	db.readHandles.Put(segID, f)
	db.readOrder = append(db.readOrder, segID)
	return f, nil
}

// Get performs a single-seek read using Keydir.
func (db *DB) Get(key string) ([]byte, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, ErrClosed
	}
	ent, ok := db.keydir.Get(key)
	if !ok {
		return nil, ErrNotFound
	}
	f, err := db.getReaderLocked(ent.SegID)
	if err != nil {
		return nil, err
	}
	val := make([]byte, ent.ValSize)
	if ent.ValSize > 0 {
		if _, err := f.ReadAt(val, ent.ValOffset); err != nil {
			return nil, err
		}
	}
	return val, nil
}

// ScanPrefix returns all live entries starting with prefix sorted ASC lexicographically.
func (db *DB) ScanPrefix(prefix string) ([]KVEntry, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, ErrClosed
	}
	var keys []string
	db.keydir.ForEach(func(k string, _ KeydirEntry) {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	})
	sortx.SortStable(keys, coreio.CompareStrings)
	out := make([]KVEntry, 0, len(keys))
	for _, k := range keys {
		ent, _ := db.keydir.Get(k)
		f, err := db.getReaderLocked(ent.SegID)
		if err != nil {
			return nil, err
		}
		val := make([]byte, ent.ValSize)
		if ent.ValSize > 0 {
			if _, err := f.ReadAt(val, ent.ValOffset); err != nil {
				return nil, err
			}
		}
		out = append(out, KVEntry{Key: k, Value: val})
	}
	return out, nil
}

// Sync flushes active segment metadata and data to stable storage.
func (db *DB) Sync() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	return db.activeFile.Sync()
}

// Stats returns current segment count, total .wal byte size, and live keys.
func (db *DB) Stats() (Stats, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return Stats{}, ErrClosed
	}
	var total int64
	db.segSizes.ForEach(func(_ uint32, sz int64) {
		total += sz
	})
	return Stats{
		Segments:   db.segSizes.Len(),
		TotalBytes: total,
		LiveKeys:   db.keydir.Len(),
	}, nil
}

func appendHintRecord(buf []byte, ts uint64, key string, vsize uint32, valOffset int64) []byte {
	var hdr [hintHeaderSize]byte
	cborx.WriteBE64(hdr[0:8], ts)
	cborx.WriteBE32(hdr[8:12], uint32(len(key)))
	cborx.WriteBE32(hdr[12:16], vsize)
	hdr[16] = flagPut
	cborx.WriteBE64(hdr[17:25], uint64(valOffset))
	buf = append(buf, hdr[:]...)
	buf = append(buf, key...)
	return buf
}

// Compact rewrites live entries into fresh compacted .wal + .hint segments, reclaiming tombstones and overwrites.
func (db *DB) Compact() (CompactStats, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return CompactStats{}, ErrClosed
	}

	var beforeBytes int64
	var oldSegs []uint32
	db.segSizes.ForEach(func(id uint32, sz int64) {
		beforeBytes += sz
		oldSegs = append(oldSegs, id)
	})
	sortx.SortStable(oldSegs, func(a, b uint32) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})

	// Close all read handles and active file safely after flushing
	if err := db.activeFile.Sync(); err != nil {
		return CompactStats{}, err
	}

	// Snapshot live keys sorted ASC
	var liveKeys []string
	db.keydir.ForEach(func(k string, _ KeydirEntry) {
		liveKeys = append(liveKeys, k)
	})
	sortx.SortStable(liveKeys, coreio.CompareStrings)

	nextID := db.activeSeg + 1
	for _, id := range oldSegs {
		if id >= nextID {
			nextID = id + 1
		}
	}

	newKD := mapx.NewStringMap[KeydirEntry]()
	newSegSizes := mapx.New[uint32, int64](uint32Hash, uint32Eq)

	var createdCompactIDs []uint32
	var afterBytes int64

	if len(liveKeys) > 0 {
		curID := nextID
		nextID++
		walTmp := walFilePath(db.dir, curID) + ".tmp"
		hintTmp := hintFilePath(db.dir, curID) + ".tmp"
		wf, err := os.OpenFile(walTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return CompactStats{}, err
		}
		hf, err := os.OpenFile(hintTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = wf.Close()
			_ = os.Remove(walTmp)
			return CompactStats{}, err
		}

		var curSize int64
		var hintBuf []byte

		flushSegment := func(id uint32, wFile *os.File, hFile *os.File, wTmp, hTmp string) error {
			if len(hintBuf) > 0 {
				if err := writeAllBytes(hFile, hintBuf); err != nil {
					return err
				}
				hintBuf = hintBuf[:0]
			}
			if err := wFile.Sync(); err != nil {
				return err
			}
			if err := hFile.Sync(); err != nil {
				return err
			}
			if err := wFile.Close(); err != nil {
				return err
			}
			if err := hFile.Close(); err != nil {
				return err
			}
			if err := os.Rename(wTmp, walFilePath(db.dir, id)); err != nil {
				return err
			}
			if err := os.Rename(hTmp, hintFilePath(db.dir, id)); err != nil {
				return err
			}
			return nil
		}

		for _, k := range liveKeys {
			oldEnt, _ := db.keydir.Get(k)
			rf, rerr := db.getReaderLocked(oldEnt.SegID)
			if rerr != nil {
				_ = wf.Close()
				_ = hf.Close()
				return CompactStats{}, rerr
			}
			val := make([]byte, oldEnt.ValSize)
			if oldEnt.ValSize > 0 {
				if _, err := rf.ReadAt(val, oldEnt.ValOffset); err != nil {
					_ = wf.Close()
					_ = hf.Close()
					return CompactStats{}, err
				}
			}
			frame := encodeWALFrame(oldEnt.Timestamp, flagPut, k, val)
			if curSize > 0 && curSize+int64(len(frame)) > db.maxSegBytes {
				if ferr := flushSegment(curID, wf, hf, walTmp, hintTmp); ferr != nil {
					return CompactStats{}, ferr
				}
				newSegSizes.Put(curID, curSize)
				afterBytes += curSize
				createdCompactIDs = append(createdCompactIDs, curID)

				curID = nextID
				nextID++
				walTmp = walFilePath(db.dir, curID) + ".tmp"
				hintTmp = hintFilePath(db.dir, curID) + ".tmp"
				wf, err = os.OpenFile(walTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if err != nil {
					return CompactStats{}, err
				}
				hf, err = os.OpenFile(hintTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if err != nil {
					_ = wf.Close()
					return CompactStats{}, err
				}
				curSize = 0
			}

			valOff := curSize + walHeaderSize + int64(len(k))
			if err := writeAllBytes(wf, frame); err != nil {
				_ = wf.Close()
				_ = hf.Close()
				return CompactStats{}, err
			}
			curSize += int64(len(frame))
			hintBuf = appendHintRecord(hintBuf, oldEnt.Timestamp, k, oldEnt.ValSize, valOff)
			newKD.Put(k, KeydirEntry{
				SegID:     curID,
				ValOffset: valOff,
				ValSize:   oldEnt.ValSize,
				Timestamp: oldEnt.Timestamp,
			})
		}

		if ferr := flushSegment(curID, wf, hf, walTmp, hintTmp); ferr != nil {
			return CompactStats{}, ferr
		}
		newSegSizes.Put(curID, curSize)
		afterBytes += curSize
		createdCompactIDs = append(createdCompactIDs, curID)
	}
	_ = createdCompactIDs

	// Close all cached readers and old active file BEFORE removing old .wal files (critical on Windows!)
	db.readHandles.ForEach(func(_ uint32, f *os.File) {
		_ = f.Close()
	})
	db.readHandles = mapx.New[uint32, *os.File](uint32Hash, uint32Eq)
	db.readOrder = nil
	_ = db.activeFile.Close()

	for _, oldID := range oldSegs {
		_ = os.Remove(walFilePath(db.dir, oldID))
		_ = os.Remove(hintFilePath(db.dir, oldID))
	}

	// Open a fresh empty active segment so compacted segments remain immutable (and hint fast-path applies!)
	newActiveID := nextID
	af, err := os.OpenFile(walFilePath(db.dir, newActiveID), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return CompactStats{}, err
	}
	newSegSizes.Put(newActiveID, 0)
	syncDir(db.dir)

	db.keydir = newKD
	db.segSizes = newSegSizes
	db.activeSeg = newActiveID
	db.activeFile = af
	db.activeSize = 0

	return CompactStats{
		BeforeBytes: beforeBytes,
		AfterBytes:  afterBytes,
		LiveKeys:    db.keydir.Len(),
	}, nil
}

// Close syncs active WAL and releases the advisory LOCK.
func (db *DB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil
	}
	db.closed = true
	if db.activeFile != nil {
		_ = db.activeFile.Sync()
		_ = db.activeFile.Close()
		db.activeFile = nil
	}
	db.readHandles.ForEach(func(_ uint32, f *os.File) {
		_ = f.Close()
	})
	db.readHandles = mapx.New[uint32, *os.File](uint32Hash, uint32Eq)
	db.readOrder = nil
	if db.lock != nil {
		err := db.lock.release()
		db.lock = nil
		return err
	}
	return nil
}

// CLI implements the `wal-kv` command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var dir string
	maxSeg := DefaultMaxSegBytes
	var subArgs []string

	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--dir" {
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "wal-kv: missing --dir value\n")
				return 2
			}
			dir = args[i]
			i++
			continue
		}
		if a == "--max-seg-bytes" {
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "wal-kv: missing --max-seg-bytes value\n")
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "wal-kv: invalid --max-seg-bytes\n")
				return 2
			}
			maxSeg = v
			i++
			continue
		}
		subArgs = args[i:]
		break
	}

	if dir == "" || len(subArgs) == 0 {
		_, _ = io.WriteString(stderr, "wal-kv: --dir and subcommand required\n")
		return 2
	}

	sub := subArgs[0]
	rest := subArgs[1:]

	// Pre-validate CLI subcommand flags before acquiring DB lock.
	noSync := false
	rawOut := false
	keysOnly := false
	var syncEvery int64 = 1
	var posArgs []string

	for j := 0; j < len(rest); j++ {
		switch rest[j] {
		case "--no-sync":
			noSync = true
		case "--raw":
			rawOut = true
		case "--keys-only":
			keysOnly = true
		case "--sync-every":
			j++
			if j >= len(rest) {
				_, _ = io.WriteString(stderr, "wal-kv: missing --sync-every value\n")
				return 2
			}
			v, ok := coreio.ParseInt64(rest[j])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "wal-kv: invalid --sync-every\n")
				return 2
			}
			syncEvery = v
		default:
			if strings.HasPrefix(rest[j], "-") {
				_, _ = io.WriteString(stderr, "wal-kv: unknown flag: "+rest[j]+"\n")
				return 2
			}
			posArgs = append(posArgs, rest[j])
		}
	}

	switch sub {
	case "put":
		if len(posArgs) != 2 {
			_, _ = io.WriteString(stderr, "wal-kv put: <KEY> <VALUE> required\n")
			return 2
		}
	case "get", "del", "scan-prefix":
		if len(posArgs) != 1 {
			_, _ = io.WriteString(stderr, "wal-kv "+sub+": single positional arg required\n")
			return 2
		}
	case "compact", "stats", "batch":
		if len(posArgs) != 0 {
			_, _ = io.WriteString(stderr, "wal-kv "+sub+": unexpected positional args\n")
			return 2
		}
	default:
		_, _ = io.WriteString(stderr, "wal-kv: unknown subcommand: "+sub+"\n")
		return 2
	}

	db, err := Open(dir, Options{MaxSegBytes: maxSeg})
	if err != nil {
		if errors.Is(err, ErrLocked) {
			_, _ = io.WriteString(stderr, "ERR locked\n")
			return 1
		}
		_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
		return 1
	}
	defer func() { _ = db.Close() }()

	switch sub {
	case "put":
		if err := db.Put(posArgs[0], []byte(posArgs[1]), !noSync); err != nil {
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		_, _ = io.WriteString(stdout, "OK\n")
		return 0

	case "get":
		val, err := db.Get(posArgs[0])
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				_, _ = io.WriteString(stderr, "NOT_FOUND\n")
				return 1
			}
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		_, _ = stdout.Write(val)
		if !rawOut {
			_, _ = stdout.Write([]byte{'\n'})
		}
		return 0

	case "del":
		if err := db.Delete(posArgs[0], !noSync); err != nil {
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		_, _ = io.WriteString(stdout, "OK\n")
		return 0

	case "scan-prefix":
		items, err := db.ScanPrefix(posArgs[0])
		if err != nil {
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		bw := coreio.NewBufWriter(stdout)
		for _, it := range items {
			_ = bw.WriteString(it.Key)
			if !keysOnly {
				_ = bw.WriteByte('\t')
				_ = bw.WriteBytes(it.Value)
			}
			_ = bw.WriteByte('\n')
		}
		_ = bw.Flush()
		return 0

	case "compact":
		cs, err := db.Compact()
		if err != nil {
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("before_bytes", jsonx.IntVal(cs.BeforeBytes))
		obj.ObjSet("after_bytes", jsonx.IntVal(cs.AfterBytes))
		obj.ObjSet("live_keys", jsonx.IntVal(int64(cs.LiveKeys)))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "stats":
		st, err := db.Stats()
		if err != nil {
			_, _ = io.WriteString(stderr, "wal-kv: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("segments", jsonx.IntVal(int64(st.Segments)))
		obj.ObjSet("total_bytes", jsonx.IntVal(st.TotalBytes))
		obj.ObjSet("live_keys", jsonx.IntVal(int64(st.LiveKeys)))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "batch":
		sc := bufio.NewScanner(stdin)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		var seq int64
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r\n")
			if strings.TrimSpace(line) == "" {
				continue
			}
			sp := strings.IndexByte(line, ' ')
			var op, restLine string
			if sp < 0 {
				op = line
			} else {
				op = line[:sp]
				restLine = line[sp+1:]
			}
			switch op {
			case "PUT":
				sp2 := strings.IndexByte(restLine, ' ')
				if sp2 < 0 {
					_, _ = io.WriteString(stderr, "wal-kv batch: malformed PUT\n")
					return 1
				}
				k := restLine[:sp2]
				v := restLine[sp2+1:]
				seq++
				doSyncNow := (seq % syncEvery) == 0
				if err := db.Put(k, []byte(v), doSyncNow); err != nil {
					_, _ = io.WriteString(stderr, "wal-kv batch: "+err.Error()+"\n")
					return 1
				}
				if doSyncNow {
					_, _ = io.WriteString(stdout, "ACK "+coreio.FormatIntDecimal(seq)+"\n")
				}
			case "DEL":
				k := restLine
				seq++
				doSyncNow := (seq % syncEvery) == 0
				if err := db.Delete(k, doSyncNow); err != nil {
					_, _ = io.WriteString(stderr, "wal-kv batch: "+err.Error()+"\n")
					return 1
				}
				if doSyncNow {
					_, _ = io.WriteString(stdout, "ACK "+coreio.FormatIntDecimal(seq)+"\n")
				}
			case "GET":
				val, gerr := db.Get(restLine)
				if errors.Is(gerr, ErrNotFound) {
					_, _ = io.WriteString(stdout, "NOT_FOUND\n")
				} else if gerr != nil {
					_, _ = io.WriteString(stderr, "wal-kv batch: "+gerr.Error()+"\n")
					return 1
				} else {
					_, _ = io.WriteString(stdout, "VAL "+string(val)+"\n")
				}
			case "SYNC", "COMMIT":
				if err := db.Sync(); err != nil {
					_, _ = io.WriteString(stderr, "wal-kv batch: "+err.Error()+"\n")
					return 1
				}
				_, _ = io.WriteString(stdout, "ACK "+coreio.FormatIntDecimal(seq)+"\n")
			default:
				_, _ = io.WriteString(stderr, "wal-kv batch: unknown op: "+op+"\n")
				return 1
			}
		}
		if err := sc.Err(); err != nil {
			_, _ = io.WriteString(stderr, "wal-kv batch: "+err.Error()+"\n")
			return 1
		}
		_ = db.Sync()
		return 0
	}
	return 2
}
