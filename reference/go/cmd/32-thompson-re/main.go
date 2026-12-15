package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("thompson-re: " + msg + "\n"))
	os.Exit(2)
}

func syntaxExit(err error) {
	if se, ok := err.(*regexx.SyntaxError); ok {
		_, _ = os.Stderr.Write([]byte(se.RenderDiag()))
	} else {
		_, _ = os.Stderr.Write([]byte("thompson-re: " + err.Error() + "\n"))
	}
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("thompson-re: " + msg + "\n"))
	os.Exit(1)
}

func hasPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func stripLineBytes(b []byte) []byte {
	n := len(b)
	if n > 0 && b[n-1] == '\n' {
		n--
	}
	if n > 0 && b[n-1] == '\r' {
		n--
	}
	return b[:n]
}

func cmdGrep(args []string) {
	caseInsens := false
	invert := false
	lineNums := false
	countOnly := false
	onlyMatching := false
	pattern := ""
	hasPattern := false
	var files []string
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--pattern":
				if i+1 >= len(args) {
					usageError("missing value for --pattern")
				}
				i++
				pattern = args[i]
				hasPattern = true
			case hasPrefix(arg, "--pattern="):
				pattern = arg[len("--pattern="):]
				hasPattern = true
			case arg[1] != '-':
				// Short flags (also allow bundled e.g. -in, -vc)
				for j := 1; j < len(arg); j++ {
					switch arg[j] {
					case 'i':
						caseInsens = true
					case 'v':
						invert = true
					case 'n':
						lineNums = true
					case 'c':
						countOnly = true
					case 'o':
						onlyMatching = true
					default:
						usageError("unknown flag -" + string(arg[j]))
					}
				}
			default:
				usageError("unknown flag for grep: " + arg)
			}
			continue
		}
		files = append(files, arg)
	}

	if !hasPattern {
		usageError("grep requires --pattern <RE>")
	}
	if onlyMatching && (invert || countOnly) {
		usageError("-o cannot be combined with -v or -c")
	}

	re, err := regexx.Compile(pattern, caseInsens)
	if err != nil {
		syntaxExit(err)
	}

	if len(files) == 0 {
		files = []string{"-"}
	}
	multiFile := len(files) >= 2

	bw := coreio.NewBufWriter(os.Stdout)
	matcher := re.NewMatcher()
	totalMatched := uint64(0)
	hadIOErr := false

	for _, fpath := range files {
		var f *os.File
		shouldClose := false
		if fpath == "-" {
			f = os.Stdin
		} else {
			opened, err := os.Open(fpath)
			if err != nil {
				_, _ = os.Stderr.Write([]byte("thompson-re: " + fpath + ": " + err.Error() + "\n"))
				hadIOErr = true
				continue
			}
			f = opened
			shouldClose = true
		}

		br := coreio.NewBufReader(f)
		lineNo := uint64(0)
		fileCount := uint64(0)
		for {
			raw, rerr := br.ReadLine()
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_, _ = os.Stderr.Write([]byte("thompson-re: " + fpath + ": " + rerr.Error() + "\n"))
				hadIOErr = true
				break
			}
			lineNo++
			line := stripLineBytes(raw)

			if onlyMatching {
				matches := re.FindAll(line)
				emitted := false
				for _, m := range matches {
					if m.End <= m.Start {
						continue
					}
					emitted = true
					if multiFile {
						_ = bw.WriteString(fpath)
						_ = bw.WriteByte(':')
					}
					if lineNums {
						_ = bw.WriteString(coreio.FormatUintDecimal(lineNo))
						_ = bw.WriteByte(':')
					}
					_ = bw.WriteBytes(line[m.Start:m.End])
					_ = bw.WriteByte('\n')
				}
				if emitted {
					fileCount++
					totalMatched++
				}
				continue
			}

			ok := matcher.Match(line)
			if invert {
				ok = !ok
			}
			if ok {
				fileCount++
				totalMatched++
				if !countOnly {
					if multiFile {
						_ = bw.WriteString(fpath)
						_ = bw.WriteByte(':')
					}
					if lineNums {
						_ = bw.WriteString(coreio.FormatUintDecimal(lineNo))
						_ = bw.WriteByte(':')
					}
					_ = bw.WriteBytes(line)
					_ = bw.WriteByte('\n')
				}
			}
		}

		if shouldClose {
			_ = f.Close()
		}

		if countOnly {
			if multiFile {
				_ = bw.WriteString(fpath)
				_ = bw.WriteByte(':')
			}
			_ = bw.WriteString(coreio.FormatUintDecimal(fileCount))
			_ = bw.WriteByte('\n')
		}
	}

	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
	if hadIOErr || totalMatched == 0 {
		os.Exit(1)
	}
}

