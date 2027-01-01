package crdtx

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
	"unicode/utf8"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/swimx"
)

// DeltaMergeable is implemented by join-semilattice CRDTs.
type DeltaMergeable[T any] interface {
	Merge(other T)
}

// --- 1. PN-Counter ---

type PNCounter struct {
	P *mapx.Map[string, int64]
	N *mapx.Map[string, int64]
}

func NewPNCounter() *PNCounter {
	return &PNCounter{
		P: mapx.NewStringMap[int64](),
		N: mapx.NewStringMap[int64](),
	}
}

func (c *PNCounter) Clone() *PNCounter {
	out := NewPNCounter()
	c.P.ForEach(func(k string, v int64) { out.P.Put(k, v) })
	c.N.ForEach(func(k string, v int64) { out.N.Put(k, v) })
	return out
}

func (c *PNCounter) Inc(replica string, delta int64) {
	if delta < 0 {
		c.Dec(replica, -delta)
		return
	}
	cur, _ := c.P.Get(replica)
	c.P.Put(replica, cur+delta)
}

func (c *PNCounter) Dec(replica string, delta int64) {
	if delta < 0 {
		c.Inc(replica, -delta)
		return
	}
	cur, _ := c.N.Get(replica)
	c.N.Put(replica, cur+delta)
}

func (c *PNCounter) Merge(other *PNCounter) {
	if other == nil {
		return
	}
	other.P.ForEach(func(k string, v int64) {
		if cur, ok := c.P.Get(k); !ok || v > cur {
			c.P.Put(k, v)
		}
	})
	other.N.ForEach(func(k string, v int64) {
		if cur, ok := c.N.Get(k); !ok || v > cur {
			c.N.Put(k, v)
		}
	})
}

func (c *PNCounter) Value() int64 {
	var sumP, sumN int64
	c.P.ForEach(func(_ string, v int64) { sumP += v })
	c.N.ForEach(func(_ string, v int64) { sumN += v })
	return sumP - sumN
}

func (c *PNCounter) Equal(other *PNCounter) bool {
	if c.P.Len() != other.P.Len() || c.N.Len() != other.N.Len() {
		return false
	}
	eq := true
	c.P.ForEach(func(k string, v int64) {
		if ov, ok := other.P.Get(k); !ok || ov != v {
			eq = false
		}
	})
	if !eq {
		return false
	}
	c.N.ForEach(func(k string, v int64) {
		if ov, ok := other.N.Get(k); !ok || ov != v {
			eq = false
		}
	})
	return eq
}

// --- 2. OR-Set (Observed-Remove with Causal Dot Context, Add-Wins) ---

type ORDot struct {
	Replica string
	Counter int64
}

type OREntry struct {
	Elem string
	Dot  ORDot
}

func orEntryKey(e OREntry) string {
	return e.Elem + "\x00" + e.Dot.Replica + "\x00" + coreio.FormatIntDecimal(e.Dot.Counter)
}

type ORSet struct {
	Entries *mapx.Map[string, OREntry]
	Ctx     *mapx.Map[string, int64]
}

func NewORSet() *ORSet {
	return &ORSet{
		Entries: mapx.NewStringMap[OREntry](),
		Ctx:     mapx.NewStringMap[int64](),
	}
}

func (s *ORSet) Clone() *ORSet {
	out := NewORSet()
	s.Entries.ForEach(func(k string, e OREntry) { out.Entries.Put(k, e) })
	s.Ctx.ForEach(func(k string, v int64) { out.Ctx.Put(k, v) })
	return out
}

func (s *ORSet) Add(replica, elem string) {
	c, _ := s.Ctx.Get(replica)
	c++
	s.Ctx.Put(replica, c)
	ent := OREntry{Elem: elem, Dot: ORDot{Replica: replica, Counter: c}}
	s.Entries.Put(orEntryKey(ent), ent)
}

func (s *ORSet) Remove(elem string) {
	var toDel []string
	s.Entries.ForEach(func(k string, e OREntry) {
		if e.Elem == elem {
			toDel = append(toDel, k)
		}
	})
	for _, k := range toDel {
		s.Entries.Delete(k)
	}
}

func (s *ORSet) Merge(other *ORSet) {
	if other == nil || (other.Entries.Len() == 0 && other.Ctx.Len() == 0) {
		return
	}
	kept := mapx.NewStringMap[OREntry]()
	s.Entries.ForEach(func(k string, e OREntry) {
		if other.Entries.Has(k) {
			kept.Put(k, e)
			return
		}
		oc, _ := other.Ctx.Get(e.Dot.Replica)
		if e.Dot.Counter > oc {
			kept.Put(k, e)
		}
	})
	other.Entries.ForEach(func(k string, e OREntry) {
		if s.Entries.Has(k) {
			kept.Put(k, e)
			return
		}
		sc, _ := s.Ctx.Get(e.Dot.Replica)
		if e.Dot.Counter > sc {
			kept.Put(k, e)
		}
	})
	s.Entries = kept
	other.Ctx.ForEach(func(r string, c int64) {
		if sc, ok := s.Ctx.Get(r); !ok || c > sc {
			s.Ctx.Put(r, c)
		}
	})
}

func (s *ORSet) Elements() []string {
	uniq := mapx.NewStringMap[bool]()
	s.Entries.ForEach(func(_ string, e OREntry) {
		uniq.Put(e.Elem, true)
	})
	out := make([]string, 0, uniq.Len())
	uniq.ForEach(func(e string, _ bool) {
		out = append(out, e)
	})
	sortx.SortStable(out, coreio.CompareStrings)
	return out
}

