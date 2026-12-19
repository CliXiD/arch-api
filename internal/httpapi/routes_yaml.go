package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/CliXiD/arch-api/schema"
)

// schemaMediaType is the media type of a JSON Schema document.
const schemaMediaType = "application/schema+json"

type yamlSchemaOutput struct {
	ContentType string `header:"Content-Type" hidden:"true"`
	Body        []byte
}

// registerYAMLRoutes registers the JSON Schema of the team YAML format ([SPEC-yaml-as-code-01]).
func registerYAMLRoutes(api huma.API) {
	register(api, huma.Operation{
		OperationID: "get-yaml-schema",
		Method:      http.MethodGet,
		Path:        "/schema/arch.json",
		Summary:     "The JSON Schema (2020-12) of a team YAML document",
		Tags:        []string{"yaml"},
		Responses: map[string]*huma.Response{
			"200": {
				Description: "OK",
				Content:     map[string]*huma.MediaType{schemaMediaType: {Schema: &huma.Schema{Type: huma.TypeObject}}},
			},
		},
	}, Viewer, func(context.Context, *struct{}) (*yamlSchemaOutput, error) {
		return &yamlSchemaOutput{ContentType: schemaMediaType, Body: schema.JSON}, nil
	})
}
