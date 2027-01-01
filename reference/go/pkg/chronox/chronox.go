package chronox

import (
	"errors"
	"math"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

// FloorDiv computes Euclidean floor division toward -infinity for b != 0.
func FloorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

// FloorMod computes the Euclidean remainder with the sign of b (for b > 0, in [0, b-1]).
func FloorMod(a, b int64) int64 {
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		r += b
	}
	return r
}

// IsLeapYear reports whether y is a leap year in the proleptic Gregorian calendar.
func IsLeapYear(y int64) bool {
	return (y%4 == 0 && y%100 != 0) || (y%400 == 0)
}

// DaysInMonth returns the number of days in month m (1..12) of proleptic Gregorian year y.
func DaysInMonth(y int64, m int) int {
	switch m {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if IsLeapYear(y) {
			return 29
		}
		return 28
	default:
		return 0
	}
}

// DaysFromCivil converts a proleptic Gregorian date (y, m, d) to signed 64-bit days
// since 1970-01-01 using Howard Hinnant's O(1) algorithm (exact for negative pre-1970 dates).
func DaysFromCivil(y int64, m, d int) int64 {
	if m <= 2 {
		y--
	}
	era := FloorDiv(y, 400)
	yoe := y - era*400 // [0, 399]
	var mp int64
	if m > 2 {
		mp = int64(m - 3)
	} else {
		mp = int64(m + 9)
	}
	doy := (153*mp+2)/5 + int64(d) - 1     // [0, 365]
	doe := yoe*365 + yoe/4 - yoe/100 + doy // [0, 146096]
	return era*146097 + doe - 719468
}

// CivilFromDays converts signed 64-bit epoch days since 1970-01-01 to proleptic Gregorian (y, m, d).
func CivilFromDays(z int64) (y int64, m, d int) {
	z += 719468
	era := FloorDiv(z, 146097)
	doe := z - era*146097                                  // [0, 146096]
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365 // [0, 399]
	y = yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100) // [0, 365]
	mp := (5*doy + 2) / 153                  // [0, 11]
	day := doy - (153*mp+2)/5 + 1            // [1, 31]
	var month int64
	if mp < 10 {
		month = mp + 3
	} else {
		month = mp - 9
	}
	if month <= 2 {
		y++
	}
	return y, int(month), int(day)
}

// DayOfYear returns the 1-based ordinal day of year (1..366).
func DayOfYear(y int64, m, d int) int {
	return int(DaysFromCivil(y, m, d) - DaysFromCivil(y, 1, 1) + 1)
}

// ISOWeekday returns the ISO-8601 day of week for epochDays: 1 = Monday .. 7 = Sunday.
func ISOWeekday(epochDays int64) int {
	return int(FloorMod(epochDays+3, 7)) + 1
}

