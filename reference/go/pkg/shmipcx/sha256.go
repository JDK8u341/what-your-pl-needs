package shmipcx

// Minimal clean-room FIPS 180-4 streaming SHA-256 (zero crypto/* imports).

var sha256K = [64]uint32{
	0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
	0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
	0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
	0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
	0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
	0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
	0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
	0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
}

type sha256Hasher struct {
	h   [8]uint32
	x   [64]byte
	nx  int
	len uint64
}

func newSHA256() *sha256Hasher {
	return &sha256Hasher{
		h: [8]uint32{
			0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
			0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
		},
	}
}

func rotr32(x uint32, n uint) uint32 { return (x >> n) | (x << (32 - n)) }

func (d *sha256Hasher) block(p []byte) {
	var w [64]uint32
	for len(p) >= 64 {
		for i := 0; i < 16; i++ {
			w[i] = uint32(p[i*4])<<24 | uint32(p[i*4+1])<<16 | uint32(p[i*4+2])<<8 | uint32(p[i*4+3])
		}
		for i := 16; i < 64; i++ {
			s0 := rotr32(w[i-15], 7) ^ rotr32(w[i-15], 18) ^ (w[i-15] >> 3)
			s1 := rotr32(w[i-2], 17) ^ rotr32(w[i-2], 19) ^ (w[i-2] >> 10)
			w[i] = w[i-16] + s0 + w[i-7] + s1
		}
		a, b, c, d0, e, f, g, h := d.h[0], d.h[1], d.h[2], d.h[3], d.h[4], d.h[5], d.h[6], d.h[7]
		for i := 0; i < 64; i++ {
			S1 := rotr32(e, 6) ^ rotr32(e, 11) ^ rotr32(e, 25)
			ch := (e & f) ^ (^e & g)
			t1 := h + S1 + ch + sha256K[i] + w[i]
			S0 := rotr32(a, 2) ^ rotr32(a, 13) ^ rotr32(a, 22)
			maj := (a & b) ^ (a & c) ^ (b & c)
			t2 := S0 + maj
			h, g, f, e, d0, c, b, a = g, f, e, d0+t1, c, b, a, t1+t2
		}
		d.h[0] += a
		d.h[1] += b
		d.h[2] += c
		d.h[3] += d0
		d.h[4] += e
		d.h[5] += f
		d.h[6] += g
		d.h[7] += h
		p = p[64:]
	}
}

func (d *sha256Hasher) Write(p []byte) {
	d.len += uint64(len(p))
	if d.nx > 0 {
		n := copy(d.x[d.nx:], p)
		d.nx += n
		if d.nx == 64 {
			d.block(d.x[:])
			d.nx = 0
		}
		p = p[n:]
	}
	if len(p) >= 64 {
		n := len(p) &^ 63
		d.block(p[:n])
		p = p[n:]
	}
	if len(p) > 0 {
		d.nx = copy(d.x[:], p)
	}
}

func (d *sha256Hasher) SumHex() string {
	var tmp [64]byte
	copy(tmp[:], d.x[:d.nx])
	nx := d.nx
	tmp[nx] = 0x80
	nx++
	if nx > 56 {
		for i := nx; i < 64; i++ {
			tmp[i] = 0
		}
		d.block(tmp[:])
		nx = 0
	}
	for i := nx; i < 56; i++ {
		tmp[i] = 0
	}
	bitLen := d.len << 3
	for i := 0; i < 8; i++ {
		tmp[56+i] = byte(bitLen >> (56 - 8*i))
	}
	d.block(tmp[:])

	const hexDigits = "0123456789abcdef"
	var out [64]byte
	for i, s := range d.h {
		out[i*8+0] = hexDigits[(s>>28)&0xF]
		out[i*8+1] = hexDigits[(s>>24)&0xF]
		out[i*8+2] = hexDigits[(s>>20)&0xF]
		out[i*8+3] = hexDigits[(s>>16)&0xF]
		out[i*8+4] = hexDigits[(s>>12)&0xF]
		out[i*8+5] = hexDigits[(s>>8)&0xF]
		out[i*8+6] = hexDigits[(s>>4)&0xF]
		out[i*8+7] = hexDigits[s&0xF]
	}
	return string(out[:])
}
