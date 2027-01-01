package gitx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

const (
	packObjOFSDelta = 6
	packObjREFDelta = 7
)

type idxEntry struct {
	oid    OID
	crc32  uint32
	offset uint64
}

// PackIndexPair wraps an open Packfile v2 (.pack) and Index v2 (.idx).
type PackIndexPair struct {
	packPath   string
	idxPath    string
	packFile   *os.File
	packSize   int64
	fanout     [256]uint32
	entries    []idxEntry
	sortedOffs []uint64
	offToIdx   *mapx.Map[uint64, int]
}

func u64Hash(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	return k
}
func u64Eq(a, b uint64) bool { return a == b }

// OpenPackIndexPair opens and validates a Packfile v2 (.pack + .idx).
func OpenPackIndexPair(packPath, idxPath string) (*PackIndexPair, error) {
	idxRaw, err := os.ReadFile(idxPath)
	if err != nil {
		return nil, err
	}
	if len(idxRaw) < 8+256*4+40 || string(idxRaw[0:4]) != "\xfftOc" {
		return nil, errors.New("gitx: invalid pack index magic")
	}
	if cborx.ReadBE32(idxRaw[4:8]) != 2 {
		return nil, errors.New("gitx: unsupported pack index version")
	}
	wantIdxSHA := wsx.SHA1Sum(idxRaw[:len(idxRaw)-20])
	if !bytes.Equal(wantIdxSHA[:], idxRaw[len(idxRaw)-20:]) {
		return nil, errors.New("gitx: idx trailing SHA-1 mismatch")
	}

	var fanout [256]uint32
	prevF := uint32(0)
	for i := 0; i < 256; i++ {
		v := cborx.ReadBE32(idxRaw[8+i*4 : 12+i*4])
		if v < prevF {
			return nil, errors.New("gitx: non-monotonic idx fanout table")
		}
		fanout[i] = v
		prevF = v
	}
	n := int(fanout[255])
	oidOff := 8 + 256*4
	crcOff := oidOff + n*20
	off32Off := crcOff + n*4
	off64Off := off32Off + n*4
	if off64Off+40 > len(idxRaw) {
		return nil, errors.New("gitx: truncated idx body")
	}

	entries := make([]idxEntry, n)
	sortedOffs := make([]uint64, n)
	offToIdx := mapx.New[uint64, int](u64Hash, u64Eq)

	for i := 0; i < n; i++ {
		copy(entries[i].oid[:], idxRaw[oidOff+i*20:oidOff+(i+1)*20])
		if i > 0 && bytes.Compare(entries[i-1].oid[:], entries[i].oid[:]) >= 0 {
			return nil, errors.New("gitx: unsorted OIDs in idx")
		}
		entries[i].crc32 = cborx.ReadBE32(idxRaw[crcOff+i*4 : crcOff+(i+1)*4])
		o32 := cborx.ReadBE32(idxRaw[off32Off+i*4 : off32Off+(i+1)*4])
		if (o32 & 0x80000000) != 0 {
			idx64 := int(o32 & 0x7FFFFFFF)
			p64 := off64Off + idx64*8
			if p64+8 > len(idxRaw)-40 {
				return nil, errors.New("gitx: invalid 64-bit offset index in idx")
			}
			entries[i].offset = cborx.ReadBE64(idxRaw[p64 : p64+8])
		} else {
			entries[i].offset = uint64(o32)
		}
		sortedOffs[i] = entries[i].offset
		offToIdx.Put(entries[i].offset, i)
	}
	sortx.SortStable(sortedOffs, func(a, b uint64) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})

	pf, err := os.Open(packPath)
	if err != nil {
		return nil, err
	}
	st, err := pf.Stat()
	if err != nil || st.Size() < 32 {
		_ = pf.Close()
		return nil, errors.New("gitx: invalid pack file")
	}
	var pHdr [12]byte
	if _, err := pf.ReadAt(pHdr[:], 0); err != nil || string(pHdr[0:4]) != "PACK" || cborx.ReadBE32(pHdr[4:8]) != 2 {
		_ = pf.Close()
		return nil, errors.New("gitx: invalid PACK header")
	}
	if int(cborx.ReadBE32(pHdr[8:12])) != n {
		_ = pf.Close()
		return nil, errors.New("gitx: pack object count != idx count")
	}
	var packTrailer [20]byte
	if _, err := pf.ReadAt(packTrailer[:], st.Size()-20); err != nil {
		_ = pf.Close()
		return nil, err
	}
	if !bytes.Equal(packTrailer[:], idxRaw[len(idxRaw)-40:len(idxRaw)-20]) {
		_ = pf.Close()
		return nil, errors.New("gitx: idx pack-checksum does not match pack trailer")
	}

	return &PackIndexPair{
		packPath:   packPath,
		idxPath:    idxPath,
		packFile:   pf,
		packSize:   st.Size(),
		fanout:     fanout,
		entries:    entries,
		sortedOffs: sortedOffs,
		offToIdx:   offToIdx,
	}, nil
}

