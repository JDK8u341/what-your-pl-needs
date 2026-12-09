package envx

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// EnvEntry represents a single KEY=VAL binding.
type EnvEntry struct {
	Key   string
	Value string
}

// Overlay is an immutable sorted environment overlay supporting O(log E) lookups
// without depending on hash maps (which unlock in #05).
type Overlay struct {
	entries []EnvEntry
}

type indexedEntry struct {
	key string
	val string
	seq int
}

// OverlayEnv builds a sorted immutable environment table from baseEnv ("KEY=VAL" strings)
// and explicit overrides. Later entries override earlier entries for the same key.
func OverlayEnv(baseEnv []string, overrides []EnvEntry) *Overlay {
	all := make([]indexedEntry, 0, len(baseEnv)+len(overrides))
	seq := 0
	for _, raw := range baseEnv {
		eq := coreio.IndexByteString(raw, '=')
		if eq <= 0 {
			continue
		}
		all = append(all, indexedEntry{
			key: raw[:eq],
			val: raw[eq+1:],
			seq: seq,
		})
		seq++
	}
	for _, ov := range overrides {
		all = append(all, indexedEntry{
			key: ov.Key,
			val: ov.Value,
			seq: seq,
		})
		seq++
	}

	sortIndexedEntries(all)

	// Deduplicate keeping the highest seq (latest override) for each key.
	dedup := make([]EnvEntry, 0, len(all))
	for i := 0; i < len(all); i++ {
		if i+1 < len(all) && all[i].key == all[i+1].key {
			continue
		}
		dedup = append(dedup, EnvEntry{Key: all[i].key, Value: all[i].val})
	}
	return &Overlay{entries: dedup}
}

// Lookup returns (value, true) if key is present in the overlay (even if empty),
// or ("", false) if unset.
func (o *Overlay) Lookup(key string) (string, bool) {
	if o == nil {
		return "", false
	}
	lo, hi := 0, len(o.entries)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		cmp := coreio.CompareStrings(o.entries[mid].Key, key)
		if cmp == 0 {
			return o.entries[mid].Value, true
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return "", false
}

func sortIndexedEntries(items []indexedEntry) {
	n := len(items)
	if n <= 1 {
		return
	}
	src := items
	dst := make([]indexedEntry, n)
	swapped := false
	for width := 1; width < n; width *= 2 {
		for left := 0; left < n; left += 2 * width {
			mid := left + width
			if mid > n {
				mid = n
			}
			right := left + 2*width
			if right > n {
				right = n
			}
			i, j, k := left, mid, left
			for i < mid && j < right {
				c := coreio.CompareStrings(src[i].key, src[j].key)
				if c < 0 || (c == 0 && src[i].seq <= src[j].seq) {
					dst[k] = src[i]
					i++
				} else {
					dst[k] = src[j]
					j++
				}
				k++
			}
			for i < mid {
				dst[k] = src[i]
				i++
				k++
			}
			for j < right {
				dst[k] = src[j]
				j++
				k++
			}
		}
		src, dst = dst, src
		swapped = !swapped
	}
	if swapped {
		copy(items, src)
	}
}

func isIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

// ExpandTemplate streams r to w in a single left-to-right pass, expanding POSIX
// ${VAR}, ${VAR:-WORD}, ${VAR-WORD}, ${VAR:?MSG}, ${VAR?MSG}, and $$ escapes.
// Expanded values are emitted verbatim and never re-scanned.
func ExpandTemplate(r *coreio.BufReader, w *coreio.BufWriter, lookup func(string) (string, bool), strict bool) error {
	var exprBuf []byte

	for {
		b, err := r.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		if b != '$' {
			if werr := w.WriteByte(b); werr != nil {
				return werr
			}
			continue
		}

		next, perr := r.PeekByte()
		if perr == io.EOF {
			if werr := w.WriteByte('$'); werr != nil {
				return werr
			}
			break
		}
		if perr != nil {
			return perr
		}

		if next == '$' {
			_, _ = r.ReadByte()
			if werr := w.WriteByte('$'); werr != nil {
				return werr
			}
			continue
		}

		if next == '{' {
			_, _ = r.ReadByte() // consume '{'
			exprBuf = exprBuf[:0]
			closed := false
			for {
				c, cerr := r.ReadByte()
				if cerr == io.EOF {
					break
				}
				if cerr != nil {
					return cerr
				}
				if c == '}' {
					closed = true
					break
				}
				exprBuf = append(exprBuf, c)
			}
			if !closed {
				return errors.New("unclosed ${ expression")
			}
			if err := evalAndWrite(exprBuf, w, lookup, strict); err != nil {
				return err
			}
			continue
		}

		if werr := w.WriteByte('$'); werr != nil {
			return werr
		}
	}

	return w.Flush()
}

func evalAndWrite(expr []byte, w *coreio.BufWriter, lookup func(string) (string, bool), strict bool) error {
	// Parse NAME = [A-Za-z_][A-Za-z0-9_]*
	i := 0
	if len(expr) > 0 && isIdentStart(expr[0]) {
		i = 1
		for i < len(expr) && isIdentCont(expr[i]) {
			i++
		}
	}
	if i == 0 {
		return errors.New("invalid variable name in ${" + sanitizeDiag(expr) + "}")
	}
	name := string(expr[:i])
	rest := expr[i:]

	val, exists := lookup(name)

	if len(rest) == 0 {
		if !exists && strict {
			return errors.New("unset variable: " + name)
		}
		if exists {
			return w.WriteString(val)
		}
		return nil
	}

	if len(rest) >= 2 && rest[0] == ':' && rest[1] == '-' {
		if exists && len(val) > 0 {
			return w.WriteString(val)
		}
		return w.WriteBytes(rest[2:])
	}
	if rest[0] == '-' {
		if exists {
			return w.WriteString(val)
		}
		return w.WriteBytes(rest[1:])
	}
	if len(rest) >= 2 && rest[0] == ':' && rest[1] == '?' {
		if exists && len(val) > 0 {
			return w.WriteString(val)
		}
		msg := rest[2:]
		if len(msg) == 0 {
			return errors.New(name + ": parameter null or not set")
		}
		return errors.New(name + ": " + string(msg))
	}
	if rest[0] == '?' {
		if exists {
			return w.WriteString(val)
		}
		msg := rest[1:]
		if len(msg) == 0 {
			return errors.New(name + ": parameter not set")
		}
		return errors.New(name + ": " + string(msg))
	}
	return errors.New("unsupported operator in ${" + sanitizeDiag(expr) + "}")
}

func sanitizeDiag(b []byte) string {
	if utf8x.Validate(b) {
		return string(b)
	}
	return "<binary>"
}
