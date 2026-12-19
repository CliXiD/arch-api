//go:build integration

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
)

// defaultFollowed is every built-in edge type an impact follows when edge_types is absent.
var defaultFollowed = []string{"calls", "depends_on", "routes_via", "runs_on", "stores_data_in"}

// impactOf GETs path, requires 200 and checks the response's invariants against the followed
// edge types ([SPEC-impact-analysis-01]).
func impactOf(t *testing.T, c client, path string, followed []string) model.Impact {
	t.Helper()
	var imp model.Impact
	c.json(t, path, &imp)
	checkImpact(t, imp, followed)
	return imp
}

// checkImpact asserts what holds for every impact: by_team counts both lists, every via is a
// path of edges listed in edges whose length is the distance, no edge of an unfollowed type, and
// the root never in a list.
func checkImpact(t *testing.T, imp model.Impact, followed []string) {
	t.Helper()
	byTeam := map[string]model.ImpactCount{}
	for _, e := range imp.Upstream {
		c := byTeam[e.Node.Owner]
		c.Upstream++
		byTeam[e.Node.Owner] = c
	}
	for _, e := range imp.Downstream {
		c := byTeam[e.Node.Owner]
		c.Downstream++
		byTeam[e.Node.Owner] = c
	}
	assert.Equal(t, byTeam, imp.ByTeam, "by_team counts upstream and downstream")

	edges := map[string]model.ImpactEdge{}
	for _, e := range imp.Edges {
		assert.Contains(t, followed, e.Type, "only followed edge types")
		edges[e.UID] = e
	}
	assert.Len(t, edges, len(imp.Edges), "each edge once")
	assert.True(t, slices.IsSortedFunc(imp.Edges, func(a, b model.ImpactEdge) int {
		return cmp.Compare(a.Type+"\x00"+a.From+"\x00"+a.To, b.Type+"\x00"+b.From+"\x00"+b.To)
	}), "edges ordered by (type, from, to)")

	for name, list := range map[string][]model.ImpactEntry{"upstream": imp.Upstream, "downstream": imp.Downstream} {
		assert.True(t, slices.IsSortedFunc(list, func(a, b model.ImpactEntry) int {
			if a.Distance != b.Distance {
				return a.Distance - b.Distance
			}
			return cmp.Compare(a.Node.ID, b.Node.ID)
		}), "%s ordered by (distance, id)", name)
		for _, entry := range list {
			assert.NotEqual(t, imp.Root.ID, entry.Node.ID, "the root is never in %s", name)
			require.Len(t, entry.Via, entry.Distance, "%s %s: via has one edge per step", name, entry.Node.ID)
			// Upstream paths run from the node to the root, downstream ones from the root to the node.
			at, end := entry.Node.ID, imp.Root.ID
			if name == "downstream" {
				at, end = imp.Root.ID, entry.Node.ID
			}
			for _, uid := range entry.Via {
				e, ok := edges[uid]
				require.True(t, ok, "%s %s: via uid is in edges", name, entry.Node.ID)
				assert.Equal(t, at, e.From, "%s %s: via is a path", name, entry.Node.ID)
				at = e.To
			}
			assert.Equal(t, end, at, "%s %s: via ends at the right node", name, entry.Node.ID)
		}
	}
}

type reachedNode struct {
	ID       string
	Distance int
}

func reachedNodes(entries []model.ImpactEntry) []reachedNode {
	out := []reachedNode{}
	for _, e := range entries {
		out = append(out, reachedNode{e.Node.ID, e.Distance})
	}
	return out
}

