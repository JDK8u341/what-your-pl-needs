package sqlx

import (
	"testing"
)

// Probe 1: Nested aggregate expressions inside scalar functions & CASE.
func TestChallengerNestedAggregatesInScalarAndCase(t *testing.T) {
	cat, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ex := NewExecutor(cat)

	if _, err := ex.ExecuteAll(`
		CREATE TABLE nums (grp TEXT, x INTEGER);
		INSERT INTO nums VALUES ('a', 10), ('a', -25), ('b', NULL);
		CREATE TABLE empty_t (x INTEGER);
	`); err != nil {
		t.Fatal(err)
	}

	// 1. COALESCE(SUM(x), 0) on empty table -> 0
	r1, err := ex.ExecuteAll(`SELECT COALESCE(SUM(x), 0) FROM empty_t`)
	if err != nil {
		t.Fatalf("COALESCE(SUM(x), 0) on empty_t failed: %v", err)
	}
	if len(r1[0].Rows) != 1 || r1[0].Rows[0][0].Kind != TypeInteger || r1[0].Rows[0][0].I64 != 0 {
		t.Fatalf("COALESCE(SUM(x), 0) on empty_t got %+v, want 0", r1[0].Rows)
	}

	// 2. COALESCE(SUM(x), 0) grouped when one group has all NULLs
	r2, err := ex.ExecuteAll(`SELECT grp, COALESCE(SUM(x), 0) FROM nums GROUP BY grp ORDER BY grp ASC`)
	if err != nil {
		t.Fatalf("GROUP BY COALESCE(SUM(x), 0) failed: %v", err)
	}
	if len(r2[0].Rows) != 2 || r2[0].Rows[0][1].I64 != -15 || r2[0].Rows[1][1].I64 != 0 {
		t.Fatalf("GROUP BY COALESCE(SUM(x), 0) got %+v, want [('a', -15), ('b', 0)]", r2[0].Rows)
	}

	// 3. CASE WHEN COUNT(*) > 0 THEN SUM(x) ELSE 0 END on empty and non-empty tables
	r3, err := ex.ExecuteAll(`SELECT CASE WHEN COUNT(*) > 0 THEN SUM(x) ELSE 0 END FROM empty_t`)
	if err != nil {
		t.Fatalf("CASE WHEN COUNT(*) > 0 THEN SUM(x) ELSE 0 END on empty_t failed: %v", err)
	}
	if len(r3[0].Rows) != 1 || r3[0].Rows[0][0].I64 != 0 {
		t.Fatalf("CASE on empty_t got %+v, want 0", r3[0].Rows)
	}

	r4, err := ex.ExecuteAll(`SELECT CASE WHEN COUNT(*) > 0 THEN SUM(x) ELSE 0 END FROM nums`)
	if err != nil {
		t.Fatalf("CASE WHEN COUNT(*) > 0 THEN SUM(x) ELSE 0 END on nums failed: %v", err)
	}
	if len(r4[0].Rows) != 1 || r4[0].Rows[0][0].I64 != -15 {
		t.Fatalf("CASE on nums got %+v, want -15", r4[0].Rows)
	}

	// 4. Scalar function wrapping aggregate: ABS(SUM(x)) and HAVING COALESCE(SUM(x), 0) >= 0
	r5, err := ex.ExecuteAll(`SELECT grp, ABS(SUM(x)) FROM nums GROUP BY grp HAVING COALESCE(SUM(x), 0) = 0`)
	if err != nil {
		t.Fatalf("ABS(SUM(x)) + HAVING COALESCE(SUM(x), 0) failed: %v", err)
	}
	if len(r5[0].Rows) != 1 || r5[0].Rows[0][0].Str != "b" {
		t.Fatalf("HAVING COALESCE got %+v, want [('b', NULL)]", r5[0].Rows)
	}
}

