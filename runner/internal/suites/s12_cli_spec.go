package suites

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite12CLISpec() ChallengeSuite {
	return ChallengeSuite{
		ID:              12,
		Slug:            "cli-spec",
		Title:           "Declarative POSIX/GNU CLI & Subcommand Parser",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-04"},
		Reuses:          []int{3, 5, 11},
		Cases:           buildCases12CLISpec,
	}
}

func buildCases12CLISpec() []TestCase {
	baseSchema := []byte(`{
  "name": "mytool",
  "description": "Demo CLI tool",
  "flags": [
    {"name": "verbose", "short": "v", "type": "bool", "repeatable": true, "description": "Verbose mode"},
    {"name": "color", "type": "bool", "default": true, "description": "Enable color"},
    {"name": "output", "short": "o", "type": "string", "env": "MYTOOL_OUT", "default": "out.txt", "description": "Output path"},
    {"name": "pat", "type": "string", "description": "Pattern"},
    {"name": "format", "type": "enum", "enum": ["json", "toml", "csv"], "default": "json"},
    {"name": "count", "short": "n", "type": "int", "default": 10},
    {"name": "ratio", "type": "float"}
  ],
  "positionals": [
    {"name": "input", "type": "string", "required": true},
    {"name": "extra", "type": "string", "variadic": true}
  ]
}`)

	precedenceSchema := []byte(`{
  "name": "prec",
  "flags": [
    {"name": "tag", "type": "string", "env": "WYPN_TAG", "default": "def-tag"},
    {"name": "emptyenv", "type": "string", "env": "WYPN_EMPTY_ENV", "default": "def-empty"},
    {"name": "fromdef", "type": "string", "env": "WYPN_UNSET_ENV", "default": "def-val"},
    {"name": "nodef", "type": "string", "env": "WYPN_UNSET_ENV2"}
  ]
}`)

	subcmdSchema := []byte(`{
  "name": "tool",
  "description": "Root tool",
  "flags": [
    {"name": "verbose", "short": "v", "type": "bool", "default": false, "description": "Global verbose"},
    {"name": "output", "short": "o", "type": "string", "default": "root.out", "description": "Global output"}
  ],
  "subcommands": [
    {
      "name": "remote",
      "description": "Manage remotes",
      "subcommands": [
        {
          "name": "add",
          "description": "Add a remote",
          "flags": [
            {"name": "output", "short": "o", "type": "string", "default": "add.out", "description": "Shadowed add output"},
            {"name": "force", "short": "f", "type": "bool", "default": false, "description": "Force overwrite"}
          ],
          "positionals": [
            {"name": "name", "type": "string", "required": true},
            {"name": "url", "type": "string", "required": true}
          ]
        }
      ]
    }
  ]
}`)

	multiErrSchema := []byte(`{
  "name": "errtool",
  "flags": [
    {"name": "count", "short": "n", "type": "int"},
    {"name": "format", "type": "enum", "enum": ["json", "csv"]},
    {"name": "token", "type": "string", "required": true}
  ],
  "positionals": [
    {"name": "target", "type": "string", "required": true}
  ]
}`)

	checkErrorCodes := func(wantPairs [][2]string) oracle.Oracle {
		return oracle.AllOf{
			Oracles: []oracle.Oracle{
				oracle.ExitAndNonEmptyStderr{WantExit: 1},
				oracle.CustomFunc{
					Label: "clispec-error-codes",
					Fn: func(act oracle.Actual) oracle.Result {
						var doc struct {
							OK     bool `json:"ok"`
							Errors []struct {
								Code    string `json:"code"`
								Target  string `json:"target"`
								Message string `json:"message"`
							} `json:"errors"`
						}
						if err := json.Unmarshal(act.Stdout, &doc); err != nil {
							return oracle.Result{
								Passed:   false,
								Message:  fmt.Sprintf("stdout is not valid error JSON: %v", err),
								Expected: "valid JSON error object with ok=false",
								Actual:   string(act.Stdout),
							}
						}
						if doc.OK {
							return oracle.Result{Passed: false, Message: "expected ok=false, got ok=true", Actual: string(act.Stdout)}
						}
						gotSet := make(map[[2]string]bool, len(doc.Errors))
						for i, e := range doc.Errors {
							if strings.TrimSpace(e.Message) == "" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("errors[%d] has empty message", i), Actual: string(act.Stdout)}
							}
							gotSet[[2]string{e.Code, e.Target}] = true
						}
						if len(doc.Errors) != len(wantPairs) {
							return oracle.Result{
								Passed:   false,
								Message:  fmt.Sprintf("error count = %d, want %d", len(doc.Errors), len(wantPairs)),
								Expected: fmt.Sprintf("%v", wantPairs),
								Actual:   string(act.Stdout),
							}
						}
						for _, wp := range wantPairs {
							if !gotSet[wp] {
								return oracle.Result{
									Passed:   false,
									Message:  fmt.Sprintf("missing expected error (%s, %q)", wp[0], wp[1]),
									Expected: fmt.Sprintf("%v", wantPairs),
									Actual:   string(act.Stdout),
								}
							}
						}
						return oracle.Result{Passed: true, Message: "ok"}
					},
				},
			},
		}
	}

	// Gate 2 Stress: 200 flags in schema + N=200 vs 10N=2,000 args (~6.3 KB cmdline, Windows-safe).
	var stressSchemaBuf strings.Builder
	stressSchemaBuf.WriteString(`{"name":"big","flags":[{"name":"verbose","short":"v","type":"bool","repeatable":true}`)
	for i := 0; i < 199; i++ {
		fmt.Fprintf(&stressSchemaBuf, `,{"name":"flag_%03d","type":"int","default":%d}`, i, i)
	}
	stressSchemaBuf.WriteString(`],"positionals":[{"name":"items","type":"string","variadic":true}]}`)
	stressSchema := []byte(stressSchemaBuf.String())

	buildStressArgv := func(totalArgs int) []string {
		half := totalArgs / 2
		argv := []string{"parse", "--schema", "schema.json", "--"}
		// half bool repeats packed in clusters of 10 (-vvvvvvvvvv)
		for i := 0; i < half/10; i++ {
			argv = append(argv, "-vvvvvvvvvv")
		}
		// half variadic positionals
		for i := 0; i < half; i++ {
			argv = append(argv, fmt.Sprintf("a%03d", i))
		}
		return argv
	}
	verifyStressOutput := func(totalArgs int) oracle.Oracle {
		half := totalArgs / 2
		return oracle.CustomFunc{
			Label: fmt.Sprintf("clispec-stress-%d", totalArgs),
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
				}
				var doc struct {
					OK          bool                       `json:"ok"`
					Flags       map[string]json.RawMessage `json:"flags"`
					Sources     map[string]string          `json:"sources"`
					Positionals map[string]json.RawMessage `json:"positionals"`
				}
				if err := json.Unmarshal(act.Stdout, &doc); err != nil {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("invalid json: %v", err), Actual: string(act.Stdout)}
				}
				if !doc.OK || doc.Sources["verbose"] != "cli" {
					return oracle.Result{Passed: false, Message: "unexpected ok/source", Actual: string(act.Stdout)}
				}
				var verb []bool
				if err := json.Unmarshal(doc.Flags["verbose"], &verb); err != nil || len(verb) != half {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("verbose len = %d, want %d", len(verb), half)}
				}
				var items []string
				if err := json.Unmarshal(doc.Positionals["items"], &items); err != nil || len(items) != half {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("items len = %d, want %d", len(items), half)}
				}
				if items[0] != "a000" || items[half-1] != fmt.Sprintf("a%03d", half-1) {
					return oracle.Result{Passed: false, Message: "positional boundary value mismatch"}
				}
				return oracle.Result{Passed: true, Message: "ok"}
			},
		}
	}

	return []TestCase{
		{
			Name:        "basic_flags_and_pos",
			Category:    CategorySmoke,
			Description: "Long/short flags, typed int/float/enum coercion, required + variadic positionals",
			Argv:        []string{"parse", "--schema", "spec.json", "--", "--count", "42", "--ratio", "1.5", "-o", "out.bin", "main.src", "a.src", "b.src"},
			Fixtures:    []FixtureFile{{RelPath: "spec.json", Content: baseSchema}},
			UnsetEnv:    []string{"MYTOOL_OUT"},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"ok": true,
					"command": ["mytool"],
					"flags": {"verbose": [], "color": true, "output": "out.bin", "pat": null, "format": "json", "count": 42, "ratio": 1.5},
					"sources": {"verbose": "unset", "color": "default", "output": "cli", "pat": "unset", "format": "default", "count": "cli", "ratio": "cli"},
					"positionals": {"input": "main.src", "extra": ["a.src", "b.src"]}
				}`,
				WantExit: 0,
			},
		},
		{
			Name:        "short_clustering_attached",
			Category:    CategoryConformance,
			Description: "Short clustering -vvofile.bin, --no-color bool negation, and --pat=-x leading-dash value",
			Argv:        []string{"parse", "--schema", "spec.json", "--", "-vvofile.bin", "--no-color", "--pat=-x", "--format=toml", "in.txt"},
			Fixtures:    []FixtureFile{{RelPath: "spec.json", Content: baseSchema}},
			UnsetEnv:    []string{"MYTOOL_OUT"},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"ok": true,
					"command": ["mytool"],
					"flags": {"verbose": [true, true], "color": false, "output": "file.bin", "pat": "-x", "format": "toml", "count": 10, "ratio": null},
					"sources": {"verbose": "cli", "color": "cli", "output": "cli", "pat": "cli", "format": "cli", "count": "default", "ratio": "unset"},
					"positionals": {"input": "in.txt", "extra": []}
				}`,
				WantExit: 0,
			},
		},
		{
			Name:        "end_of_opts_and_dash",
			Category:    CategoryConformance,
			Description: "Standalone '-' is positional and '--' stops option parsing even for --help and -x",
			Argv:        []string{"parse", "--schema", "spec.json", "--", "-", "--", "--not-a-flag", "--help", "-x"},
			Fixtures:    []FixtureFile{{RelPath: "spec.json", Content: baseSchema}},
			UnsetEnv:    []string{"MYTOOL_OUT"},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"ok": true,
					"command": ["mytool"],
					"flags": {"verbose": [], "color": true, "output": "out.txt", "pat": null, "format": "json", "count": 10, "ratio": null},
					"sources": {"verbose": "unset", "color": "default", "output": "default", "pat": "unset", "format": "default", "count": "default", "ratio": "unset"},
					"positionals": {"input": "-", "extra": ["--not-a-flag", "--help", "-x"]}
				}`,
				WantExit: 0,
			},
		},
		{
			Name:        "precedence_empty_values",
			Category:    CategoryConformance,
			Description: "cli > env > default > unset preserving explicit empty string from CLI and env",
			Argv:        []string{"parse", "--schema", "prec.json", "--", "--tag="},
			Fixtures:    []FixtureFile{{RelPath: "prec.json", Content: precedenceSchema}},
			Env:         map[string]string{"WYPN_TAG": "from_env", "WYPN_EMPTY_ENV": ""},
			UnsetEnv:    []string{"WYPN_UNSET_ENV", "WYPN_UNSET_ENV2"},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"ok": true,
					"command": ["prec"],
					"flags": {"tag": "", "emptyenv": "", "fromdef": "def-val", "nodef": null},
					"sources": {"tag": "cli", "emptyenv": "env", "fromdef": "default", "nodef": "unset"},
					"positionals": {}
				}`,
				WantExit: 0,
			},
		},
		{
			Name:        "nested_subcommands",
			Category:    CategoryConformance,
			Description: "2-level nested subcommand inherits parent flag and shadows child flag",
			Argv:        []string{"parse", "--schema", "sub.json", "--", "-v", "remote", "add", "-f", "origin", "https://example.com"},
			Fixtures:    []FixtureFile{{RelPath: "sub.json", Content: subcmdSchema}},
			Oracle: oracle.CanonicalJSON{
				ExpectedJSON: `{
					"ok": true,
					"command": ["tool", "remote", "add"],
					"flags": {"verbose": true, "output": "add.out", "force": true},
					"sources": {"verbose": "cli", "output": "default", "force": "cli"},
					"positionals": {"name": "origin", "url": "https://example.com"}
				}`,
				WantExit: 0,
			},
		},
		{
			Name:        "help_subcommand",
			Category:    CategoryConformance,
			Description: "help --subcommand renders USAGE, FLAGS, and ARGUMENTS for nested subcommand",
			Argv:        []string{"help", "--schema", "sub.json", "--subcommand", "remote add"},
			Fixtures:    []FixtureFile{{RelPath: "sub.json", Content: subcmdSchema}},
			Oracle: oracle.CustomFunc{
				Label: "clispec-help-sections",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					s := string(act.Stdout)
					for _, sub := range []string{"USAGE:", "tool remote add", "FLAGS:", "--force", "ARGUMENTS:", "name", "url"} {
						if !strings.Contains(s, sub) {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("help output missing %q", sub), Actual: s}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "parse_help_intercept",
			Category:    CategoryConformance,
			Description: "--help before '--' in TARGET_ARGV renders help and exits 0",
			Argv:        []string{"parse", "--schema", "sub.json", "--", "remote", "--help"},
			Fixtures:    []FixtureFile{{RelPath: "sub.json", Content: subcmdSchema}},
			Oracle: oracle.CustomFunc{
				Label: "clispec-parse-help",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("want exit 0, got %d", act.ExitCode), Actual: string(act.Stderr)}
					}
					s := string(act.Stdout)
					for _, sub := range []string{"USAGE:", "tool remote", "SUBCOMMANDS:", "add"} {
						if !strings.Contains(s, sub) {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("help output missing %q", sub), Actual: s}
						}
					}
					return oracle.Result{Passed: true, Message: "ok"}
				},
			},
		},
		{
			Name:        "multi_error_accumulation",
			Category:    CategoryAdversarial,
			Description: "Collects ALL 5 errors in one invocation without aborting on the first",
			Argv:        []string{"parse", "--schema", "err.json", "--", "--bogus", "--count", "notanint", "--format", "yaml", "ok_target", "extra_pos"},
			Fixtures:    []FixtureFile{{RelPath: "err.json", Content: multiErrSchema}},
			Oracle: checkErrorCodes([][2]string{
				{"UNKNOWN_FLAG", "--bogus"},
				{"INVALID_TYPE", "--count"},
				{"INVALID_ENUM", "--format"},
				{"MISSING_REQUIRED", "--token"},
				{"UNEXPECTED_POSITIONAL", "extra_pos"},
			}),
		},
		{
			Name:        "missing_value_trailing_short",
			Category:    CategoryAdversarial,
			Description: "Trailing non-bool short flag '-o' emits MISSING_VALUE and exits 1",
			Argv:        []string{"parse", "--schema", "spec.json", "--", "in.txt", "-o"},
			Fixtures:    []FixtureFile{{RelPath: "spec.json", Content: baseSchema}},
			Oracle:      checkErrorCodes([][2]string{{"MISSING_VALUE", "-o"}}),
		},
		{
			Name:        "bad_schema_json",
			Category:    CategoryAdversarial,
			Description: "Malformed SPEC.json exits 2",
			Argv:        []string{"parse", "--schema", "broken.json"},
			Fixtures:    []FixtureFile{{RelPath: "broken.json", Content: []byte("{not json")}},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_help_subcommand",
			Category:    CategoryAdversarial,
			Description: "help with unknown --subcommand path exits 2",
			Argv:        []string{"help", "--schema", "sub.json", "--subcommand", "remote nope"},
			Fixtures:    []FixtureFile{{RelPath: "sub.json", Content: subcmdSchema}},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "stress_large_schema_argv",
			Category:    CategoryStress,
			Description: "200-flag schema scaling from N=200 to 10N=2,000 args (Windows 32KB cmdline safe)",
			Argv:        buildStressArgv(2000),
			Fixtures:    []FixtureFile{{RelPath: "schema.json", Content: stressSchema}},
			Oracle:      verifyStressOutput(2000),
			Timeout:     15 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:     buildStressArgv(200),
					SmallFixtures: []FixtureFile{{RelPath: "schema.json", Content: stressSchema}},
					SmallOracle:   verifyStressOutput(200),
					SmallTimeout:  15 * time.Second,
					MaxRatio:      25.0,
				},
			},
		},
	}
}
