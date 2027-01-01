package refe2e_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const refPkgPrefix = "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/"

var canonicalPkgIDs = map[string]int{
	// Stage 1 (#01-#10)
	"coreio":  1,
	"utf8x":   2,
	"envx":    3,
	"ringbuf": 4,
	"mapx":    5,
	"sortx":   6,
	"pathurl": 7,
	"csvx":    8,
	"numx":    9,
	"tapx":    10,
	// Stage 2 (#11-#20)
	"jsonx":      11,
	"clispec":    12,
	"tomlx":      13,
	"jsonpatch":  14,
	"jsonschema": 15,
	"mustachex":  16,
	"xmlx":       17,
	"unicodex":   18,
	"diagx":      19,
	"logx":       20,
	// Stage 3 (#21-#30)
	"binx":     21,
	"crcx":     22,
	"cryptox":  23,
	"cborx":    24,
	"tarx":     25,
	"bitpackx": 26,
	"deflatex": 27,
	"pngx":     28,
	"bigintx":  29,
	"aeadx":    30,
	// Stage 4 (#31-#40)
	"globx":   31,
	"regexx":  32,
	"mdownx":  33,
	"jpathx":  34,
	"diffx":   35,
	"chronox": 36,
	"prettyx": 37,
	"graphx":  38,
	"pegx":    39,
	"triex":   40,
	// Stage 5 (#41-#50)
	"walkx":    41,
	"snapx":    42,
	"buildx":   43,
	"shellx":   44,
	"procx":    45,
	"backupx":  46,
	"walx":     47,
	"benchx":   48,
	"cdcx":     49,
	"jsonrpcx": 50,
	// Stage 6 (#51-#60)
	"dnsx":        51,
	"http1x":      52,
	"httpclientx": 53,
	"respx":       54,
	"wsx":         55,
	"proxyx":      56,
	"rudpx":       57,
	"noisex":      58,
	"mqttx":       59,
	"btx":         60,
	// Stage 7 (#61-#70)
	"crawlerx":   61,
	"resilx":     62,
	"jobqx":      63,
	"commitlogx": 64,
	"supervisex": 65,
	"swimx":      66,
	"crdtx":      67,
	"raftx":      68,
	"dynamox":    69,
	"tx2pcx":     70,
	// Stage 8 (#71-#80)
	"bptreex": 71,
	"lsmx":    72,
	"bm25x":   73,
	"colx":    74,
	"sqlx":    75,
	"mvccx":   76,
	"streamx": 77,
	"gitx":    78,
	"regx":    79,
	"pgraphx": 80,
	// Stage 9 (#81-#90)
	"tuix":    81,
	"svgx":    82,
	"rayx":    83,
	"audiox":  84,
	"sheetx":  85,
	"phys2dx": 86,
	"rv32x":   87,
	"elfx":    88,
	"shmipcx": 89,
	"ffix":    90,
	// Stage 10 (#91-#100)
	"wasmx":    91,
	"minimlx":  92,
	"minimlcc": 93,
	"cstlintx": 94,
	"lspx":     95,
	"pubgrubx": 96,
	"hermesx":  97,
	"authgwx":  98,
	"obsx":     99,
	"plforgex": 100,
}

func checkGoModZeroRequire(t *testing.T, modPath string) {
	t.Helper()
	raw, err := os.ReadFile(modPath)
	if err != nil {
		t.Fatalf("read %s: %v", modPath, err)
	}
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if trimmed == "require" || strings.HasPrefix(trimmed, "require ") || strings.HasPrefix(trimmed, "require\t") || strings.HasPrefix(trimmed, "require(") {
			t.Errorf("%s:%d contains forbidden require directive: %q", modPath, i+1, trimmed)
		}
	}
}

