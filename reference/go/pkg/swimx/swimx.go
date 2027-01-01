package swimx

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// MemberState enumerates SWIM membership states.
type MemberState string

const (
	Alive   MemberState = "alive"
	Suspect MemberState = "suspect"
	Dead    MemberState = "dead"
)

func severity(s MemberState) int {
	switch s {
	case Alive:
		return 0
	case Suspect:
		return 1
	case Dead:
		return 2
	default:
		return 0
	}
}

// MemberRecord stores one node's SWIM status and incarnation.
type MemberRecord struct {
	NodeID       string
	State        MemberState
	Incarnation  int64
	SuspectSince time.Time
}

// SWIMUpdate is a compact piggybacked gossip rumor.
type SWIMUpdate struct {
	NodeID      string
	State       MemberState
	Incarnation int64
}

// SWIMMembership manages SWIM membership state, incarnation precedence, and self-refutation.
type SWIMMembership struct {
	SelfID          string
	SelfIncarnation int64
	Members         *mapx.Map[string, *MemberRecord]
	PendingUpdates  []SWIMUpdate
}

func NewSWIMMembership(selfID string, nodeIDs []string) *SWIMMembership {
	m := &SWIMMembership{
		SelfID:  selfID,
		Members: mapx.NewStringMap[*MemberRecord](),
	}
	for _, id := range nodeIDs {
		m.Members.Put(id, &MemberRecord{
			NodeID:      id,
			State:       Alive,
			Incarnation: 0,
		})
	}
	return m
}

func (m *SWIMMembership) enqueueUpdate(u SWIMUpdate) {
	for i := range m.PendingUpdates {
		if m.PendingUpdates[i].NodeID == u.NodeID {
			m.PendingUpdates[i] = u
			return
		}
	}
	m.PendingUpdates = append(m.PendingUpdates, u)
	if len(m.PendingUpdates) > 64 {
		m.PendingUpdates = m.PendingUpdates[len(m.PendingUpdates)-64:]
	}
}

// ApplyUpdate applies a SWIM rumor according to incarnation & severity precedence,
// performing immediate self-refutation when self is suspected/declared dead.
func (m *SWIMMembership) ApplyUpdate(u SWIMUpdate, now time.Time) bool {
	if u.NodeID == "" {
		return false
	}
	if u.NodeID == m.SelfID {
		if u.State != Alive && u.Incarnation >= m.SelfIncarnation {
			m.SelfIncarnation = u.Incarnation + 1
			if rec, ok := m.Members.Get(m.SelfID); ok {
				rec.State = Alive
				rec.Incarnation = m.SelfIncarnation
				rec.SuspectSince = time.Time{}
			} else {
				m.Members.Put(m.SelfID, &MemberRecord{
					NodeID:      m.SelfID,
					State:       Alive,
					Incarnation: m.SelfIncarnation,
				})
			}
			m.enqueueUpdate(SWIMUpdate{
				NodeID:      m.SelfID,
				State:       Alive,
				Incarnation: m.SelfIncarnation,
			})
			return true
		}
		return false
	}

	cur, ok := m.Members.Get(u.NodeID)
	if !ok {
		cur = &MemberRecord{NodeID: u.NodeID, State: Alive, Incarnation: -1}
		m.Members.Put(u.NodeID, cur)
	}
	if u.Incarnation > cur.Incarnation || (u.Incarnation == cur.Incarnation && severity(u.State) > severity(cur.State)) {
		cur.State = u.State
		cur.Incarnation = u.Incarnation
		if u.State == Suspect {
			cur.SuspectSince = now
		} else {
			cur.SuspectSince = time.Time{}
		}
		m.enqueueUpdate(u)
		return true
	}
	return false
}

func (m *SWIMMembership) MarkSuspect(target string, now time.Time) {
	if target == m.SelfID {
		return
	}
	cur, ok := m.Members.Get(target)
	if !ok || cur.State != Alive {
		return
	}
	cur.State = Suspect
	cur.SuspectSince = now
	m.enqueueUpdate(SWIMUpdate{
		NodeID:      target,
		State:       Suspect,
		Incarnation: cur.Incarnation,
	})
}

