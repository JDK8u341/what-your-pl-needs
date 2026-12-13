package mapx

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

const (
	minCap      = 4
	fnvOffset64 = uint64(0xcbf29ce484222325)
	fnvPrime64  = uint64(0x100000001b3)
)

// HashBytes64 computes an avalanche-mixed 64-bit FNV-1a hash over raw bytes.
func HashBytes64(b []byte) uint64 {
	h := fnvOffset64
	for i := 0; i < len(b); i++ {
		h ^= uint64(b[i])
		h *= fnvPrime64
	}
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

// HashString64 computes the same avalanche-mixed 64-bit hash over string bytes without allocating.
func HashString64(s string) uint64 {
	h := fnvOffset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

func equalString(a, b string) bool {
	return a == b
}

// Entry is a key-value pair returned by Map.Entries.
type Entry[K any, V any] struct {
	Key   K
	Value V
}

// slot stores a single open-addressed entry.
// hash == 0 marks an empty slot; real hashes of 0 are remapped to 1.
type slot[K any, V any] struct {
	hash  uint64
	key   K
	value V
}

// Map is a clean-room open-addressing hash map using linear probing,
// lazy power-of-2 allocation (minCap=4), dynamic resizing at 0.75 load factor,
// and backward-shift deletion (no tombstones).
type Map[K any, V any] struct {
	slots  []slot[K, V]
	length int
	hashFn func(K) uint64
	eqFn   func(K, K) bool
}

// New creates a Map with caller-provided hash and equality functions (lazy allocation).
func New[K any, V any](hashFn func(K) uint64, eqFn func(K, K) bool) *Map[K, V] {
	return &Map[K, V]{
		hashFn: hashFn,
		eqFn:   eqFn,
	}
}

// NewCap creates a Map sized to hold at least hint entries before resizing.
func NewCap[K any, V any](hint int, hashFn func(K) uint64, eqFn func(K, K) bool) *Map[K, V] {
	if hint <= 0 {
		return New[K, V](hashFn, eqFn)
	}
	capSize := minCap
	target := (hint*4)/3 + 1
	for capSize < target {
		capSize <<= 1
	}
	return &Map[K, V]{
		slots:  make([]slot[K, V], capSize),
		hashFn: hashFn,
		eqFn:   eqFn,
	}
}

// NewStringMap creates an open-addressing hash map keyed by string.
func NewStringMap[V any]() *Map[string, V] {
	return New[string, V](HashString64, equalString)
}

// NewStringMapCap creates a string-keyed Map pre-sized for hint entries.
func NewStringMapCap[V any](hint int) *Map[string, V] {
	return NewCap[string, V](hint, HashString64, equalString)
}

// NewBytesMap creates an open-addressing hash map keyed by []byte.
func NewBytesMap[V any]() *Map[[]byte, V] {
	return New[[]byte, V](HashBytes64, coreio.EqualBytes)
}

// Len returns the number of entries stored in m.
func (m *Map[K, V]) Len() int {
	return m.length
}

func (m *Map[K, V]) hashKey(key K) uint64 {
	h := m.hashFn(key)
	if h == 0 {
		return 1
	}
	return h
}

func (m *Map[K, V]) maybeGrow() {
	if len(m.slots) == 0 {
		m.slots = make([]slot[K, V], minCap)
		return
	}
	if (m.length+1)*4 <= len(m.slots)*3 {
		return
	}
	m.resize(len(m.slots) * 2)
}

func (m *Map[K, V]) resize(newCap int) {
	if newCap < minCap {
		newCap = minCap
	}
	newSlots := make([]slot[K, V], newCap)
	mask := uint64(newCap - 1)
	for i := range m.slots {
		if m.slots[i].hash == 0 {
			continue
		}
		idx := m.slots[i].hash & mask
		for newSlots[idx].hash != 0 {
			idx = (idx + 1) & mask
		}
		newSlots[idx] = m.slots[i]
	}
	m.slots = newSlots
}

// Get retrieves the value associated with key.
func (m *Map[K, V]) Get(key K) (V, bool) {
	var zero V
	if m.length == 0 {
		return zero, false
	}
	h := m.hashKey(key)
	mask := uint64(len(m.slots) - 1)
	idx := h & mask
	for {
		s := &m.slots[idx]
		if s.hash == 0 {
			return zero, false
		}
		if s.hash == h && m.eqFn(s.key, key) {
			return s.value, true
		}
		idx = (idx + 1) & mask
	}
}

// Has reports whether key exists in m.
func (m *Map[K, V]) Has(key K) bool {
	_, ok := m.Get(key)
	return ok
}

// Put inserts or replaces the value for key, returning the previous value if replaced.
func (m *Map[K, V]) Put(key K, val V) (V, bool) {
	m.maybeGrow()
	h := m.hashKey(key)
	mask := uint64(len(m.slots) - 1)
	idx := h & mask
	for {
		s := &m.slots[idx]
		if s.hash == 0 {
			s.hash = h
			s.key = key
			s.value = val
			m.length++
			var zero V
			return zero, false
		}
		if s.hash == h && m.eqFn(s.key, key) {
			old := s.value
			s.value = val
			return old, true
		}
		idx = (idx + 1) & mask
	}
}

// Update atomically looks up key and sets its value to fn(currentValue, existed).
func (m *Map[K, V]) Update(key K, fn func(cur V, exists bool) V) {
	m.maybeGrow()
	h := m.hashKey(key)
	mask := uint64(len(m.slots) - 1)
	idx := h & mask
	for {
		s := &m.slots[idx]
		if s.hash == 0 {
			var zero V
			s.hash = h
			s.key = key
			s.value = fn(zero, false)
			m.length++
			return
		}
		if s.hash == h && m.eqFn(s.key, key) {
			s.value = fn(s.value, true)
			return
		}
		idx = (idx + 1) & mask
	}
}

// Delete removes key using backward-shift deletion (no tombstones).
func (m *Map[K, V]) Delete(key K) (V, bool) {
	var zero V
	if m.length == 0 {
		return zero, false
	}
	h := m.hashKey(key)
	mask := uint64(len(m.slots) - 1)
	idx := h & mask
	for {
		s := &m.slots[idx]
		if s.hash == 0 {
			return zero, false
		}
		if s.hash == h && m.eqFn(s.key, key) {
			old := s.value
			m.deleteAt(idx, mask)
			return old, true
		}
		idx = (idx + 1) & mask
	}
}

func (m *Map[K, V]) deleteAt(idx, mask uint64) {
	m.length--
	cur := idx
	next := (cur + 1) & mask
	for m.slots[next].hash != 0 {
		ideal := m.slots[next].hash & mask
		// Shift next backward into cur iff cur lies cyclically between ideal and next (inclusive of ideal).
		if ((cur - ideal) & mask) < ((next - ideal) & mask) {
			m.slots[cur] = m.slots[next]
			cur = next
		}
		next = (next + 1) & mask
	}
	var empty slot[K, V]
	m.slots[cur] = empty
}

// Entries collects all stored key-value pairs into a slice.
func (m *Map[K, V]) Entries() []Entry[K, V] {
	if m.length == 0 {
		return nil
	}
	out := make([]Entry[K, V], 0, m.length)
	for i := range m.slots {
		if m.slots[i].hash != 0 {
			out = append(out, Entry[K, V]{
				Key:   m.slots[i].key,
				Value: m.slots[i].value,
			})
		}
	}
	return out
}

// ForEach visits every occupied entry in m.
func (m *Map[K, V]) ForEach(fn func(key K, val V)) {
	for i := range m.slots {
		if m.slots[i].hash != 0 {
			fn(m.slots[i].key, m.slots[i].value)
		}
	}
}

func equalStringBytes(s string, b []byte) bool {
	if len(s) != len(b) {
		return false
	}
	for i := 0; i < len(b); i++ {
		if s[i] != b[i] {
			return false
		}
	}
	return true
}

// IncrementBytes increments the uint64 counter for raw byte key in a string-keyed Map,
// avoiding string heap allocation whenever key is already present.
func IncrementBytes(m *Map[string, uint64], key []byte) {
	m.maybeGrow()
	h := HashBytes64(key)
	if h == 0 {
		h = 1
	}
	mask := uint64(len(m.slots) - 1)
	idx := h & mask
	for {
		s := &m.slots[idx]
		if s.hash == 0 {
			s.hash = h
			s.key = string(key)
			s.value = 1
			m.length++
			return
		}
		if s.hash == h && equalStringBytes(s.key, key) {
			s.value++
			return
		}
		idx = (idx + 1) & mask
	}
}
