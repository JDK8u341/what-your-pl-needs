package deflatex

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
)

const (
	winSize = 32768
	winMask = winSize - 1
)

var (
	// RFC 1951 §3.2.5 length symbols 257..285
	lenBase  = [29]uint16{3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258}
	lenExtra = [29]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0}

	// RFC 1951 §3.2.5 distance symbols 0..29
	distBase  = [30]uint16{1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577}
	distExtra = [30]uint8{0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13}

	// RFC 1951 §3.2.7 code-length alphabet order
	clOrder = [19]uint8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}

	fixedLitLens   [288]uint8
	fixedDistLens  [32]uint8
	fixedLitCodes  []uint32
	fixedDistCodes []uint32
	fixedLitDec    *bitpackx.HuffmanDecoder
	fixedDistDec   *bitpackx.HuffmanDecoder
)

func init() {
	// Keep explicit DAG references to #12 clispec and #21 binx.
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower

	for i := 0; i <= 143; i++ {
		fixedLitLens[i] = 8
	}
	for i := 144; i <= 255; i++ {
		fixedLitLens[i] = 9
	}
	for i := 256; i <= 279; i++ {
		fixedLitLens[i] = 7
	}
	for i := 280; i <= 287; i++ {
		fixedLitLens[i] = 8
	}
	for i := 0; i < 32; i++ {
		fixedDistLens[i] = 5
	}
	fixedLitCodes, _ = bitpackx.BuildCanonicalCodes(fixedLitLens[:], 15)
	fixedDistCodes, _ = bitpackx.BuildCanonicalCodes(fixedDistLens[:], 15)
	fixedLitDec, _ = bitpackx.NewHuffmanDecoder(fixedLitLens[:], 15)
	fixedDistDec, _ = bitpackx.NewHuffmanDecoder(fixedDistLens[:], 15)
}

// ---------- Streaming RFC 1951 DEFLATE Decompressor ----------

type outSink struct {
	bw        *coreio.BufWriter
	crc       *crcx.CRC32
	adler     *crcx.Adler32
	maxOutput uint64
	emitted   uint64
	win       [winSize]byte
	wpos      int
	outBuf    [16 * 1024]byte
	outLen    int
}

func (s *outSink) flushBuf() error {
	if s.outLen == 0 {
		return nil
	}
	chunk := s.outBuf[:s.outLen]
	if s.crc != nil {
		s.crc.Update(chunk)
	}
	if s.adler != nil {
		s.adler.Update(chunk)
	}
	if err := s.bw.WriteBytes(chunk); err != nil {
		return err
	}
	s.outLen = 0
	return nil
}

func (s *outSink) emitByte(b byte) error {
	if s.maxOutput > 0 && s.emitted >= s.maxOutput {
		return errors.New("deflatex: decompression output exceeded --max-output limit")
	}
	s.win[s.wpos] = b
	s.wpos = (s.wpos + 1) & winMask
	s.emitted++
	s.outBuf[s.outLen] = b
	s.outLen++
	if s.outLen == len(s.outBuf) {
		return s.flushBuf()
	}
	return nil
}

func (s *outSink) copyMatch(dist, length int, memberEmitted uint64) error {
	if dist <= 0 || dist > winSize || uint64(dist) > memberEmitted {
		return errors.New("deflatex: back-reference distance exceeds history")
	}
	for i := 0; i < length; i++ {
		b := s.win[(s.wpos-dist)&winMask]
		if err := s.emitByte(b); err != nil {
			return err
		}
	}
	return nil
}

