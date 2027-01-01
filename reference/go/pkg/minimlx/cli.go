package minimlx

import (
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

var _ = clispec.FlagSpec{}

// CLI executes the miniml-tc command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: miniml-tc <check|infer> [FLAGS] <FILE...>\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "check":
		return cliCheck(rest, stdout, stderr)
	case "infer":
		return cliInfer(rest, stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "miniml-tc: unknown subcommand: "+sub+"\n")
		return 2
	}
}

func cliCheck(args []string, stdout, stderr io.Writer) int {
	format := "text"
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--format":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "miniml-tc: --format requires a value\n")
				return 2
			}
			i++
			format = args[i]
			if format != "json" && format != "sarif" && format != "text" {
				_, _ = io.WriteString(stderr, "miniml-tc: invalid --format: "+format+"\n")
				return 2
			}
		default:
			if strings.HasPrefix(a, "-") {
				_, _ = io.WriteString(stderr, "miniml-tc: unknown flag: "+a+"\n")
				return 2
			}
			files = append(files, a)
		}
	}
	if len(files) == 0 {
		_, _ = io.WriteString(stderr, "miniml-tc: missing input file(s)\n")
		return 2
	}

	allOK := true
	var allBindings []BindingType
	var allDiags []Diagnostic
	var sources []*diagx.SourceFile
	var bundles []*diagx.DiagnosticBundle

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			_, _ = io.WriteString(stderr, "miniml-tc: "+err.Error()+"\n")
			return 1
		}
		res := TypeCheck(f, string(raw))
		if !res.OK {
			allOK = false
		}
		allBindings = append(allBindings, res.Bindings...)
		allDiags = append(allDiags, res.Diagnostics...)

		sf, serr := diagx.NewSourceFile(f, raw)
		if serr == nil {
			b := &diagx.DiagnosticBundle{File: f}
			for _, d := range res.Diagnostics {
				msg := d.Message
				b.Diagnostics = append(b.Diagnostics, diagx.Diagnostic{
					Severity: d.Severity,
					Code:     d.Code,
					Message:  msg,
					Spans: []diagx.Span{
						{Start: d.ByteSpan.Start, End: d.ByteSpan.End, Primary: true},
					},
				})
			}
			sources = append(sources, sf)
			bundles = append(bundles, b)
		}
	}

	switch format {
	case "json":
		root := jsonx.ObjectVal()
		root.ObjSet("ok", jsonx.BoolVal(allOK))
		bArr := make([]*jsonx.Value, len(allBindings))
		for i, b := range allBindings {
			bo := jsonx.ObjectVal()
			bo.ObjSet("name", jsonx.StringVal(b.Name))
			bo.ObjSet("type", jsonx.StringVal(b.Type))
			bArr[i] = bo
		}
		root.ObjSet("bindings", jsonx.ArrayVal(bArr))
		dArr := make([]*jsonx.Value, len(allDiags))
		for i, d := range allDiags {
			do := jsonx.ObjectVal()
			do.ObjSet("code", jsonx.StringVal(d.Code))
			do.ObjSet("severity", jsonx.StringVal(d.Severity))
			do.ObjSet("message", jsonx.StringVal(d.Message))
			sp := jsonx.ObjectVal()
			sp.ObjSet("file", jsonx.StringVal(d.Span.File))
			sp.ObjSet("start_line", jsonx.IntVal(int64(d.Span.StartLine)))
			sp.ObjSet("start_col", jsonx.IntVal(int64(d.Span.StartCol)))
			sp.ObjSet("end_line", jsonx.IntVal(int64(d.Span.EndLine)))
			sp.ObjSet("end_col", jsonx.IntVal(int64(d.Span.EndCol)))
			do.ObjSet("span", sp)
			if d.Counterexample != "" {
				do.ObjSet("counterexample", jsonx.StringVal(d.Counterexample))
			}
			dArr[i] = do
		}
		root.ObjSet("diagnostics", jsonx.ArrayVal(dArr))
		enc, _ := jsonx.EncodeCompact(root)
		_, _ = stdout.Write(append(enc, '\n'))

	case "sarif":
		if len(sources) > 0 {
			sar := diagx.RenderSARIF(sources[0], bundles[0], 4)
			enc, _ := jsonx.EncodeCompact(sar)
			_, _ = stdout.Write(append(enc, '\n'))
		}

	case "text":
		bw := coreio.NewBufWriter(stdout)
		for i := range sources {
			if len(bundles[i].Diagnostics) > 0 {
				_ = diagx.RenderText(sources[i], bundles[i], diagx.TextOptions{TabWidth: 4}, bw)
			}
		}
		_ = bw.Flush()
		if allOK && len(allDiags) == 0 {
			_, _ = io.WriteString(stdout, "ok\n")
		}
	}

	if !allOK {
		return 1
	}
	return 0
}

func cliInfer(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		_, _ = io.WriteString(stderr, "usage: miniml-tc infer <FILE>\n")
		return 2
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		_, _ = io.WriteString(stderr, "miniml-tc: "+err.Error()+"\n")
		return 1
	}
	res := TypeCheck(args[0], string(raw))
	if !res.OK {
		for _, d := range res.Diagnostics {
			_, _ = io.WriteString(stderr, d.Code+": "+d.Message+"\n")
		}
		return 1
	}
	for _, b := range res.Bindings {
		_, _ = io.WriteString(stdout, b.Name+" : "+b.Type+"\n")
	}
	return 0
}
