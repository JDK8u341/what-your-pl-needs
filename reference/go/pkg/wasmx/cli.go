package wasmx

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

var _ = clispec.FlagSpec{}

// CLI executes the wasm1-vm command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: wasm1-vm <validate|run|wast-run> [FLAGS] <FILE>\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "validate":
		return cliValidate(rest, stdout, stderr)
	case "run":
		return cliRun(rest, stdout, stderr)
	case "wast-run":
		return cliWastRun(rest, stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "wasm1-vm: unknown subcommand: "+sub+"\n")
		return 2
	}
}

func cliValidate(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		_, _ = io.WriteString(stderr, "usage: wasm1-vm validate <FILE.wasm>\n")
		return 2
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		_, _ = io.WriteString(stderr, "wasm1-vm: "+err.Error()+"\n")
		return 1
	}
	mod, err := DecodeModule(data)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	if err := ValidateModule(mod); err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	_, _ = io.WriteString(stdout, "valid\n")
	return 0
}

func cliRun(args []string, stdout, stderr io.Writer) int {
	funcName := ""
	argsStr := ""
	hasArgs := false
	fuel := int64(0)
	enableFuel := false
	maxDepth := DefaultMaxDepth
	wasi := false
	file := ""

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--func":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "wasm1-vm: --func requires a value\n")
				return 2
			}
			i++
			funcName = args[i]
		case "--args":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "wasm1-vm: --args requires a value\n")
				return 2
			}
			i++
			argsStr = args[i]
			hasArgs = true
		case "--fuel":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "wasm1-vm: --fuel requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "wasm1-vm: invalid --fuel value\n")
				return 2
			}
			fuel = v
			enableFuel = true
		case "--max-depth":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "wasm1-vm: --max-depth requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "wasm1-vm: invalid --max-depth value\n")
				return 2
			}
			maxDepth = int(v)
		case "--wasi":
			wasi = true
		default:
			if strings.HasPrefix(a, "-") || file != "" {
				_, _ = io.WriteString(stderr, "wasm1-vm: unexpected argument: "+a+"\n")
				return 2
			}
			file = a
		}
	}

	if file == "" {
		_, _ = io.WriteString(stderr, "wasm1-vm: missing <FILE.wasm>\n")
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		_, _ = io.WriteString(stderr, "wasm1-vm: "+err.Error()+"\n")
		return 1
	}
	mod, err := DecodeModule(data)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	inst, err := Instantiate(mod, Config{
		FuelLimit:  fuel,
		EnableFuel: enableFuel,
		MaxDepth:   maxDepth,
		EnableWASI: wasi,
		Stdout:     stdout,
		Stderr:     stderr,
	})
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}

	if wasi && funcName == "" {
		code, err := inst.RunWASI()
		if err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 1
		}
		return code
	}

	if funcName == "" {
		funcName = "main"
	}
	ft, ok := inst.ExportFuncType(funcName)
	if !ok {
		_, _ = io.WriteString(stderr, "wasm1-vm: exported function not found: "+funcName+"\n")
		return 1
	}

	var callArgs []Value
	if hasArgs && strings.TrimSpace(argsStr) != "" {
		parts := strings.Split(argsStr, ",")
		if len(parts) != len(ft.Params) {
			_, _ = io.WriteString(stderr, "wasm1-vm: argument count mismatch\n")
			return 1
		}
		callArgs = make([]Value, len(parts))
		for i, p := range parts {
			v, perr := parseCLIArg(ft.Params[i], strings.TrimSpace(p))
			if perr != nil {
				_, _ = io.WriteString(stderr, "wasm1-vm: "+perr.Error()+"\n")
				return 1
			}
			callArgs[i] = v
		}
	} else if len(ft.Params) > 0 {
		_, _ = io.WriteString(stderr, "wasm1-vm: missing --args for function parameters\n")
		return 1
	}

	res, err := inst.Call(funcName, callArgs)
	if err != nil {
		var te *TrapError
		if errors.As(err, &te) && te.IsExit {
			return te.ExitCode
		}
		_, _ = io.WriteString(stderr, "trap: "+err.Error()+"\n")
		return 1
	}

	items := make([]*jsonx.Value, len(res))
	for i, rv := range res {
		items[i] = valueToJSON(rv)
	}
	obj := jsonx.ObjectVal()
	obj.ObjSet("results", jsonx.ArrayVal(items))
	enc, _ := jsonx.EncodeCompact(obj)
	_, _ = stdout.Write(append(enc, '\n'))
	return 0
}

func parseCLIArg(vt ValType, raw string) (Value, error) {
	switch vt {
	case ValI32:
		if v, err := strconv.ParseInt(raw, 0, 32); err == nil {
			return I32Val(int32(v)), nil
		}
		v, err := strconv.ParseUint(raw, 0, 32)
		if err != nil {
			return Value{}, err
		}
		return I32Val(int32(uint32(v))), nil
	case ValI64:
		if v, err := strconv.ParseInt(raw, 0, 64); err == nil {
			return I64Val(v), nil
		}
		v, err := strconv.ParseUint(raw, 0, 64)
		if err != nil {
			return Value{}, err
		}
		return I64Val(int64(v)), nil
	case ValF32:
		f, err := strconv.ParseFloat(raw, 32)
		if err != nil {
			return Value{}, err
		}
		return F32Val(float32(f)), nil
	case ValF64:
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return Value{}, err
		}
		return F64Val(f), nil
	default:
		return Value{}, errors.New("unknown type")
	}
}

