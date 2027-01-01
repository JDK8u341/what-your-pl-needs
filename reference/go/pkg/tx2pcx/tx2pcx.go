package tx2pcx

import (
	"bytes"
	"errors"
	"fmt"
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
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/dynamox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/raftx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/respx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = logx.LevelInfo
	_ = respx.KindArray
	_ = raftx.RoleFollower
	_ = cborx.KindArray
}

// TxState enumerates 2PC transaction decision states.
type TxState string

const (
	TxActive         TxState = "ACTIVE"
	TxPreparing      TxState = "TX_PREPARING"
	TxDecisionCommit TxState = "DECISION_COMMIT"
	TxDecisionAbort  TxState = "DECISION_ABORT"
	TxDone           TxState = "TX_DONE"
)

type mvccVersion struct {
	CommitTS uint64
	ValJSON  string
}

type writeItem struct {
	Key     string
	ValJSON string
}

type shardTxStatus string

const (
	shardPrepared  shardTxStatus = "PREPARED"
	shardCommitted shardTxStatus = "COMMITTED"
	shardAborted   shardTxStatus = "ABORTED"
)

type shardTxRecord struct {
	TxID     uint64
	Status   shardTxStatus
	CommitTS uint64
	Writes   []writeItem
}

// LockManager implements Wound-Wait deadlock prevention for shard keys.
type LockManager struct {
	mu       sync.Mutex
	cond     *sync.Cond
	holders  *mapx.Map[string, uint64] // key -> holder txID
	wounded  *mapx.Map[uint64, bool]   // txID -> wounded
	prepared *mapx.Map[uint64, bool]   // durable YES votes; only a decision may release their locks
	closed   bool
}

func u64Hash(k uint64) uint64 {
	x := k ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func u64Eq(a, b uint64) bool { return a == b }

func NewLockManager() *LockManager {
	lm := &LockManager{
		holders:  mapx.NewStringMap[uint64](),
		wounded:  mapx.New[uint64, bool](u64Hash, u64Eq),
		prepared: mapx.New[uint64, bool](u64Hash, u64Eq),
	}
	lm.cond = sync.NewCond(&lm.mu)
	return lm
}

func (lm *LockManager) Close() {
	lm.mu.Lock()
	lm.closed = true
	lm.cond.Broadcast()
	lm.mu.Unlock()
}

func (lm *LockManager) IsWounded(txID uint64) bool {
	lm.mu.Lock()
	w := lm.wounded.Has(txID)
	lm.mu.Unlock()
	return w
}

func (lm *LockManager) MarkWounded(txID uint64) {
	lm.mu.Lock()
	lm.wounded.Put(txID, true)
	lm.prepared.Delete(txID)
	lm.releaseHolderLocked(txID)
	lm.cond.Broadcast()
	lm.mu.Unlock()
}

func (lm *LockManager) releaseHolderLocked(txID uint64) {
	var keys []string
	lm.holders.ForEach(func(k string, h uint64) {
		if h == txID {
			keys = append(keys, k)
		}
	})
	for _, k := range keys {
		lm.holders.Delete(k)
	}
}

func (lm *LockManager) ReleaseTx(txID uint64) {
	lm.mu.Lock()
	lm.prepared.Delete(txID)
	lm.releaseHolderLocked(txID)
	lm.cond.Broadcast()
	lm.mu.Unlock()
}

// Acquire acquires a write lock on key using Wound-Wait (older txID < younger holder wounds younger).
func (lm *LockManager) Acquire(key string, txID uint64, latestTSFn func(string) uint64, readTS uint64) (status string, woundedIDs []uint64) {
	lm.mu.Lock()
	defer lm.mu.Unlock()

	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		if lm.closed {
			return "abort", nil
		}
		if lm.wounded.Has(txID) {
			return "wound", nil
		}
		if latestTSFn != nil && latestTSFn(key) > readTS {
			return "write_conflict", nil
		}
		holder, held := lm.holders.Get(key)
		if !held || holder == txID {
			lm.holders.Put(key, txID)
			return "ok", woundedIDs
		}
		if lm.prepared.Has(holder) {
			// A participant that has voted YES cannot revoke its vote.
			// Even an older writer must retry rather than wound a
			// prepared or in-doubt transaction.
			return "write_conflict", nil
		}
		if txID < holder {
			// Older wounds younger!
			lm.wounded.Put(holder, true)
			lm.releaseHolderLocked(holder)
			lm.holders.Put(key, txID)
			woundedIDs = append(woundedIDs, holder)
			lm.cond.Broadcast()
			return "ok", woundedIDs
		}
		// Younger waits on older (with timer guard to avoid hang on coordinator crash)
		if !time.Now().Before(deadline) {
			return "wound", nil
		}
		doneWait := make(chan struct{})
		go func() {
			t := time.NewTimer(50 * time.Millisecond)
			defer t.Stop()
			<-t.C
			lm.mu.Lock()
			lm.cond.Broadcast()
			lm.mu.Unlock()
			close(doneWait)
		}()
		lm.cond.Wait()
	}
}

// --- ShardServer ---

type ShardServer struct {
	shardID  string
	dataDir  string
	wal      *walx.DB
	locks    *LockManager
	mu       sync.Mutex
	versions *mapx.Map[string, []mvccVersion]
	txs      *mapx.Map[uint64, *shardTxRecord]
	httpSrv  *http1x.Server
	stopCh   chan struct{}
	once     sync.Once
}

func OpenShardServer(shardID, dataDir string) (*ShardServer, error) {
	if shardID == "" || dataDir == "" {
		return nil, errors.New("tx2pcx: shard-id and data-dir required")
	}
	db, err := walx.Open(filepath.Join(dataDir, "shard.wal"), walx.Options{MaxSegBytes: 8 * 1024 * 1024})
	if err != nil {
		return nil, err
	}

	s := &ShardServer{
		shardID:  shardID,
		dataDir:  dataDir,
		wal:      db,
		locks:    NewLockManager(),
		versions: mapx.NewStringMap[[]mvccVersion](),
		txs:      mapx.New[uint64, *shardTxRecord](u64Hash, u64Eq),
		stopCh:   make(chan struct{}),
	}

	if err := s.recoverLocked(); err != nil {
		_ = db.Close()
		return nil, err
	}

	s.httpSrv = http1x.NewServer(s, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
	})
	return s, nil
}

