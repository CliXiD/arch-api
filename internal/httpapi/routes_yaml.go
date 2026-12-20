package httpapi

import (
	"context"
	"errors"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/schema"
)

// schemaMediaType is the media type of a JSON Schema document.
const schemaMediaType = "application/schema+json"

// yamlMediaType is the media type of a YAML stream.
const yamlMediaType = "application/yaml"

// Importer imports a YAML stream ([SPEC-yaml-as-code-03]); internal/yamlimport.Importer implements
// it. It returns archyaml.Errors when any check fails, and then writes nothing.
type Importer interface {
	Import(ctx context.Context, a model.Actor, src []byte, dryRun bool) (model.ImportSummary, error)
}

// Exporter exports team YAML documents ([SPEC-yaml-as-code-09]); internal/yamlexport.Exporter
// implements it. An unknown environment or team is a *model.ValidationError.
type Exporter interface {
	Export(ctx context.Context, environment, owner string) ([]byte, error)
}

type yamlSchemaOutput struct {
	ContentType string `header:"Content-Type" hidden:"true"`
	Body        []byte
}

type importInput struct {
	DryRun bool `query:"dry_run" default:"false" doc:"Run every check and write, then roll back: the same summary, nothing changed."`
	// Prune is not supported yet: any prune parameter fails with 422 at query.prune.
	Prune   string `query:"prune" hidden:"true"`
	RawBody []byte `contentType:"application/yaml"`
}

// Resolve rejects a prune parameter, whatever its value, empty included.
func (in *importInput) Resolve(ctx huma.Context) []error {
	u := ctx.URL()
	if _, ok := u.Query()["prune"]; ok || in.Prune != "" {
		return []error{&huma.ErrorDetail{Location: "query.prune", Message: "not supported"}}
	}
	return nil
}

type exportInput struct {
	Environment string `query:"environment" required:"true" doc:"The environment; unknown gives 422."`
	Owner       string `query:"owner" doc:"Only this team's document, also when it owns no node; unknown gives 422."`
}

type importOutput struct {
	Body model.ImportSummary
}

// ImportProblem is the 422 of an import that failed its checks: `/problems/validation` with every
// failure of every document. Messages are fixed text and never hold a value of the input.
type ImportProblem struct {
	Type   string               `json:"type" format:"uri" example:"/problems/validation"`
	Title  string               `json:"title" example:"Unprocessable Entity"`
	Status int                  `json:"status" example:"422"`
	Detail string               `json:"detail" example:"import failed validation"`
	Errors []ImportProblemError `json:"errors" nullable:"false" doc:"Every failure, ordered by document, line, then path."`
}

// ImportProblemError is one failure of an import.
type ImportProblemError struct {
	Document int    `json:"document" doc:"0-based index of the document among the stream's non-empty documents."`
	Path     string `json:"path" doc:"Place in the document, like nodes[3].attributes.port; empty for the document itself."`
	Line     int    `json:"line" doc:"1-based line in the request body; 0 when unknown."`
	Message  string `json:"message"`
}

func (p *ImportProblem) Error() string { return p.Detail }

// GetStatus makes ImportProblem a huma.StatusError.
func (p *ImportProblem) GetStatus() int { return p.Status }

// ContentType makes the problem `application/problem+json`, as huma.ErrorModel does.
func (p *ImportProblem) ContentType(ct string) string {
	if ct == "application/json" {
		return "application/problem+json"
	}
	return ct
}

func importProblem(errs archyaml.Errors) *ImportProblem {
	p := &ImportProblem{
		Type: ProblemValidation, Title: http.StatusText(http.StatusUnprocessableEntity),
		Status: http.StatusUnprocessableEntity, Detail: "import failed validation",
		Errors: make([]ImportProblemError, 0, len(errs)),
	}
	for _, e := range errs {
		p.Errors = append(p.Errors, ImportProblemError{Document: e.Document, Path: e.Path, Line: e.Line, Message: e.Message})
	}
	return p
}

// registerYAMLRoutes registers the JSON Schema of the team YAML format ([SPEC-yaml-as-code-01]), the
// import ([SPEC-yaml-as-code-03]) and the export ([SPEC-yaml-as-code-09]).
func registerYAMLRoutes(api huma.API, d Deps) {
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

	fail := entityFailure(d.Logger)
	problemSchema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[ImportProblem](), true, "")
	register(api, huma.Operation{
		OperationID: "import-yaml",
		Method:      http.MethodPost,
		Path:        importPath,
		Summary:     "Import a stream of team YAML documents: upsert, all or nothing",
		Description: "Validates every document, then creates or updates its nodes and edges with source `yaml` in " +
			"one transaction, one change_log row per changed item. Items equal to what is stored write nothing. " +
			"Never deletes. The body is at most 5 MB.",
		Tags:         []string{"yaml"},
		MaxBodyBytes: ImportMaxBodyBytes,
	}, Editor, func(ctx context.Context, in *importInput) (*importOutput, error) {
		out, err := d.Importer.Import(ctx, actorFrom(ctx), in.RawBody, in.DryRun)
		var errs archyaml.Errors
		if errors.As(err, &errs) {
			return nil, importProblem(errs)
		}
		if err != nil {
			return nil, fail(ctx, "import-yaml", "import", err)
		}
		return &importOutput{Body: out}, nil
	})
	// Huma defines the 422 of every operation with a body as huma.ErrorModel; the import's is
	// ImportProblem.
	api.OpenAPI().Paths[importPath].Post.Responses["422"] = &huma.Response{
		Description: "Unprocessable Entity: the stream failed its checks (`/problems/validation`, with every " +
			"failure as `{document, path, line, message}`), or a `prune` parameter was given (the usual " +
			"validation problem, at `query.prune`)",
		Content: map[string]*huma.MediaType{"application/problem+json": {Schema: problemSchema}},
	}

	register(api, huma.Operation{
		OperationID: "export-yaml",
		Method:      http.MethodGet,
		Path:        "/api/v1/export",
		Summary:     "Export an environment as team YAML documents",
		Description: "One document per team owning a node in the environment, ordered by team id, or only the " +
			"`owner` team's. A document holds the team's nodes and the edges whose source node it owns. Importing " +
			"the stream changes nothing.",
		Tags:   []string{"yaml"},
		Errors: []int{http.StatusUnprocessableEntity},
		Responses: map[string]*huma.Response{
			"200": {
				Description: "OK: a YAML stream, empty when the environment has no nodes and no owner is given",
				Content:     map[string]*huma.MediaType{yamlMediaType: {Schema: &huma.Schema{Type: huma.TypeString}}},
			},
		},
	}, Viewer, func(ctx context.Context, in *exportInput) (*yamlSchemaOutput, error) {
		out, err := d.Exporter.Export(ctx, in.Environment, in.Owner)
		if err != nil {
			return nil, fail(ctx, "export-yaml", "export", err)
		}
		return &yamlSchemaOutput{ContentType: yamlMediaType, Body: out}, nil
	})
}