func decodeDynamicTrees(lr *bitpackx.LSBReader) (*bitpackx.HuffmanDecoder, *bitpackx.HuffmanDecoder, error) {
	hlitBits, err := lr.ReadBits(5)
	if err != nil {
		return nil, nil, err
	}
	hdistBits, err := lr.ReadBits(5)
	if err != nil {
		return nil, nil, err
	}
	hclenBits, err := lr.ReadBits(4)
	if err != nil {
		return nil, nil, err
	}
	hlit := int(hlitBits) + 257
	hdist := int(hdistBits) + 1
	hclen := int(hclenBits) + 4
	if hlit > 286 || hdist > 32 {
		return nil, nil, errors.New("deflatex: invalid HLIT/HDIST count")
	}

	var clLens [19]uint8
	for i := 0; i < hclen; i++ {
		v, rerr := lr.ReadBits(3)
		if rerr != nil {
			return nil, nil, rerr
		}
		clLens[clOrder[i]] = uint8(v)
	}
	clDec, err := bitpackx.NewHuffmanDecoder(clLens[:], 7)
	if err != nil {
		return nil, nil, err
	}

	total := hlit + hdist
	allLens := make([]uint8, total)
	for i := 0; i < total; {
		sym, derr := clDec.DecodeLSB(lr)
		if derr != nil {
			return nil, nil, derr
		}
		switch {
		case sym <= 15:
			allLens[i] = uint8(sym)
			i++
		case sym == 16:
			if i == 0 {
				return nil, nil, errors.New("deflatex: RLE symbol 16 with no previous code length")
			}
			extra, rerr := lr.ReadBits(2)
			if rerr != nil {
				return nil, nil, rerr
			}
			rep := int(extra) + 3
			if i+rep > total {
				return nil, nil, errors.New("deflatex: RLE code length overrun")
			}
			prev := allLens[i-1]
			for k := 0; k < rep; k++ {
				allLens[i] = prev
				i++
			}
		case sym == 17:
			extra, rerr := lr.ReadBits(3)
			if rerr != nil {
				return nil, nil, rerr
			}
			rep := int(extra) + 3
			if i+rep > total {
				return nil, nil, errors.New("deflatex: RLE zero overrun")
			}
			i += rep
		case sym == 18:
			extra, rerr := lr.ReadBits(7)
			if rerr != nil {
				return nil, nil, rerr
			}
			rep := int(extra) + 11
			if i+rep > total {
				return nil, nil, errors.New("deflatex: RLE long-zero overrun")
			}
			i += rep
		default:
			return nil, nil, errors.New("deflatex: invalid code-length symbol")
		}
	}

	if allLens[256] == 0 {
		return nil, nil, errors.New("deflatex: dynamic block missing EOB symbol 256")
	}
	litDec, err := bitpackx.NewHuffmanDecoder(allLens[:hlit], 15)
	if err != nil {
		return nil, nil, err
	}
	var distDec *bitpackx.HuffmanDecoder
	hasDist := false
	for _, L := range allLens[hlit:] {
		if L > 0 {
			hasDist = true
			break
		}
	}
	if hasDist {
		distDec, err = bitpackx.NewHuffmanDecoder(allLens[hlit:], 15)
		if err != nil {
			return nil, nil, err
		}
	}
	return litDec, distDec, nil
}

func inflateStream(lr *bitpackx.LSBReader, sink *outSink) (memberBytes uint64, err error) {
	startEmitted := sink.emitted
	var rawChunk [4096]byte

	for {
		bfinal, rerr := lr.ReadBits(1)
		if rerr != nil {
			return 0, errors.New("deflatex: unexpected EOF reading BFINAL")
		}
		btype, rerr := lr.ReadBits(2)
		if rerr != nil {
			return 0, errors.New("deflatex: unexpected EOF reading BTYPE")
		}

		switch btype {
		case 0: // Stored uncompressed block
			lr.AlignByte()
			var lenHdr [4]byte
			if err := lr.ReadAlignedBytes(lenHdr[:]); err != nil {
				return 0, errors.New("deflatex: truncated stored block header")
			}
			blen := uint16(lenHdr[0]) | (uint16(lenHdr[1]) << 8)
			nlen := uint16(lenHdr[2]) | (uint16(lenHdr[3]) << 8)
			if blen != ^nlen {
				return 0, errors.New("deflatex: stored block LEN != ^NLEN")
			}
			rem := int(blen)
			for rem > 0 {
				step := len(rawChunk)
				if rem < step {
					step = rem
				}
				if err := lr.ReadAlignedBytes(rawChunk[:step]); err != nil {
					return 0, errors.New("deflatex: truncated stored block payload")
				}
				for i := 0; i < step; i++ {
					if err := sink.emitByte(rawChunk[i]); err != nil {
						return 0, err
					}
				}
				rem -= step
			}

		case 1, 2: // Fixed or Dynamic Huffman block
			var litDec, distDec *bitpackx.HuffmanDecoder
			if btype == 1 {
				litDec = fixedLitDec
				distDec = fixedDistDec
			} else {
				litDec, distDec, err = decodeDynamicTrees(lr)
				if err != nil {
					return 0, err
				}
			}

			for {
				sym, derr := litDec.DecodeLSB(lr)
				if derr != nil {
					return 0, derr
				}
				if sym < 256 {
					if err := sink.emitByte(byte(sym)); err != nil {
						return 0, err
					}
					continue
				}
				if sym == 256 {
					break
				}
				if sym > 285 {
					return 0, errors.New("deflatex: invalid literal/length symbol > 285")
				}
				li := int(sym) - 257
				length := int(lenBase[li])
				if eb := uint(lenExtra[li]); eb > 0 {
					ev, rerr := lr.ReadBits(eb)
					if rerr != nil {
						return 0, rerr
					}
					length += int(ev)
				}
				if distDec == nil {
					return 0, errors.New("deflatex: back-reference in block with empty distance tree")
				}
				dsym, derr := distDec.DecodeLSB(lr)
				if derr != nil {
					return 0, derr
				}
				if dsym > 29 {
					return 0, errors.New("deflatex: invalid distance symbol > 29")
				}
				dist := int(distBase[dsym])
				if eb := uint(distExtra[dsym]); eb > 0 {
					ev, rerr := lr.ReadBits(eb)
					if rerr != nil {
						return 0, rerr
					}
					dist += int(ev)
				}
				if err := sink.copyMatch(dist, length, sink.emitted-startEmitted); err != nil {
					return 0, err
				}
			}

		default: // btype == 3 reserved
			return 0, errors.New("deflatex: reserved BTYPE=11")
		}

		if bfinal == 1 {
			break
		}
	}

	if err := sink.flushBuf(); err != nil {
		return 0, err
	}
	lr.AlignByte()
	return sink.emitted - startEmitted, nil
}