func (s *ShardServer) recoverLocked() error {
	if kvEnts, err := s.wal.ScanPrefix("mvcc:"); err == nil {
		for _, ent := range kvEnts {
			key := strings.TrimPrefix(ent.Key, "mvcc:")
			if v, perr := jsonx.Parse(ent.Value, jsonx.DefaultMaxDepth); perr == nil && v.Kind == jsonx.KindArray {
				var vers []mvccVersion
				for _, el := range v.Arr {
					tsV, _ := el.ObjGet("ts")
					valV, _ := el.ObjGet("v")
					if tsV != nil && valV != nil {
						ts, _ := coreio.ParseUint64(tsV.NumRaw)
						vers = append(vers, mvccVersion{CommitTS: ts, ValJSON: valV.Str})
					}
				}
				s.versions.Put(key, vers)
			}
		}
	}
	if txEnts, err := s.wal.ScanPrefix("stx:"); err == nil {
		for _, ent := range txEnts {
			if rec, derr := decodeShardTxRecord(ent.Value); derr == nil {
				s.txs.Put(rec.TxID, rec)
				if rec.Status == shardPrepared {
					s.locks.prepared.Put(rec.TxID, true)
					for _, w := range rec.Writes {
						s.locks.holders.Put(w.Key, rec.TxID)
					}
				}
			}
		}
	}
	return nil
}

func encodeShardTxRecord(r *shardTxRecord) []byte {
	obj := jsonx.ObjectVal()
	obj.ObjSet("tx_id", jsonx.UintVal(r.TxID))
	obj.ObjSet("status", jsonx.StringVal(string(r.Status)))
	obj.ObjSet("commit_ts", jsonx.UintVal(r.CommitTS))
	arr := make([]*jsonx.Value, len(r.Writes))
	for i, w := range r.Writes {
		wo := jsonx.ObjectVal()
		wo.ObjSet("k", jsonx.StringVal(w.Key))
		wo.ObjSet("v", jsonx.StringVal(w.ValJSON))
		arr[i] = wo
	}
	obj.ObjSet("writes", jsonx.ArrayVal(arr))
	b, _ := jsonx.EncodeCanonicalJCS(obj)
	return b
}

func decodeShardTxRecord(raw []byte) (*shardTxRecord, error) {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("bad shard tx json")
	}
	txV, _ := v.ObjGet("tx_id")
	stV, _ := v.ObjGet("status")
	tsV, _ := v.ObjGet("commit_ts")
	wrV, _ := v.ObjGet("writes")
	if txV == nil || stV == nil {
		return nil, errors.New("missing fields")
	}
	txID, _ := coreio.ParseUint64(txV.NumRaw)
	var cts uint64
	if tsV != nil {
		cts, _ = coreio.ParseUint64(tsV.NumRaw)
	}
	var writes []writeItem
	if wrV != nil && wrV.Kind == jsonx.KindArray {
		for _, el := range wrV.Arr {
			kv, _ := el.ObjGet("k")
			vv, _ := el.ObjGet("v")
			if kv != nil && vv != nil {
				writes = append(writes, writeItem{Key: kv.Str, ValJSON: vv.Str})
			}
		}
	}
	return &shardTxRecord{
		TxID:     txID,
		Status:   shardTxStatus(stV.Str),
		CommitTS: cts,
		Writes:   writes,
	}, nil
}

func (s *ShardServer) latestCommitTSLocked(key string) uint64 {
	vers, ok := s.versions.Get(key)
	if !ok || len(vers) == 0 {
		return 0
	}
	return vers[len(vers)-1].CommitTS
}

// snapshotVersion selects the most recent version visible at readTS.
func snapshotVersion(vers []mvccVersion, readTS uint64) (mvccVersion, bool) {
	for i := len(vers) - 1; i >= 0; i-- {
		if vers[i].CommitTS <= readTS {
			return vers[i], true
		}
	}
	return mvccVersion{}, false
}

// Retain the anchor version visible at the oldest live snapshot and every
// version after it. Readers before the current horizon are no longer active.
func retainVersions(vers []mvccVersion, oldest uint64) []mvccVersion {
	for i := len(vers) - 1; i > 0; i-- {
		if vers[i].CommitTS <= oldest {
			return append([]mvccVersion(nil), vers[i:]...)
		}
	}
	return vers
}

func (s *ShardServer) persistKeyVersionsLocked(key string, vers []mvccVersion) error {
	arr := make([]*jsonx.Value, len(vers))
	for i, mv := range vers {
		o := jsonx.ObjectVal()
		o.ObjSet("ts", jsonx.UintVal(mv.CommitTS))
		o.ObjSet("v", jsonx.StringVal(mv.ValJSON))
		arr[i] = o
	}
	b, _ := jsonx.EncodeCanonicalJCS(jsonx.ArrayVal(arr))
	return s.wal.Put("mvcc:"+key, b, false)
}

// recordPrepared atomically validates ownership and freezes every write lock
// through the durable PREPARE record. The lock manager also takes s.mu to
// check commit timestamps, so the order here must be locks.mu then s.mu.
func (s *ShardServer) recordPrepared(txID, readTS uint64, writes []writeItem) string {
	s.locks.mu.Lock()
	defer s.locks.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	if rec, exists := s.txs.Get(txID); exists {
		switch rec.Status {
		case shardPrepared, shardCommitted:
			return "ok"
		case shardAborted:
			return "aborted"
		}
	}
	if s.locks.closed || s.locks.wounded.Has(txID) {
		return "wound"
	}
	for _, wi := range writes {
		holder, held := s.locks.holders.Get(wi.Key)
		if !held || holder != txID {
			return "wound"
		}
		if s.latestCommitTSLocked(wi.Key) > readTS {
			return "write_conflict"
		}
	}
	rec := &shardTxRecord{TxID: txID, Status: shardPrepared, Writes: writes}
	if err := s.wal.Put("stx:"+coreio.FormatUintDecimal(txID), encodeShardTxRecord(rec), true); err != nil {
		return "shard_error"
	}
	s.txs.Put(txID, rec)
	s.locks.prepared.Put(txID, true)
	return "ok"
}

