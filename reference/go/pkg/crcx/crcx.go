package crcx

import (
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

const (
	PolyIEEE       uint32 = 0xEDB88320
	PolyCastagnoli uint32 = 0x82F63B78
	adlerMod       uint32 = 65521
	adlerNMax             = 5552
)

var (
	ieeeTable       [256]uint32
	castagnoliTable [256]uint32
)

func init() {
	// Keep explicit DAG reference to #12 clispec.
	_ = clispec.FlagSpec{}
	ieeeTable = makeTable(PolyIEEE)
	castagnoliTable = makeTable(PolyCastagnoli)
}

func makeTable(poly uint32) [256]uint32 {
	var tbl [256]uint32
	for i := 0; i < 256; i++ {
		c := uint32(i)
		for bit := 0; bit < 8; bit++ {
			if (c & 1) != 0 {
				c = (c >> 1) ^ poly
			} else {
				c >>= 1
			}
		}
		tbl[i] = c
	}
	return tbl
}

// Hasher is the streaming incremental 32-bit checksum interface.
type Hasher interface {
	Init()
	Update(chunk []byte)
	Final() uint32
}

// CRC32 computes streaming IEEE 802.3 / RFC 1952 CRC-32.
type CRC32 struct {
	state uint32
}

// NewCRC32 returns an initialized IEEE CRC-32 streaming hasher.
func NewCRC32() *CRC32 {
	h := &CRC32{}
	h.Init()
	return h
}

func (h *CRC32) Init() {
	h.state = 0xFFFFFFFF
}

func (h *CRC32) Update(chunk []byte) {
	c := h.state
	for i := 0; i < len(chunk); i++ {
		c = (c >> 8) ^ ieeeTable[(c^uint32(chunk[i]))&0xFF]
	}
	h.state = c
}

func (h *CRC32) Final() uint32 {
	return h.state ^ 0xFFFFFFFF
}

// SumCRC32 computes one-shot IEEE CRC-32 over data.
func SumCRC32(data []byte) uint32 {
	h := NewCRC32()
	h.Update(data)
	return h.Final()
}

// CRC32C computes streaming Castagnoli (iSCSI) CRC-32C.
type CRC32C struct {
	state uint32
}

// NewCRC32C returns an initialized Castagnoli CRC-32C streaming hasher.
func NewCRC32C() *CRC32C {
	h := &CRC32C{}
	h.Init()
	return h
}

func (h *CRC32C) Init() {
	h.state = 0xFFFFFFFF
}

func (h *CRC32C) Update(chunk []byte) {
	c := h.state
	for i := 0; i < len(chunk); i++ {
		c = (c >> 8) ^ castagnoliTable[(c^uint32(chunk[i]))&0xFF]
	}
	h.state = c
}

func (h *CRC32C) Final() uint32 {
	return h.state ^ 0xFFFFFFFF
}

// SumCRC32C computes one-shot Castagnoli CRC-32C over data.
func SumCRC32C(data []byte) uint32 {
	h := NewCRC32C()
	h.Update(data)
	return h.Final()
}

// Adler32 computes streaming RFC 1950 Adler-32 using deferred modulo (NMAX=5552).
type Adler32 struct {
	s1 uint32
	s2 uint32
}

// NewAdler32 returns an initialized RFC 1950 Adler-32 streaming hasher.
func NewAdler32() *Adler32 {
	h := &Adler32{}
	h.Init()
	return h
}

func (h *Adler32) Init() {
	h.s1 = 1
	h.s2 = 0
}

func (h *Adler32) Update(chunk []byte) {
	s1, s2 := h.s1, h.s2
	pos := 0
	n := len(chunk)
	for pos < n {
		end := pos + adlerNMax
		if end > n {
			end = n
		}
		for pos < end {
			s1 += uint32(chunk[pos])
			s2 += s1
			pos++
		}
		s1 %= adlerMod
		s2 %= adlerMod
	}
	h.s1, h.s2 = s1, s2
}

func (h *Adler32) Final() uint32 {
	return (h.s2 << 16) | h.s1
}

// SumAdler32 computes one-shot RFC 1950 Adler-32 over data.
func SumAdler32(data []byte) uint32 {
	h := NewAdler32()
	h.Update(data)
	return h.Final()
}

// FormatHex32 encodes a 32-bit checksum as 8 lowercase hex digits using #21 binx.
func FormatHex32(v uint32) string {
	var b [4]byte
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
	return binx.HexEncodeLower(b[:])
}

// StreamHash feeds all bytes from br into h in bounded 32 KiB chunks and returns Final().
func StreamHash(br *coreio.BufReader, h Hasher) (uint32, error) {
	h.Init()
	buf := make([]byte, 32*1024)
	for {
		n, err := br.ReadChunk(buf)
		if n > 0 {
			h.Update(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return h.Final(), nil
}