func (s *ORSet) Equal(other *ORSet) bool {
	if s.Entries.Len() != other.Entries.Len() || s.Ctx.Len() != other.Ctx.Len() {
		return false
	}
	eq := true
	s.Entries.ForEach(func(k string, _ OREntry) {
		if !other.Entries.Has(k) {
			eq = false
		}
	})
	if !eq {
		return false
	}
	s.Ctx.ForEach(func(k string, v int64) {
		if ov, ok := other.Ctx.Get(k); !ok || ov != v {
			eq = false
		}
	})
	return eq
}

// --- 3. HLC & LWW-Map ---

type HLC struct {
	PhysicalMs int64
	Logical    int64
	ReplicaID  string
}

func CompareHLC(a, b HLC) int {
	if a.PhysicalMs < b.PhysicalMs {
		return -1
	}
	if a.PhysicalMs > b.PhysicalMs {
		return 1
	}
	if a.Logical < b.Logical {
		return -1
	}
	if a.Logical > b.Logical {
		return 1
	}
	return coreio.CompareStrings(a.ReplicaID, b.ReplicaID)
}

type LWWEntry struct {
	ValJSON string
	Deleted bool
	TS      HLC
}

type LWWMap struct {
	Entries *mapx.Map[string, LWWEntry]
	Clock   HLC
}

func NewLWWMap(replicaID string) *LWWMap {
	return &LWWMap{
		Entries: mapx.NewStringMap[LWWEntry](),
		Clock:   HLC{ReplicaID: replicaID},
	}
}

func (m *LWWMap) Clone() *LWWMap {
	out := NewLWWMap(m.Clock.ReplicaID)
	out.Clock = m.Clock
	m.Entries.ForEach(func(k string, e LWWEntry) { out.Entries.Put(k, e) })
	return out
}

func (m *LWWMap) nextTS(wallMs int64, replica string) HLC {
	if wallMs > m.Clock.PhysicalMs {
		m.Clock.PhysicalMs = wallMs
		m.Clock.Logical = 0
	} else {
		m.Clock.Logical++
	}
	if replica != "" {
		m.Clock.ReplicaID = replica
	}
	return m.Clock
}

func (m *LWWMap) Put(key, valJSON, replica string, wallMs int64) {
	ts := m.nextTS(wallMs, replica)
	cur, ok := m.Entries.Get(key)
	if !ok || CompareHLC(ts, cur.TS) > 0 {
		m.Entries.Put(key, LWWEntry{ValJSON: valJSON, Deleted: false, TS: ts})
	}
}

func (m *LWWMap) Delete(key, replica string, wallMs int64) {
	ts := m.nextTS(wallMs, replica)
	cur, ok := m.Entries.Get(key)
	if !ok || CompareHLC(ts, cur.TS) > 0 {
		m.Entries.Put(key, LWWEntry{Deleted: true, TS: ts})
	}
}

func (m *LWWMap) Merge(other *LWWMap) {
	if other == nil {
		return
	}
	if other.Clock.PhysicalMs > m.Clock.PhysicalMs {
		m.Clock.PhysicalMs = other.Clock.PhysicalMs
		m.Clock.Logical = other.Clock.Logical
	} else if other.Clock.PhysicalMs == m.Clock.PhysicalMs && other.Clock.Logical > m.Clock.Logical {
		m.Clock.Logical = other.Clock.Logical
	}
	other.Entries.ForEach(func(k string, oe LWWEntry) {
		cur, ok := m.Entries.Get(k)
		if !ok || CompareHLC(oe.TS, cur.TS) > 0 {
			m.Entries.Put(k, oe)
		}
	})
}

func (m *LWWMap) LiveMap() []struct {
	Key     string
	ValJSON string
} {
	var keys []string
	m.Entries.ForEach(func(k string, e LWWEntry) {
		if !e.Deleted {
			keys = append(keys, k)
		}
	})
	sortx.SortStable(keys, coreio.CompareStrings)
	out := make([]struct {
		Key     string
		ValJSON string
	}, len(keys))
	for i, k := range keys {
		e, _ := m.Entries.Get(k)
		out[i].Key = k
		out[i].ValJSON = e.ValJSON
	}
	return out
}

func (m *LWWMap) Equal(other *LWWMap) bool {
	if m.Entries.Len() != other.Entries.Len() {
		return false
	}
	eq := true
	m.Entries.ForEach(func(k string, e LWWEntry) {
		oe, ok := other.Entries.Get(k)
		if !ok || e.Deleted != oe.Deleted || e.ValJSON != oe.ValJSON || CompareHLC(e.TS, oe.TS) != 0 {
			eq = false
		}
	})
	return eq
}

// --- 4. RGA (Replicated Growable Array) Collaborative Text CRDT ---

type RGANodeID struct {
	Lamport uint64
	Replica string
}

func (id RGANodeID) Key() string {
	return coreio.FormatUintDecimal(id.Lamport) + "\x00" + id.Replica
}

func (id RGANodeID) IsHead() bool {
	return id.Lamport == 0 && id.Replica == ""
}

// CompareRGAOrder orders higher Lamport first, breaking ties by higher Replica UTF-8 order.
func CompareRGAOrder(a, b RGANodeID) int {
	if a.Lamport > b.Lamport {
		return 1
	}
	if a.Lamport < b.Lamport {
		return -1
	}
	return coreio.CompareStrings(a.Replica, b.Replica)
}

