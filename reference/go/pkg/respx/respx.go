package respx

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/ringbuf"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = clispec.FlagSpec{}
	_ = ringbuf.NewByteRing(0)
}

// Kind identifies a RESP2 / RESP3 value type.
type Kind uint8

const (
	KindSimpleString Kind = iota
	KindError
	KindInteger
	KindBulkString
	KindArray
	KindNull
	KindBool
	KindDouble
	KindMap
	KindSet
)

// Pair is a key-value pair in a RESP3 Map.
type Pair struct {
	Key Value
	Val Value
}

// Value represents any binary-safe RESP2 / RESP3 frame.
type Value struct {
	Kind   Kind
	Str    string
	Bytes  []byte
	Int    int64
	Bool   bool
	Float  float64
	Arr    []Value
	Pairs  []Pair
	IsNull bool
}

// EncodeRESP encodes v into RESP2/RESP3 wire bytes.
func EncodeRESP(v Value) []byte {
	var b bytes.Buffer
	appendRESP(&b, v)
	return b.Bytes()
}

func appendRESP(b *bytes.Buffer, v Value) {
	switch v.Kind {
	case KindSimpleString:
		b.WriteByte('+')
		b.WriteString(v.Str)
		b.WriteString("\r\n")
	case KindError:
		b.WriteByte('-')
		b.WriteString(v.Str)
		b.WriteString("\r\n")
	case KindInteger:
		b.WriteByte(':')
		b.WriteString(coreio.FormatIntDecimal(v.Int))
		b.WriteString("\r\n")
	case KindBulkString:
		if v.IsNull {
			b.WriteString("$-1\r\n")
			return
		}
		b.WriteByte('$')
		b.WriteString(coreio.FormatIntDecimal(int64(len(v.Bytes))))
		b.WriteString("\r\n")
		b.Write(v.Bytes)
		b.WriteString("\r\n")
	case KindArray:
		if v.IsNull {
			b.WriteString("*-1\r\n")
			return
		}
		b.WriteByte('*')
		b.WriteString(coreio.FormatIntDecimal(int64(len(v.Arr))))
		b.WriteString("\r\n")
		for _, el := range v.Arr {
			appendRESP(b, el)
		}
	case KindNull:
		b.WriteString("_\r\n")
	case KindBool:
		if v.Bool {
			b.WriteString("#t\r\n")
		} else {
			b.WriteString("#f\r\n")
		}
	case KindDouble:
		b.WriteByte(',')
		b.WriteString(strconv.FormatFloat(v.Float, 'g', -1, 64))
		b.WriteString("\r\n")
	case KindMap:
		b.WriteByte('%')
		b.WriteString(coreio.FormatIntDecimal(int64(len(v.Pairs))))
		b.WriteString("\r\n")
		for _, p := range v.Pairs {
			appendRESP(b, p.Key)
			appendRESP(b, p.Val)
		}
	case KindSet:
		b.WriteByte('~')
		b.WriteString(coreio.FormatIntDecimal(int64(len(v.Arr))))
		b.WriteString("\r\n")
		for _, el := range v.Arr {
			appendRESP(b, el)
		}
	}
}

func findCRLF(data []byte, start int) (line []byte, nextOff int, ok bool) {
	if start >= len(data) {
		return nil, 0, false
	}
	idx := bytes.Index(data[start:], []byte("\r\n"))
	if idx < 0 {
		return nil, 0, false
	}
	return data[start : start+idx], start + idx + 2, true
}

