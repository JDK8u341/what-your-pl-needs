package jsonschema

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonpatch"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// ValidationError describes a single schema constraint violation.
type ValidationError struct {
	InstanceLocation string
	KeywordLocation  string
	Keyword          string
	Message          string
}

// ValidationReport is the deterministic result returned by Validate.
type ValidationReport struct {
	Valid  bool
	Errors []ValidationError
}

// ToJSON converts ValidationReport to its exact SPEC JSON object.
func (r *ValidationReport) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("valid", jsonx.BoolVal(r.Valid))
	arr := make([]*jsonx.Value, len(r.Errors))
	for i, e := range r.Errors {
		eo := jsonx.ObjectVal()
		eo.ObjSet("instanceLocation", jsonx.StringVal(e.InstanceLocation))
		eo.ObjSet("keywordLocation", jsonx.StringVal(e.KeywordLocation))
		eo.ObjSet("keyword", jsonx.StringVal(e.Keyword))
		eo.ObjSet("message", jsonx.StringVal(e.Message))
		arr[i] = eo
	}
	obj.ObjSet("errors", jsonx.ArrayVal(arr))
	return obj
}

func isSchemaNode(v *jsonx.Value) bool {
	return v != nil && (v.Kind == jsonx.KindBool || v.Kind == jsonx.KindObject)
}

// Validate validates instance against rootSchema per JSON Schema Draft 2020-12 core.
// Returns a non-nil error ONLY for invalid schema structure or dangling $ref (CLI exit 2).
func Validate(rootSchema, instance *jsonx.Value) (*ValidationReport, error) {
	// Keep explicit DAG link to #12 clispec.
	_ = clispec.CommandSpec{}

	if !isSchemaNode(rootSchema) {
		return nil, errors.New("jsonschema: root schema must be a boolean or object")
	}
	v := &validator{
		root:       rootSchema,
		activeRefs: mapx.NewStringMap[bool](),
		refCache:   mapx.NewStringMap[*jsonx.Value](),
	}
	var errs []ValidationError
	if err := v.validateNode(rootSchema, "#", instance, "", &errs); err != nil {
		return nil, err
	}

	sortx.SortStable(errs, func(a, b ValidationError) int {
		if c := coreio.CompareStrings(a.InstanceLocation, b.InstanceLocation); c != 0 {
			return c
		}
		if c := coreio.CompareStrings(a.KeywordLocation, b.KeywordLocation); c != 0 {
			return c
		}
		return coreio.CompareStrings(a.Keyword, b.Keyword)
	})

	return &ValidationReport{
		Valid:  len(errs) == 0,
		Errors: errs,
	}, nil
}

type validator struct {
	root       *jsonx.Value
	activeRefs *mapx.Map[string, bool]
	refCache   *mapx.Map[string, *jsonx.Value]
}

func (v *validator) resolveLocalRef(refStr string) (*jsonx.Value, error) {
	if cached, ok := v.refCache.Get(refStr); ok {
		return cached, nil
	}
	if len(refStr) == 0 || refStr[0] != '#' {
		return nil, errors.New("jsonschema: unsupported non-local $ref: " + refStr)
	}
	var target *jsonx.Value
	if refStr == "#" {
		target = v.root
	} else {
		decodedPtr, err := pathurl.PercentDecode(refStr[1:], false)
		if err != nil {
			return nil, errors.New("jsonschema: invalid percent-encoding in $ref " + refStr + ": " + err.Error())
		}
		resolved, err := jsonpatch.ResolvePointer(v.root, decodedPtr)
		if err != nil {
			return nil, errors.New("jsonschema: dangling $ref " + refStr + ": " + err.Error())
		}
		target = resolved
	}
	if !isSchemaNode(target) {
		return nil, errors.New("jsonschema: $ref target is not a boolean or object schema: " + refStr)
	}
	v.refCache.Put(refStr, target)
	return target, nil
}

