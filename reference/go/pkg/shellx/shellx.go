package shellx

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/buildx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

func init() {
	// Keep explicit DAG links to #03 envx and #07 pathurl.
	_ = envx.EnvEntry{}
	_ = pathurl.URL{}
}

// QuoteMode records quoting context of a word segment.
type QuoteMode uint8

const (
	QuoteNone QuoteMode = iota
	QuoteSingle
	QuoteDouble
)

// WordPart is one piece of a shell word after lexing.
type WordPart struct {
	Quote   QuoteMode
	Escaped bool // true if backslash-escaped in unquoted context
	Text    string
}

// Word is a sequence of WordParts forming a single command or redirection token.
type Word struct {
	Parts []WordPart
}

// RedirKind enumerates supported file-descriptor redirections.
type RedirKind uint8

const (
	RedirIn RedirKind = iota
	RedirOutTrunc
	RedirOutAppend
	RedirErrTrunc
	RedirErrToOut
)

// Redir represents one redirection attached to a SimpleCmd.
type Redir struct {
	Kind   RedirKind
	Target Word
}

// SimpleCmd is a single command with words and redirections.
type SimpleCmd struct {
	Words  []Word
	Redirs []Redir
}

// Pipeline is `cmd1 | cmd2 | ... | cmdN`.
type Pipeline struct {
	Stages []SimpleCmd
}

// ListOp connects two pipelines (`&&` or `||`).
type ListOp uint8

const (
	OpNone ListOp = iota
	OpAnd
	OpOr
)

// AndOrItem is one pipeline and the operator leading to the next pipeline.
type AndOrItem struct {
	Pipeline Pipeline
	NextOp   ListOp
}

// AndOrList is a chain of pipelines connected by `&&` / `||`.
type AndOrList struct {
	Items []AndOrItem
}

// ScriptAST is a parsed shell script (sequence of AndOrLists).
type ScriptAST struct {
	Lists []AndOrList
}

// SyntaxError indicates a lex/parse error (exit 2).
type SyntaxError struct {
	Msg string
}

func (e *SyntaxError) Error() string { return "minish: syntax error: " + e.Msg }

// ShellState holds mutable execution state for a shell instance.
type ShellState struct {
	Cwd        string
	Env        *mapx.Map[string, string]
	LastStatus int
	ScriptName string
	PosArgs    []string
	Stdin      *os.File
	Stdout     *os.File
	Stderr     *os.File
	Exited     bool
	ExitCode   int
}

// NewShellState initializes a ShellState from current working directory and process env.
func NewShellState(cwd string, baseEnv []string, scriptName string, posArgs []string) *ShellState {
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		} else {
			cwd = "."
		}
	}
	em := mapx.NewStringMap[string]()
	for _, raw := range baseEnv {
		eq := coreio.IndexByteString(raw, '=')
		if eq > 0 {
			em.Put(raw[:eq], raw[eq+1:])
		}
	}
	em.Put("PWD", cwd)
	return &ShellState{
		Cwd:        cwd,
		Env:        em,
		ScriptName: scriptName,
		PosArgs:    posArgs,
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
	}
}

func (s *ShellState) cloneForSubshell(inF, outF, errF *os.File) *ShellState {
	em := mapx.NewStringMapCap[string](s.Env.Len())
	s.Env.ForEach(func(k, v string) {
		em.Put(k, v)
	})
	return &ShellState{
		Cwd:        s.Cwd,
		Env:        em,
		LastStatus: s.LastStatus,
		ScriptName: s.ScriptName,
		PosArgs:    s.PosArgs,
		Stdin:      inF,
		Stdout:     outF,
		Stderr:     errF,
	}
}

func (s *ShellState) envList() []string {
	entries := s.Env.Entries()
	sortx.SortStable(entries, func(a, b mapx.Entry[string, string]) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Key + "=" + e.Value
	}
	return out
}

// --- Lexer & Parser ---

type tokKind uint8

const (
	tokWord tokKind = iota
	tokPipe
	tokAndIf
	tokOrIf
	tokSemi
	tokNewline
	tokLt
	tokGt
	tokDgt
	tokTwoGt
	tokTwoGtAndOne
	tokEOF
)

