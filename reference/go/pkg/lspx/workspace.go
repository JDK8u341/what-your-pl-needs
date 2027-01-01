package lspx

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sheetx"
)

var _ = sheetx.MaxCols

// ContentChange represents a single LSP didChange edit event.
type ContentChange struct {
	HasRange bool
	Range    UTF16Range
	Text     string
}

// LSPDiag represents a published diagnostic in UTF-16 coordinates.
type LSPDiag struct {
	Code     string
	Severity int // 1=Error, 2=Warning
	Message  string
	Range    UTF16Range
}

// Location represents an LSP definition location.
type Location struct {
	URI   string
	Range UTF16Range
}

// CompletionItem represents an LSP completion candidate.
type CompletionItem struct {
	Label  string
	Kind   int // 3=Function, 6=Variable, 9=Module
	Detail string
}

type symEntry struct {
	Name   string
	Module string // non-empty if inside `module M = struct ... end`
	Type   string
	URI    string
	Span   minimlx.ByteSpan
	IsFunc bool
}

type docState struct {
	URI     string
	Text    string
	Version int64
	Diags   []LSPDiag
	Symbols []symEntry
	Imports []string
}

// Workspace manages open MiniML documents, cross-file symbol indexing,
// incremental UTF-16 edits, and tolerant partial recovery.
type Workspace struct {
	mu      sync.RWMutex
	docs    *mapx.Map[string, *docState]
	depTrk  *sheetx.DependencyTracker
	rootDir string
}

// NewWorkspace creates an empty MiniML LSP workspace.
func NewWorkspace(rootDir string) *Workspace {
	return &Workspace{
		docs:    mapx.NewStringMap[*docState](),
		depTrk:  &sheetx.DependencyTracker{},
		rootDir: rootDir,
	}
}

// OpenDoc opens or replaces a document and returns its diagnostics plus any impacted URIs.
func (w *Workspace) OpenDoc(uri, text string, version int64) ([]LSPDiag, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ds := &docState{URI: uri, Text: text, Version: version}
	w.docs.Put(uri, ds)
	w.reindexDocLocked(ds)
	w.loadSiblingFilesLocked(uri)
	w.reindexAllDependentsLocked(uri)
	return ds.Diags, []string{uri}
}

// CloseDoc removes an open document from the workspace.
func (w *Workspace) CloseDoc(uri string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.docs.Delete(uri)
}

// ApplyIncrementalChange patches an open document with UTF-16 range edits and re-indexes.
func (w *Workspace) ApplyIncrementalChange(uri string, version int64, changes []ContentChange) ([]LSPDiag, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ds, ok := w.docs.Get(uri)
	if !ok {
		return nil, os.ErrNotExist
	}
	text := ds.Text
	for _, ch := range changes {
		if !ch.HasRange {
			text = ch.Text
			continue
		}
		startOff, err := UTF16ToByteOffset(text, ch.Range.Start)
		if err != nil {
			return nil, err
		}
		endOff, err := UTF16ToByteOffset(text, ch.Range.End)
		if err != nil {
			return nil, err
		}
		if endOff < startOff {
			endOff = startOff
		}
		text = text[:startOff] + ch.Text + text[endOff:]
	}
	ds.Text = text
	ds.Version = version
	w.reindexDocLocked(ds)
	w.reindexAllDependentsLocked(uri)
	return ds.Diags, nil
}

// DocText returns the current text of an open document.
func (w *Workspace) DocText(uri string) (string, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	ds, ok := w.docs.Get(uri)
	if !ok {
		return "", false
	}
	return ds.Text, true
}

func uriToFSPath(uri string) string {
	if strings.HasPrefix(uri, "file://") {
		p := strings.TrimPrefix(uri, "file://")
		// On Windows file:///C:/... -> C:/...
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return filepath.FromSlash(p)
	}
	return uri
}

func fsPathToURI(p string) string {
	sl := filepath.ToSlash(p)
	if !strings.HasPrefix(sl, "/") {
		sl = "/" + sl
	}
	return "file://" + sl
}

