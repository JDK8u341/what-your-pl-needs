package sqlx

import (
	"errors"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

// PlanNode represents a logical/physical relational operator in the query plan tree.
type PlanNode interface {
	isPlan()
	ExplainLines(indent int, out *[]string)
	OutputSchema() []BoundCol
}

type BoundCol struct {
	Table string // table alias or base table name
	Name  string
	Type  ColType
}

type SeqScanPlan struct {
	Table *TableMeta
	Alias string
	Cols  []BoundCol
}

func (*SeqScanPlan) isPlan()                    {}
func (p *SeqScanPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *SeqScanPlan) ExplainLines(indent int, out *[]string) {
	pad := strings.Repeat("  ", indent)
	*out = append(*out, pad+"SeqScan (table="+p.Table.Name+")")
}

type IndexScanPlan struct {
	Table  *TableMeta
	Alias  string
	Index  *IndexMeta
	Lookup Value
	Cols   []BoundCol
}

func (*IndexScanPlan) isPlan()                    {}
func (p *IndexScanPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *IndexScanPlan) ExplainLines(indent int, out *[]string) {
	pad := strings.Repeat("  ", indent)
	*out = append(*out, pad+"IndexScan (table="+p.Table.Name+", index="+p.Index.Name+")")
}

type SubqueryScanPlan struct {
	Sub  PlanNode
	Cols []BoundCol
}

func (*SubqueryScanPlan) isPlan()                    {}
func (p *SubqueryScanPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *SubqueryScanPlan) ExplainLines(indent int, out *[]string) {
	pad := strings.Repeat("  ", indent)
	*out = append(*out, pad+"SubqueryScan")
	p.Sub.ExplainLines(indent+1, out)
}

type EmptyRowPlan struct{}

func (*EmptyRowPlan) isPlan()                  {}
func (*EmptyRowPlan) OutputSchema() []BoundCol { return nil }
func (*EmptyRowPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Values (1 empty row)")
}

type FilterPlan struct {
	Child PlanNode
	Pred  Expr
}

func (*FilterPlan) isPlan()                    {}
func (p *FilterPlan) OutputSchema() []BoundCol { return p.Child.OutputSchema() }
func (p *FilterPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Filter")
	p.Child.ExplainLines(indent+1, out)
}

type HashJoinPlan struct {
	Type     JoinType
	Left     PlanNode
	Right    PlanNode
	LeftKey  Expr
	RightKey Expr
	ExtraOn  Expr
	Cols     []BoundCol
}

func (*HashJoinPlan) isPlan()                    {}
func (p *HashJoinPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *HashJoinPlan) ExplainLines(indent int, out *[]string) {
	jt := "INNER"
	if p.Type == JoinLeft {
		jt = "LEFT"
	}
	*out = append(*out, strings.Repeat("  ", indent)+"HashJoin (type="+jt+")")
	p.Left.ExplainLines(indent+1, out)
	p.Right.ExplainLines(indent+1, out)
}

type NestedLoopJoinPlan struct {
	Type  JoinType
	Left  PlanNode
	Right PlanNode
	On    Expr
	Cols  []BoundCol
}

func (*NestedLoopJoinPlan) isPlan()                    {}
func (p *NestedLoopJoinPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *NestedLoopJoinPlan) ExplainLines(indent int, out *[]string) {
	jt := "INNER"
	if p.Type == JoinLeft {
		jt = "LEFT"
	}
	*out = append(*out, strings.Repeat("  ", indent)+"NestedLoopJoin (type="+jt+")")
	p.Left.ExplainLines(indent+1, out)
	p.Right.ExplainLines(indent+1, out)
}

type AggItem struct {
	Call  *CallExpr
	Alias string
}

type HashAggregatePlan struct {
	Child   PlanNode
	GroupBy []Expr
	Having  Expr
	Items   []SelectItem
	Cols    []BoundCol
}

func (*HashAggregatePlan) isPlan()                    {}
func (p *HashAggregatePlan) OutputSchema() []BoundCol { return p.Cols }
func (p *HashAggregatePlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"HashAggregate (groups="+coreio.FormatIntDecimal(int64(len(p.GroupBy)))+")")
	p.Child.ExplainLines(indent+1, out)
}