type RGANode struct {
	ID         RGANodeID
	OriginLeft RGANodeID
	Char       rune
	Deleted    bool
}

type RGAText struct {
	Nodes          []*RGANode
	ByID           *mapx.Map[string, *RGANode]
	MaxLamport     uint64
	PendingInserts []*RGANode
	PendingDeletes *mapx.Map[string, bool]
}

func NewRGAText() *RGAText {
	return &RGAText{
		ByID:           mapx.NewStringMap[*RGANode](),
		PendingDeletes: mapx.NewStringMap[bool](),
	}
}

func (r *RGAText) Clone() *RGAText {
	out := NewRGAText()
	out.MaxLamport = r.MaxLamport
	out.Nodes = make([]*RGANode, len(r.Nodes))
	for i, n := range r.Nodes {
		cp := *n
		out.Nodes[i] = &cp
		out.ByID.Put(cp.ID.Key(), &cp)
	}
	for _, p := range r.PendingInserts {
		cp := *p
		out.PendingInserts = append(out.PendingInserts, &cp)
	}
	r.PendingDeletes.ForEach(func(k string, v bool) { out.PendingDeletes.Put(k, v) })
	return out
}

func (r *RGAText) visibleIndexOrigin(visIdx int) RGANodeID {
	if visIdx <= 0 {
		return RGANodeID{}
	}
	count := 0
	for _, n := range r.Nodes {
		if !n.Deleted {
			count++
			if count == visIdx {
				return n.ID
			}
		}
	}
	// Clamp to last visible or HEAD
	for i := len(r.Nodes) - 1; i >= 0; i-- {
		if !r.Nodes[i].Deleted {
			return r.Nodes[i].ID
		}
	}
	return RGANodeID{}
}

func (r *RGAText) InsertAtNodes(visIdx int, text string, replica string) []*RGANode {
	origin := r.visibleIndexOrigin(visIdx)
	var created []*RGANode
	for _, ch := range text {
		r.MaxLamport++
		node := &RGANode{
			ID:         RGANodeID{Lamport: r.MaxLamport, Replica: replica},
			OriginLeft: origin,
			Char:       ch,
		}
		r.applyInsert(node)
		cp := *node
		created = append(created, &cp)
		origin = node.ID
	}
	return created
}

func (r *RGAText) InsertAt(visIdx int, text string, replica string) {
	_ = r.InsertAtNodes(visIdx, text, replica)
}

func (r *RGAText) DeleteAtNodes(visIdx int, count int) []*RGANode {
	if visIdx < 0 {
		visIdx = 0
	}
	if count <= 0 {
		return nil
	}
	visPos := 0
	var delNodes []*RGANode
	for _, n := range r.Nodes {
		if n.Deleted {
			continue
		}
		if visPos >= visIdx {
			n.Deleted = true
			cp := *n
			delNodes = append(delNodes, &cp)
			if len(delNodes) >= count {
				break
			}
		}
		visPos++
	}
	return delNodes
}

func (r *RGAText) DeleteAt(visIdx int, count int) {
	_ = r.DeleteAtNodes(visIdx, count)
}

func (r *RGAText) applyInsert(in *RGANode) {
	if in.ID.Lamport > r.MaxLamport {
		r.MaxLamport = in.ID.Lamport
	}
	k := in.ID.Key()
	if existing, ok := r.ByID.Get(k); ok {
		if in.Deleted {
			existing.Deleted = true
		}
		return
	}
	if !in.OriginLeft.IsHead() && !r.ByID.Has(in.OriginLeft.Key()) {
		// Buffer out-of-order insert until OriginLeft arrives
		for _, p := range r.PendingInserts {
			if p.ID.Key() == k {
				if in.Deleted {
					p.Deleted = true
				}
				return
			}
		}
		cp := *in
		r.PendingInserts = append(r.PendingInserts, &cp)
		return
	}

	r.insertReady(in)
	// Drain any pending inserts now unblocked
	for {
		progressed := false
		var rem []*RGANode
		for _, p := range r.PendingInserts {
			if p.OriginLeft.IsHead() || r.ByID.Has(p.OriginLeft.Key()) {
				r.insertReady(p)
				progressed = true
			} else {
				rem = append(rem, p)
			}
		}
		r.PendingInserts = rem
		if !progressed {
			break
		}
	}
}

func (r *RGAText) insertReady(in *RGANode) {
	k := in.ID.Key()
	if existing, ok := r.ByID.Get(k); ok {
		if in.Deleted {
			existing.Deleted = true
		}
		return
	}
	cp := *in
	if _, delPend := r.PendingDeletes.Delete(k); delPend {
		cp.Deleted = true
	}

	startIdx := 0
	if !cp.OriginLeft.IsHead() {
		found := false
		okKey := cp.OriginLeft.Key()
		for i, n := range r.Nodes {
			if n.ID.Key() == okKey {
				startIdx = i + 1
				found = true
				break
			}
		}
		if !found {
			startIdx = len(r.Nodes)
		}
	}

	skipped := mapx.NewStringMap[bool]()
	insIdx := startIdx
	for insIdx < len(r.Nodes) {
		cur := r.Nodes[insIdx]
		if cur.OriginLeft == cp.OriginLeft {
			if CompareRGAOrder(cur.ID, cp.ID) > 0 {
				skipped.Put(cur.ID.Key(), true)
				insIdx++
				continue
			}
			break
		}
		if skipped.Has(cur.OriginLeft.Key()) {
			skipped.Put(cur.ID.Key(), true)
			insIdx++
			continue
		}
		break
	}

	r.Nodes = append(r.Nodes, nil)
	copy(r.Nodes[insIdx+1:], r.Nodes[insIdx:])
	r.Nodes[insIdx] = &cp
	r.ByID.Put(k, &cp)
}

