package mqttx

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/respx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/triex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

const (
	PktConnect     uint8 = 1
	PktConnack     uint8 = 2
	PktPublish     uint8 = 3
	PktPuback      uint8 = 4
	PktPubrec      uint8 = 5
	PktPubrel      uint8 = 6
	PktPubcomp     uint8 = 7
	PktSubscribe   uint8 = 8
	PktSuback      uint8 = 9
	PktUnsubscribe uint8 = 10
	PktUnsuback    uint8 = 11
	PktPingreq     uint8 = 12
	PktPingresp    uint8 = 13
	PktDisconnect  uint8 = 14
)

func init() {
	_ = bitpackx.ZigZag32Encode(0)
	_ = logx.LevelInfo
	_ = triex.NewRadixTrie()
}

// SubFilter is a single topic filter + QoS pair in SUBSCRIBE.
type SubFilter struct {
	Filter string
	QoS    uint8
}

// Packet represents a decoded MQTT 3.1.1 control packet.
type Packet struct {
	Type  uint8
	Flags uint8

	// CONNECT
	ProtoName    string
	ProtoLevel   uint8
	CleanSession bool
	WillFlag     bool
	WillQoS      uint8
	WillRetain   bool
	KeepAlive    uint16
	ClientID     string
	WillTopic    string
	WillMessage  []byte
	Username     string
	HasUsername  bool
	Password     []byte
	HasPassword  bool

	// CONNACK
	SessionPresent bool
	ReturnCode     uint8

	// PUBLISH
	DUP      bool
	QoS      uint8
	Retain   bool
	Topic    string
	PacketID uint16
	Payload  []byte

	// SUBSCRIBE / SUBACK / UNSUBSCRIBE
	Filters     []SubFilter
	ReturnCodes []uint8
	Topics      []string
}

func appendMQTTString(dst []byte, s string) []byte {
	dst = cborx.AppendBE16(dst, uint16(len(s)))
	return append(dst, s...)
}

func appendMQTTBytes(dst []byte, b []byte) []byte {
	dst = cborx.AppendBE16(dst, uint16(len(b)))
	return append(dst, b...)
}

func encodeRemainingLength(dst []byte, rem int) []byte {
	for {
		b := byte(rem % 128)
		rem /= 128
		if rem > 0 {
			b |= 0x80
		}
		dst = append(dst, b)
		if rem == 0 {
			return dst
		}
	}
}

func decodeRemainingLength(r io.Reader) (int, error) {
	mult := 1
	val := 0
	var b [1]byte
	for i := 0; i < 4; i++ {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		digit := int(b[0] & 0x7F)
		if i > 0 && b[0] == 0 {
			return 0, errors.New("mqttx: overlong remaining length")
		}
		val += digit * mult
		if (b[0] & 0x80) == 0 {
			return val, nil
		}
		mult *= 128
	}
	return 0, errors.New("mqttx: remaining length exceeds 4 bytes")
}

// EncodePacket encodes an MQTT 3.1.1 Packet with Base-128 remaining length.
func EncodePacket(p Packet) ([]byte, error) {
	var body []byte
	flags := p.Flags & 0x0F

	switch p.Type {
	case PktConnect:
		flags = 0
		body = appendMQTTString(body, "MQTT")
		body = append(body, 4)
		var cflags byte
		if p.CleanSession {
			cflags |= 0x02
		}
		if p.WillFlag {
			cflags |= 0x04
			cflags |= (p.WillQoS & 0x03) << 3
			if p.WillRetain {
				cflags |= 0x20
			}
		}
		if p.HasPassword {
			cflags |= 0x40
		}
		if p.HasUsername {
			cflags |= 0x80
		}
		body = append(body, cflags)
		body = cborx.AppendBE16(body, p.KeepAlive)
		body = appendMQTTString(body, p.ClientID)
		if p.WillFlag {
			body = appendMQTTString(body, p.WillTopic)
			body = appendMQTTBytes(body, p.WillMessage)
		}
		if p.HasUsername {
			body = appendMQTTString(body, p.Username)
		}
		if p.HasPassword {
			body = appendMQTTBytes(body, p.Password)
		}

	case PktConnack:
		flags = 0
		var ackFlag byte
		if p.SessionPresent {
			ackFlag = 1
		}
		body = []byte{ackFlag, p.ReturnCode}

	case PktPublish:
		flags = 0
		if p.DUP {
			flags |= 0x08
		}
		flags |= (p.QoS & 0x03) << 1
		if p.Retain {
			flags |= 0x01
		}
		body = appendMQTTString(body, p.Topic)
		if p.QoS > 0 {
			body = cborx.AppendBE16(body, p.PacketID)
		}
		body = append(body, p.Payload...)

	case PktPuback, PktPubrec, PktPubcomp, PktUnsuback:
		flags = 0
		body = cborx.AppendBE16(body, p.PacketID)

	case PktPubrel:
		flags = 0x02
		body = cborx.AppendBE16(body, p.PacketID)

	case PktSubscribe:
		flags = 0x02
		body = cborx.AppendBE16(body, p.PacketID)
		for _, f := range p.Filters {
			body = appendMQTTString(body, f.Filter)
			body = append(body, f.QoS&0x03)
		}

	case PktSuback:
		flags = 0
		body = cborx.AppendBE16(body, p.PacketID)
		body = append(body, p.ReturnCodes...)

	case PktUnsubscribe:
		flags = 0x02
		body = cborx.AppendBE16(body, p.PacketID)
		for _, t := range p.Topics {
			body = appendMQTTString(body, t)
		}

	case PktPingreq, PktPingresp, PktDisconnect:
		flags = 0

	default:
		return nil, errors.New("mqttx: unknown packet type")
	}

	var out []byte
	out = append(out, (p.Type<<4)|flags)
	out = encodeRemainingLength(out, len(body))
	out = append(out, body...)
	return out, nil
}