func (m *SWIMMembership) ExpireSuspects(now time.Time, suspectTimeout time.Duration) {
	m.Members.ForEach(func(id string, cur *MemberRecord) {
		if id == m.SelfID || cur.State != Suspect {
			return
		}
		if !cur.SuspectSince.IsZero() && now.Sub(cur.SuspectSince) >= suspectTimeout {
			cur.State = Dead
			cur.SuspectSince = time.Time{}
			m.enqueueUpdate(SWIMUpdate{
				NodeID:      id,
				State:       Dead,
				Incarnation: cur.Incarnation,
			})
		}
	})
}

func (m *SWIMMembership) PickPiggyback(limit int) []SWIMUpdate {
	if len(m.PendingUpdates) == 0 {
		return nil
	}
	n := len(m.PendingUpdates)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]SWIMUpdate, n)
	copy(out, m.PendingUpdates[len(m.PendingUpdates)-n:])
	return out
}

// MaelstromEnvelope represents a Maelstrom JSON-over-stdio message.
type MaelstromEnvelope struct {
	Src  string
	Dest string
	Body *jsonx.Value
}

// ReadMessage reads one newline-delimited Maelstrom JSON envelope from br.
func ReadMessage(br *bufio.Reader) (MaelstromEnvelope, error) {
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := coreio.TrimASCIIWhitespace(string(line))
			if trimmed != "" {
				v, perr := jsonx.Parse([]byte(trimmed), jsonx.DefaultMaxDepth)
				if perr == nil && v.Kind == jsonx.KindObject {
					var env MaelstromEnvelope
					if sv, ok := v.ObjGet("src"); ok && sv.Kind == jsonx.KindString {
						env.Src = sv.Str
					}
					if dv, ok := v.ObjGet("dest"); ok && dv.Kind == jsonx.KindString {
						env.Dest = dv.Str
					}
					if bv, ok := v.ObjGet("body"); ok && bv.Kind == jsonx.KindObject {
						env.Body = bv
					} else {
						env.Body = jsonx.ObjectVal()
					}
					return env, nil
				}
			}
		}
		if err != nil {
			return MaelstromEnvelope{}, err
		}
	}
}

// WriteMessage writes one newline-delimited Maelstrom JSON envelope to w.
func WriteMessage(w io.Writer, mu *sync.Mutex, env MaelstromEnvelope) error {
	obj := jsonx.ObjectVal()
	obj.ObjSet("src", jsonx.StringVal(env.Src))
	obj.ObjSet("dest", jsonx.StringVal(env.Dest))
	if env.Body == nil {
		obj.ObjSet("body", jsonx.ObjectVal())
	} else {
		obj.ObjSet("body", env.Body)
	}
	b, err := jsonx.EncodeCanonicalJCS(obj)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	for len(b) > 0 {
		n, werr := w.Write(b)
		if n > 0 {
			b = b[n:]
		}
		if werr != nil {
			return werr
		}
	}
	if f, ok := w.(*os.File); ok {
		_ = f.Sync()
	}
	return nil
}

// Config configures a SWIM + Epidemic Broadcast Node.
type Config struct {
	NodeID           string
	GossipIntervalMs int64
	ProbeIntervalMs  int64
	SuspectTimeoutMs int64
}

type seenEntry struct {
	key string
	val *jsonx.Value
}

type pendingProbe struct {
	target     string
	seq        int64
	sentAt     time.Time
	indirectAt time.Time
	indirect   bool
	acked      bool
}

// Node implements a Maelstrom stdio SWIM membership & epidemic broadcast node.
type Node struct {
	cfg Config

	mu         sync.Mutex
	nodeID     string
	nodeIDs    []string // sorted ascending
	selfIdx    int
	neighbors  []string
	membership *SWIMMembership
	seen       *mapx.Map[string, seenEntry]
	seenHash   uint64
	rng        *logx.SplitMix64

	nextSeq     int64
	probeCursor int
	activeProbe *pendingProbe
	relayMap    *mapx.Map[int64, relayInfo]
	tickCount   int64
	dirtyTicks  int

	outW   io.Writer
	outMu  sync.Mutex
	stopCh chan struct{}
	wg     sync.WaitGroup
}

type relayInfo struct {
	origin string
	origID int64
	sentAt time.Time
}

