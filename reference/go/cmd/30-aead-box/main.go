package main

import (
	"math"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/aeadx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("aead-box: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("aead-box: " + msg + "\n"))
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

func readAllInput(path string, hasFile bool) ([]byte, error) {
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
	return coreio.NewBufReader(f).ReadAllBounded(128 << 20)
}

func parseExactHexFlag(name, hexStr string, wantBytes int) []byte {
	b, err := binx.HexDecode(hexStr, false)
	if err != nil {
		usageError("invalid hex for " + name + ": " + err.Error())
	}
	if len(b) != wantBytes {
		usageError(name + " must be exactly " + coreio.FormatUintDecimal(uint64(wantBytes*2)) + " hex chars")
	}
	return b
}

func writeOutput(data []byte, asHex bool) {
	bw := coreio.NewBufWriter(os.Stdout)
	if asHex {
		_ = bw.WriteString(binx.HexEncodeLower(data))
		_ = bw.WriteByte('\n')
	} else {
		_ = bw.WriteBytes(data)
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdChaCha20(args []string) {
	keyHex := ""
	hasKey := false
	nonceHex := ""
	hasNonce := false
	counter := uint32(1)
	asHex := false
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
			case arg == "--nonce-hex" || hasPrefix(arg, "--nonce-hex="):
				var val string
				if arg == "--nonce-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --nonce-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--nonce-hex="):]
				}
				nonceHex = val
				hasNonce = true
			case arg == "--counter" || hasPrefix(arg, "--counter="):
				var val string
				if arg == "--counter" {
					if i+1 >= len(args) {
						usageError("missing value for --counter")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--counter="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v > math.MaxUint32 {
					usageError("invalid uint32 --counter: " + val)
				}
				counter = uint32(v)
			case arg == "--hex":
				asHex = true
			default:
				usageError("unknown flag for chacha20: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasKey || !hasNonce {
		usageError("chacha20 requires --key-hex and --nonce-hex")
	}
	var key [aeadx.KeySize]byte
	var nonce [aeadx.NonceSize]byte
	copy(key[:], parseExactHexFlag("--key-hex", keyHex, aeadx.KeySize))
	copy(nonce[:], parseExactHexFlag("--nonce-hex", nonceHex, aeadx.NonceSize))

	src, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	dst := make([]byte, len(src))
	aeadx.ChaCha20XOR(dst, src, key, nonce, counter)
	writeOutput(dst, asHex)
}

func cmdPoly1305(args []string) {
	keyHex := ""
	hasKey := false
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
			default:
				usageError("unknown flag for poly1305: " + arg)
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
		usageError("poly1305 requires --key-hex")
	}
	var key [aeadx.KeySize]byte
	copy(key[:], parseExactHexFlag("--key-hex", keyHex, aeadx.KeySize))

	src, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	tag := aeadx.Poly1305MAC(key, src)
	writeOutput(tag[:], true)
}

func cmdSealOpen(args []string, isOpen bool) {
	keyHex := ""
	hasKey := false
	nonceHex := ""
	hasNonce := false
	aadStr := ""
	hasAAD := false
	aadHex := ""
	hasAADHex := false
	asHex := false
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
			case arg == "--nonce-hex" || hasPrefix(arg, "--nonce-hex="):
				var val string
				if arg == "--nonce-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --nonce-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--nonce-hex="):]
				}
				nonceHex = val
				hasNonce = true
			case arg == "--aad" || hasPrefix(arg, "--aad="):
				var val string
				if arg == "--aad" {
					if i+1 >= len(args) {
						usageError("missing value for --aad")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--aad="):]
				}
				aadStr = val
				hasAAD = true
			case arg == "--aad-hex" || hasPrefix(arg, "--aad-hex="):
				var val string
				if arg == "--aad-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --aad-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--aad-hex="):]
				}
				aadHex = val
				hasAADHex = true
			case arg == "--hex":
				asHex = true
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

	if !hasKey || !hasNonce {
		usageError("requires both --key-hex and --nonce-hex")
	}
	if hasAAD && hasAADHex {
		usageError("cannot specify both --aad and --aad-hex")
	}

	var key [aeadx.KeySize]byte
	var nonce [aeadx.NonceSize]byte
	copy(key[:], parseExactHexFlag("--key-hex", keyHex, aeadx.KeySize))
	copy(nonce[:], parseExactHexFlag("--nonce-hex", nonceHex, aeadx.NonceSize))

	var aad []byte
	if hasAAD {
		aad = []byte(aadStr)
	} else if hasAADHex {
		var err error
		aad, err = binx.HexDecode(aadHex, false)
		if err != nil {
			usageError("invalid --aad-hex: " + err.Error())
		}
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}

	if !isOpen {
		out := aeadx.Seal(key, nonce, raw, aad)
		writeOutput(out, asHex)
		return
	}

	ctAndTag := raw
	if asHex {
		ctAndTag, err = binx.HexDecodeBytes(raw, true)
		if err != nil {
			runError("invalid --hex ciphertext: " + err.Error())
		}
	}
	pt, err := aeadx.Open(key, nonce, ctAndTag, aad)
	if err != nil {
		// Fail-Closed: 0 bytes written to stdout.
		runError(err.Error())
	}
	writeOutput(pt, false)
}

