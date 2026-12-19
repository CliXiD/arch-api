package archyaml

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/schema"
)

// Fixed messages of the schema checks. The validator's own messages are never used: some hold the
// received value (a pattern failure prints the string).
const (
	msgRequired   = "is required"
	msgNotAllowed = "is not allowed"
	msgVersion    = "must be 1"
	msgSlug       = "must be a slug matching " + model.SlugPattern
	msgEmpty      = "must not be empty"
	msgNotValid   = "is not valid"
)

// schemaURL names the embedded schema inside the compiler; nothing is ever loaded from it.
const schemaURL = "arch.schema.json"

// compiled is the embedded schema, compiled once. It panics when the schema does not compile, which
// the schema package's tests rule out.
var compiled = sync.OnceValue(func() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.JSON))
	if err != nil {
		panic("archyaml: embedded schema: " + err.Error())
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaURL, doc); err != nil {
		panic("archyaml: embedded schema: " + err.Error())
	}
	return c.MustCompile(schemaURL)
})

// validateSchema validates the decoded document against the embedded schema.
func (d *Document) validateSchema(raw any) Errors {
	err := compiled().Validate(raw)
	if err == nil {
		return nil
	}
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return Errors{d.errorAt("", msgNotValid)}
	}
	var errs Errors
	for _, leaf := range leaves(verr, nil) {
		path := instancePath(raw, leaf.InstanceLocation)
		switch k := leaf.ErrorKind.(type) {
		case *kind.Required:
			for _, name := range k.Missing {
				p := joinKey(path, name)
				errs = append(errs, Error{Document: d.Index, Path: p, Line: d.startLine(path), Message: msgRequired})
			}
		case *kind.AdditionalProperties:
			for _, name := range k.Properties {
				errs = append(errs, d.errorAt(joinKey(path, name), msgNotAllowed))
			}
		case *kind.Type:
			errs = append(errs, d.errorAt(path, "must be of type "+typeList(k.Want)))
		case *kind.Const:
			errs = append(errs, d.errorAt(path, msgVersion))
		case *kind.Pattern:
			errs = append(errs, d.errorAt(path, msgSlug))
		case *kind.MinLength:
			errs = append(errs, d.errorAt(path, msgEmpty))
		default:
			errs = append(errs, d.errorAt(path, msgNotValid))
		}
	}
	return errs
}

// leaves collects the errors without causes: the failed keywords themselves.
func leaves(e *jsonschema.ValidationError, out []*jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(e.Causes) == 0 {
		return append(out, e)
	}
	for _, c := range e.Causes {
		out = leaves(c, out)
	}
	return out
}

// instancePath turns a JSON Pointer's segments into a document path, telling array indices
// (`nodes[0]`) from keys (`attributes.0`) by walking the value.
func instancePath(v any, location []string) string {
	path := ""
	for _, seg := range location {
		switch t := v.(type) {
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(t) {
				return joinKey(path, seg)
			}
			path, v = joinIndex(path, i), t[i]
		case map[string]any:
			path, v = joinKey(path, seg), t[seg]
		default:
			path, v = joinKey(path, seg), nil
		}
	}
	return path
}

// typeList is "string", or "string, number, boolean or array".
func typeList(types []string) string {
	if len(types) <= 1 {
		return strings.Join(types, "")
	}
	return strings.Join(types[:len(types)-1], ", ") + " or " + types[len(types)-1]
}
