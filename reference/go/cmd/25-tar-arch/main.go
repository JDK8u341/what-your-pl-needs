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

	// Pre-flight validation BEFORE touching disk:
	// 1. Every input must exist and be readable.
	// 2. Output file must not alias any input file (os.SameFile + normalized path check).
	// 3. Every archive path must fit USTAR prefix/name limits.
	var outInfo os.FileInfo
	var outStatErr error
	var outNorm string
	var outNormErr error
	if outPath != "-" {
		outInfo, outStatErr = os.Stat(outPath)
		if outStatErr == nil && outInfo.IsDir() {
			runError("output path is a directory: " + outPath)
		}
		outNorm, outNormErr = tarx.NormalizeCreatePath(outPath)
	}
	for _, it := range items {
		inInfo, err := os.Stat(it.diskPath)
		if err != nil {
			runError(it.diskPath + ": " + err.Error())
		}
		if outPath != "-" {
			if outStatErr == nil && os.SameFile(inInfo, outInfo) {
				runError("output path cannot be the same file as input: " + it.diskPath)
			}
			if outNormErr == nil && outNorm == it.archPath {
				runError("output path cannot match input path: " + it.diskPath)
			}
		}
		archCheck := it.archPath
		if inInfo.IsDir() && (len(archCheck) == 0 || archCheck[len(archCheck)-1] != '/') {
			archCheck += "/"
		}
		if _, _, err := tarx.SplitUSTARPath(archCheck); err != nil {
			runError(err.Error())
		}
	}

	if outPath == "-" {
		tw := tarx.NewWriter(coreio.NewBufWriter(os.Stdout))
		for _, it := range items {
			if err := addOneEntry(tw, it.diskPath, it.archPath, mtime); err != nil {
				runError(err.Error())
			}
		}
		if err := tw.Close(); err != nil {
			runError(err.Error())
		}
		return
	}

	// Write to an exclusive temp file in the SAME directory as outPath, and replace outPath
	// via os.Rename ONLY after the archive is completely written and closed.
	tmpFile, err := os.CreateTemp(parentDirOS(outPath), ".wypn-tar-*")
	if err != nil {
		runError(outPath + ": " + err.Error())
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	tw := tarx.NewWriter(coreio.NewBufWriter(tmpFile))
	for _, it := range items {
		if err := addOneEntry(tw, it.diskPath, it.archPath, mtime); err != nil {
			cleanupTmp()
			runError(err.Error())
		}
	}
	if err := tw.Close(); err != nil {
		cleanupTmp()
		runError(err.Error())
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		runError(err.Error())
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		runError(outPath + ": " + err.Error())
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

	if err := extractArchive(destDir, archPath); err != nil {
		runError(err.Error())
	}
}

func spoolStdinToTempFile() (string, error) {
	tmp, err := os.CreateTemp("", "wypn-tar-stdin-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	br := coreio.NewBufReader(os.Stdin)
	bw := coreio.NewBufWriter(tmp)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := br.ReadChunk(buf)
		if n > 0 {
			if werr := bw.WriteBytes(buf[:n]); werr != nil {
				_ = tmp.Close()
				_ = os.Remove(tmpPath)
				return "", werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return "", rerr
		}
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func preValidateArchiveFile(path string) error {
	vf, err := os.Open(path)
	if err != nil {
		return err
	}
	defer vf.Close()

	vtr := tarx.NewReader(coreio.NewBufReader(vf))
	for {
		hdr, err := vtr.NextHeader()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname); err != nil {
			return err
		}
		if err := vtr.SkipPayload(); err != nil {
			return err
		}
	}
}

func extractArchive(destDir, archPath string) error {
	actualPath := archPath
	if archPath == "-" {
		spoolPath, err := spoolStdinToTempFile()
		if err != nil {
			return err
		}
		defer os.Remove(spoolPath)
		actualPath = spoolPath
	}

	// Pass 1: Pre-validate EVERY entry (headers, checksums, truncation, Zip-Slip, symlink escapes)
	// BEFORE creating destDir or writing a single byte to disk!
	if err := preValidateArchiveFile(actualPath); err != nil {
		return err
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}

	f, err := os.Open(actualPath)
	if err != nil {
		return err
	}
	defer f.Close()

	tr := tarx.NewReader(coreio.NewBufReader(f))
	for {
		hdr, err := tr.NextHeader()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		cleanRel, serr := tarx.VerifySafePath(hdr.Path, hdr.Typeflag, hdr.Linkname)
		if serr != nil {
			return serr
		}
		if cleanRel == "." {
			if err := tr.SkipPayload(); err != nil {
				return err
			}
			continue
		}

		outPath := joinOSPath(destDir, cleanRel)
		switch hdr.Typeflag {
		case tarx.TypeDir:
			if err := os.MkdirAll(outPath, 0o755); err != nil {
				return err
			}
			if err := tr.SkipPayload(); err != nil {
				return err
			}
		case tarx.TypeReg, tarx.TypeRegA:
			if parent := dirOfPosix(cleanRel); len(parent) > 0 {
				if err := os.MkdirAll(joinOSPath(destDir, parent), 0o755); err != nil {
					return err
				}
			}
			if err := writeExtractedFile(tr, outPath); err != nil {
				return err
			}
		case tarx.TypeSymlink, tarx.TypeLink:
			// Safe internal link already verified inside jail; skip OS symlink creation for unprivileged Windows portability.
			if err := tr.SkipPayload(); err != nil {
				return err
			}
		default:
			if err := tr.SkipPayload(); err != nil {
				return err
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
