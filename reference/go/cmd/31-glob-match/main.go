package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("glob-match: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("glob-match: " + msg + "\n"))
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

func stripLineEnding(b []byte) string {
	n := len(b)
	if n > 0 && b[n-1] == '\n' {
		n--
	}
	if n > 0 && b[n-1] == '\r' {
		n--
	}
	return string(b[:n])
}

func openInputFile(path string, hasFile bool) (*os.File, bool) {
	if !hasFile || path == "-" {
		return os.Stdin, false
	}
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return f, true
}

func cmdMatch(args []string) {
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
			usageError("unexpected extra argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasPattern {
		usageError("match requires --pattern <PAT>")
	}
	g, err := globx.CompileGlob(pattern)
	if err != nil {
		usageError(err.Error())
	}

	f, shouldClose := openInputFile(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	for {
		raw, err := br.ReadLine()
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		line := stripLineEnding(raw)
		if len(line) == 0 {
			continue
		}
		if g.Match(line) {
			_ = bw.WriteString(line)
			_ = bw.WriteByte('\n')
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdGitignore(args []string) {
	rulesPath := ""
	hasRules := false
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
			case arg == "--rules":
				if i+1 >= len(args) {
					usageError("missing value for --rules")
				}
				i++
				rulesPath = args[i]
				hasRules = true
			case hasPrefix(arg, "--rules="):
				rulesPath = arg[len("--rules="):]
				hasRules = true
			default:
				usageError("unknown flag for gitignore: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasRules {
		usageError("gitignore requires --rules <RULES_FILE>")
	}

	rf, err := os.Open(rulesPath)
	if err != nil {
		runError(rulesPath + ": " + err.Error())
	}
	rbr := coreio.NewBufReader(rf)
	var ruleLines []string
	for {
		raw, rerr := rbr.ReadLine()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = rf.Close()
			runError(rulesPath + ": " + rerr.Error())
		}
		ruleLines = append(ruleLines, stripLineEnding(raw))
	}
	_ = rf.Close()

	set, err := globx.CompileGitignore(ruleLines)
	if err != nil {
		usageError(err.Error())
	}

	f, shouldClose := openInputFile(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	for {
		raw, err := br.ReadLine()
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		line := stripLineEnding(raw)
		if len(line) == 0 {
			continue
		}
		isDir := line[len(line)-1] == '/'
		if set.IsIgnored(line, isDir) {
			_ = bw.WriteString("IGNORED\t")
		} else {
			_ = bw.WriteString("KEPT\t")
		}
		_ = bw.WriteString(line)
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (match, gitignore)")
	}
	switch args[0] {
	case "match":
		cmdMatch(args[1:])
	case "gitignore":
		cmdGitignore(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