func (s *ShardServer) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	switch r.Path {
	case "/shard/get":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		readTS := getU64(v, "read_ts")
		key := getString(v, "key")
		s.mu.Lock()
		vers, _ := s.versions.Get(key)
		version, found := snapshotVersion(vers, readTS)
		valJSON := version.ValJSON
		s.mu.Unlock()
		out := jsonx.ObjectVal()
		out.ObjSet("found", jsonx.BoolVal(found))
		if found {
			vp, perr := jsonx.Parse([]byte(valJSON), jsonx.DefaultMaxDepth)
			if perr != nil {
				vp = jsonx.StringVal(valJSON)
			}
			out.ObjSet("value", vp)
		} else {
			out.ObjSet("value", jsonx.Null())
		}
		writeJSON(w, 200, out)
		return

	case "/shard/lock":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		readTS := getU64(v, "read_ts")
		key := getString(v, "key")
		st, wounded := s.locks.Acquire(key, txID, func(k string) uint64 {
			s.mu.Lock()
			ts := s.latestCommitTSLocked(k)
			s.mu.Unlock()
			return ts
		}, readTS)
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(st == "ok"))
		out.ObjSet("reason", jsonx.StringVal(st))
		wArr := make([]*jsonx.Value, len(wounded))
		for i, wid := range wounded {
			wArr[i] = jsonx.UintVal(wid)
		}
		out.ObjSet("wounded_tx_ids", jsonx.ArrayVal(wArr))
		writeJSON(w, 200, out)
		return

	case "/shard/prepare":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		readTS := getU64(v, "read_ts")
		var writes []writeItem
		if wrV, ok := v.ObjGet("writes"); ok && wrV.Kind == jsonx.KindArray {
			for _, el := range wrV.Arr {
				k := getString(el, "key")
				vv, okV := el.ObjGet("value")
				if k != "" && okV {
					enc, _ := jsonx.EncodeCanonicalJCS(vv)
					writes = append(writes, writeItem{Key: k, ValJSON: string(enc)})
				}
			}
		}

		s.mu.Lock()
		if rec, exists := s.txs.Get(txID); exists {
			if rec.Status == shardPrepared || rec.Status == shardCommitted {
				s.mu.Unlock()
				out := jsonx.ObjectVal()
				out.ObjSet("type", jsonx.StringVal("PREPARE_OK"))
				out.ObjSet("tx_id", jsonx.UintVal(txID))
				out.ObjSet("shard_id", jsonx.StringVal(s.shardID))
				writeJSON(w, 200, out)
				return
			}
			if rec.Status == shardAborted {
				s.mu.Unlock()
				out := jsonx.ObjectVal()
				out.ObjSet("type", jsonx.StringVal("PREPARE_ABORT"))
				out.ObjSet("tx_id", jsonx.UintVal(txID))
				out.ObjSet("reason", jsonx.StringVal("aborted"))
				writeJSON(w, 200, out)
				return
			}
		}
		s.mu.Unlock()

		if s.locks.IsWounded(txID) {
			out := jsonx.ObjectVal()
			out.ObjSet("type", jsonx.StringVal("PREPARE_ABORT"))
			out.ObjSet("tx_id", jsonx.UintVal(txID))
			out.ObjSet("reason", jsonx.StringVal("wound"))
			writeJSON(w, 200, out)
			return
		}

		// Verify locks & SI write-write conflict for all writes
		for _, wi := range writes {
			st, _ := s.locks.Acquire(wi.Key, txID, func(k string) uint64 {
				s.mu.Lock()
				ts := s.latestCommitTSLocked(k)
				s.mu.Unlock()
				return ts
			}, readTS)
			if st != "ok" {
				s.locks.ReleaseTx(txID)
				s.mu.Lock()
				rec := &shardTxRecord{TxID: txID, Status: shardAborted}
				s.txs.Put(txID, rec)
				_ = s.wal.Put("stx:"+coreio.FormatUintDecimal(txID), encodeShardTxRecord(rec), true)
				s.mu.Unlock()
				out := jsonx.ObjectVal()
				out.ObjSet("type", jsonx.StringVal("PREPARE_ABORT"))
				out.ObjSet("tx_id", jsonx.UintVal(txID))
				out.ObjSet("reason", jsonx.StringVal(st))
				writeJSON(w, 200, out)
				return
			}
		}

		if reason := s.recordPrepared(txID, readTS, writes); reason != "ok" {
			out := jsonx.ObjectVal()
			out.ObjSet("type", jsonx.StringVal("PREPARE_ABORT"))
			out.ObjSet("tx_id", jsonx.UintVal(txID))
			out.ObjSet("reason", jsonx.StringVal(reason))
			writeJSON(w, 200, out)
			return
		}

		out := jsonx.ObjectVal()
		out.ObjSet("type", jsonx.StringVal("PREPARE_OK"))
		out.ObjSet("tx_id", jsonx.UintVal(txID))
		out.ObjSet("shard_id", jsonx.StringVal(s.shardID))
		writeJSON(w, 200, out)
		return

	case "/shard/commit":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		commitTS := getU64(v, "commit_ts")
		// Optional internal GC watermark. A caller that omits it gets
		// conservative retention, including decision replay on restart.
		oldest := getU64(v, "retain_from")

		s.mu.Lock()
		rec, exists := s.txs.Get(txID)
		if !exists || rec.Status == shardAborted || (rec.Status == shardCommitted && rec.CommitTS != commitTS) {
			s.mu.Unlock()
			_ = w.WriteSimple(409, []byte(`{"error":"no matching prepared/committed transaction"}`))
			return
		}
		if rec.Status != shardCommitted {
			updated := mapx.NewStringMap[[]mvccVersion]()
			for _, wi := range rec.Writes {
				prev, _ := s.versions.Get(wi.Key)
				vers := append([]mvccVersion(nil), prev...)
				// A crash may have persisted this version before the
				// COMMITTED record. Replaying the decision must not
				// append duplicates at the same commit timestamp.
				replayed := false
				for i := len(vers) - 1; i >= 0; i-- {
					if vers[i].CommitTS == commitTS {
						vers[i].ValJSON = wi.ValJSON
						replayed = true
						break
					}
				}
				if !replayed {
					vers = append(vers, mvccVersion{CommitTS: commitTS, ValJSON: wi.ValJSON})
					for k := len(vers) - 1; k > 0 && vers[k].CommitTS < vers[k-1].CommitTS; k-- {
						vers[k], vers[k-1] = vers[k-1], vers[k]
					}
				}
				vers = retainVersions(vers, oldest)
				if err := s.persistKeyVersionsLocked(wi.Key, vers); err != nil {
					s.mu.Unlock()
					_ = w.WriteSimple(503, []byte(`{"error":"version WAL write failed"}`))
					return
				}
				updated.Put(wi.Key, vers)
			}
			decided := *rec
			decided.Status = shardCommitted
			decided.CommitTS = commitTS
			if err := s.wal.Put("stx:"+coreio.FormatUintDecimal(txID), encodeShardTxRecord(&decided), true); err != nil {
				s.mu.Unlock()
				_ = w.WriteSimple(503, []byte(`{"error":"commit WAL sync failed"}`))
				return
			}
			updated.ForEach(func(k string, vers []mvccVersion) {
				s.versions.Put(k, vers)
			})
			s.txs.Put(txID, &decided)
		}
		s.mu.Unlock()
		s.locks.ReleaseTx(txID)

		out := jsonx.ObjectVal()
		out.ObjSet("type", jsonx.StringVal("COMMIT_ACK"))
		out.ObjSet("tx_id", jsonx.UintVal(txID))
		writeJSON(w, 200, out)
		return

	case "/shard/abort":
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")

		s.mu.Lock()
		rec, exists := s.txs.Get(txID)
		if !exists {
			rec = &shardTxRecord{TxID: txID, Status: shardAborted}
			s.txs.Put(txID, rec)
		} else if rec.Status != shardCommitted {
			rec.Status = shardAborted
			rec.Writes = nil
		}
		_ = s.wal.Put("stx:"+coreio.FormatUintDecimal(txID), encodeShardTxRecord(rec), true)
		s.mu.Unlock()
		s.locks.MarkWounded(txID)
		s.locks.ReleaseTx(txID)

		out := jsonx.ObjectVal()
		out.ObjSet("type", jsonx.StringVal("ABORT_ACK"))
		out.ObjSet("tx_id", jsonx.UintVal(txID))
		writeJSON(w, 200, out)
		return

	case "/shard/snapshot":
		readTS := ^uint64(0) // legacy direct shard calls request latest
		if r.RawQuery != "" {
			var ok bool
			if !strings.HasPrefix(r.RawQuery, "read_ts=") {
				_ = w.WriteSimple(400, []byte(`{"error":"invalid snapshot timestamp"}`))
				return
			}
			readTS, ok = coreio.ParseUint64(strings.TrimPrefix(r.RawQuery, "read_ts="))
			if !ok {
				_ = w.WriteSimple(400, []byte(`{"error":"invalid snapshot timestamp"}`))
				return
			}
		}
		s.mu.Lock()
		kvObj := jsonx.ObjectVal()
		var keys []string
		s.versions.ForEach(func(k string, vers []mvccVersion) {
			if len(vers) > 0 {
				keys = append(keys, k)
			}
		})
		sortx.SortStable(keys, coreio.CompareStrings)
		for _, k := range keys {
			vers, _ := s.versions.Get(k)
			latest, visible := snapshotVersion(vers, readTS)
			if !visible {
				continue
			}
			vp, perr := jsonx.Parse([]byte(latest.ValJSON), jsonx.DefaultMaxDepth)
			if perr != nil {
				vp = jsonx.StringVal(latest.ValJSON)
			}
			kvObj.ObjSet(k, vp)
		}
		s.mu.Unlock()
		out := jsonx.ObjectVal()
		out.ObjSet("kv", kvObj)
		writeJSON(w, 200, out)
		return
	}
	_ = w.WriteSimple(404, []byte("Not Found\n"))
}

