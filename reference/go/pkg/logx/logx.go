package logx

import (
	"crypto/rand"
	"errors"
	"os"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

const MaxUUIDv7Ms = int64(281474976710655) // 2^48 - 1

// Clock abstracts wall-clock UTC milliseconds (L2 live OS clock or virtual clock).
type Clock interface {
	NowUnixMilli() int64
	Step()
}

// SystemClock reads the live L2 OS UTC wall clock.
type SystemClock struct{}

func (SystemClock) NowUnixMilli() int64 { return time.Now().UTC().UnixMilli() }
func (SystemClock) Step()               {}

// FixedClock provides a deterministic virtual clock starting at NowMs and advancing by StepMs.
type FixedClock struct {
	NowMs  int64
	StepMs int64
}

func (c *FixedClock) NowUnixMilli() int64 {
	if c.NowMs < 0 {
		return 0
	}
	return c.NowMs
}

func (c *FixedClock) Step() {
	c.NowMs += c.StepMs
}

// Entropy abstracts raw random bytes (L2 OS CSPRNG or pinned SplitMix64 PRNG).
type Entropy interface {
	ReadBytes(p []byte) error
}

// SystemEntropy reads raw bytes from the L2 OS CSPRNG.
type SystemEntropy struct{}

func (SystemEntropy) ReadBytes(p []byte) error {
	_, err := rand.Read(p)
	return err
}

// SplitMix64 implements the exact pinned deterministic 64-bit PRNG specified by #20 structlog.
type SplitMix64 struct {
	state uint64
}

// NewSplitMix64 initializes a SplitMix64 PRNG with 64-bit unsigned seed.
func NewSplitMix64(seed uint64) *SplitMix64 {
	return &SplitMix64{state: seed}
}

// NextUint64 produces the next 64-bit unsigned pseudo-random word.
func (s *SplitMix64) NextUint64() uint64 {
	s.state += 0x9E3779B97F4A7C15
	z := s.state
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// ReadBytes fills p with big-endian bytes drawn from successive SplitMix64 words.
func (s *SplitMix64) ReadBytes(p []byte) error {
	for i := 0; i < len(p); {
		w := s.NextUint64()
		for shift := 56; shift >= 0 && i < len(p); shift -= 8 {
			p[i] = byte(w >> uint(shift))
			i++
		}
	}
	return nil
}

var hexLower = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'b', 'c', 'd', 'e', 'f'}

// FormatUUIDv7 packs ms (48-bit), randA (12-bit), and r2to9 (8 bytes for 62-bit rand_b)
// into a lowercase canonical 36-char RFC 9562 UUIDv7 string.
func FormatUUIDv7(ms uint64, randA uint16, r2to9 [8]byte) string {
	var b [16]byte
	b[0] = byte((ms >> 40) & 0xFF)
	b[1] = byte((ms >> 32) & 0xFF)
	b[2] = byte((ms >> 24) & 0xFF)
	b[3] = byte((ms >> 16) & 0xFF)
	b[4] = byte((ms >> 8) & 0xFF)
	b[5] = byte(ms & 0xFF)
	b[6] = 0x70 | byte((randA>>8)&0x0F)
	b[7] = byte(randA & 0xFF)
	b[8] = 0x80 | (r2to9[0] & 0x3F)
	copy(b[9:16], r2to9[1:8])

	var out [36]byte
	dst := 0
	for i := 0; i < 16; i++ {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[dst] = '-'
			dst++
		}
		out[dst] = hexLower[b[i]>>4]
		out[dst+1] = hexLower[b[i]&0x0F]
		dst += 2
	}
	return string(out[:])
}

// FormatUUIDv7Direct packs raw 10 entropy bytes verbatim (for --rand-hex RFC 9562 App. A.6 verification).
func FormatUUIDv7Direct(ms uint64, raw10 [10]byte) string {
	randA := (uint16(raw10[0]&0x0F) << 8) | uint16(raw10[1])
	var r2to9 [8]byte
	copy(r2to9[:], raw10[2:10])
	return FormatUUIDv7(ms, randA, r2to9)
}

