package clispec

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// FlagSpec describes one declarative CLI flag.
type FlagSpec struct {
	Name        string
	Short       byte // 0 if absent
	Type        string
	Enum        []string
	HasDefault  bool
	Default     *jsonx.Value
	Required    bool
	Repeatable  bool
	Env         string
	Description string
}

// PositionalSpec describes one declarative positional argument.
type PositionalSpec struct {
	Name        string
	Type        string
	Enum        []string
	Required    bool
	HasDefault  bool
	Default     *jsonx.Value
	Variadic    bool
	Description string
}

// CommandSpec describes a command and its nested subcommands.
type CommandSpec struct {
	Name        string
	Description string
	Flags       []FlagSpec
	Positionals []PositionalSpec
	Subcommands []*CommandSpec
}

// ParseError represents one accumulated validation error.
type ParseError struct {
	Code    string
	Target  string
	Message string
}

// ParseOutcome holds either help output, structured errors, or typed parsed bindings.
type ParseOutcome struct {
	HelpRequested bool
	HelpText      string
	OK            bool
	Command       []string
	Flags         *mapx.Map[string, *jsonx.Value]
	Sources       *mapx.Map[string, string]
	Positionals   *mapx.Map[string, *jsonx.Value]
	Errors        []ParseError
}

func isValidType(t string) bool {
	return t == "bool" || t == "int" || t == "float" || t == "string" || t == "enum"
}

func isShortChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

// ParseCommandSpecJSON parses a SPEC.json value tree into a validated CommandSpec.
func ParseCommandSpecJSON(v *jsonx.Value) (*CommandSpec, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("clispec: command schema must be a JSON object")
	}
	nameVal, ok := v.ObjGet("name")
	if !ok || nameVal.Kind != jsonx.KindString || len(nameVal.Str) == 0 {
		return nil, errors.New("clispec: command schema requires non-empty string 'name'")
	}
	spec := &CommandSpec{Name: nameVal.Str}

	if d, ok := v.ObjGet("description"); ok {
		if d.Kind != jsonx.KindString {
			return nil, errors.New("clispec: 'description' must be a string")
		}
		spec.Description = d.Str
	}

	if fv, ok := v.ObjGet("flags"); ok {
		if fv.Kind != jsonx.KindArray {
			return nil, errors.New("clispec: 'flags' must be an array")
		}
		seenNames := mapx.NewStringMap[bool]()
		seenShorts := mapx.NewStringMap[bool]()
		for _, item := range fv.Arr {
			fs, err := parseFlagSpec(item)
			if err != nil {
				return nil, err
			}
			if seenNames.Has(fs.Name) {
				return nil, errors.New("clispec: duplicate flag name: " + fs.Name)
			}
			seenNames.Put(fs.Name, true)
			if fs.Short != 0 {
				sk := string(fs.Short)
				if seenShorts.Has(sk) {
					return nil, errors.New("clispec: duplicate short flag: -" + sk)
				}
				seenShorts.Put(sk, true)
			}
			spec.Flags = append(spec.Flags, fs)
		}
	}

	if pv, ok := v.ObjGet("positionals"); ok {
		if pv.Kind != jsonx.KindArray {
			return nil, errors.New("clispec: 'positionals' must be an array")
		}
		seenPos := mapx.NewStringMap[bool]()
		for idx, item := range pv.Arr {
			ps, err := parsePositionalSpec(item)
			if err != nil {
				return nil, err
			}
			if seenPos.Has(ps.Name) {
				return nil, errors.New("clispec: duplicate positional name: " + ps.Name)
			}
			seenPos.Put(ps.Name, true)
			if ps.Variadic && idx != len(pv.Arr)-1 {
				return nil, errors.New("clispec: variadic positional must be last: " + ps.Name)
			}
			spec.Positionals = append(spec.Positionals, ps)
		}
	}

	if sv, ok := v.ObjGet("subcommands"); ok {
		if sv.Kind != jsonx.KindArray {
			return nil, errors.New("clispec: 'subcommands' must be an array")
		}
		seenSub := mapx.NewStringMap[bool]()
		for _, item := range sv.Arr {
			sub, err := ParseCommandSpecJSON(item)
			if err != nil {
				return nil, err
			}
			if seenSub.Has(sub.Name) {
				return nil, errors.New("clispec: duplicate subcommand: " + sub.Name)
			}
			seenSub.Put(sub.Name, true)
			spec.Subcommands = append(spec.Subcommands, sub)
		}
	}

	return spec, nil
}

