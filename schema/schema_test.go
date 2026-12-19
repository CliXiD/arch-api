package schema_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/schema"
)

func TestSchemaCompilesAsDraft2020(t *testing.T) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.JSON))
	require.NoError(t, err)
	assert.Equal(t, "https://json-schema.org/draft/2020-12/schema", doc.(map[string]any)["$schema"])

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft4) // the $schema keyword, not this default, must pick 2020-12
	require.NoError(t, c.AddResource("arch.schema.json", doc))
	sch, err := c.Compile("arch.schema.json")
	require.NoError(t, err)
	assert.Equal(t, 2020, sch.DraftVersion)
}

// TestSchemaSlugPatternsMatchModel keeps every `pattern` of the schema equal to model.SlugPattern,
// like TestSlugPatternMatchesTags does for the Huma tags.
func TestSchemaSlugPatternsMatchModel(t *testing.T) {
	var doc any
	require.NoError(t, json.Unmarshal(schema.JSON, &doc))
	var patterns []string
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, item := range t {
				if s, ok := item.(string); ok && k == "pattern" {
					patterns = append(patterns, s)
				}
				walk(item)
			}
		case []any:
			for _, item := range t {
				walk(item)
			}
		}
	}
	walk(doc)
	require.Len(t, patterns, 5, "environment, owner, node id, edge from and to")
	for _, p := range patterns {
		assert.Equal(t, model.SlugPattern, p)
	}
}
