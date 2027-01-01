package sqlx

// Stmt is any parsed SQL statement.
type Stmt interface {
	isStmt()
}

type ColumnDef struct {
	Name       string
	Type       ColType
	PrimaryKey bool
	NotNull    bool
}

type CreateTableStmt struct {
	IfNotExists bool
	Table       string
	Columns     []ColumnDef
}

func (*CreateTableStmt) isStmt() {}

type CreateIndexStmt struct {
	IfNotExists bool
	Unique      bool
	IndexName   string
	Table       string
	Column      string
}

func (*CreateIndexStmt) isStmt() {}

type DropTableStmt struct {
	IfExists bool
	Table    string
}

func (*DropTableStmt) isStmt() {}

type InsertStmt struct {
	Table   string
	Columns []string
	Rows    [][]Expr
}

func (*InsertStmt) isStmt() {}

type Assignment struct {
	Col  string
	Expr Expr
}

type UpdateStmt struct {
	Table   string
	Sets    []Assignment
	Where   Expr
}

func (*UpdateStmt) isStmt() {}

type DeleteStmt struct {
	Table string
	Where Expr
}

func (*DeleteStmt) isStmt() {}

type SelectItem struct {
	Star      bool
	TableStar string
	Expr      Expr
	Alias     string
}

type JoinType uint8

const (
	JoinInner JoinType = iota
	JoinLeft
)

type TableRef struct {
	Table    string
	Subquery *SelectStmt
	Alias    string
}

type JoinClause struct {
	Type  JoinType
	Right TableRef
	On    Expr
}

type OrderItem struct {
	Expr Expr
	Desc bool
}

type SelectStmt struct {
	Distinct bool
	Items    []SelectItem
	From     *TableRef
	Joins    []JoinClause
	Where    Expr
	GroupBy  []Expr
	Having   Expr
	OrderBy  []OrderItem
	HasLimit bool
	Limit    int64
	Offset   int64
}

func (*SelectStmt) isStmt() {}

// Expr is any SQL expression node.
type Expr interface {
	isExpr()
}

type LiteralExpr struct {
	Val Value
}

func (*LiteralExpr) isExpr() {}

type ColRefExpr struct {
	Table string
	Col   string
}

func (*ColRefExpr) isExpr() {}

type UnaryExpr struct {
	Op   string
	Expr Expr
}

func (*UnaryExpr) isExpr() {}

type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
}

func (*BinaryExpr) isExpr() {}

type IsNullExpr struct {
	Expr Expr
	Not  bool
}

func (*IsNullExpr) isExpr() {}

type BetweenExpr struct {
	Expr Expr
	Lo   Expr
	Hi   Expr
	Not  bool
}

func (*BetweenExpr) isExpr() {}

type InListExpr struct {
	Expr  Expr
	List  []Expr
	Subq  *SelectStmt
	Not   bool
}

func (*InListExpr) isExpr() {}

type LikeExpr struct {
	Expr    Expr
	Pattern Expr
	Not     bool
}

func (*LikeExpr) isExpr() {}

type CaseWhen struct {
	When Expr
	Then Expr
}

type CaseExpr struct {
	Operand Expr // optional
	Whens   []CaseWhen
	Else    Expr // optional
}

func (*CaseExpr) isExpr() {}

type CallExpr struct {
	Name     string
	Star     bool
	Distinct bool
	Args     []Expr
}

func (*CallExpr) isExpr() {}

type SubqueryExpr struct {
	Select *SelectStmt
}

func (*SubqueryExpr) isExpr() {}

type ExistsExpr struct {
	Select *SelectStmt
	Not    bool
}

func (*ExistsExpr) isExpr() {}
