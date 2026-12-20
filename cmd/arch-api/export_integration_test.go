//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/golang-jwt/jwt/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/schema"
)

// exportStream is team alpha's file in dev: tags out of order, a multi-line description, string,
// number, boolean and string-array attributes, and an edge between its own nodes.
const exportStream = `version: 1
environment: dev
owner: alpha
nodes:
  - id: alpha-api
    type: service
    name: Alpha API
    description: |
      Takes the orders.
      Hands them to the ledger.
    tags: [zeta, alpha, mid]
    attributes:
      lifecycle: active
      criticality: high
      replicas: 3
      public: true
      zones: [eu-west-1b, eu-west-1a]
  - id: alpha-db
    type: database
    name: Alpha DB
edges:
  - type: stores_data_in
    from: alpha-api
    to: alpha-db
    attributes:
      port: 5432
      role: primary
`

// validateExportSchema validates every document of src against schema/arch.schema.json, decoded
// as JSON values the way the import decodes them, and returns how many it validated.
func validateExportSchema(t *testing.T, src []byte) int {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.JSON))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("arch.schema.json", doc))
	sch, err := c.Compile("arch.schema.json")
	require.NoError(t, err)

	dec := yaml.NewDecoder(bytes.NewReader(src))
	n := 0
	for ; ; n++ {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return n
		}
		require.NoError(t, err)
		// Round-trip through JSON so numbers are float64 and maps map[string]any.
		b, err := json.Marshal(v)
		require.NoError(t, err)
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		require.NoError(t, err)
		assert.NoError(t, sch.Validate(inst))
	}
}

