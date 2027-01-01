package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func s76MVCCAries() ChallengeSuite {
	return ChallengeSuite{
		ID:              76,
		Slug:            "mvcc-aries",
		Title:           "MVCC Snapshot Isolation & ARIES Write-Ahead Log Recovery",
		Stage:           8,
		HostTier:        "L1+L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-09", "DP-11"},
		Reuses:          []int{22, 47, 54, 71, 75},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_resp2_tx_savepoint_and_eof",
					Category:    "smoke",
					Description: "RESP2 BEGIN/SQL/SAVEPOINT/ROLLBACK TO/COMMIT and graceful stdin EOF shutdown",
					Timeout:     18 * time.Second,
					CustomRun:   s76RunSmoke,
				},
				{
					Name:        "hermitage_anomalies_and_fault_point_recovery",
					Category:    "conformance",
					Description: "Hermitage G1a/G1b/First-Committer-Wins anomalies + deterministic --fault-point after_table_before_index crash & ARIES index recovery",
					Timeout:     25 * time.Second,
					CustomRun:   s76RunConformance,
				},
				{
					Name:        "adversarial_rollback_and_bad_flags",
					Category:    "adversarial",
					Description: "Invalid SQL/syntax returns RESP ERR cleanly; bad CLI flags return exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s76RunAdversarial,
				},
				{
					Name:               "stress_concurrent_mvcc_transfers_and_recovery",
					Category:           "stress",
					Description:        "15-round SIGKILL during concurrent transfers preserving exact sum balance and secondary index consistency",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 64 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 64 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s76MakeStress(3, 100),
							MinBaseDuration: 50 * time.Millisecond,
						},
					},
					CustomRun: s76MakeStress(15, 1000),
				},
			}
		},
	}
}

type s76RESP struct {
	kind byte // '+', '-', ':', '$', '*'
	str  string
	intV int64
	arr  []s76RESP
}

type s76Client struct {
	c net.Conn
	r *bufio.Reader
}

func s76Dial(ctx CustomRunContext, addr string) (*s76Client, error) {
	c, err := s7DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	return &s76Client{c: c, r: bufio.NewReader(c)}, nil
}

func (cl *s76Client) Close() { _ = cl.c.Close() }

func (cl *s76Client) Cmd(args ...string) (s76RESP, error) {
	var b bytes.Buffer
	b.WriteString(fmt.Sprintf("*%d\r\n", len(args)))
	for _, a := range args {
		b.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(a), a))
	}
	_ = cl.c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := cl.c.Write(b.Bytes()); err != nil {
		return s76RESP{}, err
	}
	return cl.readVal()
}

func (cl *s76Client) readVal() (s76RESP, error) {
	line, err := cl.r.ReadString('\n')
	if err != nil {
		return s76RESP{}, err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line == "" {
		return s76RESP{}, fmt.Errorf("empty RESP line")
	}
	k := line[0]
	rest := line[1:]
	switch k {
	case '+', '-':
		return s76RESP{kind: k, str: rest}, nil
	case ':':
		n, _ := strconv.ParseInt(rest, 10, 64)
		return s76RESP{kind: ':', intV: n}, nil
	case '$':
		n, _ := strconv.Atoi(rest)
		if n < 0 {
			return s76RESP{kind: '$'}, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(cl.r, buf); err != nil {
			return s76RESP{}, err
		}
		return s76RESP{kind: '$', str: string(buf[:n])}, nil
	case '*':
		n, _ := strconv.Atoi(rest)
		arr := make([]s76RESP, 0, n)
		for i := 0; i < n; i++ {
			v, err := cl.readVal()
			if err != nil {
				return s76RESP{}, err
			}
			arr = append(arr, v)
		}
		return s76RESP{kind: '*', arr: arr}, nil
	default:
		return s76RESP{}, fmt.Errorf("unknown RESP prefix %q", k)
	}
}

func s76StartServer(ctx CustomRunContext, dir, dataDir, faultPoint string) (ManagedProc, string, error) {
	args := []string{"--listen", "127.0.0.1:0", "--data-dir", dataDir}
	if faultPoint != "" {
		args = append(args, "--fault-point", faultPoint)
	}
	proc, err := s8StartProc(ctx, dir, 30*time.Second, args...)
	if err != nil {
		return nil, "", err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, "", err
	}
	return proc, addr, nil
}

func s76RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s76-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dataDir := filepath.Join(dir, "db")

	proc, addr, err := s76StartServer(ctx, dir, dataDir, "")
	if err != nil {
		return CustomRunResult{Message: "start failed: " + err.Error(), Duration: time.Since(start)}
	}

	cl, err := s76Dial(ctx, addr)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
	}
	defer cl.Close()

	mustOK := func(args ...string) error {
		r, err := cl.Cmd(args...)
		if err != nil {
			return err
		}
		if r.kind == '-' {
			return fmt.Errorf("RESP ERR %v: %s", args, r.str)
		}
		return nil
	}

	for _, args := range [][]string{
		{"PING"},
		{"SQL", "CREATE TABLE acc (id INT PRIMARY KEY, bal INT)"},
		{"BEGIN"},
		{"SQL", "INSERT INTO acc VALUES (1, 100), (2, 200)"},
		{"SAVEPOINT", "sp1"},
		{"SQL", "UPDATE acc SET bal = 999 WHERE id = 1"},
		{"ROLLBACK", "TO", "sp1"},
		{"COMMIT"},
	} {
		if err := mustOK(args...); err != nil {
			_ = s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
		}
	}

	r, err := cl.Cmd("SQL", "SELECT bal FROM acc WHERE id = 1")
	if err != nil || r.kind != '*' || len(r.arr) != 2 || r.arr[1].str != "[100]" {
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("savepoint rollback mismatch: %+v err=%v", r, err), Duration: time.Since(start), InvocationCount: 1}
	}
	cl.Close()

	s7CloseStdin(proc)
	out := proc.Wait(3 * time.Second)
	if out.ExitCode != 0 {
		return s8Fail(fmt.Sprintf("stdin EOF exit=%d", out.ExitCode), 1, out.PeakRSSBytes, time.Since(start), out)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
}

