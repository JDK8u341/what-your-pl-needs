package pgraphx

import (
	"bytes"
	"errors"
	"math"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bptreex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// MatchPair represents one (a.id, b.id) Cypher query result.
type MatchPair struct {
	A string
	B string
}

// PathResult represents a Dijkstra shortest-path result.
type PathResult struct {
	Found    bool
	Distance float64
	Path     []string
}

// SCCReport summarizes iterative Tarjan SCC results via graphx.
type SCCReport struct {
	SCCCount    int
	LargestSCC  int
	CyclicCount int
	SCCs        [][]string
}

// ---------- Cypher Subset Parser ----------

type nodeSpec struct {
	varName string
	label   string
	props   *jsonx.Value // KindObject or nil
}

type orderSpec struct {
	varName string
	desc    bool
}

type cypherQuery struct {
	startNode nodeSpec
	edgeType  string
	minHop    int
	maxHop    int
	endNode   nodeSpec
	whereExpr whereNode
	orders    []orderSpec
	limit     int
}

type whereNode interface {
	isWhereNode()
}

type whereBin struct {
	op    string // "AND", "OR"
	left  whereNode
	right whereNode
}

func (whereBin) isWhereNode() {}

type whereNot struct {
	inner whereNode
}

func (whereNot) isWhereNode() {}

type whereCmp struct {
	leftVar  string
	leftAttr string
	op       string // "=", "!=", "<", "<=", ">", ">="
	lit      *jsonx.Value
	rightVar string
	rightAt  string
}

func (whereCmp) isWhereNode() {}

func parseNodePattern(s string) (nodeSpec, error) {
	s = strings.TrimSpace(s)
	var ns nodeSpec
	if s == "" {
		return ns, errors.New("pgraphx: empty node pattern")
	}
	// Optional inline { ... }
	if brace := strings.IndexByte(s, '{'); brace >= 0 {
		endBrace := strings.LastIndexByte(s, '}')
		if endBrace < brace || strings.TrimSpace(s[endBrace+1:]) != "" {
			return ns, errors.New("pgraphx: malformed inline property map")
		}
		propBody := s[brace : endBrace+1]
		pv, err := parseCypherPropMap(propBody)
		if err != nil {
			return ns, err
		}
		ns.props = pv
		s = strings.TrimSpace(s[:brace])
	}
	if colon := strings.IndexByte(s, ':'); colon >= 0 {
		ns.varName = strings.TrimSpace(s[:colon])
		ns.label = strings.TrimSpace(s[colon+1:])
		if ns.label == "" {
			return ns, errors.New("pgraphx: empty node label after ':'")
		}
	} else {
		ns.varName = strings.TrimSpace(s)
	}
	if ns.varName == "" {
		return ns, errors.New("pgraphx: node variable name required")
	}
	return ns, nil
}

func parseCypherPropMap(raw string) (*jsonx.Value, error) {
	// Accept standard JSON OR unquoted Cypher keys like {role: "eng", age: 30}
	if v, err := jsonx.Parse([]byte(raw), 16); err == nil && v.Kind == jsonx.KindObject {
		return v, nil
	}
	inner := strings.TrimSpace(raw)
	if len(inner) < 2 || inner[0] != '{' || inner[len(inner)-1] != '}' {
		return nil, errors.New("pgraphx: invalid property map")
	}
	inner = strings.TrimSpace(inner[1 : len(inner)-1])
	obj := jsonx.ObjectVal()
	if inner == "" {
		return obj, nil
	}
	// Split top-level commas outside quotes
	var parts []string
	inStr := byte(0)
	esc := false
	start := 0
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if inStr != 0 {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inStr = c
		} else if c == ',' {
			parts = append(parts, inner[start:i])
			start = i + 1
		}
	}
	parts = append(parts, inner[start:])
	for _, p := range parts {
		colon := strings.IndexByte(p, ':')
		if colon <= 0 {
			return nil, errors.New("pgraphx: malformed property entry: " + p)
		}
		k := strings.TrimSpace(p[:colon])
		if len(k) >= 2 && ((k[0] == '"' && k[len(k)-1] == '"') || (k[0] == '\'' && k[len(k)-1] == '\'')) {
			k = k[1 : len(k)-1]
		}
		if k == "" {
			return nil, errors.New("pgraphx: empty property key")
		}
		valStr := strings.TrimSpace(p[colon+1:])
		v, err := parseCypherLiteral(valStr)
		if err != nil {
			return nil, err
		}
		obj.ObjSet(k, v)
	}
	return obj, nil
}

func parseCypherLiteral(s string) (*jsonx.Value, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return jsonx.StringVal(s[1 : len(s)-1]), nil
	}
	v, err := jsonx.Parse([]byte(s), 8)
	if err != nil {
		return nil, errors.New("pgraphx: invalid literal: " + s)
	}
	return v, nil
}

