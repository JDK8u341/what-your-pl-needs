package ringbuf

import (
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

// ByteRing is a fixed-capacity circular byte buffer supporting O(K) streaming tail windows
// and sliding-window codecs.
type ByteRing struct {
	cap      int
	buf      []byte
	writePos int
	total    int64
}

// NewByteRing creates a ByteRing bounded to cap bytes (cap <= 0 discards all writes).
func NewByteRing(cap int) *ByteRing {
	if cap < 0 {
		cap = 0
	}
	initAlloc := cap
	if initAlloc > 65536 {
		initAlloc = 65536
	}
	var buf []byte
	if cap > 0 {
		if initAlloc == cap {
			buf = make([]byte, cap)
		} else {
			buf = make([]byte, 0, initAlloc)
		}
	}
	return &ByteRing{
		cap: cap,
		buf: buf,
	}
}

// Cap returns the maximum capacity in bytes.
func (r *ByteRing) Cap() int { return r.cap }

// Len returns the number of valid bytes currently stored (<= Cap()).
func (r *ByteRing) Len() int {
	if r.total < int64(r.cap) {
		return int(r.total)
	}
	return r.cap
}

// TotalWritten returns the total number of bytes fed to Write.
func (r *ByteRing) TotalWritten() int64 { return r.total }

// Write appends p to the ring, overwriting the oldest bytes when full.
func (r *ByteRing) Write(p []byte) {
	n := len(p)
	if n == 0 || r.cap == 0 {
		return
	}
	r.total += int64(n)

	// Lazy growth path when cap was large (> 65536) and buf hasn't reached cap yet.
	if len(r.buf) < r.cap {
		if n >= r.cap {
			r.buf = make([]byte, r.cap)
			copy(r.buf, p[n-r.cap:])
			r.writePos = 0
			return
		}
		if len(r.buf)+n <= r.cap {
			r.buf = append(r.buf, p...)
			r.writePos = len(r.buf)
			if r.writePos == r.cap {
				r.writePos = 0
			}
			return
		}
		// Crossing cap for the first time: expand to full cap and wrap remaining.
		oldLen := len(r.buf)
		full := make([]byte, r.cap)
		copy(full, r.buf)
		r.buf = full
		r.writePos = oldLen
	}

	if n >= r.cap {
		copy(r.buf, p[n-r.cap:])
		r.writePos = 0
		return
	}
	first := r.cap - r.writePos
	if n < first {
		first = n
	}
	copy(r.buf[r.writePos:r.writePos+first], p[:first])
	rem := n - first
	if rem > 0 {
		copy(r.buf[:rem], p[first:])
	}
	r.writePos = (r.writePos + n) % r.cap
}

// WriteTo writes the stored bytes from oldest to newest into w.
func (r *ByteRing) WriteTo(w *coreio.BufWriter) error {
	if r.cap == 0 || r.total == 0 {
		return nil
	}
	if r.total < int64(r.cap) {
		return w.WriteBytes(r.buf[:int(r.total)])
	}
	if err := w.WriteBytes(r.buf[r.writePos:r.cap]); err != nil {
		return err
	}
	if r.writePos > 0 {
		return w.WriteBytes(r.buf[:r.writePos])
	}
	return nil
}

// Bytes returns a newly allocated slice containing all stored bytes from oldest to newest.
func (r *ByteRing) Bytes() []byte {
	l := r.Len()
	if l == 0 {
		return nil
	}
	out := make([]byte, l)
	if r.total < int64(r.cap) {
		copy(out, r.buf[:l])
		return out
	}
	first := copy(out, r.buf[r.writePos:r.cap])
	copy(out[first:], r.buf[:r.writePos])
	return out
}

// ItemRing is a bounded circular queue of arbitrary items of capacity K.
type ItemRing[T any] struct {
	cap   int
	slots []T
	head  int
	count int
}

// NewItemRing creates an ItemRing bounded to cap items (cap <= 0 discards all pushes).
func NewItemRing[T any](cap int) *ItemRing[T] {
	if cap < 0 {
		cap = 0
	}
	initCap := cap
	if initCap > 1024 {
		initCap = 1024
	}
	var slots []T
	if initCap > 0 {
		slots = make([]T, 0, initCap)
	}
	return &ItemRing[T]{
		cap:   cap,
		slots: slots,
	}
}

// Cap returns the maximum item capacity.
func (r *ItemRing[T]) Cap() int { return r.cap }

// Len returns the number of items currently stored.
func (r *ItemRing[T]) Len() int { return r.count }

// PushOverwrite appends item, evicting and returning the oldest overwritten item if full.
func (r *ItemRing[T]) PushOverwrite(item T) (evicted T, wasEvicted bool) {
	if r.cap == 0 {
		return evicted, false
	}
	if r.count < r.cap {
		r.slots = append(r.slots, item)
		r.count++
		return evicted, false
	}
	evicted = r.slots[r.head]
	r.slots[r.head] = item
	r.head = (r.head + 1) % r.cap
	return evicted, true
}

// ForEach invokes fn for each stored item from oldest to newest.
func (r *ItemRing[T]) ForEach(fn func(item T) error) error {
	for i := 0; i < r.count; i++ {
		idx := (r.head + i) % len(r.slots)
		if err := fn(r.slots[idx]); err != nil {
			return err
		}
	}
	return nil
}

// HeadLines copies the first k lines from r to w in O(1) memory.
func HeadLines(r *coreio.BufReader, w *coreio.BufWriter, k uint64) error {
	if k == 0 {
		return nil
	}
	var chunk [coreio.DefaultBufSize]byte
	var lines uint64
	for lines < k {
		n, err := r.ReadChunk(chunk[:])
		if n > 0 {
			pos := 0
			for pos < n && lines < k {
				nlRel := coreio.IndexByte(chunk[pos:n], '\n')
				if nlRel >= 0 {
					end := pos + nlRel + 1
					if werr := w.WriteBytes(chunk[pos:end]); werr != nil {
						return werr
					}
					pos = end
					lines++
				} else {
					if werr := w.WriteBytes(chunk[pos:n]); werr != nil {
						return werr
					}
					pos = n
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
	return nil
}

// HeadBytes copies the first k raw bytes from r to w in O(1) memory.
func HeadBytes(r *coreio.BufReader, w *coreio.BufWriter, k uint64) error {
	if k == 0 {
		return nil
	}
	var chunk [coreio.DefaultBufSize]byte
	rem := k
	for rem > 0 {
		want := len(chunk)
		if rem < uint64(want) {
			want = int(rem)
		}
		n, err := r.ReadChunk(chunk[:want])
		if n > 0 {
			if werr := w.WriteBytes(chunk[:n]); werr != nil {
				return werr
			}
			rem -= uint64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func drainDiscard(r *coreio.BufReader) error {
	var chunk [coreio.DefaultBufSize]byte
	for {
		_, err := r.ReadChunk(chunk[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// TailLines writes the last k lines of r to w using an O(K) bounded ItemRing.
func TailLines(r *coreio.BufReader, w *coreio.BufWriter, k uint64) error {
	if k == 0 {
		return drainDiscard(r)
	}
	maxInt := int(^uint(0) >> 1)
	capK := maxInt
	if k < uint64(maxInt) {
		capK = int(k)
	}
	ring := NewItemRing[[]byte](capK)
	var scratch []byte

	for {
		line, err := r.ReadLineInto(scratch)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		evicted, wasEvicted := ring.PushOverwrite(line)
		if wasEvicted && cap(evicted) <= 65536 {
			scratch = evicted[:0]
		} else {
			scratch = nil
		}
	}

	return ring.ForEach(func(line []byte) error {
		return w.WriteBytes(line)
	})
}

// TailLinesFrom discards the first max(0, startLine-1) lines and streams the rest in O(1) memory.
func TailLinesFrom(r *coreio.BufReader, w *coreio.BufWriter, startLine uint64) error {
	var skip uint64
	if startLine > 1 {
		skip = startLine - 1
	}
	var chunk [coreio.DefaultBufSize]byte
	for {
		n, err := r.ReadChunk(chunk[:])
		if n > 0 {
			pos := 0
			for skip > 0 && pos < n {
				nlRel := coreio.IndexByte(chunk[pos:n], '\n')
				if nlRel < 0 {
					pos = n
					break
				}
				pos += nlRel + 1
				skip--
			}
			if pos < n {
				if werr := w.WriteBytes(chunk[pos:n]); werr != nil {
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
	return nil
}

// TailBytes writes the last k raw bytes of r to w using an O(K) bounded ByteRing.
func TailBytes(r *coreio.BufReader, w *coreio.BufWriter, k uint64) error {
	if k == 0 {
		return drainDiscard(r)
	}
	maxInt := int(^uint(0) >> 1)
	capK := maxInt
	if k < uint64(maxInt) {
		capK = int(k)
	}
	ring := NewByteRing(capK)
	var chunk [coreio.DefaultBufSize]byte
	for {
		n, err := r.ReadChunk(chunk[:])
		if n > 0 {
			ring.Write(chunk[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return ring.WriteTo(w)
}
