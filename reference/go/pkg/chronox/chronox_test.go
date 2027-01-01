package chronox

import (
	"bytes"
	"encoding/binary"
	"testing"
)

type testTZType struct {
	offsetSec int32
	isDST     bool
	abbr      string
}

type testTZTrans struct {
	when    int64
	typeIdx byte
}

func buildTestTZif(ver byte, types []testTZType, trans []testTZTrans, posix string) []byte {
	var abbrBuf bytes.Buffer
	offs := make([]byte, len(types))
	for i, tt := range types {
		offs[i] = byte(abbrBuf.Len())
		abbrBuf.WriteString(tt.abbr)
		abbrBuf.WriteByte(0)
	}
	abbrBytes := abbrBuf.Bytes()

	writeHdr := func(out *bytes.Buffer, timecnt, typecnt, charcnt uint32) {
		out.WriteString("TZif")
		out.WriteByte(ver)
		out.Write(make([]byte, 15))
		var counts [6]uint32
		counts[3] = timecnt
		counts[4] = typecnt
		counts[5] = charcnt
		for _, c := range counts {
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], c)
			out.Write(b[:])
		}
	}
	writeTypes := func(out *bytes.Buffer) {
		for i, tt := range types {
			var b [6]byte
			binary.BigEndian.PutUint32(b[0:4], uint32(tt.offsetSec))
			if tt.isDST {
				b[4] = 1
			}
			b[5] = offs[i]
			out.Write(b[:])
		}
		out.Write(abbrBytes)
	}

	var out bytes.Buffer
	writeHdr(&out, 0, uint32(len(types)), uint32(len(abbrBytes)))
	writeTypes(&out)

	writeHdr(&out, uint32(len(trans)), uint32(len(types)), uint32(len(abbrBytes)))
	for _, tr := range trans {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(tr.when))
		out.Write(b[:])
	}
	for _, tr := range trans {
		out.WriteByte(tr.typeIdx)
	}
	writeTypes(&out)
	out.WriteByte('\n')
	out.WriteString(posix)
	out.WriteByte('\n')
	return out.Bytes()
}

func makeNYTZ(t *testing.T) *TZif {
	t.Helper()
	nyBytes := buildTestTZif('2',
		[]testTZType{
			{offsetSec: -18000, isDST: false, abbr: "EST"},
			{offsetSec: -14400, isDST: true, abbr: "EDT"},
		},
		[]testTZTrans{
			{when: -21488400, typeIdx: 1},  // 1969-04-27T07:00:00Z
			{when: -5767200, typeIdx: 0},   // 1969-10-26T06:00:00Z
			{when: 1710054000, typeIdx: 1}, // 2024-03-10T07:00:00Z
			{when: 1730613600, typeIdx: 0}, // 2024-11-03T06:00:00Z
		},
		"EST5EDT,M3.2.0,M11.1.0",
	)
	tz, err := ParseTZif(nyBytes)
	if err != nil {
		t.Fatalf("ParseTZif NY failed: %v", err)
	}
	return tz
}

func makeUTCTZ(t *testing.T) *TZif {
	t.Helper()
	b := buildTestTZif('2', []testTZType{{offsetSec: 0, isDST: false, abbr: "UTC"}}, nil, "UTC0")
	tz, err := ParseTZif(b)
	if err != nil {
		t.Fatalf("ParseTZif UTC failed: %v", err)
	}
	return tz
}

func makeLordHoweTZ(t *testing.T) *TZif {
	t.Helper()
	b := buildTestTZif('2',
		[]testTZType{
			{offsetSec: 37800, isDST: false, abbr: "+1030"},
			{offsetSec: 39600, isDST: true, abbr: "+11"},
		},
		[]testTZTrans{
			{when: 1712415600, typeIdx: 0}, // 2024-04-06T15:00:00Z
			{when: 1728142200, typeIdx: 1}, // 2024-10-05T15:30:00Z
		},
		"<+1030>-10:30<+11>-11,M10.1.0,M4.1.0/2",
	)
	tz, err := ParseTZif(b)
	if err != nil {
		t.Fatalf("ParseTZif Lord Howe failed: %v", err)
	}
	return tz
}

