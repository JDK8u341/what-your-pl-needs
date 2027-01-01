package shmipcx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
)

const (
	RingMagic       = "WYPNRING"
	HeaderSize      = 64
	TotalRingSize   = 1048576 // 1 MiB
	DefaultCapacity = TotalRingSize - HeaderSize
	RingVersion     = 1
	FlagFileLock    = 1
)

// SyncMode selects shared-memory atomic vs advisory file-lock synchronization.
type SyncMode uint8

const (
	SyncMmapAtomic SyncMode = iota
	SyncFileLock
)

func (m SyncMode) String() string {
	if m == SyncFileLock {
		return "file-lock"
	}
	return "mmap-atomic"
}

// ParseSyncMode parses "mmap-atomic" or "file-lock".
func ParseSyncMode(s string) (SyncMode, bool) {
	switch s {
	case "mmap-atomic":
		return SyncMmapAtomic, true
	case "file-lock":
		return SyncFileLock, true
	default:
		return 0, false
	}
}

func readU32LE(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func writeU32LE(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func readU64LE(b []byte) uint64 {
	return uint64(readU32LE(b[0:4])) | (uint64(readU32LE(b[4:8])) << 32)
}

func writeU64LE(b []byte, v uint64) {
	writeU32LE(b[0:4], uint32(v))
	writeU32LE(b[4:8], uint32(v>>32))
}

// RingBuffer is a cross-process SPSC shared-file ring buffer.
type RingBuffer struct {
	file     *os.File
	mode     SyncMode
	capacity uint64
	mapping  *platformMapping
	mem      []byte
	head     uint64 // producer local cursor
	tail     uint64 // consumer local cursor
	scratch  []byte // reusable frame buffer
}

func encodeHeader(flags uint32, capBytes uint64) [HeaderSize]byte {
	_ = cborx.MaxNestingDepth
	var hdr [HeaderSize]byte
	copy(hdr[0:8], RingMagic)
	writeU32LE(hdr[8:12], RingVersion)
	writeU32LE(hdr[12:16], flags)
	writeU64LE(hdr[16:24], capBytes)
	writeU64LE(hdr[24:32], 0)
	writeU64LE(hdr[32:40], 0)
	return hdr
}

func validateHeader(hdr []byte, fileSize int64, mode SyncMode) (uint64, error) {
	if len(hdr) < HeaderSize {
		return 0, errors.New("shmipcx: truncated header")
	}
	if !bytes.Equal(hdr[0:8], []byte(RingMagic)) {
		return 0, errors.New("shmipcx: invalid ring header magic")
	}
	ver := readU32LE(hdr[8:12])
	if ver != RingVersion {
		return 0, fmt.Errorf("shmipcx: unsupported ring version %d", ver)
	}
	flags := readU32LE(hdr[12:16])
	wantFlag := uint32(0)
	if mode == SyncFileLock {
		wantFlag = FlagFileLock
	}
	if (flags & FlagFileLock) != wantFlag {
		return 0, fmt.Errorf("shmipcx: sync-mode mismatch (header flags=0x%x, requested=%s)", flags, mode.String())
	}
	capBytes := readU64LE(hdr[16:24])
	if capBytes < 64 || fileSize < HeaderSize || capBytes > uint64(fileSize)-HeaderSize {
		return 0, fmt.Errorf("shmipcx: invalid ring capacity %d for file size %d", capBytes, fileSize)
	}
	head := readU64LE(hdr[24:32])
	tail := readU64LE(hdr[32:40])
	if head < tail || (head-tail) > capBytes {
		return 0, fmt.Errorf("shmipcx: invalid ring cursors (head=%d tail=%d cap=%d)", head, tail, capBytes)
	}
	return capBytes, nil
}

// Create creates or initializes a 1 MiB shared ring buffer file as Producer.
func Create(path string, mode SyncMode) (*RingBuffer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
		}
	}()

	if mode == SyncFileLock {
		if err := lockFileEx(f); err != nil {
			return nil, err
		}
	}

	st, err := f.Stat()
	if err != nil {
		if mode == SyncFileLock {
			_ = unlockFileEx(f)
		}
		return nil, err
	}
	fSize := st.Size()
	wantFlag := uint32(0)
	if mode == SyncFileLock {
		wantFlag = FlagFileLock
	}

	var capBytes uint64
	if fSize < TotalRingSize {
		if err := f.Truncate(TotalRingSize); err != nil {
			if mode == SyncFileLock {
				_ = unlockFileEx(f)
			}
			return nil, err
		}
		hdr := encodeHeader(wantFlag, DefaultCapacity)
		if err := pwriteAll(f, hdr[:], 0); err != nil {
			if mode == SyncFileLock {
				_ = unlockFileEx(f)
			}
			return nil, err
		}
		fSize = TotalRingSize
		capBytes = DefaultCapacity
	} else {
		var hdr [HeaderSize]byte
		if err := preadAll(f, hdr[:], 0); err != nil {
			if mode == SyncFileLock {
				_ = unlockFileEx(f)
			}
			return nil, err
		}
		if !bytes.Equal(hdr[0:8], []byte(RingMagic)) {
			// Check if blank zero-filled file; if non-zero corrupt magic, fail cleanly.
			allZero := true
			for _, b := range hdr[0:8] {
				if b != 0 {
					allZero = false
					break
				}
			}
			if !allZero {
				if mode == SyncFileLock {
					_ = unlockFileEx(f)
				}
				return nil, errors.New("shmipcx: existing file has invalid ring magic")
			}
			capBytes = uint64(fSize) - HeaderSize
			newHdr := encodeHeader(wantFlag, capBytes)
			if err := pwriteAll(f, newHdr[:], 0); err != nil {
				if mode == SyncFileLock {
					_ = unlockFileEx(f)
				}
				return nil, err
			}
		} else {
			c, err := validateHeader(hdr[:], fSize, mode)
			if err != nil {
				if mode == SyncFileLock {
					_ = unlockFileEx(f)
				}
				return nil, err
			}
			capBytes = c
		}
	}

	if mode == SyncFileLock {
		if err := unlockFileEx(f); err != nil {
			return nil, err
		}
	}

	rb := &RingBuffer{
		file:     f,
		mode:     mode,
		capacity: capBytes,
		scratch:  make([]byte, 65536+8),
	}
	if mode == SyncMmapAtomic {
		mp, err := mapFilePlatform(f, int(fSize))
		if err != nil {
			return nil, err
		}
		rb.mapping = mp
		rb.mem = mp.bytes()
		rb.head = atomic.LoadUint64(rb.headPtr())
	} else {
		var hdr [HeaderSize]byte
		_ = preadAll(f, hdr[:], 0)
		rb.head = readU64LE(hdr[24:32])
	}

	cleanup = false
	return rb, nil
}

