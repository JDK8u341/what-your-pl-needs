package swimx

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// Probe 1: Timed-out swim_ping_req MUST clean up relayMap so memory stays bounded!
func TestChallengerTimedOutPingReqRelayMapBoundedness(t *testing.T) {
	var out bytes.Buffer
	n := NewNode(Config{
		NodeID:           "n1",
		GossipIntervalMs: 100,
		ProbeIntervalMs:  20,
		SuspectTimeoutMs: 60,
	}, &out)

	initB := jsonx.ObjectVal()
	initB.ObjSet("type", jsonx.StringVal("init"))
	initB.ObjSet("msg_id", jsonx.IntVal(1))
	initB.ObjSet("node_id", jsonx.StringVal("n1"))
	initB.ObjSet("node_ids", jsonx.ArrayVal([]*jsonx.Value{
		jsonx.StringVal("n0"), jsonx.StringVal("n1"), jsonx.StringVal("n2"),
	}))
	n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n1", Body: initB})

	// Send 500 swim_ping_req messages targeting n2, which NEVER replies with swim_ack!
	for i := int64(1); i <= 500; i++ {
		pr := jsonx.ObjectVal()
		pr.ObjSet("type", jsonx.StringVal("swim_ping_req"))
		pr.ObjSet("target", jsonx.StringVal("n2"))
		pr.ObjSet("seq", jsonx.IntVal(i))
		n.handleMessage(MaelstromEnvelope{Src: "n0", Dest: "n1", Body: pr})

		if i%50 == 0 {
			// Wait past ProbeIntervalMs and invoke swim_tick so expired relays should be garbage-collected
			time.Sleep(25 * time.Millisecond)
			tk := jsonx.ObjectVal()
			tk.ObjSet("type", jsonx.StringVal("swim_tick"))
			n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n1", Body: tk})
		}
	}

	// Final wait past ProbeIntervalMs + tick
	time.Sleep(30 * time.Millisecond)
	tk := jsonx.ObjectVal()
	tk.ObjSet("type", jsonx.StringVal("swim_tick"))
	n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n1", Body: tk})

	n.mu.Lock()
	relayLen := n.relayMap.Len()
	n.mu.Unlock()

	if relayLen > 64 {
		t.Fatalf("MEMORY LEAK IN relayMap: 500 timed-out swim_ping_req entries were never evicted; relayMap.Len() = %d", relayLen)
	}
}

// Probe 2: Incarnation self-refutation via Node.handleMessage (wire-level) & concurrent access (-race).
func TestChallengerWireIncarnationRefutationAndRace(t *testing.T) {
	var outMu sync.Mutex
	var out bytes.Buffer
	type syncWriter struct {
		mu *sync.Mutex
		b  *bytes.Buffer
	}
	sw := &bytes.Buffer{}
	_ = outMu
	_ = out
	_ = sw

	n := NewNode(Config{
		NodeID:           "n2",
		GossipIntervalMs: 50,
		ProbeIntervalMs:  50,
		SuspectTimeoutMs: 200,
	}, &lockedBuf{mu: &outMu, buf: &out})

	initB := jsonx.ObjectVal()
	initB.ObjSet("type", jsonx.StringVal("init"))
	initB.ObjSet("msg_id", jsonx.IntVal(1))
	initB.ObjSet("node_id", jsonx.StringVal("n2"))
	initB.ObjSet("node_ids", jsonx.ArrayVal([]*jsonx.Value{
		jsonx.StringVal("n0"), jsonx.StringVal("n1"), jsonx.StringVal("n2"),
	}))
	n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n2", Body: initB})

	// Inject gossip accusing n2 of being Suspect at incarnation 0 -> n2 must refute to Alive at inc 1!
	suspectUpd := jsonx.ObjectVal()
	suspectUpd.ObjSet("node", jsonx.StringVal("n2"))
	suspectUpd.ObjSet("state", jsonx.StringVal("suspect"))
	suspectUpd.ObjSet("inc", jsonx.IntVal(0))

	ping := jsonx.ObjectVal()
	ping.ObjSet("type", jsonx.StringVal("swim_ping"))
	ping.ObjSet("seq", jsonx.IntVal(10))
	ping.ObjSet("updates", jsonx.ArrayVal([]*jsonx.Value{suspectUpd}))
	n.handleMessage(MaelstromEnvelope{Src: "n0", Dest: "n2", Body: ping})

	// Also inject Dead rumor at inc 1 -> n2 must refute to Alive at inc 2!
	deadUpd := jsonx.ObjectVal()
	deadUpd.ObjSet("node", jsonx.StringVal("n2"))
	deadUpd.ObjSet("state", jsonx.StringVal("dead"))
	deadUpd.ObjSet("inc", jsonx.IntVal(1))

	ping2 := jsonx.ObjectVal()
	ping2.ObjSet("type", jsonx.StringVal("swim_ping"))
	ping2.ObjSet("seq", jsonx.IntVal(11))
	ping2.ObjSet("updates", jsonx.ArrayVal([]*jsonx.Value{deadUpd}))
	n.handleMessage(MaelstromEnvelope{Src: "n1", Dest: "n2", Body: ping2})

	n.mu.Lock()
	inc := n.membership.SelfIncarnation
	rec, _ := n.membership.Members.Get("n2")
	state := rec.State
	n.mu.Unlock()

	if inc != 2 || state != Alive {
		t.Fatalf("expected SelfIncarnation=2 State=alive after suspect(0)+dead(1) refutations, got inc=%d state=%s", inc, state)
	}

	// Concurrent ticks + broadcasts + pings under -race
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				b := jsonx.ObjectVal()
				b.ObjSet("type", jsonx.StringVal("broadcast"))
				b.ObjSet("msg_id", jsonx.IntVal(int64(id*100+i)))
				b.ObjSet("message", jsonx.IntVal(int64(id*100+i)))
				n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n2", Body: b})

				tk := jsonx.ObjectVal()
				tk.ObjSet("type", jsonx.StringVal("swim_tick"))
				n.handleMessage(MaelstromEnvelope{Src: "c0", Dest: "n2", Body: tk})
			}
		}(g)
	}
	wg.Wait()
}

type lockedBuf struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
