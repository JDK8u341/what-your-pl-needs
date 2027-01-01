package sqlx

import (
	"errors"
	"math"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// QueryResult holds the output of executing a single SQL statement.
type QueryResult struct {
	IsQuery  bool
	Columns  []string
	Rows     []Row
	Affected int64
}

// Operator is the pull-based Volcano physical execution interface.
type Operator interface {
	Open() error
	Next() (Row, bool, error)
	Close() error
	Schema() []BoundCol
}

type evalContext struct {
	exec        *Executor
	outerSchema []BoundCol
	outerRow    Row
}

func (ec *evalContext) childCtx(schema []BoundCol, row Row) *evalContext {
	return &evalContext{
		exec:        ec.exec,
		outerSchema: schema,
		outerRow:    row,
	}
}

func (ec *evalContext) eval(e Expr, schema []BoundCol, row Row) (Value, error) {
	if e == nil {
		return NullVal(), nil
	}
	switch n := e.(type) {
	case *LiteralExpr:
		return n.Val, nil

	case *ColRefExpr:
		if idx, err := resolveColIndex(schema, n.Table, n.Col); err == nil {
			return row[idx], nil
		}
		if len(ec.outerSchema) > 0 {
			if idx, err := resolveColIndex(ec.outerSchema, n.Table, n.Col); err == nil {
				return ec.outerRow[idx], nil
			}
		}
		return NullVal(), errors.New("sqlx: unbound column: " + n.Col)

	case *UnaryExpr:
		v, err := ec.eval(n.Expr, schema, row)
		if err != nil {
			return NullVal(), err
		}
		if n.Op == "NOT" {
			return TriNot(ValueToTri(v)).ToValue(), nil
		}
		if n.Op == "-" {
			if v.Kind == TypeNull {
				return NullVal(), nil
			}
			if v.Kind == TypeInteger {
				return IntVal(-v.I64), nil
			}
			if v.Kind == TypeReal {
				return RealVal(-v.F64), nil
			}
			return NullVal(), errors.New("sqlx: unary '-' requires numeric operand")
		}
		return v, nil

	case *IsNullExpr:
		v, err := ec.eval(n.Expr, schema, row)
		if err != nil {
			return NullVal(), err
		}
		isN := v.IsNull()
		if n.Not {
			return BoolVal(!isN), nil
		}
		return BoolVal(isN), nil

	case *BinaryExpr:
		if n.Op == "AND" {
			lv, err := ec.eval(n.Left, schema, row)
			if err != nil {
				return NullVal(), err
			}
			lt := ValueToTri(lv)
			if lt == TriFalse {
				return BoolVal(false), nil
			}
			rv, err := ec.eval(n.Right, schema, row)
			if err != nil {
				return NullVal(), err
			}
			return TriAnd(lt, ValueToTri(rv)).ToValue(), nil
		}
		if n.Op == "OR" {
			lv, err := ec.eval(n.Left, schema, row)
			if err != nil {
				return NullVal(), err
			}
			lt := ValueToTri(lv)
			if lt == TriTrue {
				return BoolVal(true), nil
			}
			rv, err := ec.eval(n.Right, schema, row)
			if err != nil {
				return NullVal(), err
			}
			return TriOr(lt, ValueToTri(rv)).ToValue(), nil
		}

		lv, err := ec.eval(n.Left, schema, row)
		if err != nil {
			return NullVal(), err
		}
		rv, err := ec.eval(n.Right, schema, row)
		if err != nil {
			return NullVal(), err
		}
		if lv.IsNull() || rv.IsNull() {
			return NullVal(), nil
		}
		switch n.Op {
		case "=":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c == 0), nil
		case "!=", "<>":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c != 0), nil
		case "<":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c < 0), nil
		case "<=":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c <= 0), nil
		case ">":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c > 0), nil
		case ">=":
			c, ok := CompareValues(lv, rv)
			if !ok {
				return NullVal(), nil
			}
			return BoolVal(c >= 0), nil
		case "||":
			return TextVal(lv.FormatSLT() + rv.FormatSLT()), nil
		case "+", "-", "*", "/", "%":
			return evalArith(n.Op, lv, rv)
		}

	case *BetweenExpr:
		xv, err := ec.eval(n.Expr, schema, row)
		if err != nil {
			return NullVal(), err
		}
		lov, err := ec.eval(n.Lo, schema, row)
		if err != nil {
			return NullVal(), err
		}
		hiv, err := ec.eval(n.Hi, schema, row)
		if err != nil {
			return NullVal(), err
		}
		t1 := TriUnknown
		if !xv.IsNull() && !lov.IsNull() {
			if c, ok := CompareValues(xv, lov); ok {
				if c >= 0 {
					t1 = TriTrue
				} else {
					t1 = TriFalse
				}
			}
		}
		t2 := TriUnknown
		if !xv.IsNull() && !hiv.IsNull() {
			if c, ok := CompareValues(xv, hiv); ok {
				if c <= 0 {
					t2 = TriTrue
				} else {
					t2 = TriFalse
				}
			}
		}
		res := TriAnd(t1, t2)
		if n.Not {
			res = TriNot(res)
		}
		return res.ToValue(), nil

	case *InListExpr:
		xv, err := ec.eval(n.Expr, schema, row)
		if err != nil {
			return NullVal(), err
		}
		var candVals []Value
		if n.Subq != nil {
			qr, err := ec.exec.execSelectCtx(n.Subq, ec.childCtx(schema, row))
			if err != nil {
				return NullVal(), err
			}
			for _, sr := range qr.Rows {
				if len(sr) > 0 {
					candVals = append(candVals, sr[0])
				}
			}
		} else {
			for _, item := range n.List {
				v, err := ec.eval(item, schema, row)
				if err != nil {
					return NullVal(), err
				}
				candVals = append(candVals, v)
			}
		}
		if len(candVals) == 0 {
			if n.Not {
				return BoolVal(true), nil
			}
			return BoolVal(false), nil
		}
		if xv.IsNull() {
			return NullVal(), nil
		}
		hasUnknown := false
		for _, cv := range candVals {
			if cv.IsNull() {
				hasUnknown = true
				continue
			}
			if c, ok := CompareValues(xv, cv); ok && c == 0 {
				if n.Not {
					return BoolVal(false), nil
				}
				return BoolVal(true), nil
			}
		}
		if hasUnknown {
			return NullVal(), nil
		}
		if n.Not {
			return BoolVal(true), nil
		}
		return BoolVal(false), nil

	case *LikeExpr:
		sv, err := ec.eval(n.Expr, schema, row)
		if err != nil {
			return NullVal(), err
		}
		pv, err := ec.eval(n.Pattern, schema, row)
		if err != nil {
			return NullVal(), err
		}
		if sv.IsNull() || pv.IsNull() {
			return NullVal(), nil
		}
		m := LikeMatch(sv.Str, pv.Str)
		if n.Not {
			m = !m
		}
		return BoolVal(m), nil

	case *CaseExpr:
		if n.Operand != nil {
			opVal, err := ec.eval(n.Operand, schema, row)
			if err != nil {
				return NullVal(), err
			}
			for _, w := range n.Whens {
				wv, err := ec.eval(w.When, schema, row)
				if err != nil {
					return NullVal(), err
				}
				if !opVal.IsNull() && !wv.IsNull() {
					if c, ok := CompareValues(opVal, wv); ok && c == 0 {
						return ec.eval(w.Then, schema, row)
					}
				}
			}
		} else {
			for _, w := range n.Whens {
				wv, err := ec.eval(w.When, schema, row)
				if err != nil {
					return NullVal(), err
				}
				if ValueToTri(wv) == TriTrue {
					return ec.eval(w.Then, schema, row)
				}
			}
		}
		if n.Else != nil {
			return ec.eval(n.Else, schema, row)
		}
		return NullVal(), nil

	case *CallExpr:
		switch n.Name {
		case "COALESCE":
			for _, a := range n.Args {
				v, err := ec.eval(a, schema, row)
				if err != nil {
					return NullVal(), err
				}
				if !v.IsNull() {
					return v, nil
				}
			}
			return NullVal(), nil
		case "ABS":
			if len(n.Args) != 1 {
				return NullVal(), errors.New("sqlx: ABS takes 1 arg")
			}
			v, err := ec.eval(n.Args[0], schema, row)
			if err != nil || v.IsNull() {
				return NullVal(), err
			}
			if v.Kind == TypeInteger {
				if v.I64 < 0 {
					return IntVal(-v.I64), nil
				}
				return v, nil
			}
			return RealVal(math.Abs(v.AsFloat())), nil
		case "LENGTH":
			if len(n.Args) != 1 {
				return NullVal(), errors.New("sqlx: LENGTH takes 1 arg")
			}
			v, err := ec.eval(n.Args[0], schema, row)
			if err != nil || v.IsNull() {
				return NullVal(), err
			}
			return IntVal(int64(len(v.Str))), nil
		case "LOWER":
			if len(n.Args) != 1 {
				return NullVal(), errors.New("sqlx: LOWER takes 1 arg")
			}
			v, err := ec.eval(n.Args[0], schema, row)
			if err != nil || v.IsNull() {
				return NullVal(), err
			}
			return TextVal(strings.ToLower(v.Str)), nil
		case "UPPER":
			if len(n.Args) != 1 {
				return NullVal(), errors.New("sqlx: UPPER takes 1 arg")
			}
			v, err := ec.eval(n.Args[0], schema, row)
			if err != nil || v.IsNull() {
				return NullVal(), err
			}
			return TextVal(strings.ToUpper(v.Str)), nil
		default:
			return NullVal(), errors.New("sqlx: unknown function: " + n.Name)
		}

	case *SubqueryExpr:
		qr, err := ec.exec.execSelectCtx(n.Select, ec.childCtx(schema, row))
		if err != nil {
			return NullVal(), err
		}
		if len(qr.Rows) == 0 {
			return NullVal(), nil
		}
		if len(qr.Rows) > 1 {
			return NullVal(), errors.New("sqlx: scalar subquery returned more than one row")
		}
		return qr.Rows[0][0], nil

	case *ExistsExpr:
		qr, err := ec.exec.execSelectCtx(n.Select, ec.childCtx(schema, row))
		if err != nil {
			return NullVal(), err
		}
		ex := len(qr.Rows) > 0
		if n.Not {
			ex = !ex
		}
		return BoolVal(ex), nil
	}
	return NullVal(), errors.New("sqlx: unsupported expression")
}