func (p *PackIndexPair) Close() {
	if p.packFile != nil {
		_ = p.packFile.Close()
		p.packFile = nil
	}
}

func (p *PackIndexPair) lookupOID(oid OID) (int, bool) {
	b0 := oid[0]
	lo := 0
	if b0 > 0 {
		lo = int(p.fanout[b0-1])
	}
	hi := int(p.fanout[b0])
	for lo < hi {
		mid := lo + (hi-lo)/2
		c := bytes.Compare(p.entries[mid].oid[:], oid[:])
		if c == 0 {
			return mid, true
		}
		if c < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return -1, false
}

func (p *PackIndexPair) nextOffset(off uint64) uint64 {
	lo, hi := 0, len(p.sortedOffs)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if p.sortedOffs[mid] <= off {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(p.sortedOffs) {
		return p.sortedOffs[lo]
	}
	return uint64(p.packSize - 20)
}

func (p *PackIndexPair) ReadByOID(oid OID) (ObjectType, []byte, bool, error) {
	idx, ok := p.lookupOID(oid)
	if !ok {
		return 0, nil, false, nil
	}
	typ, data, err := p.readAtOffset(p.entries[idx].offset)
	if err != nil {
		return 0, nil, true, err
	}
	if HashObject(typ, data) != oid {
		return 0, nil, true, errors.New("gitx: reconstructed pack object SHA-1 mismatch")
	}
	return typ, data, true, nil
}

func (p *PackIndexPair) readEntryAt(off uint64) (rawType uint8, payload []byte, negOfs uint64, refOID OID, rawLen int, crc uint32, err error) {
	endOff := p.nextOffset(off)
	if endOff <= off || int64(endOff) > p.packSize-20 {
		return 0, nil, 0, refOID, 0, 0, errors.New("gitx: invalid pack entry offset bounds")
	}
	entryBytes := make([]byte, endOff-off)
	if _, err := p.packFile.ReadAt(entryBytes, int64(off)); err != nil {
		return 0, nil, 0, refOID, 0, 0, err
	}
	crc = crcx.SumCRC32(entryBytes)

	pos := 0
	if pos >= len(entryBytes) {
		return 0, nil, 0, refOID, 0, 0, errors.New("gitx: truncated pack entry")
	}
	c := entryBytes[pos]
	pos++
	rawType = (c >> 4) & 0x07
	size := uint64(c & 0x0F)
	shift := uint(4)
	for (c & 0x80) != 0 {
		if pos >= len(entryBytes) {
			return 0, nil, 0, refOID, 0, 0, errors.New("gitx: truncated pack entry size")
		}
		c = entryBytes[pos]
		pos++
		size |= uint64(c&0x7F) << shift
		shift += 7
	}

	if rawType == packObjOFSDelta {
		if pos >= len(entryBytes) {
			return 0, nil, 0, refOID, 0, 0, errors.New("gitx: truncated OFS_DELTA offset")
		}
		b := entryBytes[pos]
		pos++
		negOfs = uint64(b & 0x7F)
		for (b & 0x80) != 0 {
			if pos >= len(entryBytes) {
				return 0, nil, 0, refOID, 0, 0, errors.New("gitx: truncated OFS_DELTA offset cont")
			}
			b = entryBytes[pos]
			pos++
			negOfs = ((negOfs + 1) << 7) | uint64(b&0x7F)
		}
	} else if rawType == packObjREFDelta {
		if pos+20 > len(entryBytes) {
			return 0, nil, 0, refOID, 0, 0, errors.New("gitx: truncated REF_DELTA base OID")
		}
		copy(refOID[:], entryBytes[pos:pos+20])
		pos += 20
	}

	payload, err = decompressZlib(entryBytes[pos:])
	if err != nil {
		return 0, nil, 0, refOID, 0, 0, err
	}
	if uint64(len(payload)) != size {
		return 0, nil, 0, refOID, 0, 0, errors.New("gitx: pack entry decompressed size mismatch")
	}
	return rawType, payload, negOfs, refOID, len(entryBytes), crc, nil
}

// readAtOffset reconstructs any object (including 50+ layer OBJ_OFS_DELTA / OBJ_REF_DELTA chains) STRICTLY ITERATIVELY.
func (p *PackIndexPair) readAtOffset(off uint64) (ObjectType, []byte, error) {
	var chain [][]byte
	curOff := off
	var baseType ObjectType
	var buf []byte

	for steps := 0; steps < 4096; steps++ {
		rawType, rawStream, negOfs, refOID, _, _, err := p.readEntryAt(curOff)
		if err != nil {
			return 0, nil, err
		}
		switch ObjectType(rawType) {
		case ObjCommit, ObjTree, ObjBlob, ObjTag:
			baseType = ObjectType(rawType)
			buf = rawStream
			goto replay
		default:
			if rawType == packObjOFSDelta {
				if negOfs == 0 || negOfs > curOff {
					return 0, nil, errors.New("gitx: invalid OFS_DELTA negative offset")
				}
				chain = append(chain, rawStream)
				curOff = curOff - negOfs
			} else if rawType == packObjREFDelta {
				bIdx, ok := p.lookupOID(refOID)
				if !ok {
					return 0, nil, errors.New("gitx: REF_DELTA base not in pack: " + refOID.Hex())
				}
				chain = append(chain, rawStream)
				curOff = p.entries[bIdx].offset
			} else {
				return 0, nil, errors.New("gitx: invalid pack object type")
			}
		}
	}
	return 0, nil, errors.New("gitx: delta chain exceeded maximum depth")

replay:
	for i := len(chain) - 1; i >= 0; i-- {
		var err error
		buf, err = ApplyDelta(buf, chain[i])
		if err != nil {
			return 0, nil, err
		}
	}
	return baseType, buf, nil
}

// ApplyDelta applies a Git binary delta stream (COPY/INSERT opcodes) onto base.
func ApplyDelta(base, delta []byte) ([]byte, error) {
	srcLen, p, err := bitpackx.DecodeULEB64(delta, 0)
	if err != nil {
		return nil, err
	}
	dstLen, p, err := bitpackx.DecodeULEB64(delta, p)
	if err != nil {
		return nil, err
	}
	if srcLen != uint64(len(base)) {
		return nil, errors.New("gitx: delta source size mismatch")
	}
	out := make([]byte, dstLen)
	outPos := 0
	for p < len(delta) {
		cmd := delta[p]
		p++
		if (cmd & 0x80) != 0 {
			var off, sz uint64
			if (cmd & 0x01) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy offset")
				}
				off |= uint64(delta[p])
				p++
			}
			if (cmd & 0x02) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy offset")
				}
				off |= uint64(delta[p]) << 8
				p++
			}
			if (cmd & 0x04) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy offset")
				}
				off |= uint64(delta[p]) << 16
				p++
			}
			if (cmd & 0x08) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy offset")
				}
				off |= uint64(delta[p]) << 24
				p++
			}
			if (cmd & 0x10) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy size")
				}
				sz |= uint64(delta[p])
				p++
			}
			if (cmd & 0x20) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy size")
				}
				sz |= uint64(delta[p]) << 8
				p++
			}
			if (cmd & 0x40) != 0 {
				if p >= len(delta) {
					return nil, errors.New("gitx: truncated delta copy size")
				}
				sz |= uint64(delta[p]) << 16
				p++
			}
			if sz == 0 {
				sz = 0x10000
			}
			if off+sz > uint64(len(base)) || uint64(outPos)+sz > dstLen {
				return nil, errors.New("gitx: delta copy out of bounds")
			}
			copy(out[outPos:], base[off:off+sz])
			outPos += int(sz)
		} else if cmd > 0 {
			sz := int(cmd)
			if p+sz > len(delta) || outPos+sz > int(dstLen) {
				return nil, errors.New("gitx: delta insert out of bounds")
			}
			copy(out[outPos:], delta[p:p+sz])
			p += sz
			outPos += sz
		} else {
			return nil, errors.New("gitx: invalid delta opcode 0x00")
		}
	}
	if uint64(outPos) != dstLen {
		return nil, errors.New("gitx: delta output size mismatch")
	}
	return out, nil
}