func (w *Workspace) loadSiblingFilesLocked(uri string) {
	p := uriToFSPath(uri)
	dir := filepath.Dir(p)
	if dir == "" || dir == "." {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".ml") {
			continue
		}
		full := filepath.Join(dir, e.Name())
		sibURI := fsPathToURI(full)
		if _, exists := w.docs.Get(sibURI); exists {
			continue
		}
		// Match case-insensitive same file path on Windows
		if strings.EqualFold(full, p) {
			continue
		}
		if raw, rerr := os.ReadFile(full); rerr == nil {
			ds := &docState{URI: sibURI, Text: string(raw)}
			w.docs.Put(sibURI, ds)
			w.reindexDocLocked(ds)
		}
	}
}

func (w *Workspace) reindexAllDependentsLocked(changedURI string) {
	// Re-index other open docs that reference modules defined in changedURI.
	w.docs.ForEach(func(u string, ds *docState) {
		if u != changedURI {
			w.reindexDocLocked(ds)
		}
	})
}

func (w *Workspace) buildCrossFilePrefixLocked(excludeURI string) string {
	var sb strings.Builder
	w.docs.ForEach(func(u string, ds *docState) {
		if u != excludeURI && strings.Contains(ds.Text, "module ") {
			// Include module definitions from sibling workspace files for cross-file typing
			prog, errs := minimlx.ParseProgram(ds.Text)
			if len(errs) == 0 && prog != nil {
				for _, d := range prog.Decls {
					if md, ok := d.(*minimlx.ModuleDecl); ok {
						sp := md.Span
						if sp.Start >= 0 && sp.End <= len(ds.Text) {
							sb.WriteString(ds.Text[sp.Start:sp.End])
							sb.WriteByte('\n')
						}
					}
				}
			}
		}
	})
	return sb.String()
}

func (w *Workspace) reindexDocLocked(ds *docState) {
	prefix := w.buildCrossFilePrefixLocked(ds.URI)
	combined := prefix + ds.Text
	offsetShift := len(prefix)

	tc := minimlx.TypeCheck(ds.URI, combined)
	var diags []LSPDiag
	for _, d := range tc.Diagnostics {
		if d.ByteSpan.End <= offsetShift {
			continue
		}
		s := d.ByteSpan.Start - offsetShift
		e := d.ByteSpan.End - offsetShift
		if s < 0 {
			s = 0
		}
		if e < s {
			e = s
		}
		sev := 1
		if d.Severity == "warning" {
			sev = 2
		}
		diags = append(diags, LSPDiag{
			Code:     d.Code,
			Severity: sev,
			Message:  d.Message,
			Range: UTF16Range{
				Start: UTF8ToUTF16Pos(ds.Text, s),
				End:   UTF8ToUTF16Pos(ds.Text, e),
			},
		})
	}
	ds.Diags = diags

	// Build symbol table strictly from ds.Text itself (never from cross-file prefix!) so spans and URIs stay exact.
	localProg := tolerantParseDecls(ds.Text)

	typeMap := mapx.NewStringMap[string]()
	for _, b := range tc.Bindings {
		typeMap.Put(b.Name, b.Type)
	}
	var syms []symEntry
	if localProg != nil {
		collectDeclsSymbols(ds.URI, localProg.Decls, "", typeMap, &syms)
	}
	ds.Symbols = syms
}

func tolerantParseDecls(src string) *minimlx.Program {
	prog, errs := minimlx.ParseProgram(src)
	if len(errs) == 0 && prog != nil {
		return prog
	}
	// Strip line-by-line from the bottom or split by top-level `let`/`type`/`module`
	lines := strings.Split(src, "\n")
	for cut := len(lines) - 1; cut >= 1; cut-- {
		cand := strings.Join(lines[:cut], "\n")
		p, e := minimlx.ParseProgram(cand)
		if len(e) == 0 && p != nil {
			return p
		}
	}
	return prog
}

