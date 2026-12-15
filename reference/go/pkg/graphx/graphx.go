package graphx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type nodeRec struct {
	id     string
	weight int64
}

type edgeRec struct {
	from int32
	to   int32
}

// Graph is a dense integer-interned directed graph with deterministic
// lexicographical ordering (UTF-8 byte order) over node IDs and adjacency lists.
type Graph struct {
	nodes    []nodeRec
	idToRaw  *mapx.Map[string, int]
	rawEdges []edgeRec

	built       bool
	names       []string
	weights     []int64
	idToCanon   *mapx.Map[string, int]
	adjData     []int
	adj         [][]int
	hasSelfLoop []bool
}

// SCCResult holds the canonical Tarjan Strongly Connected Components analysis.
type SCCResult struct {
	SCCs        [][]string
	CyclicCount int
	IsDAG       bool
}

// TopoResult holds the deterministic lexicographical Kahn topological sort result.
type TopoResult struct {
	IsDAG bool
	Order []string
	Cycle []string
}

// CycleResult holds the deterministic canonical shortest cycle witness.
type CycleResult struct {
	HasCycle bool
	Cycle    []string
}

// CriticalPathResult holds the maximum-weight directed path in a DAG.
type CriticalPathResult struct {
	TotalWeight int64
	Path        []string
}

// NewEmptyGraph constructs an empty Graph ready for AddNode / AddEdge calls.
func NewEmptyGraph() *Graph {
	return &Graph{
		idToRaw: mapx.NewStringMap[int](),
	}
}

// NewGraph constructs a Graph populated with the given node IDs (default weight 1).
// Returns an error if any ID is empty or duplicated.
func NewGraph(nodeIDs []string) (*Graph, error) {
	g := &Graph{
		nodes:   make([]nodeRec, 0, len(nodeIDs)),
		idToRaw: mapx.NewStringMapCap[int](len(nodeIDs)),
	}
	for _, id := range nodeIDs {
		if err := g.AddNode(id, 1); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// AddNode inserts a node with a non-empty ID and non-negative weight.
func (g *Graph) AddNode(id string, weight int64) error {
	if len(id) == 0 {
		return errors.New("graphx: node id must be non-empty")
	}
	if weight < 0 {
		return errors.New("graphx: node weight must be non-negative")
	}
	if g.idToRaw.Has(id) {
		return errors.New("graphx: duplicate node id: " + id)
	}
	idx := len(g.nodes)
	g.nodes = append(g.nodes, nodeRec{id: id, weight: weight})
	g.idToRaw.Put(id, idx)
	g.built = false
	return nil
}

// AddEdge inserts a directed edge (from -> to). Both endpoints must already exist.
// Duplicate parallel edges are deduplicated automatically; self-loops are allowed.
func (g *Graph) AddEdge(from, to string) error {
	u, ok1 := g.idToRaw.Get(from)
	if !ok1 {
		return errors.New("graphx: edge references undeclared from node: " + from)
	}
	v, ok2 := g.idToRaw.Get(to)
	if !ok2 {
		return errors.New("graphx: edge references undeclared to node: " + to)
	}
	g.rawEdges = append(g.rawEdges, edgeRec{from: int32(u), to: int32(v)})
	g.built = false
	return nil
}

// ---------- Streaming Strict RFC 8259 JSON Graph Parser ----------

type jsonScanner struct {
	data   []byte
	pos    int
	n      int
	strBuf []byte
}

func (s *jsonScanner) skipWS() {
	for s.pos < s.n {
		b := s.data[s.pos]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			s.pos++
		} else {
			break
		}
	}
}

func hexNibble(b byte) (uint32, bool) {
	switch {
	case b >= '0' && b <= '9':
		return uint32(b - '0'), true
	case b >= 'a' && b <= 'f':
		return uint32(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return uint32(b-'A') + 10, true
	default:
		return 0, false
	}
}

func (s *jsonScanner) parseHex4() (uint32, error) {
	if s.pos+4 > s.n {
		return 0, errors.New("graphx: truncated \\uXXXX escape")
	}
	var v uint32
	for i := 0; i < 4; i++ {
		d, ok := hexNibble(s.data[s.pos+i])
		if !ok {
			return 0, errors.New("graphx: invalid hex digit in \\uXXXX escape")
		}
		v = (v << 4) | d
	}
	s.pos += 4
	return v, nil
}

// parseStringBytes parses a strict RFC 8259 JSON string, returning a slice into s.data
// (fast unescaped path) or s.strBuf (escaped path). Valid until the next parseStringBytes call.
func (s *jsonScanner) parseStringBytes() ([]byte, error) {
	if s.pos >= s.n || s.data[s.pos] != '"' {
		return nil, errors.New("graphx: expected JSON string")
	}
	s.pos++
	start := s.pos
	for s.pos < s.n {
		b := s.data[s.pos]
		if b == '"' {
			res := s.data[start:s.pos]
			s.pos++
			return res, nil
		}
		if b == '\\' {
			break
		}
		if b < 0x20 {
			return nil, errors.New("graphx: unescaped control character in string")
		}
		s.pos++
	}
	if s.pos >= s.n {
		return nil, errors.New("graphx: unterminated string")
	}

	buf := append(s.strBuf[:0], s.data[start:s.pos]...)
	var enc [4]byte
	for s.pos < s.n {
		b := s.data[s.pos]
		if b == '"' {
			s.pos++
			s.strBuf = buf
			return buf, nil
		}
		if b < 0x20 {
			return nil, errors.New("graphx: unescaped control character in string")
		}
		if b != '\\' {
			buf = append(buf, b)
			s.pos++
			continue
		}
		s.pos++
		if s.pos >= s.n {
			return nil, errors.New("graphx: truncated escape sequence")
		}
		esc := s.data[s.pos]
		s.pos++
		switch esc {
		case '"':
			buf = append(buf, '"')
		case '\\':
			buf = append(buf, '\\')
		case '/':
			buf = append(buf, '/')
		case 'b':
			buf = append(buf, '\b')
		case 'f':
			buf = append(buf, '\f')
		case 'n':
			buf = append(buf, '\n')
		case 'r':
			buf = append(buf, '\r')
		case 't':
			buf = append(buf, '\t')
		case 'u':
			u1, err := s.parseHex4()
			if err != nil {
				return nil, err
			}
			if u1 >= 0xDC00 && u1 <= 0xDFFF {
				return nil, errors.New("graphx: lone low UTF-16 surrogate")
			}
			cp := u1
			if u1 >= 0xD800 && u1 <= 0xDBFF {
				if s.pos+2 > s.n || s.data[s.pos] != '\\' || s.data[s.pos+1] != 'u' {
					return nil, errors.New("graphx: lone high UTF-16 surrogate")
				}
				s.pos += 2
				u2, err := s.parseHex4()
				if err != nil {
					return nil, err
				}
				if u2 < 0xDC00 || u2 > 0xDFFF {
					return nil, errors.New("graphx: invalid low surrogate in surrogate pair")
				}
				cp = 0x10000 + ((u1 - 0xD800) << 10) + (u2 - 0xDC00)
			}
			w := utf8x.EncodeRune(cp, enc[:])
			buf = append(buf, enc[:w]...)
		default:
			return nil, errors.New("graphx: invalid escape sequence")
		}
	}
	return nil, errors.New("graphx: unterminated string")
}

func (s *jsonScanner) parseNumberSlice() ([]byte, error) {
	start := s.pos
	if s.pos >= s.n {
		return nil, errors.New("graphx: unexpected EOF expecting number")
	}
	if s.data[s.pos] == '-' {
		s.pos++
		if s.pos >= s.n {
			return nil, errors.New("graphx: bare minus sign")
		}
	}
	if s.data[s.pos] == '0' {
		s.pos++
		if s.pos < s.n && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			return nil, errors.New("graphx: leading zeros are forbidden in numbers")
		}
	} else if s.data[s.pos] >= '1' && s.data[s.pos] <= '9' {
		s.pos++
		for s.pos < s.n && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			s.pos++
		}
	} else {
		return nil, errors.New("graphx: expected digit in number")
	}
	if s.pos < s.n && s.data[s.pos] == '.' {
		s.pos++
		if s.pos >= s.n || s.data[s.pos] < '0' || s.data[s.pos] > '9' {
			return nil, errors.New("graphx: expected digit after decimal point")
		}
		for s.pos < s.n && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			s.pos++
		}
	}
	if s.pos < s.n && (s.data[s.pos] == 'e' || s.data[s.pos] == 'E') {
		s.pos++
		if s.pos < s.n && (s.data[s.pos] == '+' || s.data[s.pos] == '-') {
			s.pos++
		}
		if s.pos >= s.n || s.data[s.pos] < '0' || s.data[s.pos] > '9' {
			return nil, errors.New("graphx: expected digit in exponent")
		}
		for s.pos < s.n && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			s.pos++
		}
	}
	return s.data[start:s.pos], nil
}