func TestCivilAndISOWeek(t *testing.T) {
	cases := []struct {
		date    string
		days    int64
		leap    bool
		doy     int
		wd      int
		isoYear int64
		isoWeek int
	}{
		{"1969-12-31", -1, false, 365, 3, 1970, 1},
		{"1970-01-01", 0, false, 1, 4, 1970, 1},
		{"2000-02-29", 11016, true, 60, 2, 2000, 9},
		{"2019-12-30", 18260, false, 364, 1, 2020, 1},
		{"2021-01-01", 18628, false, 1, 5, 2020, 53},
		{"2024-02-29", 19782, true, 60, 4, 2024, 9},
		{"2104-02-29", 49001, true, 60, 5, 2104, 9},
	}

	for _, tc := range cases {
		y, m, d, err := ParseDate(tc.date)
		if err != nil {
			t.Fatalf("ParseDate(%q): %v", tc.date, err)
		}
		ed := DaysFromCivil(y, m, d)
		if ed != tc.days {
			t.Errorf("%s: epoch_days=%d, want %d", tc.date, ed, tc.days)
		}
		ry, rm, rd := CivilFromDays(ed)
		if ry != y || rm != m || rd != d {
			t.Errorf("CivilFromDays(%d) = %04d-%02d-%02d, want %s", ed, ry, rm, rd, tc.date)
		}
		if IsLeapYear(y) != tc.leap {
			t.Errorf("%s: leap=%v, want %v", tc.date, IsLeapYear(y), tc.leap)
		}
		if DayOfYear(y, m, d) != tc.doy {
			t.Errorf("%s: doy=%d, want %d", tc.date, DayOfYear(y, m, d), tc.doy)
		}
		if ISOWeekday(ed) != tc.wd {
			t.Errorf("%s: wd=%d, want %d", tc.date, ISOWeekday(ed), tc.wd)
		}
		iy, iw := ISOWeekDate(y, m, d)
		if iy != tc.isoYear || iw != tc.isoWeek {
			t.Errorf("%s: ISO=%d-W%02d, want %d-W%02d", tc.date, iy, iw, tc.isoYear, tc.isoWeek)
		}
	}

	// Pre-1970 round-trip across year 0001..2400 sample.
	for _, z := range []int64{-719162, -100000, -365, -1, 0, 1, 100000, 2932896} {
		y, m, d := CivilFromDays(z)
		if back := DaysFromCivil(y, m, d); back != z {
			t.Fatalf("round-trip failed for z=%d -> (%d,%d,%d) -> %d", z, y, m, d, back)
		}
	}

	// Invalid calendar dates.
	for _, bad := range []string{"0000-01-01", "1900-02-29", "2100-02-29", "2024-04-31", "2024-13-01", "2024-2-01"} {
		if _, _, _, err := ParseDate(bad); err == nil {
			t.Errorf("expected ParseDate(%q) to fail", bad)
		}
	}
}

func TestRFC3339ParseAndFormat(t *testing.T) {
	ep, off, err := ParseRFC3339("2024-06-15T10:00:00.789Z")
	if err != nil || ep != 1718445600 || off != 0 {
		t.Fatalf("ParseRFC3339 got (%d,%d,%v)", ep, off, err)
	}
	if s := FormatRFC3339(-1, 0, true); s != "1969-12-31T23:59:59Z" {
		t.Errorf("FormatRFC3339(-1,0,true) = %q", s)
	}
	if s := FormatRFC3339(-1, 0, false); s != "1969-12-31T23:59:59+00:00" {
		t.Errorf("FormatRFC3339(-1,0,false) = %q", s)
	}
	// Historical LMT with non-zero seconds offset.
	if s := FormatRFC3339(0, 1172, false); s != "1970-01-01T00:19:32+00:19:32" {
		t.Errorf("LMT format = %q", s)
	}
	for _, bad := range []string{"2024-06-15T10:00:00", "2024-06-15T10:00:00.Z", "2024-06-15T25:00:00Z", "2024-06-15T10:00:00+24:00"} {
		if _, _, err := ParseRFC3339(bad); err == nil {
			t.Errorf("expected ParseRFC3339(%q) to fail", bad)
		}
	}
}

