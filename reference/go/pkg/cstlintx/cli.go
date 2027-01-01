package cstlintx

import (
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diffx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

var _ = clispec.FlagSpec{}

// CLI executes the cst-fmtlint command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: cst-fmtlint <fmt|lint> [FLAGS] <FILE...>\n")
		return 2
	}
	switch args[0] {
	case "fmt":
		return cliFmt(args[1:], stdout, stderr)
	case "lint":
		return cliLint(args[1:], stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "cst-fmtlint: unknown subcommand: "+args[0]+"\n")
		return 2
	}
}

func cliFmt(args []string, stdout, stderr io.Writer) int {
	printWidth := 80
	check := false
	write := false
	var files []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--print-width":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "cst-fmtlint: --print-width requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "cst-fmtlint: invalid --print-width\n")
				return 2
			}
			printWidth = int(v)
		case "--check":
			check = true
		case "--write":
			write = true
		default:
			if strings.HasPrefix(a, "-") {
				_, _ = io.WriteString(stderr, "cst-fmtlint: unknown flag: "+a+"\n")
				return 2
			}
			files = append(files, a)
		}
	}
	if len(files) == 0 {
		_, _ = io.WriteString(stderr, "cst-fmtlint: missing input file(s)\n")
		return 2
	}

	hasDiff := false
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			_, _ = io.WriteString(stderr, "cst-fmtlint: "+err.Error()+"\n")
			return 1
		}
		orig := string(raw)
		fmted, err := FormatSource(orig, printWidth)
		if err != nil {
			_, _ = io.WriteString(stderr, f+": "+err.Error()+"\n")
			return 1
		}
		if check {
			if fmted != orig {
				hasDiff = true
				uDiff, _ := diffx.FormatUnified(f, f+".formatted", diffx.SplitLines([]byte(orig)), diffx.SplitLines([]byte(fmted)), 3)
				_, _ = io.WriteString(stdout, uDiff)
			}
		} else if write {
			if fmted != orig {
				tmp := f + ".tmp"
				if err := os.WriteFile(tmp, []byte(fmted), 0o644); err != nil {
					_, _ = io.WriteString(stderr, "cst-fmtlint: "+err.Error()+"\n")
					return 1
				}
				if err := os.Rename(tmp, f); err != nil {
					_ = os.Remove(tmp)
					_, _ = io.WriteString(stderr, "cst-fmtlint: "+err.Error()+"\n")
					return 1
				}
			}
		} else {
			_, _ = io.WriteString(stdout, fmted)
		}
	}
	if check && hasDiff {
		return 1
	}
	return 0
}

func cliLint(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	fix := false
	maxComp := 10
	var files []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--json":
			asJSON = true
		case "--fix":
			fix = true
		case "--max-complexity":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "cst-fmtlint: --max-complexity requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 1 {
				_, _ = io.WriteString(stderr, "cst-fmtlint: invalid --max-complexity\n")
				return 2
			}
			maxComp = int(v)
		default:
			if strings.HasPrefix(a, "-") {
				_, _ = io.WriteString(stderr, "cst-fmtlint: unknown flag: "+a+"\n")
				return 2
			}
			files = append(files, a)
		}
	}
	if len(files) == 0 {
		_, _ = io.WriteString(stderr, "cst-fmtlint: missing input file(s)\n")
		return 2
	}

	var all []LintDiagnostic
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			_, _ = io.WriteString(stderr, "cst-fmtlint: "+err.Error()+"\n")
			return 1
		}
		src := string(raw)
		opts := LintOptions{File: f, MaxComplexity: maxComp}
		if fix {
			fixed, applied, err := ApplyFixes(src, opts)
			if err != nil {
				_, _ = io.WriteString(stderr, f+": "+err.Error()+"\n")
				return 1
			}
			if applied > 0 && fixed != src {
				if err := os.WriteFile(f, []byte(fixed), 0o644); err != nil {
					_, _ = io.WriteString(stderr, "cst-fmtlint: "+err.Error()+"\n")
					return 1
				}
				src = fixed
			}
		}
		diags, err := LintSource(src, opts)
		if err != nil {
			_, _ = io.WriteString(stderr, f+": "+err.Error()+"\n")
			return 1
		}
		all = append(all, diags...)
	}

	if asJSON {
		items := make([]*jsonx.Value, len(all))
		for i, d := range all {
			o := jsonx.ObjectVal()
			o.ObjSet("rule", jsonx.StringVal(d.Rule))
			o.ObjSet("severity", jsonx.StringVal(d.Severity))
			o.ObjSet("message", jsonx.StringVal(d.Message))
			sp := jsonx.ObjectVal()
			sp.ObjSet("file", jsonx.StringVal(d.Span.File))
			sp.ObjSet("start_line", jsonx.IntVal(int64(d.Span.StartLine)))
			sp.ObjSet("start_col", jsonx.IntVal(int64(d.Span.StartCol)))
			sp.ObjSet("end_line", jsonx.IntVal(int64(d.Span.EndLine)))
			sp.ObjSet("end_col", jsonx.IntVal(int64(d.Span.EndCol)))
			o.ObjSet("span", sp)
			o.ObjSet("fixable", jsonx.BoolVal(d.Fixable))
			items[i] = o
		}
		enc, _ := jsonx.EncodeCompact(jsonx.ArrayVal(items))
		_, _ = stdout.Write(append(enc, '\n'))
	} else {
		for _, d := range all {
			_, _ = io.WriteString(stdout, d.Span.File+":"+coreio.FormatIntDecimal(int64(d.Span.StartLine))+":"+coreio.FormatIntDecimal(int64(d.Span.StartCol))+": "+d.Rule+" "+d.Message+"\n")
		}
	}
	return 0
}