func parseEdgePattern(s string) (edgeType string, minHop, maxHop int, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", 1, 1, nil
	}
	minHop, maxHop = 1, 1
	if star := strings.IndexByte(s, '*'); star >= 0 {
		typePart := strings.TrimSpace(s[:star])
		rangePart := strings.TrimSpace(s[star+1:])
		if strings.HasPrefix(typePart, ":") {
			edgeType = strings.TrimSpace(typePart[1:])
		} else if typePart != "" {
			return "", 0, 0, errors.New("pgraphx: invalid edge type syntax")
		}
		if rangePart == "" {
			minHop = 1
			maxHop = 1 << 20
		} else if dots := strings.Index(rangePart, ".."); dots >= 0 {
			loStr := strings.TrimSpace(rangePart[:dots])
			hiStr := strings.TrimSpace(rangePart[dots+2:])
			if loStr == "" {
				minHop = 1
			} else {
				lo, ok := coreio.ParseInt64(loStr)
				if !ok || lo < 0 {
					return "", 0, 0, errors.New("pgraphx: invalid min hop")
				}
				minHop = int(lo)
			}
			if hiStr == "" {
				maxHop = 1 << 20
			} else {
				hi, ok := coreio.ParseInt64(hiStr)
				if !ok || hi < 0 {
					return "", 0, 0, errors.New("pgraphx: invalid max hop")
				}
				maxHop = int(hi)
			}
			if minHop > maxHop {
				return "", 0, 0, errors.New("pgraphx: min hop > max hop")
			}
		} else {
			exact, ok := coreio.ParseInt64(rangePart)
			if !ok || exact < 0 {
				return "", 0, 0, errors.New("pgraphx: invalid exact hop")
			}
			minHop = int(exact)
			maxHop = int(exact)
		}
		return edgeType, minHop, maxHop, nil
	}
	if strings.HasPrefix(s, ":") {
		edgeType = strings.TrimSpace(s[1:])
		if edgeType == "" {
			return "", 0, 0, errors.New("pgraphx: empty edge type")
		}
		return edgeType, 1, 1, nil
	}
	return "", 0, 0, errors.New("pgraphx: invalid edge pattern: " + s)
}

func findKeywordOutsideStrings(s, kw string) int {
	upper := strings.ToUpper(s)
	kwU := strings.ToUpper(kw)
	inStr := byte(0)
	esc := false
	paren := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inStr = c
			continue
		}
		if c == '(' || c == '[' || c == '{' {
			paren++
			continue
		}
		if c == ')' || c == ']' || c == '}' {
			if paren > 0 {
				paren--
			}
			continue
		}
		if paren == 0 && i+len(kwU) <= len(upper) && upper[i:i+len(kwU)] == kwU {
			leftOK := i == 0 || !isIdentChar(upper[i-1])
			rightOK := i+len(kwU) == len(upper) || !isIdentChar(upper[i+len(kwU)])
			if leftOK && rightOK {
				return i
			}
		}
	}
	return -1
}

func isIdentChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}

func ParseCypher(raw string) (*cypherQuery, error) {
	qStr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), ";"))
	if len(qStr) < 6 || strings.ToUpper(qStr[:5]) != "MATCH" || isIdentChar(qStr[5]) {
		return nil, errors.New("pgraphx: query must start with MATCH")
	}
	rest := strings.TrimSpace(qStr[5:])

	retIdx := findKeywordOutsideStrings(rest, "RETURN")
	if retIdx < 0 {
		return nil, errors.New("pgraphx: Cypher query missing RETURN")
	}
	beforeRet := strings.TrimSpace(rest[:retIdx])
	afterRet := strings.TrimSpace(rest[retIdx+6:])

	var patStr, whereStr string
	if wIdx := findKeywordOutsideStrings(beforeRet, "WHERE"); wIdx >= 0 {
		patStr = strings.TrimSpace(beforeRet[:wIdx])
		whereStr = strings.TrimSpace(beforeRet[wIdx+5:])
	} else {
		patStr = beforeRet
	}

	// Parse pattern: (<start>)-[<edge>]->(<end>) or (<start>)-->(<end>)
	if !strings.HasPrefix(patStr, "(") {
		return nil, errors.New("pgraphx: invalid MATCH pattern")
	}
	closeStart := findMatchingDelim(patStr, 0, '(', ')')
	if closeStart < 0 {
		return nil, errors.New("pgraphx: unterminated start node pattern")
	}
	startNode, err := parseNodePattern(patStr[1:closeStart])
	if err != nil {
		return nil, err
	}
	mid := strings.TrimSpace(patStr[closeStart+1:])
	if !strings.HasPrefix(mid, "-") {
		return nil, errors.New("pgraphx: expected directed edge pattern '-...->'")
	}
	arrowIdx := strings.Index(mid, "->(")
	if arrowIdx < 0 {
		// Also tolerate whitespace between -> and (
		ai := strings.Index(mid, "->")
		if ai < 0 {
			return nil, errors.New("pgraphx: expected '->' in pattern")
		}
		arrowIdx = ai
	}
	edgeInner := strings.TrimSpace(mid[1:arrowIdx])
	if strings.HasPrefix(edgeInner, "[") && strings.HasSuffix(edgeInner, "]") {
		edgeInner = edgeInner[1 : len(edgeInner)-1]
	} else if edgeInner != "" && edgeInner != "-" {
		return nil, errors.New("pgraphx: edge pattern must be in [...]")
	} else {
		edgeInner = ""
	}
	edgeType, minHop, maxHop, err := parseEdgePattern(edgeInner)
	if err != nil {
		return nil, err
	}
	endPart := strings.TrimSpace(mid[arrowIdx+2:])
	if !strings.HasPrefix(endPart, "(") {
		return nil, errors.New("pgraphx: expected end node '(...)'")
	}
	closeEnd := findMatchingDelim(endPart, 0, '(', ')')
	if closeEnd < 0 || strings.TrimSpace(endPart[closeEnd+1:]) != "" {
		return nil, errors.New("pgraphx: invalid end node pattern")
	}
	endNode, err := parseNodePattern(endPart[1:closeEnd])
	if err != nil {
		return nil, err
	}

	cq := &cypherQuery{
		startNode: startNode,
		edgeType:  edgeType,
		minHop:    minHop,
		maxHop:    maxHop,
		endNode:   endNode,
		limit:     -1,
	}

	if whereStr != "" {
		wn, err := parseWhereExpr(whereStr)
		if err != nil {
			return nil, err
		}
		cq.whereExpr = wn
	}

	// Parse RETURN <a.id, b.id> [ORDER BY ...] [LIMIT k]
	retClause := afterRet
	if limIdx := findKeywordOutsideStrings(retClause, "LIMIT"); limIdx >= 0 {
		limStr := strings.TrimSpace(retClause[limIdx+5:])
		lv, ok := coreio.ParseInt64(limStr)
		if !ok || lv < 0 {
			return nil, errors.New("pgraphx: invalid LIMIT")
		}
		cq.limit = int(lv)
		retClause = strings.TrimSpace(retClause[:limIdx])
	}
	if ordIdx := findKeywordOutsideStrings(retClause, "ORDER"); ordIdx >= 0 {
		ordTail := strings.TrimSpace(retClause[ordIdx+5:])
		if !strings.HasPrefix(strings.ToUpper(ordTail), "BY") {
			return nil, errors.New("pgraphx: expected ORDER BY")
		}
		ordItems := strings.Split(strings.TrimSpace(ordTail[2:]), ",")
		for _, oi := range ordItems {
			fields := strings.Fields(strings.TrimSpace(oi))
			if len(fields) == 0 {
				continue
			}
			desc := false
			if len(fields) >= 2 && strings.ToUpper(fields[1]) == "DESC" {
				desc = true
			}
			dot := strings.IndexByte(fields[0], '.')
			vn := fields[0]
			if dot > 0 {
				vn = fields[0][:dot]
			}
			cq.orders = append(cq.orders, orderSpec{varName: vn, desc: desc})
		}
		retClause = strings.TrimSpace(retClause[:ordIdx])
	}
	if strings.TrimSpace(retClause) == "" {
		return nil, errors.New("pgraphx: empty RETURN clause")
	}

	return cq, nil
}

