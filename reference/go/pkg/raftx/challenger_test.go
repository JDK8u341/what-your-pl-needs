package raftx

import (
	"io"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func buildInstallSnapshotBody(term, lastIdx, lastTerm uint64, snapBytes []byte) *jsonx.Value {
	b := jsonx.ObjectVal()
	b.ObjSet("type", jsonx.StringVal("install_snapshot"))
	b.ObjSet("term", jsonx.UintVal(term))
	b.ObjSet("leader_id", jsonx.StringVal("n0"))
	b.ObjSet("last_included_index", jsonx.UintVal(lastIdx))
	b.ObjSet("last_included_term", jsonx.UintVal(lastTerm))
	b.ObjSet("offset", jsonx.IntVal(0))
	b.ObjSet("data", jsonx.StringVal(binx.Base64Encode(snapBytes, false, false)))
	b.ObjSet("done", jsonx.BoolVal(true))
	b.ObjSet("hb_seq", jsonx.UintVal(1))
	return b
}

// Probe 1: InstallSnapshot when follower's log has entry at lastIncludedIndex with CONFLICTING term
// MUST discard the entire log (including suffix entries after lastIncludedIndex), NOT retain conflicting entries!
func TestChallengerInstallSnapshotConflictingTermDiscardsSuffix(t *testing.T) {
	dir := t.TempDir()
	n := NewRaftNode(Config{DataDir: dir}, io.Discard)

	initBody := jsonx.ObjectVal()
	initBody.ObjSet("type", jsonx.StringVal("init"))
	initBody.ObjSet("msg_id", jsonx.IntVal(1))
	initBody.ObjSet("node_id", jsonx.StringVal("n1"))
	initBody.ObjSet("node_ids", jsonx.ArrayVal([]*jsonx.Value{
		jsonx.StringVal("n0"), jsonx.StringVal("n1"), jsonx.StringVal("n2"),
	}))
	n.handleMessage("c0", initBody)

	// Populate follower log with term 2 entries at indices 1, 2, 3 (persisted in WAL too)
	defer func() {
		n.mu.Lock()
		if n.wal != nil {
			_ = n.wal.Close()
			n.wal = nil
		}
		n.mu.Unlock()
	}()
	n.mu.Lock()
	n.currentTerm = 2
	n.log = []LogEntry{
		{Index: 1, Term: 2, Cmd: []byte(`{"op":"write","key":"x","value":1}`)},
		{Index: 2, Term: 2, Cmd: []byte(`{"op":"write","key":"x","value":2}`)},
		{Index: 3, Term: 2, Cmd: []byte(`{"op":"write","key":"x","value":3}`)},
	}
	for _, e := range n.log {
		_ = n.wal.Put(formatLogKey(e.Index), encodeLogEntry(e), true)
	}
	n.mu.Unlock()

	// Leader in term 3 sends InstallSnapshot with lastIncludedIndex=2, lastIncludedTerm=3 (CONFLICTS with follower's Index 2 Term 2!)
	sm := NewKVStateMachine()
	sm.Apply([]byte(`{"op":"write","key":"k","value":99}`))
	snapBytes, err := encodeSnapshotFile(2, 3, sm.SnapshotData())
	if err != nil {
		t.Fatal(err)
	}
	n.handleMessage("n0", buildInstallSnapshotBody(3, 2, 3, snapBytes))

	n.mu.Lock()
	logLen := len(n.log)
	var remaining []LogEntry
	remaining = append(remaining, n.log...)
	lastIncIdx := n.lastIncludedIndex
	lastIncTerm := n.lastIncludedTerm
	n.mu.Unlock()

	if lastIncIdx != 2 || lastIncTerm != 3 {
		t.Fatalf("expected snapshot base (2, 3), got (%d, %d)", lastIncIdx, lastIncTerm)
	}
	if logLen != 0 {
		t.Fatalf("RAFT §7 VIOLATION: follower retained conflicting suffix entries after InstallSnapshot with mismatched term at lastIncludedIndex=2: log=%+v", remaining)
	}

	// Also verify WAL does NOT resurrect the discarded entry 3 on restart!
	n.mu.Lock()
	_ = n.wal.Close()
	n.wal = nil
	n.mu.Unlock()

	n2 := NewRaftNode(Config{DataDir: dir}, io.Discard)
	n2.handleMessage("c0", initBody)
	n2.mu.Lock()
	reloadedLen := len(n2.log)
	reloadedLog := append([]LogEntry(nil), n2.log...)
	_ = n2.wal.Close()
	n2.mu.Unlock()
	if reloadedLen != 0 {
		t.Fatalf("WAL RESURRECTION AFTER INSTALL_SNAPSHOT: restarted follower reloaded conflicting log entries: %+v", reloadedLog)
	}
}

// Probe 2: InstallSnapshot when follower's log has entry at lastIncludedIndex with MATCHING term
// MUST retain suffix entries following lastIncludedIndex.
func TestChallengerInstallSnapshotMatchingTermRetainsSuffix(t *testing.T) {
	dir := t.TempDir()
	n := NewRaftNode(Config{DataDir: dir}, io.Discard)
	initBody := jsonx.ObjectVal()
	initBody.ObjSet("type", jsonx.StringVal("init"))
	initBody.ObjSet("msg_id", jsonx.IntVal(1))
	initBody.ObjSet("node_id", jsonx.StringVal("n1"))
	initBody.ObjSet("node_ids", jsonx.ArrayVal([]*jsonx.Value{
		jsonx.StringVal("n0"), jsonx.StringVal("n1"), jsonx.StringVal("n2"),
	}))
	n.handleMessage("c0", initBody)

	n.mu.Lock()
	n.currentTerm = 3
	n.log = []LogEntry{
		{Index: 1, Term: 2, Cmd: []byte(`{"op":"write","key":"x","value":1}`)},
		{Index: 2, Term: 3, Cmd: []byte(`{"op":"write","key":"x","value":2}`)},
		{Index: 3, Term: 3, Cmd: []byte(`{"op":"write","key":"x","value":3}`)},
	}
	for _, e := range n.log {
		_ = n.wal.Put(formatLogKey(e.Index), encodeLogEntry(e), true)
	}
	n.mu.Unlock()

	sm := NewKVStateMachine()
	sm.Apply([]byte(`{"op":"write","key":"x","value":2}`))
	snapBytes, err := encodeSnapshotFile(2, 3, sm.SnapshotData())
	if err != nil {
		t.Fatal(err)
	}
	n.handleMessage("n0", buildInstallSnapshotBody(3, 2, 3, snapBytes))

	n.mu.Lock()
	defer func() {
		if n.wal != nil {
			_ = n.wal.Close()
		}
		n.mu.Unlock()
	}()
	if len(n.log) != 1 || n.log[0].Index != 3 || n.log[0].Term != 3 {
		t.Fatalf("expected matching suffix entry [Index:3 Term:3] retained, got %+v", n.log)
	}
}

// Probe 3: Figure 8 commit rule across 5-node cluster (majority=3) with stale-term entries.
func TestChallengerFigure8FiveNodeCommitRule(t *testing.T) {
	n := NewRaftNode(Config{DataDir: t.TempDir()}, io.Discard)
	n.nodeID = "n0"
	n.nodeIDs = []string{"n0", "n1", "n2", "n3", "n4"}
	n.peers = []string{"n1", "n2", "n3", "n4"}
	n.role = RoleLeader
	n.currentTerm = 5
	n.log = []LogEntry{
		{Index: 1, Term: 2, Cmd: []byte(`{"op":"write","key":"k","value":1}`)},
		{Index: 2, Term: 3, Cmd: []byte(`{"op":"write","key":"k","value":2}`)},
	}
	// Replicated to 3/5 nodes (n0, n1, n2)
	n.matchIndex.Put("n1", 2)
	n.matchIndex.Put("n2", 2)
	n.advanceCommitIndexLocked()
	if n.commitIndex != 0 {
		t.Fatalf("Figure 8 violation: term-5 leader committed prior-term entries directly: commitIndex=%d", n.commitIndex)
	}

	// Add term-5 entry at index 3, replicated to only 2/5 (n0, n1) -> still must NOT commit
	n.log = append(n.log, LogEntry{Index: 3, Term: 5, Cmd: []byte(`{"op":"noop"}`)})
	n.matchIndex.Put("n1", 3)
	n.advanceCommitIndexLocked()
	if n.commitIndex != 0 {
		t.Fatalf("committed with only 2/5 replicas: commitIndex=%d", n.commitIndex)
	}

	// Replicate index 3 to n2 (3/5 majority in currentTerm=5) -> commits 1, 2, AND 3!
	n.matchIndex.Put("n2", 3)
	n.advanceCommitIndexLocked()
	if n.commitIndex != 3 {
		t.Fatalf("expected commitIndex=3 once currentTerm majority reached, got %d", n.commitIndex)
	}
}