func (n *Node) evictExpiredRelaysLocked(now time.Time) {
	if n.relayMap.Len() == 0 {
		return
	}
	ttl := time.Duration(n.cfg.ProbeIntervalMs) * time.Millisecond
	if ttl <= 0 {
		ttl = 200 * time.Millisecond
	}
	var expired []int64
	n.relayMap.ForEach(func(k int64, ri relayInfo) {
		if now.Sub(ri.sentAt) >= ttl {
			expired = append(expired, k)
		}
	})
	for _, k := range expired {
		n.relayMap.Delete(k)
	}
	if n.relayMap.Len() > 256 {
		var keys []int64
		n.relayMap.ForEach(func(k int64, _ relayInfo) {
			keys = append(keys, k)
		})
		sortx.SortStable(keys, func(a, b int64) int {
			if a < b {
				return -1
			}
			if a > b {
				return 1
			}
			return 0
		})
		excess := len(keys) - 256
		for i := 0; i < excess; i++ {
			n.relayMap.Delete(keys[i])
		}
	}
}

func int64Hash(k int64) uint64 {
	x := uint64(k) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func int64Eq(a, b int64) bool { return a == b }

func NewNode(cfg Config, outW io.Writer) *Node {
	if cfg.GossipIntervalMs <= 0 {
		cfg.GossipIntervalMs = 100
	}
	if cfg.ProbeIntervalMs <= 0 {
		cfg.ProbeIntervalMs = 200
	}
	if cfg.SuspectTimeoutMs <= 0 {
		cfg.SuspectTimeoutMs = 600
	}
	seed := mapx.HashString64(cfg.NodeID) ^ 0x5357494d
	if seed == 0 {
		seed = 1
	}
	return &Node{
		cfg:        cfg,
		nodeID:     cfg.NodeID,
		seen:       mapx.NewStringMap[seenEntry](),
		rng:        logx.NewSplitMix64(seed),
		relayMap:   mapx.New[int64, relayInfo](int64Hash, int64Eq),
		dirtyTicks: 2,
		outW:       outW,
		stopCh:     make(chan struct{}),
	}
}

func (n *Node) send(dest string, body *jsonx.Value) {
	_ = WriteMessage(n.outW, &n.outMu, MaelstromEnvelope{
		Src:  n.nodeID,
		Dest: dest,
		Body: body,
	})
}

func (n *Node) sendReply(src string, inReplyTo int64, typ string, extra func(b *jsonx.Value)) {
	b := jsonx.ObjectVal()
	b.ObjSet("type", jsonx.StringVal(typ))
	if inReplyTo >= 0 {
		b.ObjSet("in_reply_to", jsonx.IntVal(inReplyTo))
	}
	if extra != nil {
		extra(b)
	}
	n.send(src, b)
}

func msgKey(v *jsonx.Value) string {
	b, err := jsonx.EncodeCanonicalJCS(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func (n *Node) addSeenLocked(v *jsonx.Value) bool {
	k := msgKey(v)
	if k == "" || n.seen.Has(k) {
		return false
	}
	n.seen.Put(k, seenEntry{key: k, val: v})
	n.seenHash ^= mapx.HashString64(k)
	n.dirtyTicks = 4
	return true
}

// treeChildrenLocked computes deterministic 3-ary spanning tree children rooted at rootID.
func (n *Node) treeChildrenLocked(rootID string) []string {
	total := len(n.nodeIDs)
	if total <= 1 {
		return nil
	}
	rootIdx := 0
	for i, id := range n.nodeIDs {
		if id == rootID {
			rootIdx = i
			break
		}
	}
	relSelf := (n.selfIdx - rootIdx + total) % total
	var children []string
	const k = 3
	for c := 1; c <= k; c++ {
		childRel := relSelf*k + c
		if childRel >= total {
			break
		}
		absIdx := (rootIdx + childRel) % total
		cid := n.nodeIDs[absIdx]
		if cid != n.nodeID {
			if rec, ok := n.membership.Members.Get(cid); !ok || rec.State != Dead {
				children = append(children, cid)
			}
		}
	}
	return children
}

func encodeUpdates(updates []SWIMUpdate) *jsonx.Value {
	arr := make([]*jsonx.Value, len(updates))
	for i, u := range updates {
		o := jsonx.ObjectVal()
		o.ObjSet("node", jsonx.StringVal(u.NodeID))
		o.ObjSet("state", jsonx.StringVal(string(u.State)))
		o.ObjSet("inc", jsonx.IntVal(u.Incarnation))
		arr[i] = o
	}
	return jsonx.ArrayVal(arr)
}

func (n *Node) applyUpdatesLocked(v *jsonx.Value, now time.Time) {
	if v == nil || v.Kind != jsonx.KindArray {
		return
	}
	for _, el := range v.Arr {
		if el.Kind != jsonx.KindObject {
			continue
		}
		nidV, _ := el.ObjGet("node")
		stV, _ := el.ObjGet("state")
		incV, _ := el.ObjGet("inc")
		if nidV == nil || stV == nil || incV == nil {
			continue
		}
		inc, _ := coreio.ParseInt64(incV.NumRaw)
		n.membership.ApplyUpdate(SWIMUpdate{
			NodeID:      nidV.Str,
			State:       MemberState(stV.Str),
			Incarnation: inc,
		}, now)
	}
}

func (n *Node) handleMessage(env MaelstromEnvelope) {
	if env.Body == nil {
		return
	}
	tv, ok := env.Body.ObjGet("type")
	if !ok || tv.Kind != jsonx.KindString {
		return
	}
	msgID := int64(-1)
	if mv, okM := env.Body.ObjGet("msg_id"); okM && mv.Kind == jsonx.KindNumber {
		if parsed, okP := coreio.ParseInt64(mv.NumRaw); okP {
			msgID = parsed
		}
	}

	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()

	if uv, okU := env.Body.ObjGet("updates"); okU {
		n.applyUpdatesLocked(uv, now)
	}

	switch tv.Str {
	case "init":
		if nv, okN := env.Body.ObjGet("node_id"); okN && nv.Kind == jsonx.KindString {
			n.nodeID = nv.Str
		}
		var ids []string
		if arrV, okA := env.Body.ObjGet("node_ids"); okA && arrV.Kind == jsonx.KindArray {
			for _, el := range arrV.Arr {
				if el.Kind == jsonx.KindString {
					ids = append(ids, el.Str)
				}
			}
		}
		sortx.SortStable(ids, coreio.CompareStrings)
		n.nodeIDs = ids
		for i, id := range ids {
			if id == n.nodeID {
				n.selfIdx = i
				break
			}
		}
		n.membership = NewSWIMMembership(n.nodeID, ids)
		n.rng = logx.NewSplitMix64(mapx.HashString64(n.nodeID) ^ 0x5357494d)
		n.sendReply(env.Src, msgID, "init_ok", nil)

	case "topology":
		n.neighbors = nil
		if topV, okT := env.Body.ObjGet("topology"); okT && topV.Kind == jsonx.KindObject {
			if myN, okM := topV.ObjGet(n.nodeID); okM && myN.Kind == jsonx.KindArray {
				for _, el := range myN.Arr {
					if el.Kind == jsonx.KindString && el.Str != n.nodeID {
						n.neighbors = append(n.neighbors, el.Str)
					}
				}
			}
		}
		n.sendReply(env.Src, msgID, "topology_ok", nil)

	case "broadcast":
		if mv, okM := env.Body.ObjGet("message"); okM {
			if n.addSeenLocked(mv) {
				children := n.treeChildrenLocked(n.nodeID)
				if len(children) > 0 {
					updates := n.membership.PickPiggyback(4)
					for _, child := range children {
						gb := jsonx.ObjectVal()
						gb.ObjSet("type", jsonx.StringVal("gossip"))
						gb.ObjSet("root", jsonx.StringVal(n.nodeID))
						gb.ObjSet("msgs", jsonx.ArrayVal([]*jsonx.Value{mv}))
						if len(updates) > 0 {
							gb.ObjSet("updates", encodeUpdates(updates))
						}
						n.send(child, gb)
					}
				}
			}
		}
		n.sendReply(env.Src, msgID, "broadcast_ok", nil)

	case "read":
		keys := make([]string, 0, n.seen.Len())
		n.seen.ForEach(func(k string, _ seenEntry) {
			keys = append(keys, k)
		})
		sortx.SortStable(keys, coreio.CompareStrings)
		arr := make([]*jsonx.Value, len(keys))
		for i, k := range keys {
			ent, _ := n.seen.Get(k)
			arr[i] = ent.val
		}
		n.sendReply(env.Src, msgID, "read_ok", func(b *jsonx.Value) {
			b.ObjSet("messages", jsonx.ArrayVal(arr))
		})

	case "gossip":
		rootID := env.Src
		if rv, okR := env.Body.ObjGet("root"); okR && rv.Kind == jsonx.KindString && rv.Str != "" {
			rootID = rv.Str
		}
		var newly []*jsonx.Value
		if mv, okM := env.Body.ObjGet("msgs"); okM && mv.Kind == jsonx.KindArray {
			for _, m := range mv.Arr {
				if n.addSeenLocked(m) {
					newly = append(newly, m)
				}
			}
		}
		if len(newly) > 0 {
			if _, hasRoot := env.Body.ObjGet("root"); hasRoot {
				children := n.treeChildrenLocked(rootID)
				if len(children) > 0 {
					updates := n.membership.PickPiggyback(4)
					for _, child := range children {
						if child == env.Src {
							continue
						}
						gb := jsonx.ObjectVal()
						gb.ObjSet("type", jsonx.StringVal("gossip"))
						gb.ObjSet("root", jsonx.StringVal(rootID))
						gb.ObjSet("msgs", jsonx.ArrayVal(newly))
						if len(updates) > 0 {
							gb.ObjSet("updates", encodeUpdates(updates))
						}
						n.send(child, gb)
					}
				}
			} else {
				// A newly reconciled batch is useful to one deterministic ring
				// neighbor beyond the sender. Forward the batch, not each item,
				// and only on first receipt, so cycles cannot amplify duplicates.
				for step := 1; step < len(n.nodeIDs); step++ {
					peer := n.nodeIDs[(n.selfIdx+step)%len(n.nodeIDs)]
					if peer == n.nodeID || peer == env.Src {
						continue
					}
					gb := jsonx.ObjectVal()
					gb.ObjSet("type", jsonx.StringVal("gossip"))
					gb.ObjSet("msgs", jsonx.ArrayVal(newly))
					n.send(peer, gb)
					break
				}
			}
		}

	case "gossip_digest":
		var peerCount int64
		var peerHash uint64
		if cv, okC := env.Body.ObjGet("count"); okC {
			peerCount, _ = coreio.ParseInt64(cv.NumRaw)
		}
		if hv, okH := env.Body.ObjGet("hash"); okH {
			peerHash, _ = coreio.ParseUint64(hv.NumRaw)
		}
		if int(peerCount) == n.seen.Len() && peerHash == n.seenHash {
			return
		}
		n.dirtyTicks = 3
		// When the inventory fits a small bounded message, reconcile it in one
		// exchange instead of waiting for a digest/pull round trip. Both larger
		// and smaller peers can send missing entries immediately.
		if hv, ok := env.Body.ObjGet("have"); ok && hv.Kind == jsonx.KindArray {
			n.reconcileHaveLocked(env.Src, env.Body)
			return
		}
		if int(peerCount) <= n.seen.Len() {
			// Ask peer what keys it has so we only send missing ones, OR if small just send missing!
			// Wait: sending our seen keys list or requesting peer's keys?
			// If peer has fewer messages, ask peer for its keys via gossip_need, or send digest pull:
			req := jsonx.ObjectVal()
			req.ObjSet("type", jsonx.StringVal("gossip_pull"))
			arr := make([]*jsonx.Value, 0, n.seen.Len())
			n.seen.ForEach(func(k string, _ seenEntry) {
				arr = append(arr, jsonx.StringVal(k))
			})
			req.ObjSet("have", jsonx.ArrayVal(arr))
			n.send(env.Src, req)
		}

	case "gossip_pull":
		n.reconcileHaveLocked(env.Src, env.Body)

	case "gossip_need":
		var out []*jsonx.Value
		if kv, okK := env.Body.ObjGet("keys"); okK && kv.Kind == jsonx.KindArray {
			for _, el := range kv.Arr {
				if el.Kind == jsonx.KindString {
					if ent, okE := n.seen.Get(el.Str); okE {
						out = append(out, ent.val)
					}
				}
			}
		}
		if len(out) > 0 {
			gb := jsonx.ObjectVal()
			gb.ObjSet("type", jsonx.StringVal("gossip"))
			gb.ObjSet("msgs", jsonx.ArrayVal(out))
			n.send(env.Src, gb)
		}

	case "swim_ping":
		var seq int64
		if sv, okS := env.Body.ObjGet("seq"); okS {
			seq, _ = coreio.ParseInt64(sv.NumRaw)
		}
		// Mark sender alive if same/higher incarnation
		if cur, okC := n.membership.Members.Get(env.Src); okC && cur.State == Suspect {
			// Do not clear suspect unless sender's incarnation > cur.Incarnation; sender will refute via updates
		}
		updates := n.membership.PickPiggyback(6)
		ab := jsonx.ObjectVal()
		ab.ObjSet("type", jsonx.StringVal("swim_ack"))
		ab.ObjSet("seq", jsonx.IntVal(seq))
		ab.ObjSet("from", jsonx.StringVal(n.nodeID))
		if msgID >= 0 {
			ab.ObjSet("in_reply_to", jsonx.IntVal(msgID))
		}
		if len(updates) > 0 {
			ab.ObjSet("updates", encodeUpdates(updates))
		}
		n.send(env.Src, ab)

	case "swim_ping_req":
		targetV, okT := env.Body.ObjGet("target")
		seqV, okS := env.Body.ObjGet("seq")
		if !okT || !okS || targetV.Kind != jsonx.KindString {
			return
		}
		origSeq, _ := coreio.ParseInt64(seqV.NumRaw)
		if n.relayMap.Len() >= 64 {
			n.evictExpiredRelaysLocked(now)
		}
		n.nextSeq++
		relaySeq := n.nextSeq
		n.relayMap.Put(relaySeq, relayInfo{origin: env.Src, origID: origSeq, sentAt: now})
		pb := jsonx.ObjectVal()
		pb.ObjSet("type", jsonx.StringVal("swim_ping"))
		pb.ObjSet("seq", jsonx.IntVal(relaySeq))
		updates := n.membership.PickPiggyback(6)
		if len(updates) > 0 {
			pb.ObjSet("updates", encodeUpdates(updates))
		}
		n.send(targetV.Str, pb)

	case "swim_ack":
		var seq int64
		if sv, okS := env.Body.ObjGet("seq"); okS {
			seq, _ = coreio.ParseInt64(sv.NumRaw)
		}
		if ri, okR := n.relayMap.Delete(seq); okR {
			fb := jsonx.ObjectVal()
			fb.ObjSet("type", jsonx.StringVal("swim_ack"))
			fb.ObjSet("seq", jsonx.IntVal(ri.origID))
			fb.ObjSet("from", jsonx.StringVal(env.Src))
			updates := n.membership.PickPiggyback(6)
			if len(updates) > 0 {
				fb.ObjSet("updates", encodeUpdates(updates))
			}
			n.send(ri.origin, fb)
			return
		}
		if n.activeProbe != nil && n.activeProbe.seq == seq {
			n.activeProbe.acked = true
		}

	case "swim_members":
		mObj := jsonx.ObjectVal()
		for _, id := range n.nodeIDs {
			rec, okR := n.membership.Members.Get(id)
			if !okR {
				continue
			}
			ro := jsonx.ObjectVal()
			ro.ObjSet("state", jsonx.StringVal(string(rec.State)))
			ro.ObjSet("incarnation", jsonx.IntVal(rec.Incarnation))
			mObj.ObjSet(id, ro)
		}
		n.sendReply(env.Src, msgID, "swim_members_ok", func(b *jsonx.Value) {
			b.ObjSet("members", mObj)
		})

	case "swim_tick":
		n.onProbeTickLocked(now)
		n.onGossipTickLocked()
		if msgID >= 0 {
			n.sendReply(env.Src, msgID, "swim_tick_ok", nil)
		}
	}
}

// Reconcile exact key lists so hash equality is not used to select individual values.
func (n *Node) reconcileHaveLocked(peer string, body *jsonx.Value) {
	haveSet := mapx.NewStringMap[bool]()
	if hv, okH := body.ObjGet("have"); okH && hv.Kind == jsonx.KindArray {
		for _, el := range hv.Arr {
			if el.Kind == jsonx.KindString {
				haveSet.Put(el.Str, true)
			}
		}
	}
	var forPeer []*jsonx.Value
	var missingFromMe []string
	n.seen.ForEach(func(k string, ent seenEntry) {
		if !haveSet.Has(k) {
			forPeer = append(forPeer, ent.val)
		}
	})
	haveSet.ForEach(func(k string, _ bool) {
		if !n.seen.Has(k) {
			missingFromMe = append(missingFromMe, k)
		}
	})
	if len(forPeer) > 0 {
		gb := jsonx.ObjectVal()
		gb.ObjSet("type", jsonx.StringVal("gossip"))
		gb.ObjSet("msgs", jsonx.ArrayVal(forPeer))
		n.send(peer, gb)
	}
	if len(missingFromMe) > 0 {
		req := jsonx.ObjectVal()
		req.ObjSet("type", jsonx.StringVal("gossip_need"))
		arr := make([]*jsonx.Value, len(missingFromMe))
		for i, k := range missingFromMe {
			arr[i] = jsonx.StringVal(k)
		}
		req.ObjSet("keys", jsonx.ArrayVal(arr))
		n.send(peer, req)
	}

}

func (n *Node) onGossipTickLocked() {
	if len(n.nodeIDs) <= 1 {
		return
	}
	n.tickCount++
	// When steady (dirtyTicks == 0), send anti-entropy digest at reduced frequency so msgs/op stays well below 30.
	if n.dirtyTicks > 0 {
		n.dirtyTicks--
	} else if (n.tickCount+int64(n.selfIdx))%3 != 0 {
		return
	}

	var candidates []string
	for _, id := range n.nodeIDs {
		if id == n.nodeID {
			continue
		}
		if rec, ok := n.membership.Members.Get(id); ok && rec.State == Dead {
			continue
		}
		candidates = append(candidates, id)
	}
	if len(candidates) == 0 {
		return
	}
	peer := candidates[int(n.rng.NextUint64()%uint64(len(candidates)))]
	dg := jsonx.ObjectVal()
	dg.ObjSet("type", jsonx.StringVal("gossip_digest"))
	dg.ObjSet("count", jsonx.IntVal(int64(n.seen.Len())))
	dg.ObjSet("hash", jsonx.UintVal(n.seenHash))
	// Limit inventory bytes even when messages contain very large JSON values.
	// Fall back to the existing hash/pull path for large sets.
	if n.seen.Len() <= 256 {
		inv := make([]*jsonx.Value, 0, n.seen.Len())
		bytes := 0
		n.seen.ForEach(func(k string, _ seenEntry) {
			bytes += len(k) + 4
			if bytes <= 8192 {
				inv = append(inv, jsonx.StringVal(k))
			}
		})
		if bytes <= 8192 {
			dg.ObjSet("have", jsonx.ArrayVal(inv))
		}
	}
	updates := n.membership.PickPiggyback(4)
	if len(updates) > 0 {
		dg.ObjSet("updates", encodeUpdates(updates))
	}
	n.send(peer, dg)
}

func (n *Node) onProbeTickLocked(now time.Time) {
	if n.membership == nil || len(n.nodeIDs) <= 1 {
		return
	}
	n.evictExpiredRelaysLocked(now)
	suspectTimeout := time.Duration(n.cfg.SuspectTimeoutMs) * time.Millisecond
	n.membership.ExpireSuspects(now, suspectTimeout)

	probeInt := time.Duration(n.cfg.ProbeIntervalMs) * time.Millisecond
	if n.activeProbe != nil {
		if n.activeProbe.acked {
			n.activeProbe = nil
		} else if !n.activeProbe.indirect && now.Sub(n.activeProbe.sentAt) >= probeInt/2 {
			n.activeProbe.indirect = true
			n.sendIndirectProbesLocked(n.activeProbe.target, n.activeProbe.seq)
			return
		} else if now.Sub(n.activeProbe.sentAt) >= probeInt {
			n.membership.MarkSuspect(n.activeProbe.target, now)
			n.activeProbe = nil
		} else {
			return
		}
	}

	// Pick next non-dead peer to probe
	total := len(n.nodeIDs)
	var target string
	for step := 0; step < total; step++ {
		cand := n.nodeIDs[(n.probeCursor+step)%total]
		if cand == n.nodeID {
			continue
		}
		if rec, ok := n.membership.Members.Get(cand); ok && rec.State != Dead {
			target = cand
			n.probeCursor = (n.probeCursor + step + 1) % total
			break
		}
	}
	if target == "" {
		return
	}
	n.nextSeq++
	seq := n.nextSeq
	n.activeProbe = &pendingProbe{
		target: target,
		seq:    seq,
		sentAt: now,
	}
	pb := jsonx.ObjectVal()
	pb.ObjSet("type", jsonx.StringVal("swim_ping"))
	pb.ObjSet("seq", jsonx.IntVal(seq))
	updates := n.membership.PickPiggyback(6)
	if len(updates) > 0 {
		pb.ObjSet("updates", encodeUpdates(updates))
	}
	n.send(target, pb)
}

func (n *Node) sendIndirectProbesLocked(target string, seq int64) {
	var peers []string
	for _, id := range n.nodeIDs {
		if id == n.nodeID || id == target {
			continue
		}
		if rec, ok := n.membership.Members.Get(id); ok && rec.State == Alive {
			peers = append(peers, id)
		}
	}
	if len(peers) == 0 {
		return
	}
	// Shuffle up to 3 peers via SplitMix64
	limit := 3
	if len(peers) < limit {
		limit = len(peers)
	}
	for i := 0; i < limit; i++ {
		j := i + int(n.rng.NextUint64()%uint64(len(peers)-i))
		peers[i], peers[j] = peers[j], peers[i]
		pr := jsonx.ObjectVal()
		pr.ObjSet("type", jsonx.StringVal("swim_ping_req"))
		pr.ObjSet("target", jsonx.StringVal(target))
		pr.ObjSet("seq", jsonx.IntVal(seq))
		updates := n.membership.PickPiggyback(4)
		if len(updates) > 0 {
			pr.ObjSet("updates", encodeUpdates(updates))
		}
		n.send(peers[i], pr)
	}
}

// Run executes the Maelstrom stdio event loop until stdin EOF or SIGTERM/SIGINT.
func (n *Node) Run(stdin io.Reader) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	msgCh := make(chan MaelstromEnvelope, 256)
	eofCh := make(chan struct{})
	go func() {
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			env, err := ReadMessage(br)
			if err != nil {
				close(eofCh)
				return
			}
			select {
			case msgCh <- env:
			case <-n.stopCh:
				return
			}
		}
	}()

	gossipTicker := time.NewTicker(time.Duration(n.cfg.GossipIntervalMs) * time.Millisecond)
	defer gossipTicker.Stop()
	probeTicker := time.NewTicker(time.Duration(n.cfg.ProbeIntervalMs/2) * time.Millisecond)
	defer probeTicker.Stop()

	for {
		select {
		case env := <-msgCh:
			n.handleMessage(env)
		case <-gossipTicker.C:
			n.mu.Lock()
			n.onGossipTickLocked()
			n.mu.Unlock()
		case <-probeTicker.C:
			n.mu.Lock()
			n.onProbeTickLocked(time.Now())
			n.mu.Unlock()
		case <-eofCh:
			// Drain any remaining queued messages
			for {
				select {
				case env := <-msgCh:
					n.handleMessage(env)
				default:
					close(n.stopCh)
					return nil
				}
			}
		case <-sigCh:
			close(n.stopCh)
			return nil
		}
	}
}

// CLI runs the swim-gossip command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg := Config{
		GossipIntervalMs: 100,
		ProbeIntervalMs:  200,
		SuspectTimeoutMs: 600,
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--node-id":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "swim-gossip: --node-id requires value\n")
				return 2
			}
			cfg.NodeID = args[i]
		case "--gossip-interval-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "swim-gossip: invalid --gossip-interval-ms\n")
				return 2
			}
			cfg.GossipIntervalMs = v
		case "--probe-interval-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "swim-gossip: invalid --probe-interval-ms\n")
				return 2
			}
			cfg.ProbeIntervalMs = v
		case "--suspect-timeout-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "swim-gossip: invalid --suspect-timeout-ms\n")
				return 2
			}
			cfg.SuspectTimeoutMs = v
		default:
			if strings.HasPrefix(args[i], "-") {
				_, _ = io.WriteString(stderr, "swim-gossip: unknown flag: "+args[i]+"\n")
				return 2
			}
		}
	}

	if err := NewNode(cfg, stdout).Run(stdin); err != nil && !errors.Is(err, io.EOF) {
		_, _ = io.WriteString(stderr, "swim-gossip: "+err.Error()+"\n")
		return 1
	}
	return 0
}