// UUIDv7Generator generates strictly monotonic RFC 9562 §6.2 Method 1 UUIDv7 identifiers.
type UUIDv7Generator struct {
	clock   Clock
	entropy Entropy
	hasLast bool
	lastMs  uint64
	seq     uint16
}

// NewUUIDv7Generator creates a monotonic UUIDv7 generator.
func NewUUIDv7Generator(clk Clock, ent Entropy) *UUIDv7Generator {
	// Keep explicit DAG references to #03 envx, #12 clispec, #13 tomlx.
	_ = envx.EnvEntry{}
	_ = clispec.FlagSpec{}
	_ = tomlx.OriginRoot
	return &UUIDv7Generator{clock: clk, entropy: ent}
}

// Next returns the next strictly increasing UUIDv7 and the millisecond timestamp used.
func (g *UUIDv7Generator) Next() (uuid string, tsMs int64, err error) {
	tsMs = g.clock.NowUnixMilli()
	var raw [10]byte
	if err := g.entropy.ReadBytes(raw[:]); err != nil {
		return "", 0, err
	}
	uMs := uint64(0)
	if tsMs > 0 {
		uMs = uint64(tsMs)
	}
	if !g.hasLast || uMs > g.lastMs {
		g.lastMs = uMs
		g.seq = ((uint16(raw[0]&0x0F) << 8) | uint16(raw[1])) & 0x07FF
		g.hasLast = true
	} else {
		g.seq++
		if g.seq > 0x0FFF {
			g.lastMs++
			g.seq = 0
		}
	}
	var r2to9 [8]byte
	copy(r2to9[:], raw[2:10])
	return FormatUUIDv7(g.lastMs, g.seq, r2to9), tsMs, nil
}

// FormatUTCISO8601 formats Unix epoch milliseconds into exact UTC ISO-8601
// `YYYY-MM-DDTHH:MM:SS.mmmZ` via Howard Hinnant's Euclidean civil_from_days algorithm.
func FormatUTCISO8601(tsMs int64) string {
	if tsMs < 0 {
		tsMs = 0
	}
	u := uint64(tsMs)
	msPart := u % 1000
	secAll := u / 1000
	sec := secAll % 60
	min := (secAll / 60) % 60
	hour := (secAll / 3600) % 24
	z := (secAll / 86400) + 719468
	era := z / 146097
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	y := yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	day := doy - (153*mp+2)/5 + 1
	var month uint64
	if mp < 10 {
		month = mp + 3
	} else {
		month = mp - 9
	}
	if month <= 2 {
		y++
	}

	var buf [24]byte
	buf[0] = byte('0' + (y/1000)%10)
	buf[1] = byte('0' + (y/100)%10)
	buf[2] = byte('0' + (y/10)%10)
	buf[3] = byte('0' + y%10)
	buf[4] = '-'
	buf[5] = byte('0' + (month/10)%10)
	buf[6] = byte('0' + month%10)
	buf[7] = '-'
	buf[8] = byte('0' + (day/10)%10)
	buf[9] = byte('0' + day%10)
	buf[10] = 'T'
	buf[11] = byte('0' + (hour/10)%10)
	buf[12] = byte('0' + hour%10)
	buf[13] = ':'
	buf[14] = byte('0' + (min/10)%10)
	buf[15] = byte('0' + min%10)
	buf[16] = ':'
	buf[17] = byte('0' + (sec/10)%10)
	buf[18] = byte('0' + sec%10)
	buf[19] = '.'
	buf[20] = byte('0' + (msPart/100)%10)
	buf[21] = byte('0' + (msPart/10)%10)
	buf[22] = byte('0' + msPart%10)
	buf[23] = 'Z'
	return string(buf[:])
}

// Level enumerates ordered log severity levels.
type Level uint8

