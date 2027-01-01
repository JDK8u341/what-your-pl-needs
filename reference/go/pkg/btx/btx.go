package btx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

const (
	BlockSize     = 16384
	PipelineDepth = 8
	btProtoStr    = "BitTorrent protocol"

	MsgChoke         uint8 = 0
	MsgUnchoke       uint8 = 1
	MsgInterested    uint8 = 2
	MsgNotInterested uint8 = 3
	MsgHave          uint8 = 4
	MsgBitfield      uint8 = 5
	MsgRequest       uint8 = 6
	MsgPiece         uint8 = 7
	MsgCancel        uint8 = 8
)

func init() {
	_ = clispec.FlagSpec{}
}

// ---------- Canonical Bencode Codec ----------

type BKind uint8

const (
	BInt BKind = iota
	BBytes
	BList
	BDict
)

type BDictPair struct {
	Key []byte
	Val *BValue
}

type BValue struct {
	Kind  BKind
	Int   int64
	Bytes []byte
	List  []*BValue
	Dict  []BDictPair
}

func (v *BValue) DictGet(key string) (*BValue, bool) {
	if v == nil || v.Kind != BDict {
		return nil, false
	}
	kb := []byte(key)
	for _, p := range v.Dict {
		if coreio.EqualBytes(p.Key, kb) {
			return p.Val, true
		}
	}
	return nil, false
}

type bDecoder struct {
	data []byte
	pos  int
}

func (d *bDecoder) decode(depth int) (*BValue, error) {
	if depth > 64 {
		return nil, errors.New("btx: bencode nesting depth exceeded")
	}
	if d.pos >= len(d.data) {
		return nil, errors.New("btx: unexpected EOF in bencode")
	}
	b := d.data[d.pos]
	switch {
	case b == 'i':
		d.pos++
		end := bytes.IndexByte(d.data[d.pos:], 'e')
		if end < 0 {
			return nil, errors.New("btx: unterminated bencode integer")
		}
		raw := string(d.data[d.pos : d.pos+end])
		d.pos += end + 1
		if len(raw) == 0 || raw == "-" || raw == "-0" {
			return nil, errors.New("btx: invalid bencode integer: " + raw)
		}
		if raw[0] == '0' && len(raw) > 1 {
			return nil, errors.New("btx: leading zero in bencode integer")
		}
		if raw[0] == '-' && len(raw) > 2 && raw[1] == '0' {
			return nil, errors.New("btx: leading zero in negative bencode integer")
		}
		val, ok := coreio.ParseInt64(raw)
		if !ok {
			return nil, errors.New("btx: integer overflow in bencode")
		}
		return &BValue{Kind: BInt, Int: val}, nil

	case b == 'l':
		d.pos++
		var items []*BValue
		for {
			if d.pos >= len(d.data) {
				return nil, errors.New("btx: unterminated bencode list")
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return &BValue{Kind: BList, List: items}, nil
			}
			el, err := d.decode(depth + 1)
			if err != nil {
				return nil, err
			}
			items = append(items, el)
		}

	case b == 'd':
		d.pos++
		var pairs []BDictPair
		var prevKey []byte
		for {
			if d.pos >= len(d.data) {
				return nil, errors.New("btx: unterminated bencode dict")
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return &BValue{Kind: BDict, Dict: pairs}, nil
			}
			kVal, err := d.decode(depth + 1)
			if err != nil {
				return nil, err
			}
			if kVal.Kind != BBytes {
				return nil, errors.New("btx: bencode dict key must be byte string")
			}
			if prevKey != nil && coreio.CompareBytes(prevKey, kVal.Bytes) >= 0 {
				return nil, errors.New("btx: non-canonical or duplicate bencode dict key order")
			}
			prevKey = kVal.Bytes
			vVal, err := d.decode(depth + 1)
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, BDictPair{Key: kVal.Bytes, Val: vVal})
		}

	case b >= '0' && b <= '9':
		colon := bytes.IndexByte(d.data[d.pos:], ':')
		if colon <= 0 {
			return nil, errors.New("btx: invalid bencode byte string length")
		}
		lenStr := string(d.data[d.pos : d.pos+colon])
		if len(lenStr) > 1 && lenStr[0] == '0' {
			return nil, errors.New("btx: leading zero in bencode string length")
		}
		n, ok := coreio.ParseUint64(lenStr)
		if !ok || n > uint64(len(d.data)-(d.pos+colon+1)) {
			return nil, errors.New("btx: bencode string length out of bounds")
		}
		d.pos += colon + 1
		out := make([]byte, int(n))
		copy(out, d.data[d.pos:d.pos+int(n)])
		d.pos += int(n)
		return &BValue{Kind: BBytes, Bytes: out}, nil

	default:
		return nil, errors.New("btx: unexpected bencode token")
	}
}

// DecodeBencode decodes strict canonical Bencode bytes.
func DecodeBencode(data []byte) (*BValue, error) {
	if len(data) == 0 {
		return nil, errors.New("btx: empty bencode input")
	}
	d := &bDecoder{data: data}
	v, err := d.decode(0)
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, errors.New("btx: trailing bytes after bencode value")
	}
	return v, nil
}