func parseEnumList(v *jsonx.Value) ([]string, error) {
	if v == nil || v.Kind != jsonx.KindArray || len(v.Arr) == 0 {
		return nil, errors.New("clispec: enum type requires non-empty string array 'enum'")
	}
	out := make([]string, len(v.Arr))
	for i, item := range v.Arr {
		if item.Kind != jsonx.KindString {
			return nil, errors.New("clispec: enum entries must be strings")
		}
		out[i] = item.Str
	}
	return out, nil
}

func parseFlagSpec(v *jsonx.Value) (FlagSpec, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return FlagSpec{}, errors.New("clispec: flag entry must be an object")
	}
	nv, ok := v.ObjGet("name")
	if !ok || nv.Kind != jsonx.KindString || len(nv.Str) == 0 {
		return FlagSpec{}, errors.New("clispec: flag requires non-empty string 'name'")
	}
	tv, ok := v.ObjGet("type")
	if !ok || tv.Kind != jsonx.KindString || !isValidType(tv.Str) {
		return FlagSpec{}, errors.New("clispec: flag requires valid 'type'")
	}
	fs := FlagSpec{Name: nv.Str, Type: tv.Str}

	if sv, ok := v.ObjGet("short"); ok && sv.Kind != jsonx.KindNull {
		if sv.Kind != jsonx.KindString || len(sv.Str) != 1 || !isShortChar(sv.Str[0]) {
			return FlagSpec{}, errors.New("clispec: flag 'short' must be a single ASCII alphanumeric char")
		}
		fs.Short = sv.Str[0]
	}
	if fs.Type == "enum" {
		ev, _ := v.ObjGet("enum")
		list, err := parseEnumList(ev)
		if err != nil {
			return FlagSpec{}, err
		}
		fs.Enum = list
	}
	if dv, ok := v.ObjGet("default"); ok {
		fs.HasDefault = true
		fs.Default = dv
	}
	if rv, ok := v.ObjGet("required"); ok {
		if rv.Kind != jsonx.KindBool {
			return FlagSpec{}, errors.New("clispec: flag 'required' must be bool")
		}
		fs.Required = rv.Bool
	}
	if rpv, ok := v.ObjGet("repeatable"); ok {
		if rpv.Kind != jsonx.KindBool {
			return FlagSpec{}, errors.New("clispec: flag 'repeatable' must be bool")
		}
		fs.Repeatable = rpv.Bool
	}
	if envv, ok := v.ObjGet("env"); ok && envv.Kind != jsonx.KindNull {
		if envv.Kind != jsonx.KindString {
			return FlagSpec{}, errors.New("clispec: flag 'env' must be string")
		}
		fs.Env = envv.Str
	}
	if desc, ok := v.ObjGet("description"); ok && desc.Kind != jsonx.KindNull {
		if desc.Kind != jsonx.KindString {
			return FlagSpec{}, errors.New("clispec: flag 'description' must be string")
		}
		fs.Description = desc.Str
	}
	return fs, nil
}