func TestTZifV2V3AndGapFold(t *testing.T) {
	ny := makeNYTZ(t)
	lh := makeLordHoweTZ(t)

	// Pre-1970 negative epoch -1 in NY.
	rNeg := ResolveEpoch(ny, -1)
	if rNeg.OffsetSec != -18000 || rNeg.IsDST || rNeg.Abbr != "EST" {
		t.Fatalf("NY -1 got %+v", rNeg)
	}

	// Post-2038 year 2100 summer in NY via POSIX footer.
	ep2100, _, _ := ParseRFC3339("2100-07-04T16:00:00Z")
	r2100 := ResolveEpoch(ny, ep2100)
	if r2100.OffsetSec != -14400 || !r2100.IsDST || r2100.Abbr != "EDT" {
		t.Fatalf("NY 2100 summer got %+v", r2100)
	}

	// NY spring-forward gap: 2024-03-10T02:30:00
	gapShifted, err := ResolveLocal(ny, 2024, 3, 10, 2, 30, 0, GapShift, FoldEarly)
	if err != nil || gapShifted.Epoch != 1710055800 || gapShifted.Status != StatusGapShifted || gapShifted.OffsetSec != -14400 {
		t.Fatalf("NY gap shift got (%+v, %v)", gapShifted, err)
	}
	if _, err := ResolveLocal(ny, 2024, 3, 10, 2, 30, 0, GapReject, FoldEarly); err == nil {
		t.Errorf("NY gap reject should have failed")
	}

	// NY fall-back fold: 2024-11-03T01:30:00
	early, err := ResolveLocal(ny, 2024, 11, 3, 1, 30, 0, GapShift, FoldEarly)
	if err != nil || early.Epoch != 1730611800 || early.Status != StatusFoldEarly || early.OffsetSec != -14400 {
		t.Fatalf("NY fold early got (%+v, %v)", early, err)
	}
	late, err := ResolveLocal(ny, 2024, 11, 3, 1, 30, 0, GapShift, FoldLate)
	if err != nil || late.Epoch != 1730615400 || late.Status != StatusFoldLate || late.OffsetSec != -18000 {
		t.Fatalf("NY fold late got (%+v, %v)", late, err)
	}
	if _, err := ResolveLocal(ny, 2024, 11, 3, 1, 30, 0, GapShift, FoldReject); err == nil {
		t.Errorf("NY fold reject should have failed")
	}

	// Lord Howe 30-min Southern Hemisphere spring-forward gap (+30m, NOT +60m!).
	lhGap, err := ResolveLocal(lh, 2024, 10, 6, 2, 15, 0, GapShift, FoldEarly)
	if err != nil || lhGap.Epoch != 1728143100 || lhGap.OffsetSec != 39600 || lhGap.Abbr != "+11" || lhGap.Status != StatusGapShifted {
		t.Fatalf("Lord Howe gap shift got (%+v, %v)", lhGap, err)
	}
	if FormatRFC3339(lhGap.Epoch, lhGap.OffsetSec, false) != "2024-10-06T02:45:00+11:00" {
		t.Errorf("Lord Howe gap formatted = %s", FormatRFC3339(lhGap.Epoch, lhGap.OffsetSec, false))
	}

	// Lord Howe Southern Hemisphere POSIX projection into Jan 2026 (DST across New Year!).
	ep2026Jan, _, _ := ParseRFC3339("2026-01-15T00:00:00Z")
	rLH26 := ResolveEpoch(lh, ep2026Jan)
	if rLH26.OffsetSec != 39600 || !rLH26.IsDST || rLH26.Abbr != "+11" {
		t.Fatalf("Lord Howe Jan 2026 DST got %+v", rLH26)
	}

	// TZif v3 extended hour /26 (M3.4.4/26 = 2024-03-29T00:00:00Z).
	v3Bytes := buildTestTZif('3',
		[]testTZType{
			{offsetSec: 7200, isDST: false, abbr: "IST"},
			{offsetSec: 10800, isDST: true, abbr: "IDT"},
		},
		nil,
		"IST-2IDT,M3.4.4/26,M10.5.0",
	)
	v3TZ, err := ParseTZif(v3Bytes)
	if err != nil || v3TZ.Version != 3 {
		t.Fatalf("ParseTZif v3 failed: %v", err)
	}
	before := ResolveEpoch(v3TZ, 1711670399)
	after := ResolveEpoch(v3TZ, 1711670400)
	if before.IsDST || before.OffsetSec != 7200 || !after.IsDST || after.OffsetSec != 10800 {
		t.Fatalf("v3 /26 transition mismatch: before=%+v after=%+v", before, after)
	}

	// Julian rules Jn and n.
	ptzJ, err := ParsePosixTZ("STD0DST,J60/2,J305/2")
	if err != nil {
		t.Fatalf("ParsePosixTZ Jn failed: %v", err)
	}
	if ruleToLocalEpoch(2024, ptzJ.StartRule) != DaysFromCivil(2024, 3, 1)*86400+7200 {
		t.Errorf("J60 in leap year 2024 should be Mar 1")
	}
	ptzZ, err := ParsePosixTZ("STD0DST,59/2,305/2")
	if err != nil {
		t.Fatalf("ParsePosixTZ zero-based failed: %v", err)
	}
	if ruleToLocalEpoch(2024, ptzZ.StartRule) != DaysFromCivil(2024, 2, 29)*86400+7200 {
		t.Errorf("59 in leap year 2024 should be Feb 29")
	}

	// Adversarial malformed TZif inputs.
	badV1 := buildTestTZif(0x00, []testTZType{{offsetSec: 0, abbr: "UTC"}}, nil, "")
	if _, err := ParseTZif(badV1); err == nil {
		t.Errorf("expected TZif v1 to be rejected")
	}
	unsorted := buildTestTZif('2',
		[]testTZType{{offsetSec: 0, abbr: "A"}, {offsetSec: 3600, abbr: "B"}},
		[]testTZTrans{{when: 2000, typeIdx: 1}, {when: 1000, typeIdx: 0}},
		"UTC0",
	)
	if _, err := ParseTZif(unsorted); err == nil {
		t.Errorf("expected unsorted TZif transitions to be rejected")
	}
	badFooter := buildTestTZif('2', []testTZType{{offsetSec: 0, abbr: "UTC"}}, nil, "INVALID_POSIX_$$$")
	if _, err := ParseTZif(badFooter); err == nil {
		t.Errorf("expected bad POSIX footer to be rejected")
	}
}

