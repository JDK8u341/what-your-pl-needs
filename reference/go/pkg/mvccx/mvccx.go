package mvccx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bptreex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/respx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sqlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = walx.DefaultMaxSegBytes
	_ = bptreex.PageSize
}

const (
	recBegin  uint8 = 1
	recWrite  uint8 = 2
	recCommit uint8 = 3
	recAbort  uint8 = 4
	recCLR    uint8 = 5
	recEnd    uint8 = 6
	recDDL    uint8 = 7
)

var (
	ErrSerialization = errors.New("SERIALIZATION_FAILURE")
	ErrConstraint    = errors.New("CONSTRAINT_VIOLATION")
)

func u64Hash(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	return k
}

func u64Eq(a, b uint64) bool { return a == b }

func writeLE32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}
func readLE32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}
func writeLE64(b []byte, v uint64) {
	for i := 0; i < 8; i++ {
		b[i] = byte(v >> uint(8*i))
	}
}
func readLE64(b []byte) uint64 {
	var u uint64
	for i := 0; i < 8; i++ {
		u |= uint64(b[i]) << uint(8*i)
	}
	return u
}

func u64KeyBytes(id uint64) []byte {
	var b [8]byte
	for i := 0; i < 8; i++ {
		b[i] = byte(id >> uint(56-8*i))
	}
	return b[:]
}

func bytesU64(b []byte) uint64 {
	var u uint64
	for i := 0; i < 8 && i < len(b); i++ {
		u = (u << 8) | uint64(b[i])
	}
	return u
}

// ---------- ARIES WAL ----------

type walRecord struct {
	LSN     uint64
	PrevLSN uint64
	TxID    uint64
	Type    uint8
	Table   string
	RowID   uint64
	HasOld  bool
	OldRow  []byte
	HasNew  bool
	NewRow  []byte
	DDLSQL  string
}

func encodeWALRec(r walRecord) []byte {
	// Body: lsn(8)|prevLSN(8)|txID(8)|type(1)|rowID(8)|tlen(2)|table|hasOld(1)|oldLen(4)|old|hasNew(1)|newLen(4)|new|ddlLen(4)|ddl
	bodyLen := 8 + 8 + 8 + 1 + 8 + 2 + len(r.Table) + 1 + 4 + len(r.OldRow) + 1 + 4 + len(r.NewRow) + 4 + len(r.DDLSQL)
	buf := make([]byte, 8+bodyLen) // [crc(4) | bodyLen(4) | body...]
	p := 8
	writeLE64(buf[p:p+8], r.LSN)
	p += 8
	writeLE64(buf[p:p+8], r.PrevLSN)
	p += 8
	writeLE64(buf[p:p+8], r.TxID)
	p += 8
	buf[p] = r.Type
	p++
	writeLE64(buf[p:p+8], r.RowID)
	p += 8
	buf[p], buf[p+1] = byte(len(r.Table)), byte(len(r.Table)>>8)
	p += 2
	copy(buf[p:], r.Table)
	p += len(r.Table)
	if r.HasOld {
		buf[p] = 1
	}
	p++
	writeLE32(buf[p:p+4], uint32(len(r.OldRow)))
	p += 4
	copy(buf[p:], r.OldRow)
	p += len(r.OldRow)
	if r.HasNew {
		buf[p] = 1
	}
	p++
	writeLE32(buf[p:p+4], uint32(len(r.NewRow)))
	p += 4
	copy(buf[p:], r.NewRow)
	p += len(r.NewRow)
	writeLE32(buf[p:p+4], uint32(len(r.DDLSQL)))
	p += 4
	copy(buf[p:], r.DDLSQL)

	writeLE32(buf[4:8], uint32(bodyLen))
	crc := crcx.SumCRC32(buf[4:])
	writeLE32(buf[0:4], crc)
	return buf
}

func scanARIESWAL(path string) ([]walRecord, int64, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	fileLen := st.Size()
	var pos int64
	var validEnd int64
	var recs []walRecord
	var hdr [8]byte

	for pos+8 <= fileLen {
		if _, err := f.ReadAt(hdr[:], pos); err != nil {
			break
		}
		expCRC := readLE32(hdr[0:4])
		blen := readLE32(hdr[4:8])
		if blen < 35 || blen > 32*1024*1024 || pos+8+int64(blen) > fileLen {
			break
		}
		body := make([]byte, blen)
		if _, err := f.ReadAt(body, pos+8); err != nil {
			break
		}
		h := crcx.NewCRC32()
		h.Update(hdr[4:8])
		h.Update(body)
		if h.Final() != expCRC {
			break
		}
		p := 0
		lsn := readLE64(body[p : p+8])
		p += 8
		prev := readLE64(body[p : p+8])
		p += 8
		txid := readLE64(body[p : p+8])
		p += 8
		rtype := body[p]
		p++
		rowID := readLE64(body[p : p+8])
		p += 8
		tlen := int(uint16(body[p]) | (uint16(body[p+1]) << 8))
		p += 2
		if p+tlen+1+4 > len(body) {
			break
		}
		tbl := string(body[p : p+tlen])
		p += tlen
		hasOld := body[p] != 0
		p++
		oldLen := int(readLE32(body[p : p+4]))
		p += 4
		if p+oldLen+1+4 > len(body) {
			break
		}
		oldRow := append([]byte(nil), body[p:p+oldLen]...)
		p += oldLen
		hasNew := body[p] != 0
		p++
		newLen := int(readLE32(body[p : p+4]))
		p += 4
		if p+newLen+4 > len(body) {
			break
		}
		newRow := append([]byte(nil), body[p:p+newLen]...)
		p += newLen
		ddlLen := int(readLE32(body[p : p+4]))
		p += 4
		if p+ddlLen > len(body) {
			break
		}
		ddlSQL := string(body[p : p+ddlLen])

		recs = append(recs, walRecord{
			LSN:     lsn,
			PrevLSN: prev,
			TxID:    txid,
			Type:    rtype,
			Table:   tbl,
			RowID:   rowID,
			HasOld:  hasOld,
			OldRow:  oldRow,
			HasNew:  hasNew,
			NewRow:  newRow,
			DDLSQL:  ddlSQL,
		})
		pos += 8 + int64(blen)
		validEnd = pos
	}
	return recs, validEnd, nil
}

// ---------- MVCC Version Store & Transaction Manager ----------

type Version struct {
	CreatedTx        uint64
	CreatedCommitTS  uint64
	CreatedCommitted bool
	DeletedTx        uint64
	DeletedCommitTS  uint64
	DeletedCommitted bool
	PendingDeleteTxs []uint64
	RowID            uint64
	Data             sqlx.Row
	Prev             *Version
}

func (v *Version) addPendingDelete(txID uint64) {
	for _, id := range v.PendingDeleteTxs {
		if id == txID {
			return
		}
	}
	v.PendingDeleteTxs = append(v.PendingDeleteTxs, txID)
}

func (v *Version) removePendingDelete(txID uint64) {
	for i, id := range v.PendingDeleteTxs {
		if id == txID {
			last := len(v.PendingDeleteTxs) - 1
			v.PendingDeleteTxs[i] = v.PendingDeleteTxs[last]
			v.PendingDeleteTxs = v.PendingDeleteTxs[:last]
			return
		}
	}
}

func (v *Version) hasPendingDelete(txID uint64) bool {
	if txID == 0 {
		return false
	}
	for _, id := range v.PendingDeleteTxs {
		if id == txID {
			return true
		}
	}
	return false
}

type Snapshot struct {
	ReadTS uint64
	Active *mapx.Map[uint64, bool]
}

func (v *Version) IsVisible(snap Snapshot, selfTx uint64, txRolledBack *mapx.Map[uint64, bool]) bool {
	_ = txRolledBack
	createdOK := false
	if v.CreatedTx == selfTx {
		createdOK = true
	} else if v.CreatedCommitted && v.CreatedCommitTS <= snap.ReadTS && !snap.Active.Has(v.CreatedTx) {
		createdOK = true
	}
	if !createdOK {
		return false
	}
	if v.hasPendingDelete(selfTx) {
		return false
	}
	if v.DeletedCommitted && v.DeletedCommitTS <= snap.ReadTS && !snap.Active.Has(v.DeletedTx) {
		return false
	}
	return true
}

