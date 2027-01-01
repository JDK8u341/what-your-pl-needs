package tx2pcx

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func probePost(t *testing.T, cl *http.Client, base, path, body string) string {
	t.Helper()
	status, raw, err := testPost(cl, base+path, body)
	if err != nil || status != 200 {
		t.Fatalf("%s status=%d err=%v response=%s", path, status, err, raw)
	}
	return raw
}

func probeBegin(t *testing.T, cl *http.Client, base string) uint64 {
	t.Helper()
	return getU64(parseJSONObj(t, probePost(t, cl, base, "/tx/begin", "{}")), "tx_id")
}

func probePut(t *testing.T, cl *http.Client, base string, tx uint64, key string, val int) {
	t.Helper()
	probePost(t, cl, base, "/tx/put", fmt.Sprintf(`{"tx_id":%d,"key":%q,"value":%d}`, tx, key, val))
}

func probeCommit(t *testing.T, cl *http.Client, base string, tx uint64) {
	t.Helper()
	probePost(t, cl, base, "/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, tx))
}

// The coordinator broadcasts commits sequentially. Pause the second shard
// immediately before its real DO_COMMIT arrives, and query the real public
// snapshot endpoint during that stable phase-2 window.
func TestSnapshotExcludesInFlightCommit(t *testing.T) {
	dir := t.TempDir()
	var specs []ShardSpec
	var block atomic.Bool
	var reject atomic.Bool
	reached := make(chan struct{})
	release := make(chan struct{})
	var signalOnce sync.Once
	var releaseOnce sync.Once
	releaseBarrier := func() { releaseOnce.Do(func() { close(release) }) }
	for _, sid := range []string{"s0", "s1", "s2"} {
		sh, err := OpenShardServer(sid, dir+"/"+sid)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sh.Close(time.Millisecond) })
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = sh.Serve(ln) }()
		addr := ln.Addr().String()
		if sid == "s1" {
			upstream, _ := url.Parse("http://" + addr)
			proxy := httputil.NewSingleHostReverseProxy(upstream)
			px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/shard/commit" {
					if reject.Load() {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					if block.Load() {
						signalOnce.Do(func() { close(reached) })
						<-release
					}
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(px.Close)
			u, _ := url.Parse(px.URL)
			addr = u.Host
		}
		specs = append(specs, ShardSpec{ID: sid, Addr: addr})
	}
	defer releaseBarrier()
	coord, err := OpenCoordinator(dir+"/coord", specs, "none")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { coord.Close(time.Millisecond) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = coord.Serve(ln) }()
	base := "http://" + ln.Addr().String()
	var debit, credit string
	for i := 0; i < 100 && (debit == "" || credit == ""); i++ {
		k := fmt.Sprintf("acct%d", i)
		s, _ := coord.shardFor(k)
		if s == "s0" {
			debit = k
		}
		if s == "s1" {
			credit = k
		}
	}
	if debit == "" || credit == "" {
		t.Fatal("could not route across two shards")
	}
	cl := &http.Client{Timeout: 4 * time.Second}
	tx := probeBegin(t, cl, base)
	probePut(t, cl, base, tx, debit, 1000)
	probePut(t, cl, base, tx, credit, 1000)
	probeCommit(t, cl, base, tx)
	tx = probeBegin(t, cl, base)
	probePut(t, cl, base, tx, debit, 990)
	probePut(t, cl, base, tx, credit, 1010)
	block.Store(true)
	committed := make(chan string, 1)
	go func() {
		status, raw, err := testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, tx))
		committed <- fmt.Sprintf("status=%d err=%v body=%s", status, err, raw)
	}()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("did not reach second DO_COMMIT")
	}
	resp, err := cl.Get(base + "/snapshot/all")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	releaseBarrier()
	t.Log(<-committed)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("snapshot status=%d err=%v", resp.StatusCode, err)
	}
	kv, _ := parseJSONObj(t, string(raw)).ObjGet("kv")
	if getU64(kv, debit) != 1000 || getU64(kv, credit) != 1000 {
		t.Fatalf("snapshot exposed an in-flight commit: %s", raw)
	}

	// Reject every COMMIT request at the second shard. The first shard
	// has installed the decision, but the coordinator may not make it
	// visible until the missing ACK arrives.
	block.Store(false)
	reject.Store(true)
	tx = probeBegin(t, cl, base)
	probePut(t, cl, base, tx, debit, 980)
	probePut(t, cl, base, tx, credit, 1020)
	body := fmt.Sprintf(`{"tx_id":%d}`, tx)
	status, reply, err := testPost(cl, base+"/tx/commit", body)
	if err != nil || status != 503 {
		t.Fatalf("missing ACK falsely finalized: status=%d body=%s err=%v", status, reply, err)
	}
	coord.mu.Lock()
	safe := coord.safeReadTS
	pending, _ := coord.txs.Get(tx)
	pendingState, pendingTS := pending.State, pending.CommitTS
	coord.mu.Unlock()
	if safe != 2 || pendingState != TxDecisionCommit || pendingTS != 3 {
		t.Fatalf("watermark=%d, decision=%s ts=%d", safe, pendingState, pendingTS)
	}
	snapshot := func(wantA, wantB uint64) {
		t.Helper()
		resp, err := cl.Get(base + "/snapshot/all")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("snapshot status=%d err=%v", resp.StatusCode, err)
		}
		kv, _ := parseJSONObj(t, string(b)).ObjGet("kv")
		if getU64(kv, debit) != wantA || getU64(kv, credit) != wantB {
			t.Fatalf("snapshot got %s, want debit=%d credit=%d", b, wantA, wantB)
		}
	}
	snapshot(990, 1010)
	status, _, err = testPost(cl, base+"/tx/abort", body)
	if err != nil || status != 409 {
		t.Fatalf("durable commit decision could be aborted: status=%d err=%v", status, err)
	}
	reject.Store(false)
	reply = probePost(t, cl, base, "/tx/commit", body)
	if getU64(parseJSONObj(t, reply), "commit_ts") != 3 {
		t.Fatalf("retry changed the durable commit timestamp: %s", reply)
	}
	snapshot(980, 1020)

	// Repeat the missing-ACK window and restart the coordinator before
	// unblocking the participant. Recovery cannot claim READY or write
	// DONE until it has received all acknowledgements.
	reject.Store(true)
	tx = probeBegin(t, cl, base)
	probePut(t, cl, base, tx, debit, 970)
	probePut(t, cl, base, tx, credit, 1030)
	status, _, err = testPost(cl, base+"/tx/commit", fmt.Sprintf(`{"tx_id":%d}`, tx))
	if err != nil || status != 503 {
		t.Fatalf("expected another missing ACK: status=%d err=%v", status, err)
	}
	coord.Close(time.Second)
	unavailable, err := OpenCoordinator(dir+"/coord", specs, "none")
	if err == nil {
		unavailable.Close(time.Millisecond)
		t.Fatal("recovery accepted missing ACK")
	}
	reject.Store(false)
	recovered, err := OpenCoordinator(dir+"/coord", specs, "none")
	if err != nil {
		t.Fatalf("recovery after restoring participant: %v", err)
	}
	t.Cleanup(func() { recovered.Close(time.Millisecond) })
	newListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = recovered.Serve(newListener) }()
	base = "http://" + newListener.Addr().String()
	snapshot(970, 1030)
}

