package bm25x

import (
	"bufio"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jpathx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

func init() {
	_ = jpathx.DiagError{}
	_ = regexx.Regex{}
	_ = numx.OnlineStats{}
}

// Token holds a normalized term and its 0-based position in a document.
type Token struct {
	Term string
	Pos  uint32
}

func isWordScalar(r uint32) bool {
	if r <= 0x7F {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	ru := rune(r)
	return unicode.IsLetter(ru) || unicode.IsDigit(ru)
}

// Tokenize splits UTF-8 text into normalized lowercase tokens with 0-based positions.
func Tokenize(text string) []string {
	b := []byte(text)
	var tokens []string
	var cur []byte
	pos := 0
	for pos < len(b) {
		r, w, _ := utf8x.DecodeNext(b[pos:])
		if w == 0 {
			break
		}
		if isWordScalar(r) {
			if r >= 'A' && r <= 'Z' {
				cur = append(cur, byte(r-'A'+'a'))
			} else {
				cur = append(cur, b[pos:pos+w]...)
			}
		} else if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			cur = cur[:0]
		}
		pos += w
	}
	if len(cur) > 0 {
		tokens = append(tokens, string(cur))
	}
	return tokens
}

// IndexSummary summarizes a completed index build.
type IndexSummary struct {
	Docs                    int    `json:"docs"`
	Terms                   int    `json:"terms"`
	CompressedPostingsBytes uint64 `json:"compressed_postings_bytes"`
	RawDocIDBytes           uint64 `json:"raw_docid_bytes"`
}

// Hit represents a single ranked search result.
type Hit struct {
	DocID uint32  `json:"doc_id"`
	Score float64 `json:"score"`
}

// SearchResult holds total hit count and ranked top-K hits.
type SearchResult struct {
	TotalHits int   `json:"total_hits"`
	Hits      []Hit `json:"hits"`
}

type rawPosting struct {
	docID uint32
	pos   []uint32
}

type skipEntry struct {
	maxDocID uint32
	blockOff uint64
	blockLen uint32
	posOff   uint64
	posLen   uint32
}

type dictEntry struct {
	term        string
	df          uint32
	postingsOff uint64
	postingsLen uint32
	skipOff     uint64
	skipCount   uint32
}

type docEntry struct {
	docID  uint32
	docLen uint32
}

func writeLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func readLE32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func writeLE64(b []byte, v uint64) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	b[4] = byte(v >> 32)
	b[5] = byte(v >> 40)
	b[6] = byte(v >> 48)
	b[7] = byte(v >> 56)
}

func readLE64(b []byte) uint64 {
	return uint64(b[0]) | (uint64(b[1]) << 8) | (uint64(b[2]) << 16) | (uint64(b[3]) << 24) |
		(uint64(b[4]) << 32) | (uint64(b[5]) << 40) | (uint64(b[6]) << 48) | (uint64(b[7]) << 56)
}

// IndexWriter builds an on-disk inverted index from a JSONL document stream.
type IndexWriter struct {
	skipStride int
	postings   *mapx.Map[string, []rawPosting]
	docs       []docEntry
	seenDocs   *mapx.Map[uint32, bool]
	totalLen   uint64
}

func u32Hash(k uint32) uint64 {
	x := uint64(k) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}

func u32Eq(a, b uint32) bool { return a == b }

// NewIndexWriter creates an IndexWriter with the specified skip-block stride (default 128).
func NewIndexWriter(skipStride int) *IndexWriter {
	if skipStride <= 0 {
		skipStride = 128
	}
	return &IndexWriter{
		skipStride: skipStride,
		postings:   mapx.NewStringMap[[]rawPosting](),
		seenDocs:   mapx.New[uint32, bool](u32Hash, u32Eq),
	}
}

// AddDocument tokenizes and indexes a single document.
func (w *IndexWriter) AddDocument(docID uint32, text string) error {
	if !utf8x.Validate([]byte(text)) {
		return errors.New("bm25x: document text is not valid UTF-8")
	}
	if w.seenDocs.Has(docID) {
		return errors.New("bm25x: duplicate doc_id")
	}
	w.seenDocs.Put(docID, true)
	toks := Tokenize(text)
	w.docs = append(w.docs, docEntry{docID: docID, docLen: uint32(len(toks))})
	w.totalLen += uint64(len(toks))

	perDoc := mapx.NewStringMap[[]uint32]()
	for i, t := range toks {
		ps, _ := perDoc.Get(t)
		ps = append(ps, uint32(i))
		perDoc.Put(t, ps)
	}
	perDoc.ForEach(func(term string, positions []uint32) {
		list, _ := w.postings.Get(term)
		list = append(list, rawPosting{docID: docID, pos: positions})
		w.postings.Put(term, list)
	})
	return nil
}

// IndexJSONL streams JSONL lines from r into the IndexWriter.
func (w *IndexWriter) IndexJSONL(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		raw := []byte(line)
		v, err := jsonx.Parse(raw, 64)
		if err != nil || v.Kind != jsonx.KindObject {
			return errors.New("bm25x: invalid JSONL document object")
		}
		idVal, ok1 := v.ObjGet("id")
		txtVal, ok2 := v.ObjGet("text")
		if !ok1 || idVal.Kind != jsonx.KindNumber || !ok2 || txtVal.Kind != jsonx.KindString {
			return errors.New("bm25x: document requires numeric 'id' and string 'text'")
		}
		idNum, okID := coreio.ParseUint64(idVal.NumRaw)
		if !okID || idNum > 0xFFFFFFFF {
			return errors.New("bm25x: invalid uint32 doc id")
		}
		if err := w.AddDocument(uint32(idNum), txtVal.Str); err != nil {
			return err
		}
	}
	return sc.Err()
}

