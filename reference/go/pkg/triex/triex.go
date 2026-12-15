package triex

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// --- Flat-Arena Streaming Aho-Corasick Automaton ---

type acEdge struct {
	b    byte
	next int32
}

type acNode struct {
	edgeOff  uint32
	edgeLen  uint16
	fail     int32
	dictLink int32
	outOff   uint32
	outLen   uint32
}

// Match represents one pattern occurrence found by AhoCorasick.
type Match struct {
	Start     int64
	End       int64
	PatternID int
	Pattern   []byte
}

// AhoCorasick is a compact flat-arena multi-pattern streaming automaton.
type AhoCorasick struct {
	nodes    []acNode
	edgePool []acEdge
	outPool  []int
	rootNext [256]int32
	patterns [][]byte
}

type acBuildNode struct {
	edges   []acEdge
	outputs []int
}

func findBuildEdge(edges []acEdge, b byte) (int, bool) {
	lo, hi := 0, len(edges)-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if edges[mid].b == b {
			return mid, true
		}
		if edges[mid].b < b {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return lo, false
}

// Build is a convenience alias for BuildAhoCorasick.
func Build(patterns [][]byte) (*AhoCorasick, error) {
	return BuildAhoCorasick(patterns)
}

// BuildAhoCorasick constructs an Aho-Corasick automaton over raw byte patterns.
// Empty patterns are rejected; duplicate patterns retain distinct ascending PatternIDs.
func BuildAhoCorasick(patterns [][]byte) (*AhoCorasick, error) {
	pats := make([][]byte, len(patterns))
	for i, p := range patterns {
		if len(p) == 0 {
			return nil, errors.New("triex: empty pattern is not allowed in Aho-Corasick")
		}
		cp := make([]byte, len(p))
		copy(cp, p)
		pats[i] = cp
	}

	bnodes := make([]acBuildNode, 1, len(pats)*4+1)
	totalEdges := 0
	totalOutputs := len(pats)

	for pid, pat := range pats {
		u := int32(0)
		for i := 0; i < len(pat); i++ {
			b := pat[i]
			pos, found := findBuildEdge(bnodes[u].edges, b)
			if found {
				u = bnodes[u].edges[pos].next
				continue
			}
			nxt := int32(len(bnodes))
			bnodes = append(bnodes, acBuildNode{})
			es := append(bnodes[u].edges, acEdge{})
			copy(es[pos+1:], es[pos:])
			es[pos] = acEdge{b: b, next: nxt}
			bnodes[u].edges = es
			totalEdges++
			u = nxt
		}
		bnodes[u].outputs = append(bnodes[u].outputs, pid)
	}

	// Compact trie into flat arenas for minimal RSS and cache-friendly traversal.
	ac := &AhoCorasick{
		nodes:    make([]acNode, len(bnodes)),
		edgePool: make([]acEdge, 0, totalEdges),
		outPool:  make([]int, 0, totalOutputs),
		patterns: pats,
	}

	for i := range bnodes {
		bn := &bnodes[i]
		n := &ac.nodes[i]
		if len(bn.edges) > 0 {
			n.edgeOff = uint32(len(ac.edgePool))
			n.edgeLen = uint16(len(bn.edges))
			ac.edgePool = append(ac.edgePool, bn.edges...)
		}
		if len(bn.outputs) > 0 {
			n.outOff = uint32(len(ac.outPool))
			n.outLen = uint32(len(bn.outputs))
			ac.outPool = append(ac.outPool, bn.outputs...)
		}
		bn.edges = nil
		bn.outputs = nil
	}
	bnodes = nil

	// Populate O(1) root transition table and seed BFS queue.
	root := &ac.nodes[0]
	queue := make([]int32, 0, len(ac.nodes))
	rootEdges := ac.edgePool[root.edgeOff : root.edgeOff+uint32(root.edgeLen)]
	for _, e := range rootEdges {
		ac.rootNext[e.b] = e.next
		ac.nodes[e.next].fail = 0
		ac.nodes[e.next].dictLink = 0
		queue = append(queue, e.next)
	}

	// BFS to compute failure links and compressed dictionary-suffix links.
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		un := &ac.nodes[u]
		es := ac.edgePool[un.edgeOff : un.edgeOff+uint32(un.edgeLen)]
		for _, e := range es {
			v := e.next
			f := un.fail
			for f != 0 && ac.findEdge(f, e.b) == 0 {
				f = ac.nodes[f].fail
			}
			tgt := ac.findEdge(f, e.b)
			ac.nodes[v].fail = tgt
			if ac.nodes[tgt].outLen > 0 {
				ac.nodes[v].dictLink = tgt
			} else {
				ac.nodes[v].dictLink = ac.nodes[tgt].dictLink
			}
			queue = append(queue, v)
		}
	}

	return ac, nil
}

