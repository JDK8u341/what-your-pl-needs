package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite36ChronoTZ() ChallengeSuite {
	return ChallengeSuite{
		ID:              36,
		Slug:            "chrono-tz",
		Title:           "Civil Calendar, RFC 9636 TZif v2/v3, POSIX TZ & Vixie Cron",
		Stage:           4,
		HostTier:        "L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-04", "DP-05"},
		Reuses:          []int{11, 12, 20, 21, 24},
		Cases:           buildCases36ChronoTZ,
	}
}

type refTZType struct {
	offsetSec int32
	isDST     bool
	abbr      string
}

type refTZTrans struct {
	when    int64
	typeIdx byte
}

// refBuildTZif builds a strictly valid RFC 9636 TZif v2 or v3 binary timezone file in memory
// so tests are 100% offline and OS-independent (cross-verified via time.LoadLocationFromTZData in stage4_test.go).
func refBuildTZif(version byte, types []refTZType, transitions []refTZTrans, posixFooter string) []byte {
	// Build NUL-terminated abbreviation table & offsets.
	var abbrBuf bytes.Buffer
	abbrOffsets := make([]byte, len(types))
	for i, tt := range types {
		abbrOffsets[i] = byte(abbrBuf.Len())
		abbrBuf.WriteString(tt.abbr)
		abbrBuf.WriteByte(0)
	}
	abbrBytes := abbrBuf.Bytes()

	writeHeader := func(out *bytes.Buffer, ver byte, timecnt, typecnt, charcnt uint32) {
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
			b[5] = abbrOffsets[i]
			out.Write(b[:])
		}
		out.Write(abbrBytes)
	}

	var out bytes.Buffer
	// v1 header + empty-transition v1 data block (RFC 9636 §3.2 permits timecnt=0 in v1 block).
	writeHeader(&out, version, 0, uint32(len(types)), uint32(len(abbrBytes)))
	writeTypes(&out)

	// v2/v3 header + 64-bit data block.
	writeHeader(&out, version, uint32(len(transitions)), uint32(len(types)), uint32(len(abbrBytes)))
	for _, tr := range transitions {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(tr.when))
		out.Write(b[:])
	}
	for _, tr := range transitions {
		out.WriteByte(tr.typeIdx)
	}
	writeTypes(&out)

	// Footer: '\n' <POSIX_TZ> '\n'
	out.WriteByte('\n')
	out.WriteString(posixFooter)
	out.WriteByte('\n')
	return out.Bytes()
}

