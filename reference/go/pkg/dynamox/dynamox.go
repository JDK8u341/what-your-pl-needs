package dynamox

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/snapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/swimx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = logx.LevelInfo
	_ = snapx.SnapOptions{}
}

// --- 1. Virtual-Node Consistent Hash Ring ---

type vnodePoint struct {
	token  uint64
	nodeID string
}

// HashRing implements SHA-256 virtual-node consistent hashing.
type HashRing struct {
	mu     sync.RWMutex
	vnodes int
	nodes  *mapx.Map[string, bool]
	ring   []vnodePoint
}

func NewHashRing(vnodes int) *HashRing {
	if vnodes <= 0 {
		vnodes = 64
	}
	return &HashRing{
		vnodes: vnodes,
		nodes:  mapx.NewStringMap[bool](),
	}
}

func KeyToken(key string) uint64 {
	sum := cryptox.SHA256Sum([]byte(key))
	return cborx.ReadBE64(sum[:8])
}

func (r *HashRing) AddNode(nodeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if nodeID == "" || r.nodes.Has(nodeID) {
		return
	}
	r.nodes.Put(nodeID, true)
	r.rebuildLocked()
}

func (r *HashRing) RemoveNode(nodeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.nodes.Delete(nodeID); !ok {
		return
	}
	r.rebuildLocked()
}

func (r *HashRing) Nodes() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, r.nodes.Len())
	r.nodes.ForEach(func(id string, _ bool) { out = append(out, id) })
	sortx.SortStable(out, coreio.CompareStrings)
	return out
}

func (r *HashRing) rebuildLocked() {
	var ids []string
	r.nodes.ForEach(func(id string, _ bool) { ids = append(ids, id) })
	sortx.SortStable(ids, coreio.CompareStrings)
	pts := make([]vnodePoint, 0, len(ids)*r.vnodes)
	for _, id := range ids {
		for v := 0; v < r.vnodes; v++ {
			tok := KeyToken(id + "#" + coreio.FormatIntDecimal(int64(v)))
			pts = append(pts, vnodePoint{token: tok, nodeID: id})
		}
	}
	sortx.SortStable(pts, func(a, b vnodePoint) int {
		if a.token < b.token {
			return -1
		}
		if a.token > b.token {
			return 1
		}
		return coreio.CompareStrings(a.nodeID, b.nodeID)
	})
	r.ring = pts
}

func (r *HashRing) PreferenceList(key string, n int) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	total := len(r.ring)
	if total == 0 || n <= 0 {
		return nil
	}
	tok := KeyToken(key)
	lo, hi := 0, total
	for lo < hi {
		mid := (lo + hi) / 2
		if r.ring[mid].token < tok {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= total {
		lo = 0
	}
	out := make([]string, 0, n)
	seen := mapx.NewStringMap[bool]()
	for step := 0; step < total && len(out) < n; step++ {
		nid := r.ring[(lo+step)%total].nodeID
		if !seen.Has(nid) {
			seen.Put(nid, true)
			out = append(out, nid)
		}
	}
	return out
}

// --- 2. Vector Clocks & Sibling Resolution ---

type VectorClock struct {
	Entries *mapx.Map[string, uint64]
}

func NewVectorClock() *VectorClock {
	return &VectorClock{Entries: mapx.NewStringMap[uint64]()}
}

func (vc *VectorClock) Clone() *VectorClock {
	out := NewVectorClock()
	if vc != nil && vc.Entries != nil {
		vc.Entries.ForEach(func(k string, v uint64) { out.Entries.Put(k, v) })
	}
	return out
}

func (vc *VectorClock) Increment(nodeID string) {
	cur, _ := vc.Entries.Get(nodeID)
	vc.Entries.Put(nodeID, cur+1)
}

func (vc *VectorClock) MergeMax(other *VectorClock) {
	if other == nil || other.Entries == nil {
		return
	}
	other.Entries.ForEach(func(k string, v uint64) {
		if cur, ok := vc.Entries.Get(k); !ok || v > cur {
			vc.Entries.Put(k, v)
		}
	})
}

func (vc *VectorClock) Canonical() string {
	var keys []string
	vc.Entries.ForEach(func(k string, v uint64) {
		if v > 0 {
			keys = append(keys, k)
		}
	})
	sortx.SortStable(keys, coreio.CompareStrings)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		v, _ := vc.Entries.Get(k)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(coreio.FormatUintDecimal(v))
	}
	return b.String()
}

func (vc *VectorClock) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	if vc != nil && vc.Entries != nil {
		vc.Entries.ForEach(func(k string, v uint64) {
			if v > 0 {
				obj.ObjSet(k, jsonx.UintVal(v))
			}
		})
	}
	return obj
}

func ParseVectorClockJSON(v *jsonx.Value) *VectorClock {
	vc := NewVectorClock()
	if v == nil || v.Kind != jsonx.KindObject {
		return vc
	}
	v.ObjForEach(func(k string, val *jsonx.Value) {
		if val.Kind == jsonx.KindNumber {
			if u, ok := coreio.ParseUint64(val.NumRaw); ok && u > 0 {
				vc.Entries.Put(k, u)
			}
		}
	})
	return vc
}

// Less reports true iff a < b strictly in causal partial order.
func (a *VectorClock) Less(b *VectorClock) bool {
	strictlySmaller := false
	allLE := true
	a.Entries.ForEach(func(k string, va uint64) {
		if va == 0 {
			return
		}
		vb, _ := b.Entries.Get(k)
		if va > vb {
			allLE = false
		} else if va < vb {
			strictlySmaller = true
		}
	})
	if !allLE {
		return false
	}
	b.Entries.ForEach(func(k string, vb uint64) {
		if vb == 0 {
			return
		}
		va, _ := a.Entries.Get(k)
		if va < vb {
			strictlySmaller = true
		}
	})
	return strictlySmaller
}

