package pngx

import (
	"bytes"
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
)

const MaxPixels = 16777216 // 16M pixel safety guard per #28 SPEC

var pngSignature = [8]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

func init() {
	// Keep explicit DAG reference to #12 clispec.
	_ = clispec.FlagSpec{}
}

// Image stores canonical row-major RGBA8 pixels (Width * Height * 4 bytes).
type Image struct {
	Width  int
	Height int
	RGBA   []byte
}

// Meta reports PNG header & chunk metadata from Decode.
type Meta struct {
	Width      int
	Height     int
	BitDepth   uint8
	ColorType  uint8
	Interlace  uint8
	Chunks     []string
	RGBASHA256 string
}

// FilterMode selects the PNG scanline filter strategy used by Encode.
type FilterMode uint8

const (
	FilterAuto FilterMode = iota
	FilterNone
	FilterSub
	FilterUp
	FilterAvg
	FilterPaeth
)

// ParseFilterMode parses CLI --filter flag values.
func ParseFilterMode(s string) (FilterMode, bool) {
	switch s {
	case "auto":
		return FilterAuto, true
	case "none":
		return FilterNone, true
	case "sub":
		return FilterSub, true
	case "up":
		return FilterUp, true
	case "avg":
		return FilterAvg, true
	case "paeth":
		return FilterPaeth, true
	default:
		return 0, false
	}
}

func readBE32(b []byte) uint32 {
	return (uint32(b[0]) << 24) | (uint32(b[1]) << 16) | (uint32(b[2]) << 8) | uint32(b[3])
}

func writeBE32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func readExact(br *coreio.BufReader, dst []byte) error {
	got := 0
	for got < len(dst) {
		n, err := br.ReadChunk(dst[got:])
		got += n
		if err != nil {
			if err == io.EOF && got == len(dst) {
				return nil
			}
			return err
		}
	}
	return nil
}

func validColorBitDepth(ct, bd uint8) (channels int, ok bool) {
	switch ct {
	case 0: // Grayscale
		if bd == 1 || bd == 2 || bd == 4 || bd == 8 || bd == 16 {
			return 1, true
		}
	case 2: // RGB
		if bd == 8 || bd == 16 {
			return 3, true
		}
	case 3: // Indexed palette
		if bd == 1 || bd == 2 || bd == 4 || bd == 8 {
			return 1, true
		}
	case 4: // Grayscale + Alpha
		if bd == 8 || bd == 16 {
			return 2, true
		}
	case 6: // RGBA
		if bd == 8 || bd == 16 {
			return 4, true
		}
	}
	return 0, false
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// PaethPredictor implements W3C PNG Paeth prediction with strict tie-break a -> b -> c.
func PaethPredictor(a, b, c int) int {
	p := a + b - c
	pa := absInt(p - a)
	pb := absInt(p - b)
	pc := absInt(p - c)
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func unfilterScanline(ftype byte, filt, prev, dst []byte, bpp int) error {
	n := len(filt)
	switch ftype {
	case 0: // None
		copy(dst, filt)
	case 1: // Sub
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(dst[i-bpp])
			}
			dst[i] = byte((int(filt[i]) + a) & 0xFF)
		}
	case 2: // Up
		if len(prev) == 0 {
			copy(dst, filt)
		} else {
			for i := 0; i < n; i++ {
				dst[i] = byte((int(filt[i]) + int(prev[i])) & 0xFF)
			}
		}
	case 3: // Average
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(dst[i-bpp])
			}
			b := 0
			if len(prev) > 0 {
				b = int(prev[i])
			}
			dst[i] = byte((int(filt[i]) + ((a + b) >> 1)) & 0xFF)
		}
	case 4: // Paeth
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(dst[i-bpp])
			}
			b := 0
			c := 0
			if len(prev) > 0 {
				b = int(prev[i])
				if i >= bpp {
					c = int(prev[i-bpp])
				}
			}
			dst[i] = byte((int(filt[i]) + PaethPredictor(a, b, c)) & 0xFF)
		}
	default:
		return errors.New("pngx: invalid scanline filter byte")
	}
	return nil
}

type adam7Pass struct {
	r0, c0, dr, dc int
}

var adam7Passes = [7]adam7Pass{
	{0, 0, 8, 8},
	{0, 4, 8, 8},
	{4, 0, 8, 4},
	{0, 2, 4, 4},
	{2, 0, 4, 2},
	{0, 1, 2, 2},
	{1, 0, 2, 1},
}

