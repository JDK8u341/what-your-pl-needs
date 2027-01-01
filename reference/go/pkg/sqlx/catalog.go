package sqlx

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bptreex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

type IndexMeta struct {
	Name     string
	Table    string
	Column   string
	ColIdx   int
	Unique   bool
	FileName string
}

type TableMeta struct {
	Name      string
	Columns   []ColumnDef
	PKIndex   int // -1 if no primary key
	NextRowID uint64
	FileName  string
	Indexes   []*IndexMeta
	colMap    *mapx.Map[string, int]
}

func (tm *TableMeta) ColumnIndex(name string) (int, bool) {
	return tm.colMap.Get(strings.ToLower(name))
}

// Catalog manages persistent relational schemas, B+Tree table files, and B+Tree secondary indexes.
type Catalog struct {
	dir        string
	tables     *mapx.Map[string, *TableMeta]
	indexes    *mapx.Map[string, *IndexMeta]
	tableTrees *mapx.Map[string, *bptreex.DB]
	indexTrees *mapx.Map[string, *bptreex.DB]
	poolPages  int
}

// OpenCatalog opens or creates a SQL database directory backed by #71 bptreex.
func OpenCatalog(dir string) (*Catalog, error) {
	if dir == "" {
		return nil, errors.New("sqlx: empty db dir")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	c := &Catalog{
		dir:        dir,
		tables:     mapx.NewStringMap[*TableMeta](),
		indexes:    mapx.NewStringMap[*IndexMeta](),
		tableTrees: mapx.NewStringMap[*bptreex.DB](),
		indexTrees: mapx.NewStringMap[*bptreex.DB](),
		poolPages:  256,
	}
	catPath := filepath.Join(dir, "catalog.json")
	if raw, err := os.ReadFile(catPath); err == nil {
		if err := c.loadJSON(raw); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, nil
}

func (c *Catalog) loadJSON(raw []byte) error {
	v, err := jsonx.Parse(raw, 32)
	if err != nil || v.Kind != jsonx.KindObject {
		return errors.New("sqlx: corrupt catalog.json")
	}
	tv, ok := v.ObjGet("tables")
	if !ok || tv.Kind != jsonx.KindArray {
		return nil
	}
	for _, item := range tv.Arr {
		if item.Kind != jsonx.KindObject {
			continue
		}
		nv, _ := item.ObjGet("name")
		fv, _ := item.ObjGet("file")
		nridv, _ := item.ObjGet("next_rowid")
		pkv, _ := item.ObjGet("pk_index")
		cv, _ := item.ObjGet("columns")
		if nv == nil || fv == nil || cv == nil {
			continue
		}
		nrid, _ := coreio.ParseUint64(nridv.NumRaw)
		pkIdx, _ := coreio.ParseInt64(pkv.NumRaw)

		tm := &TableMeta{
			Name:      nv.Str,
			FileName:  fv.Str,
			NextRowID: nrid,
			PKIndex:   int(pkIdx),
			colMap:    mapx.NewStringMap[int](),
		}
		for ci, colObj := range cv.Arr {
			cn, _ := colObj.ObjGet("name")
			ct, _ := colObj.ObjGet("type")
			cpk, _ := colObj.ObjGet("pk")
			cnn, _ := colObj.ObjGet("not_null")
			parsedT, _ := ParseColType(ct.Str)
			cd := ColumnDef{
				Name:       cn.Str,
				Type:       parsedT,
				PrimaryKey: cpk != nil && cpk.Bool,
				NotNull:    cnn != nil && cnn.Bool,
			}
			tm.Columns = append(tm.Columns, cd)
			tm.colMap.Put(strings.ToLower(cd.Name), ci)
		}
		if iv, okI := item.ObjGet("indexes"); okI && iv.Kind == jsonx.KindArray {
			for _, idxObj := range iv.Arr {
				in, _ := idxObj.ObjGet("name")
				ic, _ := idxObj.ObjGet("col")
				ici, _ := idxObj.ObjGet("col_idx")
				iu, _ := idxObj.ObjGet("unique")
				ifn, _ := idxObj.ObjGet("file")
				colIdx, _ := coreio.ParseInt64(ici.NumRaw)
				im := &IndexMeta{
					Name:     in.Str,
					Table:    tm.Name,
					Column:   ic.Str,
					ColIdx:   int(colIdx),
					Unique:   iu != nil && iu.Bool,
					FileName: ifn.Str,
				}
				tm.Indexes = append(tm.Indexes, im)
				c.indexes.Put(strings.ToLower(im.Name), im)
			}
		}
		c.tables.Put(strings.ToLower(tm.Name), tm)
	}
	return nil
}

// Save persists catalog.json atomically.
func (c *Catalog) Save() error {
	obj := jsonx.ObjectVal()
	var tblArr []*jsonx.Value
	c.tables.ForEach(func(_ string, tm *TableMeta) {
		to := jsonx.ObjectVal()
		to.ObjSet("name", jsonx.StringVal(tm.Name))
		to.ObjSet("file", jsonx.StringVal(tm.FileName))
		to.ObjSet("next_rowid", jsonx.UintVal(tm.NextRowID))
		to.ObjSet("pk_index", jsonx.IntVal(int64(tm.PKIndex)))
		var cols []*jsonx.Value
		for _, cd := range tm.Columns {
			co := jsonx.ObjectVal()
			co.ObjSet("name", jsonx.StringVal(cd.Name))
			co.ObjSet("type", jsonx.StringVal(cd.Type.String()))
			co.ObjSet("pk", jsonx.BoolVal(cd.PrimaryKey))
			co.ObjSet("not_null", jsonx.BoolVal(cd.NotNull))
			cols = append(cols, co)
		}
		to.ObjSet("columns", jsonx.ArrayVal(cols))
		var idxs []*jsonx.Value
		for _, im := range tm.Indexes {
			io := jsonx.ObjectVal()
			io.ObjSet("name", jsonx.StringVal(im.Name))
			io.ObjSet("col", jsonx.StringVal(im.Column))
			io.ObjSet("col_idx", jsonx.IntVal(int64(im.ColIdx)))
			io.ObjSet("unique", jsonx.BoolVal(im.Unique))
			io.ObjSet("file", jsonx.StringVal(im.FileName))
			idxs = append(idxs, io)
		}
		to.ObjSet("indexes", jsonx.ArrayVal(idxs))
		tblArr = append(tblArr, to)
	})
	obj.ObjSet("tables", jsonx.ArrayVal(tblArr))
	raw, err := jsonx.EncodeCompact(obj)
	if err != nil {
		return err
	}
	tmp := filepath.Join(c.dir, "catalog.json.tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(c.dir, "catalog.json"))
}

// Sync flushes all open table/index B+Trees and catalog metadata.
func (c *Catalog) Sync() error {
	var err error
	c.tableTrees.ForEach(func(_ string, db *bptreex.DB) {
		if e := db.Sync(); e != nil && err == nil {
			err = e
		}
	})
	c.indexTrees.ForEach(func(_ string, db *bptreex.DB) {
		if e := db.Sync(); e != nil && err == nil {
			err = e
		}
	})
	if e := c.Save(); e != nil && err == nil {
		err = e
	}
	return err
}

// Close flushes and closes all open B+Tree files and saves catalog.json.
func (c *Catalog) Close() error {
	var err error
	if e := c.Save(); e != nil && err == nil {
		err = e
	}
	c.tableTrees.ForEach(func(_ string, db *bptreex.DB) {
		if e := db.Close(); e != nil && err == nil {
			err = e
		}
	})
	c.indexTrees.ForEach(func(_ string, db *bptreex.DB) {
		if e := db.Close(); e != nil && err == nil {
			err = e
		}
	})
	c.tableTrees = mapx.NewStringMap[*bptreex.DB]()
	c.indexTrees = mapx.NewStringMap[*bptreex.DB]()
	return err
}

func (c *Catalog) GetTable(name string) (*TableMeta, bool) {
	return c.tables.Get(strings.ToLower(name))
}

func (c *Catalog) ForEachTable(fn func(tm *TableMeta)) {
	c.tables.ForEach(func(_ string, tm *TableMeta) {
		fn(tm)
	})
}

func (c *Catalog) GetOrOpenTableTree(tm *TableMeta) (*bptreex.DB, error) {
	return c.getTableTree(tm)
}

func (c *Catalog) GetOrOpenIndexTree(im *IndexMeta) (*bptreex.DB, error) {
	return c.getIndexTree(im)
}

func (c *Catalog) getTableTree(tm *TableMeta) (*bptreex.DB, error) {
	k := strings.ToLower(tm.Name)
	if db, ok := c.tableTrees.Get(k); ok {
		return db, nil
	}
	db, err := bptreex.Open(filepath.Join(c.dir, tm.FileName), bptreex.Options{PoolPages: c.poolPages})
	if err != nil {
		return nil, err
	}
	c.tableTrees.Put(k, db)
	return db, nil
}

func (c *Catalog) getIndexTree(im *IndexMeta) (*bptreex.DB, error) {
	k := strings.ToLower(im.Name)
	if db, ok := c.indexTrees.Get(k); ok {
		return db, nil
	}
	db, err := bptreex.Open(filepath.Join(c.dir, im.FileName), bptreex.Options{PoolPages: c.poolPages})
	if err != nil {
		return nil, err
	}
	c.indexTrees.Put(k, db)
	return db, nil
}

func encodeIndexPrefix(v Value) []byte {
	raw := EncodeSortableKey(v)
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

func encodeIndexKey(v Value, rowID uint64) []byte {
	p := encodeIndexPrefix(v)
	return append(p, u64KeyBytes(rowID)...)
}

func (c *Catalog) CreateTable(st *CreateTableStmt) error {
	key := strings.ToLower(st.Table)
	if c.tables.Has(key) {
		if st.IfNotExists {
			return nil
		}
		return errors.New("sqlx: table already exists: " + st.Table)
	}
	tm := &TableMeta{
		Name:      st.Table,
		Columns:   append([]ColumnDef(nil), st.Columns...),
		PKIndex:   -1,
		NextRowID: 1,
		FileName:  "tbl_" + key + ".bpt",
		colMap:    mapx.NewStringMap[int](),
	}
	for i, cd := range tm.Columns {
		ck := strings.ToLower(cd.Name)
		if tm.colMap.Has(ck) {
			return errors.New("sqlx: duplicate column name: " + cd.Name)
		}
		tm.colMap.Put(ck, i)
		if cd.PrimaryKey {
			if tm.PKIndex >= 0 {
				return errors.New("sqlx: multiple primary keys not supported")
			}
			tm.PKIndex = i
		}
	}
	c.tables.Put(key, tm)
	if _, err := c.getTableTree(tm); err != nil {
		return err
	}
	if tm.PKIndex >= 0 {
		pkName := "__pk_" + key
		im := &IndexMeta{
			Name:     pkName,
			Table:    tm.Name,
			Column:   tm.Columns[tm.PKIndex].Name,
			ColIdx:   tm.PKIndex,
			Unique:   true,
			FileName: "idx_" + pkName + ".bpt",
		}
		tm.Indexes = append(tm.Indexes, im)
		c.indexes.Put(pkName, im)
		if _, err := c.getIndexTree(im); err != nil {
			return err
		}
	}
	return c.Save()
}

func (c *Catalog) DropTable(st *DropTableStmt) error {
	key := strings.ToLower(st.Table)
	tm, ok := c.tables.Get(key)
	if !ok {
		if st.IfExists {
			return nil
		}
		return errors.New("sqlx: no such table: " + st.Table)
	}
	if db, ok := c.tableTrees.Delete(key); ok {
		_ = db.Close()
	}
	_ = os.Remove(filepath.Join(c.dir, tm.FileName))
	_ = os.Remove(filepath.Join(c.dir, tm.FileName+".lock"))
	for _, im := range tm.Indexes {
		ik := strings.ToLower(im.Name)
		if idb, ok := c.indexTrees.Delete(ik); ok {
			_ = idb.Close()
		}
		c.indexes.Delete(ik)
		_ = os.Remove(filepath.Join(c.dir, im.FileName))
		_ = os.Remove(filepath.Join(c.dir, im.FileName+".lock"))
	}
	c.tables.Delete(key)
	return c.Save()
}

func (c *Catalog) CreateIndex(st *CreateIndexStmt) error {
	ik := strings.ToLower(st.IndexName)
	if c.indexes.Has(ik) {
		if st.IfNotExists {
			return nil
		}
		return errors.New("sqlx: index already exists: " + st.IndexName)
	}
	tm, ok := c.GetTable(st.Table)
	if !ok {
		return errors.New("sqlx: no such table: " + st.Table)
	}
	colIdx, ok := tm.ColumnIndex(st.Column)
	if !ok {
		return errors.New("sqlx: no such column: " + st.Column)
	}
	im := &IndexMeta{
		Name:     st.IndexName,
		Table:    tm.Name,
		Column:   tm.Columns[colIdx].Name,
		ColIdx:   colIdx,
		Unique:   st.Unique,
		FileName: "idx_" + ik + ".bpt",
	}
	tdb, err := c.getTableTree(tm)
	if err != nil {
		return err
	}
	idb, err := c.getIndexTree(im)
	if err != nil {
		return err
	}

	// Backfill existing rows into the new index
	entries, err := tdb.Scan(nil, nil)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		row, err := DecodeRow(ent.Value)
		if err != nil {
			return err
		}
		rid := bytesU64(ent.Key)
		val := row[colIdx]
		if im.Unique && !val.IsNull() {
			pref := encodeIndexPrefix(val)
			hi := append(append([]byte(nil), pref...), 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
			hits, err := idb.Scan(pref, hi)
			if err != nil {
				return err
			}
			if len(hits) > 0 {
				return errors.New("sqlx: UNIQUE constraint failed while creating index")
			}
		}
		if err := idb.Put(encodeIndexKey(val, rid), ent.Key); err != nil {
			return err
		}
	}

	tm.Indexes = append(tm.Indexes, im)
	c.indexes.Put(ik, im)
	return c.Save()
}

// InsertRow validates constraints, assigns rowID, inserts into table + all secondary indexes.
func (c *Catalog) InsertRow(tm *TableMeta, row Row) (uint64, error) {
	if len(row) != len(tm.Columns) {
		return 0, errors.New("sqlx: column count mismatch")
	}
	for i, cd := range tm.Columns {
		var err error
		row[i], err = CoerceToColType(row[i], cd.Type)
		if err != nil {
			return 0, err
		}
		if cd.NotNull && row[i].IsNull() {
			return 0, errors.New("sqlx: NOT NULL constraint failed: " + tm.Name + "." + cd.Name)
		}
	}
	for _, im := range tm.Indexes {
		if !im.Unique {
			continue
		}
		val := row[im.ColIdx]
		if val.IsNull() {
			continue
		}
		idb, err := c.getIndexTree(im)
		if err != nil {
			return 0, err
		}
		pref := encodeIndexPrefix(val)
		hi := append(append([]byte(nil), pref...), 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
		hits, err := idb.Scan(pref, hi)
		if err != nil {
			return 0, err
		}
		if len(hits) > 0 {
			return 0, errors.New("sqlx: UNIQUE/PRIMARY KEY constraint failed: " + tm.Name + "." + im.Column)
		}
	}
	rid := tm.NextRowID
	tm.NextRowID++
	tdb, err := c.getTableTree(tm)
	if err != nil {
		return 0, err
	}
	rk := u64KeyBytes(rid)
	if err := tdb.Put(rk, EncodeRow(row)); err != nil {
		return 0, err
	}
	for _, im := range tm.Indexes {
		idb, err := c.getIndexTree(im)
		if err != nil {
			return 0, err
		}
		if err := idb.Put(encodeIndexKey(row[im.ColIdx], rid), rk); err != nil {
			return 0, err
		}
	}
	return rid, nil
}

func (c *Catalog) UpdateRow(tm *TableMeta, rid uint64, oldRow, newRow Row) error {
	for i, cd := range tm.Columns {
		var err error
		newRow[i], err = CoerceToColType(newRow[i], cd.Type)
		if err != nil {
			return err
		}
		if cd.NotNull && newRow[i].IsNull() {
			return errors.New("sqlx: NOT NULL constraint failed: " + tm.Name + "." + cd.Name)
		}
	}
	for _, im := range tm.Indexes {
		if !im.Unique || newRow[im.ColIdx].IsNull() {
			continue
		}
		oldK := encodeIndexKey(oldRow[im.ColIdx], rid)
		newK := encodeIndexKey(newRow[im.ColIdx], rid)
		if bytes.Equal(oldK, newK) {
			continue
		}
		idb, err := c.getIndexTree(im)
		if err != nil {
			return err
		}
		pref := encodeIndexPrefix(newRow[im.ColIdx])
		hi := append(append([]byte(nil), pref...), 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
		hits, err := idb.Scan(pref, hi)
		if err != nil {
			return err
		}
		for _, h := range hits {
			if bytesU64(h.Value) != rid {
				return errors.New("sqlx: UNIQUE/PRIMARY KEY constraint failed: " + tm.Name + "." + im.Column)
			}
		}
	}
	tdb, err := c.getTableTree(tm)
	if err != nil {
		return err
	}
	rk := u64KeyBytes(rid)
	if err := tdb.Put(rk, EncodeRow(newRow)); err != nil {
		return err
	}
	for _, im := range tm.Indexes {
		oldK := encodeIndexKey(oldRow[im.ColIdx], rid)
		newK := encodeIndexKey(newRow[im.ColIdx], rid)
		if bytes.Equal(oldK, newK) {
			continue
		}
		idb, err := c.getIndexTree(im)
		if err != nil {
			return err
		}
		_ = idb.Delete(oldK)
		if err := idb.Put(newK, rk); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) DeleteRow(tm *TableMeta, rid uint64, oldRow Row) error {
	tdb, err := c.getTableTree(tm)
	if err != nil {
		return err
	}
	rk := u64KeyBytes(rid)
	if err := tdb.Delete(rk); err != nil {
		return err
	}
	for _, im := range tm.Indexes {
		idb, err := c.getIndexTree(im)
		if err != nil {
			return err
		}
		_ = idb.Delete(encodeIndexKey(oldRow[im.ColIdx], rid))
	}
	return nil
}
