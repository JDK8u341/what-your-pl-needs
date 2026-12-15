package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

const maxInputBytes int64 = 256 << 20

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("depgraph: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("depgraph: " + msg + "\n"))
	os.Exit(1)
}

func readGraphBytes(fileVal *jsonx.Value) []byte {
	var f *os.File
	shouldClose := false
	if fileVal == nil || fileVal.Kind != jsonx.KindString || len(fileVal.Str) == 0 || fileVal.Str == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(fileVal.Str)
		if err != nil {
			runError(fileVal.Str + ": " + err.Error())
		}
		f = opened
		shouldClose = true
	}
	if shouldClose {
		defer f.Close()
	}

	br := coreio.NewBufReader(f)
	data, err := br.ReadAllBounded(maxInputBytes)
	if err != nil {
		runError(err.Error())
	}
	return data
}

func finishStdoutLine(bw *coreio.BufWriter, err error) {
	if err != nil {
		runError(err.Error())
	}
	if err := bw.WriteByte('\n'); err != nil {
		runError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func joinArrow(parts []string) string {
	var buf []byte
	for i, s := range parts {
		if i > 0 {
			buf = append(buf, " -> "...)
		}
		buf = append(buf, s...)
	}
	return string(buf)
}

func main() {
	spec := graphx.CLISpec()
	outcome := clispec.Parse(spec, os.Args[1:], nil)
	if outcome.HelpRequested {
		_, _ = os.Stdout.Write([]byte(outcome.HelpText))
		return
	}
	if !outcome.OK {
		if len(outcome.Errors) > 0 {
			usageError(outcome.Errors[0].Message)
		}
		usageError("invalid command line arguments")
	}
	if len(outcome.Command) < 2 {
		usageError("missing subcommand (scc, topo, cycle, impact, critical-path, dot)")
	}

	subcmd := outcome.Command[1]
	fileVal, _ := outcome.Positionals.Get("file")
	raw := readGraphBytes(fileVal)

	g, err := graphx.ParseJSON(raw)
	raw = nil
	if err != nil {
		runError(err.Error())
	}

	bw := coreio.NewBufWriter(os.Stdout)
	switch subcmd {
	case "scc":
		finishStdoutLine(bw, g.AnalyzeSCC().WriteJSON(bw))

	case "topo":
		res := g.KahnTopoSort()
		finishStdoutLine(bw, res.WriteJSON(bw))
		if !res.IsDAG {
			runError("cycle detected: " + joinArrow(res.Cycle))
		}

	case "cycle":
		finishStdoutLine(bw, g.FindShortestCycle().WriteJSON(bw))

	case "impact":
		nodeVal, ok := outcome.Flags.Get("node")
		if !ok || nodeVal == nil || nodeVal.Kind != jsonx.KindString {
			usageError("impact requires --node <ID>")
		}
		impacted, err := g.ImpactReachable(nodeVal.Str)
		if err != nil {
			runError(err.Error())
		}
		finishStdoutLine(bw, graphx.WriteImpactJSON(bw, nodeVal.Str, impacted))

	case "critical-path":
		res, err := g.CriticalPath()
		if err != nil {
			runError(err.Error())
		}
		finishStdoutLine(bw, res.WriteJSON(bw))

	case "dot":
		if err := g.ExportDOT(bw); err != nil {
			runError(err.Error())
		}

	default:
		usageError("unknown subcommand: " + subcmd)
	}
}
