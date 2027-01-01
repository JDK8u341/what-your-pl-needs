package suites

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s75MiniSQL() ChallengeSuite {
	return ChallengeSuite{
		ID:              75,
		Slug:            "minisql",
		Title:           "SQL Parser, Volcano Query Planner & Hash/Index Join Engine",
		Stage:           8,
		HostTier:        "L1+L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-03", "DP-04", "DP-12", "DP-15"},
		Reuses:          []int{5, 6, 8, 11, 19, 34, 71},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_ddl_dml_join_groupby_persist",
					Category:    "smoke",
					Description: "CREATE TABLE, INSERT, JOIN, GROUP BY, ORDER BY, and reopen persistence",
					Timeout:     15 * time.Second,
					CustomRun:   s75RunSmoke,
				},
				{
					Name:        "three_valued_null_logic_and_explain",
					Category:    "conformance",
					Description: "SQL 3-valued NULL logic, LEFT JOIN ON vs WHERE, CREATE INDEX, and EXPLAIN IndexScan/HashJoin verification",
					Timeout:     25 * time.Second,
					CustomRun:   s75RunConformance,
				},
				{
					Name:        "sqllogictest_core_300_queries",
					Category:    "conformance",
					Description: "300 deterministic SLT queries with independent expected result lines",
					Timeout:     25 * time.Second,
					CustomRun:   s75RunSLT,
				},
				{
					Name:        "pk_violation_syntax_error_and_bad_flags",
					Category:    "adversarial",
					Description: "Duplicate primary key and invalid SQL exit 1; invalid flags exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s75RunAdversarial,
				},
				{
					Name:               "stress_20k_x_20k_hash_join",
					Category:           "stress",
					Description:        "2,000x2,000 vs 20,000x20,000 Hash/Index Join verifying O(N+M) scaling and EXPLAIN non-NestedLoop plan",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 64 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 64 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s75MakeStress(2000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s75MakeStress(20000),
				},
			}
		},
	}
}

