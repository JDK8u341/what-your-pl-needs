package sheetx

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

type cellNode struct {
	idx          int
	coord        CellID
	coordStr     string
	raw          string
	isFormula    bool
	ast          *exprNode
	val          CellValue
	inCycle      bool
	deps         []int
	dependents   []int
	stampDirty   uint64
	stampChanged uint64
	stampEval    uint64
	stampVisited uint64
	inDeg        int
}

// Metrics summarizes incremental recalculation work.
type Metrics struct {
	RecalcCount  int
	EarlyCutoffs int
	EvalCalls    int
}

// DependencyTracker exposes the incremental dirty propagation & Early Cutoff engine.
type DependencyTracker struct {
	wb *Workbook
}

// Workbook manages cells, formulas, and incremental reactive evaluation.
type Workbook struct {
	nodes         []*cellNode
	index         *mapx.Map[uint64, int]
	gen           uint64
	totalRecalcs  int
	totalCutoffs  int
	totalEvalCall int
	lastRecalcs   int
	Tracker       *DependencyTracker
}

func hashCellKey(k uint64) uint64 {
	k ^= k >> 30
	k *= 0xbf58476d1ce4e5b9
	k ^= k >> 27
	k *= 0x94d049bb133111eb
	k ^= k >> 31
	return k
}

// NewWorkbook creates an empty reactive Workbook.
func NewWorkbook() *Workbook {
	wb := &Workbook{
		index: mapx.New[uint64, int](
			hashCellKey,
			func(a, b uint64) bool { return a == b },
		),
	}
	wb.Tracker = &DependencyTracker{wb: wb}
	return wb
}

func (wb *Workbook) ensureCell(cid CellID) *cellNode {
	key := cid.Key()
	if idx, ok := wb.index.Get(key); ok {
		return wb.nodes[idx]
	}
	idx := len(wb.nodes)
	n := &cellNode{
		idx:      idx,
		coord:    cid,
		coordStr: cid.String(),
		val:      EmptyVal(),
	}
	wb.nodes = append(wb.nodes, n)
	wb.index.Put(key, idx)
	return n
}

func (wb *Workbook) getCellNode(cid CellID) (*cellNode, bool) {
	idx, ok := wb.index.Get(cid.Key())
	if !ok {
		return nil, false
	}
	return wb.nodes[idx], true
}

func (wb *Workbook) setRawNoEval(cid CellID, raw string) *cellNode {
	n := wb.ensureCell(cid)
	n.raw = raw
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "=") {
		n.isFormula = true
		n.ast = parseFormulaAST(trimmed)
	} else {
		n.isFormula = false
		n.ast = nil
		n.val = parseLiteralValue(raw)
	}
	return n
}

func parseLiteralValue(raw string) CellValue {
	if raw == "" {
		return EmptyVal()
	}
	t := strings.TrimSpace(raw)
	if t == "" {
		return StringVal(raw)
	}
	if strings.EqualFold(t, "TRUE") {
		return BoolVal(true)
	}
	if strings.EqualFold(t, "FALSE") {
		return BoolVal(false)
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return NumberVal(f)
	}
	if strings.HasPrefix(t, "#") {
		return ErrorVal(strings.ToUpper(t))
	}
	return StringVal(raw)
}

// LoadCSV loads a CSV workbook (formulas prefixed with '=') and evaluates all cells in O(V+E).
func (wb *Workbook) LoadCSV(br *coreio.BufReader) error {
	r := csvx.NewReader(br, ',')
	rowIdx := 1
	for {
		rec, eof, err := r.NextRecord()
		if err != nil {
			return err
		}
		if eof {
			break
		}
		for colIdx, field := range rec {
			if field == "" {
				continue
			}
			cid := CellID{Col: colIdx + 1, Row: rowIdx}
			wb.setRawNoEval(cid, field)
		}
		rowIdx++
	}
	wb.evalAllInitial()
	return nil
}