func findMatchingDelim(s string, start int, open, closeCh byte) int {
	depth := 0
	inStr := byte(0)
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inStr = c
		} else if c == open {
			depth++
		} else if c == closeCh {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// ---------- WHERE Expression Parser & Evaluator ----------

func parseWhereExpr(s string) (whereNode, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("pgraphx: empty WHERE expression")
	}
	// Strip redundant outer parens
	for strings.HasPrefix(s, "(") && findMatchingDelim(s, 0, '(', ')') == len(s)-1 {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if idx := findKeywordOutsideStrings(s, "OR"); idx >= 0 {
		l, err := parseWhereExpr(s[:idx])
		if err != nil {
			return nil, err
		}
		r, err := parseWhereExpr(s[idx+2:])
		if err != nil {
			return nil, err
		}
		return whereBin{op: "OR", left: l, right: r}, nil
	}
	if idx := findKeywordOutsideStrings(s, "AND"); idx >= 0 {
		l, err := parseWhereExpr(s[:idx])
		if err != nil {
			return nil, err
		}
		r, err := parseWhereExpr(s[idx+3:])
		if err != nil {
			return nil, err
		}
		return whereBin{op: "AND", left: l, right: r}, nil
	}
	if len(s) >= 4 && strings.ToUpper(s[:3]) == "NOT" && !isIdentChar(s[3]) {
		inner, err := parseWhereExpr(s[3:])
		if err != nil {
			return nil, err
		}
		return whereNot{inner: inner}, nil
	}

	ops := []string{"<=", ">=", "!=", "<>", "==", "=", "<", ">"}
	for _, op := range ops {
		if pos := findOpOutsideStrings(s, op); pos > 0 {
			lhs := strings.TrimSpace(s[:pos])
			rhs := strings.TrimSpace(s[pos+len(op):])
			normOp := op
			if normOp == "==" {
				normOp = "="
			} else if normOp == "<>" {
				normOp = "!="
			}
			dotL := strings.IndexByte(lhs, '.')
			if dotL <= 0 {
				return nil, errors.New("pgraphx: expected var.prop on LHS of WHERE: " + lhs)
			}
			c := whereCmp{
				leftVar:  strings.TrimSpace(lhs[:dotL]),
				leftAttr: strings.TrimSpace(lhs[dotL+1:]),
				op:       normOp,
			}
			if dotR := strings.IndexByte(rhs, '.'); dotR > 0 && rhs[0] != '"' && rhs[0] != '\'' && (rhs[0] < '0' || rhs[0] > '9') {
				c.rightVar = strings.TrimSpace(rhs[:dotR])
				c.rightAt = strings.TrimSpace(rhs[dotR+1:])
			} else {
				lit, err := parseCypherLiteral(rhs)
				if err != nil {
					return nil, err
				}
				c.lit = lit
			}
			return c, nil
		}
	}
	return nil, errors.New("pgraphx: invalid WHERE predicate: " + s)
}

func findOpOutsideStrings(s, op string) int {
	inStr := byte(0)
	esc := false
	for i := 0; i <= len(s)-len(op); i++ {
		c := s[i]
		if inStr != 0 {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inStr = c
			continue
		}
		if s[i:i+len(op)] == op {
			if (op == "=" || op == "<" || op == ">") && i > 0 && (s[i-1] == '<' || s[i-1] == '>' || s[i-1] == '!' || s[i-1] == '=') {
				continue
			}
			return i
		}
	}
	return -1
}

func nodeAttrValue(n *Node, attr string) *jsonx.Value {
	if attr == "id" {
		return jsonx.StringVal(n.ID)
	}
	if n.Props != nil && n.Props.Kind == jsonx.KindObject {
		if v, ok := n.Props.ObjGet(attr); ok {
			return v
		}
	}
	return nil
}

func compareJSONValues(a, b *jsonx.Value, op string) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Kind == jsonx.KindNumber && b.Kind == jsonx.KindNumber {
		fa, ea := a.Float64()
		fb, eb := b.Float64()
		if ea != nil || eb != nil {
			return false
		}
		switch op {
		case "=":
			return fa == fb
		case "!=":
			return fa != fb
		case "<":
			return fa < fb
		case "<=":
			return fa <= fb
		case ">":
			return fa > fb
		case ">=":
			return fa >= fb
		}
		return false
	}
	if a.Kind == jsonx.KindString && b.Kind == jsonx.KindString {
		c := coreio.CompareStrings(a.Str, b.Str)
		switch op {
		case "=":
			return c == 0
		case "!=":
			return c != 0
		case "<":
			return c < 0
		case "<=":
			return c <= 0
		case ">":
			return c > 0
		case ">=":
			return c >= 0
		}
		return false
	}
	if a.Kind == jsonx.KindBool && b.Kind == jsonx.KindBool {
		switch op {
		case "=":
			return a.Bool == b.Bool
		case "!=":
			return a.Bool != b.Bool
		}
		return false
	}
	if a.Kind == jsonx.KindNull && b.Kind == jsonx.KindNull {
		return op == "="
	}
	return false
}

