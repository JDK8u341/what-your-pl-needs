package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/xmlx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("xml-stream: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("xml-stream: " + msg + "\n"))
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

func openInput(path string, hasFile bool) (*os.File, bool) {
	if !hasFile || path == "-" {
		return os.Stdin, false
	}
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return f, true
}

func parsePosInt(valStr, flagName string) int {
	v, ok := coreio.ParseUint64(valStr)
	if !ok || v == 0 || v > 1<<30 {
		usageError("invalid positive integer for " + flagName + ": " + valStr)
	}
	return int(v)
}

func cmdValidate(args []string) {
	opts := xmlx.Options{
		MaxDepth:            xmlx.DefaultMaxDepth,
		MaxEntityExpansions: xmlx.DefaultMaxEntityExpansions,
		MaxEntityBytes:      xmlx.DefaultMaxEntityBytes,
	}
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--max-depth" || hasPrefix(arg, "--max-depth="):
				var val string
				if arg == "--max-depth" {
					if i+1 >= len(args) {
						usageError("missing value for --max-depth")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-depth="):]
				}
				opts.MaxDepth = parsePosInt(val, "--max-depth")
			case arg == "--max-entity-expansions" || hasPrefix(arg, "--max-entity-expansions="):
				var val string
				if arg == "--max-entity-expansions" {
					if i+1 >= len(args) {
						usageError("missing value for --max-entity-expansions")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-entity-expansions="):]
				}
				opts.MaxEntityExpansions = parsePosInt(val, "--max-entity-expansions")
			case arg == "--max-entity-bytes" || hasPrefix(arg, "--max-entity-bytes="):
				var val string
				if arg == "--max-entity-bytes" {
					if i+1 >= len(args) {
						usageError("missing value for --max-entity-bytes")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-entity-bytes="):]
				}
				opts.MaxEntityBytes = parsePosInt(val, "--max-entity-bytes")
			default:
				usageError("unknown flag for validate: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	p := xmlx.NewPullParser(coreio.NewBufReader(f), opts)
	for {
		_, eof, err := p.NextEvent()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
	}
	elems, maxD, nsCount := p.Stats()
	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteString("elements=" + coreio.FormatUintDecimal(elems) +
		" max_depth=" + coreio.FormatUintDecimal(uint64(maxD)) +
		" namespaces=" + coreio.FormatUintDecimal(uint64(nsCount)) + "\n")
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdEvents(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for events: " + arg)
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	p := xmlx.NewPullParser(coreio.NewBufReader(f), xmlx.Options{})
	w := coreio.NewBufWriter(os.Stdout)
	for {
		ev, eof, err := p.NextEvent()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
		line, err := jsonx.EncodeCompact(xmlx.EventToJSON(ev))
		if err != nil {
			runError(err.Error())
		}
		if err := w.WriteBytes(line); err != nil {
			runError(err.Error())
		}
		if err := w.WriteByte('\n'); err != nil {
			runError(err.Error())
		}
	}
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdC14N(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for c14n: " + arg)
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	if err := xmlx.Canonicalize(coreio.NewBufReader(f), coreio.NewBufWriter(os.Stdout), xmlx.Options{}); err != nil {
		runError(err.Error())
	}
}

func splitQueryPath(path string) ([]string, bool) {
	if len(path) < 2 || path[0] != '/' {
		return nil, false
	}
	var segs []string
	pos := 1
	for {
		rel := coreio.IndexByteString(path[pos:], '/')
		if rel < 0 {
			seg := path[pos:]
			if len(seg) == 0 {
				return nil, false
			}
			segs = append(segs, seg)
			break
		}
		seg := path[pos : pos+rel]
		if len(seg) == 0 {
			return nil, false
		}
		segs = append(segs, seg)
		pos += rel + 1
	}
	return segs, true
}

func pathMatches(stack, target []string) bool {
	if len(stack) != len(target) {
		return false
	}
	for i := range target {
		if stack[i] != target[i] {
			return false
		}
	}
	return true
}

func cmdQueryPath(args []string) {
	queryPath := ""
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--path":
				if i+1 >= len(args) {
					usageError("missing value for --path")
				}
				i++
				queryPath = args[i]
			case hasPrefix(arg, "--path="):
				queryPath = arg[len("--path="):]
			default:
				usageError("unknown flag for query-path: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	targetSegs, ok := splitQueryPath(queryPath)
	if !ok {
		usageError("invalid --path (must start with '/' and contain non-empty local names): " + queryPath)
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	p := xmlx.NewPullParser(coreio.NewBufReader(f), xmlx.Options{})
	w := coreio.NewBufWriter(os.Stdout)
	var localStack []string
	capturing := false
	captureDepth := 0
	var capBuf []byte

	for {
		ev, eof, err := p.NextEvent()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
		switch ev.Kind {
		case xmlx.EventStart:
			localStack = append(localStack, ev.Local)
			if !capturing && pathMatches(localStack, targetSegs) {
				capturing = true
				captureDepth = len(localStack)
				capBuf = capBuf[:0]
			}
		case xmlx.EventText, xmlx.EventCDATA:
			if capturing {
				for i := 0; i < len(ev.Value); i++ {
					b := ev.Value[i]
					if b == '\r' || b == '\n' {
						capBuf = append(capBuf, ' ')
					} else {
						capBuf = append(capBuf, b)
					}
				}
			}
		case xmlx.EventEnd:
			if capturing && len(localStack) == captureDepth {
				if err := w.WriteBytes(capBuf); err != nil {
					runError(err.Error())
				}
				if err := w.WriteByte('\n'); err != nil {
					runError(err.Error())
				}
				capturing = false
				capBuf = capBuf[:0]
			}
			if len(localStack) > 0 {
				localStack = localStack[:len(localStack)-1]
			}
		}
	}
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (validate, events, c14n, query-path)")
	}
	switch args[0] {
	case "validate":
		cmdValidate(args[1:])
	case "events":
		cmdEvents(args[1:])
	case "c14n":
		cmdC14N(args[1:])
	case "query-path":
		cmdQueryPath(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