func cmdMatch(args []string) {
	caseInsens := false
	pattern := ""
	hasPattern := false
	filePath := ""
	hasFile := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "-i":
				caseInsens = true
			case arg == "--pattern":
				if i+1 >= len(args) {
					usageError("missing value for --pattern")
				}
				i++
				pattern = args[i]
				hasPattern = true
			case hasPrefix(arg, "--pattern="):
				pattern = arg[len("--pattern="):]
				hasPattern = true
			default:
				usageError("unknown flag for match: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra argument for match: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasPattern {
		usageError("match requires --pattern <RE>")
	}
	re, err := regexx.Compile(pattern, caseInsens)
	if err != nil {
		syntaxExit(err)
	}

	var f *os.File
	if !hasFile || filePath == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(filePath)
		if err != nil {
			runError(filePath + ": " + err.Error())
		}
		defer opened.Close()
		f = opened
	}

	br := coreio.NewBufReader(f)
	var results []*jsonx.Value
	for {
		raw, rerr := br.ReadLine()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			runError(rerr.Error())
		}
		line := stripLineBytes(raw)
		obj := jsonx.ObjectVal()
		if m, ok := re.FindFirst(line); ok {
			obj.ObjSet("matched", jsonx.BoolVal(true))
			obj.ObjSet("start", jsonx.IntVal(int64(m.Start)))
			obj.ObjSet("end", jsonx.IntVal(int64(m.End)))
			grps := make([]*jsonx.Value, len(m.Groups))
			for g, span := range m.Groups {
				if span[0] < 0 {
					grps[g] = &jsonx.Value{Kind: jsonx.KindNull}
				} else {
					grps[g] = jsonx.StringVal(string(line[span[0]:span[1]]))
				}
			}
			obj.ObjSet("groups", jsonx.ArrayVal(grps))
		} else {
			obj.ObjSet("matched", jsonx.BoolVal(false))
		}
		results = append(results, obj)
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, jsonx.ArrayVal(results)); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdReplace(args []string) {
	caseInsens := false
	pattern := ""
	hasPattern := false
	tmpl := ""
	hasTmpl := false
	filePath := ""
	hasFile := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "-i":
				caseInsens = true
			case arg == "--pattern":
				if i+1 >= len(args) {
					usageError("missing value for --pattern")
				}
				i++
				pattern = args[i]
				hasPattern = true
			case hasPrefix(arg, "--pattern="):
				pattern = arg[len("--pattern="):]
				hasPattern = true
			case arg == "--with":
				if i+1 >= len(args) {
					usageError("missing value for --with")
				}
				i++
				tmpl = args[i]
				hasTmpl = true
			case hasPrefix(arg, "--with="):
				tmpl = arg[len("--with="):]
				hasTmpl = true
			default:
				usageError("unknown flag for replace: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra argument for replace: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasPattern || !hasTmpl {
		usageError("replace requires --pattern <RE> and --with <TEMPLATE>")
	}
	re, err := regexx.Compile(pattern, caseInsens)
	if err != nil {
		syntaxExit(err)
	}

	var f *os.File
	if !hasFile || filePath == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(filePath)
		if err != nil {
			runError(filePath + ": " + err.Error())
		}
		defer opened.Close()
		f = opened
	}

	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	for {
		raw, rerr := br.ReadLine()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			runError(rerr.Error())
		}
		line := stripLineBytes(raw)
		out := re.ReplaceAll(line, tmpl)
		_ = bw.WriteBytes(out)
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (grep, match, replace)")
	}
	switch args[0] {
	case "grep":
		cmdGrep(args[1:])
	case "match":
		cmdMatch(args[1:])
	case "replace":
		cmdReplace(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