// DecompressRaw decompresses a raw RFC 1951 DEFLATE stream from br to bw with optional maxOutput cap.
func DecompressRaw(br *coreio.BufReader, bw *coreio.BufWriter, maxOutput uint64) error {
	lr := bitpackx.NewLSBReader(br)
	sink := &outSink{bw: bw, maxOutput: maxOutput}
	if _, err := inflateStream(lr, sink); err != nil {
		return err
	}
	return bw.Flush()
}

// DecompressZlib decompresses an RFC 1950 Zlib stream from br to bw, verifying FCHECK and Adler-32.
func DecompressZlib(br *coreio.BufReader, bw *coreio.BufWriter, maxOutput uint64) error {
	lr := bitpackx.NewLSBReader(br)
	var hdr [2]byte
	if err := lr.ReadAlignedBytes(hdr[:]); err != nil {
		return errors.New("deflatex: truncated zlib header")
	}
	cmf, flg := hdr[0], hdr[1]
	if (cmf & 0x0F) != 8 {
		return errors.New("deflatex: unsupported zlib compression method")
	}
	if (cmf >> 4) > 7 {
		return errors.New("deflatex: invalid zlib window size > 32KB")
	}
	if ((uint16(cmf)<<8)|uint16(flg))%31 != 0 {
		return errors.New("deflatex: invalid zlib FCHECK")
	}
	if (flg & 0x20) != 0 {
		return errors.New("deflatex: zlib preset dictionary FDICT not supported")
	}

	adler := crcx.NewAdler32()
	sink := &outSink{bw: bw, adler: adler, maxOutput: maxOutput}
	if _, err := inflateStream(lr, sink); err != nil {
		return err
	}

	var trailer [4]byte
	if err := lr.ReadAlignedBytes(trailer[:]); err != nil {
		return errors.New("deflatex: truncated zlib Adler-32 trailer")
	}
	wantAdler := (uint32(trailer[0]) << 24) | (uint32(trailer[1]) << 16) | (uint32(trailer[2]) << 8) | uint32(trailer[3])
	if adler.Final() != wantAdler {
		return errors.New("deflatex: zlib Adler-32 checksum mismatch")
	}
	if _, err := lr.PeekAlignedByte(); err != io.EOF {
		return errors.New("deflatex: unexpected trailing bytes after zlib trailer")
	}
	return bw.Flush()
}