func isRestrictedImport(imp, relPkg string) (string, bool) {
	switch {
	case imp == "encoding" || strings.HasPrefix(imp, "encoding/"):
		return "restricted encoding/* import", true
	case imp == "hash" || strings.HasPrefix(imp, "hash/"):
		return "restricted hash/* import", true
	case imp == "regexp" || strings.HasPrefix(imp, "regexp/"):
		return "restricted regexp import", true
	case imp == "sort" || imp == "slices" || imp == "maps":
		return fmt.Sprintf("restricted stdlib %s import", imp), true
	case imp == "archive" || strings.HasPrefix(imp, "archive/"):
		return "restricted archive/* import", true
	case imp == "compress" || strings.HasPrefix(imp, "compress/"):
		return "restricted compress/* import", true
	case imp == "image" || strings.HasPrefix(imp, "image/"):
		return "restricted image/* import", true
	case imp == "crypto" || strings.HasPrefix(imp, "crypto/"):
		if imp == "crypto/rand" && relPkg == "pkg/logx" {
			return "", false
		}
		return "restricted crypto/* import (only crypto/rand in pkg/logx is allowed)", true
	case imp == "math/big":
		return "restricted math/big import", true
	case imp == "net/url":
		return "restricted net/url import", true
	case imp == "net/http" || strings.HasPrefix(imp, "net/http/"):
		return "restricted net/http* import", true
	case imp == "database" || strings.HasPrefix(imp, "database/"):
		return "restricted database/* import", true
	case imp == "html" || strings.HasPrefix(imp, "html/"):
		return "restricted html/* import", true
	case imp == "text/template" || strings.HasPrefix(imp, "text/template/"):
		return "restricted text/template import", true
	case imp == "debug" || strings.HasPrefix(imp, "debug/"):
		return "restricted debug/* import", true
	case imp == "path":
		return "restricted path import", true
	default:
		return "", false
	}
}