func readMQTTString(b []byte, pos int) (string, int, error) {
	if pos+2 > len(b) {
		return "", pos, errors.New("mqttx: truncated string length")
	}
	n := int(cborx.ReadBE16(b[pos : pos+2]))
	pos += 2
	if pos+n > len(b) {
		return "", pos, errors.New("mqttx: truncated string bytes")
	}
	s := string(b[pos : pos+n])
	return s, pos + n, nil
}

func readMQTTBytes(b []byte, pos int) ([]byte, int, error) {
	if pos+2 > len(b) {
		return nil, pos, errors.New("mqttx: truncated bytes length")
	}
	n := int(cborx.ReadBE16(b[pos : pos+2]))
	pos += 2
	if pos+n > len(b) {
		return nil, pos, errors.New("mqttx: truncated bytes payload")
	}
	out := make([]byte, n)
	copy(out, b[pos:pos+n])
	return out, pos + n, nil
}

// DecodePacket reads and decodes one complete MQTT 3.1.1 packet from r (tolerating 1-byte reads).
func DecodePacket(r io.Reader) (Packet, error) {
	var b0 [1]byte
	if _, err := io.ReadFull(r, b0[:]); err != nil {
		return Packet{}, err
	}
	ptype := b0[0] >> 4
	flags := b0[0] & 0x0F
	remLen, err := decodeRemainingLength(r)
	if err != nil {
		return Packet{}, err
	}
	if remLen > 32*1024*1024 {
		return Packet{}, errors.New("mqttx: packet exceeds 32 MiB")
	}
	body := make([]byte, remLen)
	if remLen > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return Packet{}, err
		}
	}

	p := Packet{Type: ptype, Flags: flags}
	pos := 0

	switch ptype {
	case PktConnect:
		if flags != 0 {
			return Packet{}, errors.New("mqttx: CONNECT invalid flags")
		}
		pname, npos, err := readMQTTString(body, pos)
		if err != nil {
			return Packet{}, err
		}
		pos = npos
		if pos+4 > len(body) {
			return Packet{}, errors.New("mqttx: truncated CONNECT header")
		}
		p.ProtoName = pname
		p.ProtoLevel = body[pos]
		cflags := body[pos+1]
		if (cflags & 0x01) != 0 {
			return Packet{}, errors.New("mqttx: CONNECT reserved flag set")
		}
		p.CleanSession = (cflags & 0x02) != 0
		p.WillFlag = (cflags & 0x04) != 0
		p.WillQoS = (cflags >> 3) & 0x03
		p.WillRetain = (cflags & 0x20) != 0
		p.HasPassword = (cflags & 0x40) != 0
		p.HasUsername = (cflags & 0x80) != 0
		p.KeepAlive = cborx.ReadBE16(body[pos+2 : pos+4])
		pos += 4

		cid, npos, err := readMQTTString(body, pos)
		if err != nil {
			return Packet{}, err
		}
		p.ClientID = cid
		pos = npos

		if p.WillFlag {
			wt, npos, err := readMQTTString(body, pos)
			if err != nil {
				return Packet{}, err
			}
			p.WillTopic = wt
			pos = npos
			wm, npos, err := readMQTTBytes(body, pos)
			if err != nil {
				return Packet{}, err
			}
			p.WillMessage = wm
			pos = npos
		}
		if p.HasUsername {
			un, npos, err := readMQTTString(body, pos)
			if err != nil {
				return Packet{}, err
			}
			p.Username = un
			pos = npos
		}
		if p.HasPassword {
			pw, npos, err := readMQTTBytes(body, pos)
			if err != nil {
				return Packet{}, err
			}
			p.Password = pw
			pos = npos
		}
		if pos != len(body) {
			return Packet{}, errors.New("mqttx: trailing bytes in CONNECT")
		}

	case PktConnack:
		if len(body) != 2 {
			return Packet{}, errors.New("mqttx: invalid CONNACK length")
		}
		p.SessionPresent = (body[0] & 0x01) != 0
		p.ReturnCode = body[1]

	case PktPublish:
		p.DUP = (flags & 0x08) != 0
		p.QoS = (flags >> 1) & 0x03
		p.Retain = (flags & 0x01) != 0
		if p.QoS == 3 {
			return Packet{}, errors.New("mqttx: invalid QoS 3")
		}
		topic, npos, err := readMQTTString(body, pos)
		if err != nil {
			return Packet{}, err
		}
		p.Topic = topic
		pos = npos
		if p.QoS > 0 {
			if pos+2 > len(body) {
				return Packet{}, errors.New("mqttx: truncated PUBLISH packet id")
			}
			p.PacketID = cborx.ReadBE16(body[pos : pos+2])
			pos += 2
		}
		p.Payload = append([]byte(nil), body[pos:]...)

	case PktPuback, PktPubrec, PktPubcomp, PktUnsuback:
		if flags != 0 || len(body) != 2 {
			return Packet{}, errors.New("mqttx: invalid PUBACK/REC/COMP/UNSUBACK")
		}
		p.PacketID = cborx.ReadBE16(body[0:2])

	case PktPubrel:
		if flags != 0x02 || len(body) != 2 {
			return Packet{}, errors.New("mqttx: invalid PUBREL")
		}
		p.PacketID = cborx.ReadBE16(body[0:2])

	case PktSubscribe:
		if flags != 0x02 || len(body) < 2 {
			return Packet{}, errors.New("mqttx: invalid SUBSCRIBE")
		}
		p.PacketID = cborx.ReadBE16(body[0:2])
		pos = 2
		for pos < len(body) {
			f, npos, err := readMQTTString(body, pos)
			if err != nil {
				return Packet{}, err
			}
			pos = npos
			if pos >= len(body) {
				return Packet{}, errors.New("mqttx: truncated SUBSCRIBE QoS")
			}
			qos := body[pos]
			pos++
			if qos > 2 {
				return Packet{}, errors.New("mqttx: invalid SUBSCRIBE QoS")
			}
			p.Filters = append(p.Filters, SubFilter{Filter: f, QoS: qos})
		}
		if len(p.Filters) == 0 {
			return Packet{}, errors.New("mqttx: empty SUBSCRIBE")
		}

	case PktSuback:
		if flags != 0 || len(body) < 3 {
			return Packet{}, errors.New("mqttx: invalid SUBACK")
		}
		p.PacketID = cborx.ReadBE16(body[0:2])
		p.ReturnCodes = append([]byte(nil), body[2:]...)

	case PktUnsubscribe:
		if flags != 0x02 || len(body) < 2 {
			return Packet{}, errors.New("mqttx: invalid UNSUBSCRIBE")
		}
		p.PacketID = cborx.ReadBE16(body[0:2])
		pos = 2
		for pos < len(body) {
			t, npos, err := readMQTTString(body, pos)
			if err != nil {
				return Packet{}, err
			}
			pos = npos
			p.Topics = append(p.Topics, t)
		}
		if len(p.Topics) == 0 {
			return Packet{}, errors.New("mqttx: empty UNSUBSCRIBE")
		}

	case PktPingreq, PktPingresp, PktDisconnect:
		if flags != 0 || len(body) != 0 {
			return Packet{}, errors.New("mqttx: invalid zero-body control packet")
		}

	default:
		return Packet{}, errors.New("mqttx: unsupported packet type")
	}
	return p, nil
}

