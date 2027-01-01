package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/report"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

func TestCLIHelper(t *testing.T) {
	if os.Getenv("WYPN_CLI_HELPER") != "1" {
		return
	}
	_, _ = io.Copy(os.Stdout, os.Stdin)
	os.Exit(0)
}

func TestVersionAndList(t *testing.T) {
	reg := suites.NewRegistry()
	var out, errBuf bytes.Buffer

	if code := runCLI([]string{"version"}, reg, &out, &errBuf); code != 0 {
		t.Fatalf("version exited %d", code)
	}
	if !strings.Contains(out.String(), "wypn version") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	// Empty list
	out.Reset()
	if code := runCLI([]string{"list"}, reg, &out, &errBuf); code != 0 {
		t.Fatalf("list exited %d", code)
	}
	if !strings.Contains(out.String(), "No challenge suites registered") {
		t.Fatalf("unexpected empty list output: %q", out.String())
	}

	// Registered list
	_ = reg.Add(suites.ChallengeSuite{
		ID: 1, Slug: "mininl", Title: "MiniNL", Stage: 1, HostTier: "L0",
		HarnessMode: "cli-stdio", DesignPressures: []string{"DP-01", "DP-06"},
	})
	out.Reset()
	if code := runCLI([]string{"list"}, reg, &out, &errBuf); code != 0 {
		t.Fatalf("list exited %d", code)
	}
	if !strings.Contains(out.String(), "#01") || !strings.Contains(out.String(), "mininl") {
		t.Fatalf("unexpected list output:\n%s", out.String())
	}
}

func TestRunAndTestSubcommandsEndToEnd(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "wypn.toml")
	reportPath := filepath.Join(dir, "report.json")
	reproDir := filepath.Join(dir, ".wypn-repro")

	tomlContent := "[language]\nname = \"CLIHelper\"\nversion = \"1.0\"\n\n" +
		"[lifecycle]\nrun_cmd = ['" + exe + "', '-test.run=^TestCLIHelper$']\n\n" +
		"[env]\nWYPN_CLI_HELPER = \"1\"\n"
	if err := os.WriteFile(cfgPath, []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := suites.NewRegistry()
	_ = reg.Add(suites.ChallengeSuite{
		ID: 1, Slug: "mininl", Title: "MiniNL", Stage: 1, HostTier: "L0",
		HarnessMode: "cli-stdio", DesignPressures: []string{"DP-01", "DP-06"},
		Cases: func() []suites.TestCase {
			return []suites.TestCase{{
				Name:     "smoke-echo",
				Category: suites.CategorySmoke,
				Stdin:    []byte("hello\n"),
				Oracle:   oracle.ExactBytes{Expected: []byte("hello\n")},
			}}
		},
	})

	var out, errBuf bytes.Buffer
	code := runCLI([]string{
		"test", "1",
		"--config", cfgPath,
		"--report", reportPath,
		"--repro-dir", reproDir,
		"--no-color",
	}, reg, &out, &errBuf)
	if code != 0 {
		t.Fatalf("wypn test 1 exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Passed: 1 / 1") || !strings.Contains(out.String(), "Progress: 1") {
		t.Fatalf("unexpected terminal summary:\n%s", out.String())
	}

	raw, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("missing report.json: %v", err)
	}
	var rep report.Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("invalid report.json: %v", err)
	}
	if rep.Summary.Passed != 1 || rep.Summary.Progress != 1 || !rep.Baseline.Calibrated || rep.Baseline.MBaseBytes == 0 {
		t.Fatalf("unexpected report summary/baseline: summary=%+v baseline=%+v", rep.Summary, rep.Baseline)
	}
}

func TestListRejectsInvalidSelection(t *testing.T) {
	for _, args := range [][]string{{"list", "--stage", "11"}, {"list", "--stage", "0"}, {"list", "--stage=-2"}, {"list", "stray"}} {
		var out, diag bytes.Buffer
		if code := runCLI(args, suites.NewRegistry(), &out, &diag); code != 2 || out.Len() != 0 || diag.Len() == 0 {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out.String(), diag.String())
		}
	}
}
