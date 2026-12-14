package suites

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite28PNGCodec() ChallengeSuite {
	return ChallengeSuite{
		ID:              28,
		Slug:            "png-codec",
		Title:           "W3C PNG Image Decoder, Filter Engine & Lossless Encoder",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-12"},
		Reuses:          []int{12, 21, 22, 23, 27},
		Cases:           buildCases28PNGCodec,
	}
}

var refPNGSignature = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

func refAppendPNGChunk(buf *bytes.Buffer, chunkType string, data []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	buf.Write(lenBuf[:])
	buf.WriteString(chunkType)
	buf.Write(data)
	h := crc32.NewIEEE()
	_, _ = h.Write([]byte(chunkType))
	_, _ = h.Write(data)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], h.Sum32())
	buf.Write(crcBuf[:])
}

func refPaethPredictor(a, b, c int) int {
	p := a + b - c
	pa := p - a
	if pa < 0 {
		pa = -pa
	}
	pb := p - b
	if pb < 0 {
		pb = -pb
	}
	pc := p - c
	if pc < 0 {
		pc = -pc
	}
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func refFilterScanline(ftype byte, raw, prev []byte, bpp int) []byte {
	out := make([]byte, len(raw)+1)
	out[0] = ftype
	for i := 0; i < len(raw); i++ {
		var a, b, c int
		if i >= bpp {
			a = int(raw[i-bpp])
		}
		if len(prev) > 0 {
			b = int(prev[i])
		}
		if i >= bpp && len(prev) > 0 {
			c = int(prev[i-bpp])
		}
		var pred int
		switch ftype {
		case 0:
			pred = 0
		case 1:
			pred = a
		case 2:
			pred = b
		case 3:
			pred = (a + b) >> 1
		case 4:
			pred = refPaethPredictor(a, b, c)
		}
		out[i+1] = byte((int(raw[i]) - pred) & 0xFF)
	}
	return out
}

func refZlibBytes(data []byte) []byte {
	var buf bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&buf, zlib.DefaultCompression)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

type refPNGChunkSpec struct {
	typ  string
	data []byte
}

type refPNGBuildOpts struct {
	width       int
	height      int
	bitDepth    byte
	colorType   byte
	interlace   byte
	plte        []byte            // RGB triples for colorType 3
	trns        []byte            // optional tRNS chunk payload
	extraBefore []refPNGChunkSpec // ancillary chunks placed before IDAT
	idatSplits  int               // split compressed IDAT payload across N chunks (default 1)
	// filterFn returns filter type 0..4 for a given (passIndex, scanlineY).
	filterFn func(pass, y int) byte
	// sampleFn writes the raw sample values for pixel (x, y) into the returned slice:
	//   CT0: [gray] (0..(1<<bd)-1)
	//   CT2: [r, g, b]
	//   CT3: [paletteIdx]
	//   CT4: [gray, alpha]
	//   CT6: [r, g, b, alpha]
	sampleFn func(x, y int) []uint16
}

func refPNGChannels(ct byte) int {
	switch ct {
	case 0:
		return 1
	case 2:
		return 3
	case 3:
		return 1
	case 4:
		return 2
	case 6:
		return 4
	default:
		panic("invalid color type")
	}
}

var refAdam7Passes = [7][4]int{
	{0, 0, 8, 8},
	{0, 4, 8, 8},
	{4, 0, 8, 4},
	{0, 2, 4, 4},
	{2, 0, 4, 2},
	{0, 1, 2, 2},
	{1, 0, 2, 1},
}

func refPackPNGScanline(w int, ct, bd byte, getSample func(px int) []uint16) []byte {
	ch := refPNGChannels(ct)
	rowBytes := (w*ch*int(bd) + 7) / 8
	row := make([]byte, rowBytes)
	switch bd {
	case 1, 2, 4:
		ppb := 8 / int(bd)
		mask := byte((1 << bd) - 1)
		for px := 0; px < w; px++ {
			s := byte(getSample(px)[0]) & mask
			byteIdx := px / ppb
			shift := uint(8 - int(bd)*(px%ppb+1))
			row[byteIdx] |= s << shift
		}
	case 8:
		off := 0
		for px := 0; px < w; px++ {
			vals := getSample(px)
			for _, v := range vals {
				row[off] = byte(v)
				off++
			}
		}
	case 16:
		off := 0
		for px := 0; px < w; px++ {
			vals := getSample(px)
			for _, v := range vals {
				binary.BigEndian.PutUint16(row[off:off+2], v)
				off += 2
			}
		}
	}
	return row
}

// refBuildPNG constructs a genuine W3C PNG and also returns its exact canonical RGBA8 bytes
// and ordered chunk type list.
func refBuildPNG(opts refPNGBuildOpts) (pngBytes []byte, canonicalRGBA []byte, chunkNames []string) {
	ch := refPNGChannels(opts.colorType)
	bpp := (ch*int(opts.bitDepth) + 7) / 8
	if bpp < 1 {
		bpp = 1
	}

	// Compute canonical RGBA8 from sampleFn according to W3C PNG / SPEC §3.
	canonicalRGBA = make([]byte, opts.width*opts.height*4)
	for y := 0; y < opts.height; y++ {
		for x := 0; x < opts.width; x++ {
			vals := opts.sampleFn(x, y)
			var r, g, b, a byte
			a = 255
			switch opts.colorType {
			case 0:
				raw := vals[0]
				var g8 byte
				switch opts.bitDepth {
				case 1:
					g8 = byte(raw * 255)
				case 2:
					g8 = byte(raw * 85)
				case 4:
					g8 = byte(raw * 17)
				case 8:
					g8 = byte(raw)
				case 16:
					g8 = byte(raw >> 8)
				}
				r, g, b = g8, g8, g8
				if len(opts.trns) == 2 && raw == binary.BigEndian.Uint16(opts.trns) {
					a = 0
				}
			case 2:
				if opts.bitDepth == 16 {
					r, g, b = byte(vals[0]>>8), byte(vals[1]>>8), byte(vals[2]>>8)
				} else {
					r, g, b = byte(vals[0]), byte(vals[1]), byte(vals[2])
				}
				if len(opts.trns) == 6 &&
					vals[0] == binary.BigEndian.Uint16(opts.trns[0:2]) &&
					vals[1] == binary.BigEndian.Uint16(opts.trns[2:4]) &&
					vals[2] == binary.BigEndian.Uint16(opts.trns[4:6]) {
					a = 0
				}
			case 3:
				idx := int(vals[0])
				r, g, b = opts.plte[idx*3], opts.plte[idx*3+1], opts.plte[idx*3+2]
				if idx < len(opts.trns) {
					a = opts.trns[idx]
				}
			case 4:
				if opts.bitDepth == 16 {
					g8 := byte(vals[0] >> 8)
					r, g, b, a = g8, g8, g8, byte(vals[1]>>8)
				} else {
					g8 := byte(vals[0])
					r, g, b, a = g8, g8, g8, byte(vals[1])
				}
			case 6:
				if opts.bitDepth == 16 {
					r, g, b, a = byte(vals[0]>>8), byte(vals[1]>>8), byte(vals[2]>>8), byte(vals[3]>>8)
				} else {
					r, g, b, a = byte(vals[0]), byte(vals[1]), byte(vals[2]), byte(vals[3])
				}
			}
			dst := (y*opts.width + x) * 4
			canonicalRGBA[dst] = r
			canonicalRGBA[dst+1] = g
			canonicalRGBA[dst+2] = b
			canonicalRGBA[dst+3] = a
		}
	}

	// Build filtered scanlines (non-interlaced or Adam7).
	var filtered bytes.Buffer
	filterOf := opts.filterFn
	if filterOf == nil {
		filterOf = func(pass, y int) byte { return 0 }
	}
	if opts.interlace == 0 {
		var prev []byte
		for y := 0; y < opts.height; y++ {
			raw := refPackPNGScanline(opts.width, opts.colorType, opts.bitDepth, func(px int) []uint16 {
				return opts.sampleFn(px, y)
			})
			filtered.Write(refFilterScanline(filterOf(0, y), raw, prev, bpp))
			prev = raw
		}
	} else {
		for pIdx, p := range refAdam7Passes {
			r0, c0, dr, dc := p[0], p[1], p[2], p[3]
			if opts.width <= c0 || opts.height <= r0 {
				continue
			}
			pw := (opts.width - c0 + dc - 1) / dc
			ph := (opts.height - r0 + dr - 1) / dr
			var prev []byte
			for py := 0; py < ph; py++ {
				y := r0 + py*dr
				raw := refPackPNGScanline(pw, opts.colorType, opts.bitDepth, func(px int) []uint16 {
					return opts.sampleFn(c0+px*dc, y)
				})
				filtered.Write(refFilterScanline(filterOf(pIdx, py), raw, prev, bpp))
				prev = raw
			}
		}
	}

	zdata := refZlibBytes(filtered.Bytes())

	var out bytes.Buffer
	out.Write(refPNGSignature)

	// IHDR
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(opts.width))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(opts.height))
	ihdr[8] = opts.bitDepth
	ihdr[9] = opts.colorType
	ihdr[10] = 0
	ihdr[11] = 0
	ihdr[12] = opts.interlace
	refAppendPNGChunk(&out, "IHDR", ihdr[:])
	chunkNames = append(chunkNames, "IHDR")

	for _, ex := range opts.extraBefore {
		refAppendPNGChunk(&out, ex.typ, ex.data)
		chunkNames = append(chunkNames, ex.typ)
	}
	if len(opts.plte) > 0 {
		refAppendPNGChunk(&out, "PLTE", opts.plte)
		chunkNames = append(chunkNames, "PLTE")
	}
	if len(opts.trns) > 0 {
		refAppendPNGChunk(&out, "tRNS", opts.trns)
		chunkNames = append(chunkNames, "tRNS")
	}

	splits := opts.idatSplits
	if splits <= 1 || len(zdata) < splits {
		refAppendPNGChunk(&out, "IDAT", zdata)
		chunkNames = append(chunkNames, "IDAT")
	} else {
		step := len(zdata) / splits
		for i := 0; i < splits; i++ {
			lo := i * step
			hi := lo + step
			if i == splits-1 {
				hi = len(zdata)
			}
			refAppendPNGChunk(&out, "IDAT", zdata[lo:hi])
			chunkNames = append(chunkNames, "IDAT")
		}
	}

	refAppendPNGChunk(&out, "IEND", nil)
	chunkNames = append(chunkNames, "IEND")
	return out.Bytes(), canonicalRGBA, chunkNames
}

