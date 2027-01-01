package harness

import "testing"

func TestClusterClientReplyScope(t *testing.T) {
	received := make(chan MaelstromMessage, 1)
	key := clientReplyKey{client: "c0", id: 1}
	c := &Cluster{pendingRPCs: map[clientReplyKey]chan MaelstromMessage{key: received}}
	reply := MaelstromMessage{Src: "n1", Dest: "n0", Body: map[string]any{"type": "ack", "in_reply_to": 1}}
	for _, other := range []string{"n0", "c1"} {
		reply.Dest = other
		c.routeMessage(reply)
		select {
		case got := <-received:
			t.Fatalf("unrelated reply to %s intercepted by c0: %+v", other, got)
		default:
		}
	}
	reply.Dest = "c0"
	c.routeMessage(reply)
	select {
	case got := <-received:
		if got.Dest != key.client || len(c.pendingRPCs) != 0 {
			t.Fatalf("unexpected RPC completion: %+v; pending %v", got, c.pendingRPCs)
		}
	default:
		t.Fatal("correctly addressed reply was lost")
	}
}