// Probe 2: Complete 3-valued NULL truth table, IN/BETWEEN with NULL, and LEFT JOIN ON vs WHERE.
func TestChallengerThreeValuedNullTruthTable(t *testing.T) {
	cat, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ex := NewExecutor(cat)

	if _, err := ex.ExecuteAll(`
		CREATE TABLE t (id INTEGER PRIMARY KEY, x INTEGER);
		INSERT INTO t VALUES (1, 5), (2, NULL), (3, 10);
		CREATE TABLE l (id INTEGER PRIMARY KEY, k INTEGER);
		CREATE TABLE r (id INTEGER PRIMARY KEY, k INTEGER, v TEXT);
		INSERT INTO l VALUES (1, 10), (2, NULL);
		INSERT INTO r VALUES (100, 10, 'hit'), (101, NULL, 'null_r');
	`); err != nil {
		t.Fatal(err)
	}

	// Truth table expressions
	q, err := ex.ExecuteAll(`SELECT
		NULL = NULL,
		NULL != 5,
		NOT (NULL = 1),
		TRUE AND NULL,
		FALSE AND NULL,
		TRUE OR NULL,
		FALSE OR NULL
	`)
	if err != nil {
		t.Fatalf("truth table SELECT failed: %v", err)
	}
	row := q[0].Rows[0]
	if !row[0].IsNull() {
		t.Fatalf("NULL = NULL must be NULL, got %+v", row[0])
	}
	if !row[1].IsNull() {
		t.Fatalf("NULL != 5 must be NULL, got %+v", row[1])
	}
	if !row[2].IsNull() {
		t.Fatalf("NOT (NULL = 1) must be NULL, got %+v", row[2])
	}
	if !row[3].IsNull() {
		t.Fatalf("TRUE AND NULL must be NULL, got %+v", row[3])
	}
	if row[4].Kind != TypeBoolean || row[4].Bool {
		t.Fatalf("FALSE AND NULL must be FALSE, got %+v", row[4])
	}
	if row[5].Kind != TypeBoolean || !row[5].Bool {
		t.Fatalf("TRUE OR NULL must be TRUE, got %+v", row[5])
	}
	if !row[6].IsNull() {
		t.Fatalf("FALSE OR NULL must be NULL, got %+v", row[6])
	}

	// WHERE x != 5 excludes NULL
	w1, err := ex.ExecuteAll(`SELECT id FROM t WHERE x != 5 ORDER BY id`)
	if err != nil || len(w1[0].Rows) != 1 || w1[0].Rows[0][0].I64 != 3 {
		t.Fatalf("WHERE x != 5 got %+v err=%v", w1, err)
	}

	// NOT IN (1, NULL) returns UNKNOWN for non-matching rows -> 0 rows!
	w2, err := ex.ExecuteAll(`SELECT id FROM t WHERE x NOT IN (1, NULL)`)
	if err != nil || len(w2[0].Rows) != 0 {
		t.Fatalf("WHERE x NOT IN (1, NULL) expected 0 rows, got %+v err=%v", w2, err)
	}

	// LEFT JOIN on NULL keys must NOT match NULL = NULL, and WHERE r.v IS NULL keeps unmatched row
	lj, err := ex.ExecuteAll(`SELECT l.id, r.v FROM l LEFT JOIN r ON l.k = r.k ORDER BY l.id`)
	if err != nil || len(lj[0].Rows) != 2 {
		t.Fatalf("LEFT JOIN NULL key got %+v err=%v", lj, err)
	}
	if lj[0].Rows[0][1].Str != "hit" || !lj[0].Rows[1][1].IsNull() {
		t.Fatalf("LEFT JOIN NULL=NULL should not match: got %+v", lj[0].Rows)
	}

	ljWhereNull, err := ex.ExecuteAll(`SELECT l.id FROM l LEFT JOIN r ON l.k = r.k WHERE r.v IS NULL`)
	if err != nil || len(ljWhereNull[0].Rows) != 1 || ljWhereNull[0].Rows[0][0].I64 != 2 {
		t.Fatalf("LEFT JOIN WHERE r.v IS NULL got %+v err=%v", ljWhereNull, err)
	}
}

func TestOrderByNonProjectedColumns(t *testing.T) {
	cat, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ex := NewExecutor(cat)
	if _, err := ex.ExecuteAll("CREATE TABLE a(id INT PRIMARY KEY,k INT);CREATE TABLE b(id INT PRIMARY KEY,k INT,v INT);INSERT INTO a VALUES(1,1);INSERT INTO b VALUES(9,1,100),(2,1,200);"); err != nil {
		t.Fatal(err)
	}
	r, err := ex.ExecuteAll("SELECT a.id,b.v FROM a JOIN b ON a.k=b.k ORDER BY a.id,b.id")
	if err != nil {
		t.Fatal(err)
	}
	if len(r) != 1 || len(r[0].Rows) != 2 || len(r[0].Rows[0]) != 2 || r[0].Rows[0][1].I64 != 200 || r[0].Rows[1][1].I64 != 100 {
		t.Fatalf("hidden sort values/order leaked or wrong: %+v", r)
	}
	q, e := ex.ExecuteAll("SELECT v FROM b ORDER BY id DESC LIMIT 1")
	if e != nil || len(q) != 1 || len(q[0].Rows) != 1 || len(q[0].Rows[0]) != 1 || q[0].Rows[0][0].I64 != 100 {
		t.Fatalf("hidden sort limit: %+v %v", q, e)
	}
}
