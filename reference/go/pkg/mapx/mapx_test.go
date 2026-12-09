package mapx

import (
	"fmt"
	"testing"
)

func TestMapBasicAndBackwardShiftDelete(t *testing.T) {
	m := NewStringMap[int]()
	const n = 5000
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("user_%06d", i)
		if _, replaced := m.Put(k, i); replaced {
			t.Fatalf("unexpected replace for %s", k)
		}
	}
	if m.Len() != n {
		t.Fatalf("Len = %d, want %d", m.Len(), n)
	}

	// Delete every even key and verify all odd keys remain reachable despite probe chain shifts.
	for i := 0; i < n; i += 2 {
		k := fmt.Sprintf("user_%06d", i)
		old, ok := m.Delete(k)
		if !ok || old != i {
			t.Fatalf("Delete(%s) = (%d, %v), want (%d, true)", k, old, ok, i)
		}
	}
	if m.Len() != n/2 {
		t.Fatalf("Len after delete = %d, want %d", m.Len(), n/2)
	}
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("user_%06d", i)
		v, ok := m.Get(k)
		if i%2 == 0 {
			if ok {
				t.Fatalf("deleted key %s still present", k)
			}
		} else {
			if !ok || v != i {
				t.Fatalf("remaining key %s = (%d, %v), want (%d, true)", k, v, ok, i)
			}
		}
	}
}

func TestIncrementBytesAndHighCardinality(t *testing.T) {
	m := NewStringMap[uint64]()
	for round := 0; round < 3; round++ {
		for i := 0; i < 20000; i++ {
			k := []byte(fmt.Sprintf("key_%06d", i))
			IncrementBytes(m, k)
		}
	}
	if m.Len() != 20000 {
		t.Fatalf("Len = %d, want 20000", m.Len())
	}
	if v, ok := m.Get("key_012345"); !ok || v != 3 {
		t.Fatalf("Get(key_012345) = (%d, %v), want (3, true)", v, ok)
	}
}