func (v *validator) validateNode(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	if !isSchemaNode(schema) {
		return errors.New("jsonschema: subschema at " + schemaPtr + " must be a boolean or object")
	}
	if schema.Kind == jsonx.KindBool {
		if !schema.Bool {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr,
				Keyword:          "false",
				Message:          "disallowed by false schema",
			})
		}
		return nil
	}

	// 1. $ref (Draft 2020-12: sibling keywords also evaluate!)
	if refVal, ok := schema.ObjGet("$ref"); ok {
		if refVal.Kind != jsonx.KindString {
			return errors.New("jsonschema: $ref must be a string at " + schemaPtr)
		}
		target, err := v.resolveLocalRef(refVal.Str)
		if err != nil {
			return err
		}
		cycleKey := refVal.Str + "\x00" + instPtr
		if v.activeRefs.Has(cycleKey) {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/$ref",
				Keyword:          "$ref_cycle",
				Message:          "non-productive $ref cycle at " + refVal.Str,
			})
			return nil
		}
		v.activeRefs.Put(cycleKey, true)
		err = v.validateNode(target, refVal.Str, inst, instPtr, errs)
		v.activeRefs.Delete(cycleKey)
		if err != nil {
			return err
		}
	}

	// 2. Type, const, enum
	if err := checkTypeConstEnum(schema, schemaPtr, inst, instPtr, errs); err != nil {
		return err
	}

	// 3. Kind-specific keywords
	switch inst.Kind {
	case jsonx.KindNumber:
		if err := checkNumeric(schema, schemaPtr, inst, instPtr, errs); err != nil {
			return err
		}
	case jsonx.KindString:
		if err := checkString(schema, schemaPtr, inst, instPtr, errs); err != nil {
			return err
		}
	case jsonx.KindArray:
		if err := v.checkArray(schema, schemaPtr, inst, instPtr, errs); err != nil {
			return err
		}
	case jsonx.KindObject:
		if err := v.checkObject(schema, schemaPtr, inst, instPtr, errs); err != nil {
			return err
		}
	}

	// 4. Boolean combinators & conditionals
	if allOf, ok := schema.ObjGet("allOf"); ok {
		if allOf.Kind != jsonx.KindArray {
			return errors.New("jsonschema: allOf must be an array at " + schemaPtr)
		}
		for i, sub := range allOf.Arr {
			subPtr := schemaPtr + "/allOf/" + coreio.FormatUintDecimal(uint64(i))
			if err := v.validateNode(sub, subPtr, inst, instPtr, errs); err != nil {
				return err
			}
		}
	}

	if anyOf, ok := schema.ObjGet("anyOf"); ok {
		if anyOf.Kind != jsonx.KindArray {
			return errors.New("jsonschema: anyOf must be an array at " + schemaPtr)
		}
		passed := 0
		for i, sub := range anyOf.Arr {
			subPtr := schemaPtr + "/anyOf/" + coreio.FormatUintDecimal(uint64(i))
			var tmp []ValidationError
			if err := v.validateNode(sub, subPtr, inst, instPtr, &tmp); err != nil {
				return err
			}
			if len(tmp) == 0 {
				passed++
			}
		}
		if passed == 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/anyOf",
				Keyword:          "anyOf",
				Message:          "instance matched 0 schemas in anyOf",
			})
		}
	}

	if oneOf, ok := schema.ObjGet("oneOf"); ok {
		if oneOf.Kind != jsonx.KindArray {
			return errors.New("jsonschema: oneOf must be an array at " + schemaPtr)
		}
		passed := 0
		for i, sub := range oneOf.Arr {
			subPtr := schemaPtr + "/oneOf/" + coreio.FormatUintDecimal(uint64(i))
			var tmp []ValidationError
			if err := v.validateNode(sub, subPtr, inst, instPtr, &tmp); err != nil {
				return err
			}
			if len(tmp) == 0 {
				passed++
			}
		}
		if passed != 1 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/oneOf",
				Keyword:          "oneOf",
				Message:          "expected exactly 1 schema match in oneOf, got " + coreio.FormatUintDecimal(uint64(passed)),
			})
		}
	}

	if notSchema, ok := schema.ObjGet("not"); ok {
		var tmp []ValidationError
		if err := v.validateNode(notSchema, schemaPtr+"/not", inst, instPtr, &tmp); err != nil {
			return err
		}
		if len(tmp) == 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/not",
				Keyword:          "not",
				Message:          "instance unexpectedly matched negated schema",
			})
		}
	}

	if ifSchema, ok := schema.ObjGet("if"); ok {
		var condErrs []ValidationError
		if err := v.validateNode(ifSchema, schemaPtr+"/if", inst, instPtr, &condErrs); err != nil {
			return err
		}
		if len(condErrs) == 0 {
			if thenSchema, hasThen := schema.ObjGet("then"); hasThen {
				if err := v.validateNode(thenSchema, schemaPtr+"/then", inst, instPtr, errs); err != nil {
					return err
				}
			}
		} else {
			if elseSchema, hasElse := schema.ObjGet("else"); hasElse {
				if err := v.validateNode(elseSchema, schemaPtr+"/else", inst, instPtr, errs); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

func isJSONInteger(raw string) bool {
	return jsonx.ParseExactDecimal(raw).IsInteger()
}

func matchesSingleType(inst *jsonx.Value, typ string) bool {
	switch typ {
	case "null":
		return inst.Kind == jsonx.KindNull
	case "boolean":
		return inst.Kind == jsonx.KindBool
	case "number":
		return inst.Kind == jsonx.KindNumber
	case "integer":
		return inst.Kind == jsonx.KindNumber && isJSONInteger(inst.NumRaw)
	case "string":
		return inst.Kind == jsonx.KindString
	case "array":
		return inst.Kind == jsonx.KindArray
	case "object":
		return inst.Kind == jsonx.KindObject
	default:
		return false
	}
}

func isValidSchemaTypeName(t string) bool {
	return t == "null" || t == "boolean" || t == "integer" || t == "number" ||
		t == "string" || t == "array" || t == "object"
}

func checkTypeConstEnum(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	if tv, ok := schema.ObjGet("type"); ok {
		switch tv.Kind {
		case jsonx.KindString:
			if !isValidSchemaTypeName(tv.Str) {
				return errors.New("jsonschema: unknown type name: " + tv.Str)
			}
			if !matchesSingleType(inst, tv.Str) {
				*errs = append(*errs, ValidationError{
					InstanceLocation: instPtr,
					KeywordLocation:  schemaPtr + "/type",
					Keyword:          "type",
					Message:          "value does not match expected type " + tv.Str,
				})
			}
		case jsonx.KindArray:
			matched := false
			for _, item := range tv.Arr {
				if item.Kind != jsonx.KindString || !isValidSchemaTypeName(item.Str) {
					return errors.New("jsonschema: invalid entry in type array at " + schemaPtr)
				}
				if matchesSingleType(inst, item.Str) {
					matched = true
				}
			}
			if !matched {
				*errs = append(*errs, ValidationError{
					InstanceLocation: instPtr,
					KeywordLocation:  schemaPtr + "/type",
					Keyword:          "type",
					Message:          "value does not match any allowed type",
				})
			}
		default:
			return errors.New("jsonschema: type must be string or array at " + schemaPtr)
		}
	}

	if cv, ok := schema.ObjGet("const"); ok {
		if !jsonpatch.DeepEqual(inst, cv) {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/const",
				Keyword:          "const",
				Message:          "value does not equal required const",
			})
		}
	}

	if ev, ok := schema.ObjGet("enum"); ok {
		if ev.Kind != jsonx.KindArray {
			return errors.New("jsonschema: enum must be an array at " + schemaPtr)
		}
		found := false
		for _, item := range ev.Arr {
			if jsonpatch.DeepEqual(inst, item) {
				found = true
				break
			}
		}
		if !found {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/enum",
				Keyword:          "enum",
				Message:          "value not found in enum",
			})
		}
	}
	return nil
}

