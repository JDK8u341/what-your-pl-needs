package streamx

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/chronox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/commitlogx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/respx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = logx.LevelInfo
	_ = walx.DefaultMaxSegBytes
	_ = commitlogx.ErrOffsetOutOfRange
}

type WindowKind uint8

const (
	WindowTumbling WindowKind = iota + 1
	WindowSliding
	WindowSession
)

func ParseWindowKind(s string) (WindowKind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "tumbling":
		return WindowTumbling, nil
	case "sliding":
		return WindowSliding, nil
	case "session":
		return WindowSession, nil
	default:
		return 0, errors.New("streamx: invalid window kind: " + s)
	}
}

type Config struct {
	WindowKind        WindowKind
	SizeMs            int64
	SlideMs           int64
	GapMs             int64
	MaxOOOMs          int64
	AllowedLatenessMs int64
	CheckpointDir     string
	CheckpointEvery   int64
	Resume            bool
	StopAfter         int64
}

type WindowAgg struct {
	Key     string
	StartMs int64
	EndMs   int64
	Count   int64
	Sum     float64
	Min     float64
	Max     float64
	active  bool
}

func (w *WindowAgg) merge(other *WindowAgg) {
	if other.StartMs < w.StartMs {
		w.StartMs = other.StartMs
	}
	if other.EndMs > w.EndMs {
		w.EndMs = other.EndMs
	}
	w.Count += other.Count
	w.Sum += other.Sum
	if other.Min < w.Min {
		w.Min = other.Min
	}
	if other.Max > w.Max {
		w.Max = other.Max
	}
}

func (w *WindowAgg) toJSONLine() string {
	var b []byte
	b = append(b, `{"key":`...)
	b = jsonx.AppendEscapedString(b, w.Key)
	b = append(b, `,"window_start_ms":`...)
	b = coreio.AppendIntDecimal(b, w.StartMs)
	b = append(b, `,"window_end_ms":`...)
	b = coreio.AppendIntDecimal(b, w.EndMs)
	b = append(b, `,"count":`...)
	b = coreio.AppendIntDecimal(b, w.Count)
	b = append(b, `,"sum":`...)
	b = append(b, strconv.FormatFloat(w.Sum, 'g', -1, 64)...)
	b = append(b, `,"min":`...)
	b = append(b, strconv.FormatFloat(w.Min, 'g', -1, 64)...)
	b = append(b, `,"max":`...)
	b = append(b, strconv.FormatFloat(w.Max, 'g', -1, 64)...)
	b = append(b, "}\n"...)
	return string(b)
}

func lateEventJSONLine(key string, tsMs int64, val float64, wmMs int64) string {
	var b []byte
	b = append(b, `{"key":`...)
	b = jsonx.AppendEscapedString(b, key)
	b = append(b, `,"ts_ms":`...)
	b = coreio.AppendIntDecimal(b, tsMs)
	b = append(b, `,"val":`...)
	b = append(b, strconv.FormatFloat(val, 'g', -1, 64)...)
	b = append(b, `,"watermark_ms":`...)
	b = coreio.AppendIntDecimal(b, wmMs)
	b = append(b, "}\n"...)
	return string(b)
}

// ParseEventTSMs parses an integer millisecond epoch OR an RFC 3339 timestamp with fractional ms via #36 chronox.
func ParseEventTSMs(v *jsonx.Value) (int64, error) {
	if v == nil {
		return 0, errors.New("streamx: missing ts")
	}
	if v.Kind == jsonx.KindNumber {
		n, ok := coreio.ParseInt64(v.NumRaw)
		if !ok {
			return 0, errors.New("streamx: invalid int64 ts")
		}
		return n, nil
	}
	if v.Kind == jsonx.KindString {
		s := v.Str
		sec, _, err := chronox.ParseRFC3339(s)
		if err != nil {
			return 0, err
		}
		var fracMs int64
		if dot := strings.IndexByte(s, '.'); dot >= 0 {
			i := dot + 1
			var digits [3]byte
			d := 0
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				if d < 3 {
					digits[d] = s[i]
					d++
				}
				i++
			}
			for d < 3 {
				digits[d] = '0'
				d++
			}
			fracMs = int64(digits[0]-'0')*100 + int64(digits[1]-'0')*10 + int64(digits[2]-'0')
		}
		return sec*1000 + fracMs, nil
	}
	return 0, errors.New("streamx: unsupported ts type")
}

// WatermarkTracker maintains a monotonic event-time watermark.
type WatermarkTracker struct {
	MaxOOOMs    int64
	HasEvents   bool
	MaxEventMs  int64
	WatermarkMs int64
}

