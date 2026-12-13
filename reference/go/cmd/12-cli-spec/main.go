package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("cli-spec: " + msg + "\n"))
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

func loadSchema(path string) *clispec.CommandSpec {
	var f *os.File
	if path == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(path)
		if err != nil {
			usageError("cannot open schema " + path + ": " + err.Error())
		}
		defer opened.Close()
		f = opened
	}
	br := coreio.NewBufReader(f)
	raw, err := br.ReadAllBounded(64 << 20)
	if err != nil {
		usageError("cannot read schema: " + err.Error())
	}
	jv, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil {
		usageError("invalid schema JSON: " + err.Error())
	}
	spec, err := clispec.ParseCommandSpecJSON(jv)
	if err != nil {
		usageError(err.Error())
	}
	return spec
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (parse or help)")
	}
	sub := args[0]

	switch sub {
	case "parse":
		schemaPath := ""
		var targetArgv []string
		for i := 1; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				targetArgv = args[i+1:]
				break
			}
			if arg == "--schema" {
				if i+1 >= len(args) {
					usageError("missing value for --schema")
				}
				i++
				schemaPath = args[i]
				continue
			}
			if hasPrefix(arg, "--schema=") {
				schemaPath = arg[len("--schema="):]
				continue
			}
			usageError("unexpected argument before --: " + arg)
		}
		if schemaPath == "" {
			usageError("parse requires --schema <SPEC.json>")
		}

		spec := loadSchema(schemaPath)
		envOv := envx.OverlayEnv(os.Environ(), nil)
		outcome := clispec.Parse(spec, targetArgv, envOv.Lookup)

		w := coreio.NewBufWriter(os.Stdout)
		if outcome.HelpRequested {
			_ = w.WriteString(outcome.HelpText)
			if err := w.Flush(); err != nil {
				_, _ = os.Stderr.Write([]byte("cli-spec: write error: " + err.Error() + "\n"))
				os.Exit(1)
			}
			return
		}

		encoded, err := jsonx.EncodeCompact(outcome.ToJSON())
		if err != nil {
			usageError("encode error: " + err.Error())
		}
		_ = w.WriteBytes(encoded)
		_ = w.WriteByte('\n')
		if err := w.Flush(); err != nil {
			_, _ = os.Stderr.Write([]byte("cli-spec: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if !outcome.OK {
			_, _ = os.Stderr.Write([]byte("cli-spec: validation failed with " + coreio.FormatUintDecimal(uint64(len(outcome.Errors))) + " error(s)\n"))
			os.Exit(1)
		}

	case "help":
		schemaPath := ""
		subPath := ""
		for i := 1; i < len(args); i++ {
			arg := args[i]
			switch {
			case arg == "--schema":
				if i+1 >= len(args) {
					usageError("missing value for --schema")
				}
				i++
				schemaPath = args[i]
			case hasPrefix(arg, "--schema="):
				schemaPath = arg[len("--schema="):]
			case arg == "--subcommand":
				if i+1 >= len(args) {
					usageError("missing value for --subcommand")
				}
				i++
				subPath = args[i]
			case hasPrefix(arg, "--subcommand="):
				subPath = arg[len("--subcommand="):]
			default:
				usageError("unexpected argument for help: " + arg)
			}
		}
		if schemaPath == "" {
			usageError("help requires --schema <SPEC.json>")
		}
		spec := loadSchema(schemaPath)
		cmdPath, active, flags, err := clispec.ResolveSubcommandPath(spec, subPath)
		if err != nil {
			usageError(err.Error())
		}
		w := coreio.NewBufWriter(os.Stdout)
		_ = w.WriteString(clispec.RenderHelp(cmdPath, active, flags))
		if err := w.Flush(); err != nil {
			_, _ = os.Stderr.Write([]byte("cli-spec: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}

	default:
		usageError("unknown subcommand: " + sub)
	}
}
