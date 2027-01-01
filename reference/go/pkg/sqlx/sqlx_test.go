package sqlx

import (
	"fmt"
	"strings"
	"testing"
)

func TestSQLThreeValuedLogicLeftJoinAndExplain(t *testing.T) {
	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ex := NewExecutor(cat)

	sql := `
		CREATE TABLE a (id INTEGER PRIMARY KEY, x INTEGER);
		CREATE TABLE b (id INTEGER PRIMARY KEY, a_id INTEGER, y INTEGER);
		CREATE INDEX idx_b_aid ON b (a_id);
		INSERT INTO a VALUES (1, 5), (2, NULL), (3, 10);
		INSERT INTO b VALUES (10, 1, 1), (11, 3, 2);
	`
	if _, err := ex.ExecuteAll(sql); err != nil {
		t.Fatal(err)
	}

	// 3-valued logic: WHERE x != 5 must exclude NULL row id=2!
	res, err := ex.ExecuteAll(`SELECT id FROM a WHERE x != 5 ORDER BY id ASC`)
	if err != nil || len(res[0].Rows) != 1 || res[0].Rows[0][0].I64 != 3 {
		t.Fatalf("3VL x != 5 got=%+v err=%v", res, err)
	}

	// NOT (NULL = 1) is UNKNOWN -> excluded!
	res2, err := ex.ExecuteAll(`SELECT id FROM a WHERE NOT (x = 1) ORDER BY id ASC`)
	if err != nil || len(res2[0].Rows) != 2 {
		t.Fatalf("3VL NOT (x=1) got=%+v err=%v", res2, err)
	}

	// COUNT(*) vs COUNT(x)
	res3, err := ex.ExecuteAll(`SELECT COUNT(*), COUNT(x) FROM a`)
	if err != nil || res3[0].Rows[0][0].I64 != 3 || res3[0].Rows[0][1].I64 != 2 {
		t.Fatalf("COUNT got=%+v err=%v", res3, err)
	}

	// LEFT JOIN ON vs WHERE divergence
	lj1, err := ex.ExecuteAll(`SELECT a.id, b.y FROM a LEFT JOIN b ON a.id = b.a_id AND b.y = 1 ORDER BY a.id ASC`)
	if err != nil || len(lj1[0].Rows) != 3 || !lj1[0].Rows[1][1].IsNull() || !lj1[0].Rows[2][1].IsNull() {
		t.Fatalf("LEFT JOIN ON got=%+v err=%v", lj1, err)
	}
	lj2, err := ex.ExecuteAll(`SELECT a.id, b.y FROM a LEFT JOIN b ON a.id = b.a_id WHERE b.y = 1 ORDER BY a.id ASC`)
	if err != nil || len(lj2[0].Rows) != 1 || lj2[0].Rows[0][0].I64 != 1 {
		t.Fatalf("LEFT JOIN WHERE got=%+v err=%v", lj2, err)
	}

	// EXPLAIN HashJoin and IndexScan
	expJoin, err := ex.Explain(`SELECT a.id, b.y FROM a INNER JOIN b ON a.id = b.a_id`)
	if err != nil || !strings.Contains(expJoin, "HashJoin") {
		t.Fatalf("expected HashJoin in EXPLAIN, got %q err=%v", expJoin, err)
	}
	expIdx, err := ex.Explain(`SELECT id FROM b WHERE a_id = 1`)
	if err != nil || !strings.Contains(expIdx, "IndexScan") {
		t.Fatalf("expected IndexScan in EXPLAIN, got %q err=%v", expIdx, err)
	}
}

func TestSQL20kHashJoinScaling(t *testing.T) {
	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ex := NewExecutor(cat)

	if _, err := ex.ExecuteAll(`CREATE TABLE t1 (id INTEGER PRIMARY KEY, k INTEGER); CREATE TABLE t2 (id INTEGER PRIMARY KEY, k INTEGER, val INTEGER);`); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString("INSERT INTO t1 VALUES ")
	for i := 0; i < 5000; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, "(%d, %d)", i, i%500)
	}
	sb.WriteString("; INSERT INTO t2 VALUES ")
	for i := 0; i < 5000; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, "(%d, %d, 2)", i, i%500)
	}
	sb.WriteByte(';')
	if _, err := ex.ExecuteAll(sb.String()); err != nil {
		t.Fatal(err)
	}
	res, err := ex.ExecuteAll(`SELECT t1.id, SUM(t2.val) FROM t1 INNER JOIN t2 ON t1.k = t2.k GROUP BY t1.id ORDER BY t1.id LIMIT 5`)
	if err != nil || len(res[0].Rows) != 5 || res[0].Rows[0][1].I64 != 20 {
		t.Fatalf("5k x 5k join got=%+v err=%v", res, err)
	}
}
