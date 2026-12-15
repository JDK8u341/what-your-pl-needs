package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/chronox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("chrono-tz: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("chrono-tz: " + msg + "\n"))
	os.Exit(1)
}

func hasPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func nextFlagVal(args []string, idx *int, flag string) string {
	if *idx+1 >= len(args) {
		usageError("missing value for " + flag)
	}
	*idx++
	return args[*idx]
}

func writeJSONLine(v *jsonx.Value) {
	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, v); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func loadTZif(path string) *chronox.TZif {
	data, err := os.ReadFile(path)
	if err != nil {
		runError("cannot read tzfile: " + err.Error())
	}
	tz, err := chronox.ParseTZif(data)
	if err != nil {
		runError(err.Error())
	}
	return tz
}

func cmdCalendar(args []string) {
	var dateStr, diffStr, addDaysStr string
	hasDate, hasDiff, hasAdd := false, false, false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--date":
			dateStr = nextFlagVal(args, &i, "--date")
			hasDate = true
		case hasPrefix(a, "--date="):
			dateStr = a[len("--date="):]
			hasDate = true
		case a == "--diff":
			diffStr = nextFlagVal(args, &i, "--diff")
			hasDiff = true
		case hasPrefix(a, "--diff="):
			diffStr = a[len("--diff="):]
			hasDiff = true
		case a == "--add-days":
			addDaysStr = nextFlagVal(args, &i, "--add-days")
			hasAdd = true
		case hasPrefix(a, "--add-days="):
			addDaysStr = a[len("--add-days="):]
			hasAdd = true
		default:
			usageError("unknown flag or argument for calendar: " + a)
		}
	}

	if !hasDate {
		usageError("calendar requires --date <YYYY-MM-DD>")
	}

	var addDays int64
	if hasAdd {
		v, ok := coreio.ParseInt64(addDaysStr)
		if !ok {
			usageError("invalid int64 for --add-days: " + addDaysStr)
		}
		addDays = v
	}

	y, m, d, err := chronox.ParseDate(dateStr)
	if err != nil {
		runError(err.Error())
	}
	ed := chronox.DaysFromCivil(y, m, d)
	doy := chronox.DayOfYear(y, m, d)
	wd := chronox.ISOWeekday(ed)
	isoY, isoW := chronox.ISOWeekDate(y, m, d)

	obj := jsonx.ObjectVal()
	obj.ObjSet("date", jsonx.StringVal(chronox.FormatDate(y, m, d)))
	obj.ObjSet("epoch_days", jsonx.IntVal(ed))
	obj.ObjSet("leap_year", jsonx.BoolVal(chronox.IsLeapYear(y)))
	obj.ObjSet("day_of_year", jsonx.IntVal(int64(doy)))
	obj.ObjSet("weekday", jsonx.IntVal(int64(wd)))
	obj.ObjSet("iso_year", jsonx.IntVal(isoY))
	obj.ObjSet("iso_week", jsonx.IntVal(int64(isoW)))

	if hasDiff {
		dy, dm, dd, derr := chronox.ParseDate(diffStr)
		if derr != nil {
			runError(derr.Error())
		}
		ded := chronox.DaysFromCivil(dy, dm, dd)
		obj.ObjSet("diff_days", jsonx.IntVal(ded-ed))
	}

	if hasAdd {
		minDays := chronox.DaysFromCivil(1, 1, 1)
		maxDays := chronox.DaysFromCivil(9999, 12, 31)
		// Check bounds without int64 overflow.
		if addDays > maxDays-ed || addDays < minDays-ed {
			runError("added date falls outside 0001..9999")
		}
		ay, am, ad := chronox.CivilFromDays(ed + addDays)
		if ay < 1 || ay > 9999 {
			runError("added date falls outside 0001..9999")
		}
		obj.ObjSet("added_date", jsonx.StringVal(chronox.FormatDate(ay, am, ad)))
	}

	writeJSONLine(obj)
}