// WriteToDir flushes postings.bin, dict.bin, docs.bin, and meta.json to dir.
func (w *IndexWriter) WriteToDir(dir string) (IndexSummary, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return IndexSummary{}, err
	}

	sortx.SortStable(w.docs, func(a, b docEntry) int {
		if a.docID < b.docID {
			return -1
		}
		if a.docID > b.docID {
			return 1
		}
		return 0
	})

	// Write docs.bin: [count:u32] + [(docID:u32, docLen:u32)...]
	docsBuf := make([]byte, 4+len(w.docs)*8)
	writeLE32(docsBuf[0:4], uint32(len(w.docs)))
	for i, d := range w.docs {
		off := 4 + i*8
		writeLE32(docsBuf[off:off+4], d.docID)
		writeLE32(docsBuf[off+4:off+8], d.docLen)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs.bin"), docsBuf, 0o644); err != nil {
		return IndexSummary{}, err
	}

	terms := make([]string, 0, w.postings.Len())
	w.postings.ForEach(func(t string, _ []rawPosting) {
		terms = append(terms, t)
	})
	sortx.SortStable(terms, coreio.CompareStrings)

	pf, err := os.OpenFile(filepath.Join(dir, "postings.bin"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return IndexSummary{}, err
	}
	defer pf.Close()
	pbw := coreio.NewBufWriter(pf)

	posFile, err := os.OpenFile(filepath.Join(dir, "positions.bin"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return IndexSummary{}, err
	}
	defer posFile.Close()
	posbw := coreio.NewBufWriter(posFile)

	var dictEntries []dictEntry
	var postingsOff uint64
	var positionsOff uint64
	var compPostBytes uint64
	var rawDocIDBytes uint64

	var blkBuf []byte
	var posBlkBuf []byte
	var skipBuf []byte

	for _, term := range terms {
		list, _ := w.postings.Get(term)
		sortx.SortStable(list, func(a, b rawPosting) int {
			if a.docID < b.docID {
				return -1
			}
			if a.docID > b.docID {
				return 1
			}
			return 0
		})
		rawDocIDBytes += uint64(len(list)) * 4

		termPostStart := postingsOff
		var skips []skipEntry

		for start := 0; start < len(list); start += w.skipStride {
			end := start + w.skipStride
			if end > len(list) {
				end = len(list)
			}
			blkBuf = blkBuf[:0]
			posBlkBuf = posBlkBuf[:0]
			blkBuf = bitpackx.EncodeULEB128(blkBuf, uint64(end-start))
			var prevDoc uint32
			for i := start; i < end; i++ {
				rp := list[i]
				deltaDoc := rp.docID - prevDoc
				prevDoc = rp.docID
				tf := len(rp.pos)
				if tf == 1 {
					blkBuf = bitpackx.EncodeULEB128(blkBuf, uint64(deltaDoc)<<1)
				} else {
					blkBuf = bitpackx.EncodeULEB128(blkBuf, (uint64(deltaDoc)<<1)|1)
					blkBuf = bitpackx.EncodeULEB128(blkBuf, uint64(tf))
				}
				var prevPos uint32
				for _, p := range rp.pos {
					posBlkBuf = bitpackx.EncodeULEB128(posBlkBuf, uint64(p-prevPos))
					prevPos = p
				}
			}
			if err := pbw.WriteBytes(blkBuf); err != nil {
				return IndexSummary{}, err
			}
			if err := posbw.WriteBytes(posBlkBuf); err != nil {
				return IndexSummary{}, err
			}
			skips = append(skips, skipEntry{
				maxDocID: list[end-1].docID,
				blockOff: postingsOff,
				blockLen: uint32(len(blkBuf)),
				posOff:   positionsOff,
				posLen:   uint32(len(posBlkBuf)),
			})
			postingsOff += uint64(len(blkBuf))
			positionsOff += uint64(len(posBlkBuf))
			compPostBytes += uint64(len(blkBuf))
		}
		termPostLen := uint32(postingsOff - termPostStart)

		skipOff := postingsOff
		skipBuf = skipBuf[:0]
		for _, sk := range skips {
			var se [28]byte
			writeLE32(se[0:4], sk.maxDocID)
			writeLE64(se[4:12], sk.blockOff)
			writeLE32(se[12:16], sk.blockLen)
			writeLE64(se[16:24], sk.posOff)
			writeLE32(se[24:28], sk.posLen)
			skipBuf = append(skipBuf, se[:]...)
		}
		if len(skipBuf) > 0 {
			if err := pbw.WriteBytes(skipBuf); err != nil {
				return IndexSummary{}, err
			}
			postingsOff += uint64(len(skipBuf))
		}

		dictEntries = append(dictEntries, dictEntry{
			term:        term,
			df:          uint32(len(list)),
			postingsOff: termPostStart,
			postingsLen: termPostLen,
			skipOff:     skipOff,
			skipCount:   uint32(len(skips)),
		})
	}
	if err := pbw.Flush(); err != nil {
		return IndexSummary{}, err
	}
	if err := posbw.Flush(); err != nil {
		return IndexSummary{}, err
	}

	// Write dict.bin
	dfFile, err := os.OpenFile(filepath.Join(dir, "dict.bin"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return IndexSummary{}, err
	}
	defer dfFile.Close()
	dbw := coreio.NewBufWriter(dfFile)
	var hdr [4]byte
	writeLE32(hdr[:], uint32(len(dictEntries)))
	if err := dbw.WriteBytes(hdr[:]); err != nil {
		return IndexSummary{}, err
	}
	for _, de := range dictEntries {
		var recHdr [4]byte
		writeLE32(recHdr[:], uint32(len(de.term)))
		if err := dbw.WriteBytes(recHdr[:]); err != nil {
			return IndexSummary{}, err
		}
		if err := dbw.WriteString(de.term); err != nil {
			return IndexSummary{}, err
		}
		var meta [28]byte
		writeLE32(meta[0:4], de.df)
		writeLE64(meta[4:12], de.postingsOff)
		writeLE32(meta[12:16], de.postingsLen)
		writeLE64(meta[16:24], de.skipOff)
		writeLE32(meta[24:28], de.skipCount)
		if err := dbw.WriteBytes(meta[:]); err != nil {
			return IndexSummary{}, err
		}
	}
	if err := dbw.Flush(); err != nil {
		return IndexSummary{}, err
	}

	avgdl := 0.0
	if len(w.docs) > 0 {
		avgdl = float64(w.totalLen) / float64(len(w.docs))
	}
	metaObj := jsonx.ObjectVal()
	metaObj.ObjSet("docs", jsonx.IntVal(int64(len(w.docs))))
	metaObj.ObjSet("terms", jsonx.IntVal(int64(len(dictEntries))))
	metaObj.ObjSet("avgdl", jsonx.FloatVal(avgdl))
	metaObj.ObjSet("skip_stride", jsonx.IntVal(int64(w.skipStride)))
	metaObj.ObjSet("compressed_postings_bytes", jsonx.UintVal(compPostBytes))
	metaObj.ObjSet("raw_docid_bytes", jsonx.UintVal(rawDocIDBytes))
	metaBytes, _ := jsonx.EncodeCompact(metaObj)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), metaBytes, 0o644); err != nil {
		return IndexSummary{}, err
	}

	return IndexSummary{
		Docs:                    len(w.docs),
		Terms:                   len(dictEntries),
		CompressedPostingsBytes: compPostBytes,
		RawDocIDBytes:           rawDocIDBytes,
	}, nil
}

