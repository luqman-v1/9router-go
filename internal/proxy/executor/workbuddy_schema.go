package executor

import (
	"fmt"
	"strings"
)

// WorkBuddy JSON-Schema normalization (upstream decolua/9router 91c02d64,
// open-sse/utils/workbuddy.js fitSchema/fitShape). The gateway rejects
// schema constructs it does not support (upstream error 11133): NUL escapes
// in patterns, tuple `items` arrays, enum/type mismatches and boolean
// sub-schemas. Every helper mutates in place and reports whether it changed
// anything, so an already-fitting schema costs one walk and no rewrite.

// workbuddySchemaMaxDepth bounds the walk (upstream depth > 64).
const workbuddySchemaMaxDepth = 64

// workbuddySchemaTypes are the JSON-Schema types the gateway accepts.
var workbuddySchemaTypes = map[string]bool{
	"string": true, "number": true, "integer": true,
	"boolean": true, "object": true, "array": true, "null": true,
}

// workbuddySubOne are the single sub-schema keywords.
var workbuddySubOne = []string{
	"items", "additionalItems", "unevaluatedItems", "contains", "not", "if", "then", "else",
	"propertyNames", "additionalProperties", "unevaluatedProperties",
}

// workbuddySubList are the sub-schema list keywords.
var workbuddySubList = []string{"anyOf", "oneOf", "allOf", "prefixItems"}

// workbuddySubMap are the name-keyed sub-schema keywords.
var workbuddySubMap = []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"}

// workbuddyBoolSlots are the keywords whose boolean form stays boolean.
var workbuddyBoolSlots = map[string]bool{"additionalProperties": true, "unevaluatedProperties": true}

// fitWorkbuddySchema repairs the structural layer: tuple items collapse into
// a single schema (or anyOf) and NUL escapes become \u0000.
func fitWorkbuddySchema(schema map[string]any, depth int) bool {
	if depth > workbuddySchemaMaxDepth {
		return false
	}
	changed := fitWorkbuddyNULPattern(schema)
	changed = fitWorkbuddyTupleItems(schema) || changed
	for _, value := range schema {
		switch v := value.(type) {
		case map[string]any:
			if fitWorkbuddySchema(v, depth+1) {
				changed = true
			}
		case []any:
			for _, item := range v {
				if sub, ok := item.(map[string]any); ok && fitWorkbuddySchema(sub, depth+1) {
					changed = true
				}
			}
		}
	}
	return changed
}

// fitWorkbuddyNULPattern rewrites a pattern's `\0` escape to `\u0000`, which
// the gateway's regex engine accepts.
func fitWorkbuddyNULPattern(schema map[string]any) bool {
	pattern, ok := schema["pattern"].(string)
	if !ok || !strings.Contains(pattern, `\0`) {
		return false
	}
	fixed := pattern
	for {
		idx := strings.Index(fixed, `\0`)
		if idx < 0 {
			break
		}
		// `\0` is only an octal escape when no digit follows; `\0` before a
		// digit is already a valid escape and must stay.
		if idx+2 < len(fixed) && fixed[idx+2] >= '0' && fixed[idx+2] <= '9' {
			rest := fixed[idx+2:]
			// skip past the octal digits so the scan resumes after them
			end := 0
			for end < len(rest) && rest[end] >= '0' && rest[end] <= '7' && end < 3 {
				end++
			}
			fixed = fixed[:idx] + `\0` + rest[end:]
			continue
		}
		fixed = fixed[:idx] + `\u0000` + fixed[idx+2:]
	}
	// a doubled backslash is an escaped backslash, not a NUL escape
	fixed = strings.ReplaceAll(fixed, `\\`, `\\`)
	if fixed == pattern {
		return false
	}
	schema["pattern"] = fixed
	return true
}

