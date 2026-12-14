package binx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

// Alg identifies an RFC 4648 binary-to-text codec algorithm.
type Alg uint8

const (
	AlgHexUpper Alg = iota
	AlgHexLower
	AlgBase32
	AlgBase32Hex
	AlgBase64
	AlgBase64URL
)

// ParseAlg converts a CLI algorithm name into an Alg enum value.
func ParseAlg(name string) (Alg, bool) {
	switch name {
	case "hex":
		return AlgHexUpper, true
	case "hex-lower":
		return AlgHexLower, true
	case "base32":
		return AlgBase32, true
	case "base32hex":
		return AlgBase32Hex, true
	case "base64":
		return AlgBase64, true
	case "base64url":
		return AlgBase64URL, true
	default:
		return 0, false
	}
}

const (
	hexUpperAlpha = "0123456789ABCDEF"
	hexLowerAlpha = "0123456789abcdef"
	b32StdAlpha   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	b32HexAlpha   = "0123456789ABCDEFGHIJKLMNOPQRSTUV"
	b64StdAlpha   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	b64URLAlpha   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
)

var (
	hexDecTable    [256]int8
	b32StdDecTable [256]int8
	b32HexDecTable [256]int8
	b64StdDecTable [256]int8
	b64URLDecTable [256]int8
)

func init() {
	// Keep explicit DAG reference to #12 clispec.
	_ = clispec.FlagSpec{}

	for i := 0; i < 256; i++ {
		hexDecTable[i] = -1
		b32StdDecTable[i] = -1
		b32HexDecTable[i] = -1
		b64StdDecTable[i] = -1
		b64URLDecTable[i] = -1
	}
	for i := byte('0'); i <= '9'; i++ {
		hexDecTable[i] = int8(i - '0')
	}
	for i := byte('a'); i <= 'f'; i++ {
		hexDecTable[i] = int8(i-'a') + 10
	}
	for i := byte('A'); i <= 'F'; i++ {
		hexDecTable[i] = int8(i-'A') + 10
	}
	for i := 0; i < len(b32StdAlpha); i++ {
		b32StdDecTable[b32StdAlpha[i]] = int8(i)
	}
	for i := 0; i < len(b32HexAlpha); i++ {
		b32HexDecTable[b32HexAlpha[i]] = int8(i)
	}
	for i := 0; i < len(b64StdAlpha); i++ {
		b64StdDecTable[b64StdAlpha[i]] = int8(i)
	}
	for i := 0; i < len(b64URLAlpha); i++ {
		b64URLDecTable[b64URLAlpha[i]] = int8(i)
	}
}

func isASCIIWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// HexEncodeUpper encodes src as uppercase RFC 4648 §8 Base16.
func HexEncodeUpper(src []byte) string {
	return string(appendHexEncode(make([]byte, 0, len(src)*2), src, hexUpperAlpha))
}

// HexEncodeLower encodes src as lowercase Base16.
func HexEncodeLower(src []byte) string {
	return string(appendHexEncode(make([]byte, 0, len(src)*2), src, hexLowerAlpha))
}

// AppendHexLower appends lowercase hex encoding of src to dst.
func AppendHexLower(dst, src []byte) []byte {
	return appendHexEncode(dst, src, hexLowerAlpha)
}

func appendHexEncode(dst, src []byte, alpha string) []byte {
	for i := 0; i < len(src); i++ {
		b := src[i]
		dst = append(dst, alpha[b>>4], alpha[b&0x0F])
	}
	return dst
}

// HexDecode decodes an uppercase/lowercase hex string into raw bytes.
func HexDecode(s string, ignoreWS bool) ([]byte, error) {
	return HexDecodeBytes([]byte(s), ignoreWS)
}

// HexDecodeBytes decodes uppercase/lowercase hex bytes into raw bytes.
func HexDecodeBytes(src []byte, ignoreWS bool) ([]byte, error) {
	out := make([]byte, 0, len(src)/2)
	hasHi := false
	var hi byte
	for i := 0; i < len(src); i++ {
		b := src[i]
		if ignoreWS && isASCIIWS(b) {
			continue
		}
		v := hexDecTable[b]
		if v < 0 {
			return nil, errors.New("binx: invalid hex character")
		}
		if !hasHi {
			hi = byte(v)
			hasHi = true
		} else {
			out = append(out, (hi<<4)|byte(v))
			hasHi = false
		}
	}
	if hasHi {
		return nil, errors.New("binx: odd number of hex digits")
	}
	return out, nil
}