type ProjectPlan struct {
	Child PlanNode
	Items []SelectItem
	Cols  []BoundCol
}

func (*ProjectPlan) isPlan()                    {}
func (p *ProjectPlan) OutputSchema() []BoundCol { return p.Cols }
func (p *ProjectPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Project")
	p.Child.ExplainLines(indent+1, out)
}

type DistinctPlan struct {
	Child PlanNode
}

func (*DistinctPlan) isPlan()                    {}
func (p *DistinctPlan) OutputSchema() []BoundCol { return p.Child.OutputSchema() }
func (p *DistinctPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Distinct")
	p.Child.ExplainLines(indent+1, out)
}

type SortPlan struct {
	Child   PlanNode
	OrderBy []OrderItem
	// Nonprojected ORDER BY source columns can be carried through physical
	// projection as hidden keys. They are never returned to the caller.
	Visible    []BoundCol
	KeySchemas [][]BoundCol
	KeyIndices [][]int
}

func (*SortPlan) isPlan() {}
func (p *SortPlan) OutputSchema() []BoundCol {
	if p.Visible != nil {
		return p.Visible
	}
	return p.Child.OutputSchema()
}
func (p *SortPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Sort")
	p.Child.ExplainLines(indent+1, out)
}

type LimitPlan struct {
	Child  PlanNode
	Limit  int64
	Offset int64
}

func (*LimitPlan) isPlan()                    {}
func (p *LimitPlan) OutputSchema() []BoundCol { return p.Child.OutputSchema() }
func (p *LimitPlan) ExplainLines(indent int, out *[]string) {
	*out = append(*out, strings.Repeat("  ", indent)+"Limit")
	p.Child.ExplainLines(indent+1, out)
}

// Planner binds names against Catalog and constructs an optimized physical PlanNode.
type Planner struct {
	cat *Catalog
}

func NewPlanner(cat *Catalog) *Planner {
	return &Planner{cat: cat}
}

func splitConjunction(e Expr) []Expr {
	if e == nil {
		return nil
	}
	if be, ok := e.(*BinaryExpr); ok && be.Op == "AND" {
		return append(splitConjunction(be.Left), splitConjunction(be.Right)...)
	}
	return []Expr{e}
}

func combineConjunction(exprs []Expr) Expr {
	if len(exprs) == 0 {
		return nil
	}
	cur := exprs[0]
	for _, e := range exprs[1:] {
		cur = &BinaryExpr{Op: "AND", Left: cur, Right: e}
	}
	return cur
}

func collectExprColRefs(e Expr, out *[]*ColRefExpr) {
	if e == nil {
		return
	}
	switch n := e.(type) {
	case *ColRefExpr:
		*out = append(*out, n)
	case *UnaryExpr:
		collectExprColRefs(n.Expr, out)
	case *BinaryExpr:
		collectExprColRefs(n.Left, out)
		collectExprColRefs(n.Right, out)
	case *IsNullExpr:
		collectExprColRefs(n.Expr, out)
	case *BetweenExpr:
		collectExprColRefs(n.Expr, out)
		collectExprColRefs(n.Lo, out)
		collectExprColRefs(n.Hi, out)
	case *InListExpr:
		collectExprColRefs(n.Expr, out)
		for _, item := range n.List {
			collectExprColRefs(item, out)
		}
	case *LikeExpr:
		collectExprColRefs(n.Expr, out)
		collectExprColRefs(n.Pattern, out)
	case *CaseExpr:
		collectExprColRefs(n.Operand, out)
		for _, w := range n.Whens {
			collectExprColRefs(w.When, out)
			collectExprColRefs(w.Then, out)
		}
		collectExprColRefs(n.Else, out)
	case *CallExpr:
		for _, a := range n.Args {
			collectExprColRefs(a, out)
		}
	}
}

