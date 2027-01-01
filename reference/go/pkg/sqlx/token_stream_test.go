package sqlx

import "testing"

func TestBatchStatementTokenLifetime(t *testing.T) {
	sql := "SELECT 'ab;cd' AS x; /* ; */ SELECT 2; -- ;\n SELECT 3"
	stmts, err := ParseAll(sql)
	if err != nil || len(stmts) != 3 {
		t.Fatalf("statements=%d err=%v", len(stmts), err)
	}
	if stmts, err := ParseAll(sql + "; SELECT 'oops"); err == nil || stmts != nil {
		t.Fatalf("partial invalid batch: %#v %v", stmts, err)
	}
}