func checkNumeric(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	if minVal, ok := schema.ObjGet("minimum"); ok {
		if minVal.Kind != jsonx.KindNumber {
			return errors.New("jsonschema: minimum must be a number")
		}
		if jsonx.CompareDecimal(inst.NumRaw, minVal.NumRaw) < 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/minimum",
				Keyword:          "minimum",
				Message:          "value " + inst.NumRaw + " is less than minimum " + minVal.NumRaw,
			})
		}
	}

	if maxVal, ok := schema.ObjGet("maximum"); ok {
		if maxVal.Kind != jsonx.KindNumber {
			return errors.New("jsonschema: maximum must be a number")
		}
		if jsonx.CompareDecimal(inst.NumRaw, maxVal.NumRaw) > 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/maximum",
				Keyword:          "maximum",
				Message:          "value " + inst.NumRaw + " exceeds maximum " + maxVal.NumRaw,
			})
		}
	}

	if exMin, ok := schema.ObjGet("exclusiveMinimum"); ok {
		if exMin.Kind != jsonx.KindNumber {
			return errors.New("jsonschema: exclusiveMinimum must be a number")
		}
		if jsonx.CompareDecimal(inst.NumRaw, exMin.NumRaw) <= 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/exclusiveMinimum",
				Keyword:          "exclusiveMinimum",
				Message:          "value " + inst.NumRaw + " is not strictly greater than " + exMin.NumRaw,
			})
		}
	}

	if exMax, ok := schema.ObjGet("exclusiveMaximum"); ok {
		if exMax.Kind != jsonx.KindNumber {
			return errors.New("jsonschema: exclusiveMaximum must be a number")
		}
		if jsonx.CompareDecimal(inst.NumRaw, exMax.NumRaw) >= 0 {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/exclusiveMaximum",
				Keyword:          "exclusiveMaximum",
				Message:          "value " + inst.NumRaw + " is not strictly less than " + exMax.NumRaw,
			})
		}
	}

	if multVal, ok := schema.ObjGet("multipleOf"); ok {
		if multVal.Kind != jsonx.KindNumber {
			return errors.New("jsonschema: multipleOf must be a positive number")
		}
		if jsonx.ParseExactDecimal(multVal.NumRaw).Sign() <= 0 {
			return errors.New("jsonschema: multipleOf must be > 0")
		}
		if !jsonx.IsMultipleOfDecimal(inst.NumRaw, multVal.NumRaw) {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/multipleOf",
				Keyword:          "multipleOf",
				Message:          "value " + inst.NumRaw + " is not a multiple of " + multVal.NumRaw,
			})
		}
	}
	return nil
}

