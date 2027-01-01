package suites

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
)

type s95Pos struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}
type s95Range struct {
	Start s95Pos `json:"start"`
	End   s95Pos `json:"end"`
}

func s95Len(s string) int { return len(utf16.Encode([]rune(s))) }
func s95Across(line int, prefix, text string) s95Range {
	a := s95Len(prefix)
	return s95Range{s95Pos{line, a}, s95Pos{line, a + s95Len(text)}}
}
func s95Request(method string, id int, params any) []byte {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id >= 0 {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	raw, _ := json.Marshal(m)
	return s95Frame(string(raw))
}
func s95TypedResult(frame map[string]any, dst any) bool {
	v, ok := frame["result"]
	if !ok || v == nil || frame["error"] != nil {
		return false
	}
	b, e := json.Marshal(v)
	return e == nil && json.Unmarshal(b, dst) == nil
}
func s95CapabilityResult(f map[string]any) bool {
	var result struct {
		Capabilities struct {
			PositionEncoding string `json:"positionEncoding"`
			TextSync         int    `json:"textDocumentSync"`
			Hover            bool   `json:"hoverProvider"`
			Definition       bool   `json:"definitionProvider"`
			Formatting       bool   `json:"documentFormattingProvider"`
			Completion       struct {
				Triggers []string `json:"triggerCharacters"`
			} `json:"completionProvider"`
		} `json:"capabilities"`
	}
	if !s95TypedResult(f, &result) {
		return false
	}
	c := result.Capabilities
	if c.PositionEncoding != "utf-16" || c.TextSync != 2 || !c.Hover || !c.Definition || !c.Formatting {
		return false
	}
	for _, v := range c.Completion.Triggers {
		if v == "." {
			return true
		}
	}
	return false
}

// The protocol explicitly provides one publication per edit. Wait for it
// before asking the next question so asynchronous servers cannot race ahead.
func s95Await(ctx CustomRunContext, p ManagedProc, pred func([]map[string]any) bool) bool {
	deadline := time.Now().Add(s7CtxRemaining(ctx, 3*time.Second))
	for time.Now().Before(deadline) {
		// This may return complete frames plus an incomplete trailing frame.
		f, _ := s95ParseFrames(p.StdoutBytes())
		if pred(f) {
			return true
		}
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}
func s95UTF16Edits(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s95-edits")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	p, e := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 15*time.Second), "--stdio")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer func() { _ = p.Kill(); p.Wait(time.Second) }()
	fail := func(msg string) CustomRunResult {
		return CustomRunResult{Message: msg, InvocationCount: 1, ActualBytes: p.StdoutBytes(), Stderr: p.StderrBytes()}
	}
	send := func(method string, id int, params any) bool {
		_, e := p.Stdin().Write(s95Request(method, id, params))
		return e == nil
	}
	reply := func(id int) (map[string]any, bool) {
		var got map[string]any
		ok := s95Await(ctx, p, func(f []map[string]any) bool { var found bool; got, found = s95FindByID(f, float64(id)); return found })
		return got, ok
	}
	type diag struct {
		Range s95Range `json:"range"`
	}
	type pub struct {
		URI         string `json:"uri"`
		Diagnostics []diag `json:"diagnostics"`
	}
	pubs := func(f []map[string]any, uri string) []pub {
		var out []pub
		for _, v := range f {
			if v["method"] != "textDocument/publishDiagnostics" {
				continue
			}
			b, _ := json.Marshal(v["params"])
			var q pub
			if json.Unmarshal(b, &q) == nil && q.URI == uri && q.Diagnostics != nil {
				out = append(out, q)
			}
		}
		return out
	}
	awaitDiag := func(uri string, after int) (pub, int, bool) {
		var got pub
		var n int
		ok := s95Await(ctx, p, func(f []map[string]any) bool {
			v := pubs(f, uri)
			n = len(v)
			if n <= after {
				return false
			}
			got = v[n-1]
			return true
		})
		return got, n, ok
	}
	textDoc := func(uri string) map[string]any { return map[string]any{"uri": uri} }
	posParams := func(uri string, pos s95Pos) map[string]any {
		return map[string]any{"textDocument": textDoc(uri), "position": pos}
	}
	open := func(uri, src string) bool {
		return send("textDocument/didOpen", -1, map[string]any{"textDocument": map[string]any{"uri": uri, "languageId": "miniml", "version": 1, "text": src}})
	}
	if !send("initialize", 1, map[string]any{}) {
		return fail("send initialize")
	}
	ini, ok := reply(1)
	if !ok || !s95CapabilityResult(ini) {
		return fail("incorrect UTF-16 initialize capabilities")
	}
	if !send("initialized", -1, map[string]any{}) {
		return fail("send initialized")
	}
	const modURI = "file:///module.ml"
	const uri = "file:///emoji.ml"
	const modPrefix = "  (* 🚀中文 *) "
	const modDecl = "let value = 41"
	modSrc := "module Foo = struct\n" + modPrefix + modDecl + "\nend"
	const prefix = "(* 🚀中文 *) let   result = "
	value := "Foo.value"
	if !open(modURI, modSrc) || !open(uri, prefix+value) {
		return fail("didOpen write")
	}
	d, seen, ok := awaitDiag(uri, 0)
	if !ok || len(d.Diagnostics) != 0 {
		return fail("valid opened document missing clean diagnostics")
	}
	for i := 0; i < 15; i++ {
		next := []string{"false", "unknown_value", "Foo.value"}[i%3]
		if !send("textDocument/didChange", -1, map[string]any{"textDocument": map[string]any{"uri": uri, "version": i + 2}, "contentChanges": []any{map[string]any{"range": s95Across(0, prefix, value), "text": next}}}) {
			return fail("didChange write")
		}
		d, n, ok := awaitDiag(uri, seen)
		seen = n
		if !ok {
			return fail(fmt.Sprintf("edit %d missing diagnostics", i+1))
		}
		if next == "unknown_value" {
			want := s95Across(0, prefix, next)
			good := false
			for _, diag := range d.Diagnostics {
				if diag.Range == want {
					good = true
				}
			}
			if !good {
				return fail(fmt.Sprintf("edit %d missing post-emoji diagnostic at %+v (got %+v)", i+1, want, d.Diagnostics))
			}
		} else {
			if len(d.Diagnostics) != 0 {
				return fail(fmt.Sprintf("valid edit %d yielded diagnostics: %+v", i+1, d.Diagnostics))
			}
			id := 10 + i
			pos := s95Pos{0, s95Len("(* 🚀中文 *) let   re")}
			if !send("textDocument/hover", id, posParams(uri, pos)) {
				return fail("hover write")
			}
			f, ok := reply(id)
			var h struct {
				Contents struct{ Kind, Value string } `json:"contents"`
			}
			typ := "int"
			if next == "false" {
				typ = "bool"
			}
			if !ok || !s95TypedResult(f, &h) || h.Contents.Kind != "markdown" || !regexp.MustCompile(`\b`+typ+`\b`).MatchString(h.Contents.Value) {
				return fail(fmt.Sprintf("edit %d expected %s hover, got %v", i+1, typ, f))
			}
		}
		value = next
	}
	// Both source and target definition coordinates occur AFTER supplementary
	// characters. A server may highlight the declaration or just its identifier.
	if !send("textDocument/definition", 30, posParams(uri, s95Pos{0, s95Len(prefix + "Foo.va")})) {
		return fail("definition write")
	}
	f, ok := reply(30)
	var loc struct {
		URI   string   `json:"uri"`
		Range s95Range `json:"range"`
	}
	decl := s95Across(1, modPrefix, modDecl)
	name := s95Across(1, modPrefix+"let ", "value")
	if !ok || !s95TypedResult(f, &loc) || loc.URI != modURI || (loc.Range != decl && loc.Range != name) {
		return fail(fmt.Sprintf("definition expected %s %+v or %+v, got %+v", modURI, decl, name, loc))
	}
	// The final document lacks a trailing newline, so its full UTF-16 end
	// cannot be accidentally inferred from line count alone.
	if !send("textDocument/formatting", 31, map[string]any{"textDocument": textDoc(uri), "options": map[string]any{"tabSize": 2, "insertSpaces": true}}) {
		return fail("formatting write")
	}
	f, ok = reply(31)
	var edits []struct {
		Range   s95Range `json:"range"`
		NewText string   `json:"newText"`
	}
	if !ok || !s95TypedResult(f, &edits) || len(edits) != 1 || edits[0].Range != s95Across(0, "", prefix+value) || !reflect.DeepEqual(strings.Fields(edits[0].NewText), strings.Fields(prefix+value)) {
		return fail(fmt.Sprintf("wrong full-document formatting: %+v", edits))
	}
	if !send("shutdown", 40, nil) {
		return fail("shutdown write")
	}
	f, ok = reply(40)
	v, exists := f["result"]
	if !ok || !exists || v != nil {
		return fail("shutdown must return null")
	}
	if !send("textDocument/hover", 41, posParams(uri, s95Pos{0, 0})) {
		return fail("post-shutdown write")
	}
	f, ok = reply(41)
	errObj, _ := f["error"].(map[string]any)
	if !ok || errObj["code"] != float64(-32600) {
		return fail("post-shutdown request did not return InvalidRequest")
	}
	if !send("exit", -1, nil) {
		return fail("exit write")
	}
	_ = p.Stdin().Close()
	o := p.Wait(s7CtxRemaining(ctx, 5*time.Second))
	if o.ExitCode != 0 {
		return s8Fail("graceful exit failed", 1, o.PeakRSSBytes, o.Duration, o)
	}
	return CustomRunResult{Passed: true, ExitCode: 0, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1, Message: "15 individually verified UTF-16 edits, ten typed hovers, five exact error ranges, exact definition/formatting, clean shutdown"}
}

func s95Drip(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s95-drip")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	p, e := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 15*time.Second), "--stdio")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer func() { _ = p.Kill(); p.Wait(time.Second) }()
	// Drip both header and body one byte per write, including an actual UTF-8
	// supplementary character inside the JSON. Do not give the server EOF until
	// it has produced a correctly framed response.
	for _, ch := range s95Request("initialize", 1, map[string]any{"clientInfo": map[string]any{"name": "🚀"}}) {
		if _, e = p.Stdin().Write([]byte{ch}); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		time.Sleep(time.Millisecond)
	}
	if !s95Await(ctx, p, func(f []map[string]any) bool { x, ok := s95FindByID(f, 1); return ok && s95CapabilityResult(x) }) {
		return CustomRunResult{Message: "no valid initialize response to dripped frame", ActualBytes: p.StdoutBytes(), Stderr: p.StderrBytes(), InvocationCount: 1}
	}
	// Also coalesce complete notification frames in a single write.
	combined := append(s95Request("initialized", -1, map[string]any{}), s95Request("exit", -1, nil)...)
	if _, e = p.Stdin().Write(combined); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	_ = p.Stdin().Close()
	o := p.Wait(s7CtxRemaining(ctx, 5*time.Second))
	if o.ExitCode != 1 {
		return s8Fail("exit before shutdown must return 1 after dripped/coalesced frames", 1, o.PeakRSSBytes, o.Duration, o)
	}
	return CustomRunResult{Passed: true, ExitCode: 1, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1, Message: "dripped UTF-8 body/header, then coalesced notification frames"}
}