// refGoDecodePNGToRGBA decodes a PNG using Go's standard image/png and converts it to
// non-premultiplied canonical RGBA8 bytes (matching W3C PNG / SPEC §3.4).
func refGoDecodePNGToRGBA(pngBytes []byte) (w, h int, rgba []byte, err error) {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return 0, 0, nil, err
	}
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	rgba = make([]byte, w*h*4)
	switch im := img.(type) {
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			src := im.Pix[y*im.Stride : y*im.Stride+w*4]
			copy(rgba[y*w*4:(y+1)*w*4], src)
		}
	case *image.NRGBA64:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := y*im.Stride + x*8
				dst := (y*w + x) * 4
				rgba[dst] = im.Pix[off]
				rgba[dst+1] = im.Pix[off+2]
				rgba[dst+2] = im.Pix[off+4]
				rgba[dst+3] = im.Pix[off+6]
			}
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			src := im.Pix[y*im.Stride : y*im.Stride+w*4]
			copy(rgba[y*w*4:(y+1)*w*4], src)
		}
	case *image.RGBA64:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := y*im.Stride + x*8
				dst := (y*w + x) * 4
				rgba[dst] = im.Pix[off]
				rgba[dst+1] = im.Pix[off+2]
				rgba[dst+2] = im.Pix[off+4]
				rgba[dst+3] = im.Pix[off+6]
			}
		}
	case *image.Gray:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				g := im.Pix[y*im.Stride+x]
				dst := (y*w + x) * 4
				rgba[dst], rgba[dst+1], rgba[dst+2], rgba[dst+3] = g, g, g, 255
			}
		}
	case *image.Gray16:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				g := im.Pix[y*im.Stride+x*2]
				dst := (y*w + x) * 4
				rgba[dst], rgba[dst+1], rgba[dst+2], rgba[dst+3] = g, g, g, 255
			}
		}
	case *image.Paletted:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				c := im.Palette[im.Pix[y*im.Stride+x]]
				dst := (y*w + x) * 4
				switch pc := c.(type) {
				case color.NRGBA:
					rgba[dst], rgba[dst+1], rgba[dst+2], rgba[dst+3] = pc.R, pc.G, pc.B, pc.A
				case color.RGBA:
					rgba[dst], rgba[dst+1], rgba[dst+2], rgba[dst+3] = pc.R, pc.G, pc.B, pc.A
				default:
					r, g, bl, a := color.NRGBAModel.Convert(c).(color.NRGBA).R,
						color.NRGBAModel.Convert(c).(color.NRGBA).G,
						color.NRGBAModel.Convert(c).(color.NRGBA).B,
						color.NRGBAModel.Convert(c).(color.NRGBA).A
					rgba[dst], rgba[dst+1], rgba[dst+2], rgba[dst+3] = r, g, bl, a
				}
			}
		}
	default:
		return 0, 0, nil, fmt.Errorf("unexpected Go image type %T", img)
	}
	return w, h, rgba, nil
}