// ---------- OASIS §4.7 Wildcard Topic Trie ----------

func splitTopicLevels(s string) []string {
	return strings.Split(s, "/")
}

// ValidateTopicFilter checks OASIS MQTT 3.1.1 §4.7 filter syntax.
func ValidateTopicFilter(filter string) bool {
	if len(filter) == 0 || coreio.IndexByteString(filter, 0) >= 0 {
		return false
	}
	levels := splitTopicLevels(filter)
	for i, seg := range levels {
		if strings.Contains(seg, "#") {
			if seg != "#" || i != len(levels)-1 {
				return false
			}
		}
		if strings.Contains(seg, "+") && seg != "+" {
			return false
		}
	}
	return true
}

// ValidatePublishTopic checks OASIS MQTT 3.1.1 §4.7 publish topic syntax (no wildcards).
func ValidatePublishTopic(topic string) bool {
	if len(topic) == 0 || coreio.IndexByteString(topic, 0) >= 0 {
		return false
	}
	return !strings.ContainsAny(topic, "+#")
}

// TopicMatch checks if a single OASIS filter matches a publish topic (useful for retained matching).
func TopicMatch(filter, topic string) bool {
	return TopicMatchOASIS(filter, topic)
}

// Wait: OASIS §4.7.1.2 says "sport/tennis/player1/#" matches "sport/tennis/player1"!
// Let's handle that exact case in TopicMatch as well: when i == len(tLvls) and fLvls[i] == "#"!
func TopicMatchOASIS(filter, topic string) bool {
	if !ValidateTopicFilter(filter) || !ValidatePublishTopic(topic) {
		return false
	}
	fLvls := splitTopicLevels(filter)
	tLvls := splitTopicLevels(topic)
	if len(topic) > 0 && topic[0] == '$' && (fLvls[0] == "+" || fLvls[0] == "#") {
		return false
	}
	ti := 0
	for fi := 0; fi < len(fLvls); fi++ {
		f := fLvls[fi]
		if f == "#" {
			return true
		}
		if ti >= len(tLvls) {
			return false
		}
		if f != "+" && f != tLvls[ti] {
			return false
		}
		ti++
	}
	return ti == len(tLvls)
}

type trieNode struct {
	children *mapx.Map[string, *trieNode]
	subs     *mapx.Map[string, uint8] // clientID -> QoS
}

func newTrieNode() *trieNode {
	return &trieNode{
		children: mapx.NewStringMap[*trieNode](),
		subs:     mapx.NewStringMap[uint8](),
	}
}

// TopicMatchResult represents a matched subscriber and its effective max QoS.
type TopicMatchResult struct {
	ClientID string
	QoS      uint8
}