func appendBencode(dst []byte, v *BValue) ([]byte, error) {
	if v == nil {
		return nil, errors.New("btx: nil bencode value")
	}
	switch v.Kind {
	case BInt:
		dst = append(dst, 'i')
		dst = coreio.AppendIntDecimal(dst, v.Int)
		dst = append(dst, 'e')
		return dst, nil
	case BBytes:
		dst = coreio.AppendUintDecimal(dst, uint64(len(v.Bytes)))
		dst = append(dst, ':')
		dst = append(dst, v.Bytes...)
		return dst, nil
	case BList:
		dst = append(dst, 'l')
		for _, el := range v.List {
			var err error
			dst, err = appendBencode(dst, el)
			if err != nil {
				return nil, err
			}
		}
		dst = append(dst, 'e')
		return dst, nil
	case BDict:
		pairs := make([]BDictPair, len(v.Dict))
		copy(pairs, v.Dict)
		sortx.SortStable(pairs, func(a, b BDictPair) int {
			return coreio.CompareBytes(a.Key, b.Key)
		})
		for i := 1; i < len(pairs); i++ {
			if coreio.EqualBytes(pairs[i-1].Key, pairs[i].Key) {
				return nil, errors.New("btx: duplicate dict key in canonical encode")
			}
		}
		dst = append(dst, 'd')
		for _, p := range pairs {
			dst = coreio.AppendUintDecimal(dst, uint64(len(p.Key)))
			dst = append(dst, ':')
			dst = append(dst, p.Key...)
			var err error
			dst, err = appendBencode(dst, p.Val)
			if err != nil {
				return nil, err
			}
		}
		dst = append(dst, 'e')
		return dst, nil
	default:
		return nil, errors.New("btx: unknown bencode kind")
	}
}

// EncodeBencodeCanonical encodes v with dict keys strictly byte-sorted via #06 sortx.
func EncodeBencodeCanonical(v *BValue) ([]byte, error) {
	return appendBencode(nil, v)
}

// ---------- .torrent Metainfo ----------

type TorrentMeta struct {
	Announce    string
	Name        string
	PieceLength int64
	Length      int64
	Pieces      [][20]byte
	InfoHash    [20]byte
}

// ParseTorrent parses a .torrent metainfo file and computes canonical SHA-1 info_hash via #55 wsx.SHA1Sum.
func ParseTorrent(data []byte) (*TorrentMeta, error) {
	root, err := DecodeBencode(data)
	if err != nil {
		return nil, err
	}
	if root.Kind != BDict {
		return nil, errors.New("btx: torrent root must be dict")
	}
	var announce string
	if av, ok := root.DictGet("announce"); ok && av.Kind == BBytes {
		announce = string(av.Bytes)
	}
	infoVal, ok := root.DictGet("info")
	if !ok || infoVal.Kind != BDict {
		return nil, errors.New("btx: torrent missing info dict")
	}
	plVal, ok := infoVal.DictGet("piece length")
	if !ok || plVal.Kind != BInt || plVal.Int <= 0 {
		return nil, errors.New("btx: invalid info.piece length")
	}
	lenVal, ok := infoVal.DictGet("length")
	if !ok || lenVal.Kind != BInt || lenVal.Int < 0 {
		return nil, errors.New("btx: invalid info.length")
	}
	pcsVal, ok := infoVal.DictGet("pieces")
	if !ok || pcsVal.Kind != BBytes || len(pcsVal.Bytes) == 0 || len(pcsVal.Bytes)%20 != 0 {
		return nil, errors.New("btx: invalid info.pieces")
	}
	name := "data"
	if nv, ok := infoVal.DictGet("name"); ok && nv.Kind == BBytes {
		name = string(nv.Bytes)
	}

	numPieces := len(pcsVal.Bytes) / 20
	if lenVal.Int > 0 {
		minLen := int64(numPieces-1)*plVal.Int + 1
		maxLen := int64(numPieces) * plVal.Int
		if lenVal.Int < minLen || lenVal.Int > maxLen {
			return nil, errors.New("btx: info.length incompatible with piece count and piece length")
		}
	}

	infoBytes, err := EncodeBencodeCanonical(infoVal)
	if err != nil {
		return nil, err
	}
	infoHash := wsx.SHA1Sum(infoBytes)

	pieces := make([][20]byte, numPieces)
	for i := 0; i < numPieces; i++ {
		copy(pieces[i][:], pcsVal.Bytes[i*20:(i+1)*20])
	}

	return &TorrentMeta{
		Announce:    announce,
		Name:        name,
		PieceLength: plVal.Int,
		Length:      lenVal.Int,
		Pieces:      pieces,
		InfoHash:    infoHash,
	}, nil
}

// ---------- Tracker Announce ----------

func isUnreservedURLByte(b byte) bool {
	if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	return b == '-' || b == '.' || b == '_' || b == '~'
}

var hexUpper = "0123456789ABCDEF"

func percentEncodeBytes(b []byte) string {
	var out []byte
	for _, c := range b {
		if isUnreservedURLByte(c) {
			out = append(out, c)
		} else {
			out = append(out, '%', hexUpper[c>>4], hexUpper[c&0x0F])
		}
	}
	return string(out)
}

func formatIPv4(b []byte) string {
	return coreio.FormatUintDecimal(uint64(b[0])) + "." +
		coreio.FormatUintDecimal(uint64(b[1])) + "." +
		coreio.FormatUintDecimal(uint64(b[2])) + "." +
		coreio.FormatUintDecimal(uint64(b[3]))
}