func makeInspectJSON(w, h int, bd, ct, interlace byte, chunks []string, rgba []byte) string {
	sum := sha256.Sum256(rgba)
	obj := map[string]any{
		"width":       w,
		"height":      h,
		"bit_depth":   int(bd),
		"color_type":  int(ct),
		"interlace":   int(interlace),
		"chunks":      chunks,
		"rgba_sha256": hex.EncodeToString(sum[:]),
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

func buildSyntheticRGBAImage(w, h int) []byte {
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst := (y*w + x) * 4
			out[dst] = byte((x*3 + y*5) & 0xFF)
			out[dst+1] = byte((x*7 ^ y*11) & 0xFF)
			out[dst+2] = byte(((x + y*2) * 13) & 0xFF)
			out[dst+3] = byte(200 + ((x + y) % 56))
		}
	}
	return out
}

func buildCases28PNGCodec() []TestCase {
	// Smoke PNG: 16x12 RGBA8
	smokePNG, smokeRGBA, smokeChunks := refBuildPNG(refPNGBuildOpts{
		width: 16, height: 12, bitDepth: 8, colorType: 6,
		filterFn: func(_, y int) byte { return byte(y % 5) },
		sampleFn: func(x, y int) []uint16 {
			return []uint16{
				uint16((x*17 + y*11) & 0xFF),
				uint16((x*29 + y*7) & 0xFF),
				uint16((x*13 ^ y*23) & 0xFF),
				uint16(128 + ((x + y*3) & 0x7F)),
			}
		},
	})
	smokeInspectJSON := makeInspectJSON(16, 12, 8, 6, 0, smokeChunks, smokeRGBA)

	// Conformance 1: All 15 (color_type, bit_depth) pairs + tRNS + multi-IDAT + benign ancillary tEXt
	type pngVector struct {
		label string
		png   []byte
		rgba  []byte
		json  string
	}
	makeVec := func(label string, opts refPNGBuildOpts) pngVector {
		p, r, ch := refBuildPNG(opts)
		return pngVector{
			label: label,
			png:   p,
			rgba:  r,
			json:  makeInspectJSON(opts.width, opts.height, opts.bitDepth, opts.colorType, opts.interlace, ch, r),
		}
	}
	plte16 := make([]byte, 16*3)
	for i := 0; i < 16; i++ {
		plte16[i*3] = byte((i*37 + 11) & 0xFF)
		plte16[i*3+1] = byte((i*73 + 53) & 0xFF)
		plte16[i*3+2] = byte((i*19 + 199) & 0xFF)
	}
	trnsPartial := []byte{0, 64, 128, 192} // k=4 < 16 entries (idx>=4 => A=255)

	colorTypeVecs := []pngVector{
		makeVec("gray_1bit_oddwidth", refPNGBuildOpts{
			width: 11, height: 5, bitDepth: 1, colorType: 0,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y*2) & 1)} },
		}),
		makeVec("gray_2bit_oddwidth", refPNGBuildOpts{
			width: 9, height: 4, bitDepth: 2, colorType: 0,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*3 + y) & 3)} },
		}),
		makeVec("gray_4bit_oddwidth", refPNGBuildOpts{
			width: 7, height: 4, bitDepth: 4, colorType: 0,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*5 + y*3) & 15)} },
		}),
		makeVec("gray_8bit_trns", refPNGBuildOpts{
			width: 8, height: 5, bitDepth: 8, colorType: 0,
			trns:     []byte{0x00, 0x42},
			sampleFn: func(x, y int) []uint16 {
				if (x+y)%4 == 0 {
					return []uint16{0x42}
				}
				return []uint16{uint16((x*31 + y*17) & 0xFF)}
			},
		}),
		makeVec("gray_16bit", refPNGBuildOpts{
			width: 5, height: 4, bitDepth: 16, colorType: 0,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16(((x*41+y*29)&0xFF)<<8 | ((x*7 + y*13) & 0xFF))} },
		}),
		makeVec("rgb_8bit_trns", refPNGBuildOpts{
			width: 8, height: 4, bitDepth: 8, colorType: 2,
			trns: []byte{0x00, 0x10, 0x00, 0x20, 0x00, 0x30},
			sampleFn: func(x, y int) []uint16 {
				if x == 2 && y == 1 {
					return []uint16{0x10, 0x20, 0x30}
				}
				return []uint16{uint16((x*23 + 1) & 0xFF), uint16((y*53 + 2) & 0xFF), uint16(((x + y) * 37) & 0xFF)}
			},
		}),
		makeVec("rgb_16bit", refPNGBuildOpts{
			width: 6, height: 4, bitDepth: 16, colorType: 2,
			sampleFn: func(x, y int) []uint16 {
				return []uint16{uint16(x*5000 + 0x01AB), uint16(y*9000 + 0x02CD), uint16((x+y)*3000 + 0x03EF)}
			},
		}),
		makeVec("palette_1bit_trns", refPNGBuildOpts{
			width: 11, height: 3, bitDepth: 1, colorType: 3,
			plte:     plte16[:2*3],
			trns:     []byte{0},
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x ^ y) & 1)} },
		}),
		makeVec("palette_2bit_trns", refPNGBuildOpts{
			width: 9, height: 3, bitDepth: 2, colorType: 3,
			plte:     plte16[:4*3],
			trns:     []byte{0, 128},
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y*2) & 3)} },
		}),
		makeVec("palette_4bit_trns", refPNGBuildOpts{
			width: 7, height: 4, bitDepth: 4, colorType: 3,
			plte:     plte16,
			trns:     trnsPartial,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*3 + y*5) & 15)} },
		}),
		makeVec("palette_8bit_trns", refPNGBuildOpts{
			width: 8, height: 4, bitDepth: 8, colorType: 3,
			plte:     plte16,
			trns:     trnsPartial,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y*3) % 16)} },
		}),
		makeVec("gray_alpha_8bit", refPNGBuildOpts{
			width: 6, height: 4, bitDepth: 8, colorType: 4,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*40 + y*10) & 0xFF), uint16((x*20 + y*50) & 0xFF)} },
		}),
		makeVec("gray_alpha_16bit", refPNGBuildOpts{
			width: 5, height: 3, bitDepth: 16, colorType: 4,
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16(x*11000 + 77), uint16(y*15000 + 200)} },
		}),
		makeVec("rgba_8bit_multi_idat_and_ancillary", refPNGBuildOpts{
			width: 10, height: 8, bitDepth: 8, colorType: 6,
			extraBefore: []refPNGChunkSpec{{typ: "tEXt", data: []byte("Comment\x00wypn-stage3")}},
			idatSplits:  3,
			filterFn:    func(_, y int) byte { return byte(y % 5) },
			sampleFn: func(x, y int) []uint16 {
				return []uint16{uint16(x * 25), uint16(y * 30), uint16((x + y) * 14), uint16(255 - x*10)}
			},
		}),
		makeVec("rgba_16bit", refPNGBuildOpts{
			width: 5, height: 4, bitDepth: 16, colorType: 6,
			sampleFn: func(x, y int) []uint16 {
				return []uint16{uint16(x*12000 + 0x55), uint16(y*14000 + 0xAA), uint16((x+y)*6000 + 0x11), uint16(0xFFFF - x*5000)}
			},
		}),
	}

	// Conformance 2: All 5 scanline filters explicitly (including Average a+b>=256 and Paeth tie-breaks)
	filterPixelFn := func(x, y int) []uint16 {
		// Deliberately places high values (>200) and sharp transitions to trigger Average a+b>=256
		// and Paeth ties (pa==pb, pa==pc, pb==pc) as well as negative p=a+b-c.
		if x == 1 && y == 1 {
			return []uint16{220, 240, 10, 250}
		}
		if x == 2 && y == 1 {
			return []uint16{220, 240, 250, 10}
		}
		return []uint16{
			uint16((200 + x*19 + y*37) & 0xFF),
			uint16((210 - x*23 + y*13) & 0xFF),
			uint16((x*x*7 + y*y*11) & 0xFF),
			uint16((180 + x*11 - y*17) & 0xFF),
		}
	}
	var filterVecs []pngVector
	filterNames := []string{"none", "sub", "up", "avg", "paeth"}
	for f := byte(0); f <= 4; f++ {
		ff := f
		filterVecs = append(filterVecs, makeVec("filter_"+filterNames[f], refPNGBuildOpts{
			width: 17, height: 13, bitDepth: 8, colorType: 6,
			filterFn: func(_, _ int) byte { return ff },
			sampleFn: filterPixelFn,
		}))
	}

	// Conformance 3: Adam7 interlaced PNGs at 1x1, 3x5, 7x7, 15x13, 32x32 (including 1-bit & 4-bit palette!)
	adam7Vecs := []pngVector{
		makeVec("adam7_1x1_rgba8", refPNGBuildOpts{
			width: 1, height: 1, bitDepth: 8, colorType: 6, interlace: 1,
			sampleFn: func(x, y int) []uint16 { return []uint16{12, 34, 56, 200} },
		}),
		makeVec("adam7_3x5_rgb8", refPNGBuildOpts{
			width: 3, height: 5, bitDepth: 8, colorType: 2, interlace: 1,
			filterFn: func(pass, y int) byte { return byte((pass + y) % 5) },
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16(x*70 + 10), uint16(y*45 + 20), uint16((x+y)*30 + 5)} },
		}),
		makeVec("adam7_7x7_pal1_trns", refPNGBuildOpts{
			width: 7, height: 7, bitDepth: 1, colorType: 3, interlace: 1,
			plte:     plte16[:2*3],
			trns:     []byte{0},
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*3 + y*5) & 1)} },
		}),
		makeVec("adam7_15x13_pal4_trns", refPNGBuildOpts{
			width: 15, height: 13, bitDepth: 4, colorType: 3, interlace: 1,
			plte:     plte16,
			trns:     trnsPartial,
			filterFn: func(pass, y int) byte { return byte((pass*2 + y) % 5) },
			sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x*5 + y*7) & 15)} },
		}),
		makeVec("adam7_32x32_rgba8", refPNGBuildOpts{
			width: 32, height: 32, bitDepth: 8, colorType: 6, interlace: 1,
			filterFn: func(pass, y int) byte { return byte((pass + y) % 5) },
			sampleFn: func(x, y int) []uint16 {
				return []uint16{uint16((x * 8) & 0xFF), uint16((y * 8) & 0xFF), uint16(((x ^ y) * 9) & 0xFF), uint16(100 + ((x + y) % 156))}
			},
		}),
	}

	// Conformance 4: Pixel-exact transforms (12x9 RGBA8)
	const trW, trH = 12, 9
	trPNG, trRGBA, _ := refBuildPNG(refPNGBuildOpts{
		width: trW, height: trH, bitDepth: 8, colorType: 6,
		sampleFn: func(x, y int) []uint16 {
			return []uint16{
				uint16((x*21 + y*3 + 7) & 0xFF),
				uint16((x*11 + y*27 + 19) & 0xFF),
				uint16((x*33 + y*17 + 101) & 0xFF),
				uint16(64 + ((x*7 + y*13) % 192)),
			}
		},
	})
	wantFlipH := make([]byte, len(trRGBA))
	wantFlipV := make([]byte, len(trRGBA))
	wantGray := make([]byte, len(trRGBA))
	for y := 0; y < trH; y++ {
		for x := 0; x < trW; x++ {
			src := (y*trW + x) * 4
			r, g, b, a := trRGBA[src], trRGBA[src+1], trRGBA[src+2], trRGBA[src+3]
			dstH := (y*trW + (trW - 1 - x)) * 4
			copy(wantFlipH[dstH:dstH+4], trRGBA[src:src+4])
			dstV := ((trH-1-y)*trW + x) * 4
			copy(wantFlipV[dstV:dstV+4], trRGBA[src:src+4])
			luma := byte((77*int(r) + 150*int(g) + 29*int(b) + 128) >> 8)
			wantGray[src], wantGray[src+1], wantGray[src+2], wantGray[src+3] = luma, luma, luma, a
		}
	}
	const cropX, cropY, cropW, cropH = 3, 2, 5, 4
	wantCrop := make([]byte, cropW*cropH*4)
	for cy := 0; cy < cropH; cy++ {
		for cx := 0; cx < cropW; cx++ {
			src := ((cropY+cy)*trW + (cropX + cx)) * 4
			dst := (cy*cropW + cx) * 4
			copy(wantCrop[dst:dst+4], trRGBA[src:src+4])
		}
	}

	cases := []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "inspect_and_rgba_roundtrip",
			Category:    CategorySmoke,
			Description: "inspect JSON, to-rgba exact bytes, and from-rgba lossless PNG round-trip verified by Go image/png",
			Argv:        []string{"inspect"},
			Stdin:       smokePNG,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InspectAndRGBARoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: smokeInspectJSON}).Verify(act); !res.Passed {
						res.Message = "inspect: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// to-rgba
					toRGBA, err := act.Invoke([]string{"to-rgba"}, smokePNG)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("to-rgba invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: smokeRGBA}).Verify(toRGBA); !res.Passed {
						res.Message = "to-rgba: " + res.Message
						return res
					}
					// from-rgba across all filter modes (none, sub, up, avg, paeth, auto)
					for _, fm := range []string{"auto", "none", "sub", "up", "avg", "paeth"} {
						enc, err := act.Invoke([]string{"from-rgba", "--width", "16", "--height", "12", "--filter", fm}, smokeRGBA)
						if err != nil || enc.ExitCode != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("from-rgba --filter %s failed: exit=%d err=%v stderr=%q", fm, enc.ExitCode, err, string(enc.Stderr))}
						}
						// Independent Go image/png decode verification
						gw, gh, gotRGBA, err := refGoDecodePNGToRGBA(enc.Stdout)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("Go image/png failed on --filter %s output: %v", fm, err)}
						}
						if gw != 16 || gh != 12 || !bytes.Equal(gotRGBA, smokeRGBA) {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("from-rgba --filter %s pixel mismatch (%dx%d)", fm, gw, gh)}
						}
					}
					return oracle.Result{Passed: true, Message: "inspect, to-rgba, and all 6 from-rgba filter modes verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "all_color_types_and_depths",
			Category:    CategoryConformance,
			Description: "Decodes all 15 W3C PNG (color_type, bit_depth) pairs + tRNS + multi-IDAT + ancillary tEXt chunk",
			Argv:        []string{"inspect"},
			Stdin:       colorTypeVecs[0].png,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "AllColorTypesAndDepths",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: colorTypeVecs[0].json}).Verify(act); !res.Passed {
						res.Message = colorTypeVecs[0].label + ": " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, v := range colorTypeVecs[1:] {
						r, err := act.Invoke([]string{"inspect"}, v.png)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", v.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: v.json}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", v.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: fmt.Sprintf("all %d color-type/depth/tRNS/multi-IDAT PNGs verified", len(colorTypeVecs))}
				},
			},
		},
		{
			Name:        "all_5_scanline_filters",
			Category:    CategoryConformance,
			Description: "Decodes PNGs forcing None/Sub/Up/Average (a+b>=256) and Paeth (tie-break & negative p) scanline filters",
			Argv:        []string{"inspect"},
			Stdin:       filterVecs[0].png,
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "All5ScanlineFilters",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: filterVecs[0].json}).Verify(act); !res.Passed {
						res.Message = filterVecs[0].label + ": " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, v := range filterVecs[1:] {
						r, err := act.Invoke([]string{"inspect"}, v.png)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", v.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: v.json}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", v.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 5 PNG scanline filters verified"}
				},
			},
		},
		{
			Name:        "adam7_interlaced_odd_sizes",
			Category:    CategoryConformance,
			Description: "Decodes Adam7 interlaced PNGs at 1x1, 3x5, 7x7 (1-bit pal), 15x13 (4-bit pal), and 32x32 (RGBA8)",
			Argv:        []string{"inspect"},
			Stdin:       adam7Vecs[0].png,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "Adam7InterlacedOddSizes",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.CanonicalJSON{ExpectedJSON: adam7Vecs[0].json}).Verify(act); !res.Passed {
						res.Message = adam7Vecs[0].label + ": " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, v := range adam7Vecs[1:] {
						r, err := act.Invoke([]string{"inspect"}, v.png)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", v.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: v.json}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", v.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 5 Adam7 odd-size interlaced PNGs verified"}
				},
			},
		},
		{
			Name:        "transforms_pixel_exact",
			Category:    CategoryConformance,
			Description: "transform flip-h, flip-v, grayscale (exact integer BT.601), and crop --rect verified by Go image/png",
			Argv:        []string{"transform", "--op", "flip-h"},
			Stdin:       trPNG,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "TransformsPixelExact",
				Fn: func(act oracle.Actual) oracle.Result {
					checkTransform := func(label string, res oracle.Actual, wantW, wantH int, wantRGBA []byte) error {
						if res.ExitCode != 0 {
							return fmt.Errorf("%s exit=%d stderr=%q", label, res.ExitCode, string(res.Stderr))
						}
						gw, gh, gotRGBA, err := refGoDecodePNGToRGBA(res.Stdout)
						if err != nil {
							return fmt.Errorf("%s Go image/png decode failed: %v", label, err)
						}
						if gw != wantW || gh != wantH {
							return fmt.Errorf("%s dims = %dx%d, want %dx%d", label, gw, gh, wantW, wantH)
						}
						if !bytes.Equal(gotRGBA, wantRGBA) {
							return fmt.Errorf("%s pixel bytes mismatch", label)
						}
						return nil
					}
					if err := checkTransform("flip-h", act, trW, trH, wantFlipH); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					ops := []struct {
						label string
						argv  []string
						w, h  int
						want  []byte
					}{
						{"flip-v", []string{"transform", "--op", "flip-v"}, trW, trH, wantFlipV},
						{"grayscale", []string{"transform", "--op", "grayscale"}, trW, trH, wantGray},
						{"crop", []string{"transform", "--op", "crop", "--rect", fmt.Sprintf("%d,%d,%d,%d", cropX, cropY, cropW, cropH)}, cropW, cropH, wantCrop},
					}
					for _, op := range ops {
						r, err := act.Invoke(op.argv, trPNG)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", op.label, err)}
						}
						if err := checkTransform(op.label, r, op.w, op.h, op.want); err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
					}
					return oracle.Result{Passed: true, Message: "flip-h, flip-v, BT.601 grayscale, and crop pixel-exact"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "corrupt_png_reject",
			Category:    CategoryAdversarial,
			Description: "Rejects corrupt signature, CRC, IHDR pair, missing PLTE, OOB palette index, bad filter 5, unknown critical chunk, non-contiguous IDAT, truncation, OOB crop (exit 1) & bad CLI (exit 2)",
			Argv:        []string{"inspect"},
			Stdin:       []byte("NOT_A_PNG_FILE!!"),
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CorruptPNGReject",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "bad signature: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}

					// Helper to craft specific malformed PNGs with otherwise valid CRCs.
					craftCustom := func(ihdr [13]byte, chunks ...refPNGChunkSpec) []byte {
						var b bytes.Buffer
						b.Write(refPNGSignature)
						refAppendPNGChunk(&b, "IHDR", ihdr[:])
						for _, c := range chunks {
							refAppendPNGChunk(&b, c.typ, c.data)
						}
						refAppendPNGChunk(&b, "IEND", nil)
						return b.Bytes()
					}
					ihdrValid := func(w, h uint32, bd, ct, interlace byte) [13]byte {
						var h13 [13]byte
						binary.BigEndian.PutUint32(h13[0:4], w)
						binary.BigEndian.PutUint32(h13[4:8], h)
						h13[8], h13[9], h13[12] = bd, ct, interlace
						return h13
					}

					// 1. Flip 1 bit in IHDR CRC (offset 8+4+4+13 = 29..32)
					badIHDRCRC := append([]byte(nil), smokePNG...)
					badIHDRCRC[32] ^= 0x01
					// 2. Flip 1 bit in IDAT CRC (right before final 12-byte IEND)
					badIDATCRC := append([]byte(nil), smokePNG...)
					badIDATCRC[len(badIDATCRC)-13] ^= 0x01
					// 3. Invalid (color_type=2, bit_depth=4)
					badCTBD := craftCustom(ihdrValid(2, 2, 4, 2, 0), refPNGChunkSpec{"IDAT", refZlibBytes([]byte{0, 0, 0, 0})})
					// 4. Missing PLTE for color_type=3
					missingPLTE := craftCustom(ihdrValid(2, 1, 8, 3, 0), refPNGChunkSpec{"IDAT", refZlibBytes([]byte{0, 0, 0})})
					// 5. Palette index OOB (idx=3 when PLTE has 2 entries)
					oobPalette := craftCustom(ihdrValid(2, 1, 8, 3, 0),
						refPNGChunkSpec{"PLTE", []byte{255, 0, 0, 0, 255, 0}},
						refPNGChunkSpec{"IDAT", refZlibBytes([]byte{0, 0, 3})})
					// 6. Invalid filter byte 5
					badFilter5 := craftCustom(ihdrValid(2, 1, 8, 6, 0), refPNGChunkSpec{"IDAT", refZlibBytes([]byte{5, 0, 0, 0, 0, 0, 0, 0, 0})})
					// 7. Unknown critical chunk ABCD
					validZ2x1 := refZlibBytes([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8})
					unknownCrit := craftCustom(ihdrValid(2, 1, 8, 6, 0),
						refPNGChunkSpec{"ABCD", []byte{1, 2, 3}},
						refPNGChunkSpec{"IDAT", validZ2x1})
					// 8. Non-contiguous IDAT chunks (IDAT -> tEXt -> IDAT)
					nonContigIDAT := craftCustom(ihdrValid(2, 1, 8, 6, 0),
						refPNGChunkSpec{"IDAT", validZ2x1[:len(validZ2x1)/2]},
						refPNGChunkSpec{"tEXt", []byte("k\x00v")},
						refPNGChunkSpec{"IDAT", validZ2x1[len(validZ2x1)/2:]})
					// 9. Truncated PNG
					truncPNG := smokePNG[:len(smokePNG)-20]
					// 10. Trailing garbage after IEND
					trailPNG := append(append([]byte(nil), smokePNG...), 0xDE, 0xAD)
					// 11. tRNS on color_type=6
					trnsOnRGBA := craftCustom(ihdrValid(2, 1, 8, 6, 0),
						refPNGChunkSpec{"tRNS", []byte{0}},
						refPNGChunkSpec{"IDAT", validZ2x1})

					badInspect := []struct {
						label string
						data  []byte
					}{
						{"bad_ihdr_crc", badIHDRCRC},
						{"bad_idat_crc", badIDATCRC},
						{"bad_ct2_bd4", badCTBD},
						{"missing_plte", missingPLTE},
						{"oob_palette_idx", oobPalette},
						{"bad_filter_5", badFilter5},
						{"unknown_critical_ABCD", unknownCrit},
						{"non_contiguous_idat", nonContigIDAT},
						{"truncated_png", truncPNG},
						{"trailing_after_iend", trailPNG},
						{"trns_on_rgba", trnsOnRGBA},
					}
					for _, tc := range badInspect {
						r, err := act.Invoke([]string{"inspect"}, tc.data)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}

					// Wrong raw byte count on from-rgba -> exit 1
					rShort, err := act.Invoke([]string{"from-rgba", "--width", "4", "--height", "4"}, make([]byte, 63))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("from-rgba short invoke: %v", err)}
					}
					if res := reject1.Verify(rShort); !res.Passed {
						res.Message = "from-rgba short bytes: " + res.Message
						return res
					}

					// OOB crop rect -> exit 1
					rCrop, err := act.Invoke([]string{"transform", "--op", "crop", "--rect", "8,2,10,4"}, trPNG)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("oob crop invoke: %v", err)}
					}
					if res := reject1.Verify(rCrop); !res.Passed {
						res.Message = "oob crop rect: " + res.Message
						return res
					}

					// Invalid CLI flags -> exit 2
					badCLI := []struct {
						label string
						argv  []string
					}{
						{"unknown_subcmd", []string{"decode"}},
						{"bad_filter_flag", []string{"from-rgba", "--width", "2", "--height", "2", "--filter", "magic"}},
						{"bad_transform_op", []string{"transform", "--op", "blur"}},
					}
					for _, tc := range badCLI {
						r, err := act.Invoke(tc.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 17 corrupt PNG & CLI error checks passed"}
				},
			},
		},
	}

	// ---- Gate 2: Stress (N=160x160 vs 10N=512x500 from-rgba --filter auto + inspect) ----
	smallRGBA := buildSyntheticRGBAImage(160, 160) // 25,600 px (102,400 bytes)
	largeRGBA := buildSyntheticRGBAImage(512, 500) // 256,000 px (1,024,000 bytes)
	smallSum := sha256.Sum256(smallRGBA)
	largeSum := sha256.Sum256(largeRGBA)
	smallSumHex := hex.EncodeToString(smallSum[:])
	largeSumHex := hex.EncodeToString(largeSum[:])

	verifyEncodedPNG := func(wantW, wantH int, wantRGBA []byte, wantSHA string) oracle.Oracle {
		return oracle.CustomFunc{
			Label: fmt.Sprintf("PNGVerify_%dx%d", wantW, wantH),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("from-rgba exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
				}
				gw, gh, gotRGBA, err := refGoDecodePNGToRGBA(act.Stdout)
				if err != nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("Go image/png decode failed: %v", err)}
				}
				if gw != wantW || gh != wantH || !bytes.Equal(gotRGBA, wantRGBA) {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("decoded pixel mismatch (%dx%d)", gw, gh)}
				}
				if act.Invoke != nil {
					ins, err := act.Invoke([]string{"inspect"}, act.Stdout)
					if err != nil || ins.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("inspect round-trip failed: exit=%d err=%v", ins.ExitCode, err)}
					}
					var meta struct {
						Width      int    `json:"width"`
						Height     int    `json:"height"`
						RGBASHA256 string `json:"rgba_sha256"`
					}
					if err := json.Unmarshal(ins.Stdout, &meta); err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("inspect JSON parse: %v", err)}
					}
					if meta.Width != wantW || meta.Height != wantH || meta.RGBASHA256 != wantSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("inspect mismatch: got %dx%d sha=%s, want %dx%d sha=%s",
							meta.Width, meta.Height, meta.RGBASHA256, wantW, wantH, wantSHA)}
					}
				}
				return oracle.Result{Passed: true, Message: fmt.Sprintf("%dx%d PNG encode (%dB) + inspect exact", wantW, wantH, len(act.Stdout))}
			},
		}
	}

	cases = append(cases, TestCase{
		Name:        "stress_encode_decode_image",
		Category:    CategoryStress,
		Description: "from-rgba --filter auto + inspect scaling on N=160x160 vs 10N=512x500 (RSS <= M_base + 48 MiB, ratio <= 25)",
		Argv:        []string{"from-rgba", "--width", "512", "--height", "500", "--filter", "auto"},
		Stdin:       largeRGBA,
		Timeout:     30 * time.Second,
		Oracle:      verifyEncodedPNG(512, 500, largeRGBA, largeSumHex),
		Stress: &StressSpec{
			MaxWorkingRSSBytes: 48 << 20,
			Scaling: &ScalingSpec{
				SmallArgv:    []string{"from-rgba", "--width", "160", "--height", "160", "--filter", "auto"},
				SmallStdin:   smallRGBA,
				SmallTimeout: 15 * time.Second,
				SmallOracle:  verifyEncodedPNG(160, 160, smallRGBA, smallSumHex),
				MaxRatio:     25.0,
			},
		},
	})

	return cases
}