// ISOWeekDate returns the ISO-8601 week-numbering year and week number (1..53).
func ISOWeekDate(y int64, m, d int) (isoYear int64, isoWeek int) {
	ed := DaysFromCivil(y, m, d)
	wd := int64(ISOWeekday(ed)) // 1..7
	thuEd := ed + (4 - wd)      // Thursday of the same ISO week
	isoY, _, _ := CivilFromDays(thuEd)
	jan4Ed := DaysFromCivil(isoY, 1, 4)
	week1Mon := jan4Ed - int64(ISOWeekday(jan4Ed)-1)
	isoW := int((thuEd-week1Mon)/7 + 1)
	return isoY, isoW
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func parseNDigits(s string, pos, count int) (int, bool) {
	if pos+count > len(s) {
		return 0, false
	}
	v := 0
	for i := 0; i < count; i++ {
		c := s[pos+i]
		if !isDigit(c) {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	return v, true
}

// ParseDate strictly validates a proleptic Gregorian YYYY-MM-DD date with year in 0001..9999.
func ParseDate(s string) (y int64, m, d int, err error) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return 0, 0, 0, errors.New("chronox: expected YYYY-MM-DD date")
	}
	yi, ok1 := parseNDigits(s, 0, 4)
	mi, ok2 := parseNDigits(s, 5, 2)
	di, ok3 := parseNDigits(s, 8, 2)
	if !ok1 || !ok2 || !ok3 {
		return 0, 0, 0, errors.New("chronox: non-digit in date")
	}
	if yi < 1 || yi > 9999 || mi < 1 || mi > 12 {
		return 0, 0, 0, errors.New("chronox: date year or month out of range")
	}
	if di < 1 || di > DaysInMonth(int64(yi), mi) {
		return 0, 0, 0, errors.New("chronox: invalid day for month/year")
	}
	return int64(yi), mi, di, nil
}

// FormatDate formats a civil date (year in 0001..9999) as YYYY-MM-DD.
func FormatDate(y int64, m, d int) string {
	var buf [10]byte
	buf[0] = byte('0' + (y/1000)%10)
	buf[1] = byte('0' + (y/100)%10)
	buf[2] = byte('0' + (y/10)%10)
	buf[3] = byte('0' + y%10)
	buf[4] = '-'
	buf[5] = byte('0' + (m/10)%10)
	buf[6] = byte('0' + m%10)
	buf[7] = '-'
	buf[8] = byte('0' + (d/10)%10)
	buf[9] = byte('0' + d%10)
	return string(buf[:])
}

// ParseLocalDateTime strictly validates a naive YYYY-MM-DDTHH:MM:SS timestamp.
func ParseLocalDateTime(s string) (y int64, m, d, hh, mm, ss int, err error) {
	if len(s) != 19 || (s[10] != 'T' && s[10] != 't') || s[13] != ':' || s[16] != ':' {
		return 0, 0, 0, 0, 0, 0, errors.New("chronox: expected YYYY-MM-DDTHH:MM:SS local datetime")
	}
	y, m, d, err = ParseDate(s[:10])
	if err != nil {
		return 0, 0, 0, 0, 0, 0, err
	}
	var ok1, ok2, ok3 bool
	hh, ok1 = parseNDigits(s, 11, 2)
	mm, ok2 = parseNDigits(s, 14, 2)
	ss, ok3 = parseNDigits(s, 17, 2)
	if !ok1 || !ok2 || !ok3 || hh > 23 || mm > 59 || ss > 59 {
		return 0, 0, 0, 0, 0, 0, errors.New("chronox: invalid time-of-day")
	}
	return y, m, d, hh, mm, ss, nil
}

// ParseRFC3339 strictly parses an RFC 3339 timestamp with Z/z or [+-]HH:MM offset.
// Optional fractional seconds (.ddd...) are validated and truncated toward zero to whole seconds.
func ParseRFC3339(s string) (epoch int64, offsetSec int, err error) {
	if len(s) < 20 {
		return 0, 0, errors.New("chronox: truncated RFC 3339 timestamp")
	}
	y, m, d, hh, mm, ss, err := ParseLocalDateTime(s[:19])
	if err != nil {
		return 0, 0, err
	}
	pos := 19
	nonzeroFraction := false
	if pos < len(s) && s[pos] == '.' {
		pos++
		fracStart := pos
		for pos < len(s) && isDigit(s[pos]) {
			nonzeroFraction = nonzeroFraction || s[pos] != '0'
			pos++
		}
		if pos == fracStart {
			return 0, 0, errors.New("chronox: expected digits after '.' in RFC 3339 timestamp")
		}
	}
	if pos >= len(s) {
		return 0, 0, errors.New("chronox: missing timezone designator in RFC 3339 timestamp")
	}
	rem := s[pos:]
	if len(rem) == 1 && (rem[0] == 'Z' || rem[0] == 'z') {
		offsetSec = 0
	} else if len(rem) == 6 && (rem[0] == '+' || rem[0] == '-') && rem[3] == ':' {
		oh, ok1 := parseNDigits(rem, 1, 2)
		om, ok2 := parseNDigits(rem, 4, 2)
		if !ok1 || !ok2 || oh > 23 || om > 59 {
			return 0, 0, errors.New("chronox: invalid RFC 3339 timezone offset")
		}
		off := oh*3600 + om*60
		if rem[0] == '-' {
			off = -off
		}
		offsetSec = off
	} else {
		return 0, 0, errors.New("chronox: invalid RFC 3339 timezone suffix")
	}

	localEpoch := DaysFromCivil(y, m, d)*86400 + int64(hh)*3600 + int64(mm)*60 + int64(ss)
	epoch = localEpoch - int64(offsetSec)
	// Civil seconds identify the floor. For a negative instant with a
	// nonzero fraction, truncation toward Unix epoch is one second later.
	if epoch < 0 && nonzeroFraction {
		epoch++
	}
	return epoch, offsetSec, nil
}

// FormatRFC3339 formats a Unix epoch timestamp in seconds at offsetSec.
// If useZ is true and offsetSec == 0, emits trailing 'Z'; otherwise emits explicit
// numeric [+-]HH:MM (or [+-]HH:MM:SS if offsetSec%60 != 0).
func FormatRFC3339(epoch int64, offsetSec int, useZ bool) string {
	local := epoch + int64(offsetSec)
	days := FloorDiv(local, 86400)
	sod := FloorMod(local, 86400)
	hh := int(sod / 3600)
	mm := int((sod % 3600) / 60)
	ss := int(sod % 60)
	y, m, d := CivilFromDays(days)

	var buf [32]byte
	n := 0
	if y < 0 {
		buf[n] = '-'
		n++
		y = -y
	}
	if y < 10000 {
		buf[n] = byte('0' + (y/1000)%10)
		buf[n+1] = byte('0' + (y/100)%10)
		buf[n+2] = byte('0' + (y/10)%10)
		buf[n+3] = byte('0' + y%10)
		n += 4
	} else {
		ys := coreio.FormatIntDecimal(y)
		n += copy(buf[n:], ys)
	}
	buf[n] = '-'
	buf[n+1] = byte('0' + (m/10)%10)
	buf[n+2] = byte('0' + m%10)
	buf[n+3] = '-'
	buf[n+4] = byte('0' + (d/10)%10)
	buf[n+5] = byte('0' + d%10)
	buf[n+6] = 'T'
	buf[n+7] = byte('0' + (hh/10)%10)
	buf[n+8] = byte('0' + hh%10)
	buf[n+9] = ':'
	buf[n+10] = byte('0' + (mm/10)%10)
	buf[n+11] = byte('0' + mm%10)
	buf[n+12] = ':'
	buf[n+13] = byte('0' + (ss/10)%10)
	buf[n+14] = byte('0' + ss%10)
	n += 15

	if useZ && offsetSec == 0 {
		buf[n] = 'Z'
		n++
		return string(buf[:n])
	}

	sign := byte('+')
	absOff := offsetSec
	if absOff < 0 {
		sign = '-'
		absOff = -absOff
	}
	oh := absOff / 3600
	om := (absOff % 3600) / 60
	os := absOff % 60
	buf[n] = sign
	buf[n+1] = byte('0' + (oh/10)%10)
	buf[n+2] = byte('0' + oh%10)
	buf[n+3] = ':'
	buf[n+4] = byte('0' + (om/10)%10)
	buf[n+5] = byte('0' + om%10)
	n += 6
	if os != 0 {
		buf[n] = ':'
		buf[n+1] = byte('0' + (os/10)%10)
		buf[n+2] = byte('0' + os%10)
		n += 3
	}
	return string(buf[:n])
}

// --- RFC 9636 TZif v2/v3/v4 & POSIX TZ Footer ---

// LocalTimeType represents one entry in a TZif local time type table.
type LocalTimeType struct {
	OffsetSec int
	IsDST     bool
	Abbr      string
}

// RuleKind enumerates the three POSIX TZ transition date rule formats.
type RuleKind uint8

const (
	RuleMonthWeekDay RuleKind = iota // Mm.w.d
	RuleJulianNoLeap                 // Jn (1..365, skips Feb 29)
	RuleJulianZero                   // n (0..365, includes Feb 29)
)

// TransitionRule represents one POSIX TZ DST transition rule (date[/time]).
type TransitionRule struct {
	Kind    RuleKind
	Month   int // 1..12 (Mm.w.d)
	Week    int // 1..5 (Mm.w.d)
	Weekday int // 0=Sun..6=Sat (Mm.w.d)
	Day     int // 1..365 (Jn) or 0..365 (n)
	TimeSec int // seconds relative to 00:00:00 of the rule date (supports v3 [-167..+167]h)
}

// PosixTZ holds a parsed RFC 9636 §3.3.1 POSIX TZ footer string.
type PosixTZ struct {
	Raw          string
	StdAbbr      string
	StdOffsetSec int
	HasDST       bool
	DstAbbr      string
	DstOffsetSec int
	StartRule    TransitionRule
	EndRule      TransitionRule
}

// TZif holds a parsed RFC 9636 TZif v2/v3/v4 binary timezone file.
type TZif struct {
	Version      int // 2, 3, or 4
	Transitions  []int64
	TransTypes   []uint8
	Types        []LocalTimeType
	PosixTZRaw   string
	PosixTZ      *PosixTZ
	maxAbsOffset int64
}

func readBE32(b []byte) uint32 {
	return (uint32(b[0]) << 24) | (uint32(b[1]) << 16) | (uint32(b[2]) << 8) | uint32(b[3])
}

func readBE64(b []byte) uint64 {
	return (uint64(b[0]) << 56) | (uint64(b[1]) << 48) | (uint64(b[2]) << 40) | (uint64(b[3]) << 32) |
		(uint64(b[4]) << 24) | (uint64(b[5]) << 16) | (uint64(b[6]) << 8) | uint64(b[7])
}

type tzifHeader struct {
	version  byte
	isutcnt  uint32
	isstdcnt uint32
	leapcnt  uint32
	timecnt  uint32
	typecnt  uint32
	charcnt  uint32
}

func parseTZifHeader(b []byte) (tzifHeader, error) {
	if len(b) < 44 {
		return tzifHeader{}, errors.New("chronox: truncated TZif header")
	}
	if b[0] != 'T' || b[1] != 'Z' || b[2] != 'i' || b[3] != 'f' {
		return tzifHeader{}, errors.New("chronox: invalid TZif magic")
	}
	ver := b[4]
	if ver != '2' && ver != '3' && ver != '4' {
		return tzifHeader{}, errors.New("chronox: unsupported TZif version (require v2, v3, or v4)")
	}
	return tzifHeader{
		version:  ver,
		isutcnt:  readBE32(b[20:24]),
		isstdcnt: readBE32(b[24:28]),
		leapcnt:  readBE32(b[28:32]),
		timecnt:  readBE32(b[32:36]),
		typecnt:  readBE32(b[36:40]),
		charcnt:  readBE32(b[40:44]),
	}, nil
}

// ParseTZif strictly parses an RFC 9636 TZif v2/v3/v4 binary buffer.
func ParseTZif(data []byte) (*TZif, error) {
	h1, err := parseTZifHeader(data)
	if err != nil {
		return nil, err
	}
	v1Skip := uint64(h1.timecnt)*4 +
		uint64(h1.timecnt) +
		uint64(h1.typecnt)*6 +
		uint64(h1.charcnt) +
		uint64(h1.leapcnt)*8 +
		uint64(h1.isstdcnt) +
		uint64(h1.isutcnt)

	if v1Skip > uint64(len(data)) || 44+v1Skip > uint64(len(data)) {
		return nil, errors.New("chronox: truncated TZif v1 block")
	}
	pos := int(44 + v1Skip)

	h2, err := parseTZifHeader(data[pos:])
	if err != nil {
		return nil, err
	}
	if h2.version != h1.version {
		return nil, errors.New("chronox: mismatched TZif v1/v2 version bytes")
	}
	if h2.typecnt < 1 || h2.charcnt < 1 {
		return nil, errors.New("chronox: TZif v2 typecnt and charcnt must be >= 1")
	}
	if h2.isstdcnt != 0 && h2.isstdcnt != h2.typecnt {
		return nil, errors.New("chronox: TZif v2 isstdcnt must be 0 or typecnt")
	}
	if h2.isutcnt != 0 && h2.isutcnt != h2.typecnt {
		return nil, errors.New("chronox: TZif v2 isutcnt must be 0 or typecnt")
	}
	if h2.typecnt > 256 {
		return nil, errors.New("chronox: TZif v2 typecnt exceeds 256")
	}
	pos += 44

	v2Body := uint64(h2.timecnt)*8 +
		uint64(h2.timecnt) +
		uint64(h2.typecnt)*6 +
		uint64(h2.charcnt) +
		uint64(h2.leapcnt)*12 +
		uint64(h2.isstdcnt) +
		uint64(h2.isutcnt)
	if v2Body > uint64(len(data)-pos) {
		return nil, errors.New("chronox: truncated TZif v2 data block")
	}

	transitions := make([]int64, h2.timecnt)
	for i := uint32(0); i < h2.timecnt; i++ {
		t := int64(readBE64(data[pos : pos+8]))
		pos += 8
		if i > 0 && t <= transitions[i-1] {
			return nil, errors.New("chronox: TZif transition times are not strictly ascending")
		}
		transitions[i] = t
	}

	transTypes := make([]uint8, h2.timecnt)
	for i := uint32(0); i < h2.timecnt; i++ {
		ti := data[pos]
		pos++
		if uint32(ti) >= h2.typecnt {
			return nil, errors.New("chronox: TZif transition type index out of range")
		}
		transTypes[i] = ti
	}

	typeOffs := make([]int, h2.typecnt)
	typeDSTs := make([]bool, h2.typecnt)
	typeAbbrIdx := make([]uint8, h2.typecnt)
	maxAbs := int64(0)
	for i := uint32(0); i < h2.typecnt; i++ {
		rawOff := int32(readBE32(data[pos : pos+4]))
		if rawOff == -2147483648 {
			return nil, errors.New("chronox: TZif local time type offset -2^31 is forbidden")
		}
		dstByte := data[pos+4]
		if dstByte != 0 && dstByte != 1 {
			return nil, errors.New("chronox: TZif local time type is_dst must be 0 or 1")
		}
		abbrIdx := data[pos+5]
		if uint32(abbrIdx) >= h2.charcnt {
			return nil, errors.New("chronox: TZif abbreviation index out of range")
		}
		pos += 6
		typeOffs[i] = int(rawOff)
		typeDSTs[i] = dstByte == 1
		typeAbbrIdx[i] = abbrIdx
		absOff := int64(rawOff)
		if absOff < 0 {
			absOff = -absOff
		}
		if absOff > maxAbs {
			maxAbs = absOff
		}
	}

	abbrBlock := data[pos : pos+int(h2.charcnt)]
	pos += int(h2.charcnt)

	types := make([]LocalTimeType, h2.typecnt)
	for i := uint32(0); i < h2.typecnt; i++ {
		start := int(typeAbbrIdx[i])
		nul := coreio.IndexByte(abbrBlock[start:], 0)
		if nul < 0 {
			return nil, errors.New("chronox: unterminated TZif abbreviation string")
		}
		types[i] = LocalTimeType{
			OffsetSec: typeOffs[i],
			IsDST:     typeDSTs[i],
			Abbr:      string(abbrBlock[start : start+nul]),
		}
	}

	// Skip leap records (12 bytes each in v2/v3/v4), isstd, and isut indicators.
	pos += int(uint64(h2.leapcnt)*12 + uint64(h2.isstdcnt) + uint64(h2.isutcnt))

	footer := data[pos:]
	if len(footer) < 2 || footer[0] != '\n' || footer[len(footer)-1] != '\n' {
		return nil, errors.New("chronox: missing or malformed TZif footer framing")
	}
	posixRaw := string(footer[1 : len(footer)-1])
	if coreio.IndexByteString(posixRaw, '\n') >= 0 {
		return nil, errors.New("chronox: unexpected newline inside TZif POSIX TZ footer")
	}

	var parsedPosix *PosixTZ
	if len(posixRaw) > 0 {
		ptz, perr := ParsePosixTZ(posixRaw)
		if perr != nil {
			return nil, perr
		}
		parsedPosix = ptz
		absStd := int64(ptz.StdOffsetSec)
		if absStd < 0 {
			absStd = -absStd
		}
		if absStd > maxAbs {
			maxAbs = absStd
		}
		if ptz.HasDST {
			absDst := int64(ptz.DstOffsetSec)
			if absDst < 0 {
				absDst = -absDst
			}
			if absDst > maxAbs {
				maxAbs = absDst
			}
		}
	}

	return &TZif{
		Version:      int(h2.version - '0'),
		Transitions:  transitions,
		TransTypes:   transTypes,
		Types:        types,
		PosixTZRaw:   posixRaw,
		PosixTZ:      parsedPosix,
		maxAbsOffset: maxAbs,
	}, nil
}

type posixParser struct {
	s   string
	pos int
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isQuotedAbbrByte(b byte) bool {
	return isASCIIAlpha(b) || isDigit(b) || b == '+' || b == '-'
}

func (p *posixParser) parseDesignation() (string, error) {
	if p.pos >= len(p.s) {
		return "", errors.New("chronox: expected POSIX TZ designation")
	}
	if p.s[p.pos] == '<' {
		p.pos++
		start := p.pos
		for p.pos < len(p.s) && p.s[p.pos] != '>' {
			if !isQuotedAbbrByte(p.s[p.pos]) {
				return "", errors.New("chronox: invalid character in quoted POSIX TZ designation")
			}
			p.pos++
		}
		if p.pos >= len(p.s) || p.s[p.pos] != '>' {
			return "", errors.New("chronox: unterminated quoted POSIX TZ designation")
		}
		abbr := p.s[start:p.pos]
		if len(abbr) < 3 {
			return "", errors.New("chronox: quoted POSIX TZ designation must be at least 3 chars")
		}
		p.pos++ // consume '>'
		return abbr, nil
	}
	start := p.pos
	for p.pos < len(p.s) && isASCIIAlpha(p.s[p.pos]) {
		p.pos++
	}
	if p.pos-start < 3 {
		return "", errors.New("chronox: POSIX TZ designation must be at least 3 ASCII letters")
	}
	return p.s[start:p.pos], nil
}

func (p *posixParser) parseUintRange(minDigits, maxDigits, minVal, maxVal int) (int, error) {
	start := p.pos
	v := 0
	for p.pos < len(p.s) && isDigit(p.s[p.pos]) && p.pos-start < maxDigits {
		v = v*10 + int(p.s[p.pos]-'0')
		p.pos++
	}
	cnt := p.pos - start
	if cnt < minDigits {
		return 0, errors.New("chronox: expected numeric field in POSIX TZ")
	}
	if p.pos < len(p.s) && isDigit(p.s[p.pos]) {
		return 0, errors.New("chronox: too many digits in POSIX TZ numeric field")
	}
	if v < minVal || v > maxVal {
		return 0, errors.New("chronox: POSIX TZ numeric field out of range")
	}
	return v, nil
}

// parseHMS parses [+|-]hh[:mm[:ss]] returning signed seconds (without POSIX sign inversion).
func (p *posixParser) parseHMS(maxHour int, maxHourDigits int, allowSign bool) (int, error) {
	sign := 1
	if allowSign && p.pos < len(p.s) {
		if p.s[p.pos] == '+' {
			p.pos++
		} else if p.s[p.pos] == '-' {
			sign = -1
			p.pos++
		}
	}
	hh, err := p.parseUintRange(1, maxHourDigits, 0, maxHour)
	if err != nil {
		return 0, err
	}
	mm := 0
	ss := 0
	if p.pos < len(p.s) && p.s[p.pos] == ':' {
		p.pos++
		mm, err = p.parseUintRange(1, 2, 0, 59)
		if err != nil {
			return 0, err
		}
		if p.pos < len(p.s) && p.s[p.pos] == ':' {
			p.pos++
			ss, err = p.parseUintRange(1, 2, 0, 59)
			if err != nil {
				return 0, err
			}
		}
	}
	return sign * (hh*3600 + mm*60 + ss), nil
}

func (p *posixParser) parseRule() (TransitionRule, error) {
	if p.pos >= len(p.s) {
		return TransitionRule{}, errors.New("chronox: missing POSIX TZ transition rule")
	}
	var r TransitionRule
	c := p.s[p.pos]
	switch {
	case c == 'M':
		p.pos++
		m, err := p.parseUintRange(1, 2, 1, 12)
		if err != nil {
			return TransitionRule{}, err
		}
		if p.pos >= len(p.s) || p.s[p.pos] != '.' {
			return TransitionRule{}, errors.New("chronox: expected '.' after month in Mm.w.d rule")
		}
		p.pos++
		w, err := p.parseUintRange(1, 1, 1, 5)
		if err != nil {
			return TransitionRule{}, err
		}
		if p.pos >= len(p.s) || p.s[p.pos] != '.' {
			return TransitionRule{}, errors.New("chronox: expected '.' after week in Mm.w.d rule")
		}
		p.pos++
		d, err := p.parseUintRange(1, 1, 0, 6)
		if err != nil {
			return TransitionRule{}, err
		}
		r = TransitionRule{Kind: RuleMonthWeekDay, Month: m, Week: w, Weekday: d}

	case c == 'J':
		p.pos++
		day, err := p.parseUintRange(1, 3, 1, 365)
		if err != nil {
			return TransitionRule{}, err
		}
		r = TransitionRule{Kind: RuleJulianNoLeap, Day: day}

	case isDigit(c):
		day, err := p.parseUintRange(1, 3, 0, 365)
		if err != nil {
			return TransitionRule{}, err
		}
		r = TransitionRule{Kind: RuleJulianZero, Day: day}

	default:
		return TransitionRule{}, errors.New("chronox: invalid POSIX TZ transition rule")
	}

	if p.pos < len(p.s) && p.s[p.pos] == '/' {
		p.pos++
		// RFC 9636 §3.3.1 TZif v3/v4 extended transition times [-167..+167]h.
		tsec, err := p.parseHMS(167, 3, true)
		if err != nil {
			return TransitionRule{}, err
		}
		r.TimeSec = tsec
	} else {
		r.TimeSec = 7200 // default 02:00:00
	}
	return r, nil
}

// ParsePosixTZ strictly parses an RFC 9636 §3.3.1 POSIX TZ string (with inverted sign semantics).
func ParsePosixTZ(s string) (*PosixTZ, error) {
	if len(s) == 0 {
		return nil, errors.New("chronox: empty POSIX TZ string")
	}
	p := &posixParser{s: s}
	stdAbbr, err := p.parseDesignation()
	if err != nil {
		return nil, err
	}
	stdRawSec, err := p.parseHMS(24, 2, true)
	if err != nil {
		return nil, err
	}
	// Invert POSIX west-of-UTC sign to ISO-8601 east-of-UTC offset.
	stdOff := -stdRawSec

	tz := &PosixTZ{
		Raw:          s,
		StdAbbr:      stdAbbr,
		StdOffsetSec: stdOff,
	}

	if p.pos == len(s) {
		return tz, nil
	}

	// DST section.
	dstAbbr, err := p.parseDesignation()
	if err != nil {
		return nil, err
	}
	tz.HasDST = true
	tz.DstAbbr = dstAbbr
	if p.pos < len(s) && (s[p.pos] == '+' || s[p.pos] == '-' || isDigit(s[p.pos])) {
		dstRawSec, err := p.parseHMS(24, 2, true)
		if err != nil {
			return nil, err
		}
		tz.DstOffsetSec = -dstRawSec
	} else {
		tz.DstOffsetSec = stdOff + 3600
	}

	if p.pos >= len(s) || s[p.pos] != ',' {
		return nil, errors.New("chronox: expected ',start,end' transition rules after POSIX DST")
	}
	p.pos++
	startRule, err := p.parseRule()
	if err != nil {
		return nil, err
	}
	if p.pos >= len(s) || s[p.pos] != ',' {
		return nil, errors.New("chronox: expected ',' between POSIX TZ start and end rules")
	}
	p.pos++
	endRule, err := p.parseRule()
	if err != nil {
		return nil, err
	}
	if p.pos != len(s) {
		return nil, errors.New("chronox: trailing characters in POSIX TZ string")
	}
	tz.StartRule = startRule
	tz.EndRule = endRule
	return tz, nil
}

func ruleToLocalEpoch(y int64, r TransitionRule) int64 {
	var ed int64
	switch r.Kind {
	case RuleMonthWeekDay:
		firstEd := DaysFromCivil(y, r.Month, 1)
		firstDow := ISOWeekday(firstEd) % 7 // 0=Sun..6=Sat
		delta := (r.Weekday - firstDow + 7) % 7
		day := 1 + delta + (r.Week-1)*7
		dim := DaysInMonth(y, r.Month)
		if day > dim {
			day -= 7
		}
		ed = firstEd + int64(day-1)
	case RuleJulianNoLeap:
		jan1 := DaysFromCivil(y, 1, 1)
		off := int64(r.Day - 1)
		if r.Day >= 60 && IsLeapYear(y) {
			off++
		}
		ed = jan1 + off
	case RuleJulianZero:
		ed = DaysFromCivil(y, 1, 1) + int64(r.Day)
	}
	return ed*86400 + int64(r.TimeSec)
}

type tzInterval struct {
	start     int64
	end       int64 // math.MaxInt64 means +infinity
	offsetSec int
	isDST     bool
	abbr      string
}

type posixEvent struct {
	when      int64
	offsetSec int
	isDST     bool
	abbr      string
}

func evalPosixInterval(ptz *PosixTZ, epoch int64) tzInterval {
	if !ptz.HasDST {
		return tzInterval{
			start:     math.MinInt64,
			end:       math.MaxInt64,
			offsetSec: ptz.StdOffsetSec,
			isDST:     false,
			abbr:      ptz.StdAbbr,
		}
	}
	approxY, _, _ := CivilFromDays(FloorDiv(epoch, 86400))

	// Build 6 transition events across [approxY-1, approxY, approxY+1] on stack.
	var evs [6]posixEvent
	idx := 0
	for dy := int64(-1); dy <= 1; dy++ {
		y := approxY + dy
		tStart := ruleToLocalEpoch(y, ptz.StartRule) - int64(ptz.StdOffsetSec)
		tEnd := ruleToLocalEpoch(y, ptz.EndRule) - int64(ptz.DstOffsetSec)
		evs[idx] = posixEvent{when: tStart, offsetSec: ptz.DstOffsetSec, isDST: true, abbr: ptz.DstAbbr}
		evs[idx+1] = posixEvent{when: tEnd, offsetSec: ptz.StdOffsetSec, isDST: false, abbr: ptz.StdAbbr}
		idx += 2
	}

	// Insertion sort 6 events by transition time ascending.
	for i := 1; i < len(evs); i++ {
		cur := evs[i]
		j := i - 1
		for j >= 0 && evs[j].when > cur.when {
			evs[j+1] = evs[j]
			j--
		}
		evs[j+1] = cur
	}

	// Find largest k such that evs[k].when <= epoch.
	k := -1
	for i := 0; i < len(evs); i++ {
		if evs[i].when <= epoch {
			k = i
		} else {
			break
		}
	}
	if k < 0 {
		// Epoch before earliest generated event (should not happen for approxY-1..approxY+1):
		// infer opposite state before evs[0].
		if evs[0].isDST {
			return tzInterval{start: math.MinInt64, end: evs[0].when, offsetSec: ptz.StdOffsetSec, isDST: false, abbr: ptz.StdAbbr}
		}
		return tzInterval{start: math.MinInt64, end: evs[0].when, offsetSec: ptz.DstOffsetSec, isDST: true, abbr: ptz.DstAbbr}
	}
	endTime := int64(math.MaxInt64)
	if k+1 < len(evs) {
		endTime = evs[k+1].when
	}
	return tzInterval{
		start:     evs[k].when,
		end:       endTime,
		offsetSec: evs[k].offsetSec,
		isDST:     evs[k].isDST,
		abbr:      evs[k].abbr,
	}
}

func resolveInterval(tz *TZif, epoch int64) tzInterval {
	n := len(tz.Transitions)
	if n == 0 {
		if tz.PosixTZ != nil {
			return evalPosixInterval(tz.PosixTZ, epoch)
		}
		t0 := tz.Types[0]
		return tzInterval{
			start:     math.MinInt64,
			end:       math.MaxInt64,
			offsetSec: t0.OffsetSec,
			isDST:     t0.IsDST,
			abbr:      t0.Abbr,
		}
	}
	if epoch < tz.Transitions[0] {
		t0 := tz.Types[0]
		return tzInterval{
			start:     math.MinInt64,
			end:       tz.Transitions[0],
			offsetSec: t0.OffsetSec,
			isDST:     t0.IsDST,
			abbr:      t0.Abbr,
		}
	}
	lastT := tz.Transitions[n-1]
	if epoch >= lastT {
		if tz.PosixTZ != nil {
			iv := evalPosixInterval(tz.PosixTZ, epoch)
			if iv.start < lastT {
				iv.start = lastT
			}
			return iv
		}
		tl := tz.Types[tz.TransTypes[n-1]]
		return tzInterval{
			start:     lastT,
			end:       math.MaxInt64,
			offsetSec: tl.OffsetSec,
			isDST:     tl.IsDST,
			abbr:      tl.Abbr,
		}
	}

	// Binary search largest idx with Transitions[idx] <= epoch.
	lo, hi := 0, n-1
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if tz.Transitions[mid] <= epoch {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	tt := tz.Types[tz.TransTypes[lo]]
	return tzInterval{
		start:     tz.Transitions[lo],
		end:       tz.Transitions[lo+1],
		offsetSec: tt.OffsetSec,
		isDST:     tt.IsDST,
		abbr:      tt.Abbr,
	}
}

// ResolveStatus identifies how a timestamp or wall-clock time resolved.
type ResolveStatus string

const (
	StatusUnique     ResolveStatus = "unique"
	StatusFoldEarly  ResolveStatus = "fold_early"
	StatusFoldLate   ResolveStatus = "fold_late"
	StatusGapShifted ResolveStatus = "gap_shifted"
)

// GapPolicy controls handling of non-existent spring-forward wall times.
type GapPolicy uint8

const (
	GapShift GapPolicy = iota
	GapReject
)

// FoldPolicy controls handling of ambiguous fall-back wall times.
type FoldPolicy uint8

const (
	FoldEarly FoldPolicy = iota
	FoldLate
	FoldReject
)

// ResolvedInstant describes a resolved UTC epoch and its local timezone representation.
type ResolvedInstant struct {
	Epoch     int64
	OffsetSec int
	IsDST     bool
	Abbr      string
	Status    ResolveStatus
}

// ResolveEpoch resolves a signed 64-bit Unix epoch second against tz.
func ResolveEpoch(tz *TZif, epoch int64) ResolvedInstant {
	iv := resolveInterval(tz, epoch)
	return ResolvedInstant{
		Epoch:     epoch,
		OffsetSec: iv.offsetSec,
		IsDST:     iv.isDST,
		Abbr:      iv.abbr,
		Status:    StatusUnique,
	}
}

// ResolveLocal resolves a naive wall-clock date/time in tz according to gapPolicy and foldPolicy.
func ResolveLocal(tz *TZif, y int64, m, d, hh, mm, ss int, gapPolicy GapPolicy, foldPolicy FoldPolicy) (ResolvedInstant, error) {
	naive := DaysFromCivil(y, m, d)*86400 + int64(hh)*3600 + int64(mm)*60 + int64(ss)
	window := int64(172800) // 48 hours
	if tz.maxAbsOffset+86400 > window {
		window = tz.maxAbsOffset + 86400
	}

	winLo := naive - window
	winHi := naive + window

	var ivs [16]tzInterval
	ivSlice := ivs[:0]
	cur := winLo
	for {
		iv := resolveInterval(tz, cur)
		ivSlice = append(ivSlice, iv)
		if iv.end == math.MaxInt64 || iv.end > winHi {
			break
		}
		if iv.end <= cur {
			break
		}
		cur = iv.end
	}

	type matchCand struct {
		epoch int64
		iv    tzInterval
	}
	var matches [4]matchCand
	mSlice := matches[:0]
	for _, iv := range ivSlice {
		cand := naive - int64(iv.offsetSec)
		if cand >= iv.start && cand < iv.end {
			mSlice = append(mSlice, matchCand{epoch: cand, iv: iv})
		}
	}

	if len(mSlice) == 1 {
		mc := mSlice[0]
		return ResolvedInstant{
			Epoch:     mc.epoch,
			OffsetSec: mc.iv.offsetSec,
			IsDST:     mc.iv.isDST,
			Abbr:      mc.iv.abbr,
			Status:    StatusUnique,
		}, nil
	}

	if len(mSlice) >= 2 {
		switch foldPolicy {
		case FoldEarly:
			mc := mSlice[0]
			return ResolvedInstant{
				Epoch:     mc.epoch,
				OffsetSec: mc.iv.offsetSec,
				IsDST:     mc.iv.isDST,
				Abbr:      mc.iv.abbr,
				Status:    StatusFoldEarly,
			}, nil
		case FoldLate:
			mc := mSlice[len(mSlice)-1]
			return ResolvedInstant{
				Epoch:     mc.epoch,
				OffsetSec: mc.iv.offsetSec,
				IsDST:     mc.iv.isDST,
				Abbr:      mc.iv.abbr,
				Status:    StatusFoldLate,
			}, nil
		default:
			return ResolvedInstant{}, errors.New("chronox: ambiguous local wall time in DST fold")
		}
	}

	// Zero matches: spring-forward gap.
	if gapPolicy == GapReject {
		return ResolvedInstant{}, errors.New("chronox: non-existent local wall time in DST gap")
	}

	// Find the transition boundary where T + off_prev <= naive < T + off_next.
	for i := 0; i+1 < len(ivSlice); i++ {
		prev := ivSlice[i]
		next := ivSlice[i+1]
		t := prev.end
		if naive >= t+int64(prev.offsetSec) && naive < t+int64(next.offsetSec) {
			shiftedEpoch := naive - int64(prev.offsetSec)
			active := resolveInterval(tz, shiftedEpoch)
			return ResolvedInstant{
				Epoch:     shiftedEpoch,
				OffsetSec: active.offsetSec,
				IsDST:     active.isDST,
				Abbr:      active.abbr,
				Status:    StatusGapShifted,
			}, nil
		}
	}
	return ResolvedInstant{}, errors.New("chronox: unable to resolve local wall time")
}

// --- Vixie Cron Parser & Jumping Solver ---

// CronSpec represents a validated 5-field Vixie Cron schedule.
type CronSpec struct {
	Minutes uint64 // bits 0..59
	Hours   uint32 // bits 0..23
	Doms    uint32 // bits 1..31
	Months  uint16 // bits 1..12
	Dows    uint8  // bits 0..6 (0=Sunday..6=Saturday)
	DomStar bool
	DowStar bool
}

func splitCronFields(s string) ([]string, error) {
	var fields []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		fields = append(fields, s[start:i])
	}
	if len(fields) != 5 {
		return nil, errors.New("chronox: cron expression must have exactly 5 fields")
	}
	return fields, nil
}

func parseMonthAlias(s string) (int, bool) {
	switch coreio.ToLowerASCII(s) {
	case "jan":
		return 1, true
	case "feb":
		return 2, true
	case "mar":
		return 3, true
	case "apr":
		return 4, true
	case "may":
		return 5, true
	case "jun":
		return 6, true
	case "jul":
		return 7, true
	case "aug":
		return 8, true
	case "sep":
		return 9, true
	case "oct":
		return 10, true
	case "nov":
		return 11, true
	case "dec":
		return 12, true
	default:
		return 0, false
	}
}

func parseDowAlias(s string) (int, bool) {
	switch coreio.ToLowerASCII(s) {
	case "sun":
		return 0, true
	case "mon":
		return 1, true
	case "tue":
		return 2, true
	case "wed":
		return 3, true
	case "thu":
		return 4, true
	case "fri":
		return 5, true
	case "sat":
		return 6, true
	default:
		return 0, false
	}
}

func parseCronAtom(tok string, minV, maxV int, aliasFn func(string) (int, bool)) (int, error) {
	if len(tok) == 0 {
		return 0, errors.New("chronox: empty cron field value")
	}
	if aliasFn != nil {
		if v, ok := aliasFn(tok); ok {
			return v, nil
		}
	}
	u, ok := coreio.ParseUint64(tok)
	if !ok || u > uint64(maxV) {
		return 0, errors.New("chronox: cron field value out of range: " + tok)
	}
	v := int(u)
	if v < minV || v > maxV {
		return 0, errors.New("chronox: cron field value out of range: " + tok)
	}
	return v, nil
}

func parseCronField(raw string, minV, maxV, starMax int, isDow bool, aliasFn func(string) (int, bool)) (uint64, error) {
	if len(raw) == 0 {
		return 0, errors.New("chronox: empty cron field")
	}
	var mask uint64
	pos := 0
	for {
		comma := coreio.IndexByteString(raw[pos:], ',')
		var item string
		done := false
		if comma < 0 {
			item = raw[pos:]
			done = true
		} else {
			item = raw[pos : pos+comma]
			pos += comma + 1
		}
		if len(item) == 0 {
			return 0, errors.New("chronox: empty list item in cron field")
		}

		base := item
		step := 1
		hasStep := false
		slash := coreio.IndexByteString(item, '/')
		if slash >= 0 {
			hasStep = true
			base = item[:slash]
			stepStr := item[slash+1:]
			if coreio.IndexByteString(stepStr, '/') >= 0 || len(stepStr) == 0 {
				return 0, errors.New("chronox: invalid step syntax in cron field")
			}
			su, ok := coreio.ParseUint64(stepStr)
			if !ok || su == 0 || su > 1000 {
				return 0, errors.New("chronox: cron step must be >= 1")
			}
			step = int(su)
		}

		var lo, hi int
		if base == "*" {
			lo = minV
			hi = starMax
		} else if dash := coreio.IndexByteString(base, '-'); dash >= 0 {
			loStr := base[:dash]
			hiStr := base[dash+1:]
			if coreio.IndexByteString(hiStr, '-') >= 0 {
				return 0, errors.New("chronox: invalid range in cron field")
			}
			var err error
			lo, err = parseCronAtom(loStr, minV, maxV, aliasFn)
			if err != nil {
				return 0, err
			}
			hi, err = parseCronAtom(hiStr, minV, maxV, aliasFn)
			if err != nil {
				return 0, err
			}
			if lo > hi {
				return 0, errors.New("chronox: cron range lower bound exceeds upper bound")
			}
		} else {
			v, err := parseCronAtom(base, minV, maxV, aliasFn)
			if err != nil {
				return 0, err
			}
			lo = v
			if hasStep {
				if isDow && v == 7 {
					lo = 0
					hi = starMax
				} else {
					hi = starMax
				}
			} else {
				hi = v
			}
		}

		for v := lo; v <= hi; v += step {
			bit := v
			if isDow && bit == 7 {
				bit = 0
			}
			mask |= uint64(1) << uint(bit)
		}

		if done {
			break
		}
	}
	if mask == 0 {
		return 0, errors.New("chronox: cron field matched no values")
	}
	return mask, nil
}

// ParseCron parses and validates a 5-field Vixie Cron expression.
func ParseCron(expr string) (*CronSpec, error) {
	fields, err := splitCronFields(expr)
	if err != nil {
		return nil, err
	}
	minMask, err := parseCronField(fields[0], 0, 59, 59, false, nil)
	if err != nil {
		return nil, err
	}
	hrMask, err := parseCronField(fields[1], 0, 23, 23, false, nil)
	if err != nil {
		return nil, err
	}
	domMask, err := parseCronField(fields[2], 1, 31, 31, false, nil)
	if err != nil {
		return nil, err
	}
	monMask, err := parseCronField(fields[3], 1, 12, 12, false, parseMonthAlias)
	if err != nil {
		return nil, err
	}
	dowMask, err := parseCronField(fields[4], 0, 7, 6, true, parseDowAlias)
	if err != nil {
		return nil, err
	}

	return &CronSpec{
		Minutes: minMask,
		Hours:   uint32(hrMask),
		Doms:    uint32(domMask),
		Months:  uint16(monMask),
		Dows:    uint8(dowMask),
		DomStar: fields[2] == "*",
		DowStar: fields[4] == "*",
	}, nil
}

func (s *CronSpec) hasValidMonthDay() bool {
	for m := 1; m <= 12; m++ {
		if (s.Months & (uint16(1) << uint(m))) == 0 {
			continue
		}
		maxD := DaysInMonth(2024, m) // leap year allows Feb 29
		for d := 1; d <= maxD; d++ {
			if (s.Doms & (uint32(1) << uint(d))) != 0 {
				return true
			}
		}
	}
	return false
}

func (s *CronSpec) dayMatches(y int64, m, d int) bool {
	domMatch := (s.Doms & (uint32(1) << uint(d))) != 0
	dow := ISOWeekday(DaysFromCivil(y, m, d)) % 7 // 0=Sun..6=Sat
	dowMatch := (s.Dows & (uint8(1) << uint(dow))) != 0
	if !s.DomStar && !s.DowStar {
		return domMatch || dowMatch
	}
	return (s.DomStar || domMatch) && (s.DowStar || dowMatch)
}

func nextBit(mask uint64, from, limit int) (int, bool) {
	for v := from; v <= limit; v++ {
		if (mask & (uint64(1) << uint(v))) != 0 {
			return v, true
		}
	}
	return 0, false
}

func firstBit(mask uint64, lo, hi int) int {
	for v := lo; v <= hi; v++ {
		if (mask & (uint64(1) << uint(v))) != 0 {
			return v
		}
	}
	return lo
}

// CronNext computes the next count strictly-future fire instants (epoch > fromEpoch)
// in tz using a jumping Vixie Cron solver with DST gap-skip and fold-fire-once semantics.
func CronNext(spec *CronSpec, tz *TZif, fromEpoch int64, count int) ([]ResolvedInstant, error) {
	if count < 1 {
		return nil, errors.New("chronox: cron count must be >= 1")
	}
	// Fast pre-check for impossible (month, dom) combinations when dow is '*'.
	if spec.DowStar && !spec.hasValidMonthDay() {
		return nil, errors.New("chronox: impossible cron schedule (no valid calendar day)")
	}

	startInst := ResolveEpoch(tz, fromEpoch)
	localStart := fromEpoch + int64(startInst.OffsetSec)
	days := FloorDiv(localStart, 86400)
	sod := FloorMod(localStart, 86400)
	y, m, d := CivilFromDays(days)
	hh := int(sod / 3600)
	mm := int((sod % 3600) / 60)

	startYear := y
	firstMon := firstBit(uint64(spec.Months), 1, 12)
	firstHr := firstBit(uint64(spec.Hours), 0, 23)
	firstMin := firstBit(spec.Minutes, 0, 59)

	results := make([]ResolvedInstant, 0, count)

	advanceMonth := func() {
		nm, ok := nextBit(uint64(spec.Months), m+1, 12)
		if ok {
			m = nm
		} else {
			y++
			m = firstMon
		}
		d = 1
		hh = firstHr
		mm = firstMin
	}

	for len(results) < count {
		if y > startYear+400 || y > 9999 {
			return nil, errors.New("chronox: no matching cron fire time within 400 years")
		}

		// Jump month if current month not allowed.
		if (spec.Months & (uint16(1) << uint(m))) == 0 {
			nm, ok := nextBit(uint64(spec.Months), m, 12)
			if ok {
				m = nm
			} else {
				y++
				m = firstMon
			}
			d = 1
			hh = firstHr
			mm = firstMin
			continue
		}

		dim := DaysInMonth(y, m)
		if d > dim {
			advanceMonth()
			continue
		}

		// If dow is '*', jump directly to the next matching DOM bit in this month.
		if spec.DowStar {
			nd, ok := nextBit(uint64(spec.Doms), d, dim)
			if !ok {
				advanceMonth()
				continue
			}
			if nd != d {
				d = nd
				hh = firstHr
				mm = firstMin
			}
		} else if !spec.dayMatches(y, m, d) {
			d++
			if d > dim {
				advanceMonth()
			} else {
				hh = firstHr
				mm = firstMin
			}
			continue
		}

		// Jump hour.
		if hh > 23 {
			d++
			if d > dim {
				advanceMonth()
			} else {
				hh = firstHr
				mm = firstMin
			}
			continue
		}
		nh, ok := nextBit(uint64(spec.Hours), hh, 23)
		if !ok {
			d++
			if d > dim {
				advanceMonth()
			} else {
				hh = firstHr
				mm = firstMin
			}
			continue
		}
		if nh != hh {
			hh = nh
			mm = firstMin
		}

		// Jump minute.
		if mm > 59 {
			hh++
			mm = firstMin
			continue
		}
		nmin, ok := nextBit(spec.Minutes, mm, 59)
		if !ok {
			hh++
			mm = firstMin
			continue
		}
		mm = nmin

		// Resolve local (y, m, d, hh, mm, 00):
		// - Gap -> skip (GapReject returns error).
		// - Fold -> fires ONCE at FoldEarly (if e_early > fromEpoch; never at FoldLate!).
		// - Unique -> fires if e > fromEpoch.
		inst, rerr := ResolveLocal(tz, y, m, d, hh, mm, 0, GapReject, FoldEarly)
		if rerr == nil && inst.Epoch > fromEpoch {
			results = append(results, inst)
		}

		// Advance one minute.
		mm++
		if mm > 59 {
			mm = 0
			hh++
			if hh > 23 {
				hh = 0
				d++
				if d > dim {
					d = 1
					m++
					if m > 12 {
						m = 1
						y++
					}
				}
			}
		}
	}

	return results, nil
}