// ---------- IndexReader & Skip-Pointer PostingCursor ----------

// Posting represents one decoded posting entry in a block.
type Posting struct {
	DocID uint32
	TF    uint32
	Pos   []uint32
}

// IndexReader opens a persisted inverted index and evaluates BM25 / boolean / phrase / NEAR queries.
type IndexReader struct {
	dir           string
	postingsFile  *os.File
	positionsFile *os.File
	dict          *mapx.Map[string, dictEntry]
	docs          []docEntry
	docLenMap     *mapx.Map[uint32, uint32]
	totalDocs     int
	avgdl         float64
	BlocksDecoded uint64
}

// OpenIndex opens an index directory created by IndexWriter.
func OpenIndex(dir string) (*IndexReader, error) {
	metaRaw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, err
	}
	mv, err := jsonx.Parse(metaRaw, 16)
	if err != nil || mv.Kind != jsonx.KindObject {
		return nil, errors.New("bm25x: corrupt meta.json")
	}
	var avgdl float64
	if av, ok := mv.ObjGet("avgdl"); ok && av.Kind == jsonx.KindNumber {
		if f, err := strconv.ParseFloat(av.NumRaw, 64); err == nil {
			avgdl = f
		}
	}

	docsRaw, err := os.ReadFile(filepath.Join(dir, "docs.bin"))
	if err != nil || len(docsRaw) < 4 {
		return nil, errors.New("bm25x: missing or corrupt docs.bin")
	}
	docCnt := int(readLE32(docsRaw[0:4]))
	if len(docsRaw) != 4+docCnt*8 {
		return nil, errors.New("bm25x: corrupt docs.bin size")
	}
	docs := make([]docEntry, docCnt)
	docLenMap := mapx.New[uint32, uint32](u32Hash, u32Eq)
	for i := 0; i < docCnt; i++ {
		off := 4 + i*8
		did := readLE32(docsRaw[off : off+4])
		dl := readLE32(docsRaw[off+4 : off+8])
		docs[i] = docEntry{docID: did, docLen: dl}
		docLenMap.Put(did, dl)
	}

	dictRaw, err := os.ReadFile(filepath.Join(dir, "dict.bin"))
	if err != nil || len(dictRaw) < 4 {
		return nil, errors.New("bm25x: missing or corrupt dict.bin")
	}
	termCnt := int(readLE32(dictRaw[0:4]))
	dict := mapx.NewStringMapCap[dictEntry](termCnt)
	pos := 4
	for i := 0; i < termCnt; i++ {
		if pos+4 > len(dictRaw) {
			return nil, errors.New("bm25x: truncated dict.bin")
		}
		tlen := int(readLE32(dictRaw[pos : pos+4]))
		pos += 4
		if pos+tlen+28 > len(dictRaw) {
			return nil, errors.New("bm25x: truncated dict.bin entry")
		}
		term := string(dictRaw[pos : pos+tlen])
		pos += tlen
		de := dictEntry{
			term:        term,
			df:          readLE32(dictRaw[pos : pos+4]),
			postingsOff: readLE64(dictRaw[pos+4 : pos+12]),
			postingsLen: readLE32(dictRaw[pos+12 : pos+16]),
			skipOff:     readLE64(dictRaw[pos+16 : pos+24]),
			skipCount:   readLE32(dictRaw[pos+24 : pos+28]),
		}
		pos += 28
		dict.Put(term, de)
	}

	pf, err := os.Open(filepath.Join(dir, "postings.bin"))
	if err != nil {
		return nil, err
	}
	posf, err := os.Open(filepath.Join(dir, "positions.bin"))
	if err != nil {
		_ = pf.Close()
		return nil, err
	}

	return &IndexReader{
		dir:           dir,
		postingsFile:  pf,
		positionsFile: posf,
		dict:          dict,
		docs:          docs,
		docLenMap:     docLenMap,
		totalDocs:     docCnt,
		avgdl:         avgdl,
	}, nil
}

