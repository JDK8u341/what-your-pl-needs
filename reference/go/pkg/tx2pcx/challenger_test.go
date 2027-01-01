package tx2pcx

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func startTestCluster(t *testing.T, dir string) (string, []ShardSpec, func()) {
	t.Helper()
	var shards []*ShardServer
	var specs []ShardSpec
	for _, sid := range []string{"s0", "s1", "s2"} {
		sh, err := OpenShardServer(sid, dir+"/"+sid)
		if err != nil {
			t.Fatal(err)
		}
		shards = append(shards, sh)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func(s *ShardServer, l net.Listener) { _ = s.Serve(l) }(sh, ln)
		specs = append(specs, ShardSpec{ID: sid, Addr: ln.Addr().String()})
	}
	coord, err := OpenCoordinator(dir+"/coord", specs, "none")
	if err != nil {
		for _, sh := range shards {
			sh.Close(time.Second)
		}
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		coord.Close(time.Second)
		for _, sh := range shards {
			sh.Close(time.Second)
		}
		t.Fatal(err)
	}
	go func() { _ = coord.Serve(ln) }()
	stop := func() {
		coord.Close(time.Second)
		for _, sh := range shards {
			sh.Close(time.Second)
		}
	}
	return "http://" + ln.Addr().String(), specs, stop
}

func parseJSONObj(t *testing.T, s string) *jsonx.Value {
	t.Helper()
	v, err := jsonx.Parse([]byte(s), 16)
	if err != nil || v.Kind != jsonx.KindObject {
		t.Fatalf("bad json %q: %v", s, err)
	}
	return v
}

// Probe 1: Duplicate POST /tx/commit idempotency on already-TxDone tx.
func TestChallengerDuplicateCommitIdempotencyOnTxDone(t *testing.T) {
	base, _, stop := startTestCluster(t, t.TempDir())
	defer stop()

	cl := &http.Client{Timeout: 3 * time.Second}
	st, body, err := testPost(cl, base+"/tx/begin", `{}`)
	if err != nil || st != 200 {
		t.Fatalf("begin failed: st=%d body=%s err=%v", st, body, err)
	}
	txID := getU64(parseJSONObj(t, body), "tx_id")

	for _, k := range []string{"acct-alpha", "acct-beta", "acct-gamma", "acct-zeta"} {
		st, body, err = testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":100}`, txID, k))
		if err != nil || st != 200 {
			t.Fatalf("put %s failed: st=%d body=%s err=%v", k, st, body, err)
		}
	}

	st1, body1, err := testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, txID))
	if err != nil || st1 != 200 {
		t.Fatalf("first commit failed: st=%d body=%s err=%v", st1, body1, err)
	}
	v1 := parseJSONObj(t, body1)
	if !getBool(v1, "committed") {
		t.Fatalf("first commit not committed: %s", body1)
	}
	cts1 := getU64(v1, "commit_ts")

	// Duplicate POST /tx/commit on already-TxDone tx MUST return exact same commit_ts and committed=true!
	st2, body2, err := testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, txID))
	if err != nil || st2 != 200 {
		t.Fatalf("duplicate commit failed: st=%d body=%s err=%v", st2, body2, err)
	}
	v2 := parseJSONObj(t, body2)
	if !getBool(v2, "committed") {
		t.Fatalf("duplicate commit not committed: %s", body2)
	}
	cts2 := getU64(v2, "commit_ts")
	if cts2 != cts1 {
		t.Fatalf("NON-IDEMPOTENT DUPLICATE COMMIT: first commit_ts=%d, second commit_ts=%d", cts1, cts2)
	}
}

