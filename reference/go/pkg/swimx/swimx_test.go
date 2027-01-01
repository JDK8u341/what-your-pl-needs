package swimx

import (
	"bytes"
	"testing"
	"time"
)

func TestSWIMSelfRefutationAndPrecedence(t *testing.T) {
	m := NewSWIMMembership("n2", []string{"n0", "n1", "n2"})
	now := time.Now()

	// Suspect n2 at inc=0 -> self-refutes to Alive at inc=1
	if !m.ApplyUpdate(SWIMUpdate{NodeID: "n2", State: Suspect, Incarnation: 0}, now) {
		t.Fatal("expected self refutation")
	}
	if m.SelfIncarnation != 1 {
		t.Fatalf("SelfIncarnation = %d, want 1", m.SelfIncarnation)
	}
	rec, _ := m.Members.Get("n2")
	if rec.State != Alive || rec.Incarnation != 1 {
		t.Fatalf("n2 record = %+v", rec)
	}

	// Suspect n1 at inc=0, then Dead at inc=0 -> Dead > Suspect
	m.ApplyUpdate(SWIMUpdate{NodeID: "n1", State: Suspect, Incarnation: 0}, now)
	m.ApplyUpdate(SWIMUpdate{NodeID: "n1", State: Dead, Incarnation: 0}, now)
	r1, _ := m.Members.Get("n1")
	if r1.State != Dead {
		t.Fatalf("expected n1 dead, got %v", r1.State)
	}
	// Stale Alive at inc=0 ignored, Alive at inc=1 overrides
	m.ApplyUpdate(SWIMUpdate{NodeID: "n1", State: Alive, Incarnation: 0}, now)
	if r1.State != Dead {
		t.Fatalf("stale alive must not override dead at same inc")
	}
	m.ApplyUpdate(SWIMUpdate{NodeID: "n1", State: Alive, Incarnation: 1}, now)
	if r1.State != Alive || r1.Incarnation != 1 {
		t.Fatalf("higher inc alive must override: %+v", r1)
	}
}

func TestBroadcastSpanningTreeBudget(t *testing.T) {
	var buf bytes.Buffer
	n := NewNode(Config{NodeID: "n0"}, &buf)
	ids := make([]string, 25)
	for i := 0; i < 25; i++ {
		ids[i] = string(rune('a' + i))
	}
	n.nodeID = ids[0]
	n.nodeIDs = ids
	n.selfIdx = 0
	n.membership = NewSWIMMembership(ids[0], ids)
	children := n.treeChildrenLocked(ids[0])
	if len(children) != 3 {
		t.Fatalf("expected 3 spanning tree children from root, got %v", children)
	}
}