// Open opens an existing shared ring buffer file as Consumer, waiting up to timeout for producer initialization.
func Open(path string, mode SyncMode, timeout time.Duration) (*RingBuffer, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	var f *os.File
	for {
		var err error
		f, err = os.OpenFile(path, os.O_RDWR, 0o644)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("shmipcx: timed out waiting for ring file %q", path)
		}
		time.Sleep(500 * time.Microsecond)
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
		}
	}()

	var hdr [HeaderSize]byte
	var fSize int64
	var capBytes uint64
	for {
		st, err := f.Stat()
		if err == nil && st.Size() >= HeaderSize+64 {
			fSize = st.Size()
			if err := preadAll(f, hdr[:], 0); err == nil {
				if bytes.Equal(hdr[0:8], []byte(RingMagic)) {
					capBytes, err = validateHeader(hdr[:], fSize, mode)
					if err != nil {
						return nil, err
					}
					break
				}
				// If non-zero invalid magic, fail immediately rather than timing out.
				allZero := true
				for _, b := range hdr[0:8] {
					if b != 0 {
						allZero = false
						break
					}
				}
				if !allZero {
					return nil, errors.New("shmipcx: invalid ring header magic")
				}
			}
		}
		if !time.Now().Before(deadline) {
			return nil, errors.New("shmipcx: timed out waiting for valid ring header")
		}
		time.Sleep(500 * time.Microsecond)
	}

	rb := &RingBuffer{
		file:     f,
		mode:     mode,
		capacity: capBytes,
		scratch:  make([]byte, 65536+8),
	}
	if mode == SyncMmapAtomic {
		mp, err := mapFilePlatform(f, int(fSize))
		if err != nil {
			return nil, err
		}
		rb.mapping = mp
		rb.mem = mp.bytes()
		rb.tail = atomic.LoadUint64(rb.tailPtr())
	} else {
		rb.tail = readU64LE(hdr[32:40])
	}

	cleanup = false
	return rb, nil
}