// Base64Encode encodes src using RFC 4648 Base64 or Base64URL (padded or unpadded).
func Base64Encode(src []byte, urlSafe, noPad bool) string {
	alpha := b64StdAlpha
	if urlSafe {
		alpha = b64URLAlpha
	}
	outLen := ((len(src) + 2) / 3) * 4
	out := make([]byte, 0, outLen)
	i := 0
	for i+3 <= len(src) {
		b0, b1, b2 := src[i], src[i+1], src[i+2]
		out = append(out,
			alpha[b0>>2],
			alpha[((b0&0x03)<<4)|(b1>>4)],
			alpha[((b1&0x0F)<<2)|(b2>>6)],
			alpha[b2&0x3F],
		)
		i += 3
	}
	rem := len(src) - i
	if rem == 1 {
		b0 := src[i]
		out = append(out, alpha[b0>>2], alpha[(b0&0x03)<<4])
		if !noPad {
			out = append(out, '=', '=')
		}
	} else if rem == 2 {
		b0, b1 := src[i], src[i+1]
		out = append(out,
			alpha[b0>>2],
			alpha[((b0&0x03)<<4)|(b1>>4)],
			alpha[(b1&0x0F)<<2],
		)
		if !noPad {
			out = append(out, '=')
		}
	}
	return string(out)
}

// Base32Encode encodes src using RFC 4648 Base32 or Base32Hex (padded or unpadded).
func Base32Encode(src []byte, hexAlphabet, noPad bool) string {
	alpha := b32StdAlpha
	if hexAlphabet {
		alpha = b32HexAlpha
	}
	outLen := ((len(src) + 4) / 5) * 8
	out := make([]byte, 0, outLen)
	i := 0
	for i+5 <= len(src) {
		b0, b1, b2, b3, b4 := src[i], src[i+1], src[i+2], src[i+3], src[i+4]
		out = append(out,
			alpha[b0>>3],
			alpha[((b0&0x07)<<2)|(b1>>6)],
			alpha[(b1>>1)&0x1F],
			alpha[((b1&0x01)<<4)|(b2>>4)],
			alpha[((b2&0x0F)<<1)|(b3>>7)],
			alpha[(b3>>2)&0x1F],
			alpha[((b3&0x03)<<3)|(b4>>5)],
			alpha[b4&0x1F],
		)
		i += 5
	}
	rem := len(src) - i
	switch rem {
	case 1:
		b0 := src[i]
		out = append(out, alpha[b0>>3], alpha[(b0&0x07)<<2])
		if !noPad {
			out = append(out, '=', '=', '=', '=', '=', '=')
		}
	case 2:
		b0, b1 := src[i], src[i+1]
		out = append(out,
			alpha[b0>>3],
			alpha[((b0&0x07)<<2)|(b1>>6)],
			alpha[(b1>>1)&0x1F],
			alpha[(b1&0x01)<<4],
		)
		if !noPad {
			out = append(out, '=', '=', '=', '=')
		}
	case 3:
		b0, b1, b2 := src[i], src[i+1], src[i+2]
		out = append(out,
			alpha[b0>>3],
			alpha[((b0&0x07)<<2)|(b1>>6)],
			alpha[(b1>>1)&0x1F],
			alpha[((b1&0x01)<<4)|(b2>>4)],
			alpha[(b2&0x0F)<<1],
		)
		if !noPad {
			out = append(out, '=', '=', '=')
		}
	case 4:
		b0, b1, b2, b3 := src[i], src[i+1], src[i+2], src[i+3]
		out = append(out,
			alpha[b0>>3],
			alpha[((b0&0x07)<<2)|(b1>>6)],
			alpha[(b1>>1)&0x1F],
			alpha[((b1&0x01)<<4)|(b2>>4)],
			alpha[((b2&0x0F)<<1)|(b3>>7)],
			alpha[(b3>>2)&0x1F],
			alpha[(b3&0x03)<<3],
		)
		if !noPad {
			out = append(out, '=')
		}
	}
	return string(out)
}

