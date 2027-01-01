package main

import (
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/svgx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "svg-raster",
		Description: "Deterministic 2D SVG-subset anti-aliased rasterizer",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "render",
				Flags: []clispec.FlagSpec{
					{Name: "out", Type: "string", Required: true},
					{Name: "width", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "height", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "bg", Type: "string", HasDefault: true, Default: jsonx.StringVal("#00000000")},
				},
				Positionals: []clispec.PositionalSpec{
					{Name: "file", Type: "string", Required: false},
				},
			},
			{
				Name: "inspect",
				Positionals: []clispec.PositionalSpec{
					{Name: "file", Type: "string", Required: false},
				},
			},
		},
	}
}

func readInput(pos *jsonx.Value, hasPos bool) ([]byte, error) {
	if !hasPos || pos.Str == "" || pos.Str == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(pos.Str)
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK || len(out.Command) < 2 {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "svg-raster: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "svg-raster: missing subcommand (render|inspect)")
		}
		return 2
	}

	sub := out.Command[len(out.Command)-1]
	switch sub {
	case "inspect":
		fv, hasF := out.Positionals.Get("file")
		raw, err := readInput(fv, hasF)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: read input: %v\n", err)
			return 1
		}
		doc, err := svgx.ParseSVG(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: %v\n", err)
			return 1
		}
		b, err := jsonx.EncodeCanonicalJCS(svgx.InspectJSON(doc))
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: %v\n", err)
			return 1
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
		return 0

	case "render":
		outVal, _ := out.Flags.Get("out")
		outPath := outVal.Str
		w := 0
		if v, ok := out.Flags.Get("width"); ok && v.NumRaw != "" && v.NumRaw != "0" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n <= 0 {
				fmt.Fprintf(os.Stderr, "svg-raster: invalid --width %q\n", v.NumRaw)
				return 2
			}
			w = n
		} else if ok && v.NumRaw == "0" {
			// Check if user explicitly passed --width 0
			for _, a := range args {
				if a == "--width" || len(a) > 8 && a[:8] == "--width=" {
					fmt.Fprintln(os.Stderr, "svg-raster: --width must be > 0")
					return 2
				}
			}
		}
		h := 0
		if v, ok := out.Flags.Get("height"); ok && v.NumRaw != "" && v.NumRaw != "0" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n <= 0 {
				fmt.Fprintf(os.Stderr, "svg-raster: invalid --height %q\n", v.NumRaw)
				return 2
			}
			h = n
		} else if ok && v.NumRaw == "0" {
			for _, a := range args {
				if a == "--height" || len(a) > 9 && a[:9] == "--height=" {
					fmt.Fprintln(os.Stderr, "svg-raster: --height must be > 0")
					return 2
				}
			}
		}
		bgStr := "#00000000"
		if v, ok := out.Flags.Get("bg"); ok && v.Str != "" {
			bgStr = v.Str
		}
		bg, ok := svgx.ParseColor(bgStr)
		if !ok {
			fmt.Fprintf(os.Stderr, "svg-raster: invalid --bg color %q\n", bgStr)
			return 2
		}

		fv, hasF := out.Positionals.Get("file")
		raw, err := readInput(fv, hasF)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: read input: %v\n", err)
			return 1
		}
		doc, err := svgx.ParseSVG(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: %v\n", err)
			return 1
		}
		img, err := svgx.Rasterize(doc, w, h, bg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: %v\n", err)
			return 1
		}
		if outPath == "-" {
			bw := coreio.NewBufWriter(os.Stdout)
			if err := pngx.Encode(bw, img, pngx.FilterAuto); err != nil {
				fmt.Fprintf(os.Stderr, "svg-raster: png encode: %v\n", err)
				return 1
			}
			if err := bw.Flush(); err != nil {
				fmt.Fprintf(os.Stderr, "svg-raster: flush: %v\n", err)
				return 1
			}
			return 0
		}
		f, err := os.Create(outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: create %q: %v\n", outPath, err)
			return 1
		}
		bw := coreio.NewBufWriter(f)
		encErr := pngx.Encode(bw, img, pngx.FilterAuto)
		flErr := bw.Flush()
		clErr := f.Close()
		if encErr != nil || flErr != nil || clErr != nil {
			fmt.Fprintf(os.Stderr, "svg-raster: write %q failed\n", outPath)
			return 1
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