func announceTracker(trackerURL string, infoHash, peerID [20]byte, port int, left int64, timeout time.Duration) ([]string, error) {
	sep := "?"
	if coreio.IndexByteString(trackerURL, '?') >= 0 {
		sep = "&"
	}
	fullURL := trackerURL + sep +
		"info_hash=" + percentEncodeBytes(infoHash[:]) +
		"&peer_id=" + percentEncodeBytes(peerID[:]) +
		"&port=" + coreio.FormatIntDecimal(int64(port)) +
		"&uploaded=0&downloaded=0&left=" + coreio.FormatIntDecimal(left) +
		"&compact=1"

	cl := httpclientx.NewClient(httpclientx.ClientOpts{Timeout: timeout})
	defer cl.CloseIdleConnections()

	var buf bytes.Buffer
	meta, err := cl.DoStream(&httpclientx.Request{Method: "GET", URL: fullURL}, &buf)
	if err != nil {
		return nil, err
	}
	if meta.StatusCode < 200 || meta.StatusCode >= 300 {
		return nil, errors.New("btx: tracker HTTP status " + coreio.FormatIntDecimal(int64(meta.StatusCode)))
	}

	bval, err := DecodeBencode(buf.Bytes())
	if err != nil {
		return nil, err
	}
	if bval.Kind != BDict {
		return nil, errors.New("btx: tracker response not a dict")
	}
	if fr, ok := bval.DictGet("failure reason"); ok && fr.Kind == BBytes {
		return nil, errors.New("btx: tracker error: " + string(fr.Bytes))
	}
	pv, ok := bval.DictGet("peers")
	if !ok {
		return nil, errors.New("btx: tracker response missing peers")
	}

	var peers []string
	if pv.Kind == BBytes {
		if len(pv.Bytes)%6 != 0 {
			return nil, errors.New("btx: invalid compact peers length")
		}
		for i := 0; i < len(pv.Bytes); i += 6 {
			ip := formatIPv4(pv.Bytes[i : i+4])
			p := int(cborx.ReadBE16(pv.Bytes[i+4 : i+6]))
			if p > 0 {
				peers = append(peers, net.JoinHostPort(ip, coreio.FormatIntDecimal(int64(p))))
			}
		}
	} else if pv.Kind == BList {
		for _, item := range pv.List {
			if item.Kind != BDict {
				continue
			}
			ipV, ok1 := item.DictGet("ip")
			pV, ok2 := item.DictGet("port")
			if ok1 && ok2 && ipV.Kind == BBytes && pV.Kind == BInt && pV.Int > 0 && pV.Int <= 65535 {
				peers = append(peers, net.JoinHostPort(string(ipV.Bytes), coreio.FormatIntDecimal(pV.Int)))
			}
		}
	} else {
		return nil, errors.New("btx: unsupported peers type in tracker response")
	}
	return peers, nil
}

// ---------- BEP 3 Peer Wire Framing ----------

func makeHandshake(infoHash, peerID [20]byte) [68]byte {
	var hs [68]byte
	hs[0] = 19
	copy(hs[1:20], btProtoStr)
	copy(hs[28:48], infoHash[:])
	copy(hs[48:68], peerID[:])
	return hs
}

func readHandshake(r io.Reader, expectedInfoHash [20]byte) ([20]byte, error) {
	var hs [68]byte
	if _, err := io.ReadFull(r, hs[:]); err != nil {
		return [20]byte{}, err
	}
	if hs[0] != 19 || string(hs[1:20]) != btProtoStr {
		return [20]byte{}, errors.New("btx: invalid BitTorrent protocol header")
	}
	if !cryptox.ConstantTimeEqual(hs[28:48], expectedInfoHash[:]) {
		return [20]byte{}, errors.New("btx: peer info_hash mismatch")
	}
	var peerID [20]byte
	copy(peerID[:], hs[48:68])
	return peerID, nil
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		p = p[n:]
	}
	return nil
}

func writePeerMsg(w io.Writer, id uint8, payload []byte) error {
	var hdr [5]byte
	cborx.WriteBE32(hdr[0:4], uint32(1+len(payload)))
	hdr[4] = id
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		return writeAll(w, payload)
	}
	return nil
}

func readPeerMsg(r io.Reader) (keepAlive bool, id uint8, payload []byte, err error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return false, 0, nil, err
	}
	mlen := cborx.ReadBE32(lenBuf[:])
	if mlen == 0 {
		return true, 0, nil, nil
	}
	if mlen > 2*1024*1024 {
		return false, 0, nil, errors.New("btx: peer message exceeds 2 MiB")
	}
	buf := make([]byte, mlen)
	if _, err := io.ReadFull(r, buf); err != nil {
		return false, 0, nil, err
	}
	return false, buf[0], buf[1:], nil
}

func writeRequestMsg(w io.Writer, idx, begin, length uint32) error {
	var p [12]byte
	cborx.WriteBE32(p[0:4], idx)
	cborx.WriteBE32(p[4:8], begin)
	cborx.WriteBE32(p[8:12], length)
	return writePeerMsg(w, MsgRequest, p[:])
}

// ---------- Swarm Downloader (Byzantine SHA-1 Guard + Disconnect Recovery) ----------