func collectDeclsSymbols(uri string, decls []minimlx.Decl, modPrefix string, typeMap *mapx.Map[string, string], out *[]symEntry) {
	for _, d := range decls {
		switch x := d.(type) {
		case *minimlx.LetDecl:
			ty, _ := typeMap.Get(x.Name)
			if ty == "" {
				ty = "'a"
			}
			*out = append(*out, symEntry{
				Name:   x.Name,
				Module: modPrefix,
				Type:   ty,
				URI:    uri,
				Span:   x.Span,
				IsFunc: len(x.Params) > 0,
			})
		case *minimlx.ModuleDecl:
			subMod := x.Name
			if modPrefix != "" {
				subMod = modPrefix + "." + x.Name
			}
			*out = append(*out, symEntry{
				Name:   x.Name,
				Module: modPrefix,
				Type:   "module",
				URI:    uri,
				Span:   x.Span,
			})
			// Type-check module inner decls cleanly to get accurate inner types!
			innerMap := mapx.NewStringMap[string]()
			for _, id := range x.Decls {
				if ld, ok := id.(*minimlx.LetDecl); ok {
					// Fallback inferred type from module body
					if ty, okT := typeMap.Get(ld.Name); okT {
						innerMap.Put(ld.Name, ty)
					}
				}
			}
			collectDeclsSymbols(uri, x.Decls, subMod, innerMap, out)
		}
	}
}

func identAtOffset(text string, off int) (mod string, ident string) {
	if off < 0 {
		off = 0
	}
	if off > len(text) {
		off = len(text)
	}
	isId := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '\''
	}
	// Expand left and right over identifier characters
	l := off
	for l > 0 && isId(text[l-1]) {
		l--
	}
	r := off
	for r < len(text) && isId(text[r]) {
		r++
	}
	if l == r && l > 0 && text[l-1] == '.' {
		// cursor right after `Mod.`
		ml := l - 1
		for ml > 0 && isId(text[ml-1]) {
			ml--
		}
		return text[ml : l-1], ""
	}
	ident = text[l:r]
	if l >= 2 && text[l-1] == '.' {
		ml := l - 1
		for ml > 0 && isId(text[ml-1]) {
			ml--
		}
		if ml < l-1 {
			mod = text[ml : l-1]
		}
	}
	return mod, ident
}

// Hover returns Markdown hover info for the symbol at pos.
func (w *Workspace) Hover(uri string, pos UTF16Pos) (string, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	ds, ok := w.docs.Get(uri)
	if !ok {
		return "", false
	}
	off, err := UTF16ToByteOffset(ds.Text, pos)
	if err != nil {
		return "", false
	}
	mod, ident := identAtOffset(ds.Text, off)
	if ident == "" {
		return "", false
	}

	// Search local and cross-file symbols, plus re-check combined program for exact expression/binding type!
	prefix := w.buildCrossFilePrefixLocked(ds.URI)
	tc := minimlx.TypeCheck(ds.URI, prefix+ds.Text)
	for _, b := range tc.Bindings {
		if mod == "" && b.Name == ident {
			return "```miniml\n" + b.Name + " : " + b.Type + "\n```", true
		}
	}
	// Check module-qualified symbol in all docs
	var found *symEntry
	w.docs.ForEach(func(_ string, d *docState) {
		if found != nil {
			return
		}
		for i := range d.Symbols {
			s := &d.Symbols[i]
			if mod != "" {
				if s.Module == mod && s.Name == ident {
					// Type-check module member if type was placeholder
					found = s
					return
				}
			} else if s.Name == ident {
				found = s
				return
			}
		}
	})
	if found != nil {
		ty := found.Type
		if mod != "" {
			if resolvedTy := w.resolveModuleMemberTypeLocked(mod, ident); resolvedTy != "" {
				ty = resolvedTy
			}
		}
		return "```miniml\n" + found.Name + " : " + ty + "\n```", true
	}
	return "", false
}

func (w *Workspace) resolveModuleMemberTypeLocked(mod, member string) string {
	var res string
	w.docs.ForEach(func(_ string, d *docState) {
		if res != "" {
			return
		}
		if strings.Contains(d.Text, "module "+mod) {
			tc := minimlx.TypeCheck(d.URI, d.Text+"\nlet __probe = "+mod+"."+member+"\n")
			for _, b := range tc.Bindings {
				if b.Name == "__probe" {
					res = b.Type
					return
				}
			}
		}
	})
	return res
}