// BuildDelta encodes a compact Git binary delta stream transforming base -> target.
func BuildDelta(base, target []byte) []byte {
	var out []byte
	out = bitpackx.EncodeULEB128(out, uint64(len(base)))
	out = bitpackx.EncodeULEB128(out, uint64(len(target)))

	const win = 16
	idxMap := mapx.New[uint64, int](u64Hash, u64Eq)
	hash16 := func(b []byte) uint64 {
		var h uint64 = 14695981039346656037
		for i := 0; i < win; i++ {
			h ^= uint64(b[i])
			h *= 1099511628211
		}
		return h
	}
	if len(base) >= win {
		step := 1
		if len(base) > 256*1024 {
			step = 4
		}
		for i := 0; i+win <= len(base); i += step {
			h := hash16(base[i:])
			if !idxMap.Has(h) {
				idxMap.Put(h, i)
			}
		}
	}

	var lit []byte
	flushLit := func() {
		for len(lit) > 0 {
			chunk := len(lit)
			if chunk > 127 {
				chunk = 127
			}
			out = append(out, byte(chunk))
			out = append(out, lit[:chunk]...)
			lit = lit[chunk:]
		}
	}

	pos := 0
	for pos < len(target) {
		bestOff := -1
		bestLen := 0
		if pos+win <= len(target) && len(base) >= win {
			h := hash16(target[pos:])
			if cand, ok := idxMap.Get(h); ok {
				maxL := len(target) - pos
				if len(base)-cand < maxL {
					maxL = len(base) - cand
				}
				if maxL > 0x10000 {
					maxL = 0x10000
				}
				l := 0
				for l < maxL && base[cand+l] == target[pos+l] {
					l++
				}
				if l >= win {
					bestOff = cand
					bestLen = l
				}
			}
		}
		if bestLen >= win {
			flushLit()
			cmd := byte(0x80)
			var arg [7]byte
			ai := 0
			off := uint32(bestOff)
			sz := uint32(bestLen)
			if off&0xFF != 0 {
				cmd |= 0x01
				arg[ai] = byte(off)
				ai++
			}
			if (off>>8)&0xFF != 0 {
				cmd |= 0x02
				arg[ai] = byte(off >> 8)
				ai++
			}
			if (off>>16)&0xFF != 0 {
				cmd |= 0x04
				arg[ai] = byte(off >> 16)
				ai++
			}
			if (off>>24)&0xFF != 0 {
				cmd |= 0x08
				arg[ai] = byte(off >> 24)
				ai++
			}
			if sz != 0x10000 {
				if sz&0xFF != 0 {
					cmd |= 0x10
					arg[ai] = byte(sz)
					ai++
				}
				if (sz>>8)&0xFF != 0 {
					cmd |= 0x20
					arg[ai] = byte(sz >> 8)
					ai++
				}
				if (sz>>16)&0xFF != 0 {
					cmd |= 0x40
					arg[ai] = byte(sz >> 16)
					ai++
				}
			}
			out = append(out, cmd)
			out = append(out, arg[:ai]...)
			pos += bestLen
		} else {
			lit = append(lit, target[pos])
			pos++
			if len(lit) == 127 {
				flushLit()
			}
		}
	}
	flushLit()
	return out
}