type blkStatus uint8

const (
	blkFree blkStatus = iota
	blkInflight
	blkDone
)

type blockState struct {
	pieceIdx    int
	begin       uint32
	length      uint32
	status      blkStatus
	owner       string
	contributor string
	data        []byte
}

type pieceState struct {
	index         int
	length        int64
	blocks        []blockState
	verified      bool
	exclusivePeer string
}

type inflightReq struct {
	pieceIdx int
	begin    uint32
}

type peerConnState struct {
	addr       string
	conn       net.Conn
	writeMu    sync.Mutex
	choked     bool
	interested bool
	hasPiece   []bool
	inflight   []inflightReq
	banned     bool
	dead       bool
}

func (p *peerConnState) send(id uint8, payload []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := writePeerMsg(p.conn, id, payload)
	_ = p.conn.SetWriteDeadline(time.Time{})
	return err
}

func (p *peerConnState) sendRequest(idx, begin, length uint32) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := writeRequestMsg(p.conn, idx, begin, length)
	_ = p.conn.SetWriteDeadline(time.Time{})
	return err
}

func (p *peerConnState) hasInflight(pieceIdx int, begin uint32) bool {
	for _, r := range p.inflight {
		if r.pieceIdx == pieceIdx && r.begin == begin {
			return true
		}
	}
	return false
}

func (p *peerConnState) removeInflight(pieceIdx int, begin uint32) {
	for i, r := range p.inflight {
		if r.pieceIdx == pieceIdx && r.begin == begin {
			last := len(p.inflight) - 1
			p.inflight[i] = p.inflight[last]
			p.inflight = p.inflight[:last]
			return
		}
	}
}

// DownloadOpts configures a BitTorrent swarm download.
type DownloadOpts struct {
	TorrentPath string
	OutPath     string
	TrackerURL  string
	ListenAddr  string
	ReadyOut    io.Writer
	Timeout     time.Duration
}

// DownloadStats summarizes a completed torrent download.
type DownloadStats struct {
	OK          bool
	InfoHashHex string
	Pieces      int
	Bytes       int64
	SHA256Hex   string
	BannedPeers int
}

type swarm struct {
	meta    *TorrentMeta
	outFile *os.File
	selfID  [20]byte

	mu          sync.Mutex
	pieces      []pieceState
	verified    int
	peers       []*peerConnState
	banned      *mapx.Map[string, bool]
	bannedCount int
	activePeers int
	notifyCh    chan struct{}
	doneCh      chan struct{}
	failedErr   error
}

func newSwarm(meta *TorrentMeta, outFile *os.File, selfID [20]byte) *swarm {
	pieces := make([]pieceState, len(meta.Pieces))
	rem := meta.Length
	for i := range pieces {
		plen := meta.PieceLength
		if rem < plen {
			plen = rem
		}
		rem -= plen
		var blks []blockState
		for off := int64(0); off < plen; off += BlockSize {
			blen := int64(BlockSize)
			if off+blen > plen {
				blen = plen - off
			}
			blks = append(blks, blockState{
				pieceIdx: i,
				begin:    uint32(off),
				length:   uint32(blen),
			})
		}
		pieces[i] = pieceState{
			index:  i,
			length: plen,
			blocks: blks,
		}
	}
	return &swarm{
		meta:     meta,
		outFile:  outFile,
		selfID:   selfID,
		pieces:   pieces,
		banned:   mapx.NewStringMap[bool](),
		notifyCh: make(chan struct{}, 16),
		doneCh:   make(chan struct{}),
	}
}