// Probe 2: Wound-Wait cross-shard deadlock resolution across HTTP coordinator + shards.
func TestChallengerCrossShardDeadlockWoundWait(t *testing.T) {
	base, _, stop := startTestCluster(t, t.TempDir())
	defer stop()

	cl := &http.Client{Timeout: 5 * time.Second}

	// Find two keys that map to different shards
	ring := dynamoxRingForTest()
	keyA := "kA"
	shardA := ring.PreferenceList(keyA, 1)[0]
	var keyB string
	for i := 0; i < 1000; i++ {
		cand := fmt.Sprintf("kB-%d", i)
		if ring.PreferenceList(cand, 1)[0] != shardA {
			keyB = cand
			break
		}
	}
	if keyB == "" {
		t.Fatal("failed to find cross-shard keyB")
	}

	// Begin T1 (older) then T2 (younger)
	_, b1, _ := testPost(cl, base+"/tx/begin", `{}`)
	t1 := getU64(parseJSONObj(t, b1), "tx_id")
	_, b2, _ := testPost(cl, base+"/tx/begin", `{}`)
	t2 := getU64(parseJSONObj(t, b2), "tx_id")
	if t1 >= t2 {
		t.Fatalf("expected t1 < t2, got %d >= %d", t1, t2)
	}

	// T1 locks keyA; T2 locks keyB
	st, _, _ := testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":1}`, t1, keyA))
	if st != 200 {
		t.Fatalf("T1 put keyA st=%d", st)
	}
	st, _, _ = testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":2}`, t2, keyB))
	if st != 200 {
		t.Fatalf("T2 put keyB st=%d", st)
	}

	// Cross-lock concurrently: T2 tries keyA (waits on T1 -> wounded!), T1 tries keyB (wounds T2 -> succeeds!)
	var wg sync.WaitGroup
	var stT2 int
	wg.Add(1)
	go func() {
		defer wg.Done()
		stT2, _, _ = testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":22}`, t2, keyA))
	}()
	time.Sleep(30 * time.Millisecond)
	stT1, bodyT1, errT1 := testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":11}`, t1, keyB))
	wg.Wait()

	if errT1 != nil || stT1 != 200 {
		t.Fatalf("older T1 should wound younger T2 and succeed: st=%d body=%s err=%v", stT1, bodyT1, errT1)
	}
	if stT2 != 409 {
		t.Fatalf("younger T2 should be wounded (409), got st=%d", stT2)
	}
	stC1, bodyC1, errC1 := testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, t1))
	if errC1 != nil || stC1 != 200 {
		t.Fatalf("T1 commit failed: st=%d body=%s err=%v", stC1, bodyC1, errC1)
	}
}

func dynamoxRingForTest() interface{ PreferenceList(string, int) []string } {
	c, _ := OpenCoordinator(os.TempDir()+"/tx2pc_ring_probe_"+coreio.FormatIntDecimal(time.Now().UnixNano()), []ShardSpec{
		{ID: "s0", Addr: "127.0.0.1:1"},
		{ID: "s1", Addr: "127.0.0.1:2"},
		{ID: "s2", Addr: "127.0.0.1:3"},
	}, "none")
	if c != nil {
		defer c.Close(time.Millisecond)
		return c.ring
	}
	return nil
}

// Helper subprocess entrypoint for coordinator fault-point crash testing.
func TestTx2pcxCrashHelper(t *testing.T) {
	coordDir := os.Getenv("TX2PC_CRASH_COORD_DIR")
	if coordDir == "" {
		return
	}
	fp := os.Getenv("TX2PC_CRASH_FAULT_POINT")
	shardsEnv := os.Getenv("TX2PC_CRASH_SHARDS")
	var specs []ShardSpec
	for i, addr := range splitComma(shardsEnv) {
		specs = append(specs, ShardSpec{ID: fmt.Sprintf("s%d", i), Addr: addr})
	}
	coord, err := OpenCoordinator(coordDir, specs, fp)
	if err != nil {
		os.Exit(11)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(12)
	}
	go func() { _ = coord.Serve(ln) }()

	cl := &http.Client{Timeout: 3 * time.Second}
	base := "http://" + ln.Addr().String()
	_, b, err := testPost(cl, base+"/tx/begin", `{}`)
	if err != nil {
		os.Exit(13)
	}
	txID := getU64(parseJSONObj(t, b), "tx_id")
	for _, k := range []string{"k1", "k2", "k3", "k4"} {
		st, _, err := testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":777}`, txID, k))
		if err != nil || st != 200 {
			os.Exit(14)
		}
	}
	// This commit triggers os.Exit(1) at pre_commit_log or post_commit_log!
	_, _, _ = testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, txID))
	os.Exit(15)
}