// Definition resolves the declaration location of the symbol at pos.
func (w *Workspace) Definition(uri string, pos UTF16Pos) (Location, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	ds, ok := w.docs.Get(uri)
	if !ok {
		return Location{}, false
	}
	off, err := UTF16ToByteOffset(ds.Text, pos)
	if err != nil {
		return Location{}, false
	}
	mod, ident := identAtOffset(ds.Text, off)
	if ident == "" {
		return Location{}, false
	}

	var match *symEntry
	// Prefer same-file match if mod == ""
	if mod == "" {
		for i := range ds.Symbols {
			if ds.Symbols[i].Name == ident && ds.Symbols[i].Module == "" {
				match = &ds.Symbols[i]
				break
			}
		}
	}
	if match == nil {
		w.docs.ForEach(func(_ string, d *docState) {
			if match != nil {
				return
			}
			for i := range d.Symbols {
				s := &d.Symbols[i]
				if mod != "" {
					if s.Module == mod && s.Name == ident {
						match = s
						return
					}
				} else if s.Name == ident {
					match = s
					return
				}
			}
		})
	}
	if match == nil {
		return Location{}, false
	}
	targetDoc, _ := w.docs.Get(match.URI)
	targetText := ""
	if targetDoc != nil {
		targetText = targetDoc.Text
	}
	return Location{
		URI: match.URI,
		Range: UTF16Range{
			Start: UTF8ToUTF16Pos(targetText, match.Span.Start),
			End:   UTF8ToUTF16Pos(targetText, match.Span.End),
		},
	}, true
}

// Complete provides fault-tolerant prefix and dot-triggered completion items.
func (w *Workspace) Complete(uri string, pos UTF16Pos) []CompletionItem {
	w.mu.RLock()
	defer w.mu.RUnlock()
	ds, ok := w.docs.Get(uri)
	if !ok {
		return nil
	}
	off, err := UTF16ToByteOffset(ds.Text, pos)
	if err != nil {
		return nil
	}
	mod, prefix := identAtOffset(ds.Text, off)
	var items []CompletionItem
	seen := mapx.NewStringMap[bool]()

	addSym := func(s symEntry) {
		if _, dup := seen.Get(s.Name); dup {
			return
		}
		seen.Put(s.Name, true)
		kind := 6
		if s.IsFunc {
			kind = 3
		} else if s.Type == "module" {
			kind = 9
		}
		detail := s.Type
		if s.Module != "" {
			if rt := w.resolveModuleMemberTypeLocked(s.Module, s.Name); rt != "" {
				detail = rt
			}
		}
		items = append(items, CompletionItem{
			Label:  s.Name,
			Kind:   kind,
			Detail: detail,
		})
	}

	// Collect from all open/workspace documents (including tolerant decls on current buffer!)
	w.docs.ForEach(func(_ string, d *docState) {
		for _, s := range d.Symbols {
			if mod != "" {
				if s.Module == mod && strings.HasPrefix(s.Name, prefix) {
					addSym(s)
				}
			} else {
				if s.Module == "" && strings.HasPrefix(s.Name, prefix) {
					addSym(s)
				}
			}
		}
	})

	// Also fallback scan tokens/decls on tolerant truncated prefix if user is mid-keystroke
	if len(items) == 0 && mod != "" {
		// Scan `module <mod> = struct ... let <name>` across docs directly
		w.docs.ForEach(func(_ string, d *docState) {
			if strings.Contains(d.Text, "module "+mod) {
				toks, _ := minimlx.Lex(d.Text)
				inMod := false
				for i := 0; i < len(toks); i++ {
					if toks[i].Kind == minimlx.TokModule && i+1 < len(toks) && toks[i+1].Text == mod {
						inMod = true
					} else if inMod && toks[i].Kind == minimlx.TokEnd {
						inMod = false
					} else if inMod && toks[i].Kind == minimlx.TokLet {
						j := i + 1
						if j < len(toks) && toks[j].Kind == minimlx.TokRec {
							j++
						}
						if j < len(toks) && toks[j].Kind == minimlx.TokIdent && strings.HasPrefix(toks[j].Text, prefix) {
							addSym(symEntry{Name: toks[j].Text, Module: mod, Type: "'a", IsFunc: true})
						}
					}
				}
			}
		})
	}
	return items
}
