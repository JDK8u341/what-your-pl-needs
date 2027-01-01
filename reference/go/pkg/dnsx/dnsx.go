package dnsx

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

const (
	TypeA     uint16 = 1
	TypeCNAME uint16 = 5
	TypeMX    uint16 = 15
	TypeTXT   uint16 = 16
	TypeAAAA  uint16 = 28
	TypeSRV   uint16 = 33

	ClassIN uint16 = 1

	FlagQR uint16 = 0x8000
	FlagTC uint16 = 0x0200
	FlagRD uint16 = 0x0100
)

func init() {
	_ = clispec.FlagSpec{}
}

// ParseRRType parses a DNS RR type string (case-insensitive) into its wire uint16 code.
func ParseRRType(s string) (uint16, bool) {
	switch coreio.ToLowerASCII(coreio.TrimASCIISpace(s)) {
	case "a":
		return TypeA, true
	case "cname":
		return TypeCNAME, true
	case "mx":
		return TypeMX, true
	case "txt":
		return TypeTXT, true
	case "aaaa":
		return TypeAAAA, true
	case "srv":
		return TypeSRV, true
	default:
		return 0, false
	}
}

// RRTypeName formats a DNS RR type code into its canonical uppercase string.
func RRTypeName(t uint16) string {
	switch t {
	case TypeA:
		return "A"
	case TypeCNAME:
		return "CNAME"
	case TypeMX:
		return "MX"
	case TypeTXT:
		return "TXT"
	case TypeAAAA:
		return "AAAA"
	case TypeSRV:
		return "SRV"
	default:
		return "TYPE_" + coreio.FormatUintDecimal(uint64(t))
	}
}

// RCodeName returns the canonical DNS RCODE name.
func RCodeName(rcode uint8) string {
	switch rcode {
	case 0:
		return "NOERROR"
	case 1:
		return "FORMERR"
	case 2:
		return "SERVFAIL"
	case 3:
		return "NXDOMAIN"
	case 4:
		return "NOTIMP"
	case 5:
		return "REFUSED"
	default:
		return "RCODE_" + coreio.FormatUintDecimal(uint64(rcode))
	}
}

// Header is the 12-byte RFC 1035 DNS message header.
type Header struct {
	ID      uint16
	Flags   uint16
	QDCount uint16
	ANCount uint16
	NSCount uint16
	ARCount uint16
}

// Question represents a DNS question entry.
type Question struct {
	Name  string
	Type  uint16
	Class uint16
}

// MXData represents parsed MX RDATA.
type MXData struct {
	Preference uint16
	Exchange   string
}

// SRVData represents parsed SRV RDATA.
type SRVData struct {
	Priority uint16
	Weight   uint16
	Port     uint16
	Target   string
}

// ResourceRecord represents a decoded DNS resource record.
type ResourceRecord struct {
	Name  string
	Type  uint16
	Class uint16
	TTL   uint32
	RData []byte

	Addr     string   // A / AAAA
	Target   string   // CNAME
	TXT      []string // TXT
	MX       *MXData  // MX
	SRV      *SRVData // SRV
}

// Message represents a complete decoded DNS wire message.
type Message struct {
	Header            Header
	Questions         []Question
	Answers           []ResourceRecord
	Authorities       []ResourceRecord
	Additionals       []ResourceRecord
	Transport         string
	TruncatedFallback bool
}

// IsResponse reports whether QR == 1.
func (m Message) IsResponse() bool {
	return (m.Header.Flags & FlagQR) != 0
}

// IsTruncated reports whether TC == 1.
func (m Message) IsTruncated() bool {
	return (m.Header.Flags & FlagTC) != 0
}

// RCode returns the 4-bit RCODE from Flags.
func (m Message) RCode() uint8 {
	return uint8(m.Header.Flags & 0x000F)
}

