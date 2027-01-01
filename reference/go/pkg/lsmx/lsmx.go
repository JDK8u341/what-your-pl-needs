package lsmx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = binx.AlgHexLower
	_ = walx.DefaultMaxSegBytes
}

const (
	sstFooterMagic    = "WYPNLSM1"
	sstFooterSize     = 48
	sstBlockTarget    = 4096
	sstMaxTableTarget = 256 * 1024
	maxLevels         = 7
)

var (
	ErrNotFound = errors.New("lsmx: key not found")
	ErrClosed   = errors.New("lsmx: engine closed")
	ErrCorrupt  = errors.New("lsmx: corrupt SSTable or manifest")
)

// Options configures the LSM-Tree engine.
type Options struct {
	MemTableBytes   int
	L0Trigger       int
	BloomBitsPerKey int
}

func (o Options) normalized() Options {
	if o.MemTableBytes <= 0 {
		o.MemTableBytes = 64 * 1024
	}
	if o.L0Trigger <= 0 {
		o.L0Trigger = 4
	}
	if o.BloomBitsPerKey <= 0 {
		o.BloomBitsPerKey = 10
	}
	return o
}

// Entry represents a versioned KV or tombstone record.
type Entry struct {
	Key       []byte
	Value     []byte
	Seq       uint64
	Tombstone bool
}

// KVEntry represents a live user key-value pair returned by Scan.
type KVEntry struct {
	Key   []byte
	Value []byte
}

// Stats reports LSM level counts, disk usage, and Bloom filter efficiency metrics.
type Stats struct {
	Levels              [maxLevels]int
	TotalDiskBytes      int64
	BloomChecks         uint64
	BloomFalsePositives uint64
	SSTableDataReads    uint64
}

func readLE32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func writeLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func readLE64(b []byte) uint64 {
	return uint64(b[0]) | (uint64(b[1]) << 8) | (uint64(b[2]) << 16) | (uint64(b[3]) << 24) |
		(uint64(b[4]) << 32) | (uint64(b[5]) << 40) | (uint64(b[6]) << 48) | (uint64(b[7]) << 56)
}

func writeLE64(b []byte, v uint64) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	b[4] = byte(v >> 32)
	b[5] = byte(v >> 40)
	b[6] = byte(v >> 48)
	b[7] = byte(v >> 56)
}

