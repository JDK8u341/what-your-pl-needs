package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonpatch"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("json-patch: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("json-patch: " + msg + "\n"))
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

func readJSONFile(path string, hasFile bool) (*jsonx.Value, error) {
	var f *os.File
	if !hasFile || path == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer opened.Close()
		f = opened
	}
	raw, err := coreio.NewBufReader(f).ReadAllBounded(128 << 20)
	if err != nil {
		return nil, err
	}
	return jsonx.Parse(raw, jsonx.DefaultMaxDepth)
}

func parentDirOS(p string) string {
	lastSep := -1
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			lastSep = i
			break
		}
	}
	if lastSep < 0 {
		if len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' {
			return p[:2] + "."
		}
		return "."
	}
	if lastSep == 0 {
		return p[:1]
	}
	if lastSep == 2 && p[1] == ':' {
		return p[:3]
	}
	return p[:lastSep]
}

func writeFileAtomic(targetPath string, data []byte) error {
	dir := parentDirOS(targetPath)
	tmp, err := os.CreateTemp(dir, ".wypn-patch-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	written := 0
	for written < len(data) {
		n, werr := tmp.Write(data[written:])
		written += n
		if werr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return werr
		}
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func writeJSONStdout(v *jsonx.Value) {
	out, err := jsonx.EncodeCompact(v)
	if err != nil {
		runError(err.Error())
	}
	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteBytes(out)
	_ = w.WriteByte('\n')
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdGet(args []string) {
	hasPtr := false
	ptr := ""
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
			case arg == "--pointer":
				if i+1 >= len(args) {
					usageError("missing value for --pointer")
				}
				i++
				ptr = args[i]
				hasPtr = true
			case hasPrefix(arg, "--pointer="):
				ptr = arg[len("--pointer="):]
				hasPtr = true
			default:
				usageError("unknown flag for get: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasPtr {
		usageError("get requires --pointer <PTR>")
	}
	doc, err := readJSONFile(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	res, err := jsonpatch.ResolvePointer(doc, ptr)
	if err != nil {
		runError(err.Error())
	}
	writeJSONStdout(res)
}

func cmdApply(args []string) {
	patchPath := ""
	inPlacePath := ""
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
			case arg == "--patch":
				if i+1 >= len(args) {
					usageError("missing value for --patch")
				}
				i++
				patchPath = args[i]
			case hasPrefix(arg, "--patch="):
				patchPath = arg[len("--patch="):]
			case arg == "--in-place":
				if i+1 >= len(args) {
					usageError("missing value for --in-place")
				}
				i++
				inPlacePath = args[i]
			case hasPrefix(arg, "--in-place="):
				inPlacePath = arg[len("--in-place="):]
			default:
				usageError("unknown flag for apply: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if patchPath == "" {
		usageError("apply requires --patch <PATCH.json>")
	}
	if inPlacePath != "" && hasFile {
		usageError("cannot specify both --in-place and positional DOC.json")
	}

	patchDoc, err := readJSONFile(patchPath, true)
	if err != nil {
		runError("patch " + patchPath + ": " + err.Error())
	}

	var doc *jsonx.Value
	if inPlacePath != "" {
		doc, err = readJSONFile(inPlacePath, true)
	} else {
		doc, err = readJSONFile(filePath, hasFile)
	}
	if err != nil {
		runError(err.Error())
	}

	updated, err := jsonpatch.ApplyAtomic(doc, patchDoc)
	if err != nil {
		runError(err.Error())
	}

	out, err := jsonx.EncodeCompact(updated)
	if err != nil {
		runError(err.Error())
	}
	out = append(out, '\n')

	if inPlacePath != "" {
		// Write to an exclusive same-directory temp file ONLY after atomic patch succeeded!
		if err := writeFileAtomic(inPlacePath, out); err != nil {
			runError("atomic in-place update: " + err.Error())
		}
		return
	}

	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteBytes(out)
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdDiff(args []string) {
	if len(args) != 2 {
		usageError("usage: json-patch diff <FROM.json> <TO.json>")
	}
	fromDoc, err := readJSONFile(args[0], true)
	if err != nil {
		runError(args[0] + ": " + err.Error())
	}
	toDoc, err := readJSONFile(args[1], true)
	if err != nil {
		runError(args[1] + ": " + err.Error())
	}
	patch := jsonpatch.Diff(fromDoc, toDoc)
	writeJSONStdout(patch)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (get, apply, diff)")
	}
	switch args[0] {
	case "get":
		cmdGet(args[1:])
	case "apply":
		cmdApply(args[1:])
	case "diff":
		cmdDiff(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
