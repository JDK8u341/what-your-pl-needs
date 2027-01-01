package raftx

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

// Role enumerates Raft server roles.
type Role uint8

const (
	RoleFollower Role = iota
	RoleCandidate
	RoleLeader
)

func (r Role) String() string {
	switch r {
	case RoleCandidate:
		return "candidate"
	case RoleLeader:
		return "leader"
	default:
		return "follower"
	}
}

// Config configures a persistent RaftNode.
type Config struct {
	DataDir            string
	SnapshotThreshold  int
	SnapshotChunkBytes int
	ElectionMinMs      int64
	ElectionMaxMs      int64
	HeartbeatMs        int64
}

// LogEntry represents one replicated Raft state-machine command.
type LogEntry struct {
	Index uint64
	Term  uint64
	Cmd   []byte // canonical JSON command: {"op":"noop|write|cas", ...}
}

// Snapshot represents a point-in-time compacted state-machine snapshot.
type Snapshot struct {
	LastIncludedIndex uint64
	LastIncludedTerm  uint64
	Data              []byte
}

// StateMachine defines the deterministic state machine interface driven by Raft.
type StateMachine interface {
	Apply(cmd []byte) []byte
	SnapshotData() []byte
	RestoreSnapshot(data []byte) error
}

// KVStateMachine implements a deterministic linearizable KV store for lin-kv.
type KVStateMachine struct {
	mu   sync.Mutex
	data *mapx.Map[string, string] // key -> canonical JSON value string
}

func NewKVStateMachine() *KVStateMachine {
	return &KVStateMachine{data: mapx.NewStringMap[string]()}
}

func (kv *KVStateMachine) Read(key string) (valJSON string, found bool) {
	kv.mu.Lock()
	v, ok := kv.data.Get(key)
	kv.mu.Unlock()
	return v, ok
}

func (kv *KVStateMachine) Apply(raw []byte) []byte {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return []byte(`{"ok":false,"code":13}`)
	}
	opV, _ := v.ObjGet("op")
	if opV == nil || opV.Kind != jsonx.KindString {
		return []byte(`{"ok":false,"code":13}`)
	}
	if opV.Str == "noop" {
		return []byte(`{"ok":true}`)
	}
	kvV, _ := v.ObjGet("key")
	if kvV == nil {
		return []byte(`{"ok":false,"code":13}`)
	}
	keyEnc, _ := jsonx.EncodeCanonicalJCS(kvV)
	keyStr := string(keyEnc)

	kv.mu.Lock()
	defer kv.mu.Unlock()

	switch opV.Str {
	case "write":
		vv, okV := v.ObjGet("value")
		if !okV {
			return []byte(`{"ok":false,"code":13}`)
		}
		valEnc, _ := jsonx.EncodeCanonicalJCS(vv)
		kv.data.Put(keyStr, string(valEnc))
		return []byte(`{"ok":true,"type":"write_ok"}`)

	case "cas":
		fromV, okF := v.ObjGet("from")
		toV, okT := v.ObjGet("to")
		if !okF || !okT {
			return []byte(`{"ok":false,"code":13}`)
		}
		createIfMissing := false
		if cv, okC := v.ObjGet("create_if_not_exists"); okC && cv.Kind == jsonx.KindBool {
			createIfMissing = cv.Bool
		}
		curRaw, exists := kv.data.Get(keyStr)
		if !exists {
			if !createIfMissing {
				return []byte(`{"ok":false,"code":20,"text":"key does not exist"}`)
			}
			toEnc, _ := jsonx.EncodeCanonicalJCS(toV)
			kv.data.Put(keyStr, string(toEnc))
			return []byte(`{"ok":true,"type":"cas_ok"}`)
		}
		fromEnc, _ := jsonx.EncodeCanonicalJCS(fromV)
		if curRaw != string(fromEnc) {
			return []byte(`{"ok":false,"code":22,"text":"precondition failed"}`)
		}
		toEnc, _ := jsonx.EncodeCanonicalJCS(toV)
		kv.data.Put(keyStr, string(toEnc))
		return []byte(`{"ok":true,"type":"cas_ok"}`)
	}
	return []byte(`{"ok":false,"code":13}`)
}

func (kv *KVStateMachine) SnapshotData() []byte {
	kv.mu.Lock()
	var keys []string
	kv.data.ForEach(func(k string, _ string) { keys = append(keys, k) })
	sortx.SortStable(keys, coreio.CompareStrings)
	arr := make([]*cborx.Value, 0, len(keys)*2)
	for _, k := range keys {
		val, _ := kv.data.Get(k)
		arr = append(arr,
			&cborx.Value{Kind: cborx.KindText, Text: k},
			&cborx.Value{Kind: cborx.KindText, Text: val},
		)
	}
	kv.mu.Unlock()
	b, _ := cborx.EncodeCanonical(&cborx.Value{Kind: cborx.KindArray, Array: arr})
	return b
}

func (kv *KVStateMachine) RestoreSnapshot(data []byte) error {
	if len(data) == 0 {
		kv.mu.Lock()
		kv.data = mapx.NewStringMap[string]()
		kv.mu.Unlock()
		return nil
	}
	v, err := cborx.Decode(data)
	if err != nil || v.Kind != cborx.KindArray || len(v.Array)%2 != 0 {
		return errors.New("raftx: invalid kv snapshot cbor")
	}
	m := mapx.NewStringMapCap[string](len(v.Array) / 2)
	for i := 0; i < len(v.Array); i += 2 {
		m.Put(v.Array[i].Text, v.Array[i+1].Text)
	}
	kv.mu.Lock()
	kv.data = m
	kv.mu.Unlock()
	return nil
}

type applyWaiter struct {
	term uint64
	ch   chan []byte
}

type readIndexWaiter struct {
	readIdx uint64
	hbSeq   uint64
	term    uint64
	acks    *mapx.Map[string, bool]
	done    bool
	ch      chan error
}

type snapRecvState struct {
	lastIdx  uint64
	lastTerm uint64
	buf      bytes.Buffer
}

