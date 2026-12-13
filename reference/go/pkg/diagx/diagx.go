package diagx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/unicodex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// Coord is a projected 2D source coordinate.
type Coord struct {
	Line      int // 1-based line number
	CharCol   int // 1-based Unicode scalar column
	VisualCol int // 0-based visual display column (Tab + CJK/Emoji aware)
}

// SourceFile indexes a UTF-8 source buffer for O(log L) offset projection.
type SourceFile struct {
	Name       string
	Data       []byte
	LineStarts []int
}

// NewSourceFile validates UTF-8 and builds the binary-search line-start index.
func NewSourceFile(name string, data []byte) (*SourceFile, error) {
	if !utf8x.Validate(data) {
		return nil, errors.New("diagx: source file is not valid UTF-8")
	}
	// Keep explicit DAG link to #12 clispec.
	_ = clispec.FlagSpec{}

	starts := []int{0}
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &SourceFile{
		Name:       name,
		Data:       data,
		LineStarts: starts,
	}, nil
}

// LineContent returns the raw content bytes of 1-based line L (excluding \r\n or \n).
func (sf *SourceFile) LineContent(line1 int) []byte {
	idx := line1 - 1
	if idx < 0 || idx >= len(sf.LineStarts) {
		return nil
	}
	start := sf.LineStarts[idx]
	rawEnd := len(sf.Data)
	if idx+1 < len(sf.LineStarts) {
		rawEnd = sf.LineStarts[idx+1] - 1
	}
	contentEnd := rawEnd
	if contentEnd > start && sf.Data[contentEnd-1] == '\r' {
		contentEnd--
	}
	return sf.Data[start:contentEnd]
}

// LineVisualWidth computes the total tab-expanded visual display width of 1-based line L.
func (sf *SourceFile) LineVisualWidth(line1, tabWidth int) int {
	content := sf.LineContent(line1)
	vis := 0
	b := content
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		if len(c) == 1 && c[0] == '\t' {
			vis += tabWidth - (vis % tabWidth)
		} else {
			vis += unicodex.GraphemeWidth(c)
		}
		b = rest
	}
	return vis
}

// ExpandLineTabs expands ASCII '\t' in 1-based line L to exact Tab-stop spaces.
func (sf *SourceFile) ExpandLineTabs(line1, tabWidth int) string {
	content := sf.LineContent(line1)
	var out []byte
	vis := 0
	b := content
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		if len(c) == 1 && c[0] == '\t' {
			step := tabWidth - (vis % tabWidth)
			for s := 0; s < step; s++ {
				out = append(out, ' ')
			}
			vis += step
		} else {
			out = append(out, c...)
			vis += unicodex.GraphemeWidth(c)
		}
		b = rest
	}
	return string(out)
}

// ValidateOffset verifies 0 <= offset <= len(Data) and that offset is on a UTF-8 boundary.
func (sf *SourceFile) ValidateOffset(offset int) error {
	if offset < 0 || offset > len(sf.Data) {
		return errors.New("diagx: byte offset out of source bounds")
	}
	if offset < len(sf.Data) && (sf.Data[offset]&0xC0) == 0x80 {
		return errors.New("diagx: byte offset falls inside a multi-byte UTF-8 codepoint")
	}
	return nil
}

// ProjectOffset projects a valid byte offset into (line_1based, char_col_1based, visual_col_0based).
func (sf *SourceFile) ProjectOffset(offset, tabWidth int) Coord {
	lo, hi := 0, len(sf.LineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if sf.LineStarts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	idx := lo
	lineStart := sf.LineStarts[idx]
	rawEnd := len(sf.Data)
	if idx+1 < len(sf.LineStarts) {
		rawEnd = sf.LineStarts[idx+1] - 1
	}
	contentEnd := rawEnd
	if contentEnd > lineStart && sf.Data[contentEnd-1] == '\r' {
		contentEnd--
	}
	target := offset
	if target > contentEnd {
		target = contentEnd
	}

	charCol := 1
	visCol := 0
	b := sf.Data[lineStart:target]
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		charCol += utf8x.RuneCount(c)
		if len(c) == 1 && c[0] == '\t' {
			visCol += tabWidth - (visCol % tabWidth)
		} else {
			visCol += unicodex.GraphemeWidth(c)
		}
		b = rest
	}
	return Coord{
		Line:      idx + 1,
		CharCol:   charCol,
		VisualCol: visCol,
	}
}