// TopicTrie implements an OASIS MQTT 3.1.1 §4.7 hierarchical wildcard subscription trie.
type TopicTrie struct {
	root *trieNode
}

// NewTopicTrie creates an empty TopicTrie.
func NewTopicTrie() *TopicTrie {
	return &TopicTrie{root: newTrieNode()}
}

// Subscribe inserts or updates clientID's subscription on filter.
func (t *TopicTrie) Subscribe(filter, clientID string, qos uint8) bool {
	if !ValidateTopicFilter(filter) {
		return false
	}
	levels := splitTopicLevels(filter)
	cur := t.root
	for _, seg := range levels {
		nxt, ok := cur.children.Get(seg)
		if !ok {
			nxt = newTrieNode()
			cur.children.Put(seg, nxt)
		}
		cur = nxt
	}
	cur.subs.Put(clientID, qos)
	return true
}

// Unsubscribe removes clientID's subscription on filter.
func (t *TopicTrie) Unsubscribe(filter, clientID string) {
	if !ValidateTopicFilter(filter) {
		return
	}
	levels := splitTopicLevels(filter)
	cur := t.root
	for _, seg := range levels {
		nxt, ok := cur.children.Get(seg)
		if !ok {
			return
		}
		cur = nxt
	}
	cur.subs.Delete(clientID)
}

func collectSubMap(dst *mapx.Map[string, uint8], src *mapx.Map[string, uint8]) {
	if src == nil || src.Len() == 0 {
		return
	}
	src.ForEach(func(cid string, qos uint8) {
		if prev, ok := dst.Get(cid); !ok || qos > prev {
			dst.Put(cid, qos)
		}
	})
}

func matchNode(node *trieNode, levels []string, idx int, isDollar bool, out *mapx.Map[string, uint8]) {
	if node == nil {
		return
	}
	if idx == 0 && isDollar {
		if exact, ok := node.children.Get(levels[0]); ok {
			matchNode(exact, levels, 1, false, out)
		}
		return
	}
	if idx == len(levels) {
		collectSubMap(out, node.subs)
		if hashNode, ok := node.children.Get("#"); ok {
			collectSubMap(out, hashNode.subs)
		}
		return
	}
	if hashNode, ok := node.children.Get("#"); ok {
		collectSubMap(out, hashNode.subs)
	}
	if plusNode, ok := node.children.Get("+"); ok {
		matchNode(plusNode, levels, idx+1, false, out)
	}
	if exactNode, ok := node.children.Get(levels[idx]); ok {
		matchNode(exactNode, levels, idx+1, false, out)
	}
}

// Match returns all matching subscribers for topic (deduplicated by ClientID with max QoS).
func (t *TopicTrie) Match(topic string) []TopicMatchResult {
	if !ValidatePublishTopic(topic) {
		return nil
	}
	levels := splitTopicLevels(topic)
	isDollar := len(topic) > 0 && topic[0] == '$'
	agg := mapx.NewStringMap[uint8]()
	matchNode(t.root, levels, 0, isDollar, agg)
	if agg.Len() == 0 {
		return nil
	}
	out := make([]TopicMatchResult, 0, agg.Len())
	agg.ForEach(func(cid string, qos uint8) {
		out = append(out, TopicMatchResult{ClientID: cid, QoS: qos})
	})
	return out
}

// ---------- MQTT 3.1.1 Broker Engine ----------

type outboundState uint8

const (
	outWaitPuback outboundState = iota
	outWaitPubrec
	outWaitPubcomp
)

type outboundMsg struct {
	PacketID uint16
	Topic    string
	Payload  []byte
	QoS      uint8
	Retain   bool
	State    outboundState
}

type retainedMsg struct {
	Topic   string
	Payload []byte
	QoS     uint8
}

type willMsg struct {
	Topic   string
	Payload []byte
	QoS     uint8
	Retain  bool
}

type clientSession struct {
	clientID     string
	cleanSession bool
	subs         *mapx.Map[string, uint8]
	inboundQoS2  *mapx.Map[uint16, bool]
	outbound     []outboundMsg
	nextPID      uint16
	activeConn   *clientConn
}

type clientConn struct {
	raw        net.Conn
	clientID   string
	keepAlive  uint16
	will       *willMsg
	cleanDisc  bool
	kicked     bool
	writeMu    sync.Mutex
	closed     atomic.Bool
}

func (c *clientConn) writePacket(p Packet) error {
	raw, err := EncodePacket(p)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return errors.New("mqttx: client closed")
	}
	_ = c.raw.SetWriteDeadline(time.Now().Add(5 * time.Second))
	for len(raw) > 0 {
		n, werr := c.raw.Write(raw)
		if werr != nil {
			_ = c.raw.SetWriteDeadline(time.Time{})
			return werr
		}
		raw = raw[n:]
	}
	_ = c.raw.SetWriteDeadline(time.Time{})
	return nil
}

func (c *clientConn) closeRaw() {
	if !c.closed.Swap(true) {
		_ = c.raw.Close()
	}
}

func u16Hash(v uint16) uint64 {
	x := uint64(v) ^ 0x9e3779b97f4a7c15
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return x
}
func u16Eq(a, b uint16) bool { return a == b }

