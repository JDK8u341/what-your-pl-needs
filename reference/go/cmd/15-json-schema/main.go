package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonschema"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("json-schema: " + msg + "\n"))
	os.Exit(2)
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

func readJSON(path string, hasFile bool) (*jsonx.Value, error) {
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

func main() {
	args := os.Args[1:]
	schemaPath := ""
	hasDataFile := false
	dataPath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--schema":
				if i+1 >= len(args) {
					usageError("missing value for --schema")
				}
				i++
				schemaPath = args[i]
			case hasPrefix(arg, "--schema="):
				schemaPath = arg[len("--schema="):]
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		if hasDataFile {
			usageError("unexpected extra positional argument: " + arg)
		}
		hasDataFile = true
		dataPath = arg
	}

	if schemaPath == "" {
		usageError("requires --schema <SCHEMA.json>")
	}

	schemaVal, err := readJSON(schemaPath, true)
	if err != nil {
		usageError("schema " + schemaPath + ": " + err.Error())
	}
	dataVal, err := readJSON(dataPath, hasDataFile)
	if err != nil {
		usageError("instance: " + err.Error())
	}

	report, err := jsonschema.Validate(schemaVal, dataVal)
	if err != nil {
		usageError(err.Error())
	}

	out, err := jsonx.EncodeCompact(report.ToJSON())
	if err != nil {
		usageError(err.Error())
	}
	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteBytes(out)
	_ = w.WriteByte('\n')
	if err := w.Flush(); err != nil {
		_, _ = os.Stderr.Write([]byte("json-schema: write error: " + err.Error() + "\n"))
		os.Exit(1)
	}

	if !report.Valid {
		_, _ = os.Stderr.Write([]byte("json-schema: validation failed with " + coreio.FormatUintDecimal(uint64(len(report.Errors))) + " error(s)\n"))
		os.Exit(1)
	}
}
