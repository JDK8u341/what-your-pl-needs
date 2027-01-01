package raftx

import (
	"io"
	"testing"
)

func TestSnapshotCodecAndFigure8Safety(t *testing.T) {
	sm := NewKVStateMachine()
	sm.Apply([]byte(`{"op":"write","key":"k1","value":123}`))
	sm.Apply([]byte(`{"op":"cas","key":"k1","from":123,"to":456}`))

	raw := sm.SnapshotData()
	blob, err := encodeSnapshotFile(42, 3, raw)
	if err != nil {
		t.Fatal(err)
	}
	li, lt, gotSM, err := decodeSnapshotFile(blob)
	if err != nil || li != 42 || lt != 3 {
		t.Fatalf("decodeSnapshotFile: li=%d lt=%d err=%v", li, lt, err)
	}
	sm2 := NewKVStateMachine()
	if err := sm2.RestoreSnapshot(gotSM); err != nil {
		t.Fatal(err)
	}
	v, ok := sm2.Read(`"k1"`)
	if !ok || v != "456" {
		t.Fatalf("restored k1 = (%q, %v), want 456", v, ok)
	}

	// Figure 8 rule unit check: leader in term 4 MUST NOT commit term-2 entry directly until term-4 entry replicates
	n := NewRaftNode(Config{DataDir: t.TempDir()}, io.Discard)
	n.nodeID = "n0"
	n.nodeIDs = []string{"n0", "n1", "n2"}
	n.peers = []string{"n1", "n2"}
	n.role = RoleLeader
	n.currentTerm = 4
	n.log = []LogEntry{
		{Index: 1, Term: 2, Cmd: []byte(`{"op":"write","key":"a","value":1}`)},
	}
	n.matchIndex.Put("n1", 1)
	n.advanceCommitIndexLocked()
	if n.commitIndex != 0 {
		t.Fatalf("Figure 8 violated: committed term-2 entry directly in term 4! commitIndex=%d", n.commitIndex)
	}
	// Now replicate a term-4 entry to majority -> BOTH index 1 and 2 commit!
	n.log = append(n.log, LogEntry{Index: 2, Term: 4, Cmd: []byte(`{"op":"noop"}`)})
	n.matchIndex.Put("n1", 2)
	n.advanceCommitIndexLocked()
	if n.commitIndex != 2 {
		t.Fatalf("expected commitIndex=2 after currentTerm majority, got %d", n.commitIndex)
	}
}