func decodeAt(data []byte, off int, depth int) (Value, int, bool, error) {
	if depth > 64 {
		return Value{}, 0, false, errors.New("respx: nesting depth exceeded")
	}
	if off >= len(data) {
		return Value{}, 0, false, nil
	}
	prefix := data[off]
	switch prefix {
	case '+', '-', ':', '_', '#', ',':
		line, nextOff, ok := findCRLF(data, off+1)
		if !ok {
			return Value{}, 0, false, nil
		}
		s := string(line)
		switch prefix {
		case '+':
			return Value{Kind: KindSimpleString, Str: s}, nextOff, true, nil
		case '-':
			return Value{Kind: KindError, Str: s}, nextOff, true, nil
		case ':':
			n, ok := coreio.ParseInt64(s)
			if !ok {
				return Value{}, 0, false, errors.New("respx: invalid integer")
			}
			return Value{Kind: KindInteger, Int: n}, nextOff, true, nil
		case '_':
			if s != "" {
				return Value{}, 0, false, errors.New("respx: invalid RESP3 null")
			}
			return Value{Kind: KindNull, IsNull: true}, nextOff, true, nil
		case '#':
			if s == "t" {
				return Value{Kind: KindBool, Bool: true}, nextOff, true, nil
			}
			if s == "f" {
				return Value{Kind: KindBool, Bool: false}, nextOff, true, nil
			}
			return Value{}, 0, false, errors.New("respx: invalid RESP3 boolean")
		case ',':
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return Value{}, 0, false, errors.New("respx: invalid RESP3 double")
			}
			return Value{Kind: KindDouble, Float: f}, nextOff, true, nil
		}

	case '$':
		lenLine, nextOff, ok := findCRLF(data, off+1)
		if !ok {
			return Value{}, 0, false, nil
		}
		n, pok := coreio.ParseInt64(string(lenLine))
		if !pok || n < -1 || n > 512*1024*1024 {
			return Value{}, 0, false, errors.New("respx: invalid bulk string length")
		}
		if n == -1 {
			return Value{Kind: KindBulkString, IsNull: true}, nextOff, true, nil
		}
		endPayload := nextOff + int(n)
		if endPayload+2 > len(data) {
			return Value{}, 0, false, nil
		}
		if data[endPayload] != '\r' || data[endPayload+1] != '\n' {
			return Value{}, 0, false, errors.New("respx: missing CRLF after bulk payload")
		}
		payload := make([]byte, int(n))
		copy(payload, data[nextOff:endPayload])
		return Value{Kind: KindBulkString, Bytes: payload}, endPayload + 2, true, nil

	case '*', '~':
		lenLine, nextOff, ok := findCRLF(data, off+1)
		if !ok {
			return Value{}, 0, false, nil
		}
		n, pok := coreio.ParseInt64(string(lenLine))
		if !pok || n < -1 || n > 1024*1024 {
			return Value{}, 0, false, errors.New("respx: invalid array/set length")
		}
		if n == -1 {
			return Value{Kind: KindArray, IsNull: true}, nextOff, true, nil
		}
		cur := nextOff
		items := make([]Value, 0, int(n))
		for i := int64(0); i < n; i++ {
			el, nextCur, complete, err := decodeAt(data, cur, depth+1)
			if err != nil {
				return Value{}, 0, false, err
			}
			if !complete {
				return Value{}, 0, false, nil
			}
			items = append(items, el)
			cur = nextCur
		}
		kind := KindArray
		if prefix == '~' {
			kind = KindSet
		}
		return Value{Kind: kind, Arr: items}, cur, true, nil

	case '%':
		lenLine, nextOff, ok := findCRLF(data, off+1)
		if !ok {
			return Value{}, 0, false, nil
		}
		n, pok := coreio.ParseInt64(string(lenLine))
		if !pok || n < 0 || n > 1024*1024 {
			return Value{}, 0, false, errors.New("respx: invalid map length")
		}
		cur := nextOff
		pairs := make([]Pair, 0, int(n))
		for i := int64(0); i < n; i++ {
			k, nextCur, complete, err := decodeAt(data, cur, depth+1)
			if err != nil {
				return Value{}, 0, false, err
			}
			if !complete {
				return Value{}, 0, false, nil
			}
			v, nextCur2, complete2, err := decodeAt(data, nextCur, depth+1)
			if err != nil {
				return Value{}, 0, false, err
			}
			if !complete2 {
				return Value{}, 0, false, nil
			}
			pairs = append(pairs, Pair{Key: k, Val: v})
			cur = nextCur2
		}
		return Value{Kind: KindMap, Pairs: pairs}, cur, true, nil
	}

	return Value{}, 0, false, errors.New("respx: unexpected RESP prefix byte")
}

// DecodeRESP attempts to decode one complete RESP2/RESP3 frame from *buf.
// If incomplete, *buf is left unmodified and (zero, false, nil) is returned.
func DecodeRESP(buf *[]byte) (Value, bool, error) {
	if buf == nil || len(*buf) == 0 {
		return Value{}, false, nil
	}
	v, consumed, complete, err := decodeAt(*buf, 0, 0)
	if err != nil {
		return Value{}, false, err
	}
	if !complete {
		return Value{}, false, nil
	}
	rem := len(*buf) - consumed
	if rem > 0 {
		copy(*buf, (*buf)[consumed:])
	}
	*buf = (*buf)[:rem]
	return v, true, nil
}

// FsyncMode controls AOF durability flushing.
type FsyncMode uint8

const (
	FsyncAlways FsyncMode = iota
	FsyncEverySec
	FsyncNo
)

type valType uint8

const (
	valString valType = iota
	valList
	valHash
)

type storeEntry struct {
	typ        valType
	str        []byte
	list       [][]byte
	hash       *mapx.Map[string, []byte]
	expireAtMs int64 // 0 = persistent
}

type cmdItem struct {
	args   [][]byte
	resp3  bool
}

type actorReq struct {
	cmds  []cmdItem
	isTx  bool
	reply chan []Value
}

// Server is a concurrent RESP2/RESP3 memory data server with WAL-backed AOF durability.
type Server struct {
	aofDir    string
	fsyncMode FsyncMode
	wal       *walx.DB
	aofSeq    uint64

	store  *mapx.Map[string, *storeEntry]
	expIdx *mapx.Map[string, int]
	expArr []string
	rng    *logx.SplitMix64

	reqCh  chan actorReq
	stopCh chan struct{}
	doneCh chan struct{}

	lnMu      sync.Mutex
	ln        net.Listener
	closing   atomic.Bool
	connWg    sync.WaitGroup
	connMu    sync.Mutex
	active    []net.Conn
	closeOnce sync.Once
}