// skipValue strictly validates and skips one arbitrary RFC 8259 JSON value iteratively.
func (s *jsonScanner) skipValue() error {
	var stack []byte // '[' or '{'
	for {
		s.skipWS()
		if s.pos >= s.n {
			return errors.New("graphx: unexpected EOF in JSON value")
		}
		b := s.data[s.pos]
		switch b {
		case '[':
			s.pos++
			if len(stack)+1 > jsonx.DefaultMaxDepth {
				return errors.New("graphx: JSON nesting depth exceeded")
			}
			s.skipWS()
			if s.pos < s.n && s.data[s.pos] == ']' {
				s.pos++
			} else {
				stack = append(stack, '[')
				continue
			}
		case '{':
			s.pos++
			if len(stack)+1 > jsonx.DefaultMaxDepth {
				return errors.New("graphx: JSON nesting depth exceeded")
			}
			s.skipWS()
			if s.pos < s.n && s.data[s.pos] == '}' {
				s.pos++
			} else {
				if _, err := s.parseStringBytes(); err != nil {
					return err
				}
				s.skipWS()
				if s.pos >= s.n || s.data[s.pos] != ':' {
					return errors.New("graphx: expected ':' after object key")
				}
				s.pos++
				stack = append(stack, '{')
				continue
			}
		case '"':
			if _, err := s.parseStringBytes(); err != nil {
				return err
			}
		case 't':
			if s.pos+4 <= s.n && s.data[s.pos+1] == 'r' && s.data[s.pos+2] == 'u' && s.data[s.pos+3] == 'e' {
				s.pos += 4
			} else {
				return errors.New("graphx: invalid JSON literal")
			}
		case 'f':
			if s.pos+5 <= s.n && s.data[s.pos+1] == 'a' && s.data[s.pos+2] == 'l' && s.data[s.pos+3] == 's' && s.data[s.pos+4] == 'e' {
				s.pos += 5
			} else {
				return errors.New("graphx: invalid JSON literal")
			}
		case 'n':
			if s.pos+4 <= s.n && s.data[s.pos+1] == 'u' && s.data[s.pos+2] == 'l' && s.data[s.pos+3] == 'l' {
				s.pos += 4
			} else {
				return errors.New("graphx: invalid JSON literal")
			}
		default:
			if b == '-' || (b >= '0' && b <= '9') {
				if _, err := s.parseNumberSlice(); err != nil {
					return err
				}
			} else {
				return errors.New("graphx: unexpected JSON character")
			}
		}

		for len(stack) > 0 {
			top := stack[len(stack)-1]
			s.skipWS()
			if s.pos >= s.n {
				return errors.New("graphx: unterminated JSON container")
			}
			if top == '[' {
				if s.data[s.pos] == ',' {
					s.pos++
					break
				}
				if s.data[s.pos] == ']' {
					s.pos++
					stack = stack[:len(stack)-1]
					continue
				}
				return errors.New("graphx: expected ',' or ']' in JSON array")
			}
			if s.data[s.pos] == ',' {
				s.pos++
				s.skipWS()
				if _, err := s.parseStringBytes(); err != nil {
					return err
				}
				s.skipWS()
				if s.pos >= s.n || s.data[s.pos] != ':' {
					return errors.New("graphx: expected ':' after object key")
				}
				s.pos++
				break
			}
			if s.data[s.pos] == '}' {
				s.pos++
				stack = stack[:len(stack)-1]
				continue
			}
			return errors.New("graphx: expected ',' or '}' in JSON object")
		}
		if len(stack) == 0 {
			return nil
		}
	}
}