// VerifyPack verifies a .pack/.idx pair: SHA-1 trailers, fanout order, CRC-32 per entry, and reconstructs every object.
func VerifyPack(path string) (int, error) {
	var packPath, idxPath string
	if strings.HasSuffix(path, ".idx") {
		idxPath = path
		packPath = strings.TrimSuffix(path, ".idx") + ".pack"
	} else if strings.HasSuffix(path, ".pack") {
		packPath = path
		idxPath = strings.TrimSuffix(path, ".pack") + ".idx"
	} else {
		return 0, errors.New("gitx: verify-pack expects .pack or .idx file")
	}

	pf, err := os.Open(packPath)
	if err != nil {
		return 0, err
	}
	st, err := pf.Stat()
	if err != nil || st.Size() < 32 {
		_ = pf.Close()
		return 0, errors.New("gitx: invalid pack file")
	}
	packDataLen := st.Size() - 20
	packBytes := make([]byte, st.Size())
	if _, err := io.ReadFull(pf, packBytes); err != nil {
		_ = pf.Close()
		return 0, err
	}
	_ = pf.Close()
	wantPackSHA := wsx.SHA1Sum(packBytes[:packDataLen])
	if !bytes.Equal(wantPackSHA[:], packBytes[packDataLen:]) {
		return 0, errors.New("gitx: pack trailing SHA-1 mismatch")
	}

	pair, err := OpenPackIndexPair(packPath, idxPath)
	if err != nil {
		return 0, err
	}
	defer pair.Close()

	for _, ent := range pair.entries {
		_, _, _, _, _, crc, err := pair.readEntryAt(ent.offset)
		if err != nil {
			return 0, err
		}
		if crc != ent.crc32 {
			return 0, errors.New("gitx: pack entry CRC-32 mismatch for " + ent.oid.Hex())
		}
		typ, body, err := pair.readAtOffset(ent.offset)
		if err != nil {
			return 0, err
		}
		if HashObject(typ, body) != ent.oid {
			return 0, errors.New("gitx: reconstructed OID mismatch in pack")
		}
	}
	return len(pair.entries), nil
}

