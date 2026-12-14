package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("sha-hmac: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("sha-hmac: " + msg + "\n"))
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

func hashFileSHA256(path string) (string, error) {
	if path == "-" {
		sum, err := cryptox.SHA256Stream(coreio.NewBufReader(os.Stdin))
		if err != nil {
			return "", err
		}
		return binx.HexEncodeLower(sum[:]), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, err := cryptox.SHA256Stream(coreio.NewBufReader(f))
	if err != nil {
		return "", err
	}
	return binx.HexEncodeLower(sum[:]), nil
}

func cmdSHA256(args []string) {
	var files []string
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for sha256: " + arg)
		}
		files = append(files, arg)
	}
	if len(files) == 0 {
		files = []string{"-"}
	}
	bw := coreio.NewBufWriter(os.Stdout)
	hadErr := false
	for _, fpath := range files {
		hexSum, err := hashFileSHA256(fpath)
		if err != nil {
			_, _ = os.Stderr.Write([]byte("sha-hmac: " + fpath + ": " + err.Error() + "\n"))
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

func parseManifestLine(line string, hexLen int) (string, string, bool) {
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
	hasManifest := false
	manifestPath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for check: " + arg)
		}
		if hasManifest {
			usageError("unexpected extra argument for check: " + arg)
		}
		hasManifest = true
		manifestPath = arg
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
		expHex, fpath, ok := parseManifestLine(stripped, 64)
		if !ok {
			_ = bw.Flush()
			runError("malformed manifest line: " + stripped)
		}
		entries++
		gotHex, herr := hashFileSHA256(fpath)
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

func cmdHMAC(args []string, verify bool) {
	keyHex := ""
	hasKey := false
	tagHex := ""
	hasTag := false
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
			case arg == "--key-hex" || hasPrefix(arg, "--key-hex="):
				var val string
				if arg == "--key-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --key-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--key-hex="):]
				}
				keyHex = val
				hasKey = true
			case verify && (arg == "--tag-hex" || hasPrefix(arg, "--tag-hex=")):
				var val string
				if arg == "--tag-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --tag-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--tag-hex="):]
				}
				tagHex = val
				hasTag = true
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasKey {
		usageError("missing required --key-hex flag")
	}
	keyBytes, err := binx.HexDecode(keyHex, false)
	if err != nil {
		usageError("invalid --key-hex: " + err.Error())
	}
	var expectedTag []byte
	if verify {
		if !hasTag {
			usageError("missing required --tag-hex flag")
		}
		expectedTag, err = binx.HexDecode(tagHex, false)
		if err != nil {
			usageError("invalid --tag-hex: " + err.Error())
		}
	}

	var f *os.File
	if !hasFile || filePath == "-" {
		f = os.Stdin
	} else {
		opened, oerr := os.Open(filePath)
		if oerr != nil {
			runError(filePath + ": " + oerr.Error())
		}
		defer opened.Close()
		f = opened
	}

	tag, err := cryptox.HMACSHA256Stream(keyBytes, coreio.NewBufReader(f))
	if err != nil {
		runError(err.Error())
	}

	if verify {
		if !cryptox.ConstantTimeEqual(tag[:], expectedTag) {
			runError("HMAC verification failed")
		}
		_, _ = os.Stdout.Write([]byte("OK\n"))
		return
	}

	_, _ = os.Stdout.Write([]byte(binx.HexEncodeLower(tag[:]) + "\n"))
}

func cmdHKDF(args []string) {
	ikmHex := ""
	hasIKM := false
	saltHex := ""
	infoHex := ""
	hasLen := false
	lenVal := int64(0)

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--ikm-hex" || hasPrefix(arg, "--ikm-hex="):
			var val string
			if arg == "--ikm-hex" {
				if i+1 >= len(args) {
					usageError("missing value for --ikm-hex")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--ikm-hex="):]
			}
			ikmHex = val
			hasIKM = true
		case arg == "--salt-hex" || hasPrefix(arg, "--salt-hex="):
			var val string
			if arg == "--salt-hex" {
				if i+1 >= len(args) {
					usageError("missing value for --salt-hex")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--salt-hex="):]
			}
			saltHex = val
		case arg == "--info-hex" || hasPrefix(arg, "--info-hex="):
			var val string
			if arg == "--info-hex" {
				if i+1 >= len(args) {
					usageError("missing value for --info-hex")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--info-hex="):]
			}
			infoHex = val
		case arg == "--len" || hasPrefix(arg, "--len="):
			var val string
			if arg == "--len" {
				if i+1 >= len(args) {
					usageError("missing value for --len")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--len="):]
			}
			v, ok := coreio.ParseInt64(val)
			if !ok || v < 0 {
				usageError("invalid --len: " + val)
			}
			lenVal = v
			hasLen = true
		default:
			usageError("unknown flag for hkdf: " + arg)
		}
	}

	if !hasIKM || !hasLen {
		usageError("hkdf requires both --ikm-hex and --len")
	}

	ikm, err := binx.HexDecode(ikmHex, false)
	if err != nil {
		usageError("invalid --ikm-hex: " + err.Error())
	}
	salt, err := binx.HexDecode(saltHex, false)
	if err != nil {
		usageError("invalid --salt-hex: " + err.Error())
	}
	info, err := binx.HexDecode(infoHex, false)
	if err != nil {
		usageError("invalid --info-hex: " + err.Error())
	}
	if lenVal < 1 || lenVal > cryptox.HKDFMaxLen {
		runError("hkdf --len out of RFC 5869 range [1..8160]")
	}

	prk, okm, err := cryptox.HKDFDerive(salt, ikm, info, int(lenVal))
	if err != nil {
		runError(err.Error())
	}
	bw := coreio.NewBufWriter(os.Stdout)
	_ = bw.WriteString("prk=" + binx.HexEncodeLower(prk[:]) + "\n")
	_ = bw.WriteString("okm=" + binx.HexEncodeLower(okm) + "\n")
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (sha256, check, hmac, verify-hmac, hkdf)")
	}
	switch args[0] {
	case "sha256":
		cmdSHA256(args[1:])
	case "check":
		cmdCheck(args[1:])
	case "hmac":
		cmdHMAC(args[1:], false)
	case "verify-hmac":
		cmdHMAC(args[1:], true)
	case "hkdf":
		cmdHKDF(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