func evalWhere(wn whereNode, startVar string, startN *Node, endVar string, endN *Node) bool {
	if wn == nil {
		return true
	}
	switch n := wn.(type) {
	case whereBin:
		if n.op == "AND" {
			return evalWhere(n.left, startVar, startN, endVar, endN) && evalWhere(n.right, startVar, startN, endVar, endN)
		}
		return evalWhere(n.left, startVar, startN, endVar, endN) || evalWhere(n.right, startVar, startN, endVar, endN)
	case whereNot:
		return !evalWhere(n.inner, startVar, startN, endVar, endN)
	case whereCmp:
		lookup := func(vn, attr string) *jsonx.Value {
			if vn == startVar {
				return nodeAttrValue(startN, attr)
			}
			if vn == endVar {
				return nodeAttrValue(endN, attr)
			}
			return nil
		}
		lv := lookup(n.leftVar, n.leftAttr)
		rv := n.lit
		if rv == nil && n.rightVar != "" {
			rv = lookup(n.rightVar, n.rightAt)
		}
		return compareJSONValues(lv, rv, n.op)
	}
	return false
}

// ---------- Candidate Lookup & Execution ----------

func nodeMatchesSpec(n *Node, spec nodeSpec) bool {
	if spec.label != "" {
		has := false
		for _, lb := range n.Labels {
			if lb == spec.label {
				has = true
				break
			}
		}
		if !has {
			return false
		}
	}
	if spec.props != nil && spec.props.Kind == jsonx.KindObject {
		okAll := true
		spec.props.ObjForEach(func(k string, want *jsonx.Value) {
			if !okAll {
				return
			}
			got := nodeAttrValue(n, k)
			if !compareJSONValues(got, want, "=") {
				okAll = false
			}
		})
		if !okAll {
			return false
		}
	}
	return true
}

func (db *GraphDB) scanLabelNIDs(label string) ([]uint32, error) {
	start := []byte("l\x00" + label + "\x00")
	end := append(append([]byte{}, start...), 0xFF, 0xFF, 0xFF, 0xFF)
	kvs, err := db.labelBPT.Scan(start, end)
	if err != nil {
		return nil, err
	}
	nids := make([]uint32, 0, len(kvs))
	for _, kv := range kvs {
		if len(kv.Key) == len(start)+4 {
			nids = append(nids, cborx.ReadBE32(kv.Key[len(start):]))
		}
	}
	return nids, nil
}

func (db *GraphDB) scanPropNIDs(propKey string, val *jsonx.Value) ([]uint32, bool, error) {
	vs, ok := canonicalScalarForIndex(val)
	if !ok {
		return nil, false, nil
	}
	prefix := "p\x00" + propKey + "\x00" + vs + "\x00"
	if len(prefix)+4 > bptreex.MaxKeyLen {
		return nil, false, nil
	}
	start := []byte(prefix)
	end := append(append([]byte{}, start...), 0xFF, 0xFF, 0xFF, 0xFF)
	kvs, err := db.propBPT.Scan(start, end)
	if err != nil {
		return nil, false, err
	}
	nids := make([]uint32, 0, len(kvs))
	for _, kv := range kvs {
		if len(kv.Key) == len(prefix)+4 {
			nids = append(nids, cborx.ReadBE32(kv.Key[len(prefix):]))
		}
	}
	return nids, true, nil
}

