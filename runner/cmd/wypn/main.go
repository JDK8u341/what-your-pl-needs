package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/harness"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/report"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const version = "0.1.0"

func main() {
	os.Exit(runCLI(os.Args[1:], suites.DefaultRegistry(), os.Stdout, os.Stderr))
}

func runCLI(args []string, reg *suites.Registry, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "wypn version %s (%s/%s, %s)\n",
			version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "list":
		return cmdList(args[1:], reg, stdout, stderr)
	case "run":
		return cmdRun(args[1:], "", reg, stdout, stderr)
	case "test":
		return cmdTest(args[1:], reg, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "wypn: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `wypn — Black-Box Evaluation Runner for "What Your PL Needs"

Usage:
  wypn list [--stage N] [--json]
  wypn run  [--config wypn.toml] [--only 1,2,3|1-10] [--report report.json]
            [--repro-dir .wypn-repro] [--skip-stress] [--no-color] [--verbose]
  wypn test <id|range> [--config wypn.toml] [--report report.json]
            [--repro-dir .wypn-repro] [--skip-stress] [--no-color] [--verbose]
  wypn version

Exit Codes:
  0  All selected challenges passed (or list/version succeeded)
  1  One or more selected challenges failed
  2  CLI usage or configuration error
`)
}

func cmdList(args []string, reg *suites.Registry, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stageFilter := 0
	fs.Func("stage", "Filter by stage number (1-10)", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 10 {
			return fmt.Errorf("stage must be 1-10, got %q", value)
		}
		stageFilter = n
		return nil
	})
	asJSON := fs.Bool("json", false, "Output challenge catalog as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "wypn list: unexpected positional arguments %v\n", fs.Args())
		return 2
	}
	all := reg.All()
	filtered := make([]suites.ChallengeSuite, 0, len(all))
	for _, s := range all {
		if stageFilter > 0 && s.Stage != stageFilter {
			continue
		}
		filtered = append(filtered, s)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(filtered); err != nil {
			fmt.Fprintf(stderr, "wypn list: %v\n", err)
			return 2
		}
		return 0
	}

	if len(filtered) == 0 {
		fmt.Fprintln(stdout, "No challenge suites registered yet.")
		return 0
	}

	fmt.Fprintf(stdout, "%-4s %-15s %-5s %-4s %-12s %s\n", "ID", "SLUG", "STAGE", "TIER", "MODE", "DESIGN PRESSURES")
	fmt.Fprintln(stdout, strings.Repeat("-", 72))
	for _, s := range filtered {
		fmt.Fprintf(stdout, "#%02d  %-15s S%-4d %-4s %-12s %s\n",
			s.ID, s.Slug, s.Stage, s.HostTier, s.HarnessMode, strings.Join(s.DesignPressures, ", "))
	}
	return 0
}

func cmdTest(args []string, reg *suites.Registry, stdout, stderr io.Writer) int {
	// Support both `wypn test 1-10 --config foo.toml` and `wypn test --config foo.toml 1-10`.
	var target string
	var flagArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			// If this is a value-taking flag without '=', consume its value too.
			if !strings.Contains(a, "=") && isRunValueFlag(a) && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		if target == "" {
			target = a
		} else {
			fmt.Fprintf(stderr, "wypn test: unexpected extra argument %q\n", a)
			return 2
		}
	}
	if target == "" {
		fmt.Fprintln(stderr, "wypn test: missing required <id|range> argument (e.g. `wypn test 1-10`)")
		return 2
	}
	return cmdRun(flagArgs, target, reg, stdout, stderr)
}

func isRunValueFlag(arg string) bool {
	name := strings.TrimLeft(arg, "-")
	switch name {
	case "config", "only", "report", "repro-dir":
		return true
	default:
		return false
	}
}

func cmdRun(args []string, defaultOnly string, reg *suites.Registry, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "wypn.toml", "Path to wypn.toml")
	only := fs.String("only", defaultOnly, "Challenge selector (e.g. 1,2,3 or 1-10 or mininl)")
	reportPath := fs.String("report", "", "Write JSON evaluation report to this path")
	reproDir := fs.String("repro-dir", ".wypn-repro", "Directory to write failure reproduction bundles (empty disables)")
	soakSeconds := fs.Int("soak-seconds", 30, "Large #100 soak duration: 30 or 60 seconds (small case: 5 seconds)")
	skipStress := fs.Bool("skip-stress", false, "Skip Gate 2 stress / design-pressure cases")
	noColor := fs.Bool("no-color", false, "Disable ANSI color codes in terminal report")
	verbose := fs.Bool("verbose", false, "Print per-case execution logs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "wypn run: unexpected positional arguments %v (use --only or `wypn test <id|range>`)\n", fs.Args())
		return 2
	}

	if *soakSeconds != 30 && *soakSeconds != 60 {
		fmt.Fprintln(stderr, "wypn: --soak-seconds must be 30 or 60")
		return 2
	}
	cfg, err := config.LoadFile(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "wypn: %v\n", err)
		return 2
	}

	selected, err := reg.Select(*only)
	if err != nil {
		fmt.Fprintf(stderr, "wypn: %v\n", err)
		return 2
	}
	if len(selected) == 0 {
		fmt.Fprintln(stderr, "wypn: no challenge suites registered to run")
		return 2
	}

	var logW io.Writer
	if *verbose {
		logW = stderr
	}
	runner := harness.NewRunner(cfg, harness.RunOptions{
		ReproDir:   *reproDir,
		SkipStress: *skipStress, SoakSeconds: *soakSeconds,
		Verbose:   *verbose,
		LogWriter: logW,
	})

	runRes := runner.RunAll(context.Background(), selected)
	rep := report.Build(cfg.Language, runRes, *skipStress)

	report.RenderTerminal(stdout, rep, report.RenderOptions{NoColor: *noColor})

	if *reportPath != "" {
		if err := report.WriteJSON(*reportPath, rep); err != nil {
			fmt.Fprintf(stderr, "wypn: %v\n", err)
			return 2
		}
		fmt.Fprintf(stderr, "Wrote report to %s\n", *reportPath)
	}

	if rep.Summary.Failed > 0 {
		return 1
	}
	return 0
}