func (s *swarm) signal() {
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

func (s *swarm) peerWantsAny(p *peerConnState) bool {
	for i := range s.pieces {
		if !s.pieces[i].verified && i < len(p.hasPiece) && p.hasPiece[i] {
			return true
		}
	}
	return false
}

func (s *swarm) pieceOwnedOnlyByOrUnclaimed(ps *pieceState, addr string) bool {
	if ps.exclusivePeer != "" && ps.exclusivePeer != addr {
		return false
	}
	for i := range ps.blocks {
		b := &ps.blocks[i]
		if b.owner != "" && b.owner != addr {
			return false
		}
		if b.contributor != "" && b.contributor != addr {
			return false
		}
	}
	return true
}

func (s *swarm) assignRequestsLocked(p *peerConnState) []inflightReq {
	if p.choked || p.banned || p.dead {
		return nil
	}
	var toSend []inflightReq
	for len(p.inflight) < PipelineDepth {
		var chosen *blockState
		// Pass 1a: prefer FREE block in a piece not claimed/contributed by any other peer (clean attribution)
		for pi := range s.pieces {
			ps := &s.pieces[pi]
			if ps.verified || pi >= len(p.hasPiece) || !p.hasPiece[pi] {
				continue
			}
			if !s.pieceOwnedOnlyByOrUnclaimed(ps, p.addr) {
				continue
			}
			for bi := range ps.blocks {
				if ps.blocks[bi].status == blkFree {
					chosen = &ps.blocks[bi]
					break
				}
			}
			if chosen != nil {
				break
			}
		}
		// Pass 1b: fallback to any FREE block (unless locked exclusively to another active peer)
		if chosen == nil {
			for pi := range s.pieces {
				ps := &s.pieces[pi]
				if ps.verified || pi >= len(p.hasPiece) || !p.hasPiece[pi] {
					continue
				}
				if ps.exclusivePeer != "" && ps.exclusivePeer != p.addr {
					continue
				}
				for bi := range ps.blocks {
					if ps.blocks[bi].status == blkFree {
						chosen = &ps.blocks[bi]
						break
					}
				}
				if chosen != nil {
					break
				}
			}
		}
		// Endgame pass: steal INFLIGHT block not already requested by p
		if chosen == nil {
			for pi := range s.pieces {
				ps := &s.pieces[pi]
				if ps.verified || pi >= len(p.hasPiece) || !p.hasPiece[pi] {
					continue
				}
				for bi := range ps.blocks {
					b := &ps.blocks[bi]
					if b.status == blkInflight && b.owner != p.addr && !p.hasInflight(pi, b.begin) {
						chosen = b
						break
					}
				}
				if chosen != nil {
					break
				}
			}
		}
		if chosen == nil {
			break
		}
		chosen.status = blkInflight
		chosen.owner = p.addr
		req := inflightReq{pieceIdx: chosen.pieceIdx, begin: chosen.begin}
		p.inflight = append(p.inflight, req)
		toSend = append(toSend, req)
	}
	return toSend
}

func (s *swarm) scheduleAllPeersLocked() {
	type sendBatch struct {
		p    *peerConnState
		reqs []inflightReq
	}
	var batches []sendBatch
	for _, p := range s.peers {
		if p.banned || p.dead {
			continue
		}
		if !p.interested && s.peerWantsAny(p) {
			p.interested = true
			go func(pc *peerConnState) { _ = pc.send(MsgInterested, nil) }(p)
		}
		if reqs := s.assignRequestsLocked(p); len(reqs) > 0 {
			batches = append(batches, sendBatch{p: p, reqs: reqs})
		}
	}
	for _, bt := range batches {
		pc := bt.p
		reqs := bt.reqs
		go func() {
			for _, r := range reqs {
				blen := s.pieces[r.pieceIdx].blocks[r.begin/BlockSize].length
				if err := pc.sendRequest(uint32(r.pieceIdx), r.begin, blen); err != nil {
					return
				}
			}
		}()
	}
}

func (s *swarm) runPeer(addr string) {
	defer func() {
		s.mu.Lock()
		s.activePeers--
		s.mu.Unlock()
		s.signal()
	}()

	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	hs := makeHandshake(s.meta.InfoHash, s.selfID)
	if err := writeAll(conn, hs[:]); err != nil {
		return
	}
	if _, err := readHandshake(conn, s.meta.InfoHash); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	pc := &peerConnState{
		addr:     addr,
		conn:     conn,
		choked:   true,
		hasPiece: make([]bool, len(s.meta.Pieces)),
	}

	s.mu.Lock()
	if s.banned.Has(addr) {
		s.mu.Unlock()
		return
	}
	s.peers = append(s.peers, pc)
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		pc.dead = true
		for _, r := range pc.inflight {
			ps := &s.pieces[r.pieceIdx]
			if !ps.verified {
				bi := int(r.begin / BlockSize)
				if bi >= 0 && bi < len(ps.blocks) {
					b := &ps.blocks[bi]
					if b.status == blkInflight && b.owner == pc.addr {
						b.status = blkFree
						b.owner = ""
					}
				}
			}
		}
		pc.inflight = nil
		s.scheduleAllPeersLocked()
		s.mu.Unlock()
		s.signal()
	}()

	for {
		s.mu.Lock()
		done := s.verified == len(s.pieces) || pc.banned
		s.mu.Unlock()
		if done {
			return
		}

		ka, id, payload, err := readPeerMsg(conn)
		if err != nil {
			return
		}
		if ka {
			continue
		}

		switch id {
		case MsgChoke:
			s.mu.Lock()
			pc.choked = true
			// Release inflight blocks held by choked peer
			for _, r := range pc.inflight {
				ps := &s.pieces[r.pieceIdx]
				if !ps.verified {
					bi := int(r.begin / BlockSize)
					if bi >= 0 && bi < len(ps.blocks) && ps.blocks[bi].status == blkInflight && ps.blocks[bi].owner == pc.addr {
						ps.blocks[bi].status = blkFree
						ps.blocks[bi].owner = ""
					}
				}
			}
			pc.inflight = nil
			s.scheduleAllPeersLocked()
			s.mu.Unlock()

		case MsgUnchoke:
			s.mu.Lock()
			pc.choked = false
			s.scheduleAllPeersLocked()
			s.mu.Unlock()

		case MsgHave:
			if len(payload) != 4 {
				return
			}
			idx := int(cborx.ReadBE32(payload))
			s.mu.Lock()
			if idx >= 0 && idx < len(pc.hasPiece) {
				pc.hasPiece[idx] = true
			}
			s.scheduleAllPeersLocked()
			s.mu.Unlock()

		case MsgBitfield:
			s.mu.Lock()
			for i := 0; i < len(pc.hasPiece); i++ {
				byteIdx := i / 8
				bitIdx := 7 - (i % 8)
				if byteIdx < len(payload) && (payload[byteIdx]&(1<<uint(bitIdx))) != 0 {
					pc.hasPiece[i] = true
				}
			}
			s.scheduleAllPeersLocked()
			s.mu.Unlock()

		case MsgPiece:
			if len(payload) < 8 {
				return
			}
			pIdx := int(cborx.ReadBE32(payload[0:4]))
			begin := cborx.ReadBE32(payload[4:8])
			data := payload[8:]

			var toBan []*peerConnState
			s.mu.Lock()
			pc.removeInflight(pIdx, begin)
			if pIdx >= 0 && pIdx < len(s.pieces) {
				ps := &s.pieces[pIdx]
				bi := int(begin / BlockSize)
				if !ps.verified && bi >= 0 && bi < len(ps.blocks) && ps.blocks[bi].begin == begin && uint32(len(data)) == ps.blocks[bi].length {
					b := &ps.blocks[bi]
					if b.status != blkDone {
						b.data = append([]byte(nil), data...)
						b.status = blkDone
						b.contributor = pc.addr
					}
					allDone := true
					for i := range ps.blocks {
						if ps.blocks[i].status != blkDone {
							allDone = false
							break
						}
					}
					if allDone {
						assembled := make([]byte, 0, ps.length)
						for i := range ps.blocks {
							assembled = append(assembled, ps.blocks[i].data...)
						}
						gotHash := wsx.SHA1Sum(assembled)
						if gotHash == s.meta.Pieces[pIdx] {
							if _, werr := s.outFile.WriteAt(assembled, int64(pIdx)*s.meta.PieceLength); werr != nil {
								s.failedErr = werr
							} else {
								ps.verified = true
								s.verified++
								for i := range ps.blocks {
									ps.blocks[i].data = nil
								}
							}
						} else {
							// DP-10: Byzantine SHA-1 poison detected!
							// If a single peer contributed all blocks of this piece, ban immediately.
							// If multiple peers contributed, retry exclusively on a single peer so attribution is exact.
							soleContrib := ""
							mixed := false
							for i := range ps.blocks {
								c := ps.blocks[i].contributor
								if c == "" {
									continue
								}
								if soleContrib == "" {
									soleContrib = c
								} else if soleContrib != c {
									mixed = true
									break
								}
							}
							if !mixed && soleContrib != "" && !s.banned.Has(soleContrib) {
								s.banned.Put(soleContrib, true)
								s.bannedCount++
								for _, peer := range s.peers {
									if peer.addr == soleContrib {
										peer.banned = true
										toBan = append(toBan, peer)
									}
								}
								ps.exclusivePeer = ""
							} else if mixed {
								var pick string
								for _, peer := range s.peers {
									if !peer.banned && !peer.dead && pIdx < len(peer.hasPiece) && peer.hasPiece[pIdx] {
										if peer.addr != ps.exclusivePeer {
											pick = peer.addr
											break
										}
									}
								}
								ps.exclusivePeer = pick
							}
							for i := range ps.blocks {
								ps.blocks[i].status = blkFree
								ps.blocks[i].owner = ""
								ps.blocks[i].contributor = ""
								ps.blocks[i].data = nil
							}
						}
					}
				}
			}
			completedNow := s.verified == len(s.pieces) || s.failedErr != nil
			if !completedNow {
				s.scheduleAllPeersLocked()
			}
			s.mu.Unlock()

			for _, bp := range toBan {
				_ = bp.conn.Close()
			}
			if completedNow {
				s.signal()
				return
			}
		}
	}
}