// LoadJSON loads a workbook JSON (`{"cells": {"A1": 10, "B1": "=A1*2"}}`) and evaluates in O(V+E).
func (wb *Workbook) LoadJSON(data []byte) error {
	root, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		return err
	}
	if root == nil || root.Kind != jsonx.KindObject {
		return errors.New("workbook json: root must be object")
	}
	cellsObj := root
	if cv, ok := root.ObjGet("cells"); ok {
		if cv.Kind != jsonx.KindObject {
			return errors.New("workbook json: 'cells' must be object")
		}
		cellsObj = cv
	}
	var parseErr error
	cellsObj.ObjForEach(func(k string, v *jsonx.Value) {
		if parseErr != nil {
			return
		}
		cid, ok := ParseCellRef(k)
		if !ok {
			parseErr = fmt.Errorf("invalid cell ref %q", k)
			return
		}
		raw, err := jsonValToRaw(v)
		if err != nil {
			parseErr = fmt.Errorf("cell %s: %w", k, err)
			return
		}
		wb.setRawNoEval(cid, raw)
	})
	if parseErr != nil {
		return parseErr
	}
	wb.evalAllInitial()
	return nil
}

func jsonValToRaw(v *jsonx.Value) (string, error) {
	if v == nil || v.Kind == jsonx.KindNull {
		return "", nil
	}
	switch v.Kind {
	case jsonx.KindNumber:
		return v.NumRaw, nil
	case jsonx.KindString:
		return v.Str, nil
	case jsonx.KindBool:
		if v.Bool {
			return "TRUE", nil
		}
		return "FALSE", nil
	default:
		return "", errors.New("cell value must be string, number, bool, or null")
	}
}

// evalAllInitial evaluates all formula cells once at bulk load using memoized DFS + cycle detection.
func (wb *Workbook) evalAllInitial() {
	// state: 0=unvisited, 1=visiting, 2=done
	state := make([]uint8, len(wb.nodes))
	var visit func(idx int)
	visit = func(idx int) {
		if idx >= len(state) {
			return
		}
		if state[idx] == 2 {
			return
		}
		if state[idx] == 1 {
			wb.nodes[idx].inCycle = true
			wb.nodes[idx].val = ErrorVal("#CYCLE!")
			return
		}
		n := wb.nodes[idx]
		if !n.isFormula {
			state[idx] = 2
			return
		}
		state[idx] = 1
		var deps []int
		seen := make([]int, 0, 8)
		val, _ := wb.evalAST(n.ast, func(depCell CellID) CellValue {
			dn := wb.ensureCell(depCell)
			for dn.idx >= len(state) {
				state = append(state, 0)
			}
			if !containsInt(seen, dn.idx) {
				seen = append(seen, dn.idx)
				deps = append(deps, dn.idx)
			}
			if state[dn.idx] == 1 {
				dn.inCycle = true
				dn.val = ErrorVal("#CYCLE!")
				return ErrorVal("#CYCLE!")
			}
			if state[dn.idx] == 0 {
				visit(dn.idx)
			}
			return dn.val
		})
		n.deps = deps
		for _, di := range deps {
			wb.addDependent(wb.nodes[di], n.idx)
		}
		if n.inCycle {
			n.val = ErrorVal("#CYCLE!")
		} else {
			n.val = val
		}
		state[idx] = 2
	}

	limit := len(wb.nodes)
	for i := 0; i < limit; i++ {
		if wb.nodes[i].isFormula && state[i] == 0 {
			visit(i)
		}
	}
}

func (wb *Workbook) addDependent(target *cellNode, depIdx int) {
	if !containsInt(target.dependents, depIdx) {
		target.dependents = append(target.dependents, depIdx)
	}
}