type token struct {
	kind tokKind
	word Word
	raw  string
}

func isShellWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r'
}

func isShellOpByte(b byte) bool {
	return b == '|' || b == '&' || b == ';' || b == '\n' || b == '<' || b == '>'
}

func lexScript(src string) ([]token, error) {
	var toks []token
	pos := 0
	n := len(src)

	for pos < n {
		// Skip spaces/tabs/CR and line continuations `\<newline>`.
		for pos < n {
			if isShellWS(src[pos]) {
				pos++
				continue
			}
			if src[pos] == '\\' && pos+1 < n && src[pos+1] == '\n' {
				pos += 2
				continue
			}
			if src[pos] == '\\' && pos+2 < n && src[pos+1] == '\r' && src[pos+2] == '\n' {
				pos += 3
				continue
			}
			break
		}
		if pos >= n {
			break
		}

		c := src[pos]
		if c == '#' {
			for pos < n && src[pos] != '\n' {
				pos++
			}
			continue
		}
		if c == '\n' {
			pos++
			toks = append(toks, token{kind: tokNewline, raw: "\n"})
			continue
		}
		if c == ';' {
			pos++
			toks = append(toks, token{kind: tokSemi, raw: ";"})
			continue
		}
		if c == '|' {
			if pos+1 < n && src[pos+1] == '|' {
				pos += 2
				toks = append(toks, token{kind: tokOrIf, raw: "||"})
			} else {
				pos++
				toks = append(toks, token{kind: tokPipe, raw: "|"})
			}
			continue
		}
		if c == '&' {
			if pos+1 < n && src[pos+1] == '&' {
				pos += 2
				toks = append(toks, token{kind: tokAndIf, raw: "&&"})
				continue
			}
			return nil, &SyntaxError{Msg: "unexpected '&'"}
		}
		if c == '<' {
			pos++
			toks = append(toks, token{kind: tokLt, raw: "<"})
			continue
		}
		if c == '>' {
			if pos+1 < n && src[pos+1] == '>' {
				pos += 2
				toks = append(toks, token{kind: tokDgt, raw: ">>"})
			} else {
				pos++
				toks = append(toks, token{kind: tokGt, raw: ">"})
			}
			continue
		}
		if c == '2' && pos+1 < n && src[pos+1] == '>' {
			if pos+3 < n && src[pos+2] == '&' && src[pos+3] == '1' &&
				(pos+4 >= n || isShellWS(src[pos+4]) || isShellOpByte(src[pos+4])) {
				pos += 4
				toks = append(toks, token{kind: tokTwoGtAndOne, raw: "2>&1"})
				continue
			}
			if pos+2 < n && src[pos+2] == '>' {
				return nil, &SyntaxError{Msg: "unsupported 2>> redirection"}
			}
			pos += 2
			toks = append(toks, token{kind: tokTwoGt, raw: "2>"})
			continue
		}

		// Lex Word.
		var parts []WordPart
		var litBuf []byte
		flushLit := func() {
			if len(litBuf) > 0 {
				parts = append(parts, WordPart{Quote: QuoteNone, Text: string(litBuf)})
				litBuf = litBuf[:0]
			}
		}

		for pos < n {
			b := src[pos]
			if isShellWS(b) || isShellOpByte(b) {
				break
			}
			if b == '\'' {
				flushLit()
				pos++
				start := pos
				closed := false
				for pos < n {
					if src[pos] == '\'' {
						closed = true
						break
					}
					pos++
				}
				if !closed {
					return nil, &SyntaxError{Msg: "unterminated single quote"}
				}
				parts = append(parts, WordPart{Quote: QuoteSingle, Text: src[start:pos]})
				pos++
				continue
			}
			if b == '"' {
				flushLit()
				pos++
				var dqBuf []byte
				closed := false
				for pos < n {
					ch := src[pos]
					if ch == '"' {
						closed = true
						pos++
						break
					}
					if ch == '\\' {
						if pos+1 >= n {
							return nil, &SyntaxError{Msg: "unterminated double quote"}
						}
						nxt := src[pos+1]
						if nxt == '\n' {
							pos += 2
							continue
						}
						if nxt == '\r' && pos+2 < n && src[pos+2] == '\n' {
							pos += 3
							continue
						}
						if nxt == '"' || nxt == '\\' || nxt == '$' || nxt == '`' {
							// Preserve backslash before '$' so expansion knows it's escaped!
							if nxt == '$' {
								dqBuf = append(dqBuf, '\\', '$')
							} else {
								dqBuf = append(dqBuf, nxt)
							}
							pos += 2
							continue
						}
						dqBuf = append(dqBuf, '\\', nxt)
						pos += 2
						continue
					}
					dqBuf = append(dqBuf, ch)
					pos++
				}
				if !closed {
					return nil, &SyntaxError{Msg: "unterminated double quote"}
				}
				parts = append(parts, WordPart{Quote: QuoteDouble, Text: string(dqBuf)})
				continue
			}
			if b == '\\' {
				if pos+1 < n && src[pos+1] == '\n' {
					pos += 2
					continue
				}
				if pos+2 < n && src[pos+1] == '\r' && src[pos+2] == '\n' {
					pos += 3
					continue
				}
				flushLit()
				pos++
				if pos >= n {
					return nil, &SyntaxError{Msg: "trailing backslash"}
				}
				parts = append(parts, WordPart{Quote: QuoteNone, Escaped: true, Text: src[pos : pos+1]})
				pos++
				continue
			}
			litBuf = append(litBuf, b)
			pos++
		}
		flushLit()
		toks = append(toks, token{kind: tokWord, word: Word{Parts: parts}})
	}

	toks = append(toks, token{kind: tokEOF})
	return toks, nil
}