// Span represents a source byte span with optional label and primary flag.
type Span struct {
	Start   int
	End     int
	Label   string
	Primary bool
}

// Diagnostic represents one compiler/linter diagnostic message.
type Diagnostic struct {
	Severity string
	Code     string
	Message  string
	Note     string
	Spans    []Span
}

// DiagnosticBundle is the parsed `--diag` JSON payload.
type DiagnosticBundle struct {
	File        string
	Diagnostics []Diagnostic
}

// ParseBundleJSON validates and converts a --diag JSON value into a DiagnosticBundle.
func ParseBundleJSON(v *jsonx.Value, src *SourceFile) (*DiagnosticBundle, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("diagx: diagnostic input must be a JSON object")
	}
	fv, ok := v.ObjGet("file")
	if !ok || fv.Kind != jsonx.KindString || len(fv.Str) == 0 {
		return nil, errors.New("diagx: diagnostic JSON requires non-empty string 'file'")
	}
	dv, ok := v.ObjGet("diagnostics")
	if !ok || dv.Kind != jsonx.KindArray {
		return nil, errors.New("diagx: diagnostic JSON requires array 'diagnostics'")
	}

	bundle := &DiagnosticBundle{
		File:        fv.Str,
		Diagnostics: make([]Diagnostic, 0, len(dv.Arr)),
	}
	for _, item := range dv.Arr {
		d, err := parseOneDiag(item, src)
		if err != nil {
			return nil, err
		}
		bundle.Diagnostics = append(bundle.Diagnostics, d)
	}
	return bundle, nil
}

func parseExactInt(v *jsonx.Value) (int, bool) {
	if v == nil || v.Kind != jsonx.KindNumber {
		return 0, false
	}
	n, ok := coreio.ParseInt64(v.NumRaw)
	if !ok || n < 0 || n > 1<<30 {
		return 0, false
	}
	return int(n), true
}

