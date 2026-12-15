package oracle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// Actual holds the observable outputs of a black-box command execution.
type Actual struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	WorkDir  string // Set for fs-sandbox cases so custom oracles can inspect files.
	// Invoke optionally re-invokes the target binary inside the same sandbox/env
	// for black-box round-trip verification (e.g. encode->decode, diff->apply).
	Invoke func(argv []string, stdin []byte) (Actual, error)
}

// Result is the deterministic outcome of an Oracle check.
type Result struct {
	Passed   bool
	Message  string
	Expected string
	Actual   string
}

// Oracle validates the observable output of a test execution.
type Oracle interface {
	Name() string
	Verify(act Actual) Result
}

// ExactBytes checks exit code and byte-for-byte stdout equality.
type ExactBytes struct {
	Expected           []byte
	WantExit           int
	RequireEmptyStderr bool
}

func (o ExactBytes) Name() string { return "ExactBytes" }

func (o ExactBytes) Verify(act Actual) Result {
	if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: fmt.Sprintf("exit=%d\n%s", o.WantExit, previewBytes(o.Expected, 4096)),
			Actual:   fmt.Sprintf("exit=%d\n%s", act.ExitCode, previewBytes(act.Stdout, 4096)),
		}
	}
	if o.RequireEmptyStderr && len(act.Stderr) > 0 {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("expected empty stderr, got %d bytes", len(act.Stderr)),
			Expected: "(empty stderr)",
			Actual:   previewBytes(act.Stderr, 4096),
		}
	}
	if !bytes.Equal(act.Stdout, o.Expected) {
		diffPos := firstByteDiff(o.Expected, act.Stdout)
		return Result{
			Passed: false,
			Message: fmt.Sprintf("stdout mismatch at byte offset %d (want %d bytes, got %d bytes)",
				diffPos, len(o.Expected), len(act.Stdout)),
			Expected: previewBytes(o.Expected, 8192),
			Actual:   previewBytes(act.Stdout, 8192),
		}
	}
	return Result{Passed: true, Message: "ok"}
}

// ExactTextLines compares stdout lines against expected lines with optional normalization.
type ExactTextLines struct {
	Expected            []string
	WantExit            int
	NormalizeCRLF       bool
	TrimTrailingNewline bool
	TrimSpace           bool
	SortLines           bool
}

func (o ExactTextLines) Name() string { return "ExactTextLines" }

func (o ExactTextLines) Verify(act Actual) Result {
	if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: strings.Join(o.Expected, "\n"),
			Actual:   string(act.Stdout),
		}
	}

	raw := string(act.Stdout)
	if o.NormalizeCRLF {
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
	}
	if o.TrimTrailingNewline {
		raw = strings.TrimSuffix(raw, "\n")
	}

	var gotLines []string
	if raw == "" && len(o.Expected) == 0 {
		gotLines = nil
	} else {
		gotLines = strings.Split(raw, "\n")
	}

	wantLines := make([]string, len(o.Expected))
	copy(wantLines, o.Expected)

	if o.TrimSpace {
		for i := range gotLines {
			gotLines[i] = strings.TrimSpace(gotLines[i])
		}
		for i := range wantLines {
			wantLines[i] = strings.TrimSpace(wantLines[i])
		}
	}

	if o.SortLines {
		sort.Strings(gotLines)
		sort.Strings(wantLines)
	}

	if len(gotLines) != len(wantLines) {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("line count mismatch: want %d lines, got %d lines", len(wantLines), len(gotLines)),
			Expected: strings.Join(wantLines, "\n"),
			Actual:   strings.Join(gotLines, "\n"),
		}
	}
	for i := range wantLines {
		if gotLines[i] != wantLines[i] {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("line %d mismatch: want %q, got %q", i+1, wantLines[i], gotLines[i]),
				Expected: strings.Join(wantLines, "\n"),
				Actual:   strings.Join(gotLines, "\n"),
			}
		}
	}
	return Result{Passed: true, Message: "ok"}
}