// ParseScript parses src into a ScriptAST.
func ParseScript(src string) (ScriptAST, error) {
	toks, err := lexScript(src)
	if err != nil {
		return ScriptAST{}, err
	}
	pos := 0
	peek := func() token { return toks[pos] }
	skipNL := func() {
		for toks[pos].kind == tokNewline {
			pos++
		}
	}

	parseSimple := func() (SimpleCmd, error) {
		var cmd SimpleCmd
		for {
			tk := peek()
			switch tk.kind {
			case tokWord:
				cmd.Words = append(cmd.Words, tk.word)
				pos++
			case tokLt, tokGt, tokDgt, tokTwoGt:
				pos++
				tgt := peek()
				if tgt.kind != tokWord {
					return cmd, &SyntaxError{Msg: "expected filename after redirection " + tk.raw}
				}
				pos++
				var rk RedirKind
				switch tk.kind {
				case tokLt:
					rk = RedirIn
				case tokGt:
					rk = RedirOutTrunc
				case tokDgt:
					rk = RedirOutAppend
				case tokTwoGt:
					rk = RedirErrTrunc
				}
				cmd.Redirs = append(cmd.Redirs, Redir{Kind: rk, Target: tgt.word})
			case tokTwoGtAndOne:
				pos++
				cmd.Redirs = append(cmd.Redirs, Redir{Kind: RedirErrToOut})
			default:
				if len(cmd.Words) == 0 && len(cmd.Redirs) == 0 {
					return cmd, &SyntaxError{Msg: "unexpected token " + tk.raw}
				}
				return cmd, nil
			}
		}
	}

	parsePipeline := func() (Pipeline, error) {
		var pl Pipeline
		first, err := parseSimple()
		if err != nil {
			return pl, err
		}
		pl.Stages = append(pl.Stages, first)
		for peek().kind == tokPipe {
			pos++
			skipNL()
			nxt, err := parseSimple()
			if err != nil {
				return pl, err
			}
			pl.Stages = append(pl.Stages, nxt)
		}
		return pl, nil
	}

	parseAndOr := func() (AndOrList, error) {
		var list AndOrList
		first, err := parsePipeline()
		if err != nil {
			return list, err
		}
		for {
			op := OpNone
			if peek().kind == tokAndIf {
				op = OpAnd
			} else if peek().kind == tokOrIf {
				op = OpOr
			}
			list.Items = append(list.Items, AndOrItem{Pipeline: first, NextOp: op})
			if op == OpNone {
				break
			}
			pos++
			skipNL()
			first, err = parsePipeline()
			if err != nil {
				return list, err
			}
		}
		return list, nil
	}

	var ast ScriptAST
	for {
		for peek().kind == tokNewline || peek().kind == tokSemi {
			pos++
		}
		if peek().kind == tokEOF {
			break
		}
		l, err := parseAndOr()
		if err != nil {
			return ScriptAST{}, err
		}
		ast.Lists = append(ast.Lists, l)
		if peek().kind != tokEOF && peek().kind != tokNewline && peek().kind != tokSemi {
			return ScriptAST{}, &SyntaxError{Msg: "unexpected token " + peek().raw}
		}
	}
	return ast, nil
}