func parseNonNegIntKeyword(v *jsonx.Value, name string) (int, error) {
	if v == nil || v.Kind != jsonx.KindNumber {
		return 0, errors.New("jsonschema: " + name + " must be a non-negative integer")
	}
	d := jsonx.ParseExactDecimal(v.NumRaw)
	if !d.IsInteger() {
		return 0, errors.New("jsonschema: " + name + " must be a non-negative integer")
	}
	if d.Sign() < 0 || jsonx.CompareDecimal(v.NumRaw, "1073741824") > 0 {
		return 0, errors.New("jsonschema: " + name + " out of range")
	}
	f, err := v.Float64()
	if err != nil {
		return 0, errors.New("jsonschema: " + name + " out of range")
	}
	return int(f), nil
}

func checkString(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	hasMin := schema.ObjHas("minLength")
	hasMax := schema.ObjHas("maxLength")
	if !hasMin && !hasMax {
		return nil
	}
	runeLen := utf8x.RuneCount([]byte(inst.Str))
	if minV, ok := schema.ObjGet("minLength"); ok {
		minLen, err := parseNonNegIntKeyword(minV, "minLength")
		if err != nil {
			return err
		}
		if runeLen < minLen {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/minLength",
				Keyword:          "minLength",
				Message:          "string length " + coreio.FormatUintDecimal(uint64(runeLen)) + " < minLength " + coreio.FormatUintDecimal(uint64(minLen)),
			})
		}
	}
	if maxV, ok := schema.ObjGet("maxLength"); ok {
		maxLen, err := parseNonNegIntKeyword(maxV, "maxLength")
		if err != nil {
			return err
		}
		if runeLen > maxLen {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/maxLength",
				Keyword:          "maxLength",
				Message:          "string length " + coreio.FormatUintDecimal(uint64(runeLen)) + " > maxLength " + coreio.FormatUintDecimal(uint64(maxLen)),
			})
		}
	}
	return nil
}

func appendExactCanonicalKey(dst []byte, v *jsonx.Value) []byte {
	if v == nil || v.Kind == jsonx.KindNull {
		return append(dst, 'n')
	}
	switch v.Kind {
	case jsonx.KindBool:
		if v.Bool {
			return append(dst, 't')
		}
		return append(dst, 'f')
	case jsonx.KindNumber:
		dst = append(dst, '#')
		return append(dst, jsonx.ParseExactDecimal(v.NumRaw).CanonicalString()...)
	case jsonx.KindString:
		sb, _ := jsonx.EncodeCompact(v)
		return append(dst, sb...)
	case jsonx.KindArray:
		dst = append(dst, '[')
		for i, elem := range v.Arr {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendExactCanonicalKey(dst, elem)
		}
		return append(dst, ']')
	case jsonx.KindObject:
		dst = append(dst, '{')
		entries := v.ObjEntriesSortedUTF16()
		for i, m := range entries {
			if i > 0 {
				dst = append(dst, ',')
			}
			kb, _ := jsonx.EncodeCompact(jsonx.StringVal(m.Key))
			dst = append(dst, kb...)
			dst = append(dst, ':')
			dst = appendExactCanonicalKey(dst, m.Value)
		}
		return append(dst, '}')
	default:
		return append(dst, '?')
	}
}

