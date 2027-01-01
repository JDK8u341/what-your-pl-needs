package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/buildx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	manifestPath := "build.toml"
	var dryRun, explain, keepGoing, jsonOut bool
	var targets []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			targets = append(targets, args[i+1:]...)
			break
		}
		switch a {
		case "-f", "--file":
			if i+1 >= len(args) {
				writeErr("minibuild: -f requires a manifest path")
				return 2
			}
			i++
			manifestPath = args[i]
		case "--dry-run":
			dryRun = true
		case "--explain":
			explain = true
		case "--keep-going", "-k":
			keepGoing = true
		case "--json":
			jsonOut = true
		default:
			if len(a) > 0 && a[0] == '-' {
				writeErr("minibuild: unknown flag: " + a)
				return 2
			}
			targets = append(targets, a)
		}
	}

	m, err := buildx.LoadManifest(manifestPath)
	if err != nil {
		writeErr(err.Error())
		return 1
	}

	var outLog io.Writer = os.Stdout
	var errLog io.Writer = os.Stderr
	if jsonOut {
		outLog = os.Stderr
	}

	rep, err := buildx.ExecuteBuild(m, targets, buildx.BuildOpts{
		DryRun:    dryRun,
		Explain:   explain,
		KeepGoing: keepGoing,
		OutLog:    outLog,
		ErrLog:    errLog,
	})

	if jsonOut {
		encoded, jerr := jsonx.EncodeCanonicalJCS(rep.ToJSON())
		if jerr != nil {
			writeErr("minibuild: encode JSON: " + jerr.Error())
			return 1
		}
		_, _ = os.Stdout.Write(append(encoded, '\n'))
	}

	if err != nil || !rep.OK {
		return 1
	}
	return 0
}