// fitWorkbuddyTupleItems collapses an `items` array (tuple validation) into
// the object form the gateway accepts.
func fitWorkbuddyTupleItems(schema map[string]any) bool {
	list, ok := schema["items"].([]any)
	if !ok {
		return false
	}
	schemas := make([]any, 0, len(list))
	for _, item := range list {
		if _, isMap := item.(map[string]any); isMap {
			schemas = append(schemas, item)
		}
	}
	delete(schema, "additionalItems")
	switch len(schemas) {
	case 0:
		schema["items"] = map[string]any{}
	case 1:
		schema["items"] = schemas[0]
	default:
		schema["items"] = map[string]any{"anyOf": schemas}
	}
	return true
}

// fitWorkbuddyShape repairs the vocabulary layer: type sets shrink to what
// the gateway lists, `required` keeps only string entries, a mixed-type enum
// splits into typed branches, and boolean sub-schemas become their object
// spelling (upstream fitShape).
func fitWorkbuddyShape(schema map[string]any, depth int) bool {
	if depth > workbuddySchemaMaxDepth {
		return false
	}
	changed := fitWorkbuddyType(schema)
	changed = fitWorkbuddyRequired(schema) || changed
	changed = fitWorkbuddyEnum(schema) || changed
	for _, key := range workbuddySubOne {
		if slot, ok := schema[key]; ok {
			if fitWorkbuddyMapSlot(schema, key, slot, depth) {
				changed = true
			}
		}
	}
	for _, key := range workbuddySubList {
		if list, ok := schema[key].([]any); ok {
			for i, slot := range list {
				if fitWorkbuddyListSlot(list, i, slot, key, depth) {
					changed = true
				}
			}
		}
	}
	for _, key := range workbuddySubMap {
		if m, ok := schema[key].(map[string]any); ok {
			for name, slot := range m {
				if fitWorkbuddyMapSlot(m, name, slot, depth) {
					changed = true
				}
			}
		}
	}
	return changed
}

// fitWorkbuddyMapSlot rewrites one named sub-schema slot: a boolean becomes
// {} (or {not:{}} when false) unless the keyword keeps booleans, then the
// slot's schema is walked.
func fitWorkbuddyMapSlot(container map[string]any, key string, value any, depth int) bool {
	replaced := false
	if b, ok := value.(bool); ok && !workbuddyBoolSlots[key] {
		if b {
			value = map[string]any{}
		} else {
			value = map[string]any{"not": map[string]any{}}
		}
		container[key] = value
		replaced = true
	}
	if sub, ok := value.(map[string]any); ok {
		if fitWorkbuddyShape(sub, depth+1) {
			replaced = true
		}
	}
	return replaced
}

// fitWorkbuddyListSlot is fitWorkbuddyMapSlot for a sub-schema list entry.
func fitWorkbuddyListSlot(list []any, index int, value any, key string, depth int) bool {
	replaced := false
	if b, ok := value.(bool); ok && !workbuddyBoolSlots[key] {
		if b {
			value = map[string]any{}
		} else {
			value = map[string]any{"not": map[string]any{}}
		}
		list[index] = value
		replaced = true
	}
	if sub, ok := value.(map[string]any); ok {
		if fitWorkbuddyShape(sub, depth+1) {
			replaced = true
		}
	}
	return replaced
}

// fitWorkbuddyType shrinks a type set to the accepted types.
func fitWorkbuddyType(schema map[string]any) bool {
	raw, ok := schema["type"]
	if !ok {
		return false
	}
	var list []any
	switch v := raw.(type) {
	case []any:
		list = v
	default:
		list = []any{raw}
	}
	var uniq []any
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			continue
		}
		s = strings.ToLower(s)
		if !workbuddySchemaTypes[s] {
			continue
		}
		dup := false
		for _, have := range uniq {
			if have == s {
				dup = true
				break
			}
		}
		if !dup {
			uniq = append(uniq, s)
		}
	}
	var want any
	switch len(uniq) {
	case 0:
		delete(schema, "type")
	case 1:
		want = uniq[0]
	default:
		want = uniq
	}
	if fmt.Sprint(want) == fmt.Sprint(raw) {
		return false
	}
	if want == nil {
		return true
	}
	schema["type"] = want
	return true
}