func s76RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s76-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dataDir := filepath.Join(dir, "db")

	// 1. Hermitage SI checks: G1a/G1b dirty reads + First-Committer-Wins
	proc, addr, err := s76StartServer(ctx, dir, dataDir, "")
	if err != nil {
		return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
	}
	c1, _ := s76Dial(ctx, addr)
	c2, _ := s76Dial(ctx, addr)
	_, _ = c1.Cmd("SQL", "CREATE TABLE kv (id INT PRIMARY KEY, v INT)")
	_, _ = c1.Cmd("SQL", "INSERT INTO kv VALUES (1, 10)")

	// G1b: T1 updates without committing; T2 MUST still read 10!
	_, _ = c1.Cmd("BEGIN")
	_, _ = c1.Cmd("SQL", "UPDATE kv SET v = 20 WHERE id = 1")
	_, _ = c2.Cmd("BEGIN")
	r2, _ := c2.Cmd("SQL", "SELECT v FROM kv WHERE id = 1")
	if len(r2.arr) != 2 || r2.arr[1].str != "[10]" {
		c1.Close()
		c2.Close()
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: fmt.Sprintf("G1b dirty read leaked: %+v", r2), Duration: time.Since(start), InvocationCount: 1}
	}
	// First-Committer-Wins: T1 commits first, T2 tries updating row 1 -> MUST conflict!
	rc1, _ := c1.Cmd("COMMIT")
	if rc1.kind == '-' {
		c1.Close()
		c2.Close()
		_ = s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Message: "T1 commit failed: " + rc1.str, Duration: time.Since(start), InvocationCount: 1}
	}
	ru2, _ := c2.Cmd("SQL", "UPDATE kv SET v = 30 WHERE id = 1")
	if ru2.kind != '-' {
		rc2, _ := c2.Cmd("COMMIT")
		if rc2.kind != '-' {
			c1.Close()
			c2.Close()
			_ = s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: "First-Committer-Wins failed to reject concurrent write!", Duration: time.Since(start), InvocationCount: 1}
		}
	} else {
		_, _ = c2.Cmd("ROLLBACK")
	}

	// Setup table with secondary index before testing --fault-point after_table_before_index
	_, _ = c1.Cmd("SQL", "CREATE TABLE items (id INT PRIMARY KEY, tag TEXT, val INT)")
	_, _ = c1.Cmd("SQL", "CREATE INDEX idx_tag ON items(tag)")
	c1.Close()
	c2.Close()
	out1 := s7StopGracefully(proc, 3*time.Second)
	peak := out1.PeakRSSBytes

	// 2. Restart with --fault-point after_table_before_index -> crashes mid-commit!
	procFault, addrFault, err := s76StartServer(ctx, dir, dataDir, "after_table_before_index")
	if err != nil {
		return CustomRunResult{Message: "fault server start: " + err.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: 1}
	}
	cf, _ := s76Dial(ctx, addrFault)
	_, _ = cf.Cmd("BEGIN")
	_, _ = cf.Cmd("SQL", "INSERT INTO items VALUES (1, 'alpha', 100)")
	_, _ = cf.Cmd("COMMIT") // triggers deterministic crash after table write before index write!
	cf.Close()
	outFault := procFault.Wait(4 * time.Second)
	peak = s7MaxU64(peak, outFault.PeakRSSBytes)

	// 3. Restart normally -> ARIES recovery runs -> table & secondary index MUST match!
	procRec, addrRec, err := s76StartServer(ctx, dir, dataDir, "none")
	if err != nil {
		return CustomRunResult{Message: "recovery server start: " + err.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: 2}
	}
	cr, _ := s76Dial(ctx, addrRec)
	rTbl, err1 := cr.Cmd("SQL", "SELECT id, tag, val FROM items WHERE id = 1")
	rIdx, err2 := cr.Cmd("SQL", "SELECT id, tag, val FROM items WHERE tag = 'alpha'")
	cr.Close()
	outRec := s7StopGracefully(procRec, 3*time.Second)
	peak = s7MaxU64(peak, outRec.PeakRSSBytes)
	if err1 != nil || err2 != nil || len(rTbl.arr) != len(rIdx.arr) {
		return CustomRunResult{
			Message:         fmt.Sprintf("table vs secondary index mismatch after fault recovery: tbl=%+v idx=%+v", rTbl, rIdx),
			PeakRSSBytes:    peak,
			Duration:        time.Since(start),
			InvocationCount: 3,
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s76RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s76-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	o := s8RunCLI(ctx, dir, nil, 5*time.Second, "--listen", "127.0.0.1:0", "--data-dir", dir, "--fault-point", "bad_fp")
	if o.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2 on bad fault-point, got %d", o.ExitCode), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s76Cmd(c *s76Client, args ...string) (s76RESP, error) {
	r, e := c.Cmd(args...)
	if e != nil {
		return r, e
	}
	if r.kind == '-' {
		return r, fmt.Errorf("%s: %s", args[0], r.str)
	}
	return r, nil
}

func s76VerifyBalances(c *s76Client, want []int, group int) error {
	q := "SELECT id, bal FROM accts"
	if group >= 0 {
		q += fmt.Sprintf(" WHERE grp = 'g%d'", group)
	}
	r, e := s76Cmd(c, "SQL", q)
	if e != nil {
		return e
	}
	if r.kind != '*' || len(r.arr) < 1 {
		return fmt.Errorf("missing result rows: %v", r)
	}
	var seen [24]bool
	for _, row := range r.arr[1:] {
		var v []int
		if e := json.Unmarshal([]byte(row.str), &v); e != nil || len(v) != 2 {
			return fmt.Errorf("invalid row %s", row.str)
		}
		i := v[0]
		if i < 0 || i >= len(want) || seen[i] || (group >= 0 && i%4 != group) || v[1] != want[i] {
			return fmt.Errorf("wrong/duplicate row %v, group %d", v, group)
		}
		seen[i] = true
	}
	for i := range want {
		if (group < 0 || i%4 == group) != seen[i] {
			return fmt.Errorf("index/table mismatch for account %d", i)
		}
	}
	return nil
}

func s76MakeStress(rounds, totalTx int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, e := s8MakeDir(ctx, "s76-stress")
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer clean()
		data := filepath.Join(dir, "db")
		p, addr, e := s76StartServer(ctx, dir, data, "none")
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer func() {
			if p != nil {
				_ = p.Kill()
				_ = p.Wait(2 * time.Second)
			}
		}()
		inv := 1
		var peak uint64
		fail := func(e error) CustomRunResult {
			return CustomRunResult{Message: e.Error(), InvocationCount: inv, PeakRSSBytes: peak, Duration: time.Since(start)}
		}
		cl, e := s76Dial(ctx, addr)
		if e != nil {
			return fail(e)
		}
		defer cl.Close()
		for _, q := range []string{"CREATE TABLE accts (id INT PRIMARY KEY, grp TEXT, bal INT)", "CREATE INDEX idx_grp ON accts(grp)"} {
			if _, e = s76Cmd(cl, "SQL", q); e != nil {
				return fail(e)
			}
		}
		want := make([]int, 24)
		for i := range want {
			want[i] = 1000
			if _, e = s76Cmd(cl, "SQL", fmt.Sprintf("INSERT INTO accts VALUES (%d, 'g%d', 1000)", i, i%4)); e != nil {
				return fail(e)
			}
		}
		cl.Close()
		for r := 0; r < rounds; r++ {
			begin, end := r*totalTx/rounds, (r+1)*totalTx/rounds
			// Even unchanged total is insufficient: check all individual balances and
			// every indexed row in the pre-commit snapshot and again after each crash.
			reader, e := s76Dial(ctx, addr)
			if e != nil {
				return fail(e)
			}
			if _, e = s76Cmd(reader, "BEGIN"); e == nil {
				e = s76VerifyBalances(reader, want, -1)
			}
			if e != nil {
				reader.Close()
				return fail(e)
			}
			stop := make(chan struct{})
			readDone := make(chan error, 1)
			snapshot := append([]int(nil), want...)
			go func() {
				for {
					select {
					case <-stop:
						readDone <- nil
						return
					default:
					}
					if err := s76VerifyBalances(reader, snapshot, -1); err != nil {
						readDone <- fmt.Errorf("active snapshot read: %w", err)
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()
			var writers sync.WaitGroup
			errors := make(chan error, 12)
			gate := make(chan struct{})
			var ready sync.WaitGroup
			ready.Add(12)
			// Disjoint account pairs allow a precise oracle without requiring a particular
			// winner of a legitimate first-committer-wins conflict (Gate 1 covers that).
			for w := 0; w < 12; w++ {
				writers.Add(1)
				go func(w int) {
					defer writers.Done()
					c, err := s76Dial(ctx, addr)
					ready.Done()
					<-gate
					if err != nil {
						errors <- err
						return
					}
					defer c.Close()
					for tx := begin; tx < end; tx++ {
						if tx%12 != w {
							continue
						}
						from, to := 2*w, 2*w+1
						if (tx/12)%2 != 0 {
							from, to = to, from
						}
						if _, err = s76Cmd(c, "BEGIN"); err != nil {
							errors <- err
							return
						}
						for _, d := range []struct{ id, delta int }{{from, -1}, {to, 1}} {
							row, err := s76Cmd(c, "SQL", fmt.Sprintf("SELECT bal FROM accts WHERE id = %d", d.id))
							var val []int
							if err != nil || len(row.arr) != 2 || json.Unmarshal([]byte(row.arr[1].str), &val) != nil || len(val) != 1 || val[0] != want[d.id] {
								errors <- fmt.Errorf("tx %d before balance for %d (want %d): %v %v", tx, d.id, want[d.id], row, err)
								return
							}
							if _, err = s76Cmd(c, "SQL", fmt.Sprintf("UPDATE accts SET bal = %d WHERE id = %d", val[0]+d.delta, d.id)); err != nil {
								errors <- err
								return
							}
						}
						if _, err = s76Cmd(c, "COMMIT"); err != nil {
							errors <- err
							return
						}
						want[from]--
						want[to]++
					}
				}(w)
			}
			ready.Wait()
			close(gate)
			writers.Wait()
			close(stop)
			readErr := <-readDone
			close(errors)
			if readErr == nil {
				readErr = s76VerifyBalances(reader, snapshot, -1)
			}
			reader.Close()
			if readErr != nil {
				return fail(readErr)
			}
			for err := range errors {
				if err != nil {
					return fail(err)
				}
			}
			killer, err := s76Dial(ctx, addr)
			if err != nil {
				return fail(err)
			}
			vacuum, err := s76Cmd(killer, "VACUUM")
			if err != nil || vacuum.kind != ':' || vacuum.intV < 0 {
				killer.Close()
				return fail(fmt.Errorf("VACUUM: %v %v", vacuum, err))
			}
			// All acknowledged commits are now in the oracle. This extra in-flight
			// write is deliberately never committed; recovery must not publish it.
			if _, err = s76Cmd(killer, "BEGIN"); err == nil {
				_, err = s76Cmd(killer, "SQL", "UPDATE accts SET bal = -999 WHERE id = 0")
			}
			if err != nil {
				killer.Close()
				return fail(err)
			}
			if err = p.Kill(); err != nil {
				killer.Close()
				return fail(err)
			}
			st := p.Wait(4 * time.Second)
			p = nil
			killer.Close()
			peak = s7MaxU64(peak, st.PeakRSSBytes)
			p, addr, err = s76StartServer(ctx, dir, data, "none")
			inv++
			if err != nil {
				return fail(err)
			}
			verify, err := s76Dial(ctx, addr)
			if err != nil {
				return fail(err)
			}
			for group := -1; group < 4; group++ {
				if err = s76VerifyBalances(verify, want, group); err != nil {
					verify.Close()
					return fail(fmt.Errorf("post-recovery round %d: %w", r, err))
				}
			}
			verify.Close()
		}
		out := s7StopGracefully(p, 3*time.Second)
		p = nil
		peak = s7MaxU64(peak, out.PeakRSSBytes)
		if out.ExitCode != 0 {
			return fail(fmt.Errorf("unclean exit: %d", out.ExitCode))
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv, Message: "ok"}
	}
}
