package jsonschema

import (
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestSchemaCoreUnicodeMultipleOfAndCycles(t *testing.T) {
	schema, err := jsonx.Parse([]byte(`{
		"$defs": {
			"node": {
				"type": "object",
				"required": ["val"],
				"properties": {
					"val": {"type": "integer", "minimum": 0},
					"next": {"$ref": "#/$defs/node"}
				},
				"additionalProperties": false
			}
		},
		"type": "object",
		"properties": {
			"emoji": {"type": "string", "minLength": 1, "maxLength": 1},
			"price": {"type": "number", "multipleOf": 0.1},
			"uniq": {"type": "array", "uniqueItems": true},
			"tree": {"$ref": "#/$defs/node"}
		}
	}`), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}

	validInst, _ := jsonx.Parse([]byte(`{
		"emoji": "🚀",
		"price": 0.3,
		"uniq": [1, "1", {"a": 1}],
		"tree": {"val": 1.0, "next": {"val": 2}}
	}`), jsonx.DefaultMaxDepth)
	rep, err := Validate(schema, validInst)
	if err != nil || !rep.Valid {
		t.Fatalf("expected valid, got err=%v rep=%+v", err, rep)
	}

	// Duplicate numeric 1 == 1.0, bad deep leaf, extra prop
	badInst, _ := jsonx.Parse([]byte(`{
		"emoji": "🚀x",
		"price": 0.35,
		"uniq": [1, 1.0],
		"tree": {"val": 1, "next": {"val": -5, "extra": true}}
	}`), jsonx.DefaultMaxDepth)
	rep, err = Validate(schema, badInst)
	if err != nil || rep.Valid || len(rep.Errors) != 5 {
		t.Fatalf("expected 5 errors, got err=%v rep=%+v", err, rep)
	}

	// Non-productive direct cycle terminates cleanly with $ref_cycle
	cycSchema, _ := jsonx.Parse([]byte(`{"$ref": "#"}`), jsonx.DefaultMaxDepth)
	rep, err = Validate(cycSchema, validInst)
	if err != nil || rep.Valid || len(rep.Errors) != 1 || rep.Errors[0].Keyword != "$ref_cycle" {
		t.Fatalf("cycle guard failed: err=%v rep=%+v", err, rep)
	}

	// Dangling $ref returns SchemaError (exit 2)
	dangSchema, _ := jsonx.Parse([]byte(`{"$ref": "#/$defs/nope"}`), jsonx.DefaultMaxDepth)
	if _, err := Validate(dangSchema, validInst); err == nil {
		t.Fatalf("expected dangling $ref SchemaError")
	}
}