func s75RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s75-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "sqldb")

	sql1 := `
CREATE TABLE users (id INT PRIMARY KEY, name TEXT, dept INT);
CREATE TABLE orders (oid INT PRIMARY KEY, uid INT, amount INT);
INSERT INTO users VALUES (1, 'Alice', 10), (2, 'Bob', 10), (3, 'Cara', 20);
INSERT INTO orders VALUES (100, 1, 50), (101, 1, 25), (102, 2, 100);
`
	o1 := s8RunCLI(ctx, dir, []byte(sql1), 10*time.Second, "exec", "--db", dbDir, "--format", "slt")
	if o1.ExitCode != 0 {
		return s8Fail("smoke setup failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	q := `SELECT u.name, SUM(o.amount) AS total FROM users u JOIN orders o ON u.id = o.uid GROUP BY u.name ORDER BY total DESC;`
	o2 := s8RunCLI(ctx, dir, []byte(q), 10*time.Second, "exec", "--db", dbDir, "--format", "slt")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s8Fail("smoke query failed", 2, peak, time.Since(start), o2)
	}
	want := "Bob\t100\nAlice\t75\n"
	if strings.ReplaceAll(string(o2.Stdout), "\r\n", "\n") != want {
		return s8Fail(fmt.Sprintf("smoke mismatch:\ngot:\n%s\nwant:\n%s", string(o2.Stdout), want), 2, peak, time.Since(start), o2)
	}
	o3 := s8RunCLI(ctx, dir, []byte("CREATE INDEX users_dept ON users(dept); UPDATE users SET name='Alicia' WHERE id=1; DELETE FROM users WHERE id=3;"), ctx.Timeout, "exec", "--db", dbDir, "--format", "slt")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 0 {
		return s8Fail("UPDATE/DELETE/INDEX failed", 3, peak, time.Since(start), o3)
	}
	o4 := s8RunCLI(ctx, dir, []byte("SELECT id,name FROM users WHERE dept=10 ORDER BY id;"), ctx.Timeout, "exec", "--db", dbDir, "--format", "slt")
	peak = s7MaxU64(peak, o4.PeakRSSBytes)
	if o4.ExitCode != 0 || strings.ReplaceAll(string(o4.Stdout), "\r\n", "\n") != "1\tAlicia\n2\tBob\n" {
		return s8Fail("persistent CRUD result mismatch", 4, peak, time.Since(start), o4)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s75RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s75-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "sqldb")

	sqlNull := `
CREATE TABLE t (id INT PRIMARY KEY, v INT);
INSERT INTO t VALUES (1, 10), (2, NULL), (3, 20);
CREATE INDEX idx_v ON t(v);
SELECT id FROM t WHERE v = NULL;
SELECT id FROM t WHERE v != 10;
SELECT id FROM t WHERE v IS NULL;
SELECT id FROM t WHERE NOT (v = 10);
`
	o1 := s8RunCLI(ctx, dir, []byte(sqlNull), 10*time.Second, "exec", "--db", dbDir, "--format", "slt")
	if o1.ExitCode != 0 {
		return s8Fail("NULL logic exec failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	// v=NULL -> empty; v!=10 -> 3; v IS NULL -> 2; NOT(v=10) -> 3
	want := "3\n2\n3\n"
	if strings.ReplaceAll(string(o1.Stdout), "\r\n", "\n") != want {
		return s8Fail(fmt.Sprintf("3-valued NULL mismatch:\ngot:\n%q\nwant:\n%q", string(o1.Stdout), want), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	// LEFT JOIN ON vs WHERE semantics
	sqlLJ := `
CREATE TABLE a (id INT PRIMARY KEY, k INT);
CREATE TABLE b (id INT PRIMARY KEY, k INT, tag TEXT);
INSERT INTO a VALUES (1, 10), (2, 20);
INSERT INTO b VALUES (100, 10, 'yes');
SELECT a.id, b.tag FROM a LEFT JOIN b ON a.k = b.k ORDER BY a.id ASC;
SELECT a.id, b.tag FROM a LEFT JOIN b ON a.k = b.k WHERE b.tag = 'yes' ORDER BY a.id ASC;
SELECT COUNT(*), COUNT(v) FROM t;
SELECT id, COALESCE(v, 99) FROM t WHERE id = 2;
`
	o2 := s8RunCLI(ctx, dir, []byte(sqlLJ), 10*time.Second, "exec", "--db", dbDir, "--format", "slt")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s8Fail("LEFT JOIN exec failed", 2, peak, time.Since(start), o2)
	}
	if string(bytes.ReplaceAll(o2.Stdout, []byte("\r\n"), []byte("\n"))) != "1\tyes\n2\tNULL\n1\tyes\n3\t2\n2\t99\n" {
		return s8Fail("LEFT JOIN missing NULL-padded row: "+string(o2.Stdout), 2, peak, time.Since(start), o2)
	}

	// EXPLAIN IndexScan & HashJoin
	oe1 := s8RunCLI(ctx, dir, nil, 10*time.Second, "explain", "--db", dbDir, "--sql", "SELECT id FROM t WHERE v = 10")
	peak = s7MaxU64(peak, oe1.PeakRSSBytes)
	if oe1.ExitCode != 0 || !strings.Contains(string(oe1.Stdout), "IndexScan") {
		return s8Fail("expected IndexScan in EXPLAIN, got: "+string(oe1.Stdout), 3, peak, time.Since(start), oe1)
	}
	oe2 := s8RunCLI(ctx, dir, nil, 10*time.Second, "explain", "--db", dbDir, "--sql", "SELECT a.id, b.id FROM a JOIN b ON a.k = b.k")
	peak = s7MaxU64(peak, oe2.PeakRSSBytes)
	if oe2.ExitCode != 0 || !s75EfficientPlan(string(oe2.Stdout)) {
		return s8Fail("expected hash or indexed join in EXPLAIN, got: "+string(oe2.Stdout), 4, peak, time.Since(start), oe2)
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s75RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s75-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "sqldb")

	o1 := s8RunCLI(ctx, dir, []byte("CREATE TABLE u (id INT PRIMARY KEY); INSERT INTO u VALUES (1), (1);"), 10*time.Second, "exec", "--db", dbDir)
	if o1.ExitCode != 1 || len(bytes.TrimSpace(o1.Stderr)) == 0 {
		return s8Fail("expected duplicate PK error", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s8RunCLI(ctx, dir, []byte("SELECT FROM WHERE;"), 5*time.Second, "exec", "--db", dbDir)
	if o2.ExitCode != 1 || len(bytes.TrimSpace(o2.Stderr)) == 0 {
		return s8Fail("expected syntax error", 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), time.Since(start), o2)
	}
	o3 := s8RunCLI(ctx, dir, nil, 5*time.Second, "exec", "--db", dbDir, "--format", "xml")
	if o3.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", o3.ExitCode), 3, o2.PeakRSSBytes, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), InvocationCount: 3}
}

func s75MakeStress(nRows int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s75-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dbDir := filepath.Join(dir, "sqldb")

		sqlPath := filepath.Join(dir, "load.sql")
		var buf bytes.Buffer
		buf.WriteString("CREATE TABLE left_t (id INT PRIMARY KEY, k INT, val INT);\n")
		buf.WriteString("CREATE TABLE right_t (id INT PRIMARY KEY, k INT, val INT);\n")
		for base := 0; base < nRows; base += 200 {
			buf.WriteString("INSERT INTO left_t VALUES ")
			end := base + 200
			if end > nRows {
				end = nRows
			}
			for i := base; i < end; i++ {
				if i > base {
					buf.WriteByte(',')
				}
				buf.WriteString(fmt.Sprintf("(%d,%d,%d)", i, i, i%10))
			}
			buf.WriteString(";\nINSERT INTO right_t VALUES ")
			for i := base; i < end; i++ {
				if i > base {
					buf.WriteByte(',')
				}
				buf.WriteString(fmt.Sprintf("(%d,%d,%d)", i, (i*7)%(nRows/2), i%5))
			}
			buf.WriteString(";\n")
		}
		buf.WriteString("CREATE INDEX right_k ON right_t(k);\n")
		_ = s8WriteFile(sqlPath, buf.Bytes())

		o1 := s8RunCLI(ctx, dir, nil, 35*time.Second, "exec", "--db", dbDir, "--file", sqlPath)
		if o1.ExitCode != 0 {
			return s8Fail("stress load failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
		}
		joinSQL := "SELECT l.id, SUM(r.val) FROM left_t l JOIN right_t r ON l.k = r.k GROUP BY l.id;"
		oe := s8RunCLI(ctx, dir, nil, 10*time.Second, "explain", "--db", dbDir, "--sql", joinSQL)
		peak := s7MaxU64(o1.PeakRSSBytes, oe.PeakRSSBytes)
		if oe.ExitCode != 0 || !s75EfficientPlan(string(oe.Stdout)) {
			return s8Fail("expected hash/indexed equijoin plan, got: "+string(oe.Stdout), 2, peak, time.Since(start), oe)
		}
		o2 := s8RunCLI(ctx, dir, []byte(joinSQL), 30*time.Second, "exec", "--db", dbDir, "--format", "slt")
		peak = s7MaxU64(peak, o2.PeakRSSBytes)
		if o2.ExitCode != 0 {
			return s8Fail("stress join exec failed", 3, peak, time.Since(start), o2)
		}
		if err := s75CheckGroups(o2.Stdout, nRows); err != nil {
			return s8Fail(err.Error(), 3, peak, time.Since(start), o2)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
	}
}

func s75EfficientPlan(s string) bool {
	return strings.Contains(s, "HashJoin") || strings.Contains(s, "IndexJoin") || strings.Contains(s, "IndexScan")
}
func s75CheckGroups(stdout []byte, n int) error {
	remaining := make(map[string]bool, n/2)
	sums := make([]int, n/2)
	for i := 0; i < n; i++ {
		sums[(i*7)%(n/2)] += i % 5
	}
	for k, sum := range sums {
		remaining[fmt.Sprintf("%d\t%d", k, sum)] = true
	}
	for _, line := range strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(stdout), "\r\n", "\n"), "\n"), "\n") {
		if !remaining[line] {
			return fmt.Errorf("unexpected or duplicate grouped row %q", line)
		}
		delete(remaining, line)
	}
	if len(remaining) != 0 {
		return fmt.Errorf("missing %d grouped rows", len(remaining))
	}
	return nil
}

// Generate a compact SLT-style corpus. The typed fixture values below are also
// used to compute result lines independently of any SQL execution engine.
func s75SLTCorpus() (string, string) {
	var sql, want strings.Builder
	sql.WriteString("CREATE TABLE x (id INT PRIMARY KEY, k INT, v INT); CREATE TABLE y (id INT PRIMARY KEY, k INT, val INT); CREATE TABLE z (id INT PRIMARY KEY, k INT, v INT);\n")
	for i := 1; i <= 6; i++ {
		v := fmt.Sprint(i * 10)
		if i == 4 {
			v = "NULL"
		}
		fmt.Fprintf(&sql, "INSERT INTO x VALUES (%d,%d,%s); INSERT INTO z VALUES (%d,%d,%s);\n", i, (i-1)%3, v, i, (i-1)%3, v)
	}
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&sql, "INSERT INTO y VALUES (%d,%d,%d);\n", i, (i-1)%2, 10+i)
	}
	sql.WriteString("CREATE INDEX x_k ON x(k);\n")
	value := func(i int) string {
		if i == 4 {
			return "NULL"
		}
		return fmt.Sprint(i * 10)
	}
	// 30 parameterized blocks of 10 SELECT statements (not 300 repeated constants).
	for round := 0; round < 30; round++ {
		k, id, threshold := round%3, round%6+1, round%25+1
		fmt.Fprintf(&sql, "SELECT id,v FROM x WHERE id >= %d ORDER BY id;\n", id)
		for i := id; i <= 6; i++ {
			fmt.Fprintf(&want, "%d\t%s\n", i, value(i))
		}
		fmt.Fprintf(&sql, "SELECT x.id,y.val FROM x JOIN y ON x.k=y.k WHERE x.id >= %d ORDER BY x.id,y.id;\n", id)
		for i := id; i <= 6; i++ {
			for j := 1; j <= 4; j++ {
				if (i-1)%3 == (j-1)%2 {
					fmt.Fprintf(&want, "%d\t%d\n", i, j+10)
				}
			}
		}
		fmt.Fprintf(&sql, "SELECT k,SUM(val) FROM y GROUP BY k HAVING SUM(val) >= %d ORDER BY k;\n", threshold)
		if 24 >= threshold {
			want.WriteString("0\t24\n")
		}
		if 26 >= threshold {
			want.WriteString("1\t26\n")
		}
		fmt.Fprintf(&sql, "SELECT DISTINCT k FROM x WHERE k >= %d ORDER BY k;\n", k)
		for j := k; j < 3; j++ {
			fmt.Fprintln(&want, j)
		}
		fmt.Fprintf(&sql, "SELECT id FROM x WHERE k IN (SELECT k FROM y WHERE id <= %d) ORDER BY id;\n", round%4+1)
		for j := 1; j <= 6; j++ {
			if (j-1)%3 == 0 || ((j-1)%3 == 1 && round%4+1 >= 2) {
				fmt.Fprintln(&want, j)
			}
		}
		fmt.Fprintf(&sql, "SELECT id FROM x WHERE EXISTS (SELECT id FROM y WHERE val > %d) AND id = %d;\n", 10+round%5, id)
		if 14 > 10+round%5 {
			fmt.Fprintln(&want, id)
		}
		fmt.Fprintf(&sql, "SELECT id,CASE WHEN v >= %d THEN 'high' ELSE 'low' END FROM x ORDER BY id;\n", 10+round)
		for j := 1; j <= 6; j++ {
			label := "low"
			if j != 4 && j*10 >= 10+round {
				label = "high"
			}
			fmt.Fprintf(&want, "%d\t%s\n", j, label)
		}
		// Both the indexed and unindexed relation must return identical rows.
		for _, table := range []string{"x", "z"} {
			fmt.Fprintf(&sql, "SELECT id,v FROM %s WHERE k = %d ORDER BY id;\n", table, k)
			for j := 1; j <= 6; j++ {
				if (j-1)%3 == k {
					fmt.Fprintf(&want, "%d\t%s\n", j, value(j))
				}
			}
		}
		fmt.Fprintf(&sql, "SELECT x.id,y.val FROM x LEFT JOIN y ON x.k=y.k AND y.val >= %d WHERE x.id=%d ORDER BY y.id;\n", 11+round%5, id)
		m := 0
		for j := 1; j <= 4; j++ {
			if (id-1)%3 == (j-1)%2 && j+10 >= 11+round%5 {
				fmt.Fprintf(&want, "%d\t%d\n", id, j+10)
				m++
			}
		}
		if m == 0 {
			fmt.Fprintf(&want, "%d\tNULL\n", id)
		}
	}
	sql.WriteString("SELECT id FROM x ORDER BY v DESC,id ASC;\n")
	want.WriteString("6\n5\n3\n2\n1\n4\n")
	return sql.String(), want.String()
}

func s75RunSLT(ctx CustomRunContext) CustomRunResult {
	dir, clean, err := s8MakeDir(ctx, "s75-slt")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	sql, want := s75SLTCorpus()
	o := s8RunCLI(ctx, dir, []byte(sql), ctx.Timeout, "exec", "--db", filepath.Join(dir, "db"), "--format", "slt")
	actual := strings.ReplaceAll(string(o.Stdout), "\r\n", "\n")
	if o.ExitCode != 0 || actual != want {
		a, b := strings.Split(actual, "\n"), strings.Split(want, "\n")
		for i := 0; i < len(a) && i < len(b); i++ {
			if a[i] != b[i] {
				return s8Fail(fmt.Sprintf("SLT line %d: got %q, want %q", i+1, a[i], b[i]), 1, o.PeakRSSBytes, o.Duration, o)
			}
		}
		return s8Fail(fmt.Sprintf("SLT result mismatch: exit %d, %d actual lines vs %d expected", o.ExitCode, len(a)-1, len(b)-1), 1, o.PeakRSSBytes, o.Duration, o)
	}
	return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}