func buildEmbeddedTZifFixtures() (ny, utc, lordHowe, kolkata, v3Ext []byte) {
	// 1. America/New_York (v2): pre-1970 + 2023..2025 transitions + POSIX TZ footer EST5EDT,M3.2.0,M11.1.0
	nyTypes := []refTZType{
		{offsetSec: -18000, isDST: false, abbr: "EST"},
		{offsetSec: -14400, isDST: true, abbr: "EDT"},
	}
	nyTrans := []refTZTrans{
		{when: time.Date(1969, 4, 27, 7, 0, 0, 0, time.UTC).Unix(), typeIdx: 1},  // 1969 spring forward
		{when: time.Date(1969, 10, 26, 6, 0, 0, 0, time.UTC).Unix(), typeIdx: 0}, // 1969 fall back
		{when: time.Date(2023, 3, 12, 7, 0, 0, 0, time.UTC).Unix(), typeIdx: 1},
		{when: time.Date(2023, 11, 5, 6, 0, 0, 0, time.UTC).Unix(), typeIdx: 0},
		{when: time.Date(2024, 3, 10, 7, 0, 0, 0, time.UTC).Unix(), typeIdx: 1}, // 1710054000
		{when: time.Date(2024, 11, 3, 6, 0, 0, 0, time.UTC).Unix(), typeIdx: 0}, // 1730613600
		{when: time.Date(2025, 3, 9, 7, 0, 0, 0, time.UTC).Unix(), typeIdx: 1},
		{when: time.Date(2025, 11, 2, 6, 0, 0, 0, time.UTC).Unix(), typeIdx: 0},
	}
	ny = refBuildTZif('2', nyTypes, nyTrans, "EST5EDT,M3.2.0,M11.1.0")

	// 2. UTC (v2)
	utc = refBuildTZif('2', []refTZType{{offsetSec: 0, isDST: false, abbr: "UTC"}}, nil, "UTC0")

	// 3. Australia/Lord_Howe (v2): Southern Hemisphere 30-minute DST (+10:30 std / +11:00 dst)
	lhTypes := []refTZType{
		{offsetSec: 37800, isDST: false, abbr: "+1030"},
		{offsetSec: 39600, isDST: true, abbr: "+11"},
	}
	lhTrans := []refTZTrans{
		{when: time.Date(2024, 4, 6, 15, 0, 0, 0, time.UTC).Unix(), typeIdx: 0},   // 2024-04-07 02:00+11 -> 01:30+10:30
		{when: time.Date(2024, 10, 5, 15, 30, 0, 0, time.UTC).Unix(), typeIdx: 1}, // 2024-10-06 02:00+10:30 -> 02:30+11
	}
	lordHowe = refBuildTZif('2', lhTypes, lhTrans, "<+1030>-10:30<+11>-11,M10.1.0,M4.1.0/2")

	// 4. Asia/Kolkata (v2): fixed +05:30 non-hour offset
	kolkata = refBuildTZif('2', []refTZType{{offsetSec: 19800, isDST: false, abbr: "IST"}}, nil, "IST-5:30")

	// 5. Synthetic TZif v3 with extended hour /26 (Israel-style M3.4.4/26 = Fri 02:00 after 4th Thu in March)
	v3Types := []refTZType{
		{offsetSec: 7200, isDST: false, abbr: "IST"},
		{offsetSec: 10800, isDST: true, abbr: "IDT"},
	}
	v3Ext = refBuildTZif('3', v3Types, nil, "IST-2IDT,M3.4.4/26,M10.5.0")
	return
}

func buildSyntheticLargeTZif(numTransitions int) []byte {
	types := []refTZType{
		{offsetSec: -18000, isDST: false, abbr: "EST"},
		{offsetSec: -14400, isDST: true, abbr: "EDT"},
	}
	trans := make([]refTZTrans, numTransitions)
	// Place `numTransitions` strictly ascending historical transitions ending cleanly in 1999
	// so cron queries starting in 2024 exercise parsing + binary search over all transitions + POSIX footer.
	baseEpoch := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for i := 0; i < numTransitions; i++ {
		trans[i] = refTZTrans{
			when:    baseEpoch + int64(i)*3600*24*3, // every 3 days
			typeIdx: byte(i & 1),
		}
	}
	return refBuildTZif('2', types, trans, "EST5EDT,M3.2.0,M11.1.0")
}

func expectedLeapDayCronLines(count int) string {
	// "0 0 29 2 *" in America/New_York starting from 2000-01-01T00:00:00Z.
	// Feb 29 is always in EST (-05:00) under EST5EDT,M3.2.0,M11.1.0!
	var b strings.Builder
	emitted := 0
	for y := 2000; emitted < count; y++ {
		isLeap := (y%4 == 0 && y%100 != 0) || (y%400 == 0)
		if !isLeap {
			continue
		}
		fmt.Fprintf(&b, "%04d-02-29T00:00:00-05:00\n", y)
		emitted++
	}
	return b.String()
}