func exprHasAggregate(e Expr) bool {
	if e == nil {
		return false
	}
	switch n := e.(type) {
	case *CallExpr:
		switch n.Name {
		case "COUNT", "SUM", "AVG", "MIN", "MAX":
			return true
		}
		for _, a := range n.Args {
			if exprHasAggregate(a) {
				return true
			}
		}
	case *UnaryExpr:
		return exprHasAggregate(n.Expr)
	case *BinaryExpr:
		return exprHasAggregate(n.Left) || exprHasAggregate(n.Right)
	case *IsNullExpr:
		return exprHasAggregate(n.Expr)
	case *BetweenExpr:
		return exprHasAggregate(n.Expr) || exprHasAggregate(n.Lo) || exprHasAggregate(n.Hi)
	case *InListExpr:
		if exprHasAggregate(n.Expr) {
			return true
		}
		for _, item := range n.List {
			if exprHasAggregate(item) {
				return true
			}
		}
	case *LikeExpr:
		return exprHasAggregate(n.Expr) || exprHasAggregate(n.Pattern)
	case *CaseExpr:
		if exprHasAggregate(n.Operand) || exprHasAggregate(n.Else) {
			return true
		}
		for _, w := range n.Whens {
			if exprHasAggregate(w.When) || exprHasAggregate(w.Then) {
				return true
			}
		}
	}
	return false
}

func exprUsesOnlySchema(e Expr, schema []BoundCol) bool {
	var refs []*ColRefExpr
	collectExprColRefs(e, &refs)
	for _, r := range refs {
		if _, err := resolveColIndex(schema, r.Table, r.Col); err != nil {
			return false
		}
	}
	return true
}

func resolveColIndex(schema []BoundCol, tbl, col string) (int, error) {
	lc := strings.ToLower(col)
	lt := strings.ToLower(tbl)
	found := -1
	for i, bc := range schema {
		if strings.ToLower(bc.Name) != lc {
			continue
		}
		if lt != "" && strings.ToLower(bc.Table) != lt {
			continue
		}
		if found >= 0 {
			return -1, errors.New("sqlx: ambiguous column reference: " + col)
		}
		found = i
	}
	if found < 0 {
		if tbl != "" {
			return -1, errors.New("sqlx: unknown column: " + tbl + "." + col)
		}
		return -1, errors.New("sqlx: unknown column: " + col)
	}
	return found, nil
}

func validateExprBound(e Expr, schema []BoundCol, outerSchema []BoundCol) error {
	if e == nil {
		return nil
	}
	var refs []*ColRefExpr
	collectExprColRefs(e, &refs)
	for _, r := range refs {
		if _, err := resolveColIndex(schema, r.Table, r.Col); err != nil {
			if len(outerSchema) > 0 {
				if _, oerr := resolveColIndex(outerSchema, r.Table, r.Col); oerr == nil {
					continue
				}
			}
			return err
		}
	}
	return nil
}

func extractConst(e Expr) (Value, bool) {
	if le, ok := e.(*LiteralExpr); ok {
		return le.Val, true
	}
	if ue, ok := e.(*UnaryExpr); ok && ue.Op == "-" {
		if le, ok := ue.Expr.(*LiteralExpr); ok {
			if le.Val.Kind == TypeInteger {
				return IntVal(-le.Val.I64), true
			}
			if le.Val.Kind == TypeReal {
				return RealVal(-le.Val.F64), true
			}
		}
	}
	return Value{}, false
}

func (p *Planner) buildTableRef(tr TableRef) (PlanNode, error) {
	if tr.Subquery != nil {
		subPlan, err := p.PlanSelect(tr.Subquery, nil)
		if err != nil {
			return nil, err
		}
		subCols := subPlan.OutputSchema()
		outCols := make([]BoundCol, len(subCols))
		alias := tr.Alias
		for i, sc := range subCols {
			outCols[i] = BoundCol{Table: alias, Name: sc.Name, Type: sc.Type}
			if alias == "" {
				outCols[i].Table = sc.Table
			}
		}
		return &SubqueryScanPlan{Sub: subPlan, Cols: outCols}, nil
	}
	tm, ok := p.cat.GetTable(tr.Table)
	if !ok {
		return nil, errors.New("sqlx: no such table: " + tr.Table)
	}
	alias := tr.Alias
	if alias == "" {
		alias = tm.Name
	}
	cols := make([]BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		cols[i] = BoundCol{Table: alias, Name: cd.Name, Type: cd.Type}
	}
	return &SeqScanPlan{Table: tm, Alias: alias, Cols: cols}, nil
}