func NewWatermarkTracker(maxOOOMs int64) *WatermarkTracker {
	return &WatermarkTracker{
		MaxOOOMs:    maxOOOMs,
		MaxEventMs:  math.MinInt64,
		WatermarkMs: math.MinInt64,
	}
}

func (wt *WatermarkTracker) Observe(eventMs int64) (advanced bool, newWM int64) {
	if !wt.HasEvents || eventMs > wt.MaxEventMs {
		wt.HasEvents = true
		wt.MaxEventMs = eventMs
		cand := eventMs - wt.MaxOOOMs
		if wt.WatermarkMs == math.MinInt64 || cand > wt.WatermarkMs {
			wt.WatermarkMs = cand
			return true, cand
		}
	}
	return false, wt.WatermarkMs
}

func floorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

// Processor is a stateful event-time streaming window processor with watermark eviction and checkpointing.
type Processor struct {
	cfg             Config
	wt              *WatermarkTracker
	winMap          *mapx.Map[string, *WindowAgg]       // for tumbling/sliding
	sessions        *mapx.Map[string, []*WindowAgg]     // for session
	expHeap         *bitpackx.MinHeap[*WindowAgg]
	activeCount     int
	eventsProcessed int64
	inputOffset     int64
	outWriter       io.Writer
	lateWriter      io.Writer
	outFile         *os.File
	lateFile        *os.File
	outBytes        int64
	lateBytes       int64
}

func NewProcessor(cfg Config, outW, lateW io.Writer, outFile, lateFile *os.File) *Processor {
	p := &Processor{
		cfg:        cfg,
		wt:         NewWatermarkTracker(cfg.MaxOOOMs),
		winMap:     mapx.NewStringMap[*WindowAgg](),
		sessions:   mapx.NewStringMap[[]*WindowAgg](),
		outWriter:  outW,
		lateWriter: lateW,
		outFile:    outFile,
		lateFile:   lateFile,
		expHeap: bitpackx.NewMinHeap[*WindowAgg](func(a, b *WindowAgg) bool {
			return a.EndMs < b.EndMs
		}),
	}
	return p
}

func fixedWinKey(key string, startMs, endMs int64) string {
	return key + "\x00" + coreio.FormatIntDecimal(startMs) + "\x00" + coreio.FormatIntDecimal(endMs)
}

func (p *Processor) addFixedWindowEvent(key string, tsMs int64, val float64, startMs, endMs int64) bool {
	if p.wt.HasEvents && endMs+p.cfg.AllowedLatenessMs <= p.wt.WatermarkMs {
		return false
	}
	wk := fixedWinKey(key, startMs, endMs)
	w, ok := p.winMap.Get(wk)
	if !ok {
		w = &WindowAgg{
			Key:     key,
			StartMs: startMs,
			EndMs:   endMs,
			Count:   1,
			Sum:     val,
			Min:     val,
			Max:     val,
			active:  true,
		}
		p.winMap.Put(wk, w)
		p.expHeap.Push(w)
		p.activeCount++
	} else {
		w.Count++
		w.Sum += val
		if val < w.Min {
			w.Min = val
		}
		if val > w.Max {
			w.Max = val
		}
	}
	return true
}

func (p *Processor) addSessionEvent(key string, tsMs int64, val float64) {
	newStart := tsMs
	newEnd := tsMs + p.cfg.GapMs
	if p.wt.HasEvents && newEnd+p.cfg.AllowedLatenessMs <= p.wt.WatermarkMs {
		p.emitLate(key, tsMs, val, p.wt.WatermarkMs)
		return
	}

	curList, _ := p.sessions.Get(key)
	merged := &WindowAgg{
		Key:     key,
		StartMs: newStart,
		EndMs:   newEnd,
		Count:   1,
		Sum:     val,
		Min:     val,
		Max:     val,
		active:  true,
	}
	var remaining []*WindowAgg
	for _, s := range curList {
		if !s.active {
			continue
		}
		if s.EndMs >= merged.StartMs && merged.EndMs >= s.StartMs {
			s.active = false
			p.activeCount--
			merged.merge(s)
		} else {
			remaining = append(remaining, s)
		}
	}
	remaining = append(remaining, merged)
	sortx.SortStable(remaining, func(a, b *WindowAgg) int {
		if a.StartMs < b.StartMs {
			return -1
		}
		if a.StartMs > b.StartMs {
			return 1
		}
		return 0
	})
	p.sessions.Put(key, remaining)
	p.expHeap.Push(merged)
	p.activeCount++
}