// CanonicalJSON validates that stdout is valid JSON semantically equal to ExpectedJSON.
// Object key order and whitespace are ignored; numbers are compared exactly using big.Rat
// unless FloatTol > 0, in which case numeric values may differ within FloatTol.
type CanonicalJSON struct {
	ExpectedJSON string
	WantExit     int
	FloatTol     float64
}

func (o CanonicalJSON) Name() string { return "CanonicalJSON" }

func (o CanonicalJSON) Verify(act Actual) Result {
	if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: o.ExpectedJSON,
			Actual:   fmt.Sprintf("exit=%d\n%s", act.ExitCode, previewBytes(act.Stdout, 4096)),
		}
	}

	wantVal, err := decodeSingleJSON([]byte(o.ExpectedJSON))
	if err != nil {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("invalid expected JSON in test oracle: %v", err),
			Expected: o.ExpectedJSON,
			Actual:   string(act.Stdout),
		}
	}
	gotVal, err := decodeSingleJSON(act.Stdout)
	if err != nil {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("stdout is not valid single JSON value: %v", err),
			Expected: canonicalFormatJSON(wantVal, o.ExpectedJSON),
			Actual:   previewBytes(act.Stdout, 8192),
		}
	}

	if diff := diffJSON("$", wantVal, gotVal, o.FloatTol); diff != "" {
		return Result{
			Passed:   false,
			Message:  diff,
			Expected: canonicalFormatJSON(wantVal, o.ExpectedJSON),
			Actual:   canonicalFormatJSON(gotVal, string(act.Stdout)),
		}
	}
	return Result{Passed: true, Message: "ok"}
}

func decodeSingleJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	// Ensure no trailing non-whitespace tokens exist.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("unexpected trailing JSON token")
		}
		return nil, fmt.Errorf("unexpected trailing data: %w", err)
	}
	return v, nil
}

func canonicalFormatJSON(v any, fallback string) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fallback
	}
	return string(b)
}

func diffJSON(path string, want, got any, floatTol float64) string {
	if want == nil && got == nil {
		return ""
	}
	if want == nil || got == nil {
		return fmt.Sprintf("%s: want %v, got %v", path, want, got)
	}

	switch w := want.(type) {
	case bool:
		g, ok := got.(bool)
		if !ok || w != g {
			return fmt.Sprintf("%s: want %v, got %#v", path, w, got)
		}
		return ""
	case string:
		g, ok := got.(string)
		if !ok || w != g {
			return fmt.Sprintf("%s: want %q, got %#v", path, w, got)
		}
		return ""
	case json.Number:
		g, ok := got.(json.Number)
		if !ok {
			return fmt.Sprintf("%s: want number %s, got %T (%#v)", path, w, got, got)
		}
		if !jsonNumbersEqual(w, g, floatTol) {
			return fmt.Sprintf("%s: want number %s, got %s", path, w, g)
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Sprintf("%s: want array, got %T", path, got)
		}
		if len(w) != len(g) {
			return fmt.Sprintf("%s: array length mismatch: want %d, got %d", path, len(w), len(g))
		}
		for i := range w {
			if d := diffJSON(fmt.Sprintf("%s[%d]", path, i), w[i], g[i], floatTol); d != "" {
				return d
			}
		}
		return ""
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: want object, got %T", path, got)
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			gv, exists := g[k]
			if !exists {
				return fmt.Sprintf("%s.%s: missing key", path, k)
			}
			if d := diffJSON(path+"."+k, w[k], gv, floatTol); d != "" {
				return d
			}
		}
		if len(g) != len(w) {
			extraKeys := make([]string, 0)
			for k := range g {
				if _, exists := w[k]; !exists {
					extraKeys = append(extraKeys, k)
				}
			}
			sort.Strings(extraKeys)
			return fmt.Sprintf("%s: unexpected extra keys %v", path, extraKeys)
		}
		return ""
	default:
		return fmt.Sprintf("%s: unsupported JSON type %T", path, want)
	}
}