// RaftNode implements a persistent linearizable Raft consensus node over Maelstrom stdio.
type RaftNode struct {
	cfg     Config
	dataDir string
	wal     *walx.DB

	mu                sync.Mutex
	nodeID            string
	nodeIDs           []string
	peers             []string
	role              Role
	currentTerm       uint64
	votedFor          string
	log               []LogEntry // log[0] has Index = lastIncludedIndex + 1
	lastIncludedIndex uint64
	lastIncludedTerm  uint64
	snapshotBytes     []byte // raw compressed snapshot file bytes

	commitIndex    uint64
	lastApplied    uint64
	noopIndex      uint64
	nextIndex      *mapx.Map[string, uint64]
	matchIndex     *mapx.Map[string, uint64]
	votesReceived  *mapx.Map[string, bool]
	snapNextOffset *mapx.Map[string, int]

	nextHBSeq   uint64
	hbAcked     *mapx.Map[string, uint64] // peer -> max hbSeq acked in currentTerm
	readWaiters []*readIndexWaiter
	applyWait   *mapx.Map[uint64, *applyWaiter]
	snapRecv    *snapRecvState

	sm               StateMachine
	kv               *KVStateMachine
	rng              *logx.SplitMix64
	electionDeadline time.Time
	lastHeartbeat    time.Time

	outW      io.Writer
	outMu     sync.Mutex
	stopCh    chan struct{}
	closeOnce sync.Once
}

func u64Hash(k uint64) uint64 {
	x := k ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func u64Eq(a, b uint64) bool { return a == b }

func formatLogKey(idx uint64) string {
	s := coreio.FormatUintDecimal(idx)
	for len(s) < 16 {
		s = "0" + s
	}
	return "log:" + s
}

func encodeLogEntry(e LogEntry) []byte {
	buf := make([]byte, 16+len(e.Cmd))
	cborx.WriteBE64(buf[0:8], e.Index)
	cborx.WriteBE64(buf[8:16], e.Term)
	copy(buf[16:], e.Cmd)
	return buf
}

func decodeLogEntry(b []byte) (LogEntry, error) {
	if len(b) < 16 {
		return LogEntry{}, errors.New("short log entry")
	}
	return LogEntry{
		Index: cborx.ReadBE64(b[0:8]),
		Term:  cborx.ReadBE64(b[8:16]),
		Cmd:   append([]byte(nil), b[16:]...),
	}, nil
}

func encodeSnapshotFile(lastIdx, lastTerm uint64, smData []byte) ([]byte, error) {
	raw := make([]byte, 16+len(smData))
	cborx.WriteBE64(raw[0:8], lastIdx)
	cborx.WriteBE64(raw[8:16], lastTerm)
	copy(raw[16:], smData)

	var gz bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(raw))
	bw := coreio.NewBufWriter(&gz)
	if err := deflatex.CompressGzip(br, bw, 1); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}

	gzBytes := gz.Bytes()
	out := make([]byte, 8+len(gzBytes))
	copy(out[0:4], "WSNP")
	cborx.WriteBE32(out[4:8], crcx.SumCRC32(gzBytes))
	copy(out[8:], gzBytes)
	return out, nil
}

func decodeSnapshotFile(fileBytes []byte) (lastIdx, lastTerm uint64, smData []byte, err error) {
	if len(fileBytes) < 8 || string(fileBytes[0:4]) != "WSNP" {
		return 0, 0, nil, errors.New("raftx: bad snapshot magic")
	}
	expCRC := cborx.ReadBE32(fileBytes[4:8])
	gzBytes := fileBytes[8:]
	if crcx.SumCRC32(gzBytes) != expCRC {
		return 0, 0, nil, errors.New("raftx: snapshot crc mismatch")
	}
	var raw bytes.Buffer
	br := coreio.NewBufReader(bytes.NewReader(gzBytes))
	bw := coreio.NewBufWriter(&raw)
	if err := deflatex.DecompressGzip(br, bw, 64*1024*1024); err != nil {
		return 0, 0, nil, err
	}
	if err := bw.Flush(); err != nil {
		return 0, 0, nil, err
	}
	rb := raw.Bytes()
	if len(rb) < 16 {
		return 0, 0, nil, errors.New("raftx: truncated snapshot header")
	}
	return cborx.ReadBE64(rb[0:8]), cborx.ReadBE64(rb[8:16]), rb[16:], nil
}

func NewRaftNode(cfg Config, outW io.Writer) *RaftNode {
	if cfg.SnapshotThreshold <= 0 {
		cfg.SnapshotThreshold = 200
	}
	if cfg.SnapshotChunkBytes <= 0 {
		cfg.SnapshotChunkBytes = 16384
	}
	if cfg.ElectionMinMs <= 0 {
		cfg.ElectionMinMs = 150
	}
	if cfg.ElectionMaxMs < cfg.ElectionMinMs {
		cfg.ElectionMaxMs = cfg.ElectionMinMs + 150
	}
	if cfg.HeartbeatMs <= 0 {
		cfg.HeartbeatMs = 50
	}
	kv := NewKVStateMachine()
	var seedBuf [8]byte
	_ = logx.SystemEntropy{}.ReadBytes(seedBuf[:])
	seed := cborx.ReadBE64(seedBuf[:])
	if seed == 0 {
		seed = 0x52414654
	}
	return &RaftNode{
		cfg:            cfg,
		nextIndex:      mapx.NewStringMap[uint64](),
		matchIndex:     mapx.NewStringMap[uint64](),
		votesReceived:  mapx.NewStringMap[bool](),
		snapNextOffset: mapx.NewStringMap[int](),
		hbAcked:        mapx.NewStringMap[uint64](),
		applyWait:      mapx.New[uint64, *applyWaiter](u64Hash, u64Eq),
		sm:             kv,
		kv:             kv,
		rng:            logx.NewSplitMix64(seed),
		outW:           outW,
		stopCh:         make(chan struct{}),
	}
}

func (n *RaftNode) initStorageLocked(nodeID string) error {
	if n.wal != nil {
		return nil
	}
	dir := n.cfg.DataDir
	if dir == "" {
		dir = "raft_" + nodeID
	}
	n.dataDir = dir
	walDir := filepath.Join(dir, "wal")
	db, err := walx.Open(walDir, walx.Options{MaxSegBytes: 4 * 1024 * 1024})
	if err != nil {
		return err
	}
	n.wal = db

	if v, err := db.Get("meta:term"); err == nil {
		if t, ok := coreio.ParseUint64(string(v)); ok {
			n.currentTerm = t
		}
	}
	if v, err := db.Get("meta:voted_for"); err == nil {
		n.votedFor = string(v)
	}

	snapPath := filepath.Join(dir, "snapshot.dat")
	if sb, err := os.ReadFile(snapPath); err == nil {
		li, lt, smData, derr := decodeSnapshotFile(sb)
		if derr == nil {
			if rerr := n.sm.RestoreSnapshot(smData); rerr == nil {
				n.snapshotBytes = sb
				n.lastIncludedIndex = li
				n.lastIncludedTerm = lt
				n.commitIndex = li
				n.lastApplied = li
			}
		}
	}

	entries, err := db.ScanPrefix("log:")
	if err == nil {
		for _, ent := range entries {
			le, derr := decodeLogEntry(ent.Value)
			if derr == nil && le.Index > n.lastIncludedIndex {
				n.log = append(n.log, le)
			}
		}
		sortx.SortStable(n.log, func(a, b LogEntry) int {
			if a.Index < b.Index {
				return -1
			}
			if a.Index > b.Index {
				return 1
			}
			return 0
		})
	}
	return nil
}