func cmdBoxSealOpen(args []string, isOpen bool) {
	secret := ""
	hasSecret := false
	saltHex := ""
	hasSalt := false
	nonceHex := ""
	hasNonce := false
	aadStr := ""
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
			case arg == "--secret" || hasPrefix(arg, "--secret="):
				var val string
				if arg == "--secret" {
					if i+1 >= len(args) {
						usageError("missing value for --secret")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--secret="):]
				}
				secret = val
				hasSecret = true
			case !isOpen && (arg == "--salt-hex" || hasPrefix(arg, "--salt-hex=")):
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
				hasSalt = true
			case !isOpen && (arg == "--nonce-hex" || hasPrefix(arg, "--nonce-hex=")):
				var val string
				if arg == "--nonce-hex" {
					if i+1 >= len(args) {
						usageError("missing value for --nonce-hex")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--nonce-hex="):]
				}
				nonceHex = val
				hasNonce = true
			case arg == "--aad" || hasPrefix(arg, "--aad="):
				var val string
				if arg == "--aad" {
					if i+1 >= len(args) {
						usageError("missing value for --aad")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--aad="):]
				}
				aadStr = val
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

	if !hasSecret {
		usageError("requires --secret <STR>")
	}

	var saltOpt, nonceOpt []byte
	if !isOpen {
		if hasSalt {
			saltOpt = parseExactHexFlag("--salt-hex", saltHex, aeadx.SaltSize)
		}
		if hasNonce {
			nonceOpt = parseExactHexFlag("--nonce-hex", nonceHex, aeadx.NonceSize)
		}
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}

	if !isOpen {
		out, err := aeadx.BoxSeal(secret, raw, []byte(aadStr), saltOpt, nonceOpt)
		if err != nil {
			runError(err.Error())
		}
		writeOutput(out, false)
		return
	}

	pt, err := aeadx.BoxOpen(secret, raw, []byte(aadStr))
	if err != nil {
		// Fail-Closed: 0 bytes written to stdout.
		runError(err.Error())
	}
	writeOutput(pt, false)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (chacha20, poly1305, seal, open, box-seal, box-open)")
	}
	switch args[0] {
	case "chacha20":
		cmdChaCha20(args[1:])
	case "poly1305":
		cmdPoly1305(args[1:])
	case "seal":
		cmdSealOpen(args[1:], false)
	case "open":
		cmdSealOpen(args[1:], true)
	case "box-seal":
		cmdBoxSealOpen(args[1:], false)
	case "box-open":
		cmdBoxSealOpen(args[1:], true)
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