func bytesEqualStr(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if b[i] != s[i] {
			return false
		}
	}
	return true
}

// ParseJSON parses and strictly validates the #38 depgraph JSON schema directly
// into a compact Graph without materializing an intermediate JSON AST.
func ParseJSON(data []byte) (*Graph, error) {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return nil, errors.New("graphx: invalid JSON: UTF-8 BOM is forbidden")
	}
	if !utf8x.Validate(data) {
		return nil, errors.New("graphx: invalid JSON: input is not valid UTF-8")
	}

	sc := jsonScanner{data: data, n: len(data)}
	sc.skipWS()
	if sc.pos >= sc.n {
		return nil, errors.New("graphx: invalid JSON: empty input")
	}
	if sc.data[sc.pos] != '{' {
		return nil, errors.New("graphx: root JSON value must be an object")
	}
	sc.pos++

	type pendingEdge struct {
		from string
		to   string
	}

	g := NewEmptyGraph()
	seenNodes := false
	seenEdges := false
	var pending []pendingEdge

	sc.skipWS()
	if sc.pos < sc.n && sc.data[sc.pos] == '}' {
		sc.pos++
	} else {
		for {
			sc.skipWS()
			keyB, err := sc.parseStringBytes()
			if err != nil {
				return nil, err
			}
			isNodes := bytesEqualStr(keyB, "nodes")
			isEdges := bytesEqualStr(keyB, "edges")

			sc.skipWS()
			if sc.pos >= sc.n || sc.data[sc.pos] != ':' {
				return nil, errors.New("graphx: expected ':' after object key")
			}
			sc.pos++
			sc.skipWS()

			if isNodes {
				if seenNodes {
					// RFC 8259 last-value-wins if "nodes" is repeated.
					g.nodes = nil
					g.idToRaw = mapx.NewStringMap[int]()
				}
				seenNodes = true
				if sc.pos >= sc.n || sc.data[sc.pos] != '[' {
					return nil, errors.New("graphx: required array field 'nodes' missing or invalid")
				}
				sc.pos++
				sc.skipWS()
				if sc.pos < sc.n && sc.data[sc.pos] == ']' {
					sc.pos++
				} else {
					for {
						sc.skipWS()
						if sc.pos >= sc.n {
							return nil, errors.New("graphx: unterminated 'nodes' array")
						}
						switch sc.data[sc.pos] {
						case '"':
							idB, err := sc.parseStringBytes()
							if err != nil {
								return nil, err
							}
							if err := g.AddNode(string(idB), 1); err != nil {
								return nil, err
							}
						case '{':
							sc.pos++
							sc.skipWS()
							hasID := false
							nodeID := ""
							weight := int64(1)
							if sc.pos < sc.n && sc.data[sc.pos] == '}' {
								sc.pos++
							} else {
								for {
									sc.skipWS()
									fk, err := sc.parseStringBytes()
									if err != nil {
										return nil, err
									}
									isIDField := bytesEqualStr(fk, "id")
									isWeightField := bytesEqualStr(fk, "weight")
									sc.skipWS()
									if sc.pos >= sc.n || sc.data[sc.pos] != ':' {
										return nil, errors.New("graphx: expected ':' in node object")
									}
									sc.pos++
									sc.skipWS()
									if isIDField {
										idB, err := sc.parseStringBytes()
										if err != nil {
											return nil, errors.New("graphx: node object requires string field 'id'")
										}
										nodeID = string(idB)
										hasID = true
									} else if isWeightField {
										numB, err := sc.parseNumberSlice()
										if err != nil {
											return nil, errors.New("graphx: node weight must be a non-negative integer")
										}
										w, okW := coreio.ParseInt64(string(numB))
										if !okW || w < 0 {
											return nil, errors.New("graphx: node weight must be a non-negative integer")
										}
										weight = w
									} else {
										if err := sc.skipValue(); err != nil {
											return nil, err
										}
									}
									sc.skipWS()
									if sc.pos >= sc.n {
										return nil, errors.New("graphx: unterminated node object")
									}
									if sc.data[sc.pos] == ',' {
										sc.pos++
										continue
									}
									if sc.data[sc.pos] == '}' {
										sc.pos++
										break
									}
									return nil, errors.New("graphx: expected ',' or '}' in node object")
								}
							}
							if !hasID {
								return nil, errors.New("graphx: node object requires string field 'id'")
							}
							if err := g.AddNode(nodeID, weight); err != nil {
								return nil, err
							}
						default:
							return nil, errors.New("graphx: node entry must be a string or object")
						}

						sc.skipWS()
						if sc.pos >= sc.n {
							return nil, errors.New("graphx: unterminated 'nodes' array")
						}
						if sc.data[sc.pos] == ',' {
							sc.pos++
							continue
						}
						if sc.data[sc.pos] == ']' {
							sc.pos++
							break
						}
						return nil, errors.New("graphx: expected ',' or ']' in 'nodes' array")
					}
				}
			} else if isEdges {
				if seenEdges {
					g.rawEdges = nil
					pending = nil
				}
				seenEdges = true
				if sc.pos >= sc.n || sc.data[sc.pos] != '[' {
					return nil, errors.New("graphx: required array field 'edges' missing or invalid")
				}
				sc.pos++
				sc.skipWS()
				if sc.pos < sc.n && sc.data[sc.pos] == ']' {
					sc.pos++
				} else {
					for {
						sc.skipWS()
						if sc.pos >= sc.n || sc.data[sc.pos] != '{' {
							return nil, errors.New("graphx: edge entry must be an object")
						}
						sc.pos++
						sc.skipWS()
						hasFrom := false
						hasTo := false
						fromStr := ""
						toStr := ""
						if sc.pos < sc.n && sc.data[sc.pos] == '}' {
							sc.pos++
						} else {
							for {
								sc.skipWS()
								fk, err := sc.parseStringBytes()
								if err != nil {
									return nil, err
								}
								isFrom := bytesEqualStr(fk, "from")
								isTo := bytesEqualStr(fk, "to")
								sc.skipWS()
								if sc.pos >= sc.n || sc.data[sc.pos] != ':' {
									return nil, errors.New("graphx: expected ':' in edge object")
								}
								sc.pos++
								sc.skipWS()
								if isFrom {
									vB, err := sc.parseStringBytes()
									if err != nil {
										return nil, errors.New("graphx: edge requires string field 'from'")
									}
									fromStr = string(vB)
									hasFrom = true
								} else if isTo {
									vB, err := sc.parseStringBytes()
									if err != nil {
										return nil, errors.New("graphx: edge requires string field 'to'")
									}
									toStr = string(vB)
									hasTo = true
								} else {
									if err := sc.skipValue(); err != nil {
										return nil, err
									}
								}
								sc.skipWS()
								if sc.pos >= sc.n {
									return nil, errors.New("graphx: unterminated edge object")
								}
								if sc.data[sc.pos] == ',' {
									sc.pos++
									continue
								}
								if sc.data[sc.pos] == '}' {
									sc.pos++
									break
								}
								return nil, errors.New("graphx: expected ',' or '}' in edge object")
							}
						}
						if !hasFrom {
							return nil, errors.New("graphx: edge requires string field 'from'")
						}
						if !hasTo {
							return nil, errors.New("graphx: edge requires string field 'to'")
						}
						if seenNodes {
							if err := g.AddEdge(fromStr, toStr); err != nil {
								return nil, err
							}
						} else {
							pending = append(pending, pendingEdge{from: fromStr, to: toStr})
						}

						sc.skipWS()
						if sc.pos >= sc.n {
							return nil, errors.New("graphx: unterminated 'edges' array")
						}
						if sc.data[sc.pos] == ',' {
							sc.pos++
							continue
						}
						if sc.data[sc.pos] == ']' {
							sc.pos++
							break
						}
						return nil, errors.New("graphx: expected ',' or ']' in 'edges' array")
					}
				}
			} else {
				if err := sc.skipValue(); err != nil {
					return nil, err
				}
			}

			sc.skipWS()
			if sc.pos >= sc.n {
				return nil, errors.New("graphx: unterminated root JSON object")
			}
			if sc.data[sc.pos] == ',' {
				sc.pos++
				continue
			}
			if sc.data[sc.pos] == '}' {
				sc.pos++
				break
			}
			return nil, errors.New("graphx: expected ',' or '}' in root JSON object")
		}
	}

	sc.skipWS()
	if sc.pos < sc.n {
		return nil, errors.New("graphx: invalid JSON: trailing data after root object")
	}
	if !seenNodes {
		return nil, errors.New("graphx: required array field 'nodes' missing or invalid")
	}
	if !seenEdges {
		return nil, errors.New("graphx: required array field 'edges' missing or invalid")
	}
	for _, pe := range pending {
		if err := g.AddEdge(pe.from, pe.to); err != nil {
			return nil, err
		}
	}
	pending = nil

	g.ensureBuilt()
	return g, nil
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func sortInts(a []int) {
	if len(a) <= 16 {
		for i := 1; i < len(a); i++ {
			cur := a[i]
			j := i - 1
			for j >= 0 && a[j] > cur {
				a[j+1] = a[j]
				j--
			}
			a[j+1] = cur
		}
		return
	}
	sortx.SortStable(a, cmpInt)
}