func (r *RGAText) applyDelete(id RGANodeID) {
	k := id.Key()
	if n, ok := r.ByID.Get(k); ok {
		n.Deleted = true
		return
	}
	for _, p := range r.PendingInserts {
		if p.ID.Key() == k {
			p.Deleted = true
			return
		}
	}
	r.PendingDeletes.Put(k, true)
}

func (r *RGAText) Merge(other *RGAText) {
	if other == nil {
		return
	}
	if other.MaxLamport > r.MaxLamport {
		r.MaxLamport = other.MaxLamport
	}
	for _, n := range other.Nodes {
		r.applyInsert(n)
	}
	for _, p := range other.PendingInserts {
		r.applyInsert(p)
	}
	other.PendingDeletes.ForEach(func(k string, _ bool) {
		sep := strings.IndexByte(k, 0)
		if sep > 0 {
			lam, _ := coreio.ParseUint64(k[:sep])
			r.applyDelete(RGANodeID{Lamport: lam, Replica: k[sep+1:]})
		}
	})
}

func (r *RGAText) String() string {
	var b strings.Builder
	for _, n := range r.Nodes {
		if !n.Deleted {
			b.WriteRune(n.Char)
		}
	}
	return b.String()
}

func (r *RGAText) Equal(other *RGAText) bool {
	if len(r.Nodes) != len(other.Nodes) {
		return false
	}
	for i := range r.Nodes {
		a, b := r.Nodes[i], other.Nodes[i]
		if a.ID != b.ID || a.OriginLeft != b.OriginLeft || a.Char != b.Char || a.Deleted != b.Deleted {
			return false
		}
	}
	return true
}

// --- Full Composite State & Serialization ---

type ReplicaState struct {
	ReplicaID string
	PN        *PNCounter
	OR        *ORSet
	LWW       *LWWMap
	RGA       *RGAText
}

func NewReplicaState(replicaID string) *ReplicaState {
	return &ReplicaState{
		ReplicaID: replicaID,
		PN:        NewPNCounter(),
		OR:        NewORSet(),
		LWW:       NewLWWMap(replicaID),
		RGA:       NewRGAText(),
	}
}

func (s *ReplicaState) Merge(other *ReplicaState) {
	if other == nil {
		return
	}
	s.PN.Merge(other.PN)
	s.OR.Merge(other.OR)
	s.LWW.Merge(other.LWW)
	s.RGA.Merge(other.RGA)
}

func (s *ReplicaState) ReadJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("pn", jsonx.IntVal(s.PN.Value()))
	elems := s.OR.Elements()
	orArr := make([]*jsonx.Value, len(elems))
	for i, e := range elems {
		orArr[i] = jsonx.StringVal(e)
	}
	obj.ObjSet("orset", jsonx.ArrayVal(orArr))

	lm := s.LWW.LiveMap()
	lwwObj := jsonx.ObjectVal()
	for _, item := range lm {
		pv, err := jsonx.Parse([]byte(item.ValJSON), jsonx.DefaultMaxDepth)
		if err != nil {
			pv = jsonx.StringVal(item.ValJSON)
		}
		lwwObj.ObjSet(item.Key, pv)
	}
	obj.ObjSet("lwwmap", lwwObj)
	obj.ObjSet("rga", jsonx.StringVal(s.RGA.String()))
	return obj
}

func (s *ReplicaState) EncodeDeltaJSON() *jsonx.Value {
	root := jsonx.ObjectVal()

	// PN
	pnObj := jsonx.ObjectVal()
	pObj := jsonx.ObjectVal()
	s.PN.P.ForEach(func(k string, v int64) { pObj.ObjSet(k, jsonx.IntVal(v)) })
	nObj := jsonx.ObjectVal()
	s.PN.N.ForEach(func(k string, v int64) { nObj.ObjSet(k, jsonx.IntVal(v)) })
	pnObj.ObjSet("p", pObj)
	pnObj.ObjSet("n", nObj)
	root.ObjSet("pn", pnObj)

	// ORSet
	orObj := jsonx.ObjectVal()
	var entArr []*jsonx.Value
	s.OR.Entries.ForEach(func(_ string, e OREntry) {
		eo := jsonx.ObjectVal()
		eo.ObjSet("e", jsonx.StringVal(e.Elem))
		eo.ObjSet("r", jsonx.StringVal(e.Dot.Replica))
		eo.ObjSet("c", jsonx.IntVal(e.Dot.Counter))
		entArr = append(entArr, eo)
	})
	ctxObj := jsonx.ObjectVal()
	s.OR.Ctx.ForEach(func(k string, v int64) { ctxObj.ObjSet(k, jsonx.IntVal(v)) })
	orObj.ObjSet("entries", jsonx.ArrayVal(entArr))
	orObj.ObjSet("ctx", ctxObj)
	root.ObjSet("or", orObj)

	// LWWMap
	lwwArr := make([]*jsonx.Value, 0, s.LWW.Entries.Len())
	s.LWW.Entries.ForEach(func(k string, e LWWEntry) {
		eo := jsonx.ObjectVal()
		eo.ObjSet("k", jsonx.StringVal(k))
		eo.ObjSet("v", jsonx.StringVal(e.ValJSON))
		eo.ObjSet("d", jsonx.BoolVal(e.Deleted))
		eo.ObjSet("p", jsonx.IntVal(e.TS.PhysicalMs))
		eo.ObjSet("l", jsonx.IntVal(e.TS.Logical))
		eo.ObjSet("r", jsonx.StringVal(e.TS.ReplicaID))
		lwwArr = append(lwwArr, eo)
	})
	root.ObjSet("lww", jsonx.ArrayVal(lwwArr))

	// RGA
	rgaArr := make([]*jsonx.Value, len(s.RGA.Nodes))
	for i, n := range s.RGA.Nodes {
		no := jsonx.ObjectVal()
		no.ObjSet("l", jsonx.UintVal(n.ID.Lamport))
		no.ObjSet("r", jsonx.StringVal(n.ID.Replica))
		no.ObjSet("ol", jsonx.UintVal(n.OriginLeft.Lamport))
		no.ObjSet("or", jsonx.StringVal(n.OriginLeft.Replica))
		no.ObjSet("ch", jsonx.StringVal(string(n.Char)))
		no.ObjSet("d", jsonx.BoolVal(n.Deleted))
		rgaArr[i] = no
	}
	root.ObjSet("rga", jsonx.ArrayVal(rgaArr))
	return root
}