func TestCleanRoomAndAcyclicDAGAll100(t *testing.T) {
	// 1. Verify zero external Go dependencies in reference/go/go.mod and runner/go.mod.
	checkGoModZeroRequire(t, "go.mod")
	checkGoModZeroRequire(t, filepath.Join("..", "..", "runner", "go.mod"))

	// 2. Verify all 100 pkg/ directories map cleanly 1..100 with no unmapped dirs.
	if len(canonicalPkgIDs) != 100 {
		t.Fatalf("canonicalPkgIDs count = %d, want 100", len(canonicalPkgIDs))
	}
	seenIDs := make([]bool, 101)
	for name, id := range canonicalPkgIDs {
		if id < 1 || id > 100 {
			t.Fatalf("invalid canonical ID %d for %s", id, name)
		}
		if seenIDs[id] {
			t.Fatalf("duplicate canonical ID %d", id)
		}
		seenIDs[id] = true
	}

	pkgEntries, err := os.ReadDir("pkg")
	if err != nil {
		t.Fatalf("readdir pkg: %v", err)
	}
	foundPkgs := 0
	seenPkgDirs := make([]bool, 101)
	for _, ent := range pkgEntries {
		if !ent.IsDir() {
			t.Errorf("unexpected non-dir entry in pkg/: %s", ent.Name())
			continue
		}
		id, ok := canonicalPkgIDs[ent.Name()]
		if !ok {
			t.Errorf("unmapped package directory pkg/%s", ent.Name())
			continue
		}
		seenPkgDirs[id] = true
		foundPkgs++
	}
	if foundPkgs != 100 {
		t.Errorf("mapped pkg directory count = %d, want 100", foundPkgs)
	}
	for name, id := range canonicalPkgIDs {
		if !seenPkgDirs[id] {
			t.Errorf("missing expected package directory pkg/%s (#%02d)", name, id)
		}
	}

	// Verify all 100 cmd/<id>-<slug> directories exist.
	cmdEntries, err := os.ReadDir("cmd")
	if err != nil {
		t.Fatalf("readdir cmd: %v", err)
	}
	seenCmds := make([]bool, 101)
	cmdIDByDir := make([]int, 0)
	_ = cmdIDByDir
	foundCmds := 0
	for _, ent := range cmdEntries {
		if !ent.IsDir() {
			t.Errorf("unexpected non-dir entry in cmd/: %s", ent.Name())
			continue
		}
		dash := strings.IndexByte(ent.Name(), '-')
		if dash <= 0 {
			t.Errorf("malformed cmd dir name %q", ent.Name())
			continue
		}
		id, perr := strconv.Atoi(ent.Name()[:dash])
		if perr != nil || id < 1 || id > 100 {
			t.Errorf("invalid cmd ID in %q", ent.Name())
			continue
		}
		if seenCmds[id] {
			t.Errorf("duplicate cmd ID %d (%s)", id, ent.Name())
			continue
		}
		seenCmds[id] = true
		foundCmds++
	}
	if foundCmds != 100 {
		t.Errorf("cmd directory count = %d, want 100", foundCmds)
	}

	// 3. Parse every non-test .go file under pkg/ and cmd/ with go/parser.
	fset := token.NewFileSet()
	parsedFiles := 0

	auditFile := func(path string, isPkg bool, ownerName string, ownerID int) {
		file, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			t.Errorf("parse %s: %v", path, perr)
			return
		}
		parsedFiles++

		relDir := filepath.ToSlash(filepath.Join(func() string {
			if isPkg {
				return "pkg"
			}
			return "cmd"
		}(), ownerName))

		filepathAliases := make([]string, 0, 1)
		filepathDot := false
		netAliases := make([]string, 0, 1)
		netDot := false

		for _, impSpec := range file.Imports {
			impPath, uerr := strconv.Unquote(impSpec.Path.Value)
			if uerr != nil {
				t.Errorf("%s: bad import path %s", path, impSpec.Path.Value)
				continue
			}

			if reason, bad := isRestrictedImport(impPath, relDir); bad {
				t.Errorf("%s: %s: %q", path, reason, impPath)
			}

			// Track aliases for path/filepath and net.
			alias := ""
			if impSpec.Name != nil {
				alias = impSpec.Name.Name
			}
			if impPath == "path/filepath" {
				switch alias {
				case "":
					filepathAliases = append(filepathAliases, "filepath")
				case ".":
					filepathDot = true
				case "_":
				default:
					filepathAliases = append(filepathAliases, alias)
				}
			}
			if impPath == "net" {
				switch alias {
				case "":
					netAliases = append(netAliases, "net")
				case ".":
					netDot = true
				case "_":
				default:
					netAliases = append(netAliases, alias)
				}
			}

			// Check strict acyclic DAG for internal pkg imports.
			if strings.HasPrefix(impPath, refPkgPrefix) {
				depPkg := strings.TrimPrefix(impPath, refPkgPrefix)
				depID, ok := canonicalPkgIDs[depPkg]
				if !ok {
					t.Errorf("%s: unknown internal pkg import %q", path, impPath)
					continue
				}
				if isPkg {
					if depID >= ownerID {
						t.Errorf("DAG violation in %s (%s #%d): imports %s (#%d), must satisfy dep < id", path, ownerName, ownerID, depPkg, depID)
					}
				} else {
					if depID > ownerID {
						t.Errorf("DAG violation in %s (%s #%d): imports %s (#%d), must satisfy dep <= id", path, ownerName, ownerID, depPkg, depID)
					}
				}
			}
		}

		isDNSUnit := relDir == "pkg/dnsx" || relDir == "cmd/51-dns-wire"
		if filepathDot {
			t.Errorf("%s: dot-import of path/filepath is disallowed", path)
		}
		if isDNSUnit && netDot {
			t.Errorf("%s: dot-import of net is disallowed in DNS unit", path)
		}

		inSlice := func(xs []string, target string) bool {
			for _, x := range xs {
				if x == target {
					return true
				}
			}
			return false
		}

		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch node := n.(type) {
			case *ast.MapType:
				pos := fset.Position(node.Pos())
				t.Errorf("%s:%d: forbidden built-in map[...] type in production code", path, pos.Line)
			case *ast.SelectorExpr:
				ident, ok := node.X.(*ast.Ident)
				if !ok {
					return true
				}
				if inSlice(filepathAliases, ident.Name) && node.Sel.Name == "Match" {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d: forbidden filepath.Match call (use pkg/globx)", path, pos.Line)
				}
				if isDNSUnit && inSlice(netAliases, ident.Name) {
					if node.Sel.Name == "DefaultResolver" || strings.HasPrefix(node.Sel.Name, "Lookup") {
						pos := fset.Position(node.Pos())
						t.Errorf("%s:%d: forbidden net.%s in DNS unit", path, pos.Line, node.Sel.Name)
					}
				}
			}
			return true
		})
	}

	walkRoot := func(root string, isPkg bool) {
		werr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) < 2 {
				t.Errorf("unexpected .go file directly under %s/: %s", root, path)
				return nil
			}
			owner := parts[0]
			var ownerID int
			if isPkg {
				var ok bool
				ownerID, ok = canonicalPkgIDs[owner]
				if !ok {
					return nil
				}
			} else {
				dash := strings.IndexByte(owner, '-')
				if dash <= 0 {
					return nil
				}
				id, perr := strconv.Atoi(owner[:dash])
				if perr != nil {
					return nil
				}
				ownerID = id
			}
			auditFile(path, isPkg, owner, ownerID)
			return nil
		})
		if werr != nil {
			t.Fatalf("walk %s: %v", root, werr)
		}
	}

	walkRoot("pkg", true)
	walkRoot("cmd", false)
	if parsedFiles < 200 {
		t.Fatalf("expected at least 200 production .go files audited, got %d", parsedFiles)
	}

	// 4. Verify runner/internal/suites/ has zero anti-cheat policing (PATH stripping, binary import scanning).
	suitesDir := filepath.Join("..", "..", "runner", "internal", "suites")
	suitesFiles := 0
	werr := filepath.WalkDir(suitesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			t.Errorf("parse %s: %v", path, perr)
			return nil
		}
		suitesFiles++
		for _, impSpec := range file.Imports {
			impPath, uerr := strconv.Unquote(impSpec.Path.Value)
			if uerr != nil {
				continue
			}
			if impPath == "debug/pe" || impPath == "debug/elf" || impPath == "debug/macho" {
				t.Errorf("%s: forbidden binary import-table scanning package %q", path, impPath)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch node := n.(type) {
			case *ast.CallExpr:
				// Check os.Unsetenv("PATH") or os.Setenv("PATH", ...).
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "os" {
						if (sel.Sel.Name == "Unsetenv" || sel.Sel.Name == "Setenv") && len(node.Args) >= 1 {
							if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if v, uerr := strconv.Unquote(lit.Value); uerr == nil && v == "PATH" {
									pos := fset.Position(node.Pos())
									t.Errorf("%s:%d: forbidden PATH stripping via os.%s", path, pos.Line, sel.Sel.Name)
								}
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				// Check UnsetEnv: []string{..., "PATH", ...}
				if ident, ok := node.Key.(*ast.Ident); ok && ident.Name == "UnsetEnv" {
					ast.Inspect(node.Value, func(sub ast.Node) bool {
						if lit, ok := sub.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if v, uerr := strconv.Unquote(lit.Value); uerr == nil && v == "PATH" {
								pos := fset.Position(lit.Pos())
								t.Errorf("%s:%d: forbidden PATH stripping in UnsetEnv", path, pos.Line)
							}
						}
						return true
					})
				}
				// Check Env map literal setting "PATH": ""
				if lit, ok := node.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if k, uerr := strconv.Unquote(lit.Value); uerr == nil && k == "PATH" {
						if valLit, ok := node.Value.(*ast.BasicLit); ok && valLit.Kind == token.STRING {
							if v, verr := strconv.Unquote(valLit.Value); verr == nil && v == "" {
								pos := fset.Position(node.Pos())
								t.Errorf("%s:%d: forbidden empty PATH override", path, pos.Line)
							}
						}
					}
				}
			case *ast.AssignStmt:
				// Check env["PATH"] = ""
				for idx, lhs := range node.Lhs {
					if idxExpr, ok := lhs.(*ast.IndexExpr); ok {
						if lit, ok := idxExpr.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if k, uerr := strconv.Unquote(lit.Value); uerr == nil && k == "PATH" && idx < len(node.Rhs) {
								if valLit, ok := node.Rhs[idx].(*ast.BasicLit); ok && valLit.Kind == token.STRING {
									if v, verr := strconv.Unquote(valLit.Value); verr == nil && v == "" {
										pos := fset.Position(node.Pos())
										t.Errorf("%s:%d: forbidden PATH stripping assignment", path, pos.Line)
									}
								}
							}
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if werr != nil {
		t.Fatalf("walk %s: %v", suitesDir, werr)
	}
	if suitesFiles < 100 {
		t.Fatalf("expected at least 100 suite files audited, got %d", suitesFiles)
	}

	t.Logf("audited %d production Go files across 100 pkg + 100 cmd units and %d runner suite files cleanly", parsedFiles, suitesFiles)
}