func (n *RaftNode) persistMetaLocked(doSync bool) {
	if n.wal == nil {
		return
	}
	_ = n.wal.Put("meta:term", []byte(coreio.FormatUintDecimal(n.currentTerm)), false)
	_ = n.wal.Put("meta:voted_for", []byte(n.votedFor), doSync)
}

func (n *RaftNode) lastLogIndexLocked() uint64 {
	if len(n.log) == 0 {
		return n.lastIncludedIndex
	}
	return n.log[len(n.log)-1].Index
}

func (n *RaftNode) termAtLocked(idx uint64) uint64 {
	if idx == n.lastIncludedIndex {
		return n.lastIncludedTerm
	}
	if idx < n.lastIncludedIndex || idx > n.lastLogIndexLocked() {
		return 0
	}
	phys := int(idx - n.lastIncludedIndex - 1)
	if phys < 0 || phys >= len(n.log) {
		return 0
	}
	return n.log[phys].Term
}

func (n *RaftNode) entryAtLocked(idx uint64) (LogEntry, bool) {
	if idx <= n.lastIncludedIndex || idx > n.lastLogIndexLocked() {
		return LogEntry{}, false
	}
	phys := int(idx - n.lastIncludedIndex - 1)
	if phys < 0 || phys >= len(n.log) {
		return LogEntry{}, false
	}
	return n.log[phys], true
}

func (n *RaftNode) resetElectionTimerLocked(now time.Time) {
	span := n.cfg.ElectionMaxMs - n.cfg.ElectionMinMs
	if span < 1 {
		span = 1
	}
	durMs := n.cfg.ElectionMinMs + int64(n.rng.NextUint64()%uint64(span+1))
	n.electionDeadline = now.Add(time.Duration(durMs) * time.Millisecond)
}

func (n *RaftNode) sendMsg(dest string, body *jsonx.Value) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("src", jsonx.StringVal(n.nodeID))
	obj.ObjSet("dest", jsonx.StringVal(dest))
	obj.ObjSet("body", body)
	b, err := jsonx.EncodeCanonicalJCS(obj)
	if err != nil {
		return
	}
	b = append(b, '\n')
	n.outMu.Lock()
	defer n.outMu.Unlock()
	for len(b) > 0 {
		wn, werr := n.outW.Write(b)
		if wn > 0 {
			b = b[wn:]
		}
		if werr != nil {
			return
		}
	}
	if f, ok := n.outW.(*os.File); ok {
		_ = f.Sync()
	}
}

func (n *RaftNode) sendErrorReply(dest string, inReplyTo int64, code int, text string) {
	b := jsonx.ObjectVal()
	b.ObjSet("type", jsonx.StringVal("error"))
	if inReplyTo >= 0 {
		b.ObjSet("in_reply_to", jsonx.IntVal(inReplyTo))
	}
	b.ObjSet("code", jsonx.IntVal(int64(code)))
	b.ObjSet("text", jsonx.StringVal(text))
	n.sendMsg(dest, b)
}

func (n *RaftNode) stepDownLocked(newTerm uint64, now time.Time) {
	n.currentTerm = newTerm
	n.votedFor = ""
	n.role = RoleFollower
	n.persistMetaLocked(true)
	n.resetElectionTimerLocked(now)
	// Fail any pending read/apply waiters from previous term leadership
	n.failWaitersLocked("stepped down")
}

func (n *RaftNode) failWaitersLocked(reason string) {
	for _, rw := range n.readWaiters {
		if !rw.done {
			rw.done = true
			rw.ch <- errors.New(reason)
		}
	}
	n.readWaiters = nil
	if n.applyWait != nil {
		errJSON := []byte(`{"ok":false,"code":11,"text":"stepped down"}`)
		n.applyWait.ForEach(func(_ uint64, aw *applyWaiter) {
			if aw != nil {
				select {
				case aw.ch <- errJSON:
				default:
				}
			}
		})
		n.applyWait = mapx.New[uint64, *applyWaiter](u64Hash, u64Eq)
	}
}

func (n *RaftNode) startElectionLocked(now time.Time) {
	if len(n.nodeIDs) == 0 {
		return
	}
	n.role = RoleCandidate
	n.currentTerm++
	n.votedFor = n.nodeID
	n.persistMetaLocked(true)
	n.votesReceived = mapx.NewStringMap[bool]()
	n.votesReceived.Put(n.nodeID, true)
	n.resetElectionTimerLocked(now)

	lastIdx := n.lastLogIndexLocked()
	lastTerm := n.termAtLocked(lastIdx)

	if n.votesReceived.Len()*2 > len(n.nodeIDs) {
		n.becomeLeaderLocked(now)
		return
	}

	for _, peer := range n.peers {
		b := jsonx.ObjectVal()
		b.ObjSet("type", jsonx.StringVal("request_vote"))
		b.ObjSet("term", jsonx.UintVal(n.currentTerm))
		b.ObjSet("candidate_id", jsonx.StringVal(n.nodeID))
		b.ObjSet("last_log_index", jsonx.UintVal(lastIdx))
		b.ObjSet("last_log_term", jsonx.UintVal(lastTerm))
		n.sendMsg(peer, b)
	}
}

func (n *RaftNode) becomeLeaderLocked(now time.Time) {
	n.role = RoleLeader
	n.lastHeartbeat = now
	n.hbAcked = mapx.NewStringMap[uint64]()
	lastIdx := n.lastLogIndexLocked()
	for _, peer := range n.peers {
		n.nextIndex.Put(peer, lastIdx+1)
		n.matchIndex.Put(peer, 0)
		n.snapNextOffset.Put(peer, 0)
	}

	// Append noop entry in currentTerm so Figure 8 prior-term entries & ReadIndex commit safely!
	noopIdx := lastIdx + 1
	noopEntry := LogEntry{Index: noopIdx, Term: n.currentTerm, Cmd: []byte(`{"op":"noop"}`)}
	n.log = append(n.log, noopEntry)
	if n.wal != nil {
		_ = n.wal.Put(formatLogKey(noopIdx), encodeLogEntry(noopEntry), true)
	}
	n.noopIndex = noopIdx
	n.advanceCommitIndexLocked()
	n.broadcastAppendEntriesLocked(now)
}