// DecompressGzip decompresses one or more concatenated RFC 1952 Gzip members from br to bw.
func DecompressGzip(br *coreio.BufReader, bw *coreio.BufWriter, maxOutput uint64) error {
	lr := bitpackx.NewLSBReader(br)
	sink := &outSink{bw: bw, maxOutput: maxOutput}
	members := 0

	for {
		if members > 0 {
			if _, err := lr.PeekAlignedByte(); err == io.EOF {
				break
			}
		}

		var hdr [10]byte
		if err := lr.ReadAlignedBytes(hdr[:]); err != nil {
			return errors.New("deflatex: truncated gzip header")
		}
		if hdr[0] != 0x1F || hdr[1] != 0x8B {
			return errors.New("deflatex: invalid gzip magic bytes")
		}
		if hdr[2] != 8 {
			return errors.New("deflatex: unsupported gzip compression method")
		}
		flg := hdr[3]
		if (flg & 0xE0) != 0 {
			return errors.New("deflatex: reserved gzip FLG bits set")
		}

		hdrCRC := crcx.NewCRC32()
		hdrCRC.Update(hdr[:])

		if (flg & 0x04) != 0 { // FEXTRA
			var xl [2]byte
			if err := lr.ReadAlignedBytes(xl[:]); err != nil {
				return errors.New("deflatex: truncated gzip FEXTRA length")
			}
			hdrCRC.Update(xl[:])
			xlen := int(xl[0]) | (int(xl[1]) << 8)
			extra := make([]byte, xlen)
			if err := lr.ReadAlignedBytes(extra); err != nil {
				return errors.New("deflatex: truncated gzip FEXTRA payload")
			}
			hdrCRC.Update(extra)
		}
		if (flg & 0x08) != 0 { // FNAME
			for {
				b, err := lr.ReadAlignedByte()
				if err != nil {
					return errors.New("deflatex: unterminated gzip FNAME")
				}
				hdrCRC.Update([]byte{b})
				if b == 0 {
					break
				}
			}
		}
		if (flg & 0x10) != 0 { // FCOMMENT
			for {
				b, err := lr.ReadAlignedByte()
				if err != nil {
					return errors.New("deflatex: unterminated gzip FCOMMENT")
				}
				hdrCRC.Update([]byte{b})
				if b == 0 {
					break
				}
			}
		}
		if (flg & 0x02) != 0 { // FHCRC
			var hc [2]byte
			if err := lr.ReadAlignedBytes(hc[:]); err != nil {
				return errors.New("deflatex: truncated gzip FHCRC")
			}
			wantCRC16 := uint16(hc[0]) | (uint16(hc[1]) << 8)
			if uint16(hdrCRC.Final()&0xFFFF) != wantCRC16 {
				return errors.New("deflatex: gzip FHCRC header checksum mismatch")
			}
		}

		memberCRC := crcx.NewCRC32()
		sink.crc = memberCRC
		sink.wpos = 0
		memberLen, err := inflateStream(lr, sink)
		if err != nil {
			return err
		}

		var trailer [8]byte
		if err := lr.ReadAlignedBytes(trailer[:]); err != nil {
			return errors.New("deflatex: truncated gzip trailer")
		}
		wantCRC := uint32(trailer[0]) | (uint32(trailer[1]) << 8) | (uint32(trailer[2]) << 16) | (uint32(trailer[3]) << 24)
		wantISize := uint32(trailer[4]) | (uint32(trailer[5]) << 8) | (uint32(trailer[6]) << 16) | (uint32(trailer[7]) << 24)
		if memberCRC.Final() != wantCRC {
			return errors.New("deflatex: gzip CRC-32 mismatch")
		}
		if uint32(memberLen&0xFFFFFFFF) != wantISize {
			return errors.New("deflatex: gzip ISIZE mismatch")
		}
		members++
	}

	return bw.Flush()
}

// ---------- Streaming RFC 1951 DEFLATE Compressor (Level 0, 1, 6) ----------

const (
	lzHashBits  = 15
	lzHashSize  = 1 << lzHashBits
	lzHashMask  = lzHashSize - 1
	lzBlockSize = 32768
)

type lzToken struct {
	lit  uint16 // 0..255 literal, or 257..285 length code
	dist uint16 // distance 1..32768 when lit >= 257
	mlen uint16 // actual match length 3..258 when lit >= 257
}

func lengthCodeAndExtra(length int) (sym uint16, extraVal uint32, extraBits uint8) {
	if length == 258 {
		return 285, 0, 0
	}
	for i := 0; i < 28; i++ {
		base := int(lenBase[i])
		span := 1 << lenExtra[i]
		if length >= base && length < base+span {
			return uint16(257 + i), uint32(length - base), lenExtra[i]
		}
	}
	return 285, 0, 0
}

func distCodeAndExtra(dist int) (sym uint16, extraVal uint32, extraBits uint8) {
	for i := 0; i < 30; i++ {
		base := int(distBase[i])
		span := 1 << distExtra[i]
		if dist >= base && dist < base+span {
			return uint16(i), uint32(dist - base), distExtra[i]
		}
	}
	return 29, 0, 13
}

func writeHuffmanCodeLSB(lw *bitpackx.LSBWriter, msbCode uint32, length uint8) error {
	rev := bitpackx.BitReverse(msbCode, uint(length))
	return lw.WriteBits(rev, uint(length))
}

