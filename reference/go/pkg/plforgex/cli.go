package plforgex

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
)

// CLI dispatches the 4 PlForge service roles: gateway, core, worker, obs.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: plforge <gateway|core|worker|obs> [flags]")
		return 2
	}
	role := args[0]
	rest := args[1:]

	switch role {
	case "gateway":
		listen := "127.0.0.1:0"
		cfgPath := ""
		obsURL := ""
		soakSec := 0
		for i := 0; i < len(rest); i++ {
			if i+1 >= len(rest) {
				fmt.Fprintf(stderr, "plforge gateway: flag %q requires value\n", rest[i])
				return 2
			}
			f := rest[i]
			i++
			v := rest[i]
			switch f {
			case "--listen":
				listen = v
			case "--config":
				cfgPath = v
			case "--obs":
				obsURL = v
			case "--soak-seconds":
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					fmt.Fprintf(stderr, "plforge gateway: invalid --soak-seconds %q\n", v)
					return 2
				}
				soakSec = n
			default:
				fmt.Fprintf(stderr, "plforge gateway: unknown flag %q\n", f)
				return 2
			}
		}
		_ = soakSec
		return StartGateway(listen, cfgPath, obsURL, stdin, stdout, stderr)

	case "core":
		listen := "127.0.0.1:0"
		dataDir := ""
		nodeID := "core-1"
		obsURL := ""
		noiseKey := ""
		for i := 0; i < len(rest); i++ {
			if i+1 >= len(rest) {
				fmt.Fprintf(stderr, "plforge core: flag %q requires value\n", rest[i])
				return 2
			}
			f := rest[i]
			i++
			v := rest[i]
			switch f {
			case "--listen":
				listen = v
			case "--data-dir":
				dataDir = v
			case "--node-id":
				nodeID = v
			case "--obs":
				obsURL = v
			case "--noise-key":
				noiseKey = v
			default:
				fmt.Fprintf(stderr, "plforge core: unknown flag %q\n", f)
				return 2
			}
		}
		return StartCore(listen, dataDir, nodeID, obsURL, noiseKey, stdin, stdout, stderr)

	case "worker":
		listen := "127.0.0.1:0"
		coreCSV := ""
		dataDir := ""
		nodeID := "worker-1"
		obsURL := ""
		for i := 0; i < len(rest); i++ {
			if i+1 >= len(rest) {
				fmt.Fprintf(stderr, "plforge worker: flag %q requires value\n", rest[i])
				return 2
			}
			f := rest[i]
			i++
			v := rest[i]
			switch f {
			case "--listen":
				listen = v
			case "--core":
				coreCSV = v
			case "--data-dir":
				dataDir = v
			case "--node-id":
				nodeID = v
			case "--obs":
				obsURL = v
			default:
				fmt.Fprintf(stderr, "plforge worker: unknown flag %q\n", f)
				return 2
			}
		}
		if coreCSV == "" {
			fmt.Fprintln(stderr, "plforge worker: --core is required")
			return 2
		}
		coreURLs := strings.Split(coreCSV, ",")
		return StartWorker(listen, coreURLs, dataDir, nodeID, obsURL, stdin, stdout, stderr)

	case "obs":
		listen := "127.0.0.1:0"
		clockMode := "system"
		maxSeries := 4096
		for i := 0; i < len(rest); i++ {
			if i+1 >= len(rest) {
				fmt.Fprintf(stderr, "plforge obs: flag %q requires value\n", rest[i])
				return 2
			}
			f := rest[i]
			i++
			v := rest[i]
			switch f {
			case "--listen":
				listen = v
			case "--clock-mode":
				clockMode = v
			case "--max-series":
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 {
					fmt.Fprintf(stderr, "plforge obs: invalid --max-series %q\n", v)
					return 2
				}
				maxSeries = n
			default:
				fmt.Fprintf(stderr, "plforge obs: unknown flag %q\n", f)
				return 2
			}
		}
		if clockMode != "system" && clockMode != "virtual" {
			fmt.Fprintf(stderr, "plforge obs: invalid --clock-mode %q\n", clockMode)
			return 2
		}
		return StartObs(listen, clockMode == "virtual", maxSeries, stdin, stdout, stderr)

	default:
		fmt.Fprintf(stderr, "plforge: unknown role %q\n", role)
		return 2
	}
}

var _ = clispec.RenderHelp
