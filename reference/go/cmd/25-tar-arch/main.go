package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tarx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("tar-arch: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("tar-arch: " + msg + "\n"))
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

func openArchiveInput(path string) (*os.File, bool) {
	if path == "-" {
		return os.Stdin, false
	}
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return f, true
}

func joinOSPath(base, relPosix string) string {
	if len(base) == 0 || base == "." {
		return relPosix
	}
	if base[len(base)-1] == '/' || base[len(base)-1] == '\\' {
		return base + relPosix
	}
	return base + "/" + relPosix
}

func dirOfPosix(p string) string {
	last := -1
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			last = i
			break
		}
	}
	if last < 0 {
		return ""
	}
	return p[:last]
}

func cmdCreate(args []string) {
	outPath := ""
	mtime := uint64(0)
	var rawFiles []string
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--output" || hasPrefix(arg, "--output="):
				var val string
				if arg == "--output" {
					if i+1 >= len(args) {
						usageError("missing value for --output")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--output="):]
				}
				outPath = val
			case arg == "--mtime" || hasPrefix(arg, "--mtime="):
				var val string
				if arg == "--mtime" {
					if i+1 >= len(args) {
						usageError("missing value for --mtime")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--mtime="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok {
					usageError("invalid unsigned integer for --mtime: " + val)
				}
				mtime = v
			default:
				usageError("unknown flag for create: " + arg)
			}
			continue
		}
		rawFiles = append(rawFiles, arg)
	}

	if outPath == "" {
		usageError("create requires --output <OUT.tar>")
	}
	if len(rawFiles) == 0 {
		usageError("create requires at least one <REL_FILE>")
	}

	type createItem struct {
		diskPath string
		archPath string
	}
	items := make([]createItem, 0, len(rawFiles))
	for _, rf := range rawFiles {
		norm, err := tarx.NormalizeCreatePath(rf)
		if err != nil {
			runError(err.Error())
		}
		items = append(items, createItem{diskPath: rf, archPath: norm})
	}
	sortx.SortStable(items, func(a, b createItem) int {
		return coreio.CompareStrings(a.archPath, b.archPath)
	})

	var outFile *os.File
	closeOut := false
	if outPath == "-" {
		outFile = os.Stdout
	} else {
		f, err := os.Create(outPath)
		if err != nil {
			runError(outPath + ": " + err.Error())
		}
		outFile = f
		closeOut = true
	}

	tw := tarx.NewWriter(coreio.NewBufWriter(outFile))
	for _, it := range items {
		if err := addOneEntry(tw, it.diskPath, it.archPath, mtime); err != nil {
			if closeOut {
				_ = outFile.Close()
				_ = os.Remove(outPath)
			}
			runError(err.Error())
		}
	}
	if err := tw.Close(); err != nil {
		if closeOut {
			_ = outFile.Close()
			_ = os.Remove(outPath)
		}
		runError(err.Error())
	}
	if closeOut {
		if err := outFile.Close(); err != nil {
			runError(err.Error())
		}
	}
}

func addOneEntry(tw *tarx.Writer, diskPath, archPath string, mtime uint64) error {
	info, err := os.Stat(diskPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		dirPath := archPath
		if len(dirPath) == 0 || dirPath[len(dirPath)-1] != '/' {
			dirPath += "/"
		}
		return tw.WriteHeader(&tarx.Header{
			Path:     dirPath,
			Mode:     0o755,
			Size:     0,
			MTime:    mtime,
			Typeflag: tarx.TypeDir,
		})
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return err
	}
	defer f.Close()

	if err := tw.WriteHeader(&tarx.Header{
		Path:     archPath,
		Mode:     0o644,
		Size:     uint64(info.Size()),
		MTime:    mtime,
		Typeflag: tarx.TypeReg,
	}); err != nil {
		return err
	}
	return tw.WritePayload(coreio.NewBufReader(f))
}

func parseSingleArchiveArg(sub string, args []string) string {
	hasArg := false
	path := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for " + sub + ": " + arg)
		}
		if hasArg {
			usageError("unexpected extra argument for " + sub + ": " + arg)
		}
		hasArg = true
		path = arg
	}
	if !hasArg {
		usageError(sub + " requires <ARCHIVE.tar | ->")
	}
	return path
}