// impactGraph writes the criterion graph in prod as the owner and returns each edge's uid by
// "type:from>to". Some nodes carry valid well-known attributes, eks-prod none, and orders-team,
// cycle-a and cycle-b values outside the fixed ones (written in SQL, so no validation applies).
func impactGraph(ctx context.Context, t *testing.T, owner *pgxpool.Pool) map[string]string {
	t.Helper()
	_, err := owner.Exec(ctx, `
		INSERT INTO teams (id, name) VALUES ('orders', 'Orders'), ('shop', 'Shop'), ('platform', 'Platform');
		INSERT INTO nodes (environment, id, type, name, owner, source, attributes) VALUES
			('prod', 'web-shop', 'service', 'Web shop', 'shop', 'import', '{"lifecycle":"retired","criticality":"medium"}'),
			('prod', 'orders-api', 'service', 'Orders API', 'orders', 'import', '{"criticality":"high","role":"not-returned"}'),
			('prod', 'orders-db', 'database', 'Orders DB', 'orders', 'import', '{"lifecycle":"active","criticality":"critical"}'),
			('prod', 'eks-prod', 'k8s-cluster', 'EKS prod', 'platform', 'import', '{}'),
			('prod', 'orders-team', 'team', 'Orders team', 'orders', 'import', '{"lifecycle":"Retired","criticality":"urgent"}'),
			('prod', 'cycle-a', 'service', 'Cycle A', 'shop', 'import', '{"lifecycle":["retired"],"criticality":1}'),
			('prod', 'cycle-b', 'service', 'Cycle B', 'platform', 'import', '{"lifecycle":true,"criticality":"high"}'),
			('dev', 'orders-api', 'service', 'Orders API', 'orders', 'import', '{}');
		INSERT INTO edges (environment, type, from_id, to_id, source) VALUES
			('prod', 'calls', 'web-shop', 'orders-api', 'import'),
			('prod', 'stores_data_in', 'orders-api', 'orders-db', 'import'),
			('prod', 'runs_on', 'orders-api', 'eks-prod', 'import'),
			('prod', 'owned_by', 'orders-api', 'orders-team', 'import'),
			('prod', 'calls', 'cycle-a', 'cycle-b', 'import'),
			('prod', 'calls', 'cycle-b', 'cycle-a', 'import')`)
	require.NoError(t, err)
	rows, err := owner.Query(ctx, "SELECT type || ':' || from_id || '>' || to_id, uid::text FROM edges WHERE environment = 'prod'")
	require.NoError(t, err)
	uids := map[string]string{}
	for rows.Next() {
		var key, uid string
		require.NoError(t, rows.Scan(&key, &uid))
		uids[key] = uid
	}
	require.NoError(t, rows.Err())
	return uids
}