func valueToJSON(v Value) *jsonx.Value {
	switch v.Type {
	case ValI32:
		return jsonx.IntVal(int64(v.AsI32()))
	case ValI64:
		return jsonx.IntVal(v.AsI64())
	case ValF32:
		f := float64(v.AsF32())
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return jsonx.StringVal(strconv.FormatFloat(f, 'g', -1, 32))
		}
		return jsonx.FloatVal(f)
	case ValF64:
		f := v.AsF64()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return jsonx.StringVal(strconv.FormatFloat(f, 'g', -1, 64))
		}
		return jsonx.FloatVal(f)
	default:
		return jsonx.Null()
	}
}

func cliWastRun(args []string, stdout, stderr io.Writer) int {
	manifestPath := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--manifest" && i+1 < len(args) {
			i++
			manifestPath = args[i]
		} else {
			_, _ = io.WriteString(stderr, "usage: wasm1-vm wast-run --manifest <TEST.json>\n")
			return 2
		}
	}
	if manifestPath == "" {
		_, _ = io.WriteString(stderr, "wasm1-vm: --manifest is required\n")
		return 2
	}

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "wasm1-vm: "+err.Error()+"\n")
		return 1
	}
	root, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || root.Kind != jsonx.KindObject {
		_, _ = io.WriteString(stderr, "wasm1-vm: invalid manifest JSON\n")
		return 1
	}
	cmdsVal, ok := root.ObjGet("commands")
	if !ok || cmdsVal.Kind != jsonx.KindArray {
		_, _ = io.WriteString(stderr, "wasm1-vm: manifest missing commands array\n")
		return 1
	}

	baseDir := filepath.Dir(manifestPath)
	named := mapx.NewStringMap[*Instance]()
	var current *Instance
	passed := 0
	failed := 0

	for _, cmd := range cmdsVal.Arr {
		if cmd.Kind != jsonx.KindObject {
			failed++
			continue
		}
		typV, _ := cmd.ObjGet("type")
		typ := typV.Str
		switch typ {
		case "module":
			fnV, _ := cmd.ObjGet("filename")
			wasmPath := filepath.Join(baseDir, fnV.Str)
			data, rerr := os.ReadFile(wasmPath)
			if rerr != nil {
				failed++
				continue
			}
			mod, derr := DecodeModule(data)
			if derr != nil {
				failed++
				continue
			}
			inst, ierr := Instantiate(mod, Config{MaxDepth: DefaultMaxDepth, EnableWASI: true})
			if ierr != nil {
				failed++
				continue
			}
			current = inst
			if nameV, ok := cmd.ObjGet("name"); ok && nameV.Kind == jsonx.KindString && nameV.Str != "" {
				named.Put(nameV.Str, inst)
			}
			passed++

		case "action":
			actV, _ := cmd.ObjGet("action")
			_, aerr := execWastAction(actV, current, named)
			if aerr != nil {
				failed++
			} else {
				passed++
			}

		case "assert_return":
			actV, _ := cmd.ObjGet("action")
			expV, _ := cmd.ObjGet("expected")
			got, aerr := execWastAction(actV, current, named)
			if aerr != nil || !matchWastExpected(got, expV) {
				failed++
			} else {
				passed++
			}

		case "assert_trap", "assert_exhaustion":
			actV, ok := cmd.ObjGet("action")
			if ok {
				_, aerr := execWastAction(actV, current, named)
				var trap *TrapError
				isRuntimeTrap := errors.As(aerr, &trap) && !trap.IsExit
				exhausted := isRuntimeTrap && trap.Message == "call stack exhausted"
				if isRuntimeTrap && (typ == "assert_exhaustion") == exhausted {
					passed++
				} else {
					failed++
				}
			} else {
				failed++
			}

		case "assert_malformed":
			fnV, _ := cmd.ObjGet("filename")
			data, rerr := os.ReadFile(filepath.Join(baseDir, fnV.Str))
			if rerr != nil {
				failed++
				continue
			}
			_, derr := DecodeModule(data)
			if derr != nil {
				passed++
			} else {
				failed++
			}

		case "assert_invalid":
			fnV, _ := cmd.ObjGet("filename")
			data, rerr := os.ReadFile(filepath.Join(baseDir, fnV.Str))
			if rerr != nil {
				failed++
				continue
			}
			mod, derr := DecodeModule(data)
			if derr != nil {
				passed++
				continue
			}
			if verr := ValidateModule(mod); verr != nil {
				passed++
			} else {
				failed++
			}

		case "assert_uninstantiable", "assert_unlinkable":
			fnV, _ := cmd.ObjGet("filename")
			data, rerr := os.ReadFile(filepath.Join(baseDir, fnV.Str))
			if rerr != nil {
				failed++
				continue
			}
			mod, derr := DecodeModule(data)
			if derr != nil {
				failed++
				continue
			}
			_, ierr := Instantiate(mod, Config{MaxDepth: DefaultMaxDepth})
			if ierr != nil {
				passed++
			} else {
				failed++
			}

		default:
			// Ignore unsupported directives cleanly or mark passed if register.
		}
	}

	out := jsonx.ObjectVal()
	out.ObjSet("passed", jsonx.IntVal(int64(passed)))
	out.ObjSet("failed", jsonx.IntVal(int64(failed)))
	enc, _ := jsonx.EncodeCompact(out)
	_, _ = stdout.Write(append(enc, '\n'))
	if failed > 0 {
		return 1
	}
	return 0
}