func (p *Planner) tryPushIndexScan(scan *SeqScanPlan, preds []Expr) (PlanNode, []Expr) {
	for idxPos, pr := range preds {
		be, ok := pr.(*BinaryExpr)
		if !ok || be.Op != "=" {
			continue
		}
		var colRef *ColRefExpr
		var val Value
		var hasConst bool
		if cr, ok := be.Left.(*ColRefExpr); ok {
			if v, ok2 := extractConst(be.Right); ok2 {
				colRef = cr
				val = v
				hasConst = true
			}
		} else if cr, ok := be.Right.(*ColRefExpr); ok {
			if v, ok2 := extractConst(be.Left); ok2 {
				colRef = cr
				val = v
				hasConst = true
			}
		}
		if !hasConst || val.IsNull() {
			continue
		}
		if colRef.Table != "" && !strings.EqualFold(colRef.Table, scan.Alias) && !strings.EqualFold(colRef.Table, scan.Table.Name) {
			continue
		}
		ci, ok := scan.Table.ColumnIndex(colRef.Col)
		if !ok {
			continue
		}
		var matchedIdx *IndexMeta
		for _, im := range scan.Table.Indexes {
			if im.ColIdx == ci {
				matchedIdx = im
				break
			}
		}
		if matchedIdx == nil {
			continue
		}
		coerced, err := CoerceToColType(val, scan.Table.Columns[ci].Type)
		if err != nil {
			continue
		}
		rem := make([]Expr, 0, len(preds)-1)
		rem = append(rem, preds[:idxPos]...)
		rem = append(rem, preds[idxPos+1:]...)
		return &IndexScanPlan{
			Table:  scan.Table,
			Alias:  scan.Alias,
			Index:  matchedIdx,
			Lookup: coerced,
			Cols:   scan.Cols,
		}, rem
	}
	return scan, preds
}

