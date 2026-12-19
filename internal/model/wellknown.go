package model

import (
	"slices"
	"strings"
)

// The well-known attributes ([SPEC-model-11]): optional, with fixed values. The canonical order of
// each list is the one the built-in types declare.
var (
	Lifecycles    = []string{"planned", "active", "deprecated", "retired"}
	Criticalities = []string{"critical", "high", "medium", "low"}
)

// wellKnown maps each well-known attribute name to its fixed values.
var wellKnown = map[string][]string{
	"lifecycle":   Lifecycles,
	"criticality": Criticalities,
}

// checkWellKnownProperty checks the declaration of a well-known attribute: exactly
// {"type": "string", "enum": [...]} with its fixed values, each once, in any order. "" means valid
// or not well known. The message names the expected shape and holds no received value.
func checkWellKnownProperty(name string, v any) string {
	values, ok := wellKnown[name]
	if !ok {
		return ""
	}
	msg := name + ` is a well-known attribute: it must be {"type": "string", "enum": ["` + strings.Join(values, `", "`) + `"]}`
	prop, ok := v.(map[string]any)
	if !ok || len(prop) != 2 || prop["type"] != "string" {
		return msg
	}
	enum, ok := prop["enum"].([]any)
	if !ok || len(enum) != len(values) {
		return msg
	}
	seen := map[string]bool{}
	for _, e := range enum {
		s, ok := e.(string)
		if !ok || seen[s] || !slices.Contains(values, s) {
			return msg
		}
		seen[s] = true
	}
	return ""
}

// wellKnownValue returns a stored value of a well-known attribute (as read from the database: a
// string, or nil when absent) when it is one of the attribute's fixed values, otherwise nil.
func wellKnownValue(name string, raw any) *string {
	v, ok := raw.(string)
	if !ok || !slices.Contains(wellKnown[name], v) {
		return nil
	}
	return &v
}
