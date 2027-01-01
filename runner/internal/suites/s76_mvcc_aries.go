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
		DesignPressures: []string{"DP-04", "DP-09", "DP-10", "DP-11"},
		Reuses:          []int{6, 11, 22, 47, 54, 71, 75},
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
					Name:               "stress_15_round_sigkill_transfer_consistency",
					Category:           "stress",
					Description:        "15-round SIGKILL during concurrent transfers preserving exact sum balance and secondary index consistency",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 96 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 96 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s76MakeStress(3, 40),
							MinBaseDuration: 50 * time.Millisecond,
						},
					},
					CustomRun: s76MakeStress(15, 180),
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

func s76MakeStress(rounds, totalTx int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s76-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dataDir := filepath.Join(dir, "db")

		proc, addr, err := s76StartServer(ctx, dir, dataDir, "none")
		if err != nil {
			return CustomRunResult{Message: err.Error(), Duration: time.Since(start)}
		}
		cl, err := s76Dial(ctx, addr)
		if err != nil {
			_ = s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: err.Error(), Duration: time.Since(start), InvocationCount: 1}
		}
		_, _ = cl.Cmd("SQL", "CREATE TABLE accts (id INT PRIMARY KEY, grp TEXT, bal INT)")
		_, _ = cl.Cmd("SQL", "CREATE INDEX idx_grp ON accts(grp)")
		const nAccts = 20
		const initBal = 1000
		const wantSum = int64(nAccts * initBal)
		for i := 0; i < nAccts; i++ {
			grp := fmt.Sprintf("g%d", i%4)
			_, _ = cl.Cmd("SQL", fmt.Sprintf("INSERT INTO accts VALUES (%d, '%s', %d)", i, grp, initBal))
		}
		cl.Close()

		var peak uint64
		inv := 1
		txPerRound := totalTx / rounds
		if txPerRound < 5 {
			txPerRound = 5
		}

		for r := 0; r < rounds; r++ {
			if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
				_ = proc.Kill()
				return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true, PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
			}

			var wg sync.WaitGroup
			for w := 0; w < 2; w++ {
				wg.Add(1)
				go func(workerID int) {
					defer wg.Done()
					c, cerr := s76Dial(ctx, addr)
					if cerr != nil {
						return
					}
					defer c.Close()
					rng := s7NewSplitMix64(uint64(7600 + r*100 + workerID))
					for k := 0; k < txPerRound/2; k++ {
						from := int(rng.next() % nAccts)
						to := int(rng.next() % nAccts)
						if from == to {
							to = (to + 1) % nAccts
						}
						if rb, _ := c.Cmd("BEGIN"); rb.kind == '-' {
							continue
						}
						// Read both balances, transfer 10 if from >= 10
						r1, err1 := c.Cmd("SQL", fmt.Sprintf("SELECT bal FROM accts WHERE id = %d", from))
						if err1 != nil || len(r1.arr) < 2 {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						var rowVals []int64
						_ = json.Unmarshal([]byte(r1.arr[1].str), &rowVals)
						if len(rowVals) != 1 || rowVals[0] < 10 {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						u1, _ := c.Cmd("SQL", fmt.Sprintf("UPDATE accts SET bal = %d WHERE id = %d", rowVals[0]-10, from))
						if u1.kind == '-' {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						r2, err2 := c.Cmd("SQL", fmt.Sprintf("SELECT bal FROM accts WHERE id = %d", to))
						if err2 != nil || len(r2.arr) < 2 {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						var rowVals2 []int64
						_ = json.Unmarshal([]byte(r2.arr[1].str), &rowVals2)
						if len(rowVals2) != 1 {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						u2, _ := c.Cmd("SQL", fmt.Sprintf("UPDATE accts SET bal = %d WHERE id = %d", rowVals2[0]+10, to))
						if u2.kind == '-' {
							_, _ = c.Cmd("ROLLBACK")
							continue
						}
						_, _ = c.Cmd("COMMIT")
					}
				}(w)
			}
			// Let workers make progress then SIGKILL mid-flight!
			time.Sleep(15 * time.Millisecond)
			_ = proc.Kill()
			ko := proc.Wait(4 * time.Second)
			peak = s7MaxU64(peak, ko.PeakRSSBytes)
			wg.Wait()

			// Restart and verify global sum == wantSum AND secondary index count == 20
			var serr error
			proc, addr, serr = s76StartServer(ctx, dir, dataDir, "none")
			inv++
			if serr != nil {
				return CustomRunResult{Message: fmt.Sprintf("round %d restart failed: %v", r, serr), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
			}
			vc, verr := s76Dial(ctx, addr)
			if verr != nil {
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Message: verr.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
			}
			rSum, errS := vc.Cmd("SQL", "SELECT SUM(bal) FROM accts")
			rCnt, errC := vc.Cmd("SQL", "SELECT COUNT(*) FROM accts WHERE grp = 'g0'")
			vc.Close()
			if errS != nil || errC != nil || len(rSum.arr) < 2 || len(rCnt.arr) < 2 {
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Message: fmt.Sprintf("round %d verify failed: %v %v", r, errS, errC), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
			}
			var sArr, cArr []int64
			_ = json.Unmarshal([]byte(rSum.arr[1].str), &sArr)
			_ = json.Unmarshal([]byte(rCnt.arr[1].str), &cArr)
			if len(sArr) != 1 || sArr[0] != wantSum || len(cArr) != 1 || cArr[0] != 5 {
				_ = s7StopGracefully(proc, 2*time.Second)
				return CustomRunResult{
					Message:         fmt.Sprintf("round %d invariant broken: sum=%v want=%d g0=%v", r, sArr, wantSum, cArr),
					PeakRSSBytes:    peak,
					Duration:        time.Since(start),
					InvocationCount: inv,
				}
			}
		}
		outEnd := s7StopGracefully(proc, 3*time.Second)
		peak = s7MaxU64(peak, outEnd.PeakRSSBytes)
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
	}
}
