package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/httpapi"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/schema"
)

func TestGetYAMLSchema(t *testing.T) {
	s := newTestServer(t, nil)

	t.Run("viewer gets the schema", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/schema/arch.json", bearer(s.token(t, nil, "viewer")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/schema+json", rec.Header().Get("Content-Type"))
		assert.Equal(t, schema.JSON, rec.Body.Bytes())
	})

	t.Run("no token is 401", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/schema/arch.json", nil)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		var p problem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/unauthenticated", p.Type)
	})
}

// fakeImporter records what it receives and returns sum or err.
type fakeImporter struct {
	calls int
	actor model.Actor
	src   []byte
	dry   bool
	sum   model.ImportSummary
	err   error
}

func (f *fakeImporter) Import(_ context.Context, a model.Actor, src []byte, dryRun bool) (model.ImportSummary, error) {
	f.calls++
	f.actor, f.src, f.dry = a, src, dryRun
	return f.sum, f.err
}

func importServer(t *testing.T, im *fakeImporter) *testServer {
	t.Helper()
	return newTestServer(t, func(d *httpapi.Deps) { d.Importer = im })
}

func (s *testServer) postYAML(t *testing.T, path string, header http.Header, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/yaml")
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	s.engine.ServeHTTP(rec, req)
	return rec
}

const importBody = "version: 1\nenvironment: prod\nowner: platform\n"

func TestImportRoles(t *testing.T) {
	im := &fakeImporter{sum: emptySummary()}
	s := importServer(t, im)
	tests := []struct {
		name       string
		header     http.Header
		wantStatus int
	}{
		{"no token", nil, http.StatusUnauthorized},
		{"viewer", bearer(s.token(t, nil, "viewer")), http.StatusForbidden},
		{"editor", editorToken(t, s), http.StatusOK},
		{"admin", bearer(s.token(t, nil, "admin")), http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := s.postYAML(t, "/api/v1/import", tt.header, importBody)
			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			if tt.wantStatus == http.StatusForbidden {
				var p problem
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
				assert.Equal(t, problem{Type: "/problems/forbidden", Title: "Forbidden", Status: http.StatusForbidden, Detail: "requires role editor"}, p)
			}
		})
	}
	assert.Equal(t, 2, im.calls)
}

func emptySummary() model.ImportSummary {
	return model.ImportSummary{Created: []model.ImportItem{}, Updated: []model.ImportItem{}, Deleted: []model.ImportItem{}}
}

func TestImportSummary(t *testing.T) {
	im := &fakeImporter{sum: model.ImportSummary{
		Created:   []model.ImportItem{{Kind: "node", Key: "prod/orders-api"}, {Kind: "edge", Key: "prod/calls/orders-api/orders-db"}},
		Updated:   []model.ImportItem{{Kind: "node", Key: "prod/orders-db"}},
		Unchanged: 12,
		Deleted:   []model.ImportItem{},
	}}
	s := importServer(t, im)
	editor := editorToken(t, s)

	rec := s.postYAML(t, "/api/v1/import", editor, importBody)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"created": [{"kind": "node", "key": "prod/orders-api"}, {"kind": "edge", "key": "prod/calls/orders-api/orders-db"}],
		"updated": [{"kind": "node", "key": "prod/orders-db"}],
		"unchanged": 12,
		"deleted": []
	}`, rec.Body.String())
	assert.Equal(t, importBody, string(im.src))
	assert.False(t, im.dry)
	assert.Equal(t, []string{"platform"}, im.actor.Teams)
	assert.Equal(t, "user", im.actor.Kind)

	t.Run("dry run", func(t *testing.T) {
		rec := s.postYAML(t, "/api/v1/import?dry_run=true", editor, importBody)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, im.dry)
	})

	t.Run("empty lists are never null", func(t *testing.T) {
		im.sum = emptySummary()
		rec := s.postYAML(t, "/api/v1/import", editor, "---\n")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{"created": [], "updated": [], "unchanged": 0, "deleted": []}`, rec.Body.String())
	})
}

