//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
)

// importProblemBody is the 422 of an import.
type importProblemBody struct {
	Type   string `json:"type"`
	Detail string `json:"detail"`
	Errors []struct {
		Document int    `json:"document"`
		Path     string `json:"path"`
		Line     int    `json:"line"`
		Message  string `json:"message"`
	} `json:"errors"`
}

type importErrorEntry struct {
	Document int
	Path     string
	Line     int
	Message  string
}

func (p importProblemBody) entries() []importErrorEntry {
	out := []importErrorEntry{}
	for _, e := range p.Errors {
		out = append(out, importErrorEntry{e.Document, e.Path, e.Line, e.Message})
	}
	return out
}

// importYAML posts a YAML stream to /api/v1/import?query with w's token.
func (w writer) importYAML(t *testing.T, query, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/import"
	if query != "" {
		path += "?" + query
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/yaml")
	req.Header.Set("Authorization", "Bearer "+w.token)
	rec := httptest.NewRecorder()
	w.engine.ServeHTTP(rec, req)
	return rec
}

// importOK imports body, requires 200 and returns the summary.
func (w writer) importOK(t *testing.T, query, body string) model.ImportSummary {
	t.Helper()
	rec := w.importYAML(t, query, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out model.ImportSummary
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

// importFails imports body, requires a 422 /problems/validation and returns its errors.
func (w writer) importFails(t *testing.T, body string) []importErrorEntry {
	t.Helper()
	rec := w.importYAML(t, "", body)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var p importProblemBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "/problems/validation", p.Type)
	assert.Equal(t, "import failed validation", p.Detail)
	return p.entries()
}

// modelCounts is the number of rows in nodes, edges and change_log.
func modelCounts(t *testing.T, pool *pgxpool.Pool) [3]int {
	t.Helper()
	var out [3]int
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT (SELECT count(*) FROM nodes), (SELECT count(*) FROM edges), (SELECT count(*) FROM change_log)").
		Scan(&out[0], &out[1], &out[2]))
	return out
}

// versionSum is the sum of every node's and edge's version.
func versionSum(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT (SELECT coalesce(sum(version), 0) FROM nodes) + (SELECT coalesce(sum(version), 0) FROM edges)").Scan(&n))
	return n
}

func items(kind string, keys ...string) []model.ImportItem {
	out := []model.ImportItem{}
	for _, k := range keys {
		out = append(out, model.ImportItem{Kind: kind, Key: k})
	}
	return out
}

// importStream is two documents of team platform in dev: 3 nodes and 2 edges.
const importStream = `version: 1
environment: dev
owner: platform
nodes:
  - id: orders-api
    type: service
    name: Orders API
    tags: [orders]
    attributes:
      lifecycle: active
  - id: orders-db
    type: database
    name: Orders DB
edges:
  - type: stores_data_in
    from: orders-api
    to: orders-db
---
version: 1
environment: dev
owner: platform
nodes:
  - id: billing-api
    type: service
    name: Billing API
edges:
  - type: calls
    from: billing-api
    to: orders-api
    attributes:
      protocol: https
      port: 443
`

// TestImportIntegration runs POST /api/v1/import as arch_app on a migrated database
// ([SPEC-yaml-as-code-03], [SPEC-yaml-as-code-04], [SPEC-yaml-as-code-07]).
func TestImportIntegration(t *testing.T) {
	ctx := context.Background()
	ownerDSN, appDSN := startPostgres(t)
	owner := newPool(t, ownerDSN)
	app := newPool(t, appDSN)
	engine, realm, key := newEngine(t, app)

	token := func(edit func(jwt.MapClaims), roles ...string) writer {
		c := realm.Claims(time.Now(), roles...)
		if edit != nil {
			edit(c)
		}
		return writer{engine: engine, token: authtest.Sign(t, key, c)}
	}
	viewer := token(func(c jwt.MapClaims) { c["teams"] = []string{"platform"} }, "viewer")
	editor := token(func(c jwt.MapClaims) {
		c["sub"], c["preferred_username"] = "editor-sub", "editor"
		c["teams"] = []string{"platform"}
	}, "editor")
	admin := token(func(c jwt.MapClaims) { c["sub"], c["preferred_username"] = "admin-sub", "admin" }, "admin")
	service := token(func(c jwt.MapClaims) {
		c["sub"] = "0b6e-service-account"
		c["client_id"], c["azp"] = "arch-ci-platform", "arch-ci-platform"
		c["preferred_username"] = "service-account-arch-ci-platform"
		c["teams"] = []string{"platform"}
		delete(c, "name")
	}, "editor")

	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/teams", "", `{"id":"platform","name":"Platform"}`, nil)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/teams", "", `{"id":"core","name":"Core"}`, nil)
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/nodes", "",
		`{"environment":"dev","id":"core-ledger","type":"service","name":"Core ledger","owner":"core"}`, nil)

	t.Run("a new stream creates everything", func(t *testing.T) {
		before := lastChangeID(t, owner)
		sum := editor.importOK(t, "", importStream)
		assert.Equal(t, model.ImportSummary{
			Created: append(items("node", "dev/billing-api", "dev/orders-api", "dev/orders-db"),
				items("edge", "dev/calls/billing-api/orders-api", "dev/stores_data_in/orders-api/orders-db")...),
			Updated: []model.ImportItem{}, Unchanged: 0, Deleted: []model.ImportItem{},
		}, sum)

		var nodes, edges int
		require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE environment = 'dev' AND source = 'yaml'
			AND id IN ('orders-api', 'orders-db', 'billing-api') AND owner = 'platform' AND version = 1`).Scan(&nodes))
		require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM edges WHERE environment = 'dev' AND source = 'yaml'
			AND version = 1`).Scan(&edges))
		assert.Equal(t, 3, nodes)
		assert.Equal(t, 2, edges)

		var n model.Node
		editor.expect(t, http.StatusOK, http.MethodGet, "/api/v1/nodes/dev/orders-api", "", "", &n)
		assert.Equal(t, []string{"orders"}, n.Tags)
		assert.Equal(t, map[string]any{"lifecycle": "active"}, n.Attributes)
		assert.Equal(t, "", n.Description)

		changes := changesSince(t, owner, before)
		require.Len(t, changes, 5)
		keys := []string{}
		for _, c := range changes {
			assert.Equal(t, "yaml", c.Source)
			assert.Equal(t, "create", c.Action)
			assert.Equal(t, "editor-sub", c.Actor)
			assert.Equal(t, "editor", c.ActorName)
			assert.Equal(t, "user", c.ActorKind)
			keys = append(keys, c.Entity+" "+c.EntityKey)
		}
		assert.Subset(t, keys, []string{"node dev/orders-api", "node dev/orders-db", "node dev/billing-api"})
		var after []string
		rows, err := owner.Query(ctx, `SELECT after->>'source' FROM change_log WHERE id > $1 ORDER BY id`, before)
		require.NoError(t, err)
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			after = append(after, s)
		}
		require.NoError(t, rows.Err())
		assert.Equal(t, []string{"yaml", "yaml", "yaml", "yaml", "yaml"}, after)
	})

	t.Run("a service account imports as service with source yaml", func(t *testing.T) {
		before := lastChangeID(t, owner)
		sum := service.importOK(t, "", "version: 1\nenvironment: uat\nowner: platform\n"+
			"nodes:\n  - {id: ci-api, type: service, name: CI API}\n  - {id: ci-db, type: database, name: CI DB}\n"+
			"edges:\n  - {type: stores_data_in, from: ci-api, to: ci-db}\n")
		assert.Len(t, sum.Created, 3)
		changes := changesSince(t, owner, before)
		require.Len(t, changes, 3)
		for _, c := range changes {
			assert.Equal(t, "service", c.ActorKind)
			assert.Equal(t, "arch-ci-platform", c.Actor)
			assert.Equal(t, "yaml", c.Source)
		}
		var n int
		require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE environment = 'uat' AND source = 'yaml'`).Scan(&n))
		assert.Equal(t, 2, n)
	})

	t.Run("re-importing the same stream writes nothing", func(t *testing.T) {
		changes, versions := changeCount(t, owner), versionSum(t, owner)
		sum := editor.importOK(t, "", importStream)
		assert.Equal(t, model.ImportSummary{
			Created: []model.ImportItem{}, Updated: []model.ImportItem{}, Unchanged: 5, Deleted: []model.ImportItem{},
		}, sum)
		assert.Equal(t, changes, changeCount(t, owner))
		assert.Equal(t, versions, versionSum(t, owner))
	})

	t.Run("one changed node and one changed edge are updated", func(t *testing.T) {
		before := lastChangeID(t, owner)
		changed := strings.Replace(importStream, "name: Billing API", "name: Billing service", 1)
		changed = strings.Replace(changed, "port: 443", "port: 8443", 1)
		sum := editor.importOK(t, "", changed)
		assert.Equal(t, model.ImportSummary{
			Created:   []model.ImportItem{},
			Updated:   append(items("node", "dev/billing-api"), items("edge", "dev/calls/billing-api/orders-api")...),
			Unchanged: 3, Deleted: []model.ImportItem{},
		}, sum)
		changes := changesSince(t, owner, before)
		require.Len(t, changes, 2)
		for _, c := range changes {
			assert.Equal(t, "update", c.Action)
			assert.Equal(t, "yaml", c.Source)
		}
		assert.Equal(t, "node", changes[0].Entity)
		assert.Equal(t, "dev/billing-api", changes[0].EntityKey)
		assert.Equal(t, "edge", changes[1].Entity)
		var nodeVersion, edgeVersion int
		require.NoError(t, owner.QueryRow(ctx, `SELECT version FROM nodes WHERE environment = 'dev' AND id = 'billing-api'`).Scan(&nodeVersion))
		require.NoError(t, owner.QueryRow(ctx, `SELECT version FROM edges WHERE environment = 'dev' AND type = 'calls'
			AND from_id = 'billing-api' AND to_id = 'orders-api'`).Scan(&edgeVersion))
		assert.Equal(t, 2, nodeVersion)
		assert.Equal(t, 2, edgeVersion)
	})

	t.Run("every failure in one 422 and nothing written", func(t *testing.T) {
		counts := modelCounts(t, owner)
		body := "version: 1\nenvironment: dev\nowner: platform\n" + // lines 1-3, document 0: valid
			"nodes:\n  - {id: invoice-api, type: service, name: Invoice API}\n" + // lines 4-5
			"---\n" + // line 6
			"version: 2\nenvironment: dev\nowner: platform\n" + // lines 7-9, document 1: schema error
			"nodes:\n  - {id: refund-api, type: service, name: Refund API}\n" + // lines 10-11
			"---\n" + // line 12
			"version: 1\nenvironment: dev\nowner: platform\n" + // lines 13-15, document 2: a secret
			"nodes:\n  - id: secret-db\n    type: database\n    name: Secret DB\n" + // lines 16-19
			"    attributes:\n      db_password: hunter2-orders\n" + // lines 20-21
			"---\n" + // line 22
			"version: 1\nenvironment: dev\nowner: core\n" + // lines 23-25, document 3: another team
			"nodes:\n  - {id: core-api, type: service, name: Core API}\n" // lines 26-27
		rec := editor.importYAML(t, "", body)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		assert.NotContains(t, rec.Body.String(), "hunter2")
		assert.NotContains(t, rec.Body.String(), "location")
		var p importProblemBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/validation", p.Type)
		assert.Equal(t, []importErrorEntry{
			{1, "version", 7, "must be 1"},
			{2, "nodes[0].attributes.db_password", 21, "looks like a secret"},
			{3, "owner", 25, "not a member of this team"},
		}, p.entries())
		assert.Equal(t, counts, modelCounts(t, owner))
	})

	t.Run("an editor imports only for their teams; an admin for any", func(t *testing.T) {
		counts := modelCounts(t, owner)
		body := "version: 1\nenvironment: dev\nowner: core\nnodes:\n  - {id: core-batch, type: service, name: Core batch}\n"
		assert.Equal(t, []importErrorEntry{{0, "owner", 3, "not a member of this team"}}, editor.importFails(t, body))
		assert.Equal(t, counts, modelCounts(t, owner))

		sum := admin.importOK(t, "", body)
		assert.Equal(t, items("node", "dev/core-batch"), sum.Created)
	})

	t.Run("moving another team's node into the caller's document fails", func(t *testing.T) {
		counts := modelCounts(t, owner)
		body := "version: 1\nenvironment: dev\nowner: platform\nnodes:\n  - {id: core-ledger, type: service, name: Core ledger}\n"
		assert.Equal(t, []importErrorEntry{{0, "nodes[0]", 5, "node is owned by a team you are not a member of"}},
			editor.importFails(t, body))
		assert.Equal(t, counts, modelCounts(t, owner))
		var o string
		require.NoError(t, owner.QueryRow(ctx, `SELECT owner FROM nodes WHERE environment = 'dev' AND id = 'core-ledger'`).Scan(&o))
		assert.Equal(t, "core", o)
	})

	t.Run("edge ends", func(t *testing.T) {
		sum := editor.importOK(t, "", "version: 1\nenvironment: dev\nowner: platform\n"+
			"edges:\n  - {type: depends_on, from: orders-api, to: core-ledger}\n")
		assert.Equal(t, items("edge", "dev/depends_on/orders-api/core-ledger"), sum.Created, "the target may be another team's")

		counts := modelCounts(t, owner)
		assert.Equal(t, []importErrorEntry{{0, "edges[0].to", 5, "no such node in the environment"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"edges:\n  - {type: depends_on, from: orders-api, to: ghost-api}\n"))
		assert.Equal(t, []importErrorEntry{{0, "edges[0].from", 5, "source node is owned by a team you are not a member of"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"edges:\n  - {type: calls, from: core-ledger, to: orders-api}\n"))
		assert.Equal(t, []importErrorEntry{{0, "edges[0].to", 5, "no such node in the environment"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"edges:\n  - {type: depends_on, from: orders-api, to: ci-api}\n"), "a node of another environment is not an end")
		assert.Equal(t, counts, modelCounts(t, owner))
	})

	t.Run("duplicates, type changes and kind pairs", func(t *testing.T) {
		counts := modelCounts(t, owner)
		assert.Equal(t, []importErrorEntry{{1, "nodes[0].id", 11, "duplicate node in the push"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+ // lines 1-3
				"nodes:\n  - {id: tax-api, type: service, name: Tax API}\n"+ // lines 4-5
				"---\nversion: 1\nenvironment: dev\nowner: platform\n"+ // lines 6-9
				"nodes:\n  - {id: tax-api, type: service, name: Tax API}\n")) // lines 10-11
		assert.Equal(t, []importErrorEntry{{0, "edges[1]", 6, "duplicate edge in the push"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"edges:\n  - {type: depends_on, from: orders-api, to: billing-api}\n"+
				"  - type: depends_on\n    from: orders-api\n    to: billing-api\n"))
		assert.Equal(t, []importErrorEntry{{0, "nodes[0].type", 7, "cannot change"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"nodes:\n  - id: orders-db\n    name: Orders DB\n    type: service\n"))
		assert.Equal(t, []importErrorEntry{{0, "edges[0].to", 5, "edge type stores_data_in does not allow application → application"}},
			editor.importFails(t, "version: 1\nenvironment: dev\nowner: platform\n"+
				"edges:\n  - {type: stores_data_in, from: orders-api, to: billing-api}\n"), "the target is stored, outside the push")
		assert.Equal(t, []importErrorEntry{
			{0, "environment", 2, "unknown environment"},
			{1, "owner", 9, "team does not exist"},
			{1, "nodes[0].type", 12, "unknown node type"},
			{1, "edges[0].type", 15, "unknown edge type"},
			{1, "edges[1].attributes.port", 21, "must be at most 65535"},
		}, editor.importFails(t, "version: 1\nenvironment: qa\nowner: platform\n"+ // lines 1-3
			"nodes:\n  - {id: qa-api, type: service, name: QA API}\n"+ // lines 4-5
			"---\n"+ // line 6
			"version: 1\nenvironment: dev\nowner: nobody\n"+ // lines 7-9
			"nodes:\n  - id: lambda-fn\n    type: lambda\n    name: Function\n"+ // lines 10-13
			"edges:\n  - type: talks_to\n    from: lambda-fn\n    to: orders-api\n"+ // lines 14-17
			"  - type: calls\n    from: lambda-fn\n    to: orders-api\n    attributes: {port: 70000}\n")) // lines 18-21
		assert.Equal(t, counts, modelCounts(t, owner))
	})

	t.Run("a dry run returns the same summary and writes nothing", func(t *testing.T) {
		body := "version: 1\nenvironment: prod\nowner: platform\n" +
			"nodes:\n  - {id: shop-api, type: service, name: Shop API}\n  - {id: shop-db, type: database, name: Shop DB}\n" +
			"edges:\n  - {type: stores_data_in, from: shop-api, to: shop-db}\n  - {type: depends_on, from: shop-api, to: shop-db}\n"
		counts := modelCounts(t, owner)
		dry := editor.importOK(t, "dry_run=true", body)
		assert.Equal(t, counts, modelCounts(t, owner))
		assert.Len(t, dry.Created, 4)
		applied := editor.importOK(t, "dry_run=false", body)
		assert.Equal(t, dry, applied)
		assert.Equal(t, counts[2]+4, modelCounts(t, owner)[2])
	})

	t.Run("prune is rejected and a viewer is forbidden", func(t *testing.T) {
		counts := modelCounts(t, owner)
		rec := editor.importYAML(t, "prune=true", importStream)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		var p problemBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/validation", p.Type)
		assert.Equal(t, []string{"query.prune"}, p.locations())
		assert.Equal(t, "not supported", p.Errors[0].Message)

		rec = viewer.importYAML(t, "", importStream)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/forbidden", p.Type)
		assert.Equal(t, counts, modelCounts(t, owner))
	})

	t.Run("anchors are accepted and an alias bomb is rejected", func(t *testing.T) {
		sum := editor.importOK(t, "", "version: 1\nenvironment: dev\nowner: platform\nnodes:\n"+
			"  - {id: anchor-api, type: service, name: Anchor API, attributes: &common {lifecycle: active}}\n"+
			"  - {id: alias-api, type: service, name: Alias API, attributes: *common}\n")
		assert.Equal(t, items("node", "dev/alias-api", "dev/anchor-api"), sum.Created)

		counts := modelCounts(t, owner)
		var b strings.Builder
		b.WriteString("version: 1\nenvironment: dev\nowner: platform\n" +
			"x0: &a0 [lol, lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
		for i := 1; i <= 12; i++ {
			p := fmt.Sprintf("*a%d", i-1)
			fmt.Fprintf(&b, "x%d: &a%d [%s%s]\n", i, i, strings.Repeat(p+", ", 9), p)
		}
		start := time.Now()
		assert.Equal(t, []importErrorEntry{{0, "", 1, "too many aliases"}}, editor.importFails(t, b.String()))
		assert.Less(t, time.Since(start), time.Second)
		assert.Equal(t, counts, modelCounts(t, owner))
	})

	t.Run("an empty stream changes nothing", func(t *testing.T) {
		counts := modelCounts(t, owner)
		sum := editor.importOK(t, "", "---\n# nothing yet\n")
		assert.Equal(t, model.ImportSummary{
			Created: []model.ImportItem{}, Updated: []model.ImportItem{}, Unchanged: 0, Deleted: []model.ImportItem{},
		}, sum)
		assert.Equal(t, counts, modelCounts(t, owner))
	})
}

// TestImportPerformance imports 500 nodes and 2,000 edges in one push ([SPEC-yaml-as-code-03]).
func TestImportPerformance(t *testing.T) {
	_, appDSN := startPostgres(t)
	app := newPool(t, appDSN)
	engine, realm, key := newEngine(t, app)
	editor := writer{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "admin"))}
	editor.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/teams", "", `{"id":"platform","name":"Platform"}`, nil)

	var b strings.Builder
	b.WriteString("version: 1\nenvironment: prod\nowner: platform\nnodes:\n")
	const nodes = 500
	for i := range nodes {
		fmt.Fprintf(&b, "  - id: app-%03d\n    type: service\n    name: App %d\n    tags: [load]\n"+
			"    attributes: {lifecycle: active, criticality: high}\n", i, i)
	}
	b.WriteString("edges:\n")
	for i := range nodes {
		for k := 1; k <= 4; k++ {
			fmt.Fprintf(&b, "  - {type: calls, from: app-%03d, to: app-%03d, attributes: {protocol: https, port: 443}}\n", i, (i+k)%nodes)
		}
	}

	start := time.Now()
	sum := editor.importOK(t, "", b.String())
	elapsed := time.Since(start)
	t.Logf("imported %d nodes and %d edges (%d bytes) in %s", nodes, nodes*4, b.Len(), elapsed)
	assert.Len(t, sum.Created, nodes*5)
	assert.Less(t, elapsed, 10*time.Second)

	start = time.Now()
	sum = editor.importOK(t, "", b.String())
	t.Logf("re-imported unchanged in %s", time.Since(start))
	assert.Equal(t, nodes*5, sum.Unchanged)
}

// TestImportMetrics checks the import counters after one successful and one failed import
// ([SPEC-operations-02]).
func TestImportMetrics(t *testing.T) {
	_, appDSN := startPostgres(t)
	app := newPool(t, appDSN)
	engine, realm, key, metrics := newEngineMetrics(t, app, io.Discard)
	admin := writer{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "admin"))}
	admin.expect(t, http.StatusCreated, http.MethodPost, "/api/v1/teams", "", `{"id":"platform","name":"Platform"}`, nil)

	admin.importOK(t, "", "version: 1\nenvironment: dev\nowner: platform\nnodes:\n  - {id: a-api, type: service, name: A}\n")
	admin.importFails(t, "version: 2\nenvironment: dev\nowner: platform\n")

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	assert.Contains(t, body, `arch_imports_total{dry_run="false",outcome="ok"} 1`)
	assert.Contains(t, body, `arch_imports_total{dry_run="false",outcome="invalid"} 1`)
	assert.Contains(t, body, `arch_import_duration_seconds_count{dry_run="false",outcome="ok"} 1`)
	assert.Contains(t, body, `arch_import_duration_seconds_count{dry_run="false",outcome="invalid"} 1`)
	assert.NotContains(t, body, "a-api")
}