// Base64Decode decodes RFC 4648 Base64/Base64URL with strict §3.5 canonical pad-bit checking.
func Base64Decode(src []byte, urlSafe, noPad, ignoreWS bool) ([]byte, error) {
	var mw memWriter
	bw := coreio.NewBufWriter(&mw)
	alg := AlgBase64
	if urlSafe {
		alg = AlgBase64URL
	}
	if err := DecodeStream(coreio.NewBufReader(&bytesReader{data: src}), bw, alg, noPad, ignoreWS); err != nil {
		return nil, err
	}
	return mw.data, nil
}

// Base32Decode decodes RFC 4648 Base32/Base32Hex with strict §3.5 canonical pad-bit checking.
func Base32Decode(src []byte, hexAlphabet, noPad, ignoreWS bool) ([]byte, error) {
	var mw memWriter
	bw := coreio.NewBufWriter(&mw)
	alg := AlgBase32
	if hexAlphabet {
		alg = AlgBase32Hex
	}
	if err := DecodeStream(coreio.NewBufReader(&bytesReader{data: src}), bw, alg, noPad, ignoreWS); err != nil {
		return nil, err
	}
	return mw.data, nil
}

// EncodeStream streams raw binary bytes from br to bw using the selected RFC 4648 codec.
func EncodeStream(br *coreio.BufReader, bw *coreio.BufWriter, alg Alg, noPad bool) error {
	switch alg {
	case AlgHexUpper:
		return encodeHexStream(br, bw, hexUpperAlpha)
	case AlgHexLower:
		return encodeHexStream(br, bw, hexLowerAlpha)
	case AlgBase64:
		return encodeBase64Stream(br, bw, b64StdAlpha, noPad)
	case AlgBase64URL:
		return encodeBase64Stream(br, bw, b64URLAlpha, noPad)
	case AlgBase32:
		return encodeBase32Stream(br, bw, b32StdAlpha, noPad)
	case AlgBase32Hex:
		return encodeBase32Stream(br, bw, b32HexAlpha, noPad)
	default:
		return errors.New("binx: unknown algorithm")
	}
}

