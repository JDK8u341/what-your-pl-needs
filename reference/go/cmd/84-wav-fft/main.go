package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/audiox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "wav-fft",
		Description: "Polyphonic WAV synthesizer and Radix-2 FFT analyzer",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "synth",
				Flags: []clispec.FlagSpec{
					{Name: "score", Type: "string", Required: true},
					{Name: "out", Type: "string", Required: true},
					{Name: "format", Type: "enum", Enum: []string{"pcm16", "f32"}, HasDefault: true, Default: jsonx.StringVal("pcm16")},
				},
			},
			{
				Name: "analyze",
				Flags: []clispec.FlagSpec{
					{Name: "in", Type: "string", Required: true},
					{Name: "fft-size", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "hop", Type: "int", HasDefault: true, Default: jsonx.IntVal(0)},
					{Name: "top-peaks", Type: "int", HasDefault: true, Default: jsonx.IntVal(5)},
					{Name: "spectrogram", Type: "string", HasDefault: true, Default: jsonx.StringVal("")},
				},
			},
		},
	}
}

func hasExplicitFlag(args []string, flagName string) bool {
	for _, a := range args {
		if a == "--"+flagName || (len(a) > len(flagName)+3 && a[:len(flagName)+3] == "--"+flagName+"=") {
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
			fmt.Fprintf(os.Stderr, "wav-fft: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "wav-fft: missing subcommand (synth|analyze)")
		}
		return 2
	}

	switch out.Command[len(out.Command)-1] {
	case "synth":
		scoreVal, _ := out.Flags.Get("score")
		outVal, _ := out.Flags.Get("out")
		fmtVal, _ := out.Flags.Get("format")

		rawScore, err := os.ReadFile(scoreVal.Str)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: read score: %v\n", err)
			return 1
		}
		sc, err := audiox.ParseScoreJSON(rawScore)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		samples, err := audiox.SynthesizeScore(sc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		wavFmt := audiox.FormatPCM16
		if fmtVal.Str == "f32" {
			wavFmt = audiox.FormatFloat32
		}
		wavBytes, err := audiox.EncodeWAV(samples, sc.SampleRate, wavFmt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		if err := os.WriteFile(outVal.Str, wavBytes, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: write %q: %v\n", outVal.Str, err)
			return 1
		}
		return 0

	case "analyze":
		inVal, _ := out.Flags.Get("in")
		fftSize := 0
		if v, ok := out.Flags.Get("fft-size"); ok && v.NumRaw != "" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "wav-fft: invalid --fft-size %q\n", v.NumRaw)
				return 2
			}
			if hasExplicitFlag(args, "fft-size") {
				if n < 16 || n > 65536 || !audiox.IsPowerOfTwo(n) {
					fmt.Fprintf(os.Stderr, "wav-fft: --fft-size %d must be a power of 2 in [16..65536]\n", n)
					return 2
				}
			}
			fftSize = n
		}
		hop := 0
		if v, ok := out.Flags.Get("hop"); ok && v.NumRaw != "" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || (hasExplicitFlag(args, "hop") && n < 1) {
				fmt.Fprintf(os.Stderr, "wav-fft: invalid --hop %q\n", v.NumRaw)
				return 2
			}
			hop = n
		}
		topK := 5
		if v, ok := out.Flags.Get("top-peaks"); ok && v.NumRaw != "" {
			n, err := strconv.Atoi(v.NumRaw)
			if err != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "wav-fft: invalid --top-peaks %q\n", v.NumRaw)
				return 2
			}
			topK = n
		}
		specPath := ""
		if v, ok := out.Flags.Get("spectrogram"); ok {
			specPath = v.Str
		}

		rawWAV, err := os.ReadFile(inVal.Str)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: read %q: %v\n", inVal.Str, err)
			return 1
		}
		wav, err := audiox.DecodeWAV(rawWAV)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		rep, specImg, err := audiox.Analyze(wav, fftSize, hop, topK, specPath != "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		if specPath != "" && specImg != nil {
			f, err := os.Create(specPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "wav-fft: create spectrogram %q: %v\n", specPath, err)
				return 1
			}
			bw := coreio.NewBufWriter(f)
			e1 := pngx.Encode(bw, specImg, pngx.FilterAuto)
			e2 := bw.Flush()
			e3 := f.Close()
			if e1 != nil || e2 != nil || e3 != nil {
				fmt.Fprintf(os.Stderr, "wav-fft: write spectrogram %q failed\n", specPath)
				return 1
			}
		}
		b, err := jsonx.EncodeCanonicalJCS(audiox.ReportToJSON(rep))
		if err != nil {
			fmt.Fprintf(os.Stderr, "wav-fft: %v\n", err)
			return 1
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