type undoOp struct {
	table      string
	rowID      uint64
	newVer     *Version
	oldVer     *Version // version whose DeletedTx was set to this tx
	hadOldRow  bool
	oldRowByte []byte
	hadNewRow  bool
	newRowByte []byte
	lsn        uint64
}

type savepointEntry struct {
	name    string
	undoLen int
}

type Transaction struct {
	ID         uint64
	Snap       Snapshot
	UndoLog    []undoOp
	Savepoints []savepointEntry
	LastLSN    uint64
	WriteKeys  *mapx.Map[string, bool]
	Active     bool
}

// TxManager manages MVCC version chains, Snapshot Isolation, First-Committer-Wins, and ARIES WAL recovery.
type TxManager struct {
	mu           sync.Mutex
	commitMu     sync.Mutex
	dataDir      string
	faultPoint   string
	cat          *sqlx.Catalog
	exec         *sqlx.Executor
	walFile      *os.File
	nextLSN      uint64
	nextTxID     uint64
	commitTS     uint64
	activeTxs    *mapx.Map[uint64, *Transaction]
	versions     *mapx.Map[string, *mapx.Map[uint64, *Version]] // table_lower -> rowID -> head *Version
	lastCommitTS *mapx.Map[string, uint64]                     // "tbl|rowID" -> last commitTS
	lastCommitTx *mapx.Map[string, uint64]                     // "tbl|rowID" -> last commit txID
}