// --- Variable & Glob Expansion ---

func isVarStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isVarCont(b byte) bool {
	return isVarStart(b) || (b >= '0' && b <= '9')
}

func lookupShellVar(s *ShellState, name string) string {
	if name == "?" {
		return coreio.FormatIntDecimal(int64(s.LastStatus))
	}
	if len(name) == 1 && name[0] >= '0' && name[0] <= '9' {
		idx := int(name[0] - '0')
		if idx == 0 {
			return s.ScriptName
		}
		if idx-1 < len(s.PosArgs) {
			return s.PosArgs[idx-1]
		}
		return ""
	}
	v, _ := s.Env.Get(name)
	return v
}

func expandVarsInText(text string, inDoubleQuote bool, s *ShellState) string {
	var out []byte
	i := 0
	n := len(text)
	for i < n {
		if inDoubleQuote && text[i] == '\\' && i+1 < n && text[i+1] == '$' {
			out = append(out, '$')
			i += 2
			continue
		}
		if text[i] != '$' {
			out = append(out, text[i])
			i++
			continue
		}
		if i+1 >= n {
			out = append(out, '$')
			i++
			continue
		}
		nxt := text[i+1]
		if nxt == '?' || (nxt >= '0' && nxt <= '9') {
			out = append(out, lookupShellVar(s, text[i+1:i+2])...)
			i += 2
			continue
		}
		if nxt == '{' {
			j := i + 2
			for j < n && text[j] != '}' {
				j++
			}
			if j < n {
				name := text[i+2 : j]
				out = append(out, lookupShellVar(s, name)...)
				i = j + 1
				continue
			}
		}
		if isVarStart(nxt) {
			j := i + 2
			for j < n && isVarCont(text[j]) {
				j++
			}
			out = append(out, lookupShellVar(s, text[i+1:j])...)
			i = j
			continue
		}
		out = append(out, '$')
		i++
	}
	return string(out)
}

func hasGlobChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '*' || s[i] == '?' || s[i] == '[' {
			return true
		}
	}
	return false
}

func escapeForGlob(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '*' || c == '?' || c == '[' || c == ']' || c == '\\' {
			b = append(b, '\\')
		}
		b = append(b, c)
	}
	return string(b)
}

func expandWord(w Word, s *ShellState, allowGlob bool) []string {
	hasQuote := false
	hasGlob := false
	var literalBuf []byte
	var globPatBuf []byte

	for _, p := range w.Parts {
		if p.Quote != QuoteNone {
			hasQuote = true
		}
		var expanded string
		switch p.Quote {
		case QuoteSingle:
			expanded = p.Text
			literalBuf = append(literalBuf, expanded...)
			globPatBuf = append(globPatBuf, escapeForGlob(expanded)...)
		case QuoteDouble:
			expanded = expandVarsInText(p.Text, true, s)
			literalBuf = append(literalBuf, expanded...)
			globPatBuf = append(globPatBuf, escapeForGlob(expanded)...)
		case QuoteNone:
			if p.Escaped {
				expanded = p.Text
				literalBuf = append(literalBuf, expanded...)
				globPatBuf = append(globPatBuf, escapeForGlob(expanded)...)
			} else {
				expanded = expandVarsInText(p.Text, false, s)
				literalBuf = append(literalBuf, expanded...)
				globPatBuf = append(globPatBuf, expanded...)
				if hasGlobChar(expanded) {
					hasGlob = true
				}
			}
		}
	}

	lit := string(literalBuf)
	if !hasQuote && lit == "" {
		return nil // elide unquoted empty expansion
	}
	if !allowGlob || !hasGlob {
		return []string{lit}
	}

	pat := string(globPatBuf)
	g, err := globx.CompileGlob(pat)
	if err != nil {
		return []string{lit}
	}

	// Determine whether pattern explicitly targets hidden files (basename starts with '.').
	includeHidden := false
	for i := len(pat) - 1; i >= 0; i-- {
		if pat[i] == '/' {
			if i+1 < len(pat) && pat[i+1] == '.' {
				includeHidden = true
			}
			break
		}
		if i == 0 && pat[0] == '.' {
			includeHidden = true
		}
	}

	walkRes, werr := walkx.Walk(s.Cwd, walkx.WalkOptions{
		MaxDepth:      -1,
		IncludeHidden: includeHidden,
		NoIgnore:      true,
	})
	if werr != nil {
		return []string{lit}
	}

	var matches []string
	for _, ent := range walkRes.Entries {
		if g.Match(ent.RelPath) {
			matches = append(matches, ent.RelPath)
		}
	}
	if len(matches) == 0 {
		return []string{lit}
	}
	sortx.SortStable(matches, coreio.CompareStrings)
	return matches
}