func (g *Graph) ensureBuilt() {
	if g.built {
		return
	}
	V := len(g.nodes)
	if V == 0 {
		g.names = nil
		g.weights = nil
		g.idToCanon = mapx.NewStringMap[int]()
		g.adjData = nil
		g.adj = nil
		g.hasSelfLoop = nil
		g.built = true
		return
	}

	type rawRef struct {
		id     string
		rawIdx int
	}
	order := make([]rawRef, V)
	for i := 0; i < V; i++ {
		order[i] = rawRef{id: g.nodes[i].id, rawIdx: i}
	}
	sortx.SortStable(order, func(a, b rawRef) int {
		return coreio.CompareStrings(a.id, b.id)
	})

	g.names = make([]string, V)
	g.weights = make([]int64, V)
	g.idToCanon = mapx.NewStringMapCap[int](V)
	rawToCanon := make([]int, V)
	for canonIdx, r := range order {
		g.names[canonIdx] = r.id
		g.weights[canonIdx] = g.nodes[r.rawIdx].weight
		g.idToCanon.Put(r.id, canonIdx)
		rawToCanon[r.rawIdx] = canonIdx
	}

	deg := make([]int, V)
	for _, e := range g.rawEdges {
		u := rawToCanon[e.from]
		deg[u]++
	}

	g.adjData = make([]int, len(g.rawEdges))
	offsets := make([]int, V)
	pos := 0
	for u := 0; u < V; u++ {
		offsets[u] = pos
		pos += deg[u]
	}

	cursors := make([]int, V)
	copy(cursors, offsets)
	for _, e := range g.rawEdges {
		u := rawToCanon[e.from]
		v := rawToCanon[e.to]
		g.adjData[cursors[u]] = v
		cursors[u]++
	}

	g.adj = make([][]int, V)
	g.hasSelfLoop = make([]bool, V)
	for u := 0; u < V; u++ {
		start := offsets[u]
		end := start + deg[u]
		if start == end {
			continue
		}
		slice := g.adjData[start:end]
		if len(slice) > 1 {
			sortInts(slice)
			w := 0
			for i := 0; i < len(slice); i++ {
				if i == 0 || slice[i] != slice[i-1] {
					slice[w] = slice[i]
					if slice[w] == u {
						g.hasSelfLoop[u] = true
					}
					w++
				}
			}
			g.adj[u] = slice[:w]
		} else {
			if slice[0] == u {
				g.hasSelfLoop[u] = true
			}
			g.adj[u] = slice
		}
	}

	g.built = true
}