func (db *GraphDB) findCandidateNodes(spec nodeSpec) ([]*Node, error) {
	var candNIDs []uint32
	indexed := false

	if spec.props != nil && spec.props.Kind == jsonx.KindObject {
		var bestKey string
		var bestVal *jsonx.Value
		spec.props.ObjForEach(func(k string, v *jsonx.Value) {
			if bestVal == nil {
				bestKey = k
				bestVal = v
			}
		})
		if bestVal != nil {
			nids, ok, err := db.scanPropNIDs(bestKey, bestVal)
			if err != nil {
				return nil, err
			}
			if ok {
				candNIDs = nids
				indexed = true
			}
		}
	}
	if !indexed && spec.label != "" {
		nids, err := db.scanLabelNIDs(spec.label)
		if err != nil {
			return nil, err
		}
		candNIDs = nids
		indexed = true
	}

	var out []*Node
	if indexed {
		for _, nid := range candNIDs {
			n, err := db.GetNodeByNID(nid, true)
			if err != nil {
				continue
			}
			if nodeMatchesSpec(n, spec) {
				out = append(out, n)
			}
		}
		return out, nil
	}

	// Full node table scan ("n\x00..." range)
	kvs, err := db.nodesBPT.Scan([]byte("n\x00\x00\x00\x00\x00"), []byte("n\x00\xFF\xFF\xFF\xFF"))
	if err != nil {
		return nil, err
	}
	for _, kv := range kvs {
		if len(kv.Key) != 6 {
			continue
		}
		nid := cborx.ReadBE32(kv.Key[2:6])
		n, err := decodeNodeBytes(nid, kv.Value, true)
		if err != nil {
			continue
		}
		if nodeMatchesSpec(n, spec) {
			out = append(out, n)
		}
	}
	return out, nil
}