func (ac *AhoCorasick) findEdge(u int32, b byte) int32 {
	if u == 0 {
		return ac.rootNext[b]
	}
	n := &ac.nodes[u]
	elen := int(n.edgeLen)
	if elen == 0 {
		return 0
	}
	es := ac.edgePool[n.edgeOff : n.edgeOff+uint32(elen)]
	if elen <= 8 {
		for i := 0; i < elen; i++ {
			if es[i].b == b {
				return es[i].next
			}
		}
		return 0
	}
	lo, hi := 0, elen-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		mb := es[mid].b
		if mb == b {
			return es[mid].next
		}
		if mb < b {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return 0
}

func (ac *AhoCorasick) step(state int32, b byte) int32 {
	for state != 0 {
		if nxt := ac.findEdge(state, b); nxt != 0 {
			return nxt
		}
		state = ac.nodes[state].fail
	}
	return ac.rootNext[b]
}

// ScanStream streams bytes from r in 64 KiB chunks via #01 coreio and invokes onMatch
// for every match in exact (End ASC, Start ASC, PatternID ASC) order.
func (ac *AhoCorasick) ScanStream(r io.Reader, onMatch func(Match) error) error {
	br := coreio.NewBufReaderSize(r, 65536)
	chunk := make([]byte, 65536)
	hasPatterns := len(ac.patterns) > 0
	state := int32(0)
	var pos int64

	for {
		n, err := br.ReadChunk(chunk)
		if n > 0 && hasPatterns {
			for i := 0; i < n; i++ {
				state = ac.step(state, chunk[i])
				pos++
				curr := state
				if ac.nodes[curr].outLen == 0 {
					curr = ac.nodes[curr].dictLink
				}
				for curr != 0 {
					cn := &ac.nodes[curr]
					outs := ac.outPool[cn.outOff : cn.outOff+cn.outLen]
					for _, pid := range outs {
						pat := ac.patterns[pid]
						if cbErr := onMatch(Match{
							Start:     pos - int64(len(pat)),
							End:       pos,
							PatternID: pid,
							Pattern:   pat,
						}); cbErr != nil {
							return cbErr
						}
					}
					curr = cn.dictLink
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ScanCountStream streams bytes from r in 64 KiB chunks and returns total match occurrences
// and the count of distinct PatternIDs matched at least once.
func (ac *AhoCorasick) ScanCountStream(r io.Reader) (totalMatches uint64, uniquePatterns uint64, err error) {
	br := coreio.NewBufReaderSize(r, 65536)
	chunk := make([]byte, 65536)
	hasPatterns := len(ac.patterns) > 0
	seen := make([]bool, len(ac.patterns))
	state := int32(0)

	for {
		n, rerr := br.ReadChunk(chunk)
		if n > 0 && hasPatterns {
			for i := 0; i < n; i++ {
				state = ac.step(state, chunk[i])
				curr := state
				if ac.nodes[curr].outLen == 0 {
					curr = ac.nodes[curr].dictLink
				}
				for curr != 0 {
					cn := &ac.nodes[curr]
					outs := ac.outPool[cn.outOff : cn.outOff+cn.outLen]
					for _, pid := range outs {
						totalMatches++
						if !seen[pid] {
							seen[pid] = true
							uniquePatterns++
						}
					}
					curr = cn.dictLink
				}
			}
		}
		if rerr == io.EOF {
			return totalMatches, uniquePatterns, nil
		}
		if rerr != nil {
			return 0, 0, rerr
		}
	}
}

// --- Path-Compressed Radix Trie (Patricia Tree) ---

type radixNode struct {
	label    string
	isWord   bool
	children []int32 // sorted ascending by first byte of child.label
}

// RadixTrie is a path-compressed prefix tree storing UTF-8 strings in ascending byte order.
type RadixTrie struct {
	nodes []radixNode
	size  int
}

// NewRadixTrie creates an empty compressed RadixTrie.
func NewRadixTrie() *RadixTrie {
	return &RadixTrie{
		nodes: make([]radixNode, 1, 64), // node 0 = root
	}
}

// Len returns the number of distinct words stored in t.
func (t *RadixTrie) Len() int {
	return t.size
}

func commonPrefixLen(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func (t *RadixTrie) findChild(u int32, firstByte byte) (int, bool) {
	ch := t.nodes[u].children
	lo, hi := 0, len(ch)-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cb := t.nodes[ch[mid]].label[0]
		if cb == firstByte {
			return mid, true
		}
		if cb < firstByte {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return lo, false
}

// Insert inserts word into t, splitting compressed edges when needed.
// Returns true if word was newly inserted, or false if it was already present.
func (t *RadixTrie) Insert(word string) bool {
	if len(word) == 0 {
		if t.nodes[0].isWord {
			return false
		}
		t.nodes[0].isWord = true
		t.size++
		return true
	}

	u := int32(0)
	rem := word
	for {
		pos, found := t.findChild(u, rem[0])
		if !found {
			leafIdx := int32(len(t.nodes))
			t.nodes = append(t.nodes, radixNode{label: rem, isWord: true})
			ch := append(t.nodes[u].children, 0)
			copy(ch[pos+1:], ch[pos:])
			ch[pos] = leafIdx
			t.nodes[u].children = ch
			t.size++
			return true
		}

		childIdx := t.nodes[u].children[pos]
		lbl := t.nodes[childIdx].label
		lcp := commonPrefixLen(lbl, rem)

		if lcp == len(lbl) {
			if lcp == len(rem) {
				if t.nodes[childIdx].isWord {
					return false
				}
				t.nodes[childIdx].isWord = true
				t.size++
				return true
			}
			u = childIdx
			rem = rem[lcp:]
			continue
		}

		// Split childIdx into intermediate node `midIdx` with label lbl[:lcp].
		midIdx := int32(len(t.nodes))
		t.nodes = append(t.nodes, radixNode{label: lbl[:lcp]})
		t.nodes[childIdx].label = lbl[lcp:]
		t.nodes[u].children[pos] = midIdx

		if lcp == len(rem) {
			t.nodes[midIdx].isWord = true
			t.nodes[midIdx].children = []int32{childIdx}
			t.size++
			return true
		}

		leafIdx := int32(len(t.nodes))
		t.nodes = append(t.nodes, radixNode{label: rem[lcp:], isWord: true})
		if t.nodes[childIdx].label[0] < t.nodes[leafIdx].label[0] {
			t.nodes[midIdx].children = []int32{childIdx, leafIdx}
		} else {
			t.nodes[midIdx].children = []int32{leafIdx, childIdx}
		}
		t.size++
		return true
	}
}

// Lookup reports whether word exists in t.
func (t *RadixTrie) Lookup(word string) bool {
	if len(word) == 0 {
		return t.nodes[0].isWord
	}
	u := int32(0)
	rem := word
	for len(rem) > 0 {
		pos, found := t.findChild(u, rem[0])
		if !found {
			return false
		}
		childIdx := t.nodes[u].children[pos]
		lbl := t.nodes[childIdx].label
		if len(rem) < len(lbl) {
			return false
		}
		if rem[:len(lbl)] != lbl {
			return false
		}
		rem = rem[len(lbl):]
		u = childIdx
	}
	return t.nodes[u].isWord
}

type radixDFSFrame struct {
	node      int32
	childIdx  int
	prefixLen int
}

// PrefixSearch returns up to topK words starting with prefix in ascending UTF-8 byte order.
// When topK <= 0, all matching words are returned.
func (t *RadixTrie) PrefixSearch(prefix string, topK int) []string {
	u := int32(0)
	rem := prefix
	pathBuf := make([]byte, 0, len(prefix)+32)

	for len(rem) > 0 {
		pos, found := t.findChild(u, rem[0])
		if !found {
			return nil
		}
		childIdx := t.nodes[u].children[pos]
		lbl := t.nodes[childIdx].label
		lcp := commonPrefixLen(lbl, rem)
		if lcp == len(rem) {
			pathBuf = append(pathBuf, lbl...)
			u = childIdx
			rem = ""
			break
		}
		if lcp == len(lbl) {
			pathBuf = append(pathBuf, lbl...)
			u = childIdx
			rem = rem[lcp:]
			continue
		}
		return nil
	}

	var results []string
	if topK > 0 {
		results = make([]string, 0, topK)
	}

	stack := make([]radixDFSFrame, 1, 32)
	stack[0] = radixDFSFrame{node: u, childIdx: -1, prefixLen: len(pathBuf)}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.childIdx == -1 {
			if t.nodes[top.node].isWord {
				results = append(results, string(pathBuf))
				if topK > 0 && len(results) >= topK {
					return results
				}
			}
			top.childIdx = 0
		}
		ch := t.nodes[top.node].children
		if top.childIdx < len(ch) {
			nextNode := ch[top.childIdx]
			top.childIdx++
			pathBuf = append(pathBuf, t.nodes[nextNode].label...)
			stack = append(stack, radixDFSFrame{
				node:      nextNode,
				childIdx:  -1,
				prefixLen: len(pathBuf),
			})
		} else {
			stack = stack[:len(stack)-1]
			if len(stack) > 0 {
				pathBuf = pathBuf[:stack[len(stack)-1].prefixLen]
			}
		}
	}

	return results
}

// --- Banded Unicode-Scalar OSA (Restricted Damerau-Levenshtein) Fuzzy Search ---

func decodeScalarsInto(dst []uint32, s string) []uint32 {
	dst = dst[:0]
	n := len(s)
	i := 0
	var tmp [4]byte
	for i < n {
		if s[i] <= 0x7F {
			dst = append(dst, uint32(s[i]))
			i++
			continue
		}
		avail := n - i
		if avail > 4 {
			avail = 4
		}
		for k := 0; k < avail; k++ {
			tmp[k] = s[i+k]
		}
		cp, w, _ := utf8x.DecodeNext(tmp[:avail])
		if w == 0 {
			break
		}
		dst = append(dst, cp)
		i += w
	}
	return dst
}

func osaBoundedRunes(a, b []uint32, maxD int, prev2, prev1, curr []int) (int, []int, []int, []int) {
	n := len(a)
	m := len(b)
	diff := n - m
	if diff < 0 {
		diff = -diff
	}
	if diff > maxD {
		return maxD + 1, prev2, prev1, curr
	}
	if maxD == 0 {
		for i := 0; i < n; i++ {
			if a[i] != b[i] {
				return 1, prev2, prev1, curr
			}
		}
		return 0, prev2, prev1, curr
	}

	need := m + 1
	if cap(prev2) < need {
		prev2 = make([]int, need)
		prev1 = make([]int, need)
		curr = make([]int, need)
	} else {
		prev2 = prev2[:need]
		prev1 = prev1[:need]
		curr = curr[:need]
	}

	inf := maxD + 1
	for j := 0; j <= m; j++ {
		prev2[j] = inf
		if j <= maxD {
			prev1[j] = j
		} else {
			prev1[j] = inf
		}
	}

	for i := 1; i <= n; i++ {
		for j := 0; j <= m; j++ {
			curr[j] = inf
		}
		if i <= maxD {
			curr[0] = i
		}
		rowMin := curr[0]
		lo := i - maxD
		if lo < 1 {
			lo = 1
		}
		hi := i + maxD
		if hi > m {
			hi = m
		}
		ai := a[i-1]
		for j := lo; j <= hi; j++ {
			cost := 1
			if ai == b[j-1] {
				cost = 0
			}
			best := prev1[j] + 1
			if v := curr[j-1] + 1; v < best {
				best = v
			}
			if v := prev1[j-1] + cost; v < best {
				best = v
			}
			if i > 1 && j > 1 && ai == b[j-2] && a[i-2] == b[j-1] {
				if v := prev2[j-2] + 1; v < best {
					best = v
				}
			}
			curr[j] = best
			if best < rowMin {
				rowMin = best
			}
		}
		if rowMin > maxD {
			return inf, prev2, prev1, curr
		}
		prev2, prev1, curr = prev1, curr, prev2
	}
	return prev1[m], prev2, prev1, curr
}

// OSADistance computes the banded Optimal String Alignment (restricted Damerau-Levenshtein)
// distance over Unicode scalar values, returning > maxDist whenever the true distance exceeds maxDist.
func OSADistance(a, b string, maxDist int) int {
	if maxDist < 0 {
		return 0
	}
	ra := decodeScalarsInto(nil, a)
	rb := decodeScalarsInto(nil, b)
	d, _, _, _ := osaBoundedRunes(ra, rb, maxDist, nil, nil, nil)
	return d
}

// FuzzyMatch represents one fuzzy search result.
type FuzzyMatch struct {
	Dist int
	Word string
}

// FuzzySearch finds all unique words in dict with OSADistance(query, word) <= maxDist,
// sorted by (Dist ASC, Word UTF-8 byte order ASC), truncated to topK when topK > 0.
func FuzzySearch(dict []string, query string, maxDist int, topK int) []FuzzyMatch {
	if maxDist < 0 {
		return nil
	}
	qRunes := decodeScalarsInto(nil, query)
	qn := len(qRunes)

	seen := mapx.NewStringMap[bool]()
	var wRunes []uint32
	var prev2, prev1, curr []int
	var hits []FuzzyMatch

	for _, w := range dict {
		if len(w) == 0 {
			continue
		}
		// Quick byte-length upper/lower bound before hash dedup? No: dedup first only when needed,
		// or prune cheaply on rune count first! Wait: if a duplicate word passes distance check,
		// dedup must prevent emitting it twice. Checking seen only on candidates with dist <= maxDist
		// saves hashing all 20,000 non-matching words!
		// Wait: check safe UTF-8 byte bounds first:
		//   every rune takes 1..4 bytes, so runeCount(w) <= len(w) and runeCount(w) >= (len(w)+3)/4.
		if len(w) < qn-maxDist || (len(w)+3)/4 > qn+maxDist {
			continue
		}
		wRunes = decodeScalarsInto(wRunes, w)
		var d int
		d, prev2, prev1, curr = osaBoundedRunes(qRunes, wRunes, maxDist, prev2, prev1, curr)
		if d <= maxDist {
			if !seen.Has(w) {
				seen.Put(w, true)
				hits = append(hits, FuzzyMatch{Dist: d, Word: w})
			}
		}
	}

	sortx.SortStable(hits, func(a, b FuzzyMatch) int {
		if a.Dist < b.Dist {
			return -1
		}
		if a.Dist > b.Dist {
			return 1
		}
		return coreio.CompareStrings(a.Word, b.Word)
	})

	if topK > 0 && len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}