func (s *ShardServer) Serve(ln net.Listener) error {
	return s.httpSrv.Serve(ln)
}

func (s *ShardServer) Close(grace time.Duration) {
	s.once.Do(func() {
		close(s.stopCh)
		s.locks.Close()
		s.httpSrv.Shutdown(grace)
		_ = s.wal.Sync()
		_ = s.wal.Close()
	})
}

// --- Coordinator ---

type ShardSpec struct {
	ID   string
	Addr string
}

type coordTxRecord struct {
	TxID          uint64
	ReadTS        uint64
	CommitTS      uint64
	State         TxState
	TouchedShards []string
	Writes        *mapx.Map[string, string] // key -> canonical JSON value
	Aborted       bool
	AbortReason   string
}

type Coordinator struct {
	dataDir    string
	wal        *walx.DB
	ring       *dynamox.HashRing
	shardAddrs *mapx.Map[string, string]
	shardIDs   []string
	faultPoint string // "none"|"pre_commit_log"|"post_commit_log"

	mu              sync.Mutex
	nextTxID        uint64
	nextTS          uint64
	safeReadTS      uint64
	readPins        *mapx.Map[uint64, int] // active shard reads and global snapshot requests
	inFlightCommits *mapx.Map[uint64, bool]
	txs             *mapx.Map[uint64, *coordTxRecord]

	httpSrv   *http1x.Server
	stopCh    chan struct{}
	closeOnce sync.Once
}

func OpenCoordinator(dataDir string, shards []ShardSpec, faultPoint string) (*Coordinator, error) {
	if dataDir == "" || len(shards) == 0 {
		return nil, errors.New("tx2pcx: data-dir and shards required")
	}
	if faultPoint == "" {
		faultPoint = "none"
	}
	db, err := walx.Open(filepath.Join(dataDir, "coord.wal"), walx.Options{MaxSegBytes: 8 * 1024 * 1024})
	if err != nil {
		return nil, err
	}

	ring := dynamox.NewHashRing(64)
	shardAddrs := mapx.NewStringMap[string]()
	var sids []string
	for _, sh := range shards {
		ring.AddNode(sh.ID)
		shardAddrs.Put(sh.ID, sh.Addr)
		sids = append(sids, sh.ID)
	}
	sortx.SortStable(sids, coreio.CompareStrings)

	c := &Coordinator{
		dataDir:         dataDir,
		wal:             db,
		ring:            ring,
		shardAddrs:      shardAddrs,
		shardIDs:        sids,
		faultPoint:      faultPoint,
		inFlightCommits: mapx.New[uint64, bool](u64Hash, u64Eq),
		readPins:        mapx.New[uint64, int](u64Hash, u64Eq),
		txs:             mapx.New[uint64, *coordTxRecord](u64Hash, u64Eq),
		stopCh:          make(chan struct{}),
	}

	if v, err := db.Get("meta:next_tx_id"); err == nil {
		c.nextTxID, _ = coreio.ParseUint64(string(v))
	}
	if v, err := db.Get("meta:next_ts"); err == nil {
		c.nextTS, _ = coreio.ParseUint64(string(v))
	}

	// Recover unresolved 2PC transactions from WAL!
	if err := c.recoverUnresolved(); err != nil {
		_ = db.Close()
		return nil, err
	}
	c.safeReadTS = c.nextTS

	c.httpSrv = http1x.NewServer(c, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
	})
	return c, nil
}

func encodeCoordTxRecord(tx *coordTxRecord) []byte {
	obj := jsonx.ObjectVal()
	obj.ObjSet("tx_id", jsonx.UintVal(tx.TxID))
	obj.ObjSet("read_ts", jsonx.UintVal(tx.ReadTS))
	obj.ObjSet("commit_ts", jsonx.UintVal(tx.CommitTS))
	obj.ObjSet("state", jsonx.StringVal(string(tx.State)))
	shArr := make([]*jsonx.Value, len(tx.TouchedShards))
	for i, s := range tx.TouchedShards {
		shArr[i] = jsonx.StringVal(s)
	}
	obj.ObjSet("shards", jsonx.ArrayVal(shArr))
	wObj := jsonx.ObjectVal()
	if tx.Writes != nil {
		tx.Writes.ForEach(func(k, v string) {
			wObj.ObjSet(k, jsonx.StringVal(v))
		})
	}
	obj.ObjSet("writes", wObj)
	b, _ := jsonx.EncodeCanonicalJCS(obj)
	return b
}

func decodeCoordTxRecord(raw []byte) (*coordTxRecord, error) {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("bad coord tx json")
	}
	tx := &coordTxRecord{
		TxID:     getU64(v, "tx_id"),
		ReadTS:   getU64(v, "read_ts"),
		CommitTS: getU64(v, "commit_ts"),
		State:    TxState(getString(v, "state")),
		Writes:   mapx.NewStringMap[string](),
	}
	if shV, ok := v.ObjGet("shards"); ok && shV.Kind == jsonx.KindArray {
		for _, el := range shV.Arr {
			if el.Kind == jsonx.KindString {
				tx.TouchedShards = append(tx.TouchedShards, el.Str)
			}
		}
	}
	if wV, ok := v.ObjGet("writes"); ok && wV.Kind == jsonx.KindObject {
		wV.ObjForEach(func(k string, val *jsonx.Value) {
			if val.Kind == jsonx.KindString {
				tx.Writes.Put(k, val.Str)
			}
		})
	}
	return tx, nil
}