// OpenTxManager opens the database directory, executes ARIES 3-phase recovery, and initializes MVCC chains.
func OpenTxManager(dataDir, faultPoint string) (*TxManager, error) {
	if dataDir == "" {
		return nil, errors.New("mvccx: empty data-dir")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	cat, err := sqlx.OpenCatalog(dataDir)
	if err != nil {
		return nil, err
	}
	tm := &TxManager{
		dataDir:      dataDir,
		faultPoint:   faultPoint,
		cat:          cat,
		exec:         sqlx.NewExecutor(cat),
		nextLSN:      1,
		nextTxID:     1,
		commitTS:     1,
		activeTxs:    mapx.New[uint64, *Transaction](u64Hash, u64Eq),
		versions:     mapx.NewStringMap[*mapx.Map[uint64, *Version]](),
		lastCommitTS: mapx.NewStringMap[uint64](),
		lastCommitTx: mapx.NewStringMap[uint64](),
	}

	if err := tm.ariesRecover(); err != nil {
		_ = cat.Close()
		return nil, err
	}
	return tm, nil
}

func (m *TxManager) ariesRecover() error {
	walPath := filepath.Join(m.dataDir, "aries.wal")
	recs, validEnd, err := scanARIESWAL(walPath)
	if err != nil {
		return err
	}
	st, err := os.Stat(walPath)
	if err == nil && validEnd < st.Size() {
		if tf, terr := os.OpenFile(walPath, os.O_RDWR, 0o644); terr == nil {
			_ = tf.Truncate(validEnd)
			_ = tf.Sync()
			_ = tf.Close()
		}
	}

	// Phase 1: Analysis
	committed := mapx.New[uint64, bool](u64Hash, u64Eq)
	losers := mapx.New[uint64, uint64](u64Hash, u64Eq)
	var maxLSN, maxTx uint64
	for _, r := range recs {
		if r.LSN > maxLSN {
			maxLSN = r.LSN
		}
		if r.TxID > maxTx {
			maxTx = r.TxID
		}
		switch r.Type {
		case recCommit:
			committed.Put(r.TxID, true)
			losers.Delete(r.TxID)
		case recBegin, recWrite, recCLR:
			if !committed.Has(r.TxID) {
				losers.Put(r.TxID, r.LSN)
			}
		case recAbort, recEnd:
			losers.Delete(r.TxID)
		}
	}
	m.nextLSN = maxLSN + 1
	m.nextTxID = maxTx + 1

	// Phase 2: Redo — repeat committed history forward for DDL, WRITE, and SAVEPOINT-CLR across primary table & indexes.
	// Uncommitted/aborted transactions (including loser CLRs) never mutated disk B+Trees and must NOT overwrite committed writes!
	for _, r := range recs {
		if r.Type == recDDL && r.DDLSQL != "" {
			// Ensure table exists idempotently
			_, _ = m.exec.ExecuteAll(r.DDLSQL)
			continue
		}
		if (r.Type == recWrite || r.Type == recCLR) && committed.Has(r.TxID) {
			tblMeta, ok := m.cat.GetTable(r.Table)
			if !ok {
				continue
			}
			if err := m.applyRawToTableAndIndexes(tblMeta, r.RowID, r.HasNew, r.NewRow); err != nil {
				return err
			}
		}
	}

	// Open WAL for appending CLRs and future records
	wf, err := os.OpenFile(walPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	m.walFile = wf

	// Phase 3: Undo — append CLR + END to WAL for loser transactions without touching disk B+Trees
	// (uncommitted writes were never flushed to disk B+Trees, so applying OldRow could clobber committed writes!).
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if !losers.Has(r.TxID) || r.Type != recWrite {
			continue
		}
		clr := walRecord{
			LSN:     m.nextLSN,
			PrevLSN: r.LSN,
			TxID:    r.TxID,
			Type:    recCLR,
			Table:   r.Table,
			RowID:   r.RowID,
			HasNew:  r.HasOld,
			NewRow:  r.OldRow,
		}
		m.nextLSN++
		_ = m.appendWAL(clr, false)
	}
	losers.ForEach(func(txid uint64, _ uint64) {
		endRec := walRecord{LSN: m.nextLSN, TxID: txid, Type: recEnd}
		m.nextLSN++
		_ = m.appendWAL(endRec, false)
	})

	if err := m.cat.Sync(); err != nil {
		return err
	}
	if err := m.walFile.Sync(); err != nil {
		return err
	}

	// Rebuild MVCC initial committed versions from recovered B+Tree tables
	return m.rebuildMVCCFromDisk()
}

func (m *TxManager) applyRawToTableAndIndexes(tm *sqlx.TableMeta, rowID uint64, hasRow bool, rowBytes []byte) error {
	tdb, err := m.openTableBPT(tm)
	if err != nil {
		return err
	}
	rk := u64KeyBytes(rowID)
	oldBytes, gerr := tdb.Get(rk)
	var oldRow sqlx.Row
	hasOld := gerr == nil
	if hasOld {
		oldRow, _ = sqlx.DecodeRow(oldBytes)
	}

	if !hasRow {
		if hasOld {
			_ = tdb.Delete(rk)
			for _, im := range tm.Indexes {
				idb, err := m.openIndexBPT(im)
				if err != nil {
					return err
				}
				_ = idb.Delete(encodeIndexKey(oldRow[im.ColIdx], rowID))
			}
		}
		return nil
	}

	newRow, err := sqlx.DecodeRow(rowBytes)
	if err != nil {
		return err
	}
	if err := tdb.Put(rk, rowBytes); err != nil {
		return err
	}
	if rowID >= tm.NextRowID {
		tm.NextRowID = rowID + 1
	}
	for _, im := range tm.Indexes {
		idb, err := m.openIndexBPT(im)
		if err != nil {
			return err
		}
		if hasOld && len(oldRow) > im.ColIdx {
			oldK := encodeIndexKey(oldRow[im.ColIdx], rowID)
			newK := encodeIndexKey(newRow[im.ColIdx], rowID)
			if !bytes.Equal(oldK, newK) {
				_ = idb.Delete(oldK)
			}
		}
		if err := idb.Put(encodeIndexKey(newRow[im.ColIdx], rowID), rk); err != nil {
			return err
		}
	}
	return nil
}

func (m *TxManager) openTableBPT(tm *sqlx.TableMeta) (*bptreex.DB, error) {
	// Reuse catalog's underlying B+Tree via helper or open directly?
	// Catalog caches open trees, so we can let Catalog expose or track them.
	// Wait: let's add small exported helpers or store in TxManager? Catalog methods already exist in sqlx!
	// Wait: getTableTree in sqlx is unexported; let's check if we need exported methods or open via sqlx.Catalog!
	// Actually, TxManager can keep its own B+Tree cache OR we can add GetTableTree / GetIndexTree to sqlx.Catalog!
	return m.getTableTree(tm)
}

func (m *TxManager) getTableTree(tm *sqlx.TableMeta) (*bptreex.DB, error) {
	return m.cat.GetOrOpenTableTree(tm)
}

func (m *TxManager) openIndexBPT(im *sqlx.IndexMeta) (*bptreex.DB, error) {
	return m.cat.GetOrOpenIndexTree(im)
}

func encodeIndexPrefix(v sqlx.Value) []byte {
	raw := sqlx.EncodeSortableKey(v)
	var out []byte
	for _, b := range raw {
		out = append(out, b)
		if b == 0x00 {
			out = append(out, 0xFF)
		}
	}
	out = append(out, 0x00, 0x00)
	return out
}

func encodeIndexKey(v sqlx.Value, rowID uint64) []byte {
	p := encodeIndexPrefix(v)
	return append(p, u64KeyBytes(rowID)...)
}

func (m *TxManager) rebuildMVCCFromDisk() error {
	m.cat.ForEachTable(func(tm *sqlx.TableMeta) {
		tdb, err := m.getTableTree(tm)
		if err != nil {
			return
		}
		ents, err := tdb.Scan(nil, nil)
		if err != nil {
			return
		}
		tblMap := mapx.New[uint64, *Version](u64Hash, u64Eq)
		for _, e := range ents {
			rid := bytesU64(e.Key)
			row, err := sqlx.DecodeRow(e.Value)
			if err != nil {
				continue
			}
			if rid >= tm.NextRowID {
				tm.NextRowID = rid + 1
			}
			tblMap.Put(rid, &Version{
				CreatedTx:        0,
				CreatedCommitTS:  1,
				CreatedCommitted: true,
				RowID:            rid,
				Data:             row,
			})
		}
		m.versions.Put(strings.ToLower(tm.Name), tblMap)
	})
	return nil
}

func (m *TxManager) appendWAL(r walRecord, doSync bool) error {
	buf := encodeWALRec(r)
	for len(buf) > 0 {
		n, err := m.walFile.Write(buf)
		if n > 0 {
			buf = buf[n:]
		}
		if err != nil {
			return err
		}
	}
	if doSync {
		return m.walFile.Sync()
	}
	return nil
}

// Begin starts a new MVCC Snapshot Isolation transaction (non-blocking).
func (m *TxManager) Begin() (*Transaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextTxID
	m.nextTxID++
	active := mapx.New[uint64, bool](u64Hash, u64Eq)
	m.activeTxs.ForEach(func(tid uint64, _ *Transaction) {
		active.Put(tid, true)
	})
	lsn := m.nextLSN
	m.nextLSN++
	_ = m.appendWAL(walRecord{LSN: lsn, TxID: id, Type: recBegin}, false)

	tx := &Transaction{
		ID:        id,
		Snap:      Snapshot{ReadTS: m.commitTS, Active: active},
		LastLSN:   lsn,
		WriteKeys: mapx.NewStringMap[bool](),
		Active:    true,
	}
	m.activeTxs.Put(id, tx)
	return tx, nil
}

func writeKeyStr(tbl string, rowID uint64) string {
	return strings.ToLower(tbl) + "|" + coreio.FormatUintDecimal(rowID)
}

// Commit validates First-Committer-Wins, writes COMMIT WAL + fsync, flushes table & indexes.
func (m *TxManager) Commit(tx *Transaction) error {
	if tx == nil || !tx.Active {
		return errors.New("mvccx: no active transaction")
	}
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	m.mu.Lock()
	// First-Committer-Wins conflict check across all keys in tx.WriteKeys
	conflict := false
	tx.WriteKeys.ForEach(func(wk string, _ bool) {
		if conflict {
			return
		}
		if cts, ok := m.lastCommitTS.Get(wk); ok {
			if cts > tx.Snap.ReadTS {
				conflict = true
				return
			}
			if ctxID, ok2 := m.lastCommitTx.Get(wk); ok2 && tx.Snap.Active.Has(ctxID) {
				conflict = true
				return
			}
		}
	})
	if conflict {
		m.mu.Unlock()
		_ = m.Rollback(tx)
		return ErrSerialization
	}

	m.commitTS++
	cts := m.commitTS
	lsn := m.nextLSN
	m.nextLSN++
	err := m.appendWAL(walRecord{LSN: lsn, PrevLSN: tx.LastLSN, TxID: tx.ID, Type: recCommit}, true)
	if err != nil {
		m.mu.Unlock()
		return err
	}

	// Collect final net effect per (table, rowID) in this transaction to apply to primary tables & secondary indexes!
	type netEffect struct {
		table     string
		rowID     uint64
		hasNew    bool
		newBytes  []byte
		hasIndex  bool
	}
	netMap := mapx.NewStringMap[netEffect]()
	var netOrder []string
	for _, u := range tx.UndoLog {
		wk := writeKeyStr(u.table, u.rowID)
		if !netMap.Has(wk) {
			netOrder = append(netOrder, wk)
		}
		hasIdx := false
		if tm, ok := m.cat.GetTable(u.table); ok && len(tm.Indexes) > 0 {
			hasIdx = true
		}
		netMap.Put(wk, netEffect{
			table:    u.table,
			rowID:    u.rowID,
			hasNew:   u.hadNewRow,
			newBytes: u.newRowByte,
			hasIndex: hasIdx,
		})
	}

	// Apply primary table updates first (without secondary indexes yet)
	anyWithIndex := false
	for _, wk := range netOrder {
		ne, _ := netMap.Get(wk)
		if ne.hasIndex {
			anyWithIndex = true
		}
		tm, ok := m.cat.GetTable(ne.table)
		if !ok {
			continue
		}
		tdb, err := m.getTableTree(tm)
		if err != nil {
			m.mu.Unlock()
			return err
		}
		rk := u64KeyBytes(ne.rowID)
		if ne.hasNew {
			_ = tdb.Put(rk, ne.newBytes)
		} else {
			_ = tdb.Delete(rk)
		}
		_ = tdb.Sync()
	}

	// Deterministic fault-point hook: crash AFTER flushing primary table, BEFORE flushing secondary index!
	if m.faultPoint == "after_table_before_index" && anyWithIndex {
		m.mu.Unlock()
		os.Exit(99)
	}

	// Apply secondary index updates
	for _, wk := range netOrder {
		ne, _ := netMap.Get(wk)
		tm, ok := m.cat.GetTable(ne.table)
		if !ok || len(tm.Indexes) == 0 {
			continue
		}
		// Find original pre-tx committed row from undoLog[0]
		var preRow sqlx.Row
		hasPre := false
		for _, u := range tx.UndoLog {
			if u.table == ne.table && u.rowID == ne.rowID {
				if u.hadOldRow {
					preRow, _ = sqlx.DecodeRow(u.oldRowByte)
					hasPre = true
				}
				break
			}
		}
		var newRow sqlx.Row
		if ne.hasNew {
			newRow, _ = sqlx.DecodeRow(ne.newBytes)
		}
		for _, im := range tm.Indexes {
			idb, err := m.openIndexBPT(im)
			if err != nil {
				m.mu.Unlock()
				return err
			}
			if hasPre && len(preRow) > im.ColIdx {
				_ = idb.Delete(encodeIndexKey(preRow[im.ColIdx], ne.rowID))
			}
			if ne.hasNew && len(newRow) > im.ColIdx {
				_ = idb.Put(encodeIndexKey(newRow[im.ColIdx], ne.rowID), u64KeyBytes(ne.rowID))
			}
			_ = idb.Sync()
		}
	}

	// Publish MVCC versions as committed!
	for _, u := range tx.UndoLog {
		if u.newVer != nil && u.newVer.CreatedTx == tx.ID {
			u.newVer.CreatedCommitTS = cts
			u.newVer.CreatedCommitted = true
		}
		if u.oldVer != nil {
			u.oldVer.removePendingDelete(tx.ID)
			if !u.oldVer.DeletedCommitted {
				u.oldVer.DeletedTx = tx.ID
				u.oldVer.DeletedCommitTS = cts
				u.oldVer.DeletedCommitted = true
			}
		}
		wk := writeKeyStr(u.table, u.rowID)
		m.lastCommitTS.Put(wk, cts)
		m.lastCommitTx.Put(wk, tx.ID)
	}

	_ = m.cat.Save()
	m.activeTxs.Delete(tx.ID)
	tx.Active = false
	m.mu.Unlock()
	return nil
}

// Rollback undoes all writes of tx in reverse LSN order and appends ABORT.
func (m *TxManager) Rollback(tx *Transaction) error {
	if tx == nil || !tx.Active {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.undoToWatermarkLocked(tx, 0)
	lsn := m.nextLSN
	m.nextLSN++
	_ = m.appendWAL(walRecord{LSN: lsn, PrevLSN: tx.LastLSN, TxID: tx.ID, Type: recAbort}, true)
	m.activeTxs.Delete(tx.ID)
	tx.Active = false
	return nil
}

func (m *TxManager) undoToWatermarkLocked(tx *Transaction, watermark int) {
	for i := len(tx.UndoLog) - 1; i >= watermark; i-- {
		u := tx.UndoLog[i]
		tblKey := strings.ToLower(u.table)
		tblMap, _ := m.versions.Get(tblKey)
		if u.oldVer != nil {
			u.oldVer.removePendingDelete(tx.ID)
		}
		if tblMap != nil && u.newVer != nil {
			head, ok := tblMap.Get(u.rowID)
			if ok && head != nil {
				if head == u.newVer {
					if u.newVer.Prev != nil {
						tblMap.Put(u.rowID, u.newVer.Prev)
					} else {
						tblMap.Delete(u.rowID)
					}
				} else {
					for cur := head; cur.Prev != nil; cur = cur.Prev {
						if cur.Prev == u.newVer {
							cur.Prev = u.newVer.Prev
							break
						}
					}
				}
			}
		}
		lsn := m.nextLSN
		m.nextLSN++
		_ = m.appendWAL(walRecord{
			LSN:     lsn,
			PrevLSN: tx.LastLSN,
			TxID:    tx.ID,
			Type:    recCLR,
			Table:   u.table,
			RowID:   u.rowID,
			HasNew:  u.hadOldRow,
			NewRow:  u.oldRowByte,
		}, false)
		tx.LastLSN = lsn
	}
	tx.UndoLog = tx.UndoLog[:watermark]
	// Recompute WriteKeys from remaining UndoLog
	tx.WriteKeys = mapx.NewStringMap[bool]()
	for _, u := range tx.UndoLog {
		tx.WriteKeys.Put(writeKeyStr(u.table, u.rowID), true)
	}
}

func (m *TxManager) Savepoint(tx *Transaction, name string) error {
	if tx == nil || !tx.Active {
		return errors.New("mvccx: no active transaction")
	}
	tx.Savepoints = append(tx.Savepoints, savepointEntry{name: name, undoLen: len(tx.UndoLog)})
	return nil
}

func (m *TxManager) RollbackTo(tx *Transaction, name string) error {
	if tx == nil || !tx.Active {
		return errors.New("mvccx: no active transaction")
	}
	for i := len(tx.Savepoints) - 1; i >= 0; i-- {
		if strings.EqualFold(tx.Savepoints[i].name, name) {
			wm := tx.Savepoints[i].undoLen
			tx.Savepoints = tx.Savepoints[:i+1]
			m.mu.Lock()
			m.undoToWatermarkLocked(tx, wm)
			m.mu.Unlock()
			return nil
		}
	}
	return errors.New("mvccx: unknown savepoint: " + name)
}

// Vacuum reclaims obsolete MVCC versions strictly older than oldest active snapshot readTS.
func (m *TxManager) Vacuum() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	minTS := m.commitTS
	m.activeTxs.ForEach(func(_ uint64, t *Transaction) {
		if t.Snap.ReadTS < minTS {
			minTS = t.Snap.ReadTS
		}
	})
	var reclaimed int64
	m.versions.ForEach(func(_ string, tblMap *mapx.Map[uint64, *Version]) {
		var keys []uint64
		tblMap.ForEach(func(rid uint64, _ *Version) {
			keys = append(keys, rid)
		})
		for _, rid := range keys {
			head, _ := tblMap.Get(rid)
			// Find first committed version with CreatedCommitTS <= minTS; all older versions behind it can be pruned!
			cur := head
			for cur != nil {
				if cur.CreatedCommitted && cur.CreatedCommitTS <= minTS {
					// If cur itself is deleted before minTS and is head, remove entirely; otherwise drop cur.Prev chain!
					if cur == head && cur.DeletedCommitted && cur.DeletedCommitTS < minTS {
						cur = cur.Prev
						reclaimed++
						for cur != nil {
							reclaimed++
							cur = cur.Prev
						}
						tblMap.Delete(rid)
						break
					}
					p := cur.Prev
					cur.Prev = nil
					for p != nil {
						reclaimed++
						p = p.Prev
					}
					break
				}
				cur = cur.Prev
			}
		}
	})
	return reclaimed
}

func (m *TxManager) getVisibleTableRows(tm *sqlx.TableMeta, tx *Transaction) ([]struct {
	rowID         uint64
	row           sqlx.Row
	ver           *Version
	createdBySelf bool
	delAfterSnap  bool
}) {
	m.mu.Lock()
	res := m.getVisibleTableRowsLocked(tm, tx)
	m.mu.Unlock()
	return res
}

func (m *TxManager) getVisibleTableRowsLocked(tm *sqlx.TableMeta, tx *Transaction) ([]struct {
	rowID         uint64
	row           sqlx.Row
	ver           *Version
	createdBySelf bool
	delAfterSnap  bool
}) {
	tblMap, _ := m.versions.Get(strings.ToLower(tm.Name))
	if tblMap == nil {
		return nil
	}
	var res []struct {
		rowID         uint64
		row           sqlx.Row
		ver           *Version
		createdBySelf bool
		delAfterSnap  bool
	}
	var rids []uint64
	tblMap.ForEach(func(rid uint64, _ *Version) {
		rids = append(rids, rid)
	})
	sortx.SortStable(rids, func(a, b uint64) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	for _, rid := range rids {
		head, _ := tblMap.Get(rid)
		for v := head; v != nil; v = v.Prev {
			if v.IsVisible(tx.Snap, tx.ID, nil) {
				res = append(res, struct {
					rowID         uint64
					row           sqlx.Row
					ver           *Version
					createdBySelf bool
					delAfterSnap  bool
				}{
					rowID:         rid,
					row:           v.Data,
					ver:           v,
					createdBySelf: v.CreatedTx == tx.ID,
					delAfterSnap:  v.DeletedCommitted && v.DeletedCommitTS > tx.Snap.ReadTS,
				})
				break
			}
		}
	}
	return res
}

// ExecSQL executes a SQL statement inside tx (or auto-commit if tx == nil).
func (m *TxManager) ExecSQL(tx *Transaction, sqlText string) (sqlx.QueryResult, error) {
	stmts, err := sqlx.ParseAll(sqlText)
	if err != nil {
		return sqlx.QueryResult{}, err
	}
	if len(stmts) != 1 {
		return sqlx.QueryResult{}, errors.New("mvccx: SQL command expects 1 statement")
	}
	st := stmts[0]

	switch s := st.(type) {
	case *sqlx.CreateTableStmt, *sqlx.CreateIndexStmt, *sqlx.DropTableStmt:
		m.mu.Lock()
		qr, err := m.exec.ExecuteStmt(s)
		if err == nil {
			lsn := m.nextLSN
			m.nextLSN++
			_ = m.appendWAL(walRecord{LSN: lsn, Type: recDDL, DDLSQL: sqlText}, true)
			_ = m.cat.Sync()
			if ct, ok := s.(*sqlx.CreateTableStmt); ok {
				k := strings.ToLower(ct.Table)
				if !m.versions.Has(k) {
					m.versions.Put(k, mapx.New[uint64, *Version](u64Hash, u64Eq))
				}
			}
		}
		m.mu.Unlock()
		return qr, err
	}

	autoCommit := false
	if tx == nil {
		var berr error
		tx, berr = m.Begin()
		if berr != nil {
			return sqlx.QueryResult{}, berr
		}
		autoCommit = true
	}

	var qr sqlx.QueryResult
	switch s := st.(type) {
	case *sqlx.InsertStmt:
		qr, err = m.execInsertMVCC(tx, s)
	case *sqlx.UpdateStmt:
		qr, err = m.execUpdateMVCC(tx, s)
	case *sqlx.DeleteStmt:
		qr, err = m.execDeleteMVCC(tx, s)
	case *sqlx.SelectStmt:
		qr, err = m.execSelectMVCC(tx, s)
	default:
		err = errors.New("mvccx: unsupported SQL statement")
	}
	if err != nil {
		if autoCommit {
			_ = m.Rollback(tx)
		}
		return sqlx.QueryResult{}, err
	}
	if autoCommit {
		if cerr := m.Commit(tx); cerr != nil {
			return sqlx.QueryResult{}, cerr
		}
	}
	return qr, nil
}

func (m *TxManager) evalSimpleExpr(e sqlx.Expr, schema []sqlx.BoundCol, row sqlx.Row) (sqlx.Value, error) {
	// Reuse sqlx expression semantics for literals, column refs, unary, binary, IS NULL
	if e == nil {
		return sqlx.NullVal(), nil
	}
	switch n := e.(type) {
	case *sqlx.LiteralExpr:
		return n.Val, nil
	case *sqlx.ColRefExpr:
		lt := strings.ToLower(n.Table)
		lc := strings.ToLower(n.Col)
		for i, bc := range schema {
			if strings.ToLower(bc.Name) == lc && (lt == "" || strings.ToLower(bc.Table) == lt) {
				return row[i], nil
			}
		}
		return sqlx.NullVal(), errors.New("mvccx: unknown column: " + n.Col)
	case *sqlx.UnaryExpr:
		v, err := m.evalSimpleExpr(n.Expr, schema, row)
		if err != nil {
			return sqlx.NullVal(), err
		}
		if n.Op == "NOT" {
			return sqlx.TriNot(sqlx.ValueToTri(v)).ToValue(), nil
		}
		if n.Op == "-" {
			if v.IsNull() {
				return sqlx.NullVal(), nil
			}
			if v.Kind == sqlx.TypeInteger {
				return sqlx.IntVal(-v.I64), nil
			}
			return sqlx.RealVal(-v.AsFloat()), nil
		}
		return v, nil
	case *sqlx.IsNullExpr:
		v, err := m.evalSimpleExpr(n.Expr, schema, row)
		if err != nil {
			return sqlx.NullVal(), err
		}
		if n.Not {
			return sqlx.BoolVal(!v.IsNull()), nil
		}
		return sqlx.BoolVal(v.IsNull()), nil
	case *sqlx.BinaryExpr:
		if n.Op == "AND" {
			lv, err := m.evalSimpleExpr(n.Left, schema, row)
			if err != nil {
				return sqlx.NullVal(), err
			}
			lt := sqlx.ValueToTri(lv)
			if lt == sqlx.TriFalse {
				return sqlx.BoolVal(false), nil
			}
			rv, err := m.evalSimpleExpr(n.Right, schema, row)
			if err != nil {
				return sqlx.NullVal(), err
			}
			return sqlx.TriAnd(lt, sqlx.ValueToTri(rv)).ToValue(), nil
		}
		if n.Op == "OR" {
			lv, err := m.evalSimpleExpr(n.Left, schema, row)
			if err != nil {
				return sqlx.NullVal(), err
			}
			lt := sqlx.ValueToTri(lv)
			if lt == sqlx.TriTrue {
				return sqlx.BoolVal(true), nil
			}
			rv, err := m.evalSimpleExpr(n.Right, schema, row)
			if err != nil {
				return sqlx.NullVal(), err
			}
			return sqlx.TriOr(lt, sqlx.ValueToTri(rv)).ToValue(), nil
		}
		lv, err := m.evalSimpleExpr(n.Left, schema, row)
		if err != nil {
			return sqlx.NullVal(), err
		}
		rv, err := m.evalSimpleExpr(n.Right, schema, row)
		if err != nil {
			return sqlx.NullVal(), err
		}
		if lv.IsNull() || rv.IsNull() {
			return sqlx.NullVal(), nil
		}
		switch n.Op {
		case "=", "!=", "<>", "<", "<=", ">", ">=":
			c, ok := sqlx.CompareValues(lv, rv)
			if !ok {
				return sqlx.NullVal(), nil
			}
			switch n.Op {
			case "=":
				return sqlx.BoolVal(c == 0), nil
			case "!=", "<>":
				return sqlx.BoolVal(c != 0), nil
			case "<":
				return sqlx.BoolVal(c < 0), nil
			case "<=":
				return sqlx.BoolVal(c <= 0), nil
			case ">":
				return sqlx.BoolVal(c > 0), nil
			case ">=":
				return sqlx.BoolVal(c >= 0), nil
			}
		case "+", "-", "*", "/":
			if lv.Kind == sqlx.TypeInteger && rv.Kind == sqlx.TypeInteger {
				switch n.Op {
				case "+":
					return sqlx.IntVal(lv.I64 + rv.I64), nil
				case "-":
					return sqlx.IntVal(lv.I64 - rv.I64), nil
				case "*":
					return sqlx.IntVal(lv.I64 * rv.I64), nil
				case "/":
					if rv.I64 == 0 {
						return sqlx.NullVal(), nil
					}
					return sqlx.IntVal(lv.I64 / rv.I64), nil
				}
			}
			fa, fb := lv.AsFloat(), rv.AsFloat()
			switch n.Op {
			case "+":
				return sqlx.RealVal(fa + fb), nil
			case "-":
				return sqlx.RealVal(fa - fb), nil
			case "*":
				return sqlx.RealVal(fa * fb), nil
			case "/":
				if fb == 0 {
					return sqlx.NullVal(), nil
				}
				return sqlx.RealVal(fa / fb), nil
			}
		}
	}
	return sqlx.NullVal(), errors.New("mvccx: unsupported expression")
}

func (m *TxManager) execInsertMVCC(tx *Transaction, st *sqlx.InsertStmt) (sqlx.QueryResult, error) {
	tm, ok := m.cat.GetTable(st.Table)
	if !ok {
		return sqlx.QueryResult{}, errors.New("mvccx: no such table: " + st.Table)
	}
	colMap := make([]int, len(tm.Columns))
	if len(st.Columns) == 0 {
		for i := range colMap {
			colMap[i] = i
		}
	} else {
		colMap = make([]int, len(st.Columns))
		for i, cn := range st.Columns {
			ci, ok := tm.ColumnIndex(cn)
			if !ok {
				return sqlx.QueryResult{}, errors.New("mvccx: unknown column: " + cn)
			}
			colMap[i] = ci
		}
	}

	var affected int64
	for _, exprRow := range st.Rows {
		if len(exprRow) != len(colMap) {
			return sqlx.QueryResult{}, errors.New("mvccx: column count mismatch")
		}
		row := make(sqlx.Row, len(tm.Columns))
		for i := range row {
			row[i] = sqlx.NullVal()
		}
		for i, ex := range exprRow {
			v, err := m.evalSimpleExpr(ex, nil, nil)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			row[colMap[i]] = v
		}
		for i, cd := range tm.Columns {
			var err error
			row[i], err = sqlx.CoerceToColType(row[i], cd.Type)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			if cd.NotNull && row[i].IsNull() {
				return sqlx.QueryResult{}, ErrConstraint
			}
		}

		// Check unique / PK constraints in snapshot
		visRows := m.getVisibleTableRows(tm, tx)
		for _, im := range tm.Indexes {
			if !im.Unique || row[im.ColIdx].IsNull() {
				continue
			}
			for _, vr := range visRows {
				if c, ok := sqlx.CompareValues(vr.row[im.ColIdx], row[im.ColIdx]); ok && c == 0 {
					return sqlx.QueryResult{}, ErrConstraint
				}
			}
		}

		m.mu.Lock()
		rid := tm.NextRowID
		tm.NextRowID++
		rowBytes := sqlx.EncodeRow(row)
		lsn := m.nextLSN
		m.nextLSN++
		err := m.appendWAL(walRecord{
			LSN:     lsn,
			PrevLSN: tx.LastLSN,
			TxID:    tx.ID,
			Type:    recWrite,
			Table:   tm.Name,
			RowID:   rid,
			HasOld:  false,
			HasNew:  true,
			NewRow:  rowBytes,
		}, false)
		if err != nil {
			m.mu.Unlock()
			return sqlx.QueryResult{}, err
		}
		tx.LastLSN = lsn
		tblKey := strings.ToLower(tm.Name)
		tblMap, _ := m.versions.Get(tblKey)
		if tblMap == nil {
			tblMap = mapx.New[uint64, *Version](u64Hash, u64Eq)
			m.versions.Put(tblKey, tblMap)
		}
		ver := &Version{
			CreatedTx: tx.ID,
			RowID:     rid,
			Data:      row,
			Prev:      nil,
		}
		tblMap.Put(rid, ver)
		tx.UndoLog = append(tx.UndoLog, undoOp{
			table:      tm.Name,
			rowID:      rid,
			newVer:     ver,
			hadNewRow:  true,
			newRowByte: rowBytes,
			lsn:        lsn,
		})
		tx.WriteKeys.Put(writeKeyStr(tm.Name, rid), true)
		m.mu.Unlock()
		affected++
	}
	return sqlx.QueryResult{Affected: affected}, nil
}

func (m *TxManager) execUpdateMVCC(tx *Transaction, st *sqlx.UpdateStmt) (sqlx.QueryResult, error) {
	tm, ok := m.cat.GetTable(st.Table)
	if !ok {
		return sqlx.QueryResult{}, errors.New("mvccx: no such table: " + st.Table)
	}
	setCols := make([]int, len(st.Sets))
	for i, s := range st.Sets {
		ci, ok := tm.ColumnIndex(s.Col)
		if !ok {
			return sqlx.QueryResult{}, errors.New("mvccx: unknown column: " + s.Col)
		}
		setCols[i] = ci
	}
	schema := make([]sqlx.BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		schema[i] = sqlx.BoundCol{Table: tm.Name, Name: cd.Name, Type: cd.Type}
	}
	visRows := m.getVisibleTableRows(tm, tx)
	var affected int64
	for _, vr := range visRows {
		if st.Where != nil {
			wv, err := m.evalSimpleExpr(st.Where, schema, vr.row)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			if sqlx.ValueToTri(wv) != sqlx.TriTrue {
				continue
			}
		}
		newRow := append(sqlx.Row(nil), vr.row...)
		for i, s := range st.Sets {
			nv, err := m.evalSimpleExpr(s.Expr, schema, vr.row)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			newRow[setCols[i]] = nv
		}
		for i, cd := range tm.Columns {
			var err error
			newRow[i], err = sqlx.CoerceToColType(newRow[i], cd.Type)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			if cd.NotNull && newRow[i].IsNull() {
				return sqlx.QueryResult{}, ErrConstraint
			}
		}

		oldBytes := sqlx.EncodeRow(vr.row)
		newBytes := sqlx.EncodeRow(newRow)

		m.mu.Lock()
		lsn := m.nextLSN
		m.nextLSN++
		err := m.appendWAL(walRecord{
			LSN:     lsn,
			PrevLSN: tx.LastLSN,
			TxID:    tx.ID,
			Type:    recWrite,
			Table:   tm.Name,
			RowID:   vr.rowID,
			HasOld:  true,
			OldRow:  oldBytes,
			HasNew:  true,
			NewRow:  newBytes,
		}, false)
		if err != nil {
			m.mu.Unlock()
			return sqlx.QueryResult{}, err
		}
		tx.LastLSN = lsn
		tblKey := strings.ToLower(tm.Name)
		tblMap, _ := m.versions.Get(tblKey)
		head, _ := tblMap.Get(vr.rowID)
		vr.ver.addPendingDelete(tx.ID)
		newVer := &Version{
			CreatedTx: tx.ID,
			RowID:     vr.rowID,
			Data:      newRow,
			Prev:      head,
		}
		tblMap.Put(vr.rowID, newVer)
		tx.UndoLog = append(tx.UndoLog, undoOp{
			table:      tm.Name,
			rowID:      vr.rowID,
			newVer:     newVer,
			oldVer:     vr.ver,
			hadOldRow:  true,
			oldRowByte: oldBytes,
			hadNewRow:  true,
			newRowByte: newBytes,
			lsn:        lsn,
		})
		tx.WriteKeys.Put(writeKeyStr(tm.Name, vr.rowID), true)
		m.mu.Unlock()
		affected++
	}
	return sqlx.QueryResult{Affected: affected}, nil
}

func (m *TxManager) execDeleteMVCC(tx *Transaction, st *sqlx.DeleteStmt) (sqlx.QueryResult, error) {
	tm, ok := m.cat.GetTable(st.Table)
	if !ok {
		return sqlx.QueryResult{}, errors.New("mvccx: no such table: " + st.Table)
	}
	schema := make([]sqlx.BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		schema[i] = sqlx.BoundCol{Table: tm.Name, Name: cd.Name, Type: cd.Type}
	}
	visRows := m.getVisibleTableRows(tm, tx)
	var affected int64
	for _, vr := range visRows {
		if st.Where != nil {
			wv, err := m.evalSimpleExpr(st.Where, schema, vr.row)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			if sqlx.ValueToTri(wv) != sqlx.TriTrue {
				continue
			}
		}
		oldBytes := sqlx.EncodeRow(vr.row)
		m.mu.Lock()
		lsn := m.nextLSN
		m.nextLSN++
		err := m.appendWAL(walRecord{
			LSN:     lsn,
			PrevLSN: tx.LastLSN,
			TxID:    tx.ID,
			Type:    recWrite,
			Table:   tm.Name,
			RowID:   vr.rowID,
			HasOld:  true,
			OldRow:  oldBytes,
			HasNew:  false,
		}, false)
		if err != nil {
			m.mu.Unlock()
			return sqlx.QueryResult{}, err
		}
		tx.LastLSN = lsn
		vr.ver.addPendingDelete(tx.ID)
		tx.UndoLog = append(tx.UndoLog, undoOp{
			table:      tm.Name,
			rowID:      vr.rowID,
			oldVer:     vr.ver,
			hadOldRow:  true,
			oldRowByte: oldBytes,
			hadNewRow:  false,
			lsn:        lsn,
		})
		tx.WriteKeys.Put(writeKeyStr(tm.Name, vr.rowID), true)
		m.mu.Unlock()
		affected++
	}
	return sqlx.QueryResult{Affected: affected}, nil
}

func (m *TxManager) execSelectMVCC(tx *Transaction, st *sqlx.SelectStmt) (sqlx.QueryResult, error) {
	if st.From == nil {
		// Scalar SELECT without FROM
		cols := make([]string, len(st.Items))
		row := make(sqlx.Row, len(st.Items))
		for i, it := range st.Items {
			cols[i] = it.Alias
			if cols[i] == "" {
				cols[i] = "col" + coreio.FormatIntDecimal(int64(i))
			}
			v, err := m.evalSimpleExpr(it.Expr, nil, nil)
			if err != nil {
				return sqlx.QueryResult{}, err
			}
			row[i] = v
		}
		return sqlx.QueryResult{IsQuery: true, Columns: cols, Rows: []sqlx.Row{row}}, nil
	}

	tm, ok := m.cat.GetTable(st.From.Table)
	if !ok {
		return sqlx.QueryResult{}, errors.New("mvccx: no such table: " + st.From.Table)
	}
	alias := st.From.Alias
	if alias == "" {
		alias = tm.Name
	}
	schema := make([]sqlx.BoundCol, len(tm.Columns))
	for i, cd := range tm.Columns {
		schema[i] = sqlx.BoundCol{Table: alias, Name: cd.Name, Type: cd.Type}
	}

	// Check if WHERE is a simple equality on an indexed column -> verify index consistency too!
	var candidateRows []sqlx.Row
	var visRows []struct {
		rowID         uint64
		row           sqlx.Row
		ver           *Version
		createdBySelf bool
		delAfterSnap  bool
	}

	usedIdx := false
	if st.Where != nil && len(st.Joins) == 0 {
		if be, ok := st.Where.(*sqlx.BinaryExpr); ok && be.Op == "=" {
			if cr, ok := be.Left.(*sqlx.ColRefExpr); ok {
				if le, ok := be.Right.(*sqlx.LiteralExpr); ok && !le.Val.IsNull() {
					if ci, ok := tm.ColumnIndex(cr.Col); ok {
						for _, im := range tm.Indexes {
							if im.ColIdx == ci {
								coerced, cerr := sqlx.CoerceToColType(le.Val, tm.Columns[ci].Type)
								if cerr == nil {
									pref := encodeIndexPrefix(coerced)
									hi := append(append([]byte(nil), pref...), 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
									m.mu.Lock()
									if idb, err := m.openIndexBPT(im); err == nil {
										if hits, serr := idb.Scan(pref, hi); serr == nil {
											usedIdx = true
											visRows = m.getVisibleTableRowsLocked(tm, tx)
											m.mu.Unlock()
											hitSet := mapx.New[uint64, bool](u64Hash, u64Eq)
											for _, h := range hits {
												hitSet.Put(bytesU64(h.Value), true)
											}
											// Match MVCC visible rows that are either in index, created by self tx,
											// or deleted/updated by a newer commit after tx.Snap.ReadTS (where current index reflects newer state).
											for _, vr := range visRows {
												if hitSet.Has(vr.rowID) || vr.createdBySelf || vr.delAfterSnap {
													v, err := m.evalSimpleExpr(st.Where, schema, vr.row)
													if err == nil && sqlx.ValueToTri(v) == sqlx.TriTrue {
														candidateRows = append(candidateRows, vr.row)
													}
												}
											}
										} else {
											m.mu.Unlock()
										}
									} else {
										m.mu.Unlock()
									}
								}
								break
							}
						}
					}
				}
			}
		}
	}

	if !usedIdx {
		visRows = m.getVisibleTableRows(tm, tx)
		for _, vr := range visRows {
			if st.Where != nil {
				v, err := m.evalSimpleExpr(st.Where, schema, vr.row)
				if err != nil {
					return sqlx.QueryResult{}, err
				}
				if sqlx.ValueToTri(v) != sqlx.TriTrue {
					continue
				}
			}
			candidateRows = append(candidateRows, vr.row)
		}
	}

	// Handle aggregate functions like SUM(...), COUNT(*)
	hasAgg := len(st.GroupBy) > 0
	if !hasAgg {
		for _, it := range st.Items {
			if ce, ok := it.Expr.(*sqlx.CallExpr); ok {
				switch ce.Name {
				case "COUNT", "SUM", "AVG", "MIN", "MAX":
					hasAgg = true
				}
			}
		}
	}

	var outCols []string
	var outRows []sqlx.Row
	if hasAgg {
		// Group by GroupBy expressions
		type grp struct {
			sample sqlx.Row
			rows   []sqlx.Row
		}
		gmap := mapx.NewStringMap[*grp]()
		var glist []*grp
		for _, r := range candidateRows {
			var kb strings.Builder
			for _, ge := range st.GroupBy {
				gv, err := m.evalSimpleExpr(ge, schema, r)
				if err != nil {
					return sqlx.QueryResult{}, err
				}
				kb.WriteString(sqlx.EncodeHashKey(gv))
				kb.WriteByte('|')
			}
			gk := kb.String()
			g, exists := gmap.Get(gk)
			if !exists {
				g = &grp{sample: r}
				gmap.Put(gk, g)
				glist = append(glist, g)
			}
			g.rows = append(g.rows, r)
		}
		if len(st.GroupBy) == 0 && len(glist) == 0 {
			glist = append(glist, &grp{sample: make(sqlx.Row, len(schema))})
		}
		for i, it := range st.Items {
			name := it.Alias
			if name == "" {
				if cr, ok := it.Expr.(*sqlx.ColRefExpr); ok {
					name = cr.Col
				} else if ce, ok := it.Expr.(*sqlx.CallExpr); ok {
					name = strings.ToLower(ce.Name)
				} else {
					name = "col" + coreio.FormatIntDecimal(int64(i))
				}
			}
			outCols = append(outCols, name)
		}
		for _, g := range glist {
			orow := make(sqlx.Row, len(st.Items))
			for i, it := range st.Items {
				if ce, ok := it.Expr.(*sqlx.CallExpr); ok {
					switch ce.Name {
					case "COUNT":
						if ce.Star {
							orow[i] = sqlx.IntVal(int64(len(g.rows)))
						} else {
							var cnt int64
							for _, r := range g.rows {
								v, _ := m.evalSimpleExpr(ce.Args[0], schema, r)
								if !v.IsNull() {
									cnt++
								}
							}
							orow[i] = sqlx.IntVal(cnt)
						}
					case "SUM":
						var sumI int64
						var sumF float64
						isInt := true
						cnt := 0
						for _, r := range g.rows {
							v, _ := m.evalSimpleExpr(ce.Args[0], schema, r)
							if v.IsNull() {
								continue
							}
							cnt++
							if v.Kind == sqlx.TypeInteger {
								sumI += v.I64
								sumF += float64(v.I64)
							} else {
								isInt = false
								sumF += v.AsFloat()
							}
						}
						if cnt == 0 {
							orow[i] = sqlx.NullVal()
						} else if isInt {
							orow[i] = sqlx.IntVal(sumI)
						} else {
							orow[i] = sqlx.RealVal(sumF)
						}
					default:
						orow[i] = sqlx.NullVal()
					}
				} else {
					v, err := m.evalSimpleExpr(it.Expr, schema, g.sample)
					if err != nil {
						return sqlx.QueryResult{}, err
					}
					orow[i] = v
				}
			}
			outRows = append(outRows, orow)
		}
	} else {
		var projItems []sqlx.SelectItem
		for _, it := range st.Items {
			if it.Star {
				for _, bc := range schema {
					outCols = append(outCols, bc.Name)
					projItems = append(projItems, sqlx.SelectItem{Expr: &sqlx.ColRefExpr{Table: bc.Table, Col: bc.Name}})
				}
			} else {
				name := it.Alias
				if name == "" {
					if cr, ok := it.Expr.(*sqlx.ColRefExpr); ok {
						name = cr.Col
					} else {
						name = "?col?"
					}
				}
				outCols = append(outCols, name)
				projItems = append(projItems, it)
			}
		}
		for _, r := range candidateRows {
			orow := make(sqlx.Row, len(projItems))
			for i, pi := range projItems {
				v, err := m.evalSimpleExpr(pi.Expr, schema, r)
				if err != nil {
					return sqlx.QueryResult{}, err
				}
				orow[i] = v
			}
			outRows = append(outRows, orow)
		}
	}

	if len(st.OrderBy) > 0 {
		sortx.SortStable(outRows, func(a, b sqlx.Row) int {
			for _, ob := range st.OrderBy {
				if cr, ok := ob.Expr.(*sqlx.ColRefExpr); ok {
					idx := -1
					for ci, cn := range outCols {
						if strings.EqualFold(cn, cr.Col) {
							idx = ci
							break
						}
					}
					if idx >= 0 {
						if c, ok := sqlx.CompareValues(a[idx], b[idx]); ok && c != 0 {
							if ob.Desc {
								return -c
							}
							return c
						}
					}
				}
			}
			return 0
		})
	}
	if st.HasLimit && int64(len(outRows)) > st.Limit {
		outRows = outRows[:st.Limit]
	}

	return sqlx.QueryResult{IsQuery: true, Columns: outCols, Rows: outRows}, nil
}

// Close aborts active uncommitted transactions, syncs WAL & catalog, and closes all handles.
func (m *TxManager) Close() error {
	m.mu.Lock()
	var active []*Transaction
	m.activeTxs.ForEach(func(_ uint64, t *Transaction) {
		active = append(active, t)
	})
	m.mu.Unlock()
	for _, t := range active {
		_ = m.Rollback(t)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	if m.walFile != nil {
		_ = m.walFile.Sync()
		if e := m.walFile.Close(); e != nil {
			err = e
		}
		m.walFile = nil
	}
	if e := m.cat.Close(); e != nil && err == nil {
		err = e
	}
	return err
}

// ---------- TCP RESP2 Server ----------

// Server wraps TxManager behind a concurrent multi-client RESP2 TCP server.
type Server struct {
	txm       *TxManager
	ln        net.Listener
	closing   atomic.Bool
	wg        sync.WaitGroup
	connMu    sync.Mutex
	conns     []net.Conn
	closeOnce sync.Once
}

func NewServer(txm *TxManager) *Server {
	return &Server{txm: txm}
}

func (s *Server) Serve(ln net.Listener) error {
	s.ln = ln
	for {
		c, err := ln.Accept()
		if err != nil {
			if s.closing.Load() {
				return nil
			}
			return err
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		s.connMu.Lock()
		s.conns = append(s.conns, c)
		s.connMu.Unlock()
		s.wg.Add(1)
		go s.serveConn(c)
	}
}

func (s *Server) Shutdown(grace time.Duration) {
	s.closeOnce.Do(func() {
		s.closing.Store(true)
		if s.ln != nil {
			_ = s.ln.Close()
		}
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(grace):
			s.connMu.Lock()
			for _, c := range s.conns {
				_ = c.Close()
			}
			s.connMu.Unlock()
			<-done
		}
		_ = s.txm.Close()
	})
}

func (s *Server) untrackConn(c net.Conn) {
	s.connMu.Lock()
	for i, ac := range s.conns {
		if ac == c {
			last := len(s.conns) - 1
			s.conns[i] = s.conns[last]
			s.conns[last] = nil
			s.conns = s.conns[:last]
			break
		}
	}
	s.connMu.Unlock()
}

func (s *Server) serveConn(c net.Conn) {
	defer s.wg.Done()
	var sessTx *Transaction
	defer func() {
		if sessTx != nil && sessTx.Active {
			_ = s.txm.Rollback(sessTx)
		}
		s.untrackConn(c)
		_ = c.Close()
	}()

	var buf []byte
	tmp := make([]byte, 32*1024)
	for {
		for {
			val, complete, err := respx.DecodeRESP(&buf)
			if err != nil {
				_, _ = c.Write(respx.EncodeRESP(respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}))
				return
			}
			if !complete {
				break
			}
			if val.Kind != respx.KindArray || len(val.Arr) == 0 {
				_, _ = c.Write(respx.EncodeRESP(respx.Value{Kind: respx.KindError, Str: "ERR expected array command"}))
				continue
			}
			rep := s.handleCommand(&sessTx, val.Arr)
			if _, werr := c.Write(respx.EncodeRESP(rep)); werr != nil {
				return
			}
		}
		n, rerr := c.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if rerr != nil {
			if rerr != io.EOF {
				return
			}
			return
		}
	}
}

func (s *Server) handleCommand(sessTx **Transaction, args []respx.Value) respx.Value {
	cmd := strings.ToUpper(string(args[0].Bytes))
	switch cmd {
	case "PING":
		return respx.Value{Kind: respx.KindSimpleString, Str: "PONG"}
	case "BEGIN":
		if *sessTx != nil && (*sessTx).Active {
			return respx.Value{Kind: respx.KindError, Str: "ERR transaction already active"}
		}
		tx, err := s.txm.Begin()
		if err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		*sessTx = tx
		return respx.Value{Kind: respx.KindInteger, Int: int64(tx.ID)}
	case "COMMIT":
		if *sessTx == nil || !(*sessTx).Active {
			return respx.Value{Kind: respx.KindError, Str: "ERR no active transaction"}
		}
		tx := *sessTx
		*sessTx = nil
		if err := s.txm.Commit(tx); err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}
	case "ROLLBACK":
		if len(args) >= 3 && strings.ToUpper(string(args[1].Bytes)) == "TO" {
			if *sessTx == nil || !(*sessTx).Active {
				return respx.Value{Kind: respx.KindError, Str: "ERR no active transaction"}
			}
			spName := string(args[2].Bytes)
			if err := s.txm.RollbackTo(*sessTx, spName); err != nil {
				return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
			}
			return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}
		}
		if *sessTx != nil && (*sessTx).Active {
			_ = s.txm.Rollback(*sessTx)
			*sessTx = nil
		}
		return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}
	case "SAVEPOINT":
		if len(args) < 2 {
			return respx.Value{Kind: respx.KindError, Str: "ERR SAVEPOINT requires name"}
		}
		if *sessTx == nil || !(*sessTx).Active {
			return respx.Value{Kind: respx.KindError, Str: "ERR no active transaction"}
		}
		if err := s.txm.Savepoint(*sessTx, string(args[1].Bytes)); err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}
	case "VACUUM":
		cnt := s.txm.Vacuum()
		return respx.Value{Kind: respx.KindInteger, Int: cnt}
	case "SQL":
		if len(args) < 2 {
			return respx.Value{Kind: respx.KindError, Str: "ERR SQL requires statement"}
		}
		stmt := string(args[1].Bytes)
		var activeTx *Transaction
		if *sessTx != nil && (*sessTx).Active {
			activeTx = *sessTx
		}
		qr, err := s.txm.ExecSQL(activeTx, stmt)
		if err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		if !qr.IsQuery {
			if qr.Affected > 0 {
				return respx.Value{Kind: respx.KindInteger, Int: qr.Affected}
			}
			return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}
		}
		// Return RESP array: [columns_json, row_0_json, ...]
		arr := make([]respx.Value, 1+len(qr.Rows))
		colVals := make([]*jsonx.Value, len(qr.Columns))
		for i, c := range qr.Columns {
			colVals[i] = jsonx.StringVal(c)
		}
		colJSON, _ := jsonx.EncodeCompact(jsonx.ArrayVal(colVals))
		arr[0] = respx.Value{Kind: respx.KindBulkString, Bytes: colJSON}
		for i, r := range qr.Rows {
			rv := make([]*jsonx.Value, len(r))
			for j, v := range r {
				rv[j] = v.ToJSONValue()
			}
			rJSON, _ := jsonx.EncodeCompact(jsonx.ArrayVal(rv))
			arr[1+i] = respx.Value{Kind: respx.KindBulkString, Bytes: rJSON}
		}
		return respx.Value{Kind: respx.KindArray, Arr: arr}
	default:
		return respx.Value{Kind: respx.KindError, Str: "ERR unknown command: " + cmd}
	}
}
