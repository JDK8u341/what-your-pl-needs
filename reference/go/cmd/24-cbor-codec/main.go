package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("cbor-codec: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("cbor-codec: " + msg + "\n"))
	os.Exit(1)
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

func writeBytes(raw []byte, asHex bool) {
	bw := coreio.NewBufWriter(os.Stdout)
	if asHex {
		_ = bw.WriteString(binx.HexEncodeLower(raw))
		_ = bw.WriteByte('\n')
	} else {
		_ = bw.WriteBytes(raw)
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func writeJSON(v *jsonx.Value) {
	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, v); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (decode, encode, from-json, to-json)")
	}
	sub := args[0]
	if sub != "decode" && sub != "encode" && sub != "from-json" && sub != "to-json" {
		usageError("unknown subcommand: " + sub)
	}

	asHex := false
	canonical := false
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch arg {
			case "--hex":
				asHex = true
			case "--canonical":
				if sub != "encode" {
					usageError("--canonical is only supported by encode")
				}
				canonical = true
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

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}

	switch sub {
	case "decode":
		cborBytes := raw
		if asHex {
			cborBytes, err = binx.HexDecodeBytes(raw, true)
			if err != nil {
				usageError("invalid --hex input: " + err.Error())
			}
		}
		val, err := cborx.Decode(cborBytes)
		if err != nil {
			runError(err.Error())
		}
		cborBytes = nil
		raw = nil
		bw := coreio.NewBufWriter(os.Stdout)
		if err := cborx.WriteTaggedJSON(bw, val); err != nil {
			runError(err.Error())
		}
		_ = bw.WriteByte('\n')
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}

	case "encode":
		out, err := cborx.EncodeTaggedJSONBytes(raw, canonical)
		if err != nil {
			runError(err.Error())
		}
		raw = nil
		writeBytes(out, asHex)

	case "from-json":
		jv, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
		if err != nil {
			runError("invalid JSON: " + err.Error())
		}
		raw = nil
		cv, err := cborx.FromJSON(jv)
		if err != nil {
			runError(err.Error())
		}
		jv = nil
		out, err := cborx.EncodeCanonical(cv)
		if err != nil {
			runError(err.Error())
		}
		writeBytes(out, asHex)

	case "to-json":
		cborBytes := raw
		if asHex {
			cborBytes, err = binx.HexDecodeBytes(raw, true)
			if err != nil {
				usageError("invalid --hex input: " + err.Error())
			}
		}
		cv, err := cborx.Decode(cborBytes)
		if err != nil {
			runError(err.Error())
		}
		jv, err := cborx.ToJSON(cv)
		if err != nil {
			runError(err.Error())
		}
		writeJSON(jv)
	}
}
