package bptreex

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = clispec.FlagSpec{}
	_ = walx.DefaultMaxSegBytes
	_ = jsonx.Null()
}

const (
	PageSize       = 4096
	SuperMagic     = "WYPNBPT1"
	SuperVersion   = uint32(1)
	NodeHeaderSize = 32
	SlotSize       = 4
	MaxPayloadArea = PageSize - NodeHeaderSize // 4064
	HalfFillBytes  = MaxPayloadArea / 2        // 2032

	PageTypeInternal uint8 = 1
	PageTypeLeaf     uint8 = 2
	PageTypeFree     uint8 = 3

	MaxKeyLen = 512
	MaxValLen = 1900
)

var (
	ErrLocked          = errors.New("bptreex: database locked")
	ErrNotFound        = errors.New("bptreex: key not found")
	ErrClosed          = errors.New("bptreex: database closed")
	ErrCorrupt         = errors.New("bptreex: corrupt page or checksum mismatch")
	ErrPoolExhausted   = errors.New("bptreex: BUFFER_POOL_EXHAUSTED: all frames pinned")
	ErrKeyTooLarge     = errors.New("bptreex: key exceeds maximum length")
	ErrValueTooLarge   = errors.New("bptreex: value exceeds maximum inline length")
	ErrInvalidPoolSize = errors.New("bptreex: pool-pages must be >= 4")
)

// Options configures the B+Tree storage engine and LRU-K buffer pool.
type Options struct {
	PoolPages int
	ReadOnly  bool
}

// KVEntry represents a key-value pair returned by Scan.
type KVEntry struct {
	Key   []byte
	Value []byte
}

// Stats reports database geometry and size metrics.
type Stats struct {
	PageCount int    `json:"page_count"`
	FreePages int    `json:"free_pages"`
	Height    int    `json:"height"`
	KeyCount  uint64 `json:"key_count"`
	FileBytes int64  `json:"file_bytes"`
}

// VerifyReport holds structural audit results from DB.Verify().
type VerifyReport struct {
	OK        bool `json:"ok"`
	Height    int  `json:"height"`
	Pages     int  `json:"pages"`
	FreePages int  `json:"free_pages"`
	Keys      int  `json:"keys"`
}

// Frame is a single 4 KiB page slot in the LRU-K (K=2) BufferPool.
type Frame struct {
	idx      int
	pageID   uint32
	data     [PageSize]byte
	pinCount int
	dirty    bool
	hist     [2]uint64
	histLen  uint8
	valid    bool
}

// BufferPool implements a fixed-capacity LRU-K (K=2) page cache with strict pin/unpin tracking.
type BufferPool struct {
	file        *os.File
	capacity    int
	frames      []Frame
	pageToFrame *mapx.Map[uint32, int]
	tick        uint64
	readOnly    bool
}