// NodeCount returns the number of nodes in the graph.
func (g *Graph) NodeCount() int {
	return len(g.nodes)
}

// NodeNames returns a copy of all node IDs sorted lexicographically ASC.
func (g *Graph) NodeNames() []string {
	g.ensureBuilt()
	out := make([]string, len(g.names))
	copy(out, g.names)
	return out
}

// HasNode reports whether id is a declared node in the graph.
func (g *Graph) HasNode(id string) bool {
	return g.idToRaw.Has(id)
}

// HasSelfLoop reports whether node id has a direct self-loop (id -> id).
func (g *Graph) HasSelfLoop(id string) bool {
	g.ensureBuilt()
	u, ok := g.idToCanon.Get(id)
	if !ok {
		return false
	}
	return g.hasSelfLoop[u]
}

type tarjanFrame struct {
	u       int
	edgeIdx int
}

// tarjanSCCIndices computes canonical Tarjan SCCs using a strictly iterative
// explicit call stack (O(1) Go stack frames; survives 20,000+ linear chains).
func (g *Graph) tarjanSCCIndices() [][]int {
	g.ensureBuilt()
	V := len(g.names)
	if V == 0 {
		return nil
	}

	index := make([]int, V)
	for i := range index {
		index[i] = -1
	}
	lowlink := make([]int, V)
	onStack := make([]bool, V)
	tarjanStack := make([]int, 0, V)
	callStack := make([]tarjanFrame, 0, 64)
	nextIdx := 0
	var sccs [][]int

	for start := 0; start < V; start++ {
		if index[start] != -1 {
			continue
		}
		index[start] = nextIdx
		lowlink[start] = nextIdx
		nextIdx++
		tarjanStack = append(tarjanStack, start)
		onStack[start] = true
		callStack = append(callStack, tarjanFrame{u: start, edgeIdx: 0})

		for len(callStack) > 0 {
			top := &callStack[len(callStack)-1]
			u := top.u
			edges := g.adj[u]
			if top.edgeIdx < len(edges) {
				w := edges[top.edgeIdx]
				top.edgeIdx++
				if index[w] == -1 {
					index[w] = nextIdx
					lowlink[w] = nextIdx
					nextIdx++
					tarjanStack = append(tarjanStack, w)
					onStack[w] = true
					callStack = append(callStack, tarjanFrame{u: w, edgeIdx: 0})
				} else if onStack[w] {
					if index[w] < lowlink[u] {
						lowlink[u] = index[w]
					}
				}
			} else {
				callStack = callStack[:len(callStack)-1]
				if len(callStack) > 0 {
					parent := callStack[len(callStack)-1].u
					if lowlink[u] < lowlink[parent] {
						lowlink[parent] = lowlink[u]
					}
				}
				if lowlink[u] == index[u] {
					var comp []int
					for {
						w := tarjanStack[len(tarjanStack)-1]
						tarjanStack = tarjanStack[:len(tarjanStack)-1]
						onStack[w] = false
						comp = append(comp, w)
						if w == u {
							break
						}
					}
					if len(comp) > 1 {
						sortInts(comp)
					}
					sccs = append(sccs, comp)
				}
			}
		}
	}

	sortx.SortStable(sccs, func(a, b []int) int {
		return cmpInt(a[0], b[0])
	})
	return sccs
}

// TarjanSCC returns canonical Strongly Connected Components sorted lexicographically
// within each SCC and by first member across SCCs (strictly iterative).
func TarjanSCC(g *Graph) [][]string {
	return g.AnalyzeSCC().SCCs
}

// AnalyzeSCC computes SCCs, cyclic SCC count, and DAG status.
func (g *Graph) AnalyzeSCC() SCCResult {
	idxSCCs := g.tarjanSCCIndices()
	out := make([][]string, len(idxSCCs))
	cyclicCount := 0
	for i, comp := range idxSCCs {
		names := make([]string, len(comp))
		for j, u := range comp {
			names[j] = g.names[u]
		}
		out[i] = names
		if len(comp) > 1 || (len(comp) == 1 && g.hasSelfLoop[comp[0]]) {
			cyclicCount++
		}
	}
	return SCCResult{
		SCCs:        out,
		CyclicCount: cyclicCount,
		IsDAG:       cyclicCount == 0,
	}
}

func (g *Graph) kahnTopoIndices() (bool, []int) {
	g.ensureBuilt()
	V := len(g.names)
	if V == 0 {
		return true, nil
	}

	indeg := make([]int, V)
	for u := 0; u < V; u++ {
		for _, v := range g.adj[u] {
			indeg[v]++
		}
	}

	heap := bitpackx.NewMinHeap[int](func(a, b int) bool {
		return a < b
	})
	for u := 0; u < V; u++ {
		if indeg[u] == 0 {
			heap.Push(u)
		}
	}

	order := make([]int, 0, V)
	for heap.Len() > 0 {
		u := heap.Pop()
		order = append(order, u)
		for _, v := range g.adj[u] {
			indeg[v]--
			if indeg[v] == 0 {
				heap.Push(v)
			}
		}
	}
	return len(order) == V, order
}

// KahnTopoSort runs deterministic lexicographical Kahn's topological sort
// backed by #26 bitpackx.MinHeap. On cycles it populates Cycle with the
// canonical shortest cycle witness.
func KahnTopoSort(g *Graph) TopoResult {
	return g.KahnTopoSort()
}