func DecodeReplicaStateJSON(v *jsonx.Value) (*ReplicaState, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("crdtx: invalid state json")
	}
	st := NewReplicaState("")
	if pnObj, ok := v.ObjGet("pn"); ok && pnObj.Kind == jsonx.KindObject {
		if pObj, okP := pnObj.ObjGet("p"); okP && pObj.Kind == jsonx.KindObject {
			pObj.ObjForEach(func(k string, val *jsonx.Value) {
				if n, okN := coreio.ParseInt64(val.NumRaw); okN {
					st.PN.P.Put(k, n)
				}
			})
		}
		if nObj, okN := pnObj.ObjGet("n"); okN && nObj.Kind == jsonx.KindObject {
			nObj.ObjForEach(func(k string, val *jsonx.Value) {
				if n, okN := coreio.ParseInt64(val.NumRaw); okN {
					st.PN.N.Put(k, n)
				}
			})
		}
	}
	if orObj, ok := v.ObjGet("or"); ok && orObj.Kind == jsonx.KindObject {
		if ents, okE := orObj.ObjGet("entries"); okE && ents.Kind == jsonx.KindArray {
			for _, el := range ents.Arr {
				ev, _ := el.ObjGet("e")
				rv, _ := el.ObjGet("r")
				cv, _ := el.ObjGet("c")
				if ev == nil || rv == nil || cv == nil {
					continue
				}
				c, _ := coreio.ParseInt64(cv.NumRaw)
				ent := OREntry{Elem: ev.Str, Dot: ORDot{Replica: rv.Str, Counter: c}}
				st.OR.Entries.Put(orEntryKey(ent), ent)
			}
		}
		if ctxObj, okC := orObj.ObjGet("ctx"); okC && ctxObj.Kind == jsonx.KindObject {
			ctxObj.ObjForEach(func(k string, val *jsonx.Value) {
				if n, okN := coreio.ParseInt64(val.NumRaw); okN {
					st.OR.Ctx.Put(k, n)
				}
			})
		}
	}
	if lwwArr, ok := v.ObjGet("lww"); ok && lwwArr.Kind == jsonx.KindArray {
		for _, el := range lwwArr.Arr {
			kv, _ := el.ObjGet("k")
			vv, _ := el.ObjGet("v")
			dv, _ := el.ObjGet("d")
			pv, _ := el.ObjGet("p")
			lv, _ := el.ObjGet("l")
			rv, _ := el.ObjGet("r")
			if kv == nil || vv == nil || dv == nil || pv == nil || lv == nil || rv == nil {
				continue
			}
			p, _ := coreio.ParseInt64(pv.NumRaw)
			l, _ := coreio.ParseInt64(lv.NumRaw)
			st.LWW.Entries.Put(kv.Str, LWWEntry{
				ValJSON: vv.Str,
				Deleted: dv.Bool,
				TS:      HLC{PhysicalMs: p, Logical: l, ReplicaID: rv.Str},
			})
		}
	}
	if rgaArr, ok := v.ObjGet("rga"); ok && rgaArr.Kind == jsonx.KindArray {
		for _, el := range rgaArr.Arr {
			lv, _ := el.ObjGet("l")
			rv, _ := el.ObjGet("r")
			olv, _ := el.ObjGet("ol")
			orv, _ := el.ObjGet("or")
			chv, _ := el.ObjGet("ch")
			dv, _ := el.ObjGet("d")
			if lv == nil || rv == nil || olv == nil || orv == nil || chv == nil || dv == nil {
				continue
			}
			lam, _ := coreio.ParseUint64(lv.NumRaw)
			olam, _ := coreio.ParseUint64(olv.NumRaw)
			ch, _ := utf8.DecodeRuneInString(chv.Str)
			st.RGA.Nodes = append(st.RGA.Nodes, &RGANode{
				ID:         RGANodeID{Lamport: lam, Replica: rv.Str},
				OriginLeft: RGANodeID{Lamport: olam, Replica: orv.Str},
				Char:       ch,
				Deleted:    dv.Bool,
			})
		}
	}
	return st, nil
}