func jsonNumbersEqual(a, b json.Number, floatTol float64) bool {
	if a == b {
		return true
	}
	if floatTol > 0 {
		fa, errA := a.Float64()
		fb, errB := b.Float64()
		if errA == nil && errB == nil {
			return math.Abs(fa-fb) <= floatTol
		}
	}
	// Exact arbitrary-exponent decimal comparison (safe even for 1e9223372036854775808!).
	if na, okA := canonicalizeJSONDecimal(string(a)); okA {
		if nb, okB := canonicalizeJSONDecimal(string(b)); okB {
			return na == nb
		}
	}
	ra, okA := new(big.Rat).SetString(string(a))
	rb, okB := new(big.Rat).SetString(string(b))
	if okA && okB {
		return ra.Cmp(rb) == 0
	}
	return string(a) == string(b)
}

// canonicalizeJSONDecimal normalizes a JSON number token to "<sign><digits>e<exp>"
// with arbitrary-precision exponent via big.Int, avoiding big.Rat 10^exp blowup.
func canonicalizeJSONDecimal(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	i := 0
	neg := false
	if s[i] == '-' {
		neg = true
		i++
	} else if s[i] == '+' {
		i++
	}
	intStart := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	intPart := s[intStart:i]
	if len(intPart) == 0 {
		return "", false
	}
	fracPart := ""
	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		fracPart = s[fracStart:i]
		if len(fracPart) == 0 {
			return "", false
		}
	}
	exp := new(big.Int)
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		expStr := s[i:]
		if expStr == "" {
			return "", false
		}
		if _, ok := exp.SetString(expStr, 10); !ok {
			return "", false
		}
		i = len(s)
	}
	if i != len(s) {
		return "", false
	}

	digits := intPart + fracPart
	// Strip leading zeros.
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return "0", true
	}
	// Adjust exponent by -len(fracPart)
	if len(fracPart) > 0 {
		exp.Sub(exp, big.NewInt(int64(len(fracPart))))
	}
	// Strip trailing zeros and add count to exponent.
	trimmed := strings.TrimRight(digits, "0")
	if dropped := len(digits) - len(trimmed); dropped > 0 {
		exp.Add(exp, big.NewInt(int64(dropped)))
	}
	sign := ""
	if neg {
		sign = "-"
	}
	return sign + trimmed + "e" + exp.String(), true
}

// ExitAndNonEmptyStderr verifies error handling: expected exit code (or any non-zero if
// WantExit == 0 and WantAnyNonZero == true), non-empty stderr, and optional substrings.
type ExitAndNonEmptyStderr struct {
	WantExit           int
	WantAnyNonZero     bool
	StderrContains     []string
	RequireEmptyStdout bool
}

func (o ExitAndNonEmptyStderr) Name() string { return "ExitAndNonEmptyStderr" }

func (o ExitAndNonEmptyStderr) Verify(act Actual) Result {
	if o.WantAnyNonZero {
		if act.ExitCode == 0 {
			return Result{
				Passed:   false,
				Message:  "expected non-zero exit code, got 0",
				Expected: "exit != 0 and non-empty stderr",
				Actual:   fmt.Sprintf("exit=0, stderr=%q", previewBytes(act.Stderr, 1024)),
			}
		}
	} else if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: fmt.Sprintf("exit=%d and non-empty stderr", o.WantExit),
			Actual:   fmt.Sprintf("exit=%d, stderr=%q", act.ExitCode, previewBytes(act.Stderr, 1024)),
		}
	}

	if len(bytes.TrimSpace(act.Stderr)) == 0 {
		return Result{
			Passed:   false,
			Message:  "expected non-empty stderr diagnostic, got empty stderr",
			Expected: "non-empty stderr",
			Actual:   "(empty stderr)",
		}
	}

	stderrStr := string(act.Stderr)
	for _, sub := range o.StderrContains {
		if !strings.Contains(stderrStr, sub) {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("stderr missing expected substring %q", sub),
				Expected: fmt.Sprintf("stderr containing %q", sub),
				Actual:   stderrStr,
			}
		}
	}

	if o.RequireEmptyStdout && len(act.Stdout) > 0 {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("expected empty stdout on error, got %d bytes", len(act.Stdout)),
			Expected: "(empty stdout)",
			Actual:   previewBytes(act.Stdout, 4096),
		}
	}
	return Result{Passed: true, Message: "ok"}
}