func parsePositionalSpec(v *jsonx.Value) (PositionalSpec, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return PositionalSpec{}, errors.New("clispec: positional entry must be an object")
	}
	nv, ok := v.ObjGet("name")
	if !ok || nv.Kind != jsonx.KindString || len(nv.Str) == 0 {
		return PositionalSpec{}, errors.New("clispec: positional requires non-empty string 'name'")
	}
	ps := PositionalSpec{Name: nv.Str, Type: "string"}

	if tv, ok := v.ObjGet("type"); ok && tv.Kind != jsonx.KindNull {
		if tv.Kind != jsonx.KindString || !isValidType(tv.Str) {
			return PositionalSpec{}, errors.New("clispec: positional has invalid 'type'")
		}
		ps.Type = tv.Str
	}
	if ps.Type == "enum" {
		ev, _ := v.ObjGet("enum")
		list, err := parseEnumList(ev)
		if err != nil {
			return PositionalSpec{}, err
		}
		ps.Enum = list
	}
	if rv, ok := v.ObjGet("required"); ok {
		if rv.Kind != jsonx.KindBool {
			return PositionalSpec{}, errors.New("clispec: positional 'required' must be bool")
		}
		ps.Required = rv.Bool
	}
	if dv, ok := v.ObjGet("default"); ok {
		ps.HasDefault = true
		ps.Default = dv
	}
	if vv, ok := v.ObjGet("variadic"); ok {
		if vv.Kind != jsonx.KindBool {
			return PositionalSpec{}, errors.New("clispec: positional 'variadic' must be bool")
		}
		ps.Variadic = vv.Bool
	}
	if desc, ok := v.ObjGet("description"); ok && desc.Kind != jsonx.KindNull {
		if desc.Kind != jsonx.KindString {
			return PositionalSpec{}, errors.New("clispec: positional 'description' must be string")
		}
		ps.Description = desc.Str
	}
	return ps, nil
}

type flagTable struct {
	ordered []FlagSpec
	byName  *mapx.Map[string, int]
	byShort *mapx.Map[string, int]
}

func newFlagTable(flags []FlagSpec) *flagTable {
	ft := &flagTable{
		byName:  mapx.NewStringMap[int](),
		byShort: mapx.NewStringMap[int](),
	}
	ft.merge(flags)
	return ft
}

func (ft *flagTable) merge(flags []FlagSpec) {
	for _, f := range flags {
		if oldIdx, exists := ft.byName.Get(f.Name); exists {
			// Child flag shadows parent flag of same long name.
			oldShort := ft.ordered[oldIdx].Short
			if oldShort != 0 && oldShort != f.Short {
				if mapped, ok := ft.byShort.Get(string(oldShort)); ok && mapped == oldIdx {
					ft.byShort.Delete(string(oldShort))
				}
			}
			ft.ordered[oldIdx] = f
			if f.Short != 0 {
				ft.byShort.Put(string(f.Short), oldIdx)
			}
		} else {
			idx := len(ft.ordered)
			ft.ordered = append(ft.ordered, f)
			ft.byName.Put(f.Name, idx)
			if f.Short != 0 {
				ft.byShort.Put(string(f.Short), idx)
			}
		}
	}
}

func (ft *flagTable) getLong(name string) (*FlagSpec, bool) {
	idx, ok := ft.byName.Get(name)
	if !ok {
		return nil, false
	}
	return &ft.ordered[idx], true
}

func (ft *flagTable) getShort(c byte) (*FlagSpec, bool) {
	idx, ok := ft.byShort.Get(string(c))
	if !ok {
		return nil, false
	}
	return &ft.ordered[idx], true
}

func findSubcommand(cmd *CommandSpec, name string) *CommandSpec {
	for _, sub := range cmd.Subcommands {
		if sub.Name == name {
			return sub
		}
	}
	return nil
}

// ResolveSubcommandPath resolves a space-separated subcommand path (e.g. "remote add")
// returning the command path slice, active CommandSpec, and inherited visible flags.
func ResolveSubcommandPath(root *CommandSpec, subPath string) ([]string, *CommandSpec, []FlagSpec, error) {
	cmdPath := []string{root.Name}
	active := root
	ft := newFlagTable(root.Flags)

	// Split subPath on ASCII spaces/tabs.
	pos := 0
	for pos < len(subPath) {
		for pos < len(subPath) && (subPath[pos] == ' ' || subPath[pos] == '\t') {
			pos++
		}
		if pos >= len(subPath) {
			break
		}
		start := pos
		for pos < len(subPath) && subPath[pos] != ' ' && subPath[pos] != '\t' {
			pos++
		}
		tok := subPath[start:pos]
		sub := findSubcommand(active, tok)
		if sub == nil {
			return nil, nil, nil, errors.New("unknown subcommand: " + tok)
		}
		active = sub
		cmdPath = append(cmdPath, tok)
		ft.merge(sub.Flags)
	}
	return cmdPath, active, ft.ordered, nil
}