func (rb *RingBuffer) headPtr() *uint64 {
	return (*uint64)(unsafe.Pointer(&rb.mem[24]))
}

func (rb *RingBuffer) tailPtr() *uint64 {
	return (*uint64)(unsafe.Pointer(&rb.mem[32]))
}

// Close unmaps shared memory and closes the backing file.
func (rb *RingBuffer) Close() error {
	if rb == nil {
		return nil
	}
	var err1, err2 error
	if rb.mapping != nil {
		err1 = rb.mapping.close()
		rb.mapping = nil
		rb.mem = nil
	}
	if rb.file != nil {
		err2 = rb.file.Close()
		rb.file = nil
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// WriteFrame writes a single CRC-32 framed payload into the ring buffer before advancing write_head.
func (rb *RingBuffer) WriteFrame(payload []byte, timeout time.Duration) error {
	if uint64(len(payload))+8 > rb.capacity {
		return fmt.Errorf("shmipcx: frame size %d exceeds ring capacity %d", len(payload)+8, rb.capacity)
	}
	need := 8 + len(payload)
	if cap(rb.scratch) < need {
		rb.scratch = make([]byte, need)
	}
	frame := rb.scratch[:need]
	writeU32LE(frame[0:4], uint32(len(payload)))
	writeU32LE(frame[4:8], crcx.SumCRC32(payload))
	copy(frame[8:], payload)

	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	if rb.mode == SyncMmapAtomic {
		for {
			tail := atomic.LoadUint64(rb.tailPtr())
			if rb.head < tail || (rb.head-tail) > rb.capacity {
				return fmt.Errorf("shmipcx: corrupted ring cursors (head=%d tail=%d cap=%d)", rb.head, tail, rb.capacity)
			}
			free := rb.capacity - (rb.head - tail)
			if free >= uint64(need) {
				rb.memWrite(rb.head, frame)
				rb.head += uint64(need)
				atomic.StoreUint64(rb.headPtr(), rb.head)
				return nil
			}
			if !time.Now().Before(deadline) {
				return errors.New("shmipcx: producer timed out waiting for ring space")
			}
			time.Sleep(50 * time.Microsecond)
		}
	}

	// file-lock mode
	var hdr [HeaderSize]byte
	for {
		if err := lockFileEx(rb.file); err != nil {
			return err
		}
		if err := preadAll(rb.file, hdr[:], 0); err != nil {
			_ = unlockFileEx(rb.file)
			return err
		}
		head := readU64LE(hdr[24:32])
		tail := readU64LE(hdr[32:40])
		if head < tail || (head-tail) > rb.capacity {
			_ = unlockFileEx(rb.file)
			return fmt.Errorf("shmipcx: corrupted ring cursors (head=%d tail=%d cap=%d)", head, tail, rb.capacity)
		}
		if rb.capacity-(head-tail) >= uint64(need) {
			if err := rb.fileWrite(head, frame); err != nil {
				_ = unlockFileEx(rb.file)
				return err
			}
			var hb [8]byte
			writeU64LE(hb[:], head+uint64(need))
			if err := pwriteAll(rb.file, hb[:], 24); err != nil {
				_ = unlockFileEx(rb.file)
				return err
			}
			if err := unlockFileEx(rb.file); err != nil {
				return err
			}
			rb.head = head + uint64(need)
			return nil
		}
		_ = unlockFileEx(rb.file)
		if !time.Now().Before(deadline) {
			return errors.New("shmipcx: file-lock producer timed out waiting for ring space")
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// ReadFrame reads the next CRC-32 verified frame into dst (reusing dst if large enough).
func (rb *RingBuffer) ReadFrame(dst []byte, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	if rb.mode == SyncMmapAtomic {
		var fhdr [8]byte
		for {
			head := atomic.LoadUint64(rb.headPtr())
			if head < rb.tail || (head-rb.tail) > rb.capacity {
				return nil, fmt.Errorf("shmipcx: corrupted ring cursors (head=%d tail=%d cap=%d)", head, rb.tail, rb.capacity)
			}
			if head-rb.tail >= 8 {
				break
			}
			if !time.Now().Before(deadline) {
				return nil, errors.New("shmipcx: consumer timed out waiting for frame header")
			}
			time.Sleep(50 * time.Microsecond)
		}
		rb.memRead(rb.tail, fhdr[:])
		msgLen := readU32LE(fhdr[0:4])
		wantCRC := readU32LE(fhdr[4:8])
		if msgLen == 0 || uint64(msgLen)+8 > rb.capacity {
			return nil, fmt.Errorf("shmipcx: invalid frame length %d", msgLen)
		}
		need := 8 + uint64(msgLen)
		for {
			head := atomic.LoadUint64(rb.headPtr())
			if head < rb.tail || (head-rb.tail) > rb.capacity {
				return nil, fmt.Errorf("shmipcx: corrupted ring cursors (head=%d tail=%d cap=%d)", head, rb.tail, rb.capacity)
			}
			if head-rb.tail >= need {
				break
			}
			if !time.Now().Before(deadline) {
				return nil, errors.New("shmipcx: consumer timed out waiting for frame payload")
			}
			time.Sleep(50 * time.Microsecond)
		}
		if cap(dst) < int(msgLen) {
			dst = make([]byte, int(msgLen))
		}
		payload := dst[:int(msgLen)]
		rb.memRead(rb.tail+8, payload)
		if gotCRC := crcx.SumCRC32(payload); gotCRC != wantCRC {
			return nil, fmt.Errorf("shmipcx: CRC-32 mismatch (got=0x%08x want=0x%08x)", gotCRC, wantCRC)
		}
		rb.tail += need
		atomic.StoreUint64(rb.tailPtr(), rb.tail)
		return payload, nil
	}

	// file-lock mode
	var hdr [HeaderSize]byte
	var fhdr [8]byte
	for {
		if err := lockFileEx(rb.file); err != nil {
			return nil, err
		}
		if err := preadAll(rb.file, hdr[:], 0); err != nil {
			_ = unlockFileEx(rb.file)
			return nil, err
		}
		head := readU64LE(hdr[24:32])
		tail := readU64LE(hdr[32:40])
		if head < tail || (head-tail) > rb.capacity {
			_ = unlockFileEx(rb.file)
			return nil, fmt.Errorf("shmipcx: corrupted ring cursors (head=%d tail=%d cap=%d)", head, tail, rb.capacity)
		}
		if head-tail >= 8 {
			if err := rb.fileRead(tail, fhdr[:]); err != nil {
				_ = unlockFileEx(rb.file)
				return nil, err
			}
			msgLen := readU32LE(fhdr[0:4])
			wantCRC := readU32LE(fhdr[4:8])
			if msgLen == 0 || uint64(msgLen)+8 > rb.capacity {
				_ = unlockFileEx(rb.file)
				return nil, fmt.Errorf("shmipcx: invalid frame length %d", msgLen)
			}
			need := 8 + uint64(msgLen)
			if head-tail >= need {
				if cap(dst) < int(msgLen) {
					dst = make([]byte, int(msgLen))
				}
				payload := dst[:int(msgLen)]
				if err := rb.fileRead(tail+8, payload); err != nil {
					_ = unlockFileEx(rb.file)
					return nil, err
				}
				if gotCRC := crcx.SumCRC32(payload); gotCRC != wantCRC {
					_ = unlockFileEx(rb.file)
					return nil, fmt.Errorf("shmipcx: CRC-32 mismatch (got=0x%08x want=0x%08x)", gotCRC, wantCRC)
				}
				var tb [8]byte
				writeU64LE(tb[:], tail+need)
				if err := pwriteAll(rb.file, tb[:], 32); err != nil {
					_ = unlockFileEx(rb.file)
					return nil, err
				}
				if err := unlockFileEx(rb.file); err != nil {
					return nil, err
				}
				rb.tail = tail + need
				return payload, nil
			}
		}
		_ = unlockFileEx(rb.file)
		if !time.Now().Before(deadline) {
			return nil, errors.New("shmipcx: file-lock consumer timed out waiting for data")
		}
		time.Sleep(100 * time.Microsecond)
	}
}

func (rb *RingBuffer) memWrite(cursor uint64, src []byte) {
	pos := cursor % rb.capacity
	dataBase := rb.mem[HeaderSize:]
	first := int(rb.capacity - pos)
	if first >= len(src) {
		copy(dataBase[pos:], src)
		return
	}
	copy(dataBase[pos:], src[:first])
	copy(dataBase[0:], src[first:])
}

func (rb *RingBuffer) memRead(cursor uint64, dst []byte) {
	pos := cursor % rb.capacity
	dataBase := rb.mem[HeaderSize:]
	first := int(rb.capacity - pos)
	if first >= len(dst) {
		copy(dst, dataBase[pos:pos+uint64(len(dst))])
		return
	}
	copy(dst[:first], dataBase[pos:pos+uint64(first)])
	copy(dst[first:], dataBase[:len(dst)-first])
}

func (rb *RingBuffer) fileWrite(cursor uint64, src []byte) error {
	pos := cursor % rb.capacity
	first := int(rb.capacity - pos)
	if first >= len(src) {
		return pwriteAll(rb.file, src, int64(HeaderSize+pos))
	}
	if err := pwriteAll(rb.file, src[:first], int64(HeaderSize+pos)); err != nil {
		return err
	}
	return pwriteAll(rb.file, src[first:], HeaderSize)
}

func (rb *RingBuffer) fileRead(cursor uint64, dst []byte) error {
	pos := cursor % rb.capacity
	first := int(rb.capacity - pos)
	if first >= len(dst) {
		return preadAll(rb.file, dst, int64(HeaderSize+pos))
	}
	if err := preadAll(rb.file, dst[:first], int64(HeaderSize+pos)); err != nil {
		return err
	}
	return preadAll(rb.file, dst[first:], HeaderSize)
}

func preadAll(f *os.File, buf []byte, off int64) error {
	done := 0
	for done < len(buf) {
		n, err := f.ReadAt(buf[done:], off+int64(done))
		done += n
		if err != nil {
			if done == len(buf) {
				return nil
			}
			return err
		}
	}
	return nil
}

func pwriteAll(f *os.File, buf []byte, off int64) error {
	done := 0
	for done < len(buf) {
		n, err := f.WriteAt(buf[done:], off+int64(done))
		done += n
		if err != nil {
			return err
		}
	}
	return nil
}

func splitMix64Next(st *uint64) uint64 {
	*st += 0x9e3779b97f4a7c15
	z := *st
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// FillSeededPayload fills buf with deterministic SplitMix64 bytes matching count/seed.
func FillSeededPayload(seed, idx uint64, buf []byte) int {
	st := seed ^ (idx * 0x9e3779b97f4a7c15) ^ 0x517cc1b727220a95
	// Lengths in [17, 2048] (avg ~1032B -> 50,000 frames ~ 51.6 MiB)
	plen := 17 + int(splitMix64Next(&st)%2032)
	if plen > len(buf) {
		plen = len(buf)
	}
	i := 0
	for i < plen {
		v := splitMix64Next(&st)
		for j := 0; j < 8 && i < plen; j++ {
			buf[i] = byte(v >> (j * 8))
			i++
		}
	}
	return plen
}

// ProduceSeeded writes count deterministic frames to path and returns their cumulative SHA-256 hex digest.
func ProduceSeeded(path string, mode SyncMode, count, seed uint64, timeout time.Duration) (string, error) {
	rb, err := Create(path, mode)
	if err != nil {
		return "", err
	}
	defer rb.Close()

	h := newSHA256()
	pbuf := make([]byte, 2048)
	for idx := uint64(0); idx < count; idx++ {
		plen := FillSeededPayload(seed, idx, pbuf)
		if err := rb.WriteFrame(pbuf[:plen], timeout); err != nil {
			return "", err
		}
		h.Write(pbuf[:plen])
	}
	return h.SumHex(), nil
}

// ConsumeAndVerify reads count frames from path, verifies CRC-32 on each, and returns cumulative SHA-256 hex digest.
func ConsumeAndVerify(path string, mode SyncMode, count uint64, timeout time.Duration) (string, error) {
	rb, err := Open(path, mode, timeout)
	if err != nil {
		return "", err
	}
	defer rb.Close()

	h := newSHA256()
	pbuf := make([]byte, 65536)
	for idx := uint64(0); idx < count; idx++ {
		frame, err := rb.ReadFrame(pbuf, timeout)
		if err != nil {
			return "", err
		}
		if cap(frame) > cap(pbuf) {
			pbuf = frame[:cap(frame)]
		}
		h.Write(frame)
	}
	return h.SumHex(), nil
}