// Query executes a cycle-pruned Cypher-subset pattern query.
func (db *GraphDB) Query(qStr string) ([]MatchPair, error) {
	cq, err := ParseCypher(qStr)
	if err != nil {
		return nil, err
	}
	starts, err := db.findCandidateNodes(cq.startNode)
	if err != nil {
		return nil, err
	}

	// Optional precomputed end candidate set if endNode has label/props (fast rejection before decoding end Node!)
	var allowedEnds *mapx.Map[uint32, *Node]
	if cq.endNode.label != "" || (cq.endNode.props != nil && cq.endNode.props.ObjLen() > 0) {
		ends, err := db.findCandidateNodes(cq.endNode)
		if err != nil {
			return nil, err
		}
		allowedEnds = mapx.New[uint32, *Node](u32Hash, u32Eq)
		for _, en := range ends {
			allowedEnds.Put(en.NID, en)
		}
		if allowedEnds.Len() == 0 {
			return nil, nil
		}
	}

	nodeCache := mapx.New[uint32, *Node](u32Hash, u32Eq)
	getNodeCached := func(nid uint32) *Node {
		if allowedEnds != nil {
			if n, ok := allowedEnds.Get(nid); ok {
				return n
			}
			return nil
		}
		if n, ok := nodeCache.Get(nid); ok {
			return n
		}
		n, err := db.GetNodeByNID(nid, true)
		if err != nil {
			return nil
		}
		nodeCache.Put(nid, n)
		return n
	}

	var results []MatchPair
	for _, s := range starts {
		nodeCache.Put(s.NID, s)
		// Cycle-pruned layered BFS:
		// - States with depth < minHop track (nid, depth) via 64-bit (nid<<32 | depth) so no bit overflow occurs.
		// - Once depth >= minHop, any node only needs to be expanded AT MOST ONCE (since earlier arrival
		//   satisfies >= minHop and has strictly more remaining hop budget <= maxHop), preventing cyclic blowup on * / *..1M!
		visitedPreMin := mapx.New[uint64, bool](u64Hash, u64Eq)
		visitedAtOrAfterMin := mapx.New[uint32, bool](u32Hash, u32Eq)
		matchedEnds := mapx.New[uint32, bool](u32Hash, u32Eq)

		type state struct {
			nid   uint32
			depth int
		}
		frontier := []state{{nid: s.NID, depth: 0}}
		if cq.minHop == 0 {
			visitedAtOrAfterMin.Put(s.NID, true)
			if endN := getNodeCached(s.NID); endN != nil && evalWhere(cq.whereExpr, cq.startNode.varName, s, cq.endNode.varName, endN) {
				matchedEnds.Put(s.NID, true)
			}
		}

		for len(frontier) > 0 {
			var next []state
			for _, st := range frontier {
				if st.depth >= cq.maxHop {
					continue
				}
				adj, err := db.readAdj(db.outBPT, st.nid)
				if err != nil {
					return nil, err
				}
				nd := st.depth + 1
				for _, e := range adj {
					if cq.edgeType != "" && e.edgeType != cq.edgeType {
						continue
					}
					if nd >= cq.minHop {
						if visitedAtOrAfterMin.Has(e.peerNID) {
							continue
						}
						visitedAtOrAfterMin.Put(e.peerNID, true)
						if !matchedEnds.Has(e.peerNID) {
							if endN := getNodeCached(e.peerNID); endN != nil {
								if evalWhere(cq.whereExpr, cq.startNode.varName, s, cq.endNode.varName, endN) {
									matchedEnds.Put(e.peerNID, true)
								}
							}
						}
					} else {
						key := (uint64(e.peerNID) << 32) | uint64(nd)
						if visitedPreMin.Has(key) {
							continue
						}
						visitedPreMin.Put(key, true)
					}
					if nd < cq.maxHop {
						next = append(next, state{nid: e.peerNID, depth: nd})
					}
				}
			}
			frontier = next
		}

		matchedEnds.ForEach(func(enid uint32, _ bool) {
			en := getNodeCached(enid)
			if en != nil {
				results = append(results, MatchPair{A: s.ID, B: en.ID})
			}
		})
	}

	// Deterministic sort
	sortx.SortStable(results, func(x, y MatchPair) int {
		for _, os := range cq.orders {
			var c int
			if os.varName == cq.startNode.varName {
				c = coreio.CompareStrings(x.A, y.A)
			} else {
				c = coreio.CompareStrings(x.B, y.B)
			}
			if os.desc {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		if c := coreio.CompareStrings(x.A, y.A); c != 0 {
			return c
		}
		return coreio.CompareStrings(x.B, y.B)
	})
	if cq.limit >= 0 && len(results) > cq.limit {
		results = results[:cq.limit]
	}
	return results, nil
}

// ---------- Weighted Dijkstra Shortest Path (Custom MinHeap) ----------

type dijkItem struct {
	dist float64
	nid  uint32
	id   string
}

type dijkHeap []dijkItem

func (h *dijkHeap) push(it dijkItem) {
	*h = append(*h, it)
	i := len(*h) - 1
	for i > 0 {
		p := (i - 1) / 2
		if heapLess((*h)[p], (*h)[i]) {
			break
		}
		(*h)[p], (*h)[i] = (*h)[i], (*h)[p]
		i = p
	}
}

func (h *dijkHeap) pop() dijkItem {
	top := (*h)[0]
	n := len(*h) - 1
	(*h)[0] = (*h)[n]
	*h = (*h)[:n]
	i := 0
	for {
		l := 2*i + 1
		if l >= n {
			break
		}
		best := l
		r := l + 1
		if r < n && heapLess((*h)[r], (*h)[l]) {
			best = r
		}
		if heapLess((*h)[i], (*h)[best]) {
			break
		}
		(*h)[i], (*h)[best] = (*h)[best], (*h)[i]
		i = best
	}
	return top
}

func heapLess(a, b dijkItem) bool {
	if a.dist != b.dist {
		return a.dist < b.dist
	}
	return coreio.CompareStrings(a.id, b.id) < 0
}

// ShortestPath finds the weighted Dijkstra shortest path between fromID and toID.
func (db *GraphDB) ShortestPath(fromID, toID, weightProp, edgeType string) (PathResult, error) {
	srcNID, ok1, err := db.LookupNID(fromID)
	if err != nil || !ok1 {
		return PathResult{}, errors.New("pgraphx: unknown source node: " + fromID)
	}
	dstNID, ok2, err := db.LookupNID(toID)
	if err != nil || !ok2 {
		return PathResult{}, errors.New("pgraphx: unknown target node: " + toID)
	}
	if fromID == toID {
		return PathResult{Found: true, Distance: 0, Path: []string{fromID}}, nil
	}

	idCache := mapx.New[uint32, string](u32Hash, u32Eq)
	idCache.Put(srcNID, fromID)
	idCache.Put(dstNID, toID)
	getID := func(nid uint32) string {
		if s, ok := idCache.Get(nid); ok {
			return s
		}
		n, err := db.GetNodeByNID(nid, false)
		if err != nil {
			return ""
		}
		idCache.Put(nid, n.ID)
		return n.ID
	}

	distMap := mapx.New[uint32, float64](u32Hash, u32Eq)
	parentMap := mapx.New[uint32, uint32](u32Hash, u32Eq)
	settled := mapx.New[uint32, bool](u32Hash, u32Eq)

	distMap.Put(srcNID, 0)
	var pq dijkHeap
	pq.push(dijkItem{dist: 0, nid: srcNID, id: fromID})

	for len(pq) > 0 {
		cur := pq.pop()
		if settled.Has(cur.nid) {
			continue
		}
		settled.Put(cur.nid, true)
		if cur.nid == dstNID {
			break
		}
		adj, err := db.readAdj(db.outBPT, cur.nid)
		if err != nil {
			return PathResult{}, err
		}
		for _, e := range adj {
			if edgeType != "" && e.edgeType != edgeType {
				continue
			}
			w, werr := extractEdgeWeight(e.propsRaw, weightProp)
			if werr != nil {
				return PathResult{}, werr
			}
			nd := cur.dist + w
			if math.IsInf(nd, 0) || math.IsNaN(nd) {
				continue
			}
			oldD, seen := distMap.Get(e.peerNID)
			if !seen || nd < oldD {
				distMap.Put(e.peerNID, nd)
				parentMap.Put(e.peerNID, cur.nid)
				pq.push(dijkItem{dist: nd, nid: e.peerNID, id: getID(e.peerNID)})
			} else if nd == oldD {
				// Lexicographical tie-break on parent node ID
				oldPar, hasP := parentMap.Get(e.peerNID)
				if hasP && coreio.CompareStrings(cur.id, getID(oldPar)) < 0 {
					parentMap.Put(e.peerNID, cur.nid)
				}
			}
		}
	}

	bestDist, ok := distMap.Get(dstNID)
	if !ok {
		return PathResult{Found: false, Distance: 0, Path: []string{}}, nil
	}
	var rev []string
	cur := dstNID
	for {
		rev = append(rev, getID(cur))
		if cur == srcNID {
			break
		}
		p, ok := parentMap.Get(cur)
		if !ok {
			return PathResult{Found: false, Path: []string{}}, nil
		}
		cur = p
	}
	path := make([]string, len(rev))
	for i := range rev {
		path[i] = rev[len(rev)-1-i]
	}
	return PathResult{Found: true, Distance: bestDist, Path: path}, nil
}

// ---------- Iterative Tarjan SCC ----------

type pTarjanFrame struct {
	u          int32
	arenaStart int32
	arenaEnd   int32
	cur        int32
}

func (db *GraphDB) scanAllNodeNIDs() ([]uint32, error) {
	nextNID := db.getMetaU64("next_nid")
	var nids []uint32
	sorted := true
	appendKVs := func(kvs []bptreex.KVEntry) {
		for _, kv := range kvs {
			if len(kv.Key) != 6 {
				continue
			}
			nid := cborx.ReadBE32(kv.Key[2:6])
			if len(nids) > 0 && nid <= nids[len(nids)-1] {
				sorted = false
			}
			nids = append(nids, nid)
		}
	}

	if nextNID > 0 && nextNID <= 2_000_000 {
		const batch = uint64(4096)
		var lo uint64
		var startKey [6]byte
		var endKey [6]byte
		startKey[0], startKey[1] = 'n', 0
		endKey[0], endKey[1] = 'n', 0
		for lo < nextNID {
			hi := lo + batch - 1
			if hi >= nextNID {
				hi = nextNID - 1
			}
			cborx.WriteBE32(startKey[2:6], uint32(lo))
			cborx.WriteBE32(endKey[2:6], uint32(hi))
			kvs, err := db.nodesBPT.Scan(startKey[:], endKey[:])
			if err != nil {
				return nil, err
			}
			appendKVs(kvs)
			lo = hi + 1
		}
		// Defensive tail scan in case any key exists >= nextNID.
		cborx.WriteBE32(startKey[2:6], uint32(nextNID))
		cborx.WriteBE32(endKey[2:6], 0xFFFFFFFF)
		kvs, err := db.nodesBPT.Scan(startKey[:], endKey[:])
		if err != nil {
			return nil, err
		}
		appendKVs(kvs)
	} else {
		kvs, err := db.nodesBPT.Scan([]byte("n\x00\x00\x00\x00\x00"), []byte("n\x00\xFF\xFF\xFF\xFF"))
		if err != nil {
			return nil, err
		}
		appendKVs(kvs)
	}

	if !sorted && len(nids) > 1 {
		sortInPlace(nids, func(a, b uint32) bool { return a < b })
	}
	return nids, nil
}

func (db *GraphDB) sccFast(edgeType string) (SCCReport, error) {
	nids, err := db.scanAllNodeNIDs()
	if err != nil {
		return SCCReport{}, err
	}
	V := len(nids)
	if V == 0 {
		return SCCReport{}, nil
	}

	maxNID := nids[V-1]
	var nidToIdx []int32
	if uint64(maxNID) <= 4*uint64(V) && maxNID <= 4_000_000 {
		nidToIdx = make([]int32, maxNID+1)
		for i := range nidToIdx {
			nidToIdx[i] = -1
		}
		for i, nid := range nids {
			nidToIdx[nid] = int32(i)
		}
	}

	lookupIdx := func(nid uint32) int32 {
		if nidToIdx != nil {
			if nid > maxNID {
				return -1
			}
			return nidToIdx[nid]
		}
		lo, hi := 0, V
		for lo < hi {
			mid := lo + (hi-lo)/2
			if nids[mid] < nid {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo < V && nids[lo] == nid {
			return int32(lo)
		}
		return -1
	}

	index := make([]int32, V)
	for i := range index {
		index[i] = -1
	}
	lowlink := make([]int32, V)
	onStack := make([]bool, V)
	hasSelfLoop := make([]bool, V)
	initCap := V
	if initCap > 1024 {
		initCap = 1024
	}
	tarjanStack := make([]int32, 0, initCap)
	callStack := make([]pTarjanFrame, 0, 64)
	var adjArena []int32
	var nextIdx int32

	sccCount := 0
	largestSCC := 0
	cyclicCount := 0

	pushNode := func(u int32) error {
		index[u] = nextIdx
		lowlink[u] = nextIdx
		nextIdx++
		tarjanStack = append(tarjanStack, u)
		onStack[u] = true
		arenaStart := int32(len(adjArena))
		var self bool
		var rerr error
		adjArena, self, rerr = db.readAdjPeersFiltered(db.outBPT, nids[u], edgeType, adjArena, lookupIdx)
		if rerr != nil {
			return rerr
		}
		if self {
			hasSelfLoop[u] = true
		}
		arenaEnd := int32(len(adjArena))
		callStack = append(callStack, pTarjanFrame{
			u:          u,
			arenaStart: arenaStart,
			arenaEnd:   arenaEnd,
			cur:        arenaStart,
		})
		return nil
	}

	for start := 0; start < V; start++ {
		if index[start] != -1 {
			continue
		}
		if err := pushNode(int32(start)); err != nil {
			return SCCReport{}, err
		}
		for len(callStack) > 0 {
			top := &callStack[len(callStack)-1]
			u := top.u
			if top.cur < top.arenaEnd {
				w := adjArena[top.cur]
				top.cur++
				if index[w] == -1 {
					if err := pushNode(w); err != nil {
						return SCCReport{}, err
					}
				} else if onStack[w] {
					if index[w] < lowlink[u] {
						lowlink[u] = index[w]
					}
				}
			} else {
				adjArena = adjArena[:top.arenaStart]
				callStack = callStack[:len(callStack)-1]
				if len(callStack) > 0 {
					parent := callStack[len(callStack)-1].u
					if lowlink[u] < lowlink[parent] {
						lowlink[parent] = lowlink[u]
					}
				}
				if lowlink[u] == index[u] {
					compSize := 0
					compHasSelf := false
					for {
						w := tarjanStack[len(tarjanStack)-1]
						tarjanStack = tarjanStack[:len(tarjanStack)-1]
						onStack[w] = false
						compSize++
						if hasSelfLoop[w] {
							compHasSelf = true
						}
						if w == u {
							break
						}
					}
					sccCount++
					if compSize > largestSCC {
						largestSCC = compSize
					}
					if compSize > 1 || (compSize == 1 && compHasSelf) {
						cyclicCount++
					}
				}
			}
		}
	}

	return SCCReport{
		SCCCount:    sccCount,
		LargestSCC:  largestSCC,
		CyclicCount: cyclicCount,
	}, nil
}

func (db *GraphDB) SCC(edgeType string, includeLists bool) (SCCReport, error) {
	if !includeLists {
		return db.sccFast(edgeType)
	}

	g := graphx.NewEmptyGraph()
	nidToID := mapx.New[uint32, string](u32Hash, u32Eq)

	kvs, err := db.nodesBPT.Scan([]byte("n\x00\x00\x00\x00\x00"), []byte("n\x00\xFF\xFF\xFF\xFF"))
	if err != nil {
		return SCCReport{}, err
	}
	for _, kv := range kvs {
		if len(kv.Key) != 6 {
			continue
		}
		nid := cborx.ReadBE32(kv.Key[2:6])
		n, err := decodeNodeBytes(nid, kv.Value, false)
		if err != nil {
			return SCCReport{}, err
		}
		nidToID.Put(nid, n.ID)
		if err := g.AddNode(n.ID, 1); err != nil {
			return SCCReport{}, err
		}
	}

	// Stream out_adj chunks sequentially in key order (no massive single Scan allocation!)
	var addErr error
	nidToID.ForEach(func(nid uint32, fromID string) {
		if addErr != nil {
			return
		}
		adj, err := db.readAdj(db.outBPT, nid)
		if err != nil {
			addErr = err
			return
		}
		for _, e := range adj {
			if edgeType != "" && e.edgeType != edgeType {
				continue
			}
			if toID, ok := nidToID.Get(e.peerNID); ok {
				if err := g.AddEdge(fromID, toID); err != nil {
					addErr = err
					return
				}
			}
		}
	})
	if addErr != nil {
		return SCCReport{}, addErr
	}

	res := g.AnalyzeSCC()
	largest := 0
	for _, c := range res.SCCs {
		if len(c) > largest {
			largest = len(c)
		}
	}
	return SCCReport{
		SCCCount:    len(res.SCCs),
		LargestSCC:  largest,
		CyclicCount: res.CyclicCount,
		SCCs:        res.SCCs,
	}, nil
}

// ---------- Helpers for JSON Output ----------

func EncodeQueryJSON(matches []MatchPair) []byte {
	obj := jsonx.ObjectVal()
	arr := make([]*jsonx.Value, len(matches))
	for i, m := range matches {
		item := jsonx.ObjectVal()
		item.ObjSet("a", jsonx.StringVal(m.A))
		item.ObjSet("b", jsonx.StringVal(m.B))
		arr[i] = item
	}
	obj.ObjSet("matches", jsonx.ArrayVal(arr))
	obj.ObjSet("count", jsonx.IntVal(int64(len(matches))))
	b, _ := jsonx.EncodeCompact(obj)
	return append(b, '\n')
}

func EncodePathJSON(res PathResult) []byte {
	obj := jsonx.ObjectVal()
	obj.ObjSet("found", jsonx.BoolVal(res.Found))
	if res.Found {
		obj.ObjSet("distance", jsonx.FloatVal(res.Distance))
	} else {
		obj.ObjSet("distance", jsonx.Null())
	}
	arr := make([]*jsonx.Value, len(res.Path))
	for i, p := range res.Path {
		arr[i] = jsonx.StringVal(p)
	}
	obj.ObjSet("path", jsonx.ArrayVal(arr))
	b, _ := jsonx.EncodeCompact(obj)
	return append(b, '\n')
}

func EncodeSCCJSON(rep SCCReport, verbose bool) []byte {
	obj := jsonx.ObjectVal()
	obj.ObjSet("scc_count", jsonx.IntVal(int64(rep.SCCCount)))
	obj.ObjSet("largest_scc", jsonx.IntVal(int64(rep.LargestSCC)))
	obj.ObjSet("cyclic_count", jsonx.IntVal(int64(rep.CyclicCount)))
	if verbose {
		sccs := make([]*jsonx.Value, len(rep.SCCs))
		for i, comp := range rep.SCCs {
			arr := make([]*jsonx.Value, len(comp))
			for j, id := range comp {
				arr[j] = jsonx.StringVal(id)
			}
			sccs[i] = jsonx.ArrayVal(arr)
		}
		obj.ObjSet("sccs", jsonx.ArrayVal(sccs))
	}
	b, _ := jsonx.EncodeCompact(obj)
	return append(b, '\n')
}

func initPgraphxBytes() {
	_ = bytes.Equal(nil, nil)
}