// RenderHelp synthesizes deterministic plain-text help for cmdPath, active, and visibleFlags.
func RenderHelp(cmdPath []string, active *CommandSpec, visibleFlags []FlagSpec) string {
	var buf []byte
	buf = append(buf, "USAGE: "...)
	for i, part := range cmdPath {
		if i > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, part...)
	}
	if len(visibleFlags) > 0 {
		buf = append(buf, " [FLAGS]"...)
	}
	if len(active.Subcommands) > 0 {
		buf = append(buf, " [SUBCOMMAND]"...)
	}
	for _, p := range active.Positionals {
		buf = append(buf, ' ')
		if p.Required {
			buf = append(buf, '<')
			buf = append(buf, p.Name...)
			if p.Variadic {
				buf = append(buf, "..."...)
			}
			buf = append(buf, '>')
		} else {
			buf = append(buf, '[')
			buf = append(buf, p.Name...)
			if p.Variadic {
				buf = append(buf, "..."...)
			}
			buf = append(buf, ']')
		}
	}
	buf = append(buf, '\n')

	if len(active.Description) > 0 {
		buf = append(buf, '\n')
		buf = append(buf, active.Description...)
		buf = append(buf, '\n')
	}

	if len(active.Subcommands) > 0 {
		buf = append(buf, "\nSUBCOMMANDS:\n"...)
		for _, sub := range active.Subcommands {
			buf = append(buf, "  "...)
			buf = append(buf, sub.Name...)
			if len(sub.Description) > 0 {
				buf = append(buf, "  "...)
				buf = append(buf, sub.Description...)
			}
			buf = append(buf, '\n')
		}
	}

	if len(visibleFlags) > 0 {
		buf = append(buf, "\nFLAGS:\n"...)
		for _, f := range visibleFlags {
			buf = append(buf, "  "...)
			if f.Short != 0 {
				buf = append(buf, '-', f.Short, ',', ' ')
			} else {
				buf = append(buf, "    "...)
			}
			buf = append(buf, "--"...)
			buf = append(buf, f.Name...)
			if f.Type != "bool" {
				buf = append(buf, " <"...)
				buf = append(buf, f.Type...)
				buf = append(buf, '>')
			}
			if len(f.Description) > 0 {
				buf = append(buf, "  "...)
				buf = append(buf, f.Description...)
			}
			buf = append(buf, '\n')
		}
	}

	if len(active.Positionals) > 0 {
		buf = append(buf, "\nARGUMENTS:\n"...)
		for _, p := range active.Positionals {
			buf = append(buf, "  "...)
			buf = append(buf, p.Name...)
			if len(p.Description) > 0 {
				buf = append(buf, "  "...)
				buf = append(buf, p.Description...)
			}
			buf = append(buf, '\n')
		}
	}

	return string(buf)
}