func splitComma(s string) []string {
	var out []string
	cur := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > cur {
				out = append(out, s[cur:i])
			}
			cur = i + 1
		}
	}
	return out
}

// Probe 3: Coordinator crash recovery for both pre_commit_log (ABORT) and post_commit_log (COMMIT).
func TestChallengerCoordinatorCrashRecoveryWindows(t *testing.T) {
	for _, tc := range []struct {
		name       string
		faultPoint string
		wantFound  bool
	}{
		{name: "pre_commit_log_aborts", faultPoint: "pre_commit_log", wantFound: false},
		{name: "post_commit_log_commits", faultPoint: "post_commit_log", wantFound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var shards []*ShardServer
			var specs []ShardSpec
			var addrs string
			for i, sid := range []string{"s0", "s1", "s2"} {
				sh, err := OpenShardServer(sid, dir+"/"+sid)
				if err != nil {
					t.Fatal(err)
				}
				shards = append(shards, sh)
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				go func(s *ShardServer, l net.Listener) { _ = s.Serve(l) }(sh, ln)
				addr := ln.Addr().String()
				specs = append(specs, ShardSpec{ID: sid, Addr: addr})
				if i > 0 {
					addrs += ","
				}
				addrs += addr
			}
			defer func() {
				for _, sh := range shards {
					sh.Close(time.Second)
				}
			}()

			coordDir := dir + "/coord"
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "-test.run=^TestTx2pcxCrashHelper$")
			cmd.Env = append(os.Environ(),
				"TX2PC_CRASH_COORD_DIR="+coordDir,
				"TX2PC_CRASH_FAULT_POINT="+tc.faultPoint,
				"TX2PC_CRASH_SHARDS="+addrs,
			)
			out, runErr := cmd.CombinedOutput()
			exitErr, ok := runErr.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 1 {
				t.Fatalf("expected helper crash exit 1, got err=%v out=%s", runErr, string(out))
			}

			// Reopen coordinator -> must resolve in-doubt locks cleanly!
			coord, err := OpenCoordinator(coordDir, specs, "none")
			if err != nil {
				t.Fatalf("recovery OpenCoordinator failed: %v", err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = coord.Serve(ln) }()
			defer coord.Close(time.Second)

			cl := &http.Client{Timeout: 3 * time.Second}
			base := "http://" + ln.Addr().String()

			// Verify snapshot state across all keys (no torn partial commit!)
			resp, err := cl.Get(base + "/snapshot/all")
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("snapshot/all failed: err=%v resp=%v", err, resp)
			}
			var raw [4096]byte
			n, _ := resp.Body.Read(raw[:])
			_ = resp.Body.Close()
			snapV := parseJSONObj(t, string(raw[:n]))
			kvObj, _ := snapV.ObjGet("kv")
			for _, k := range []string{"k1", "k2", "k3", "k4"} {
				_, exists := kvObj.ObjGet(k)
				if exists != tc.wantFound {
					t.Fatalf("%s: key %s exists=%v want=%v (snapshot=%s)", tc.name, k, exists, tc.wantFound, string(raw[:n]))
				}
			}

			// Verify locks are released: a fresh transaction can immediately write to k1..k4!
			_, b2, _ := testPost(cl, base+"/tx/begin", `{}`)
			tx2 := getU64(parseJSONObj(t, b2), "tx_id")
			for _, k := range []string{"k1", "k2", "k3", "k4"} {
				st, body, err := testPost(cl, base+"/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":888}`, tx2, k))
				if err != nil || st != 200 {
					t.Fatalf("%s: post-recovery lock still stuck on %s: st=%d body=%s err=%v", tc.name, k, st, body, err)
				}
			}
			stC, bodyC, errC := testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, tx2))
			if errC != nil || stC != 200 {
				t.Fatalf("%s: post-recovery commit failed: st=%d body=%s err=%v", tc.name, stC, bodyC, errC)
			}
		})
	}
}