func u32Hash(k uint32) uint64 {
	x := uint64(k) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func u32Eq(a, b uint32) bool { return a == b }

// NewBufferPool allocates a BufferPool with capacity >= 4 frames.
func NewBufferPool(file *os.File, capacity int, readOnly bool) (*BufferPool, error) {
	if capacity < 4 {
		return nil, ErrInvalidPoolSize
	}
	frames := make([]Frame, capacity)
	for i := range frames {
		frames[i].idx = i
	}
	return &BufferPool{
		file:        file,
		capacity:    capacity,
		frames:      frames,
		pageToFrame: mapx.New[uint32, int](u32Hash, u32Eq),
		readOnly:    readOnly,
	}, nil
}

// ActivePins returns the sum of pin counts across all frames (must be 0 when idle).
func (bp *BufferPool) ActivePins() int {
	total := 0
	for i := range bp.frames {
		total += bp.frames[i].pinCount
	}
	return total
}

func (f *Frame) recordAccess(tick uint64) {
	if f.histLen == 0 {
		f.hist[0] = tick
		f.histLen = 1
	} else if f.histLen == 1 {
		f.hist[1] = tick
		f.histLen = 2
	} else {
		f.hist[0] = f.hist[1]
		f.hist[1] = tick
	}
}

func (bp *BufferPool) findVictim() (*Frame, error) {
	// First check for any unused frame slot.
	for i := range bp.frames {
		if !bp.frames[i].valid && bp.frames[i].pinCount == 0 {
			return &bp.frames[i], nil
		}
	}
	// LRU-K (K=2): prioritize unpinned frames with histLen < 2 (smallest hist[0]),
	// otherwise unpinned frame with smallest hist[0] (oldest K-th access).
	var bestLessK *Frame
	var bestFull *Frame
	for i := range bp.frames {
		f := &bp.frames[i]
		if f.pinCount > 0 {
			continue
		}
		if f.histLen < 2 {
			if bestLessK == nil || f.hist[0] < bestLessK.hist[0] {
				bestLessK = f
			}
		} else {
			if bestFull == nil || f.hist[0] < bestFull.hist[0] {
				bestFull = f
			}
		}
	}
	if bestLessK != nil {
		return bestLessK, nil
	}
	if bestFull != nil {
		return bestFull, nil
	}
	return nil, ErrPoolExhausted
}

func computePageCRC(page []byte) uint32 {
	h := crcx.NewCRC32()
	h.Update(page[0:28])
	h.Update(page[32:PageSize])
	return h.Final()
}

func readLE16(b []byte) uint16 {
	return uint16(b[0]) | (uint16(b[1]) << 8)
}

func writeLE16(b []byte, v uint16) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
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

func writeFullAt(f *os.File, data []byte, off int64) error {
	written := 0
	for written < len(data) {
		n, err := f.WriteAt(data[written:], off+int64(written))
		if n > 0 {
			written += n
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("bptreex: short WriteAt")
		}
	}
	return nil
}

func readFullAt(f *os.File, data []byte, off int64) error {
	read := 0
	for read < len(data) {
		n, err := f.ReadAt(data[read:], off+int64(read))
		if n > 0 {
			read += n
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("bptreex: short ReadAt")
		}
	}
	return nil
}

func (bp *BufferPool) flushFrame(f *Frame) error {
	if !f.valid || !f.dirty {
		return nil
	}
	if bp.readOnly {
		return errors.New("bptreex: cannot flush dirty frame in read-only mode")
	}
	crc := computePageCRC(f.data[:])
	writeLE32(f.data[28:32], crc)
	if err := writeFullAt(bp.file, f.data[:], int64(f.pageID)*PageSize); err != nil {
		return err
	}
	f.dirty = false
	return nil
}

// FetchPage pins pageID in the buffer pool, reading and verifying its CRC-32 from disk if absent.
func (bp *BufferPool) FetchPage(pageID uint32) (*Frame, error) {
	if pageID == 0 {
		return nil, errors.New("bptreex: cannot fetch page 0 as node")
	}
	bp.tick++
	if idx, ok := bp.pageToFrame.Get(pageID); ok {
		f := &bp.frames[idx]
		f.pinCount++
		f.recordAccess(bp.tick)
		return f, nil
	}
	victim, err := bp.findVictim()
	if err != nil {
		return nil, err
	}
	if victim.valid {
		if err := bp.flushFrame(victim); err != nil {
			return nil, err
		}
		bp.pageToFrame.Delete(victim.pageID)
		victim.valid = false
	}
	var buf [PageSize]byte
	if err := readFullAt(bp.file, buf[:], int64(pageID)*PageSize); err != nil {
		return nil, ErrCorrupt
	}
	wantCRC := readLE32(buf[28:32])
	if computePageCRC(buf[:]) != wantCRC {
		return nil, ErrCorrupt
	}
	victim.data = buf
	victim.pageID = pageID
	victim.dirty = false
	victim.pinCount = 1
	victim.histLen = 0
	victim.recordAccess(bp.tick)
	victim.valid = true
	bp.pageToFrame.Put(pageID, victim.idx)
	return victim, nil
}

// AllocFrame binds a freshly initialized pageID into the buffer pool and pins it.
func (bp *BufferPool) AllocFrame(pageID uint32, pageType uint8) (*Frame, error) {
	bp.tick++
	if idx, ok := bp.pageToFrame.Get(pageID); ok {
		f := &bp.frames[idx]
		f.pinCount++
		f.recordAccess(bp.tick)
		initEmptyPage(f.data[:], pageType)
		f.dirty = true
		return f, nil
	}
	victim, err := bp.findVictim()
	if err != nil {
		return nil, err
	}
	if victim.valid {
		if err := bp.flushFrame(victim); err != nil {
			return nil, err
		}
		bp.pageToFrame.Delete(victim.pageID)
		victim.valid = false
	}
	initEmptyPage(victim.data[:], pageType)
	victim.pageID = pageID
	victim.dirty = true
	victim.pinCount = 1
	victim.histLen = 0
	victim.recordAccess(bp.tick)
	victim.valid = true
	bp.pageToFrame.Put(pageID, victim.idx)
	return victim, nil
}

// Unpin decrements the pin count on f and marks it dirty if modified.
func (bp *BufferPool) Unpin(f *Frame, dirty bool) {
	if f == nil {
		return
	}
	if dirty {
		f.dirty = true
	}
	if f.pinCount > 0 {
		f.pinCount--
	}
}

// FlushAll writes all dirty frames to disk (without clearing cache).
func (bp *BufferPool) FlushAll() error {
	for i := range bp.frames {
		if bp.frames[i].valid && bp.frames[i].dirty {
			if err := bp.flushFrame(&bp.frames[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------- SlottedPage Layout Helpers ----------

// SlottedPage provides structured access to a 4 KiB node page buffer.
type SlottedPage []byte

func initEmptyPage(p []byte, pageType uint8) {
	clear(p)
	p[0] = pageType
	p[1] = 0
	writeLE16(p[2:4], 0)
	writeLE16(p[4:6], NodeHeaderSize)
	writeLE16(p[6:8], PageSize)
	writeLE32(p[8:12], 0)
	writeLE32(p[12:16], 0)
	writeLE32(p[16:20], 0)
}

func (p SlottedPage) pageType() uint8     { return p[0] }
func (p SlottedPage) setPageType(t uint8) { p[0] = t }
func (p SlottedPage) numSlots() int       { return int(readLE16(p[2:4])) }
func (p SlottedPage) setNumSlots(n int)   { writeLE16(p[2:4], uint16(n)) }
func (p SlottedPage) freeStart() int      { return int(readLE16(p[4:6])) }
func (p SlottedPage) setFreeStart(v int)  { writeLE16(p[4:6], uint16(v)) }
func (p SlottedPage) freeEnd() int        { return int(readLE16(p[6:8])) }
func (p SlottedPage) setFreeEnd(v int)    { writeLE16(p[6:8], uint16(v)) }
func (p SlottedPage) rightChild() uint32  { return readLE32(p[8:12]) }
func (p SlottedPage) setRightChild(v uint32) {
	writeLE32(p[8:12], v)
}
func (p SlottedPage) nextLeaf() uint32     { return readLE32(p[12:16]) }
func (p SlottedPage) setNextLeaf(v uint32) { writeLE32(p[12:16], v) }
func (p SlottedPage) prevLeaf() uint32     { return readLE32(p[16:20]) }
func (p SlottedPage) setPrevLeaf(v uint32) { writeLE32(p[16:20], v) }

func (p SlottedPage) slotOff(i int) int {
	base := NodeHeaderSize + i*SlotSize
	return int(readLE16(p[base : base+2]))
}

func (p SlottedPage) slotLen(i int) int {
	base := NodeHeaderSize + i*SlotSize
	return int(readLE16(p[base+2 : base+4]))
}

func (p SlottedPage) setSlot(i, off, length int) {
	base := NodeHeaderSize + i*SlotSize
	writeLE16(p[base:base+2], uint16(off))
	writeLE16(p[base+2:base+4], uint16(length))
}

func (p SlottedPage) contiguousFree() int {
	return p.freeEnd() - p.freeStart()
}

func (p SlottedPage) usedBytes() int {
	n := p.numSlots()
	used := n * SlotSize
	for i := 0; i < n; i++ {
		used += p.slotLen(i)
	}
	return used
}

func (p SlottedPage) totalFreeBytes() int {
	return MaxPayloadArea - p.usedBytes()
}

// compact repacks all active slot payloads tightly toward PageSize.
func (p SlottedPage) compact() {
	n := p.numSlots()
	var scratch [PageSize]byte
	end := PageSize
	for i := 0; i < n; i++ {
		off := p.slotOff(i)
		l := p.slotLen(i)
		end -= l
		copy(scratch[end:end+l], p[off:off+l])
		p.setSlot(i, end, l)
	}
	copy(p[end:PageSize], scratch[end:PageSize])
	p.setFreeStart(NodeHeaderSize + n*SlotSize)
	p.setFreeEnd(end)
}

func (p SlottedPage) leafKeyAt(i int) []byte {
	off := p.slotOff(i)
	klen := int(readLE16(p[off : off+2]))
	return p[off+6 : off+6+klen]
}

func (p SlottedPage) leafValAt(i int) []byte {
	off := p.slotOff(i)
	klen := int(readLE16(p[off : off+2]))
	vlen := int(readLE32(p[off+2 : off+6]))
	return p[off+6+klen : off+6+klen+vlen]
}

func (p SlottedPage) leafEntryBytes(i int) int {
	return SlotSize + p.slotLen(i)
}

func encodeLeafCell(key, val []byte) []byte {
	cell := make([]byte, 6+len(key)+len(val))
	writeLE16(cell[0:2], uint16(len(key)))
	writeLE32(cell[2:6], uint32(len(val)))
	copy(cell[6:], key)
	copy(cell[6+len(key):], val)
	return cell
}

func (p SlottedPage) internalLeftChildAt(i int) uint32 {
	off := p.slotOff(i)
	return readLE32(p[off : off+4])
}

func (p SlottedPage) setInternalLeftChildAt(i int, child uint32) {
	off := p.slotOff(i)
	writeLE32(p[off:off+4], child)
}

func (p SlottedPage) internalKeyAt(i int) []byte {
	off := p.slotOff(i)
	klen := int(readLE16(p[off+4 : off+6]))
	return p[off+6 : off+6+klen]
}

func (p SlottedPage) internalEntryBytes(i int) int {
	return SlotSize + p.slotLen(i)
}

func encodeInternalCell(leftChild uint32, sepKey []byte) []byte {
	cell := make([]byte, 6+len(sepKey))
	writeLE32(cell[0:4], leftChild)
	writeLE16(cell[4:6], uint16(len(sepKey)))
	copy(cell[6:], sepKey)
	return cell
}

func (p SlottedPage) keyAt(i int) []byte {
	if p.pageType() == PageTypeLeaf {
		return p.leafKeyAt(i)
	}
	return p.internalKeyAt(i)
}

func (p SlottedPage) searchLeaf(key []byte) (idx int, found bool) {
	lo, hi := 0, p.numSlots()
	for lo < hi {
		mid := lo + (hi-lo)/2
		c := bytes.Compare(p.leafKeyAt(mid), key)
		if c == 0 {
			return mid, true
		}
		if c < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo, false
}

// searchInternal returns the child slot index:
// if 0 <= idx < numSlots, child is internalLeftChildAt(idx);
// if idx == numSlots, child is rightChild().
func (p SlottedPage) searchInternal(key []byte) int {
	n := p.numSlots()
	lo, hi := 0, n
	for lo < hi {
		mid := lo + (hi-lo)/2
		c := bytes.Compare(key, p.internalKeyAt(mid))
		if c < 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

func (p SlottedPage) insertSlotRaw(idx int, cell []byte) bool {
	need := SlotSize + len(cell)
	if p.totalFreeBytes() < need {
		return false
	}
	if p.contiguousFree() < need {
		p.compact()
	}
	n := p.numSlots()
	newEnd := p.freeEnd() - len(cell)
	copy(p[newEnd:newEnd+len(cell)], cell)
	p.setFreeEnd(newEnd)

	// Shift slots [idx..n) right by 1
	for i := n; i > idx; i-- {
		p.setSlot(i, p.slotOff(i-1), p.slotLen(i-1))
	}
	p.setSlot(idx, newEnd, len(cell))
	p.setNumSlots(n + 1)
	p.setFreeStart(NodeHeaderSize + (n+1)*SlotSize)
	return true
}

func (p SlottedPage) deleteSlot(idx int) {
	n := p.numSlots()
	for i := idx; i < n-1; i++ {
		p.setSlot(i, p.slotOff(i+1), p.slotLen(i+1))
	}
	p.setNumSlots(n - 1)
	p.setFreeStart(NodeHeaderSize + (n-1)*SlotSize)
	if n-1 == 0 {
		p.setFreeEnd(PageSize)
	}
}

func (p SlottedPage) replaceSlotRaw(idx int, cell []byte) bool {
	oldLen := p.slotLen(idx)
	delta := len(cell) - oldLen
	if delta > p.totalFreeBytes() {
		return false
	}
	if len(cell) <= oldLen {
		off := p.slotOff(idx)
		copy(p[off:off+len(cell)], cell)
		p.setSlot(idx, off, len(cell))
		return true
	}
	if p.contiguousFree() < len(cell) {
		// Temporarily zero length of slot idx so compact reclaims its old space!
		p.setSlot(idx, p.slotOff(idx), 0)
		p.compact()
	}
	newEnd := p.freeEnd() - len(cell)
	copy(p[newEnd:newEnd+len(cell)], cell)
	p.setFreeEnd(newEnd)
	p.setSlot(idx, newEnd, len(cell))
	return true
}

// DB is a paged on-disk B+Tree database with LRU-K buffer pool and freelist page recycling.
type DB struct {
	mu           sync.Mutex
	path         string
	file         *os.File
	lock         *fileLock
	pool         *BufferPool
	readOnly     bool
	closed       bool
	rootPage     uint32
	freelistHead uint32
	pageCount    uint32
	freePages    uint32
	keyCount     uint64
}

// Open opens or initializes a B+Tree database file at dbPath.
func Open(dbPath string, opts Options) (*DB, error) {
	if dbPath == "" {
		return nil, errors.New("bptreex: empty db path")
	}
	poolPages := opts.PoolPages
	if poolPages == 0 {
		poolPages = 64
	}
	if poolPages < 4 {
		return nil, ErrInvalidPoolSize
	}

	parentDir := filepath.Dir(dbPath)
	if parentDir != "" && parentDir != "." {
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return nil, err
		}
	}

	var lock *fileLock
	var f *os.File
	var err error
	if opts.ReadOnly {
		f, err = os.Open(dbPath)
		if err != nil {
			return nil, err
		}
	} else {
		lock, err = acquireLock(dbPath + ".lock")
		if err != nil {
			return nil, err
		}
		f, err = os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			_ = lock.release()
			return nil, err
		}
	}

	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, err
	}

	bp, err := NewBufferPool(f, poolPages, opts.ReadOnly)
	if err != nil {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, err
	}

	db := &DB{
		path:     dbPath,
		file:     f,
		lock:     lock,
		pool:     bp,
		readOnly: opts.ReadOnly,
	}

	if st.Size() == 0 {
		if opts.ReadOnly {
			_ = f.Close()
			return nil, ErrCorrupt
		}
		db.rootPage = 1
		db.freelistHead = 0
		db.pageCount = 2
		db.freePages = 0
		db.keyCount = 0

		rf, err := bp.AllocFrame(1, PageTypeLeaf)
		if err != nil {
			_ = f.Close()
			_ = lock.release()
			return nil, err
		}
		bp.Unpin(rf, true)
		if err := db.Sync(); err != nil {
			_ = f.Close()
			_ = lock.release()
			return nil, err
		}
		return db, nil
	}

	if st.Size() < PageSize || st.Size()%PageSize != 0 {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	var sb [PageSize]byte
	if err := readFullAt(f, sb[:], 0); err != nil {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	if string(sb[0:8]) != SuperMagic {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	if readLE32(sb[8:12]) != SuperVersion || readLE32(sb[12:16]) != PageSize {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	wantCRC := readLE32(sb[4092:4096])
	if crcx.SumCRC32(sb[0:4092]) != wantCRC {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	db.rootPage = readLE32(sb[16:20])
	db.freelistHead = readLE32(sb[20:24])
	db.pageCount = readLE32(sb[24:28])
	db.keyCount = readLE64(sb[28:36])
	db.freePages = readLE32(sb[36:40])
	if uint64(db.pageCount)*PageSize != uint64(st.Size()) || db.rootPage == 0 || db.rootPage >= db.pageCount {
		_ = f.Close()
		if lock != nil {
			_ = lock.release()
		}
		return nil, ErrCorrupt
	}
	return db, nil
}

func (db *DB) writeSuperblock() error {
	var sb [PageSize]byte
	copy(sb[0:8], SuperMagic)
	writeLE32(sb[8:12], SuperVersion)
	writeLE32(sb[12:16], PageSize)
	writeLE32(sb[16:20], db.rootPage)
	writeLE32(sb[20:24], db.freelistHead)
	writeLE32(sb[24:28], db.pageCount)
	writeLE64(sb[28:36], db.keyCount)
	writeLE32(sb[36:40], db.freePages)
	crc := crcx.SumCRC32(sb[0:4092])
	writeLE32(sb[4092:4096], crc)
	return writeFullAt(db.file, sb[:], 0)
}

// Sync flushes all dirty buffer-pool pages, writes the superblock with CRC-32, and fsyncs.
func (db *DB) Sync() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return nil
	}
	if err := db.pool.FlushAll(); err != nil {
		return err
	}
	if err := db.writeSuperblock(); err != nil {
		return err
	}
	return db.file.Sync()
}

// Close flushes pending writes, syncs, and closes the database and lock file.
func (db *DB) Close() error {
	db.mu.Lock()
	if db.closed {
		db.mu.Unlock()
		return nil
	}
	var err error
	if !db.readOnly {
		if ferr := db.pool.FlushAll(); ferr != nil && err == nil {
			err = ferr
		}
		if serr := db.writeSuperblock(); serr != nil && err == nil {
			err = serr
		}
		if syerr := db.file.Sync(); syerr != nil && err == nil {
			err = syerr
		}
	}
	if cerr := db.file.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if db.lock != nil {
		if lerr := db.lock.release(); lerr != nil && err == nil {
			err = lerr
		}
	}
	db.closed = true
	db.mu.Unlock()
	return err
}

// ActivePins returns current pinned frame count (diagnostic for leak detection).
func (db *DB) ActivePins() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.pool == nil {
		return 0
	}
	return db.pool.ActivePins()
}

func (db *DB) allocPage(pageType uint8) (*Frame, error) {
	if db.freelistHead != 0 {
		pid := db.freelistHead
		f, err := db.pool.FetchPage(pid)
		if err != nil {
			return nil, err
		}
		p := SlottedPage(f.data[:])
		if p.pageType() != PageTypeFree {
			db.pool.Unpin(f, false)
			return nil, ErrCorrupt
		}
		db.freelistHead = p.rightChild()
		if db.freePages > 0 {
			db.freePages--
		}
		initEmptyPage(f.data[:], pageType)
		f.dirty = true
		return f, nil
	}
	pid := db.pageCount
	db.pageCount++
	return db.pool.AllocFrame(pid, pageType)
}

func (db *DB) freePage(f *Frame) {
	p := SlottedPage(f.data[:])
	initEmptyPage(p, PageTypeFree)
	p.setRightChild(db.freelistHead)
	db.freelistHead = f.pageID
	db.freePages++
	db.pool.Unpin(f, true)
}

// findLeafPath walks from root to the leaf responsible for key, returning the leaf pageID
// and the ancestor internal pageIDs (root at index 0). Never keeps more than 1 page pinned!
func (db *DB) findLeafPath(key []byte) (leafID uint32, ancestors []uint32, err error) {
	curID := db.rootPage
	for {
		f, ferr := db.pool.FetchPage(curID)
		if ferr != nil {
			return 0, nil, ferr
		}
		p := SlottedPage(f.data[:])
		pt := p.pageType()
		if pt == PageTypeLeaf {
			db.pool.Unpin(f, false)
			return curID, ancestors, nil
		}
		if pt != PageTypeInternal {
			db.pool.Unpin(f, false)
			return 0, nil, ErrCorrupt
		}
		childIdx := p.searchInternal(key)
		var nextID uint32
		if childIdx < p.numSlots() {
			nextID = p.internalLeftChildAt(childIdx)
		} else {
			nextID = p.rightChild()
		}
		db.pool.Unpin(f, false)
		ancestors = append(ancestors, curID)
		curID = nextID
	}
}

// Get returns a copy of the value stored for key, or ErrNotFound.
func (db *DB) Get(key []byte) ([]byte, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, ErrClosed
	}
	leafID, _, err := db.findLeafPath(key)
	if err != nil {
		return nil, err
	}
	f, err := db.pool.FetchPage(leafID)
	if err != nil {
		return nil, err
	}
	defer db.pool.Unpin(f, false)
	p := SlottedPage(f.data[:])
	idx, found := p.searchLeaf(key)
	if !found {
		return nil, ErrNotFound
	}
	v := p.leafValAt(idx)
	out := make([]byte, len(v))
	copy(out, v)
	return out, nil
}

// Scan returns all entries with start <= key <= end in ascending lexicographical order.
// If end is nil, scans to the end of the tree.
func (db *DB) Scan(start, end []byte) ([]KVEntry, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, ErrClosed
	}
	if end != nil && bytes.Compare(start, end) > 0 {
		return nil, nil
	}
	leafID, _, err := db.findLeafPath(start)
	if err != nil {
		return nil, err
	}
	var out []KVEntry
	curID := leafID
	for curID != 0 {
		f, err := db.pool.FetchPage(curID)
		if err != nil {
			return nil, err
		}
		p := SlottedPage(f.data[:])
		if p.pageType() != PageTypeLeaf {
			db.pool.Unpin(f, false)
			return nil, ErrCorrupt
		}
		n := p.numSlots()
		startIdx := 0
		if curID == leafID && len(start) > 0 {
			startIdx, _ = p.searchLeaf(start)
		}
		done := false
		for i := startIdx; i < n; i++ {
			k := p.leafKeyAt(i)
			if end != nil && bytes.Compare(k, end) > 0 {
				done = true
				break
			}
			v := p.leafValAt(i)
			kc := make([]byte, len(k))
			copy(kc, k)
			vc := make([]byte, len(v))
			copy(vc, v)
			out = append(out, KVEntry{Key: kc, Value: vc})
		}
		nextID := p.nextLeaf()
		db.pool.Unpin(f, false)
		if done {
			break
		}
		curID = nextID
	}
	return out, nil
}

// Put inserts or updates key -> val.
func (db *DB) Put(key, val []byte) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return errors.New("bptreex: read-only database")
	}
	if len(key) > MaxKeyLen {
		return ErrKeyTooLarge
	}
	if len(val) > MaxValLen {
		return ErrValueTooLarge
	}

	leafID, ancestors, err := db.findLeafPath(key)
	if err != nil {
		return err
	}
	lf, err := db.pool.FetchPage(leafID)
	if err != nil {
		return err
	}
	lp := SlottedPage(lf.data[:])
	idx, found := lp.searchLeaf(key)
	cell := encodeLeafCell(key, val)
	if found {
		if lp.replaceSlotRaw(idx, cell) {
			db.pool.Unpin(lf, true)
			return nil
		}
		// Replacing with a larger value didn't fit in the current leaf: delete then insert+split.
		lp.deleteSlot(idx)
		db.keyCount--
	}

	if lp.insertSlotRaw(idx, cell) {
		db.keyCount++
		db.pool.Unpin(lf, true)
		return nil
	}

	// Leaf split needed: collect all entries + new entry in sorted order.
	n := lp.numSlots()
	cells := make([][]byte, 0, n+1)
	keys := make([][]byte, 0, n+1)
	for i := 0; i < idx; i++ {
		off, l := lp.slotOff(i), lp.slotLen(i)
		c := make([]byte, l)
		copy(c, lp[off:off+l])
		cells = append(cells, c)
		k := lp.leafKeyAt(i)
		kc := make([]byte, len(k))
		copy(kc, k)
		keys = append(keys, kc)
	}
	cells = append(cells, cell)
	kcNew := make([]byte, len(key))
	copy(kcNew, key)
	keys = append(keys, kcNew)
	for i := idx; i < n; i++ {
		off, l := lp.slotOff(i), lp.slotLen(i)
		c := make([]byte, l)
		copy(c, lp[off:off+l])
		cells = append(cells, c)
		k := lp.leafKeyAt(i)
		kc := make([]byte, len(k))
		copy(kc, k)
		keys = append(keys, kc)
	}

	// Find byte-balanced split point so both halves >= 1 entry and near 50/50.
	totalBytes := 0
	for _, c := range cells {
		totalBytes += SlotSize + len(c)
	}
	leftBytes := 0
	splitIdx := 1
	for i := 0; i < len(cells)-1; i++ {
		cLen := SlotSize + len(cells[i])
		if leftBytes >= HalfFillBytes && totalBytes-(leftBytes+cLen) < HalfFillBytes {
			splitIdx = i
			break
		}
		leftBytes += cLen
		if leftBytes >= totalBytes/2 && i+1 >= 1 {
			splitIdx = i + 1
			break
		}
	}
	if splitIdx >= len(cells) {
		splitIdx = len(cells) - 1
	}

	rf, err := db.allocPage(PageTypeLeaf)
	if err != nil {
		db.pool.Unpin(lf, false)
		return err
	}
	rp := SlottedPage(rf.data[:])
	oldNext := lp.nextLeaf()
	oldPrev := lp.prevLeaf()

	initEmptyPage(lp, PageTypeLeaf)
	lp.setPrevLeaf(oldPrev)
	lp.setNextLeaf(rf.pageID)
	rp.setPrevLeaf(lf.pageID)
	rp.setNextLeaf(oldNext)

	for i := 0; i < splitIdx; i++ {
		lp.insertSlotRaw(i, cells[i])
	}
	for i := splitIdx; i < len(cells); i++ {
		rp.insertSlotRaw(i-splitIdx, cells[i])
	}

	sepKey := keys[splitIdx]
	leftID := lf.pageID
	rightID := rf.pageID
	db.keyCount++
	db.pool.Unpin(lf, true)
	db.pool.Unpin(rf, true)

	if oldNext != 0 {
		nf, nerr := db.pool.FetchPage(oldNext)
		if nerr != nil {
			return nerr
		}
		SlottedPage(nf.data[:]).setPrevLeaf(rightID)
		db.pool.Unpin(nf, true)
	}

	return db.insertIntoAncestors(ancestors, leftID, rightID, sepKey)
}

func (db *DB) insertIntoAncestors(ancestors []uint32, leftID, rightID uint32, sepKey []byte) error {
	for len(ancestors) > 0 {
		parentID := ancestors[len(ancestors)-1]
		ancestors = ancestors[:len(ancestors)-1]

		pf, err := db.pool.FetchPage(parentID)
		if err != nil {
			return err
		}
		pp := SlottedPage(pf.data[:])
		// Locate leftID in parent to know exact insertion index & child pointer update.
		n := pp.numSlots()
		insIdx := -1
		if pp.rightChild() == leftID {
			insIdx = n
		} else {
			for i := 0; i < n; i++ {
				if pp.internalLeftChildAt(i) == leftID {
					insIdx = i
					break
				}
			}
		}
		if insIdx < 0 {
			insIdx = pp.searchInternal(sepKey)
		}

		// Try in-place insert into parent:
		// New slot at insIdx has (leftID, sepKey), and the pointer after insIdx becomes rightID!
		newCell := encodeInternalCell(leftID, sepKey)
		if pp.totalFreeBytes() >= SlotSize+len(newCell) {
			if insIdx == n {
				pp.setRightChild(rightID)
			} else {
				pp.setInternalLeftChildAt(insIdx, rightID)
			}
			pp.insertSlotRaw(insIdx, newCell)
			db.pool.Unpin(pf, true)
			return nil
		}

		// Parent internal node split!
		// Collect all (child_i, key_i) + final rightChild.
		type icEntry struct {
			leftChild uint32
			key       []byte
		}
		entries := make([]icEntry, 0, n+1)
		for i := 0; i < n; i++ {
			k := pp.internalKeyAt(i)
			kc := make([]byte, len(k))
			copy(kc, k)
			entries = append(entries, icEntry{leftChild: pp.internalLeftChildAt(i), key: kc})
		}
		rightMost := pp.rightChild()
		// Insert (leftID, sepKey) at insIdx and update following child pointer to rightID.
		if insIdx == n {
			entries = append(entries, icEntry{leftChild: leftID, key: sepKey})
			rightMost = rightID
		} else {
			entries[insIdx].leftChild = rightID
			entries = append(entries, icEntry{})
			copy(entries[insIdx+1:], entries[insIdx:])
			entries[insIdx] = icEntry{leftChild: leftID, key: sepKey}
		}

		// Choose split pivot mid so entries[mid].key is promoted, entries[:mid] go left,
		// entries[mid+1:] go right, and left.rightChild = entries[mid].leftChild.
		totalBytes := 0
		for _, e := range entries {
			totalBytes += SlotSize + 6 + len(e.key)
		}
		mid := len(entries) / 2
		acc := 0
		for i := 0; i < len(entries)-1; i++ {
			acc += SlotSize + 6 + len(entries[i].key)
			if acc >= totalBytes/2 && i >= 1 {
				mid = i
				break
			}
		}
		if mid == 0 {
			mid = 1
		}
		if mid >= len(entries)-1 {
			mid = len(entries) - 2
		}

		promotedKey := entries[mid].key
		promotedLeftChild := entries[mid].leftChild

		rf, err := db.allocPage(PageTypeInternal)
		if err != nil {
			db.pool.Unpin(pf, false)
			return err
		}
		rp := SlottedPage(rf.data[:])

		initEmptyPage(pp, PageTypeInternal)
		for i := 0; i < mid; i++ {
			pp.insertSlotRaw(i, encodeInternalCell(entries[i].leftChild, entries[i].key))
		}
		pp.setRightChild(promotedLeftChild)

		for i := mid + 1; i < len(entries); i++ {
			rp.insertSlotRaw(i-(mid+1), encodeInternalCell(entries[i].leftChild, entries[i].key))
		}
		rp.setRightChild(rightMost)

		leftID = pf.pageID
		rightID = rf.pageID
		sepKey = promotedKey
		db.pool.Unpin(pf, true)
		db.pool.Unpin(rf, true)
	}

	// Create new root!
	newRoot, err := db.allocPage(PageTypeInternal)
	if err != nil {
		return err
	}
	rp := SlottedPage(newRoot.data[:])
	rp.insertSlotRaw(0, encodeInternalCell(leftID, sepKey))
	rp.setRightChild(rightID)
	db.rootPage = newRoot.pageID
	db.pool.Unpin(newRoot, true)
	return nil
}

// replaceSeparator updates parent's separator key at slot idx; if parent lacks space, splits parent cleanly.
func (db *DB) replaceSeparator(ancestors []uint32, parentID uint32, sepIdx int, newSep []byte) error {
	pf, err := db.pool.FetchPage(parentID)
	if err != nil {
		return err
	}
	pp := SlottedPage(pf.data[:])
	leftC := pp.internalLeftChildAt(sepIdx)
	cell := encodeInternalCell(leftC, newSep)
	if pp.replaceSlotRaw(sepIdx, cell) {
		db.pool.Unpin(pf, true)
		return nil
	}
	// Rare case: newSep is longer than oldSep and parent page is full -> split parent.
	n := pp.numSlots()
	type icEntry struct {
		leftChild uint32
		key       []byte
	}
	entries := make([]icEntry, n)
	for i := 0; i < n; i++ {
		if i == sepIdx {
			entries[i] = icEntry{leftChild: leftC, key: newSep}
		} else {
			k := pp.internalKeyAt(i)
			kc := make([]byte, len(k))
			copy(kc, k)
			entries[i] = icEntry{leftChild: pp.internalLeftChildAt(i), key: kc}
		}
	}
	rightMost := pp.rightChild()
	mid := n / 2
	promotedKey := entries[mid].key
	promotedLeftChild := entries[mid].leftChild

	rf, err := db.allocPage(PageTypeInternal)
	if err != nil {
		db.pool.Unpin(pf, false)
		return err
	}
	rp := SlottedPage(rf.data[:])
	initEmptyPage(pp, PageTypeInternal)
	for i := 0; i < mid; i++ {
		pp.insertSlotRaw(i, encodeInternalCell(entries[i].leftChild, entries[i].key))
	}
	pp.setRightChild(promotedLeftChild)
	for i := mid + 1; i < n; i++ {
		rp.insertSlotRaw(i-(mid+1), encodeInternalCell(entries[i].leftChild, entries[i].key))
	}
	rp.setRightChild(rightMost)

	lID, rID := pf.pageID, rf.pageID
	db.pool.Unpin(pf, true)
	db.pool.Unpin(rf, true)
	return db.insertIntoAncestors(ancestors, lID, rID, promotedKey)
}

func (db *DB) findChildPosInParent(pp SlottedPage, childID uint32) int {
	n := pp.numSlots()
	if pp.rightChild() == childID {
		return n
	}
	for i := 0; i < n; i++ {
		if pp.internalLeftChildAt(i) == childID {
			return i
		}
	}
	return -1
}

func (db *DB) parentChildAt(pp SlottedPage, idx int) uint32 {
	if idx < pp.numSlots() {
		return pp.internalLeftChildAt(idx)
	}
	return pp.rightChild()
}

func (db *DB) setParentChildAt(pp SlottedPage, idx int, cid uint32) {
	if idx < pp.numSlots() {
		pp.setInternalLeftChildAt(idx, cid)
	} else {
		pp.setRightChild(cid)
	}
}

// Delete removes key from the B+Tree, rebalancing via borrow/merge and recycling freed pages.
func (db *DB) Delete(key []byte) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return ErrClosed
	}
	if db.readOnly {
		return errors.New("bptreex: read-only database")
	}

	leafID, ancestors, err := db.findLeafPath(key)
	if err != nil {
		return err
	}
	lf, err := db.pool.FetchPage(leafID)
	if err != nil {
		return err
	}
	lp := SlottedPage(lf.data[:])
	idx, found := lp.searchLeaf(key)
	if !found {
		db.pool.Unpin(lf, false)
		return ErrNotFound
	}
	lp.deleteSlot(idx)
	db.keyCount--

	// Root leaf never underflows.
	if leafID == db.rootPage {
		db.pool.Unpin(lf, true)
		return nil
	}

	// Check if leaf satisfies >= 50% fill (and >= 1 key).
	if lp.numSlots() > 0 && lp.usedBytes() >= HalfFillBytes {
		db.pool.Unpin(lf, true)
		return nil
	}
	db.pool.Unpin(lf, true)

	return db.rebalanceAfterDelete(leafID, ancestors)
}

func (db *DB) rebalanceAfterDelete(nodeID uint32, ancestors []uint32) error {
	curID := nodeID
	for len(ancestors) > 0 {
		parentID := ancestors[len(ancestors)-1]
		ancestors = ancestors[:len(ancestors)-1]

		pf, err := db.pool.FetchPage(parentID)
		if err != nil {
			return err
		}
		pp := SlottedPage(pf.data[:])
		cPos := db.findChildPosInParent(pp, curID)
		if cPos < 0 {
			db.pool.Unpin(pf, false)
			return ErrCorrupt
		}
		pSlots := pp.numSlots()
		var leftID, rightID uint32
		if cPos > 0 {
			leftID = db.parentChildAt(pp, cPos-1)
		}
		if cPos < pSlots {
			rightID = db.parentChildAt(pp, cPos+1)
		}
		db.pool.Unpin(pf, false)

		cf, err := db.pool.FetchPage(curID)
		if err != nil {
			return err
		}
		cp := SlottedPage(cf.data[:])
		isLeaf := cp.pageType() == PageTypeLeaf
		curUsed := cp.usedBytes()
		curSlots := cp.numSlots()

		if curSlots > 0 && curUsed >= HalfFillBytes {
			db.pool.Unpin(cf, false)
			return nil
		}

		// 1. Merge with left or right sibling first if combined bytes fit in one page (reclaims pages & keeps >= HalfFillBytes).
		merged := false
		if leftID != 0 {
			lf, err := db.pool.FetchPage(leftID)
			if err != nil {
				db.pool.Unpin(cf, false)
				return err
			}
			lp := SlottedPage(lf.data[:])
			if isLeaf {
				if lp.usedBytes()+cp.usedBytes() <= MaxPayloadArea {
					cn := cp.numSlots()
					for i := 0; i < cn; i++ {
						off, l := cp.slotOff(i), cp.slotLen(i)
						lp.insertSlotRaw(lp.numSlots(), cp[off:off+l])
					}
					nextAfter := cp.nextLeaf()
					lp.setNextLeaf(nextAfter)
					db.pool.Unpin(lf, true)
					db.freePage(cf) // unpins cf as dirty free page
					if nextAfter != 0 {
						nf, nerr := db.pool.FetchPage(nextAfter)
						if nerr != nil {
							return nerr
						}
						SlottedPage(nf.data[:]).setPrevLeaf(leftID)
						db.pool.Unpin(nf, true)
					}
					if err := db.removeSeparatorFromParent(parentID, cPos-1, leftID); err != nil {
						return err
					}
					merged = true
				} else {
					db.pool.Unpin(lf, false)
				}
			} else {
				pf2, perr := db.pool.FetchPage(parentID)
				if perr != nil {
					db.pool.Unpin(lf, false)
					db.pool.Unpin(cf, false)
					return perr
				}
				pp2 := SlottedPage(pf2.data[:])
				pSep := pp2.internalKeyAt(cPos - 1)
				pSepCopy := make([]byte, len(pSep))
				copy(pSepCopy, pSep)
				db.pool.Unpin(pf2, false)

				midCell := encodeInternalCell(lp.rightChild(), pSepCopy)
				if lp.usedBytes()+SlotSize+len(midCell)+cp.usedBytes() <= MaxPayloadArea {
					lp.insertSlotRaw(lp.numSlots(), midCell)
					cn := cp.numSlots()
					for i := 0; i < cn; i++ {
						off, l := cp.slotOff(i), cp.slotLen(i)
						lp.insertSlotRaw(lp.numSlots(), cp[off:off+l])
					}
					lp.setRightChild(cp.rightChild())
					db.pool.Unpin(lf, true)
					db.freePage(cf)
					if err := db.removeSeparatorFromParent(parentID, cPos-1, leftID); err != nil {
						return err
					}
					merged = true
				} else {
					db.pool.Unpin(lf, false)
				}
			}
		}

		if !merged && rightID != 0 {
			rf, err := db.pool.FetchPage(rightID)
			if err != nil {
				db.pool.Unpin(cf, false)
				return err
			}
			rp := SlottedPage(rf.data[:])
			if isLeaf {
				if cp.usedBytes()+rp.usedBytes() <= MaxPayloadArea {
					rn := rp.numSlots()
					for i := 0; i < rn; i++ {
						off, l := rp.slotOff(i), rp.slotLen(i)
						cp.insertSlotRaw(cp.numSlots(), rp[off:off+l])
					}
					nextAfter := rp.nextLeaf()
					cp.setNextLeaf(nextAfter)
					db.pool.Unpin(cf, true)
					db.freePage(rf)
					if nextAfter != 0 {
						nf, nerr := db.pool.FetchPage(nextAfter)
						if nerr != nil {
							return nerr
						}
						SlottedPage(nf.data[:]).setPrevLeaf(curID)
						db.pool.Unpin(nf, true)
					}
					if err := db.removeSeparatorFromParent(parentID, cPos, curID); err != nil {
						return err
					}
					merged = true
				} else {
					db.pool.Unpin(rf, false)
				}
			} else {
				pf2, perr := db.pool.FetchPage(parentID)
				if perr != nil {
					db.pool.Unpin(rf, false)
					db.pool.Unpin(cf, false)
					return perr
				}
				pp2 := SlottedPage(pf2.data[:])
				pSep := pp2.internalKeyAt(cPos)
				pSepCopy := make([]byte, len(pSep))
				copy(pSepCopy, pSep)
				db.pool.Unpin(pf2, false)

				midCell := encodeInternalCell(cp.rightChild(), pSepCopy)
				if cp.usedBytes()+SlotSize+len(midCell)+rp.usedBytes() <= MaxPayloadArea {
					cp.insertSlotRaw(cp.numSlots(), midCell)
					rn := rp.numSlots()
					for i := 0; i < rn; i++ {
						off, l := rp.slotOff(i), rp.slotLen(i)
						cp.insertSlotRaw(cp.numSlots(), rp[off:off+l])
					}
					cp.setRightChild(rp.rightChild())
					db.pool.Unpin(cf, true)
					db.freePage(rf)
					if err := db.removeSeparatorFromParent(parentID, cPos, curID); err != nil {
						return err
					}
					merged = true
				} else {
					db.pool.Unpin(rf, false)
				}
			}
		}

		// 2. If sibling is too large to merge, borrow entries iteratively if sibling can bring cp >= HalfFillBytes while staying >= HalfFillBytes.
		if !merged && leftID != 0 {
			sf, err := db.pool.FetchPage(leftID)
			if err != nil {
				db.pool.Unpin(cf, false)
				return err
			}
			sp := SlottedPage(sf.data[:])
			if isLeaf {
				canReach := false
				sUsed := sp.usedBytes()
				cUsed := cp.usedBytes()
				for sIdx := sp.numSlots() - 1; sIdx >= 1; sIdx-- {
					cl := SlotSize + sp.slotLen(sIdx)
					if sUsed-cl < HalfFillBytes || cUsed+cl > MaxPayloadArea {
						break
					}
					sUsed -= cl
					cUsed += cl
					if cUsed >= HalfFillBytes {
						canReach = true
						break
					}
				}
				if canReach {
					for cp.usedBytes() < HalfFillBytes && sp.numSlots() > 1 {
						sSlots := sp.numSlots()
						off, l := sp.slotOff(sSlots-1), sp.slotLen(sSlots-1)
						moved := make([]byte, l)
						copy(moved, sp[off:off+l])
						sp.deleteSlot(sSlots - 1)
						cp.insertSlotRaw(0, moved)
					}
					k := cp.leafKeyAt(0)
					newSep := make([]byte, len(k))
					copy(newSep, k)
					db.pool.Unpin(sf, true)
					db.pool.Unpin(cf, true)
					return db.replaceSeparator(ancestors, parentID, cPos-1, newSep)
				}
				db.pool.Unpin(sf, false)
			} else {
				borrowed := false
				var lastNewSep []byte
				for cp.usedBytes() < HalfFillBytes && sp.numSlots() > 1 {
					sSlots := sp.numSlots()
					lastCellLen := SlotSize + sp.slotLen(sSlots-1)
					pf2, perr := db.pool.FetchPage(parentID)
					if perr != nil {
						db.pool.Unpin(sf, borrowed)
						db.pool.Unpin(cf, borrowed)
						return perr
					}
					pp2 := SlottedPage(pf2.data[:])
					var pSep []byte
					if borrowed {
						pSep = lastNewSep
					} else {
						pSep = pp2.internalKeyAt(cPos - 1)
					}
					pSepCopy := make([]byte, len(pSep))
					copy(pSepCopy, pSep)
					db.pool.Unpin(pf2, false)

					pullCell := encodeInternalCell(sp.rightChild(), pSepCopy)
					if sp.usedBytes()-lastCellLen < HalfFillBytes || cp.totalFreeBytes() < SlotSize+len(pullCell) {
						break
					}
					newParentSep := make([]byte, len(sp.internalKeyAt(sSlots-1)))
					copy(newParentSep, sp.internalKeyAt(sSlots-1))
					newLeftRight := sp.internalLeftChildAt(sSlots - 1)
					sp.deleteSlot(sSlots - 1)
					sp.setRightChild(newLeftRight)
					cp.insertSlotRaw(0, pullCell)
					lastNewSep = newParentSep
					borrowed = true
				}
				if borrowed {
					db.pool.Unpin(sf, true)
					db.pool.Unpin(cf, true)
					return db.replaceSeparator(ancestors, parentID, cPos-1, lastNewSep)
				}
				db.pool.Unpin(sf, false)
			}
		}

		if !merged && rightID != 0 {
			sf, err := db.pool.FetchPage(rightID)
			if err != nil {
				db.pool.Unpin(cf, false)
				return err
			}
			sp := SlottedPage(sf.data[:])
			if isLeaf {
				canReach := false
				sUsed := sp.usedBytes()
				cUsed := cp.usedBytes()
				for sIdx := 0; sIdx < sp.numSlots()-1; sIdx++ {
					cl := SlotSize + sp.slotLen(sIdx)
					if sUsed-cl < HalfFillBytes || cUsed+cl > MaxPayloadArea {
						break
					}
					sUsed -= cl
					cUsed += cl
					if cUsed >= HalfFillBytes {
						canReach = true
						break
					}
				}
				if canReach {
					for cp.usedBytes() < HalfFillBytes && sp.numSlots() > 1 {
						off, l := sp.slotOff(0), sp.slotLen(0)
						moved := make([]byte, l)
						copy(moved, sp[off:off+l])
						sp.deleteSlot(0)
						cp.insertSlotRaw(cp.numSlots(), moved)
					}
					newSep := make([]byte, len(sp.leafKeyAt(0)))
					copy(newSep, sp.leafKeyAt(0))
					db.pool.Unpin(sf, true)
					db.pool.Unpin(cf, true)
					return db.replaceSeparator(ancestors, parentID, cPos, newSep)
				}
			} else {
				borrowed := false
				var lastNewSep []byte
				for cp.usedBytes() < HalfFillBytes && sp.numSlots() > 1 {
					firstCellLen := SlotSize + sp.slotLen(0)
					pf2, perr := db.pool.FetchPage(parentID)
					if perr != nil {
						db.pool.Unpin(sf, borrowed)
						db.pool.Unpin(cf, borrowed)
						return perr
					}
					pp2 := SlottedPage(pf2.data[:])
					var pSep []byte
					if borrowed {
						pSep = lastNewSep
					} else {
						pSep = pp2.internalKeyAt(cPos)
					}
					pSepCopy := make([]byte, len(pSep))
					copy(pSepCopy, pSep)
					db.pool.Unpin(pf2, false)

					pullCell := encodeInternalCell(cp.rightChild(), pSepCopy)
					if sp.usedBytes()-firstCellLen < HalfFillBytes || cp.totalFreeBytes() < SlotSize+len(pullCell) {
						break
					}
					newParentSep := make([]byte, len(sp.internalKeyAt(0)))
					copy(newParentSep, sp.internalKeyAt(0))
					newCurRight := sp.internalLeftChildAt(0)
					sp.deleteSlot(0)
					cp.insertSlotRaw(cp.numSlots(), pullCell)
					cp.setRightChild(newCurRight)
					lastNewSep = newParentSep
					borrowed = true
				}
				if borrowed {
					db.pool.Unpin(sf, true)
					db.pool.Unpin(cf, true)
					return db.replaceSeparator(ancestors, parentID, cPos, lastNewSep)
				}
			}
			db.pool.Unpin(sf, false)
		}

		if !merged {
			stillUnder := cp.usedBytes() < HalfFillBytes
			db.pool.Unpin(cf, false)
			if stillUnder && pSlots >= 2 {
				m3, err := db.coalesce3Siblings(parentID, cPos, pSlots, isLeaf, ancestors)
				if err != nil {
					return err
				}
				if !m3 {
					return nil
				}
				merged = true
			} else {
				return nil
			}
		}

		// Propagate check upward to parentID.
		pfCheck, err := db.pool.FetchPage(parentID)
		if err != nil {
			return err
		}
		ppCheck := SlottedPage(pfCheck.data[:])
		if parentID == db.rootPage {
			if ppCheck.numSlots() == 0 {
				newRootID := ppCheck.rightChild()
				db.rootPage = newRootID
				db.freePage(pfCheck)
			} else {
				db.pool.Unpin(pfCheck, false)
			}
			return nil
		}
		if ppCheck.numSlots() > 0 && ppCheck.usedBytes() >= HalfFillBytes {
			db.pool.Unpin(pfCheck, false)
			return nil
		}
		db.pool.Unpin(pfCheck, false)
		curID = parentID
	}
	return nil
}

func (db *DB) removeSeparatorFromParent(parentID uint32, sepIdx int, survivingLeftID uint32) error {
	pf, err := db.pool.FetchPage(parentID)
	if err != nil {
		return err
	}
	pp := SlottedPage(pf.data[:])
	pp.deleteSlot(sepIdx)
	db.setParentChildAt(pp, sepIdx, survivingLeftID)
	db.pool.Unpin(pf, true)
	return nil
}

func (db *DB) coalesce3Siblings(parentID uint32, cPos, pSlots int, isLeaf bool, ancestors []uint32) (bool, error) {
	pos0 := cPos - 1
	if cPos == 0 {
		pos0 = 0
	} else if cPos == pSlots {
		pos0 = pSlots - 2
	}

	pf, err := db.pool.FetchPage(parentID)
	if err != nil {
		return false, err
	}
	pp := SlottedPage(pf.data[:])
	id0 := db.parentChildAt(pp, pos0)
	id1 := db.parentChildAt(pp, pos0+1)
	id2 := db.parentChildAt(pp, pos0+2)
	var sep0, sep1 []byte
	if !isLeaf {
		k0 := pp.internalKeyAt(pos0)
		sep0 = make([]byte, len(k0))
		copy(sep0, k0)
		k1 := pp.internalKeyAt(pos0 + 1)
		sep1 = make([]byte, len(k1))
		copy(sep1, k1)
	}
	db.pool.Unpin(pf, false)

	if isLeaf {
		ids := [3]uint32{id0, id1, id2}
		var cells [][]byte
		var prev0, next2 uint32
		totalBytes := 0
		for i, pid := range ids {
			f, ferr := db.pool.FetchPage(pid)
			if ferr != nil {
				return false, ferr
			}
			p := SlottedPage(f.data[:])
			if i == 0 {
				prev0 = p.prevLeaf()
			}
			if i == 2 {
				next2 = p.nextLeaf()
			}
			n := p.numSlots()
			for j := 0; j < n; j++ {
				off, l := p.slotOff(j), p.slotLen(j)
				c := make([]byte, l)
				copy(c, p[off:off+l])
				cells = append(cells, c)
				totalBytes += SlotSize + l
			}
			db.pool.Unpin(f, false)
		}

		// Case A: 3 leaves fit into 2 leaves (id0, id1); free id2!
		if totalBytes <= 2*MaxPayloadArea {
			leftBytes := 0
			splitIdx := 1
			for i := 0; i < len(cells)-1; i++ {
				cl := SlotSize + len(cells[i])
				if leftBytes >= HalfFillBytes && totalBytes-leftBytes <= MaxPayloadArea {
					if leftBytes+cl <= totalBytes/2 && totalBytes-(leftBytes+cl) >= HalfFillBytes {
						leftBytes += cl
						continue
					}
					splitIdx = i
					break
				}
				leftBytes += cl
				if leftBytes >= totalBytes/2 {
					splitIdx = i + 1
					break
				}
			}
			if splitIdx >= len(cells) {
				splitIdx = len(cells) - 1
			}
			// Check both halves fit in MaxPayloadArea
			lb, rb := 0, 0
			for i := 0; i < splitIdx; i++ {
				lb += SlotSize + len(cells[i])
			}
			for i := splitIdx; i < len(cells); i++ {
				rb += SlotSize + len(cells[i])
			}
			if lb <= MaxPayloadArea && rb <= MaxPayloadArea {
				f0, e0 := db.pool.FetchPage(id0)
				if e0 != nil {
					return false, e0
				}
				p0 := SlottedPage(f0.data[:])
				initEmptyPage(p0, PageTypeLeaf)
				p0.setPrevLeaf(prev0)
				p0.setNextLeaf(id1)
				for i := 0; i < splitIdx; i++ {
					p0.insertSlotRaw(i, cells[i])
				}
				db.pool.Unpin(f0, true)

				f1, e1 := db.pool.FetchPage(id1)
				if e1 != nil {
					return false, e1
				}
				p1 := SlottedPage(f1.data[:])
				initEmptyPage(p1, PageTypeLeaf)
				p1.setPrevLeaf(id0)
				p1.setNextLeaf(next2)
				for i := splitIdx; i < len(cells); i++ {
					p1.insertSlotRaw(i-splitIdx, cells[i])
				}
				kNew := p1.leafKeyAt(0)
				newSep0 := make([]byte, len(kNew))
				copy(newSep0, kNew)
				db.pool.Unpin(f1, true)

				if next2 != 0 {
					nf, ne := db.pool.FetchPage(next2)
					if ne != nil {
						return false, ne
					}
					SlottedPage(nf.data[:]).setPrevLeaf(id1)
					db.pool.Unpin(nf, true)
				}

				f2, e2 := db.pool.FetchPage(id2)
				if e2 != nil {
					return false, e2
				}
				db.freePage(f2)

				if err := db.removeSeparatorFromParent(parentID, pos0+1, id1); err != nil {
					return false, err
				}
				if err := db.replaceSeparator(ancestors, parentID, pos0, newSep0); err != nil {
					return false, err
				}
				return true, nil
			}
		}

		// Case B: Redistribute across all 3 leaves evenly (~totalBytes/3 each).
		s1, s2 := 1, 2
		acc := 0
		for i := 0; i < len(cells)-2; i++ {
			acc += SlotSize + len(cells[i])
			if acc >= totalBytes/3 {
				s1 = i + 1
				break
			}
		}
		acc2 := 0
		for i := s1; i < len(cells)-1; i++ {
			acc2 += SlotSize + len(cells[i])
			if acc2 >= (totalBytes-acc)/2 {
				s2 = i + 1
				break
			}
		}
		if s2 <= s1 {
			s2 = s1 + 1
		}
		if s2 >= len(cells) {
			return false, nil
		}
		ranges := [3][2]int{{0, s1}, {s1, s2}, {s2, len(cells)}}
		for idx, rng := range ranges {
			b := 0
			for i := rng[0]; i < rng[1]; i++ {
				b += SlotSize + len(cells[i])
			}
			if b > MaxPayloadArea || b < HalfFillBytes {
				return false, nil
			}
			_ = idx
		}
		var newSeps [2][]byte
		for idx, pid := range ids {
			f, ferr := db.pool.FetchPage(pid)
			if ferr != nil {
				return false, ferr
			}
			p := SlottedPage(f.data[:])
			prev, next := p.prevLeaf(), p.nextLeaf()
			initEmptyPage(p, PageTypeLeaf)
			p.setPrevLeaf(prev)
			p.setNextLeaf(next)
			for i := ranges[idx][0]; i < ranges[idx][1]; i++ {
				p.insertSlotRaw(i-ranges[idx][0], cells[i])
			}
			if idx > 0 {
				k := p.leafKeyAt(0)
				newSeps[idx-1] = make([]byte, len(k))
				copy(newSeps[idx-1], k)
			}
			db.pool.Unpin(f, true)
		}
		if err := db.replaceSeparator(ancestors, parentID, pos0, newSeps[0]); err != nil {
			return false, err
		}
		if err := db.replaceSeparator(ancestors, parentID, pos0+1, newSeps[1]); err != nil {
			return false, err
		}
		return false, nil
	}

	// Internal 3-way coalesce
	type icEntry struct {
		leftChild uint32
		key       []byte
	}
	var entries []icEntry
	var rightMost uint32
	ids := [3]uint32{id0, id1, id2}
	totalBytes := 0
	for i, pid := range ids {
		f, ferr := db.pool.FetchPage(pid)
		if ferr != nil {
			return false, ferr
		}
		p := SlottedPage(f.data[:])
		n := p.numSlots()
		for j := 0; j < n; j++ {
			k := p.internalKeyAt(j)
			kc := make([]byte, len(k))
			copy(kc, k)
			entries = append(entries, icEntry{leftChild: p.internalLeftChildAt(j), key: kc})
			totalBytes += SlotSize + 6 + len(kc)
		}
		rc := p.rightChild()
		db.pool.Unpin(f, false)
		if i == 0 {
			entries = append(entries, icEntry{leftChild: rc, key: sep0})
			totalBytes += SlotSize + 6 + len(sep0)
		} else if i == 1 {
			entries = append(entries, icEntry{leftChild: rc, key: sep1})
			totalBytes += SlotSize + 6 + len(sep1)
		} else {
			rightMost = rc
		}
	}

	if totalBytes <= 2*MaxPayloadArea {
		acc := 0
		mid := len(entries) / 2
		for i := 0; i < len(entries)-1; i++ {
			acc += SlotSize + 6 + len(entries[i].key)
			if acc >= totalBytes/2 && i >= 1 {
				mid = i
				break
			}
		}
		if mid >= 1 && mid < len(entries)-1 {
			lb, rb := 0, 0
			for i := 0; i < mid; i++ {
				lb += SlotSize + 6 + len(entries[i].key)
			}
			for i := mid + 1; i < len(entries); i++ {
				rb += SlotSize + 6 + len(entries[i].key)
			}
			if lb <= MaxPayloadArea && rb <= MaxPayloadArea {
				f0, e0 := db.pool.FetchPage(id0)
				if e0 != nil {
					return false, e0
				}
				p0 := SlottedPage(f0.data[:])
				initEmptyPage(p0, PageTypeInternal)
				for i := 0; i < mid; i++ {
					p0.insertSlotRaw(i, encodeInternalCell(entries[i].leftChild, entries[i].key))
				}
				p0.setRightChild(entries[mid].leftChild)
				db.pool.Unpin(f0, true)

				f1, e1 := db.pool.FetchPage(id1)
				if e1 != nil {
					return false, e1
				}
				p1 := SlottedPage(f1.data[:])
				initEmptyPage(p1, PageTypeInternal)
				for i := mid + 1; i < len(entries); i++ {
					p1.insertSlotRaw(i-(mid+1), encodeInternalCell(entries[i].leftChild, entries[i].key))
				}
				p1.setRightChild(rightMost)
				db.pool.Unpin(f1, true)

				f2, e2 := db.pool.FetchPage(id2)
				if e2 != nil {
					return false, e2
				}
				db.freePage(f2)

				if err := db.removeSeparatorFromParent(parentID, pos0+1, id1); err != nil {
					return false, err
				}
				if err := db.replaceSeparator(ancestors, parentID, pos0, entries[mid].key); err != nil {
					return false, err
				}
				return true, nil
			}
		}
	}
	return false, nil
}

// Stats returns current database geometry metrics.
func (db *DB) Stats() (Stats, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return Stats{}, ErrClosed
	}
	h, err := db.treeHeight()
	if err != nil {
		return Stats{}, err
	}
	return Stats{
		PageCount: int(db.pageCount),
		FreePages: int(db.freePages),
		Height:    h,
		KeyCount:  db.keyCount,
		FileBytes: int64(db.pageCount) * PageSize,
	}, nil
}

func (db *DB) treeHeight() (int, error) {
	cur := db.rootPage
	h := 0
	for {
		f, err := db.pool.FetchPage(cur)
		if err != nil {
			return 0, err
		}
		p := SlottedPage(f.data[:])
		pt := p.pageType()
		h++
		if pt == PageTypeLeaf {
			db.pool.Unpin(f, false)
			return h, nil
		}
		if pt != PageTypeInternal || p.numSlots() == 0 {
			db.pool.Unpin(f, false)
			return 0, ErrCorrupt
		}
		next := p.internalLeftChildAt(0)
		db.pool.Unpin(f, false)
		cur = next
	}
}

// Verify audits the entire on-disk B+Tree without modifying it:
// superblock + every page CRC-32, uniform leaf depth, sorted keys & separator bounds,
// leaf doubly-linked list consistency, >= 50% fill factor (or >= 1 key for oversized variable-length edge cases),
// and cycle-free freelist accounting for all non-superblock pages.
func (db *DB) Verify() (VerifyReport, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return VerifyReport{}, ErrClosed
	}
	if !db.readOnly {
		if err := db.pool.FlushAll(); err != nil {
			return VerifyReport{}, err
		}
		if err := db.writeSuperblock(); err != nil {
			return VerifyReport{}, err
		}
	}

	st, err := db.file.Stat()
	if err != nil {
		return VerifyReport{}, err
	}
	if st.Size() != int64(db.pageCount)*PageSize {
		return VerifyReport{}, ErrCorrupt
	}

	// 1. Verify CRC-32 on every page on disk.
	var pageBuf [PageSize]byte
	for pid := uint32(1); pid < db.pageCount; pid++ {
		if err := readFullAt(db.file, pageBuf[:], int64(pid)*PageSize); err != nil {
			return VerifyReport{}, ErrCorrupt
		}
		if computePageCRC(pageBuf[:]) != readLE32(pageBuf[28:32]) {
			return VerifyReport{}, ErrCorrupt
		}
	}

	seen := make([]uint8, db.pageCount) // 0=unvisited, 1=live, 2=free

	// 2. Walk freelist for cycles & valid PageTypeFree.
	freeCount := 0
	curFree := db.freelistHead
	for curFree != 0 {
		if curFree >= db.pageCount || seen[curFree] != 0 {
			return VerifyReport{}, errors.New("bptreex: freelist cycle or invalid page id")
		}
		seen[curFree] = 2
		freeCount++
		f, err := db.pool.FetchPage(curFree)
		if err != nil {
			return VerifyReport{}, err
		}
		p := SlottedPage(f.data[:])
		if p.pageType() != PageTypeFree {
			db.pool.Unpin(f, false)
			return VerifyReport{}, errors.New("bptreex: freelist references non-free page")
		}
		next := p.rightChild()
		db.pool.Unpin(f, false)
		curFree = next
	}

	// 3. Iterative DFS across B+Tree checking depths, bounds, occupancy, and leaf order.
	type frameBound struct {
		pid    uint32
		depth  int
		hasLo  bool
		lo     []byte
		hasHi  bool
		hi     []byte
	}
	stack := []frameBound{{pid: db.rootPage, depth: 1}}
	leafDepth := -1
	var leavesInOrder []uint32
	totalKeys := 0

	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if top.pid == 0 || top.pid >= db.pageCount || seen[top.pid] != 0 {
			return VerifyReport{}, errors.New("bptreex: invalid or duplicate page reference in tree")
		}
		seen[top.pid] = 1

		f, err := db.pool.FetchPage(top.pid)
		if err != nil {
			return VerifyReport{}, err
		}
		p := SlottedPage(f.data[:])
		pt := p.pageType()
		n := p.numSlots()

		if top.pid != db.rootPage {
			if n == 0 {
				db.pool.Unpin(f, false)
				return VerifyReport{}, errors.New("bptreex: empty non-root page")
			}
			// Enforce 50% fill factor (>= HalfFillBytes) on non-root nodes
			// (allowing >= 1 key only when a single oversized entry >= HalfFillBytes/2 prevents merge).
			if p.usedBytes() < HalfFillBytes {
				if n > 1 || p.usedBytes() < HalfFillBytes/2 {
					db.pool.Unpin(f, false)
					return VerifyReport{}, errors.New("bptreex: underfilled non-root page (< HalfFillBytes)")
				}
			}
		}

		// Verify strictly sorted keys within node & within [lo, hi).
		var prevK []byte
		for i := 0; i < n; i++ {
			k := p.keyAt(i)
			if i > 0 && bytes.Compare(prevK, k) >= 0 {
				db.pool.Unpin(f, false)
				return VerifyReport{}, errors.New("bptreex: unsorted or duplicate keys in node")
			}
			if top.hasLo && bytes.Compare(k, top.lo) < 0 {
				db.pool.Unpin(f, false)
				return VerifyReport{}, errors.New("bptreex: key violates lower separator bound")
			}
			if top.hasHi && bytes.Compare(k, top.hi) >= 0 {
				db.pool.Unpin(f, false)
				return VerifyReport{}, errors.New("bptreex: key violates upper separator bound")
			}
			kc := make([]byte, len(k))
			copy(kc, k)
			prevK = kc
		}

		if pt == PageTypeLeaf {
			if leafDepth < 0 {
				leafDepth = top.depth
			} else if leafDepth != top.depth {
				db.pool.Unpin(f, false)
				return VerifyReport{}, errors.New("bptreex: uneven leaf depth")
			}
			leavesInOrder = append(leavesInOrder, top.pid)
			totalKeys += n
			db.pool.Unpin(f, false)
			continue
		}

		if pt != PageTypeInternal || n == 0 {
			db.pool.Unpin(f, false)
			return VerifyReport{}, errors.New("bptreex: invalid internal node")
		}

		// Push children in reverse order so DFS visits left-to-right!
		rc := p.rightChild()
		lastSep := make([]byte, len(p.internalKeyAt(n-1)))
		copy(lastSep, p.internalKeyAt(n-1))
		stack = append(stack, frameBound{
			pid:   rc,
			depth: top.depth + 1,
			hasLo: true,
			lo:    lastSep,
			hasHi: top.hasHi,
			hi:    top.hi,
		})
		for i := n - 1; i >= 0; i-- {
			childID := p.internalLeftChildAt(i)
			hiBound := make([]byte, len(p.internalKeyAt(i)))
			copy(hiBound, p.internalKeyAt(i))
			var loBound []byte
			hasLo := top.hasLo
			if i > 0 {
				hasLo = true
				loBound = make([]byte, len(p.internalKeyAt(i-1)))
				copy(loBound, p.internalKeyAt(i-1))
			} else {
				loBound = top.lo
			}
			stack = append(stack, frameBound{
				pid:   childID,
				depth: top.depth + 1,
				hasLo: hasLo,
				lo:    loBound,
				hasHi: true,
				hi:    hiBound,
			})
		}
		db.pool.Unpin(f, false)
	}

	// 4. Verify leaf doubly-linked pointers match exact left-to-right DFS leaf sequence.
	for i, lid := range leavesInOrder {
		f, err := db.pool.FetchPage(lid)
		if err != nil {
			return VerifyReport{}, err
		}
		p := SlottedPage(f.data[:])
		wantPrev := uint32(0)
		if i > 0 {
			wantPrev = leavesInOrder[i-1]
		}
		wantNext := uint32(0)
		if i+1 < len(leavesInOrder) {
			wantNext = leavesInOrder[i+1]
		}
		if p.prevLeaf() != wantPrev || p.nextLeaf() != wantNext {
			db.pool.Unpin(f, false)
			return VerifyReport{}, errors.New("bptreex: broken leaf sibling linkage")
		}
		db.pool.Unpin(f, false)
	}

	// 5. Verify no orphaned/leaked pages.
	for pid := uint32(1); pid < db.pageCount; pid++ {
		if seen[pid] == 0 {
			return VerifyReport{}, errors.New("bptreex: leaked unreachable page")
		}
	}
	if uint64(totalKeys) != db.keyCount {
		return VerifyReport{}, errors.New("bptreex: superblock key_count mismatch")
	}

	return VerifyReport{
		OK:        true,
		Height:    leafDepth,
		Pages:     int(db.pageCount),
		FreePages: freeCount,
		Keys:      totalKeys,
	}, nil
}