// VerifyAlgebraicLaws runs trials random (A, B, C) triples verifying commutativity, associativity, and idempotence.
func VerifyAlgebraicLaws(seed uint64, trials int) error {
	rng := logx.NewSplitMix64(seed)
	elems := []string{"a", "b", "c", "d"}
	keys := []string{"k1", "k2", "k3"}

	genState := func(base *ReplicaState, rep string) *ReplicaState {
		st := NewReplicaState(rep)
		if base != nil {
			st.PN = base.PN.Clone()
			st.OR = base.OR.Clone()
			st.LWW = base.LWW.Clone()
			st.RGA = base.RGA.Clone()
		}
		steps := 3 + int(rng.NextUint64()%6)
		for i := 0; i < steps; i++ {
			switch rng.NextUint64() % 6 {
			case 0:
				st.PN.Inc(rep, int64(1+rng.NextUint64()%5))
			case 1:
				st.PN.Dec(rep, int64(1+rng.NextUint64()%5))
			case 2:
				st.OR.Add(rep, elems[int(rng.NextUint64()%uint64(len(elems)))])
			case 3:
				st.OR.Remove(elems[int(rng.NextUint64()%uint64(len(elems)))])
			case 4:
				k := keys[int(rng.NextUint64()%uint64(len(keys)))]
				wall := int64(100 + rng.NextUint64()%20)
				st.LWW.Put(k, `"`+rep+`"`, rep, wall)
			case 5:
				txtLen := len([]rune(st.RGA.String()))
				pos := 0
				if txtLen > 0 {
					pos = int(rng.NextUint64() % uint64(txtLen+1))
				}
				if txtLen > 0 && rng.NextUint64()%3 == 0 {
					st.RGA.DeleteAt(pos, 1)
				} else {
					ch := string(rune('a' + (rng.NextUint64() % 26)))
					st.RGA.InsertAt(pos, ch, rep)
				}
			}
		}
		return st
	}

	clone := func(s *ReplicaState) *ReplicaState {
		return &ReplicaState{
			ReplicaID: s.ReplicaID,
			PN:        s.PN.Clone(),
			OR:        s.OR.Clone(),
			LWW:       s.LWW.Clone(),
			RGA:       s.RGA.Clone(),
		}
	}

	equal := func(a, b *ReplicaState) bool {
		return a.PN.Equal(b.PN) && a.OR.Equal(b.OR) && a.LWW.Equal(b.LWW) && a.RGA.Equal(b.RGA)
	}

	for i := 0; i < trials; i++ {
		base := genState(nil, "base")
		A := genState(base, "r0")
		B := genState(base, "r1")
		C := genState(base, "r2")

		// Idempotence: join(A, A) == A
		aa := clone(A)
		aa.Merge(A)
		if !equal(aa, A) {
			return errors.New("idempotence violated")
		}

		// Commutativity: join(A, B) == join(B, A)
		ab := clone(A)
		ab.Merge(B)
		ba := clone(B)
		ba.Merge(A)
		if !equal(ab, ba) {
			return errors.New("commutativity violated")
		}

		// Associativity: join(join(A, B), C) == join(A, join(B, C))
		abc1 := clone(A)
		abc1.Merge(B)
		abc1.Merge(C)

		bc := clone(B)
		bc.Merge(C)
		abc2 := clone(A)
		abc2.Merge(bc)
		if !equal(abc1, abc2) {
			return errors.New("associativity violated")
		}
	}
	return nil
}

// --- Maelstrom Sync Node ---

type SyncNode struct {
	mu      sync.Mutex
	nodeID  string
	nodeIDs []string
	state   *ReplicaState
	delta   *ReplicaState
	dirty   bool
	outW    io.Writer
	outMu   sync.Mutex
	stopCh  chan struct{}
}

func NewSyncNode(outW io.Writer) *SyncNode {
	return &SyncNode{
		state:  NewReplicaState(""),
		delta:  NewReplicaState(""),
		outW:   outW,
		stopCh: make(chan struct{}),
	}
}

func (n *SyncNode) send(dest string, body *jsonx.Value) {
	_ = swimx.WriteMessage(n.outW, &n.outMu, swimx.MaelstromEnvelope{
		Src:  n.nodeID,
		Dest: dest,
		Body: body,
	})
}