func TestVixieCronJumpingAndDST(t *testing.T) {
	ny := makeNYTZ(t)
	utc := makeUTCTZ(t)

	// DST gap skipped: 30 2 * * * across NY spring-forward 2024-03-10.
	specGap, err := ParseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	fromGap, _, _ := ParseRFC3339("2024-03-09T08:00:00Z")
	fires, err := CronNext(specGap, ny, fromGap, 2)
	if err != nil || len(fires) != 2 {
		t.Fatalf("gap cron failed: %v %v", fires, err)
	}
	if FormatRFC3339(fires[0].Epoch, fires[0].OffsetSec, false) != "2024-03-11T02:30:00-04:00" ||
		FormatRFC3339(fires[1].Epoch, fires[1].OffsetSec, false) != "2024-03-12T02:30:00-04:00" {
		t.Fatalf("gap cron mismatch: %+v", fires)
	}

	// DST fold fires once at fold_early (NEVER at fold_late!).
	specFold, _ := ParseCron("30 1 * * *")
	fromFold, _, _ := ParseRFC3339("2024-11-03T04:00:00Z")
	fires, err = CronNext(specFold, ny, fromFold, 2)
	if err != nil || len(fires) != 2 {
		t.Fatalf("fold cron failed: %v", err)
	}
	if FormatRFC3339(fires[0].Epoch, fires[0].OffsetSec, false) != "2024-11-03T01:30:00-04:00" ||
		FormatRFC3339(fires[1].Epoch, fires[1].OffsetSec, false) != "2024-11-04T01:30:00-05:00" {
		t.Fatalf("fold cron mismatch: %+v", fires)
	}
	// Starting AFTER fold_early (inside fold_late) must NOT fire a second time on Nov 3!
	fromMidFold, _, _ := ParseRFC3339("2024-11-03T06:15:00Z")
	fires, err = CronNext(specFold, ny, fromMidFold, 1)
	if err != nil || FormatRFC3339(fires[0].Epoch, fires[0].OffsetSec, false) != "2024-11-04T01:30:00-05:00" {
		t.Fatalf("mid-fold cron should skip fold_late, got %+v %v", fires, err)
	}

	// Vixie DOM/DOW OR + aliases.
	specVixie, err := ParseCron("0 9 12 JAN MON")
	if err != nil {
		t.Fatal(err)
	}
	fromVix, _, _ := ParseRFC3339("2024-01-10T00:00:00Z")
	fires, err = CronNext(specVixie, utc, fromVix, 2)
	if err != nil ||
		FormatRFC3339(fires[0].Epoch, fires[0].OffsetSec, false) != "2024-01-12T09:00:00+00:00" ||
		FormatRFC3339(fires[1].Epoch, fires[1].OffsetSec, false) != "2024-01-15T09:00:00+00:00" {
		t.Fatalf("vixie OR mismatch: %+v %v", fires, err)
	}

	// Leap-century jump: 2096 -> 2104 skipping non-leap 2100 + 50 leap days over 200+ years.
	specLeap, _ := ParseCron("0 0 29 2 *")
	from2096, _, _ := ParseRFC3339("2096-03-01T00:00:00Z")
	fires, err = CronNext(specLeap, utc, from2096, 1)
	if err != nil || FormatRFC3339(fires[0].Epoch, fires[0].OffsetSec, false) != "2104-02-29T00:00:00+00:00" {
		t.Fatalf("2096->2104 jump mismatch: %+v %v", fires, err)
	}
	from2000, _, _ := ParseRFC3339("2000-01-01T00:00:00Z")
	fires50, err := CronNext(specLeap, ny, from2000, 50)
	if err != nil || len(fires50) != 50 {
		t.Fatalf("50 leap days failed: %v", err)
	}

	// Impossible schedules must fail immediately.
	for _, expr := range []string{"0 0 31 2 *", "0 0 31 4 *"} {
		sp, err := ParseCron(expr)
		if err != nil {
			t.Fatalf("ParseCron(%q) unexpected parse err: %v", expr, err)
		}
		if _, err := CronNext(sp, utc, from2000, 1); err == nil {
			t.Errorf("expected impossible cron %q to fail", expr)
		}
	}

	// Invalid cron syntax.
	for _, bad := range []string{"60 0 * * *", "0 0 * *", "0 0 1-0 * *", "*/0 * * * *", "0 0 1 13 *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Errorf("expected ParseCron(%q) to fail", bad)
		}
	}
}

func TestParseRFC3339SubsecondTruncation(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  int64
	}{
		{"1969-12-31T23:59:59.500Z", 0},
		{"1970-01-01T00:59:58.500+01:00", -1},
		{"1969-12-31T23:59:59.000Z", -1},
		{"1970-01-01T00:00:01.900Z", 1},
	} {
		if epoch, _, err := ParseRFC3339(tt.input); err != nil || epoch != tt.want {
			t.Errorf("ParseRFC3339(%q) epoch = %d, %v; want %d", tt.input, epoch, err, tt.want)
		}
	}
}