// TestImpact runs the impact query over HTTP as arch_app against a real PostgreSQL 16. Needs
// podman or docker: go test -tags integration -run TestImpact ./cmd/arch-api/
func TestImpact(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key, metrics := newEngineMetrics(t, newPool(t, dsn), io.Discard)
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}
	uid := impactGraph(ctx, t, owner)

	t.Run("metrics count each computation", func(t *testing.T) {
		before := impactCount(t, metrics, "up", "ok")
		rec := c.get(t, "/api/v1/impact/prod/orders-db?direction=up", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, before+1, impactCount(t, metrics, "up", "ok"))

		before = impactCount(t, metrics, "both", "error")
		rec = c.get(t, "/api/v1/impact/prod/no-such-node", nil)
		require.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, before+1, impactCount(t, metrics, "both", "error"))

		before = impactCount(t, metrics, "both", "error")
		rec = c.get(t, "/api/v1/impact/prod/orders-api?direction=sideways", nil)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		assert.Equal(t, before, impactCount(t, metrics, "both", "error"), "rejected before the computation")
	})

	t.Run("chain upstream of orders-db", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/prod/orders-db", defaultFollowed)
		assert.Equal(t, model.ImpactRoot{Environment: "prod", ID: "orders-db", Kind: "infrastructure", Type: "database",
			Name: "Orders DB", Owner: "orders", Tags: []string{}, Lifecycle: ptr("active"), Criticality: ptr("critical")}, imp.Root)
		require.Len(t, imp.Upstream, 2)
		assert.Equal(t, model.ImpactEntry{
			Node: model.ImpactNode{ID: "orders-api", Kind: "application", Type: "service", Name: "Orders API", Owner: "orders", Tags: []string{},
				Criticality: ptr("high")},
			Distance: 1, Via: []string{uid["stores_data_in:orders-api>orders-db"]},
		}, imp.Upstream[0])
		assert.Equal(t, model.ImpactEntry{
			Node: model.ImpactNode{ID: "web-shop", Kind: "application", Type: "service", Name: "Web shop", Owner: "shop", Tags: []string{},
				Lifecycle: ptr("retired"), Criticality: ptr("medium")},
			Distance: 2, Via: []string{uid["calls:web-shop>orders-api"], uid["stores_data_in:orders-api>orders-db"]},
		}, imp.Upstream[1])
		assert.Empty(t, imp.Downstream)
		assert.Equal(t, map[string]model.ImpactCount{"orders": {Upstream: 1}, "shop": {Upstream: 1}}, imp.ByTeam)
		assert.Equal(t, []model.ImpactEdge{
			{UID: uid["calls:web-shop>orders-api"], Type: "calls", From: "web-shop", To: "orders-api"},
			{UID: uid["stores_data_in:orders-api>orders-db"], Type: "stores_data_in", From: "orders-api", To: "orders-db"},
		}, imp.Edges)
	})

	t.Run("both sides of orders-api, owned_by never followed", func(t *testing.T) {
		rec := c.get(t, "/api/v1/impact/prod/orders-api", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), "orders-team")
		assert.NotContains(t, rec.Body.String(), "attributes")
		assert.NotContains(t, rec.Body.String(), "description")

		imp := impactOf(t, c, "/api/v1/impact/prod/orders-api", defaultFollowed)
		assert.Equal(t, []reachedNode{{"eks-prod", 1}, {"orders-db", 1}}, reachedNodes(imp.Downstream))
		assert.Equal(t, []reachedNode{{"web-shop", 1}}, reachedNodes(imp.Upstream))
		assert.Equal(t, []string{uid["runs_on:orders-api>eks-prod"]}, imp.Downstream[0].Via)
		assert.Equal(t, map[string]model.ImpactCount{"orders": {Downstream: 1}, "platform": {Downstream: 1}, "shop": {Upstream: 1}}, imp.ByTeam)
		assert.Len(t, imp.Edges, 3)
		assert.Nil(t, imp.Downstream[0].Node.Lifecycle, "eks-prod has none")
		assert.Nil(t, imp.Downstream[0].Node.Criticality, "eks-prod has none")
		assert.Equal(t, ptr("critical"), imp.Downstream[1].Node.Criticality)
		assert.Contains(t, rec.Body.String(), `"lifecycle":null`, "an unset value is present as null")
		assert.NotContains(t, rec.Body.String(), "not-returned", "no other attribute is returned")
	})

	t.Run("values outside the fixed ones are null", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/prod/cycle-a", defaultFollowed)
		assert.Nil(t, imp.Root.Lifecycle, "an array")
		assert.Nil(t, imp.Root.Criticality, "a number")
		require.Len(t, imp.Upstream, 1)
		assert.Nil(t, imp.Upstream[0].Node.Lifecycle, "a boolean")
		assert.Equal(t, ptr("high"), imp.Upstream[0].Node.Criticality)

		rec := c.get(t, "/api/v1/impact/prod/orders-team", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"root":{"environment":"prod","id":"orders-team","kind":"team","type":"team","name":"Orders team",
			"owner":"orders","tags":[],"lifecycle":null,"criticality":null},"upstream":[],"downstream":[],"edges":[],"by_team":{}}`,
			rec.Body.String(), "an undeclaring type with unknown strings")
		assert.NotContains(t, rec.Body.String(), "urgent")
	})

	t.Run("cycle", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/prod/cycle-a", defaultFollowed)
		assert.Equal(t, []reachedNode{{"cycle-b", 1}}, reachedNodes(imp.Upstream))
		assert.Equal(t, []reachedNode{{"cycle-b", 1}}, reachedNodes(imp.Downstream))
		assert.Equal(t, []string{uid["calls:cycle-b>cycle-a"]}, imp.Upstream[0].Via)
		assert.Equal(t, []string{uid["calls:cycle-a>cycle-b"]}, imp.Downstream[0].Via)
		assert.Len(t, imp.Edges, 2)
		assert.Equal(t, map[string]model.ImpactCount{"platform": {Upstream: 1, Downstream: 1}}, imp.ByTeam)
	})

	t.Run("owned_by in edge_types is ignored", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/prod/orders-api?edge_types=calls,owned_by", []string{"calls"})
		assert.Equal(t, []reachedNode{{"web-shop", 1}}, reachedNodes(imp.Upstream))
		assert.Empty(t, imp.Downstream)

		imp = impactOf(t, c, "/api/v1/impact/prod/orders-team", defaultFollowed)
		assert.Empty(t, imp.Upstream, "the owned_by edge into the team is not followed")
		assert.Empty(t, imp.Downstream)
		assert.Empty(t, imp.Edges)
		assert.Empty(t, imp.ByTeam)

		rec := c.get(t, "/api/v1/impact/prod/orders-api?edge_types=owned_by", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"root":{"environment":"prod","id":"orders-api","kind":"application","type":"service","name":"Orders API",
			"owner":"orders","tags":[],"lifecycle":null,"criticality":"high"},"upstream":[],"downstream":[],"edges":[],"by_team":{}}`, rec.Body.String())
	})

	t.Run("filters", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/prod/orders-db?max_depth=1", defaultFollowed)
		assert.Equal(t, []reachedNode{{"orders-api", 1}}, reachedNodes(imp.Upstream))
		assert.Len(t, imp.Edges, 1)

		imp = impactOf(t, c, "/api/v1/impact/prod/orders-db?max_depth=2", defaultFollowed)
		assert.Equal(t, []reachedNode{{"orders-api", 1}, {"web-shop", 2}}, reachedNodes(imp.Upstream))

		imp = impactOf(t, c, "/api/v1/impact/prod/orders-api?edge_types=calls", []string{"calls"})
		assert.Equal(t, []reachedNode{{"web-shop", 1}}, reachedNodes(imp.Upstream))
		assert.Empty(t, imp.Downstream)

		imp = impactOf(t, c, "/api/v1/impact/prod/orders-api?direction=up", defaultFollowed)
		assert.Equal(t, []reachedNode{{"web-shop", 1}}, reachedNodes(imp.Upstream))
		assert.Empty(t, imp.Downstream)
		assert.Equal(t, map[string]model.ImpactCount{"shop": {Upstream: 1}}, imp.ByTeam)
		assert.Len(t, imp.Edges, 1)

		imp = impactOf(t, c, "/api/v1/impact/prod/orders-api?direction=down", defaultFollowed)
		assert.Empty(t, imp.Upstream)
		assert.Equal(t, []reachedNode{{"eks-prod", 1}, {"orders-db", 1}}, reachedNodes(imp.Downstream))
		assert.Len(t, imp.Edges, 2)

		rec := c.get(t, "/api/v1/impact/prod/orders-api?direction=up", nil)
		assert.Contains(t, rec.Body.String(), `"downstream":[]`, "both keys are always present")
	})

	t.Run("environments do not mix", func(t *testing.T) {
		imp := impactOf(t, c, "/api/v1/impact/dev/orders-api", defaultFollowed)
		assert.Equal(t, "dev", imp.Root.Environment)
		assert.Empty(t, imp.Upstream)
		assert.Empty(t, imp.Downstream)
	})

	t.Run("errors", func(t *testing.T) {
		for _, path := range []string{"/api/v1/impact/prod/no-such-node", "/api/v1/impact/no-such-env/orders-api"} {
			rec := c.get(t, path, nil)
			require.Equal(t, http.StatusNotFound, rec.Code, path)
			var p problemBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/not-found", p.Type)
			assert.Equal(t, "node not found", p.Detail)
			assert.NotContains(t, rec.Body.String(), "no-such")
			assert.NotContains(t, rec.Body.String(), "orders-api")
		}
		for path, location := range map[string]string{
			"/api/v1/impact/prod/orders-api?direction=sideways": "query.direction",
			"/api/v1/impact/prod/orders-api?max_depth=11":       "query.max_depth",
			"/api/v1/impact/prod/orders-api?max_depth=0":        "query.max_depth",
			"/api/v1/impact/prod/orders-api?edge_types=nope":    "query.edge_types",
		} {
			rec := c.get(t, path, nil)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, path)
			var p problemBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/validation", p.Type, path)
			assert.Equal(t, []string{location}, p.locations(), path)
			assert.NotContains(t, rec.Body.String(), "sideways", path)
			assert.NotContains(t, rec.Body.String(), "nope", path)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/impact/prod/orders-api", nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

// TestImpactPerformance runs an unlimited impact over a generated graph of 2,000 nodes and 10,000
// distinct edges with cycles, through the API as arch_app ([NFR-005]: under 2 s).
func TestImpactPerformance(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}

	types := performanceGraph(ctx, t, owner)

	path := "/api/v1/impact/uat/node-0"
	c.get(t, path, nil) // warms the pool's connection
	start := time.Now()
	rec := c.get(t, path, nil)
	elapsed := time.Since(start)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Less(t, elapsed, 2*time.Second, "[NFR-005]")

	var imp model.Impact
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &imp))
	checkImpact(t, imp, types)
	t.Logf("GET %s (2,000 nodes, 10,000 edges): %s, %d upstream, %d downstream, %d edges, %d bytes",
		path, elapsed, len(imp.Upstream), len(imp.Downstream), len(imp.Edges), rec.Body.Len())
	assert.Greater(t, len(imp.Upstream), 1000, "a large upstream set")
	assert.Greater(t, len(imp.Downstream), 1000, "a large downstream set")
	up := map[string]bool{}
	for _, e := range imp.Upstream {
		up[e.Node.ID] = true
	}
	assert.True(t, slices.ContainsFunc(imp.Downstream, func(e model.ImpactEntry) bool { return up[e.Node.ID] }),
		"the graph has cycles through the root")
}

