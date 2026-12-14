package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("checksum: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("checksum: " + msg + "\n"))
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

func newHasher(alg string) (crcx.Hasher, bool) {
	switch alg {
	case "crc32":
		return crcx.NewCRC32(), true
	case "crc32c":
		return crcx.NewCRC32C(), true
	case "adler32":
		return crcx.NewAdler32(), true
	default:
		return nil, false
	}
}

func hashFilePath(path string, alg string) (string, error) {
	h, _ := newHasher(alg)
	if path == "-" {
		sum, err := crcx.StreamHash(coreio.NewBufReader(os.Stdin), h)
		if err != nil {
			return "", err
		}
		return crcx.FormatHex32(sum), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, err := crcx.StreamHash(coreio.NewBufReader(f), h)
	if err != nil {
		return "", err
	}
	return crcx.FormatHex32(sum), nil
}

func cmdSum(args []string) {
	alg := ""
	hasAlg := false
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
			case arg == "--alg" || hasPrefix(arg, "--alg="):
				var val string
				if arg == "--alg" {
					if i+1 >= len(args) {
						usageError("missing value for --alg")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--alg="):]
				}
				alg = val
				hasAlg = true
			default:
				usageError("unknown flag for sum: " + arg)
			}
			continue
		}
		files = append(files, arg)
	}

	if !hasAlg {
		usageError("missing required --alg flag")
	}
	if _, ok := newHasher(alg); !ok {
		usageError("unknown --alg: " + alg)
	}

	if len(files) == 0 {
		files = []string{"-"}
	}

	bw := coreio.NewBufWriter(os.Stdout)
	hadErr := false
	for _, fpath := range files {
		hexSum, err := hashFilePath(fpath, alg)
		if err != nil {
			_, _ = os.Stderr.Write([]byte("checksum: " + fpath + ": " + err.Error() + "\n"))
			hadErr = true
			continue
		}
		_ = bw.WriteString(hexSum + "  " + fpath + "\n")
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
	if hadErr {
		os.Exit(1)
	}
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func parseManifestLine(line string, hexLen int) (expectedHex, filePath string, ok bool) {
	if len(line) < hexLen+2 {
		return "", "", false
	}
	for i := 0; i < hexLen; i++ {
		if !isHexDigit(line[i]) {
			return "", "", false
		}
	}
	if line[hexLen] != ' ' && line[hexLen] != '\t' {
		return "", "", false
	}
	pos := hexLen
	for pos < len(line) && (line[pos] == ' ' || line[pos] == '\t') {
		pos++
	}
	if pos >= len(line) {
		return "", "", false
	}
	return coreio.ToLowerASCII(line[:hexLen]), line[pos:], true
}

func cmdCheck(args []string) {
	alg := ""
	hasAlg := false
	hasManifest := false
	manifestPath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--alg" || hasPrefix(arg, "--alg="):
				var val string
				if arg == "--alg" {
					if i+1 >= len(args) {
						usageError("missing value for --alg")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--alg="):]
				}
				alg = val
				hasAlg = true
			default:
				usageError("unknown flag for check: " + arg)
			}
			continue
		}
		if hasManifest {
			usageError("unexpected extra manifest argument: " + arg)
		}
		hasManifest = true
		manifestPath = arg
	}

	if !hasAlg {
		usageError("missing required --alg flag")
	}
	if _, ok := newHasher(alg); !ok {
		usageError("unknown --alg: " + alg)
	}
	if !hasManifest {
		usageError("missing required <MANIFEST_FILE> argument")
	}

	var mf *os.File
	if manifestPath == "-" {
		mf = os.Stdin
	} else {
		opened, err := os.Open(manifestPath)
		if err != nil {
			runError(manifestPath + ": " + err.Error())
		}
		defer opened.Close()
		mf = opened
	}

	br := coreio.NewBufReader(mf)
	bw := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	entries := 0
	failed := 0
	missing := 0

	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOLString(string(raw))
		trimmedLead := stripped
		for len(trimmedLead) > 0 && (trimmedLead[0] == ' ' || trimmedLead[0] == '\t') {
			trimmedLead = trimmedLead[1:]
		}
		if len(trimmedLead) == 0 || trimmedLead[0] == '#' {
			continue
		}
		expHex, fpath, ok := parseManifestLine(stripped, 8)
		if !ok {
			_ = bw.Flush()
			runError("malformed manifest line: " + stripped)
		}
		entries++
		gotHex, herr := hashFilePath(fpath, alg)
		if herr != nil {
			_ = bw.WriteString(fpath + ": MISSING\n")
			missing++
			continue
		}
		if gotHex == expHex {
			_ = bw.WriteString(fpath + ": OK\n")
		} else {
			_ = bw.WriteString(fpath + ": FAILED\n")
			failed++
		}
	}

	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
	if entries == 0 {
		runError("manifest contains no checksum entries")
	}
	if failed > 0 || missing > 0 {
		runError("verification failed (" + coreio.FormatUintDecimal(uint64(failed)) + " FAILED, " + coreio.FormatUintDecimal(uint64(missing)) + " MISSING)")
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (sum, check)")
	}
	switch args[0] {
	case "sum":
		cmdSum(args[1:])
	case "check":
		cmdCheck(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