func (a *VectorClock) Equal(b *VectorClock) bool {
	return a.Canonical() == b.Canonical()
}

type VersionedValue struct {
	Value string
	VC    *VectorClock
}

// MergeVersions returns maximal non-dominated versions sorted deterministically.
func MergeVersions(versions []VersionedValue) []VersionedValue {
	var survivors []VersionedValue
	for _, cand := range versions {
		dominated := false
		for _, other := range versions {
			if cand.VC.Less(other.VC) {
				dominated = true
				break
			}
		}
		if dominated {
			continue
		}
		dup := false
		canC := cand.VC.Canonical()
		for _, s := range survivors {
			if s.Value == cand.Value && s.VC.Canonical() == canC {
				dup = true
				break
			}
		}
		if !dup {
			survivors = append(survivors, VersionedValue{Value: cand.Value, VC: cand.VC.Clone()})
		}
	}
	sortx.SortStable(survivors, func(a, b VersionedValue) int {
		if c := coreio.CompareStrings(a.Value, b.Value); c != 0 {
			return c
		}
		return coreio.CompareStrings(a.VC.Canonical(), b.VC.Canonical())
	})
	return survivors
}

func versionsEqual(a, b []VersionedValue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Value != b[i].Value || a[i].VC.Canonical() != b[i].VC.Canonical() {
			return false
		}
	}
	return true
}

// --- 3. Merkle Bucket Tree (1024 leaves) ---

const MerkleLeafCount = 1024

type MerkleBucketTree struct {
	Nodes [2 * MerkleLeafCount][32]byte // 1-indexed binary heap layout: 1 = root, [1024..2047] = leaves
}

func KeyBucket(key string) int {
	return int(KeyToken(key) % MerkleLeafCount)
}

func ComputeMerkleTree(store *mapx.Map[string, []VersionedValue]) *MerkleBucketTree {
	return computeFilteredMerkleTree(store, nil)
}

func ComputeSharedMerkleTree(store *mapx.Map[string, []VersionedValue], ring *HashRing, nReplicas int, nodeA, nodeB string) *MerkleBucketTree {
	return computeFilteredMerkleTree(store, func(k string) bool {
		return isSharedReplicaKey(ring, nReplicas, k, nodeA, nodeB)
	})
}

func isSharedReplicaKey(ring *HashRing, nReplicas int, key, nodeA, nodeB string) bool {
	if ring == nil || nodeA == "" || nodeB == "" {
		return true
	}
	pref := ring.PreferenceList(key, nReplicas)
	hasA, hasB := false, false
	for _, p := range pref {
		if p == nodeA {
			hasA = true
		}
		if p == nodeB {
			hasB = true
		}
	}
	return hasA && hasB
}

func computeFilteredMerkleTree(store *mapx.Map[string, []VersionedValue], filter func(string) bool) *MerkleBucketTree {
	var buckets [MerkleLeafCount][]string
	store.ForEach(func(k string, _ []VersionedValue) {
		if filter != nil && !filter(k) {
			return
		}
		b := KeyBucket(k)
		buckets[b] = append(buckets[b], k)
	})

	t := &MerkleBucketTree{}
	for b := 0; b < MerkleLeafCount; b++ {
		keys := buckets[b]
		if len(keys) == 0 {
			continue
		}
		sortx.SortStable(keys, coreio.CompareStrings)
		h := cryptox.NewSHA256()
		for _, k := range keys {
			vers, _ := store.Get(k)
			h.Update([]byte(k))
			h.Update([]byte{0})
			for _, v := range vers {
				h.Update([]byte(v.Value))
				h.Update([]byte{0})
				h.Update([]byte(v.VC.Canonical()))
				h.Update([]byte{1})
			}
		}
		t.Nodes[MerkleLeafCount+b] = h.Final()
	}

	for idx := MerkleLeafCount - 1; idx >= 1; idx-- {
		h := cryptox.NewSHA256()
		h.Update(t.Nodes[idx*2][:])
		h.Update(t.Nodes[idx*2+1][:])
		t.Nodes[idx] = h.Final()
	}
	return t
}

func (t *MerkleBucketTree) HexHash(idx int) string {
	if idx < 1 || idx >= len(t.Nodes) {
		return ""
	}
	return hexLower32(t.Nodes[idx])
}

func hexLower32(sum [32]byte) string {
	const alpha = "0123456789abcdef"
	var out [64]byte
	for i := 0; i < 32; i++ {
		out[i*2] = alpha[sum[i]>>4]
		out[i*2+1] = alpha[sum[i]&0x0F]
	}
	return string(out[:])
}

// --- 4. Dynamo Node & Storage ---

type Config struct {
	ListenAddr string
	NodeID     string
	DataDir    string
	VNodes     int
	N          int
	R          int
	W          int
	Peers      []PeerSpec
}

type PeerSpec struct {
	ID   string
	Addr string
}

type hintRecord struct {
	Key    string
	Target string
	Vers   []VersionedValue
}

type DynamoNode struct {
	cfg        Config
	ring       *HashRing
	membership *swimx.SWIMMembership
	peerAddrs  *mapx.Map[string, string]
	wal        *walx.DB

	mu    sync.Mutex
	store *mapx.Map[string, []VersionedValue]
	hints *mapx.Map[string, []hintRecord] // targetID -> list of hints

	connMu   sync.Mutex
	connPool *mapx.Map[string, []net.Conn]

	httpSrv   *http1x.Server
	selfAddr  string
	closeOnce sync.Once
	stopCh    chan struct{}
}

func encodeVersionsJSON(vers []VersionedValue) []byte {
	arr := make([]*jsonx.Value, len(vers))
	for i, vv := range vers {
		o := jsonx.ObjectVal()
		o.ObjSet("v", jsonx.StringVal(vv.Value))
		o.ObjSet("vc", vv.VC.ToJSON())
		arr[i] = o
	}
	b, _ := jsonx.EncodeCanonicalJCS(jsonx.ArrayVal(arr))
	return b
}