func hasDuplicateItems(arr []*jsonx.Value) bool {
	if len(arr) <= 1 {
		return false
	}
	if len(arr) <= 32 {
		for i := 0; i < len(arr); i++ {
			for j := i + 1; j < len(arr); j++ {
				if jsonpatch.DeepEqual(arr[i], arr[j]) {
					return true
				}
			}
		}
		return false
	}
	buckets := mapx.NewStringMap[[]int]()
	for i, item := range arr {
		key := string(appendExactCanonicalKey(nil, item))
		if idxs, ok := buckets.Get(key); ok {
			for _, prev := range idxs {
				if jsonpatch.DeepEqual(arr[prev], item) {
					return true
				}
			}
			buckets.Put(key, append(idxs, i))
		} else {
			buckets.Put(key, []int{i})
		}
	}
	return false
}

func (v *validator) checkArray(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	if minV, ok := schema.ObjGet("minItems"); ok {
		minItems, err := parseNonNegIntKeyword(minV, "minItems")
		if err != nil {
			return err
		}
		if len(inst.Arr) < minItems {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/minItems",
				Keyword:          "minItems",
				Message:          "array has fewer than minItems elements",
			})
		}
	}
	if maxV, ok := schema.ObjGet("maxItems"); ok {
		maxItems, err := parseNonNegIntKeyword(maxV, "maxItems")
		if err != nil {
			return err
		}
		if len(inst.Arr) > maxItems {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/maxItems",
				Keyword:          "maxItems",
				Message:          "array has more than maxItems elements",
			})
		}
	}
	if uniqV, ok := schema.ObjGet("uniqueItems"); ok {
		if uniqV.Kind != jsonx.KindBool {
			return errors.New("jsonschema: uniqueItems must be boolean")
		}
		if uniqV.Bool && hasDuplicateItems(inst.Arr) {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/uniqueItems",
				Keyword:          "uniqueItems",
				Message:          "array contains duplicate elements",
			})
		}
	}

	prefixCount := 0
	if prefV, ok := schema.ObjGet("prefixItems"); ok {
		if prefV.Kind != jsonx.KindArray {
			return errors.New("jsonschema: prefixItems must be an array")
		}
		prefixCount = len(prefV.Arr)
		limit := prefixCount
		if len(inst.Arr) < limit {
			limit = len(inst.Arr)
		}
		for i := 0; i < limit; i++ {
			idxStr := coreio.FormatUintDecimal(uint64(i))
			if err := v.validateNode(prefV.Arr[i], schemaPtr+"/prefixItems/"+idxStr, inst.Arr[i], instPtr+"/"+idxStr, errs); err != nil {
				return err
			}
		}
	}

	if itemsV, ok := schema.ObjGet("items"); ok {
		for i := prefixCount; i < len(inst.Arr); i++ {
			idxStr := coreio.FormatUintDecimal(uint64(i))
			if err := v.validateNode(itemsV, schemaPtr+"/items", inst.Arr[i], instPtr+"/"+idxStr, errs); err != nil {
				return err
			}
		}
	}

	if containsV, ok := schema.ObjGet("contains"); ok {
		minContains := 1
		hasMinContains := false
		if mcV, ok := schema.ObjGet("minContains"); ok {
			mc, err := parseNonNegIntKeyword(mcV, "minContains")
			if err != nil {
				return err
			}
			minContains = mc
			hasMinContains = true
		}
		hasMaxContains := false
		maxContains := 0
		if mcV, ok := schema.ObjGet("maxContains"); ok {
			mc, err := parseNonNegIntKeyword(mcV, "maxContains")
			if err != nil {
				return err
			}
			maxContains = mc
			hasMaxContains = true
		}

		matches := 0
		for i, elem := range inst.Arr {
			idxStr := coreio.FormatUintDecimal(uint64(i))
			var tmp []ValidationError
			if err := v.validateNode(containsV, schemaPtr+"/contains", elem, instPtr+"/"+idxStr, &tmp); err != nil {
				return err
			}
			if len(tmp) == 0 {
				matches++
			}
		}
		if matches < minContains {
			kw := "contains"
			kwPtr := schemaPtr + "/contains"
			if hasMinContains && matches > 0 {
				kw = "minContains"
				kwPtr = schemaPtr + "/minContains"
			}
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  kwPtr,
				Keyword:          kw,
				Message:          "array matched " + coreio.FormatUintDecimal(uint64(matches)) + " items for contains, required at least " + coreio.FormatUintDecimal(uint64(minContains)),
			})
		}
		if hasMaxContains && matches > maxContains {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/maxContains",
				Keyword:          "maxContains",
				Message:          "array matched " + coreio.FormatUintDecimal(uint64(matches)) + " items for contains, allowed at most " + coreio.FormatUintDecimal(uint64(maxContains)),
			})
		}
	}

	return nil
}