func (n *RaftNode) broadcastAppendEntriesLocked(now time.Time) {
	n.lastHeartbeat = now
	n.nextHBSeq++
	hbSeq := n.nextHBSeq
	for _, peer := range n.peers {
		n.sendReplicationToPeerLocked(peer, hbSeq)
	}
	n.checkReadWaitersLocked()
}

func (n *RaftNode) sendReplicationToPeerLocked(peer string, hbSeq uint64) {
	ni, ok := n.nextIndex.Get(peer)
	if !ok {
		ni = n.lastLogIndexLocked() + 1
		n.nextIndex.Put(peer, ni)
	}
	if ni <= n.lastIncludedIndex {
		// Send snapshot chunk
		off, _ := n.snapNextOffset.Get(peer)
		if off < 0 || off >= len(n.snapshotBytes) {
			off = 0
		}
		end := off + n.cfg.SnapshotChunkBytes
		if end > len(n.snapshotBytes) {
			end = len(n.snapshotBytes)
		}
		done := end == len(n.snapshotBytes)
		chunk := n.snapshotBytes[off:end]
		b := jsonx.ObjectVal()
		b.ObjSet("type", jsonx.StringVal("install_snapshot"))
		b.ObjSet("term", jsonx.UintVal(n.currentTerm))
		b.ObjSet("leader_id", jsonx.StringVal(n.nodeID))
		b.ObjSet("last_included_index", jsonx.UintVal(n.lastIncludedIndex))
		b.ObjSet("last_included_term", jsonx.UintVal(n.lastIncludedTerm))
		b.ObjSet("offset", jsonx.IntVal(int64(off)))
		b.ObjSet("data", jsonx.StringVal(binx.Base64Encode(chunk, false, false)))
		b.ObjSet("done", jsonx.BoolVal(done))
		b.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
		n.sendMsg(peer, b)
		return
	}

	prevIdx := ni - 1
	prevTerm := n.termAtLocked(prevIdx)
	lastIdx := n.lastLogIndexLocked()
	var entriesArr []*jsonx.Value
	maxBatch := 64
	for idx := ni; idx <= lastIdx && len(entriesArr) < maxBatch; idx++ {
		ent, okE := n.entryAtLocked(idx)
		if !okE {
			break
		}
		eo := jsonx.ObjectVal()
		eo.ObjSet("index", jsonx.UintVal(ent.Index))
		eo.ObjSet("term", jsonx.UintVal(ent.Term))
		eo.ObjSet("cmd", jsonx.StringVal(string(ent.Cmd)))
		entriesArr = append(entriesArr, eo)
	}

	b := jsonx.ObjectVal()
	b.ObjSet("type", jsonx.StringVal("append_entries"))
	b.ObjSet("term", jsonx.UintVal(n.currentTerm))
	b.ObjSet("leader_id", jsonx.StringVal(n.nodeID))
	b.ObjSet("prev_log_index", jsonx.UintVal(prevIdx))
	b.ObjSet("prev_log_term", jsonx.UintVal(prevTerm))
	b.ObjSet("entries", jsonx.ArrayVal(entriesArr))
	b.ObjSet("leader_commit", jsonx.UintVal(n.commitIndex))
	b.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
	n.sendMsg(peer, b)
}

func (n *RaftNode) advanceCommitIndexLocked() {
	if n.role != RoleLeader {
		return
	}
	total := len(n.nodeIDs)
	lastIdx := n.lastLogIndexLocked()
	for idx := lastIdx; idx > n.commitIndex; idx-- {
		// §5.4.2 Figure 8 Safety Rule: ONLY commit entries from currentTerm directly!
		if n.termAtLocked(idx) != n.currentTerm {
			continue
		}
		count := 1 // self
		for _, peer := range n.peers {
			if mi, ok := n.matchIndex.Get(peer); ok && mi >= idx {
				count++
			}
		}
		if count*2 > total {
			n.commitIndex = idx
			break
		}
	}
	n.applyCommittedLocked()
}

func (n *RaftNode) applyCommittedLocked() {
	for n.lastApplied < n.commitIndex {
		nextIdx := n.lastApplied + 1
		ent, ok := n.entryAtLocked(nextIdx)
		if !ok {
			break
		}
		res := n.sm.Apply(ent.Cmd)
		n.lastApplied = nextIdx
		if w, hasW := n.applyWait.Delete(nextIdx); hasW && w != nil {
			if w.term == ent.Term {
				w.ch <- res
			} else {
				w.ch <- []byte(`{"ok":false,"code":11,"text":"term changed"}`)
			}
		}
	}
	n.checkReadWaitersLocked()
	n.maybeSnapshotLocked()
}

func (n *RaftNode) maybeSnapshotLocked() {
	if n.lastApplied <= n.lastIncludedIndex {
		return
	}
	if int(n.lastApplied-n.lastIncludedIndex) < n.cfg.SnapshotThreshold {
		return
	}
	snapIdx := n.lastApplied
	snapTerm := n.termAtLocked(snapIdx)
	smData := n.sm.SnapshotData()
	fileBytes, err := encodeSnapshotFile(snapIdx, snapTerm, smData)
	if err != nil {
		return
	}
	if n.dataDir != "" {
		_ = os.MkdirAll(n.dataDir, 0o755)
		tmpPath := filepath.Join(n.dataDir, "snapshot.tmp")
		finalPath := filepath.Join(n.dataDir, "snapshot.dat")
		if f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
			_, _ = f.Write(fileBytes)
			_ = f.Sync()
			_ = f.Close()
			_ = os.Rename(tmpPath, finalPath)
		}
	}

	cut := int(snapIdx - n.lastIncludedIndex)
	if cut > len(n.log) {
		cut = len(n.log)
	}
	oldStart := n.lastIncludedIndex + 1
	n.log = append([]LogEntry(nil), n.log[cut:]...)
	n.snapshotBytes = fileBytes
	n.lastIncludedIndex = snapIdx
	n.lastIncludedTerm = snapTerm

	if n.wal != nil {
		for idx := oldStart; idx <= snapIdx; idx++ {
			_ = n.wal.Delete(formatLogKey(idx), false)
		}
		_ = n.wal.Sync()
		_, _ = n.wal.Compact()
	}
}

