package pgraphx

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bptreex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jpathx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

func init() {
	_ = graphx.NewEmptyGraph
	var dummy jpathx.DiagError
	_ = dummy
}

const adjChunkTargetBytes = 1400

// Node represents a persistent property graph vertex.
type Node struct {
	NID    uint32
	ID     string
	Labels []string
	Props  *jsonx.Value
}

// Edge represents a persistent directed relationship.
type Edge struct {
	FromNID  uint32
	ToNID    uint32
	From     string
	To       string
	Type     string
	PropsRaw []byte
	Props    *jsonx.Value
}

// GraphDB manages persistent property-graph B+Trees in a directory.
type GraphDB struct {
	dir      string
	nodesBPT *bptreex.DB
	outBPT   *bptreex.DB
	inBPT    *bptreex.DB
	labelBPT *bptreex.DB
	propBPT  *bptreex.DB
}

func u32Hash(k uint32) uint64 {
	x := uint64(k) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}
func u32Eq(a, b uint32) bool { return a == b }

func u64Hash(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	return k
}
func u64Eq(a, b uint64) bool { return a == b }

// Open opens or initializes a GraphDB in dbDir.
func Open(dbDir string) (*GraphDB, error) {
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		return nil, err
	}
	opts := bptreex.Options{PoolPages: 512}
	nTree, err := bptreex.Open(filepath.Join(dbDir, "nodes.bpt"), opts)
	if err != nil {
		return nil, err
	}
	oTree, err := bptreex.Open(filepath.Join(dbDir, "out_adj.bpt"), opts)
	if err != nil {
		_ = nTree.Close()
		return nil, err
	}
	iTree, err := bptreex.Open(filepath.Join(dbDir, "in_adj.bpt"), opts)
	if err != nil {
		_ = nTree.Close()
		_ = oTree.Close()
		return nil, err
	}
	lTree, err := bptreex.Open(filepath.Join(dbDir, "label_idx.bpt"), opts)
	if err != nil {
		_ = nTree.Close()
		_ = oTree.Close()
		_ = iTree.Close()
		return nil, err
	}
	pTree, err := bptreex.Open(filepath.Join(dbDir, "prop_idx.bpt"), opts)
	if err != nil {
		_ = nTree.Close()
		_ = oTree.Close()
		_ = iTree.Close()
		_ = lTree.Close()
		return nil, err
	}
	return &GraphDB{
		dir:      dbDir,
		nodesBPT: nTree,
		outBPT:   oTree,
		inBPT:    iTree,
		labelBPT: lTree,
		propBPT:  pTree,
	}, nil
}