// EncodeName encodes a domain name into RFC 1035 wire labels.
func EncodeName(name string) ([]byte, error) {
	trimmed := coreio.TrimASCIISpace(name)
	if trimmed == "" {
		return nil, errors.New("dnsx: empty domain name")
	}
	if trimmed == "." {
		return []byte{0}, nil
	}
	if strings.HasSuffix(trimmed, ".") {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if trimmed == "" {
		return nil, errors.New("dnsx: invalid domain name")
	}

	var out []byte
	pos := 0
	for pos <= len(trimmed) {
		rel := coreio.IndexByteString(trimmed[pos:], '.')
		var lbl string
		done := false
		if rel < 0 {
			lbl = trimmed[pos:]
			done = true
		} else {
			lbl = trimmed[pos : pos+rel]
			pos += rel + 1
		}
		if len(lbl) == 0 || len(lbl) > 63 {
			return nil, errors.New("dnsx: invalid DNS label length")
		}
		out = append(out, byte(len(lbl)))
		out = append(out, lbl...)
		if done {
			break
		}
	}
	out = append(out, 0)
	if len(out) > 255 {
		return nil, errors.New("dnsx: domain name exceeds 255 wire bytes")
	}
	return out, nil
}

// EncodeQuery builds a standard RFC 1035 query packet (RD=1, QDCOUNT=1).
func EncodeQuery(id uint16, name string, qtype uint16) ([]byte, error) {
	qname, err := EncodeName(name)
	if err != nil {
		return nil, err
	}
	pkt := make([]byte, 12+len(qname)+4)
	cborx.WriteBE16(pkt[0:2], id)
	cborx.WriteBE16(pkt[2:4], FlagRD)
	cborx.WriteBE16(pkt[4:6], 1)
	cborx.WriteBE16(pkt[6:8], 0)
	cborx.WriteBE16(pkt[8:10], 0)
	cborx.WriteBE16(pkt[10:12], 0)
	copy(pkt[12:], qname)
	off := 12 + len(qname)
	cborx.WriteBE16(pkt[off:off+2], qtype)
	cborx.WriteBE16(pkt[off+2:off+4], ClassIN)
	return pkt, nil
}

// DecodeName decodes a DNS wire domain name with strict pointer loop, forward-jump, and bounds guards.
func DecodeName(pkt []byte, startOff int) (string, int, error) {
	if startOff < 12 || startOff >= len(pkt) {
		return "", 0, errors.New("dnsx: name offset out of bounds")
	}
	off := startOff
	nextOff := -1
	jumped := false
	var visited [64]int
	visitedCount := 0
	jumps := 0
	var labels []string
	totalWire := 0

	for {
		if off < 0 || off >= len(pkt) {
			return "", 0, errors.New("dnsx: name offset out of bounds")
		}
		tag := pkt[off]
		if tag == 0 {
			totalWire++
			if totalWire > 255 {
				return "", 0, errors.New("dnsx: decoded domain name exceeds 255 bytes")
			}
			if !jumped {
				nextOff = off + 1
			}
			break
		}
		if (tag & 0xC0) == 0xC0 {
			if off+1 >= len(pkt) {
				return "", 0, errors.New("dnsx: truncated compression pointer")
			}
			ptr := (int(tag&0x3F) << 8) | int(pkt[off+1])
			if ptr < 12 || ptr >= len(pkt) || ptr >= off {
				return "", 0, errors.New("dnsx: invalid or forward compression pointer")
			}
			for i := 0; i < visitedCount; i++ {
				if visited[i] == ptr {
					return "", 0, errors.New("dnsx: compression pointer loop detected")
				}
			}
			jumps++
			if jumps > 64 || visitedCount >= len(visited) {
				return "", 0, errors.New("dnsx: compression pointer hop limit exceeded")
			}
			visited[visitedCount] = ptr
			visitedCount++
			if !jumped {
				nextOff = off + 2
			}
			jumped = true
			off = ptr
			continue
		}
		if (tag & 0xC0) != 0 {
			return "", 0, errors.New("dnsx: reserved label tag")
		}
		llen := int(tag)
		if off+1+llen > len(pkt) {
			return "", 0, errors.New("dnsx: truncated DNS label")
		}
		totalWire += 1 + llen
		if totalWire > 255 {
			return "", 0, errors.New("dnsx: decoded domain name exceeds 255 bytes")
		}
		labels = append(labels, string(pkt[off+1:off+1+llen]))
		off += 1 + llen
	}

	if nextOff < 0 {
		return "", 0, errors.New("dnsx: internal name decode error")
	}
	if len(labels) == 0 {
		return ".", nextOff, nil
	}
	return strings.Join(labels, "."), nextOff, nil
}

func formatIPv4(b []byte) string {
	return coreio.FormatUintDecimal(uint64(b[0])) + "." +
		coreio.FormatUintDecimal(uint64(b[1])) + "." +
		coreio.FormatUintDecimal(uint64(b[2])) + "." +
		coreio.FormatUintDecimal(uint64(b[3]))
}

var hexDigitsLower = "0123456789abcdef"

func appendHex16(dst []byte, v uint16) []byte {
	if v == 0 {
		return append(dst, '0')
	}
	var tmp [4]byte
	i := 4
	for v > 0 {
		i--
		tmp[i] = hexDigitsLower[v&0xF]
		v >>= 4
	}
	return append(dst, tmp[i:]...)
}

// formatIPv6RFC5952 formats 16 bytes into canonical RFC 5952 compressed lowercase IPv6 text.
func formatIPv6RFC5952(b []byte) string {
	var groups [8]uint16
	for i := 0; i < 8; i++ {
		groups[i] = (uint16(b[2*i]) << 8) | uint16(b[2*i+1])
	}
	bestStart := -1
	bestLen := 0
	curStart := -1
	curLen := 0
	for i := 0; i < 8; i++ {
		if groups[i] == 0 {
			if curStart < 0 {
				curStart = i
				curLen = 1
			} else {
				curLen++
			}
			if curLen > bestLen {
				bestStart = curStart
				bestLen = curLen
			}
		} else {
			curStart = -1
			curLen = 0
		}
	}
	if bestLen < 2 {
		bestStart = -1
		bestLen = 0
	}

	var out []byte
	for i := 0; i < 8; {
		if i == bestStart {
			out = append(out, ':', ':')
			i += bestLen
			continue
		}
		if i > 0 && !(i == bestStart+bestLen) {
			out = append(out, ':')
		}
		out = appendHex16(out, groups[i])
		i++
	}
	return string(out)
}

func decodeRR(pkt []byte, off int) (ResourceRecord, int, error) {
	name, pos, err := DecodeName(pkt, off)
	if err != nil {
		return ResourceRecord{}, 0, err
	}
	if pos+10 > len(pkt) {
		return ResourceRecord{}, 0, errors.New("dnsx: truncated RR fixed header")
	}
	rtype := cborx.ReadBE16(pkt[pos : pos+2])
	rclass := cborx.ReadBE16(pkt[pos+2 : pos+4])
	ttl := cborx.ReadBE32(pkt[pos+4 : pos+8])
	rdlen := int(cborx.ReadBE16(pkt[pos+8 : pos+10]))
	rdataStart := pos + 10
	rdataEnd := rdataStart + rdlen
	if rdataEnd > len(pkt) {
		return ResourceRecord{}, 0, errors.New("dnsx: RR RDLENGTH overflows packet")
	}

	rr := ResourceRecord{
		Name:  name,
		Type:  rtype,
		Class: rclass,
		TTL:   ttl,
		RData: append([]byte(nil), pkt[rdataStart:rdataEnd]...),
	}

	switch rtype {
	case TypeA:
		if rdlen != 4 {
			return ResourceRecord{}, 0, errors.New("dnsx: invalid A record RDLENGTH")
		}
		rr.Addr = formatIPv4(pkt[rdataStart:rdataEnd])
	case TypeAAAA:
		if rdlen != 16 {
			return ResourceRecord{}, 0, errors.New("dnsx: invalid AAAA record RDLENGTH")
		}
		rr.Addr = formatIPv6RFC5952(pkt[rdataStart:rdataEnd])
	case TypeCNAME:
		target, nextOff, err := DecodeName(pkt, rdataStart)
		if err != nil {
			return ResourceRecord{}, 0, err
		}
		if nextOff != rdataEnd {
			return ResourceRecord{}, 0, errors.New("dnsx: CNAME RDLENGTH mismatch")
		}
		rr.Target = target
	case TypeTXT:
		if rdlen == 0 {
			return ResourceRecord{}, 0, errors.New("dnsx: empty TXT RDATA")
		}
		p := rdataStart
		for p < rdataEnd {
			slen := int(pkt[p])
			p++
			if p+slen > rdataEnd {
				return ResourceRecord{}, 0, errors.New("dnsx: truncated TXT string")
			}
			rr.TXT = append(rr.TXT, string(pkt[p:p+slen]))
			p += slen
		}
	case TypeMX:
		if rdlen < 3 {
			return ResourceRecord{}, 0, errors.New("dnsx: truncated MX RDATA")
		}
		pref := cborx.ReadBE16(pkt[rdataStart : rdataStart+2])
		exch, nextOff, err := DecodeName(pkt, rdataStart+2)
		if err != nil {
			return ResourceRecord{}, 0, err
		}
		if nextOff != rdataEnd {
			return ResourceRecord{}, 0, errors.New("dnsx: MX RDLENGTH mismatch")
		}
		rr.MX = &MXData{Preference: pref, Exchange: exch}
	case TypeSRV:
		if rdlen < 7 {
			return ResourceRecord{}, 0, errors.New("dnsx: truncated SRV RDATA")
		}
		prio := cborx.ReadBE16(pkt[rdataStart : rdataStart+2])
		weight := cborx.ReadBE16(pkt[rdataStart+2 : rdataStart+4])
		port := cborx.ReadBE16(pkt[rdataStart+4 : rdataStart+6])
		target, nextOff, err := DecodeName(pkt, rdataStart+6)
		if err != nil {
			return ResourceRecord{}, 0, err
		}
		if nextOff != rdataEnd {
			return ResourceRecord{}, 0, errors.New("dnsx: SRV RDLENGTH mismatch")
		}
		rr.SRV = &SRVData{Priority: prio, Weight: weight, Port: port, Target: target}
	}

	return rr, rdataEnd, nil
}

// DecodeMessage decodes a full RFC 1035 wire packet.
func DecodeMessage(pkt []byte) (Message, error) {
	if len(pkt) < 12 {
		return Message{}, errors.New("dnsx: packet shorter than 12-byte header")
	}
	hdr := Header{
		ID:      cborx.ReadBE16(pkt[0:2]),
		Flags:   cborx.ReadBE16(pkt[2:4]),
		QDCount: cborx.ReadBE16(pkt[4:6]),
		ANCount: cborx.ReadBE16(pkt[6:8]),
		NSCount: cborx.ReadBE16(pkt[8:10]),
		ARCount: cborx.ReadBE16(pkt[10:12]),
	}
	msg := Message{Header: hdr}
	off := 12

	for i := 0; i < int(hdr.QDCount); i++ {
		name, nextOff, err := DecodeName(pkt, off)
		if err != nil {
			return Message{}, err
		}
		if nextOff+4 > len(pkt) {
			return Message{}, errors.New("dnsx: truncated question entry")
		}
		q := Question{
			Name:  name,
			Type:  cborx.ReadBE16(pkt[nextOff : nextOff+2]),
			Class: cborx.ReadBE16(pkt[nextOff+2 : nextOff+4]),
		}
		msg.Questions = append(msg.Questions, q)
		off = nextOff + 4
	}

	for i := 0; i < int(hdr.ANCount); i++ {
		rr, nextOff, err := decodeRR(pkt, off)
		if err != nil {
			return Message{}, err
		}
		msg.Answers = append(msg.Answers, rr)
		off = nextOff
	}
	for i := 0; i < int(hdr.NSCount); i++ {
		rr, nextOff, err := decodeRR(pkt, off)
		if err != nil {
			return Message{}, err
		}
		msg.Authorities = append(msg.Authorities, rr)
		off = nextOff
	}
	for i := 0; i < int(hdr.ARCount); i++ {
		rr, nextOff, err := decodeRR(pkt, off)
		if err != nil {
			return Message{}, err
		}
		msg.Additionals = append(msg.Additionals, rr)
		off = nextOff
	}

	return msg, nil
}

// ResolveOpts configures DNS resolution over UDP with retries and TCP fallback.
type ResolveOpts struct {
	Timeout time.Duration
	Retries int
	UseTCP  bool
	ID      uint16
	HasID   bool
}

func randomTxID() (uint16, error) {
	var b [2]byte
	var ent logx.SystemEntropy
	if err := ent.ReadBytes(b[:]); err != nil {
		return 0, err
	}
	id := (uint16(b[0]) << 8) | uint16(b[1])
	if id == 0 {
		id = 1
	}
	return id, nil
}

func resolveTCP(serverAddr string, query []byte, queryID uint16, timeout time.Duration) (Message, error) {
	conn, err := net.DialTimeout("tcp", serverAddr, timeout)
	if err != nil {
		return Message{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	framed := make([]byte, 2+len(query))
	cborx.WriteBE16(framed[0:2], uint16(len(query)))
	copy(framed[2:], query)
	for rem := framed; len(rem) > 0; {
		n, werr := conn.Write(rem)
		if werr != nil {
			return Message{}, werr
		}
		rem = rem[n:]
	}

	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return Message{}, err
	}
	respLen := int(cborx.ReadBE16(lenBuf[:]))
	if respLen < 12 {
		return Message{}, errors.New("dnsx: truncated TCP DNS response")
	}
	respBuf := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respBuf); err != nil {
		return Message{}, err
	}

	msg, err := DecodeMessage(respBuf)
	if err != nil {
		return Message{}, err
	}
	if !msg.IsResponse() || msg.Header.ID != queryID {
		return Message{}, errors.New("dnsx: TCP response QR/ID mismatch")
	}
	msg.Transport = "tcp"
	return msg, nil
}

// Resolve sends a DNS query over UDP (retrying on timeout) and upgrades to TCP on TC=1 or UseTCP.
func Resolve(serverAddr, name string, qtype uint16, opts ResolveOpts) (Message, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 400 * time.Millisecond
	}
	if opts.Retries < 0 {
		opts.Retries = 0
	}
	txID := opts.ID
	if !opts.HasID {
		var err error
		txID, err = randomTxID()
		if err != nil {
			return Message{}, err
		}
	}
	query, err := EncodeQuery(txID, name, qtype)
	if err != nil {
		return Message{}, err
	}

	if opts.UseTCP {
		msg, err := resolveTCP(serverAddr, query, txID, opts.Timeout)
		if err != nil {
			return Message{}, err
		}
		msg.TruncatedFallback = false
		return msg, nil
	}

	attempts := 1 + opts.Retries
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		conn, err := net.DialTimeout("udp", serverAddr, opts.Timeout)
		if err != nil {
			lastErr = err
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(opts.Timeout))
		_, werr := conn.Write(query)
		if werr != nil {
			_ = conn.Close()
			lastErr = werr
			continue
		}

		buf := make([]byte, 4096)
		attemptTimedOut := false
		for {
			n, rerr := conn.Read(buf)
			if rerr != nil {
				lastErr = rerr
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					attemptTimedOut = true
				}
				break
			}
			msg, derr := DecodeMessage(buf[:n])
			if derr != nil {
				_ = conn.Close()
				return Message{}, derr
			}
			if !msg.IsResponse() || msg.Header.ID != txID {
				lastErr = errors.New("dnsx: response QR/ID mismatch")
				continue
			}
			_ = conn.Close()
			if msg.IsTruncated() {
				tcpMsg, terr := resolveTCP(serverAddr, query, txID, opts.Timeout)
				if terr != nil {
					return Message{}, terr
				}
				tcpMsg.TruncatedFallback = true
				return tcpMsg, nil
			}
			msg.Transport = "udp"
			msg.TruncatedFallback = false
			return msg, nil
		}
		_ = conn.Close()
		if !attemptTimedOut && lastErr != nil {
			continue
		}
	}

	if lastErr == nil {
		lastErr = errors.New("dnsx: query timed out")
	}
	return Message{}, lastErr
}