// KahnTopoSort runs deterministic lexicographical Kahn's topological sort.
func (g *Graph) KahnTopoSort() TopoResult {
	isDAG, orderIdx := g.kahnTopoIndices()
	if isDAG {
		order := make([]string, len(orderIdx))
		for i, u := range orderIdx {
			order[i] = g.names[u]
		}
		return TopoResult{
			IsDAG: true,
			Order: order,
		}
	}
	cyc := g.FindShortestCycle()
	return TopoResult{
		IsDAG: false,
		Cycle: cyc.Cycle,
	}
}

// FindShortestCycle finds the deterministic canonical shortest cycle witness:
// takes the lexicographically first cyclic SCC C (by u0 = min(C)), returns
// [u0, u0] on self-loop, otherwise runs lex-ordered BFS inside C returning to u0.
func FindShortestCycle(g *Graph) CycleResult {
	return g.FindShortestCycle()
}

// FindShortestCycle finds the deterministic canonical shortest cycle witness.
func (g *Graph) FindShortestCycle() CycleResult {
	idxSCCs := g.tarjanSCCIndices()
	var targetSCC []int
	for _, comp := range idxSCCs {
		if len(comp) > 1 || (len(comp) == 1 && g.hasSelfLoop[comp[0]]) {
			targetSCC = comp
			break
		}
	}
	if len(targetSCC) == 0 {
		return CycleResult{HasCycle: false, Cycle: []string{}}
	}

	u0 := targetSCC[0]
	if g.hasSelfLoop[u0] {
		name := g.names[u0]
		return CycleResult{HasCycle: true, Cycle: []string{name, name}}
	}

	V := len(g.names)
	inSCC := make([]bool, V)
	for _, u := range targetSCC {
		inSCC[u] = true
	}

	parent := make([]int, V)
	for i := range parent {
		parent[i] = -1
	}

	queue := make([]int, 0, len(targetSCC))
	for _, v := range g.adj[u0] {
		if inSCC[v] && parent[v] == -1 {
			parent[v] = u0
			queue = append(queue, v)
		}
	}

	for head := 0; head < len(queue); head++ {
		curr := queue[head]
		for _, nxt := range g.adj[curr] {
			if !inSCC[nxt] {
				continue
			}
			if nxt == u0 {
				rev := []int{u0}
				for x := curr; x != u0; x = parent[x] {
					rev = append(rev, x)
				}
				rev = append(rev, u0)
				path := make([]string, len(rev))
				for i := range rev {
					path[i] = g.names[rev[len(rev)-1-i]]
				}
				return CycleResult{HasCycle: true, Cycle: path}
			}
			if parent[nxt] == -1 {
				parent[nxt] = curr
				queue = append(queue, nxt)
			}
		}
	}

	return CycleResult{HasCycle: false, Cycle: []string{}}
}

// ImpactReachable returns all distinct downstream node IDs reachable from nodeID
// via a directed path of length >= 1, excluding nodeID itself, sorted lex ASC.
func ImpactReachable(g *Graph, nodeID string) ([]string, error) {
	return g.ImpactReachable(nodeID)
}

// ImpactReachable computes transitive downstream impact excluding nodeID itself.
func (g *Graph) ImpactReachable(nodeID string) ([]string, error) {
	g.ensureBuilt()
	start, ok := g.idToCanon.Get(nodeID)
	if !ok {
		return nil, errors.New("graphx: unknown node id: " + nodeID)
	}

	V := len(g.names)
	visited := make([]bool, V)
	queue := make([]int, 0, 64)

	for _, v := range g.adj[start] {
		if v == start {
			continue
		}
		if !visited[v] {
			visited[v] = true
			queue = append(queue, v)
		}
	}

	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for _, v := range g.adj[u] {
			if v == start || visited[v] {
				continue
			}
			visited[v] = true
			queue = append(queue, v)
		}
	}

	impacted := make([]string, 0, len(queue))
	for v := 0; v < V; v++ {
		if visited[v] {
			impacted = append(impacted, g.names[v])
		}
	}
	return impacted, nil
}

// CriticalPath computes the maximum-weight directed path in a DAG with
// deterministic lexicographical tie-breaking (UTF-8 byte order; shorter prefix wins).
// Uses O(V log V) binary lifting over the predecessor tree so 20,000-node chains
// stay within O(V log V) memory and time.
func CriticalPath(g *Graph) (CriticalPathResult, error) {
	return g.CriticalPath()
}