func (wb *Workbook) removeDependent(target *cellNode, depIdx int) {
	for i, d := range target.dependents {
		if d == depIdx {
			last := len(target.dependents) - 1
			target.dependents[i] = target.dependents[last]
			target.dependents = target.dependents[:last]
			return
		}
	}
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (wb *Workbook) rebindDeps(n *cellNode, newDeps []int) {
	for _, oldD := range n.deps {
		if !containsInt(newDeps, oldD) {
			wb.removeDependent(wb.nodes[oldD], n.idx)
		}
	}
	for _, newD := range newDeps {
		if !containsInt(n.deps, newD) {
			wb.addDependent(wb.nodes[newD], n.idx)
		}
	}
	n.deps = newDeps
}

// SetCell updates a cell's raw input and incrementally propagates changes in O(|dirty|).
func (wb *Workbook) SetCell(ref string, raw string) (Metrics, error) {
	cid, ok := ParseCellRef(ref)
	if !ok {
		return Metrics{}, fmt.Errorf("invalid cell ref %q", ref)
	}
	return wb.Tracker.ApplyEdit(cid, raw), nil
}

// ClearCell clears a cell to empty and propagates incrementally.
func (wb *Workbook) ClearCell(ref string) (Metrics, error) {
	return wb.SetCell(ref, "")
}

// GetCell returns the current evaluated value of ref.
func (wb *Workbook) GetCell(ref string) (CellValue, bool) {
	cid, ok := ParseCellRef(ref)
	if !ok {
		return ErrorVal("#REF!"), false
	}
	n, found := wb.getCellNode(cid)
	if !found {
		return EmptyVal(), true
	}
	return n.val, true
}

// ApplyEdit updates target and runs topological dirty propagation + Early Cutoff + SCC cycle check.
func (dt *DependencyTracker) ApplyEdit(target CellID, raw string) Metrics {
	wb := dt.wb
	tn := wb.ensureCell(target)
	oldTargetVal := tn.val

	// Detach target's previous dependencies before building dirty subgraph.
	wb.rebindDeps(tn, nil)
	tn.inCycle = false
	wb.setRawNoEval(target, raw)

	wb.gen++
	gen := wb.gen

	// 1. Collect reachable dirty subgraph via BFS over reverse edges `dependents`.
	var dirtyList []*cellNode
	tn.stampDirty = gen
	dirtyList = append(dirtyList, tn)
	for head := 0; head < len(dirtyList); head++ {
		cur := dirtyList[head]
		for _, depIdx := range cur.dependents {
			dn := wb.nodes[depIdx]
			if dn.stampDirty != gen {
				dn.stampDirty = gen
				dirtyList = append(dirtyList, dn)
			}
		}
	}

	// 2. Compute in-degree restricted to dirtyList.
	for _, n := range dirtyList {
		inD := 0
		for _, depIdx := range n.deps {
			if wb.nodes[depIdx].stampDirty == gen {
				inD++
			}
		}
		n.inDeg = inD
	}

	// 3. Kahn topological sort over dirtyList.
	var queue []*cellNode
	for _, n := range dirtyList {
		if n.inDeg == 0 {
			queue = append(queue, n)
		}
	}
	order := make([]*cellNode, 0, len(dirtyList))
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		order = append(order, u)
		for _, depIdx := range u.dependents {
			v := wb.nodes[depIdx]
			if v.stampDirty == gen && v.inDeg > 0 {
				v.inDeg--
				if v.inDeg == 0 {
					queue = append(queue, v)
				}
			}
		}
	}

	recalcCnt := 0
	cutoffCnt := 0
	evalCalls := 0
	cycleDetected := len(order) < len(dirtyList)
	var hitPendingNodes []*cellNode

	// Handle target literal early: if target is a literal, no formula eval needed.
	if !tn.isFormula {
		tn.stampEval = gen
		if !tn.val.Equal(oldTargetVal) {
			tn.stampChanged = gen
		}
	}

	// 4. Evaluate in topological order with Early Cutoff and dynamic dependency rebinding.
	for _, n := range order {
		if n.idx == tn.idx && !n.isFormula {
			continue
		}
		if n.idx != tn.idx {
			hasChangedDep := false
			for _, depIdx := range n.deps {
				if wb.nodes[depIdx].stampChanged == gen {
					hasChangedDep = true
					break
				}
			}
			if !hasChangedDep && !n.inCycle {
				cutoffCnt++
				n.stampEval = gen
				continue
			}
		}

		oldVal := n.val
		if n.idx == tn.idx {
			oldVal = oldTargetVal
		}

		if !n.isFormula {
			n.inCycle = false
			n.stampEval = gen
			recalcCnt++
			if !n.val.Equal(oldVal) {
				n.stampChanged = gen
			}
			continue
		}

		var newDeps []int
		hitDirtyPending := false
		val, _ := wb.evalAST(n.ast, func(depCell CellID) CellValue {
			dn := wb.ensureCell(depCell)
			if !containsInt(newDeps, dn.idx) {
				newDeps = append(newDeps, dn.idx)
			}
			if dn.idx == n.idx {
				hitDirtyPending = true
				return ErrorVal("#CYCLE!")
			}
			if dn.stampDirty == gen && dn.stampEval != gen {
				hitDirtyPending = true
			}
			return dn.val
		})
		if hitDirtyPending {
			cycleDetected = true
			hitPendingNodes = append(hitPendingNodes, n)
		}
		wb.rebindDeps(n, newDeps)
		n.inCycle = false
		n.val = val
		n.stampEval = gen
		recalcCnt++
		evalCalls++
		if !val.Equal(oldVal) {
			n.stampChanged = gen
		}
	}

	// 5. Re-evaluate any blocked dirty nodes via cycle-guarded DFS so dynamic IF branches
	// that broke a stale cycle rebind their deps and recover cleanly, then run #38 graphx
	// Tarjan SCC on fresh deps if an active cycle still exists.
	if cycleDetected {
		var visitDirty func(n *cellNode) CellValue
		visitDirty = func(n *cellNode) CellValue {
			if n.stampEval == gen {
				return n.val
			}
			if n.stampVisited == gen {
				return ErrorVal("#CYCLE!")
			}
			n.stampVisited = gen

			oldVal := n.val
			if n.idx == tn.idx {
				oldVal = oldTargetVal
			}
			if !n.isFormula {
				n.inCycle = false
				n.stampEval = gen
				recalcCnt++
				if !n.val.Equal(oldVal) {
					n.stampChanged = gen
				}
				return n.val
			}

			var newDeps []int
			val, _ := wb.evalAST(n.ast, func(depCell CellID) CellValue {
				dn := wb.ensureCell(depCell)
				if !containsInt(newDeps, dn.idx) {
					newDeps = append(newDeps, dn.idx)
				}
				if dn.idx == n.idx {
					return ErrorVal("#CYCLE!")
				}
				if dn.stampDirty == gen && dn.stampEval != gen {
					if dn.stampVisited == gen {
						return ErrorVal("#CYCLE!")
					}
					return visitDirty(dn)
				}
				return dn.val
			})
			wb.rebindDeps(n, newDeps)
			n.inCycle = false
			n.val = val
			n.stampEval = gen
			recalcCnt++
			evalCalls++
			if !val.Equal(oldVal) {
				n.stampChanged = gen
			}
			return val
		}

		for _, n := range dirtyList {
			if n.stampEval != gen {
				visitDirty(n)
			}
		}

		for _, n := range hitPendingNodes {
			if !n.isFormula {
				continue
			}
			oldVal := n.val
			var newDeps []int
			val, _ := wb.evalAST(n.ast, func(depCell CellID) CellValue {
				dn := wb.ensureCell(depCell)
				if !containsInt(newDeps, dn.idx) {
					newDeps = append(newDeps, dn.idx)
				}
				if dn.idx == n.idx {
					return ErrorVal("#CYCLE!")
				}
				return dn.val
			})
			wb.rebindDeps(n, newDeps)
			n.val = val
			if !val.Equal(oldVal) {
				n.stampChanged = gen
			}
		}

		wb.resolveDirtyCycles(dirtyList, gen)
	}

	wb.totalRecalcs += recalcCnt
	wb.totalCutoffs += cutoffCnt
	wb.totalEvalCall += evalCalls
	wb.lastRecalcs = recalcCnt
	return Metrics{
		RecalcCount:  recalcCnt,
		EarlyCutoffs: cutoffCnt,
		EvalCalls:    evalCalls,
	}
}