// PlanSelect binds and optimizes a SelectStmt into a physical PlanNode.
func (p *Planner) PlanSelect(st *SelectStmt, outerSchema []BoundCol) (PlanNode, error) {
	var root PlanNode
	if st.From == nil {
		root = &EmptyRowPlan{}
	} else {
		var err error
		root, err = p.buildTableRef(*st.From)
		if err != nil {
			return nil, err
		}
		for _, jc := range st.Joins {
			rightNode, err := p.buildTableRef(jc.Right)
			if err != nil {
				return nil, err
			}
			leftSchema := root.OutputSchema()
			rightSchema := rightNode.OutputSchema()
			combined := make([]BoundCol, 0, len(leftSchema)+len(rightSchema))
			combined = append(combined, leftSchema...)
			combined = append(combined, rightSchema...)
			if err := validateExprBound(jc.On, combined, outerSchema); err != nil {
				return nil, err
			}
			root = p.planJoin(jc.Type, root, rightNode, jc.On, combined)
		}
	}

	fullSchema := root.OutputSchema()
	if err := validateExprBound(st.Where, fullSchema, outerSchema); err != nil {
		return nil, err
	}

	// Predicate pushdown onto base scans (when single-table or no LEFT JOIN nullification issue)
	if st.Where != nil {
		whereParts := splitConjunction(st.Where)
		var remaining []Expr
		root, remaining = p.pushDownWhere(root, whereParts, len(st.Joins) == 0)
		if len(remaining) > 0 {
			root = &FilterPlan{Child: root, Pred: combineConjunction(remaining)}
		}
	}

	// Check if aggregation is needed
	hasAgg := len(st.GroupBy) > 0 || st.Having != nil
	if !hasAgg {
		for _, it := range st.Items {
			if !it.Star && exprHasAggregate(it.Expr) {
				hasAgg = true
				break
			}
		}
	}

	if hasAgg {
		for _, g := range st.GroupBy {
			if err := validateExprBound(g, fullSchema, outerSchema); err != nil {
				return nil, err
			}
		}
		if err := validateExprBound(st.Having, fullSchema, outerSchema); err != nil {
			return nil, err
		}
		projCols, expandedItems, err := bindSelectItems(st.Items, fullSchema, outerSchema)
		if err != nil {
			return nil, err
		}
		root = &HashAggregatePlan{
			Child:   root,
			GroupBy: st.GroupBy,
			Having:  st.Having,
			Items:   expandedItems,
			Cols:    projCols,
		}
	} else {
		projCols, expandedItems, err := bindSelectItems(st.Items, fullSchema, outerSchema)
		if err != nil {
			return nil, err
		}
		root = &ProjectPlan{
			Child: root,
			Items: expandedItems,
			Cols:  projCols,
		}
	}

	if st.Distinct {
		root = &DistinctPlan{Child: root}
	}

	if len(st.OrderBy) > 0 {
		outSchema := root.OutputSchema()
		sp := &SortPlan{Child: root, OrderBy: st.OrderBy}
		if project, ok := root.(*ProjectPlan); ok && !hasAgg && !st.Distinct {
			// Resolve each ORDER BY column against the visible SELECT schema
			// first, then against the source schema. Build each key's own
			// binding view so hidden y.id cannot make visible x.id ambiguous
			// in a separate ORDER BY id key.
			visible := append([]BoundCol{}, outSchema...)
			schemas := make([][]BoundCol, len(st.OrderBy))
			indexes := make([][]int, len(st.OrderBy))
			hidden := make([]int, len(fullSchema))
			for i := range hidden {
				hidden[i] = -1
			}
			for ki, ob := range st.OrderBy {
				var refs []*ColRefExpr
				collectExprColRefs(ob.Expr, &refs)
				var seen [][2]string
				for _, r := range refs {
					key := [2]string{strings.ToLower(r.Table), strings.ToLower(r.Col)}
					duplicateKey := false
					for _, k := range seen {
						if k == key {
							duplicateKey = true
							break
						}
					}
					if duplicateKey {
						continue
					}
					seen = append(seen, key)
					idx, e := resolveColIndex(visible, r.Table, r.Col)
					if e != nil {
						si, se := resolveColIndex(fullSchema, r.Table, r.Col)
						if se != nil {
							if _, oe := resolveColIndex(outerSchema, r.Table, r.Col); oe == nil {
								continue
							}
							return nil, e
						}
						idx = hidden[si]
						if idx < 0 {
							idx = len(project.Cols)
							sc := fullSchema[si]
							project.Cols = append(project.Cols, sc)
							project.Items = append(project.Items, SelectItem{Expr: &ColRefExpr{Table: sc.Table, Col: sc.Name}})
							hidden[si] = idx
						}
					}
					// If two differently-qualified references refer to the same
					// column, only one binding is needed for both.
					duplicate := false
					for _, prev := range indexes[ki] {
						if prev == idx {
							duplicate = true
							break
						}
					}
					if duplicate {
						continue
					}
					indexes[ki] = append(indexes[ki], idx)
					schemas[ki] = append(schemas[ki], project.Cols[idx])
				}
			}
			if len(hidden) > 0 {
				sp.Visible = visible
				sp.KeySchemas = schemas
				sp.KeyIndices = indexes
			}
		} else {
			for _, ob := range st.OrderBy {
				if err := validateExprBound(ob.Expr, outSchema, fullSchema); err != nil {
					return nil, err
				}
			}
		}
		root = sp
	}

	if st.HasLimit {
		root = &LimitPlan{Child: root, Limit: st.Limit, Offset: st.Offset}
	}
	return root, nil
}

func (p *Planner) pushDownWhere(node PlanNode, preds []Expr, allowPushRight bool) (PlanNode, []Expr) {
	switch n := node.(type) {
	case *SeqScanPlan:
		var push, keep []Expr
		for _, pr := range preds {
			if exprUsesOnlySchema(pr, n.Cols) {
				push = append(push, pr)
			} else {
				keep = append(keep, pr)
			}
		}
		newScan, rem := p.tryPushIndexScan(n, push)
		var res PlanNode = newScan
		if len(rem) > 0 {
			res = &FilterPlan{Child: newScan, Pred: combineConjunction(rem)}
		}
		return res, keep

	case *HashJoinPlan:
		var leftPreds, rightPreds, keep []Expr
		lSchema := n.Left.OutputSchema()
		rSchema := n.Right.OutputSchema()
		for _, pr := range preds {
			if exprUsesOnlySchema(pr, lSchema) {
				leftPreds = append(leftPreds, pr)
			} else if n.Type == JoinInner && allowPushRight && exprUsesOnlySchema(pr, rSchema) {
				rightPreds = append(rightPreds, pr)
			} else {
				keep = append(keep, pr)
			}
		}
		if len(leftPreds) > 0 {
			var remL []Expr
			n.Left, remL = p.pushDownWhere(n.Left, leftPreds, n.Type == JoinInner)
			keep = append(keep, remL...)
		}
		if len(rightPreds) > 0 {
			var remR []Expr
			n.Right, remR = p.pushDownWhere(n.Right, rightPreds, true)
			keep = append(keep, remR...)
		}
		return n, keep

	default:
		return node, preds
	}
}