func (v *validator) checkObject(schema *jsonx.Value, schemaPtr string, inst *jsonx.Value, instPtr string, errs *[]ValidationError) error {
	if minV, ok := schema.ObjGet("minProperties"); ok {
		minP, err := parseNonNegIntKeyword(minV, "minProperties")
		if err != nil {
			return err
		}
		if inst.ObjLen() < minP {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/minProperties",
				Keyword:          "minProperties",
				Message:          "object has fewer than minProperties keys",
			})
		}
	}
	if maxV, ok := schema.ObjGet("maxProperties"); ok {
		maxP, err := parseNonNegIntKeyword(maxV, "maxProperties")
		if err != nil {
			return err
		}
		if inst.ObjLen() > maxP {
			*errs = append(*errs, ValidationError{
				InstanceLocation: instPtr,
				KeywordLocation:  schemaPtr + "/maxProperties",
				Keyword:          "maxProperties",
				Message:          "object has more than maxProperties keys",
			})
		}
	}

	if reqV, ok := schema.ObjGet("required"); ok {
		if reqV.Kind != jsonx.KindArray {
			return errors.New("jsonschema: required must be an array")
		}
		for _, item := range reqV.Arr {
			if item.Kind != jsonx.KindString {
				return errors.New("jsonschema: required entries must be strings")
			}
			if !inst.ObjHas(item.Str) {
				*errs = append(*errs, ValidationError{
					InstanceLocation: instPtr,
					KeywordLocation:  schemaPtr + "/required",
					Keyword:          "required",
					Message:          "missing required property: " + item.Str,
				})
			}
		}
	}

	var propsObj *jsonx.Value
	if pv, ok := schema.ObjGet("properties"); ok {
		if pv.Kind != jsonx.KindObject {
			return errors.New("jsonschema: properties must be an object")
		}
		propsObj = pv
	}

	var addProps *jsonx.Value
	if apv, ok := schema.ObjGet("additionalProperties"); ok {
		addProps = apv
	}

	if propsObj != nil || addProps != nil {
		instEntries := inst.ObjEntriesSortedUTF16()
		for _, m := range instEntries {
			esc := jsonpatch.EscapeToken(m.Key)
			childInstPtr := instPtr + "/" + esc
			if propsObj != nil {
				if propSchema, exists := propsObj.ObjGet(m.Key); exists {
					if err := v.validateNode(propSchema, schemaPtr+"/properties/"+esc, m.Value, childInstPtr, errs); err != nil {
						return err
					}
					continue
				}
			}
			if addProps != nil {
				if err := v.validateNode(addProps, schemaPtr+"/additionalProperties", m.Value, childInstPtr, errs); err != nil {
					return err
				}
			}
		}
	}

	if depV, ok := schema.ObjGet("dependentRequired"); ok {
		if depV.Kind != jsonx.KindObject {
			return errors.New("jsonschema: dependentRequired must be an object")
		}
		depEntries := depV.ObjEntriesSortedUTF16()
		for _, m := range depEntries {
			if m.Value.Kind != jsonx.KindArray {
				return errors.New("jsonschema: dependentRequired value must be array of strings")
			}
			if !inst.ObjHas(m.Key) {
				continue
			}
			esc := jsonpatch.EscapeToken(m.Key)
			for _, reqItem := range m.Value.Arr {
				if reqItem.Kind != jsonx.KindString {
					return errors.New("jsonschema: dependentRequired entries must be strings")
				}
				if !inst.ObjHas(reqItem.Str) {
					*errs = append(*errs, ValidationError{
						InstanceLocation: instPtr,
						KeywordLocation:  schemaPtr + "/dependentRequired/" + esc,
						Keyword:          "dependentRequired",
						Message:          "property " + m.Key + " requires property " + reqItem.Str,
					})
				}
			}
		}
	}

	return nil
}
