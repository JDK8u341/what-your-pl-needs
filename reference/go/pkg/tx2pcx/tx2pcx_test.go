package tx2pcx

import (
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func testPost(cl *http.Client, url, body string) (int, string, error) {
	resp, err := cl.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func TestWoundWaitOlderWoundsYounger(t *testing.T) {
	lm := NewLockManager()
	defer lm.Close()

	// T2 (younger, txID=2) holds key B
	st, _ := lm.Acquire("B", 2, nil, 0)
	if st != "ok" {
		t.Fatalf("T2 lock B failed: %s", st)
	}
	// T1 (older, txID=1) holds key A
	st, _ = lm.Acquire("A", 1, nil, 0)
	if st != "ok" {
		t.Fatalf("T1 lock A failed: %s", st)
	}

	var wg sync.WaitGroup
	var t2Res string
	wg.Add(1)
	go func() {
		defer wg.Done()
		// T2 tries to lock A -> waits on T1, gets wounded!
		t2Res, _ = lm.Acquire("A", 2, nil, 0)
	}()

	// T1 tries to lock B -> wounds T2 immediately!
	t1Res, wounded := lm.Acquire("B", 1, nil, 0)
	if t1Res != "ok" || len(wounded) != 1 || wounded[0] != 2 {
		t.Fatalf("expected T1 to wound T2, got res=%s wounded=%v", t1Res, wounded)
	}
	wg.Wait()
	if t2Res != "wound" {
		t.Fatalf("expected T2 to receive wound, got %s", t2Res)
	}
}

func TestCoordCrossShardSmoke(t *testing.T) {
	dir := t.TempDir()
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
		defer sh.Close(time.Second)
	}
	coord, err := OpenCoordinator(dir+"/coord", specs, "")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = coord.Serve(ln) }()
	defer coord.Close(time.Second)

	cl := &http.Client{Timeout: 3 * time.Second}
	base := "http://" + ln.Addr().String()
	st, body, err := testPost(cl, base+"/tx/begin", `{}`)
	if err != nil || st != 200 {
		t.Fatalf("begin st=%d body=%s err=%v", st, body, err)
	}
	st, body, err = testPost(cl, base+"/tx/put", `{"tx_id":1,"key":"acct-alpha","value":500}`)
	if err != nil || st != 200 {
		t.Fatalf("put1 st=%d body=%s err=%v", st, body, err)
	}
	st, body, err = testPost(cl, base+"/tx/put", `{"tx_id":1,"key":"acct-zeta","value":500}`)
	if err != nil || st != 200 {
		t.Fatalf("put2 st=%d body=%s err=%v", st, body, err)
	}
	st, body, err = testPost(cl, base+"/tx/commit", `{"tx_id":1}`)
	if err != nil || st != 200 {
		t.Fatalf("commit st=%d body=%s err=%v", st, body, err)
	}
}