func decodeVersionsJSON(v *jsonx.Value) []VersionedValue {
	if v == nil || v.Kind != jsonx.KindArray {
		return nil
	}
	var out []VersionedValue
	for _, el := range v.Arr {
		if el.Kind != jsonx.KindObject {
			continue
		}
		valV, _ := el.ObjGet("v")
		vcV, _ := el.ObjGet("vc")
		if valV == nil || valV.Kind != jsonx.KindString {
			continue
		}
		out = append(out, VersionedValue{
			Value: valV.Str,
			VC:    ParseVectorClockJSON(vcV),
		})
	}
	return MergeVersions(out)
}

func OpenDynamoNode(cfg Config) (*DynamoNode, error) {
	if cfg.NodeID == "" || cfg.DataDir == "" {
		return nil, errors.New("dynamox: node-id and data-dir required")
	}
	if cfg.VNodes <= 0 {
		cfg.VNodes = 64
	}
	if cfg.N <= 0 {
		cfg.N = 3
	}
	if cfg.R <= 0 {
		cfg.R = 2
	}
	if cfg.W <= 0 {
		cfg.W = 2
	}

	walDir := filepath.Join(cfg.DataDir, "wal")
	db, err := walx.Open(walDir, walx.Options{MaxSegBytes: 8 * 1024 * 1024})
	if err != nil {
		return nil, err
	}

	ring := NewHashRing(cfg.VNodes)
	ring.AddNode(cfg.NodeID)
	peerAddrs := mapx.NewStringMap[string]()
	var allIDs []string
	allIDs = append(allIDs, cfg.NodeID)
	for _, p := range cfg.Peers {
		if p.ID != "" && p.ID != cfg.NodeID {
			ring.AddNode(p.ID)
			peerAddrs.Put(p.ID, p.Addr)
			allIDs = append(allIDs, p.ID)
		}
	}

	n := &DynamoNode{
		cfg:        cfg,
		ring:       ring,
		membership: swimx.NewSWIMMembership(cfg.NodeID, allIDs),
		peerAddrs:  peerAddrs,
		wal:        db,
		store:      mapx.NewStringMap[[]VersionedValue](),
		hints:      mapx.NewStringMap[[]hintRecord](),
		connPool:   mapx.NewStringMap[[]net.Conn](),
		stopCh:     make(chan struct{}),
	}

	// Recover local KV and hints from WAL
	if kvEnts, err := db.ScanPrefix("kv:"); err == nil {
		for _, ent := range kvEnts {
			key := strings.TrimPrefix(ent.Key, "kv:")
			if parsed, perr := jsonx.Parse(ent.Value, jsonx.DefaultMaxDepth); perr == nil {
				vers := decodeVersionsJSON(parsed)
				if len(vers) > 0 {
					n.store.Put(key, vers)
				}
			}
		}
	}
	if hintEnts, err := db.ScanPrefix("hint:"); err == nil {
		for _, ent := range hintEnts {
			rest := strings.TrimPrefix(ent.Key, "hint:")
			sep := strings.IndexByte(rest, '|')
			if sep <= 0 {
				continue
			}
			target := rest[:sep]
			key := rest[sep+1:]
			if parsed, perr := jsonx.Parse(ent.Value, jsonx.DefaultMaxDepth); perr == nil {
				vers := decodeVersionsJSON(parsed)
				if len(vers) > 0 {
					list, _ := n.hints.Get(target)
					list = append(list, hintRecord{Key: key, Target: target, Vers: vers})
					n.hints.Put(target, list)
				}
			}
		}
	}

	n.httpSrv = http1x.NewServer(n, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
	})
	return n, nil
}

func (n *DynamoNode) localPut(key string, incoming []VersionedValue, hintFor string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if hintFor != "" && hintFor != n.cfg.NodeID {
		list, _ := n.hints.Get(hintFor)
		merged := incoming
		found := false
		for i := range list {
			if list[i].Key == key {
				list[i].Vers = MergeVersions(append(list[i].Vers, incoming...))
				merged = list[i].Vers
				found = true
				break
			}
		}
		if !found {
			list = append(list, hintRecord{Key: key, Target: hintFor, Vers: MergeVersions(incoming)})
		}
		n.hints.Put(hintFor, list)
		_ = n.wal.Put("hint:"+hintFor+"|"+key, encodeVersionsJSON(merged), false)
		return
	}
	cur, _ := n.store.Get(key)
	combined := make([]VersionedValue, 0, len(cur)+len(incoming))
	combined = append(combined, cur...)
	combined = append(combined, incoming...)
	merged := MergeVersions(combined)
	n.store.Put(key, merged)
	_ = n.wal.Put("kv:"+key, encodeVersionsJSON(merged), false)
}

func (n *DynamoNode) localTamper(key, value string, vc *VectorClock) {
	n.mu.Lock()
	defer n.mu.Unlock()
	vers := []VersionedValue{{Value: value, VC: vc.Clone()}}
	n.store.Put(key, vers)
	_ = n.wal.Put("kv:"+key, encodeVersionsJSON(vers), false)
}

func (n *DynamoNode) localGet(key string) ([]VersionedValue, bool) {
	n.mu.Lock()
	vers, ok := n.store.Get(key)
	n.mu.Unlock()
	if !ok || len(vers) == 0 {
		return nil, false
	}
	cp := make([]VersionedValue, len(vers))
	for i := range vers {
		cp[i] = VersionedValue{Value: vers[i].Value, VC: vers[i].VC.Clone()}
	}
	return cp, true
}