const (
	LevelTrace Level = 0
	LevelDebug Level = 1
	LevelInfo  Level = 2
	LevelWarn  Level = 3
	LevelError Level = 4
	LevelOff   Level = 5
)

// ParseLevel parses case-insensitive level names (allowOff controls whether "off" is accepted).
func ParseLevel(s string, allowOff bool) (Level, bool) {
	switch coreio.ToLowerASCII(s) {
	case "trace":
		return LevelTrace, true
	case "debug":
		return LevelDebug, true
	case "info":
		return LevelInfo, true
	case "warn":
		return LevelWarn, true
	case "error":
		return LevelError, true
	case "off":
		if allowOff {
			return LevelOff, true
		}
		return 0, false
	default:
		return 0, false
	}
}

// String returns the canonical lowercase level name.
func (l Level) String() string {
	switch l {
	case LevelTrace:
		return "trace"
	case LevelDebug:
		return "debug"
	case LevelInfo:
		return "info"
	case LevelWarn:
		return "warn"
	case LevelError:
		return "error"
	case LevelOff:
		return "off"
	default:
		return "info"
	}
}

type filterRule struct {
	prefix string
	level  Level
}

// Filter implements RUST_LOG-style hierarchical longest-prefix module filtering.
type Filter struct {
	global Level
	rules  []filterRule
}

// ParseFilter parses a comma-separated filter directive string (e.g. "app::db=debug,app=info,warn").
func ParseFilter(spec string) (*Filter, error) {
	f := &Filter{global: LevelInfo}
	if len(spec) == 0 {
		return nil, errors.New("logx: empty filter spec")
	}
	pos := 0
	for {
		rel := coreio.IndexByteString(spec[pos:], ',')
		var part string
		done := false
		if rel < 0 {
			part = spec[pos:]
			done = true
		} else {
			part = spec[pos : pos+rel]
			pos += rel + 1
		}
		part = coreio.TrimASCIISpace(part)
		if len(part) == 0 {
			return nil, errors.New("logx: empty directive in filter spec")
		}
		eq := coreio.IndexByteString(part, '=')
		if eq < 0 {
			lvl, ok := ParseLevel(part, true)
			if !ok {
				return nil, errors.New("logx: unknown log level in filter: " + part)
			}
			f.global = lvl
		} else {
			pref := coreio.TrimASCIISpace(part[:eq])
			lvlStr := coreio.TrimASCIISpace(part[eq+1:])
			if len(pref) == 0 || coreio.IndexByteString(lvlStr, '=') >= 0 {
				return nil, errors.New("logx: malformed filter directive: " + part)
			}
			lvl, ok := ParseLevel(lvlStr, true)
			if !ok {
				return nil, errors.New("logx: unknown log level in filter: " + part)
			}
			// Update existing prefix rule if duplicated (last wins).
			updated := false
			for i := range f.rules {
				if f.rules[i].prefix == pref {
					f.rules[i].level = lvl
					updated = true
					break
				}
			}
			if !updated {
				f.rules = append(f.rules, filterRule{prefix: pref, level: lvl})
			}
		}
		if done {
			break
		}
	}
	return f, nil
}

func matchesModulePrefix(target, prefix string) bool {
	if target == prefix {
		return true
	}
	if len(target) >= len(prefix)+2 && target[:len(prefix)] == prefix &&
		target[len(prefix)] == ':' && target[len(prefix)+1] == ':' {
		return true
	}
	return false
}

// EffectiveLevel resolves the effective threshold for target using longest-prefix match.
func (f *Filter) EffectiveLevel(target string) Level {
	bestLen := -1
	bestLvl := f.global
	for _, r := range f.rules {
		if matchesModulePrefix(target, r.prefix) && len(r.prefix) > bestLen {
			bestLen = len(r.prefix)
			bestLvl = r.level
		}
	}
	return bestLvl
}

// Enabled reports whether an event of level lvl for target should be emitted.
func (f *Filter) Enabled(target string, lvl Level) bool {
	return lvl >= f.EffectiveLevel(target)
}