func evalArith(op string, a, b Value) (Value, error) {
	if a.Kind == TypeInteger && b.Kind == TypeInteger {
		switch op {
		case "+":
			return IntVal(a.I64 + b.I64), nil
		case "-":
			return IntVal(a.I64 - b.I64), nil
		case "*":
			return IntVal(a.I64 * b.I64), nil
		case "/":
			if b.I64 == 0 {
				return NullVal(), nil
			}
			return IntVal(a.I64 / b.I64), nil
		case "%":
			if b.I64 == 0 {
				return NullVal(), nil
			}
			return IntVal(a.I64 % b.I64), nil
		}
	}
	fa, fb := a.AsFloat(), b.AsFloat()
	switch op {
	case "+":
		return RealVal(fa + fb), nil
	case "-":
		return RealVal(fa - fb), nil
	case "*":
		return RealVal(fa * fb), nil
	case "/":
		if fb == 0 {
			return NullVal(), nil
		}
		return RealVal(fa / fb), nil
	}
	return NullVal(), errors.New("sqlx: unsupported arithmetic")
}

// ---------- Volcano Physical Operators ----------

type seqScanOp struct {
	cat     *Catalog
	plan    *SeqScanPlan
	entries []Row
	pos     int
}

func (o *seqScanOp) Schema() []BoundCol { return o.plan.Cols }
func (o *seqScanOp) Open() error {
	tdb, err := o.cat.getTableTree(o.plan.Table)
	if err != nil {
		return err
	}
	raw, err := tdb.Scan(nil, nil)
	if err != nil {
		return err
	}
	o.entries = make([]Row, len(raw))
	for i, e := range raw {
		r, err := DecodeRow(e.Value)
		if err != nil {
			return err
		}
		o.entries[i] = r
	}
	o.pos = 0
	return nil
}
func (o *seqScanOp) Next() (Row, bool, error) {
	if o.pos >= len(o.entries) {
		return nil, false, nil
	}
	r := o.entries[o.pos]
	o.pos++
	return r, true, nil
}
func (o *seqScanOp) Close() error {
	o.entries = nil
	return nil
}