func parseOneDiag(v *jsonx.Value, src *SourceFile) (Diagnostic, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Diagnostic{}, errors.New("diagx: each diagnostic must be an object")
	}
	sevV, ok := v.ObjGet("severity")
	if !ok || sevV.Kind != jsonx.KindString || (sevV.Str != "error" && sevV.Str != "warning" && sevV.Str != "info") {
		return Diagnostic{}, errors.New("diagx: diagnostic severity must be error, warning, or info")
	}
	msgV, ok := v.ObjGet("message")
	if !ok || msgV.Kind != jsonx.KindString {
		return Diagnostic{}, errors.New("diagx: diagnostic requires string 'message'")
	}
	d := Diagnostic{
		Severity: sevV.Str,
		Message:  msgV.Str,
	}
	if cv, ok := v.ObjGet("code"); ok && cv.Kind != jsonx.KindNull {
		if cv.Kind != jsonx.KindString {
			return Diagnostic{}, errors.New("diagx: diagnostic 'code' must be a string")
		}
		d.Code = cv.Str
	}
	if nv, ok := v.ObjGet("note"); ok && nv.Kind != jsonx.KindNull {
		if nv.Kind != jsonx.KindString {
			return Diagnostic{}, errors.New("diagx: diagnostic 'note' must be a string")
		}
		d.Note = nv.Str
	}

	sv, ok := v.ObjGet("spans")
	if !ok || sv.Kind != jsonx.KindArray || len(sv.Arr) == 0 {
		return Diagnostic{}, errors.New("diagx: diagnostic requires non-empty array 'spans'")
	}
	d.Spans = make([]Span, 0, len(sv.Arr))
	for _, spV := range sv.Arr {
		if spV == nil || spV.Kind != jsonx.KindObject {
			return Diagnostic{}, errors.New("diagx: each span must be an object")
		}
		stV, ok1 := spV.ObjGet("start")
		enV, ok2 := spV.ObjGet("end")
		start, okS := parseExactInt(stV)
		end, okE := parseExactInt(enV)
		if !ok1 || !ok2 || !okS || !okE {
			return Diagnostic{}, errors.New("diagx: span start/end must be non-negative integers")
		}
		if start > end {
			return Diagnostic{}, errors.New("diagx: span start > end")
		}
		if err := src.ValidateOffset(start); err != nil {
			return Diagnostic{}, err
		}
		if err := src.ValidateOffset(end); err != nil {
			return Diagnostic{}, err
		}
		sp := Span{Start: start, End: end}
		if lv, ok := spV.ObjGet("label"); ok && lv.Kind != jsonx.KindNull {
			if lv.Kind != jsonx.KindString {
				return Diagnostic{}, errors.New("diagx: span 'label' must be a string")
			}
			sp.Label = lv.Str
		}
		if pv, ok := spV.ObjGet("primary"); ok && pv.Kind != jsonx.KindNull {
			if pv.Kind != jsonx.KindBool {
				return Diagnostic{}, errors.New("diagx: span 'primary' must be boolean")
			}
			sp.Primary = pv.Bool
		}
		d.Spans = append(d.Spans, sp)
	}
	return d, nil
}

type resolvedSpan struct {
	span       Span
	origIdx    int
	startCoord Coord
	endCoord   Coord
	effEndLine int
	clampedEOL bool
}

func resolveSpans(src *SourceFile, spans []Span, tabWidth int) []resolvedSpan {
	out := make([]resolvedSpan, len(spans))
	for i, sp := range spans {
		sc := src.ProjectOffset(sp.Start, tabWidth)
		ec := src.ProjectOffset(sp.End, tabWidth)
		effEnd := ec.Line
		clamped := false
		if sc.Line < ec.Line && sp.End == src.LineStarts[ec.Line-1] {
			effEnd = ec.Line - 1
			clamped = true
		}
		out[i] = resolvedSpan{
			span:       sp,
			origIdx:    i,
			startCoord: sc,
			endCoord:   ec,
			effEndLine: effEnd,
			clampedEOL: clamped,
		}
	}
	return out
}

// TextOptions controls `--format text` rendering.
type TextOptions struct {
	Color    bool
	TabWidth int
}

const (
	ansiReset = "\x1b[0m"
	ansiBlue  = "\x1b[1;34m"
)

func severityColor(sev string) string {
	switch sev {
	case "error":
		return "\x1b[1;31m"
	case "warning":
		return "\x1b[1;33m"
	default:
		return "\x1b[1;36m"
	}
}

func colorize(enable bool, code, text string) string {
	if !enable {
		return text
	}
	return code + text + ansiReset
}

func repeatByte(b byte, n int) string {
	if n <= 0 {
		return ""
	}
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = b
	}
	return string(buf)
}

