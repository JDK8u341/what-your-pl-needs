package tx2pcx

import (
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"
)

// An older transaction must not steal a participant's lock once that
// participant has voted YES. The coordinator can still decide to COMMIT the
// younger transaction: permitting an older write against the old snapshot
// would then lose one side of a cross-shard transfer.
func TestPreparedShardCannotBeWounded(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopen=%v", reopen), func(t *testing.T) {
			dir := t.TempDir()
			start := func() (*ShardServer, string) {
				t.Helper()
				sh, err := OpenShardServer("s0", dir)
				if err != nil {
					t.Fatal(err)
				}
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					sh.Close(time.Second)
					t.Fatal(err)
				}
				go func() { _ = sh.Serve(ln) }()
				t.Cleanup(func() { sh.Close(time.Second) })
				return sh, "http://" + ln.Addr().String()
			}
			sh, base := start()
			cl := &http.Client{Timeout: 4 * time.Second}
			post := func(path, body string) string {
				t.Helper()
				status, response, err := testPost(cl, base+path, body)
				if err != nil || status != 200 {
					t.Fatalf("%s status=%d body=%s err=%v", path, status, response, err)
				}
				return response
			}

			// T2 (younger) prepared an update on a participant.
			if response := post("/shard/prepare", `{"type":"PREPARE","tx_id":2,"read_ts":0,"writes":[{"key":"debit","value":990}]}`); getString(parseJSONObj(t, response), "type") != "PREPARE_OK" {
				t.Fatalf("prepare failed: %s", response)
			}
			if reopen {
				sh.Close(time.Second)
				_, base = start()
			}

			// T1 (older) still reads at timestamp zero and cannot revoke YES.
			response := post("/shard/lock", `{"tx_id":1,"key":"debit","read_ts":0}`)
			if getBool(parseJSONObj(t, response), "ok") {
				t.Fatalf("older transaction stole a prepared write lock: %s", response)
			}
			if response := post("/shard/commit", `{"type":"DO_COMMIT","tx_id":2,"commit_ts":1}`); getString(parseJSONObj(t, response), "type") != "COMMIT_ACK" {
				t.Fatalf("commit failed: %s", response)
			}
			response = post("/shard/get", `{"key":"debit","read_ts":1}`)
			if got := getU64(parseJSONObj(t, response), "value"); got != 990 {
				t.Fatalf("prepared write lost after COMMIT: %d", got)
			}
			// The durable decision releases the reservation; a newer
			// transaction, based on that committed version, may write.
			response = post("/shard/lock", `{"tx_id":3,"key":"debit","read_ts":1}`)
			if !getBool(parseJSONObj(t, response), "ok") {
				t.Fatalf("decided write lock not released: %s", response)
			}
		})
	}
}

// The gap between acquiring the last write lock and logging PREPARED also
// matters. A wound in that gap must invalidate the participant's vote.
func TestPrepareRechecksWriteLockOwnership(t *testing.T) {
	sh, err := OpenShardServer("s0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Close(time.Millisecond)
	if status, _ := sh.locks.Acquire("debit", 2, nil, 0); status != "ok" {
		t.Fatal(status)
	}
	if status, _ := sh.locks.Acquire("debit", 1, nil, 0); status != "ok" {
		t.Fatal(status)
	}
	if status := sh.recordPrepared(2, 0, []writeItem{{Key: "debit", ValJSON: "990"}}); status == "ok" {
		t.Fatal("wounded transaction voted YES without its write lock")
	}
	if _, exists := sh.txs.Get(2); exists {
		t.Fatal("wounded transaction was recorded as PREPARED")
	}
}