// NewServer initializes a RESP2/RESP3 server (replaying AOF from aofDir if non-empty).
func NewServer(aofDir string, fsyncMode FsyncMode) (*Server, error) {
	s := &Server{
		aofDir:    aofDir,
		fsyncMode: fsyncMode,
		store:     mapx.NewStringMap[*storeEntry](),
		expIdx:    mapx.NewStringMap[int](),
		rng:       logx.NewSplitMix64(0x52455350),
		reqCh:     make(chan actorReq, 256),
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
	}

	if aofDir != "" {
		db, err := walx.Open(aofDir, walx.Options{MaxSegBytes: 4 * 1024 * 1024})
		if err != nil {
			return nil, err
		}
		s.wal = db
		if err := s.replayAOF(); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	go s.runActor()
	return s, nil
}

func formatAOFKey(seq uint64) string {
	s := coreio.FormatUintDecimal(seq)
	for len(s) < 12 {
		s = "0" + s
	}
	return "aof:" + s
}

func (s *Server) replayAOF() error {
	entries, err := s.wal.ScanPrefix("aof:")
	if err != nil {
		return err
	}
	nowMs := time.Now().UnixMilli()
	for _, ent := range entries {
		if len(ent.Key) > 4 {
			if seq, ok := coreio.ParseUint64(ent.Key[4:]); ok && seq > s.aofSeq {
				s.aofSeq = seq
			}
		}
		buf := append([]byte(nil), ent.Value...)
		val, complete, derr := DecodeRESP(&buf)
		if derr != nil || !complete || val.Kind != KindArray {
			continue
		}
		args := make([][]byte, len(val.Arr))
		for i, a := range val.Arr {
			args[i] = a.Bytes
		}
		_, _ = s.execCmd(args, false, nowMs, false)
	}
	return nil
}

func (s *Server) nowMs() int64 {
	return time.Now().UnixMilli()
}

func (s *Server) setExpireKey(k string, expireAtMs int64) {
	if expireAtMs <= 0 {
		s.removeExpireKey(k)
		return
	}
	if _, ok := s.expIdx.Get(k); !ok {
		s.expIdx.Put(k, len(s.expArr))
		s.expArr = append(s.expArr, k)
	}
}

func (s *Server) removeExpireKey(k string) {
	idx, ok := s.expIdx.Delete(k)
	if !ok {
		return
	}
	last := len(s.expArr) - 1
	if idx != last {
		moved := s.expArr[last]
		s.expArr[idx] = moved
		s.expIdx.Put(moved, idx)
	}
	s.expArr[last] = ""
	s.expArr = s.expArr[:last]
}

func (s *Server) deleteKey(k string) {
	s.store.Delete(k)
	s.removeExpireKey(k)
}

func (s *Server) getLive(k string, nowMs int64) (*storeEntry, bool) {
	ent, ok := s.store.Get(k)
	if !ok {
		return nil, false
	}
	if ent.expireAtMs > 0 && nowMs >= ent.expireAtMs {
		s.deleteKey(k)
		return nil, false
	}
	return ent, true
}

func (s *Server) activeExpireTick(nowMs int64) {
	for round := 0; round < 4 && len(s.expArr) > 0; round++ {
		samples := 20
		if len(s.expArr) < samples {
			samples = len(s.expArr)
		}
		expired := 0
		for i := 0; i < samples && len(s.expArr) > 0; i++ {
			idx := int(s.rng.NextUint64() % uint64(len(s.expArr)))
			k := s.expArr[idx]
			if ent, ok := s.store.Get(k); ok {
				if ent.expireAtMs > 0 && nowMs >= ent.expireAtMs {
					s.deleteKey(k)
					expired++
				}
			} else {
				s.removeExpireKey(k)
			}
		}
		if expired*4 <= samples {
			break
		}
	}
}

func nullBulk(resp3 bool) Value {
	if resp3 {
		return Value{Kind: KindNull, IsNull: true}
	}
	return Value{Kind: KindBulkString, IsNull: true}
}

func respErr(msg string) Value {
	return Value{Kind: KindError, Str: msg}
}

func respOK() Value {
	return Value{Kind: KindSimpleString, Str: "OK"}
}

func encodeCmdArray(args [][]byte) []byte {
	arr := make([]Value, len(args))
	for i, a := range args {
		arr[i] = Value{Kind: KindBulkString, Bytes: a}
	}
	return EncodeRESP(Value{Kind: KindArray, Arr: arr})
}

// execCmd executes a single command on the actor thread.
// If recordAOF is true and the command mutated state, appends it to WAL (without syncing yet).
func (s *Server) execCmd(args [][]byte, resp3 bool, nowMs int64, recordAOF bool) (Value, bool) {
	if len(args) == 0 {
		return respErr("ERR empty command"), false
	}
	cmd := strings.ToUpper(string(args[0]))

	var aofArgs [][]byte
	var res Value
	mutated := false

	switch cmd {
	case "PING":
		if len(args) == 1 {
			res = Value{Kind: KindSimpleString, Str: "PONG"}
		} else if len(args) == 2 {
			res = Value{Kind: KindBulkString, Bytes: append([]byte(nil), args[1]...)}
		} else {
			res = respErr("ERR wrong number of arguments for 'ping' command")
		}

	case "ECHO":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for 'echo' command")
		} else {
			res = Value{Kind: KindBulkString, Bytes: append([]byte(nil), args[1]...)}
		}

	case "INFO":
		info := "# Server\r\nredis_version:7.0.0-wypn\r\nkeys:" + coreio.FormatUintDecimal(uint64(s.store.Len())) + "\r\n"
		res = Value{Kind: KindBulkString, Bytes: []byte(info)}

	case "GET":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for 'get' command")
			break
		}
		ent, ok := s.getLive(string(args[1]), nowMs)
		if !ok {
			res = nullBulk(resp3)
		} else if ent.typ != valString {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
		} else {
			res = Value{Kind: KindBulkString, Bytes: append([]byte(nil), ent.str...)}
		}

	case "MGET":
		if len(args) < 2 {
			res = respErr("ERR wrong number of arguments for 'mget' command")
			break
		}
		arr := make([]Value, len(args)-1)
		for i := 1; i < len(args); i++ {
			ent, ok := s.getLive(string(args[i]), nowMs)
			if !ok || ent.typ != valString {
				arr[i-1] = nullBulk(resp3)
			} else {
				arr[i-1] = Value{Kind: KindBulkString, Bytes: append([]byte(nil), ent.str...)}
			}
		}
		res = Value{Kind: KindArray, Arr: arr}

	case "SET":
		if len(args) < 3 {
			res = respErr("ERR wrong number of arguments for 'set' command")
			break
		}
		key := string(args[1])
		val := args[2]
		nx := false
		xx := false
		var expireAt int64
		badOpt := false
		for i := 3; i < len(args); i++ {
			opt := strings.ToUpper(string(args[i]))
			switch opt {
			case "NX":
				nx = true
			case "XX":
				xx = true
			case "EX":
				if i+1 >= len(args) {
					badOpt = true
					break
				}
				i++
				sec, ok := coreio.ParseInt64(string(args[i]))
				if !ok || sec <= 0 {
					badOpt = true
					break
				}
				expireAt = nowMs + sec*1000
			case "PX":
				if i+1 >= len(args) {
					badOpt = true
					break
				}
				i++
				ms, ok := coreio.ParseInt64(string(args[i]))
				if !ok || ms <= 0 {
					badOpt = true
					break
				}
				expireAt = nowMs + ms
			case "PXAT":
				if i+1 >= len(args) {
					badOpt = true
					break
				}
				i++
				ts, ok := coreio.ParseInt64(string(args[i]))
				if !ok {
					badOpt = true
					break
				}
				expireAt = ts
			default:
				badOpt = true
			}
			if badOpt {
				break
			}
		}
		if badOpt || (nx && xx) {
			res = respErr("ERR syntax error")
			break
		}
		_, exists := s.getLive(key, nowMs)
		if (nx && exists) || (xx && !exists) {
			res = nullBulk(resp3)
			break
		}
		cp := make([]byte, len(val))
		copy(cp, val)
		s.store.Put(key, &storeEntry{typ: valString, str: cp, expireAtMs: expireAt})
		s.setExpireKey(key, expireAt)
		res = respOK()
		mutated = true
		if expireAt > 0 {
			aofArgs = [][]byte{[]byte("SET"), args[1], args[2], []byte("PXAT"), []byte(coreio.FormatIntDecimal(expireAt))}
		} else {
			aofArgs = [][]byte{[]byte("SET"), args[1], args[2]}
		}

	case "DEL":
		if len(args) < 2 {
			res = respErr("ERR wrong number of arguments for 'del' command")
			break
		}
		var count int64
		for i := 1; i < len(args); i++ {
			k := string(args[i])
			if _, ok := s.getLive(k, nowMs); ok {
				s.deleteKey(k)
				count++
			}
		}
		res = Value{Kind: KindInteger, Int: count}
		if count > 0 {
			mutated = true
			aofArgs = args
		}

	case "EXISTS":
		if len(args) < 2 {
			res = respErr("ERR wrong number of arguments for 'exists' command")
			break
		}
		var count int64
		for i := 1; i < len(args); i++ {
			if _, ok := s.getLive(string(args[i]), nowMs); ok {
				count++
			}
		}
		res = Value{Kind: KindInteger, Int: count}

	case "INCR", "DECR":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for '" + strings.ToLower(cmd) + "' command")
			break
		}
		key := string(args[1])
		ent, ok := s.getLive(key, nowMs)
		var cur int64
		var exp int64
		if ok {
			if ent.typ != valString {
				res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
				break
			}
			v, pok := coreio.ParseInt64(string(ent.str))
			if !pok {
				res = respErr("ERR value is not an integer or out of range")
				break
			}
			cur = v
			exp = ent.expireAtMs
		}
		if cmd == "INCR" {
			cur++
		} else {
			cur--
		}
		s.store.Put(key, &storeEntry{
			typ:        valString,
			str:        []byte(coreio.FormatIntDecimal(cur)),
			expireAtMs: exp,
		})
		res = Value{Kind: KindInteger, Int: cur}
		mutated = true
		aofArgs = [][]byte{[]byte("SET"), args[1], []byte(coreio.FormatIntDecimal(cur))}
		if exp > 0 {
			aofArgs = append(aofArgs, []byte("PXAT"), []byte(coreio.FormatIntDecimal(exp)))
		}

	case "EXPIRE", "PEXPIRE", "PEXPIREAT":
		if len(args) != 3 {
			res = respErr("ERR wrong number of arguments")
			break
		}
		key := string(args[1])
		n, ok := coreio.ParseInt64(string(args[2]))
		if !ok {
			res = respErr("ERR value is not an integer or out of range")
			break
		}
		ent, exists := s.getLive(key, nowMs)
		if !exists {
			res = Value{Kind: KindInteger, Int: 0}
			break
		}
		var absMs int64
		if cmd == "EXPIRE" {
			absMs = nowMs + n*1000
		} else if cmd == "PEXPIRE" {
			absMs = nowMs + n
		} else {
			absMs = n
		}
		if absMs <= nowMs {
			s.deleteKey(key)
		} else {
			ent.expireAtMs = absMs
			s.setExpireKey(key, absMs)
		}
		res = Value{Kind: KindInteger, Int: 1}
		mutated = true
		aofArgs = [][]byte{[]byte("PEXPIREAT"), args[1], []byte(coreio.FormatIntDecimal(absMs))}

	case "TTL", "PTTL":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for '" + strings.ToLower(cmd) + "' command")
			break
		}
		ent, exists := s.getLive(string(args[1]), nowMs)
		if !exists {
			res = Value{Kind: KindInteger, Int: -2}
		} else if ent.expireAtMs <= 0 {
			res = Value{Kind: KindInteger, Int: -1}
		} else {
			remMs := ent.expireAtMs - nowMs
			if remMs < 0 {
				remMs = 0
			}
			if cmd == "PTTL" {
				res = Value{Kind: KindInteger, Int: remMs}
			} else {
				res = Value{Kind: KindInteger, Int: (remMs + 500) / 1000}
			}
		}

	case "LPUSH":
		if len(args) < 3 {
			res = respErr("ERR wrong number of arguments for 'lpush' command")
			break
		}
		key := string(args[1])
		ent, exists := s.getLive(key, nowMs)
		if !exists {
			ent = &storeEntry{typ: valList}
			s.store.Put(key, ent)
		} else if ent.typ != valList {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
			break
		}
		for i := 2; i < len(args); i++ {
			cp := make([]byte, len(args[i]))
			copy(cp, args[i])
			ent.list = append([][]byte{cp}, ent.list...)
		}
		res = Value{Kind: KindInteger, Int: int64(len(ent.list))}
		mutated = true
		aofArgs = args

	case "RPOP":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for 'rpop' command")
			break
		}
		key := string(args[1])
		ent, exists := s.getLive(key, nowMs)
		if !exists {
			res = nullBulk(resp3)
			break
		}
		if ent.typ != valList {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
			break
		}
		if len(ent.list) == 0 {
			res = nullBulk(resp3)
			break
		}
		val := ent.list[len(ent.list)-1]
		ent.list = ent.list[:len(ent.list)-1]
		if len(ent.list) == 0 {
			s.deleteKey(key)
		}
		res = Value{Kind: KindBulkString, Bytes: val}
		mutated = true
		aofArgs = args

	case "LLEN":
		if len(args) != 2 {
			res = respErr("ERR wrong number of arguments for 'llen' command")
			break
		}
		ent, exists := s.getLive(string(args[1]), nowMs)
		if !exists {
			res = Value{Kind: KindInteger, Int: 0}
		} else if ent.typ != valList {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
		} else {
			res = Value{Kind: KindInteger, Int: int64(len(ent.list))}
		}

	case "HSET":
		if len(args) < 4 || (len(args)-2)%2 != 0 {
			res = respErr("ERR wrong number of arguments for 'hset' command")
			break
		}
		key := string(args[1])
		ent, exists := s.getLive(key, nowMs)
		if !exists {
			ent = &storeEntry{typ: valHash, hash: mapx.NewStringMap[[]byte]()}
			s.store.Put(key, ent)
		} else if ent.typ != valHash {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
			break
		}
		var added int64
		for i := 2; i < len(args); i += 2 {
			f := string(args[i])
			v := make([]byte, len(args[i+1]))
			copy(v, args[i+1])
			_, existed := ent.hash.Put(f, v)
			if !existed {
				added++
			}
		}
		res = Value{Kind: KindInteger, Int: added}
		mutated = true
		aofArgs = args

	case "HGET":
		if len(args) != 3 {
			res = respErr("ERR wrong number of arguments for 'hget' command")
			break
		}
		ent, exists := s.getLive(string(args[1]), nowMs)
		if !exists {
			res = nullBulk(resp3)
			break
		}
		if ent.typ != valHash {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
			break
		}
		v, ok := ent.hash.Get(string(args[2]))
		if !ok {
			res = nullBulk(resp3)
		} else {
			res = Value{Kind: KindBulkString, Bytes: append([]byte(nil), v...)}
		}

	case "HDEL":
		if len(args) < 3 {
			res = respErr("ERR wrong number of arguments for 'hdel' command")
			break
		}
		ent, exists := s.getLive(string(args[1]), nowMs)
		if !exists {
			res = Value{Kind: KindInteger, Int: 0}
			break
		}
		if ent.typ != valHash {
			res = respErr("WRONGTYPE Operation against a key holding the wrong kind of value")
			break
		}
		var removed int64
		for i := 2; i < len(args); i++ {
			if _, ok := ent.hash.Delete(string(args[i])); ok {
				removed++
			}
		}
		res = Value{Kind: KindInteger, Int: removed}
		if removed > 0 {
			mutated = true
			aofArgs = args
		}

	default:
		res = respErr("ERR unknown command '" + cmd + "'")
	}

	if recordAOF && mutated && s.wal != nil && len(aofArgs) > 0 {
		s.aofSeq++
		_ = s.wal.Put(formatAOFKey(s.aofSeq), encodeCmdArray(aofArgs), false)
	}
	return res, mutated
}