func randomPeerID() [20]byte {
	var id [20]byte
	copy(id[:], "-WY0060-")
	var ent logx.SystemEntropy
	_ = ent.ReadBytes(id[8:])
	return id
}

// Download fetches and SHA-1-verifies all pieces of the torrent into opts.OutPath.
func Download(opts DownloadOpts) (DownloadStats, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}
	tBytes, err := os.ReadFile(opts.TorrentPath)
	if err != nil {
		return DownloadStats{}, err
	}
	meta, err := ParseTorrent(tBytes)
	if err != nil {
		return DownloadStats{}, err
	}
	tracker := opts.TrackerURL
	if tracker == "" {
		tracker = meta.Announce
	}
	if tracker == "" {
		return DownloadStats{}, errors.New("btx: missing tracker URL")
	}

	var ln net.Listener
	listenPort := 6881
	if opts.ListenAddr != "" {
		ln, err = net.Listen("tcp", opts.ListenAddr)
		if err != nil {
			return DownloadStats{}, err
		}
		defer ln.Close()
		if ta, ok := ln.Addr().(*net.TCPAddr); ok {
			listenPort = ta.Port
		}
		if opts.ReadyOut != nil {
			_, _ = io.WriteString(opts.ReadyOut, "READY "+ln.Addr().String()+"\n")
			if f, ok := opts.ReadyOut.(*os.File); ok {
				_ = f.Sync()
			}
		}
	}

	outF, err := os.OpenFile(opts.OutPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return DownloadStats{}, err
	}
	if meta.Length > 0 {
		if err := outF.Truncate(meta.Length); err != nil {
			_ = outF.Close()
			return DownloadStats{}, err
		}
	}

	selfID := randomPeerID()
	peers, err := announceTracker(tracker, meta.InfoHash, selfID, listenPort, meta.Length, opts.Timeout)
	if err != nil {
		_ = outF.Close()
		return DownloadStats{}, err
	}
	if len(peers) == 0 {
		_ = outF.Close()
		return DownloadStats{}, errors.New("btx: tracker returned 0 peers")
	}

	sw := newSwarm(meta, outF, selfID)
	sw.mu.Lock()
	sw.activePeers = len(peers)
	sw.mu.Unlock()
	for _, pAddr := range peers {
		go sw.runPeer(pAddr)
	}

	deadline := time.NewTimer(opts.Timeout)
	defer deadline.Stop()

	for {
		sw.mu.Lock()
		done := sw.verified == len(sw.pieces)
		fail := sw.failedErr
		active := sw.activePeers
		banned := sw.bannedCount
		sw.mu.Unlock()

		if fail != nil {
			_ = outF.Close()
			return DownloadStats{}, fail
		}
		if done {
			if err := outF.Sync(); err != nil {
				_ = outF.Close()
				return DownloadStats{}, err
			}
			// Compute SHA-256 of verified file
			if _, err := outF.Seek(0, io.SeekStart); err != nil {
				_ = outF.Close()
				return DownloadStats{}, err
			}
			shaHex, serr := computeFileSHA256(outF)
			_ = outF.Close()
			if serr != nil {
				return DownloadStats{}, serr
			}
			// Close remaining peer sockets
			sw.mu.Lock()
			for _, p := range sw.peers {
				_ = p.conn.Close()
			}
			sw.mu.Unlock()

			return DownloadStats{
				OK:          true,
				InfoHashHex: binx.HexEncodeLower(meta.InfoHash[:]),
				Pieces:      len(meta.Pieces),
				Bytes:       meta.Length,
				SHA256Hex:   shaHex,
				BannedPeers: banned,
			}, nil
		}
		if active == 0 {
			_ = outF.Close()
			return DownloadStats{}, errors.New("btx: all peers disconnected or banned before download completed")
		}

		select {
		case <-sw.notifyCh:
		case <-deadline.C:
			_ = outF.Close()
			return DownloadStats{}, errors.New("btx: download timed out")
		}
	}
}