// TestExportIntegration runs GET /api/v1/export as arch_app on a migrated database, and imports
// what it returns back as a dry run ([SPEC-yaml-as-code-09]).
func TestExportIntegration(t *testing.T) {
	_, appDSN := startPostgres(t)
	app := newPool(t, appDSN)
	engine, realm, key := newEngine(t, app)

	token := func(edit func(jwt.MapClaims), roles ...string) writer {
		c := realm.Claims(time.Now(), roles...)
		if edit != nil {
			edit(c)
		}
		return writer{engine: engine, token: authtest.Sign(t, key, c)}
	}
	viewer := token(nil, "viewer")
	admin := token(func(c jwt.MapClaims) { c["sub"], c["preferred_username"] = "admin-sub", "admin" }, "admin")

	for _, team := range []string{"alpha", "beta", "gamma"} {
		admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/teams", "", `{"id":"`+team+`","name":"Team `+team+`"}`, nil)
	}
	// Team alpha's nodes come from the import, team beta's from the UI.
	admin.importOK(t, "", exportStream)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/nodes", "",
		`{"environment":"dev","id":"beta-web","type":"service","name":"Beta \"web\": shop","owner":"beta",
		"description":"First line\n  indented second line\n","tags":["web","b-side","a-side"],
		"attributes":{"lifecycle":"planned","replicas":2.5,"public":false,"zones":["z2","z1"],"path":"yes"}}`, nil)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/nodes", "",
		`{"environment":"dev","id":"beta-job","type":"job","name":"Beta job","owner":"beta"}`, nil)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/edges", "",
		`{"environment":"dev","type":"calls","from":"beta-web","to":"alpha-api","attributes":{"protocol":"https","port":443}}`, nil)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/edges", "",
		`{"environment":"dev","type":"depends_on","from":"beta-web","to":"beta-job"}`, nil)

	export := func(t *testing.T, w writer, query string) []byte {
		t.Helper()
		rec := w.send(t, http.MethodGet, "/api/v1/export?"+query, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/yaml", rec.Header().Get("Content-Type"))
		return rec.Body.Bytes()
	}
	// requireNoChange dry-runs body as admin and requires every item unchanged.
	requireNoChange := func(t *testing.T, body []byte, items int) {
		t.Helper()
		sum := admin.importOK(t, "dry_run=true", string(body))
		assert.Equal(t, model.ImportSummary{
			Created: []model.ImportItem{}, Updated: []model.ImportItem{}, Unchanged: items, Deleted: []model.ImportItem{},
		}, sum)
	}

	t.Run("(a) the whole environment parses and validates", func(t *testing.T) {
		body := export(t, viewer, "environment=dev")
		docs, errs := archyaml.Parse(body)
		require.Empty(t, errs, string(body))
		assert.Equal(t, 2, validateExportSchema(t, body))
		require.Len(t, docs, 2, "gamma owns no node in dev")
		assert.Equal(t, "alpha", docs[0].Owner)
		assert.Equal(t, "beta", docs[1].Owner)
		assert.Equal(t, []string{"zeta", "alpha", "mid"}, docs[0].Nodes[0].Tags, "stored order")
		assert.Equal(t, []string{"web", "b-side", "a-side"}, docs[1].Nodes[1].Tags, "stored order")
		assert.Equal(t, "First line\n  indented second line\n", docs[1].Nodes[1].Description)
		assert.Equal(t, `Beta "web": shop`, docs[1].Nodes[1].Name)
	})

	t.Run("(b) importing the whole environment changes nothing", func(t *testing.T) {
		requireNoChange(t, export(t, viewer, "environment=dev"), 4+3)
	})

	t.Run("(c) per owner, edges stay with their source's team", func(t *testing.T) {
		alpha := export(t, viewer, "environment=dev&owner=alpha")
		docs, errs := archyaml.Parse(alpha)
		require.Empty(t, errs)
		require.Len(t, docs, 1)
		assert.Equal(t, "alpha", docs[0].Owner)
		require.Len(t, docs[0].Edges, 1)
		assert.Equal(t, "alpha-api", docs[0].Edges[0].From)
		for _, e := range docs[0].Edges {
			assert.NotEqual(t, "beta-web", e.From, "beta's edge into alpha-api is not alpha's")
		}
		requireNoChange(t, alpha, 2+1)

		beta := export(t, viewer, "environment=dev&owner=beta")
		docs, errs = archyaml.Parse(beta)
		require.Empty(t, errs)
		require.Len(t, docs, 1)
		require.Len(t, docs[0].Edges, 2)
		assert.Equal(t, [3]string{"calls", "beta-web", "alpha-api"}, [3]string{docs[0].Edges[0].Type, docs[0].Edges[0].From, docs[0].Edges[0].To})
		assert.Equal(t, [3]string{"depends_on", "beta-web", "beta-job"}, [3]string{docs[0].Edges[1].Type, docs[0].Edges[1].From, docs[0].Edges[1].To})
		requireNoChange(t, beta, 2+2)
	})

	t.Run("(d) two calls return identical bytes", func(t *testing.T) {
		assert.Equal(t, export(t, viewer, "environment=dev"), export(t, viewer, "environment=dev"))
		assert.Equal(t, export(t, viewer, "environment=dev&owner=beta"), export(t, viewer, "environment=dev&owner=beta"))
	})

	t.Run("(e) a team with no nodes gets one empty document", func(t *testing.T) {
		body := export(t, viewer, "environment=dev&owner=gamma")
		assert.Equal(t, "version: 1\nenvironment: dev\nowner: gamma\nnodes: []\nedges: []\n", string(body))
		docs, errs := archyaml.Parse(body)
		require.Empty(t, errs)
		require.Len(t, docs, 1)
		requireNoChange(t, body, 0)
	})

	t.Run("(f) an unknown environment or team is 422", func(t *testing.T) {
		tests := []struct {
			query, sent, location, message string
		}{
			{"environment=nowhere-env", "nowhere-env", "query.environment", "unknown environment"},
			{"environment=dev&owner=nobody-team", "nobody-team", "query.owner", "team does not exist"},
		}
		for _, tt := range tests {
			rec := viewer.send(t, http.MethodGet, "/api/v1/export?"+tt.query, "", "")
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"type": "/problems/validation", "title": "Unprocessable Entity", "status": 422,
				"detail": "validation failed", "errors": [{"location": "`+tt.location+`", "message": "`+tt.message+`"}]}`, rec.Body.String())
			assert.False(t, strings.Contains(rec.Body.String(), tt.sent), "the value sent is not echoed")
		}
	})

	t.Run("(g) an environment with no nodes is an empty body", func(t *testing.T) {
		assert.Empty(t, export(t, viewer, "environment=prod"))
	})

	t.Run("(h) a viewer may export", func(t *testing.T) {
		export(t, viewer, "environment=dev&owner=alpha")
		rec := token(nil).send(t, http.MethodGet, "/api/v1/export?environment=dev", "", "")
		assert.Equal(t, http.StatusForbidden, rec.Code, "no arch role")
	})
}