// RenderText renders all diagnostics in bundle into bw in deterministic plain or ANSI text.
func RenderText(src *SourceFile, bundle *DiagnosticBundle, opts TextOptions, bw *coreio.BufWriter) error {
	if opts.TabWidth <= 0 {
		opts.TabWidth = 4
	}
	for dIdx, d := range bundle.Diagnostics {
		if dIdx > 0 {
			if err := bw.WriteByte('\n'); err != nil {
				return err
			}
		}
		rSpans := resolveSpans(src, d.Spans, opts.TabWidth)

		// Choose primary span for location arrow.
		primary := rSpans[0]
		for _, rs := range rSpans {
			if rs.span.Primary {
				primary = rs
				break
			}
		}

		// Collect unique affected 1-based lines sorted ascending.
		var rawLines []int
		maxLine := 1
		for _, rs := range rSpans {
			for l := rs.startCoord.Line; l <= rs.effEndLine; l++ {
				rawLines = append(rawLines, l)
				if l > maxLine {
					maxLine = l
				}
			}
		}
		sortx.SortStable(rawLines, func(a, b int) int {
			if a < b {
				return -1
			}
			if a > b {
				return 1
			}
			return 0
		})
		var lines []int
		for _, l := range rawLines {
			if len(lines) == 0 || lines[len(lines)-1] != l {
				lines = append(lines, l)
			}
		}

		gw := len(coreio.FormatUintDecimal(uint64(maxLine)))
		pad := repeatByte(' ', gw)
		sevCol := severityColor(d.Severity)

		// 1. Header
		sevTok := colorize(opts.Color, sevCol, d.Severity)
		header := sevTok
		if len(d.Code) > 0 {
			header += "[" + d.Code + "]"
		}
		header += ": " + d.Message + "\n"
		if err := bw.WriteString(header); err != nil {
			return err
		}

		// 2. Location Arrow & blank gutter line
		arrow := pad + colorize(opts.Color, ansiBlue, "-->") + " " + bundle.File + ":" +
			coreio.FormatUintDecimal(uint64(primary.startCoord.Line)) + ":" +
			coreio.FormatUintDecimal(uint64(primary.startCoord.CharCol)) + "\n"
		if err := bw.WriteString(arrow); err != nil {
			return err
		}
		if err := bw.WriteString(pad + " " + colorize(opts.Color, ansiBlue, "|") + "\n"); err != nil {
			return err
		}

		// 3. Source lines + sorted annotation rows
		type lineAnno struct {
			vStart  int
			vEnd    int
			primary bool
			origIdx int
			label   string
		}

		prevLine := 0
		for _, l := range lines {
			if prevLine > 0 && l > prevLine+1 {
				if err := bw.WriteString(pad + " " + colorize(opts.Color, ansiBlue, "...") + "\n"); err != nil {
					return err
				}
			}
			prevLine = l

			lStr := coreio.FormatUintDecimal(uint64(l))
			lPadded := repeatByte(' ', gw-len(lStr)) + lStr
			srcText := src.ExpandLineTabs(l, opts.TabWidth)
			if err := bw.WriteString(colorize(opts.Color, ansiBlue, lPadded) + " " +
				colorize(opts.Color, ansiBlue, "|") + " " + srcText + "\n"); err != nil {
				return err
			}

			lineVisW := src.LineVisualWidth(l, opts.TabWidth)
			var annos []lineAnno
			for _, rs := range rSpans {
				if l < rs.startCoord.Line || l > rs.effEndLine {
					continue
				}
				var vs, ve int
				if rs.span.Start == rs.span.End {
					vs = rs.startCoord.VisualCol
					ve = vs + 1
				} else if rs.startCoord.Line == rs.effEndLine {
					vs = rs.startCoord.VisualCol
					if rs.clampedEOL {
						ve = lineVisW
					} else {
						ve = rs.endCoord.VisualCol
					}
					if ve < vs+1 {
						ve = vs + 1
					}
				} else if l == rs.startCoord.Line {
					vs = rs.startCoord.VisualCol
					ve = lineVisW
					if ve < vs+1 {
						ve = vs + 1
					}
				} else if l == rs.effEndLine {
					vs = 0
					if rs.clampedEOL {
						ve = lineVisW
					} else {
						ve = rs.endCoord.VisualCol
					}
					if ve < 1 {
						ve = 1
					}
				} else {
					vs = 0
					ve = lineVisW
					if ve < 1 {
						ve = 1
					}
				}
				lbl := ""
				if l == rs.effEndLine {
					lbl = rs.span.Label
				}
				annos = append(annos, lineAnno{
					vStart:  vs,
					vEnd:    ve,
					primary: rs.span.Primary,
					origIdx: rs.origIdx,
					label:   lbl,
				})
			}

			sortx.SortStable(annos, func(a, b lineAnno) int {
				if a.vStart != b.vStart {
					if a.vStart < b.vStart {
						return -1
					}
					return 1
				}
				if a.primary != b.primary {
					if a.primary {
						return -1
					}
					return 1
				}
				if a.vEnd != b.vEnd {
					if a.vEnd < b.vEnd {
						return -1
					}
					return 1
				}
				if a.origIdx < b.origIdx {
					return -1
				}
				if a.origIdx > b.origIdx {
					return 1
				}
				return 0
			})

			for _, a := range annos {
				w := a.vEnd - a.vStart
				if w < 1 {
					w = 1
				}
				marker := byte('-')
				col := ansiBlue
				if a.primary {
					marker = '^'
					col = sevCol
				}
				markAndLabel := repeatByte(marker, w)
				if len(a.label) > 0 {
					markAndLabel += " " + a.label
				}
				row := pad + " " + colorize(opts.Color, ansiBlue, "|") + " " +
					repeatByte(' ', a.vStart) + colorize(opts.Color, col, markAndLabel) + "\n"
				if err := bw.WriteString(row); err != nil {
					return err
				}
			}
		}

		// 4. Optional note
		if len(d.Note) > 0 {
			noteLine := pad + " " + colorize(opts.Color, ansiBlue, "=") + " note: " + d.Note + "\n"
			if err := bw.WriteString(noteLine); err != nil {
				return err
			}
		}
	}
	return bw.Flush()
}