// Broker implements an OASIS MQTT 3.1.1 broker with QoS 0/1/2, Retained, LWT, and WAL persistence.
type Broker struct {
	dataDir        string
	keepaliveGrace time.Duration
	wal            *walx.DB

	mu       sync.Mutex
	trie     *TopicTrie
	sessions *mapx.Map[string, *clientSession]
	retained *mapx.Map[string, retainedMsg]
	autoSeq  uint64

	lnMu      sync.Mutex
	ln        net.Listener
	closing   atomic.Bool
	wg        sync.WaitGroup
	connMu    sync.Mutex
	conns     []*clientConn
	closeOnce sync.Once
}

// NewBroker creates an MQTT Broker (restoring retained & CleanSession=0 state from dataDir if non-empty).
func NewBroker(dataDir string, keepaliveGrace time.Duration) (*Broker, error) {
	b := &Broker{
		dataDir:        dataDir,
		keepaliveGrace: keepaliveGrace,
		trie:           NewTopicTrie(),
		sessions:       mapx.NewStringMap[*clientSession](),
		retained:       mapx.NewStringMap[retainedMsg](),
	}
	if dataDir != "" {
		db, err := walx.Open(dataDir, walx.Options{MaxSegBytes: 4 * 1024 * 1024})
		if err != nil {
			return nil, err
		}
		b.wal = db
		if err := b.restoreFromWAL(); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return b, nil
}

func encodeSessionWAL(s *clientSession) []byte {
	var subsArr []respx.Value
	s.subs.ForEach(func(filter string, qos uint8) {
		subsArr = append(subsArr, respx.Value{Kind: respx.KindArray, Arr: []respx.Value{
			{Kind: respx.KindBulkString, Bytes: []byte(filter)},
			{Kind: respx.KindInteger, Int: int64(qos)},
		}})
	})
	var inQoS2Arr []respx.Value
	s.inboundQoS2.ForEach(func(pid uint16, _ bool) {
		inQoS2Arr = append(inQoS2Arr, respx.Value{Kind: respx.KindInteger, Int: int64(pid)})
	})
	var outArr []respx.Value
	for _, ob := range s.outbound {
		outArr = append(outArr, respx.Value{Kind: respx.KindArray, Arr: []respx.Value{
			{Kind: respx.KindInteger, Int: int64(ob.PacketID)},
			{Kind: respx.KindBulkString, Bytes: []byte(ob.Topic)},
			{Kind: respx.KindBulkString, Bytes: ob.Payload},
			{Kind: respx.KindInteger, Int: int64(ob.QoS)},
			{Kind: respx.KindInteger, Int: int64(ob.State)},
		}})
	}
	return respx.EncodeRESP(respx.Value{Kind: respx.KindArray, Arr: []respx.Value{
		{Kind: respx.KindInteger, Int: int64(s.nextPID)},
		{Kind: respx.KindArray, Arr: subsArr},
		{Kind: respx.KindArray, Arr: inQoS2Arr},
		{Kind: respx.KindArray, Arr: outArr},
	}})
}

func (b *Broker) persistSessionLocked(s *clientSession) {
	if b.wal == nil || s.cleanSession {
		return
	}
	_ = b.wal.Put("sess:"+s.clientID, encodeSessionWAL(s), true)
}

func (b *Broker) deleteSessionWALLocked(cid string) {
	if b.wal == nil {
		return
	}
	_ = b.wal.Delete("sess:"+cid, true)
}

func (b *Broker) persistRetainedLocked(topic string, rm *retainedMsg) {
	if b.wal == nil {
		return
	}
	if rm == nil {
		_ = b.wal.Delete("ret:"+topic, true)
		return
	}
	val := respx.EncodeRESP(respx.Value{Kind: respx.KindArray, Arr: []respx.Value{
		{Kind: respx.KindInteger, Int: int64(rm.QoS)},
		{Kind: respx.KindBulkString, Bytes: rm.Payload},
	}})
	_ = b.wal.Put("ret:"+topic, val, true)
}

func (b *Broker) restoreFromWAL() error {
	rets, err := b.wal.ScanPrefix("ret:")
	if err != nil {
		return err
	}
	for _, ent := range rets {
		topic := strings.TrimPrefix(ent.Key, "ret:")
		buf := append([]byte(nil), ent.Value...)
		v, ok, derr := respx.DecodeRESP(&buf)
		if derr != nil || !ok || v.Kind != respx.KindArray || len(v.Arr) != 2 {
			continue
		}
		b.retained.Put(topic, retainedMsg{
			Topic:   topic,
			QoS:     uint8(v.Arr[0].Int),
			Payload: v.Arr[1].Bytes,
		})
	}

	sessEnts, err := b.wal.ScanPrefix("sess:")
	if err != nil {
		return err
	}
	for _, ent := range sessEnts {
		cid := strings.TrimPrefix(ent.Key, "sess:")
		buf := append([]byte(nil), ent.Value...)
		v, ok, derr := respx.DecodeRESP(&buf)
		if derr != nil || !ok || v.Kind != respx.KindArray || len(v.Arr) != 4 {
			continue
		}
		s := &clientSession{
			clientID:     cid,
			cleanSession: false,
			subs:         mapx.NewStringMap[uint8](),
			inboundQoS2:  mapx.New[uint16, bool](u16Hash, u16Eq),
			nextPID:      uint16(v.Arr[0].Int),
		}
		for _, subItem := range v.Arr[1].Arr {
			if len(subItem.Arr) == 2 {
				f := string(subItem.Arr[0].Bytes)
				q := uint8(subItem.Arr[1].Int)
				s.subs.Put(f, q)
				b.trie.Subscribe(f, cid, q)
			}
		}
		for _, pItem := range v.Arr[2].Arr {
			s.inboundQoS2.Put(uint16(pItem.Int), true)
		}
		for _, oItem := range v.Arr[3].Arr {
			if len(oItem.Arr) == 5 {
				s.outbound = append(s.outbound, outboundMsg{
					PacketID: uint16(oItem.Arr[0].Int),
					Topic:    string(oItem.Arr[1].Bytes),
					Payload:  oItem.Arr[2].Bytes,
					QoS:      uint8(oItem.Arr[3].Int),
					State:    outboundState(oItem.Arr[4].Int),
				})
			}
		}
		b.sessions.Put(cid, s)
	}
	return nil
}

func (b *Broker) trackConn(c *clientConn) {
	b.connMu.Lock()
	b.conns = append(b.conns, c)
	b.connMu.Unlock()
}

func (b *Broker) untrackConn(c *clientConn) {
	b.connMu.Lock()
	for i, cc := range b.conns {
		if cc == c {
			last := len(b.conns) - 1
			b.conns[i] = b.conns[last]
			b.conns[last] = nil
			b.conns = b.conns[:last]
			break
		}
	}
	b.connMu.Unlock()
}

// Serve accepts client connections on ln until Shutdown.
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
		cc := &clientConn{raw: c}
		b.trackConn(cc)
		b.wg.Add(1)
		go func(conn *clientConn) {
			defer b.wg.Done()
			defer b.untrackConn(conn)
			b.handleClient(conn)
		}(cc)
	}
}