// MessageToJSON converts a decoded DNS Message into the canonical #51 JSON schema.
func MessageToJSON(msg Message, qname string, qtype uint16) *jsonx.Value {
	root := jsonx.ObjectVal()
	root.ObjSet("id", jsonx.UintVal(uint64(msg.Header.ID)))
	rcode := msg.RCode()
	root.ObjSet("rcode", jsonx.UintVal(uint64(rcode)))
	root.ObjSet("rcode_name", jsonx.StringVal(RCodeName(rcode)))
	root.ObjSet("transport", jsonx.StringVal(msg.Transport))
	root.ObjSet("truncated_fallback", jsonx.BoolVal(msg.TruncatedFallback))

	qObj := jsonx.ObjectVal()
	if len(msg.Questions) > 0 {
		qObj.ObjSet("name", jsonx.StringVal(msg.Questions[0].Name))
		qObj.ObjSet("type", jsonx.StringVal(RRTypeName(msg.Questions[0].Type)))
	} else {
		qObj.ObjSet("name", jsonx.StringVal(qname))
		qObj.ObjSet("type", jsonx.StringVal(RRTypeName(qtype)))
	}
	root.ObjSet("question", qObj)

	ansArr := make([]*jsonx.Value, 0, len(msg.Answers))
	for _, rr := range msg.Answers {
		aObj := jsonx.ObjectVal()
		aObj.ObjSet("name", jsonx.StringVal(rr.Name))
		aObj.ObjSet("type", jsonx.StringVal(RRTypeName(rr.Type)))
		aObj.ObjSet("ttl", jsonx.UintVal(uint64(rr.TTL)))
		switch rr.Type {
		case TypeA, TypeAAAA:
			aObj.ObjSet("data", jsonx.StringVal(rr.Addr))
		case TypeCNAME:
			aObj.ObjSet("data", jsonx.StringVal(rr.Target))
		case TypeTXT:
			items := make([]*jsonx.Value, len(rr.TXT))
			for i, s := range rr.TXT {
				items[i] = jsonx.StringVal(s)
			}
			aObj.ObjSet("data", jsonx.ArrayVal(items))
		case TypeMX:
			mxObj := jsonx.ObjectVal()
			if rr.MX != nil {
				mxObj.ObjSet("preference", jsonx.UintVal(uint64(rr.MX.Preference)))
				mxObj.ObjSet("exchange", jsonx.StringVal(rr.MX.Exchange))
			}
			aObj.ObjSet("data", mxObj)
		case TypeSRV:
			srvObj := jsonx.ObjectVal()
			if rr.SRV != nil {
				srvObj.ObjSet("priority", jsonx.UintVal(uint64(rr.SRV.Priority)))
				srvObj.ObjSet("weight", jsonx.UintVal(uint64(rr.SRV.Weight)))
				srvObj.ObjSet("port", jsonx.UintVal(uint64(rr.SRV.Port)))
				srvObj.ObjSet("target", jsonx.StringVal(rr.SRV.Target))
			}
			aObj.ObjSet("data", srvObj)
		default:
			aObj.ObjSet("data", jsonx.StringVal(""))
		}
		ansArr = append(ansArr, aObj)
	}
	root.ObjSet("answers", jsonx.ArrayVal(ansArr))
	return root
}