func (n *SyncNode) sendReply(src string, inReplyTo int64, typ string, extra func(b *jsonx.Value)) {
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

func (n *SyncNode) broadcastDeltaLocked() {
	if len(n.nodeIDs) <= 1 || !n.dirty {
		return
	}
	delta := n.delta.EncodeDeltaJSON()
	for _, peer := range n.nodeIDs {
		if peer == n.nodeID {
			continue
		}
		b := jsonx.ObjectVal()
		b.ObjSet("type", jsonx.StringVal("crdt_delta"))
		b.ObjSet("state", delta)
		n.send(peer, b)
	}
	n.delta = NewReplicaState(n.nodeID)
	n.dirty = false
}

func (n *SyncNode) broadcastFullLocked() {
	if len(n.nodeIDs) <= 1 {
		return
	}
	full := n.state.EncodeDeltaJSON()
	for _, peer := range n.nodeIDs {
		if peer == n.nodeID {
			continue
		}
		b := jsonx.ObjectVal()
		b.ObjSet("type", jsonx.StringVal("crdt_delta"))
		b.ObjSet("state", full)
		n.send(peer, b)
	}
	n.delta = NewReplicaState(n.nodeID)
	n.dirty = false
}

func (n *SyncNode) applyOpLocked(v *jsonx.Value) error {
	crdtV, okC := v.ObjGet("crdt")
	opV, okO := v.ObjGet("op")
	if !okC || !okO || crdtV.Kind != jsonx.KindString || opV.Kind != jsonx.KindString {
		return errors.New("missing crdt or op")
	}
	switch crdtV.Str {
	case "pn":
		var delta int64 = 1
		if dv, ok := v.ObjGet("delta"); ok && dv.Kind == jsonx.KindNumber {
			delta, _ = coreio.ParseInt64(dv.NumRaw)
		}
		if opV.Str == "inc" {
			n.state.PN.Inc(n.nodeID, delta)
			if pv, okP := n.state.PN.P.Get(n.nodeID); okP {
				n.delta.PN.P.Put(n.nodeID, pv)
			}
		} else if opV.Str == "dec" {
			n.state.PN.Dec(n.nodeID, delta)
			if nv, okN := n.state.PN.N.Get(n.nodeID); okN {
				n.delta.PN.N.Put(n.nodeID, nv)
			}
		} else {
			return errors.New("unknown pn op")
		}
	case "orset":
		ev, okE := v.ObjGet("elem")
		if !okE || ev.Kind != jsonx.KindString {
			return errors.New("missing elem")
		}
		if opV.Str == "add" {
			n.state.OR.Add(n.nodeID, ev.Str)
			n.delta.OR = n.state.OR
		} else if opV.Str == "remove" {
			n.state.OR.Remove(ev.Str)
			n.delta.OR = n.state.OR
		} else {
			return errors.New("unknown orset op")
		}
	case "lwwmap":
		kv, okK := v.ObjGet("key")
		if !okK || kv.Kind != jsonx.KindString {
			return errors.New("missing key")
		}
		wallMs := time.Now().UnixMilli()
		if wv, okW := v.ObjGet("wall_ms"); okW && wv.Kind == jsonx.KindNumber {
			wallMs, _ = coreio.ParseInt64(wv.NumRaw)
		}
		if opV.Str == "put" {
			vv, okV := v.ObjGet("val")
			if !okV {
				return errors.New("missing val")
			}
			enc, _ := jsonx.EncodeCanonicalJCS(vv)
			n.state.LWW.Put(kv.Str, string(enc), n.nodeID, wallMs)
			if le, okL := n.state.LWW.Entries.Get(kv.Str); okL {
				n.delta.LWW.Entries.Put(kv.Str, le)
			}
		} else if opV.Str == "del" {
			n.state.LWW.Delete(kv.Str, n.nodeID, wallMs)
			if le, okL := n.state.LWW.Entries.Get(kv.Str); okL {
				n.delta.LWW.Entries.Put(kv.Str, le)
			}
		} else {
			return errors.New("unknown lwwmap op")
		}
	case "rga":
		var idx int
		if iv, okI := v.ObjGet("index"); okI && iv.Kind == jsonx.KindNumber {
			nVal, _ := coreio.ParseInt64(iv.NumRaw)
			idx = int(nVal)
		}
		if opV.Str == "insert" {
			tv, okT := v.ObjGet("text")
			if !okT || tv.Kind != jsonx.KindString {
				return errors.New("missing text")
			}
			created := n.state.RGA.InsertAtNodes(idx, tv.Str, n.nodeID)
			n.delta.RGA.Nodes = append(n.delta.RGA.Nodes, created...)
		} else if opV.Str == "delete" {
			count := 1
			if cv, okCnt := v.ObjGet("count"); okCnt && cv.Kind == jsonx.KindNumber {
				cVal, _ := coreio.ParseInt64(cv.NumRaw)
				count = int(cVal)
			}
			deleted := n.state.RGA.DeleteAtNodes(idx, count)
			n.delta.RGA.Nodes = append(n.delta.RGA.Nodes, deleted...)
		} else {
			return errors.New("unknown rga op")
		}
	default:
		return errors.New("unknown crdt type")
	}
	n.dirty = true
	return nil
}

func (n *SyncNode) handleMessage(env swimx.MaelstromEnvelope) {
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

	n.mu.Lock()
	defer n.mu.Unlock()

	switch tv.Str {
	case "init":
		if nv, okN := env.Body.ObjGet("node_id"); okN && nv.Kind == jsonx.KindString {
			n.nodeID = nv.Str
			n.state.ReplicaID = nv.Str
			n.state.LWW.Clock.ReplicaID = nv.Str
		}
		n.nodeIDs = nil
		if arrV, okA := env.Body.ObjGet("node_ids"); okA && arrV.Kind == jsonx.KindArray {
			for _, el := range arrV.Arr {
				if el.Kind == jsonx.KindString {
					n.nodeIDs = append(n.nodeIDs, el.Str)
				}
			}
		}
		n.sendReply(env.Src, msgID, "init_ok", nil)

	case "crdt_op":
		if err := n.applyOpLocked(env.Body); err != nil {
			n.sendReply(env.Src, msgID, "error", func(b *jsonx.Value) {
				b.ObjSet("text", jsonx.StringVal(err.Error()))
			})
			return
		}
		n.broadcastDeltaLocked()
		n.sendReply(env.Src, msgID, "crdt_op_ok", nil)

	case "crdt_read":
		r := n.state.ReadJSON()
		n.sendReply(env.Src, msgID, "crdt_read_ok", func(b *jsonx.Value) {
			r.ObjForEach(func(k string, v *jsonx.Value) {
				b.ObjSet(k, v)
			})
		})

	case "crdt_sync", "crdt_delta":
		if sv, okS := env.Body.ObjGet("state"); okS {
			if other, err := DecodeReplicaStateJSON(sv); err == nil {
				n.state.Merge(other)
			}
		}
		if tv.Str == "crdt_sync" {
			n.broadcastFullLocked()
			if msgID >= 0 {
				n.sendReply(env.Src, msgID, "crdt_sync_ok", nil)
			}
		}
	}
}

func (n *SyncNode) Run(stdin io.Reader) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	msgCh := make(chan swimx.MaelstromEnvelope, 256)
	eofCh := make(chan struct{})
	go func() {
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			env, err := swimx.ReadMessage(br)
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

	syncTicker := time.NewTicker(80 * time.Millisecond)
	defer syncTicker.Stop()

	for {
		select {
		case env := <-msgCh:
			n.handleMessage(env)
		case <-syncTicker.C:
			n.mu.Lock()
			if len(n.nodeIDs) > 1 {
				n.broadcastDeltaLocked()
			}
			n.mu.Unlock()
		case <-eofCh:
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

// CLI runs the delta-crdt command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "eval" {
		var raw []byte
		var err error
		if len(args) > 2 {
			_, _ = io.WriteString(stderr, "usage: delta-crdt eval [FILE]\n")
			return 2
		}
		if len(args) == 2 {
			raw, err = os.ReadFile(args[1])
		} else {
			raw, err = io.ReadAll(stdin)
		}
		if err != nil {
			_, _ = io.WriteString(stderr, "delta-crdt eval: "+err.Error()+"\n")
			return 1
		}
		v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_, _ = io.WriteString(stderr, "delta-crdt eval: invalid json\n")
			return 1
		}
		modeV, _ := v.ObjGet("mode")
		if modeV == nil || modeV.Kind != jsonx.KindString {
			_, _ = io.WriteString(stderr, "delta-crdt eval: missing mode\n")
			return 1
		}
		switch modeV.Str {
		case "verify_laws":
			seed := uint64(42)
			trials := 500
			if sv, ok := v.ObjGet("seed"); ok && sv.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseUint64(sv.NumRaw); okN {
					seed = n
				}
			}
			if tv, ok := v.ObjGet("trials"); ok && tv.Kind == jsonx.KindNumber {
				if n, okN := coreio.ParseInt64(tv.NumRaw); okN && n > 0 {
					trials = int(n)
				}
			}
			if err := VerifyAlgebraicLaws(seed, trials); err != nil {
				_, _ = io.WriteString(stderr, "delta-crdt verify_laws failed: "+err.Error()+"\n")
				return 1
			}
			out := jsonx.ObjectVal()
			out.ObjSet("ok", jsonx.BoolVal(true))
			out.ObjSet("trials", jsonx.IntVal(int64(trials)))
			b, _ := jsonx.EncodeCanonicalJCS(out)
			_, _ = stdout.Write(append(b, '\n'))
			return 0

		case "trace":
			replicas := mapx.NewStringMap[*ReplicaState]()
			if rv, ok := v.ObjGet("replicas"); ok && rv.Kind == jsonx.KindArray {
				for _, el := range rv.Arr {
					if el.Kind == jsonx.KindString {
						replicas.Put(el.Str, NewReplicaState(el.Str))
					}
				}
			}
			if ov, ok := v.ObjGet("ops"); ok && ov.Kind == jsonx.KindArray {
				for _, opObj := range ov.Arr {
					if opObj.Kind != jsonx.KindObject {
						continue
					}
					kindV, _ := opObj.ObjGet("type")
					if kindV != nil && kindV.Str == "merge" {
						fromV, _ := opObj.ObjGet("from")
						toV, _ := opObj.ObjGet("to")
						if fromV != nil && toV != nil {
							fr, ok1 := replicas.Get(fromV.Str)
							to, ok2 := replicas.Get(toV.Str)
							if ok1 && ok2 {
								to.Merge(fr)
							}
						}
						continue
					}
					repV, _ := opObj.ObjGet("replica")
					if repV == nil {
						continue
					}
					st, okR := replicas.Get(repV.Str)
					if !okR {
						st = NewReplicaState(repV.Str)
						replicas.Put(repV.Str, st)
					}
					sn := &SyncNode{nodeID: repV.Str, state: st}
					_ = sn.applyOpLocked(opObj)
				}
			}
			// Merge all into sorted final state
			var names []string
			replicas.ForEach(func(k string, _ *ReplicaState) { names = append(names, k) })
			sortx.SortStable(names, coreio.CompareStrings)
			merged := NewReplicaState("merged")
			for _, name := range names {
				st, _ := replicas.Get(name)
				merged.Merge(st)
			}
			b, _ := jsonx.EncodeCanonicalJCS(merged.ReadJSON())
			_, _ = stdout.Write(append(b, '\n'))
			return 0

		default:
			_, _ = io.WriteString(stderr, "delta-crdt eval: unknown mode\n")
			return 1
		}
	}

	if len(args) > 0 && args[0] != "serve" {
		_, _ = io.WriteString(stderr, "delta-crdt: unknown subcommand or flag: "+args[0]+"\n")
		return 2
	}

	if err := NewSyncNode(stdout).Run(stdin); err != nil && !errors.Is(err, io.EOF) {
		_, _ = io.WriteString(stderr, "delta-crdt: "+err.Error()+"\n")
		return 1
	}
	return 0
}