func computeFileSHA256(r io.Reader) (string, error) {
	h := cryptox.NewSHA256()
	var buf [32 * 1024]byte
	for {
		n, err := r.Read(buf[:])
		if n > 0 {
			h.Update(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	sum := h.Final()
	return binx.HexEncodeLower(sum[:]), nil
}

// ---------- Seeder ----------

// Seeder serves verified pieces of a torrent file over BEP 3 Peer Wire.
type Seeder struct {
	meta     *TorrentMeta
	dataFile *os.File
	selfID   [20]byte
	mu       sync.Mutex
	fileMu   sync.Mutex
	ln       net.Listener
	closing  atomic.Bool
	wg       sync.WaitGroup
	conns    []net.Conn
	once     sync.Once
}

// NewSeeder creates a BEP 3 Seeder for meta and dataFile.
func NewSeeder(meta *TorrentMeta, dataFile *os.File) *Seeder {
	return &Seeder{
		meta:     meta,
		dataFile: dataFile,
		selfID:   randomPeerID(),
	}
}

// Serve accepts incoming leecher connections on ln until Shutdown.
func (s *Seeder) Serve(ln net.Listener) error {
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()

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
		s.mu.Lock()
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		s.wg.Add(1)
		go s.servePeer(c)
	}
}

// Shutdown stops accepting new peers and closes active sockets.
func (s *Seeder) Shutdown() {
	s.once.Do(func() {
		s.closing.Store(true)
		s.mu.Lock()
		ln := s.ln
		conns := append([]net.Conn(nil), s.conns...)
		s.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		for _, c := range conns {
			_ = c.Close()
		}
		s.wg.Wait()
	})
}

func (s *Seeder) servePeer(c net.Conn) {
	defer s.wg.Done()
	defer c.Close()

	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := readHandshake(c, s.meta.InfoHash); err != nil {
		return
	}
	hs := makeHandshake(s.meta.InfoHash, s.selfID)
	if err := writeAll(c, hs[:]); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})

	// Send full bitfield
	bfLen := (len(s.meta.Pieces) + 7) / 8
	bf := make([]byte, bfLen)
	for i := 0; i < len(s.meta.Pieces); i++ {
		bf[i/8] |= 1 << uint(7-(i%8))
	}
	if err := writePeerMsg(c, MsgBitfield, bf); err != nil {
		return
	}

	choked := true
	for {
		ka, id, payload, err := readPeerMsg(c)
		if err != nil {
			return
		}
		if ka {
			continue
		}
		switch id {
		case MsgInterested:
			if choked {
				choked = false
				if err := writePeerMsg(c, MsgUnchoke, nil); err != nil {
					return
				}
			}
		case MsgNotInterested:
			choked = true
		case MsgRequest:
			if choked || len(payload) != 12 {
				continue
			}
			pIdx := int(cborx.ReadBE32(payload[0:4]))
			begin := cborx.ReadBE32(payload[4:8])
			reqLen := cborx.ReadBE32(payload[8:12])
			if pIdx < 0 || pIdx >= len(s.meta.Pieces) || reqLen == 0 || reqLen > 128*1024 {
				return
			}
			off := int64(pIdx)*s.meta.PieceLength + int64(begin)
			if off < 0 || off+int64(reqLen) > s.meta.Length {
				return
			}
			msgPayload := make([]byte, 8+reqLen)
			cborx.WriteBE32(msgPayload[0:4], uint32(pIdx))
			cborx.WriteBE32(msgPayload[4:8], begin)
			s.fileMu.Lock()
			_, rerr := s.dataFile.ReadAt(msgPayload[8:], off)
			s.fileMu.Unlock()
			if rerr != nil && rerr != io.EOF {
				return
			}
			if err := writePeerMsg(c, MsgPiece, msgPayload); err != nil {
				return
			}
		}
	}
}