// Close closes the open postings and positions file handles.
func (r *IndexReader) Close() error {
	var err error
	if r.postingsFile != nil {
		if e := r.postingsFile.Close(); e != nil && err == nil {
			err = e
		}
		r.postingsFile = nil
	}
	if r.positionsFile != nil {
		if e := r.positionsFile.Close(); e != nil && err == nil {
			err = e
		}
		r.positionsFile = nil
	}
	return err
}

// PostingCursor iterates a term's posting list decoding only 1 skip block at a time.
type PostingCursor struct {
	reader    *IndexReader
	withPos   bool
	df        uint32
	skips     []skipEntry
	blockIdx  int
	buf       []Posting
	curInBlk  int
	eof       bool
}

func (r *IndexReader) openCursor(term string) (*PostingCursor, error) {
	return r.openCursorMode(term, false)
}

func (r *IndexReader) openCursorMode(term string, withPos bool) (*PostingCursor, error) {
	de, ok := r.dict.Get(term)
	if !ok || de.skipCount == 0 {
		return &PostingCursor{reader: r, withPos: withPos, eof: true}, nil
	}
	skRaw := make([]byte, int(de.skipCount)*28)
	if _, err := r.postingsFile.ReadAt(skRaw, int64(de.skipOff)); err != nil {
		return nil, err
	}
	skips := make([]skipEntry, de.skipCount)
	for i := 0; i < int(de.skipCount); i++ {
		off := i * 28
		skips[i] = skipEntry{
			maxDocID: readLE32(skRaw[off : off+4]),
			blockOff: readLE64(skRaw[off+4 : off+12]),
			blockLen: readLE32(skRaw[off+12 : off+16]),
			posOff:   readLE64(skRaw[off+16 : off+24]),
			posLen:   readLE32(skRaw[off+24 : off+28]),
		}
	}
	c := &PostingCursor{
		reader:   r,
		withPos:  withPos,
		df:       de.df,
		skips:    skips,
		blockIdx: -1,
	}
	return c, nil
}

func (c *PostingCursor) decodeBlock(idx int) error {
	if idx >= len(c.skips) {
		c.eof = true
		c.buf = nil
		return nil
	}
	c.blockIdx = idx
	c.curInBlk = 0
	sk := c.skips[idx]
	raw := make([]byte, sk.blockLen)
	if _, err := c.reader.postingsFile.ReadAt(raw, int64(sk.blockOff)); err != nil {
		return err
	}
	c.reader.BlocksDecoded++

	var posRaw []byte
	var posOffset int
	if c.withPos && sk.posLen > 0 {
		posRaw = make([]byte, sk.posLen)
		if _, err := c.reader.positionsFile.ReadAt(posRaw, int64(sk.posOff)); err != nil {
			return err
		}
	}

	pos := 0
	cnt64, pos, err := bitpackx.DecodeULEB64(raw, pos)
	if err != nil {
		return err
	}
	buf := make([]Posting, 0, int(cnt64))
	var prevDoc uint32
	for i := 0; i < int(cnt64); i++ {
		packed, p1, err := bitpackx.DecodeULEB64(raw, pos)
		if err != nil {
			return err
		}
		pos = p1
		deltaDoc := uint32(packed >> 1)
		tf := uint64(1)
		if (packed & 1) != 0 {
			var p2 int
			tf, p2, err = bitpackx.DecodeULEB64(raw, pos)
			if err != nil {
				return err
			}
			pos = p2
		}
		prevDoc += deltaDoc
		var positions []uint32
		if c.withPos {
			positions = make([]uint32, int(tf))
			var prevP uint32
			for j := 0; j < int(tf); j++ {
				dp, pj, err := bitpackx.DecodeULEB64(posRaw, posOffset)
				if err != nil {
					return err
				}
				prevP += uint32(dp)
				positions[j] = prevP
				posOffset = pj
			}
		}
		buf = append(buf, Posting{DocID: prevDoc, TF: uint32(tf), Pos: positions})
	}
	c.buf = buf
	if len(buf) == 0 {
		c.eof = true
	}
	return nil
}

func (c *PostingCursor) ensureInit() error {
	if c.blockIdx < 0 && !c.eof {
		return c.decodeBlock(0)
	}
	return nil
}

func (c *PostingCursor) cur() Posting {
	if c.blockIdx < 0 {
		_ = c.ensureInit()
	}
	return c.buf[c.curInBlk]
}

func (c *PostingCursor) next() error {
	if c.eof {
		return nil
	}
	if c.blockIdx < 0 {
		if err := c.ensureInit(); err != nil {
			return err
		}
		if c.eof {
			return nil
		}
	}
	c.curInBlk++
	if c.curInBlk >= len(c.buf) {
		return c.decodeBlock(c.blockIdx + 1)
	}
	return nil
}