// RenderResolvedJSON builds the `--format json` resolved geometry JSON value.
func RenderResolvedJSON(src *SourceFile, bundle *DiagnosticBundle, tabWidth int) *jsonx.Value {
	if tabWidth <= 0 {
		tabWidth = 4
	}
	root := jsonx.ObjectVal()
	root.ObjSet("file", jsonx.StringVal(bundle.File))
	diagsArr := make([]*jsonx.Value, len(bundle.Diagnostics))
	for i, d := range bundle.Diagnostics {
		do := jsonx.ObjectVal()
		do.ObjSet("severity", jsonx.StringVal(d.Severity))
		if len(d.Code) > 0 {
			do.ObjSet("code", jsonx.StringVal(d.Code))
		}
		do.ObjSet("message", jsonx.StringVal(d.Message))
		if len(d.Note) > 0 {
			do.ObjSet("note", jsonx.StringVal(d.Note))
		}
		rSpans := resolveSpans(src, d.Spans, tabWidth)
		spArr := make([]*jsonx.Value, len(rSpans))
		for j, rs := range rSpans {
			so := jsonx.ObjectVal()
			so.ObjSet("start", jsonx.IntVal(int64(rs.span.Start)))
			so.ObjSet("end", jsonx.IntVal(int64(rs.span.End)))
			so.ObjSet("primary", jsonx.BoolVal(rs.span.Primary))
			so.ObjSet("label", jsonx.StringVal(rs.span.Label))
			so.ObjSet("start_line", jsonx.IntVal(int64(rs.startCoord.Line)))
			so.ObjSet("start_col", jsonx.IntVal(int64(rs.startCoord.CharCol)))
			so.ObjSet("start_visual_col", jsonx.IntVal(int64(rs.startCoord.VisualCol)))
			so.ObjSet("end_line", jsonx.IntVal(int64(rs.endCoord.Line)))
			so.ObjSet("end_col", jsonx.IntVal(int64(rs.endCoord.CharCol)))
			so.ObjSet("end_visual_col", jsonx.IntVal(int64(rs.endCoord.VisualCol)))
			spArr[j] = so
		}
		do.ObjSet("spans", jsonx.ArrayVal(spArr))
		diagsArr[i] = do
	}
	root.ObjSet("diagnostics", jsonx.ArrayVal(diagsArr))
	return root
}