// CriticalPath computes the maximum-weight directed path in a DAG.
func (g *Graph) CriticalPath() (CriticalPathResult, error) {
	g.ensureBuilt()
	V := len(g.names)
	if V == 0 {
		return CriticalPathResult{TotalWeight: 0, Path: []string{}}, nil
	}

	isDAG, order := g.kahnTopoIndices()
	if !isDAG {
		return CriticalPathResult{}, errors.New("graphx: cannot compute critical path on cyclic graph")
	}

	maxLog := 1
	for (1 << uint(maxLog)) < V {
		maxLog++
	}

	dp := make([]int64, V)
	pred := make([]int32, V)
	depth := make([]int32, V)
	for v := 0; v < V; v++ {
		dp[v] = g.weights[v]
		pred[v] = -1
		depth[v] = 1
	}

	// up[u*maxLog + k] stores the 2^k-th ancestor of u in the best-path tree (-1 if none).
	up := make([]int32, V*maxLog)
	for i := range up {
		up[i] = -1
	}

	kthAncestor := func(node int, steps int) int {
		cur := node
		for k := 0; steps > 0 && cur >= 0; k++ {
			if (steps & 1) != 0 {
				cur = int(up[cur*maxLog+k])
			}
			steps >>= 1
		}
		return cur
	}

	// comparePaths compares path A = best_path[u1] (+ [e1] if e1>=0)
	// against path B = best_path[u2] (+ [e2] if e2>=0) in O(log V) time.
	// Both u1 (if >=0) and u2 (if >=0) must already have finalized `up` tables.
	comparePaths := func(u1, e1, u2, e2 int) int {
		d1 := 0
		if u1 >= 0 {
			d1 = int(depth[u1])
		}
		len1 := d1
		if e1 >= 0 {
			len1++
		}

		d2 := 0
		if u2 >= 0 {
			d2 = int(depth[u2])
		}
		len2 := d2
		if e2 >= 0 {
			len2++
		}

		baseMin := d1
		if d2 < baseMin {
			baseMin = d2
		}
		minLen := len1
		if len2 < minLen {
			minLen = len2
		}

		if baseMin > 0 {
			x := kthAncestor(u1, d1-baseMin)
			y := kthAncestor(u2, d2-baseMin)
			if x != y {
				for k := maxLog - 1; k >= 0; k-- {
					px := int(up[x*maxLog+k])
					py := int(up[y*maxLog+k])
					if px != py {
						x = px
						y = py
					}
				}
				return cmpInt(x, y)
			}
		}

		if baseMin < minLen {
			var aVal, bVal int
			if baseMin < d1 {
				aVal = kthAncestor(u1, d1-1-baseMin)
			} else {
				aVal = e1
			}
			if baseMin < d2 {
				bVal = kthAncestor(u2, d2-1-baseMin)
			} else {
				bVal = e2
			}
			if aVal != bVal {
				return cmpInt(aVal, bVal)
			}
		}

		return cmpInt(len1, len2)
	}

	bestNode := -1
	bestWeight := int64(-1)

	for _, u := range order {
		// Finalize binary-lifting ancestors for u (pred[u] was already visited).
		base := u * maxLog
		up[base] = pred[u]
		for k := 1; k < maxLog; k++ {
			p := up[base+k-1]
			if p < 0 {
				up[base+k] = -1
			} else {
				up[base+k] = up[int(p)*maxLog+k-1]
			}
		}

		if bestNode == -1 || dp[u] > bestWeight || (dp[u] == bestWeight && comparePaths(u, -1, bestNode, -1) < 0) {
			bestNode = u
			bestWeight = dp[u]
		}

		du := dp[u]
		nextDepth := depth[u] + 1
		for _, v := range g.adj[u] {
			candW := du + g.weights[v]
			if candW > dp[v] {
				dp[v] = candW
				pred[v] = int32(u)
				depth[v] = nextDepth
			} else if candW == dp[v] {
				if comparePaths(u, v, int(pred[v]), v) < 0 {
					pred[v] = int32(u)
					depth[v] = nextDepth
				}
			}
		}
	}

	pathLen := int(depth[bestNode])
	path := make([]string, pathLen)
	cur := bestNode
	for i := pathLen - 1; i >= 0; i-- {
		path[i] = g.names[cur]
		cur = int(pred[cur])
	}
	return CriticalPathResult{
		TotalWeight: bestWeight,
		Path:        path,
	}, nil
}

func appendDOTQuoted(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '"' {
			dst = append(dst, '\\')
		}
		dst = append(dst, c)
	}
	dst = append(dst, '"')
	return dst
}

// ExportDOT writes deterministic Graphviz DOT output to bw.
func ExportDOT(g *Graph, bw *coreio.BufWriter) error {
	return g.ExportDOT(bw)
}

// ExportDOT writes deterministic Graphviz DOT output to bw.
func (g *Graph) ExportDOT(bw *coreio.BufWriter) error {
	g.ensureBuilt()
	if err := bw.WriteString("digraph G {\n"); err != nil {
		return err
	}
	var line []byte
	V := len(g.names)
	for u := 0; u < V; u++ {
		line = append(line[:0], "  "...)
		line = appendDOTQuoted(line, g.names[u])
		line = append(line, " [weight="...)
		line = coreio.AppendIntDecimal(line, g.weights[u])
		line = append(line, "];\n"...)
		if err := bw.WriteBytes(line); err != nil {
			return err
		}
	}
	for u := 0; u < V; u++ {
		for _, v := range g.adj[u] {
			line = append(line[:0], "  "...)
			line = appendDOTQuoted(line, g.names[u])
			line = append(line, " -> "...)
			line = appendDOTQuoted(line, g.names[v])
			line = append(line, ";\n"...)
			if err := bw.WriteBytes(line); err != nil {
				return err
			}
		}
	}
	if err := bw.WriteString("}\n"); err != nil {
		return err
	}
	return bw.Flush()
}

// ---------- Zero-AST Streaming Canonical JSON Writers ----------

func writeStringArrayJSON(bw *coreio.BufWriter, items []string) error {
	if err := bw.WriteByte('['); err != nil {
		return err
	}
	var tmp []byte
	for i, s := range items {
		tmp = tmp[:0]
		if i > 0 {
			tmp = append(tmp, ',')
		}
		tmp = jsonx.AppendEscapedString(tmp, s)
		if err := bw.WriteBytes(tmp); err != nil {
			return err
		}
	}
	return bw.WriteByte(']')
}

// WriteJSON streams canonical compact JSON for SCCResult directly to bw.
func (r SCCResult) WriteJSON(bw *coreio.BufWriter) error {
	if err := bw.WriteString(`{"cyclic_count":`); err != nil {
		return err
	}
	if err := bw.WriteString(coreio.FormatIntDecimal(int64(r.CyclicCount))); err != nil {
		return err
	}
	if r.IsDAG {
		if err := bw.WriteString(`,"is_dag":true,"sccs":[`); err != nil {
			return err
		}
	} else {
		if err := bw.WriteString(`,"is_dag":false,"sccs":[`); err != nil {
			return err
		}
	}
	for i, comp := range r.SCCs {
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		if err := writeStringArrayJSON(bw, comp); err != nil {
			return err
		}
	}
	return bw.WriteString("]}")
}

// WriteJSON streams canonical compact JSON for TopoResult directly to bw.
func (r TopoResult) WriteJSON(bw *coreio.BufWriter) error {
	if r.IsDAG {
		if err := bw.WriteString(`{"is_dag":true,"order":`); err != nil {
			return err
		}
		if err := writeStringArrayJSON(bw, r.Order); err != nil {
			return err
		}
		return bw.WriteByte('}')
	}
	if err := bw.WriteString(`{"cycle":`); err != nil {
		return err
	}
	if err := writeStringArrayJSON(bw, r.Cycle); err != nil {
		return err
	}
	return bw.WriteString(`,"is_dag":false}`)
}