func buildCases36ChronoTZ() []TestCase {
	nyTZ, utcTZ, lhTZ, kolTZ, v3TZ := buildEmbeddedTZifFixtures()

	// Gate 2 fixtures & exact expected outputs
	leap50Want := expectedLeapDayCronLines(50)
	tz500 := buildSyntheticLargeTZif(500)
	tz5000 := buildSyntheticLargeTZif(5000)
	// Use UTC-footer synthetic TZif for the 100 vs 1000 hourly scaling test? Better: use NY transitions + UTC0 or NY EST5EDT!
	// Let's use `0 12 * * *` (daily noon in EST5EDT) or compute exact NY hourly lines via Go's time.LoadLocationFromTZData!
	scaleStart := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	nyLoc, err := time.LoadLocationFromTZData("America/New_York", tz500)
	if err != nil {
		panic("LoadLocationFromTZData failed on synthetic TZif: " + err.Error())
	}
	buildNYEvery30MinWant := func(count int) string {
		// "0,30 12 * * *" -> fires at 12:00 and 12:30 local NY time (never hits 01:xx/02:xx DST gap/fold!)
		var b strings.Builder
		y, m, d := 2024, time.January, 1
		emitted := 0
		for emitted < count {
			for _, min := range []int{0, 30} {
				if emitted >= count {
					break
				}
				dt := time.Date(y, m, d, 12, min, 0, 0, nyLoc)
				if dt.Unix() > scaleStart.Unix() {
					b.WriteString(dt.Format("2006-01-02T15:04:05-07:00"))
					b.WriteByte('\n')
					emitted++
				}
			}
			next := time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
			y, m, d = next.Year(), next.Month(), next.Day()
		}
		return b.String()
	}
	scaleSmallWant := buildNYEvery30MinWant(100)
	scaleLargeWant := buildNYEvery30MinWant(1000)
	scaleSmallSHA := sha256.Sum256([]byte(scaleSmallWant))
	scaleLargeSHA := sha256.Sum256([]byte(scaleLargeWant))

	// Corrupt TZif fixtures for adversarial tests (v1-only 54-byte file, truncated, unsorted transitions, bad POSIX footer)
	var badV1Buf bytes.Buffer
	badV1Buf.WriteString("TZif")
	badV1Buf.WriteByte(0x00)
	badV1Buf.Write(make([]byte, 15))
	for _, c := range [6]uint32{0, 0, 0, 0, 1, 4} {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], c)
		badV1Buf.Write(b[:])
	}
	badV1Buf.Write([]byte{0, 0, 0, 0, 0, 0}) // 1 ttinfo: offset=0, isdst=0, abbrIdx=0
	badV1Buf.WriteString("UTC\x00")
	badV1 := badV1Buf.Bytes()
	unsortedTZ := refBuildTZif('2',
		[]refTZType{{offsetSec: 0, abbr: "A"}, {offsetSec: 3600, abbr: "B"}},
		[]refTZTrans{{when: 2000, typeIdx: 1}, {when: 1000, typeIdx: 0}},
		"UTC0",
	)
	badFooterTZ := refBuildTZif('2', []refTZType{{offsetSec: 0, abbr: "UTC"}}, nil, "INVALID_POSIX_$$$")

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "calendar_hinnant_and_iso_weeks",
			Category:    CategorySmoke,
			Description: "Hinnant civil/epoch math (incl. pre-1970 negative days), ISO-8601 week dates, --diff, and negative --add-days",
			Argv:        []string{"calendar", "--date", "2024-02-29", "--diff", "2104-02-29", "--add-days", "-60"},
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CalendarHinnantISOWeeks",
				Fn: func(act oracle.Actual) oracle.Result {
					want2024 := `{
						"date": "2024-02-29",
						"epoch_days": 19782,
						"leap_year": true,
						"day_of_year": 60,
						"weekday": 4,
						"iso_year": 2024,
						"iso_week": 9,
						"diff_days": 29219,
						"added_date": "2023-12-31"
					}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: want2024}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						{"pre1970_neg", []string{"calendar", "--date", "1969-12-31"}, `{"date":"1969-12-31","epoch_days":-1,"leap_year":false,"day_of_year":365,"weekday":3,"iso_year":1970,"iso_week":1}`},
						{"epoch_zero", []string{"calendar", "--date", "1970-01-01"}, `{"date":"1970-01-01","epoch_days":0,"leap_year":false,"day_of_year":1,"weekday":4,"iso_year":1970,"iso_week":1}`},
						{"leap_2000", []string{"calendar", "--date", "2000-02-29"}, `{"date":"2000-02-29","epoch_days":11016,"leap_year":true,"day_of_year":60,"weekday":2,"iso_year":2000,"iso_week":9}`},
						{"iso_2019_12_30", []string{"calendar", "--date", "2019-12-30"}, `{"date":"2019-12-30","epoch_days":18260,"leap_year":false,"day_of_year":364,"weekday":1,"iso_year":2020,"iso_week":1}`},
						{"iso_2021_01_01", []string{"calendar", "--date", "2021-01-01"}, `{"date":"2021-01-01","epoch_days":18628,"leap_year":false,"day_of_year":1,"weekday":5,"iso_year":2020,"iso_week":53}`},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 6 Hinnant calendar & ISO-week checks verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "tzif_v2_v3_parse_and_convert",
			Category:    CategoryConformance,
			Description: "Embedded RFC 9636 TZif v2/v3 parsing (tz-info) + pre-1970 negative epoch, non-hour +05:30, post-2038 year 2100, and v3 /26 hour conversion",
			Argv:        []string{"tz-info", "--tzfile", "ny.tzif"},
			Fixtures: []FixtureFile{
				{RelPath: "ny.tzif", Content: nyTZ},
				{RelPath: "utc.tzif", Content: utcTZ},
				{RelPath: "lh.tzif", Content: lhTZ},
				{RelPath: "kolkata.tzif", Content: kolTZ},
				{RelPath: "v3.tzif", Content: v3TZ},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "TZifV2V3ParseAndConvert",
				Fn: func(act oracle.Actual) oracle.Result {
					wantInfo := `{
						"version": 2,
						"transitions": 8,
						"types": [
							{"offset_sec": -18000, "is_dst": false, "abbr": "EST"},
							{"offset_sec": -14400, "is_dst": true, "abbr": "EDT"}
						],
						"posix_tz": "EST5EDT,M3.2.0,M11.1.0"
					}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantInfo}).Verify(act); !res.Passed {
						res.Message = "ny tz-info: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						// Pre-1970 negative epoch -1 in UTC & NY
						{"neg_epoch_utc", []string{"convert", "--tzfile", "utc.tzif", "--epoch", "-1"}, `{"epoch":-1,"rfc3339":"1969-12-31T23:59:59+00:00","utc":"1969-12-31T23:59:59Z","offset_sec":0,"is_dst":false,"abbr":"UTC","status":"unique"}`},
						{"neg_epoch_ny", []string{"convert", "--tzfile", "ny.tzif", "--epoch", "-1"}, `{"epoch":-1,"rfc3339":"1969-12-31T18:59:59-05:00","utc":"1969-12-31T23:59:59Z","offset_sec":-18000,"is_dst":false,"abbr":"EST","status":"unique"}`},
						{"neg_subsecond_to_zero", []string{"convert", "--tzfile", "utc.tzif", "--rfc3339", "1970-01-01T00:59:59.5+01:00"}, `{"epoch":0,"rfc3339":"1970-01-01T00:00:00+00:00","utc":"1970-01-01T00:00:00Z","offset_sec":0,"is_dst":false,"abbr":"UTC","status":"unique"}`},
						// Non-hour fixed +05:30 Kolkata via --rfc3339 (fractional seconds truncated)
						{"kolkata_rfc3339", []string{"convert", "--tzfile", "kolkata.tzif", "--rfc3339", "2024-06-15T10:00:00.789Z"}, `{"epoch":1718445600,"rfc3339":"2024-06-15T15:30:00+05:30","utc":"2024-06-15T10:00:00Z","offset_sec":19800,"is_dst":false,"abbr":"IST","status":"unique"}`},
						// Post-2038 year 2100 summer in NY via POSIX TZ footer EST5EDT,M3.2.0,M11.1.0
						{"post2038_2100_ny_dst", []string{"convert", "--tzfile", "ny.tzif", "--rfc3339", "2100-07-04T16:00:00Z"}, `{"epoch":4118400000,"rfc3339":"2100-07-04T12:00:00-04:00","utc":"2100-07-04T16:00:00Z","offset_sec":-14400,"is_dst":true,"abbr":"EDT","status":"unique"}`},
						// TZif v3 extended hour M3.4.4/26 in 2024: 4th Thu of Mar 2024 is Mar 28 -> +26h = Mar 29 02:00 local (+02:00 = 00:00Z) -> shifts to +03:00!
						{"v3_info", []string{"tz-info", "--tzfile", "v3.tzif"}, `{"version":3,"transitions":0,"types":[{"offset_sec":7200,"is_dst":false,"abbr":"IST"},{"offset_sec":10800,"is_dst":true,"abbr":"IDT"}],"posix_tz":"IST-2IDT,M3.4.4/26,M10.5.0"}`},
						{"v3_before_dst", []string{"convert", "--tzfile", "v3.tzif", "--rfc3339", "2024-03-28T23:59:59Z"}, `{"epoch":1711670399,"rfc3339":"2024-03-29T01:59:59+02:00","utc":"2024-03-28T23:59:59Z","offset_sec":7200,"is_dst":false,"abbr":"IST","status":"unique"}`},
						{"v3_after_dst", []string{"convert", "--tzfile", "v3.tzif", "--rfc3339", "2024-03-29T00:00:00Z"}, `{"epoch":1711670400,"rfc3339":"2024-03-29T03:00:00+03:00","utc":"2024-03-29T00:00:00Z","offset_sec":10800,"is_dst":true,"abbr":"IDT","status":"unique"}`},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.CanonicalJSON{ExpectedJSON: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "TZif v2/v3 parse & pre-1970/post-2038/v3 convert verified"}
				},
			},
		},
		{
			Name:        "dst_gap_and_fold_policies",
			Category:    CategoryConformance,
			Description: "NY spring-forward gap (shift/reject), NY fall-back fold (early/late/reject), and Lord Howe 30-min Southern Hemisphere gap shift (+30m!)",
			Argv:        []string{"convert", "--tzfile", "ny.tzif", "--local", "2024-03-10T02:30:00", "--gap", "shift"},
			Fixtures: []FixtureFile{
				{RelPath: "ny.tzif", Content: nyTZ},
				{RelPath: "lh.tzif", Content: lhTZ},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "DSTGapAndFoldPolicies",
				Fn: func(act oracle.Actual) oracle.Result {
					wantGapShift := `{"epoch":1710055800,"rfc3339":"2024-03-10T03:30:00-04:00","utc":"2024-03-10T07:30:00Z","offset_sec":-14400,"is_dst":true,"abbr":"EDT","status":"gap_shifted"}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantGapShift}).Verify(act); !res.Passed {
						res.Message = "NY gap shift: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// NY gap reject -> exit 1
					rGapRej, err := act.Invoke([]string{"convert", "--tzfile", "ny.tzif", "--local", "2024-03-10T02:30:00", "--gap", "reject"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(rGapRej); !res.Passed {
						res.Message = "NY gap reject: " + res.Message
						return res
					}
					// NY fold early, late, reject
					rEarly, err := act.Invoke([]string{"convert", "--tzfile", "ny.tzif", "--local", "2024-11-03T01:30:00", "--fold", "early"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantEarly := `{"epoch":1730611800,"rfc3339":"2024-11-03T01:30:00-04:00","utc":"2024-11-03T05:30:00Z","offset_sec":-14400,"is_dst":true,"abbr":"EDT","status":"fold_early"}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantEarly}).Verify(rEarly); !res.Passed {
						res.Message = "NY fold early: " + res.Message
						return res
					}
					rLate, err := act.Invoke([]string{"convert", "--tzfile", "ny.tzif", "--local", "2024-11-03T01:30:00", "--fold", "late"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantLate := `{"epoch":1730615400,"rfc3339":"2024-11-03T01:30:00-05:00","utc":"2024-11-03T06:30:00Z","offset_sec":-18000,"is_dst":false,"abbr":"EST","status":"fold_late"}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantLate}).Verify(rLate); !res.Passed {
						res.Message = "NY fold late: " + res.Message
						return res
					}
					rFoldRej, err := act.Invoke([]string{"convert", "--tzfile", "ny.tzif", "--local", "2024-11-03T01:30:00", "--fold", "reject"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(rFoldRej); !res.Passed {
						res.Message = "NY fold reject: " + res.Message
						return res
					}
					// Lord Howe 30-min spring-forward gap (2024-10-06 02:15 -> shifts +30m to 02:45+11:00, NOT +60m!)
					rLH, err := act.Invoke([]string{"convert", "--tzfile", "lh.tzif", "--local", "2024-10-06T02:15:00", "--gap", "shift"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantLH := `{"epoch":1728143100,"rfc3339":"2024-10-06T02:45:00+11:00","utc":"2024-10-05T15:45:00Z","offset_sec":39600,"is_dst":true,"abbr":"+11","status":"gap_shifted"}`
					if res := (oracle.CanonicalJSON{ExpectedJSON: wantLH}).Verify(rLH); !res.Passed {
						res.Message = "Lord Howe 30-min gap shift: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "NY gap/fold & Lord Howe 30-min DST gap policies verified"}
				},
			},
		},
		{
			Name:        "cron_vixie_and_dst_rules",
			Category:    CategoryConformance,
			Description: "Vixie DOM/DOW OR, aliases JAN-DEC/SUN-SAT/7==0, steps, DST gap skip, DST fold fire-once at fold_early, leap-century jump 2096->2104, and live L2 clock",
			Argv:        []string{"cron-next", "--expr", "30 2 * * *", "--tzfile", "ny.tzif", "--from", "2024-03-09T08:00:00Z", "--count", "2"},
			Fixtures: []FixtureFile{
				{RelPath: "ny.tzif", Content: nyTZ},
				{RelPath: "utc.tzif", Content: utcTZ},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CronVixieAndDST",
				Fn: func(act oracle.Actual) oracle.Result {
					// 2024-03-10 02:30 does NOT exist in NY -> skipped! Fires Mar 11 & Mar 12!
					wantGapSkip := "2024-03-11T02:30:00-04:00\n2024-03-12T02:30:00-04:00\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantGapSkip)}).Verify(act); !res.Passed {
						res.Message = "DST gap skip: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// DST fold: 30 1 * * * across 2024-11-03 fires ONCE at fold_early (-04:00), then Nov 4 (-05:00)!
					rFold, err := act.Invoke([]string{"cron-next", "--expr", "30 1 * * *", "--tzfile", "ny.tzif", "--from", "2024-11-03T04:00:00Z", "--count", "2"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantFoldOnce := "2024-11-03T01:30:00-04:00\n2024-11-04T01:30:00-05:00\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantFoldOnce)}).Verify(rFold); !res.Passed {
						res.Message = "DST fold fire-once: " + res.Message
						return res
					}
					// Vixie DOM/DOW OR: "0 9 15 * 1" (15th OR Mondays in Jan 2024: Jan 15 is Mon, Jan 22 is Mon; from Jan 10 -> Jan 15, Jan 22;
					// better test non-coinciding: Jan 2024 10th is Wed, 15th is Mon; try "0 9 12 * MON": Jan 12 (Fri) AND Jan 15 (Mon)!)
					rVixie, err := act.Invoke([]string{"cron-next", "--expr", "0 9 12 JAN MON", "--tzfile", "utc.tzif", "--from", "2024-01-10T00:00:00Z", "--count", "2"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantVixie := "2024-01-12T09:00:00+00:00\n2024-01-15T09:00:00+00:00\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantVixie)}).Verify(rVixie); !res.Passed {
						res.Message = "Vixie DOM/DOW OR + aliases: " + res.Message
						return res
					}
					// Step list 5/15 & dow 7==0 (Sunday): 2024-01-07 is Sunday
					rStep, err := act.Invoke([]string{"cron-next", "--expr", "5/15 0 * * 7", "--tzfile", "utc.tzif", "--now-ms", "1704585600000", "--count", "4"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantStep := "2024-01-07T00:05:00+00:00\n2024-01-07T00:20:00+00:00\n2024-01-07T00:35:00+00:00\n2024-01-07T00:50:00+00:00\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantStep)}).Verify(rStep); !res.Passed {
						res.Message = "cron step 5/15 & dow=7: " + res.Message
						return res
					}
					// Leap-century jump: 2096-03-01 -> 2104-02-29 (skips non-leap 2100!)
					rJump, err := act.Invoke([]string{"cron-next", "--expr", "0 0 29 2 *", "--tzfile", "utc.tzif", "--from", "2096-03-01T00:00:00Z", "--count", "1"}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("2104-02-29T00:00:00+00:00\n")}).Verify(rJump); !res.Passed {
						res.Message = "leap-century 2096->2104 jump: " + res.Message
						return res
					}
					// Live L2 OS UTC wall clock (both --from and --now-ms omitted!)
					before := time.Now().UTC().Truncate(time.Second)
					rLive, err := act.Invoke([]string{"cron-next", "--expr", "* * * * *", "--tzfile", "utc.tzif", "--count", "2"}, nil)
					after := time.Now().UTC().Add(time.Second)
					if err != nil || rLive.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 cron-next failed: exit=%d err=%v stderr=%q", rLive.ExitCode, err, string(rLive.Stderr))}
					}
					liveLines := strings.Split(strings.TrimSuffix(string(rLive.Stdout), "\n"), "\n")
					if len(liveLines) != 2 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 expected 2 lines, got %q", string(rLive.Stdout))}
					}
					t1, err1 := time.Parse(time.RFC3339, liveLines[0])
					t2, err2 := time.Parse(time.RFC3339, liveLines[1])
					if err1 != nil || err2 != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 invalid RFC3339: %v / %v", err1, err2)}
					}
					if t1.Before(before) || t1.After(after.Add(2*time.Minute)) || t2.Sub(t1) != time.Minute {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live L2 times out of range: now=%s got=[%s, %s]", before.Format(time.RFC3339), liveLines[0], liveLines[1])}
					}
					return oracle.Result{Passed: true, Message: "Vixie OR, DST gap/fold, leap-century jump, and live L2 clock verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "invalid_calendar_tzif_cron_reject",
			Category:    CategoryAdversarial,
			Description: "Rejects invalid dates (1900/2100-02-29), TZif v1/truncated/unsorted/bad-footer, impossible cron (Feb 31, Apr 31) (exit 1), and bad CLI flags (exit 2)",
			Argv:        []string{"calendar", "--date", "1900-02-29"},
			Fixtures: []FixtureFile{
				{RelPath: "utc.tzif", Content: utcTZ},
				{RelPath: "v1.tzif", Content: badV1},
				{RelPath: "trunc.tzif", Content: nyTZ[:60]},
				{RelPath: "unsorted.tzif", Content: unsortedTZ},
				{RelPath: "badfooter.tzif", Content: badFooterTZ},
			},
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InvalidCalendarTZifCron",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "1900-02-29: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad1 := [][]string{
						{"calendar", "--date", "2100-02-29"},
						{"calendar", "--date", "2024-04-31"},
						{"tz-info", "--tzfile", "v1.tzif"},
						{"tz-info", "--tzfile", "trunc.tzif"},
						{"tz-info", "--tzfile", "unsorted.tzif"},
						{"tz-info", "--tzfile", "badfooter.tzif"},
						{"cron-next", "--expr", "0 0 31 2 *", "--tzfile", "utc.tzif", "--from", "2024-01-01T00:00:00Z"},
						{"cron-next", "--expr", "0 0 31 4 *", "--tzfile", "utc.tzif", "--from", "2024-01-01T00:00:00Z"},
						{"cron-next", "--expr", "60 0 * * *", "--tzfile", "utc.tzif", "--from", "2024-01-01T00:00:00Z"},
						{"cron-next", "--expr", "0 0 * *", "--tzfile", "utc.tzif", "--from", "2024-01-01T00:00:00Z"},
					}
					for _, argv := range bad1 {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					bad2 := [][]string{
						{"convert", "--tzfile", "utc.tzif", "--epoch", "0", "--local", "1970-01-01T00:00:00"},
						{"convert", "--tzfile", "utc.tzif", "--local", "2024-01-01T00:00:00", "--fold", "maybe"},
						{"cron-next", "--expr", "* * * * *", "--tzfile", "utc.tzif", "--from", "2024-01-01T00:00:00Z", "--now-ms", "0"},
						{"cron-next", "--expr", "* * * * *", "--tzfile", "utc.tzif", "--count", "0"},
						{"bogus"},
					}
					for _, argv := range bad2 {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 16 invalid date/TZif/cron/CLI rejections verified"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_cron_leap_200y",
			Category:    CategoryStress,
			Description: "Jumping cron solver over 200+ years (`0 0 29 2 *` --count 50 skipping non-leap 2100 & 2200, PeakRSS <= M_base + 32 MiB, < 15s)",
			Argv:        []string{"cron-next", "--expr", "0 0 29 2 *", "--tzfile", "ny.tzif", "--from", "2000-01-01T00:00:00Z", "--count", "50"},
			Fixtures:    []FixtureFile{{RelPath: "ny.tzif", Content: nyTZ}},
			Timeout:     15 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(leap50Want)},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
		},
		{
			Name:        "stress_tz_and_cron_scale",
			Category:    CategoryStress,
			Description: "Synthetic TZif v2 (500 vs 5,000 transitions) + cron-next (--count 100 vs 1,000) exact SHA-256 (PeakRSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"cron-next", "--expr", "0,30 12 * * *", "--tzfile", "big.tzif", "--from", "2024-01-01T00:00:00Z", "--count", "1000"},
			Fixtures:    []FixtureFile{{RelPath: "big.tzif", Content: tz5000}},
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "TZCron1000SHA",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 || len(act.Stdout) != len(scaleLargeWant) || sha256.Sum256(act.Stdout) != scaleLargeSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("1000-count cron mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(scaleLargeWant))}
					}
					return oracle.Result{Passed: true, Message: "1000-count cron & 5000-transition TZif exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"cron-next", "--expr", "0,30 12 * * *", "--tzfile", "small.tzif", "--from", "2024-01-01T00:00:00Z", "--count", "100"},
					SmallFixtures: []FixtureFile{{RelPath: "small.tzif", Content: tz500}},
					SmallTimeout:  15 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "TZCron100SHA",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 || len(act.Stdout) != len(scaleSmallWant) || sha256.Sum256(act.Stdout) != scaleSmallSHA {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("100-count cron mismatch: exit=%d len=%d/%d", act.ExitCode, len(act.Stdout), len(scaleSmallWant))}
							}
							return oracle.Result{Passed: true, Message: "100-count cron ok"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	}
}
