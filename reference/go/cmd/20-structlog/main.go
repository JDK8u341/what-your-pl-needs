package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("structlog: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("structlog: " + msg + "\n"))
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

func parseHexByte(hi, lo byte) (byte, bool) {
	h, ok1 := hexDigit(hi)
	l, ok2 := hexDigit(lo)
	if !ok1 || !ok2 {
		return 0, false
	}
	return (h << 4) | l, true
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func parseHexUint64(s string) (uint64, bool) {
	if len(s) == 0 || len(s) > 16 {
		return 0, false
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		d, ok := hexDigit(s[i])
		if !ok {
			return 0, false
		}
		v = (v << 4) | uint64(d)
	}
	return v, true
}

func parseNowMs(val string) int64 {
	v, ok := coreio.ParseInt64(val)
	if !ok || v < 0 || v > logx.MaxUUIDv7Ms {
		usageError("invalid --now-ms (must be in 0..281474976710655): " + val)
	}
	return v
}

func buildClockAndEntropy(hasNow bool, nowMs, stepMs int64, hasSeed bool, seedVal uint64, env *envx.Overlay) (logx.Clock, logx.Entropy) {
	if !hasNow {
		if ev, ok := env.Lookup("WYPN_NOW_MS"); ok && len(ev) > 0 {
			nowMs = parseNowMs(ev)
			hasNow = true
		}
	}
	var clk logx.Clock
	if hasNow {
		clk = &logx.FixedClock{NowMs: nowMs, StepMs: stepMs}
	} else {
		clk = logx.SystemClock{}
	}

	if !hasSeed {
		if ev, ok := env.Lookup("WYPN_RNG_SEED"); ok && len(ev) > 0 {
			v, ok := parseHexUint64(ev)
			if !ok {
				usageError("invalid WYPN_RNG_SEED hex: " + ev)
			}
			seedVal = v
			hasSeed = true
		}
	}
	var ent logx.Entropy
	if hasSeed {
		ent = logx.NewSplitMix64(seedVal)
	} else {
		ent = logx.SystemEntropy{}
	}
	return clk, ent
}

func cmdUUIDv7(args []string, env *envx.Overlay) {
	count := uint64(1)
	hasNow := false
	nowMs := int64(0)
	stepMs := int64(0)
	hasSeed := false
	seedVal := uint64(0)
	hasRandHex := false
	var randHexBytes [10]byte

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--count" || hasPrefix(arg, "--count="):
			var val string
			if arg == "--count" {
				if i+1 >= len(args) {
					usageError("missing value for --count")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--count="):]
			}
			v, ok := coreio.ParseUint64(val)
			if !ok || v == 0 {
				usageError("invalid positive integer for --count: " + val)
			}
			count = v
		case arg == "--now-ms" || hasPrefix(arg, "--now-ms="):
			var val string
			if arg == "--now-ms" {
				if i+1 >= len(args) {
					usageError("missing value for --now-ms")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--now-ms="):]
			}
			nowMs = parseNowMs(val)
			hasNow = true
		case arg == "--step-ms" || hasPrefix(arg, "--step-ms="):
			var val string
			if arg == "--step-ms" {
				if i+1 >= len(args) {
					usageError("missing value for --step-ms")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--step-ms="):]
			}
			v, ok := coreio.ParseInt64(val)
			if !ok {
				usageError("invalid integer for --step-ms: " + val)
			}
			stepMs = v
		case arg == "--seed" || hasPrefix(arg, "--seed="):
			var val string
			if arg == "--seed" {
				if i+1 >= len(args) {
					usageError("missing value for --seed")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--seed="):]
			}
			v, ok := parseHexUint64(val)
			if !ok {
				usageError("invalid hex for --seed: " + val)
			}
			seedVal = v
			hasSeed = true
		case arg == "--rand-hex" || hasPrefix(arg, "--rand-hex="):
			var val string
			if arg == "--rand-hex" {
				if i+1 >= len(args) {
					usageError("missing value for --rand-hex")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--rand-hex="):]
			}
			if len(val) != 20 {
				usageError("--rand-hex must be exactly 20 hex chars")
			}
			for k := 0; k < 10; k++ {
				b, ok := parseHexByte(val[2*k], val[2*k+1])
				if !ok {
					usageError("invalid hex in --rand-hex: " + val)
				}
				randHexBytes[k] = b
			}
			hasRandHex = true
		default:
			usageError("unexpected argument for uuidv7: " + arg)
		}
	}

	if hasRandHex && count > 1 {
		usageError("--rand-hex cannot be used with --count > 1")
	}

	clk, ent := buildClockAndEntropy(hasNow, nowMs, stepMs, hasSeed, seedVal, env)
	bw := coreio.NewBufWriter(os.Stdout)

	if hasRandHex {
		ms := uint64(clk.NowUnixMilli())
		u := logx.FormatUUIDv7Direct(ms, randHexBytes)
		_ = bw.WriteString(u)
		_ = bw.WriteByte('\n')
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}
		return
	}

	gen := logx.NewUUIDv7Generator(clk, ent)
	for i := uint64(0); i < count; i++ {
		u, _, err := gen.Next()
		if err != nil {
			runError(err.Error())
		}
		if err := bw.WriteString(u); err != nil {
			runError(err.Error())
		}
		if err := bw.WriteByte('\n'); err != nil {
			runError(err.Error())
		}
		clk.Step()
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func splitComma(s string) []string {
	if len(s) == 0 {
		return nil
	}
	var out []string
	pos := 0
	for {
		rel := coreio.IndexByteString(s[pos:], ',')
		if rel < 0 {
			out = append(out, s[pos:])
			break
		}
		out = append(out, s[pos:pos+rel])
		pos += rel + 1
	}
	return out
}

func cmdLog(args []string, env *envx.Overlay) {
	configPath := ""
	hasCLIFilter := false
	cliFilter := ""
	var cliRedact []string
	outPath := ""
	hasCLIMaxBytes := false
	cliMaxBytes := int64(0)
	hasCLIMaxBackups := false
	cliMaxBackups := 3
	hasNow := false
	nowMs := int64(0)
	stepMs := int64(0)
	hasSeed := false
	seedVal := uint64(0)
	hasInput := false
	inputPath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--config" || hasPrefix(arg, "--config="):
				if arg == "--config" {
					if i+1 >= len(args) {
						usageError("missing value for --config")
					}
					i++
					configPath = args[i]
				} else {
					configPath = arg[len("--config="):]
				}
			case arg == "--filter" || hasPrefix(arg, "--filter="):
				if arg == "--filter" {
					if i+1 >= len(args) {
						usageError("missing value for --filter")
					}
					i++
					cliFilter = args[i]
				} else {
					cliFilter = arg[len("--filter="):]
				}
				hasCLIFilter = true
			case arg == "--redact" || hasPrefix(arg, "--redact="):
				var val string
				if arg == "--redact" {
					if i+1 >= len(args) {
						usageError("missing value for --redact")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--redact="):]
				}
				cliRedact = append(cliRedact, splitComma(val)...)
			case arg == "--out" || hasPrefix(arg, "--out="):
				if arg == "--out" {
					if i+1 >= len(args) {
						usageError("missing value for --out")
					}
					i++
					outPath = args[i]
				} else {
					outPath = arg[len("--out="):]
				}
			case arg == "--max-bytes" || hasPrefix(arg, "--max-bytes="):
				var val string
				if arg == "--max-bytes" {
					if i+1 >= len(args) {
						usageError("missing value for --max-bytes")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-bytes="):]
				}
				v, ok := coreio.ParseInt64(val)
				if !ok || v < 0 {
					usageError("invalid non-negative --max-bytes: " + val)
				}
				cliMaxBytes = v
				hasCLIMaxBytes = true
			case arg == "--max-backups" || hasPrefix(arg, "--max-backups="):
				var val string
				if arg == "--max-backups" {
					if i+1 >= len(args) {
						usageError("missing value for --max-backups")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-backups="):]
				}
				v, ok := coreio.ParseInt64(val)
				if !ok || v < 0 || v > 10000 {
					usageError("invalid non-negative --max-backups: " + val)
				}
				cliMaxBackups = int(v)
				hasCLIMaxBackups = true
			case arg == "--now-ms" || hasPrefix(arg, "--now-ms="):
				var val string
				if arg == "--now-ms" {
					if i+1 >= len(args) {
						usageError("missing value for --now-ms")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--now-ms="):]
				}
				nowMs = parseNowMs(val)
				hasNow = true
			case arg == "--step-ms" || hasPrefix(arg, "--step-ms="):
				var val string
				if arg == "--step-ms" {
					if i+1 >= len(args) {
						usageError("missing value for --step-ms")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--step-ms="):]
				}
				v, ok := coreio.ParseInt64(val)
				if !ok {
					usageError("invalid integer for --step-ms: " + val)
				}
				stepMs = v
			case arg == "--seed" || hasPrefix(arg, "--seed="):
				var val string
				if arg == "--seed" {
					if i+1 >= len(args) {
						usageError("missing value for --seed")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--seed="):]
				}
				v, ok := parseHexUint64(val)
				if !ok {
					usageError("invalid hex for --seed: " + val)
				}
				seedVal = v
				hasSeed = true
			default:
				usageError("unknown flag for log: " + arg)
			}
			continue
		}
		if hasInput {
			usageError("unexpected extra positional argument: " + arg)
		}
		hasInput = true
		inputPath = arg
	}

	// Load optional TOML config.
	cfgFilter := ""
	hasCfgFilter := false
	var redactKeys []string
	maxBytes := int64(0)
	maxBackups := 3

	if configPath != "" {
		cf, err := os.Open(configPath)
		if err != nil {
			runError("config " + configPath + ": " + err.Error())
		}
		cfgBytes, rerr := coreio.NewBufReader(cf).ReadAllBounded(16 << 20)
		_ = cf.Close()
		if rerr != nil {
			runError("config " + configPath + ": " + rerr.Error())
		}
		tbl, perr := tomlx.Parse(cfgBytes)
		if perr != nil {
			runError("config " + configPath + ": " + perr.Error())
		}
		if fv, ok := tbl.Entries.Get("filter"); ok {
			if fv.Kind != tomlx.KindString {
				runError("config filter must be a string")
			}
			cfgFilter = fv.Str
			hasCfgFilter = true
		}
		if rv, ok := tbl.Entries.Get("redact"); ok {
			if rv.Kind != tomlx.KindArray {
				runError("config redact must be an array of strings")
			}
			for _, elem := range rv.Arr {
				if elem.Kind != tomlx.KindString {
					runError("config redact entries must be strings")
				}
				redactKeys = append(redactKeys, elem.Str)
			}
		}
		if mbv, ok := tbl.Entries.Get("max_bytes"); ok {
			if mbv.Kind != tomlx.KindInt || mbv.Int < 0 {
				runError("config max_bytes must be a non-negative integer")
			}
			maxBytes = mbv.Int
		}
		if mkbv, ok := tbl.Entries.Get("max_backups"); ok {
			if mkbv.Kind != tomlx.KindInt || mkbv.Int < 0 {
				runError("config max_backups must be a non-negative integer")
			}
			maxBackups = int(mkbv.Int)
		}
	}

	if hasCLIMaxBytes {
		maxBytes = cliMaxBytes
	}
	if hasCLIMaxBackups {
		maxBackups = cliMaxBackups
	}
	redactKeys = append(redactKeys, cliRedact...)
	redactor := logx.NewRedactor(redactKeys)

	// Filter precedence: --filter CLI > WYPN_LOG env > config.toml > "info".
	filterSpec := "info"
	if hasCfgFilter {
		filterSpec = cfgFilter
	}
	if ev, ok := env.Lookup("WYPN_LOG"); ok && len(ev) > 0 {
		filterSpec = ev
	}
	if hasCLIFilter {
		filterSpec = cliFilter
	}
	filter, err := logx.ParseFilter(filterSpec)
	if err != nil {
		usageError(err.Error())
	}

	clk, ent := buildClockAndEntropy(hasNow, nowMs, stepMs, hasSeed, seedVal, env)
	gen := logx.NewUUIDv7Generator(clk, ent)

	var inFile *os.File
	if !hasInput || inputPath == "-" {
		inFile = os.Stdin
	} else {
		f, err := os.Open(inputPath)
		if err != nil {
			runError(inputPath + ": " + err.Error())
		}
		defer f.Close()
		inFile = f
	}

	var sink *logx.RotatingFileSink
	var stdoutBW *coreio.BufWriter
	if outPath != "" {
		s, err := logx.NewRotatingFileSink(outPath, maxBytes, maxBackups)
		if err != nil {
			runError("out " + outPath + ": " + err.Error())
		}
		sink = s
		defer sink.Close()
	} else {
		stdoutBW = coreio.NewBufWriter(os.Stdout)
	}

	br := coreio.NewBufReader(inFile)
	var lineBuf []byte
	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError("read error: " + err.Error())
		}
		lineBuf = raw
		trimmed := coreio.TrimASCIIWhitespace(string(raw))
		if len(trimmed) == 0 {
			continue
		}
		evVal, err := jsonx.Parse([]byte(trimmed), 256)
		if err != nil || evVal.Kind != jsonx.KindObject {
			runError("invalid JSONL event object")
		}
		lvlV, ok1 := evVal.ObjGet("level")
		tgtV, ok2 := evVal.ObjGet("target")
		msgV, ok3 := evVal.ObjGet("msg")
		if !ok1 || lvlV.Kind != jsonx.KindString || !ok2 || tgtV.Kind != jsonx.KindString || !ok3 || msgV.Kind != jsonx.KindString {
			runError("event missing required string keys level/target/msg")
		}
		lvl, okL := logx.ParseLevel(lvlV.Str, false)
		if !okL {
			runError("unknown event level: " + lvlV.Str)
		}
		var fieldsVal *jsonx.Value
		if fv, hasF := evVal.ObjGet("fields"); hasF {
			if fv.Kind != jsonx.KindObject {
				runError("event 'fields' must be a JSON object")
			}
			fieldsVal = fv
		} else {
			fieldsVal = jsonx.ObjectVal()
		}

		if !filter.Enabled(tgtV.Str, lvl) {
			continue
		}

		uuid, tsMs, err := gen.Next()
		if err != nil {
			runError(err.Error())
		}
		clk.Step()

		outObj := jsonx.ObjectVal()
		outObj.ObjSet("id", jsonx.StringVal(uuid))
		outObj.ObjSet("ts_ms", jsonx.IntVal(tsMs))
		outObj.ObjSet("ts", jsonx.StringVal(logx.FormatUTCISO8601(tsMs)))
		outObj.ObjSet("level", jsonx.StringVal(lvl.String()))
		outObj.ObjSet("target", jsonx.StringVal(tgtV.Str))
		outObj.ObjSet("msg", jsonx.StringVal(msgV.Str))
		outObj.ObjSet("fields", redactor.RedactValue(fieldsVal))

		encoded, err := jsonx.EncodeCompact(outObj)
		if err != nil {
			runError(err.Error())
		}
		encoded = append(encoded, '\n')
		if sink != nil {
			if err := sink.WriteLine(encoded); err != nil {
				runError(err.Error())
			}
		} else {
			if err := stdoutBW.WriteBytes(encoded); err != nil {
				runError(err.Error())
			}
		}
	}

	if sink != nil {
		if err := sink.Close(); err != nil {
			runError(err.Error())
		}
	} else if err := stdoutBW.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (uuidv7 or log)")
	}
	env := envx.OverlayEnv(os.Environ(), nil)
	switch args[0] {
	case "uuidv7":
		cmdUUIDv7(args[1:], env)
	case "log":
		cmdLog(args[1:], env)
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