func writeAll(f *os.File, b []byte) error {
	for len(b) > 0 {
		n, err := f.Write(b)
		if n > 0 {
			b = b[n:]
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

// ---------- BloomFilter (SHA-256 double hashing, 0% false negatives) ----------

// BloomFilter is a compact probabilistic membership filter.
type BloomFilter struct {
	M    uint64
	K    uint8
	Bits []byte
}

// BuildBloom builds a Bloom filter over sorted or unique keys using bitsPerKey bits per key.
func BuildBloom(keys [][]byte, bitsPerKey int) *BloomFilter {
	if bitsPerKey < 4 {
		bitsPerKey = 4
	}
	m := uint64(len(keys) * bitsPerKey)
	if m < 64 {
		m = 64
	}
	k := int((float64(bitsPerKey)*0.69) + 0.5)
	if k < 1 {
		k = 1
	}
	if k > 16 {
		k = 16
	}
	bits := make([]byte, (m+7)/8)
	for _, key := range keys {
		d := cryptox.SHA256Sum(key)
		h1 := readLE64(d[0:8])
		h2 := readLE64(d[8:16]) | 1
		for i := 0; i < k; i++ {
			pos := (h1 + uint64(i)*h2) % m
			bits[pos>>3] |= 1 << (pos & 7)
		}
	}
	return &BloomFilter{M: m, K: uint8(k), Bits: bits}
}

// MayContain reports whether key may be in the filter (never returns false if key was inserted).
func (bf *BloomFilter) MayContain(key []byte) bool {
	if bf == nil || bf.M == 0 {
		return true
	}
	d := cryptox.SHA256Sum(key)
	h1 := readLE64(d[0:8])
	h2 := readLE64(d[8:16]) | 1
	for i := 0; i < int(bf.K); i++ {
		pos := (h1 + uint64(i)*h2) % bf.M
		if (bf.Bits[pos>>3] & (1 << (pos & 7))) == 0 {
			return false
		}
	}
	return true
}

func (bf *BloomFilter) encode() []byte {
	out := make([]byte, 9+len(bf.Bits))
	writeLE64(out[0:8], bf.M)
	out[8] = bf.K
	copy(out[9:], bf.Bits)
	return out
}

func decodeBloom(b []byte) (*BloomFilter, error) {
	if len(b) < 9 {
		return nil, ErrCorrupt
	}
	m := readLE64(b[0:8])
	k := b[8]
	wantBytes := int((m + 7) / 8)
	if len(b) != 9+wantBytes || m == 0 || k == 0 {
		return nil, ErrCorrupt
	}
	bits := make([]byte, wantBytes)
	copy(bits, b[9:])
	return &BloomFilter{M: m, K: k, Bits: bits}, nil
}

// ---------- MemTable (Sorted SkipList by Key ASC, Seq DESC) ----------

const maxSkipHeight = 16

type skipNode struct {
	entry Entry
	next  []*skipNode
}

type memTable struct {
	head      *skipNode
	height    int
	approxMem int
	count     int
	rng       uint64
}

func newMemTable() *memTable {
	return &memTable{
		head:   &skipNode{next: make([]*skipNode, maxSkipHeight)},
		height: 1,
		rng:    0x85ebca6b27d4eb4f,
	}
}

func (m *memTable) randHeight() int {
	h := 1
	for h < maxSkipHeight {
		m.rng ^= m.rng << 13
		m.rng ^= m.rng >> 7
		m.rng ^= m.rng << 17
		if (m.rng & 3) != 0 {
			break
		}
		h++
	}
	return h
}

func compareEntry(aKey []byte, aSeq uint64, bKey []byte, bSeq uint64) int {
	c := bytes.Compare(aKey, bKey)
	if c != 0 {
		return c
	}
	if aSeq > bSeq {
		return -1
	}
	if aSeq < bSeq {
		return 1
	}
	return 0
}

func (m *memTable) put(e Entry) {
	var prev [maxSkipHeight]*skipNode
	cur := m.head
	for lvl := m.height - 1; lvl >= 0; lvl-- {
		for cur.next[lvl] != nil && compareEntry(cur.next[lvl].entry.Key, cur.next[lvl].entry.Seq, e.Key, e.Seq) < 0 {
			cur = cur.next[lvl]
		}
		prev[lvl] = cur
	}
	h := m.randHeight()
	if h > m.height {
		for lvl := m.height; lvl < h; lvl++ {
			prev[lvl] = m.head
		}
		m.height = h
	}
	nd := &skipNode{
		entry: Entry{
			Key:       append([]byte(nil), e.Key...),
			Value:     append([]byte(nil), e.Value...),
			Seq:       e.Seq,
			Tombstone: e.Tombstone,
		},
		next: make([]*skipNode, h),
	}
	for lvl := 0; lvl < h; lvl++ {
		nd.next[lvl] = prev[lvl].next[lvl]
		prev[lvl].next[lvl] = nd
	}
	m.approxMem += len(e.Key) + len(e.Value) + 64
	m.count++
}

func (m *memTable) get(key []byte) (Entry, bool) {
	cur := m.head
	for lvl := m.height - 1; lvl >= 0; lvl-- {
		for cur.next[lvl] != nil && bytes.Compare(cur.next[lvl].entry.Key, key) < 0 {
			cur = cur.next[lvl]
		}
	}
	cand := cur.next[0]
	if cand != nil && bytes.Equal(cand.entry.Key, key) {
		return cand.entry, true
	}
	return Entry{}, false
}

func (m *memTable) entries() []Entry {
	out := make([]Entry, 0, m.count)
	for cur := m.head.next[0]; cur != nil; cur = cur.next[0] {
		out = append(out, cur.entry)
	}
	return out
}

// ---------- SSTable Writer & Reader ----------

type indexEntry struct {
	lastKey []byte
	off     uint64
	length  uint32
}

// SSTableWriter builds an immutable sorted SSTable with prefix-compressed deflate blocks,
// Bloom filter, index block, and CRC-protected footer.
type SSTableWriter struct {
	path        string
	tmpPath     string
	file        *os.File
	offset      uint64
	bitsPerKey  int
	blockBuf    []byte
	lastKey     []byte
	blockKeys   int
	uniqueKeys  [][]byte
	prevUnique  []byte
	index       []indexEntry
	count       int
	minKey      []byte
	maxKey      []byte
	closed      bool
}

// NewSSTableWriter creates a temporary SSTable file ready to accept sorted entries.
func NewSSTableWriter(path string, bitsPerKey int) (*SSTableWriter, error) {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return &SSTableWriter{
		path:       path,
		tmpPath:    tmp,
		file:       f,
		bitsPerKey: bitsPerKey,
	}, nil
}

func sharedPrefixLen(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// Add appends an entry in strictly ascending (Key ASC, Seq DESC) order.
func (w *SSTableWriter) Add(e Entry) error {
	if w.count == 0 {
		w.minKey = append([]byte(nil), e.Key...)
	}
	w.maxKey = append(w.maxKey[:0], e.Key...)
	w.count++

	if len(w.uniqueKeys) == 0 || !bytes.Equal(w.prevUnique, e.Key) {
		kc := append([]byte(nil), e.Key...)
		w.uniqueKeys = append(w.uniqueKeys, kc)
		w.prevUnique = kc
	}

	shared := 0
	if w.blockKeys > 0 {
		shared = sharedPrefixLen(w.lastKey, e.Key)
	}
	unshared := len(e.Key) - shared

	w.blockBuf = bitpackx.EncodeULEB128(w.blockBuf, uint64(shared))
	w.blockBuf = bitpackx.EncodeULEB128(w.blockBuf, uint64(unshared))
	w.blockBuf = bitpackx.EncodeULEB128(w.blockBuf, uint64(len(e.Value)))
	if e.Tombstone {
		w.blockBuf = append(w.blockBuf, 1)
	} else {
		w.blockBuf = append(w.blockBuf, 0)
	}
	w.blockBuf = bitpackx.EncodeULEB128(w.blockBuf, e.Seq)
	w.blockBuf = append(w.blockBuf, e.Key[shared:]...)
	w.blockBuf = append(w.blockBuf, e.Value...)

	w.lastKey = append(w.lastKey[:0], e.Key...)
	w.blockKeys++

	if len(w.blockBuf) >= sstBlockTarget {
		return w.flushBlock()
	}
	return nil
}

func compressBlockDeflate(raw []byte) ([]byte, bool) {
	if len(raw) < 64 {
		return raw, false
	}
	var out bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(raw))
	bw := coreio.NewBufWriter(&out)
	if err := deflatex.CompressRaw(br, bw, 1); err != nil {
		return raw, false
	}
	comp := out.Bytes()
	if len(comp) >= len(raw) {
		return raw, false
	}
	return comp, true
}

func decompressBlockDeflate(comp []byte) ([]byte, error) {
	var out bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(comp))
	bw := coreio.NewBufWriter(&out)
	if err := deflatex.DecompressRaw(br, bw, 64*1024*1024); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (w *SSTableWriter) flushBlock() error {
	if len(w.blockBuf) == 0 {
		return nil
	}
	payload, compressed := compressBlockDeflate(w.blockBuf)
	frame := make([]byte, 1+len(payload)+4)
	if compressed {
		frame[0] = 1
	} else {
		frame[0] = 0
	}
	copy(frame[1:], payload)
	crc := crcx.SumCRC32(frame[:1+len(payload)])
	writeLE32(frame[1+len(payload):], crc)

	if err := writeAll(w.file, frame); err != nil {
		return err
	}
	w.index = append(w.index, indexEntry{
		lastKey: append([]byte(nil), w.lastKey...),
		off:     w.offset,
		length:  uint32(len(frame)),
	})
	w.offset += uint64(len(frame))
	w.blockBuf = w.blockBuf[:0]
	w.blockKeys = 0
	return nil
}

// Finish writes filter, index, and footer, fsyncs, and atomically renames into place.
func (w *SSTableWriter) Finish() (uint64, error) {
	if w.closed {
		return 0, nil
	}
	if err := w.flushBlock(); err != nil {
		_ = w.Abort()
		return 0, err
	}

	bf := BuildBloom(w.uniqueKeys, w.bitsPerKey)
	filterBytes := bf.encode()
	filterOff := w.offset
	filterLen := uint64(len(filterBytes))
	if err := writeAll(w.file, filterBytes); err != nil {
		_ = w.Abort()
		return 0, err
	}
	w.offset += filterLen

	var idxRaw []byte
	idxRaw = bitpackx.EncodeULEB128(idxRaw, uint64(len(w.index)))
	for _, ie := range w.index {
		idxRaw = bitpackx.EncodeULEB128(idxRaw, uint64(len(ie.lastKey)))
		idxRaw = append(idxRaw, ie.lastKey...)
		idxRaw = bitpackx.EncodeULEB128(idxRaw, ie.off)
		idxRaw = bitpackx.EncodeULEB128(idxRaw, uint64(ie.length))
	}
	idxCRC := crcx.SumCRC32(idxRaw)
	idxBlock := make([]byte, len(idxRaw)+4)
	copy(idxBlock, idxRaw)
	writeLE32(idxBlock[len(idxRaw):], idxCRC)

	indexOff := w.offset
	indexLen := uint64(len(idxBlock))
	if err := writeAll(w.file, idxBlock); err != nil {
		_ = w.Abort()
		return 0, err
	}
	w.offset += indexLen

	var footer [sstFooterSize]byte
	writeLE64(footer[0:8], filterOff)
	writeLE64(footer[8:16], filterLen)
	writeLE64(footer[16:24], indexOff)
	writeLE64(footer[24:32], indexLen)
	copy(footer[32:40], sstFooterMagic)
	fcrc := crcx.SumCRC32(footer[0:40])
	writeLE32(footer[40:44], fcrc)

	if err := writeAll(w.file, footer[:]); err != nil {
		_ = w.Abort()
		return 0, err
	}
	w.offset += sstFooterSize

	if err := w.file.Sync(); err != nil {
		_ = w.Abort()
		return 0, err
	}
	if err := w.file.Close(); err != nil {
		_ = os.Remove(w.tmpPath)
		w.closed = true
		return 0, err
	}
	if err := os.Rename(w.tmpPath, w.path); err != nil {
		_ = os.Remove(w.tmpPath)
		w.closed = true
		return 0, err
	}
	w.closed = true
	return w.offset, nil
}

// Abort closes and deletes the temporary SSTable file.
func (w *SSTableWriter) Abort() error {
	if w.closed {
		return nil
	}
	w.closed = true
	_ = w.file.Close()
	return os.Remove(w.tmpPath)
}

type tableMeta struct {
	ID       uint64
	Level    int
	FileSize uint64
	MinKey   []byte
	MaxKey   []byte
}

// SSTableReader reads an immutable SSTable with cached Bloom filter and Index block.
type SSTableReader struct {
	meta   tableMeta
	path   string
	file   *os.File
	bloom  *BloomFilter
	index  []indexEntry
}

// OpenSSTableReader opens an SSTable, validates footer/index CRCs, and loads Bloom & Index.
func OpenSSTableReader(path string, meta tableMeta) (*SSTableReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.Size() < sstFooterSize {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	meta.FileSize = uint64(st.Size())
	var footer [sstFooterSize]byte
	if _, err := f.ReadAt(footer[:], st.Size()-sstFooterSize); err != nil {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	if string(footer[32:40]) != sstFooterMagic {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	if crcx.SumCRC32(footer[0:40]) != readLE32(footer[40:44]) {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	filterOff := readLE64(footer[0:8])
	filterLen := readLE64(footer[8:16])
	indexOff := readLE64(footer[16:24])
	indexLen := readLE64(footer[24:32])
	dataEnd := uint64(st.Size() - sstFooterSize)
	if filterOff+filterLen > dataEnd || indexOff+indexLen > dataEnd || indexLen < 4 {
		_ = f.Close()
		return nil, ErrCorrupt
	}

	fBuf := make([]byte, filterLen)
	if _, err := f.ReadAt(fBuf, int64(filterOff)); err != nil {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	bf, err := decodeBloom(fBuf)
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	iBuf := make([]byte, indexLen)
	if _, err := f.ReadAt(iBuf, int64(indexOff)); err != nil {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	rawIdx := iBuf[:len(iBuf)-4]
	if crcx.SumCRC32(rawIdx) != readLE32(iBuf[len(iBuf)-4:]) {
		_ = f.Close()
		return nil, ErrCorrupt
	}

	pos := 0
	cnt64, pos, err := bitpackx.DecodeULEB64(rawIdx, pos)
	if err != nil {
		_ = f.Close()
		return nil, ErrCorrupt
	}
	idx := make([]indexEntry, 0, int(cnt64))
	for i := 0; i < int(cnt64); i++ {
		klen, p2, err := bitpackx.DecodeULEB64(rawIdx, pos)
		if err != nil || p2+int(klen) > len(rawIdx) {
			_ = f.Close()
			return nil, ErrCorrupt
		}
		lk := make([]byte, int(klen))
		copy(lk, rawIdx[p2:p2+int(klen)])
		pos = p2 + int(klen)
		off, pos2, err := bitpackx.DecodeULEB64(rawIdx, pos)
		if err != nil {
			_ = f.Close()
			return nil, ErrCorrupt
		}
		blen, pos3, err := bitpackx.DecodeULEB64(rawIdx, pos2)
		if err != nil {
			_ = f.Close()
			return nil, ErrCorrupt
		}
		pos = pos3
		idx = append(idx, indexEntry{lastKey: lk, off: off, length: uint32(blen)})
	}

	return &SSTableReader{
		meta:  meta,
		path:  path,
		file:  f,
		bloom: bf,
		index: idx,
	}, nil
}

func (r *SSTableReader) close() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

func (r *SSTableReader) readBlockEntries(blockIdx int) ([]Entry, error) {
	ie := r.index[blockIdx]
	frame := make([]byte, ie.length)
	if _, err := r.file.ReadAt(frame, int64(ie.off)); err != nil {
		return nil, ErrCorrupt
	}
	if len(frame) < 5 {
		return nil, ErrCorrupt
	}
	wantCRC := readLE32(frame[len(frame)-4:])
	if crcx.SumCRC32(frame[:len(frame)-4]) != wantCRC {
		return nil, ErrCorrupt
	}
	var raw []byte
	if frame[0] == 1 {
		var derr error
		raw, derr = decompressBlockDeflate(frame[1 : len(frame)-4])
		if derr != nil {
			return nil, ErrCorrupt
		}
	} else {
		raw = frame[1 : len(frame)-4]
	}

	var entries []Entry
	var prevKey []byte
	pos := 0
	for pos < len(raw) {
		shared, p1, err := bitpackx.DecodeULEB64(raw, pos)
		if err != nil {
			return nil, ErrCorrupt
		}
		unshared, p2, err := bitpackx.DecodeULEB64(raw, p1)
		if err != nil {
			return nil, ErrCorrupt
		}
		vlen, p3, err := bitpackx.DecodeULEB64(raw, p2)
		if err != nil || p3 >= len(raw) {
			return nil, ErrCorrupt
		}
		tomb := raw[p3] != 0
		seq, p4, err := bitpackx.DecodeULEB64(raw, p3+1)
		if err != nil || int(shared) > len(prevKey) || p4+int(unshared)+int(vlen) > len(raw) {
			return nil, ErrCorrupt
		}
		key := make([]byte, int(shared)+int(unshared))
		copy(key[:shared], prevKey[:shared])
		copy(key[shared:], raw[p4:p4+int(unshared)])
		val := make([]byte, int(vlen))
		copy(val, raw[p4+int(unshared):p4+int(unshared)+int(vlen)])
		pos = p4 + int(unshared) + int(vlen)
		prevKey = key
		entries = append(entries, Entry{
			Key:       key,
			Value:     val,
			Seq:       seq,
			Tombstone: tomb,
		})
	}
	return entries, nil
}

func (r *SSTableReader) get(key []byte, stats *Stats) (Entry, bool, error) {
	if len(r.index) == 0 {
		return Entry{}, false, nil
	}
	if len(r.meta.MinKey) > 0 && (bytes.Compare(key, r.meta.MinKey) < 0 || bytes.Compare(key, r.meta.MaxKey) > 0) {
		return Entry{}, false, nil
	}
	stats.BloomChecks++
	if !r.bloom.MayContain(key) {
		return Entry{}, false, nil
	}
	stats.SSTableDataReads++

	lo, hi := 0, len(r.index)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if bytes.Compare(r.index[mid].lastKey, key) < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= len(r.index) {
		stats.BloomFalsePositives++
		return Entry{}, false, nil
	}
	entries, err := r.readBlockEntries(lo)
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		c := bytes.Compare(e.Key, key)
		if c == 0 {
			return e, true, nil
		}
		if c > 0 {
			break
		}
	}
	stats.BloomFalsePositives++
	return Entry{}, false, nil
}

// sstIterator streams entries from a single SSTable one block at a time (bounded RAM).
type sstIterator struct {
	r        *SSTableReader
	blockIdx int
	entries  []Entry
	pos      int
	err      error
}

func newSSTIterator(r *SSTableReader, startKey []byte) *sstIterator {
	it := &sstIterator{r: r}
	if len(r.index) == 0 {
		return it
	}
	bIdx := 0
	if len(startKey) > 0 {
		lo, hi := 0, len(r.index)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if bytes.Compare(r.index[mid].lastKey, startKey) < 0 {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		bIdx = lo
	}
	it.blockIdx = bIdx
	it.loadBlock()
	if len(startKey) > 0 && it.valid() {
		for it.valid() && bytes.Compare(it.entries[it.pos].Key, startKey) < 0 {
			it.next()
		}
	}
	return it
}

func (it *sstIterator) loadBlock() {
	it.entries = nil
	it.pos = 0
	if it.blockIdx >= len(it.r.index) {
		return
	}
	ents, err := it.r.readBlockEntries(it.blockIdx)
	if err != nil {
		it.err = err
		return
	}
	it.entries = ents
}

func (it *sstIterator) valid() bool {
	return it.err == nil && it.pos < len(it.entries)
}

func (it *sstIterator) peek() Entry {
	return it.entries[it.pos]
}

func (it *sstIterator) next() {
	it.pos++
	if it.pos >= len(it.entries) {
		it.blockIdx++
		it.loadBlock()
	}
}

// ---------- LSM Engine ----------

// Engine is a crash-safe Leveled LSM-Tree KV storage engine.
type Engine struct {
	mu           sync.Mutex
	dir          string
	opts         Options
	seq          uint64
	nextTableID  uint64
	manifestGen  uint64
	mem          *memTable
	walFile      *os.File
	walID        uint64
	levels       [maxLevels][]*SSTableReader
	stats        Stats
	closed       bool
}

func formatTableName(id uint64) string {
	s := coreio.FormatUintDecimal(id)
	for len(s) < 6 {
		s = "0" + s
	}
	return s + ".sst"
}

func formatWALName(id uint64) string {
	s := coreio.FormatUintDecimal(id)
	for len(s) < 6 {
		s = "0" + s
	}
	return "wal-" + s + ".log"
}

func formatManifestName(gen uint64) string {
	s := coreio.FormatUintDecimal(gen)
	for len(s) < 6 {
		s = "0" + s
	}
	return "MANIFEST-" + s
}

func u64Hash(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	return k
}

func u64Eq(a, b uint64) bool { return a == b }

// Open opens or recovers an LSM-Tree engine in dir.
func Open(dir string, opts Options) (*Engine, error) {
	if dir == "" {
		return nil, errors.New("lsmx: empty dir")
	}
	opts = opts.normalized()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	eng := &Engine{
		dir:         dir,
		opts:        opts,
		nextTableID: 1,
		mem:         newMemTable(),
	}

	if err := eng.recover(); err != nil {
		eng.closeAllReaders()
		return nil, err
	}

	// Open active WAL for appending
	walPath := filepath.Join(dir, formatWALName(eng.walID))
	wf, err := os.OpenFile(walPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		eng.closeAllReaders()
		return nil, err
	}
	eng.walFile = wf
	eng.loadStats()
	return eng, nil
}

func (e *Engine) closeAllReaders() {
	for lvl := 0; lvl < maxLevels; lvl++ {
		for _, r := range e.levels[lvl] {
			r.close()
		}
		e.levels[lvl] = nil
	}
}

func (e *Engine) loadStats() {
	raw, err := os.ReadFile(filepath.Join(e.dir, "STATS.json"))
	if err != nil {
		return
	}
	v, err := jsonx.Parse(raw, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		return
	}
	if x, ok := v.ObjGet("bloom_checks"); ok && x.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(x.NumRaw); ok2 {
			e.stats.BloomChecks = n
		}
	}
	if x, ok := v.ObjGet("bloom_false_positives"); ok && x.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(x.NumRaw); ok2 {
			e.stats.BloomFalsePositives = n
		}
	}
	if x, ok := v.ObjGet("sstable_data_reads"); ok && x.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(x.NumRaw); ok2 {
			e.stats.SSTableDataReads = n
		}
	}
}

func (e *Engine) saveStats() {
	obj := jsonx.ObjectVal()
	obj.ObjSet("bloom_checks", jsonx.UintVal(e.stats.BloomChecks))
	obj.ObjSet("bloom_false_positives", jsonx.UintVal(e.stats.BloomFalsePositives))
	obj.ObjSet("sstable_data_reads", jsonx.UintVal(e.stats.SSTableDataReads))
	raw, err := jsonx.EncodeCompact(obj)
	if err != nil {
		return
	}
	tmp := filepath.Join(e.dir, "STATS.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, filepath.Join(e.dir, "STATS.json"))
	}
}

func (e *Engine) recover() error {
	liveTables := mapx.New[uint64, bool](u64Hash, u64Eq)

	curPath := filepath.Join(e.dir, "CURRENT")
	if rawCur, err := os.ReadFile(curPath); err == nil {
		manName := strings.TrimSpace(string(rawCur))
		if manName != "" {
			if err := e.loadManifest(filepath.Join(e.dir, manName), liveTables); err != nil {
				return err
			}
		}
	}

	// Scan directory: remove orphaned .sst/.tmp files and replay WAL logs in order.
	res, err := walkx.Walk(e.dir, walkx.WalkOptions{NoIgnore: true, MaxDepth: 1})
	if err != nil {
		return err
	}
	var walNames []string
	for _, ent := range res.Entries {
		if ent.Kind != walkx.KindFile {
			continue
		}
		name := ent.RelPath
		if len(name) > 4 && name[len(name)-4:] == ".tmp" {
			_ = os.Remove(ent.FullPath)
			continue
		}
		if len(name) == 10 && name[6:] == ".sst" {
			if id, ok := coreio.ParseUint64(name[:6]); ok {
				if !liveTables.Has(id) {
					_ = os.Remove(ent.FullPath)
				}
			}
			continue
		}
		if len(name) == 14 && name[:4] == "wal-" && name[10:] == ".log" {
			walNames = append(walNames, name)
		}
	}
	sortx.SortStable(walNames, coreio.CompareStrings)

	var maxWalID uint64
	for _, wn := range walNames {
		if id, ok := coreio.ParseUint64(wn[4:10]); ok && id > maxWalID {
			maxWalID = id
		}
		if err := e.replayWAL(filepath.Join(e.dir, wn)); err != nil {
			return err
		}
	}
	if maxWalID == 0 {
		e.walID = 1
	} else {
		e.walID = maxWalID
	}
	return nil
}

func (e *Engine) loadManifest(path string, liveTables *mapx.Map[uint64, bool]) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	v, err := jsonx.Parse(raw, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		return ErrCorrupt
	}
	if g, ok := v.ObjGet("gen"); ok && g.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(g.NumRaw); ok2 {
			e.manifestGen = n
		}
	}
	if ns, ok := v.ObjGet("next_table_id"); ok && ns.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(ns.NumRaw); ok2 && n > e.nextTableID {
			e.nextTableID = n
		}
	}
	if sq, ok := v.ObjGet("seq"); ok && sq.Kind == jsonx.KindNumber {
		if n, ok2 := coreio.ParseUint64(sq.NumRaw); ok2 && n > e.seq {
			e.seq = n
		}
	}
	if tbls, ok := v.ObjGet("tables"); ok && tbls.Kind == jsonx.KindArray {
		for _, item := range tbls.Arr {
			if item.Kind != jsonx.KindObject {
				continue
			}
			idVal, ok1 := item.ObjGet("id")
			lvlVal, ok2 := item.ObjGet("level")
			if !ok1 || !ok2 {
				continue
			}
			id, okA := coreio.ParseUint64(idVal.NumRaw)
			lvl, okB := coreio.ParseInt64(lvlVal.NumRaw)
			if !okA || !okB || lvl < 0 || lvl >= maxLevels {
				continue
			}
			var minK, maxK []byte
			if mn, ok := item.ObjGet("min"); ok && mn.Kind == jsonx.KindString {
				if dec, derr := binx.Base64Decode([]byte(mn.Str), false, false, false); derr == nil {
					minK = dec
				}
			}
			if mx, ok := item.ObjGet("max"); ok && mx.Kind == jsonx.KindString {
				if dec, derr := binx.Base64Decode([]byte(mx.Str), false, false, false); derr == nil {
					maxK = dec
				}
			}
			meta := tableMeta{ID: id, Level: int(lvl), MinKey: minK, MaxKey: maxK}
			r, rerr := OpenSSTableReader(filepath.Join(e.dir, formatTableName(id)), meta)
			if rerr != nil {
				return rerr
			}
			e.levels[lvl] = append(e.levels[lvl], r)
			liveTables.Put(id, true)
			if id >= e.nextTableID {
				e.nextTableID = id + 1
			}
		}
	}
	return nil
}

func (e *Engine) commitManifest() error {
	e.manifestGen++
	manName := formatManifestName(e.manifestGen)
	manPath := filepath.Join(e.dir, manName)

	obj := jsonx.ObjectVal()
	obj.ObjSet("gen", jsonx.UintVal(e.manifestGen))
	obj.ObjSet("next_table_id", jsonx.UintVal(e.nextTableID))
	obj.ObjSet("seq", jsonx.UintVal(e.seq))
	var arr []*jsonx.Value
	for lvl := 0; lvl < maxLevels; lvl++ {
		for _, r := range e.levels[lvl] {
			to := jsonx.ObjectVal()
			to.ObjSet("id", jsonx.UintVal(r.meta.ID))
			to.ObjSet("level", jsonx.IntVal(int64(lvl)))
			to.ObjSet("min", jsonx.StringVal(binx.Base64Encode(r.meta.MinKey, false, false)))
			to.ObjSet("max", jsonx.StringVal(binx.Base64Encode(r.meta.MaxKey, false, false)))
			arr = append(arr, to)
		}
	}
	obj.ObjSet("tables", jsonx.ArrayVal(arr))
	raw, err := jsonx.EncodeCompact(obj)
	if err != nil {
		return err
	}

	mf, err := os.OpenFile(manPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := writeAll(mf, raw); err != nil {
		_ = mf.Close()
		return err
	}
	if err := mf.Sync(); err != nil {
		_ = mf.Close()
		return err
	}
	if err := mf.Close(); err != nil {
		return err
	}

	curTmp := filepath.Join(e.dir, "CURRENT.tmp")
	cf, err := os.OpenFile(curTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := writeAll(cf, []byte(manName+"\n")); err != nil {
		_ = cf.Close()
		return err
	}
	if err := cf.Sync(); err != nil {
		_ = cf.Close()
		return err
	}
	if err := cf.Close(); err != nil {
		return err
	}
	return os.Rename(curTmp, filepath.Join(e.dir, "CURRENT"))
}

func (e *Engine) replayWAL(walPath string) error {
	f, err := os.Open(walPath)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	fileLen := st.Size()
	var pos int64
	var validEnd int64
	var hdr [21]byte // crc(4) | op(1) | seq(8) | klen(4) | vlen(4)

	for pos+21 <= fileLen {
		if _, err := f.ReadAt(hdr[:], pos); err != nil {
			break
		}
		expCRC := readLE32(hdr[0:4])
		op := hdr[4]
		seq := readLE64(hdr[5:13])
		klen := readLE32(hdr[13:17])
		vlen := readLE32(hdr[17:21])
		if (op != 0 && op != 1) || klen > 64*1024 || vlen > 16*1024*1024 {
			break
		}
		frameEnd := pos + 21 + int64(klen) + int64(vlen)
		if frameEnd < pos || frameEnd > fileLen {
			break
		}
		body := make([]byte, int(klen)+int(vlen))
		if len(body) > 0 {
			if _, err := f.ReadAt(body, pos+21); err != nil {
				break
			}
		}
		h := crcx.NewCRC32()
		h.Update(hdr[4:21])
		h.Update(body)
		if h.Final() != expCRC {
			break
		}
		key := body[:klen]
		val := body[klen:]
		e.mem.put(Entry{
			Key:       key,
			Value:     val,
			Seq:       seq,
			Tombstone: op == 1,
		})
		if seq > e.seq {
			e.seq = seq
		}
		pos = frameEnd
		validEnd = pos
	}
	_ = f.Close()

	if validEnd < fileLen {
		if tf, err := os.OpenFile(walPath, os.O_RDWR, 0o644); err == nil {
			_ = tf.Truncate(validEnd)
			_ = tf.Sync()
			_ = tf.Close()
		}
	}
	return nil
}

func encodeWALRecord(op byte, seq uint64, key, val []byte) []byte {
	rec := make([]byte, 21+len(key)+len(val))
	rec[4] = op
	writeLE64(rec[5:13], seq)
	writeLE32(rec[13:17], uint32(len(key)))
	writeLE32(rec[17:21], uint32(len(val)))
	copy(rec[21:], key)
	copy(rec[21+len(key):], val)
	crc := crcx.SumCRC32(rec[4:])
	writeLE32(rec[0:4], crc)
	return rec
}

// Put writes key -> val to WAL + MemTable and triggers flush/compaction when thresholds are met.
func (e *Engine) Put(key, val []byte, doSync bool) error {
	return e.writeOp(0, key, val, doSync)
}

// Delete writes a tombstone for key to WAL + MemTable.
func (e *Engine) Delete(key []byte, doSync bool) error {
	return e.writeOp(1, key, nil, doSync)
}

func (e *Engine) writeOp(op byte, key, val []byte, doSync bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	e.seq++
	seq := e.seq
	rec := encodeWALRecord(op, seq, key, val)
	if err := writeAll(e.walFile, rec); err != nil {
		return err
	}
	if doSync {
		if err := e.walFile.Sync(); err != nil {
			return err
		}
	}
	e.mem.put(Entry{
		Key:       key,
		Value:     val,
		Seq:       seq,
		Tombstone: op == 1,
	})
	if e.mem.approxMem >= e.opts.MemTableBytes {
		if err := e.flushMemTableLocked(); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) flushMemTableLocked() error {
	if e.mem.count == 0 {
		return nil
	}
	ents := e.mem.entries()
	tid := e.nextTableID
	e.nextTableID++
	tPath := filepath.Join(e.dir, formatTableName(tid))
	w, err := NewSSTableWriter(tPath, e.opts.BloomBitsPerKey)
	if err != nil {
		return err
	}
	for _, ent := range ents {
		if err := w.Add(ent); err != nil {
			_ = w.Abort()
			return err
		}
	}
	fsize, err := w.Finish()
	if err != nil {
		return err
	}
	meta := tableMeta{
		ID:       tid,
		Level:    0,
		FileSize: fsize,
		MinKey:   append([]byte(nil), w.minKey...),
		MaxKey:   append([]byte(nil), w.maxKey...),
	}
	reader, err := OpenSSTableReader(tPath, meta)
	if err != nil {
		return err
	}
	e.levels[0] = append(e.levels[0], reader)

	// Rotate WAL before committing MANIFEST, then delete old WAL after MANIFEST is committed.
	oldWalPath := filepath.Join(e.dir, formatWALName(e.walID))
	if e.walFile != nil {
		_ = e.walFile.Sync()
		_ = e.walFile.Close()
		e.walFile = nil
	}
	e.walID++
	newWalPath := filepath.Join(e.dir, formatWALName(e.walID))
	wf, err := os.OpenFile(newWalPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	e.walFile = wf
	e.mem = newMemTable()

	if err := e.commitManifest(); err != nil {
		return err
	}
	_ = os.Remove(oldWalPath)

	return e.maybeCompactLocked()
}

func (e *Engine) levelMaxBytes(level int) uint64 {
	base := uint64(e.opts.MemTableBytes) * 4
	if base < 128*1024 {
		base = 128 * 1024
	}
	sz := base
	for i := 1; i < level; i++ {
		sz *= 10
	}
	return sz
}

func (e *Engine) maybeCompactLocked() error {
	for len(e.levels[0]) >= e.opts.L0Trigger {
		if err := e.compactLevelLocked(0); err != nil {
			return err
		}
	}
	for lvl := 1; lvl < maxLevels-1; lvl++ {
		var total uint64
		for _, r := range e.levels[lvl] {
			total += r.meta.FileSize
		}
		if total > e.levelMaxBytes(lvl) {
			if err := e.compactLevelLocked(lvl); err != nil {
				return err
			}
		}
	}
	return nil
}

func rangesOverlap(minA, maxA, minB, maxB []byte) bool {
	if len(minA) == 0 || len(minB) == 0 {
		return true
	}
	if bytes.Compare(maxA, minB) < 0 || bytes.Compare(maxB, minA) < 0 {
		return false
	}
	return true
}

func (e *Engine) hasFilesAboveLocked(level int) bool {
	for l := level + 1; l < maxLevels; l++ {
		if len(e.levels[l]) > 0 {
			return true
		}
	}
	return false
}

// CompactLevel explicitly compacts level L into L+1 (useful for testing non-bottommost tombstone safety).
func (e *Engine) CompactLevel(level int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	if e.mem.count > 0 && level == 0 {
		if err := e.flushMemTableLocked(); err != nil {
			return err
		}
	}
	if level < 0 || level >= maxLevels-1 {
		return nil
	}
	if len(e.levels[level]) == 0 {
		return nil
	}
	return e.compactLevelLocked(level)
}

func (e *Engine) compactLevelLocked(level int) error {
	if level >= maxLevels-1 || len(e.levels[level]) == 0 {
		return nil
	}
	targetLevel := level + 1
	var inputs []*SSTableReader
	var remainL []*SSTableReader
	if level == 0 {
		inputs = append(inputs, e.levels[0]...)
	} else {
		// Pick oldest / first SSTable(s) from level until under budget
		inputs = append(inputs, e.levels[level][0])
		remainL = append(remainL, e.levels[level][1:]...)
	}

	var minAll, maxAll []byte
	for i, r := range inputs {
		if i == 0 || bytes.Compare(r.meta.MinKey, minAll) < 0 {
			minAll = r.meta.MinKey
		}
		if i == 0 || bytes.Compare(r.meta.MaxKey, maxAll) > 0 {
			maxAll = r.meta.MaxKey
		}
	}

	var overlapTarget []*SSTableReader
	var remainTarget []*SSTableReader
	for _, r := range e.levels[targetLevel] {
		if rangesOverlap(minAll, maxAll, r.meta.MinKey, r.meta.MaxKey) {
			overlapTarget = append(overlapTarget, r)
		} else {
			remainTarget = append(remainTarget, r)
		}
	}

	allInputs := make([]*SSTableReader, 0, len(inputs)+len(overlapTarget))
	allInputs = append(allInputs, inputs...)
	allInputs = append(allInputs, overlapTarget...)

	isBottommost := !e.hasFilesAboveLocked(targetLevel)

	type heapItem struct {
		entry Entry
		iter  *sstIterator
	}
	heap := bitpackx.NewMinHeap[heapItem](func(a, b heapItem) bool {
		return compareEntry(a.entry.Key, a.entry.Seq, b.entry.Key, b.entry.Seq) < 0
	})
	for _, r := range allInputs {
		it := newSSTIterator(r, nil)
		if it.err != nil {
			return it.err
		}
		if it.valid() {
			heap.Push(heapItem{entry: it.peek(), iter: it})
		}
	}

	var created []*SSTableReader
	var curWriter *SSTableWriter
	var curTID uint64
	var curWrittenApprox int

	openNextWriter := func() error {
		curTID = e.nextTableID
		e.nextTableID++
		tPath := filepath.Join(e.dir, formatTableName(curTID))
		w, err := NewSSTableWriter(tPath, e.opts.BloomBitsPerKey)
		if err != nil {
			return err
		}
		curWriter = w
		curWrittenApprox = 0
		return nil
	}

	finishCurWriter := func() error {
		if curWriter == nil {
			return nil
		}
		if curWriter.count == 0 {
			_ = curWriter.Abort()
			curWriter = nil
			return nil
		}
		sz, err := curWriter.Finish()
		if err != nil {
			return err
		}
		meta := tableMeta{
			ID:       curTID,
			Level:    targetLevel,
			FileSize: sz,
			MinKey:   append([]byte(nil), curWriter.minKey...),
			MaxKey:   append([]byte(nil), curWriter.maxKey...),
		}
		rd, err := OpenSSTableReader(filepath.Join(e.dir, formatTableName(curTID)), meta)
		if err != nil {
			return err
		}
		created = append(created, rd)
		curWriter = nil
		return nil
	}

	var lastKey []byte
	hasLastKey := false

	for heap.Len() > 0 {
		top := heap.Pop()
		top.iter.next()
		if top.iter.err != nil {
			if curWriter != nil {
				_ = curWriter.Abort()
			}
			for _, cr := range created {
				cr.close()
				_ = os.Remove(cr.path)
			}
			return top.iter.err
		}
		if top.iter.valid() {
			heap.Push(heapItem{entry: top.iter.peek(), iter: top.iter})
		}

		if hasLastKey && bytes.Equal(top.entry.Key, lastKey) {
			continue
		}
		lastKey = append(lastKey[:0], top.entry.Key...)
		hasLastKey = true

		if top.entry.Tombstone && isBottommost {
			continue
		}

		if curWriter == nil {
			if err := openNextWriter(); err != nil {
				return err
			}
		}
		if err := curWriter.Add(top.entry); err != nil {
			_ = curWriter.Abort()
			return err
		}
		curWrittenApprox += len(top.entry.Key) + len(top.entry.Value) + 16
		if curWrittenApprox >= sstMaxTableTarget {
			if err := finishCurWriter(); err != nil {
				return err
			}
		}
	}
	if err := finishCurWriter(); err != nil {
		return err
	}

	newTarget := make([]*SSTableReader, 0, len(remainTarget)+len(created))
	newTarget = append(newTarget, remainTarget...)
	newTarget = append(newTarget, created...)
	sortx.SortStable(newTarget, func(a, b *SSTableReader) int {
		return bytes.Compare(a.meta.MinKey, b.meta.MinKey)
	})

	e.levels[level] = remainL
	e.levels[targetLevel] = newTarget

	if err := e.commitManifest(); err != nil {
		return err
	}
	for _, oldR := range allInputs {
		p := oldR.path
		oldR.close()
		_ = os.Remove(p)
	}
	return nil
}

// Compact flushes MemTable and compacts all non-empty levels down into the deepest non-empty level.
func (e *Engine) Compact() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	if e.mem.count > 0 {
		if err := e.flushMemTableLocked(); err != nil {
			return err
		}
	}
	deepest := 1
	for lvl := maxLevels - 1; lvl >= 1; lvl-- {
		if len(e.levels[lvl]) > 0 {
			deepest = lvl
			break
		}
	}
	for lvl := 0; lvl < deepest; lvl++ {
		for len(e.levels[lvl]) > 0 {
			if err := e.compactLevelLocked(lvl); err != nil {
				return err
			}
		}
	}
	// If deepest still has > 1 overlapping or tombstone-containing tables, compact it once into deepest+1 if L==deepest?
	// Wait: if deepest has tombstones from earlier non-bottommost runs, compacting deepest -> deepest+1 drops them, OR merge deepest into a fresh clean run at deepest!
	// Even cleaner: merge deepest tables directly into deepest if deepest has tombstones or multiple tables:
	if len(e.levels[deepest]) > 0 {
		if err := e.compactSameBottomLevelLocked(deepest); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) compactSameBottomLevelLocked(level int) error {
	allInputs := append([]*SSTableReader(nil), e.levels[level]...)
	if len(allInputs) == 0 {
		return nil
	}
	type heapItem struct {
		entry Entry
		iter  *sstIterator
	}
	heap := bitpackx.NewMinHeap[heapItem](func(a, b heapItem) bool {
		return compareEntry(a.entry.Key, a.entry.Seq, b.entry.Key, b.entry.Seq) < 0
	})
	for _, r := range allInputs {
		it := newSSTIterator(r, nil)
		if it.err != nil {
			return it.err
		}
		if it.valid() {
			heap.Push(heapItem{entry: it.peek(), iter: it})
		}
	}

	var created []*SSTableReader
	var curWriter *SSTableWriter
	var curTID uint64
	var curWrittenApprox int
	var lastKey []byte
	hasLastKey := false

	openNextWriter := func() error {
		curTID = e.nextTableID
		e.nextTableID++
		w, err := NewSSTableWriter(filepath.Join(e.dir, formatTableName(curTID)), e.opts.BloomBitsPerKey)
		if err != nil {
			return err
		}
		curWriter = w
		curWrittenApprox = 0
		return nil
	}
	finishCurWriter := func() error {
		if curWriter == nil {
			return nil
		}
		if curWriter.count == 0 {
			_ = curWriter.Abort()
			curWriter = nil
			return nil
		}
		sz, err := curWriter.Finish()
		if err != nil {
			return err
		}
		meta := tableMeta{
			ID:       curTID,
			Level:    level,
			FileSize: sz,
			MinKey:   append([]byte(nil), curWriter.minKey...),
			MaxKey:   append([]byte(nil), curWriter.maxKey...),
		}
		rd, err := OpenSSTableReader(filepath.Join(e.dir, formatTableName(curTID)), meta)
		if err != nil {
			return err
		}
		created = append(created, rd)
		curWriter = nil
		return nil
	}

	for heap.Len() > 0 {
		top := heap.Pop()
		top.iter.next()
		if top.iter.err != nil {
			if curWriter != nil {
				_ = curWriter.Abort()
			}
			return top.iter.err
		}
		if top.iter.valid() {
			heap.Push(heapItem{entry: top.iter.peek(), iter: top.iter})
		}
		if hasLastKey && bytes.Equal(top.entry.Key, lastKey) {
			continue
		}
		lastKey = append(lastKey[:0], top.entry.Key...)
		hasLastKey = true
		if top.entry.Tombstone {
			continue
		}
		if curWriter == nil {
			if err := openNextWriter(); err != nil {
				return err
			}
		}
		if err := curWriter.Add(top.entry); err != nil {
			_ = curWriter.Abort()
			return err
		}
		curWrittenApprox += len(top.entry.Key) + len(top.entry.Value) + 16
		if curWrittenApprox >= sstMaxTableTarget {
			if err := finishCurWriter(); err != nil {
				return err
			}
		}
	}
	if err := finishCurWriter(); err != nil {
		return err
	}
	e.levels[level] = created
	if err := e.commitManifest(); err != nil {
		return err
	}
	for _, oldR := range allInputs {
		p := oldR.path
		oldR.close()
		_ = os.Remove(p)
	}
	return nil
}

// Get searches MemTable -> L0 newest-to-oldest -> L1..Lk (via Bloom Filter).
func (e *Engine) Get(key []byte) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if ent, ok := e.mem.get(key); ok {
		if ent.Tombstone {
			return nil, ErrNotFound
		}
		return append([]byte(nil), ent.Value...), nil
	}
	// L0 newest-to-oldest
	for i := len(e.levels[0]) - 1; i >= 0; i-- {
		ent, found, err := e.levels[0][i].get(key, &e.stats)
		if err != nil {
			return nil, err
		}
		if found {
			if ent.Tombstone {
				return nil, ErrNotFound
			}
			return append([]byte(nil), ent.Value...), nil
		}
	}
	// L1..Lk non-overlapping binary search
	for lvl := 1; lvl < maxLevels; lvl++ {
		tbls := e.levels[lvl]
		if len(tbls) == 0 {
			continue
		}
		lo, hi := 0, len(tbls)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if bytes.Compare(tbls[mid].meta.MaxKey, key) < 0 {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo < len(tbls) && bytes.Compare(tbls[lo].meta.MinKey, key) <= 0 {
			ent, found, err := tbls[lo].get(key, &e.stats)
			if err != nil {
				return nil, err
			}
			if found {
				if ent.Tombstone {
					return nil, ErrNotFound
				}
				return append([]byte(nil), ent.Value...), nil
			}
		}
	}
	return nil, ErrNotFound
}

// Scan executes a k-way merge iterator across MemTable + all levels for [start, end].
func (e *Engine) Scan(start, end []byte) ([]KVEntry, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if len(end) > 0 && bytes.Compare(start, end) > 0 {
		return nil, nil
	}

	type memCursor struct {
		ents []Entry
		pos  int
	}
	memEnts := e.mem.entries()
	mc := &memCursor{ents: memEnts}
	for mc.pos < len(mc.ents) && len(start) > 0 && bytes.Compare(mc.ents[mc.pos].Key, start) < 0 {
		mc.pos++
	}

	type scanSrc struct {
		entry Entry
		mc    *memCursor
		it    *sstIterator
	}
	heap := bitpackx.NewMinHeap[scanSrc](func(a, b scanSrc) bool {
		return compareEntry(a.entry.Key, a.entry.Seq, b.entry.Key, b.entry.Seq) < 0
	})
	if mc.pos < len(mc.ents) {
		heap.Push(scanSrc{entry: mc.ents[mc.pos], mc: mc})
	}
	for lvl := 0; lvl < maxLevels; lvl++ {
		for _, r := range e.levels[lvl] {
			if len(end) > 0 && len(r.meta.MinKey) > 0 && bytes.Compare(r.meta.MinKey, end) > 0 {
				continue
			}
			if len(start) > 0 && len(r.meta.MaxKey) > 0 && bytes.Compare(r.meta.MaxKey, start) < 0 {
				continue
			}
			it := newSSTIterator(r, start)
			if it.err != nil {
				return nil, it.err
			}
			if it.valid() {
				heap.Push(scanSrc{entry: it.peek(), it: it})
			}
		}
	}

	var out []KVEntry
	var lastKey []byte
	hasLastKey := false

	for heap.Len() > 0 {
		top := heap.Pop()
		if top.mc != nil {
			top.mc.pos++
			if top.mc.pos < len(top.mc.ents) {
				heap.Push(scanSrc{entry: top.mc.ents[top.mc.pos], mc: top.mc})
			}
		} else {
			top.it.next()
			if top.it.err != nil {
				return nil, top.it.err
			}
			if top.it.valid() {
				heap.Push(scanSrc{entry: top.it.peek(), it: top.it})
			}
		}

		if len(end) > 0 && bytes.Compare(top.entry.Key, end) > 0 {
			break
		}
		if hasLastKey && bytes.Equal(top.entry.Key, lastKey) {
			continue
		}
		lastKey = append(lastKey[:0], top.entry.Key...)
		hasLastKey = true
		if !top.entry.Tombstone {
			out = append(out, KVEntry{
				Key:   append([]byte(nil), top.entry.Key...),
				Value: append([]byte(nil), top.entry.Value...),
			})
		}
	}
	return out, nil
}

// Stats computes current level counts, total directory disk usage, and Bloom metrics.
func (e *Engine) Stats() (Stats, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return Stats{}, ErrClosed
	}
	st := e.stats
	for lvl := 0; lvl < maxLevels; lvl++ {
		st.Levels[lvl] = len(e.levels[lvl])
	}
	res, err := walkx.Walk(e.dir, walkx.WalkOptions{NoIgnore: true, MaxDepth: 1})
	if err == nil {
		var total int64
		for _, ent := range res.Entries {
			if ent.Kind == walkx.KindFile && ent.RelPath != "STATS.json" {
				total += ent.Size
			}
		}
		st.TotalDiskBytes = total
	}
	return st, nil
}

// Close flushes WAL & stats and closes all open file handles.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.saveStats()
	var err error
	if e.walFile != nil {
		_ = e.walFile.Sync()
		if cerr := e.walFile.Close(); cerr != nil {
			err = cerr
		}
		e.walFile = nil
	}
	e.closeAllReaders()
	e.closed = true
	return err
}