// StderrKV parses whitespace-separated key=value pairs from stderr and checks expected entries.
type StderrKV struct {
	Expected  map[string]string
	WantExit  int
	ExactKeys bool // If true, fail if stderr contains keys outside Expected.
}

func (o StderrKV) Name() string { return "StderrKV" }

func (o StderrKV) Verify(act Actual) Result {
	if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: formatKVMap(o.Expected),
			Actual:   fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr)),
		}
	}

	parsed := ParseKV(string(act.Stderr))
	keys := make([]string, 0, len(o.Expected))
	for k := range o.Expected {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		wantV := o.Expected[k]
		gotV, ok := parsed[k]
		if !ok {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("stderr missing key %q (want %q)", k, wantV),
				Expected: formatKVMap(o.Expected),
				Actual:   string(act.Stderr),
			}
		}
		if gotV != wantV {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("stderr key %q mismatch: want %q, got %q", k, wantV, gotV),
				Expected: formatKVMap(o.Expected),
				Actual:   string(act.Stderr),
			}
		}
	}

	if o.ExactKeys && len(parsed) != len(o.Expected) {
		extra := make([]string, 0)
		for k := range parsed {
			if _, ok := o.Expected[k]; !ok {
				extra = append(extra, k)
			}
		}
		sort.Strings(extra)
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("stderr has unexpected extra keys: %v", extra),
			Expected: formatKVMap(o.Expected),
			Actual:   string(act.Stderr),
		}
	}
	return Result{Passed: true, Message: "ok"}
}

// ParseKV extracts whitespace-delimited key=value pairs from text.
func ParseKV(text string) map[string]string {
	out := make(map[string]string)
	for _, field := range strings.Fields(text) {
		idx := strings.IndexByte(field, '=')
		if idx <= 0 {
			continue
		}
		k := field[:idx]
		v := field[idx+1:]
		out[k] = v
	}
	return out
}

// NumericTol verifies numeric outputs in stdout within absolute/relative tolerances.
// Supports either positional float sequence (ExpectedValues) or key=value pairs (ExpectedKV).
type NumericTol struct {
	ExpectedValues []float64          // Whitespace-separated floats in stdout
	ExpectedKV     map[string]float64 // key=value floats in stdout
	AbsTol         float64
	RelTol         float64
	WantExit       int
}

func (o NumericTol) Name() string { return "NumericTol" }