func execWastAction(act *jsonx.Value, current *Instance, named *mapx.Map[string, *Instance]) ([]Value, error) {
	if act == nil || act.Kind != jsonx.KindObject {
		return nil, errors.New("missing action")
	}
	inst := current
	if modV, ok := act.ObjGet("module"); ok && modV.Kind == jsonx.KindString && modV.Str != "" {
		found, fok := named.Get(modV.Str)
		if !fok {
			return nil, errors.New("unknown module: " + modV.Str)
		}
		inst = found
	}
	if inst == nil {
		return nil, errors.New("no active module")
	}
	typV, _ := act.ObjGet("type")
	switch typV.Str {
	case "invoke":
		fldV, _ := act.ObjGet("field")
		var args []Value
		if argsV, ok := act.ObjGet("args"); ok && argsV.Kind == jsonx.KindArray {
			for _, av := range argsV.Arr {
				v, err := parseWastValue(av)
				if err != nil {
					return nil, err
				}
				args = append(args, v)
			}
		}
		return inst.Call(fldV.Str, args)
	case "get":
		fldV, _ := act.ObjGet("field")
		ex, ok := inst.exports.Get(fldV.Str)
		if !ok || ex.kind != KindGlobal {
			return nil, errors.New("unknown global export")
		}
		return []Value{inst.globals[ex.index]}, nil
	default:
		return nil, errors.New("unsupported action type")
	}
}

func parseWastValue(v *jsonx.Value) (Value, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Value{}, errors.New("invalid wast value")
	}
	tv, _ := v.ObjGet("type")
	vv, _ := v.ObjGet("value")
	raw := vv.Str
	switch tv.Str {
	case "i32":
		if u, err := strconv.ParseUint(raw, 10, 32); err == nil {
			return I32Val(int32(uint32(u))), nil
		}
		s, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return Value{}, err
		}
		return I32Val(int32(s)), nil
	case "i64":
		if u, err := strconv.ParseUint(raw, 10, 64); err == nil {
			return I64Val(int64(u)), nil
		}
		s, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return Value{}, err
		}
		return I64Val(s), nil
	case "f32":
		if u, err := strconv.ParseUint(raw, 10, 32); err == nil && !strings.ContainsAny(raw, ".eE") {
			return Value{Type: ValF32, Bits: u}, nil
		}
		f, err := strconv.ParseFloat(raw, 32)
		if err != nil {
			return Value{}, err
		}
		return F32Val(float32(f)), nil
	case "f64":
		if u, err := strconv.ParseUint(raw, 10, 64); err == nil && !strings.ContainsAny(raw, ".eE") {
			return Value{Type: ValF64, Bits: u}, nil
		}
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return Value{}, err
		}
		return F64Val(f), nil
	default:
		return Value{}, errors.New("unknown wast value type: " + tv.Str)
	}
}

func matchWastExpected(got []Value, exp *jsonx.Value) bool {
	if exp == nil || exp.Kind != jsonx.KindArray {
		return len(got) == 0
	}
	if len(got) != len(exp.Arr) {
		return false
	}
	for i, ev := range exp.Arr {
		tv, _ := ev.ObjGet("type")
		vv, _ := ev.ObjGet("value")
		g := got[i]
		if g.Type.String() != tv.Str {
			return false
		}
		if vv.Str == "nan:canonical" {
			if g.Type == ValF32 {
				b := uint32(g.Bits)
				if b != 0x7FC00000 && b != 0xFFC00000 {
					return false
				}
				continue
			}
			if g.Type == ValF64 {
				if g.Bits != 0x7FF8000000000000 && g.Bits != 0xFFF8000000000000 {
					return false
				}
				continue
			}
		}
		if vv.Str == "nan:arithmetic" {
			if g.Type == ValF32 && math.IsNaN(float64(g.AsF32())) {
				continue
			}
			if g.Type == ValF64 && math.IsNaN(g.AsF64()) {
				continue
			}
			return false
		}
		want, err := parseWastValue(ev)
		if err != nil {
			return false
		}
		if g.Bits != want.Bits {
			return false
		}
	}
	return true
}