func coerceValue(raw, typ string, enumVals []string, target string) (*jsonx.Value, *ParseError) {
	switch typ {
	case "string":
		return jsonx.StringVal(raw), nil
	case "bool":
		low := coreio.ToLowerASCII(raw)
		if low == "true" || low == "1" {
			return jsonx.BoolVal(true), nil
		}
		if low == "false" || low == "0" {
			return jsonx.BoolVal(false), nil
		}
		return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "invalid boolean value: " + raw}
	case "int":
		v, ok := coreio.ParseInt64(raw)
		if !ok {
			return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "invalid int64 value: " + raw}
		}
		return jsonx.IntVal(v), nil
	case "float":
		if len(raw) == 0 {
			return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "empty float value"}
		}
		for i := 0; i < len(raw); i++ {
			c := raw[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '_' || c == 'x' || c == 'X' {
				return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "invalid float value: " + raw}
			}
		}
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "invalid finite float value: " + raw}
		}
		return jsonx.FloatVal(f), nil
	case "enum":
		for _, allowed := range enumVals {
			if raw == allowed {
				return jsonx.StringVal(raw), nil
			}
		}
		return nil, &ParseError{Code: "INVALID_ENUM", Target: target, Message: "value not in allowed enum: " + raw}
	default:
		return nil, &ParseError{Code: "INVALID_TYPE", Target: target, Message: "unsupported type: " + typ}
	}
}