func (wb *Workbook) resolveDirtyCycles(dirtyList []*cellNode, gen uint64) {
	names := make([]string, len(dirtyList))
	for i, n := range dirtyList {
		names[i] = n.coordStr
	}
	g, err := graphx.NewGraph(names)
	if err != nil {
		return
	}
	for _, n := range dirtyList {
		for _, depIdx := range n.deps {
			dn := wb.nodes[depIdx]
			if dn.stampDirty == gen {
				_ = g.AddEdge(n.coordStr, dn.coordStr)
			}
		}
	}
	sccRes := g.AnalyzeSCC()
	coordToNode := mapx.NewStringMapCap[*cellNode](len(dirtyList))
	for _, n := range dirtyList {
		coordToNode.Put(n.coordStr, n)
	}

	var cycleQueue []*cellNode
	for _, comp := range sccRes.SCCs {
		if len(comp) >= 2 || (len(comp) == 1 && g.HasSelfLoop(comp[0])) {
			for _, id := range comp {
				if cn, ok := coordToNode.Get(id); ok {
					cn.inCycle = true
					cn.val = ErrorVal("#CYCLE!")
					cycleQueue = append(cycleQueue, cn)
				}
			}
		}
	}
	// Propagate #CYCLE! to all dependents in dirtyList.
	for head := 0; head < len(cycleQueue); head++ {
		cur := cycleQueue[head]
		for _, depIdx := range cur.dependents {
			dn := wb.nodes[depIdx]
			if dn.stampDirty == gen && !dn.inCycle {
				dn.inCycle = true
				dn.val = ErrorVal("#CYCLE!")
				cycleQueue = append(cycleQueue, dn)
			}
		}
	}

	// Re-evaluate any non-cycle nodes in dirtyList that had not been evaluated due to Kahn block.
	for _, n := range dirtyList {
		if n.inCycle || n.stampEval == gen {
			continue
		}
		if n.isFormula {
			var newDeps []int
			val, _ := wb.evalAST(n.ast, func(depCell CellID) CellValue {
				dn := wb.ensureCell(depCell)
				if !containsInt(newDeps, dn.idx) {
					newDeps = append(newDeps, dn.idx)
				}
				return dn.val
			})
			wb.rebindDeps(n, newDeps)
			n.val = val
		}
		n.stampEval = gen
	}
}