func writeStoredBlock(lw *bitpackx.LSBWriter, data []byte, final bool) error {
	bfinal := uint32(0)
	if final {
		bfinal = 1
	}
	if err := lw.WriteBits(bfinal, 1); err != nil {
		return err
	}
	if err := lw.WriteBits(0, 2); err != nil { // BTYPE=00
		return err
	}
	if err := lw.AlignByte(); err != nil {
		return err
	}
	blen := uint16(len(data))
	nlen := ^blen
	var hdr [4]byte
	hdr[0] = byte(blen)
	hdr[1] = byte(blen >> 8)
	hdr[2] = byte(nlen)
	hdr[3] = byte(nlen >> 8)
	if err := lw.WriteAlignedBytes(hdr[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		return lw.WriteAlignedBytes(data)
	}
	return nil
}

func fixedTokensBitLen(tokens []lzToken) int {
	bits := 3 // BFINAL + BTYPE
	for i := range tokens {
		t := tokens[i]
		if t.lit < 256 {
			bits += int(fixedLitLens[t.lit])
		} else {
			lsym, _, leb := lengthCodeAndExtra(int(t.mlen))
			dsym, _, deb := distCodeAndExtra(int(t.dist))
			bits += int(fixedLitLens[lsym]) + int(leb) + int(fixedDistLens[dsym]) + int(deb)
		}
	}
	bits += int(fixedLitLens[256]) // EOB
	return bits
}

func writeFixedBlock(lw *bitpackx.LSBWriter, tokens []lzToken, final bool) error {
	bfinal := uint32(0)
	if final {
		bfinal = 1
	}
	if err := lw.WriteBits(bfinal, 1); err != nil {
		return err
	}
	if err := lw.WriteBits(1, 2); err != nil { // BTYPE=01
		return err
	}
	for i := range tokens {
		t := tokens[i]
		if t.lit < 256 {
			if err := writeHuffmanCodeLSB(lw, fixedLitCodes[t.lit], fixedLitLens[t.lit]); err != nil {
				return err
			}
		} else {
			lsym, lev, leb := lengthCodeAndExtra(int(t.mlen))
			dsym, dev, deb := distCodeAndExtra(int(t.dist))
			if err := writeHuffmanCodeLSB(lw, fixedLitCodes[lsym], fixedLitLens[lsym]); err != nil {
				return err
			}
			if leb > 0 {
				if err := lw.WriteBits(lev, uint(leb)); err != nil {
					return err
				}
			}
			if err := writeHuffmanCodeLSB(lw, fixedDistCodes[dsym], fixedDistLens[dsym]); err != nil {
				return err
			}
			if deb > 0 {
				if err := lw.WriteBits(dev, uint(deb)); err != nil {
					return err
				}
			}
		}
	}
	return writeHuffmanCodeLSB(lw, fixedLitCodes[256], fixedLitLens[256])
}

type rleItem struct {
	sym   uint8
	extra uint8
	ebits uint8
}

func encodeRLECodeLengthsClean(allLens []uint8) []rleItem {
	var out []rleItem
	n := len(allLens)
	i := 0
	for i < n {
		val := allLens[i]
		run := 1
		for i+run < n && allLens[i+run] == val {
			run++
		}
		i += run
		if val == 0 {
			for run >= 11 {
				take := run
				if take > 138 {
					take = 138
				}
				out = append(out, rleItem{sym: 18, extra: uint8(take - 11), ebits: 7})
				run -= take
			}
			if run >= 3 {
				out = append(out, rleItem{sym: 17, extra: uint8(run - 3), ebits: 3})
				run = 0
			}
			for run > 0 {
				out = append(out, rleItem{sym: 0})
				run--
			}
		} else {
			out = append(out, rleItem{sym: val})
			run--
			for run >= 3 {
				take := run
				if take > 6 {
					take = 6
				}
				out = append(out, rleItem{sym: 16, extra: uint8(take - 3), ebits: 2})
				run -= take
			}
			for run > 0 {
				out = append(out, rleItem{sym: val})
				run--
			}
		}
	}
	return out
}

func writeDynamicOrSmallerBlock(lw *bitpackx.LSBWriter, raw []byte, tokens []lzToken, final bool) error {
	var litFreqs [286]uint64
	var distFreqs [30]uint64
	litFreqs[256] = 1
	hasMatch := false
	for i := range tokens {
		t := tokens[i]
		if t.lit < 256 {
			litFreqs[t.lit]++
		} else {
			hasMatch = true
			lsym, _, _ := lengthCodeAndExtra(int(t.mlen))
			dsym, _, _ := distCodeAndExtra(int(t.dist))
			litFreqs[lsym]++
			distFreqs[dsym]++
		}
	}
	if !hasMatch {
		distFreqs[0] = 1
	}

	litLens := bitpackx.BuildLengthLimitedLengths(litFreqs[:], 15)
	distLens := bitpackx.BuildLengthLimitedLengths(distFreqs[:], 15)
	litCodes, err := bitpackx.BuildCanonicalCodes(litLens, 15)
	if err != nil {
		return err
	}
	distCodes, err := bitpackx.BuildCanonicalCodes(distLens, 15)
	if err != nil {
		return err
	}

	hlit := 286
	for hlit > 257 && litLens[hlit-1] == 0 {
		hlit--
	}
	hdist := 30
	for hdist > 1 && distLens[hdist-1] == 0 {
		hdist--
	}

	combined := make([]uint8, 0, hlit+hdist)
	combined = append(combined, litLens[:hlit]...)
	combined = append(combined, distLens[:hdist]...)
	rle := encodeRLECodeLengthsClean(combined)

	var clFreqs [19]uint64
	for _, it := range rle {
		clFreqs[it.sym]++
	}
	clLens := bitpackx.BuildLengthLimitedLengths(clFreqs[:], 7)
	clCodes, err := bitpackx.BuildCanonicalCodes(clLens, 7)
	if err != nil {
		return err
	}

	hclen := 19
	for hclen > 4 && clLens[clOrder[hclen-1]] == 0 {
		hclen--
	}

	// Calculate exact bit cost of Dynamic vs Fixed vs Stored.
	dynBits := 3 + 5 + 5 + 4 + hclen*3
	for _, it := range rle {
		dynBits += int(clLens[it.sym]) + int(it.ebits)
	}
	for i := range tokens {
		t := tokens[i]
		if t.lit < 256 {
			dynBits += int(litLens[t.lit])
		} else {
			lsym, _, leb := lengthCodeAndExtra(int(t.mlen))
			dsym, _, deb := distCodeAndExtra(int(t.dist))
			dynBits += int(litLens[lsym]) + int(leb) + int(distLens[dsym]) + int(deb)
		}
	}
	dynBits += int(litLens[256])

	fixBits := fixedTokensBitLen(tokens)
	storedBits := 3 + 7 + 32 + len(raw)*8

	if storedBits <= fixBits && storedBits <= dynBits {
		return writeStoredBlock(lw, raw, final)
	}
	if fixBits <= dynBits {
		return writeFixedBlock(lw, tokens, final)
	}

	// Emit BTYPE=10 dynamic Huffman block.
	bfinal := uint32(0)
	if final {
		bfinal = 1
	}
	if err := lw.WriteBits(bfinal, 1); err != nil {
		return err
	}
	if err := lw.WriteBits(2, 2); err != nil {
		return err
	}
	if err := lw.WriteBits(uint32(hlit-257), 5); err != nil {
		return err
	}
	if err := lw.WriteBits(uint32(hdist-1), 5); err != nil {
		return err
	}
	if err := lw.WriteBits(uint32(hclen-4), 4); err != nil {
		return err
	}
	for i := 0; i < hclen; i++ {
		if err := lw.WriteBits(uint32(clLens[clOrder[i]]), 3); err != nil {
			return err
		}
	}
	for _, it := range rle {
		if err := writeHuffmanCodeLSB(lw, clCodes[it.sym], clLens[it.sym]); err != nil {
			return err
		}
		if it.ebits > 0 {
			if err := lw.WriteBits(uint32(it.extra), uint(it.ebits)); err != nil {
				return err
			}
		}
	}
	for i := range tokens {
		t := tokens[i]
		if t.lit < 256 {
			if err := writeHuffmanCodeLSB(lw, litCodes[t.lit], litLens[t.lit]); err != nil {
				return err
			}
		} else {
			lsym, lev, leb := lengthCodeAndExtra(int(t.mlen))
			dsym, dev, deb := distCodeAndExtra(int(t.dist))
			if err := writeHuffmanCodeLSB(lw, litCodes[lsym], litLens[lsym]); err != nil {
				return err
			}
			if leb > 0 {
				if err := lw.WriteBits(lev, uint(leb)); err != nil {
					return err
				}
			}
			if err := writeHuffmanCodeLSB(lw, distCodes[dsym], distLens[dsym]); err != nil {
				return err
			}
			if deb > 0 {
				if err := lw.WriteBits(dev, uint(deb)); err != nil {
					return err
				}
			}
		}
	}
	return writeHuffmanCodeLSB(lw, litCodes[256], litLens[256])
}

type lzCompressor struct {
	head     [lzHashSize]int32
	prev     [winSize]int32
	buf      [winSize + lzBlockSize]byte // [0..histLen) history, [histLen..histLen+curLen) current block
	histLen  int
	maxChain int
	level    int
	tokens   []lzToken
}

func newLZCompressor(level int) *lzCompressor {
	c := &lzCompressor{
		level:  level,
		tokens: make([]lzToken, 0, lzBlockSize),
	}
	if level <= 1 {
		c.maxChain = 16
	} else {
		c.maxChain = 64
	}
	for i := range c.head {
		c.head[i] = -1
	}
	for i := range c.prev {
		c.prev[i] = -1
	}
	return c
}

func hash3(b []byte, pos int) int {
	return ((int(b[pos]) << 10) ^ (int(b[pos+1]) << 5) ^ int(b[pos+2])) & lzHashMask
}

func (c *lzCompressor) slideWindow(shift int) {
	for i := range c.head {
		v := c.head[i] - int32(shift)
		if v < 0 {
			c.head[i] = -1
		} else {
			c.head[i] = v
		}
	}
	for i := range c.prev {
		v := c.prev[i] - int32(shift)
		if v < 0 {
			c.prev[i] = -1
		} else {
			c.prev[i] = v
		}
	}
}

func (c *lzCompressor) encodeBlock(lw *bitpackx.LSBWriter, curLen int, final bool) error {
	start := c.histLen
	end := start + curLen
	data := c.buf[:end]

	if c.level == 0 {
		return writeStoredBlock(lw, data[start:end], final)
	}

	c.tokens = c.tokens[:0]
	pos := start
	for pos < end {
		bestLen := 0
		bestDist := 0
		if pos+3 <= end {
			h := hash3(data, pos)
			cand := int(c.head[h])
			c.prev[pos&winMask] = int32(cand)
			c.head[h] = int32(pos)

			steps := 0
			for cand >= 0 && pos-cand <= winSize && steps < c.maxChain {
				maxL := end - pos
				if maxL > 258 {
					maxL = 258
				}
				if bestLen >= 3 && maxL > bestLen && data[cand+bestLen] != data[pos+bestLen] {
					cand = int(c.prev[cand&winMask])
					steps++
					continue
				}
				l := 0
				for l < maxL && data[cand+l] == data[pos+l] {
					l++
				}
				if l >= 3 && l > bestLen {
					bestLen = l
					bestDist = pos - cand
					if bestLen == 258 {
						break
					}
				}
				nextCand := int(c.prev[cand&winMask])
				if nextCand >= cand {
					break
				}
				cand = nextCand
				steps++
			}
		}

		if bestLen >= 3 {
			c.tokens = append(c.tokens, lzToken{lit: 257, dist: uint16(bestDist), mlen: uint16(bestLen)})
			for k := 1; k < bestLen; k++ {
				if pos+k+3 <= end {
					hk := hash3(data, pos+k)
					c.prev[(pos+k)&winMask] = c.head[hk]
					c.head[hk] = int32(pos + k)
				}
			}
			pos += bestLen
		} else {
			c.tokens = append(c.tokens, lzToken{lit: uint16(data[pos])})
			pos++
		}
	}

	var err error
	if c.level == 1 {
		fixBits := fixedTokensBitLen(c.tokens)
		storedBits := 3 + 7 + 32 + curLen*8
		if storedBits < fixBits {
			err = writeStoredBlock(lw, data[start:end], final)
		} else {
			err = writeFixedBlock(lw, c.tokens, final)
		}
	} else {
		err = writeDynamicOrSmallerBlock(lw, data[start:end], c.tokens, final)
	}
	if err != nil {
		return err
	}

	// Keep up to winSize trailing bytes as lookback history for the next block.
	if end > winSize {
		shift := end - winSize
		copy(c.buf[:winSize], c.buf[shift:end])
		c.histLen = winSize
		c.slideWindow(shift)
	} else {
		c.histLen = end
	}
	return nil
}

func compressStreamCore(br *coreio.BufReader, lw *bitpackx.LSBWriter, level int, crc *crcx.CRC32, adler *crcx.Adler32) (uint64, error) {
	comp := newLZCompressor(level)
	var totalIn uint64
	firstBlock := true

	// Read one block ahead so we know whether the current block is BFINAL=1.
	pending := make([]byte, lzBlockSize)
	pendingLen := 0
	eof := false

	readFill := func(dst []byte) (int, bool, error) {
		got := 0
		for got < len(dst) {
			n, err := br.ReadChunk(dst[got:])
			got += n
			if err == io.EOF {
				return got, true, nil
			}
			if err != nil {
				return got, false, err
			}
		}
		return got, false, nil
	}

	n, isEOF, err := readFill(pending)
	if err != nil {
		return 0, err
	}
	pendingLen = n
	eof = isEOF

	if pendingLen == 0 {
		// Empty input: emit a single empty final block.
		if err := writeStoredBlock(lw, nil, true); err != nil {
			return 0, err
		}
		return 0, nil
	}

	nextBuf := make([]byte, lzBlockSize)
	for pendingLen > 0 {
		if crc != nil {
			crc.Update(pending[:pendingLen])
		}
		if adler != nil {
			adler.Update(pending[:pendingLen])
		}
		totalIn += uint64(pendingLen)

		nextLen := 0
		if !eof {
			nn, isEOF2, rerr := readFill(nextBuf)
			if rerr != nil {
				return 0, rerr
			}
			nextLen = nn
			eof = isEOF2
		}

		final := nextLen == 0
		copy(comp.buf[comp.histLen:comp.histLen+pendingLen], pending[:pendingLen])
		if err := comp.encodeBlock(lw, pendingLen, final); err != nil {
			return 0, err
		}
		_ = firstBlock
		firstBlock = false

		pending, nextBuf = nextBuf, pending
		pendingLen = nextLen
	}

	return totalIn, nil
}

// CompressRaw compresses br into raw RFC 1951 DEFLATE on bw (level 0, 1, or 6).
func CompressRaw(br *coreio.BufReader, bw *coreio.BufWriter, level int) error {
	lw := bitpackx.NewLSBWriter(bw)
	if _, err := compressStreamCore(br, lw, level, nil, nil); err != nil {
		return err
	}
	return lw.Flush()
}

// CompressZlib compresses br into RFC 1950 Zlib on bw (level 0, 1, or 6).
func CompressZlib(br *coreio.BufReader, bw *coreio.BufWriter, level int) error {
	// CMF=0x78 (DEFLATE, 32K window), FLG=0x9C (default) or 0x01 (fastest/stored); both % 31 == 0.
	flg := byte(0x9C)
	if level <= 1 {
		flg = 0x01
	}
	if err := bw.WriteBytes([]byte{0x78, flg}); err != nil {
		return err
	}
	adler := crcx.NewAdler32()
	lw := bitpackx.NewLSBWriter(bw)
	if _, err := compressStreamCore(br, lw, level, nil, adler); err != nil {
		return err
	}
	if err := lw.AlignByte(); err != nil {
		return err
	}
	sum := adler.Final()
	var trailer [4]byte
	trailer[0] = byte(sum >> 24)
	trailer[1] = byte(sum >> 16)
	trailer[2] = byte(sum >> 8)
	trailer[3] = byte(sum)
	if err := bw.WriteBytes(trailer[:]); err != nil {
		return err
	}
	return bw.Flush()
}

// CompressGzip compresses br into RFC 1952 Gzip on bw (level 0, 1, or 6).
func CompressGzip(br *coreio.BufReader, bw *coreio.BufWriter, level int) error {
	hdr := [10]byte{0x1F, 0x8B, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xFF}
	if err := bw.WriteBytes(hdr[:]); err != nil {
		return err
	}
	crc := crcx.NewCRC32()
	lw := bitpackx.NewLSBWriter(bw)
	totalIn, err := compressStreamCore(br, lw, level, crc, nil)
	if err != nil {
		return err
	}
	if err := lw.AlignByte(); err != nil {
		return err
	}
	sum := crc.Final()
	isize := uint32(totalIn & 0xFFFFFFFF)
	var trailer [8]byte
	trailer[0] = byte(sum)
	trailer[1] = byte(sum >> 8)
	trailer[2] = byte(sum >> 16)
	trailer[3] = byte(sum >> 24)
	trailer[4] = byte(isize)
	trailer[5] = byte(isize >> 8)
	trailer[6] = byte(isize >> 16)
	trailer[7] = byte(isize >> 24)
	if err := bw.WriteBytes(trailer[:]); err != nil {
		return err
	}
	return bw.Flush()
}