func (c *Coordinator) persistTxWAL(tx *coordTxRecord) error {
	return c.wal.Put("ctx:"+coreio.FormatUintDecimal(tx.TxID), encodeCoordTxRecord(tx), true)
}

// Pin a snapshot under c.mu before leaving it to perform network reads. This
// also protects a GET that overlapped completion of its transaction.
func (c *Coordinator) pinReadLocked(ts uint64) func() {
	count, _ := c.readPins.Get(ts)
	c.readPins.Put(ts, count+1)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		count, _ := c.readPins.Get(ts)
		if count == 1 {
			c.readPins.Delete(ts)
		} else {
			c.readPins.Put(ts, count-1)
		}
	}
}

// Future snapshots start at safeReadTS or later; only existing readers can
// lower that watermark. It is safe to compact each shard using this bound.
func (c *Coordinator) oldestReadLocked() uint64 {
	oldest := c.safeReadTS
	c.txs.ForEach(func(_ uint64, tx *coordTxRecord) {
		if !tx.Aborted && tx.State != TxDone && tx.ReadTS < oldest {
			oldest = tx.ReadTS
		}
	})
	c.readPins.ForEach(func(ts uint64, _ int) {
		if ts < oldest {
			oldest = ts
		}
	})
	return oldest
}

func (c *Coordinator) recoverUnresolved() error {
	ents, err := c.wal.ScanPrefix("ctx:")
	if err != nil {
		return err
	}
	for _, ent := range ents {
		tx, derr := decodeCoordTxRecord(ent.Value)
		if derr != nil {
			continue
		}
		if tx.TxID > c.nextTxID {
			c.nextTxID = tx.TxID
		}
		if tx.CommitTS > c.nextTS {
			c.nextTS = tx.CommitTS
		}
		switch tx.State {
		case TxDecisionCommit:
			// Do not publish a safe read watermark if an in-doubt
			// decision could not be recovered at every participant.
			if err := c.broadcastCommit(tx.TouchedShards, tx.TxID, tx.CommitTS, 0); err != nil {
				return err
			}
			tx.State = TxDone
			if err := c.persistTxWAL(tx); err != nil {
				return err
			}
		case TxPreparing, TxDecisionAbort:
			c.broadcastAbort(tx.TouchedShards, tx.TxID)
			tx.State = TxDone
			c.persistTxWAL(tx)
		}
	}
	return nil
}

func (c *Coordinator) httpCall(addr, method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return 0, nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	hdrs := []http1x.Header{{Name: "Connection", Value: "close"}}
	if len(body) > 0 {
		hdrs = append(hdrs, http1x.Header{Name: "Content-Type", Value: "application/json"})
	}
	blen := int64(-1)
	if len(body) > 0 || method == "POST" {
		blen = int64(len(body))
	}
	if err := http1x.WriteRequestHead(conn, method, path, addr, hdrs, blen, false); err != nil {
		return 0, nil, err
	}
	for rem := body; len(rem) > 0; {
		wn, werr := conn.Write(rem)
		if werr != nil {
			return 0, nil, werr
		}
		rem = rem[wn:]
	}
	cb := http1x.NewConnBuffer(conn)
	head, _, _, _, err := cb.ReadHead(http1x.DefaultMaxHeaderBytes, timeout)
	if err != nil {
		return 0, nil, err
	}
	rh, err := http1x.ParseResponseHead(head)
	if err != nil {
		return 0, nil, err
	}
	var respBody []byte
	if rh.ContentLength >= 0 {
		respBody = make([]byte, rh.ContentLength)
		if _, rerr := io.ReadFull(cb, respBody); rerr != nil {
			return 0, nil, rerr
		}
	} else {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, cb)
		respBody = buf.Bytes()
	}
	return rh.StatusCode, respBody, nil
}

func (c *Coordinator) shardFor(key string) (string, string) {
	sid := c.ring.PreferenceList(key, 1)[0]
	addr, _ := c.shardAddrs.Get(sid)
	return sid, addr
}

func (c *Coordinator) broadcastCommit(shards []string, txID, commitTS, retainFrom uint64) error {
	reqObj := jsonx.ObjectVal()
	reqObj.ObjSet("type", jsonx.StringVal("DO_COMMIT"))
	reqObj.ObjSet("tx_id", jsonx.UintVal(txID))
	reqObj.ObjSet("commit_ts", jsonx.UintVal(commitTS))
	reqObj.ObjSet("retain_from", jsonx.UintVal(retainFrom))
	payload, _ := jsonx.EncodeCanonicalJCS(reqObj)
	for _, sid := range shards {
		addr, ok := c.shardAddrs.Get(sid)
		if !ok {
			return fmt.Errorf("tx %d: unknown shard %s", txID, sid)
		}
		acked := false
		for tries := 0; tries < 5; tries++ {
			st, body, err := c.httpCall(addr, "POST", "/shard/commit", payload, 1500*time.Millisecond)
			if err == nil && st == 200 {
				reply, parseErr := jsonx.Parse(body, jsonx.DefaultMaxDepth)
				if parseErr == nil && getString(reply, "type") == "COMMIT_ACK" && getU64(reply, "tx_id") == txID {
					acked = true
					break
				}
			}
			select {
			case <-c.stopCh:
				return fmt.Errorf("tx %d: coordinator stopped before %s acknowledged", txID, sid)
			case <-time.After(30 * time.Millisecond):
			}
		}
		if !acked {
			return fmt.Errorf("tx %d: commit not acknowledged by %s", txID, sid)
		}
	}
	return nil
}