func (o NumericTol) Verify(act Actual) Result {
	if act.ExitCode != o.WantExit {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("exit code mismatch: want %d, got %d", o.WantExit, act.ExitCode),
			Expected: fmt.Sprintf("exit=%d", o.WantExit),
			Actual:   fmt.Sprintf("exit=%d stdout=%q", act.ExitCode, previewBytes(act.Stdout, 1024)),
		}
	}

	if len(o.ExpectedKV) > 0 {
		gotKV := ParseKV(string(act.Stdout))
		keys := make([]string, 0, len(o.ExpectedKV))
		for k := range o.ExpectedKV {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			wantF := o.ExpectedKV[k]
			raw, ok := gotKV[k]
			if !ok {
				return Result{
					Passed:   false,
					Message:  fmt.Sprintf("stdout missing numeric key %q", k),
					Expected: fmt.Sprintf("%s=%g", k, wantF),
					Actual:   string(act.Stdout),
				}
			}
			gotF, err := parseIEEEFloat(raw)
			if err != nil {
				return Result{
					Passed:   false,
					Message:  fmt.Sprintf("stdout key %q has non-numeric value %q", k, raw),
					Expected: fmt.Sprintf("%s=%g", k, wantF),
					Actual:   string(act.Stdout),
				}
			}
			if !floatClose(wantF, gotF, o.AbsTol, o.RelTol) {
				return Result{
					Passed:   false,
					Message:  fmt.Sprintf("key %q out of tolerance: want %g, got %g (abs_tol=%g, rel_tol=%g)", k, wantF, gotF, o.AbsTol, o.RelTol),
					Expected: fmt.Sprintf("%s=%g", k, wantF),
					Actual:   fmt.Sprintf("%s=%g", k, gotF),
				}
			}
		}
		return Result{Passed: true, Message: "ok"}
	}

	fields := strings.Fields(string(act.Stdout))
	if len(fields) != len(o.ExpectedValues) {
		return Result{
			Passed:   false,
			Message:  fmt.Sprintf("numeric token count mismatch: want %d, got %d", len(o.ExpectedValues), len(fields)),
			Expected: fmt.Sprintf("%v", o.ExpectedValues),
			Actual:   string(act.Stdout),
		}
	}
	for i, wantF := range o.ExpectedValues {
		gotF, err := parseIEEEFloat(fields[i])
		if err != nil {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("token[%d] %q is not a valid float", i, fields[i]),
				Expected: fmt.Sprintf("%v", o.ExpectedValues),
				Actual:   string(act.Stdout),
			}
		}
		if !floatClose(wantF, gotF, o.AbsTol, o.RelTol) {
			return Result{
				Passed:   false,
				Message:  fmt.Sprintf("value[%d] out of tolerance: want %g, got %g (abs_tol=%g, rel_tol=%g)", i, wantF, gotF, o.AbsTol, o.RelTol),
				Expected: fmt.Sprintf("%v", o.ExpectedValues),
				Actual:   string(act.Stdout),
			}
		}
	}
	return Result{Passed: true, Message: "ok"}
}

func parseIEEEFloat(s string) (float64, error) {
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case "nan", "+nan", "-nan":
		return math.NaN(), nil
	case "inf", "+inf", "infinity", "+infinity":
		return math.Inf(1), nil
	case "-inf", "-infinity":
		return math.Inf(-1), nil
	}
	return strconv.ParseFloat(s, 64)
}

func floatClose(want, got, absTol, relTol float64) bool {
	if math.IsNaN(want) {
		return math.IsNaN(got)
	}
	if math.IsNaN(got) {
		return false
	}
	if math.IsInf(want, 0) || math.IsInf(got, 0) {
		return want == got
	}
	diff := math.Abs(want - got)
	scale := math.Max(math.Abs(want), math.Abs(got))
	limit := math.Max(absTol, relTol*scale)
	return diff <= limit
}

// CustomFunc wraps an arbitrary deterministic verification function as an Oracle.
type CustomFunc struct {
	Label string
	Fn    func(act Actual) Result
}

func (o CustomFunc) Name() string {
	if o.Label != "" {
		return "Custom(" + o.Label + ")"
	}
	return "CustomFunc"
}

func (o CustomFunc) Verify(act Actual) Result {
	if o.Fn == nil {
		return Result{Passed: false, Message: "nil CustomFunc oracle"}
	}
	return o.Fn(act)
}

// AllOf runs every sub-oracle in order and succeeds only if all succeed.
type AllOf struct {
	Oracles []Oracle
}

func (o AllOf) Name() string {
	names := make([]string, len(o.Oracles))
	for i, sub := range o.Oracles {
		names[i] = sub.Name()
	}
	return "AllOf(" + strings.Join(names, "+") + ")"
}

func (o AllOf) Verify(act Actual) Result {
	for _, sub := range o.Oracles {
		res := sub.Verify(act)
		if !res.Passed {
			res.Message = fmt.Sprintf("[%s] %s", sub.Name(), res.Message)
			return res
		}
	}
	return Result{Passed: true, Message: "ok"}
}

func firstByteDiff(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

func previewBytes(b []byte, maxLen int) string {
	if len(b) <= maxLen {
		return string(b)
	}
	return string(b[:maxLen]) + fmt.Sprintf("\n... (truncated %d bytes)", len(b)-maxLen)
}

func formatKVMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, " ")
}