func (p *Planner) planJoin(jt JoinType, left, right PlanNode, on Expr, combined []BoundCol) PlanNode {
	if on == nil {
		return &NestedLoopJoinPlan{Type: jt, Left: left, Right: right, On: nil, Cols: combined}
	}
	lSchema := left.OutputSchema()
	rSchema := right.OutputSchema()
	parts := splitConjunction(on)
	for i, part := range parts {
		be, ok := part.(*BinaryExpr)
		if !ok || be.Op != "=" {
			continue
		}
		var lKey, rKey Expr
		if exprUsesOnlySchema(be.Left, lSchema) && exprUsesOnlySchema(be.Right, rSchema) {
			lKey, rKey = be.Left, be.Right
		} else if exprUsesOnlySchema(be.Right, lSchema) && exprUsesOnlySchema(be.Left, rSchema) {
			lKey, rKey = be.Right, be.Left
		}
		if lKey != nil && rKey != nil {
			var extra []Expr
			extra = append(extra, parts[:i]...)
			extra = append(extra, parts[i+1:]...)
			return &HashJoinPlan{
				Type:     jt,
				Left:     left,
				Right:    right,
				LeftKey:  lKey,
				RightKey: rKey,
				ExtraOn:  combineConjunction(extra),
				Cols:     combined,
			}
		}
	}
	return &NestedLoopJoinPlan{Type: jt, Left: left, Right: right, On: on, Cols: combined}
}

func inferExprName(e Expr) string {
	switch n := e.(type) {
	case *ColRefExpr:
		return n.Col
	case *CallExpr:
		return strings.ToLower(n.Name)
	default:
		return "?column?"
	}
}

func bindSelectItems(items []SelectItem, schema []BoundCol, outerSchema []BoundCol) ([]BoundCol, []SelectItem, error) {
	var cols []BoundCol
	var expanded []SelectItem
	for _, it := range items {
		if it.Star {
			matched := 0
			for _, bc := range schema {
				if it.TableStar != "" && !strings.EqualFold(bc.Table, it.TableStar) {
					continue
				}
				matched++
				cols = append(cols, bc)
				expanded = append(expanded, SelectItem{
					Expr:  &ColRefExpr{Table: bc.Table, Col: bc.Name},
					Alias: bc.Name,
				})
			}
			if it.TableStar != "" && matched == 0 {
				return nil, nil, errors.New("sqlx: unknown table in *: " + it.TableStar)
			}
			continue
		}
		if err := validateExprBound(it.Expr, schema, outerSchema); err != nil {
			return nil, nil, err
		}
		name := it.Alias
		tbl := ""
		if cr, ok := it.Expr.(*ColRefExpr); ok {
			if idx, rerr := resolveColIndex(schema, cr.Table, cr.Col); rerr == nil {
				tbl = schema[idx].Table
			} else {
				tbl = cr.Table
			}
		}
		if name == "" {
			name = inferExprName(it.Expr)
		}
		cols = append(cols, BoundCol{Table: tbl, Name: name, Type: TypeNull})
		expanded = append(expanded, SelectItem{Expr: it.Expr, Alias: name})
	}
	return cols, expanded, nil
}

// Explain formats a physical plan tree into deterministic human-readable lines.
func Explain(plan PlanNode) string {
	var lines []string
	plan.ExplainLines(0, &lines)
	return strings.Join(lines, "\n") + "\n"
}