// A durable decision may still need delivery. Retrying the same tx ID must
// replay that decision with the original commit timestamp, not run PREPARE
// again. Do not advance safeReadTS until every participant has acknowledged.
func (c *Coordinator) completeCommit(tx *coordTxRecord) (uint64, error) {
	c.mu.Lock()
	commitTS := tx.CommitTS
	if tx.State == TxDone {
		c.mu.Unlock()
		return commitTS, nil
	}
	if tx.State != TxDecisionCommit {
		c.mu.Unlock()
		return 0, errors.New("transaction has no commit decision")
	}
	// Re-sync an indeterminate WAL write before sending any DO_COMMIT.
	if err := c.persistTxWAL(tx); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	touched := append([]string(nil), tx.TouchedShards...)
	oldest := c.oldestReadLocked()
	c.mu.Unlock()

	if c.faultPoint == "post_commit_log" {
		os.Exit(1)
	}

	if err := c.broadcastCommit(touched, tx.TxID, commitTS, oldest); err != nil {
		return 0, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if tx.State == TxDone {
		return commitTS, nil
	}
	done := *tx
	done.State = TxDone
	if err := c.persistTxWAL(&done); err != nil {
		return 0, err
	}
	tx.State = TxDone
	c.inFlightCommits.Delete(commitTS)
	if c.inFlightCommits.Len() == 0 {
		c.safeReadTS = c.nextTS
	} else {
		minFlight := c.nextTS
		c.inFlightCommits.ForEach(func(ts uint64, _ bool) {
			if ts < minFlight {
				minFlight = ts
			}
		})
		if minFlight > 0 && minFlight-1 > c.safeReadTS {
			c.safeReadTS = minFlight - 1
		}
	}
	return commitTS, nil
}

func (c *Coordinator) broadcastAbort(shards []string, txID uint64) {
	reqObj := jsonx.ObjectVal()
	reqObj.ObjSet("type", jsonx.StringVal("DO_ABORT"))
	reqObj.ObjSet("tx_id", jsonx.UintVal(txID))
	payload, _ := jsonx.EncodeCanonicalJCS(reqObj)
	for _, sid := range shards {
		addr, ok := c.shardAddrs.Get(sid)
		if !ok {
			continue
		}
		for tries := 0; tries < 3; tries++ {
			st, _, err := c.httpCall(addr, "POST", "/shard/abort", payload, 1500*time.Millisecond)
			if err == nil && st == 200 {
				break
			}
			select {
			case <-c.stopCh:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

func (c *Coordinator) woundTransactions(ids []uint64) {
	for _, wid := range ids {
		c.mu.Lock()
		wtx, ok := c.txs.Get(wid)
		var shards []string
		if ok && !wtx.Aborted && wtx.State == TxActive {
			wtx.Aborted = true
			wtx.AbortReason = "wound"
			shards = append([]string(nil), wtx.TouchedShards...)
		}
		c.mu.Unlock()
		if len(shards) > 0 {
			c.broadcastAbort(shards, wid)
		}
	}
}

func (c *Coordinator) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	if r.Method == "POST" && r.Path == "/tx/begin" {
		c.mu.Lock()
		c.nextTxID++
		txID := c.nextTxID
		readTS := c.safeReadTS
		tx := &coordTxRecord{
			TxID:   txID,
			ReadTS: readTS,
			State:  TxActive,
			Writes: mapx.NewStringMap[string](),
		}
		c.txs.Put(txID, tx)
		_ = c.wal.Put("meta:next_tx_id", []byte(coreio.FormatUintDecimal(c.nextTxID)), false)
		c.mu.Unlock()

		out := jsonx.ObjectVal()
		out.ObjSet("tx_id", jsonx.UintVal(txID))
		out.ObjSet("read_ts", jsonx.UintVal(readTS))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/tx/get" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		key := getString(v, "key")
		c.mu.Lock()
		tx, ok := c.txs.Get(txID)
		if !ok {
			c.mu.Unlock()
			_ = w.WriteSimple(404, []byte(`{"error":"unknown tx"}`))
			return
		}
		if tx.Aborted {
			c.mu.Unlock()
			_ = w.WriteSimple(409, []byte(`{"aborted":true}`))
			return
		}
		if tx.State == TxDone {
			c.mu.Unlock()
			_ = w.WriteSimple(409, []byte(`{"error":"transaction already completed"}`))
			return
		}
		if bufVal, hasBuf := tx.Writes.Get(key); hasBuf {
			c.mu.Unlock()
			vp, perr := jsonx.Parse([]byte(bufVal), jsonx.DefaultMaxDepth)
			if perr != nil {
				vp = jsonx.StringVal(bufVal)
			}
			out := jsonx.ObjectVal()
			out.ObjSet("found", jsonx.BoolVal(true))
			out.ObjSet("value", vp)
			writeJSON(w, 200, out)
			return
		}
		readTS := tx.ReadTS
		unpin := c.pinReadLocked(readTS)
		c.mu.Unlock()
		defer unpin()

		_, addr := c.shardFor(key)
		reqObj := jsonx.ObjectVal()
		reqObj.ObjSet("tx_id", jsonx.UintVal(txID))
		reqObj.ObjSet("read_ts", jsonx.UintVal(readTS))
		reqObj.ObjSet("key", jsonx.StringVal(key))
		payload, _ := jsonx.EncodeCanonicalJCS(reqObj)
		st, respBody, cerr := c.httpCall(addr, "POST", "/shard/get", payload, 1500*time.Millisecond)
		if cerr != nil || st != 200 {
			_ = w.WriteSimple(503, []byte(`{"error":"shard get failed"}`))
			return
		}
		w.SetHeader("Content-Type", "application/json")
		_ = w.WriteSimple(200, respBody)
		return
	}

	if r.Method == "POST" && r.Path == "/tx/put" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		key := getString(v, "key")
		valV, okV := v.ObjGet("value")
		if key == "" || !okV {
			_ = w.WriteSimple(400, []byte(`{"error":"missing key/value"}`))
			return
		}
		valEnc, _ := jsonx.EncodeCanonicalJCS(valV)

		c.mu.Lock()
		tx, ok := c.txs.Get(txID)
		if !ok {
			c.mu.Unlock()
			_ = w.WriteSimple(404, []byte(`{"error":"unknown tx"}`))
			return
		}
		if tx.Aborted {
			reason := tx.AbortReason
			c.mu.Unlock()
			out := jsonx.ObjectVal()
			out.ObjSet("aborted", jsonx.BoolVal(true))
			out.ObjSet("reason", jsonx.StringVal(reason))
			writeJSON(w, 409, out)
			return
		}
		readTS := tx.ReadTS
		c.mu.Unlock()

		sid, addr := c.shardFor(key)
		reqObj := jsonx.ObjectVal()
		reqObj.ObjSet("tx_id", jsonx.UintVal(txID))
		reqObj.ObjSet("read_ts", jsonx.UintVal(readTS))
		reqObj.ObjSet("key", jsonx.StringVal(key))
		payload, _ := jsonx.EncodeCanonicalJCS(reqObj)
		st, respBody, cerr := c.httpCall(addr, "POST", "/shard/lock", payload, 2*time.Second)
		if cerr != nil || st != 200 {
			c.mu.Lock()
			tx.Aborted = true
			tx.AbortReason = "shard_error"
			shards := append([]string(nil), tx.TouchedShards...)
			c.mu.Unlock()
			c.broadcastAbort(shards, txID)
			out := jsonx.ObjectVal()
			out.ObjSet("aborted", jsonx.BoolVal(true))
			out.ObjSet("reason", jsonx.StringVal("shard_error"))
			writeJSON(w, 409, out)
			return
		}
		rv, rerr := jsonx.Parse(respBody, jsonx.DefaultMaxDepth)
		if rerr != nil {
			_ = w.WriteSimple(500, []byte(`{"error":"bad shard response"}`))
			return
		}
		if wArr, okW := rv.ObjGet("wounded_tx_ids"); okW && wArr.Kind == jsonx.KindArray && len(wArr.Arr) > 0 {
			var wids []uint64
			for _, el := range wArr.Arr {
				if id, okU := coreio.ParseUint64(el.NumRaw); okU {
					wids = append(wids, id)
				}
			}
			c.woundTransactions(wids)
		}
		okLock := getBool(rv, "ok")
		if !okLock {
			reason := getString(rv, "reason")
			c.mu.Lock()
			tx.Aborted = true
			tx.AbortReason = reason
			shards := append([]string(nil), tx.TouchedShards...)
			c.mu.Unlock()
			c.broadcastAbort(shards, txID)
			out := jsonx.ObjectVal()
			out.ObjSet("aborted", jsonx.BoolVal(true))
			out.ObjSet("reason", jsonx.StringVal(reason))
			writeJSON(w, 409, out)
			return
		}

		c.mu.Lock()
		if tx.Aborted {
			shards := append([]string(nil), tx.TouchedShards...)
			c.mu.Unlock()
			c.broadcastAbort(append(shards, sid), txID)
			out := jsonx.ObjectVal()
			out.ObjSet("aborted", jsonx.BoolVal(true))
			out.ObjSet("reason", jsonx.StringVal(tx.AbortReason))
			writeJSON(w, 409, out)
			return
		}
		tx.Writes.Put(key, string(valEnc))
		hasSid := false
		for _, s := range tx.TouchedShards {
			if s == sid {
				hasSid = true
				break
			}
		}
		if !hasSid {
			tx.TouchedShards = append(tx.TouchedShards, sid)
		}
		c.mu.Unlock()
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/tx/commit" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		c.mu.Lock()
		tx, ok := c.txs.Get(txID)
		if !ok {
			c.mu.Unlock()
			_ = w.WriteSimple(404, []byte(`{"error":"unknown tx"}`))
			return
		}
		if tx.Aborted {
			shards := append([]string(nil), tx.TouchedShards...)
			c.mu.Unlock()
			c.broadcastAbort(shards, txID)
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(false))
			writeJSON(w, 409, out)
			return
		}
		if tx.State == TxDone {
			cts := tx.CommitTS
			c.mu.Unlock()
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(true))
			out.ObjSet("commit_ts", jsonx.UintVal(cts))
			writeJSON(w, 200, out)
			return
		}
		if tx.State == TxDecisionCommit {
			c.mu.Unlock()
			cts, err := c.completeCommit(tx)
			if err != nil {
				_ = w.WriteSimple(503, []byte(`{"error":"commit decision pending acknowledgements"}`))
				return
			}
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(true))
			out.ObjSet("commit_ts", jsonx.UintVal(cts))
			writeJSON(w, 200, out)
			return
		}
		if tx.State == TxPreparing {
			c.mu.Unlock()
			_ = w.WriteSimple(503, []byte(`{"error":"prepare in progress"}`))
			return
		}
		if len(tx.TouchedShards) == 0 {
			rts := tx.ReadTS
			tx.CommitTS = rts
			tx.State = TxDone
			c.mu.Unlock()
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(true))
			out.ObjSet("commit_ts", jsonx.UintVal(rts))
			writeJSON(w, 200, out)
			return
		}

		// Group writes per shard
		byShard := mapx.NewStringMap[[]writeItem]()
		tx.Writes.ForEach(func(k, valJSON string) {
			sid, _ := c.shardFor(k)
			list, _ := byShard.Get(sid)
			list = append(list, writeItem{Key: k, ValJSON: valJSON})
			byShard.Put(sid, list)
		})
		touched := append([]string(nil), tx.TouchedShards...)
		readTS := tx.ReadTS
		tx.State = TxPreparing
		if err := c.persistTxWAL(tx); err != nil {
			tx.State = TxActive
			c.mu.Unlock()
			_ = w.WriteSimple(503, []byte(`{"error":"prepare WAL sync failed"}`))
			return
		}
		c.mu.Unlock()

		// Phase 1: PREPARE all touched shards
		okAll := true
		for _, sid := range touched {
			addr, _ := c.shardAddrs.Get(sid)
			wList, _ := byShard.Get(sid)
			pObj := jsonx.ObjectVal()
			pObj.ObjSet("type", jsonx.StringVal("PREPARE"))
			pObj.ObjSet("tx_id", jsonx.UintVal(txID))
			pObj.ObjSet("read_ts", jsonx.UintVal(readTS))
			wArr := make([]*jsonx.Value, len(wList))
			for i, wi := range wList {
				wo := jsonx.ObjectVal()
				wo.ObjSet("key", jsonx.StringVal(wi.Key))
				vp, perr := jsonx.Parse([]byte(wi.ValJSON), jsonx.DefaultMaxDepth)
				if perr != nil {
					vp = jsonx.StringVal(wi.ValJSON)
				}
				wo.ObjSet("value", vp)
				wArr[i] = wo
			}
			pObj.ObjSet("writes", jsonx.ArrayVal(wArr))
			payload, _ := jsonx.EncodeCanonicalJCS(pObj)
			st, respBody, cerr := c.httpCall(addr, "POST", "/shard/prepare", payload, 2*time.Second)
			if cerr != nil || st != 200 {
				okAll = false
				break
			}
			rv, rerr := jsonx.Parse(respBody, jsonx.DefaultMaxDepth)
			if rerr != nil || getString(rv, "type") != "PREPARE_OK" {
				okAll = false
				break
			}
		}

		if !okAll {
			c.mu.Lock()
			tx.State = TxDecisionAbort
			tx.Aborted = true
			c.persistTxWAL(tx)
			c.mu.Unlock()
			c.broadcastAbort(touched, txID)
			c.mu.Lock()
			tx.State = TxDone
			c.persistTxWAL(tx)
			c.mu.Unlock()
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(false))
			writeJSON(w, 409, out)
			return
		}

		if c.faultPoint == "pre_commit_log" {
			os.Exit(1)
		}

		c.mu.Lock()
		if tx.Aborted {
			c.mu.Unlock()
			c.broadcastAbort(touched, txID)
			out := jsonx.ObjectVal()
			out.ObjSet("committed", jsonx.BoolVal(false))
			writeJSON(w, 409, out)
			return
		}
		c.nextTS++
		commitTS := c.nextTS
		tx.CommitTS = commitTS
		tx.State = TxDecisionCommit
		c.inFlightCommits.Put(commitTS, true)
		_ = c.wal.Put("meta:next_ts", []byte(coreio.FormatUintDecimal(c.nextTS)), false)
		c.mu.Unlock()

		commitTS, err = c.completeCommit(tx)
		if err != nil {
			_ = w.WriteSimple(503, []byte(`{"error":"commit decision pending acknowledgements"}`))
			return
		}

		out := jsonx.ObjectVal()
		out.ObjSet("committed", jsonx.BoolVal(true))
		out.ObjSet("commit_ts", jsonx.UintVal(commitTS))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/tx/abort" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"bad json"}`))
			return
		}
		txID := getU64(v, "tx_id")
		c.mu.Lock()
		tx, ok := c.txs.Get(txID)
		var shards []string
		if ok && (tx.State == TxDecisionCommit || (tx.State == TxDone && !tx.Aborted)) {
			c.mu.Unlock()
			_ = w.WriteSimple(409, []byte(`{"error":"commit decision cannot be aborted"}`))
			return
		}
		if ok {
			tx.Aborted = true
			tx.State = TxDecisionAbort
			shards = append([]string(nil), tx.TouchedShards...)
		}
		c.mu.Unlock()
		if len(shards) > 0 {
			c.broadcastAbort(shards, txID)
		}
		out := jsonx.ObjectVal()
		out.ObjSet("aborted", jsonx.BoolVal(true))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "GET" && r.Path == "/snapshot/all" {
		c.mu.Lock()
		readTS := c.safeReadTS
		unpin := c.pinReadLocked(readTS)
		c.mu.Unlock()
		defer unpin()

		kvObj := jsonx.ObjectVal()
		for _, sid := range c.shardIDs {
			addr, _ := c.shardAddrs.Get(sid)
			st, respBody, cerr := c.httpCall(addr, "GET", "/shard/snapshot?read_ts="+coreio.FormatUintDecimal(readTS), nil, 1500*time.Millisecond)
			if cerr != nil || st != 200 {
				_ = w.WriteSimple(503, []byte(`{"error":"shard unavailable"}`))
				return
			}
			rv, rerr := jsonx.Parse(respBody, jsonx.DefaultMaxDepth)
			if rerr != nil || rv.Kind != jsonx.KindObject {
				_ = w.WriteSimple(503, []byte(`{"error":"invalid shard snapshot"}`))
				return
			}
			sub, ok := rv.ObjGet("kv")
			if !ok || sub.Kind != jsonx.KindObject {
				_ = w.WriteSimple(503, []byte(`{"error":"invalid shard snapshot"}`))
				return
			}
			sub.ObjForEach(func(k string, val *jsonx.Value) {
				kvObj.ObjSet(k, val)
			})
		}
		out := jsonx.ObjectVal()
		out.ObjSet("kv", kvObj)
		writeJSON(w, 200, out)
		return
	}

	_ = w.WriteSimple(404, []byte("Not Found\n"))
}