type trnsInfo struct {
	present bool
	gray    uint16
	r, g, b uint16
	alphas  []byte
}

func unpackRowToRGBA(raw []byte, pw int, colorType, bitDepth uint8, plte []byte, trns trnsInfo, dst []byte, dstOff, dstStep int) error {
	numPLTE := len(plte) / 3

	switch colorType {
	case 0: // Grayscale
		switch bitDepth {
		case 1, 2, 4:
			bd := int(bitDepth)
			mask := byte((1 << uint(bd)) - 1)
			scale := byte(255)
			if bd == 2 {
				scale = 85
			} else if bd == 4 {
				scale = 17
			}
			for px := 0; px < pw; px++ {
				bitPos := px * bd
				shift := uint(8 - bd - (bitPos & 7))
				s := (raw[bitPos>>3] >> shift) & mask
				g := s * scale
				a := byte(255)
				if trns.present && uint16(s) == trns.gray {
					a = 0
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = g, g, g, a
			}
		case 8:
			for px := 0; px < pw; px++ {
				g := raw[px]
				a := byte(255)
				if trns.present && uint16(g) == trns.gray {
					a = 0
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = g, g, g, a
			}
		case 16:
			for px := 0; px < pw; px++ {
				g16 := (uint16(raw[2*px]) << 8) | uint16(raw[2*px+1])
				g := byte(g16 >> 8)
				a := byte(255)
				if trns.present && g16 == trns.gray {
					a = 0
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = g, g, g, a
			}
		}

	case 2: // RGB
		if bitDepth == 8 {
			for px := 0; px < pw; px++ {
				r, g, b := raw[3*px], raw[3*px+1], raw[3*px+2]
				a := byte(255)
				if trns.present && uint16(r) == trns.r && uint16(g) == trns.g && uint16(b) == trns.b {
					a = 0
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = r, g, b, a
			}
		} else {
			for px := 0; px < pw; px++ {
				base := 6 * px
				r16 := (uint16(raw[base]) << 8) | uint16(raw[base+1])
				g16 := (uint16(raw[base+2]) << 8) | uint16(raw[base+3])
				b16 := (uint16(raw[base+4]) << 8) | uint16(raw[base+5])
				a := byte(255)
				if trns.present && r16 == trns.r && g16 == trns.g && b16 == trns.b {
					a = 0
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = byte(r16>>8), byte(g16>>8), byte(b16>>8), a
			}
		}

	case 3: // Indexed Palette
		if bitDepth == 8 {
			for px := 0; px < pw; px++ {
				idx := int(raw[px])
				if idx >= numPLTE {
					return errors.New("pngx: palette index out of range")
				}
				a := byte(255)
				if trns.present && idx < len(trns.alphas) {
					a = trns.alphas[idx]
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = plte[3*idx], plte[3*idx+1], plte[3*idx+2], a
			}
		} else {
			bd := int(bitDepth)
			mask := byte((1 << uint(bd)) - 1)
			for px := 0; px < pw; px++ {
				bitPos := px * bd
				shift := uint(8 - bd - (bitPos & 7))
				idx := int((raw[bitPos>>3] >> shift) & mask)
				if idx >= numPLTE {
					return errors.New("pngx: palette index out of range")
				}
				a := byte(255)
				if trns.present && idx < len(trns.alphas) {
					a = trns.alphas[idx]
				}
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = plte[3*idx], plte[3*idx+1], plte[3*idx+2], a
			}
		}

	case 4: // Grayscale + Alpha
		if bitDepth == 8 {
			for px := 0; px < pw; px++ {
				g, a := raw[2*px], raw[2*px+1]
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = g, g, g, a
			}
		} else {
			for px := 0; px < pw; px++ {
				g, a := raw[4*px], raw[4*px+2]
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = g, g, g, a
			}
		}

	case 6: // RGBA
		if bitDepth == 8 {
			for px := 0; px < pw; px++ {
				base := 4 * px
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = raw[base], raw[base+1], raw[base+2], raw[base+3]
			}
		} else {
			for px := 0; px < pw; px++ {
				base := 8 * px
				o := dstOff + px*dstStep
				dst[o], dst[o+1], dst[o+2], dst[o+3] = raw[base], raw[base+2], raw[base+4], raw[base+6]
			}
		}
	}
	return nil
}

// Decode decodes and strictly validates a W3C PNG stream into canonical RGBA8 Image + Meta.
func Decode(br *coreio.BufReader) (*Image, Meta, error) {
	var sig [8]byte
	if err := readExact(br, sig[:]); err != nil || sig != pngSignature {
		return nil, Meta{}, errors.New("pngx: invalid PNG signature")
	}

	var meta Meta
	var channels int
	seenIHDR := false
	seenPLTE := false
	seenIDAT := false
	idatEnded := false
	seenIEND := false

	var plte []byte
	var trns trnsInfo
	var idatBuf bytes.Buffer

	var chunkHdr [8]byte
	var crcBytes [4]byte

	for {
		if err := readExact(br, chunkHdr[:]); err != nil {
			return nil, Meta{}, errors.New("pngx: truncated PNG chunk header")
		}
		length := readBE32(chunkHdr[0:4])
		if length > 0x7FFFFFFF {
			return nil, Meta{}, errors.New("pngx: PNG chunk length exceeds 2^31-1")
		}
		ctype := string(chunkHdr[4:8])
		for i := 4; i < 8; i++ {
			b := chunkHdr[i]
			if !((b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')) {
				return nil, Meta{}, errors.New("pngx: non-ASCII-letter PNG chunk type")
			}
		}
		if length > 64<<20 {
			return nil, Meta{}, errors.New("pngx: PNG chunk exceeds 64 MiB safety limit")
		}
		data := make([]byte, length)
		if length > 0 {
			if err := readExact(br, data); err != nil {
				return nil, Meta{}, errors.New("pngx: truncated PNG chunk payload")
			}
		}
		if err := readExact(br, crcBytes[:]); err != nil {
			return nil, Meta{}, errors.New("pngx: truncated PNG chunk CRC")
		}

		c := crcx.NewCRC32()
		c.Update(chunkHdr[4:8])
		c.Update(data)
		if c.Final() != readBE32(crcBytes[:]) {
			return nil, Meta{}, errors.New("pngx: PNG chunk CRC-32 mismatch in " + ctype)
		}

		if !seenIHDR && ctype != "IHDR" {
			return nil, Meta{}, errors.New("pngx: first chunk must be IHDR")
		}
		if seenIDAT && ctype != "IDAT" {
			idatEnded = true
		}

		meta.Chunks = append(meta.Chunks, ctype)

		switch ctype {
		case "IHDR":
			if seenIHDR || length != 13 {
				return nil, Meta{}, errors.New("pngx: invalid or duplicate IHDR chunk")
			}
			seenIHDR = true
			w := readBE32(data[0:4])
			h := readBE32(data[4:8])
			if w == 0 || h == 0 || w > 0x7FFFFFFF || h > 0x7FFFFFFF {
				return nil, Meta{}, errors.New("pngx: invalid PNG dimensions")
			}
			if uint64(w)*uint64(h) > MaxPixels {
				return nil, Meta{}, errors.New("pngx: image exceeds 16M pixel safety guard")
			}
			bd := data[8]
			ct := data[9]
			comp := data[10]
			filt := data[11]
			inter := data[12]
			if comp != 0 || filt != 0 || (inter != 0 && inter != 1) {
				return nil, Meta{}, errors.New("pngx: unsupported compression/filter/interlace method")
			}
			ch, ok := validColorBitDepth(ct, bd)
			if !ok {
				return nil, Meta{}, errors.New("pngx: invalid (color_type, bit_depth) combination")
			}
			meta.Width = int(w)
			meta.Height = int(h)
			meta.BitDepth = bd
			meta.ColorType = ct
			meta.Interlace = inter
			channels = ch

		case "PLTE":
			if seenPLTE || seenIDAT {
				return nil, Meta{}, errors.New("pngx: duplicate or misplaced PLTE chunk")
			}
			if meta.ColorType == 0 || meta.ColorType == 4 {
				return nil, Meta{}, errors.New("pngx: PLTE forbidden for grayscale color types")
			}
			if length == 0 || length%3 != 0 || length/3 > 256 {
				return nil, Meta{}, errors.New("pngx: invalid PLTE chunk length")
			}
			seenPLTE = true
			plte = data

		case "tRNS":
			if trns.present || seenIDAT {
				return nil, Meta{}, errors.New("pngx: duplicate or misplaced tRNS chunk")
			}
			switch meta.ColorType {
			case 0:
				if length != 2 {
					return nil, Meta{}, errors.New("pngx: invalid tRNS length for grayscale")
				}
				trns.present = true
				trns.gray = (uint16(data[0]) << 8) | uint16(data[1])
			case 2:
				if length != 6 {
					return nil, Meta{}, errors.New("pngx: invalid tRNS length for RGB")
				}
				trns.present = true
				trns.r = (uint16(data[0]) << 8) | uint16(data[1])
				trns.g = (uint16(data[2]) << 8) | uint16(data[3])
				trns.b = (uint16(data[4]) << 8) | uint16(data[5])
			case 3:
				if !seenPLTE {
					return nil, Meta{}, errors.New("pngx: tRNS must follow PLTE for indexed PNG")
				}
				if int(length) > len(plte)/3 {
					return nil, Meta{}, errors.New("pngx: tRNS exceeds palette entry count")
				}
				trns.present = true
				trns.alphas = data
			default:
				return nil, Meta{}, errors.New("pngx: tRNS forbidden for color types with alpha channel")
			}

		case "IDAT":
			if idatEnded {
				return nil, Meta{}, errors.New("pngx: non-contiguous IDAT chunk")
			}
			seenIDAT = true
			_, _ = idatBuf.Write(data)

		case "IEND":
			if length != 0 {
				return nil, Meta{}, errors.New("pngx: IEND chunk must have length 0")
			}
			seenIEND = true

		default:
			// Critical chunks have uppercase first letter (bit 5 == 0).
			if chunkHdr[4] >= 'A' && chunkHdr[4] <= 'Z' {
				return nil, Meta{}, errors.New("pngx: unknown critical PNG chunk: " + ctype)
			}
		}

		if seenIEND {
			break
		}
	}

	// Reject any trailing bytes after IEND.
	if _, err := br.ReadByte(); err != io.EOF {
		return nil, Meta{}, errors.New("pngx: unexpected trailing bytes after IEND")
	}
	if !seenIDAT {
		return nil, Meta{}, errors.New("pngx: PNG missing IDAT chunk")
	}
	if meta.ColorType == 3 && !seenPLTE {
		return nil, Meta{}, errors.New("pngx: indexed PNG missing required PLTE chunk")
	}

	// Calculate exact expected uncompressed filtered scanline byte count.
	var expectedLen uint64
	if meta.Interlace == 0 {
		rowBytes := (uint64(meta.Width)*uint64(channels)*uint64(meta.BitDepth) + 7) / 8
		expectedLen = uint64(meta.Height) * (1 + rowBytes)
	} else {
		for _, p := range adam7Passes {
			if meta.Width <= p.c0 || meta.Height <= p.r0 {
				continue
			}
			pw := (meta.Width - p.c0 + p.dc - 1) / p.dc
			ph := (meta.Height - p.r0 + p.dr - 1) / p.dr
			rowBytes := (uint64(pw)*uint64(channels)*uint64(meta.BitDepth) + 7) / 8
			expectedLen += uint64(ph) * (1 + rowBytes)
		}
	}

	var zOut bytes.Buffer
	if err := deflatex.DecompressZlib(coreio.NewBufReader(bytes.NewReader(idatBuf.Bytes())), coreio.NewBufWriter(&zOut), expectedLen+1); err != nil {
		return nil, Meta{}, errors.New("pngx: IDAT zlib decompress failed: " + err.Error())
	}
	zdata := zOut.Bytes()
	if uint64(len(zdata)) != expectedLen {
		return nil, Meta{}, errors.New("pngx: decompressed IDAT byte length mismatch")
	}

	bpp := (channels*int(meta.BitDepth) + 7) / 8
	if bpp < 1 {
		bpp = 1
	}
	rgba := make([]byte, meta.Width*meta.Height*4)

	if meta.Interlace == 0 {
		rowBytes := (meta.Width*channels*int(meta.BitDepth) + 7) / 8
		prev := make([]byte, rowBytes)
		cur := make([]byte, rowBytes)
		off := 0
		for y := 0; y < meta.Height; y++ {
			ftype := zdata[off]
			off++
			var prevSlice []byte
			if y > 0 {
				prevSlice = prev
			}
			if err := unfilterScanline(ftype, zdata[off:off+rowBytes], prevSlice, cur, bpp); err != nil {
				return nil, Meta{}, err
			}
			off += rowBytes
			if err := unpackRowToRGBA(cur, meta.Width, meta.ColorType, meta.BitDepth, plte, trns, rgba, y*meta.Width*4, 4); err != nil {
				return nil, Meta{}, err
			}
			prev, cur = cur, prev
		}
	} else {
		off := 0
		for _, p := range adam7Passes {
			if meta.Width <= p.c0 || meta.Height <= p.r0 {
				continue
			}
			pw := (meta.Width - p.c0 + p.dc - 1) / p.dc
			ph := (meta.Height - p.r0 + p.dr - 1) / p.dr
			rowBytes := (pw*channels*int(meta.BitDepth) + 7) / 8
			prev := make([]byte, rowBytes)
			cur := make([]byte, rowBytes)
			for py := 0; py < ph; py++ {
				ftype := zdata[off]
				off++
				var prevSlice []byte
				if py > 0 {
					prevSlice = prev
				}
				if err := unfilterScanline(ftype, zdata[off:off+rowBytes], prevSlice, cur, bpp); err != nil {
					return nil, Meta{}, err
				}
				off += rowBytes
				dstRow := p.r0 + py*p.dr
				dstOff := (dstRow*meta.Width + p.c0) * 4
				if err := unpackRowToRGBA(cur, pw, meta.ColorType, meta.BitDepth, plte, trns, rgba, dstOff, p.dc*4); err != nil {
					return nil, Meta{}, err
				}
				prev, cur = cur, prev
			}
		}
	}

	sum := cryptox.SHA256Sum(rgba)
	meta.RGBASHA256 = binx.HexEncodeLower(sum[:])
	return &Image{Width: meta.Width, Height: meta.Height, RGBA: rgba}, meta, nil
}

// ---------- Lossless W3C PNG RGBA8 Encoder ----------

func filterScanline(ftype byte, cur, prev, dst []byte, bpp int) int {
	n := len(cur)
	score := 0
	switch ftype {
	case 0: // None
		for i := 0; i < n; i++ {
			v := cur[i]
			dst[i] = v
			score += absInt(int(int8(v)))
		}
	case 1: // Sub
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(cur[i-bpp])
			}
			v := byte((int(cur[i]) - a) & 0xFF)
			dst[i] = v
			score += absInt(int(int8(v)))
		}
	case 2: // Up
		for i := 0; i < n; i++ {
			b := 0
			if len(prev) > 0 {
				b = int(prev[i])
			}
			v := byte((int(cur[i]) - b) & 0xFF)
			dst[i] = v
			score += absInt(int(int8(v)))
		}
	case 3: // Average
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(cur[i-bpp])
			}
			b := 0
			if len(prev) > 0 {
				b = int(prev[i])
			}
			v := byte((int(cur[i]) - ((a + b) >> 1)) & 0xFF)
			dst[i] = v
			score += absInt(int(int8(v)))
		}
	case 4: // Paeth
		for i := 0; i < n; i++ {
			a := 0
			if i >= bpp {
				a = int(cur[i-bpp])
			}
			b := 0
			c := 0
			if len(prev) > 0 {
				b = int(prev[i])
				if i >= bpp {
					c = int(prev[i-bpp])
				}
			}
			v := byte((int(cur[i]) - PaethPredictor(a, b, c)) & 0xFF)
			dst[i] = v
			score += absInt(int(int8(v)))
		}
	}
	return score
}

func writeChunk(bw *coreio.BufWriter, ctype string, payload []byte) error {
	var hdr [8]byte
	writeBE32(hdr[0:4], uint32(len(payload)))
	copy(hdr[4:8], ctype)
	if err := bw.WriteBytes(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if err := bw.WriteBytes(payload); err != nil {
			return err
		}
	}
	c := crcx.NewCRC32()
	c.Update(hdr[4:8])
	c.Update(payload)
	var crcOut [4]byte
	writeBE32(crcOut[:], c.Final())
	return bw.WriteBytes(crcOut[:])
}

// Encode writes img as a valid lossless W3C RGBA8 PNG into bw.
func Encode(bw *coreio.BufWriter, img *Image, mode FilterMode) error {
	if img == nil || img.Width <= 0 || img.Height <= 0 {
		return errors.New("pngx: invalid image dimensions")
	}
	if uint64(img.Width)*uint64(img.Height) > MaxPixels {
		return errors.New("pngx: image exceeds 16M pixel safety guard")
	}
	if len(img.RGBA) != img.Width*img.Height*4 {
		return errors.New("pngx: RGBA byte length does not match Width*Height*4")
	}

	if err := bw.WriteBytes(pngSignature[:]); err != nil {
		return err
	}

	var ihdr [13]byte
	writeBE32(ihdr[0:4], uint32(img.Width))
	writeBE32(ihdr[4:8], uint32(img.Height))
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // color type RGBA
	ihdr[10] = 0
	ihdr[11] = 0
	ihdr[12] = 0
	if err := writeChunk(bw, "IHDR", ihdr[:]); err != nil {
		return err
	}

	rowBytes := img.Width * 4
	filtered := make([]byte, img.Height*(1+rowBytes))
	candBuf := make([]byte, rowBytes)
	bestBuf := make([]byte, rowBytes)

	for y := 0; y < img.Height; y++ {
		cur := img.RGBA[y*rowBytes : (y+1)*rowBytes]
		var prev []byte
		if y > 0 {
			prev = img.RGBA[(y-1)*rowBytes : y*rowBytes]
		}
		rowOff := y * (1 + rowBytes)
		if mode == FilterAuto {
			bestType := byte(0)
			bestScore := int(^uint(0) >> 1)
			for ft := byte(0); ft <= 4; ft++ {
				sc := filterScanline(ft, cur, prev, candBuf, 4)
				if sc < bestScore {
					bestScore = sc
					bestType = ft
					copy(bestBuf, candBuf)
				}
			}
			filtered[rowOff] = bestType
			copy(filtered[rowOff+1:rowOff+1+rowBytes], bestBuf)
		} else {
			ft := byte(mode - 1) // FilterNone=1->0, Sub=2->1, Up=3->2, Avg=4->3, Paeth=5->4
			filterScanline(ft, cur, prev, filtered[rowOff+1:rowOff+1+rowBytes], 4)
			filtered[rowOff] = ft
		}
	}

	var zlibBuf bytes.Buffer
	if err := deflatex.CompressZlib(coreio.NewBufReader(bytes.NewReader(filtered)), coreio.NewBufWriter(&zlibBuf), 6); err != nil {
		return err
	}
	if err := writeChunk(bw, "IDAT", zlibBuf.Bytes()); err != nil {
		return err
	}
	if err := writeChunk(bw, "IEND", nil); err != nil {
		return err
	}
	return bw.Flush()
}

// ---------- Pixel Transforms ----------

func FlipH(img *Image) *Image {
	out := &Image{Width: img.Width, Height: img.Height, RGBA: make([]byte, len(img.RGBA))}
	w := img.Width
	for y := 0; y < img.Height; y++ {
		for x := 0; x < w; x++ {
			src := (y*w + x) * 4
			dst := (y*w + (w - 1 - x)) * 4
			copy(out.RGBA[dst:dst+4], img.RGBA[src:src+4])
		}
	}
	return out
}

func FlipV(img *Image) *Image {
	out := &Image{Width: img.Width, Height: img.Height, RGBA: make([]byte, len(img.RGBA))}
	rowBytes := img.Width * 4
	for y := 0; y < img.Height; y++ {
		src := y * rowBytes
		dst := (img.Height - 1 - y) * rowBytes
		copy(out.RGBA[dst:dst+rowBytes], img.RGBA[src:src+rowBytes])
	}
	return out
}

// Grayscale converts img using exact integer BT.601 luma: Y = (77*R + 150*G + 29*B + 128) >> 8.
func Grayscale(img *Image) *Image {
	out := &Image{Width: img.Width, Height: img.Height, RGBA: make([]byte, len(img.RGBA))}
	for i := 0; i < len(img.RGBA); i += 4 {
		r := int(img.RGBA[i])
		g := int(img.RGBA[i+1])
		b := int(img.RGBA[i+2])
		a := img.RGBA[i+3]
		y := byte((77*r + 150*g + 29*b + 128) >> 8)
		out.RGBA[i], out.RGBA[i+1], out.RGBA[i+2], out.RGBA[i+3] = y, y, y, a
	}
	return out
}

func Crop(img *Image, x, y, w, h int) (*Image, error) {
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > img.Width || y+h > img.Height {
		return nil, errors.New("pngx: crop rectangle out of image bounds")
	}
	out := &Image{Width: w, Height: h, RGBA: make([]byte, w*h*4)}
	for row := 0; row < h; row++ {
		srcOff := ((y+row)*img.Width + x) * 4
		dstOff := row * w * 4
		copy(out.RGBA[dstOff:dstOff+w*4], img.RGBA[srcOff:srcOff+w*4])
	}
	return out, nil
}