func (n *RaftNode) checkReadWaitersLocked() {
	if len(n.readWaiters) == 0 || n.role != RoleLeader {
		return
	}
	total := len(n.nodeIDs)
	var rem []*readIndexWaiter
	for _, rw := range n.readWaiters {
		if rw.done {
			continue
		}
		if rw.term != n.currentTerm {
			rw.done = true
			rw.ch <- errors.New("term changed")
			continue
		}
		acks := 1 // self
		for _, peer := range n.peers {
			if seq, ok := n.hbAcked.Get(peer); ok && seq >= rw.hbSeq {
				acks++
			}
		}
		if acks*2 > total && n.lastApplied >= rw.readIdx && n.lastApplied >= n.noopIndex {
			rw.done = true
			rw.ch <- nil
			continue
		}
		rem = append(rem, rw)
	}
	n.readWaiters = rem
}

func (n *RaftNode) handleMessage(src string, body *jsonx.Value) {
	if body == nil {
		return
	}
	tv, ok := body.ObjGet("type")
	if !ok || tv.Kind != jsonx.KindString {
		return
	}
	msgID := int64(-1)
	if mv, okM := body.ObjGet("msg_id"); okM && mv.Kind == jsonx.KindNumber {
		if parsed, okP := coreio.ParseInt64(mv.NumRaw); okP {
			msgID = parsed
		}
	}

	now := time.Now()
	n.mu.Lock()

	switch tv.Str {
	case "init":
		if nv, okN := body.ObjGet("node_id"); okN && nv.Kind == jsonx.KindString {
			n.nodeID = nv.Str
		}
		n.nodeIDs = nil
		n.peers = nil
		if arrV, okA := body.ObjGet("node_ids"); okA && arrV.Kind == jsonx.KindArray {
			for _, el := range arrV.Arr {
				if el.Kind == jsonx.KindString {
					n.nodeIDs = append(n.nodeIDs, el.Str)
					if el.Str != n.nodeID {
						n.peers = append(n.peers, el.Str)
					}
				}
			}
		}
		n.rng = logx.NewSplitMix64(mapx.HashString64(n.nodeID) ^ uint64(time.Now().UnixNano()) ^ 0x52414654)
		_ = n.initStorageLocked(n.nodeID)
		n.role = RoleFollower
		n.resetElectionTimerLocked(now)
		n.mu.Unlock()

		rep := jsonx.ObjectVal()
		rep.ObjSet("type", jsonx.StringVal("init_ok"))
		if msgID >= 0 {
			rep.ObjSet("in_reply_to", jsonx.IntVal(msgID))
		}
		n.sendMsg(src, rep)

	case "request_vote":
		term := getUint(body, "term")
		candID := getStr(body, "candidate_id")
		lastLogIdx := getUint(body, "last_log_index")
		lastLogTerm := getUint(body, "last_log_term")

		if term > n.currentTerm {
			n.stepDownLocked(term, now)
		}
		granted := false
		if term == n.currentTerm && (n.votedFor == "" || n.votedFor == candID) {
			myLastIdx := n.lastLogIndexLocked()
			myLastTerm := n.termAtLocked(myLastIdx)
			upToDate := lastLogTerm > myLastTerm || (lastLogTerm == myLastTerm && lastLogIdx >= myLastIdx)
			if upToDate {
				n.votedFor = candID
				n.persistMetaLocked(true) // fsync BEFORE replying!
				n.resetElectionTimerLocked(now)
				granted = true
			}
		}
		rep := jsonx.ObjectVal()
		rep.ObjSet("type", jsonx.StringVal("request_vote_resp"))
		rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
		rep.ObjSet("vote_granted", jsonx.BoolVal(granted))
		n.mu.Unlock()
		n.sendMsg(src, rep)

	case "request_vote_resp":
		term := getUint(body, "term")
		granted := getBool(body, "vote_granted")
		if term > n.currentTerm {
			n.stepDownLocked(term, now)
			n.mu.Unlock()
			return
		}
		if n.role == RoleCandidate && term == n.currentTerm && granted {
			n.votesReceived.Put(src, true)
			if n.votesReceived.Len()*2 > len(n.nodeIDs) {
				n.becomeLeaderLocked(now)
			}
		}
		n.mu.Unlock()

	case "append_entries":
		term := getUint(body, "term")
		prevIdx := getUint(body, "prev_log_index")
		prevTerm := getUint(body, "prev_log_term")
		leaderCommit := getUint(body, "leader_commit")
		hbSeq := getUint(body, "hb_seq")

		if term < n.currentTerm {
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("append_entries_resp"))
			rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
			rep.ObjSet("success", jsonx.BoolVal(false))
			rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
			n.mu.Unlock()
			n.sendMsg(src, rep)
			return
		}
		if term > n.currentTerm {
			n.stepDownLocked(term, now)
		} else if n.role != RoleFollower {
			n.role = RoleFollower
		}
		n.resetElectionTimerLocked(now)

		if prevIdx < n.lastIncludedIndex {
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("append_entries_resp"))
			rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
			rep.ObjSet("success", jsonx.BoolVal(false))
			rep.ObjSet("conflict_term", jsonx.UintVal(0))
			rep.ObjSet("conflict_index", jsonx.UintVal(n.lastIncludedIndex+1))
			rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
			n.mu.Unlock()
			n.sendMsg(src, rep)
			return
		}

		lastIdx := n.lastLogIndexLocked()
		if prevIdx > lastIdx {
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("append_entries_resp"))
			rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
			rep.ObjSet("success", jsonx.BoolVal(false))
			rep.ObjSet("conflict_term", jsonx.UintVal(0))
			rep.ObjSet("conflict_index", jsonx.UintVal(lastIdx+1))
			rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
			n.mu.Unlock()
			n.sendMsg(src, rep)
			return
		}

		if n.termAtLocked(prevIdx) != prevTerm {
			cterm := n.termAtLocked(prevIdx)
			cidx := prevIdx
			for cidx > n.lastIncludedIndex+1 && n.termAtLocked(cidx-1) == cterm {
				cidx--
			}
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("append_entries_resp"))
			rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
			rep.ObjSet("success", jsonx.BoolVal(false))
			rep.ObjSet("conflict_term", jsonx.UintVal(cterm))
			rep.ObjSet("conflict_index", jsonx.UintVal(cidx))
			rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
			n.mu.Unlock()
			n.sendMsg(src, rep)
			return
		}

		// Merge incoming entries cleanly
		var incoming []LogEntry
		if ev, okE := body.ObjGet("entries"); okE && ev.Kind == jsonx.KindArray {
			for _, el := range ev.Arr {
				incoming = append(incoming, LogEntry{
					Index: getUint(el, "index"),
					Term:  getUint(el, "term"),
					Cmd:   []byte(getStr(el, "cmd")),
				})
			}
		}

		dirty := false
		for i, ent := range incoming {
			if ent.Index <= n.lastIncludedIndex {
				continue
			}
			if ent.Index <= n.lastLogIndexLocked() {
				if n.termAtLocked(ent.Index) != ent.Term {
					oldLast := n.lastLogIndexLocked()
					cut := int(ent.Index - n.lastIncludedIndex - 1)
					n.log = n.log[:cut]
					if n.wal != nil {
						for delIdx := ent.Index; delIdx <= oldLast; delIdx++ {
							_ = n.wal.Delete(formatLogKey(delIdx), false)
						}
					}
					for j := i; j < len(incoming); j++ {
						n.log = append(n.log, incoming[j])
						if n.wal != nil {
							_ = n.wal.Put(formatLogKey(incoming[j].Index), encodeLogEntry(incoming[j]), false)
						}
					}
					dirty = true
					break
				}
			} else {
				n.log = append(n.log, ent)
				if n.wal != nil {
					_ = n.wal.Put(formatLogKey(ent.Index), encodeLogEntry(ent), false)
				}
				dirty = true
			}
		}
		if dirty && n.wal != nil {
			_ = n.wal.Sync() // fsync BEFORE replying!
		}

		if leaderCommit > n.commitIndex {
			newLast := n.lastLogIndexLocked()
			if leaderCommit < newLast {
				n.commitIndex = leaderCommit
			} else {
				n.commitIndex = newLast
			}
			n.applyCommittedLocked()
		}

		matchIdx := n.lastLogIndexLocked()
		rep := jsonx.ObjectVal()
		rep.ObjSet("type", jsonx.StringVal("append_entries_resp"))
		rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
		rep.ObjSet("success", jsonx.BoolVal(true))
		rep.ObjSet("match_index", jsonx.UintVal(matchIdx))
		rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
		n.mu.Unlock()
		n.sendMsg(src, rep)

	case "append_entries_resp":
		term := getUint(body, "term")
		success := getBool(body, "success")
		matchIdx := getUint(body, "match_index")
		cterm := getUint(body, "conflict_term")
		cidx := getUint(body, "conflict_index")
		hbSeq := getUint(body, "hb_seq")

		if term > n.currentTerm {
			n.stepDownLocked(term, now)
			n.mu.Unlock()
			return
		}
		if n.role != RoleLeader || term != n.currentTerm {
			n.mu.Unlock()
			return
		}

		if prevHB, _ := n.hbAcked.Get(src); hbSeq > prevHB {
			n.hbAcked.Put(src, hbSeq)
		}

		if success {
			if curM, _ := n.matchIndex.Get(src); matchIdx > curM {
				n.matchIndex.Put(src, matchIdx)
			}
			if curN, _ := n.nextIndex.Get(src); matchIdx+1 > curN {
				n.nextIndex.Put(src, matchIdx+1)
			}
			n.advanceCommitIndexLocked()
			n.checkReadWaitersLocked()
			// If follower is still behind leader's log, send next batch immediately!
			if ni, _ := n.nextIndex.Get(src); ni <= n.lastLogIndexLocked() {
				n.sendReplicationToPeerLocked(src, hbSeq)
			}
		} else {
			var next uint64 = 1
			if cterm > 0 {
				found := false
				for i := len(n.log) - 1; i >= 0; i-- {
					if n.log[i].Term == cterm {
						next = n.log[i].Index + 1
						found = true
						break
					}
				}
				if !found {
					next = cidx
				}
			} else if cidx > 0 {
				next = cidx
			} else {
				curN, _ := n.nextIndex.Get(src)
				if curN > 1 {
					next = curN - 1
				}
			}
			if next < 1 {
				next = 1
			}
			n.nextIndex.Put(src, next)
			n.sendReplicationToPeerLocked(src, hbSeq)
		}
		n.mu.Unlock()

	case "install_snapshot":
		term := getUint(body, "term")
		lastIncIdx := getUint(body, "last_included_index")
		lastIncTerm := getUint(body, "last_included_term")
		offset := int(getUint(body, "offset"))
		dataStr := getStr(body, "data")
		done := getBool(body, "done")
		hbSeq := getUint(body, "hb_seq")

		if term < n.currentTerm {
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("install_snapshot_resp"))
			rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
			rep.ObjSet("done", jsonx.BoolVal(false))
			rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
			n.mu.Unlock()
			n.sendMsg(src, rep)
			return
		}
		if term > n.currentTerm {
			n.stepDownLocked(term, now)
		} else if n.role != RoleFollower {
			n.role = RoleFollower
		}
		n.resetElectionTimerLocked(now)

		chunk, derr := binx.Base64Decode([]byte(dataStr), false, false, false)
		if derr != nil {
			n.mu.Unlock()
			return
		}
		if offset == 0 || n.snapRecv == nil || n.snapRecv.lastIdx != lastIncIdx || n.snapRecv.lastTerm != lastIncTerm {
			n.snapRecv = &snapRecvState{lastIdx: lastIncIdx, lastTerm: lastIncTerm}
		}
		if n.snapRecv.buf.Len() == offset {
			n.snapRecv.buf.Write(chunk)
		}

		nextOff := n.snapRecv.buf.Len()
		if done {
			fb := append([]byte(nil), n.snapRecv.buf.Bytes()...)
			n.snapRecv = nil
			li, lt, smData, serr := decodeSnapshotFile(fb)
			if serr == nil && li > n.lastIncludedIndex {
				if rerr := n.sm.RestoreSnapshot(smData); rerr == nil {
					if n.dataDir != "" {
						_ = os.MkdirAll(n.dataDir, 0o755)
						tmpPath := filepath.Join(n.dataDir, "snapshot.tmp")
						finalPath := filepath.Join(n.dataDir, "snapshot.dat")
						if f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
							_, _ = f.Write(fb)
							_ = f.Sync()
							_ = f.Close()
							_ = os.Rename(tmpPath, finalPath)
						}
					}
					oldStart := n.lastIncludedIndex + 1
					oldEnd := n.lastLogIndexLocked()
					n.snapshotBytes = fb
					keepSuffix := n.termAtLocked(li) == lt && li <= oldEnd
					n.lastIncludedIndex = li
					n.lastIncludedTerm = lt
					if n.commitIndex < li {
						n.commitIndex = li
					}
					if n.lastApplied < li {
						n.lastApplied = li
					}
					// Keep suffix strictly if lastIncludedIndex exists in log with matching term; else discard entire log
					var kept []LogEntry
					if keepSuffix {
						for _, le := range n.log {
							if le.Index > li {
								kept = append(kept, le)
							}
						}
					}
					n.log = kept
					if n.wal != nil {
						delTo := oldEnd
						if keepSuffix && li < delTo {
							delTo = li
						}
						for idx := oldStart; idx <= delTo; idx++ {
							_ = n.wal.Delete(formatLogKey(idx), false)
						}
						_ = n.wal.Sync()
						_, _ = n.wal.Compact()
					}
				}
			}
		}

		rep := jsonx.ObjectVal()
		rep.ObjSet("type", jsonx.StringVal("install_snapshot_resp"))
		rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
		rep.ObjSet("offset", jsonx.IntVal(int64(nextOff)))
		rep.ObjSet("last_included_index", jsonx.UintVal(lastIncIdx))
		rep.ObjSet("done", jsonx.BoolVal(done))
		rep.ObjSet("hb_seq", jsonx.UintVal(hbSeq))
		n.mu.Unlock()
		n.sendMsg(src, rep)

	case "install_snapshot_resp":
		term := getUint(body, "term")
		done := getBool(body, "done")
		off := int(getUint(body, "offset"))
		li := getUint(body, "last_included_index")
		hbSeq := getUint(body, "hb_seq")

		if term > n.currentTerm {
			n.stepDownLocked(term, now)
			n.mu.Unlock()
			return
		}
		if n.role != RoleLeader || term != n.currentTerm {
			n.mu.Unlock()
			return
		}
		if prevHB, _ := n.hbAcked.Get(src); hbSeq > prevHB {
			n.hbAcked.Put(src, hbSeq)
		}
		n.checkReadWaitersLocked()

		if done {
			n.snapNextOffset.Put(src, 0)
			if curM, _ := n.matchIndex.Get(src); li > curM {
				n.matchIndex.Put(src, li)
			}
			if curN, _ := n.nextIndex.Get(src); li+1 > curN {
				n.nextIndex.Put(src, li+1)
			}
			n.sendReplicationToPeerLocked(src, hbSeq)
		} else {
			n.snapNextOffset.Put(src, off)
			n.sendReplicationToPeerLocked(src, hbSeq)
		}
		n.mu.Unlock()

	case "read":
		if n.role != RoleLeader {
			n.mu.Unlock()
			n.sendErrorReply(src, msgID, 11, "not leader")
			return
		}
		kvV, _ := body.ObjGet("key")
		if kvV == nil {
			n.mu.Unlock()
			n.sendErrorReply(src, msgID, 13, "missing key")
			return
		}
		keyEnc, _ := jsonx.EncodeCanonicalJCS(kvV)
		keyStr := string(keyEnc)

		readIdx := n.commitIndex
		if readIdx < n.noopIndex {
			readIdx = n.noopIndex
		}
		n.nextHBSeq++
		hbSeq := n.nextHBSeq
		rw := &readIndexWaiter{
			readIdx: readIdx,
			hbSeq:   hbSeq,
			term:    n.currentTerm,
			acks:    mapx.NewStringMap[bool](),
			ch:      make(chan error, 1),
		}
		n.readWaiters = append(n.readWaiters, rw)
		n.lastHeartbeat = now
		for _, peer := range n.peers {
			n.sendReplicationToPeerLocked(peer, hbSeq)
		}
		n.checkReadWaitersLocked()
		n.mu.Unlock()

		go func() {
			t := time.NewTimer(2500 * time.Millisecond)
			defer t.Stop()
			select {
			case err := <-rw.ch:
				if err != nil {
					n.sendErrorReply(src, msgID, 11, err.Error())
					return
				}
				valRaw, found := n.kv.Read(keyStr)
				if !found {
					n.sendErrorReply(src, msgID, 20, "key does not exist")
					return
				}
				valParsed, perr := jsonx.Parse([]byte(valRaw), jsonx.DefaultMaxDepth)
				if perr != nil {
					valParsed = jsonx.StringVal(valRaw)
				}
				rep := jsonx.ObjectVal()
				rep.ObjSet("type", jsonx.StringVal("read_ok"))
				rep.ObjSet("in_reply_to", jsonx.IntVal(msgID))
				rep.ObjSet("value", valParsed)
				n.sendMsg(src, rep)
			case <-t.C:
				n.sendErrorReply(src, msgID, 11, "readindex timeout")
			case <-n.stopCh:
			}
		}()

	case "write", "cas":
		if n.role != RoleLeader {
			n.mu.Unlock()
			n.sendErrorReply(src, msgID, 11, "not leader")
			return
		}
		cmdObj := jsonx.ObjectVal()
		cmdObj.ObjSet("op", jsonx.StringVal(tv.Str))
		if kvV, ok := body.ObjGet("key"); ok {
			cmdObj.ObjSet("key", kvV)
		}
		if tv.Str == "write" {
			if vv, ok := body.ObjGet("value"); ok {
				cmdObj.ObjSet("value", vv)
			}
		} else {
			if fv, ok := body.ObjGet("from"); ok {
				cmdObj.ObjSet("from", fv)
			}
			if tv2, ok := body.ObjGet("to"); ok {
				cmdObj.ObjSet("to", tv2)
			}
			if cv, ok := body.ObjGet("create_if_not_exists"); ok {
				cmdObj.ObjSet("create_if_not_exists", cv)
			}
		}
		cmdBytes, _ := jsonx.EncodeCanonicalJCS(cmdObj)

		idx := n.lastLogIndexLocked() + 1
		ent := LogEntry{Index: idx, Term: n.currentTerm, Cmd: cmdBytes}
		n.log = append(n.log, ent)
		if n.wal != nil {
			_ = n.wal.Put(formatLogKey(idx), encodeLogEntry(ent), true)
		}
		aw := &applyWaiter{term: n.currentTerm, ch: make(chan []byte, 1)}
		n.applyWait.Put(idx, aw)
		n.advanceCommitIndexLocked()
		n.broadcastAppendEntriesLocked(now)
		n.mu.Unlock()

		go func() {
			t := time.NewTimer(3 * time.Second)
			defer t.Stop()
			select {
			case res := <-aw.ch:
				rv, rerr := jsonx.Parse(res, jsonx.DefaultMaxDepth)
				if rerr != nil {
					n.sendErrorReply(src, msgID, 13, "internal apply error")
					return
				}
				okV, _ := rv.ObjGet("ok")
				if okV != nil && okV.Bool {
					rep := jsonx.ObjectVal()
					rep.ObjSet("type", jsonx.StringVal(tv.Str+"_ok"))
					rep.ObjSet("in_reply_to", jsonx.IntVal(msgID))
					n.sendMsg(src, rep)
				} else {
					code := 13
					if cv, okC := rv.ObjGet("code"); okC && cv.Kind == jsonx.KindNumber {
						if c, okNum := coreio.ParseInt64(cv.NumRaw); okNum {
							code = int(c)
						}
					}
					txt := getStr(rv, "text")
					n.sendErrorReply(src, msgID, code, txt)
				}
			case <-t.C:
				n.mu.Lock()
				n.applyWait.Delete(idx)
				n.mu.Unlock()
				n.sendErrorReply(src, msgID, 11, "commit timeout")
			case <-n.stopCh:
			}
		}()

	case "raft_status":
		var walBytes int64
		if n.wal != nil {
			if st, serr := n.wal.Stats(); serr == nil {
				walBytes = st.TotalBytes
			}
		}
		rep := jsonx.ObjectVal()
		rep.ObjSet("type", jsonx.StringVal("raft_status_ok"))
		if msgID >= 0 {
			rep.ObjSet("in_reply_to", jsonx.IntVal(msgID))
		}
		rep.ObjSet("term", jsonx.UintVal(n.currentTerm))
		rep.ObjSet("role", jsonx.StringVal(n.role.String()))
		rep.ObjSet("commit_index", jsonx.UintVal(n.commitIndex))
		rep.ObjSet("last_applied", jsonx.UintVal(n.lastApplied))
		rep.ObjSet("last_included_index", jsonx.UintVal(n.lastIncludedIndex))
		rep.ObjSet("wal_bytes", jsonx.IntVal(walBytes))
		n.mu.Unlock()
		n.sendMsg(src, rep)

	case "tick":
		n.onTickLocked(now)
		if msgID >= 0 {
			rep := jsonx.ObjectVal()
			rep.ObjSet("type", jsonx.StringVal("tick_ok"))
			rep.ObjSet("in_reply_to", jsonx.IntVal(msgID))
			n.mu.Unlock()
			n.sendMsg(src, rep)
		} else {
			n.mu.Unlock()
		}

	default:
		n.mu.Unlock()
	}
}