func (s *Server) runActor() {
	defer close(s.doneCh)
	expireTicker := time.NewTicker(100 * time.Millisecond)
	defer expireTicker.Stop()
	syncTicker := time.NewTicker(1000 * time.Millisecond)
	defer syncTicker.Stop()
	dirtyWAL := false

	processReq := func(req actorReq) bool {
		nowMs := s.nowMs()
		outs := make([]Value, len(req.cmds))
		anyMutated := false
		for i, c := range req.cmds {
			v, m := s.execCmd(c.args, c.resp3, nowMs, true)
			outs[i] = v
			if m {
				anyMutated = true
			}
		}
		if req.isTx {
			req.reply <- []Value{{Kind: KindArray, Arr: outs}}
		} else {
			req.reply <- outs
		}
		return anyMutated
	}

	for {
		select {
		case <-s.stopCh:
			if s.wal != nil && dirtyWAL {
				_ = s.wal.Sync()
			}
			return

		case <-expireTicker.C:
			s.activeExpireTick(s.nowMs())

		case <-syncTicker.C:
			if s.wal != nil && dirtyWAL && s.fsyncMode == FsyncEverySec {
				_ = s.wal.Sync()
				dirtyWAL = false
			}

		case first := <-s.reqCh:
			// Group-commit drain of any currently queued requests!
			batch := []actorReq{first}
		drainLoop:
			for len(batch) < 64 {
				select {
				case next := <-s.reqCh:
					batch = append(batch, next)
				default:
					break drainLoop
				}
			}

			pendingReplies := make([][]Value, len(batch))
			anyMut := false
			nowMs := s.nowMs()
			for bi, req := range batch {
				outs := make([]Value, len(req.cmds))
				for i, c := range req.cmds {
					v, m := s.execCmd(c.args, c.resp3, nowMs, true)
					outs[i] = v
					if m {
						anyMut = true
					}
				}
				if req.isTx {
					pendingReplies[bi] = []Value{{Kind: KindArray, Arr: outs}}
				} else {
					pendingReplies[bi] = outs
				}
			}
			if anyMut {
				dirtyWAL = true
				if s.wal != nil && s.fsyncMode == FsyncAlways {
					_ = s.wal.Sync()
					dirtyWAL = false
				}
			}
			for bi, req := range batch {
				req.reply <- pendingReplies[bi]
			}
		}
	}
	_ = processReq
}