// CLI runs the bittorrent-peer command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: bittorrent-peer <bencode-hash|download|seed> ...\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "bencode-hash":
		if len(rest) != 1 {
			_, _ = io.WriteString(stderr, "usage: bittorrent-peer bencode-hash <TORRENT_FILE>\n")
			return 2
		}
		raw, err := os.ReadFile(rest[0])
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: read torrent: "+err.Error()+"\n")
			return 1
		}
		meta, err := ParseTorrent(raw)
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("info_hash", jsonx.StringVal(binx.HexEncodeLower(meta.InfoHash[:])))
		obj.ObjSet("name", jsonx.StringVal(meta.Name))
		obj.ObjSet("piece_length", jsonx.IntVal(meta.PieceLength))
		obj.ObjSet("length", jsonx.IntVal(meta.Length))
		obj.ObjSet("pieces", jsonx.IntVal(int64(len(meta.Pieces))))
		enc, _ := jsonx.EncodeCompact(obj)
		enc = append(enc, '\n')
		_, _ = stdout.Write(enc)
		return 0

	case "download":
		var torrentPath, outPath, trackerURL, listenAddr string
		timeoutMs := int64(20000)

		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--torrent":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				torrentPath = rest[i]
			case "--out":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				outPath = rest[i]
			case "--tracker":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				trackerURL = rest[i]
			case "--listen":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				listenAddr = rest[i]
			case "--timeout-ms":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "bittorrent-peer: invalid --timeout-ms\n")
					return 2
				}
				timeoutMs = v
			default:
				_, _ = io.WriteString(stderr, "bittorrent-peer: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if torrentPath == "" || outPath == "" {
			_, _ = io.WriteString(stderr, "bittorrent-peer: --torrent and --out are required\n")
			return 2
		}

		stats, err := Download(DownloadOpts{
			TorrentPath: torrentPath,
			OutPath:     outPath,
			TrackerURL:  trackerURL,
			ListenAddr:  listenAddr,
			ReadyOut:    stdout,
			Timeout:     time.Duration(timeoutMs) * time.Millisecond,
		})
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: "+err.Error()+"\n")
			return 1
		}

		obj := jsonx.ObjectVal()
		obj.ObjSet("ok", jsonx.BoolVal(stats.OK))
		obj.ObjSet("info_hash", jsonx.StringVal(stats.InfoHashHex))
		obj.ObjSet("pieces", jsonx.IntVal(int64(stats.Pieces)))
		obj.ObjSet("bytes", jsonx.IntVal(stats.Bytes))
		obj.ObjSet("sha256", jsonx.StringVal(stats.SHA256Hex))
		obj.ObjSet("banned_peers", jsonx.IntVal(int64(stats.BannedPeers)))
		enc, _ := jsonx.EncodeCompact(obj)
		enc = append(enc, '\n')
		_, _ = stdout.Write(enc)
		return 0

	case "seed":
		var torrentPath, dataPath, listenAddr, trackerURL string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--torrent":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				torrentPath = rest[i]
			case "--file":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				dataPath = rest[i]
			case "--listen":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				listenAddr = rest[i]
			case "--tracker":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				trackerURL = rest[i]
			default:
				_, _ = io.WriteString(stderr, "bittorrent-peer: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if torrentPath == "" || dataPath == "" || listenAddr == "" {
			_, _ = io.WriteString(stderr, "bittorrent-peer: --torrent, --file, and --listen are required\n")
			return 2
		}

		tBytes, err := os.ReadFile(torrentPath)
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: read torrent: "+err.Error()+"\n")
			return 1
		}
		meta, err := ParseTorrent(tBytes)
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: "+err.Error()+"\n")
			return 1
		}
		df, err := os.Open(dataPath)
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: open data file: "+err.Error()+"\n")
			return 1
		}
		defer df.Close()

		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: listen failed: "+err.Error()+"\n")
			return 1
		}

		seeder := NewSeeder(meta, df)
		if trackerURL != "" {
			port := 6881
			if ta, ok := ln.Addr().(*net.TCPAddr); ok {
				port = ta.Port
			}
			_, _ = announceTracker(trackerURL, meta.InfoHash, seeder.selfID, port, 0, 2*time.Second)
		}

		_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
		if f, ok := stdout.(*os.File); ok {
			_ = f.Sync()
		}

		errCh := make(chan error, 1)
		go func() {
			errCh <- seeder.Serve(ln)
		}()

		http1x.WaitGracefulShutdown(stdin, func() {
			seeder.Shutdown()
		})

		if serr := <-errCh; serr != nil {
			_, _ = io.WriteString(stderr, "bittorrent-peer: "+serr.Error()+"\n")
			return 1
		}
		return 0

	default:
		_, _ = io.WriteString(stderr, "bittorrent-peer: unknown subcommand: "+sub+"\n")
		return 2
	}
}