func TestMVCCPreservesLiveReadersSnapshot(t *testing.T) {
	base, specs, stop := startTestCluster(t, t.TempDir())
	defer stop()
	cl := &http.Client{Timeout: 4 * time.Second}
	tx := probeBegin(t, cl, base)
	probePut(t, cl, base, tx, "counter", 0)
	probeCommit(t, cl, base, tx)
	reader := probeBegin(t, cl, base)
	read := func() string {
		return probePost(t, cl, base, "/tx/get", fmt.Sprintf(`{"tx_id":%d,"key":"counter"}`, reader))
	}
	if raw := read(); !getBool(parseJSONObj(t, raw), "found") {
		t.Fatalf("initial reader: %s", raw)
	}
	for i := 1; i <= 64; i++ {
		tx := probeBegin(t, cl, base)
		probePut(t, cl, base, tx, "counter", i)
		probeCommit(t, cl, base, tx)
	}
	raw := read()
	mv := parseJSONObj(t, raw)
	if !getBool(mv, "found") || getU64(mv, "value") != 0 {
		t.Fatalf("reader's version pruned by 64 later commits: %s", raw)
	}
	probeCommit(t, cl, base, reader)
	tx = probeBegin(t, cl, base)
	probePut(t, cl, base, tx, "counter", 65)
	probeCommit(t, cl, base, tx)
	// Once the live reader ends, a later commit can reclaim versions
	// strictly before its new horizon. No hard history-size limit is needed.
	for _, spec := range specs {
		raw := probePost(t, cl, "http://"+spec.Addr, "/shard/get", `{"key":"counter","read_ts":1}`)
		if getBool(parseJSONObj(t, raw), "found") {
			t.Fatalf("expired historical version retained after horizon advanced: %s", raw)
		}
	}
	reader = probeBegin(t, cl, base)
	raw = read()
	mv = parseJSONObj(t, raw)
	if !getBool(mv, "found") || getU64(mv, "value") != 65 {
		t.Fatalf("latest value lost during version compaction: %s", raw)
	}
}

// Snapshot collection itself is a live read even without a transaction ID.
// While it spans shards, newer commits may advance the normal read watermark.
func TestSnapshotPinProtectsVersionAnchor(t *testing.T) {
	c, err := OpenCoordinator(t.TempDir(), []ShardSpec{{ID: "s0", Addr: "127.0.0.1:1"}}, "none")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(time.Millisecond)
	c.mu.Lock()
	c.safeReadTS = 3
	unpin := c.pinReadLocked(3)
	unpinSecond := c.pinReadLocked(3)
	c.safeReadTS = 8
	if h := c.oldestReadLocked(); h != 3 {
		c.mu.Unlock()
		t.Fatalf("collecting snapshot lost its pin: horizon=%d", h)
	}
	c.mu.Unlock()

	versions := []mvccVersion{{CommitTS: 1}, {CommitTS: 2}, {CommitTS: 4}, {CommitTS: 7}, {CommitTS: 9}}
	kept := retainVersions(versions, 3)
	visible, ok := snapshotVersion(kept, 3)
	if !ok || visible.CommitTS != 2 || len(kept) != 4 {
		t.Fatalf("version anchor lost at snapshot ts=3: %v", kept)
	}

	unpin()
	c.mu.Lock()
	if h := c.oldestReadLocked(); h != 3 {
		c.mu.Unlock()
		t.Fatalf("second reader at the same timestamp lost its pin: horizon=%d", h)
	}
	c.mu.Unlock()
	unpinSecond()
	c.mu.Lock()
	h := c.oldestReadLocked()
	c.mu.Unlock()
	kept = retainVersions(kept, h)
	if h != 8 || len(kept) != 2 || kept[0].CommitTS != 7 || kept[1].CommitTS != 9 {
		t.Fatalf("unneeded history retained / future version lost: horizon=%d kept=%v", h, kept)
	}
}