func cmdTZInfo(args []string) {
	var tzPath string
	hasTZ := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--tzfile":
			tzPath = nextFlagVal(args, &i, "--tzfile")
			hasTZ = true
		case hasPrefix(a, "--tzfile="):
			tzPath = a[len("--tzfile="):]
			hasTZ = true
		default:
			usageError("unknown flag or argument for tz-info: " + a)
		}
	}
	if !hasTZ {
		usageError("tz-info requires --tzfile <PATH>")
	}

	tz := loadTZif(tzPath)
	typesArr := make([]*jsonx.Value, len(tz.Types))
	for i, tt := range tz.Types {
		to := jsonx.ObjectVal()
		to.ObjSet("offset_sec", jsonx.IntVal(int64(tt.OffsetSec)))
		to.ObjSet("is_dst", jsonx.BoolVal(tt.IsDST))
		to.ObjSet("abbr", jsonx.StringVal(tt.Abbr))
		typesArr[i] = to
	}

	obj := jsonx.ObjectVal()
	obj.ObjSet("version", jsonx.IntVal(int64(tz.Version)))
	obj.ObjSet("transitions", jsonx.IntVal(int64(len(tz.Transitions))))
	obj.ObjSet("types", jsonx.ArrayVal(typesArr))
	obj.ObjSet("posix_tz", jsonx.StringVal(tz.PosixTZRaw))
	writeJSONLine(obj)
}

func cmdConvert(args []string) {
	var tzPath, epochStr, rfcStr, localStr string
	hasTZ, hasEpoch, hasRFC, hasLocal := false, false, false, false
	foldStr := "early"
	gapStr := "shift"

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--tzfile":
			tzPath = nextFlagVal(args, &i, "--tzfile")
			hasTZ = true
		case hasPrefix(a, "--tzfile="):
			tzPath = a[len("--tzfile="):]
			hasTZ = true
		case a == "--epoch":
			epochStr = nextFlagVal(args, &i, "--epoch")
			hasEpoch = true
		case hasPrefix(a, "--epoch="):
			epochStr = a[len("--epoch="):]
			hasEpoch = true
		case a == "--rfc3339":
			rfcStr = nextFlagVal(args, &i, "--rfc3339")
			hasRFC = true
		case hasPrefix(a, "--rfc3339="):
			rfcStr = a[len("--rfc3339="):]
			hasRFC = true
		case a == "--local":
			localStr = nextFlagVal(args, &i, "--local")
			hasLocal = true
		case hasPrefix(a, "--local="):
			localStr = a[len("--local="):]
			hasLocal = true
		case a == "--fold":
			foldStr = nextFlagVal(args, &i, "--fold")
		case hasPrefix(a, "--fold="):
			foldStr = a[len("--fold="):]
		case a == "--gap":
			gapStr = nextFlagVal(args, &i, "--gap")
		case hasPrefix(a, "--gap="):
			gapStr = a[len("--gap="):]
		default:
			usageError("unknown flag or argument for convert: " + a)
		}
	}

	if !hasTZ {
		usageError("convert requires --tzfile <PATH>")
	}
	modes := 0
	if hasEpoch {
		modes++
	}
	if hasRFC {
		modes++
	}
	if hasLocal {
		modes++
	}
	if modes != 1 {
		usageError("convert requires exactly one of --epoch, --rfc3339, or --local")
	}

	var foldPol chronox.FoldPolicy
	switch foldStr {
	case "early":
		foldPol = chronox.FoldEarly
	case "late":
		foldPol = chronox.FoldLate
	case "reject":
		foldPol = chronox.FoldReject
	default:
		usageError("invalid --fold value: " + foldStr)
	}

	var gapPol chronox.GapPolicy
	switch gapStr {
	case "shift":
		gapPol = chronox.GapShift
	case "reject":
		gapPol = chronox.GapReject
	default:
		usageError("invalid --gap value: " + gapStr)
	}

	var epochVal int64
	if hasEpoch {
		v, ok := coreio.ParseInt64(epochStr)
		if !ok {
			usageError("invalid int64 for --epoch: " + epochStr)
		}
		epochVal = v
	}

	tz := loadTZif(tzPath)

	var inst chronox.ResolvedInstant
	if hasEpoch {
		inst = chronox.ResolveEpoch(tz, epochVal)
	} else if hasRFC {
		ep, _, err := chronox.ParseRFC3339(rfcStr)
		if err != nil {
			runError(err.Error())
		}
		inst = chronox.ResolveEpoch(tz, ep)
	} else {
		y, m, d, hh, mm, ss, err := chronox.ParseLocalDateTime(localStr)
		if err != nil {
			runError(err.Error())
		}
		res, err := chronox.ResolveLocal(tz, y, m, d, hh, mm, ss, gapPol, foldPol)
		if err != nil {
			runError(err.Error())
		}
		inst = res
	}

	obj := jsonx.ObjectVal()
	obj.ObjSet("epoch", jsonx.IntVal(inst.Epoch))
	obj.ObjSet("rfc3339", jsonx.StringVal(chronox.FormatRFC3339(inst.Epoch, inst.OffsetSec, false)))
	obj.ObjSet("utc", jsonx.StringVal(chronox.FormatRFC3339(inst.Epoch, 0, true)))
	obj.ObjSet("offset_sec", jsonx.IntVal(int64(inst.OffsetSec)))
	obj.ObjSet("is_dst", jsonx.BoolVal(inst.IsDST))
	obj.ObjSet("abbr", jsonx.StringVal(inst.Abbr))
	obj.ObjSet("status", jsonx.StringVal(string(inst.Status)))
	writeJSONLine(obj)
}