func (db *GraphDB) Sync() error {
	for _, t := range []*bptreex.DB{db.nodesBPT, db.outBPT, db.inBPT, db.labelBPT, db.propBPT} {
		if t != nil {
			if err := t.Sync(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (db *GraphDB) Close() error {
	var firstErr error
	for _, t := range []*bptreex.DB{db.nodesBPT, db.outBPT, db.inBPT, db.labelBPT, db.propBPT} {
		if t != nil {
			if err := t.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	db.nodesBPT, db.outBPT, db.inBPT, db.labelBPT, db.propBPT = nil, nil, nil, nil, nil
	return firstErr
}

// ---------- Key & Record Encoding ----------

func keyStrToNID(id string) []byte {
	k := make([]byte, 2+len(id))
	k[0] = 's'
	k[1] = 0
	copy(k[2:], id)
	return k
}

func keyNIDToNode(nid uint32) []byte {
	var k [6]byte
	k[0] = 'n'
	k[1] = 0
	cborx.WriteBE32(k[2:6], nid)
	return k[:]
}

func keyAdjChunk(nid, chunkIdx uint32) []byte {
	var k [8]byte
	cborx.WriteBE32(k[0:4], nid)
	cborx.WriteBE32(k[4:8], chunkIdx)
	return k[:]
}

func keyLabelIndex(label string, nid uint32) []byte {
	k := make([]byte, 2+len(label)+1+4)
	k[0] = 'l'
	k[1] = 0
	copy(k[2:], label)
	k[2+len(label)] = 0
	cborx.WriteBE32(k[2+len(label)+1:], nid)
	return k
}

func canonicalScalarForIndex(v *jsonx.Value) (string, bool) {
	if v == nil {
		return "", false
	}
	switch v.Kind {
	case jsonx.KindString:
		return "S:" + v.Str, true
	case jsonx.KindNumber:
		return "N:" + v.NumRaw, true
	case jsonx.KindBool:
		if v.Bool {
			return "B:1", true
		}
		return "B:0", true
	default:
		return "", false
	}
}

func keyPropIndex(propKey, valStr string, nid uint32) []byte {
	raw := "p\x00" + propKey + "\x00" + valStr + "\x00"
	if len(raw)+4 > bptreex.MaxKeyLen {
		raw = raw[:bptreex.MaxKeyLen-4]
	}
	k := make([]byte, len(raw)+4)
	copy(k, raw)
	cborx.WriteBE32(k[len(raw):], nid)
	return k
}

func encodeNodeBytes(id string, labels []string, propsBytes []byte) []byte {
	var buf []byte
	buf = bitpackx.EncodeULEB128(buf, uint64(len(id)))
	buf = append(buf, id...)
	buf = bitpackx.EncodeULEB128(buf, uint64(len(labels)))
	for _, lb := range labels {
		buf = bitpackx.EncodeULEB128(buf, uint64(len(lb)))
		buf = append(buf, lb...)
	}
	if len(propsBytes) == 0 {
		propsBytes = []byte("{}")
	}
	buf = bitpackx.EncodeULEB128(buf, uint64(len(propsBytes)))
	buf = append(buf, propsBytes...)
	return buf
}

func decodeNodeBytes(nid uint32, raw []byte, parseProps bool) (*Node, error) {
	p := 0
	idLen, p, err := bitpackx.DecodeULEB64(raw, p)
	if err != nil || p+int(idLen) > len(raw) {
		return nil, errors.New("pgraphx: corrupt node id")
	}
	id := string(raw[p : p+int(idLen)])
	p += int(idLen)
	numL, p, err := bitpackx.DecodeULEB64(raw, p)
	if err != nil {
		return nil, errors.New("pgraphx: corrupt node labels")
	}
	labels := make([]string, 0, numL)
	for i := uint64(0); i < numL; i++ {
		ll, np, err := bitpackx.DecodeULEB64(raw, p)
		if err != nil || np+int(ll) > len(raw) {
			return nil, errors.New("pgraphx: corrupt label string")
		}
		labels = append(labels, string(raw[np:np+int(ll)]))
		p = np + int(ll)
	}
	pLen, p, err := bitpackx.DecodeULEB64(raw, p)
	if err != nil || p+int(pLen) > len(raw) {
		return nil, errors.New("pgraphx: corrupt node props")
	}
	var props *jsonx.Value
	if parseProps {
		pv, err := jsonx.Parse(raw[p:p+int(pLen)], 16)
		if err == nil {
			props = pv
		} else {
			props = jsonx.ObjectVal()
		}
	}
	return &Node{NID: nid, ID: id, Labels: labels, Props: props}, nil
}

type adjRec struct {
	peerNID  uint32
	edgeType string
	propsRaw []byte
}

func encodeSingleAdjRec(r adjRec) []byte {
	var buf []byte
	buf = bitpackx.EncodeULEB128(buf, uint64(r.peerNID))
	buf = bitpackx.EncodeULEB128(buf, uint64(len(r.edgeType)))
	buf = append(buf, r.edgeType...)
	pr := r.propsRaw
	if len(pr) == 0 {
		pr = []byte("{}")
	}
	buf = bitpackx.EncodeULEB128(buf, uint64(len(pr)))
	buf = append(buf, pr...)
	return buf
}

func packAdjChunks(recs []adjRec) [][]byte {
	if len(recs) == 0 {
		return nil
	}
	var chunks [][]byte
	cur := []byte{0} // byte 0: 0 = last chunk, 1 = has more chunks
	for _, r := range recs {
		rb := encodeSingleAdjRec(r)
		if len(cur) > 1 && len(cur)+len(rb) > adjChunkTargetBytes {
			cur[0] = 1 // mark has next
			chunks = append(chunks, cur)
			cur = []byte{0}
		}
		cur = append(cur, rb...)
	}
	if len(cur) > 1 {
		cur[0] = 0
		chunks = append(chunks, cur)
	}
	return chunks
}

func decodeAdjChunkInto(chunk []byte, out []adjRec) ([]adjRec, bool, error) {
	if len(chunk) == 0 {
		return out, false, nil
	}
	hasMore := chunk[0] != 0
	p := 1
	for p < len(chunk) {
		peer, np, err := bitpackx.DecodeULEB64(chunk, p)
		if err != nil {
			return out, false, errors.New("pgraphx: corrupt adj peer")
		}
		tlen, np, err := bitpackx.DecodeULEB64(chunk, np)
		if err != nil || np+int(tlen) > len(chunk) {
			return out, false, errors.New("pgraphx: corrupt adj type")
		}
		et := string(chunk[np : np+int(tlen)])
		np += int(tlen)
		plen, np, err := bitpackx.DecodeULEB64(chunk, np)
		if err != nil || np+int(plen) > len(chunk) {
			return out, false, errors.New("pgraphx: corrupt adj props")
		}
		pr := make([]byte, plen)
		copy(pr, chunk[np:np+int(plen)])
		p = np + int(plen)
		out = append(out, adjRec{peerNID: uint32(peer), edgeType: et, propsRaw: pr})
	}
	return out, hasMore, nil
}

// ---------- Meta Counters ----------

func (db *GraphDB) getMetaU64(key string) uint64 {
	v, err := db.nodesBPT.Get([]byte("meta\x00" + key))
	if err != nil || len(v) != 8 {
		return 0
	}
	return cborx.ReadBE64(v)
}

func (db *GraphDB) setMetaU64(key string, val uint64) error {
	var b [8]byte
	cborx.WriteBE64(b[:], val)
	return db.nodesBPT.Put([]byte("meta\x00"+key), b[:])
}

func (db *GraphDB) Stats() (nodes uint64, edges uint64) {
	return db.getMetaU64("node_cnt"), db.getMetaU64("edge_cnt")
}

// ---------- Node & Adjacency Lookup ----------

func (db *GraphDB) LookupNID(id string) (uint32, bool, error) {
	v, err := db.nodesBPT.Get(keyStrToNID(id))
	if err != nil {
		if errors.Is(err, bptreex.ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if len(v) != 4 {
		return 0, false, errors.New("pgraphx: corrupt nid mapping")
	}
	return cborx.ReadBE32(v), true, nil
}

func (db *GraphDB) GetNodeByNID(nid uint32, parseProps bool) (*Node, error) {
	raw, err := db.nodesBPT.Get(keyNIDToNode(nid))
	if err != nil {
		return nil, err
	}
	return decodeNodeBytes(nid, raw, parseProps)
}

func (db *GraphDB) GetNode(id string) (*Node, error) {
	nid, ok, err := db.LookupNID(id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, bptreex.ErrNotFound
	}
	return db.GetNodeByNID(nid, true)
}

func (db *GraphDB) readAdj(tree *bptreex.DB, nid uint32) ([]adjRec, error) {
	var out []adjRec
	for chunkIdx := uint32(0); ; chunkIdx++ {
		raw, err := tree.Get(keyAdjChunk(nid, chunkIdx))
		if err != nil {
			if errors.Is(err, bptreex.ErrNotFound) {
				break
			}
			return nil, err
		}
		var hasMore bool
		out, hasMore, err = decodeAdjChunkInto(raw, out)
		if err != nil {
			return nil, err
		}
		if !hasMore {
			break
		}
	}
	return out, nil
}

// readAdjPeersFiltered streams outgoing adjacency chunks for nid, appending mapped
// non-self peer indices matching edgeType (or all if edgeType == "") directly into out.
func (db *GraphDB) readAdjPeersFiltered(tree *bptreex.DB, nid uint32, edgeType string, out []int32, mapPeer func(uint32) int32) ([]int32, bool, error) {
	hasSelf := false
	var kbuf [8]byte
	cborx.WriteBE32(kbuf[0:4], nid)
	for chunkIdx := uint32(0); ; chunkIdx++ {
		cborx.WriteBE32(kbuf[4:8], chunkIdx)
		raw, err := tree.Get(kbuf[:])
		if err != nil {
			if errors.Is(err, bptreex.ErrNotFound) {
				break
			}
			return out, false, err
		}
		if len(raw) == 0 {
			break
		}
		hasMore := raw[0] != 0
		p := 1
		for p < len(raw) {
			peer, np, err := bitpackx.DecodeULEB64(raw, p)
			if err != nil {
				return out, false, errors.New("pgraphx: corrupt adj peer")
			}
			tlen, np, err := bitpackx.DecodeULEB64(raw, np)
			if err != nil || np+int(tlen) > len(raw) {
				return out, false, errors.New("pgraphx: corrupt adj type")
			}
			match := edgeType == "" || string(raw[np:np+int(tlen)]) == edgeType
			np += int(tlen)
			plen, np, err := bitpackx.DecodeULEB64(raw, np)
			if err != nil || np+int(plen) > len(raw) {
				return out, false, errors.New("pgraphx: corrupt adj props")
			}
			p = np + int(plen)
			if match {
				pnid := uint32(peer)
				pIdx := mapPeer(pnid)
				if pIdx >= 0 {
					if pnid == nid {
						hasSelf = true
					} else {
						out = append(out, pIdx)
					}
				}
			}
		}
		if !hasMore {
			break
		}
	}
	return out, hasSelf, nil
}

func (db *GraphDB) writeAdj(tree *bptreex.DB, nid uint32, recs []adjRec) error {
	oldCount := uint32(0)
	for chunkIdx := uint32(0); ; chunkIdx++ {
		raw, err := tree.Get(keyAdjChunk(nid, chunkIdx))
		if err != nil {
			break
		}
		oldCount = chunkIdx + 1
		if len(raw) == 0 || raw[0] == 0 {
			break
		}
	}
	chunks := packAdjChunks(recs)
	for i, ch := range chunks {
		if err := tree.Put(keyAdjChunk(nid, uint32(i)), ch); err != nil {
			return err
		}
	}
	for i := uint32(len(chunks)); i < oldCount; i++ {
		_ = tree.Delete(keyAdjChunk(nid, i))
	}
	return nil
}

// ---------- Index Helpers ----------

func (db *GraphDB) indexNodeLabelsProps(nid uint32, labels []string, props *jsonx.Value, add bool) error {
	for _, lb := range labels {
		k := keyLabelIndex(lb, nid)
		if add {
			if err := db.labelBPT.Put(k, nil); err != nil {
				return err
			}
		} else {
			_ = db.labelBPT.Delete(k)
		}
	}
	if props != nil && props.Kind == jsonx.KindObject {
		var pErr error
		props.ObjForEach(func(pk string, pv *jsonx.Value) {
			if pErr != nil {
				return
			}
			if vs, ok := canonicalScalarForIndex(pv); ok {
				k := keyPropIndex(pk, vs, nid)
				if add {
					pErr = db.propBPT.Put(k, nil)
				} else {
					_ = db.propBPT.Delete(k)
				}
			}
		})
		if pErr != nil {
			return pErr
		}
	}
	return nil
}

// ---------- CRUD Mutations ----------

func (db *GraphDB) AddNode(id string, labels []string, props *jsonx.Value) (uint32, error) {
	if _, ok, err := db.LookupNID(id); err != nil {
		return 0, err
	} else if ok {
		return 0, errors.New("pgraphx: node already exists: " + id)
	}
	nextNID := uint32(db.getMetaU64("next_nid"))
	if nextNID == 0 {
		nextNID = 1
	}
	nid := nextNID
	var propsBytes []byte
	if props != nil {
		b, err := jsonx.EncodeCompact(props)
		if err != nil {
			return 0, err
		}
		propsBytes = b
	}
	var nb [4]byte
	cborx.WriteBE32(nb[:], nid)
	if err := db.nodesBPT.Put(keyStrToNID(id), nb[:]); err != nil {
		return 0, err
	}
	if err := db.nodesBPT.Put(keyNIDToNode(nid), encodeNodeBytes(id, labels, propsBytes)); err != nil {
		return 0, err
	}
	if err := db.indexNodeLabelsProps(nid, labels, props, true); err != nil {
		return 0, err
	}
	_ = db.setMetaU64("next_nid", uint64(nid+1))
	_ = db.setMetaU64("node_cnt", db.getMetaU64("node_cnt")+1)
	return nid, nil
}

func (db *GraphDB) UpdateNode(id string, labels []string, hasLabels bool, props *jsonx.Value, hasProps bool) error {
	nid, ok, err := db.LookupNID(id)
	if err != nil {
		return err
	}
	if !ok {
		return bptreex.ErrNotFound
	}
	cur, err := db.GetNodeByNID(nid, true)
	if err != nil {
		return err
	}
	_ = db.indexNodeLabelsProps(nid, cur.Labels, cur.Props, false)
	newLabels := cur.Labels
	if hasLabels {
		newLabels = labels
	}
	newProps := cur.Props
	if hasProps {
		if newProps == nil || newProps.Kind != jsonx.KindObject {
			newProps = jsonx.ObjectVal()
		}
		if props != nil && props.Kind == jsonx.KindObject {
			props.ObjForEach(func(k string, v *jsonx.Value) {
				newProps.ObjSet(k, v)
			})
		}
	}
	pb, err := jsonx.EncodeCompact(newProps)
	if err != nil {
		return err
	}
	if err := db.nodesBPT.Put(keyNIDToNode(nid), encodeNodeBytes(id, newLabels, pb)); err != nil {
		return err
	}
	return db.indexNodeLabelsProps(nid, newLabels, newProps, true)
}

func (db *GraphDB) AddEdge(fromID, toID, edgeType string, props *jsonx.Value) error {
	u, ok1, err := db.LookupNID(fromID)
	if err != nil || !ok1 {
		return errors.New("pgraphx: source node not found: " + fromID)
	}
	v, ok2, err := db.LookupNID(toID)
	if err != nil || !ok2 {
		return errors.New("pgraphx: target node not found: " + toID)
	}
	var pb []byte
	if props != nil {
		pb, err = jsonx.EncodeCompact(props)
		if err != nil {
			return err
		}
	} else {
		pb = []byte("{}")
	}

	outRecs, err := db.readAdj(db.outBPT, u)
	if err != nil {
		return err
	}
	outRecs = append(outRecs, adjRec{peerNID: v, edgeType: edgeType, propsRaw: pb})
	if err := db.writeAdj(db.outBPT, u, outRecs); err != nil {
		return err
	}

	inRecs, err := db.readAdj(db.inBPT, v)
	if err != nil {
		return err
	}
	inRecs = append(inRecs, adjRec{peerNID: u, edgeType: edgeType, propsRaw: pb})
	if err := db.writeAdj(db.inBPT, v, inRecs); err != nil {
		return err
	}

	_ = db.setMetaU64("edge_cnt", db.getMetaU64("edge_cnt")+1)
	return nil
}

func (db *GraphDB) DeleteEdge(fromID, toID, edgeType string) (int, error) {
	u, ok1, err := db.LookupNID(fromID)
	if err != nil || !ok1 {
		return 0, nil
	}
	v, ok2, err := db.LookupNID(toID)
	if err != nil || !ok2 {
		return 0, nil
	}

	outRecs, err := db.readAdj(db.outBPT, u)
	if err != nil {
		return 0, err
	}
	removed := 0
	var nextOut []adjRec
	for _, r := range outRecs {
		if r.peerNID == v && (edgeType == "" || r.edgeType == edgeType) {
			removed++
			continue
		}
		nextOut = append(nextOut, r)
	}
	if removed == 0 {
		return 0, nil
	}
	if err := db.writeAdj(db.outBPT, u, nextOut); err != nil {
		return 0, err
	}

	inRecs, err := db.readAdj(db.inBPT, v)
	if err != nil {
		return 0, err
	}
	var nextIn []adjRec
	for _, r := range inRecs {
		if r.peerNID == u && (edgeType == "" || r.edgeType == edgeType) {
			continue
		}
		nextIn = append(nextIn, r)
	}
	if err := db.writeAdj(db.inBPT, v, nextIn); err != nil {
		return 0, err
	}

	curEdges := db.getMetaU64("edge_cnt")
	if curEdges >= uint64(removed) {
		_ = db.setMetaU64("edge_cnt", curEdges-uint64(removed))
	}
	return removed, nil
}

func (db *GraphDB) DeleteNode(id string) error {
	nid, ok, err := db.LookupNID(id)
	if err != nil {
		return err
	}
	if !ok {
		return bptreex.ErrNotFound
	}
	cur, err := db.GetNodeByNID(nid, true)
	if err != nil {
		return err
	}

	// Remove outgoing edges from peers' in_adj
	outRecs, _ := db.readAdj(db.outBPT, nid)
	seenPeers := mapx.New[uint32, bool](u32Hash, u32Eq)
	for _, r := range outRecs {
		if !seenPeers.Has(r.peerNID) {
			seenPeers.Put(r.peerNID, true)
			peerIn, _ := db.readAdj(db.inBPT, r.peerNID)
			var filtered []adjRec
			for _, pr := range peerIn {
				if pr.peerNID != nid {
					filtered = append(filtered, pr)
				}
			}
			_ = db.writeAdj(db.inBPT, r.peerNID, filtered)
		}
	}
	// Remove incoming edges from peers' out_adj
	inRecs, _ := db.readAdj(db.inBPT, nid)
	seenInPeers := mapx.New[uint32, bool](u32Hash, u32Eq)
	for _, r := range inRecs {
		if !seenInPeers.Has(r.peerNID) {
			seenInPeers.Put(r.peerNID, true)
			if r.peerNID == nid {
				continue // already cleared above
			}
			peerOut, _ := db.readAdj(db.outBPT, r.peerNID)
			var filtered []adjRec
			for _, pr := range peerOut {
				if pr.peerNID != nid {
					filtered = append(filtered, pr)
				}
			}
			_ = db.writeAdj(db.outBPT, r.peerNID, filtered)
		}
	}
	_ = db.writeAdj(db.outBPT, nid, nil)
	_ = db.writeAdj(db.inBPT, nid, nil)

	_ = db.indexNodeLabelsProps(nid, cur.Labels, cur.Props, false)
	_ = db.nodesBPT.Delete(keyStrToNID(id))
	_ = db.nodesBPT.Delete(keyNIDToNode(nid))

	curNodes := db.getMetaU64("node_cnt")
	if curNodes > 0 {
		_ = db.setMetaU64("node_cnt", curNodes-1)
	}
	droppedEdges := uint64(len(outRecs) + len(inRecs))
	// Avoid double counting self-loops
	for _, r := range outRecs {
		if r.peerNID == nid {
			droppedEdges--
		}
	}
	curEdges := db.getMetaU64("edge_cnt")
	if curEdges >= droppedEdges {
		_ = db.setMetaU64("edge_cnt", curEdges-droppedEdges)
	} else {
		_ = db.setMetaU64("edge_cnt", 0)
	}
	return nil
}

// ---------- Streaming Bulk Import (100k nodes / 400k edges bounded RSS) ----------

type importNodeRec struct {
	id         string
	nid        uint32
	labels     []string
	propsBytes []byte
}

// importEdgeRec is pointer-free (24 bytes) to minimize heap footprint and GC scanning.
type importEdgeRec struct {
	uNID    uint32
	vNID    uint32
	typeIdx uint32
	seq     uint32
	propOff uint32
	propLen uint32
}

// sortInPlace sorts items in-place with zero heap allocations (introsort: quicksort + heapsort fallback).
func sortInPlace[T any](items []T, less func(a, b T) bool) {
	n := len(items)
	if n <= 1 {
		return
	}
	maxDepth := 0
	for m := n; m > 0; m >>= 1 {
		maxDepth++
	}
	introsort(items, 0, n, 2*maxDepth, less)
}

func insertionSortRange[T any](items []T, lo, hi int, less func(a, b T) bool) {
	for i := lo + 1; i < hi; i++ {
		for j := i; j > lo && less(items[j], items[j-1]); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func siftDownRange[T any](items []T, lo, root, hi int, less func(a, b T) bool) {
	for {
		child := 2*(root-lo) + 1 + lo
		if child >= hi {
			break
		}
		if child+1 < hi && less(items[child], items[child+1]) {
			child++
		}
		if !less(items[root], items[child]) {
			break
		}
		items[root], items[child] = items[child], items[root]
		root = child
	}
}

func heapsortRange[T any](items []T, lo, hi int, less func(a, b T) bool) {
	n := hi - lo
	for i := lo + n/2 - 1; i >= lo; i-- {
		siftDownRange(items, lo, i, hi, less)
	}
	for end := hi - 1; end > lo; end-- {
		items[lo], items[end] = items[end], items[lo]
		siftDownRange(items, lo, lo, end, less)
	}
}

func introsort[T any](items []T, lo, hi, depthLimit int, less func(a, b T) bool) {
	for hi-lo > 16 {
		if depthLimit == 0 {
			heapsortRange(items, lo, hi, less)
			return
		}
		depthLimit--
		mid := lo + (hi-lo)/2
		if less(items[mid], items[lo]) {
			items[lo], items[mid] = items[mid], items[lo]
		}
		if less(items[hi-1], items[lo]) {
			items[lo], items[hi-1] = items[hi-1], items[lo]
		}
		if less(items[hi-1], items[mid]) {
			items[mid], items[hi-1] = items[hi-1], items[mid]
		}
		pivot := items[mid]
		items[mid], items[hi-2] = items[hi-2], items[mid]
		i := lo
		j := hi - 2
		for {
			i++
			for less(items[i], pivot) {
				i++
			}
			j--
			for less(pivot, items[j]) {
				j--
			}
			if i >= j {
				break
			}
			items[i], items[j] = items[j], items[i]
		}
		items[i], items[hi-2] = items[hi-2], items[i]
		if i-lo < hi-(i+1) {
			introsort(items, lo, i, depthLimit, less)
			lo = i + 1
		} else {
			introsort(items, i+1, hi, depthLimit, less)
			hi = i
		}
	}
	insertionSortRange(items, lo, hi, less)
}

func streamJSONArrayObjects(r io.Reader, fn func(objRaw []byte) error) error {
	br := coreio.NewBufReader(r)
	// Skip leading whitespace and '['
	for {
		b, err := br.ReadByte()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if b == '[' {
			break
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		return errors.New("pgraphx: expected JSON array '['")
	}

	var objBuf []byte
	for {
		// Find '{' or ']'
		var startByte byte
		for {
			b, err := br.ReadByte()
			if err != nil {
				return errors.New("pgraphx: unexpected EOF in JSON array")
			}
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ',' {
				continue
			}
			startByte = b
			break
		}
		if startByte == ']' {
			return nil
		}
		if startByte != '{' {
			return errors.New("pgraphx: expected object '{' in JSON array")
		}

		objBuf = objBuf[:0]
		objBuf = append(objBuf, '{')
		depth := 1
		inStr := false
		escaped := false
		for depth > 0 {
			b, err := br.ReadByte()
			if err != nil {
				return errors.New("pgraphx: unterminated JSON object")
			}
			objBuf = append(objBuf, b)
			if inStr {
				if escaped {
					escaped = false
				} else if b == '\\' {
					escaped = true
				} else if b == '"' {
					inStr = false
				}
				continue
			}
			if b == '"' {
				inStr = true
			} else if b == '{' {
				depth++
			} else if b == '}' {
				depth--
			}
		}
		if err := fn(objBuf); err != nil {
			return err
		}
	}
}

// Import bulk-loads nodes & edges from JSON or CSV files into B+Trees with bounded RSS.
func (db *GraphDB) Import(nodesPath, edgesPath, format string) (nodeCount int, edgeCount int, err error) {
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		return 0, 0, errors.New("pgraphx: unsupported import format: " + format)
	}

	nextNID := uint32(db.getMetaU64("next_nid"))
	if nextNID == 0 {
		nextNID = 1
	}
	idToNID := mapx.NewStringMap[uint32]()
	var nodes []importNodeRec
	var labelKeys [][]byte
	var propKeys [][]byte

	addNodeRecord := func(id string, labels []string, props *jsonx.Value) error {
		if id == "" {
			return errors.New("pgraphx: node missing id")
		}
		if idToNID.Has(id) {
			return errors.New("pgraphx: duplicate node id: " + id)
		}
		nid := nextNID
		nextNID++
		idToNID.Put(id, nid)

		var pb []byte
		if props != nil {
			b, e := jsonx.EncodeCompact(props)
			if e != nil {
				return e
			}
			pb = b
		} else {
			pb = []byte("{}")
		}
		nodes = append(nodes, importNodeRec{
			id:         id,
			nid:        nid,
			labels:     labels,
			propsBytes: pb,
		})
		for _, lb := range labels {
			labelKeys = append(labelKeys, keyLabelIndex(lb, nid))
		}
		if props != nil && props.Kind == jsonx.KindObject {
			props.ObjForEach(func(pk string, pv *jsonx.Value) {
				if vs, ok := canonicalScalarForIndex(pv); ok {
					propKeys = append(propKeys, keyPropIndex(pk, vs, nid))
				}
			})
		}
		return nil
	}

	nf, err := os.Open(nodesPath)
	if err != nil {
		return 0, 0, err
	}
	if format == "json" {
		err = streamJSONArrayObjects(nf, func(objRaw []byte) error {
			v, perr := jsonx.Parse(objRaw, 16)
			if perr != nil || v.Kind != jsonx.KindObject {
				return errors.New("pgraphx: invalid node JSON object")
			}
			idVal, ok := v.ObjGet("id")
			if !ok || idVal.Kind != jsonx.KindString {
				return errors.New("pgraphx: node missing string id")
			}
			var labels []string
			if lv, ok := v.ObjGet("labels"); ok && lv.Kind == jsonx.KindArray {
				for _, item := range lv.Arr {
					if item.Kind == jsonx.KindString {
						labels = append(labels, item.Str)
					}
				}
			}
			pv, _ := v.ObjGet("props")
			return addNodeRecord(idVal.Str, labels, pv)
		})
	} else {
		cr := csvx.NewReader(coreio.NewBufReader(nf), ',')
		rowIdx := 0
		for {
			rec, eof, rerr := cr.NextRecord()
			if rerr != nil {
				err = rerr
				break
			}
			if eof {
				break
			}
			if rowIdx == 0 && len(rec) >= 1 && rec[0] == "id" {
				rowIdx++
				continue
			}
			rowIdx++
			if len(rec) < 1 {
				continue
			}
			var labels []string
			if len(rec) >= 2 && rec[1] != "" {
				for _, lb := range strings.Split(rec[1], "|") {
					if lb != "" {
						labels = append(labels, lb)
					}
				}
			}
			var props *jsonx.Value
			if len(rec) >= 3 && strings.TrimSpace(rec[2]) != "" {
				pv, perr := jsonx.Parse([]byte(rec[2]), 16)
				if perr != nil {
					err = perr
					break
				}
				props = pv
			}
			if aerr := addNodeRecord(rec[0], labels, props); aerr != nil {
				err = aerr
				break
			}
		}
	}
	_ = nf.Close()
	if err != nil {
		return 0, 0, err
	}

	// Insert node s->nid sorted (via compact index slice), then n->node sorted (already monotonic by nid!)
	strIdx := make([]int32, len(nodes))
	for i := range nodes {
		strIdx[i] = int32(i)
	}
	sortInPlace(strIdx, func(a, b int32) bool {
		return nodes[a].id < nodes[b].id
	})
	var nb [4]byte
	for _, idx := range strIdx {
		cborx.WriteBE32(nb[:], nodes[idx].nid)
		if err := db.nodesBPT.Put(keyStrToNID(nodes[idx].id), nb[:]); err != nil {
			return 0, 0, err
		}
	}
	strIdx = nil

	for i := range nodes {
		val := encodeNodeBytes(nodes[i].id, nodes[i].labels, nodes[i].propsBytes)
		if err := db.nodesBPT.Put(keyNIDToNode(nodes[i].nid), val); err != nil {
			return 0, 0, err
		}
	}
	nodeCount = len(nodes)
	nodes = nil

	// Sort and insert label_idx and prop_idx keys sequentially
	sortInPlace(labelKeys, func(a, b []byte) bool {
		return bytes.Compare(a, b) < 0
	})
	for _, lk := range labelKeys {
		if err := db.labelBPT.Put(lk, nil); err != nil {
			return 0, 0, err
		}
	}
	labelKeys = nil

	sortInPlace(propKeys, func(a, b []byte) bool {
		return bytes.Compare(a, b) < 0
	})
	for _, pk := range propKeys {
		if err := db.propBPT.Put(pk, nil); err != nil {
			return 0, 0, err
		}
	}
	propKeys = nil
	// The complete imported ID dictionary was needed for duplicate checks.
	// After publishing nodes, the disk index is authoritative. Retain only
	// a bounded recent lookup cache during edge ingest so the dictionary
	// does not compete with the edge sort buffers.
	idToNID = nil
	runtime.GC()
	debug.FreeOSMemory()
	const nidCacheLimit = 4096
	type nidCacheEntry struct {
		id    string
		nid   uint32
		valid bool
	}
	edgeNIDs := make([]nidCacheEntry, nidCacheLimit)
	lookupEdgeNID := func(id string) (uint32, bool, error) {
		slot := &edgeNIDs[mapx.HashString64(id)&(nidCacheLimit-1)]
		if slot.valid && slot.id == id {
			return slot.nid, true, nil
		}
		nid, found, e := db.LookupNID(id)
		if e == nil && found {
			*slot = nidCacheEntry{id: id, nid: nid, valid: true}
		}
		return nid, found, e
	}

	// Stream edges, intern edge type names, sort by uNID for out_adj and vNID for in_adj
	typeMap := mapx.NewStringMap[uint32]()
	var typeNames []string
	internType := func(t string) uint32 {
		if idx, ok := typeMap.Get(t); ok {
			return idx
		}
		idx := uint32(len(typeNames))
		typeNames = append(typeNames, t)
		typeMap.Put(t, idx)
		return idx
	}

	var edges []importEdgeRec
	var edgePropsArena []byte
	// Reuse identical encoded properties in the temporary bulk-load arena.
	// Bound this cache so high-cardinality user data cannot make the cache
	// itself proportional to the number of distinct edge properties.
	type propLocation struct{ off, size uint32 }
	propLocations := mapx.NewStringMapCap[propLocation](1024)
	const maxInternedProps = 1024
	var edgeSeq uint32
	emptyProps := []byte("{}")
	addEdgeRecord := func(fromID, toID, edgeType string, propsRaw []byte) error {
		u, found, e := lookupEdgeNID(fromID)
		if e != nil || !found {
			return errors.New("pgraphx: edge from unknown node: " + fromID)
		}
		v, found, e := lookupEdgeNID(toID)
		if e != nil || !found {
			return errors.New("pgraphx: edge to unknown node: " + toID)
		}

		var propOff, propLen uint32
		if len(propsRaw) > 0 && string(propsRaw) != "{}" {
			if loc, ok := propLocations.Get(string(propsRaw)); ok {
				propOff, propLen = loc.off, loc.size
			} else {
				propOff = uint32(len(edgePropsArena))
				propLen = uint32(len(propsRaw))
				edgePropsArena = append(edgePropsArena, propsRaw...)
				if propLocations.Len() < maxInternedProps {
					propLocations.Put(string(propsRaw), propLocation{propOff, propLen})
				}
			}
		}
		edges = append(edges, importEdgeRec{
			uNID:    u,
			vNID:    v,
			typeIdx: internType(edgeType),
			seq:     edgeSeq,
			propOff: propOff,
			propLen: propLen,
		})
		edgeSeq++
		return nil
	}

	ef, err := os.Open(edgesPath)
	if err != nil {
		return 0, 0, err
	}
	if format == "json" {
		err = streamJSONArrayObjects(ef, func(objRaw []byte) error {
			v, perr := jsonx.Parse(objRaw, 16)
			if perr != nil || v.Kind != jsonx.KindObject {
				return errors.New("pgraphx: invalid edge JSON object")
			}
			fVal, ok1 := v.ObjGet("from")
			tVal, ok2 := v.ObjGet("to")
			tyVal, ok3 := v.ObjGet("type")
			if !ok1 || !ok2 || !ok3 || fVal.Kind != jsonx.KindString || tVal.Kind != jsonx.KindString || tyVal.Kind != jsonx.KindString {
				return errors.New("pgraphx: edge missing from/to/type")
			}
			var pb []byte
			if pv, ok := v.ObjGet("props"); ok {
				b, _ := jsonx.EncodeCompact(pv)
				pb = b
			}
			return addEdgeRecord(fVal.Str, tVal.Str, tyVal.Str, pb)
		})
	} else {
		cr := csvx.NewReader(coreio.NewBufReader(ef), ',')
		rowIdx := 0
		for {
			rec, eof, rerr := cr.NextRecord()
			if rerr != nil {
				err = rerr
				break
			}
			if eof {
				break
			}
			if rowIdx == 0 && len(rec) >= 3 && rec[0] == "from" {
				rowIdx++
				continue
			}
			rowIdx++
			if len(rec) < 3 {
				continue
			}
			var pb []byte
			if len(rec) >= 4 {
				trimmed := strings.TrimSpace(rec[3])
				if trimmed != "" && trimmed != "{}" {
					pb = []byte(trimmed)
				}
			}
			if aerr := addEdgeRecord(rec[0], rec[1], rec[2], pb); aerr != nil {
				err = aerr
				break
			}
		}
	}
	_ = ef.Close()
	if err != nil {
		return 0, 0, err
	}
	edgeNIDs = nil
	typeMap = nil
	propLocations = nil
	runtime.GC()
	debug.FreeOSMemory()
	edgeCount = len(edges)

	// Group by uNID -> out_adj.bpt (sorted by uNID, seq in-place!)
	sortInPlace(edges, func(a, b importEdgeRec) bool {
		if a.uNID != b.uNID {
			return a.uNID < b.uNID
		}
		return a.seq < b.seq
	})
	var recsBuf []adjRec
	for i := 0; i < len(edges); {
		u := edges[i].uNID
		j := i + 1
		for j < len(edges) && edges[j].uNID == u {
			j++
		}
		recsBuf = recsBuf[:0]
		for k := i; k < j; k++ {
			pr := emptyProps
			if edges[k].propLen > 0 {
				pr = edgePropsArena[edges[k].propOff : edges[k].propOff+edges[k].propLen]
			}
			recsBuf = append(recsBuf, adjRec{
				peerNID:  edges[k].vNID,
				edgeType: typeNames[edges[k].typeIdx],
				propsRaw: pr,
			})
		}
		chunks := packAdjChunks(recsBuf)
		for ci, ch := range chunks {
			if err := db.outBPT.Put(keyAdjChunk(u, uint32(ci)), ch); err != nil {
				return 0, 0, err
			}
		}
		i = j
	}
	runtime.GC()
	debug.FreeOSMemory()

	// Group by vNID -> in_adj.bpt (sorted by vNID, seq in-place!)
	sortInPlace(edges, func(a, b importEdgeRec) bool {
		if a.vNID != b.vNID {
			return a.vNID < b.vNID
		}
		return a.seq < b.seq
	})
	for i := 0; i < len(edges); {
		v := edges[i].vNID
		j := i + 1
		for j < len(edges) && edges[j].vNID == v {
			j++
		}
		recsBuf = recsBuf[:0]
		for k := i; k < j; k++ {
			pr := emptyProps
			if edges[k].propLen > 0 {
				pr = edgePropsArena[edges[k].propOff : edges[k].propOff+edges[k].propLen]
			}
			recsBuf = append(recsBuf, adjRec{
				peerNID:  edges[k].uNID,
				edgeType: typeNames[edges[k].typeIdx],
				propsRaw: pr,
			})
		}
		chunks := packAdjChunks(recsBuf)
		for ci, ch := range chunks {
			if err := db.inBPT.Put(keyAdjChunk(v, uint32(ci)), ch); err != nil {
				return 0, 0, err
			}
		}
		i = j
	}
	edges = nil
	edgePropsArena = nil
	recsBuf = nil
	typeNames = nil
	runtime.GC()
	debug.FreeOSMemory()

	_ = db.setMetaU64("next_nid", uint64(nextNID))
	_ = db.setMetaU64("node_cnt", db.getMetaU64("node_cnt")+uint64(nodeCount))
	_ = db.setMetaU64("edge_cnt", db.getMetaU64("edge_cnt")+uint64(edgeCount))
	if err := db.Sync(); err != nil {
		return 0, 0, err
	}
	return nodeCount, edgeCount, nil
}

func extractEdgeWeight(propsRaw []byte, weightProp string) (float64, error) {
	if weightProp == "" {
		weightProp = "weight"
	}
	if len(propsRaw) == 0 || string(propsRaw) == "{}" {
		return 1.0, nil
	}
	pv, err := jsonx.Parse(propsRaw, 8)
	if err != nil || pv.Kind != jsonx.KindObject {
		return 1.0, nil
	}
	wv, ok := pv.ObjGet(weightProp)
	if !ok {
		return 1.0, nil
	}
	if wv.Kind != jsonx.KindNumber {
		return 0, errors.New("pgraphx: edge weight is not numeric")
	}
	f, err := wv.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errors.New("pgraphx: invalid edge weight")
	}
	if f < 0 {
		return 0, errors.New("pgraphx: negative edge weight not supported in Dijkstra")
	}
	return f, nil
}
