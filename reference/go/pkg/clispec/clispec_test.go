package clispec

import (
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestClusteringPrecedenceSubcommandsAndMultiErrors(t *testing.T) {
	schemaJSON := `{
		"name": "mytool",
		"description": "Demo CLI",
		"flags": [
			{"name": "verbose", "short": "v", "type": "bool", "repeatable": true, "description": "Verbose"},
			{"name": "color", "type": "bool", "default": true},
			{"name": "output", "short": "o", "type": "string", "env": "MYTOOL_OUT", "default": "def.txt"},
			{"name": "tag", "type": "string", "env": "MYTOOL_TAG", "default": "v0"},
			{"name": "count", "short": "n", "type": "int", "default": 10},
			{"name": "format", "type": "enum", "enum": ["json", "toml"]}
		],
		"positionals": [
			{"name": "input", "type": "string", "required": true},
			{"name": "extra", "type": "string", "variadic": true}
		],
		"subcommands": [
			{
				"name": "remote",
				"subcommands": [
					{
						"name": "add",
						"description": "Add remote",
						"flags": [{"name": "output", "short": "o", "type": "string", "default": "remote.txt"}],
						"positionals": [{"name": "url", "required": true}]
					}
				]
			}
		]
	}`
	jv, err := jsonx.Parse([]byte(schemaJSON), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseCommandSpecJSON(jv)
	if err != nil {
		t.Fatal(err)
	}

	env := envx.OverlayEnv([]string{"MYTOOL_OUT=env.txt", "MYTOOL_TAG=from_env"}, nil)

	// Clustering + bool negation + explicit empty CLI value overriding env + `--` end-of-opts
	out := Parse(spec, []string{"-vvofile.bin", "--no-color", "--tag=", "--", "-weird", "--help"}, env.Lookup)
	if !out.OK {
		t.Fatalf("unexpected errors: %+v", out.Errors)
	}
	if s, _ := out.Sources.Get("tag"); s != "cli" {
		t.Fatalf("tag source = %q, want cli", s)
	}
	if tv, _ := out.Flags.Get("tag"); tv.Str != "" {
		t.Fatalf("tag val = %q, want empty string", tv.Str)
	}
	if ov, _ := out.Flags.Get("output"); ov.Str != "file.bin" {
		t.Fatalf("output val = %q, want file.bin", ov.Str)
	}
	if cv, _ := out.Flags.Get("color"); cv.Bool {
		t.Fatalf("color should be false after --no-color")
	}
	if iv, _ := out.Positionals.Get("input"); iv.Str != "-weird" {
		t.Fatalf("input = %q, want -weird", iv.Str)
	}

	// Multi-error accumulation: UNKNOWN_FLAG, INVALID_TYPE, INVALID_ENUM, MISSING_REQUIRED
	bad := Parse(spec, []string{"--bogus", "--count", "abc", "--format", "xml"}, env.Lookup)
	if bad.OK || len(bad.Errors) != 4 {
		t.Fatalf("expected 4 accumulated errors, got ok=%v errs=%+v", bad.OK, bad.Errors)
	}

	// Nested subcommand + child flag shadowing + help rendering
	subOut := Parse(spec, []string{"remote", "add", "https://example.com"}, envx.OverlayEnv(nil, nil).Lookup)
	if !subOut.OK || strings.Join(subOut.Command, " ") != "mytool remote add" {
		t.Fatalf("subcommand parse failed: %+v", subOut)
	}
	if ov, _ := subOut.Flags.Get("output"); ov.Str != "remote.txt" {
		t.Fatalf("child flag shadow failed: got %q, want remote.txt", ov.Str)
	}
}