func (n *DynamoNode) getConn(addr string, timeout time.Duration) (net.Conn, bool, error) {
	n.connMu.Lock()
	list, ok := n.connPool.Get(addr)
	if ok && len(list) > 0 {
		c := list[len(list)-1]
		n.connPool.Put(addr, list[:len(list)-1])
		n.connMu.Unlock()
		return c, true, nil
	}
	n.connMu.Unlock()
	c, err := net.DialTimeout("tcp", addr, timeout)
	return c, false, err
}

func (n *DynamoNode) putConn(addr string, c net.Conn) {
	n.connMu.Lock()
	list, _ := n.connPool.Get(addr)
	if len(list) < 8 {
		n.connPool.Put(addr, append(list, c))
		n.connMu.Unlock()
		return
	}
	n.connMu.Unlock()
	_ = c.Close()
}

func (n *DynamoNode) httpCall(addr, method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	for attempt := 0; attempt < 2; attempt++ {
		c, fromPool, err := n.getConn(addr, timeout)
		if err != nil {
			return 0, nil, err
		}
		_ = c.SetDeadline(time.Now().Add(timeout))
		var hdrs []http1x.Header
		if len(body) > 0 {
			hdrs = append(hdrs, http1x.Header{Name: "Content-Type", Value: "application/json"})
		}
		blen := int64(-1)
		if len(body) > 0 || method == "POST" || method == "PUT" {
			blen = int64(len(body))
		}
		if err := http1x.WriteRequestHead(c, method, path, addr, hdrs, blen, false); err != nil {
			_ = c.Close()
			if fromPool && attempt == 0 {
				continue
			}
			return 0, nil, err
		}
		writeFailed := false
		for rem := body; len(rem) > 0; {
			wn, werr := c.Write(rem)
			if werr != nil {
				writeFailed = true
				break
			}
			rem = rem[wn:]
		}
		if writeFailed {
			_ = c.Close()
			if fromPool && attempt == 0 {
				continue
			}
			return 0, nil, errors.New("write failed")
		}
		cb := http1x.NewConnBuffer(c)
		head, _, _, _, err := cb.ReadHead(http1x.DefaultMaxHeaderBytes, timeout)
		if err != nil {
			_ = c.Close()
			if fromPool && attempt == 0 {
				continue
			}
			return 0, nil, err
		}
		rh, err := http1x.ParseResponseHead(head)
		if err != nil {
			_ = c.Close()
			return 0, nil, err
		}
		var respBody []byte
		keepAlive := false
		if rh.ContentLength >= 0 {
			respBody = make([]byte, rh.ContentLength)
			if _, rerr := io.ReadFull(cb, respBody); rerr != nil {
				_ = c.Close()
				return 0, nil, rerr
			}
			keepAlive = !rh.ConnectionClose
		} else if rh.Chunked {
			b, _, berr := http1x.ReadChunkedBody(cb, 32*1024*1024)
			if berr != nil {
				_ = c.Close()
				return 0, nil, berr
			}
			respBody = b
			keepAlive = !rh.ConnectionClose
		} else {
			var buf bytes.Buffer
			_, _ = io.Copy(&buf, cb)
			respBody = buf.Bytes()
		}
		if keepAlive && cb.Buffered() == 0 {
			n.putConn(addr, c)
		} else {
			_ = c.Close()
		}
		return rh.StatusCode, respBody, nil
	}
	return 0, nil, errors.New("httpCall failed")
}

func (n *DynamoNode) rpcInternalPut(nodeID, key string, vers []VersionedValue, hintFor string) error {
	if nodeID == n.cfg.NodeID {
		n.localPut(key, vers, hintFor)
		return nil
	}
	n.mu.Lock()
	addr, ok := n.peerAddrs.Get(nodeID)
	n.mu.Unlock()
	if !ok || addr == "" {
		return errors.New("unknown peer")
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("key", jsonx.StringVal(key))
	if hintFor != "" {
		obj.ObjSet("hint_for", jsonx.StringVal(hintFor))
	}
	vParsed, _ := jsonx.Parse(encodeVersionsJSON(vers), jsonx.DefaultMaxDepth)
	obj.ObjSet("versions", vParsed)
	payload, _ := jsonx.EncodeCanonicalJCS(obj)
	st, _, err := n.httpCall(addr, "POST", "/_internal/put", payload, 1200*time.Millisecond)
	if err != nil || st < 200 || st >= 300 {
		return errors.New("internal put failed")
	}
	return nil
}

func (n *DynamoNode) rpcInternalGet(nodeID, key string) ([]VersionedValue, bool, error) {
	if nodeID == n.cfg.NodeID {
		v, found := n.localGet(key)
		return v, found, nil
	}
	n.mu.Lock()
	addr, ok := n.peerAddrs.Get(nodeID)
	n.mu.Unlock()
	if !ok || addr == "" {
		return nil, false, errors.New("unknown peer")
	}
	st, body, err := n.httpCall(addr, "GET", "/_internal/get?key="+escapeQuery(key), nil, 1200*time.Millisecond)
	if err != nil || st != 200 {
		return nil, false, errors.New("internal get failed")
	}
	v, perr := jsonx.Parse(body, jsonx.DefaultMaxDepth)
	if perr != nil {
		return nil, false, perr
	}
	foundV, _ := v.ObjGet("found")
	if foundV == nil || !foundV.Bool {
		return nil, false, nil
	}
	versV, _ := v.ObjGet("versions")
	return decodeVersionsJSON(versV), true, nil
}

func escapeQuery(s string) string {
	var b strings.Builder
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0F])
		}
	}
	return b.String()
}

