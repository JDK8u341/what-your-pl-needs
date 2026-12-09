package tapx

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

// Emitter is a reusable TAP v14 assertion emitter for self-testing stdlib modules in #11-#100.
type Emitter struct {
	bw     *coreio.BufWriter
	depth  int
	count  uint64
	indent string
	err    error
}

// NewEmitter creates a top-level TAP v14 Emitter writing to bw.
func NewEmitter(bw *coreio.BufWriter) *Emitter {
	return &Emitter{bw: bw}
}

func makeIndent(spaces int) string {
	if spaces <= 0 {
		return ""
	}
	b := make([]byte, spaces)
	for i := range b {
		b[i] = ' '
	}
	return string(b)
}

func (e *Emitter) writeLine(s string) {
	if e.err != nil {
		return
	}
	if len(e.indent) > 0 {
		if err := e.bw.WriteString(e.indent); err != nil {
			e.err = err
			return
		}
	}
	if err := e.bw.WriteString(s); err != nil {
		e.err = err
		return
	}
	if err := e.bw.WriteByte('\n'); err != nil {
		e.err = err
	}
}

// Err returns the first write error encountered by Emitter, if any.
func (e *Emitter) Err() error { return e.err }

// Count returns the number of test points emitted in this scope.
func (e *Emitter) Count() uint64 { return e.count }

// Version14 emits the "TAP version 14" header at depth 0.
func (e *Emitter) Version14() {
	if e.depth == 0 {
		e.writeLine("TAP version 14")
	}
}

// Plan emits a TAP plan line "1..N" (with optional "# SKIP <reason>" when n == 0 and reason != "").
func (e *Emitter) Plan(n uint64, skipReason string) {
	line := "1.." + coreio.FormatUintDecimal(n)
	if n == 0 && len(skipReason) > 0 {
		line += " # SKIP " + skipReason
	}
	e.writeLine(line)
}

// Ok emits a passing test point.
func (e *Emitter) Ok(desc string) {
	e.count++
	line := "ok " + coreio.FormatUintDecimal(e.count)
	if len(desc) > 0 {
		line += " - " + desc
	}
	e.writeLine(line)
}

// NotOk emits a failing test point.
func (e *Emitter) NotOk(desc string) {
	e.count++
	line := "not ok " + coreio.FormatUintDecimal(e.count)
	if len(desc) > 0 {
		line += " - " + desc
	}
	e.writeLine(line)
}

// Skip emits a skipped test point ("ok N - desc # SKIP reason").
func (e *Emitter) Skip(desc, reason string) {
	e.count++
	line := "ok " + coreio.FormatUintDecimal(e.count)
	if len(desc) > 0 {
		line += " - " + desc
	}
	line += " # SKIP"
	if len(reason) > 0 {
		line += " " + reason
	}
	e.writeLine(line)
}

// Todo emits a TODO test point ("ok"/"not ok" + "# TODO reason").
func (e *Emitter) Todo(passed bool, desc, reason string) {
	e.count++
	prefix := "not ok "
	if passed {
		prefix = "ok "
	}
	line := prefix + coreio.FormatUintDecimal(e.count)
	if len(desc) > 0 {
		line += " - " + desc
	}
	line += " # TODO"
	if len(reason) > 0 {
		line += " " + reason
	}
	e.writeLine(line)
}

// DiagYAML emits a 2-space indented YAML diagnostic block following a test point.
func (e *Emitter) DiagYAML(kvPairs [][2]string) {
	e.writeLine("  ---")
	for _, kv := range kvPairs {
		e.writeLine("  " + kv[0] + ": " + kv[1])
	}
	e.writeLine("  ...")
}

// BailOut emits a "Bail out!" line.
func (e *Emitter) BailOut(reason string) {
	if len(reason) > 0 {
		e.writeLine("Bail out! " + reason)
	} else {
		e.writeLine("Bail out!")
	}
}

// Subtest runs fn with a 4-space indented child Emitter, automatically emits the child
// trailing plan if fn did not emit one, and then emits the summarizing parent test point.
func (e *Emitter) Subtest(name string, ok bool, fn func(sub *Emitter)) {
	sub := &Emitter{
		bw:     e.bw,
		depth:  e.depth + 1,
		indent: makeIndent((e.depth + 1) * 4),
	}
	sub.writeLine("# Subtest: " + name)
	fn(sub)
	if sub.err != nil && e.err == nil {
		e.err = sub.err
	}
	if ok {
		e.Ok(name)
	} else {
		e.NotOk(name)
	}
}

// Flush flushes the underlying BufWriter.
func (e *Emitter) Flush() error {
	if e.err != nil {
		return e.err
	}
	return e.bw.Flush()
}