// Shutdown closes listener, closes active clients cleanly (without firing LWT), and closes WAL.
func (b *Broker) Shutdown(grace time.Duration) {
	b.closeOnce.Do(func() {
		b.closing.Store(true)
		b.lnMu.Lock()
		ln := b.ln
		b.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}

		b.connMu.Lock()
		conns := append([]*clientConn(nil), b.conns...)
		b.connMu.Unlock()
		for _, cc := range conns {
			cc.closeRaw()
		}

		if grace <= 0 {
			grace = 1500 * time.Millisecond
		}
		done := make(chan struct{})
		go func() {
			b.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(grace):
		}

		if b.wal != nil {
			_ = b.wal.Sync()
			_ = b.wal.Close()
		}
	})
}

func (s *clientSession) allocPID() uint16 {
	s.nextPID++
	if s.nextPID == 0 {
		s.nextPID = 1
	}
	return s.nextPID
}

type sendAction struct {
	conn *clientConn
	pkt  Packet
}

func (b *Broker) publishLocked(topic string, payload []byte, pubQoS uint8, retain bool) []sendAction {
	if retain {
		if len(payload) == 0 {
			b.retained.Delete(topic)
			b.persistRetainedLocked(topic, nil)
		} else {
			cp := append([]byte(nil), payload...)
			rm := retainedMsg{Topic: topic, Payload: cp, QoS: pubQoS}
			b.retained.Put(topic, rm)
			b.persistRetainedLocked(topic, &rm)
		}
	}

	var actions []sendAction
	matches := b.trie.Match(topic)
	for _, m := range matches {
		subSess, ok := b.sessions.Get(m.ClientID)
		if !ok {
			continue
		}
		effQoS := pubQoS
		if m.QoS < effQoS {
			effQoS = m.QoS
		}
		if effQoS == 0 {
			if subSess.activeConn != nil {
				actions = append(actions, sendAction{
					conn: subSess.activeConn,
					pkt: Packet{
						Type:    PktPublish,
						QoS:     0,
						Topic:   topic,
						Payload: append([]byte(nil), payload...),
					},
				})
			}
			continue
		}

		pid := subSess.allocPID()
		st := outWaitPuback
		if effQoS == 2 {
			st = outWaitPubrec
		}
		cp := append([]byte(nil), payload...)
		subSess.outbound = append(subSess.outbound, outboundMsg{
			PacketID: pid,
			Topic:    topic,
			Payload:  cp,
			QoS:      effQoS,
			State:    st,
		})
		b.persistSessionLocked(subSess)
		if subSess.activeConn != nil {
			actions = append(actions, sendAction{
				conn: subSess.activeConn,
				pkt: Packet{
					Type:     PktPublish,
					QoS:      effQoS,
					PacketID: pid,
					Topic:    topic,
					Payload:  cp,
				},
			})
		}
	}
	return actions
}