func makePhysicalLocation(file string, rs resolvedSpan) *jsonx.Value {
	art := jsonx.ObjectVal()
	art.ObjSet("uri", jsonx.StringVal(file))

	reg := jsonx.ObjectVal()
	reg.ObjSet("startLine", jsonx.IntVal(int64(rs.startCoord.Line)))
	reg.ObjSet("startColumn", jsonx.IntVal(int64(rs.startCoord.CharCol)))
	reg.ObjSet("endLine", jsonx.IntVal(int64(rs.endCoord.Line)))
	reg.ObjSet("endColumn", jsonx.IntVal(int64(rs.endCoord.CharCol)))
	reg.ObjSet("byteOffset", jsonx.IntVal(int64(rs.span.Start)))
	reg.ObjSet("byteLength", jsonx.IntVal(int64(rs.span.End-rs.span.Start)))

	phys := jsonx.ObjectVal()
	phys.ObjSet("artifactLocation", art)
	phys.ObjSet("region", reg)
	return phys
}

// RenderSARIF builds the OASIS SARIF 2.1.0 core JSON output.
func RenderSARIF(src *SourceFile, bundle *DiagnosticBundle, tabWidth int) *jsonx.Value {
	if tabWidth <= 0 {
		tabWidth = 4
	}
	results := make([]*jsonx.Value, len(bundle.Diagnostics))
	for i, d := range bundle.Diagnostics {
		rSpans := resolveSpans(src, d.Spans, tabWidth)
		primaryIdx := 0
		for j, rs := range rSpans {
			if rs.span.Primary {
				primaryIdx = j
				break
			}
		}

		res := jsonx.ObjectVal()
		level := d.Severity
		if level == "info" {
			level = "note"
		}
		res.ObjSet("level", jsonx.StringVal(level))
		if len(d.Code) > 0 {
			res.ObjSet("ruleId", jsonx.StringVal(d.Code))
		}
		msg := jsonx.ObjectVal()
		msg.ObjSet("text", jsonx.StringVal(d.Message))
		res.ObjSet("message", msg)

		loc := jsonx.ObjectVal()
		loc.ObjSet("physicalLocation", makePhysicalLocation(bundle.File, rSpans[primaryIdx]))
		res.ObjSet("locations", jsonx.ArrayVal([]*jsonx.Value{loc}))

		if len(rSpans) > 1 {
			var rel []*jsonx.Value
			relID := int64(1)
			for j, rs := range rSpans {
				if j == primaryIdx {
					continue
				}
				ro := jsonx.ObjectVal()
				ro.ObjSet("id", jsonx.IntVal(relID))
				relID++
				rm := jsonx.ObjectVal()
				rm.ObjSet("text", jsonx.StringVal(rs.span.Label))
				ro.ObjSet("message", rm)
				ro.ObjSet("physicalLocation", makePhysicalLocation(bundle.File, rs))
				rel = append(rel, ro)
			}
			res.ObjSet("relatedLocations", jsonx.ArrayVal(rel))
		}
		results[i] = res
	}

	driver := jsonx.ObjectVal()
	driver.ObjSet("name", jsonx.StringVal("errdiag"))
	tool := jsonx.ObjectVal()
	tool.ObjSet("driver", driver)

	run := jsonx.ObjectVal()
	run.ObjSet("tool", tool)
	run.ObjSet("results", jsonx.ArrayVal(results))

	root := jsonx.ObjectVal()
	root.ObjSet("$schema", jsonx.StringVal("https://json.schemastore.org/sarif-2.1.0.json"))
	root.ObjSet("version", jsonx.StringVal("2.1.0"))
	root.ObjSet("runs", jsonx.ArrayVal([]*jsonx.Value{run}))
	return root
}