// CLI implements the dns-wire command entrypoint.
func CLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "query" {
		_, _ = io.WriteString(stderr, "usage: dns-wire query --server <HOST:PORT> --name <DOMAIN> [--type <RRTYPE>] [--timeout-ms <T>] [--retries <R>] [--tcp]\n")
		return 2
	}

	var serverAddr, domain string
	typeStr := "A"
	timeoutMs := int64(400)
	retries := int64(2)
	useTCP := false

	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch arg {
		case "--server":
			if i+1 >= len(rest) {
				_, _ = io.WriteString(stderr, "dns-wire: --server requires a value\n")
				return 2
			}
			i++
			serverAddr = rest[i]
		case "--name":
			if i+1 >= len(rest) {
				_, _ = io.WriteString(stderr, "dns-wire: --name requires a value\n")
				return 2
			}
			i++
			domain = rest[i]
		case "--type":
			if i+1 >= len(rest) {
				_, _ = io.WriteString(stderr, "dns-wire: --type requires a value\n")
				return 2
			}
			i++
			typeStr = rest[i]
		case "--timeout-ms":
			if i+1 >= len(rest) {
				_, _ = io.WriteString(stderr, "dns-wire: --timeout-ms requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(rest[i])
			if !ok {
				_, _ = io.WriteString(stderr, "dns-wire: invalid --timeout-ms\n")
				return 2
			}
			timeoutMs = v
		case "--retries":
			if i+1 >= len(rest) {
				_, _ = io.WriteString(stderr, "dns-wire: --retries requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(rest[i])
			if !ok {
				_, _ = io.WriteString(stderr, "dns-wire: invalid --retries\n")
				return 2
			}
			retries = v
		case "--tcp":
			useTCP = true
		default:
			_, _ = io.WriteString(stderr, "dns-wire: unknown flag: "+arg+"\n")
			return 2
		}
	}

	if serverAddr == "" || domain == "" {
		_, _ = io.WriteString(stderr, "dns-wire: --server and --name are required\n")
		return 2
	}
	if timeoutMs <= 0 || retries < 0 {
		_, _ = io.WriteString(stderr, "dns-wire: --timeout-ms must be > 0 and --retries must be >= 0\n")
		return 2
	}
	qtype, ok := ParseRRType(typeStr)
	if !ok {
		_, _ = io.WriteString(stderr, "dns-wire: unsupported --type: "+typeStr+"\n")
		return 2
	}
	if _, err := EncodeName(domain); err != nil {
		_, _ = io.WriteString(stderr, "dns-wire: invalid --name: "+err.Error()+"\n")
		return 2
	}

	msg, err := Resolve(serverAddr, domain, qtype, ResolveOpts{
		Timeout: time.Duration(timeoutMs) * time.Millisecond,
		Retries: int(retries),
		UseTCP:  useTCP,
	})
	if err != nil {
		_, _ = io.WriteString(stderr, "dns-wire: "+err.Error()+"\n")
		return 1
	}

	val := MessageToJSON(msg, domain, qtype)
	enc, err := jsonx.EncodeCompact(val)
	if err != nil {
		_, _ = io.WriteString(stderr, "dns-wire: "+err.Error()+"\n")
		return 1
	}
	enc = append(enc, '\n')
	_, _ = stdout.Write(enc)
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}
	return 0
}