// Parse parses argv against root using envLookup (e.g. envx.Overlay.Lookup), accumulating all errors.
func Parse(root *CommandSpec, argv []string, envLookup func(string) (string, bool)) *ParseOutcome {
	// Keep explicit DAG reference to #03 envx.
	if envLookup == nil {
		ov := envx.OverlayEnv(nil, nil)
		envLookup = ov.Lookup
	}

	cmdPath := []string{root.Name}
	active := root
	ft := newFlagTable(root.Flags)

	cliValues := mapx.NewStringMap[[]string]()
	missingValFlags := mapx.NewStringMap[bool]()
	var posTokens []string
	var errs []ParseError
	endOfOpts := false

	appendCLIVal := func(name, val string) {
		cliValues.Update(name, func(cur []string, _ bool) []string {
			return append(cur, val)
		})
	}

	for i := 0; i < len(argv); {
		tok := argv[i]

		if !endOfOpts && tok == "--" {
			endOfOpts = true
			i++
			continue
		}

		if !endOfOpts {
			if tok == "--help" {
				if _, shadowed := ft.getLong("help"); !shadowed {
					return &ParseOutcome{
						HelpRequested: true,
						HelpText:      RenderHelp(cmdPath, active, ft.ordered),
						OK:            true,
					}
				}
			}
			if tok == "-h" {
				if _, shadowed := ft.getShort('h'); !shadowed {
					return &ParseOutcome{
						HelpRequested: true,
						HelpText:      RenderHelp(cmdPath, active, ft.ordered),
						OK:            true,
					}
				}
			}
		}

		// Long flag: --...
		if !endOfOpts && len(tok) > 2 && tok[0] == '-' && tok[1] == '-' {
			eq := coreio.IndexByteString(tok, '=')
			if eq >= 0 {
				name := tok[2:eq]
				val := tok[eq+1:]
				if f, ok := ft.getLong(name); ok {
					appendCLIVal(f.Name, val)
				} else {
					errs = append(errs, ParseError{
						Code:    "UNKNOWN_FLAG",
						Target:  "--" + name,
						Message: "unknown flag: --" + name,
					})
				}
				i++
				continue
			}

			name := tok[2:]
			f, ok := ft.getLong(name)
			if !ok && len(name) > 3 && name[0] == 'n' && name[1] == 'o' && name[2] == '-' {
				baseName := name[3:]
				if bf, bok := ft.getLong(baseName); bok && bf.Type == "bool" {
					appendCLIVal(bf.Name, "false")
					i++
					continue
				}
			}
			if !ok {
				errs = append(errs, ParseError{
					Code:    "UNKNOWN_FLAG",
					Target:  "--" + name,
					Message: "unknown flag: --" + name,
				})
				i++
				continue
			}
			if f.Type == "bool" {
				appendCLIVal(f.Name, "true")
				i++
				continue
			}
			if i+1 >= len(argv) {
				missingValFlags.Put(f.Name, true)
				errs = append(errs, ParseError{
					Code:    "MISSING_VALUE",
					Target:  "--" + f.Name,
					Message: "flag requires a value: --" + f.Name,
				})
				i++
				continue
			}
			appendCLIVal(f.Name, argv[i+1])
			i += 2
			continue
		}

		// Short flag cluster: -a, -abc, -ofile (standalone "-" is a positional!).
		if !endOfOpts && len(tok) >= 2 && tok[0] == '-' {
			consumedNext := false
			for j := 1; j < len(tok); j++ {
				c := tok[j]
				f, ok := ft.getShort(c)
				if !ok {
					errs = append(errs, ParseError{
						Code:    "UNKNOWN_FLAG",
						Target:  "-" + string(c),
						Message: "unknown short flag: -" + string(c),
					})
					continue
				}
				if f.Type == "bool" {
					appendCLIVal(f.Name, "true")
					continue
				}
				if j+1 < len(tok) {
					appendCLIVal(f.Name, tok[j+1:])
				} else if i+1 < len(argv) {
					appendCLIVal(f.Name, argv[i+1])
					consumedNext = true
				} else {
					missingValFlags.Put(f.Name, true)
					errs = append(errs, ParseError{
						Code:    "MISSING_VALUE",
						Target:  "-" + string(c),
						Message: "flag requires a value: -" + string(c),
					})
				}
				break
			}
			if consumedNext {
				i += 2
			} else {
				i++
			}
			continue
		}

		// Subcommand dispatch before first positional.
		if !endOfOpts && len(posTokens) == 0 && len(active.Subcommands) > 0 {
			if sub := findSubcommand(active, tok); sub != nil {
				active = sub
				cmdPath = append(cmdPath, tok)
				ft.merge(sub.Flags)
				i++
				continue
			}
		}

		posTokens = append(posTokens, tok)
		i++
	}

	// Phase 2: Precedence resolution (cli > env > default > unset) & coercion.
	flagsOut := mapx.NewStringMap[*jsonx.Value]()
	sourcesOut := mapx.NewStringMap[string]()

	for _, f := range ft.ordered {
		target := "--" + f.Name
		raws, hasCLI := cliValues.Get(f.Name)
		if hasCLI && len(raws) > 0 {
			sourcesOut.Put(f.Name, "cli")
			if f.Repeatable {
				arr := make([]*jsonx.Value, 0, len(raws))
				for _, r := range raws {
					cv, perr := coerceValue(r, f.Type, f.Enum, target)
					if perr != nil {
						errs = append(errs, *perr)
					} else {
						arr = append(arr, cv)
					}
				}
				flagsOut.Put(f.Name, jsonx.ArrayVal(arr))
			} else {
				cv, perr := coerceValue(raws[len(raws)-1], f.Type, f.Enum, target)
				if perr != nil {
					errs = append(errs, *perr)
				} else {
					flagsOut.Put(f.Name, cv)
				}
			}
			continue
		}

		if missingValFlags.Has(f.Name) {
			continue
		}

		if len(f.Env) > 0 {
			if ev, exists := envLookup(f.Env); exists {
				sourcesOut.Put(f.Name, "env")
				cv, perr := coerceValue(ev, f.Type, f.Enum, target)
				if perr != nil {
					errs = append(errs, *perr)
				} else if f.Repeatable {
					flagsOut.Put(f.Name, jsonx.ArrayVal([]*jsonx.Value{cv}))
				} else {
					flagsOut.Put(f.Name, cv)
				}
				continue
			}
		}

		if f.HasDefault {
			sourcesOut.Put(f.Name, "default")
			flagsOut.Put(f.Name, f.Default)
			continue
		}

		if f.Required {
			errs = append(errs, ParseError{
				Code:    "MISSING_REQUIRED",
				Target:  target,
				Message: "missing required flag: " + target,
			})
			continue
		}

		sourcesOut.Put(f.Name, "unset")
		if f.Repeatable {
			flagsOut.Put(f.Name, jsonx.ArrayVal(nil))
		} else {
			flagsOut.Put(f.Name, jsonx.Null())
		}
	}

	// Phase 3: Positional binding & coercion.
	posOut := mapx.NewStringMap[*jsonx.Value]()
	tokIdx := 0
	for _, p := range active.Positionals {
		if p.Variadic {
			if tokIdx >= len(posTokens) {
				if p.Required {
					errs = append(errs, ParseError{
						Code:    "MISSING_REQUIRED",
						Target:  p.Name,
						Message: "missing required positional argument: " + p.Name,
					})
				} else if p.HasDefault {
					posOut.Put(p.Name, p.Default)
				} else {
					posOut.Put(p.Name, jsonx.ArrayVal(nil))
				}
				continue
			}
			arr := make([]*jsonx.Value, 0, len(posTokens)-tokIdx)
			for ; tokIdx < len(posTokens); tokIdx++ {
				cv, perr := coerceValue(posTokens[tokIdx], p.Type, p.Enum, p.Name)
				if perr != nil {
					errs = append(errs, *perr)
				} else {
					arr = append(arr, cv)
				}
			}
			posOut.Put(p.Name, jsonx.ArrayVal(arr))
			continue
		}

		if tokIdx < len(posTokens) {
			cv, perr := coerceValue(posTokens[tokIdx], p.Type, p.Enum, p.Name)
			tokIdx++
			if perr != nil {
				errs = append(errs, *perr)
			} else {
				posOut.Put(p.Name, cv)
			}
			continue
		}
		if p.HasDefault {
			posOut.Put(p.Name, p.Default)
			continue
		}
		if p.Required {
			errs = append(errs, ParseError{
				Code:    "MISSING_REQUIRED",
				Target:  p.Name,
				Message: "missing required positional argument: " + p.Name,
			})
			continue
		}
		posOut.Put(p.Name, jsonx.Null())
	}

	for ; tokIdx < len(posTokens); tokIdx++ {
		errs = append(errs, ParseError{
			Code:    "UNEXPECTED_POSITIONAL",
			Target:  posTokens[tokIdx],
			Message: "unexpected positional argument: " + posTokens[tokIdx],
		})
	}

	if len(errs) > 0 {
		return &ParseOutcome{
			OK:     false,
			Errors: errs,
		}
	}
	return &ParseOutcome{
		OK:          true,
		Command:     cmdPath,
		Flags:       flagsOut,
		Sources:     sourcesOut,
		Positionals: posOut,
	}
}

