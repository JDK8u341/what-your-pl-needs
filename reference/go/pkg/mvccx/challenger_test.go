package mvccx

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
)

// Probe 1: Concurrent DELETE (T1, T2) where T1 commits first and T2 rolls back.
// T1's delete MUST NOT be resurrected in memory by T2 clobbering Version.DeletedTx.
func TestChallengerConcurrentDeleteNoResurrection(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()

	if _, err := tm.ExecSQL(nil, `CREATE TABLE items (id INTEGER PRIMARY KEY, tag TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `INSERT INTO items VALUES (1, 'alpha')`); err != nil {
		t.Fatal(err)
	}

	t1, err := tm.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t2, err := tm.Begin()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := tm.ExecSQL(t1, `DELETE FROM items WHERE id = 1`); err != nil {
		t.Fatalf("T1 DELETE failed: %v", err)
	}
	// T2 concurrently deletes the same row (either fails with write-write conflict OR must not clobber T1's DeletedTx)
	_, err2 := tm.ExecSQL(t2, `DELETE FROM items WHERE id = 1`)

	if err := tm.Commit(t1); err != nil {
		t.Fatalf("T1 Commit failed: %v", err)
	}
	if err2 == nil {
		if rerr := tm.Rollback(t2); rerr != nil {
			t.Fatalf("T2 Rollback failed: %v", rerr)
		}
	} else {
		_ = tm.Rollback(t2)
	}

	res, err := tm.ExecSQL(nil, `SELECT id, tag FROM items`)
	if err != nil {
		t.Fatalf("post-commit SELECT failed: %v", err)
	}
	if len(res.Rows) != 0 {
		t.Fatalf("RESURRECTION BUG: T1 committed DELETE of row 1, T2 rolled back, yet full-scan SELECT returned %d rows: %+v", len(res.Rows), res.Rows)
	}
}

// Probe 2: Secondary-index Snapshot Isolation.
// T1 starts when row 1 has tag='alpha'; T2 updates row 1 to tag='beta' and commits;
// T1 executes SELECT ... WHERE tag = 'alpha' — must still return row 1!
func TestChallengerSecondaryIndexSnapshotIsolation(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()

	if _, err := tm.ExecSQL(nil, `CREATE TABLE items (id INTEGER PRIMARY KEY, tag TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `CREATE INDEX idx_items_tag ON items (tag)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `INSERT INTO items VALUES (1, 'alpha')`); err != nil {
		t.Fatal(err)
	}

	t1, err := tm.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t2, err := tm.Begin()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := tm.ExecSQL(t2, `UPDATE items SET tag = 'beta' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := tm.Commit(t2); err != nil {
		t.Fatal(err)
	}

	// T1 snapshot MUST still see row 1 with tag='alpha' even via secondary index lookup!
	resAlpha, err := tm.ExecSQL(t1, `SELECT id, tag FROM items WHERE tag = 'alpha'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(resAlpha.Rows) != 1 || resAlpha.Rows[0][0].I64 != 1 || resAlpha.Rows[0][1].Str != "alpha" {
		t.Fatalf("SNAPSHOT ISOLATION INDEX BUG: T1 WHERE tag='alpha' expected [(1, 'alpha')], got %+v", resAlpha.Rows)
	}

	// T1 snapshot MUST NOT see tag='beta'
	resBeta, err := tm.ExecSQL(t1, `SELECT id, tag FROM items WHERE tag = 'beta'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(resBeta.Rows) != 0 {
		t.Fatalf("SNAPSHOT ISOLATION INDEX BUG: T1 WHERE tag='beta' expected 0 rows, got %+v", resBeta.Rows)
	}
	_ = tm.Commit(t1)
}

// Helper subprocess entrypoint for deterministic after_table_before_index crash probe.
func TestMVCCHelperCrashAfterTableBeforeIndex(t *testing.T) {
	dir := os.Getenv("MVCC_CHALLENGER_CRASH_DIR")
	if dir == "" {
		return
	}
	tm, err := OpenTxManager(dir, "after_table_before_index")
	if err != nil {
		os.Exit(11)
	}
	// Start an uncommitted loser transaction before the crashing commit
	loser, err := tm.Begin()
	if err != nil {
		os.Exit(12)
	}
	if _, err := tm.ExecSQL(loser, `INSERT INTO items VALUES (2, 'loser_gamma')`); err != nil {
		os.Exit(13)
	}
	winner, err := tm.Begin()
	if err != nil {
		os.Exit(14)
	}
	if _, err := tm.ExecSQL(winner, `UPDATE items SET tag = 'beta' WHERE id = 1`); err != nil {
		os.Exit(15)
	}
	// Commit triggers deterministic os.Exit(99) after flushing primary table, before updating secondary index!
	_ = tm.Commit(winner)
	os.Exit(16)
}

// Probe 3: Crash recovery after --fault-point after_table_before_index & WAL Redo/Undo secondary index consistency.
func TestChallengerCrashAfterTableBeforeIndexRecovery(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `CREATE TABLE items (id INTEGER PRIMARY KEY, tag TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `CREATE INDEX idx_items_tag ON items (tag)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `INSERT INTO items VALUES (1, 'alpha')`); err != nil {
		t.Fatal(err)
	}
	if err := tm.Close(); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestMVCCHelperCrashAfterTableBeforeIndex$")
	cmd.Env = append(os.Environ(), "MVCC_CHALLENGER_CRASH_DIR="+dir)
	out, runErr := cmd.CombinedOutput()
	exitErr, ok := runErr.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 99 {
		t.Fatalf("expected fault-point exit 99, got err=%v out=%s", runErr, string(out))
	}

	// Recover without fault point
	tm2, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatalf("recovery OpenTxManager failed: %v", err)
	}
	defer tm2.Close()

	// Primary table scan
	full, err := tm2.ExecSQL(nil, `SELECT id, tag FROM items ORDER BY id ASC`)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Rows) != 1 || full.Rows[0][0].I64 != 1 || full.Rows[0][1].Str != "beta" {
		t.Fatalf("expected recovered table [(1, beta)], got %+v", full.Rows)
	}

	// Secondary index lookup for new value 'beta'
	byBeta, err := tm2.ExecSQL(nil, `SELECT id, tag FROM items WHERE tag = 'beta'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(byBeta.Rows) != 1 || byBeta.Rows[0][0].I64 != 1 {
		t.Fatalf("index lookup for 'beta' failed after crash recovery: %+v", byBeta.Rows)
	}

	// Secondary index lookup for old value 'alpha' and loser 'loser_gamma'
	byAlpha, err := tm2.ExecSQL(nil, `SELECT id, tag FROM items WHERE tag = 'alpha'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(byAlpha.Rows) != 0 {
		t.Fatalf("expected 0 rows for old tag 'alpha', got %+v", byAlpha.Rows)
	}
	byLoser, err := tm2.ExecSQL(nil, `SELECT id, tag FROM items WHERE tag = 'loser_gamma'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(byLoser.Rows) != 0 {
		t.Fatalf("expected 0 rows for loser tx 'loser_gamma', got %+v", byLoser.Rows)
	}

	// Also inspect the raw secondary index B+Tree directly to verify stale 'alpha' key was actually removed!
	tblMeta, ok := tm2.cat.GetTable("items")
	if !ok {
		t.Fatalf("missing items table meta")
	}
	for _, im := range tblMeta.Indexes {
		if im.Column == "tag" {
			idb, err := tm2.cat.GetOrOpenIndexTree(im)
			if err != nil {
				t.Fatal(err)
			}
			ents, err := idb.Scan(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ents) != 1 {
				t.Fatalf("STALE SECONDARY INDEX ENTRY AFTER RECOVERY: expected exactly 1 entry ('beta') in idx_items_tag B+Tree, found %d entries", len(ents))
			}
		}
	}
}

// Probe 4: Concurrent workers + Vacuum under -race.
func TestChallengerConcurrentTransfersAndVacuumRace(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()

	if _, err := tm.ExecSQL(nil, `CREATE TABLE acct (id INTEGER PRIMARY KEY, bal INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 10; i++ {
		if _, err := tm.ExecSQL(nil, fmt.Sprintf(`INSERT INTO acct VALUES (%d, 100)`, i)); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for step := 0; step < 15; step++ {
				src := (gid+step)%10 + 1
				dst := (gid+step+1)%10 + 1
				tx, err := tm.Begin()
				if err != nil {
					t.Errorf("Begin: %v", err)
					return
				}
				r1, err := tm.ExecSQL(tx, fmt.Sprintf(`SELECT bal FROM acct WHERE id = %d`, src))
				if err != nil || len(r1.Rows) != 1 {
					_ = tm.Rollback(tx)
					continue
				}
				r2, err := tm.ExecSQL(tx, fmt.Sprintf(`SELECT bal FROM acct WHERE id = %d`, dst))
				if err != nil || len(r2.Rows) != 1 {
					_ = tm.Rollback(tx)
					continue
				}
				if _, err := tm.ExecSQL(tx, fmt.Sprintf(`UPDATE acct SET bal = %d WHERE id = %d`, r1.Rows[0][0].I64-1, src)); err != nil {
					_ = tm.Rollback(tx)
					continue
				}
				if _, err := tm.ExecSQL(tx, fmt.Sprintf(`UPDATE acct SET bal = %d WHERE id = %d`, r2.Rows[0][0].I64+1, dst)); err != nil {
					_ = tm.Rollback(tx)
					continue
				}
				_ = tm.Commit(tx)
				if step%5 == 0 {
					tm.Vacuum()
				}
			}
		}(g)
	}
	wg.Wait()

	res, err := tm.ExecSQL(nil, `SELECT SUM(bal) FROM acct`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0].I64 != 1000 {
		t.Fatalf("balance conservation violated: got %+v, want 1000", res.Rows)
	}
}

func TestChallengerARIESRecoveryWithConcurrentFCWRollbackCLR(t *testing.T) {
	dir := t.TempDir()
	tm, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `CREATE TABLE accts (id INT PRIMARY KEY, bal INT)`); err != nil {
		tm.Close()
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(nil, `INSERT INTO accts VALUES (1, 1000), (2, 1000)`); err != nil {
		tm.Close()
		t.Fatal(err)
	}

	// Tx2 starts and speculatively updates row 1 (+10 -> 1010) writing uncommitted recWrite to WAL.
	tx2, err := tm.Begin()
	if err != nil {
		tm.Close()
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(tx2, `UPDATE accts SET bal = 1010 WHERE id = 1`); err != nil {
		tm.Close()
		t.Fatal(err)
	}

	// Tx1 starts, transfers 10 from row 1 (990) to row 2 (1010), and commits first!
	tx1, err := tm.Begin()
	if err != nil {
		tm.Close()
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(tx1, `UPDATE accts SET bal = 990 WHERE id = 1`); err != nil {
		tm.Close()
		t.Fatal(err)
	}
	if _, err := tm.ExecSQL(tx1, `UPDATE accts SET bal = 1010 WHERE id = 2`); err != nil {
		tm.Close()
		t.Fatal(err)
	}
	if err := tm.Commit(tx1); err != nil {
		tm.Close()
		t.Fatal(err)
	}

	// Tx2 hits First-Committer-Wins conflict on Commit -> Rollback appends recCLR(row 1, NewRow=1000) + recAbort!
	if err := tm.Commit(tx2); err == nil {
		tm.Close()
		t.Fatalf("expected Tx2 Commit to fail with FCW conflict")
	}

	// Simulate crash/reopen recovery (closing cleanly or via WAL replay)
	if err := tm.Close(); err != nil {
		t.Fatal(err)
	}

	tmRec, err := OpenTxManager(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer tmRec.Close()

	res, err := tmRec.ExecSQL(nil, `SELECT SUM(bal) FROM accts`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0].I64 != 2000 {
		t.Fatalf("ARIES recovery clobbered committed write via aborted CLR: sum=%+v want=2000", res.Rows)
	}
}