// Metrics returns cumulative metrics.
func (wb *Workbook) Metrics() Metrics {
	return Metrics{
		RecalcCount:  wb.lastRecalcs,
		EarlyCutoffs: wb.totalCutoffs,
		EvalCalls:    wb.totalEvalCall,
	}
}

// TotalMetrics returns cumulative recalc count, early cutoffs, and eval calls.
func (wb *Workbook) TotalMetrics() (finalRecalc int, earlyCutoffs int, evalCalls int) {
	return wb.totalRecalcs, wb.totalCutoffs, wb.totalEvalCall
}

// Snapshot returns a JSON object mapping requested cell refs to their JSON values.
func (wb *Workbook) Snapshot(cells []string) *jsonx.Value {
	obj := jsonx.ObjectVal()
	for _, ref := range cells {
		v, _ := wb.GetCell(ref)
		obj.ObjSet(ref, cellValToJSON(v))
	}
	return obj
}

func cellValToJSON(v CellValue) *jsonx.Value {
	switch v.Kind {
	case ValEmpty:
		return jsonx.Null()
	case ValNumber:
		if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
			return jsonx.StringVal("#VALUE!")
		}
		if v.Num == 0 {
			return jsonx.IntVal(0)
		}
		return jsonx.FloatVal(v.Num)
	case ValString:
		return jsonx.StringVal(v.Str)
	case ValBool:
		return jsonx.BoolVal(v.Bool)
	case ValError:
		return jsonx.StringVal(v.Err)
	default:
		return jsonx.Null()
	}
}

func (wb *Workbook) evalAST(node *exprNode, readCell func(CellID) CellValue) (CellValue, bool) {
	if node == nil {
		return EmptyVal(), true
	}
	switch node.kind {
	case exprLit:
		return node.val, true
	case exprCell:
		return readCell(node.cell), true
	case exprRange:
		return ErrorVal("#VALUE!"), true
	case exprUnary:
		v, _ := wb.evalAST(node.left, readCell)
		if v.Kind == ValError {
			return v, true
		}
		f, ok := coerceNumber(v)
		if !ok {
			return ErrorVal("#VALUE!"), true
		}
		if node.op == tokMinus {
			f = -f
		}
		return NumberVal(f), true

	case exprBinary:
		lv, _ := wb.evalAST(node.left, readCell)
		if lv.Kind == ValError {
			return lv, true
		}
		rv, _ := wb.evalAST(node.right, readCell)
		if rv.Kind == ValError {
			return rv, true
		}
		switch node.op {
		case tokAmp:
			return StringVal(coerceString(lv) + coerceString(rv)), true
		case tokPlus, tokMinus, tokMul, tokDiv, tokPow:
			lf, ok1 := coerceNumber(lv)
			rf, ok2 := coerceNumber(rv)
			if !ok1 || !ok2 {
				return ErrorVal("#VALUE!"), true
			}
			switch node.op {
			case tokPlus:
				return NumberVal(lf + rf), true
			case tokMinus:
				return NumberVal(lf - rf), true
			case tokMul:
				return NumberVal(lf * rf), true
			case tokDiv:
				if rf == 0 {
					return ErrorVal("#DIV/0!"), true
				}
				return NumberVal(lf / rf), true
			case tokPow:
				res := math.Pow(lf, rf)
				if math.IsNaN(res) || math.IsInf(res, 0) {
					return ErrorVal("#VALUE!"), true
				}
				return NumberVal(res), true
			}
		case tokEq, tokNeq, tokLt, tokLe, tokGt, tokGe:
			cmp, ok := compareValues(lv, rv)
			if !ok {
				return ErrorVal("#VALUE!"), true
			}
			switch node.op {
			case tokEq:
				return BoolVal(cmp == 0), true
			case tokNeq:
				return BoolVal(cmp != 0), true
			case tokLt:
				return BoolVal(cmp < 0), true
			case tokLe:
				return BoolVal(cmp <= 0), true
			case tokGt:
				return BoolVal(cmp > 0), true
			case tokGe:
				return BoolVal(cmp >= 0), true
			}
		}

	case exprCall:
		return wb.evalCall(node.name, node.args, readCell), true
	}
	return ErrorVal("#VALUE!"), true
}

