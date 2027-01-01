package mvccx

import (
	"testing"
)

func TestMVCCHermitageAnomaliesAndSavepoint(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()

	if _, err := tm.ExecSQL(nil, `CREATE TABLE acct (id INTEGER PRIMARY KEY, bal INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `CREATE INDEX idx_acct_bal ON acct (bal)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `INSERT INTO acct VALUES (1, 100), (2, 100)`); err != nil {
		t.Fatal(err)
	}

	// Non-blocking snapshot reader T1 + concurrent writer T2
	t1, _ := tm.Begin()
	r1, err := tm.ExecSQL(t1, `SELECT bal FROM acct WHERE id = 1`)
	if err != nil || r1.Rows[0][0].I64 != 100 {
		t.Fatalf("T1 initial read failed: %+v err=%v", r1, err)
	}

	t2, _ := tm.Begin()
	if _, err := tm.ExecSQL(t2, `UPDATE acct SET bal = 200 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// G1a/G1b: T1 still must NOT see T2's uncommitted write
	r1mid, _ := tm.ExecSQL(t1, `SELECT bal FROM acct WHERE id = 1`)
	if r1mid.Rows[0][0].I64 != 100 {
		t.Fatalf("dirty read in T1: got %d", r1mid.Rows[0][0].I64)
	}
	// T2 commits while T1 is STILL open! (No coarse global lock blocking T2!)
	if err := tm.Commit(t2); err != nil {
		t.Fatalf("T2 commit blocked or failed: %v", err)
	}
	// Repeatable read in T1: T1 still sees 100
	r1after, _ := tm.ExecSQL(t1, `SELECT bal FROM acct WHERE id = 1`)
	if r1after.Rows[0][0].I64 != 100 {
		t.Fatalf("non-repeatable read in T1: got %d", r1after.Rows[0][0].I64)
	}

	// P4 Lost Update (First-Committer-Wins): T1 tries to update id=1 and commit -> SERIALIZATION_FAILURE
	if _, err := tm.ExecSQL(t1, `UPDATE acct SET bal = 300 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := tm.Commit(t1); err != ErrSerialization {
		t.Fatalf("expected ErrSerialization on T1, got %v", err)
	}

	// Savepoint / Rollback To
	t3, _ := tm.Begin()
	if _, err := tm.ExecSQL(t3, `UPDATE acct SET bal = 500 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if err := tm.Savepoint(t3, "sp1"); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(t3, `UPDATE acct SET bal = 999 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if err := tm.RollbackTo(t3, "sp1"); err != nil {
		t.Fatal(err)
	}
	if err := tm.Commit(t3); err != nil {
		t.Fatal(err)
	}
	res3, _ := tm.ExecSQL(nil, `SELECT bal FROM acct WHERE id = 2`)
	if res3.Rows[0][0].I64 != 500 {
		t.Fatalf("expected bal=500 after ROLLBACK TO sp1, got %d", res3.Rows[0][0].I64)
	}
}