func (p *Processor) emitLate(key string, tsMs int64, val float64, wmMs int64) {
	if p.lateWriter == nil {
		return
	}
	line := lateEventJSONLine(key, tsMs, val, wmMs)
	n, _ := io.WriteString(p.lateWriter, line)
	p.lateBytes += int64(n)
}

func (p *Processor) emitWindow(w *WindowAgg) {
	if p.outWriter == nil {
		return
	}
	line := w.toJSONLine()
	n, _ := io.WriteString(p.outWriter, line)
	p.outBytes += int64(n)
}

func (p *Processor) evictExpired(wmMs int64, flushAll bool) {
	var expired []*WindowAgg
	for p.expHeap.Len() > 0 {
		top := p.expHeap.Peek()
		if !top.active {
			p.expHeap.Pop()
			continue
		}
		if !flushAll && top.EndMs+p.cfg.AllowedLatenessMs > wmMs {
			break
		}
		p.expHeap.Pop()
		top.active = false
		p.activeCount--
		expired = append(expired, top)
		if p.cfg.WindowKind == WindowSession {
			curList, _ := p.sessions.Get(top.Key)
			var kept []*WindowAgg
			for _, s := range curList {
				if s.active {
					kept = append(kept, s)
				}
			}
			if len(kept) == 0 {
				p.sessions.Delete(top.Key)
			} else {
				p.sessions.Put(top.Key, kept)
			}
		} else {
			p.winMap.Delete(fixedWinKey(top.Key, top.StartMs, top.EndMs))
		}
	}

	if len(expired) == 0 {
		return
	}
	sortx.SortStable(expired, func(a, b *WindowAgg) int {
		if a.EndMs != b.EndMs {
			if a.EndMs < b.EndMs {
				return -1
			}
			return 1
		}
		if a.StartMs != b.StartMs {
			if a.StartMs < b.StartMs {
				return -1
			}
			return 1
		}
		return coreio.CompareStrings(a.Key, b.Key)
	})
	for _, w := range expired {
		p.emitWindow(w)
	}
}

// ProcessLine parses and processes one JSONL event line.
func (p *Processor) ProcessLine(line []byte) error {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	v, err := jsonx.Parse(trimmed, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		return errors.New("streamx: invalid JSON event object")
	}
	kv, ok1 := v.ObjGet("key")
	tsv, ok2 := v.ObjGet("ts")
	valv, ok3 := v.ObjGet("val")
	if !ok1 || kv.Kind != jsonx.KindString || !ok2 || !ok3 || valv.Kind != jsonx.KindNumber {
		return errors.New("streamx: event requires key, ts, and numeric val")
	}
	tsMs, err := ParseEventTSMs(tsv)
	if err != nil {
		return err
	}
	val, err := strconv.ParseFloat(valv.NumRaw, 64)
	if err != nil {
		return err
	}

	p.eventsProcessed++
	switch p.cfg.WindowKind {
	case WindowTumbling:
		start := floorDiv(tsMs, p.cfg.SizeMs) * p.cfg.SizeMs
		end := start + p.cfg.SizeMs
		if !p.addFixedWindowEvent(kv.Str, tsMs, val, start, end) {
			p.emitLate(kv.Str, tsMs, val, p.wt.WatermarkMs)
		}
	case WindowSliding:
		lastStart := floorDiv(tsMs, p.cfg.SlideMs) * p.cfg.SlideMs
		addedAny := false
		for s := lastStart; s+p.cfg.SizeMs > tsMs; s -= p.cfg.SlideMs {
			if p.addFixedWindowEvent(kv.Str, tsMs, val, s, s+p.cfg.SizeMs) {
				addedAny = true
			}
		}
		if !addedAny && p.wt.HasEvents {
			p.emitLate(kv.Str, tsMs, val, p.wt.WatermarkMs)
		}
	case WindowSession:
		p.addSessionEvent(kv.Str, tsMs, val)
	}

	if adv, newWM := p.wt.Observe(tsMs); adv {
		p.evictExpired(newWM, false)
	}
	return nil
}

// FlushEOF flushes all remaining active windows at final watermark +INF.
func (p *Processor) FlushEOF() {
	p.evictExpired(0, true)
}

// ---------- Atomic Checkpoint Persistence ----------

const ckptMagic = "WYPNCKP1"