func (s *Server) submit(cmds []cmdItem, isTx bool) []Value {
	ch := make(chan []Value, 1)
	req := actorReq{cmds: cmds, isTx: isTx, reply: ch}
	select {
	case s.reqCh <- req:
	case <-s.stopCh:
		return []Value{respErr("ERR server shutting down")}
	}
	select {
	case res := <-ch:
		return res
	case <-s.stopCh:
		return []Value{respErr("ERR server shutting down")}
	}
}

func (s *Server) trackConn(c net.Conn) {
	s.connMu.Lock()
	s.active = append(s.active, c)
	s.connMu.Unlock()
}

func (s *Server) untrackConn(c net.Conn) {
	s.connMu.Lock()
	for i, ac := range s.active {
		if ac == c {
			last := len(s.active) - 1
			s.active[i] = s.active[last]
			s.active[last] = nil
			s.active = s.active[:last]
			break
		}
	}
	s.connMu.Unlock()
}

// Serve accepts client connections on ln until Shutdown is called.
func (s *Server) Serve(ln net.Listener) error {
	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()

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
		s.trackConn(c)
		s.connWg.Add(1)
		go func(conn net.Conn) {
			defer s.connWg.Done()
			defer s.untrackConn(conn)
			s.HandleConn(conn)
		}(c)
	}
}