func TestImportRejectsPrune(t *testing.T) {
	im := &fakeImporter{sum: emptySummary()}
	s := importServer(t, im)
	editor := editorToken(t, s)
	for _, query := range []string{"prune=true", "prune=false", "prune=", "prune", "dry_run=true&prune=1"} {
		t.Run(query, func(t *testing.T) {
			rec := s.postYAML(t, "/api/v1/import?"+query, editor, importBody)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			assert.JSONEq(t, `{
				"type": "/problems/validation", "title": "Unprocessable Entity", "status": 422,
				"detail": "validation failed",
				"errors": [{"location": "query.prune", "message": "not supported"}]
			}`, rec.Body.String())
		})
	}
	assert.Zero(t, im.calls, "the import never runs")
}

func TestImportProblem(t *testing.T) {
	im := &fakeImporter{err: archyaml.Errors{
		{Document: 0, Path: "version", Line: 1, Message: "must be 1"},
		{Document: 1, Path: "nodes[3].attributes.port", Line: 17, Message: "must be a number"},
		{Document: 1, Path: "", Line: 0, Message: "invalid YAML"},
	}}
	s := importServer(t, im)
	rec := s.postYAML(t, "/api/v1/import", editorToken(t, s), importBody)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"type": "/problems/validation", "title": "Unprocessable Entity", "status": 422,
		"detail": "import failed validation",
		"errors": [
			{"document": 0, "path": "version", "line": 1, "message": "must be 1"},
			{"document": 1, "path": "nodes[3].attributes.port", "line": 17, "message": "must be a number"},
			{"document": 1, "path": "", "line": 0, "message": "invalid YAML"}
		]
	}`, rec.Body.String())
	var raw map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	for _, e := range raw["errors"].([]any) {
		entry := e.(map[string]any)
		assert.NotContains(t, entry, "file")
		assert.NotContains(t, entry, "location")
		assert.NotContains(t, entry, "value")
	}
}

func TestImportDatabaseError(t *testing.T) {
	im := &fakeImporter{err: errors.New("connection reset by db-10-1-2-3")}
	s := importServer(t, im)
	rec := s.postYAML(t, "/api/v1/import", editorToken(t, s), importBody)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "db-10-1-2-3")
	assert.NotContains(t, s.logs.String(), "db-10-1-2-3")
	assert.NotContains(t, s.logs.String(), "owner: platform", "never the body")
}

func TestImportBodyLimit(t *testing.T) {
	im := &fakeImporter{sum: emptySummary()}
	s := importServer(t, im)
	editor := editorToken(t, s)
	tests := []struct {
		name    string
		size    int
		chunked bool
		want413 bool
	}{
		{"exactly 5 MB", httpapi.ImportMaxBodyBytes, false, false},
		{"exactly 5 MB chunked", httpapi.ImportMaxBodyBytes, true, false},
		{"1.5 MB", httpapi.MaxBodyBytes * 3 / 2, false, false},
		{"1.5 MB chunked", httpapi.MaxBodyBytes * 3 / 2, true, false},
		{"5 MB + 1 byte with Content-Length", httpapi.ImportMaxBodyBytes + 1, false, true},
		{"5 MB + 1 byte chunked", httpapi.ImportMaxBodyBytes + 1, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := im.calls
			// A valid stream padded with a YAML comment to the size.
			body := append([]byte(importBody+"#"), bytes.Repeat([]byte("a"), tt.size-len(importBody)-1)...)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/import", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/yaml")
			for k, v := range editor {
				req.Header[k] = v
			}
			if tt.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			if !tt.want413 {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Len(t, im.src, tt.size, "the whole body reaches the import")
				return
			}
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			var p problem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, problem{
				Type: "/problems/too-large", Title: "Request Entity Too Large",
				Status: http.StatusRequestEntityTooLarge, Detail: "request body exceeds 5 MB",
			}, p)
			assert.Equal(t, calls, im.calls, "the import never runs")
		})
	}

	t.Run("before authentication", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/import", bytes.NewReader(bytes.Repeat([]byte("a"), httpapi.ImportMaxBodyBytes+1)))
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	})

	t.Run("other routes keep 1 MB", func(t *testing.T) {
		for _, path := range []string{"/api/v1/nodes", "/api/v1/import/x", "/api/v1/importer"} {
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(bytes.Repeat([]byte("a"), httpapi.MaxBodyBytes+1)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, path)
			var p problem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "request body exceeds 1 MB", p.Detail, path)
		}
	})

	t.Run("GET on the import path keeps 1 MB", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/import", bytes.NewReader(bytes.Repeat([]byte("a"), httpapi.MaxBodyBytes+1)))
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	})
}

func TestImportOpenAPI(t *testing.T) {
	api := httpapi.NewAPI(gin.New(), httpapi.Deps{})
	op := api.OpenAPI().Paths["/api/v1/import"].Post
	require.NotNil(t, op)
	assert.Equal(t, "import-yaml", op.OperationID)
	assert.Equal(t, httpapi.Editor, op.Metadata[httpapi.MetadataMinRole])
	assert.Equal(t, int64(httpapi.ImportMaxBodyBytes), op.MaxBodyBytes)
	require.Len(t, op.Parameters, 1, "dry_run only: prune is not declared")
	assert.Equal(t, "dry_run", op.Parameters[0].Name)
	assert.Equal(t, "boolean", op.Parameters[0].Schema.Type)
	assert.Contains(t, op.RequestBody.Content, "application/yaml")
	assert.Equal(t, "#/components/schemas/ImportSummary", op.Responses["200"].Content["application/json"].Schema.Ref)
	assert.Equal(t, "#/components/schemas/ImportProblem", op.Responses["422"].Content["application/problem+json"].Schema.Ref)
	item := api.OpenAPI().Components.Schemas.Map()["ImportProblemError"]
	require.NotNil(t, item)
	assert.ElementsMatch(t, []string{"document", "path", "line", "message"}, item.Required)
}

// fakeExporter records what it receives and returns out or err.
type fakeExporter struct {
	calls              int
	environment, owner string
	out                []byte
	err                error
}

func (f *fakeExporter) Export(_ context.Context, environment, owner string) ([]byte, error) {
	f.calls++
	f.environment, f.owner = environment, owner
	return f.out, f.err
}

func exportServer(t *testing.T, ex *fakeExporter) *testServer {
	t.Helper()
	return newTestServer(t, func(d *httpapi.Deps) { d.Exporter = ex })
}

const exportBody = "version: 1\nenvironment: dev\nowner: platform\nnodes: []\nedges: []\n"

func TestExportRoles(t *testing.T) {
	ex := &fakeExporter{out: []byte(exportBody)}
	s := exportServer(t, ex)
	tests := []struct {
		name       string
		header     http.Header
		wantStatus int
	}{
		{"no token", nil, http.StatusUnauthorized},
		{"no arch role", bearer(s.token(t, nil)), http.StatusForbidden},
		{"viewer", bearer(s.token(t, nil, "viewer")), http.StatusOK},
		{"editor", editorToken(t, s), http.StatusOK},
		{"admin", bearer(s.token(t, nil, "admin")), http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := s.do(t, http.MethodGet, "/api/v1/export?environment=dev", tt.header)
			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
				return
			}
			assert.Equal(t, "application/yaml", rec.Header().Get("Content-Type"))
			assert.Equal(t, exportBody, rec.Body.String())
		})
	}
	assert.Equal(t, 3, ex.calls)
}

func TestExportParameters(t *testing.T) {
	ex := &fakeExporter{out: []byte(exportBody)}
	s := exportServer(t, ex)
	viewer := bearer(s.token(t, nil, "viewer"))

	t.Run("owner is passed on", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/api/v1/export?environment=prod&owner=platform", viewer)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "prod", ex.environment)
		assert.Equal(t, "platform", ex.owner)
	})

	t.Run("no owner is every team", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/api/v1/export?environment=dev", viewer)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "dev", ex.environment)
		assert.Empty(t, ex.owner)
	})

	t.Run("an empty stream is an empty body", func(t *testing.T) {
		ex.out = []byte{}
		rec := s.do(t, http.MethodGet, "/api/v1/export?environment=dev", viewer)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/yaml", rec.Header().Get("Content-Type"))
		assert.Empty(t, rec.Body.String())
	})

	t.Run("missing environment is 422", func(t *testing.T) {
		calls := ex.calls
		rec := s.do(t, http.MethodGet, "/api/v1/export?owner=platform", viewer)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		var p problem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/validation", p.Type)
		assert.Contains(t, rec.Body.String(), `"location":"query.environment"`)
		assert.Equal(t, calls, ex.calls, "the export never runs")
	})
}

func TestExportErrors(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		status   int
		wantBody string
	}{
		{
			name:   "unknown team",
			err:    &model.ValidationError{Location: "query.owner", Message: "team does not exist"},
			status: http.StatusUnprocessableEntity,
			wantBody: `{"type": "/problems/validation", "title": "Unprocessable Entity", "status": 422,
				"detail": "validation failed", "errors": [{"location": "query.owner", "message": "team does not exist"}]}`,
		},
		{
			name:   "unknown environment",
			err:    &model.ValidationError{Location: "query.environment", Message: "unknown environment"},
			status: http.StatusUnprocessableEntity,
			wantBody: `{"type": "/problems/validation", "title": "Unprocessable Entity", "status": 422,
				"detail": "validation failed", "errors": [{"location": "query.environment", "message": "unknown environment"}]}`,
		},
		{
			name:     "database error",
			err:      errors.New("connection reset by db-10-1-2-3"),
			status:   http.StatusInternalServerError,
			wantBody: `{"title": "Internal Server Error", "status": 500, "detail": "internal error"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := exportServer(t, &fakeExporter{err: tt.err})
			rec := s.do(t, http.MethodGet, "/api/v1/export?environment=secret-env&owner=secret-team", bearer(s.token(t, nil, "viewer")))
			require.Equal(t, tt.status, rec.Code, rec.Body.String())
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
			for _, v := range []string{"secret-env", "secret-team", "db-10-1-2-3"} {
				assert.NotContains(t, rec.Body.String(), v)
				assert.NotContains(t, s.logs.String(), v)
			}
		})
	}
}

func TestExportOpenAPI(t *testing.T) {
	api := httpapi.NewAPI(gin.New(), httpapi.Deps{})
	op := api.OpenAPI().Paths["/api/v1/export"].Get
	require.NotNil(t, op)
	assert.Equal(t, "export-yaml", op.OperationID)
	assert.Equal(t, []string{"yaml"}, op.Tags)
	assert.Equal(t, httpapi.Viewer, op.Metadata[httpapi.MetadataMinRole])
	assert.Equal(t, []map[string][]string{{httpapi.BearerScheme: {}}}, op.Security)
	require.Len(t, op.Parameters, 2)
	assert.Equal(t, "environment", op.Parameters[0].Name)
	assert.True(t, op.Parameters[0].Required)
	assert.Equal(t, "owner", op.Parameters[1].Name)
	assert.False(t, op.Parameters[1].Required)
	assert.Equal(t, "string", op.Responses["200"].Content["application/yaml"].Schema.Type)
	assert.NotContains(t, op.Responses["200"].Content, "application/json")
	assert.Contains(t, op.Responses, "422")
}