func writeLE32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}
func readLE32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func (p *Processor) SaveCheckpoint() error {
	if p.cfg.CheckpointDir == "" {
		return nil
	}
	if err := os.MkdirAll(p.cfg.CheckpointDir, 0o755); err != nil {
		return err
	}
	if p.outFile != nil {
		_ = p.outFile.Sync()
	}
	if p.lateFile != nil {
		_ = p.lateFile.Sync()
	}

	obj := jsonx.ObjectVal()
	obj.ObjSet("input_offset", jsonx.IntVal(p.inputOffset))
	obj.ObjSet("events_processed", jsonx.IntVal(p.eventsProcessed))
	obj.ObjSet("out_bytes", jsonx.IntVal(p.outBytes))
	obj.ObjSet("late_bytes", jsonx.IntVal(p.lateBytes))
	obj.ObjSet("has_events", jsonx.BoolVal(p.wt.HasEvents))
	obj.ObjSet("max_event_ms", jsonx.IntVal(p.wt.MaxEventMs))
	obj.ObjSet("watermark_ms", jsonx.IntVal(p.wt.WatermarkMs))

	var wins []*WindowAgg
	if p.cfg.WindowKind == WindowSession {
		p.sessions.ForEach(func(_ string, list []*WindowAgg) {
			for _, s := range list {
				if s.active {
					wins = append(wins, s)
				}
			}
		})
	} else {
		p.winMap.ForEach(func(_ string, w *WindowAgg) {
			if w.active {
				wins = append(wins, w)
			}
		})
	}
	var wArr []*jsonx.Value
	for _, w := range wins {
		wo := jsonx.ObjectVal()
		wo.ObjSet("k", jsonx.StringVal(w.Key))
		wo.ObjSet("s", jsonx.IntVal(w.StartMs))
		wo.ObjSet("e", jsonx.IntVal(w.EndMs))
		wo.ObjSet("c", jsonx.IntVal(w.Count))
		wo.ObjSet("sum", jsonx.FloatVal(w.Sum))
		wo.ObjSet("min", jsonx.FloatVal(w.Min))
		wo.ObjSet("max", jsonx.FloatVal(w.Max))
		wArr = append(wArr, wo)
	}
	obj.ObjSet("windows", jsonx.ArrayVal(wArr))

	payload, err := jsonx.EncodeCompact(obj)
	if err != nil {
		return err
	}
	frame := make([]byte, 8+len(payload)+4)
	copy(frame[0:8], ckptMagic)
	copy(frame[8:], payload)
	crc := crcx.SumCRC32(frame[:8+len(payload)])
	writeLE32(frame[8+len(payload):], crc)

	tmp := filepath.Join(p.cfg.CheckpointDir, "ckpt.bin.tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(frame); err != nil {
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
	return os.Rename(tmp, filepath.Join(p.cfg.CheckpointDir, "ckpt.bin"))
}

// LoadCheckpoint restores Processor state from ckpt.bin and truncates output files to exact checkpoint byte offsets.
func (p *Processor) LoadCheckpoint() error {
	if p.cfg.CheckpointDir == "" {
		return errors.New("streamx: --resume requires --checkpoint-dir")
	}
	raw, err := os.ReadFile(filepath.Join(p.cfg.CheckpointDir, "ckpt.bin"))
	if err != nil {
		return err
	}
	if len(raw) < 12 || string(raw[0:8]) != ckptMagic {
		return errors.New("streamx: invalid checkpoint magic")
	}
	wantCRC := readLE32(raw[len(raw)-4:])
	if crcx.SumCRC32(raw[:len(raw)-4]) != wantCRC {
		return errors.New("streamx: checkpoint CRC mismatch")
	}
	v, err := jsonx.Parse(raw[8:len(raw)-4], 32)
	if err != nil || v.Kind != jsonx.KindObject {
		return errors.New("streamx: corrupt checkpoint payload")
	}
	getI64 := func(k string) int64 {
		fv, ok := v.ObjGet(k)
		if !ok {
			return 0
		}
		n, _ := coreio.ParseInt64(fv.NumRaw)
		return n
	}
	p.inputOffset = getI64("input_offset")
	p.eventsProcessed = getI64("events_processed")
	p.outBytes = getI64("out_bytes")
	p.lateBytes = getI64("late_bytes")
	if he, ok := v.ObjGet("has_events"); ok {
		p.wt.HasEvents = he.Bool
	}
	p.wt.MaxEventMs = getI64("max_event_ms")
	p.wt.WatermarkMs = getI64("watermark_ms")

	if wv, ok := v.ObjGet("windows"); ok && wv.Kind == jsonx.KindArray {
		for _, item := range wv.Arr {
			k, _ := item.ObjGet("k")
			s, _ := item.ObjGet("s")
			e, _ := item.ObjGet("e")
			c, _ := item.ObjGet("c")
			sm, _ := item.ObjGet("sum")
			mn, _ := item.ObjGet("min")
			mx, _ := item.ObjGet("max")
			sv, _ := coreio.ParseInt64(s.NumRaw)
			ev, _ := coreio.ParseInt64(e.NumRaw)
			cv, _ := coreio.ParseInt64(c.NumRaw)
			sumF, _ := strconv.ParseFloat(sm.NumRaw, 64)
			minF, _ := strconv.ParseFloat(mn.NumRaw, 64)
			maxF, _ := strconv.ParseFloat(mx.NumRaw, 64)
			w := &WindowAgg{
				Key:     k.Str,
				StartMs: sv,
				EndMs:   ev,
				Count:   cv,
				Sum:     sumF,
				Min:     minF,
				Max:     maxF,
				active:  true,
			}
			p.expHeap.Push(w)
			p.activeCount++
			if p.cfg.WindowKind == WindowSession {
				lst, _ := p.sessions.Get(w.Key)
				p.sessions.Put(w.Key, append(lst, w))
			} else {
				p.winMap.Put(fixedWinKey(w.Key, w.StartMs, w.EndMs), w)
			}
		}
	}

	if p.outFile != nil {
		if err := p.outFile.Truncate(p.outBytes); err != nil {
			return err
		}
		if _, err := p.outFile.Seek(p.outBytes, io.SeekStart); err != nil {
			return err
		}
	}
	if p.lateFile != nil {
		if err := p.lateFile.Truncate(p.lateBytes); err != nil {
			return err
		}
		if _, err := p.lateFile.Seek(p.lateBytes, io.SeekStart); err != nil {
			return err
		}
	}
	return nil
}

// RunFileStream processes a file or stdin stream with checkpointing and --stop-after support.
func (p *Processor) RunFileStream(f *os.File, isSeekable bool) error {
	if isSeekable && p.inputOffset > 0 {
		if _, err := f.Seek(p.inputOffset, io.SeekStart); err != nil {
			return err
		}
	}
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		if p.cfg.StopAfter > 0 && p.eventsProcessed >= p.cfg.StopAfter {
			return p.SaveCheckpoint()
		}
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			p.inputOffset += int64(len(line))
			if perr := p.ProcessLine(line); perr != nil {
				return perr
			}
			if p.cfg.CheckpointEvery > 0 && p.eventsProcessed%p.cfg.CheckpointEvery == 0 {
				if cerr := p.SaveCheckpoint(); cerr != nil {
					return cerr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	p.FlushEOF()
	if p.cfg.CheckpointDir != "" {
		_ = p.SaveCheckpoint()
	}
	return nil
}

// RunCommitLogStream consumes events from commitlog://host:port/topic/partition via #54 respx.
func (p *Processor) RunCommitLogStream(uri string) error {
	trimmed := strings.TrimPrefix(uri, "commitlog://")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 3 {
		return errors.New("streamx: invalid commitlog:// URI")
	}
	addr, topic, part := parts[0], parts[1], parts[2]
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	offset := p.inputOffset
	var rbuf []byte
	tmp := make([]byte, 32*1024)
	for {
		req := respx.EncodeRESP(respx.Value{
			Kind: respx.KindArray,
			Arr: []respx.Value{
				{Kind: respx.KindBulkString, Bytes: []byte("FETCH")},
				{Kind: respx.KindBulkString, Bytes: []byte(topic)},
				{Kind: respx.KindBulkString, Bytes: []byte(part)},
				{Kind: respx.KindBulkString, Bytes: []byte(coreio.FormatIntDecimal(offset))},
				{Kind: respx.KindBulkString, Bytes: []byte("100")},
			},
		})
		if _, err := conn.Write(req); err != nil {
			return err
		}
		var rep respx.Value
		for {
			v, complete, derr := respx.DecodeRESP(&rbuf)
			if derr != nil {
				return derr
			}
			if complete {
				rep = v
				break
			}
			n, rerr := conn.Read(tmp)
			if n > 0 {
				rbuf = append(rbuf, tmp[:n]...)
			}
			if rerr != nil {
				return rerr
			}
		}
		if rep.Kind != respx.KindArray || len(rep.Arr) == 0 {
			break
		}
		for i := 0; i+1 < len(rep.Arr); i += 2 {
			offset = rep.Arr[i].Int + 1
			p.inputOffset = offset
			if err := p.ProcessLine(rep.Arr[i+1].Bytes); err != nil {
				return err
			}
			if p.cfg.CheckpointEvery > 0 && p.eventsProcessed%p.cfg.CheckpointEvery == 0 {
				_ = p.SaveCheckpoint()
			}
		}
	}
	p.FlushEOF()
	return nil
}