func (n *RaftNode) onTickLocked(now time.Time) {
	if len(n.nodeIDs) == 0 {
		return
	}
	if n.role == RoleLeader {
		if now.Sub(n.lastHeartbeat) >= time.Duration(n.cfg.HeartbeatMs)*time.Millisecond {
			n.broadcastAppendEntriesLocked(now)
		}
		return
	}
	if !n.electionDeadline.IsZero() && !now.Before(n.electionDeadline) {
		n.startElectionLocked(now)
	}
}

func (n *RaftNode) Run(stdin io.Reader) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	type rawMsg struct {
		src  string
		body *jsonx.Value
	}
	msgCh := make(chan rawMsg, 512)
	eofCh := make(chan struct{})

	go func() {
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				trimmed := coreio.TrimASCIIWhitespace(string(line))
				if trimmed != "" {
					if v, perr := jsonx.Parse([]byte(trimmed), jsonx.DefaultMaxDepth); perr == nil && v.Kind == jsonx.KindObject {
						src := getStr(v, "src")
						if bv, okB := v.ObjGet("body"); okB && bv.Kind == jsonx.KindObject {
							select {
							case msgCh <- rawMsg{src: src, body: bv}:
							case <-n.stopCh:
								return
							}
						}
					}
				}
			}
			if err != nil {
				close(eofCh)
				return
			}
		}
	}()

	tickDur := time.Duration(n.cfg.HeartbeatMs/2) * time.Millisecond
	if tickDur < 10*time.Millisecond {
		tickDur = 10 * time.Millisecond
	}
	ticker := time.NewTicker(tickDur)
	defer ticker.Stop()

	shutdown := func() {
		n.closeOnce.Do(func() {
			close(n.stopCh)
			n.mu.Lock()
			if n.wal != nil {
				_ = n.wal.Sync()
				_ = n.wal.Close()
				n.wal = nil
			}
			n.mu.Unlock()
		})
	}

	for {
		select {
		case m := <-msgCh:
			n.handleMessage(m.src, m.body)
		case <-ticker.C:
			n.mu.Lock()
			n.onTickLocked(time.Now())
			n.mu.Unlock()
		case <-eofCh:
			for {
				select {
				case m := <-msgCh:
					n.handleMessage(m.src, m.body)
				default:
					shutdown()
					return nil
				}
			}
		case <-sigCh:
			shutdown()
			return nil
		}
	}
}

