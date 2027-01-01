package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/rayx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "bvh-ray",
		Description: "Deterministic 3D raytracer with SAH-BVH",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "render",
				Flags: []clispec.FlagSpec{
					{Name: "scene", Type: "string", Required: true},
					{Name: "out", Type: "string", Required: true},
					{Name: "width", Type: "int", HasDefault: true, Default: jsonx.IntVal(320)},
					{Name: "height", Type: "int", HasDefault: true, Default: jsonx.IntVal(240)},
					{Name: "samples", Type: "int", HasDefault: true, Default: jsonx.IntVal(4)},
					{Name: "max-depth", Type: "int", HasDefault: true, Default: jsonx.IntVal(8)},
					{Name: "seed", Type: "int", HasDefault: true, Default: jsonx.IntVal(42)},
					{Name: "workers", Type: "int", HasDefault: true, Default: jsonx.IntVal(1)},
				},
			},
			{
				Name: "bench-bvh",
				Flags: []clispec.FlagSpec{
					{Name: "scene", Type: "string", Required: true},
				},
			},
		},
	}
}

func getIntFlag(flags *mapxWrap, name string, minVal int) (int, bool) {
	v, ok := flags.m.Get(name)
	if !ok || v.NumRaw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v.NumRaw)
	if err != nil || n < minVal {
		return 0, false
	}
	return n, true
}

type mapxWrap struct {
	m interface {
		Get(key string) (*jsonx.Value, bool)
	}
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK || len(out.Command) < 2 {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "bvh-ray: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "bvh-ray: missing subcommand (render|bench-bvh)")
		}
		return 2
	}

	sub := out.Command[len(out.Command)-1]
	sceneVal, _ := out.Flags.Get("scene")
	scenePath := sceneVal.Str
	rawScene, err := os.ReadFile(scenePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bvh-ray: read scene %q: %v\n", scenePath, err)
		return 1
	}

	switch sub {
	case "bench-bvh":
		sc, err := rayx.ParseSceneJSON(rawScene, filepath.Dir(scenePath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: %v\n", err)
			return 1
		}
		b, err := jsonx.EncodeCanonicalJCS(rayx.BenchBVHJSON(sc))
		if err != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: %v\n", err)
			return 1
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
		return 0

	case "render":
		fw := &mapxWrap{m: out.Flags}
		w, okW := getIntFlag(fw, "width", 1)
		h, okH := getIntFlag(fw, "height", 1)
		samples, okS := getIntFlag(fw, "samples", 1)
		maxDepth, okD := getIntFlag(fw, "max-depth", 1)
		workers, okK := getIntFlag(fw, "workers", 1)
		if !okW || !okH || !okS || !okD || !okK {
			fmt.Fprintln(os.Stderr, "bvh-ray: invalid numeric flag (width/height/samples/max-depth/workers must be >= 1)")
			return 2
		}
		seedV, _ := out.Flags.Get("seed")
		seedU64, err := strconv.ParseUint(seedV.NumRaw, 10, 64)
		if err != nil {
			seedI64, err2 := strconv.ParseInt(seedV.NumRaw, 10, 64)
			if err2 != nil {
				fmt.Fprintf(os.Stderr, "bvh-ray: invalid --seed %q\n", seedV.NumRaw)
				return 2
			}
			seedU64 = uint64(seedI64)
		}

		sc, err := rayx.ParseSceneJSON(rawScene, filepath.Dir(scenePath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: %v\n", err)
			return 1
		}
		img, err := rayx.RenderScene(sc, rayx.RenderOptions{
			Width:    w,
			Height:   h,
			Samples:  samples,
			MaxDepth: maxDepth,
			Seed:     seedU64,
			Workers:  workers,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: %v\n", err)
			return 1
		}
		outVal, _ := out.Flags.Get("out")
		outPath := outVal.Str
		if outPath == "-" {
			bw := coreio.NewBufWriter(os.Stdout)
			if err := pngx.Encode(bw, img, pngx.FilterAuto); err != nil {
				fmt.Fprintf(os.Stderr, "bvh-ray: png encode: %v\n", err)
				return 1
			}
			if err := bw.Flush(); err != nil {
				fmt.Fprintf(os.Stderr, "bvh-ray: flush: %v\n", err)
				return 1
			}
			return 0
		}
		f, err := os.Create(outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: create %q: %v\n", outPath, err)
			return 1
		}
		bw := coreio.NewBufWriter(f)
		encErr := pngx.Encode(bw, img, pngx.FilterAuto)
		flErr := bw.Flush()
		clErr := f.Close()
		if encErr != nil || flErr != nil || clErr != nil {
			fmt.Fprintf(os.Stderr, "bvh-ray: write %q failed\n", outPath)
			return 1
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