func expandRedirWord(w Word, s *ShellState) (string, error) {
	vals := expandWord(w, s, false)
	if len(vals) == 0 {
		return "", errors.New("ambiguous or empty redirection target")
	}
	return vals[0], nil
}

// --- Execution ---

// ExecScript parses and executes src against s, returning the final exit status.
func ExecScript(src string, s *ShellState) (int, error) {
	ast, err := ParseScript(src)
	if err != nil {
		_, _ = io.WriteString(s.Stderr, err.Error()+"\n")
		s.LastStatus = 2
		return 2, err
	}
	return ExecAST(ast, s)
}

// ExecAST executes a parsed ScriptAST against s.
func ExecAST(ast ScriptAST, s *ShellState) (int, error) {
	for _, list := range ast.Lists {
		if s.Exited {
			break
		}
		execAndOrList(list, s)
	}
	if s.Exited {
		return s.ExitCode, nil
	}
	return s.LastStatus, nil
}

func execAndOrList(list AndOrList, s *ShellState) {
	runNext := true
	for _, item := range list.Items {
		if s.Exited {
			return
		}
		if runNext {
			s.LastStatus = execPipeline(item.Pipeline, s)
		}
		if s.Exited {
			return
		}
		switch item.NextOp {
		case OpAnd:
			runNext = (s.LastStatus == 0)
		case OpOr:
			runNext = (s.LastStatus != 0)
		default:
			runNext = false
		}
	}
}

func isBuiltin(name string) bool {
	switch name {
	case "cd", "pwd", "export", "unset", "echo", "true", "false", "exit":
		return true
	default:
		return false
	}
}