// fitWorkbuddyRequired drops non-string entries from `required`.
func fitWorkbuddyRequired(schema map[string]any) bool {
	raw, ok := schema["required"]
	if !ok {
		return false
	}
	list, ok := raw.([]any)
	if !ok {
		delete(schema, "required")
		return true
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		if _, isStr := item.(string); isStr {
			kept = append(kept, item)
		}
	}
	if len(kept) == len(list) {
		return false
	}
	schema["required"] = kept
	return true
}

// fitWorkbuddyEnum splits a mixed-type enum into typed branches, or pins the
// single remaining type, so the gateway's single-type enum rule holds.
func fitWorkbuddyEnum(schema map[string]any) bool {
	raw, ok := schema["enum"]
	if !ok {
		return false
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		delete(schema, "enum")
		return true
	}
	// Already single-typed (null aside): nothing to split.
	declared := workbuddyDeclaredTypes(schema["type"])
	nonNull := 0
	for _, t := range declared {
		if t != "null" {
			nonNull++
		}
	}
	if nonNull == 1 {
		return false
	}
	groups := workbuddyGroupEnumByType(list)
	hasNull := len(groups["null"]) > 0
	delete(groups, "null")
	if len(groups) <= 1 {
		// one type remains: pin it, keeping null as a second type
		var only string
		for t := range groups {
			only = t
		}
		if only == "" {
			schema["type"] = "null"
		} else if hasNull {
			schema["type"] = []any{only, "null"}
		} else {
			schema["type"] = only
		}
		return true
	}
	split := make([]any, 0, len(groups)+1)
	for t, values := range groups {
		split = append(split, map[string]any{"type": t, "enum": values})
	}
	if hasNull {
		split = append(split, map[string]any{"type": "null"})
	}
	delete(schema, "enum")
	delete(schema, "type")
	if existing, ok := schema["anyOf"].([]any); ok {
		allOf, _ := schema["allOf"].([]any)
		schema["allOf"] = append(allOf, map[string]any{"anyOf": split})
		_ = existing
	} else {
		schema["anyOf"] = split
	}
	return true
}

// workbuddyDeclaredTypes reads a schema's type declaration as a list.
func workbuddyDeclaredTypes(t any) []string {
	switch v := t.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// workbuddyGroupEnumByType buckets enum values by JSON type, folding
// integer into number the way JSON Schema's numeric union reads.
func workbuddyGroupEnumByType(values []any) map[string][]any {
	groups := map[string][]any{}
	for _, v := range values {
		groups[workbuddyValueType(v)] = append(groups[workbuddyValueType(v)], v)
	}
	if ints, ok := groups["integer"]; ok {
		if nums, ok := groups["number"]; ok {
			groups["number"] = append(nums, ints...)
		} else {
			groups["number"] = ints
		}
		delete(groups, "integer")
	}
	return groups
}

// workbuddyValueType names the JSON type of a decoded value.
func workbuddyValueType(v any) string {
	switch value := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		if value == float64(int64(value)) {
			return "integer"
		}
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "string"
	}
}

// fitWorkbuddyTools repairs every tool's parameters schema, accepting both
// the nested {type:"function",function:{...}} and the flat {name,parameters}
// spellings (upstream fitTools).
func fitWorkbuddyTools(body map[string]any) {
	list, ok := body["tools"].([]any)
	if !ok || len(list) == 0 {
		return
	}
	for _, raw := range list {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := tool["function"].(map[string]any)
		if !ok {
			if t, _ := tool["type"].(string); t == "function" {
				if _, has := tool["name"].(string); has {
					fn = tool
				}
			}
		}
		if fn == nil {
			continue
		}
		fitWorkbuddyToolParameters(fn)
	}
}

func fitWorkbuddyToolParameters(fn map[string]any) {
	params, ok := fn["parameters"].(map[string]any)
	if !ok {
		fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		return
	}
	if fitWorkbuddySchema(params, 0) {
		return
	}
	fitWorkbuddyShape(params, 0)
}
