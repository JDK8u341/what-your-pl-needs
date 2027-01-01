package main

import (
	"os"
	"path/filepath"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func parseTypes(raw string, dst *[]walkx.EntryKind) bool {
	if raw == "" {
		return false
	}
	start := 0
	for i := 0; i <= len(raw); i++ {
		if i == len(raw) || raw[i] == ',' {
			part := raw[start:i]
			switch part {
			case "f":
				*dst = append(*dst, walkx.KindFile)
			case "d":
				*dst = append(*dst, walkx.KindDir)
			case "l":
				*dst = append(*dst, walkx.KindSymlink)
			default:
				return false
			}
			start = i + 1
		}
	}
	return true
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	opts := walkx.WalkOptions{
		MaxDepth: -1,
	}
	var grepPat string
	hasGrep := false
	nullDelim := false
	var roots []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			roots = append(roots, args[i+1:]...)
			break
		}
		switch {
		case a == "--hidden":
			opts.IncludeHidden = true
		case a == "--no-ignore":
			opts.NoIgnore = true
		case a == "--follow-symlinks" || a == "-L":
			opts.FollowSymlinks = true
		case a == "--null" || a == "-0":
			nullDelim = true
		case a == "--max-depth":
			if i+1 >= len(args) {
				writeErr("fswalk: --max-depth requires an integer argument")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				writeErr("fswalk: invalid --max-depth value: " + args[i])
				return 2
			}
			opts.MaxDepth = int(v)
		case a == "--type":
			if i+1 >= len(args) {
				writeErr("fswalk: --type requires an argument (f|d|l)")
				return 2
			}
			i++
			if !parseTypes(args[i], &opts.Types) {
				writeErr("fswalk: invalid --type value: " + args[i])
				return 2
			}
		case a == "--ext":
			if i+1 >= len(args) {
				writeErr("fswalk: --ext requires an extension argument")
				return 2
			}
			i++
			ext := args[i]
			if len(ext) > 0 && ext[0] == '.' {
				ext = ext[1:]
			}
			if ext == "" {
				writeErr("fswalk: empty --ext argument")
				return 2
			}
			opts.Exts = append(opts.Exts, ext)
		case a == "--grep":
			if i+1 >= len(args) {
				writeErr("fswalk: --grep requires a regex pattern")
				return 2
			}
			i++
			grepPat = args[i]
			hasGrep = true
		case len(a) > 0 && a[0] == '-' && a != "-":
			writeErr("fswalk: unknown flag: " + a)
			return 2
		default:
			roots = append(roots, a)
		}
	}

	if len(roots) > 1 {
		writeErr("fswalk: at most one ROOT path may be specified")
		return 2
	}
	root := "."
	if len(roots) == 1 {
		root = roots[0]
	}

	if hasGrep {
		re, err := regexx.Compile(grepPat, false)
		if err != nil {
			writeErr("fswalk: invalid --grep regex: " + err.Error())
			return 2
		}
		opts.Grep = re
	}

	opts.OnWarn = func(msg string) {
		writeErr(msg)
	}

	isAbsRoot := filepath.IsAbs(root)
	bw := coreio.NewBufWriter(os.Stdout)
	delim := byte('\n')
	if nullDelim {
		delim = 0
	}

	hadWarn, err := walkx.WalkStream(root, opts, func(ent walkx.Entry) error {
		outPath := ent.RelPath
		if isAbsRoot {
			outPath = ent.FullPath
		}
		if werr := bw.WriteString(outPath); werr != nil {
			return werr
		}
		return bw.WriteByte(delim)
	})
	_ = bw.Flush()

	if err != nil {
		if !hadWarn {
			writeErr("ERR root: " + walkx.NormalizeDisplayPath(root) + ": " + err.Error())
		}
		return 1
	}
	if hadWarn {
		return 1
	}
	return 0
}