// Shutdown stops accepting connections, drains in-flight commands, flushes WAL, and exits cleanly.
func (s *Server) Shutdown(grace time.Duration) {
	s.closeOnce.Do(func() {
		s.closing.Store(true)
		s.lnMu.Lock()
		ln := s.ln
		s.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		if grace <= 0 {
			grace = 1500 * time.Millisecond
		}
		done := make(chan struct{})
		go func() {
			s.connWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(grace):
			s.connMu.Lock()
			conns := append([]net.Conn(nil), s.active...)
			s.connMu.Unlock()
			for _, c := range conns {
				_ = c.Close()
			}
			<-done
		}

		close(s.stopCh)
		<-s.doneCh
		if s.wal != nil {
			_ = s.wal.Sync()
			_ = s.wal.Close()
		}
	})
}

func isQueueableValidCommand(args [][]byte) bool {
	if len(args) == 0 {
		return false
	}
	cmd := strings.ToUpper(string(args[0]))
	switch cmd {
	case "PING":
		return len(args) == 1 || len(args) == 2
	case "ECHO", "GET", "INCR", "DECR", "TTL", "PTTL", "RPOP", "LLEN":
		return len(args) == 2
	case "SET":
		return len(args) >= 3
	case "DEL", "EXISTS", "MGET":
		return len(args) >= 2
	case "EXPIRE", "PEXPIRE", "HGET":
		return len(args) == 3
	case "LPUSH", "HDEL":
		return len(args) >= 3
	case "HSET":
		return len(args) >= 4 && (len(args)-2)%2 == 0
	case "INFO":
		return true
	}
	return false
}