type PackObjectInput struct {
	OID  OID
	Type ObjectType
	Data []byte
}

func encodePackEntryHeader(typ uint8, size uint64) []byte {
	var hdr []byte
	c := (typ << 4) | byte(size&0x0F)
	size >>= 4
	if size > 0 {
		c |= 0x80
	}
	hdr = append(hdr, c)
	for size > 0 {
		b := byte(size & 0x7F)
		size >>= 7
		if size > 0 {
			b |= 0x80
		}
		hdr = append(hdr, b)
	}
	return hdr
}

func encodeOFSDeltaOffset(negOff uint64) []byte {
	var buf [16]byte
	pos := len(buf) - 1
	buf[pos] = byte(negOff & 0x7F)
	negOff >>= 7
	for negOff > 0 {
		negOff--
		pos--
		buf[pos] = 0x80 | byte(negOff&0x7F)
		negOff >>= 7
	}
	return buf[pos:]
}

// WritePackfile writes objects as a Packfile v2 (.pack + .idx) using OBJ_OFS_DELTA chains on blobs.
func WritePackfile(packDir string, objs []PackObjectInput) (packPath, idxPath string, err error) {
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		return "", "", err
	}
	sorted := make([]PackObjectInput, len(objs))
	copy(sorted, objs)
	sortx.SortStable(sorted, func(a, b PackObjectInput) int {
		if a.Type != b.Type {
			if a.Type < b.Type {
				return -1
			}
			return 1
		}
		if len(a.Data) != len(b.Data) {
			if len(a.Data) < len(b.Data) {
				return -1
			}
			return 1
		}
		return bytes.Compare(a.OID[:], b.OID[:])
	})

	var packBuf []byte
	packBuf = append(packBuf, "PACK"...)
	packBuf = cborx.AppendBE32(packBuf, 2)
	packBuf = cborx.AppendBE32(packBuf, uint32(len(sorted)))

	type writtenObj struct {
		oid    OID
		offset uint64
		crc32  uint32
	}
	written := make([]writtenObj, 0, len(sorted))
	chainLen := 0

	for i, obj := range sorted {
		off := uint64(len(packBuf))
		var entryRaw []byte
		useDelta := false
		if i > 0 && chainLen < 50 && obj.Type == ObjBlob && sorted[i-1].Type == ObjBlob && len(sorted[i-1].Data) >= 32 && len(obj.Data) >= 32 {
			delta := BuildDelta(sorted[i-1].Data, obj.Data)
			if len(delta)+16 < len(obj.Data) {
				compDelta, cerr := compressZlib(delta)
				if cerr == nil {
					negOff := off - written[i-1].offset
					entryRaw = append(entryRaw, encodePackEntryHeader(packObjOFSDelta, uint64(len(delta)))...)
					entryRaw = append(entryRaw, encodeOFSDeltaOffset(negOff)...)
					entryRaw = append(entryRaw, compDelta...)
					useDelta = true
					chainLen++
				}
			}
		}
		if !useDelta {
			chainLen = 0
			comp, cerr := compressZlib(obj.Data)
			if cerr != nil {
				return "", "", cerr
			}
			entryRaw = append(entryRaw, encodePackEntryHeader(uint8(obj.Type), uint64(len(obj.Data)))...)
			entryRaw = append(entryRaw, comp...)
		}
		crc := crcx.SumCRC32(entryRaw)
		packBuf = append(packBuf, entryRaw...)
		written = append(written, writtenObj{oid: obj.OID, offset: off, crc32: crc})
	}

	packSHA := wsx.SHA1Sum(packBuf)
	packBuf = append(packBuf, packSHA[:]...)

	idxEntries := make([]idxEntry, len(written))
	for i, w := range written {
		idxEntries[i] = idxEntry{oid: w.oid, crc32: w.crc32, offset: w.offset}
	}
	sortx.SortStable(idxEntries, func(a, b idxEntry) int {
		return bytes.Compare(a.oid[:], b.oid[:])
	})

	var idxBuf []byte
	idxBuf = append(idxBuf, "\xfftOc"...)
	idxBuf = cborx.AppendBE32(idxBuf, 2)
	var fanout [256]uint32
	for _, ie := range idxEntries {
		fanout[ie.oid[0]]++
	}
	var running uint32
	for i := 0; i < 256; i++ {
		running += fanout[i]
		idxBuf = cborx.AppendBE32(idxBuf, running)
	}
	for _, ie := range idxEntries {
		idxBuf = append(idxBuf, ie.oid[:]...)
	}
	for _, ie := range idxEntries {
		idxBuf = cborx.AppendBE32(idxBuf, ie.crc32)
	}
	for _, ie := range idxEntries {
		idxBuf = cborx.AppendBE32(idxBuf, uint32(ie.offset))
	}
	idxBuf = append(idxBuf, packSHA[:]...)
	idxSHA := wsx.SHA1Sum(idxBuf)
	idxBuf = append(idxBuf, idxSHA[:]...)

	// Compute standard Git pack name: SHA-1 of sorted 20-byte OIDs
	var oidConcat []byte
	for _, ie := range idxEntries {
		oidConcat = append(oidConcat, ie.oid[:]...)
	}
	nameSHA := wsx.SHA1Sum(oidConcat)
	nameHex := OID(nameSHA).Hex()
	packPath = filepath.Join(packDir, "pack-"+nameHex+".pack")
	idxPath = filepath.Join(packDir, "pack-"+nameHex+".idx")

	pTmp := packPath + ".tmp"
	if err := os.WriteFile(pTmp, packBuf, 0o444); err != nil {
		return "", "", err
	}
	if err := os.Rename(pTmp, packPath); err != nil {
		_ = os.Remove(pTmp)
		return "", "", err
	}
	iTmp := idxPath + ".tmp"
	if err := os.WriteFile(iTmp, idxBuf, 0o444); err != nil {
		return "", "", err
	}
	if err := os.Rename(iTmp, idxPath); err != nil {
		_ = os.Remove(iTmp)
		return "", "", err
	}
	_ = coreio.CompareStrings("", "")
	return packPath, idxPath, nil
}