// ToJSON converts a ParseOutcome (success or validation failure) into a jsonx.Value.
func (o *ParseOutcome) ToJSON() *jsonx.Value {
	root := jsonx.ObjectVal()
	if !o.OK {
		root.ObjSet("ok", jsonx.BoolVal(false))
		arr := make([]*jsonx.Value, len(o.Errors))
		for i, e := range o.Errors {
			eo := jsonx.ObjectVal()
			eo.ObjSet("code", jsonx.StringVal(e.Code))
			eo.ObjSet("target", jsonx.StringVal(e.Target))
			eo.ObjSet("message", jsonx.StringVal(e.Message))
			arr[i] = eo
		}
		root.ObjSet("errors", jsonx.ArrayVal(arr))
		return root
	}

	root.ObjSet("ok", jsonx.BoolVal(true))
	cmdArr := make([]*jsonx.Value, len(o.Command))
	for i, c := range o.Command {
		cmdArr[i] = jsonx.StringVal(c)
	}
	root.ObjSet("command", jsonx.ArrayVal(cmdArr))

	flagsObj := jsonx.ObjectVal()
	o.Flags.ForEach(func(k string, v *jsonx.Value) {
		flagsObj.ObjSet(k, v)
	})
	root.ObjSet("flags", flagsObj)

	srcObj := jsonx.ObjectVal()
	o.Sources.ForEach(func(k string, v string) {
		srcObj.ObjSet(k, jsonx.StringVal(v))
	})
	root.ObjSet("sources", srcObj)

	posObj := jsonx.ObjectVal()
	o.Positionals.ForEach(func(k string, v *jsonx.Value) {
		posObj.ObjSet(k, v)
	})
	root.ObjSet("positionals", posObj)
	return root
}