type indexScanOp struct {
	cat  *Catalog
	plan *IndexScanPlan
	rows []Row
	pos  int
}

func (o *indexScanOp) Schema() []BoundCol { return o.plan.Cols }
func (o *indexScanOp) Open() error {
	idb, err := o.cat.getIndexTree(o.plan.Index)
	if err != nil {
		return err
	}
	tdb, err := o.cat.getTableTree(o.plan.Table)
	if err != nil {
		return err
	}
	pref := encodeIndexPrefix(o.plan.Lookup)
	hi := append(append([]byte(nil), pref...), 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	hits, err := idb.Scan(pref, hi)
	if err != nil {
		return err
	}
	o.rows = make([]Row, 0, len(hits))
	for _, h := range hits {
		rawRow, err := tdb.Get(h.Value)
		if err != nil {
			return err
		}
		r, err := DecodeRow(rawRow)
		if err != nil {
			return err
		}
		o.rows = append(o.rows, r)
	}
	o.pos = 0
	return nil
}
func (o *indexScanOp) Next() (Row, bool, error) {
	if o.pos >= len(o.rows) {
		return nil, false, nil
	}
	r := o.rows[o.pos]
	o.pos++
	return r, true, nil
}
func (o *indexScanOp) Close() error {
	o.rows = nil
	return nil
}

type emptyRowOp struct {
	emitted bool
}

func (o *emptyRowOp) Schema() []BoundCol { return nil }
func (o *emptyRowOp) Open() error        { o.emitted = false; return nil }
func (o *emptyRowOp) Next() (Row, bool, error) {
	if o.emitted {
		return nil, false, nil
	}
	o.emitted = true
	return Row{}, true, nil
}
func (o *emptyRowOp) Close() error { return nil }

type filterOp struct {
	child Operator
	pred  Expr
	ec    *evalContext
}

func (o *filterOp) Schema() []BoundCol { return o.child.Schema() }
func (o *filterOp) Open() error        { return o.child.Open() }
func (o *filterOp) Close() error       { return o.child.Close() }
func (o *filterOp) Next() (Row, bool, error) {
	s := o.child.Schema()
	for {
		r, ok, err := o.child.Next()
		if err != nil || !ok {
			return nil, false, err
		}
		v, err := o.ec.eval(o.pred, s, r)
		if err != nil {
			return nil, false, err
		}
		if ValueToTri(v) == TriTrue {
			return r, true, nil
		}
	}
}

type hashJoinOp struct {
	plan       *HashJoinPlan
	left       Operator
	right      Operator
	ec         *evalContext
	probeTable *mapx.Map[string, []Row]
	curLeft    Row
	curMatches []Row
	matchIdx   int
	hasLeft    bool
	rightWidth int
}

func (o *hashJoinOp) Schema() []BoundCol { return o.plan.Cols }
func (o *hashJoinOp) Open() error {
	if err := o.right.Open(); err != nil {
		return err
	}
	o.rightWidth = len(o.right.Schema())
	o.probeTable = mapx.NewStringMap[[]Row]()
	rs := o.right.Schema()
	for {
		r, ok, err := o.right.Next()
		if err != nil {
			_ = o.right.Close()
			return err
		}
		if !ok {
			break
		}
		kv, err := o.ec.eval(o.plan.RightKey, rs, r)
		if err != nil {
			_ = o.right.Close()
			return err
		}
		if kv.IsNull() {
			continue
		}
		hk := EncodeHashKey(kv)
		bucket, _ := o.probeTable.Get(hk)
		o.probeTable.Put(hk, append(bucket, r))
	}
	_ = o.right.Close()
	o.hasLeft = false
	o.curMatches = nil
	o.matchIdx = 0
	return o.left.Open()
}

func (o *hashJoinOp) Next() (Row, bool, error) {
	ls := o.left.Schema()
	for {
		for o.hasLeft && o.matchIdx < len(o.curMatches) {
			rr := o.curMatches[o.matchIdx]
			o.matchIdx++
			comb := make(Row, len(o.curLeft)+len(rr))
			copy(comb, o.curLeft)
			copy(comb[len(o.curLeft):], rr)
			if o.plan.ExtraOn != nil {
				v, err := o.ec.eval(o.plan.ExtraOn, o.plan.Cols, comb)
				if err != nil {
					return nil, false, err
				}
				if ValueToTri(v) != TriTrue {
					continue
				}
			}
			return comb, true, nil
		}
		// Advance left
		lr, ok, err := o.left.Next()
		if err != nil || !ok {
			return nil, false, err
		}
		o.curLeft = lr
		o.hasLeft = true
		o.matchIdx = 0
		o.curMatches = nil

		kv, err := o.ec.eval(o.plan.LeftKey, ls, lr)
		if err != nil {
			return nil, false, err
		}
		var matches []Row
		if !kv.IsNull() {
			matches, _ = o.probeTable.Get(EncodeHashKey(kv))
		}
		if o.plan.ExtraOn == nil {
			if len(matches) == 0 {
				if o.plan.Type == JoinLeft {
					comb := make(Row, len(lr)+o.rightWidth)
					copy(comb, lr)
					for i := len(lr); i < len(comb); i++ {
						comb[i] = NullVal()
					}
					return comb, true, nil
				}
				continue
			}
			o.curMatches = matches
			continue
		}
		// ExtraOn present: collect actually matching rows for LEFT JOIN awareness
		var valid []Row
		for _, rr := range matches {
			comb := make(Row, len(lr)+len(rr))
			copy(comb, lr)
			copy(comb[len(lr):], rr)
			v, err := o.ec.eval(o.plan.ExtraOn, o.plan.Cols, comb)
			if err != nil {
				return nil, false, err
			}
			if ValueToTri(v) == TriTrue {
				valid = append(valid, rr)
			}
		}
		if len(valid) == 0 {
			if o.plan.Type == JoinLeft {
				comb := make(Row, len(lr)+o.rightWidth)
				copy(comb, lr)
				for i := len(lr); i < len(comb); i++ {
					comb[i] = NullVal()
				}
				return comb, true, nil
			}
			continue
		}
		// ExtraOn already checked; emit directly via a loop? Simplest: wrap valid matches and bypass ExtraOn?
		// Actually re-checking ExtraOn is cheap for the few matching rows, so setting o.curMatches = valid works identically!
		o.curMatches = valid
	}
}

func (o *hashJoinOp) Close() error {
	o.probeTable = nil
	return o.left.Close()
}

type nestedLoopJoinOp struct {
	plan       *NestedLoopJoinPlan
	left       Operator
	right      Operator
	ec         *evalContext
	rightRows  []Row
	rightWidth int
	curLeft    Row
	hasLeft    bool
	rIdx       int
	matchedAny bool
}

func (o *nestedLoopJoinOp) Schema() []BoundCol { return o.plan.Cols }
func (o *nestedLoopJoinOp) Open() error {
	if err := o.right.Open(); err != nil {
		return err
	}
	o.rightWidth = len(o.right.Schema())
	o.rightRows = nil
	for {
		r, ok, err := o.right.Next()
		if err != nil {
			_ = o.right.Close()
			return err
		}
		if !ok {
			break
		}
		o.rightRows = append(o.rightRows, r)
	}
	_ = o.right.Close()
	o.hasLeft = false
	o.rIdx = 0
	return o.left.Open()
}

func (o *nestedLoopJoinOp) Next() (Row, bool, error) {
	for {
		if !o.hasLeft {
			lr, ok, err := o.left.Next()
			if err != nil || !ok {
				return nil, false, err
			}
			o.curLeft = lr
			o.hasLeft = true
			o.rIdx = 0
			o.matchedAny = false
		}
		if o.rIdx < len(o.rightRows) {
			rr := o.rightRows[o.rIdx]
			o.rIdx++
			comb := make(Row, len(o.curLeft)+len(rr))
			copy(comb, o.curLeft)
			copy(comb[len(o.curLeft):], rr)
			if o.plan.On != nil {
				v, err := o.ec.eval(o.plan.On, o.plan.Cols, comb)
				if err != nil {
					return nil, false, err
				}
				if ValueToTri(v) != TriTrue {
					continue
				}
			}
			o.matchedAny = true
			return comb, true, nil
		}
		if o.plan.Type == JoinLeft && !o.matchedAny {
			comb := make(Row, len(o.curLeft)+o.rightWidth)
			copy(comb, o.curLeft)
			for i := len(o.curLeft); i < len(comb); i++ {
				comb[i] = NullVal()
			}
			o.hasLeft = false
			return comb, true, nil
		}
		o.hasLeft = false
	}
}

func (o *nestedLoopJoinOp) Close() error {
	o.rightRows = nil
	return o.left.Close()
}

type projectOp struct {
	plan  *ProjectPlan
	child Operator
	ec    *evalContext
}

func (o *projectOp) Schema() []BoundCol { return o.plan.Cols }
func (o *projectOp) Open() error        { return o.child.Open() }
func (o *projectOp) Close() error       { return o.child.Close() }
func (o *projectOp) Next() (Row, bool, error) {
	r, ok, err := o.child.Next()
	if err != nil || !ok {
		return nil, false, err
	}
	cs := o.child.Schema()
	out := make(Row, len(o.plan.Items))
	for i, it := range o.plan.Items {
		v, err := o.ec.eval(it.Expr, cs, r)
		if err != nil {
			return nil, false, err
		}
		out[i] = v
	}
	return out, true, nil
}

type aggCallSlot struct {
	call  *CallExpr
	stats *numx.OnlineStats
	count int64
	isInt bool
	sumI  int64
	hasMM bool
	minV  Value
	maxV  Value
	seen  *mapx.Map[string, bool]
}

func newAggCallSlot(call *CallExpr) *aggCallSlot {
	s := &aggCallSlot{call: call, stats: numx.NewOnlineStats(), isInt: true}
	if call.Distinct {
		s.seen = mapx.NewStringMap[bool]()
	}
	return s
}

func (s *aggCallSlot) update(ec *evalContext, schema []BoundCol, row Row) error {
	if s.call.Name == "COUNT" && s.call.Star {
		s.count++
		return nil
	}
	if len(s.call.Args) != 1 {
		return errors.New("sqlx: aggregate expects 1 argument")
	}
	v, err := ec.eval(s.call.Args[0], schema, row)
	if err != nil {
		return err
	}
	if v.IsNull() {
		return nil
	}
	if s.seen != nil {
		hk := EncodeHashKey(v)
		if s.seen.Has(hk) {
			return nil
		}
		s.seen.Put(hk, true)
	}
	s.count++
	switch s.call.Name {
	case "COUNT":
	case "SUM", "AVG":
		if v.Kind == TypeInteger {
			s.sumI += v.I64
			s.stats.Update(float64(v.I64))
		} else {
			s.isInt = false
			s.stats.Update(v.AsFloat())
		}
	case "MIN":
		if !s.hasMM {
			s.minV = v
			s.hasMM = true
		} else if c, ok := CompareValues(v, s.minV); ok && c < 0 {
			s.minV = v
		}
	case "MAX":
		if !s.hasMM {
			s.maxV = v
			s.hasMM = true
		} else if c, ok := CompareValues(v, s.maxV); ok && c > 0 {
			s.maxV = v
		}
	}
	return nil
}

func (s *aggCallSlot) result() Value {
	switch s.call.Name {
	case "COUNT":
		return IntVal(s.count)
	case "SUM":
		if s.count == 0 {
			return NullVal()
		}
		if s.isInt {
			return IntVal(s.sumI)
		}
		return RealVal(s.stats.Sum())
	case "AVG":
		if s.count == 0 {
			return NullVal()
		}
		return RealVal(s.stats.Mean)
	case "MIN":
		if !s.hasMM {
			return NullVal()
		}
		return s.minV
	case "MAX":
		if !s.hasMM {
			return NullVal()
		}
		return s.maxV
	}
	return NullVal()
}

func collectAggCalls(e Expr, out *[]*CallExpr) {
	if e == nil {
		return
	}
	switch n := e.(type) {
	case *CallExpr:
		switch n.Name {
		case "COUNT", "SUM", "AVG", "MIN", "MAX":
			*out = append(*out, n)
			return
		}
		for _, a := range n.Args {
			collectAggCalls(a, out)
		}
	case *UnaryExpr:
		collectAggCalls(n.Expr, out)
	case *BinaryExpr:
		collectAggCalls(n.Left, out)
		collectAggCalls(n.Right, out)
	case *CaseExpr:
		collectAggCalls(n.Operand, out)
		for _, w := range n.Whens {
			collectAggCalls(w.When, out)
			collectAggCalls(w.Then, out)
		}
		collectAggCalls(n.Else, out)
	case *IsNullExpr:
		collectAggCalls(n.Expr, out)
	case *BetweenExpr:
		collectAggCalls(n.Expr, out)
		collectAggCalls(n.Lo, out)
		collectAggCalls(n.Hi, out)
	case *InListExpr:
		collectAggCalls(n.Expr, out)
		for _, item := range n.List {
			collectAggCalls(item, out)
		}
	case *LikeExpr:
		collectAggCalls(n.Expr, out)
		collectAggCalls(n.Pattern, out)
	}
}

type hashAggregateOp struct {
	plan  *HashAggregatePlan
	child Operator
	ec    *evalContext
	rows  []Row
	pos   int
}

func (o *hashAggregateOp) Schema() []BoundCol { return o.plan.Cols }
func (o *hashAggregateOp) Open() error {
	if err := o.child.Open(); err != nil {
		return err
	}
	defer o.child.Close()
	cs := o.child.Schema()

	var aggTemplates []*CallExpr
	for _, it := range o.plan.Items {
		collectAggCalls(it.Expr, &aggTemplates)
	}
	collectAggCalls(o.plan.Having, &aggTemplates)

	type aggGroup struct {
		sampleRow Row
		slots     []*aggCallSlot
	}
	groupsMap := mapx.NewStringMap[*aggGroup]()
	var groupList []*aggGroup

	for {
		r, ok, err := o.child.Next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		var kb strings.Builder
		for _, ge := range o.plan.GroupBy {
			gv, err := o.ec.eval(ge, cs, r)
			if err != nil {
				return err
			}
			kb.WriteString(EncodeHashKey(gv))
			kb.WriteByte('|')
		}
		gk := kb.String()
		gr, exists := groupsMap.Get(gk)
		if !exists {
			slots := make([]*aggCallSlot, len(aggTemplates))
			for i, ct := range aggTemplates {
				slots[i] = newAggCallSlot(ct)
			}
			gr = &aggGroup{sampleRow: r, slots: slots}
			groupsMap.Put(gk, gr)
			groupList = append(groupList, gr)
		}
		for _, sl := range gr.slots {
			if err := sl.update(o.ec, cs, r); err != nil {
				return err
			}
		}
	}

	// If no GROUP BY and 0 input rows, SQL emits 1 aggregate row (e.g. COUNT(*) = 0, SUM = NULL).
	if len(o.plan.GroupBy) == 0 && len(groupList) == 0 {
		slots := make([]*aggCallSlot, len(aggTemplates))
		for i, ct := range aggTemplates {
			slots[i] = newAggCallSlot(ct)
		}
		groupList = append(groupList, &aggGroup{sampleRow: make(Row, len(cs)), slots: slots})
	}

	o.rows = nil
	for _, gr := range groupList {
		var evalWithAgg func(e Expr) (Value, error)
		evalWithAgg = func(e Expr) (Value, error) {
			if e == nil {
				return NullVal(), nil
			}
			switch n := e.(type) {
			case *CallExpr:
				switch n.Name {
				case "COUNT", "SUM", "AVG", "MIN", "MAX":
					for idx, ct := range aggTemplates {
						if ct == n {
							return gr.slots[idx].result(), nil
						}
					}
					return NullVal(), errors.New("sqlx: aggregate template missing")
				case "COALESCE":
					for _, a := range n.Args {
						v, err := evalWithAgg(a)
						if err != nil {
							return NullVal(), err
						}
						if !v.IsNull() {
							return v, nil
						}
					}
					return NullVal(), nil
				case "ABS":
					if len(n.Args) != 1 {
						return NullVal(), errors.New("sqlx: ABS takes 1 arg")
					}
					v, err := evalWithAgg(n.Args[0])
					if err != nil || v.IsNull() {
						return NullVal(), err
					}
					if v.Kind == TypeInteger {
						if v.I64 < 0 {
							return IntVal(-v.I64), nil
						}
						return v, nil
					}
					return RealVal(math.Abs(v.AsFloat())), nil
				case "LENGTH":
					if len(n.Args) != 1 {
						return NullVal(), errors.New("sqlx: LENGTH takes 1 arg")
					}
					v, err := evalWithAgg(n.Args[0])
					if err != nil || v.IsNull() {
						return NullVal(), err
					}
					return IntVal(int64(len(v.Str))), nil
				case "LOWER":
					if len(n.Args) != 1 {
						return NullVal(), errors.New("sqlx: LOWER takes 1 arg")
					}
					v, err := evalWithAgg(n.Args[0])
					if err != nil || v.IsNull() {
						return NullVal(), err
					}
					return TextVal(strings.ToLower(v.Str)), nil
				case "UPPER":
					if len(n.Args) != 1 {
						return NullVal(), errors.New("sqlx: UPPER takes 1 arg")
					}
					v, err := evalWithAgg(n.Args[0])
					if err != nil || v.IsNull() {
						return NullVal(), err
					}
					return TextVal(strings.ToUpper(v.Str)), nil
				default:
					return NullVal(), errors.New("sqlx: unknown function: " + n.Name)
				}
			case *CaseExpr:
				if n.Operand != nil {
					opVal, err := evalWithAgg(n.Operand)
					if err != nil {
						return NullVal(), err
					}
					for _, w := range n.Whens {
						wv, err := evalWithAgg(w.When)
						if err != nil {
							return NullVal(), err
						}
						if !opVal.IsNull() && !wv.IsNull() {
							if c, ok := CompareValues(opVal, wv); ok && c == 0 {
								return evalWithAgg(w.Then)
							}
						}
					}
				} else {
					for _, w := range n.Whens {
						wv, err := evalWithAgg(w.When)
						if err != nil {
							return NullVal(), err
						}
						if ValueToTri(wv) == TriTrue {
							return evalWithAgg(w.Then)
						}
					}
				}
				if n.Else != nil {
					return evalWithAgg(n.Else)
				}
				return NullVal(), nil
			case *BetweenExpr:
				xv, err := evalWithAgg(n.Expr)
				if err != nil {
					return NullVal(), err
				}
				lov, err := evalWithAgg(n.Lo)
				if err != nil {
					return NullVal(), err
				}
				hiv, err := evalWithAgg(n.Hi)
				if err != nil {
					return NullVal(), err
				}
				t1 := TriUnknown
				if !xv.IsNull() && !lov.IsNull() {
					if c, ok := CompareValues(xv, lov); ok {
						if c >= 0 {
							t1 = TriTrue
						} else {
							t1 = TriFalse
						}
					}
				}
				t2 := TriUnknown
				if !xv.IsNull() && !hiv.IsNull() {
					if c, ok := CompareValues(xv, hiv); ok {
						if c <= 0 {
							t2 = TriTrue
						} else {
							t2 = TriFalse
						}
					}
				}
				res := TriAnd(t1, t2)
				if n.Not {
					res = TriNot(res)
				}
				return res.ToValue(), nil
			case *InListExpr:
				xv, err := evalWithAgg(n.Expr)
				if err != nil {
					return NullVal(), err
				}
				var candVals []Value
				if n.Subq != nil {
					qr, err := o.ec.exec.execSelectCtx(n.Subq, o.ec.childCtx(cs, gr.sampleRow))
					if err != nil {
						return NullVal(), err
					}
					for _, sr := range qr.Rows {
						if len(sr) > 0 {
							candVals = append(candVals, sr[0])
						}
					}
				} else {
					for _, item := range n.List {
						v, err := evalWithAgg(item)
						if err != nil {
							return NullVal(), err
						}
						candVals = append(candVals, v)
					}
				}
				if len(candVals) == 0 {
					if n.Not {
						return BoolVal(true), nil
					}
					return BoolVal(false), nil
				}
				if xv.IsNull() {
					return NullVal(), nil
				}
				hasUnknown := false
				for _, cv := range candVals {
					if cv.IsNull() {
						hasUnknown = true
						continue
					}
					if c, ok := CompareValues(xv, cv); ok && c == 0 {
						if n.Not {
							return BoolVal(false), nil
						}
						return BoolVal(true), nil
					}
				}
				if hasUnknown {
					return NullVal(), nil
				}
				if n.Not {
					return BoolVal(true), nil
				}
				return BoolVal(false), nil
			case *LikeExpr:
				sv, err := evalWithAgg(n.Expr)
				if err != nil {
					return NullVal(), err
				}
				pv, err := evalWithAgg(n.Pattern)
				if err != nil {
					return NullVal(), err
				}
				if sv.IsNull() || pv.IsNull() {
					return NullVal(), nil
				}
				m := LikeMatch(sv.Str, pv.Str)
				if n.Not {
					m = !m
				}
				return BoolVal(m), nil
			case *UnaryExpr:
				v, err := evalWithAgg(n.Expr)
				if err != nil {
					return NullVal(), err
				}
				if n.Op == "NOT" {
					return TriNot(ValueToTri(v)).ToValue(), nil
				}
				if n.Op == "-" {
					if v.IsNull() {
						return NullVal(), nil
					}
					if v.Kind == TypeInteger {
						return IntVal(-v.I64), nil
					}
					return RealVal(-v.AsFloat()), nil
				}
			case *BinaryExpr:
				lv, err := evalWithAgg(n.Left)
				if err != nil {
					return NullVal(), err
				}
				rv, err := evalWithAgg(n.Right)
				if err != nil {
					return NullVal(), err
				}
				if n.Op == "AND" {
					return TriAnd(ValueToTri(lv), ValueToTri(rv)).ToValue(), nil
				}
				if n.Op == "OR" {
					return TriOr(ValueToTri(lv), ValueToTri(rv)).ToValue(), nil
				}
				if lv.IsNull() || rv.IsNull() {
					return NullVal(), nil
				}
				switch n.Op {
				case "=", "!=", "<>", "<", "<=", ">", ">=":
					c, ok := CompareValues(lv, rv)
					if !ok {
						return NullVal(), nil
					}
					switch n.Op {
					case "=":
						return BoolVal(c == 0), nil
					case "!=", "<>":
						return BoolVal(c != 0), nil
					case "<":
						return BoolVal(c < 0), nil
					case "<=":
						return BoolVal(c <= 0), nil
					case ">":
						return BoolVal(c > 0), nil
					case ">=":
						return BoolVal(c >= 0), nil
					}
				case "+", "-", "*", "/", "%":
					return evalArith(n.Op, lv, rv)
				case "||":
					return TextVal(lv.FormatSLT() + rv.FormatSLT()), nil
				}
			case *IsNullExpr:
				v, err := evalWithAgg(n.Expr)
				if err != nil {
					return NullVal(), err
				}
				if n.Not {
					return BoolVal(!v.IsNull()), nil
				}
				return BoolVal(v.IsNull()), nil
			}
			return o.ec.eval(e, cs, gr.sampleRow)
		}

		outRow := make(Row, len(o.plan.Items))
		for i, it := range o.plan.Items {
			v, err := evalWithAgg(it.Expr)
			if err != nil {
				return err
			}
			outRow[i] = v
		}
		if o.plan.Having != nil {
			hv, err := evalWithAgg(o.plan.Having)
			if err != nil {
				return err
			}
			if ValueToTri(hv) != TriTrue {
				continue
			}
		}
		o.rows = append(o.rows, outRow)
	}
	o.pos = 0
	return nil
}

func (o *hashAggregateOp) Next() (Row, bool, error) {
	if o.pos >= len(o.rows) {
		return nil, false, nil
	}
	r := o.rows[o.pos]
	o.pos++
	return r, true, nil
}
func (o *hashAggregateOp) Close() error { o.rows = nil; return nil }

type distinctOp struct {
	child Operator
	seen  *mapx.Map[string, bool]
}

func (o *distinctOp) Schema() []BoundCol { return o.child.Schema() }
func (o *distinctOp) Open() error {
	o.seen = mapx.NewStringMap[bool]()
	return o.child.Open()
}
func (o *distinctOp) Close() error { o.seen = nil; return o.child.Close() }
func (o *distinctOp) Next() (Row, bool, error) {
	for {
		r, ok, err := o.child.Next()
		if err != nil || !ok {
			return nil, false, err
		}
		var kb strings.Builder
		for _, v := range r {
			kb.WriteString(EncodeHashKey(v))
			kb.WriteByte('|')
		}
		k := kb.String()
		if o.seen.Has(k) {
			continue
		}
		o.seen.Put(k, true)
		return r, true, nil
	}
}

type sortOp struct {
	plan  *SortPlan
	child Operator
	ec    *evalContext
	rows  []Row
	pos   int
}

func (o *sortOp) Schema() []BoundCol { return o.plan.OutputSchema() }
func (o *sortOp) Open() error {
	if err := o.child.Open(); err != nil {
		return err
	}
	defer o.child.Close()
	cs := o.child.Schema()
	type sortItem struct {
		row  Row
		keys []Value
	}
	var items []sortItem
	for {
		r, ok, err := o.child.Next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		ks := make([]Value, len(o.plan.OrderBy))
		for i, ob := range o.plan.OrderBy {
			keySchema, keyRow := cs, r
			if o.plan.Visible != nil {
				keySchema = o.plan.KeySchemas[i]
				keyRow = make(Row, len(o.plan.KeyIndices[i]))
				for j, idx := range o.plan.KeyIndices[i] {
					keyRow[j] = r[idx]
				}
			}
			v, err := o.ec.eval(ob.Expr, keySchema, keyRow)
			if err != nil {
				return err
			}
			ks[i] = v
		}
		items = append(items, sortItem{row: r, keys: ks})
	}
	sortx.SortStable(items, func(a, b sortItem) int {
		for i, ob := range o.plan.OrderBy {
			va, vb := a.keys[i], b.keys[i]
			if va.IsNull() && vb.IsNull() {
				continue
			}
			if va.IsNull() {
				if ob.Desc {
					return 1
				}
				return -1
			}
			if vb.IsNull() {
				if ob.Desc {
					return -1
				}
				return 1
			}
			if c, ok := CompareValues(va, vb); ok && c != 0 {
				if ob.Desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
	o.rows = make([]Row, len(items))
	for i, it := range items {
		o.rows[i] = it.row
		if o.plan.Visible != nil {
			o.rows[i] = it.row[:len(o.plan.Visible)]
		}
	}
	o.pos = 0
	return nil
}
func (o *sortOp) Next() (Row, bool, error) {
	if o.pos >= len(o.rows) {
		return nil, false, nil
	}
	r := o.rows[o.pos]
	o.pos++
	return r, true, nil
}
func (o *sortOp) Close() error { o.rows = nil; return nil }

type limitOp struct {
	plan    *LimitPlan
	child   Operator
	skipped int64
	emitted int64
}

func (o *limitOp) Schema() []BoundCol { return o.plan.OutputSchema() }
func (o *limitOp) Open() error {
	o.skipped = 0
	o.emitted = 0
	return o.child.Open()
}
func (o *limitOp) Close() error { return o.child.Close() }
func (o *limitOp) Next() (Row, bool, error) {
	for o.skipped < o.plan.Offset {
		_, ok, err := o.child.Next()
		if err != nil || !ok {
			return nil, false, err
		}
		o.skipped++
	}
	if o.emitted >= o.plan.Limit {
		return nil, false, nil
	}
	r, ok, err := o.child.Next()
	if err != nil || !ok {
		return nil, false, err
	}
	o.emitted++
	return r, true, nil
}

// Executor compiles and runs SQL statements against a Catalog.
type Executor struct {
	cat     *Catalog
	planner *Planner
}

func NewExecutor(cat *Catalog) *Executor {
	return &Executor{cat: cat, planner: NewPlanner(cat)}
}

func (e *Executor) buildOperator(plan PlanNode, ec *evalContext) Operator {
	switch p := plan.(type) {
	case *SeqScanPlan:
		return &seqScanOp{cat: e.cat, plan: p}
	case *IndexScanPlan:
		return &indexScanOp{cat: e.cat, plan: p}
	case *SubqueryScanPlan:
		return e.buildOperator(p.Sub, ec)
	case *EmptyRowPlan:
		return &emptyRowOp{}
	case *FilterPlan:
		return &filterOp{child: e.buildOperator(p.Child, ec), pred: p.Pred, ec: ec}
	case *HashJoinPlan:
		return &hashJoinOp{plan: p, left: e.buildOperator(p.Left, ec), right: e.buildOperator(p.Right, ec), ec: ec}
	case *NestedLoopJoinPlan:
		return &nestedLoopJoinOp{plan: p, left: e.buildOperator(p.Left, ec), right: e.buildOperator(p.Right, ec), ec: ec}
	case *ProjectPlan:
		return &projectOp{plan: p, child: e.buildOperator(p.Child, ec), ec: ec}
	case *HashAggregatePlan:
		return &hashAggregateOp{plan: p, child: e.buildOperator(p.Child, ec), ec: ec}
	case *DistinctPlan:
		return &distinctOp{child: e.buildOperator(p.Child, ec)}
	case *SortPlan:
		return &sortOp{plan: p, child: e.buildOperator(p.Child, ec), ec: ec}
	case *LimitPlan:
		return &limitOp{plan: p, child: e.buildOperator(p.Child, ec)}
	}
	return &emptyRowOp{}
}

// Explain parses and optimizes a SELECT statement and returns its physical plan string.
func (e *Executor) Explain(sqlStr string) (string, error) {
	stmts, err := ParseAll(sqlStr)
	if err != nil {
		return "", err
	}
	if len(stmts) != 1 {
		return "", errors.New("sqlx: EXPLAIN expects a single SELECT statement")
	}
	sel, ok := stmts[0].(*SelectStmt)
	if !ok {
		return "", errors.New("sqlx: EXPLAIN supports SELECT statements")
	}
	plan, err := e.planner.PlanSelect(sel, nil)
	if err != nil {
		return "", err
	}
	return Explain(plan), nil
}

// ExecuteAll parses and executes all statements in sqlStr.
func (e *Executor) ExecuteAll(sqlStr string) ([]QueryResult, error) {
	stmts, err := ParseAll(sqlStr)
	if err != nil {
		return nil, err
	}
	res := make([]QueryResult, 0, len(stmts))
	for _, st := range stmts {
		qr, err := e.ExecuteStmt(st)
		if err != nil {
			return nil, err
		}
		res = append(res, qr)
	}
	return res, nil
}

func (e *Executor) ExecuteStmt(st Stmt) (QueryResult, error) {
	switch s := st.(type) {
	case *CreateTableStmt:
		if err := e.cat.CreateTable(s); err != nil {
			return QueryResult{}, err
		}
		return QueryResult{}, nil
	case *CreateIndexStmt:
		if err := e.cat.CreateIndex(s); err != nil {
			return QueryResult{}, err
		}
		return QueryResult{}, nil
	case *DropTableStmt:
		if err := e.cat.DropTable(s); err != nil {
			return QueryResult{}, err
		}
		return QueryResult{}, nil
	case *InsertStmt:
		return e.execInsert(s)
	case *UpdateStmt:
		return e.execUpdate(s)
	case *DeleteStmt:
		return e.execDelete(s)
	case *SelectStmt:
		return e.execSelectCtx(s, &evalContext{exec: e})
	}
	return QueryResult{}, errors.New("sqlx: unknown statement")
}

func (e *Executor) execSelectCtx(sel *SelectStmt, ec *evalContext) (QueryResult, error) {
	plan, err := e.planner.PlanSelect(sel, ec.outerSchema)
	if err != nil {
		return QueryResult{}, err
	}
	op := e.buildOperator(plan, ec)
	if err := op.Open(); err != nil {
		return QueryResult{}, err
	}
	defer op.Close()

	os := op.Schema()
	cols := make([]string, len(os))
	for i, bc := range os {
		cols[i] = bc.Name
	}
	var rows []Row
	for {
		r, ok, err := op.Next()
		if err != nil {
			return QueryResult{}, err
		}
		if !ok {
			break
		}
		rows = append(rows, r)
	}
	return QueryResult{IsQuery: true, Columns: cols, Rows: rows}, nil
}

func (e *Executor) execInsert(st *InsertStmt) (QueryResult, error) {
	tm, ok := e.cat.GetTable(st.Table)
	if !ok {
		return QueryResult{}, errors.New("sqlx: no such table: " + st.Table)
	}
	colMap := make([]int, len(tm.Columns))
	if len(st.Columns) == 0 {
		for i := range colMap {
			colMap[i] = i
		}
	} else {
		if len(st.Columns) > len(tm.Columns) {
			return QueryResult{}, errors.New("sqlx: too many columns in INSERT")
		}
		colMap = make([]int, len(st.Columns))
		for i, cn := range st.Columns {
			idx, ok := tm.ColumnIndex(cn)
			if !ok {
				return QueryResult{}, errors.New("sqlx: unknown column in INSERT: " + cn)
			}
			colMap[i] = idx
		}
	}

	ec := &evalContext{exec: e}
	var affected int64
	for _, exprRow := range st.Rows {
		if len(exprRow) != len(colMap) {
			return QueryResult{}, errors.New("sqlx: INSERT VALUES count mismatch")
		}
		row := make(Row, len(tm.Columns))
		for i := range row {
			row[i] = NullVal()
		}
		for i, ex := range exprRow {
			v, err := ec.eval(ex, nil, nil)
			if err != nil {
				return QueryResult{}, err
			}
			row[colMap[i]] = v
		}
		if _, err := e.cat.InsertRow(tm, row); err != nil {
			return QueryResult{}, err
		}
		affected++
	}
	return QueryResult{Affected: affected}, nil
}

func (e *Executor) execUpdate(st *UpdateStmt) (QueryResult, error) {
	tm, ok := e.cat.GetTable(st.Table)
	if !ok {
		return QueryResult{}, errors.New("sqlx: no such table: " + st.Table)
	}
	setCols := make([]int, len(st.Sets))
	for i, s := range st.Sets {
		ci, ok := tm.ColumnIndex(s.Col)
		if !ok {
			return QueryResult{}, errors.New("sqlx: unknown column in UPDATE: " + s.Col)
		}
		setCols[i] = ci
	}
	schema := make([]BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		schema[i] = BoundCol{Table: tm.Name, Name: cd.Name, Type: cd.Type}
	}
	if err := validateExprBound(st.Where, schema, nil); err != nil {
		return QueryResult{}, err
	}
	for _, s := range st.Sets {
		if err := validateExprBound(s.Expr, schema, nil); err != nil {
			return QueryResult{}, err
		}
	}
	tdb, err := e.cat.getTableTree(tm)
	if err != nil {
		return QueryResult{}, err
	}
	ents, err := tdb.Scan(nil, nil)
	if err != nil {
		return QueryResult{}, err
	}
	ec := &evalContext{exec: e}
	var affected int64
	for _, ent := range ents {
		oldRow, err := DecodeRow(ent.Value)
		if err != nil {
			return QueryResult{}, err
		}
		if st.Where != nil {
			wv, err := ec.eval(st.Where, schema, oldRow)
			if err != nil {
				return QueryResult{}, err
			}
			if ValueToTri(wv) != TriTrue {
				continue
			}
		}
		newRow := append(Row(nil), oldRow...)
		for i, s := range st.Sets {
			nv, err := ec.eval(s.Expr, schema, oldRow)
			if err != nil {
				return QueryResult{}, err
			}
			newRow[setCols[i]] = nv
		}
		if err := e.cat.UpdateRow(tm, bytesU64(ent.Key), oldRow, newRow); err != nil {
			return QueryResult{}, err
		}
		affected++
	}
	return QueryResult{Affected: affected}, nil
}

func (e *Executor) execDelete(st *DeleteStmt) (QueryResult, error) {
	tm, ok := e.cat.GetTable(st.Table)
	if !ok {
		return QueryResult{}, errors.New("sqlx: no such table: " + st.Table)
	}
	schema := make([]BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		schema[i] = BoundCol{Table: tm.Name, Name: cd.Name, Type: cd.Type}
	}
	if err := validateExprBound(st.Where, schema, nil); err != nil {
		return QueryResult{}, err
	}
	tdb, err := e.cat.getTableTree(tm)
	if err != nil {
		return QueryResult{}, err
	}
	ents, err := tdb.Scan(nil, nil)
	if err != nil {
		return QueryResult{}, err
	}
	ec := &evalContext{exec: e}
	var affected int64
	for _, ent := range ents {
		oldRow, err := DecodeRow(ent.Value)
		if err != nil {
			return QueryResult{}, err
		}
		if st.Where != nil {
			wv, err := ec.eval(st.Where, schema, oldRow)
			if err != nil {
				return QueryResult{}, err
			}
			if ValueToTri(wv) != TriTrue {
				continue
			}
		}
		if err := e.cat.DeleteRow(tm, bytesU64(ent.Key), oldRow); err != nil {
			return QueryResult{}, err
		}
		affected++
	}
	return QueryResult{Affected: affected}, nil
}