func encodeHexStream(br *coreio.BufReader, bw *coreio.BufWriter, alpha string) error {
	in := make([]byte, 32*1024)
	out := make([]byte, 64*1024)
	for {
		n, err := br.ReadChunk(in)
		if n > 0 {
			for i := 0; i < n; i++ {
				b := in[i]
				out[2*i] = alpha[b>>4]
				out[2*i+1] = alpha[b&0x0F]
			}
			if werr := bw.WriteBytes(out[:2*n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return bw.Flush()
}

func encodeBase64Stream(br *coreio.BufReader, bw *coreio.BufWriter, alpha string, noPad bool) error {
	const chunkSize = 30720 // divisible by 3
	in := make([]byte, chunkSize+3)
	out := make([]byte, ((chunkSize+3)/3)*4)
	carry := 0

	for {
		n, err := br.ReadChunk(in[carry : carry+chunkSize])
		total := carry + n
		full := (total / 3) * 3
		if full > 0 {
			o := 0
			for i := 0; i < full; i += 3 {
				b0, b1, b2 := in[i], in[i+1], in[i+2]
				out[o] = alpha[b0>>2]
				out[o+1] = alpha[((b0&0x03)<<4)|(b1>>4)]
				out[o+2] = alpha[((b1&0x0F)<<2)|(b2>>6)]
				out[o+3] = alpha[b2&0x3F]
				o += 4
			}
			if werr := bw.WriteBytes(out[:o]); werr != nil {
				return werr
			}
		}
		rem := total - full
		for j := 0; j < rem; j++ {
			in[j] = in[full+j]
		}
		carry = rem

		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	if carry == 1 {
		b0 := in[0]
		out[0] = alpha[b0>>2]
		out[1] = alpha[(b0&0x03)<<4]
		if noPad {
			if err := bw.WriteBytes(out[:2]); err != nil {
				return err
			}
		} else {
			out[2] = '='
			out[3] = '='
			if err := bw.WriteBytes(out[:4]); err != nil {
				return err
			}
		}
	} else if carry == 2 {
		b0, b1 := in[0], in[1]
		out[0] = alpha[b0>>2]
		out[1] = alpha[((b0&0x03)<<4)|(b1>>4)]
		out[2] = alpha[(b1&0x0F)<<2]
		if noPad {
			if err := bw.WriteBytes(out[:3]); err != nil {
				return err
			}
		} else {
			out[3] = '='
			if err := bw.WriteBytes(out[:4]); err != nil {
				return err
			}
		}
	}
	return bw.Flush()
}

func encodeBase32Stream(br *coreio.BufReader, bw *coreio.BufWriter, alpha string, noPad bool) error {
	const chunkSize = 30720 // divisible by 5
	in := make([]byte, chunkSize+5)
	out := make([]byte, ((chunkSize+5)/5)*8)
	carry := 0

	for {
		n, err := br.ReadChunk(in[carry : carry+chunkSize])
		total := carry + n
		full := (total / 5) * 5
		if full > 0 {
			o := 0
			for i := 0; i < full; i += 5 {
				b0, b1, b2, b3, b4 := in[i], in[i+1], in[i+2], in[i+3], in[i+4]
				out[o] = alpha[b0>>3]
				out[o+1] = alpha[((b0&0x07)<<2)|(b1>>6)]
				out[o+2] = alpha[(b1>>1)&0x1F]
				out[o+3] = alpha[((b1&0x01)<<4)|(b2>>4)]
				out[o+4] = alpha[((b2&0x0F)<<1)|(b3>>7)]
				out[o+5] = alpha[(b3>>2)&0x1F]
				out[o+6] = alpha[((b3&0x03)<<3)|(b4>>5)]
				out[o+7] = alpha[b4&0x1F]
				o += 8
			}
			if werr := bw.WriteBytes(out[:o]); werr != nil {
				return werr
			}
		}
		rem := total - full
		for j := 0; j < rem; j++ {
			in[j] = in[full+j]
		}
		carry = rem

		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	if carry > 0 {
		tail := Base32Encode(in[:carry], alpha == b32HexAlpha, noPad)
		if err := bw.WriteString(tail); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// DecodeStream decodes an RFC 4648 encoded stream from br into raw binary bytes on bw,
// enforcing strict RFC 4648 §3.5 canonical trailing pad-bit validation.
func DecodeStream(br *coreio.BufReader, bw *coreio.BufWriter, alg Alg, noPad, ignoreWS bool) error {
	switch alg {
	case AlgHexUpper, AlgHexLower:
		return decodeHexStream(br, bw, ignoreWS)
	case AlgBase64:
		return decodeBase64Stream(br, bw, &b64StdDecTable, noPad, ignoreWS)
	case AlgBase64URL:
		return decodeBase64Stream(br, bw, &b64URLDecTable, noPad, ignoreWS)
	case AlgBase32:
		return decodeBase32Stream(br, bw, &b32StdDecTable, noPad, ignoreWS)
	case AlgBase32Hex:
		return decodeBase32Stream(br, bw, &b32HexDecTable, noPad, ignoreWS)
	default:
		return errors.New("binx: unknown algorithm")
	}
}

func decodeHexStream(br *coreio.BufReader, bw *coreio.BufWriter, ignoreWS bool) error {
	in := make([]byte, 32*1024)
	out := make([]byte, 16*1024)
	hasHi := false
	var hi byte

	for {
		n, err := br.ReadChunk(in)
		if n > 0 {
			o := 0
			for i := 0; i < n; i++ {
				b := in[i]
				if ignoreWS && isASCIIWS(b) {
					continue
				}
				v := hexDecTable[b]
				if v < 0 {
					return errors.New("binx: invalid hex character")
				}
				if !hasHi {
					hi = byte(v)
					hasHi = true
				} else {
					out[o] = (hi << 4) | byte(v)
					o++
					hasHi = false
					if o == len(out) {
						if werr := bw.WriteBytes(out[:o]); werr != nil {
							return werr
						}
						o = 0
					}
				}
			}
			if o > 0 {
				if werr := bw.WriteBytes(out[:o]); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if hasHi {
		return errors.New("binx: odd number of hex digits")
	}
	return bw.Flush()
}

func decodeBase64Stream(br *coreio.BufReader, bw *coreio.BufWriter, tbl *[256]int8, noPad, ignoreWS bool) error {
	in := make([]byte, 32*1024)
	out := make([]byte, 24*1024+4)
	var q [4]byte
	qlen := 0
	padCount := 0
	finished := false

	for {
		n, err := br.ReadChunk(in)
		if n > 0 {
			o := 0
			for i := 0; i < n; i++ {
				b := in[i]
				if ignoreWS && isASCIIWS(b) {
					continue
				}
				if finished {
					return errors.New("binx: trailing data after base64 padding")
				}
				if b == '=' {
					if noPad {
						return errors.New("binx: unexpected '=' padding in --no-pad mode")
					}
					padCount++
					qlen++
				} else {
					if padCount > 0 {
						return errors.New("binx: data character after '=' padding")
					}
					v := tbl[b]
					if v < 0 {
						return errors.New("binx: invalid base64 character")
					}
					q[qlen] = byte(v)
					qlen++
				}

				if qlen == 4 {
					switch padCount {
					case 0:
						out[o] = (q[0] << 2) | (q[1] >> 4)
						out[o+1] = ((q[1] & 0x0F) << 4) | (q[2] >> 2)
						out[o+2] = ((q[2] & 0x03) << 6) | q[3]
						o += 3
					case 1:
						if (q[2] & 0x03) != 0 {
							return errors.New("binx: non-zero trailing pad bits in base64")
						}
						out[o] = (q[0] << 2) | (q[1] >> 4)
						out[o+1] = ((q[1] & 0x0F) << 4) | (q[2] >> 2)
						o += 2
						finished = true
					case 2:
						if (q[1] & 0x0F) != 0 {
							return errors.New("binx: non-zero trailing pad bits in base64")
						}
						out[o] = (q[0] << 2) | (q[1] >> 4)
						o++
						finished = true
					default:
						return errors.New("binx: invalid base64 padding count")
					}
					qlen = 0
					padCount = 0
					if o >= len(out)-4 {
						if werr := bw.WriteBytes(out[:o]); werr != nil {
							return werr
						}
						o = 0
					}
				}
			}
			if o > 0 {
				if werr := bw.WriteBytes(out[:o]); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	if qlen == 0 {
		return bw.Flush()
	}
	if !noPad {
		return errors.New("binx: padded base64 input length not multiple of 4")
	}
	switch qlen {
	case 2:
		if (q[1] & 0x0F) != 0 {
			return errors.New("binx: non-zero trailing pad bits in unpadded base64")
		}
		out[0] = (q[0] << 2) | (q[1] >> 4)
		if err := bw.WriteBytes(out[:1]); err != nil {
			return err
		}
	case 3:
		if (q[2] & 0x03) != 0 {
			return errors.New("binx: non-zero trailing pad bits in unpadded base64")
		}
		out[0] = (q[0] << 2) | (q[1] >> 4)
		out[1] = ((q[1] & 0x0F) << 4) | (q[2] >> 2)
		if err := bw.WriteBytes(out[:2]); err != nil {
			return err
		}
	default:
		return errors.New("binx: invalid unpadded base64 tail length 1")
	}
	return bw.Flush()
}

func emitBase32Tail(q *[8]byte, dataChars int, dst []byte) (int, error) {
	switch dataChars {
	case 8:
		dst[0] = (q[0] << 3) | (q[1] >> 2)
		dst[1] = ((q[1] & 0x03) << 6) | (q[2] << 1) | (q[3] >> 4)
		dst[2] = ((q[3] & 0x0F) << 4) | (q[4] >> 1)
		dst[3] = ((q[4] & 0x01) << 7) | (q[5] << 2) | (q[6] >> 3)
		dst[4] = ((q[6] & 0x07) << 5) | q[7]
		return 5, nil
	case 7:
		if (q[6] & 0x07) != 0 {
			return 0, errors.New("binx: non-zero trailing pad bits in base32")
		}
		dst[0] = (q[0] << 3) | (q[1] >> 2)
		dst[1] = ((q[1] & 0x03) << 6) | (q[2] << 1) | (q[3] >> 4)
		dst[2] = ((q[3] & 0x0F) << 4) | (q[4] >> 1)
		dst[3] = ((q[4] & 0x01) << 7) | (q[5] << 2) | (q[6] >> 3)
		return 4, nil
	case 5:
		if (q[4] & 0x01) != 0 {
			return 0, errors.New("binx: non-zero trailing pad bits in base32")
		}
		dst[0] = (q[0] << 3) | (q[1] >> 2)
		dst[1] = ((q[1] & 0x03) << 6) | (q[2] << 1) | (q[3] >> 4)
		dst[2] = ((q[3] & 0x0F) << 4) | (q[4] >> 1)
		return 3, nil
	case 4:
		if (q[3] & 0x0F) != 0 {
			return 0, errors.New("binx: non-zero trailing pad bits in base32")
		}
		dst[0] = (q[0] << 3) | (q[1] >> 2)
		dst[1] = ((q[1] & 0x03) << 6) | (q[2] << 1) | (q[3] >> 4)
		return 2, nil
	case 2:
		if (q[1] & 0x03) != 0 {
			return 0, errors.New("binx: non-zero trailing pad bits in base32")
		}
		dst[0] = (q[0] << 3) | (q[1] >> 2)
		return 1, nil
	default:
		return 0, errors.New("binx: invalid base32 quantum length/padding")
	}
}

func decodeBase32Stream(br *coreio.BufReader, bw *coreio.BufWriter, tbl *[256]int8, noPad, ignoreWS bool) error {
	in := make([]byte, 32*1024)
	out := make([]byte, 20*1024+8)
	var q [8]byte
	qlen := 0
	padCount := 0
	finished := false

	for {
		n, err := br.ReadChunk(in)
		if n > 0 {
			o := 0
			for i := 0; i < n; i++ {
				b := in[i]
				if ignoreWS && isASCIIWS(b) {
					continue
				}
				if finished {
					return errors.New("binx: trailing data after base32 padding")
				}
				if b == '=' {
					if noPad {
						return errors.New("binx: unexpected '=' padding in --no-pad mode")
					}
					padCount++
					qlen++
				} else {
					if padCount > 0 {
						return errors.New("binx: data character after '=' padding")
					}
					v := tbl[b]
					if v < 0 {
						return errors.New("binx: invalid base32 character")
					}
					q[qlen] = byte(v)
					qlen++
				}

				if qlen == 8 {
					dataChars := 8 - padCount
					written, derr := emitBase32Tail(&q, dataChars, out[o:])
					if derr != nil {
						return derr
					}
					o += written
					if padCount > 0 {
						finished = true
					}
					qlen = 0
					padCount = 0
					if o >= len(out)-8 {
						if werr := bw.WriteBytes(out[:o]); werr != nil {
							return werr
						}
						o = 0
					}
				}
			}
			if o > 0 {
				if werr := bw.WriteBytes(out[:o]); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	if qlen == 0 {
		return bw.Flush()
	}
	if !noPad {
		return errors.New("binx: padded base32 input length not multiple of 8")
	}
	written, derr := emitBase32Tail(&q, qlen, out[:])
	if derr != nil {
		return derr
	}
	if err := bw.WriteBytes(out[:written]); err != nil {
		return err
	}
	return bw.Flush()
}

func appendHexOffset8(dst []byte, off uint64) []byte {
	var tmp [16]byte
	i := len(tmp)
	for {
		i--
		tmp[i] = hexLowerAlpha[off&0xF]
		off >>= 4
		if off == 0 && len(tmp)-i >= 8 {
			break
		}
	}
	return append(dst, tmp[i:]...)
}

// Hexdump writes a canonical streaming hexdump (`offset  hex...  |ascii|`) with width in [1..64].
func Hexdump(br *coreio.BufReader, bw *coreio.BufWriter, width int) error {
	if width < 1 || width > 64 {
		return errors.New("binx: hexdump width must be in [1..64]")
	}
	row := make([]byte, width)
	line := make([]byte, 0, 16+width*4+8)
	var offset uint64

	for {
		got := 0
		var readErr error
		for got < width {
			n, err := br.ReadChunk(row[got:])
			got += n
			if err != nil {
				readErr = err
				break
			}
		}
		if got > 0 {
			line = line[:0]
			line = appendHexOffset8(line, offset)
			line = append(line, ' ', ' ')
			for i := 0; i < width; i++ {
				if i > 0 {
					line = append(line, ' ')
				}
				if i < got {
					b := row[i]
					line = append(line, hexLowerAlpha[b>>4], hexLowerAlpha[b&0x0F])
				} else {
					line = append(line, ' ', ' ')
				}
			}
			line = append(line, ' ', ' ', '|')
			for i := 0; i < got; i++ {
				b := row[i]
				if b >= 0x20 && b <= 0x7E {
					line = append(line, b)
				} else {
					line = append(line, '.')
				}
			}
			line = append(line, '|', '\n')
			if err := bw.WriteBytes(line); err != nil {
				return err
			}
			offset += uint64(got)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return bw.Flush()
}

type bytesReader struct {
	data []byte
	pos  int
}

func (r *bytesReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

type memWriter struct {
	data []byte
}

func (m *memWriter) Write(p []byte) (int, error) {
	m.data = append(m.data, p...)
	return len(p), nil
}