// performanceGraph writes, as the owner, 2,000 nodes (node-0 to node-1999, owned by team-0 to
// team-2) and 10,000 distinct calls and depends_on edges with cycles in uat, and returns the edge
// types used.
func performanceGraph(ctx context.Context, t *testing.T, owner *pgxpool.Pool) []string {
	t.Helper()
	const nodeCount, edgeCount = 2000, 10000
	_, err := owner.Exec(ctx, "INSERT INTO teams (id, name) VALUES ('team-0', 'Team 0'), ('team-1', 'Team 1'), ('team-2', 'Team 2')")
	require.NoError(t, err)
	nodes := make([][]any, 0, nodeCount)
	for i := range nodeCount {
		nodes = append(nodes, []any{"uat", fmt.Sprintf("node-%d", i), "service", fmt.Sprintf("Node %d", i), fmt.Sprintf("team-%d", i%3), "import"})
	}
	n, err := owner.CopyFrom(ctx, pgx.Identifier{"nodes"}, []string{"environment", "id", "type", "name", "owner", "source"}, pgx.CopyFromRows(nodes))
	require.NoError(t, err)
	require.EqualValues(t, nodeCount, n)

	rng := rand.New(rand.NewPCG(2026, 12)) //nolint:gosec // a fixed seed keeps the graph deterministic
	types := []string{"calls", "depends_on"}
	seen := map[[3]string]bool{}
	edges := make([][]any, 0, edgeCount)
	for len(edges) < edgeCount {
		from, to := rng.IntN(nodeCount), rng.IntN(nodeCount)
		key := [3]string{types[rng.IntN(len(types))], fmt.Sprintf("node-%d", from), fmt.Sprintf("node-%d", to)}
		if from == to || seen[key] {
			continue
		}
		seen[key] = true
		edges = append(edges, []any{"uat", key[0], key[1], key[2], "import"})
	}
	n, err = owner.CopyFrom(ctx, pgx.Identifier{"edges"}, []string{"environment", "type", "from_id", "to_id", "source"}, pgx.CopyFromRows(edges))
	require.NoError(t, err)
	require.EqualValues(t, edgeCount, n)
	_, err = owner.Exec(ctx, "ANALYZE nodes; ANALYZE edges")
	require.NoError(t, err)
	return types
}

func ptr(s string) *string { return &s }
