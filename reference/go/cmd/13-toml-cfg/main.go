package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("toml-cfg: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("toml-cfg: " + msg + "\n"))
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

func cmdDecode(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for decode: " + arg)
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
	tbl, err := tomlx.Parse(raw)
	if err != nil {
		runError(err.Error())
	}
	raw = nil
	w := coreio.NewBufWriter(os.Stdout)
	if err := tomlx.WriteTaggedJSON(w, tbl); err != nil {
		runError(err.Error())
	}
	if err := w.WriteByte('\n'); err != nil {
		runError(err.Error())
	}
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdEncode(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for encode: " + arg)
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
	jv, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil {
		runError(err.Error())
	}
	tbl, err := tomlx.FromTaggedJSON(jv)
	if err != nil {
		runError(err.Error())
	}
	tomlBytes := tomlx.Encode(tbl)
	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteBytes(tomlBytes)
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdMerge(args []string) {
	type layerSpec struct {
		name string
		file string
	}
	var layerSpecs []layerSpec
	envPrefix := ""
	var rawSets []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--layer" || hasPrefix(arg, "--layer="):
			var spec string
			if arg == "--layer" {
				if i+1 >= len(args) {
					usageError("missing value for --layer")
				}
				i++
				spec = args[i]
			} else {
				spec = arg[len("--layer="):]
			}
			eq := coreio.IndexByteString(spec, '=')
			if eq <= 0 || eq == len(spec)-1 {
				usageError("invalid --layer syntax (expected NAME=FILE): " + spec)
			}
			layerSpecs = append(layerSpecs, layerSpec{name: spec[:eq], file: spec[eq+1:]})

		case arg == "--env-prefix" || hasPrefix(arg, "--env-prefix="):
			if arg == "--env-prefix" {
				if i+1 >= len(args) {
					usageError("missing value for --env-prefix")
				}
				i++
				envPrefix = args[i]
			} else {
				envPrefix = arg[len("--env-prefix="):]
			}

		case arg == "--set" || hasPrefix(arg, "--set="):
			var spec string
			if arg == "--set" {
				if i+1 >= len(args) {
					usageError("missing value for --set")
				}
				i++
				spec = args[i]
			} else {
				spec = arg[len("--set="):]
			}
			if coreio.IndexByteString(spec, '=') <= 0 {
				usageError("invalid --set syntax (expected PATH=TOML_VAL): " + spec)
			}
			rawSets = append(rawSets, spec)

		default:
			usageError("unexpected argument for merge: " + arg)
		}
	}

	if len(layerSpecs) == 0 {
		usageError("merge requires at least one --layer NAME=FILE")
	}

	layers := make([]tomlx.Layer, 0, len(layerSpecs))
	for _, ls := range layerSpecs {
		raw, err := readAllInput(ls.file, true)
		if err != nil {
			runError(ls.file + ": " + err.Error())
		}
		tbl, err := tomlx.Parse(raw)
		if err != nil {
			runError(ls.file + ": " + err.Error())
		}
		layers = append(layers, tomlx.Layer{Name: ls.name, Table: tbl})
	}

	overrides := make([]tomlx.SetOverride, 0, len(rawSets))
	for _, rawSet := range rawSets {
		eq := coreio.IndexByteString(rawSet, '=')
		path, err := tomlx.ParseDottedKeyPath(rawSet[:eq])
		if err != nil {
			runError("invalid --set key path: " + err.Error())
		}
		val, err := tomlx.ParseValueLiteral(rawSet[eq+1:])
		if err != nil {
			runError("invalid --set value: " + err.Error())
		}
		overrides = append(overrides, tomlx.SetOverride{Path: path, Value: val})
	}

	merged, prov := tomlx.MergeLayers(layers, envPrefix, os.Environ(), overrides)

	root := jsonx.ObjectVal()
	root.ObjSet("config", tomlx.TableToTaggedJSON(merged))
	provObj := jsonx.ObjectVal()
	prov.ForEach(func(k, v string) {
		provObj.ObjSet(k, jsonx.StringVal(v))
	})
	root.ObjSet("provenance", provObj)

	out, err := jsonx.EncodeCompact(root)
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

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (decode, encode, merge)")
	}
	switch args[0] {
	case "decode":
		cmdDecode(args[1:])
	case "encode":
		cmdEncode(args[1:])
	case "merge":
		cmdMerge(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