func (b *Broker) handleClient(cc *clientConn) {
	defer cc.closeRaw()

	_ = cc.raw.SetReadDeadline(time.Now().Add(5 * time.Second))
	firstPkt, err := DecodePacket(cc.raw)
	if err != nil || firstPkt.Type != PktConnect {
		return
	}
	if firstPkt.ProtoName != "MQTT" || firstPkt.ProtoLevel != 4 {
		_ = cc.writePacket(Packet{Type: PktConnack, ReturnCode: 0x01})
		return
	}
	if firstPkt.ClientID == "" && !firstPkt.CleanSession {
		_ = cc.writePacket(Packet{Type: PktConnack, ReturnCode: 0x02})
		return
	}
	if firstPkt.WillFlag && !ValidatePublishTopic(firstPkt.WillTopic) {
		return
	}

	var kickOld *clientConn
	var sess *clientSession
	var resumeActions []sendAction
	var sessPresent bool

	b.mu.Lock()
	cid := firstPkt.ClientID
	if cid == "" {
		b.autoSeq++
		cid = "auto-" + coreio.FormatUintDecimal(b.autoSeq)
	}
	cc.clientID = cid
	cc.keepAlive = firstPkt.KeepAlive
	if firstPkt.WillFlag {
		cc.will = &willMsg{
			Topic:   firstPkt.WillTopic,
			Payload: append([]byte(nil), firstPkt.WillMessage...),
			QoS:     firstPkt.WillQoS,
			Retain:  firstPkt.WillRetain,
		}
	}

	existing, existed := b.sessions.Get(cid)
	if existed {
		if existing.activeConn != nil {
			kickOld = existing.activeConn
			kickOld.kicked = true
			existing.activeConn = nil
		}
		if firstPkt.CleanSession {
			// Remove old subscriptions from trie
			existing.subs.ForEach(func(f string, _ uint8) {
				b.trie.Unsubscribe(f, cid)
			})
			b.deleteSessionWALLocked(cid)
			existed = false
		}
	}

	if existed && !firstPkt.CleanSession {
		sess = existing
		sess.activeConn = cc
		sessPresent = true
		for _, ob := range sess.outbound {
			if ob.State == outWaitPubcomp {
				resumeActions = append(resumeActions, sendAction{
					conn: cc,
					pkt:  Packet{Type: PktPubrel, PacketID: ob.PacketID},
				})
			} else {
				resumeActions = append(resumeActions, sendAction{
					conn: cc,
					pkt: Packet{
						Type:     PktPublish,
						DUP:      true,
						QoS:      ob.QoS,
						PacketID: ob.PacketID,
						Topic:    ob.Topic,
						Payload:  ob.Payload,
					},
				})
			}
		}
	} else {
		sess = &clientSession{
			clientID:     cid,
			cleanSession: firstPkt.CleanSession,
			subs:         mapx.NewStringMap[uint8](),
			inboundQoS2:  mapx.New[uint16, bool](u16Hash, u16Eq),
			activeConn:   cc,
		}
		b.sessions.Put(cid, sess)
		if !sess.cleanSession {
			b.persistSessionLocked(sess)
		}
	}
	b.mu.Unlock()

	if kickOld != nil {
		kickOld.closeRaw()
	}

	if err := cc.writePacket(Packet{Type: PktConnack, SessionPresent: sessPresent, ReturnCode: 0x00}); err != nil {
		return
	}
	for _, act := range resumeActions {
		_ = act.conn.writePacket(act.pkt)
	}

	defer func() {
		var lwtActions []sendAction
		b.mu.Lock()
		if cur, ok := b.sessions.Get(cid); ok && cur == sess {
			if cur.activeConn == cc {
				cur.activeConn = nil
			}
			if sess.cleanSession && !cc.kicked {
				sess.subs.ForEach(func(f string, _ uint8) {
					b.trie.Unsubscribe(f, cid)
				})
				b.sessions.Delete(cid)
			}
		}
		// Fire LWT iff abnormal disconnect (not DISCONNECT, not duplicate takeover, not broker shutdown)
		if !cc.cleanDisc && !cc.kicked && !b.closing.Load() && cc.will != nil {
			lwtActions = b.publishLocked(cc.will.Topic, cc.will.Payload, cc.will.QoS, cc.will.Retain)
		}
		b.mu.Unlock()

		for _, act := range lwtActions {
			_ = act.conn.writePacket(act.pkt)
		}
	}()

	for {
		if cc.keepAlive > 0 {
			kaWait := time.Duration(cc.keepAlive)*1500*time.Millisecond + b.keepaliveGrace
			_ = cc.raw.SetReadDeadline(time.Now().Add(kaWait))
		} else {
			_ = cc.raw.SetReadDeadline(time.Time{})
		}

		pkt, perr := DecodePacket(cc.raw)
		if perr != nil {
			return
		}

		switch pkt.Type {
		case PktPingreq:
			if err := cc.writePacket(Packet{Type: PktPingresp}); err != nil {
				return
			}

		case PktDisconnect:
			cc.cleanDisc = true
			cc.will = nil
			return

		case PktSubscribe:
			var retCodes []uint8
			var retActions []sendAction
			b.mu.Lock()
			for _, f := range pkt.Filters {
				if !ValidateTopicFilter(f.Filter) {
					retCodes = append(retCodes, 0x80)
					continue
				}
				b.trie.Subscribe(f.Filter, cid, f.QoS)
				sess.subs.Put(f.Filter, f.QoS)
				retCodes = append(retCodes, f.QoS)

				// Immediately send matching retained messages
				b.retained.ForEach(func(topic string, rm retainedMsg) {
					if TopicMatchOASIS(f.Filter, topic) {
						effQoS := rm.QoS
						if f.QoS < effQoS {
							effQoS = f.QoS
						}
						var pid uint16
						if effQoS > 0 {
							pid = sess.allocPID()
							st := outWaitPuback
							if effQoS == 2 {
								st = outWaitPubrec
							}
							sess.outbound = append(sess.outbound, outboundMsg{
								PacketID: pid,
								Topic:    rm.Topic,
								Payload:  rm.Payload,
								QoS:      effQoS,
								Retain:   true,
								State:    st,
							})
						}
						retActions = append(retActions, sendAction{
							conn: cc,
							pkt: Packet{
								Type:     PktPublish,
								QoS:      effQoS,
								Retain:   true,
								PacketID: pid,
								Topic:    rm.Topic,
								Payload:  rm.Payload,
							},
						})
					}
				})
			}
			b.persistSessionLocked(sess)
			b.mu.Unlock()

			if err := cc.writePacket(Packet{Type: PktSuback, PacketID: pkt.PacketID, ReturnCodes: retCodes}); err != nil {
				return
			}
			for _, act := range retActions {
				_ = act.conn.writePacket(act.pkt)
			}

		case PktUnsubscribe:
			b.mu.Lock()
			for _, t := range pkt.Topics {
				b.trie.Unsubscribe(t, cid)
				sess.subs.Delete(t)
			}
			b.persistSessionLocked(sess)
			b.mu.Unlock()
			if err := cc.writePacket(Packet{Type: PktUnsuback, PacketID: pkt.PacketID}); err != nil {
				return
			}

		case PktPublish:
			if !ValidatePublishTopic(pkt.Topic) {
				return
			}
			var pubActions []sendAction
			b.mu.Lock()
			switch pkt.QoS {
			case 0:
				pubActions = b.publishLocked(pkt.Topic, pkt.Payload, 0, pkt.Retain)
			case 1:
				pubActions = b.publishLocked(pkt.Topic, pkt.Payload, 1, pkt.Retain)
			case 2:
				if !sess.inboundQoS2.Has(pkt.PacketID) {
					sess.inboundQoS2.Put(pkt.PacketID, true)
					b.persistSessionLocked(sess)
					pubActions = b.publishLocked(pkt.Topic, pkt.Payload, 2, pkt.Retain)
				}
			}
			b.mu.Unlock()

			if pkt.QoS == 1 {
				if err := cc.writePacket(Packet{Type: PktPuback, PacketID: pkt.PacketID}); err != nil {
					return
				}
			} else if pkt.QoS == 2 {
				if err := cc.writePacket(Packet{Type: PktPubrec, PacketID: pkt.PacketID}); err != nil {
					return
				}
			}
			for _, act := range pubActions {
				_ = act.conn.writePacket(act.pkt)
			}

		case PktPubrel:
			b.mu.Lock()
			sess.inboundQoS2.Delete(pkt.PacketID)
			b.persistSessionLocked(sess)
			b.mu.Unlock()
			if err := cc.writePacket(Packet{Type: PktPubcomp, PacketID: pkt.PacketID}); err != nil {
				return
			}

		case PktPuback:
			b.mu.Lock()
			for i := 0; i < len(sess.outbound); i++ {
				if sess.outbound[i].PacketID == pkt.PacketID && sess.outbound[i].State == outWaitPuback {
					sess.outbound = append(sess.outbound[:i], sess.outbound[i+1:]...)
					b.persistSessionLocked(sess)
					break
				}
			}
			b.mu.Unlock()

		case PktPubrec:
			found := false
			b.mu.Lock()
			for i := 0; i < len(sess.outbound); i++ {
				if sess.outbound[i].PacketID == pkt.PacketID {
					sess.outbound[i].State = outWaitPubcomp
					b.persistSessionLocked(sess)
					found = true
					break
				}
			}
			b.mu.Unlock()
			if found {
				_ = cc.writePacket(Packet{Type: PktPubrel, PacketID: pkt.PacketID})
			}

		case PktPubcomp:
			b.mu.Lock()
			for i := 0; i < len(sess.outbound); i++ {
				if sess.outbound[i].PacketID == pkt.PacketID && sess.outbound[i].State == outWaitPubcomp {
					sess.outbound = append(sess.outbound[:i], sess.outbound[i+1:]...)
					b.persistSessionLocked(sess)
					break
				}
			}
			b.mu.Unlock()

		default:
			return
		}
	}
}

