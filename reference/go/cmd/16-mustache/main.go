package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mustachex"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("mustache: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("mustache: " + msg + "\n"))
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

func readAllSource(path string) ([]byte, error) {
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

func main() {
	templatePath := ""
	dataPath := ""
	partialsDir := ""
	partialsJSONPath := ""
	maxDepth := mustachex.DefaultMaxDepth

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--template":
			if i+1 >= len(args) {
				usageError("missing value for --template")
			}
			i++
			templatePath = args[i]
		case hasPrefix(arg, "--template="):
			templatePath = arg[len("--template="):]
		case arg == "--data":
			if i+1 >= len(args) {
				usageError("missing value for --data")
			}
			i++
			dataPath = args[i]
		case hasPrefix(arg, "--data="):
			dataPath = arg[len("--data="):]
		case arg == "--partials":
			if i+1 >= len(args) {
				usageError("missing value for --partials")
			}
			i++
			partialsDir = args[i]
		case hasPrefix(arg, "--partials="):
			partialsDir = arg[len("--partials="):]
		case arg == "--partials-json":
			if i+1 >= len(args) {
				usageError("missing value for --partials-json")
			}
			i++
			partialsJSONPath = args[i]
		case hasPrefix(arg, "--partials-json="):
			partialsJSONPath = arg[len("--partials-json="):]
		case arg == "--max-depth" || hasPrefix(arg, "--max-depth="):
			var valStr string
			if arg == "--max-depth" {
				if i+1 >= len(args) {
					usageError("missing value for --max-depth")
				}
				i++
				valStr = args[i]
			} else {
				valStr = arg[len("--max-depth="):]
			}
			v, ok := coreio.ParseUint64(valStr)
			if !ok || v == 0 || v > 1<<20 {
				usageError("invalid --max-depth: " + valStr)
			}
			maxDepth = int(v)
		default:
			usageError("unexpected argument: " + arg)
		}
	}

	if templatePath == "" || dataPath == "" {
		usageError("requires both --template <FILE|-> and --data <FILE|->")
	}
	if templatePath == "-" && dataPath == "-" {
		usageError("cannot read both --template and --data from stdin '-'")
	}

	tmplBytes, err := readAllSource(templatePath)
	if err != nil {
		runError("template: " + err.Error())
	}
	dataBytes, err := readAllSource(dataPath)
	if err != nil {
		runError("data: " + err.Error())
	}

	dataVal, err := jsonx.Parse(dataBytes, jsonx.DefaultMaxDepth)
	if err != nil {
		runError("invalid JSON data: " + err.Error())
	}
	dataBytes = nil

	var partialMap *mapx.Map[string, string]
	if partialsJSONPath != "" {
		pBytes, err := readAllSource(partialsJSONPath)
		if err != nil {
			runError("partials-json: " + err.Error())
		}
		pv, err := jsonx.Parse(pBytes, jsonx.DefaultMaxDepth)
		if err != nil || pv.Kind != jsonx.KindObject {
			runError("partials-json must be a valid JSON object")
		}
		partialMap = mapx.NewStringMap[string]()
		valid := true
		pv.ObjForEach(func(k string, v *jsonx.Value) {
			if v.Kind != jsonx.KindString {
				valid = false
				return
			}
			partialMap.Put(k, v.Str)
		})
		if !valid {
			runError("partials-json values must all be strings")
		}
	}

	loader := func(name string) (string, bool, error) {
		if err := mustachex.ValidatePartialName(name); err != nil {
			return "", false, err
		}
		if partialMap != nil {
			if body, ok := partialMap.Get(name); ok {
				return body, true, nil
			}
		}
		if partialsDir != "" {
			fullPath := partialsDir + "/" + name + ".mustache"
			f, err := os.Open(fullPath)
			if err != nil {
				if os.IsNotExist(err) {
					return "", false, nil
				}
				return "", false, err
			}
			defer f.Close()
			b, rerr := coreio.NewBufReader(f).ReadAllBounded(16 << 20)
			if rerr != nil {
				return "", false, rerr
			}
			return string(b), true, nil
		}
		return "", false, nil
	}

	tmpl, err := mustachex.Compile(string(tmplBytes))
	if err != nil {
		runError(err.Error())
	}
	tmplBytes = nil

	bw := coreio.NewBufWriter(os.Stdout)
	if err := mustachex.RenderTo(tmpl, dataVal, loader, maxDepth, bw); err != nil {
		runError(err.Error())
	}
}