func getStr(v *jsonx.Value, key string) string {
	if v == nil || v.Kind != jsonx.KindObject {
		return ""
	}
	if fv, ok := v.ObjGet(key); ok && fv.Kind == jsonx.KindString {
		return fv.Str
	}
	return ""
}

func getUint(v *jsonx.Value, key string) uint64 {
	if v == nil || v.Kind != jsonx.KindObject {
		return 0
	}
	if fv, ok := v.ObjGet(key); ok && fv.Kind == jsonx.KindNumber {
		u, _ := coreio.ParseUint64(fv.NumRaw)
		return u
	}
	return 0
}

func getBool(v *jsonx.Value, key string) bool {
	if v == nil || v.Kind != jsonx.KindObject {
		return false
	}
	if fv, ok := v.ObjGet(key); ok && fv.Kind == jsonx.KindBool {
		return fv.Bool
	}
	return false
}

// CLI runs the raft-kv command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg := Config{
		SnapshotThreshold:  200,
		SnapshotChunkBytes: 16384,
		ElectionMinMs:      150,
		ElectionMaxMs:      300,
		HeartbeatMs:        50,
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--data-dir":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "raft-kv: --data-dir requires value\n")
				return 2
			}
			cfg.DataDir = args[i]
		case "--snapshot-threshold":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "raft-kv: invalid --snapshot-threshold\n")
				return 2
			}
			cfg.SnapshotThreshold = int(v)
		case "--snapshot-chunk-bytes":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "raft-kv: invalid --snapshot-chunk-bytes\n")
				return 2
			}
			cfg.SnapshotChunkBytes = int(v)
		case "--election-min-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "raft-kv: invalid --election-min-ms\n")
				return 2
			}
			cfg.ElectionMinMs = v
		case "--election-max-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "raft-kv: invalid --election-max-ms\n")
				return 2
			}
			cfg.ElectionMaxMs = v
		case "--heartbeat-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "raft-kv: invalid --heartbeat-ms\n")
				return 2
			}
			cfg.HeartbeatMs = v
		default:
			if strings.HasPrefix(args[i], "-") {
				_, _ = io.WriteString(stderr, "raft-kv: unknown flag: "+args[i]+"\n")
				return 2
			}
		}
	}

	if err := NewRaftNode(cfg, stdout).Run(stdin); err != nil && !errors.Is(err, io.EOF) {
		_, _ = io.WriteString(stderr, "raft-kv: "+err.Error()+"\n")
		return 1
	}
	return 0
}
