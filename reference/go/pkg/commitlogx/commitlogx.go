package commitlogx

import (
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/respx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

const (
	recordHeaderSize = 16
	indexEntrySize   = 12
	maxRecordBytes   = 64 * 1024 * 1024
	maxOpenSegFiles  = 6
)

var (
	ErrOffsetOutOfRange = errors.New("OFFSET_OUT_OF_RANGE")
	ErrTopicNotFound    = errors.New("TOPIC_NOT_FOUND")
)

// Record represents a single committed log record.
type Record struct {
	Offset  uint64
	Payload []byte
}

// Config configures the commit-log Broker.
type Config struct {
	DataDir            string
	SegmentBytes       int64
	IndexIntervalBytes int64
	RetentionBytes     int64
}

type segment struct {
	baseOffset uint64
	nextOffset uint64
	logPath    string
	idxPath    string
	sizeBytes  int64
	idxCount   int64
	lastIdxPos int64
}

type openHandle struct {
	path string
	file *os.File
}

// PartitionLog manages segmented .log and sparse .index files for one partition.
type PartitionLog struct {
	mu                 sync.Mutex
	dir                string
	segmentBytes       int64
	indexIntervalBytes int64
	retentionBytes     int64

	segments   []*segment
	activeFile *os.File
	activeIdx  *os.File

	readCache []*openHandle
	waiters   []chan struct{}
}

func formatSegBaseOffset(off uint64) string {
	s := coreio.FormatUintDecimal(off)
	for len(s) < 20 {
		s = "0" + s
	}
	return s
}

func parseSegBaseOffset(name string) (uint64, bool) {
	if !strings.HasSuffix(name, ".log") {
		return 0, false
	}
	stem := strings.TrimSuffix(name, ".log")
	if len(stem) == 0 {
		return 0, false
	}
	v, ok := coreio.ParseUint64(stem)
	return v, ok
}

func openPartition(dir string, segBytes, idxInterval, retentionBytes int64) (*PartitionLog, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	res, err := walkx.Walk(dir, walkx.WalkOptions{NoIgnore: true, MaxDepth: 1})
	if err != nil {
		return nil, err
	}

	var bases []uint64
	for _, ent := range res.Entries {
		if ent.Kind != walkx.KindFile {
			continue
		}
		if base, ok := parseSegBaseOffset(ent.RelPath); ok {
			bases = append(bases, base)
		}
	}
	sortx.SortStable(bases, func(a, b uint64) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})

	p := &PartitionLog{
		dir:                dir,
		segmentBytes:       segBytes,
		indexIntervalBytes: idxInterval,
		retentionBytes:     retentionBytes,
	}

	if len(bases) == 0 {
		seg, af, ix, err := p.createSegment(0)
		if err != nil {
			return nil, err
		}
		p.segments = []*segment{seg}
		p.activeFile = af
		p.activeIdx = ix
		return p, nil
	}

	for i, base := range bases {
		logPath := filepath.Join(dir, formatSegBaseOffset(base)+".log")
		idxPath := filepath.Join(dir, formatSegBaseOffset(base)+".index")
		isLast := i == len(bases)-1
		seg, err := recoverSegment(logPath, idxPath, base, isLast)
		if err != nil {
			return nil, err
		}
		p.segments = append(p.segments, seg)
	}

	last := p.segments[len(p.segments)-1]
	af, err := os.OpenFile(last.logPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if _, err := af.Seek(last.sizeBytes, io.SeekStart); err != nil {
		_ = af.Close()
		return nil, err
	}
	ix, err := os.OpenFile(last.idxPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		_ = af.Close()
		return nil, err
	}
	p.activeFile = af
	p.activeIdx = ix
	return p, nil
}

func recoverSegment(logPath, idxPath string, base uint64, isLast bool) (*segment, error) {
	f, err := os.OpenFile(logPath, os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := st.Size()

	var validPos int64
	nextOff := base
	var hdr [recordHeaderSize]byte
	var crcInput [12]byte
	var idxEntries []byte

	for validPos+recordHeaderSize <= fileSize {
		if _, err := f.ReadAt(hdr[:], validPos); err != nil {
			break
		}
		recOff := cborx.ReadBE64(hdr[0:8])
		plen := cborx.ReadBE32(hdr[8:12])
		expCRC := cborx.ReadBE32(hdr[12:16])
		if plen > maxRecordBytes || validPos+recordHeaderSize+int64(plen) > fileSize {
			break
		}
		if recOff != nextOff {
			break
		}
		payload := make([]byte, plen)
		if plen > 0 {
			if _, err := f.ReadAt(payload, validPos+recordHeaderSize); err != nil {
				break
			}
		}
		copy(crcInput[:], hdr[0:12])
		h := crcx.NewCRC32()
		h.Update(crcInput[:])
		h.Update(payload)
		if h.Final() != expCRC {
			break
		}

		// Record index entry every 4KB or on first entry during rebuild
		if len(idxEntries) == 0 || validPos >= int64(len(idxEntries)/indexEntrySize)*4096 {
			var ie [indexEntrySize]byte
			cborx.WriteBE32(ie[0:4], uint32(recOff-base))
			cborx.WriteBE64(ie[4:12], uint64(validPos))
			idxEntries = append(idxEntries, ie[:]...)
		}

		validPos += recordHeaderSize + int64(plen)
		nextOff++
	}

	if validPos < fileSize {
		if err := f.Truncate(validPos); err != nil {
			return nil, err
		}
		_ = f.Sync()
	}

	// Ensure index is consistent if truncated or missing
	needIdxRebuild := validPos < fileSize
	var idxCount int64
	if !needIdxRebuild {
		if ist, ierr := os.Stat(idxPath); ierr != nil || (ist.Size()%indexEntrySize) != 0 {
			needIdxRebuild = true
		} else {
			idxCount = ist.Size() / indexEntrySize
		}
	}
	if needIdxRebuild {
		tmpIdx := idxPath + ".tmp"
		_ = os.WriteFile(tmpIdx, idxEntries, 0o644)
		_ = os.Rename(tmpIdx, idxPath)
		idxCount = int64(len(idxEntries) / indexEntrySize)
	}
	_ = isLast

	return &segment{
		baseOffset: base,
		nextOffset: nextOff,
		logPath:    logPath,
		idxPath:    idxPath,
		sizeBytes:  validPos,
		idxCount:   idxCount,
		lastIdxPos: validPos,
	}, nil
}

func (p *PartitionLog) createSegment(base uint64) (*segment, *os.File, *os.File, error) {
	stem := formatSegBaseOffset(base)
	logPath := filepath.Join(p.dir, stem+".log")
	idxPath := filepath.Join(p.dir, stem+".index")
	af, err := os.OpenFile(logPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, nil, nil, err
	}
	ix, err := os.OpenFile(idxPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		_ = af.Close()
		return nil, nil, nil, err
	}
	seg := &segment{
		baseOffset: base,
		nextOffset: base,
		logPath:    logPath,
		idxPath:    idxPath,
	}
	return seg, af, ix, nil
}

func writeAllFile(f *os.File, b []byte) error {
	for len(b) > 0 {
		n, err := f.Write(b)
		if n > 0 {
			b = b[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (p *PartitionLog) notifyWaitersLocked() {
	if len(p.waiters) == 0 {
		return
	}
	for _, ch := range p.waiters {
		close(ch)
	}
	p.waiters = nil
}

// Append appends payload to the partition, rolling segments and pruning retention as needed.
func (p *PartitionLog) Append(payload []byte) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	active := p.segments[len(p.segments)-1]
	if active.sizeBytes > 0 && active.sizeBytes >= p.segmentBytes {
		_ = p.activeFile.Sync()
		_ = p.activeFile.Close()
		_ = p.activeIdx.Sync()
		_ = p.activeIdx.Close()
		newSeg, af, ix, err := p.createSegment(active.nextOffset)
		if err != nil {
			return 0, err
		}
		p.segments = append(p.segments, newSeg)
		p.activeFile = af
		p.activeIdx = ix
		active = newSeg
		p.enforceRetentionLocked()
	}

	off := active.nextOffset
	frame := make([]byte, recordHeaderSize+len(payload))
	cborx.WriteBE64(frame[0:8], off)
	cborx.WriteBE32(frame[8:12], uint32(len(payload)))
	copy(frame[recordHeaderSize:], payload)
	h := crcx.NewCRC32()
	h.Update(frame[0:12])
	h.Update(payload)
	cborx.WriteBE32(frame[12:16], h.Final())

	pos := active.sizeBytes
	if err := writeAllFile(p.activeFile, frame); err != nil {
		return 0, err
	}
	active.sizeBytes += int64(len(frame))
	active.nextOffset++

	if active.idxCount == 0 || pos-active.lastIdxPos >= p.indexIntervalBytes {
		var ie [indexEntrySize]byte
		cborx.WriteBE32(ie[0:4], uint32(off-active.baseOffset))
		cborx.WriteBE64(ie[4:12], uint64(pos))
		if err := writeAllFile(p.activeIdx, ie[:]); err == nil {
			active.idxCount++
			active.lastIdxPos = pos
		}
	}

	p.notifyWaitersLocked()
	return off, nil
}

func (p *PartitionLog) enforceRetentionLocked() {
	if p.retentionBytes <= 0 {
		return
	}
	var total int64
	for _, s := range p.segments {
		total += s.sizeBytes
	}
	for len(p.segments) > 1 && total > p.retentionBytes {
		old := p.segments[0]
		p.segments = p.segments[1:]
		total -= old.sizeBytes
		p.closeCachedHandleLocked(old.logPath)
		p.closeCachedHandleLocked(old.idxPath)
		_ = os.Remove(old.logPath)
		_ = os.Remove(old.idxPath)
	}
}

func (p *PartitionLog) closeCachedHandleLocked(path string) {
	for i := 0; i < len(p.readCache); i++ {
		if p.readCache[i].path == path {
			_ = p.readCache[i].file.Close()
			p.readCache = append(p.readCache[:i], p.readCache[i+1:]...)
			return
		}
	}
}

func (p *PartitionLog) openReadHandleLocked(path string) (*os.File, error) {
	active := p.segments[len(p.segments)-1]
	if path == active.logPath && p.activeFile != nil {
		return p.activeFile, nil
	}
	if path == active.idxPath && p.activeIdx != nil {
		return p.activeIdx, nil
	}
	for i, h := range p.readCache {
		if h.path == path {
			// Move to end (MRU)
			p.readCache = append(append(p.readCache[:i], p.readCache[i+1:]...), h)
			return h.file, nil
		}
	}
	if len(p.readCache) >= maxOpenSegFiles {
		ev := p.readCache[0]
		p.readCache = p.readCache[1:]
		_ = ev.file.Close()
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p.readCache = append(p.readCache, &openHandle{path: path, file: f})
	return f, nil
}

func (p *PartitionLog) locateRecordLocked(target uint64) (segIdx int, filePos int64, ok bool) {
	lo, hi := 0, len(p.segments)-1
	segIdx = -1
	for lo <= hi {
		mid := (lo + hi) / 2
		if p.segments[mid].baseOffset <= target {
			segIdx = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if segIdx < 0 {
		return 0, 0, false
	}
	seg := p.segments[segIdx]
	if target >= seg.nextOffset {
		return 0, 0, false
	}

	var startPos int64
	if seg.idxCount > 0 {
		ixf, err := p.openReadHandleLocked(seg.idxPath)
		if err == nil {
			relTarget := uint32(target - seg.baseOffset)
			ilo, ihi := int64(0), seg.idxCount-1
			var bestIdx int64 = -1
			var ie [indexEntrySize]byte
			for ilo <= ihi {
				imid := (ilo + ihi) / 2
				if _, rerr := ixf.ReadAt(ie[:], imid*indexEntrySize); rerr != nil {
					break
				}
				rel := cborx.ReadBE32(ie[0:4])
				if rel <= relTarget {
					bestIdx = imid
					ilo = imid + 1
				} else {
					ihi = imid - 1
				}
			}
			if bestIdx >= 0 {
				if _, rerr := ixf.ReadAt(ie[:], bestIdx*indexEntrySize); rerr == nil {
					startPos = int64(cborx.ReadBE64(ie[4:12]))
				}
			}
		}
	}

	lf, err := p.openReadHandleLocked(seg.logPath)
	if err != nil {
		return 0, 0, false
	}
	pos := startPos
	var hdr [recordHeaderSize]byte
	for pos+recordHeaderSize <= seg.sizeBytes {
		if _, err := lf.ReadAt(hdr[:], pos); err != nil {
			return 0, 0, false
		}
		recOff := cborx.ReadBE64(hdr[0:8])
		plen := cborx.ReadBE32(hdr[8:12])
		if recOff == target {
			return segIdx, pos, true
		}
		if recOff > target {
			return 0, 0, false
		}
		pos += recordHeaderSize + int64(plen)
	}
	return 0, 0, false
}

// Fetch reads up to maxRecords starting at offset directly from disk segments.
func (p *PartitionLog) Fetch(offset uint64, maxRecords int, waitMs int64, stop <-chan struct{}) ([]Record, error) {
	if maxRecords <= 0 {
		maxRecords = 1
	}

	for {
		p.mu.Lock()
		baseOff := p.segments[0].baseOffset
		hwm := p.segments[len(p.segments)-1].nextOffset
		if offset < baseOff || offset > hwm {
			p.mu.Unlock()
			return nil, ErrOffsetOutOfRange
		}
		if offset < hwm {
			recs, err := p.readFromLocked(offset, maxRecords)
			p.mu.Unlock()
			return recs, err
		}
		if waitMs <= 0 {
			p.mu.Unlock()
			return nil, nil
		}
		ch := make(chan struct{})
		p.waiters = append(p.waiters, ch)
		p.mu.Unlock()

		t := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
		select {
		case <-ch:
			t.Stop()
			waitMs = 0 // check once more after wakeup
		case <-t.C:
			return nil, nil
		case <-stop:
			t.Stop()
			return nil, nil
		}
	}
}

func (p *PartitionLog) readFromLocked(startOffset uint64, maxRecords int) ([]Record, error) {
	segIdx, pos, ok := p.locateRecordLocked(startOffset)
	if !ok {
		return nil, ErrOffsetOutOfRange
	}
	out := make([]Record, 0, maxRecords)
	var hdr [recordHeaderSize]byte
	for len(out) < maxRecords && segIdx < len(p.segments) {
		seg := p.segments[segIdx]
		lf, err := p.openReadHandleLocked(seg.logPath)
		if err != nil {
			return nil, err
		}
		for len(out) < maxRecords && pos+recordHeaderSize <= seg.sizeBytes {
			if _, err := lf.ReadAt(hdr[:], pos); err != nil {
				return nil, err
			}
			recOff := cborx.ReadBE64(hdr[0:8])
			plen := cborx.ReadBE32(hdr[8:12])
			payload := make([]byte, plen)
			if plen > 0 {
				if _, err := lf.ReadAt(payload, pos+recordHeaderSize); err != nil {
					return nil, err
				}
			}
			out = append(out, Record{Offset: recOff, Payload: payload})
			pos += recordHeaderSize + int64(plen)
		}
		segIdx++
		pos = 0
	}
	return out, nil
}

func (p *PartitionLog) Info() (baseOffset, highWatermark uint64, segCount int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.segments[0].baseOffset, p.segments[len(p.segments)-1].nextOffset, len(p.segments)
}

func (p *PartitionLog) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notifyWaitersLocked()
	if p.activeFile != nil {
		_ = p.activeFile.Sync()
		_ = p.activeFile.Close()
		p.activeFile = nil
	}
	if p.activeIdx != nil {
		_ = p.activeIdx.Sync()
		_ = p.activeIdx.Close()
		p.activeIdx = nil
	}
	for _, h := range p.readCache {
		_ = h.file.Close()
	}
	p.readCache = nil
}

// TopicLog groups partitions for a single topic.
type TopicLog struct {
	Name       string
	Partitions []*PartitionLog
}

// ConsumerGroupStore persists consumer group committed offsets via #47 walx.
type ConsumerGroupStore struct {
	wal *walx.DB
}

func OpenConsumerGroupStore(dir string) (*ConsumerGroupStore, error) {
	db, err := walx.Open(dir, walx.Options{MaxSegBytes: 1024 * 1024})
	if err != nil {
		return nil, err
	}
	return &ConsumerGroupStore{wal: db}, nil
}

func (s *ConsumerGroupStore) CommitOffset(group, topic string, partition int, offset int64) error {
	key := group + "|" + topic + "|" + coreio.FormatIntDecimal(int64(partition))
	return s.wal.Put(key, []byte(coreio.FormatIntDecimal(offset)), true)
}

func (s *ConsumerGroupStore) GetOffset(group, topic string, partition int) int64 {
	key := group + "|" + topic + "|" + coreio.FormatIntDecimal(int64(partition))
	val, err := s.wal.Get(key)
	if err != nil {
		return -1
	}
	n, ok := coreio.ParseInt64(string(val))
	if !ok {
		return -1
	}
	return n
}

func (s *ConsumerGroupStore) Close() {
	_ = s.wal.Sync()
	_ = s.wal.Close()
}

// Broker coordinates topics, partitions, consumer offsets, and RESP2 networking.
type Broker struct {
	cfg     Config
	mu      sync.RWMutex
	topics  *mapx.Map[string, *TopicLog]
	offsets *ConsumerGroupStore

	lnMu      sync.Mutex
	ln        net.Listener
	closing   atomic.Bool
	stopCh    chan struct{}
	connWg    sync.WaitGroup
	connMu    sync.Mutex
	active    []net.Conn
	closeOnce sync.Once
}

// OpenBroker initializes or recovers a commit-log Broker.
func OpenBroker(cfg Config) (*Broker, error) {
	_ = logx.LevelInfo
	if cfg.DataDir == "" {
		return nil, errors.New("commitlogx: empty data-dir")
	}
	if cfg.SegmentBytes <= 0 {
		cfg.SegmentBytes = 262144
	}
	if cfg.IndexIntervalBytes <= 0 {
		cfg.IndexIntervalBytes = 4096
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}

	offStore, err := OpenConsumerGroupStore(filepath.Join(cfg.DataDir, "_offsets"))
	if err != nil {
		return nil, err
	}

	b := &Broker{
		cfg:     cfg,
		topics:  mapx.NewStringMap[*TopicLog](),
		offsets: offStore,
		stopCh:  make(chan struct{}),
	}

	// Discover existing topics and partitions
	topRes, err := walkx.Walk(cfg.DataDir, walkx.WalkOptions{NoIgnore: true, MaxDepth: 1})
	if err == nil {
		for _, ent := range topRes.Entries {
			if ent.Kind != walkx.KindDir || ent.RelPath == "_offsets" || ent.RelPath == "." {
				continue
			}
			topicName := ent.RelPath
			topicDir := filepath.Join(cfg.DataDir, topicName)
			partRes, perr := walkx.Walk(topicDir, walkx.WalkOptions{NoIgnore: true, MaxDepth: 1})
			if perr != nil {
				continue
			}
			var partIDs []int
			for _, pent := range partRes.Entries {
				if pent.Kind != walkx.KindDir {
					continue
				}
				if pid, ok := coreio.ParseInt64(pent.RelPath); ok && pid >= 0 {
					partIDs = append(partIDs, int(pid))
				}
			}
			if len(partIDs) == 0 {
				continue
			}
			sortx.SortStable(partIDs, func(a, b int) int { return a - b })
			tl := &TopicLog{Name: topicName, Partitions: make([]*PartitionLog, len(partIDs))}
			for idx, pid := range partIDs {
				p, oerr := openPartition(filepath.Join(topicDir, coreio.FormatIntDecimal(int64(pid))), cfg.SegmentBytes, cfg.IndexIntervalBytes, cfg.RetentionBytes)
				if oerr != nil {
					b.Close(time.Second)
					return nil, oerr
				}
				tl.Partitions[idx] = p
			}
			b.topics.Put(topicName, tl)
		}
	}

	return b, nil
}

func (b *Broker) CreateTopic(topic string, partitions int) error {
	if topic == "" || topic == "_offsets" || partitions < 1 {
		return errors.New("invalid topic or partition count")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, exists := b.topics.Get(topic); exists {
		return nil
	}
	tl := &TopicLog{Name: topic, Partitions: make([]*PartitionLog, partitions)}
	for i := 0; i < partitions; i++ {
		pDir := filepath.Join(b.cfg.DataDir, topic, coreio.FormatIntDecimal(int64(i)))
		p, err := openPartition(pDir, b.cfg.SegmentBytes, b.cfg.IndexIntervalBytes, b.cfg.RetentionBytes)
		if err != nil {
			return err
		}
		tl.Partitions[i] = p
	}
	b.topics.Put(topic, tl)
	return nil
}

func (b *Broker) getPartition(topic string, part int) (*PartitionLog, error) {
	b.mu.RLock()
	tl, ok := b.topics.Get(topic)
	b.mu.RUnlock()
	if !ok || part < 0 || part >= len(tl.Partitions) {
		return nil, ErrTopicNotFound
	}
	return tl.Partitions[part], nil
}

func (b *Broker) Append(topic string, partition int, payload []byte) (uint64, error) {
	p, err := b.getPartition(topic, partition)
	if err != nil {
		return 0, err
	}
	return p.Append(payload)
}

func (b *Broker) Fetch(topic string, partition int, offset uint64, maxRecords int, waitMs int64) ([]Record, error) {
	p, err := b.getPartition(topic, partition)
	if err != nil {
		return nil, err
	}
	return p.Fetch(offset, maxRecords, waitMs, b.stopCh)
}

func (b *Broker) CommitOffset(group, topic string, partition int, offset int64) error {
	return b.offsets.CommitOffset(group, topic, partition, offset)
}

func (b *Broker) GetOffset(group, topic string, partition int) int64 {
	return b.offsets.GetOffset(group, topic, partition)
}

func (b *Broker) Serve(ln net.Listener) error {
	b.lnMu.Lock()
	b.ln = ln
	b.lnMu.Unlock()

	for {
		c, err := ln.Accept()
		if err != nil {
			if b.closing.Load() {
				return nil
			}
			return err
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		b.connMu.Lock()
		b.active = append(b.active, c)
		b.connMu.Unlock()
		b.connWg.Add(1)
		go func(conn net.Conn) {
			defer b.connWg.Done()
			defer func() {
				b.connMu.Lock()
				for i, ac := range b.active {
					if ac == conn {
						last := len(b.active) - 1
						b.active[i] = b.active[last]
						b.active[last] = nil
						b.active = b.active[:last]
						break
					}
				}
				b.connMu.Unlock()
			}()
			b.handleConn(conn)
		}(c)
	}
}

func (b *Broker) Close(grace time.Duration) {
	b.closeOnce.Do(func() {
		b.closing.Store(true)
		close(b.stopCh)
		b.lnMu.Lock()
		ln := b.ln
		b.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		if grace <= 0 {
			grace = 1500 * time.Millisecond
		}
		done := make(chan struct{})
		go func() {
			b.connWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(grace):
			b.connMu.Lock()
			conns := append([]net.Conn(nil), b.active...)
			b.connMu.Unlock()
			for _, c := range conns {
				_ = c.Close()
			}
			<-done
		}

		b.mu.Lock()
		b.topics.ForEach(func(_ string, tl *TopicLog) {
			for _, p := range tl.Partitions {
				p.Close()
			}
		})
		b.mu.Unlock()
		b.offsets.Close()
	})
}

func (b *Broker) handleConn(conn net.Conn) {
	defer conn.Close()
	var buf []byte
	tmp := make([]byte, 32*1024)

	for {
		n, err := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				val, complete, derr := respx.DecodeRESP(&buf)
				if derr != nil {
					_, _ = conn.Write(respx.EncodeRESP(respx.Value{Kind: respx.KindError, Str: "ERR " + derr.Error()}))
					return
				}
				if !complete {
					break
				}
				rep := b.execRESP(val)
				if _, werr := conn.Write(respx.EncodeRESP(rep)); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (b *Broker) execRESP(val respx.Value) respx.Value {
	if val.Kind != respx.KindArray || len(val.Arr) == 0 {
		return respx.Value{Kind: respx.KindError, Str: "ERR expected array command"}
	}
	args := make([][]byte, len(val.Arr))
	for i, el := range val.Arr {
		switch el.Kind {
		case respx.KindBulkString:
			args[i] = el.Bytes
		case respx.KindSimpleString:
			args[i] = []byte(el.Str)
		case respx.KindInteger:
			args[i] = []byte(coreio.FormatIntDecimal(el.Int))
		default:
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid arg type"}
		}
	}
	cmd := strings.ToUpper(string(args[0]))
	switch cmd {
	case "CREATE":
		if len(args) != 3 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: CREATE topic partitions"}
		}
		parts, ok := coreio.ParseInt64(string(args[2]))
		if !ok || parts < 1 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid partition count"}
		}
		if err := b.CreateTopic(string(args[1]), int(parts)); err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}

	case "PRODUCE":
		if len(args) != 4 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: PRODUCE topic partition payload"}
		}
		part, ok := coreio.ParseInt64(string(args[2]))
		if !ok || part < 0 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid partition"}
		}
		off, err := b.Append(string(args[1]), int(part), args[3])
		if err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		return respx.Value{Kind: respx.KindInteger, Int: int64(off)}

	case "FETCH":
		if len(args) < 5 || len(args) > 6 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: FETCH topic partition offset max_records [wait_ms]"}
		}
		part, ok1 := coreio.ParseInt64(string(args[2]))
		off, ok2 := coreio.ParseUint64(string(args[3]))
		maxRec, ok3 := coreio.ParseInt64(string(args[4]))
		if !ok1 || !ok2 || !ok3 || part < 0 || maxRec < 1 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid FETCH args"}
		}
		var waitMs int64
		if len(args) == 6 {
			w, okW := coreio.ParseInt64(string(args[5]))
			if !okW || w < 0 {
				return respx.Value{Kind: respx.KindError, Str: "ERR invalid wait_ms"}
			}
			waitMs = w
		}
		recs, err := b.Fetch(string(args[1]), int(part), off, int(maxRec), waitMs)
		if err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		arr := make([]respx.Value, 0, len(recs)*2)
		for _, r := range recs {
			arr = append(arr,
				respx.Value{Kind: respx.KindInteger, Int: int64(r.Offset)},
				respx.Value{Kind: respx.KindBulkString, Bytes: r.Payload},
			)
		}
		return respx.Value{Kind: respx.KindArray, Arr: arr}

	case "COMMIT":
		if len(args) != 5 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: COMMIT group topic partition offset"}
		}
		part, ok1 := coreio.ParseInt64(string(args[3]))
		off, ok2 := coreio.ParseInt64(string(args[4]))
		if !ok1 || !ok2 || part < 0 || off < 0 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid COMMIT args"}
		}
		if err := b.CommitOffset(string(args[1]), string(args[2]), int(part), off); err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		return respx.Value{Kind: respx.KindSimpleString, Str: "OK"}

	case "OFFSET":
		if len(args) != 4 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: OFFSET group topic partition"}
		}
		part, ok1 := coreio.ParseInt64(string(args[3]))
		if !ok1 || part < 0 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid partition"}
		}
		off := b.GetOffset(string(args[1]), string(args[2]), int(part))
		return respx.Value{Kind: respx.KindInteger, Int: off}

	case "INFO":
		if len(args) != 3 {
			return respx.Value{Kind: respx.KindError, Str: "ERR usage: INFO topic partition"}
		}
		part, ok1 := coreio.ParseInt64(string(args[2]))
		if !ok1 || part < 0 {
			return respx.Value{Kind: respx.KindError, Str: "ERR invalid partition"}
		}
		p, err := b.getPartition(string(args[1]), int(part))
		if err != nil {
			return respx.Value{Kind: respx.KindError, Str: "ERR " + err.Error()}
		}
		base, hwm, sc := p.Info()
		return respx.Value{
			Kind: respx.KindArray,
			Arr: []respx.Value{
				{Kind: respx.KindInteger, Int: int64(base)},
				{Kind: respx.KindInteger, Int: int64(hwm)},
				{Kind: respx.KindInteger, Int: int64(sc)},
			},
		}

	default:
		return respx.Value{Kind: respx.KindError, Str: "ERR unknown command " + cmd}
	}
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

// CLI runs the commit-log command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	cfg := Config{
		SegmentBytes:       262144,
		IndexIntervalBytes: 4096,
		RetentionBytes:     0,
	}

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "commit-log: --listen requires value\n")
				return 2
			}
			listenAddr = args[i]
		case "--data-dir":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "commit-log: --data-dir requires value\n")
				return 2
			}
			cfg.DataDir = args[i]
		case "--segment-bytes":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "commit-log: invalid --segment-bytes\n")
				return 2
			}
			cfg.SegmentBytes = v
		case "--index-interval-bytes":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v <= 0 {
				_, _ = io.WriteString(stderr, "commit-log: invalid --index-interval-bytes\n")
				return 2
			}
			cfg.IndexIntervalBytes = v
		case "--retention-bytes":
			i++
			if i >= len(args) {
				return 2
			}
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "commit-log: invalid --retention-bytes\n")
				return 2
			}
			cfg.RetentionBytes = v
		default:
			_, _ = io.WriteString(stderr, "commit-log: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || cfg.DataDir == "" {
		_, _ = io.WriteString(stderr, "usage: commit-log --listen <ADDR> --data-dir <DIR>\n")
		return 2
	}

	broker, err := OpenBroker(cfg)
	if err != nil {
		_, _ = io.WriteString(stderr, "commit-log: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		broker.Close(time.Second)
		_, _ = io.WriteString(stderr, "commit-log: "+err.Error()+"\n")
		return 1
	}

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- broker.Serve(ln)
	}()

	waitGracefulShutdown(stdin, func() {
		broker.Close(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "commit-log: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