// WriteJSON streams canonical compact JSON for CycleResult directly to bw.
func (r CycleResult) WriteJSON(bw *coreio.BufWriter) error {
	if err := bw.WriteString(`{"cycle":`); err != nil {
		return err
	}
	if err := writeStringArrayJSON(bw, r.Cycle); err != nil {
		return err
	}
	if r.HasCycle {
		return bw.WriteString(`,"has_cycle":true}`)
	}
	return bw.WriteString(`,"has_cycle":false}`)
}

// WriteImpactJSON streams canonical compact JSON for `impact` directly to bw.
func WriteImpactJSON(bw *coreio.BufWriter, nodeID string, impacted []string) error {
	if err := bw.WriteString(`{"impacted":`); err != nil {
		return err
	}
	if err := writeStringArrayJSON(bw, impacted); err != nil {
		return err
	}
	if err := bw.WriteString(`,"node":`); err != nil {
		return err
	}
	var tmp []byte
	tmp = jsonx.AppendEscapedString(tmp, nodeID)
	tmp = append(tmp, '}')
	return bw.WriteBytes(tmp)
}

// WriteJSON streams canonical compact JSON for CriticalPathResult directly to bw.
func (r CriticalPathResult) WriteJSON(bw *coreio.BufWriter) error {
	if err := bw.WriteString(`{"path":`); err != nil {
		return err
	}
	if err := writeStringArrayJSON(bw, r.Path); err != nil {
		return err
	}
	if err := bw.WriteString(`,"total_weight":`); err != nil {
		return err
	}
	if err := bw.WriteString(coreio.FormatIntDecimal(r.TotalWeight)); err != nil {
		return err
	}
	return bw.WriteByte('}')
}

// ---------- jsonx.Value Builders for Stdlib Reuse ----------

// ToJSON converts SCCResult into a jsonx.Value matching the #38 wire contract.
func (r SCCResult) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	sccsArr := make([]*jsonx.Value, len(r.SCCs))
	for i, comp := range r.SCCs {
		arr := make([]*jsonx.Value, len(comp))
		for j, name := range comp {
			arr[j] = jsonx.StringVal(name)
		}
		sccsArr[i] = jsonx.ArrayVal(arr)
	}
	obj.ObjSet("sccs", jsonx.ArrayVal(sccsArr))
	obj.ObjSet("cyclic_count", jsonx.IntVal(int64(r.CyclicCount)))
	obj.ObjSet("is_dag", jsonx.BoolVal(r.IsDAG))
	return obj
}

// ToJSON converts TopoResult into a jsonx.Value matching the #38 wire contract.
func (r TopoResult) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("is_dag", jsonx.BoolVal(r.IsDAG))
	if r.IsDAG {
		arr := make([]*jsonx.Value, len(r.Order))
		for i, name := range r.Order {
			arr[i] = jsonx.StringVal(name)
		}
		obj.ObjSet("order", jsonx.ArrayVal(arr))
	} else {
		arr := make([]*jsonx.Value, len(r.Cycle))
		for i, name := range r.Cycle {
			arr[i] = jsonx.StringVal(name)
		}
		obj.ObjSet("cycle", jsonx.ArrayVal(arr))
	}
	return obj
}

// ToJSON converts CycleResult into a jsonx.Value matching the #38 wire contract.
func (r CycleResult) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("has_cycle", jsonx.BoolVal(r.HasCycle))
	arr := make([]*jsonx.Value, len(r.Cycle))
	for i, name := range r.Cycle {
		arr[i] = jsonx.StringVal(name)
	}
	obj.ObjSet("cycle", jsonx.ArrayVal(arr))
	return obj
}

// ImpactToJSON builds the canonical JSON value for the `impact` subcommand.
func ImpactToJSON(nodeID string, impacted []string) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("node", jsonx.StringVal(nodeID))
	arr := make([]*jsonx.Value, len(impacted))
	for i, name := range impacted {
		arr[i] = jsonx.StringVal(name)
	}
	obj.ObjSet("impacted", jsonx.ArrayVal(arr))
	return obj
}

// ToJSON converts CriticalPathResult into a jsonx.Value matching the #38 wire contract.
func (r CriticalPathResult) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("total_weight", jsonx.IntVal(r.TotalWeight))
	arr := make([]*jsonx.Value, len(r.Path))
	for i, name := range r.Path {
		arr[i] = jsonx.StringVal(name)
	}
	obj.ObjSet("path", jsonx.ArrayVal(arr))
	return obj
}

// CLISpec returns the declarative #12 clispec schema for the `depgraph` CLI.
func CLISpec() *clispec.CommandSpec {
	optFile := []clispec.PositionalSpec{
		{Name: "file", Type: "string", Required: false, Description: "JSON graph input file (or - for stdin)"},
	}
	return &clispec.CommandSpec{
		Name:        "depgraph",
		Description: "Directed graph engine: iterative Tarjan SCC, Kahn topo sort, cycle witness, impact, critical path, DOT",
		Subcommands: []*clispec.CommandSpec{
			{Name: "scc", Description: "Compute Strongly Connected Components", Positionals: optFile},
			{Name: "topo", Description: "Compute deterministic lexicographical topological order", Positionals: optFile},
			{Name: "cycle", Description: "Find deterministic shortest cycle witness", Positionals: optFile},
			{
				Name:        "impact",
				Description: "Compute transitive downstream impact excluding self",
				Flags: []clispec.FlagSpec{
					{Name: "node", Type: "string", Required: true, Description: "Source node ID"},
				},
				Positionals: optFile,
			},
			{Name: "critical-path", Description: "Compute maximum-weight directed path in a DAG", Positionals: optFile},
			{Name: "dot", Description: "Export deterministic Graphviz DOT", Positionals: optFile},
		},
	}
}
