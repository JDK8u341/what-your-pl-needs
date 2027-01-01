package main

import (
	"fmt"
	"math"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/phys2dx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "physics2d",
		Description: "Deterministic 2D rigid-body physics and impulse solver",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "sim",
				Flags: []clispec.FlagSpec{
					{Name: "scene", Type: "string", Required: true},
					{Name: "out", Type: "string", HasDefault: true, Default: jsonx.StringVal("-")},
					{Name: "steps", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "dt", Type: "float", HasDefault: true, Default: jsonx.FloatVal(0)},
					{Name: "snapshot-every", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "iters", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
				},
			},
			{
				Name: "svg-frame",
				Flags: []clispec.FlagSpec{
					{Name: "scene", Type: "string", Required: true},
					{Name: "step", Type: "int", Required: true},
					{Name: "out", Type: "string", Required: true},
				},
			},
		},
	}
}

func hasExplicitFlag(args []string, name string) bool {
	p1 := "--" + name
	p2 := "--" + name + "="
	for _, a := range args {
		if a == p1 || (len(a) > len(p2) && a[:len(p2)] == p2) {
			return true
		}
	}
	return false
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK || len(out.Command) < 2 {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "physics2d: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "physics2d: missing subcommand (sim|svg-frame)")
		}
		return 2
	}

	sceneVal, _ := out.Flags.Get("scene")
	rawScene, err := os.ReadFile(sceneVal.Str)
	if err != nil {
		fmt.Fprintf(os.Stderr, "physics2d: read scene %q: %v\n", sceneVal.Str, err)
		return 1
	}

	switch out.Command[len(out.Command)-1] {
	case "sim":
		stepsOverride := 0
		if hasExplicitFlag(args, "steps") {
			v, _ := out.Flags.Get("steps")
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "physics2d: --steps must be >= 1\n")
				return 2
			}
			stepsOverride = n
		}
		dtOverride := 0.0
		if hasExplicitFlag(args, "dt") {
			v, _ := out.Flags.Get("dt")
			f, err := v.Float64()
			if err != nil || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
				fmt.Fprintf(os.Stderr, "physics2d: --dt must be > 0\n")
				return 2
			}
			dtOverride = f
		}
		itersOverride := 0
		if hasExplicitFlag(args, "iters") {
			v, _ := out.Flags.Get("iters")
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "physics2d: --iters must be >= 1\n")
				return 2
			}
			itersOverride = n
		}
		snapEvery := 0
		if v, ok := out.Flags.Get("snapshot-every"); ok && v.NumRaw != "" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "physics2d: invalid --snapshot-every\n")
				return 2
			}
			snapEvery = n
		}

		w, err := phys2dx.ParseSceneJSON(rawScene)
		if err != nil {
			fmt.Fprintf(os.Stderr, "physics2d: %v\n", err)
			return 1
		}
		steps := w.Steps
		if stepsOverride > 0 {
			steps = stepsOverride
		}
		dt := w.Dt
		if dtOverride > 0 {
			dt = dtOverride
		}
		if itersOverride > 0 {
			w.VelocityIters = itersOverride
		}

		res := phys2dx.SimulateToJSON(w, steps, dt, snapEvery)
		b, err := jsonx.EncodeCanonicalJCS(res)
		if err != nil {
			fmt.Fprintf(os.Stderr, "physics2d: %v\n", err)
			return 1
		}
		b = append(b, '\n')
		outV, _ := out.Flags.Get("out")
		if outV.Str == "" || outV.Str == "-" {
			_, _ = os.Stdout.Write(b)
		} else {
			if err := os.WriteFile(outV.Str, b, 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "physics2d: write %q: %v\n", outV.Str, err)
				return 1
			}
		}
		return 0

	case "svg-frame":
		stepV, _ := out.Flags.Get("step")
		stepN, err := strconv.Atoi(stepV.NumRaw)
		if err != nil || stepN < 0 {
			fmt.Fprintln(os.Stderr, "physics2d: --step must be >= 0")
			return 2
		}
		outV, _ := out.Flags.Get("out")

		w, err := phys2dx.ParseSceneJSON(rawScene)
		if err != nil {
			fmt.Fprintf(os.Stderr, "physics2d: %v\n", err)
			return 1
		}
		for s := 0; s < stepN; s++ {
			phys2dx.Step(w, w.Dt)
		}
		svgBytes, err := phys2dx.ExportSVG(w)
		if err != nil {
			fmt.Fprintf(os.Stderr, "physics2d: export svg: %v\n", err)
			return 1
		}
		if err := os.WriteFile(outV.Str, svgBytes, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "physics2d: write %q: %v\n", outV.Str, err)
			return 1
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