func unescapeQuery(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := hexNib(s[i+1])
			lo, ok2 := hexNib(s[i+2])
			if ok1 && ok2 {
				b.WriteByte((hi << 4) | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func hexNib(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func (n *DynamoNode) parseQueryInt(rawQuery, name string, def int) int {
	if rawQuery == "" {
		return def
	}
	for _, part := range strings.Split(rawQuery, "&") {
		eq := strings.IndexByte(part, '=')
		if eq > 0 && part[:eq] == name {
			if v, ok := coreio.ParseInt64(part[eq+1:]); ok && v > 0 {
				return int(v)
			}
		}
	}
	return def
}

func (n *DynamoNode) parseQueryStr(rawQuery, name string) string {
	if rawQuery == "" {
		return ""
	}
	for _, part := range strings.Split(rawQuery, "&") {
		eq := strings.IndexByte(part, '=')
		if eq > 0 && part[:eq] == name {
			return unescapeQuery(part[eq+1:])
		}
	}
	return ""
}

func writeJSONResp(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	b, _ := jsonx.EncodeCanonicalJCS(v)
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, b)
}

func (n *DynamoNode) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	if strings.HasPrefix(r.Path, "/kv/") {
		key := unescapeQuery(strings.TrimPrefix(r.Path, "/kv/"))
		if key == "" {
			_ = w.WriteSimple(400, []byte(`{"error":"empty key"}`))
			return
		}
		if r.Method == "GET" {
			n.handleClientGet(w, r, key)
			return
		}
		if r.Method == "PUT" {
			n.handleClientPut(w, r, key)
			return
		}
	}

	switch r.Path {
	case "/_internal/put":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		kvV, _ := v.ObjGet("key")
		versV, _ := v.ObjGet("versions")
		if kvV == nil || versV == nil {
			_ = w.WriteSimple(400, []byte(`{"error":"missing key/versions"}`))
			return
		}
		hintFor := ""
		if hv, ok := v.ObjGet("hint_for"); ok && hv.Kind == jsonx.KindString {
			hintFor = hv.Str
		}
		n.localPut(kvV.Str, decodeVersionsJSON(versV), hintFor)
		writeJSONResp(w, 200, jsonx.ObjectVal())
		return

	case "/_internal/get":
		key := n.parseQueryStr(r.RawQuery, "key")
		vers, found := n.localGet(key)
		out := jsonx.ObjectVal()
		out.ObjSet("found", jsonx.BoolVal(found))
		if found {
			vp, _ := jsonx.Parse(encodeVersionsJSON(vers), jsonx.DefaultMaxDepth)
			out.ObjSet("versions", vp)
		}
		writeJSONResp(w, 200, out)
		return

	case "/_internal/local_count":
		n.mu.Lock()
		cnt := n.store.Len()
		n.mu.Unlock()
		out := jsonx.ObjectVal()
		out.ObjSet("node_id", jsonx.StringVal(n.cfg.NodeID))
		out.ObjSet("count", jsonx.IntVal(int64(cnt)))
		writeJSONResp(w, 200, out)
		return

	case "/_internal/merkle":
		// Query comma-separated node indices, return hex hashes
		idxsRaw := n.parseQueryStr(r.RawQuery, "nodes")
		peerID := n.parseQueryStr(r.RawQuery, "peer")
		n.mu.Lock()
		var tree *MerkleBucketTree
		if peerID != "" {
			tree = ComputeSharedMerkleTree(n.store, n.ring, n.cfg.N, n.cfg.NodeID, peerID)
		} else {
			tree = ComputeMerkleTree(n.store)
		}
		n.mu.Unlock()
		resObj := jsonx.ObjectVal()
		if idxsRaw == "" {
			resObj.ObjSet("1", jsonx.StringVal(tree.HexHash(1)))
		} else {
			for _, tok := range strings.Split(idxsRaw, ",") {
				if idx, ok := coreio.ParseInt64(tok); ok && idx >= 1 && idx < 2*MerkleLeafCount {
					resObj.ObjSet(tok, jsonx.StringVal(tree.HexHash(int(idx))))
				}
			}
		}
		writeJSONResp(w, 200, resObj)
		return

	case "/_internal/bucket_keys":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		bArr, _ := v.ObjGet("buckets")
		wantBuckets := make([]bool, MerkleLeafCount)
		if bArr != nil && bArr.Kind == jsonx.KindArray {
			for _, el := range bArr.Arr {
				if b, ok := coreio.ParseInt64(el.NumRaw); ok && b >= 0 && b < MerkleLeafCount {
					wantBuckets[int(b)] = true
				}
			}
		}
		// Apply any pushed keys from requester, then return our keys in those buckets
		if pushArr, okP := v.ObjGet("push"); okP && pushArr.Kind == jsonx.KindArray {
			for _, item := range pushArr.Arr {
				kv, _ := item.ObjGet("k")
				vv, _ := item.ObjGet("vers")
				if kv != nil && vv != nil {
					n.localPut(kv.Str, decodeVersionsJSON(vv), "")
				}
			}
		}
		peerID := ""
		if pv, okPeer := v.ObjGet("peer"); okPeer && pv.Kind == jsonx.KindString {
			peerID = pv.Str
		}
		n.mu.Lock()
		var outArr []*jsonx.Value
		n.store.ForEach(func(k string, vers []VersionedValue) {
			if wantBuckets[KeyBucket(k)] && isSharedReplicaKey(n.ring, n.cfg.N, k, n.cfg.NodeID, peerID) {
				ko := jsonx.ObjectVal()
				ko.ObjSet("k", jsonx.StringVal(k))
				vp, _ := jsonx.Parse(encodeVersionsJSON(vers), jsonx.DefaultMaxDepth)
				ko.ObjSet("vers", vp)
				outArr = append(outArr, ko)
			}
		})
		n.mu.Unlock()
		out := jsonx.ObjectVal()
		out.ObjSet("keys", jsonx.ArrayVal(outArr))
		writeJSONResp(w, 200, out)
		return

	case "/_local/tamper":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		kv, _ := v.ObjGet("key")
		vv, _ := v.ObjGet("value")
		vcV, _ := v.ObjGet("vc")
		if kv == nil || vv == nil {
			_ = w.WriteSimple(400, []byte(`{"error":"missing key/value"}`))
			return
		}
		n.localTamper(kv.Str, vv.Str, ParseVectorClockJSON(vcV))
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		writeJSONResp(w, 200, out)
		return

	case "/_ring/join":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		nidV, _ := v.ObjGet("node_id")
		addrV, _ := v.ObjGet("addr")
		if nidV == nil || nidV.Kind != jsonx.KindString || nidV.Str == "" {
			_ = w.WriteSimple(400, []byte(`{"error":"missing node_id"}`))
			return
		}
		nid := nidV.Str
		addr := ""
		if addrV != nil && addrV.Kind == jsonx.KindString {
			addr = addrV.Str
		}
		n.ring.AddNode(nid)
		n.mu.Lock()
		if addr != "" && nid != n.cfg.NodeID {
			n.peerAddrs.Put(nid, addr)
		}
		n.membership.ApplyUpdate(swimx.SWIMUpdate{NodeID: nid, State: swimx.Alive, Incarnation: 1}, time.Now())
		// Snapshot local keys to evaluate migration
		type kvItem struct {
			k    string
			vers []VersionedValue
		}
		var allLocal []kvItem
		n.store.ForEach(func(k string, vers []VersionedValue) {
			allLocal = append(allLocal, kvItem{k: k, vers: vers})
		})
		n.mu.Unlock()

		moved := 0
		for _, it := range allLocal {
			pref := n.ring.PreferenceList(it.k, n.cfg.N)
			inNew := false
			stillMine := false
			for _, p := range pref {
				if p == nid {
					inNew = true
				}
				if p == n.cfg.NodeID {
					stillMine = true
				}
			}
			if inNew && addr != "" && nid != n.cfg.NodeID {
				if err := n.rpcInternalPut(nid, it.k, it.vers, ""); err == nil {
					moved++
					if !stillMine {
						n.mu.Lock()
						n.store.Delete(it.k)
						_ = n.wal.Delete("kv:"+it.k, false)
						n.mu.Unlock()
					}
				}
			}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("moved_keys", jsonx.IntVal(int64(moved)))
		writeJSONResp(w, 200, out)
		return

	case "/_ring/distribution":
		countsObj := jsonx.ObjectVal()
		n.mu.Lock()
		countsObj.ObjSet(n.cfg.NodeID, jsonx.IntVal(int64(n.store.Len())))
		var peerIDs []string
		var addrs []string
		n.peerAddrs.ForEach(func(id, addr string) {
			peerIDs = append(peerIDs, id)
			addrs = append(addrs, addr)
		})
		n.mu.Unlock()
		for i, pid := range peerIDs {
			st, body, err := n.httpCall(addrs[i], "GET", "/_internal/local_count", nil, time.Second)
			if err == nil && st == 200 {
				if pv, perr := jsonx.Parse(body, jsonx.DefaultMaxDepth); perr == nil {
					if cv, ok := pv.ObjGet("count"); ok {
						countsObj.ObjSet(pid, cv)
					}
				}
			}
		}
		out := jsonx.ObjectVal()
		out.ObjSet("counts", countsObj)
		out.ObjSet("vnodes", jsonx.IntVal(int64(n.cfg.VNodes)))
		writeJSONResp(w, 200, out)
		return

	case "/_handoff/flush":
		replayed := n.FlushHints()
		out := jsonx.ObjectVal()
		out.ObjSet("replayed", jsonx.IntVal(int64(replayed)))
		writeJSONResp(w, 200, out)
		return

	case "/_antientropy/sync":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		pv, _ := v.ObjGet("peer")
		if pv == nil || pv.Kind != jsonx.KindString || pv.Str == "" {
			_ = w.WriteSimple(400, []byte(`{"error":"missing peer"}`))
			return
		}
		bucketsSynced, keysRepaired, serr := n.SyncWithPeer(pv.Str)
		if serr != nil {
			_ = w.WriteSimple(503, []byte(`{"error":"sync failed"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("buckets_synced", jsonx.IntVal(int64(bucketsSynced)))
		out.ObjSet("keys_repaired", jsonx.IntVal(int64(keysRepaired)))
		writeJSONResp(w, 200, out)
		return
	}

	_ = w.WriteSimple(404, []byte("Not Found\n"))
}

func (n *DynamoNode) handleClientGet(w *http1x.ResponseWriter, r *http1x.Request, key string) {
	reqR := n.parseQueryInt(r.RawQuery, "r", n.cfg.R)
	allNodes := n.ring.Nodes()
	pref := n.ring.PreferenceList(key, len(allNodes))

	type replicaResp struct {
		nodeID string
		found  bool
		vers   []VersionedValue
	}
	var resps []replicaResp
	var allVers []VersionedValue

	for _, nid := range pref {
		vers, found, err := n.rpcInternalGet(nid, key)
		if err != nil {
			continue
		}
		resps = append(resps, replicaResp{nodeID: nid, found: found, vers: vers})
		if found {
			allVers = append(allVers, vers...)
		}
		if len(resps) >= reqR {
			break
		}
	}

	if len(resps) < reqR {
		_ = w.WriteSimple(503, []byte(`{"error":"insufficient replicas for R"}`))
		return
	}

	if len(allVers) == 0 {
		_ = w.WriteSimple(404, []byte(`{"error":"not found"}`))
		return
	}

	winners := MergeVersions(allVers)

	// Read Repair: push winners to any responding replica whose version set differs!
	for _, rr := range resps {
		if !rr.found || !versionsEqual(rr.vers, winners) {
			_ = n.rpcInternalPut(rr.nodeID, key, winners, "")
		}
	}

	mergedVC := NewVectorClock()
	valArr := make([]*jsonx.Value, len(winners))
	for i, wv := range winners {
		valArr[i] = jsonx.StringVal(wv.Value)
		mergedVC.MergeMax(wv.VC)
	}
	ctxObj := jsonx.ObjectVal()
	ctxObj.ObjSet("vc", mergedVC.ToJSON())
	out := jsonx.ObjectVal()
	out.ObjSet("key", jsonx.StringVal(key))
	out.ObjSet("values", jsonx.ArrayVal(valArr))
	out.ObjSet("context", ctxObj)
	writeJSONResp(w, 200, out)
}

func (n *DynamoNode) handleClientPut(w *http1x.ResponseWriter, r *http1x.Request, key string) {
	reqW := n.parseQueryInt(r.RawQuery, "w", n.cfg.W)
	v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
		return
	}
	valV, ok := v.ObjGet("value")
	if !ok || valV.Kind != jsonx.KindString {
		_ = w.WriteSimple(400, []byte(`{"error":"missing value string"}`))
		return
	}
	vc := NewVectorClock()
	if cv, okC := v.ObjGet("context"); okC && cv.Kind == jsonx.KindObject {
		if vcv, okVC := cv.ObjGet("vc"); okVC {
			vc = ParseVectorClockJSON(vcv)
		}
	}
	vc.Increment(n.cfg.NodeID)
	vers := []VersionedValue{{Value: valV.Str, VC: vc}}

	allNodes := n.ring.Nodes()
	prefAll := n.ring.PreferenceList(key, len(allNodes))
	primaries := prefAll
	if len(primaries) > n.cfg.N {
		primaries = primaries[:n.cfg.N]
	}

	acks := 0
	var missedPrimaries []string
	for _, nid := range primaries {
		if err := n.rpcInternalPut(nid, key, vers, ""); err == nil {
			acks++
		} else {
			missedPrimaries = append(missedPrimaries, nid)
		}
	}

	// Sloppy quorum + Hinted Handoff to fallback healthy nodes for missed primaries
	if len(missedPrimaries) > 0 && len(prefAll) > len(primaries) {
		fallbacks := prefAll[len(primaries):]
		fbIdx := 0
		for _, missed := range missedPrimaries {
			for fbIdx < len(fallbacks) {
				fb := fallbacks[fbIdx]
				fbIdx++
				if err := n.rpcInternalPut(fb, key, vers, missed); err == nil {
					acks++
					break
				}
			}
		}
	}

	if acks < reqW {
		_ = w.WriteSimple(503, []byte(`{"error":"insufficient replicas for W"}`))
		return
	}

	ctxObj := jsonx.ObjectVal()
	ctxObj.ObjSet("vc", vc.ToJSON())
	out := jsonx.ObjectVal()
	out.ObjSet("ok", jsonx.BoolVal(true))
	out.ObjSet("context", ctxObj)
	writeJSONResp(w, 200, out)
}

func (n *DynamoNode) FlushHints() int {
	n.mu.Lock()
	var targets []string
	n.hints.ForEach(func(t string, list []hintRecord) {
		if len(list) > 0 {
			targets = append(targets, t)
		}
	})
	n.mu.Unlock()

	replayed := 0
	for _, target := range targets {
		n.mu.Lock()
		list, _ := n.hints.Get(target)
		listCopy := append([]hintRecord(nil), list...)
		n.mu.Unlock()

		var remaining []hintRecord
		for _, hr := range listCopy {
			if err := n.rpcInternalPut(target, hr.Key, hr.Vers, ""); err == nil {
				replayed++
				n.mu.Lock()
				_ = n.wal.Delete("hint:"+target+"|"+hr.Key, false)
				n.mu.Unlock()
			} else {
				remaining = append(remaining, hr)
			}
		}
		n.mu.Lock()
		if len(remaining) == 0 {
			n.hints.Delete(target)
		} else {
			n.hints.Put(target, remaining)
		}
		n.mu.Unlock()
	}
	return replayed
}

func (n *DynamoNode) SyncWithPeer(peerID string) (bucketsSynced int, keysRepaired int, err error) {
	n.mu.Lock()
	addr, ok := n.peerAddrs.Get(peerID)
	localTree := ComputeSharedMerkleTree(n.store, n.ring, n.cfg.N, n.cfg.NodeID, peerID)
	n.mu.Unlock()
	if !ok || addr == "" {
		return 0, 0, errors.New("unknown peer")
	}

	fetchHashes := func(indices []int) (*mapx.Map[string, string], error) {
		parts := make([]string, len(indices))
		for i, idx := range indices {
			parts[i] = coreio.FormatIntDecimal(int64(idx))
		}
		st, body, err := n.httpCall(addr, "GET", "/_internal/merkle?peer="+escapeQuery(n.cfg.NodeID)+"&nodes="+strings.Join(parts, ","), nil, 2*time.Second)
		if err != nil || st != 200 {
			return nil, errors.New("merkle query failed")
		}
		v, perr := jsonx.Parse(body, jsonx.DefaultMaxDepth)
		if perr != nil || v.Kind != jsonx.KindObject {
			return nil, errors.New("merkle bad json")
		}
		res := mapx.NewStringMap[string]()
		v.ObjForEach(func(k string, val *jsonx.Value) {
			if val.Kind == jsonx.KindString {
				res.Put(k, val.Str)
			}
		})
		return res, nil
	}

	// Level-by-level BFS descending ONLY mismatched subtrees!
	curIndices := []int{1}
	var diffLeaves []int
	for len(curIndices) > 0 {
		peerHashes, herr := fetchHashes(curIndices)
		if herr != nil {
			return 0, 0, herr
		}
		var nextIndices []int
		for _, idx := range curIndices {
			k := coreio.FormatIntDecimal(int64(idx))
			ph, _ := peerHashes.Get(k)
			lh := localTree.HexHash(idx)
			if ph == lh {
				continue
			}
			if idx >= MerkleLeafCount {
				diffLeaves = append(diffLeaves, idx-MerkleLeafCount)
			} else {
				nextIndices = append(nextIndices, idx*2, idx*2+1)
			}
		}
		curIndices = nextIndices
	}

	if len(diffLeaves) == 0 {
		return 0, 0, nil
	}

	wantSet := make([]bool, MerkleLeafCount)
	bArr := make([]*jsonx.Value, len(diffLeaves))
	for i, b := range diffLeaves {
		wantSet[b] = true
		bArr[i] = jsonx.IntVal(int64(b))
	}

	n.mu.Lock()
	var pushArr []*jsonx.Value
	n.store.ForEach(func(k string, vers []VersionedValue) {
		if wantSet[KeyBucket(k)] && isSharedReplicaKey(n.ring, n.cfg.N, k, n.cfg.NodeID, peerID) {
			ko := jsonx.ObjectVal()
			ko.ObjSet("k", jsonx.StringVal(k))
			vp, _ := jsonx.Parse(encodeVersionsJSON(vers), jsonx.DefaultMaxDepth)
			ko.ObjSet("vers", vp)
			pushArr = append(pushArr, ko)
		}
	})
	n.mu.Unlock()

	reqObj := jsonx.ObjectVal()
	reqObj.ObjSet("peer", jsonx.StringVal(n.cfg.NodeID))
	reqObj.ObjSet("buckets", jsonx.ArrayVal(bArr))
	reqObj.ObjSet("push", jsonx.ArrayVal(pushArr))
	reqBytes, _ := jsonx.EncodeCanonicalJCS(reqObj)

	st, respBody, cerr := n.httpCall(addr, "POST", "/_internal/bucket_keys", reqBytes, 3*time.Second)
	if cerr != nil || st != 200 {
		return 0, 0, errors.New("bucket_keys failed")
	}
	rv, rerr := jsonx.Parse(respBody, jsonx.DefaultMaxDepth)
	if rerr != nil {
		return 0, 0, rerr
	}
	repaired := 0
	if keysArr, okK := rv.ObjGet("keys"); okK && keysArr.Kind == jsonx.KindArray {
		for _, item := range keysArr.Arr {
			kv, _ := item.ObjGet("k")
			vv, _ := item.ObjGet("vers")
			if kv == nil || vv == nil {
				continue
			}
			inVers := decodeVersionsJSON(vv)
			cur, had := n.localGet(kv.Str)
			merged := MergeVersions(append(cur, inVers...))
			if !had || !versionsEqual(cur, merged) {
				n.localPut(kv.Str, merged, "")
				repaired++
			}
		}
	}
	return len(diffLeaves), repaired, nil
}

func (n *DynamoNode) Serve(ln net.Listener) error {
	n.selfAddr = ln.Addr().String()
	return n.httpSrv.Serve(ln)
}

func (n *DynamoNode) Close(grace time.Duration) {
	n.closeOnce.Do(func() {
		close(n.stopCh)
		n.httpSrv.Shutdown(grace)
		n.connMu.Lock()
		n.connPool.ForEach(func(_ string, conns []net.Conn) {
			for _, c := range conns {
				_ = c.Close()
			}
		})
		n.connPool = mapx.NewStringMap[[]net.Conn]()
		n.connMu.Unlock()
		_ = n.wal.Sync()
		_ = n.wal.Close()
	})
}

func waitGracefulShutdown(stdin io.Reader, shutdownFn func()) {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	eofCh := make(chan struct{})
	go func() {
		if stdin != nil {
			_, _ = io.Copy(io.Discard, stdin)
		}
		close(eofCh)
	}()

	select {
	case <-eofCh:
	case <-sigCh:
	}
	shutdownFn()
}

// CLI runs the mini-dynamo command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg := Config{
		VNodes: 64,
		N:      3,
		R:      2,
		W:      2,
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				return 2
			}
			cfg.ListenAddr = args[i]
		case "--node-id":
			i++
			if i >= len(args) {
				return 2
			}
			cfg.NodeID = args[i]
		case "--data-dir":
			i++
			if i >= len(args) {
				return 2
			}
			cfg.DataDir = args[i]
		case "--vnodes":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "mini-dynamo: invalid --vnodes\n")
				return 2
			}
			cfg.VNodes = int(v)
		case "--n":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				return 2
			}
			cfg.N = int(v)
		case "--r":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				return 2
			}
			cfg.R = int(v)
		case "--w":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				return 2
			}
			cfg.W = int(v)
		case "--peers":
			i++
			if i >= len(args) {
				return 2
			}
			if args[i] != "" {
				for _, item := range strings.Split(args[i], ",") {
					eq := strings.IndexByte(item, '=')
					if eq <= 0 {
						_, _ = io.WriteString(stderr, "mini-dynamo: invalid --peers entry\n")
						return 2
					}
					cfg.Peers = append(cfg.Peers, PeerSpec{ID: item[:eq], Addr: item[eq+1:]})
				}
			}
		default:
			_, _ = io.WriteString(stderr, "mini-dynamo: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if cfg.ListenAddr == "" || cfg.NodeID == "" || cfg.DataDir == "" {
		_, _ = io.WriteString(stderr, "usage: mini-dynamo --listen <ADDR> --node-id <ID> --data-dir <DIR>\n")
		return 2
	}

	node, err := OpenDynamoNode(cfg)
	if err != nil {
		_, _ = io.WriteString(stderr, "mini-dynamo: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		node.Close(time.Second)
		_, _ = io.WriteString(stderr, "mini-dynamo: "+err.Error()+"\n")
		return 1
	}

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- node.Serve(ln)
	}()

	waitGracefulShutdown(stdin, func() {
		node.Close(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "mini-dynamo: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
