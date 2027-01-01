package suites

import (
	"fmt"
	"testing"
)

func TestPublishedS70SnapshotRequiresAllBalances(t *testing.T) {
	kv := map[string]any{}
	for i := 0; i < 30; i++ {
		kv[fmt.Sprintf("acct-%02d", i)] = float64(1000)
	}
	snap := map[string]any{"kv": kv}
	if e := s70CheckSnapshot(200, snap, nil, 30); e != nil {
		t.Fatal(e)
	}
	kv["acct-00"] = float64(1010)
	if e := s70CheckSnapshot(200, snap, nil, 30); e == nil {
		t.Fatal("torn cross-shard snapshot accepted")
	}
	kv["acct-01"] = float64(990)
	if e := s70CheckSnapshot(200, snap, nil, 30); e != nil {
		t.Fatal(e)
	}
	delete(kv, "acct-02")
	if e := s70CheckSnapshot(200, snap, nil, 30); e == nil {
		t.Fatal("missing account accepted")
	}
}

func TestPublishedS67IdenticalButWrongStateRejected(t *testing.T) {
	state := map[string]any{"orset": []any{"e-1"}, "lwwmap": map[string]any{"k0-2": float64(2)}, "rga": "a"}
	if e := s67CheckStressState(state, 1, 4); e != nil {
		t.Fatal(e)
	}
	state["rga"] = ""
	if e := s67CheckStressState(state, 1, 4); e == nil {
		t.Fatal("identical empty text accepted")
	}
	state["rga"] = "a"
	state["lwwmap"] = map[string]any{"k0-2": float64(99)}
	if e := s67CheckStressState(state, 1, 4); e == nil {
		t.Fatal("wrong LWW value accepted")
	}
	state["lwwmap"] = map[string]any{"k0-2": float64(2)}
	state["orset"] = []any{"unrelated"}
	if e := s67CheckStressState(state, 1, 4); e == nil {
		t.Fatal("wrong OR-Set accepted")
	}
}

func TestPublishedPeerProbeDoesNotRequireClientReplyID(t *testing.T) {
	p := &s7PeerProbe{from: "n0", to: "n1", typ: "request_vote_resp", reply: make(chan s7MaelstromMsg, 1)}
	cl := &s7Cluster{peerProbe: p}
	cl.routeMessage(s7MaelstromMsg{Src: "n2", Dest: "n1", Body: map[string]any{"type": "request_vote_resp"}})
	select {
	case <-p.reply:
		t.Fatal("captured response from unrelated peer")
	default:
	}
	cl.routeMessage(s7MaelstromMsg{Src: "n0", Dest: "n1", Body: map[string]any{"type": "request_vote_resp", "term": 3, "vote_granted": false}})
	select {
	case r := <-p.reply:
		if r.Body["vote_granted"] != false {
			t.Fatal("wrong reply")
		}
	default:
		t.Fatal("lost legitimate peer reply without client correlation id")
	}
}