// CLI runs the mqtt-broker command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	dataDir := ""
	graceMs := int64(50)

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "mqtt-broker: --listen requires a value\n")
				return 2
			}
			i++
			listenAddr = args[i]
		case "--data-dir":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "mqtt-broker: --data-dir requires a value\n")
				return 2
			}
			i++
			dataDir = args[i]
		case "--keepalive-grace-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "mqtt-broker: --keepalive-grace-ms requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "mqtt-broker: invalid --keepalive-grace-ms\n")
				return 2
			}
			graceMs = v
		default:
			_, _ = io.WriteString(stderr, "mqtt-broker: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" {
		_, _ = io.WriteString(stderr, "usage: mqtt-broker --listen <HOST:PORT> [--data-dir <WAL_DIR>] [--keepalive-grace-ms <G>]\n")
		return 2
	}

	brk, err := NewBroker(dataDir, time.Duration(graceMs)*time.Millisecond)
	if err != nil {
		_, _ = io.WriteString(stderr, "mqtt-broker: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		brk.Shutdown(500 * time.Millisecond)
		_, _ = io.WriteString(stderr, "mqtt-broker: listen failed: "+err.Error()+"\n")
		return 1
	}

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- brk.Serve(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		brk.Shutdown(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "mqtt-broker: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