func resolveSandboxPath(cwd, p string) string {
	if p == "/dev/null" {
		return os.DevNull
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(cwd, filepath.FromSlash(p))
}

func openStageRedirs(redirs []Redir, s *ShellState, baseIn, baseOut, baseErr *os.File) (inF, outF, errF *os.File, opened []*os.File, err error) {
	inF, outF, errF = baseIn, baseOut, baseErr
	for _, r := range redirs {
		if r.Kind == RedirErrToOut {
			errF = outF
			continue
		}
		tgt, terr := expandRedirWord(r.Target, s)
		if terr != nil {
			closeAll(opened)
			return nil, nil, nil, nil, terr
		}
		full := resolveSandboxPath(s.Cwd, tgt)
		var f *os.File
		var oerr error
		switch r.Kind {
		case RedirIn:
			f, oerr = os.Open(full)
			if oerr == nil {
				inF = f
			}
		case RedirOutTrunc:
			f, oerr = os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if oerr == nil {
				outF = f
			}
		case RedirOutAppend:
			f, oerr = os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if oerr == nil {
				outF = f
			}
		case RedirErrTrunc:
			f, oerr = os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if oerr == nil {
				errF = f
			}
		}
		if oerr != nil {
			closeAll(opened)
			return nil, nil, nil, nil, oerr
		}
		opened = append(opened, f)
	}
	return inF, outF, errF, opened, nil
}

func closeAll(files []*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

func expandCmdArgs(cmd SimpleCmd, s *ShellState) []string {
	var argv []string
	for _, w := range cmd.Words {
		argv = append(argv, expandWord(w, s, true)...)
	}
	return argv
}

func execBuiltin(argv []string, s *ShellState, inF, outF, errF *os.File) int {
	_ = inF
	name := argv[0]
	args := argv[1:]
	switch name {
	case "true":
		return 0
	case "false":
		return 1
	case "echo":
		noNL := false
		start := 0
		if len(args) > 0 && args[0] == "-n" {
			noNL = true
			start = 1
		}
		var buf []byte
		for i := start; i < len(args); i++ {
			if i > start {
				buf = append(buf, ' ')
			}
			buf = append(buf, args[i]...)
		}
		if !noNL {
			buf = append(buf, '\n')
		}
		_, _ = outF.Write(buf)
		return 0
	case "pwd":
		_, _ = io.WriteString(outF, walkx.NormalizeDisplayPath(s.Cwd)+"\n")
		return 0
	case "cd":
		target := ""
		if len(args) == 0 {
			target, _ = s.Env.Get("HOME")
			if target == "" {
				target = s.Cwd
			}
		} else {
			target = args[0]
		}
		full := resolveSandboxPath(s.Cwd, target)
		abs, err := filepath.Abs(full)
		if err != nil {
			abs = full
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			_, _ = io.WriteString(errF, "minish: cd: "+target+": no such directory\n")
			return 1
		}
		s.Cwd = abs
		s.Env.Put("PWD", abs)
		return 0
	case "export":
		if len(args) == 0 {
			entries := s.Env.Entries()
			sortx.SortStable(entries, func(a, b mapx.Entry[string, string]) int {
				return coreio.CompareStrings(a.Key, b.Key)
			})
			for _, e := range entries {
				_, _ = io.WriteString(outF, e.Key+"="+e.Value+"\n")
			}
			return 0
		}
		for _, a := range args {
			eq := coreio.IndexByteString(a, '=')
			if eq < 0 {
				if !s.Env.Has(a) {
					s.Env.Put(a, "")
				}
			} else if eq == 0 {
				_, _ = io.WriteString(errF, "minish: export: invalid identifier: "+a+"\n")
				return 1
			} else {
				s.Env.Put(a[:eq], a[eq+1:])
			}
		}
		return 0
	case "unset":
		for _, a := range args {
			s.Env.Delete(a)
		}
		return 0
	case "exit":
		code := s.LastStatus
		if len(args) > 0 {
			v, ok := coreio.ParseInt64(args[0])
			if !ok {
				_, _ = io.WriteString(errF, "minish: exit: numeric argument required: "+args[0]+"\n")
				s.Exited = true
				s.ExitCode = 2
				return 2
			}
			code = int(v & 0xFF)
		}
		s.Exited = true
		s.ExitCode = code
		return code
	}
	return 0
}

func execPipeline(pl Pipeline, s *ShellState) int {
	n := len(pl.Stages)
	if n == 0 {
		return 0
	}

	// Single standalone builtin mutates parent shell state directly.
	if n == 1 {
		argv := expandCmdArgs(pl.Stages[0], s)
		if len(argv) == 0 {
			_, _, errF, opened, rerr := openStageRedirs(pl.Stages[0].Redirs, s, s.Stdin, s.Stdout, s.Stderr)
			if rerr != nil {
				_, _ = io.WriteString(s.Stderr, "minish: "+rerr.Error()+"\n")
				return 1
			}
			_ = errF
			closeAll(opened)
			return 0
		}
		if isBuiltin(argv[0]) {
			inF, outF, errF, opened, rerr := openStageRedirs(pl.Stages[0].Redirs, s, s.Stdin, s.Stdout, s.Stderr)
			if rerr != nil {
				_, _ = io.WriteString(s.Stderr, "minish: "+rerr.Error()+"\n")
				return 1
			}
			st := execBuiltin(argv, s, inF, outF, errF)
			closeAll(opened)
			return st
		}
	}

	type pipePair struct {
		r *os.File
		w *os.File
	}
	pipes := make([]pipePair, n-1)
	for i := 0; i < n-1; i++ {
		pr, pw, err := os.Pipe()
		if err != nil {
			for j := 0; j < i; j++ {
				_ = pipes[j].r.Close()
				_ = pipes[j].w.Close()
			}
			_, _ = io.WriteString(s.Stderr, "minish: pipe: "+err.Error()+"\n")
			return 1
		}
		pipes[i] = pipePair{r: pr, w: pw}
	}

	// Track whether a pipe end was handed off to an in-process builtin goroutine
	// (so the parent must NOT close it before the goroutine finishes).
	readOwnedByBuiltin := make([]bool, n-1)
	writeOwnedByBuiltin := make([]bool, n-1)

	waitFns := make([]func() int, n)

	for i := 0; i < n; i++ {
		baseIn := s.Stdin
		if i > 0 {
			baseIn = pipes[i-1].r
		}
		baseOut := s.Stdout
		if i < n-1 {
			baseOut = pipes[i].w
		}
		baseErr := s.Stderr

		inF, outF, errF, opened, rerr := openStageRedirs(pl.Stages[i].Redirs, s, baseIn, baseOut, baseErr)
		if rerr != nil {
			_, _ = io.WriteString(s.Stderr, "minish: "+rerr.Error()+"\n")
			waitFns[i] = func() int { return 1 }
			continue
		}

		argv := expandCmdArgs(pl.Stages[i], s)
		if len(argv) == 0 {
			closeAll(opened)
			waitFns[i] = func() int { return 0 }
			continue
		}

		if isBuiltin(argv[0]) {
			// Run builtin concurrently in isolated subshell state!
			if i > 0 && inF == pipes[i-1].r {
				readOwnedByBuiltin[i-1] = true
			}
			if i < n-1 && (outF == pipes[i].w || errF == pipes[i].w) {
				writeOwnedByBuiltin[i] = true
			}
			sub := s.cloneForSubshell(inF, outF, errF)
			stageIdx := i
			var wg sync.WaitGroup
			wg.Add(1)
			var status int
			go func() {
				defer wg.Done()
				status = execBuiltin(argv, sub, inF, outF, errF)
				closeAll(opened)
				if stageIdx > 0 && readOwnedByBuiltin[stageIdx-1] {
					_ = pipes[stageIdx-1].r.Close()
				}
				if stageIdx < n-1 && writeOwnedByBuiltin[stageIdx] {
					_ = pipes[stageIdx].w.Close()
				}
			}()
			waitFns[i] = func() int {
				wg.Wait()
				return status
			}
			continue
		}

		exePath, err := buildx.ResolveExecutable(argv[0], s.Cwd)
		if err != nil {
			_, _ = io.WriteString(errF, "minish: "+argv[0]+": command not found\n")
			closeAll(opened)
			waitFns[i] = func() int { return 127 }
			continue
		}

		cmd := exec.Command(exePath, argv[1:]...)
		cmd.Dir = s.Cwd
		cmd.Env = s.envList()
		cmd.Stdin = inF
		cmd.Stdout = outF
		cmd.Stderr = errF

		if serr := cmd.Start(); serr != nil {
			_, _ = io.WriteString(errF, "minish: "+argv[0]+": "+serr.Error()+"\n")
			closeAll(opened)
			waitFns[i] = func() int { return 127 }
			continue
		}
		// Parent closes any opened redirection files immediately; child owns its inherited FDs.
		closeAll(opened)

		c := cmd
		waitFns[i] = func() int {
			werr := c.Wait()
			if werr == nil {
				return 0
			}
			var exitErr *exec.ExitError
			if errors.As(werr, &exitErr) {
				code := exitErr.ExitCode()
				if code < 0 {
					return 128 + 13
				}
				return code
			}
			return 1
		}
	}

	// CRITICAL DP-07 INVARIANT: Parent closes ALL pipe ends immediately after spawning all stages
	// (except pipe ends actively owned by an in-process builtin goroutine, which closes them on exit).
	for i := 0; i < n-1; i++ {
		if !readOwnedByBuiltin[i] {
			_ = pipes[i].r.Close()
		}
		if !writeOwnedByBuiltin[i] {
			_ = pipes[i].w.Close()
		}
	}

	lastStatus := 0
	for i := 0; i < n; i++ {
		st := waitFns[i]()
		if i == n-1 {
			lastStatus = st
		}
	}
	return lastStatus
}