func helloReply(proto int) Value {
	return Value{
		Kind: KindMap,
		Pairs: []Pair{
			{Key: Value{Kind: KindBulkString, Bytes: []byte("server")}, Val: Value{Kind: KindBulkString, Bytes: []byte("redis")}},
			{Key: Value{Kind: KindBulkString, Bytes: []byte("version")}, Val: Value{Kind: KindBulkString, Bytes: []byte("7.0.0-wypn")}},
			{Key: Value{Kind: KindBulkString, Bytes: []byte("proto")}, Val: Value{Kind: KindInteger, Int: int64(proto)}},
		},
	}
}

func helloReplyRESP2() Value {
	return Value{
		Kind: KindArray,
		Arr: []Value{
			{Kind: KindBulkString, Bytes: []byte("server")},
			{Kind: KindBulkString, Bytes: []byte("redis")},
			{Kind: KindBulkString, Bytes: []byte("version")},
			{Kind: KindBulkString, Bytes: []byte("7.0.0-wypn")},
			{Kind: KindBulkString, Bytes: []byte("proto")},
			{Kind: KindInteger, Int: 2},
		},
	}
}

// HandleConn processes pipelined RESP2/RESP3 commands over conn.
func (s *Server) HandleConn(conn net.Conn) {
	defer conn.Close()
	var buf []byte
	tmp := make([]byte, 32*1024)

	resp3 := false
	inMulti := false
	txDirty := false
	var txQueue []cmdItem

	for {
		n, err := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			var directBatch []cmdItem
			var outBuf bytes.Buffer
			shouldClose := false

			flushDirect := func() {
				if len(directBatch) == 0 {
					return
				}
				replies := s.submit(directBatch, false)
				for _, r := range replies {
					outBuf.Write(EncodeRESP(r))
				}
				directBatch = directBatch[:0]
			}

			for len(buf) > 0 {
				var args [][]byte
				if buf[0] == '*' {
					frame, complete, derr := DecodeRESP(&buf)
					if derr != nil {
						flushDirect()
						outBuf.Write(EncodeRESP(respErr("ERR protocol error: " + derr.Error())))
						shouldClose = true
						break
					}
					if !complete {
						break
					}
					if frame.Kind != KindArray || frame.IsNull || len(frame.Arr) == 0 {
						flushDirect()
						outBuf.Write(EncodeRESP(respErr("ERR protocol error")))
						shouldClose = true
						break
					}
					args = make([][]byte, len(frame.Arr))
					badElem := false
					for i, el := range frame.Arr {
						if el.Kind != KindBulkString || el.IsNull {
							badElem = true
							break
						}
						args[i] = el.Bytes
					}
					if badElem {
						flushDirect()
						outBuf.Write(EncodeRESP(respErr("ERR protocol error")))
						shouldClose = true
						break
					}
				} else if buf[0] == '$' || buf[0] == '+' || buf[0] == '-' || buf[0] == ':' || buf[0] == '_' || buf[0] == '#' || buf[0] == ',' || buf[0] == '%' || buf[0] == '~' {
					_, _, derr := DecodeRESP(&buf)
					flushDirect()
					if derr != nil {
						outBuf.Write(EncodeRESP(respErr("ERR protocol error: " + derr.Error())))
					} else {
						outBuf.Write(EncodeRESP(respErr("ERR protocol error: expected array")))
					}
					shouldClose = true
					break
				} else {
					// Inline command line terminated by \r\n
					idx := bytes.Index(buf, []byte("\r\n"))
					if idx < 0 {
						if len(buf) > 64*1024 {
							flushDirect()
							outBuf.Write(EncodeRESP(respErr("ERR protocol error")))
							shouldClose = true
						}
						break
					}
					line := string(buf[:idx])
					rem := len(buf) - (idx + 2)
					copy(buf, buf[idx+2:])
					buf = buf[:rem]
					fields := strings.Fields(line)
					if len(fields) == 0 {
						continue
					}
					args = make([][]byte, len(fields))
					for i, f := range fields {
						args[i] = []byte(f)
					}
				}

				cmd := strings.ToUpper(string(args[0]))
				switch cmd {
				case "QUIT":
					flushDirect()
					outBuf.Write(EncodeRESP(respOK()))
					shouldClose = true

				case "HELLO":
					flushDirect()
					targetProto := 2
					if resp3 {
						targetProto = 3
					}
					badHello := false
					if len(args) >= 2 {
						p, ok := coreio.ParseInt64(string(args[1]))
						if !ok || (p != 2 && p != 3) {
							badHello = true
						} else {
							targetProto = int(p)
						}
					}
					if badHello {
						outBuf.Write(EncodeRESP(respErr("NOPROTO unsupported protocol version")))
					} else {
						resp3 = (targetProto == 3)
						if resp3 {
							outBuf.Write(EncodeRESP(helloReply(3)))
						} else {
							outBuf.Write(EncodeRESP(helloReplyRESP2()))
						}
					}

				case "MULTI":
					flushDirect()
					if inMulti {
						outBuf.Write(EncodeRESP(respErr("ERR MULTI calls can not be nested")))
					} else {
						inMulti = true
						txDirty = false
						txQueue = nil
						outBuf.Write(EncodeRESP(respOK()))
					}

				case "DISCARD":
					flushDirect()
					if !inMulti {
						outBuf.Write(EncodeRESP(respErr("ERR DISCARD without MULTI")))
					} else {
						inMulti = false
						txDirty = false
						txQueue = nil
						outBuf.Write(EncodeRESP(respOK()))
					}

				case "EXEC":
					flushDirect()
					if !inMulti {
						outBuf.Write(EncodeRESP(respErr("ERR EXEC without MULTI")))
					} else if txDirty {
						inMulti = false
						txDirty = false
						txQueue = nil
						outBuf.Write(EncodeRESP(Value{Kind: KindArray, IsNull: true}))
					} else {
						replies := s.submit(txQueue, true)
						inMulti = false
						txDirty = false
						txQueue = nil
						if len(replies) > 0 {
							outBuf.Write(EncodeRESP(replies[0]))
						}
					}

				default:
					if inMulti {
						if !isQueueableValidCommand(args) {
							txDirty = true
							outBuf.Write(EncodeRESP(respErr("ERR syntax or arity error in MULTI")))
						} else {
							txQueue = append(txQueue, cmdItem{args: args, resp3: resp3})
							outBuf.Write(EncodeRESP(Value{Kind: KindSimpleString, Str: "QUEUED"}))
						}
					} else {
						directBatch = append(directBatch, cmdItem{args: args, resp3: resp3})
					}
				}

				if shouldClose {
					break
				}
			}

			flushDirect()
			if outBuf.Len() > 0 {
				data := outBuf.Bytes()
				for len(data) > 0 {
					wn, werr := conn.Write(data)
					if werr != nil {
						return
					}
					data = data[wn:]
				}
			}
			if shouldClose {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// WaitGracefulShutdown waits for stdin EOF or SIGTERM/SIGINT, then calls shutdownFn.
func WaitGracefulShutdown(stdin io.Reader, shutdownFn func()) {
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

// CLI runs the resp-server command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	aofDir := ""
	fsyncStr := "always"

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "resp-server: --listen requires a value\n")
				return 2
			}
			i++
			listenAddr = args[i]
		case "--aof-dir":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "resp-server: --aof-dir requires a value\n")
				return 2
			}
			i++
			aofDir = args[i]
		case "--fsync":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "resp-server: --fsync requires a value\n")
				return 2
			}
			i++
			fsyncStr = args[i]
		default:
			_, _ = io.WriteString(stderr, "resp-server: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" {
		_, _ = io.WriteString(stderr, "usage: resp-server --listen <HOST:PORT> [--aof-dir <DIR>] [--fsync always|everysec|no]\n")
		return 2
	}

	var fsyncMode FsyncMode
	switch coreio.ToLowerASCII(fsyncStr) {
	case "always":
		fsyncMode = FsyncAlways
	case "everysec":
		fsyncMode = FsyncEverySec
	case "no":
		fsyncMode = FsyncNo
	default:
		_, _ = io.WriteString(stderr, "resp-server: invalid --fsync mode: "+fsyncStr+"\n")
		return 2
	}

	srv, err := NewServer(aofDir, fsyncMode)
	if err != nil {
		_, _ = io.WriteString(stderr, "resp-server: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		srv.Shutdown(500 * time.Millisecond)
		_, _ = io.WriteString(stderr, "resp-server: listen failed: "+err.Error()+"\n")
		return 1
	}

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	WaitGracefulShutdown(stdin, func() {
		srv.Shutdown(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "resp-server: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
