package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diffx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("myers-diff: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("myers-diff: " + msg + "\n"))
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

func readFileOrStdin(path string) ([]byte, error) {
	if path == "-" {
		return coreio.NewBufReader(os.Stdin).ReadAllBounded(128 << 20)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return coreio.NewBufReader(f).ReadAllBounded(128 << 20)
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
	tmp, err := os.CreateTemp(parentDirOS(targetPath), ".wypn-diff-*")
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

func cmdDiff(args []string) {
	contextN := 3
	labelA := ""
	hasLabelA := false
	labelB := ""
	hasLabelB := false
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
			case arg == "-U":
				if i+1 >= len(args) {
					usageError("missing value for -U")
				}
				i++
				v, ok := coreio.ParseUint64(args[i])
				if !ok || v > 100 {
					usageError("invalid -U context value (must be 0..100): " + args[i])
				}
				contextN = int(v)
			case hasPrefix(arg, "-U"):
				val := arg[2:]
				if len(val) > 0 && val[0] == '=' {
					val = val[1:]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v > 100 {
					usageError("invalid -U context value (must be 0..100): " + val)
				}
				contextN = int(v)
			case arg == "--label-a":
				if i+1 >= len(args) {
					usageError("missing value for --label-a")
				}
				i++
				labelA = args[i]
				hasLabelA = true
			case hasPrefix(arg, "--label-a="):
				labelA = arg[len("--label-a="):]
				hasLabelA = true
			case arg == "--label-b":
				if i+1 >= len(args) {
					usageError("missing value for --label-b")
				}
				i++
				labelB = args[i]
				hasLabelB = true
			case hasPrefix(arg, "--label-b="):
				labelB = arg[len("--label-b="):]
				hasLabelB = true
			default:
				usageError("unknown flag for diff: " + arg)
			}
			continue
		}
		files = append(files, arg)
	}

	if len(files) != 2 {
		usageError("diff requires exactly <FILE_A> <FILE_B>")
	}
	if !hasLabelA {
		labelA = files[0]
	}
	if !hasLabelB {
		labelB = files[1]
	}

	rawA, err := readFileOrStdin(files[0])
	if err != nil {
		usageError(files[0] + ": " + err.Error())
	}
	rawB, err := readFileOrStdin(files[1])
	if err != nil {
		usageError(files[1] + ": " + err.Error())
	}

	docA := diffx.SplitLines(rawA)
	docB := diffx.SplitLines(rawB)
	unified, hasDiff := diffx.FormatUnified(labelA, labelB, docA, docB, contextN)
	if !hasDiff {
		os.Exit(0)
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if err := bw.WriteString(unified); err != nil {
		usageError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		usageError(err.Error())
	}
	// POSIX diff convention: exit 1 when differences exist.
	os.Exit(1)
}

func cmdPatch(args []string) {
	reverse := false
	patchPath := ""
	hasPatch := false
	inPlacePath := ""
	hasInPlace := false
	targetPath := ""
	hasTarget := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "-R":
				reverse = true
			case arg == "--patch":
				if i+1 >= len(args) {
					usageError("missing value for --patch")
				}
				i++
				patchPath = args[i]
				hasPatch = true
			case hasPrefix(arg, "--patch="):
				patchPath = arg[len("--patch="):]
				hasPatch = true
			case arg == "--in-place":
				if i+1 >= len(args) {
					usageError("missing value for --in-place")
				}
				i++
				inPlacePath = args[i]
				hasInPlace = true
			case hasPrefix(arg, "--in-place="):
				inPlacePath = arg[len("--in-place="):]
				hasInPlace = true
			default:
				usageError("unknown flag for patch: " + arg)
			}
			continue
		}
		if hasTarget {
			usageError("unexpected extra argument for patch: " + arg)
		}
		hasTarget = true
		targetPath = arg
	}

	if !hasPatch {
		usageError("patch requires --patch <PATCH_FILE>")
	}
	if hasInPlace && hasTarget {
		usageError("cannot specify both --in-place and positional <TARGET>")
	}
	if !hasInPlace && !hasTarget {
		usageError("patch requires <TARGET> or --in-place <TARGET>")
	}

	// Reject same-file --patch and --in-place BEFORE touching disk.
	if hasInPlace && patchPath != "-" {
		if patchPath == inPlacePath {
			runError("--patch and --in-place cannot refer to the same file")
		}
		pInfo, pErr := os.Stat(patchPath)
		tInfo, tErr := os.Stat(inPlacePath)
		if pErr == nil && tErr == nil && os.SameFile(pInfo, tInfo) {
			runError("--patch and --in-place cannot refer to the same file")
		}
	}

	patchBytes, err := readFileOrStdin(patchPath)
	if err != nil {
		runError(patchPath + ": " + err.Error())
	}
	patch, err := diffx.ParseUnifiedPatch(patchBytes)
	if err != nil {
		runError(err.Error())
	}

	readTarget := targetPath
	if hasInPlace {
		readTarget = inPlacePath
	}
	targetBytes, err := readFileOrStdin(readTarget)
	if err != nil {
		runError(readTarget + ": " + err.Error())
	}

	patched, err := diffx.ApplyPatch(targetBytes, patch, reverse)
	if err != nil {
		runError(err.Error())
	}

	if hasInPlace {
		if err := writeFileAtomic(inPlacePath, patched); err != nil {
			runError("atomic in-place update: " + err.Error())
		}
		return
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if err := bw.WriteBytes(patched); err != nil {
		runError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (diff, patch)")
	}
	switch args[0] {
	case "diff":
		cmdDiff(args[1:])
	case "patch":
		cmdPatch(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