func cmdCronNext(args []string) {
	var exprStr, tzPath, fromStr, nowMsStr, countStr string
	hasExpr, hasTZ, hasFrom, hasNowMs, hasCount := false, false, false, false, false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--expr":
			exprStr = nextFlagVal(args, &i, "--expr")
			hasExpr = true
		case hasPrefix(a, "--expr="):
			exprStr = a[len("--expr="):]
			hasExpr = true
		case a == "--tzfile":
			tzPath = nextFlagVal(args, &i, "--tzfile")
			hasTZ = true
		case hasPrefix(a, "--tzfile="):
			tzPath = a[len("--tzfile="):]
			hasTZ = true
		case a == "--from":
			fromStr = nextFlagVal(args, &i, "--from")
			hasFrom = true
		case hasPrefix(a, "--from="):
			fromStr = a[len("--from="):]
			hasFrom = true
		case a == "--now-ms":
			nowMsStr = nextFlagVal(args, &i, "--now-ms")
			hasNowMs = true
		case hasPrefix(a, "--now-ms="):
			nowMsStr = a[len("--now-ms="):]
			hasNowMs = true
		case a == "--count":
			countStr = nextFlagVal(args, &i, "--count")
			hasCount = true
		case hasPrefix(a, "--count="):
			countStr = a[len("--count="):]
			hasCount = true
		default:
			usageError("unknown flag or argument for cron-next: " + a)
		}
	}

	if !hasExpr || !hasTZ {
		usageError("cron-next requires --expr <5-FIELD> and --tzfile <PATH>")
	}
	if hasFrom && hasNowMs {
		usageError("--from and --now-ms are mutually exclusive")
	}

	count := 1
	if hasCount {
		v, ok := coreio.ParseInt64(countStr)
		if !ok || v < 1 || v > 1000 {
			usageError("--count must be an integer in [1..1000]")
		}
		count = int(v)
	}

	var nowMsVal int64
	if hasNowMs {
		v, ok := coreio.ParseInt64(nowMsStr)
		if !ok {
			usageError("invalid int64 for --now-ms: " + nowMsStr)
		}
		nowMsVal = v
	}

	tz := loadTZif(tzPath)
	spec, err := chronox.ParseCron(exprStr)
	if err != nil {
		runError(err.Error())
	}

	var fromEpoch int64
	if hasFrom {
		ep, _, ferr := chronox.ParseRFC3339(fromStr)
		if ferr != nil {
			runError(ferr.Error())
		}
		fromEpoch = ep
	} else if hasNowMs {
		fromEpoch = chronox.FloorDiv(nowMsVal, 1000)
	} else {
		// L2 OS wall clock via #20 logx (keeping Go time strictly confined to logx).
		nowMs := logx.SystemClock{}.NowUnixMilli()
		fromEpoch = chronox.FloorDiv(nowMs, 1000)
	}

	fires, err := chronox.CronNext(spec, tz, fromEpoch, count)
	if err != nil {
		runError(err.Error())
	}

	bw := coreio.NewBufWriter(os.Stdout)
	for _, f := range fires {
		_ = bw.WriteString(chronox.FormatRFC3339(f.Epoch, f.OffsetSec, false))
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (calendar, tz-info, convert, cron-next)")
	}
	switch args[0] {
	case "calendar":
		cmdCalendar(args[1:])
	case "tz-info":
		cmdTZInfo(args[1:])
	case "convert":
		cmdConvert(args[1:])
	case "cron-next":
		cmdCronNext(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
