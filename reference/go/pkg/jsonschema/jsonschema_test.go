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

func TestExactNumericBoundsAndHugeExponents(t *testing.T) {
	cases := []struct {
		name      string
		schema    string
		inst      string
		wantValid bool
	}{
		// Issue #6: precision near 2^53 and overflow past float64 (1e400)
		{"max_2p53_eq", `{"maximum": 9007199254740992}`, `9007199254740992`, true},
		{"max_2p53_plus1", `{"maximum": 9007199254740992}`, `9007199254740993`, false},
		{"max_1e400", `{"maximum": 9007199254740992}`, `1e400`, false},
		{"min_neg_2p53_eq", `{"minimum": -9007199254740992}`, `-9007199254740992`, true},
		{"min_neg_2p53_minus1", `{"minimum": -9007199254740992}`, `-9007199254740993`, false},
		{"min_neg_1e400", `{"minimum": -9007199254740992}`, `-1e400`, false},
		{"exmax_2p53_ok", `{"exclusiveMaximum": 9007199254740993}`, `9007199254740992`, true},
		{"exmax_2p53_eq", `{"exclusiveMaximum": 9007199254740993}`, `9007199254740993`, false},
		{"exmax_1e400", `{"exclusiveMaximum": 9007199254740993}`, `1e400`, false},
		{"exmin_zero_subnormal", `{"exclusiveMinimum": 0}`, `1e-400`, true},
		{"exmin_zero_neg_subnormal", `{"exclusiveMinimum": 0}`, `-1e-400`, false},
		{"mult_2p53_even", `{"multipleOf": 2}`, `9007199254740992`, true},
		{"mult_2p53_odd", `{"multipleOf": 2}`, `9007199254740993`, false},
		{"mult_1e400_5", `{"multipleOf": 5}`, `1e400`, true},
		{"mult_1e400_3", `{"multipleOf": 3}`, `1e400`, false},
		{"integer_1e400", `{"type": "integer"}`, `1e400`, true},
		{"integer_1e_neg400", `{"type": "integer"}`, `1e-400`, false},
		// Issue #7 propagated into const/enum
		{"const_1_vs_huge", `{"const": 1}`, `1e9223372036854775808`, false},
		{"const_huge_equiv", `{"const": 1e9223372036854775808}`, `10e9223372036854775807`, true},
		{"enum_1_vs_huge", `{"enum": [1, 2]}`, `1e9223372036854775808`, false},
		{"enum_huge_equiv", `{"enum": [1e9223372036854775808]}`, `10e9223372036854775807`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := jsonx.Parse([]byte(tc.schema), jsonx.DefaultMaxDepth)
			if err != nil {
				t.Fatalf("parse schema: %v", err)
			}
			inst, err := jsonx.Parse([]byte(tc.inst), jsonx.DefaultMaxDepth)
			if err != nil {
				t.Fatalf("parse inst: %v", err)
			}
			rep, err := Validate(s, inst)
			if err != nil {
				t.Fatalf("unexpected SchemaError: %v", err)
			}
			if rep.Valid != tc.wantValid {
				t.Fatalf("Validate(%s, %s) valid=%v, want %v (errors=%+v)", tc.schema, tc.inst, rep.Valid, tc.wantValid, rep.Errors)
			}
		})
	}

	// uniqueItems on >32 elements with huge float64-overflowing equivalent numbers
	uniqSchema, _ := jsonx.Parse([]byte(`{"type":"array","uniqueItems":true}`), jsonx.DefaultMaxDepth)
	arrDup := make([]*jsonx.Value, 0, 35)
	for i := 0; i < 33; i++ {
		arrDup = append(arrDup, jsonx.IntVal(int64(i)))
	}
	n1, _ := jsonx.Parse([]byte(`1e400`), jsonx.DefaultMaxDepth)
	n2, _ := jsonx.Parse([]byte(`10e399`), jsonx.DefaultMaxDepth)
	arrDup = append(arrDup, n1, n2)
	rep, err := Validate(uniqSchema, jsonx.ArrayVal(arrDup))
	if err != nil || rep.Valid {
		t.Fatalf("expected uniqueItems failure for 1e400 vs 10e399 in >32-item array: err=%v rep=%+v", err, rep)
	}

	arrDistinct := make([]*jsonx.Value, 0, 35)
	for i := 0; i < 33; i++ {
		arrDistinct = append(arrDistinct, jsonx.IntVal(int64(i)))
	}
	m1, _ := jsonx.Parse([]byte(`9007199254740992`), jsonx.DefaultMaxDepth)
	m2, _ := jsonx.Parse([]byte(`9007199254740993`), jsonx.DefaultMaxDepth)
	arrDistinct = append(arrDistinct, m1, m2)
	rep, err = Validate(uniqSchema, jsonx.ArrayVal(arrDistinct))
	if err != nil || !rep.Valid {
		t.Fatalf("expected uniqueItems pass for 2^53 vs 2^53+1: err=%v rep=%+v", err, rep)
	}
}