func (c *PostingCursor) advanceTo(target uint32) (bool, error) {
	if c.eof {
		return false, nil
	}
	if c.blockIdx < 0 {
		lo, hi := 0, len(c.skips)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if c.skips[mid].maxDocID < target {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo >= len(c.skips) {
			c.eof = true
			return false, nil
		}
		if err := c.decodeBlock(lo); err != nil {
			return false, err
		}
	} else {
		if c.buf[c.curInBlk].DocID >= target {
			return true, nil
		}
		if target > c.skips[c.blockIdx].maxDocID {
			lo, hi := c.blockIdx+1, len(c.skips)
			for lo < hi {
				mid := lo + (hi-lo)/2
				if c.skips[mid].maxDocID < target {
					lo = mid + 1
				} else {
					hi = mid
				}
			}
			if lo >= len(c.skips) {
				c.eof = true
				return false, nil
			}
			if err := c.decodeBlock(lo); err != nil {
				return false, err
			}
		}
	}
	for !c.eof && c.buf[c.curInBlk].DocID < target {
		if err := c.next(); err != nil {
			return false, err
		}
	}
	return !c.eof, nil
}

// ---------- Query AST & Pratt Parser ----------

// QueryKind enumerates boolean/phrase/proximity AST nodes.
type QueryKind uint8

const (
	QTerm QueryKind = iota
	QPhrase
	QNear
	QAnd
	QOr
	QNot
)

// QueryAST is a parsed search query tree.
type QueryAST struct {
	Kind  QueryKind
	Term  string
	Terms []string
	K     int
	Left  *QueryAST
	Right *QueryAST
}

type qTokKind uint8

const (
	qtEOF qTokKind = iota
	qtWord
	qtPhrase
	qtAnd
	qtOr
	qtNot
	qtLParen
	qtRParen
	qtComma
	qtNear
	qtTildeK
)

type qToken struct {
	kind qTokKind
	text string
	k    int
}

func lexQuery(q string) ([]qToken, error) {
	if !utf8x.Validate([]byte(q)) {
		return nil, errors.New("bm25x: query is not valid UTF-8")
	}
	var toks []qToken
	i := 0
	for i < len(q) {
		ch := q[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		switch ch {
		case '(':
			toks = append(toks, qToken{kind: qtLParen})
			i++
		case ')':
			toks = append(toks, qToken{kind: qtRParen})
			i++
		case ',':
			toks = append(toks, qToken{kind: qtComma})
			i++
		case '~':
			i++
			start := i
			for i < len(q) && q[i] >= '0' && q[i] <= '9' {
				i++
			}
			if i == start {
				return nil, errors.New("bm25x: expected integer after '~'")
			}
			kv, ok := coreio.ParseInt64(q[start:i])
			if !ok || kv < 0 {
				return nil, errors.New("bm25x: invalid proximity distance")
			}
			toks = append(toks, qToken{kind: qtTildeK, k: int(kv)})
		case '"':
			i++
			start := i
			for i < len(q) && q[i] != '"' {
				i++
			}
			if i >= len(q) {
				return nil, errors.New("bm25x: unclosed phrase quote")
			}
			phrase := q[start:i]
			i++
			toks = append(toks, qToken{kind: qtPhrase, text: phrase})
		default:
			start := i
			for i < len(q) {
				c := q[i]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '(' || c == ')' || c == ',' || c == '"' || c == '~' {
					break
				}
				i++
			}
			word := q[start:i]
			if strings.HasPrefix(word, "NEAR/") {
				kv, ok := coreio.ParseInt64(word[5:])
				if !ok || kv < 0 {
					return nil, errors.New("bm25x: invalid NEAR/k distance")
				}
				toks = append(toks, qToken{kind: qtNear, k: int(kv)})
			} else if word == "AND" {
				toks = append(toks, qToken{kind: qtAnd})
			} else if word == "OR" {
				toks = append(toks, qToken{kind: qtOr})
			} else if word == "NOT" {
				toks = append(toks, qToken{kind: qtNot})
			} else {
				toks = append(toks, qToken{kind: qtWord, text: word})
			}
		}
	}
	toks = append(toks, qToken{kind: qtEOF})
	return toks, nil
}

type qParser struct {
	toks []qToken
	pos  int
}

func (p *qParser) peek() qToken {
	if p.pos >= len(p.toks) {
		return qToken{kind: qtEOF}
	}
	return p.toks[p.pos]
}

func (p *qParser) next() qToken {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *qParser) parseOr() (*QueryAST, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == qtOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &QueryAST{Kind: QOr, Left: left, Right: right}
	}
	return left, nil
}

func canStartPrimary(k qTokKind) bool {
	return k == qtWord || k == qtPhrase || k == qtNot || k == qtLParen || k == qtNear
}

func (p *qParser) parseAnd() (*QueryAST, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for {
		pk := p.peek().kind
		if pk == qtAnd {
			p.next()
			right, err := p.parseNot()
			if err != nil {
				return nil, err
			}
			left = &QueryAST{Kind: QAnd, Left: left, Right: right}
		} else if canStartPrimary(pk) {
			right, err := p.parseNot()
			if err != nil {
				return nil, err
			}
			left = &QueryAST{Kind: QAnd, Left: left, Right: right}
		} else {
			break
		}
	}
	return left, nil
}

func (p *qParser) parseNot() (*QueryAST, error) {
	if p.peek().kind == qtNot {
		p.next()
		sub, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &QueryAST{Kind: QNot, Left: sub}, nil
	}
	return p.parsePrimary()
}

func (p *qParser) parsePrimary() (*QueryAST, error) {
	t := p.next()
	switch t.kind {
	case qtLParen:
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.next().kind != qtRParen {
			return nil, errors.New("bm25x: missing ')'")
		}
		return inner, nil
	case qtNear:
		if p.next().kind != qtLParen {
			return nil, errors.New("bm25x: expected '(' after NEAR/k")
		}
		w1 := p.next()
		if w1.kind != qtWord {
			return nil, errors.New("bm25x: expected first term in NEAR/k")
		}
		if p.next().kind != qtComma {
			return nil, errors.New("bm25x: expected ',' in NEAR/k")
		}
		w2 := p.next()
		if w2.kind != qtWord {
			return nil, errors.New("bm25x: expected second term in NEAR/k")
		}
		if p.next().kind != qtRParen {
			return nil, errors.New("bm25x: expected ')' closing NEAR/k")
		}
		t1 := Tokenize(w1.text)
		t2 := Tokenize(w2.text)
		if len(t1) != 1 || len(t2) != 1 {
			return nil, errors.New("bm25x: NEAR/k operands must be single tokens")
		}
		return &QueryAST{Kind: QNear, Terms: []string{t1[0], t2[0]}, K: t.k}, nil
	case qtPhrase:
		terms := Tokenize(t.text)
		if len(terms) == 0 {
			return nil, errors.New("bm25x: empty phrase query")
		}
		if p.peek().kind == qtTildeK {
			tk := p.next()
			if len(terms) != 2 {
				return nil, errors.New("bm25x: proximity ~k requires 2 terms")
			}
			return &QueryAST{Kind: QNear, Terms: terms, K: tk.k}, nil
		}
		if len(terms) == 1 {
			return &QueryAST{Kind: QTerm, Term: terms[0]}, nil
		}
		return &QueryAST{Kind: QPhrase, Terms: terms}, nil
	case qtWord:
		terms := Tokenize(t.text)
		if len(terms) == 0 {
			return nil, errors.New("bm25x: empty query term")
		}
		if len(terms) == 1 {
			return &QueryAST{Kind: QTerm, Term: terms[0]}, nil
		}
		return &QueryAST{Kind: QPhrase, Terms: terms}, nil
	default:
		return nil, errors.New("bm25x: unexpected token in query")
	}
}

// ParseQuery parses a boolean/phrase/NEAR query string into a QueryAST.
func ParseQuery(q string) (*QueryAST, error) {
	toks, err := lexQuery(q)
	if err != nil {
		return nil, err
	}
	if len(toks) == 1 && toks[0].kind == qtEOF {
		return nil, errors.New("bm25x: empty query")
	}
	p := &qParser{toks: toks}
	ast, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != qtEOF {
		return nil, errors.New("bm25x: unexpected trailing tokens in query")
	}
	return ast, nil
}

// ---------- Evaluation & Okapi BM25 Ranking ----------

func (r *IndexReader) intersectCursors(cursors []*PostingCursor) ([]uint32, [][]uint32, error) {
	if len(cursors) == 0 {
		return nil, nil, nil
	}
	for _, c := range cursors {
		if c.eof {
			return nil, nil, nil
		}
	}
	// Sort cursors by df ascending (drive from rarest term!)
	order := make([]int, len(cursors))
	for i := range order {
		order[i] = i
	}
	sortx.SortStable(order, func(a, b int) int {
		if cursors[a].df < cursors[b].df {
			return -1
		}
		if cursors[a].df > cursors[b].df {
			return 1
		}
		return 0
	})

	sorted := make([]*PostingCursor, len(cursors))
	for i, origIdx := range order {
		sorted[i] = cursors[origIdx]
	}

	var matchedDocs []uint32
	tfs := make([][]uint32, len(cursors))

	lead := sorted[0]
	for !lead.eof {
		cand := lead.cur().DocID
		matched := true
		for i := 1; i < len(sorted); i++ {
			ok, err := sorted[i].advanceTo(cand)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				return matchedDocs, tfs, nil
			}
			if sorted[i].cur().DocID != cand {
				okLead, err := lead.advanceTo(sorted[i].cur().DocID)
				if err != nil {
					return nil, nil, err
				}
				if !okLead {
					return matchedDocs, tfs, nil
				}
				matched = false
				break
			}
		}
		if matched {
			matchedDocs = append(matchedDocs, cand)
			for i, origIdx := range order {
				tfs[origIdx] = append(tfs[origIdx], sorted[i].cur().TF)
			}
			if err := lead.next(); err != nil {
				return nil, nil, err
			}
		}
	}
	return matchedDocs, tfs, nil
}