func (c *Coordinator) Serve(ln net.Listener) error {
	return c.httpSrv.Serve(ln)
}

func (c *Coordinator) Close(grace time.Duration) {
	c.closeOnce.Do(func() {
		close(c.stopCh)
		c.httpSrv.Shutdown(grace)
		_ = c.wal.Sync()
		_ = c.wal.Close()
	})
}

func writeJSON(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	b, _ := jsonx.EncodeCanonicalJCS(v)
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, b)
}

func getString(v *jsonx.Value, k string) string {
	if v == nil || v.Kind != jsonx.KindObject {
		return ""
	}
	if fv, ok := v.ObjGet(k); ok && fv.Kind == jsonx.KindString {
		return fv.Str
	}
	return ""
}

func getU64(v *jsonx.Value, k string) uint64 {
	if v == nil || v.Kind != jsonx.KindObject {
		return 0
	}
	if fv, ok := v.ObjGet(k); ok && fv.Kind == jsonx.KindNumber {
		u, _ := coreio.ParseUint64(fv.NumRaw)
		return u
	}
	return 0
}

func getBool(v *jsonx.Value, k string) bool {
	if v == nil || v.Kind != jsonx.KindObject {
		return false
	}
	if fv, ok := v.ObjGet(k); ok && fv.Kind == jsonx.KindBool {
		return fv.Bool
	}
	return false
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

// CLI runs the sharded-2pc command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	role := ""
	shardID := ""
	listenAddr := ""
	dataDir := ""
	shardsRaw := ""
	faultPoint := "none"

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--role":
			i++
			if i >= len(args) {
				return 2
			}
			role = args[i]
		case "--shard-id":
			i++
			if i >= len(args) {
				return 2
			}
			shardID = args[i]
		case "--listen":
			i++
			if i >= len(args) {
				return 2
			}
			listenAddr = args[i]
		case "--data-dir":
			i++
			if i >= len(args) {
				return 2
			}
			dataDir = args[i]
		case "--shards":
			i++
			if i >= len(args) {
				return 2
			}
			shardsRaw = args[i]
		case "--fault-point":
			i++
			if i >= len(args) {
				return 2
			}
			faultPoint = args[i]
			if faultPoint != "none" && faultPoint != "pre_commit_log" && faultPoint != "post_commit_log" {
				_, _ = io.WriteString(stderr, "sharded-2pc: invalid --fault-point\n")
				return 2
			}
		default:
			_, _ = io.WriteString(stderr, "sharded-2pc: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || dataDir == "" || (role != "shard" && role != "coordinator") {
		_, _ = io.WriteString(stderr, "usage: sharded-2pc --role <shard|coordinator> --listen <ADDR> --data-dir <DIR> ...\n")
		return 2
	}

	if role == "shard" {
		if shardID == "" {
			_, _ = io.WriteString(stderr, "sharded-2pc: --shard-id required for shard role\n")
			return 2
		}
		sh, err := OpenShardServer(shardID, dataDir)
		if err != nil {
			_, _ = io.WriteString(stderr, "sharded-2pc: "+err.Error()+"\n")
			return 1
		}
		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			sh.Close(time.Second)
			_, _ = io.WriteString(stderr, "sharded-2pc: "+err.Error()+"\n")
			return 1
		}
		_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
		if f, ok := stdout.(*os.File); ok {
			_ = f.Sync()
		}
		errCh := make(chan error, 1)
		go func() { errCh <- sh.Serve(ln) }()
		waitGracefulShutdown(stdin, func() { sh.Close(1500 * time.Millisecond) })
		if serr := <-errCh; serr != nil {
			_, _ = io.WriteString(stderr, "sharded-2pc: "+serr.Error()+"\n")
			return 1
		}
		return 0
	}

	// Coordinator role
	if shardsRaw == "" {
		_, _ = io.WriteString(stderr, "sharded-2pc: --shards required for coordinator role\n")
		return 2
	}
	var shards []ShardSpec
	for _, item := range strings.Split(shardsRaw, ",") {
		eq := strings.IndexByte(item, '=')
		if eq <= 0 {
			_, _ = io.WriteString(stderr, "sharded-2pc: invalid --shards entry\n")
			return 2
		}
		shards = append(shards, ShardSpec{ID: item[:eq], Addr: item[eq+1:]})
	}
	coord, err := OpenCoordinator(dataDir, shards, faultPoint)
	if err != nil {
		_, _ = io.WriteString(stderr, "sharded-2pc: "+err.Error()+"\n")
		return 1
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		coord.Close(time.Second)
		_, _ = io.WriteString(stderr, "sharded-2pc: "+err.Error()+"\n")
		return 1
	}
	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}
	errCh := make(chan error, 1)
	go func() { errCh <- coord.Serve(ln) }()
	waitGracefulShutdown(stdin, func() { coord.Close(1500 * time.Millisecond) })
	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "sharded-2pc: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