func cmdList(args []string) {
	archPath := parseSingleArchiveArg("list", args)
	f, shouldClose := openArchiveInput(archPath)
	if shouldClose {
		defer f.Close()
	}

	tr := tarx.NewReader(coreio.NewBufReader(f))
	var items []*jsonx.Value
	for {
		hdr, err := tr.NextHeader()
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		if err := tr.SkipPayload(); err != nil {
			runError(err.Error())
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("path", jsonx.StringVal(hdr.Path))
		tStr := hdr.TypeString()
		obj.ObjSet("type", jsonx.StringVal(tStr))
		obj.ObjSet("size", jsonx.UintVal(hdr.Size))
		obj.ObjSet("mode", jsonx.StringVal(tarx.ModeOctal4(hdr.Mode)))
		obj.ObjSet("mtime", jsonx.UintVal(hdr.MTime))
		if tStr == "symlink" || tStr == "hardlink" {
			obj.ObjSet("linkname", jsonx.StringVal(hdr.Linkname))
		}
		items = append(items, obj)
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, jsonx.ArrayVal(items)); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdVerify(args []string) {
	archPath := parseSingleArchiveArg("verify", args)
	f, shouldClose := openArchiveInput(archPath)
	if shouldClose {
		defer f.Close()
	}

	tr := tarx.NewReader(coreio.NewBufReader(f))
	var entries uint64
	var totalBytes uint64
	for {
		hdr, err := tr.NextHeader()
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		if _, err := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname); err != nil {
			runError(err.Error())
		}
		if err := tr.SkipPayload(); err != nil {
			runError(err.Error())
		}
		entries++
		totalBytes += hdr.Size
	}

	bw := coreio.NewBufWriter(os.Stdout)
	_ = bw.WriteString("OK entries=" + coreio.FormatUintDecimal(entries) + " bytes=" + coreio.FormatUintDecimal(totalBytes) + "\n")
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdExtractOne(args []string) {
	targetPath := ""
	hasTarget := false
	archPath := ""
	hasArch := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--path" || hasPrefix(arg, "--path="):
				var val string
				if arg == "--path" {
					if i+1 >= len(args) {
						usageError("missing value for --path")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--path="):]
				}
				targetPath = val
				hasTarget = true
			default:
				usageError("unknown flag for extract-one: " + arg)
			}
			continue
		}
		if hasArch {
			usageError("unexpected extra argument for extract-one: " + arg)
		}
		hasArch = true
		archPath = arg
	}

	if !hasTarget || !hasArch {
		usageError("extract-one requires --path <POSIX_PATH> and <ARCHIVE.tar | ->")
	}
	wantNorm, err := tarx.VerifySafePath(targetPath, tarx.TypeReg, "")
	if err != nil {
		runError("invalid --path: " + err.Error())
	}

	f, shouldClose := openArchiveInput(archPath)
	if shouldClose {
		defer f.Close()
	}

	tr := tarx.NewReader(coreio.NewBufReader(f))
	for {
		hdr, err := tr.NextHeader()
		if err == io.EOF {
			runError("path not found in archive: " + targetPath)
		}
		if err != nil {
			runError(err.Error())
		}
		entryNorm, serr := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname)
		if serr != nil {
			runError(serr.Error())
		}
		if entryNorm == wantNorm {
			if hdr.Typeflag != tarx.TypeReg && hdr.Typeflag != tarx.TypeRegA {
				runError("matching archive entry is not a regular file: " + targetPath)
			}
			bw := coreio.NewBufWriter(os.Stdout)
			if err := tr.ReadPayload(bw); err != nil {
				runError(err.Error())
			}
			return
		}
		if err := tr.SkipPayload(); err != nil {
			runError(err.Error())
		}
	}
}

func cmdExtract(args []string) {
	destDir := ""
	hasDest := false
	archPath := ""
	hasArch := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--dest" || hasPrefix(arg, "--dest="):
				var val string
				if arg == "--dest" {
					if i+1 >= len(args) {
						usageError("missing value for --dest")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--dest="):]
				}
				destDir = val
				hasDest = true
			default:
				usageError("unknown flag for extract: " + arg)
			}
			continue
		}
		if hasArch {
			usageError("unexpected extra argument for extract: " + arg)
		}
		hasArch = true
		archPath = arg
	}

	if !hasDest || !hasArch {
		usageError("extract requires --dest <DIR> and <ARCHIVE.tar | ->")
	}

	// If reading from a seekable file, pre-verify EVERY header before writing a single byte to disk.
	if archPath != "-" {
		vf, err := os.Open(archPath)
		if err != nil {
			runError(archPath + ": " + err.Error())
		}
		vtr := tarx.NewReader(coreio.NewBufReader(vf))
		for {
			hdr, err := vtr.NextHeader()
			if err == io.EOF {
				break
			}
			if err != nil {
				_ = vf.Close()
				runError(err.Error())
			}
			if _, err := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname); err != nil {
				_ = vf.Close()
				runError(err.Error())
			}
			if err := vtr.SkipPayload(); err != nil {
				_ = vf.Close()
				runError(err.Error())
			}
		}
		_ = vf.Close()
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		runError(destDir + ": " + err.Error())
	}

	f, shouldClose := openArchiveInput(archPath)
	if shouldClose {
		defer f.Close()
	}

	tr := tarx.NewReader(coreio.NewBufReader(f))
	for {
		hdr, err := tr.NextHeader()
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		cleanRel, serr := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname)
		if serr != nil {
			runError(serr.Error())
		}
		if cleanRel == "." {
			if err := tr.SkipPayload(); err != nil {
				runError(err.Error())
			}
			continue
		}

		outPath := joinOSPath(destDir, cleanRel)
		switch hdr.Typeflag {
		case tarx.TypeDir:
			if err := os.MkdirAll(outPath, 0o755); err != nil {
				runError(outPath + ": " + err.Error())
			}
			if err := tr.SkipPayload(); err != nil {
				runError(err.Error())
			}
		case tarx.TypeReg, tarx.TypeRegA:
			if parent := dirOfPosix(cleanRel); len(parent) > 0 {
				if err := os.MkdirAll(joinOSPath(destDir, parent), 0o755); err != nil {
					runError(err.Error())
				}
			}
			if err := writeExtractedFile(tr, outPath); err != nil {
				runError(outPath + ": " + err.Error())
			}
		case tarx.TypeSymlink, tarx.TypeLink:
			// Safe internal link already verified inside jail; skip OS symlink creation for unprivileged Windows portability.
			if err := tr.SkipPayload(); err != nil {
				runError(err.Error())
			}
		default:
			if err := tr.SkipPayload(); err != nil {
				runError(err.Error())
			}
		}
	}
}

func writeExtractedFile(tr *tarx.Reader, outPath string) error {
	of, err := os.Create(outPath)
	if err != nil {
		return err
	}
	werr := tr.ReadPayload(coreio.NewBufWriter(of))
	cerr := of.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (create, list, verify, extract, extract-one)")
	}
	switch args[0] {
	case "create":
		cmdCreate(args[1:])
	case "list":
		cmdList(args[1:])
	case "verify":
		cmdVerify(args[1:])
	case "extract":
		cmdExtract(args[1:])
	case "extract-one":
		cmdExtractOne(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