func (wb *Workbook) evalCall(name string, args []*exprNode, readCell func(CellID) CellValue) CellValue {
	switch name {
	case "IF":
		if len(args) < 2 || len(args) > 3 {
			return ErrorVal("#VALUE!")
		}
		condVal, _ := wb.evalAST(args[0], readCell)
		if condVal.Kind == ValError {
			return condVal
		}
		b, ok := coerceBool(condVal)
		if !ok {
			return ErrorVal("#VALUE!")
		}
		if b {
			res, _ := wb.evalAST(args[1], readCell)
			return res
		}
		if len(args) == 3 {
			res, _ := wb.evalAST(args[2], readCell)
			return res
		}
		return BoolVal(false)

	case "SUM", "AVG", "AVERAGE", "MIN", "MAX", "COUNT":
		if len(args) == 0 {
			return ErrorVal("#VALUE!")
		}
		var sum float64
		var count int
		minV := math.Inf(1)
		maxV := math.Inf(-1)

		pushVal := func(v CellValue, fromRange bool) (string, bool) {
			if v.Kind == ValError {
				return v.Err, false
			}
			if v.Kind == ValEmpty {
				return "", true
			}
			if fromRange && v.Kind != ValNumber {
				if name == "COUNT" {
					return "", true
				}
				return "", true
			}
			f, ok := coerceNumber(v)
			if !ok {
				if fromRange {
					return "", true
				}
				return "#VALUE!", false
			}
			sum += f
			count++
			if f < minV {
				minV = f
			}
			if f > maxV {
				maxV = f
			}
			return "", true
		}

		for _, a := range args {
			if a.kind == exprRange {
				for r := a.rng.Start.Row; r <= a.rng.End.Row; r++ {
					for c := a.rng.Start.Col; c <= a.rng.End.Col; c++ {
						v := readCell(CellID{Col: c, Row: r})
						if errStr, ok := pushVal(v, true); !ok {
							return ErrorVal(errStr)
						}
					}
				}
			} else {
				v, _ := wb.evalAST(a, readCell)
				if errStr, ok := pushVal(v, false); !ok {
					return ErrorVal(errStr)
				}
			}
		}

		switch name {
		case "SUM":
			return NumberVal(sum)
		case "COUNT":
			return NumberVal(float64(count))
		case "AVG", "AVERAGE":
			if count == 0 {
				return ErrorVal("#DIV/0!")
			}
			return NumberVal(sum / float64(count))
		case "MIN":
			if count == 0 {
				return NumberVal(0)
			}
			return NumberVal(minV)
		case "MAX":
			if count == 0 {
				return NumberVal(0)
			}
			return NumberVal(maxV)
		}

	case "VLOOKUP":
		if len(args) < 3 || len(args) > 4 {
			return ErrorVal("#VALUE!")
		}
		keyVal, _ := wb.evalAST(args[0], readCell)
		if keyVal.Kind == ValError {
			return keyVal
		}
		if args[1].kind != exprRange {
			return ErrorVal("#VALUE!")
		}
		rng := args[1].rng
		colIdxVal, _ := wb.evalAST(args[2], readCell)
		if colIdxVal.Kind == ValError {
			return colIdxVal
		}
		colIdxF, ok := coerceNumber(colIdxVal)
		if !ok {
			return ErrorVal("#VALUE!")
		}
		colIdx := int(colIdxF)
		nCols := rng.End.Col - rng.Start.Col + 1
		if colIdx < 1 || colIdx > nCols {
			return ErrorVal("#REF!")
		}
		rangeLookup := true
		if len(args) == 4 {
			exVal, _ := wb.evalAST(args[3], readCell)
			if exVal.Kind == ValError {
				return exVal
			}
			b, ok := coerceBool(exVal)
			if !ok {
				return ErrorVal("#VALUE!")
			}
			rangeLookup = b
		}
		// Exact match when rangeLookup is false (FALSE / 0), approximate sorted match when true.
		if !rangeLookup {
			for r := rng.Start.Row; r <= rng.End.Row; r++ {
				cand := readCell(CellID{Col: rng.Start.Col, Row: r})
				if cand.Kind == ValError {
					continue
				}
				if cmp, ok := compareValues(cand, keyVal); ok && cmp == 0 {
					return readCell(CellID{Col: rng.Start.Col + colIdx - 1, Row: r})
				}
			}
			return ErrorVal("#N/A")
		}
		bestRow := -1
		for r := rng.Start.Row; r <= rng.End.Row; r++ {
			cand := readCell(CellID{Col: rng.Start.Col, Row: r})
			if cand.Kind == ValEmpty || cand.Kind == ValError {
				continue
			}
			if cmp, ok := compareValues(cand, keyVal); ok && cmp <= 0 {
				bestRow = r
			} else {
				break
			}
		}
		if bestRow < 0 {
			return ErrorVal("#N/A")
		}
		return readCell(CellID{Col: rng.Start.Col + colIdx - 1, Row: bestRow})

	case "INDEX":
		if len(args) != 3 {
			return ErrorVal("#VALUE!")
		}
		if args[0].kind != exprRange {
			return ErrorVal("#VALUE!")
		}
		rng := args[0].rng
		rVal, _ := wb.evalAST(args[1], readCell)
		if rVal.Kind == ValError {
			return rVal
		}
		cVal, _ := wb.evalAST(args[2], readCell)
		if cVal.Kind == ValError {
			return cVal
		}
		rf, ok1 := coerceNumber(rVal)
		cf, ok2 := coerceNumber(cVal)
		if !ok1 || !ok2 {
			return ErrorVal("#VALUE!")
		}
		ri, ci := int(rf), int(cf)
		if ri < 1 || ri > rng.End.Row-rng.Start.Row+1 || ci < 1 || ci > rng.End.Col-rng.Start.Col+1 {
			return ErrorVal("#REF!")
		}
		return readCell(CellID{Col: rng.Start.Col + ci - 1, Row: rng.Start.Row + ri - 1})

	case "MATCH":
		if len(args) < 2 || len(args) > 3 {
			return ErrorVal("#VALUE!")
		}
		keyVal, _ := wb.evalAST(args[0], readCell)
		if keyVal.Kind == ValError {
			return keyVal
		}
		if args[1].kind != exprRange {
			return ErrorVal("#VALUE!")
		}
		rng := args[1].rng
		matchType := 1
		if len(args) == 3 {
			mtVal, _ := wb.evalAST(args[2], readCell)
			if mtVal.Kind == ValError {
				return mtVal
			}
			f, ok := coerceNumber(mtVal)
			if !ok {
				return ErrorVal("#VALUE!")
			}
			matchType = int(f)
		}
		var cells []CellID
		if rng.Start.Row == rng.End.Row {
			for c := rng.Start.Col; c <= rng.End.Col; c++ {
				cells = append(cells, CellID{Col: c, Row: rng.Start.Row})
			}
		} else if rng.Start.Col == rng.End.Col {
			for r := rng.Start.Row; r <= rng.End.Row; r++ {
				cells = append(cells, CellID{Col: rng.Start.Col, Row: r})
			}
		} else {
			return ErrorVal("#N/A")
		}
		if matchType == 0 {
			for idx, cid := range cells {
				v := readCell(cid)
				if cmp, ok := compareValues(v, keyVal); ok && cmp == 0 {
					return NumberVal(float64(idx + 1))
				}
			}
			return ErrorVal("#N/A")
		}
		bestIdx := -1
		for idx, cid := range cells {
			v := readCell(cid)
			if v.Kind == ValEmpty || v.Kind == ValError {
				continue
			}
			cmp, ok := compareValues(v, keyVal)
			if !ok {
				continue
			}
			if matchType > 0 {
				if cmp <= 0 {
					bestIdx = idx
				} else {
					break
				}
			} else {
				if cmp >= 0 {
					bestIdx = idx
				} else {
					break
				}
			}
		}
		if bestIdx < 0 {
			return ErrorVal("#N/A")
		}
		return NumberVal(float64(bestIdx + 1))
	}
	return ErrorVal("#NAME?")
}