// Redactor recursively redacts matching object keys (ASCII case-insensitive) inside JSON values.
type Redactor struct {
	keys *mapx.Map[string, bool]
}

// NewRedactor creates a Redactor for the given key names.
func NewRedactor(names []string) *Redactor {
	m := mapx.NewStringMap[bool]()
	for _, n := range names {
		t := coreio.TrimASCIISpace(n)
		if len(t) > 0 {
			m.Put(coreio.ToLowerASCII(t), true)
		}
	}
	return &Redactor{keys: m}
}

// RedactValue recursively redacts object keys matching r (including objects nested in arrays).
func (r *Redactor) RedactValue(v *jsonx.Value) *jsonx.Value {
	if v == nil || r == nil || r.keys.Len() == 0 {
		return v
	}
	switch v.Kind {
	case jsonx.KindObject:
		out := jsonx.ObjectVal()
		v.ObjForEach(func(k string, val *jsonx.Value) {
			if r.keys.Has(coreio.ToLowerASCII(k)) {
				out.ObjSet(k, jsonx.StringVal("[REDACTED]"))
			} else {
				out.ObjSet(k, r.RedactValue(val))
			}
		})
		return out
	case jsonx.KindArray:
		arr := make([]*jsonx.Value, len(v.Arr))
		for i, item := range v.Arr {
			arr[i] = r.RedactValue(item)
		}
		return jsonx.ArrayVal(arr)
	default:
		return v
	}
}

// RotatingFileSink writes whole JSONL lines to a file with strict size-based rotation and FD cleanup.
type RotatingFileSink struct {
	path       string
	maxBytes   int64
	maxBackups int
	file       *os.File
	bw         *coreio.BufWriter
	curSize    int64
}

// NewRotatingFileSink opens/creates path for writing with size-based rotation.
func NewRotatingFileSink(path string, maxBytes int64, maxBackups int) (*RotatingFileSink, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return &RotatingFileSink{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		file:       f,
		bw:         coreio.NewBufWriter(f),
		curSize:    0,
	}, nil
}

func backupPath(base string, idx int) string {
	return base + "." + coreio.FormatUintDecimal(uint64(idx))
}

func (s *RotatingFileSink) rotate() error {
	if err := s.bw.Flush(); err != nil {
		_ = s.file.Close()
		s.file = nil
		return err
	}
	if err := s.file.Close(); err != nil {
		s.file = nil
		return err
	}
	s.file = nil

	if s.maxBackups == 0 {
		f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		s.file = f
		s.bw = coreio.NewBufWriter(f)
		s.curSize = 0
		return nil
	}

	// Remove oldest backup if it exists.
	oldest := backupPath(s.path, s.maxBackups)
	if err := os.Remove(oldest); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Shift backups downward: .(maxBackups-1) -> .maxBackups, ..., .1 -> .2.
	for i := s.maxBackups - 1; i >= 1; i-- {
		src := backupPath(s.path, i)
		dst := backupPath(s.path, i+1)
		if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	// Move active file to .1.
	if err := os.Rename(s.path, backupPath(s.path, 1)); err != nil {
		return err
	}

	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	s.file = f
	s.bw = coreio.NewBufWriter(f)
	s.curSize = 0
	return nil
}

// WriteLine writes one complete encoded JSONL line (including trailing '\n') without splitting.
func (s *RotatingFileSink) WriteLine(line []byte) error {
	n := int64(len(line))
	if s.maxBytes > 0 && s.curSize > 0 && s.curSize+n > s.maxBytes {
		if err := s.rotate(); err != nil {
			return err
		}
	}
	if err := s.bw.WriteBytes(line); err != nil {
		return err
	}
	s.curSize += n
	return nil
}

// Close flushes and closes the active file descriptor.
func (s *RotatingFileSink) Close() error {
	if s.file == nil {
		return nil
	}
	ferr := s.bw.Flush()
	cerr := s.file.Close()
	s.file = nil
	if ferr != nil {
		return ferr
	}
	return cerr
}