func positionsMatchPhrase(posLists [][]uint32) bool {
	if len(posLists) == 0 {
		return false
	}
	if len(posLists) == 1 {
		return len(posLists[0]) > 0
	}
	// Check if there exists p0 in posLists[0] such that p0 + i in posLists[i] for all i.
	idxs := make([]int, len(posLists))
	for _, p0 := range posLists[0] {
		ok := true
		for i := 1; i < len(posLists); i++ {
			target := p0 + uint32(i)
			pl := posLists[i]
			for idxs[i] < len(pl) && pl[idxs[i]] < target {
				idxs[i]++
			}
			if idxs[i] >= len(pl) || pl[idxs[i]] != target {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func positionsMatchNear(p1, p2 []uint32, k int, sameTerm bool) bool {
	j := 0
	for _, a := range p1 {
		for j < len(p2) && int(p2[j]) < int(a)-k {
			j++
		}
		for m := j; m < len(p2) && int(p2[m]) <= int(a)+k; m++ {
			if sameTerm && p2[m] == a {
				continue
			}
			return true
		}
	}
	return false
}

func (r *IndexReader) evalNode(node *QueryAST) ([]uint32, error) {
	switch node.Kind {
	case QTerm:
		c, err := r.openCursor(node.Term)
		if err != nil {
			return nil, err
		}
		var out []uint32
		for !c.eof {
			out = append(out, c.cur().DocID)
			if err := c.next(); err != nil {
				return nil, err
			}
		}
		return out, nil

	case QPhrase:
		cursors := make([]*PostingCursor, len(node.Terms))
		for i, t := range node.Terms {
			c, err := r.openCursorMode(t, true)
			if err != nil {
				return nil, err
			}
			if c.eof {
				return nil, nil
			}
			cursors[i] = c
		}
		// Intersect via rarest term first using skip pointers, then check exact consecutive positions.
		order := make([]int, len(cursors))
		for i := range order {
			order[i] = i
		}
		sortx.SortStable(order, func(a, b int) int {
			if cursors[a].df < cursors[b].df {
				return -1
			}
			if cursors[a].df > cursors[b].df {
				return 1
			}
			return 0
		})
		sorted := make([]*PostingCursor, len(cursors))
		for i, oi := range order {
			sorted[i] = cursors[oi]
		}
		var out []uint32
		lead := sorted[0]
		for !lead.eof {
			cand := lead.cur().DocID
			matched := true
			for i := 1; i < len(sorted); i++ {
				ok, err := sorted[i].advanceTo(cand)
				if err != nil {
					return nil, err
				}
				if !ok {
					return out, nil
				}
				if sorted[i].cur().DocID != cand {
					okL, err := lead.advanceTo(sorted[i].cur().DocID)
					if err != nil {
						return nil, err
					}
					if !okL {
						return out, nil
					}
					matched = false
					break
				}
			}
			if matched {
				posLists := make([][]uint32, len(cursors))
				for i, c := range cursors {
					posLists[i] = c.cur().Pos
				}
				if positionsMatchPhrase(posLists) {
					out = append(out, cand)
				}
				if err := lead.next(); err != nil {
					return nil, err
				}
			}
		}
		return out, nil

	case QNear:
		c1, err := r.openCursorMode(node.Terms[0], true)
		if err != nil {
			return nil, err
		}
		c2, err := r.openCursorMode(node.Terms[1], true)
		if err != nil {
			return nil, err
		}
		sameTerm := node.Terms[0] == node.Terms[1]
		var out []uint32
		for !c1.eof && !c2.eof {
			d1, d2 := c1.cur().DocID, c2.cur().DocID
			if d1 == d2 {
				if positionsMatchNear(c1.cur().Pos, c2.cur().Pos, node.K, sameTerm) {
					out = append(out, d1)
				}
				if err := c1.next(); err != nil {
					return nil, err
				}
				if err := c2.next(); err != nil {
					return nil, err
				}
			} else if d1 < d2 {
				ok, err := c1.advanceTo(d2)
				if err != nil || !ok {
					return out, err
				}
			} else {
				ok, err := c2.advanceTo(d1)
				if err != nil || !ok {
					return out, err
				}
			}
		}
		return out, nil

	case QAnd:
		// Fast path: flatten pure QTerm conjunctions to use multi-cursor skip-pointer galloping!
		if terms, ok := flattenTermConjunction(node); ok {
			cursors := make([]*PostingCursor, len(terms))
			for i, t := range terms {
				c, err := r.openCursor(t)
				if err != nil {
					return nil, err
				}
				cursors[i] = c
			}
			docs, _, err := r.intersectCursors(cursors)
			return docs, err
		}
		// Special handling for `A AND NOT B`: avoid materializing full universe for `NOT B`!
		if node.Right.Kind == QNot {
			a, err := r.evalNode(node.Left)
			if err != nil {
				return nil, err
			}
			b, err := r.evalNode(node.Right.Left)
			if err != nil {
				return nil, err
			}
			return diffSortedU32(a, b), nil
		}
		if node.Left.Kind == QNot {
			a, err := r.evalNode(node.Right)
			if err != nil {
				return nil, err
			}
			b, err := r.evalNode(node.Left.Left)
			if err != nil {
				return nil, err
			}
			return diffSortedU32(a, b), nil
		}
		a, err := r.evalNode(node.Left)
		if err != nil {
			return nil, err
		}
		b, err := r.evalNode(node.Right)
		if err != nil {
			return nil, err
		}
		return intersectSortedU32(a, b), nil

	case QOr:
		a, err := r.evalNode(node.Left)
		if err != nil {
			return nil, err
		}
		b, err := r.evalNode(node.Right)
		if err != nil {
			return nil, err
		}
		return unionSortedU32(a, b), nil

	case QNot:
		b, err := r.evalNode(node.Left)
		if err != nil {
			return nil, err
		}
		all := make([]uint32, len(r.docs))
		for i, d := range r.docs {
			all[i] = d.docID
		}
		return diffSortedU32(all, b), nil
	}
	return nil, nil
}

func flattenTermConjunction(node *QueryAST) ([]string, bool) {
	if node.Kind == QTerm {
		return []string{node.Term}, true
	}
	if node.Kind != QAnd {
		return nil, false
	}
	l, ok1 := flattenTermConjunction(node.Left)
	if !ok1 {
		return nil, false
	}
	r, ok2 := flattenTermConjunction(node.Right)
	if !ok2 {
		return nil, false
	}
	return append(l, r...), true
}

func intersectSortedU32(a, b []uint32) []uint32 {
	out := make([]uint32, 0)
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			out = append(out, a[i])
			i++
			j++
		} else if a[i] < b[j] {
			i++
		} else {
			j++
		}
	}
	return out
}

func unionSortedU32(a, b []uint32) []uint32 {
	out := make([]uint32, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			out = append(out, a[i])
			i++
			j++
		} else if a[i] < b[j] {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	out = append(out, a[i:]...)
	out = append(out, b[j:]...)
	return out
}

func diffSortedU32(a, b []uint32) []uint32 {
	out := make([]uint32, 0, len(a))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			i++
			j++
		} else if a[i] < b[j] {
			out = append(out, a[i])
			i++
		} else {
			j++
		}
	}
	out = append(out, a[i:]...)
	return out
}

func collectPositiveTerms(node *QueryAST, seen *mapx.Map[string, bool], out *[]string) {
	if node == nil {
		return
	}
	switch node.Kind {
	case QTerm:
		if !seen.Has(node.Term) {
			seen.Put(node.Term, true)
			*out = append(*out, node.Term)
		}
	case QPhrase, QNear:
		for _, t := range node.Terms {
			if !seen.Has(t) {
				seen.Put(t, true)
				*out = append(*out, t)
			}
		}
	case QAnd, QOr:
		collectPositiveTerms(node.Left, seen, out)
		collectPositiveTerms(node.Right, seen, out)
	case QNot:
		// Do not add negated terms to positive scoring terms.
	}
}

// ScoreBM25 computes the Okapi BM25 term score for given tf, df, docLen, N, avgdl, k1, b.
func ScoreBM25(tf, df, docLen, N int, avgdl, k1, b float64) float64 {
	if tf == 0 || N == 0 || avgdl <= 0 {
		return 0
	}
	idf := math.Log((float64(N)-float64(df)+0.5)/(float64(df)+0.5) + 1.0)
	denom := float64(tf) + k1*(1.0-b+b*(float64(docLen)/avgdl))
	return idf * (float64(tf) * (k1 + 1.0)) / denom
}

func hitWorse(a, b Hit) bool {
	if a.Score != b.Score {
		return a.Score < b.Score
	}
	return a.DocID > b.DocID
}

func cmpHitBestFirst(a, b Hit) int {
	if a.Score > b.Score {
		return -1
	}
	if a.Score < b.Score {
		return 1
	}
	if a.DocID < b.DocID {
		return -1
	}
	if a.DocID > b.DocID {
		return 1
	}
	return 0
}

// Search parses queryStr, evaluates matching documents, scores with Okapi BM25, and returns top-K hits.
func (r *IndexReader) Search(queryStr string, topK int, k1, b float64) (SearchResult, error) {
	ast, err := ParseQuery(queryStr)
	if err != nil {
		return SearchResult{}, err
	}
	matchedDocs, err := r.evalNode(ast)
	if err != nil {
		return SearchResult{}, err
	}
	if len(matchedDocs) == 0 {
		return SearchResult{TotalHits: 0, Hits: []Hit{}}, nil
	}

	var posTerms []string
	collectPositiveTerms(ast, mapx.NewStringMap[bool](), &posTerms)

	scores := make([]float64, len(matchedDocs))
	for _, term := range posTerms {
		de, ok := r.dict.Get(term)
		if !ok {
			continue
		}
		c, err := r.openCursor(term)
		if err != nil {
			return SearchResult{}, err
		}
		idf := math.Log((float64(r.totalDocs)-float64(de.df)+0.5)/(float64(de.df)+0.5) + 1.0)
		for i, did := range matchedDocs {
			okAdv, err := c.advanceTo(did)
			if err != nil {
				return SearchResult{}, err
			}
			if !okAdv {
				break
			}
			if c.cur().DocID == did {
				dl, _ := r.docLenMap.Get(did)
				tf := float64(c.cur().TF)
				denom := tf + k1*(1.0-b+b*(float64(dl)/r.avgdl))
				scores[i] += idf * (tf * (k1 + 1.0)) / denom
			}
		}
	}

	var hits []Hit
	if topK > 0 && topK < len(matchedDocs) {
		heap := bitpackx.NewMinHeap[Hit](hitWorse)
		for i, did := range matchedDocs {
			h := Hit{DocID: did, Score: scores[i]}
			if heap.Len() < topK {
				heap.Push(h)
			} else if hitWorse(heap.Peek(), h) {
				heap.Pop()
				heap.Push(h)
			}
		}
		hits = make([]Hit, heap.Len())
		for i := len(hits) - 1; i >= 0; i-- {
			hits[i] = heap.Pop()
		}
		sortx.SortStable(hits, cmpHitBestFirst)
	} else {
		hits = make([]Hit, len(matchedDocs))
		for i, did := range matchedDocs {
			hits[i] = Hit{DocID: did, Score: scores[i]}
		}
		sortx.SortStable(hits, cmpHitBestFirst)
	}

	return SearchResult{
		TotalHits: len(matchedDocs),
		Hits:      hits,
	}, nil
}
