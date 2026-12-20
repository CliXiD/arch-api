//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
)

// neighbourhoodGraph writes the neighbourhood fixture around app in prod as the owner:
//
//	forward:  app -calls-> dep -stores_data_in-> store; caller -calls-> dep (a caller of a dependency)
//	          app -runs_on-> cluster -depends_on-> batch -calls-> app (a cycle) and batch -depends_on-> queue
//	          app -owned_by-> team-node
//	backward: origin -calls-> client -calls-> front -calls-> app and front -calls-> client (a cycle)
func neighbourhoodGraph(ctx context.Context, t *testing.T, owner *pgxpool.Pool) {
	t.Helper()
	_, err := owner.Exec(ctx, `
		INSERT INTO teams (id, name) VALUES ('orders', 'Orders'), ('shop', 'Shop'), ('platform', 'Platform');
		INSERT INTO nodes (environment, id, type, name, owner, source, attributes) VALUES
			('prod', 'app', 'service', 'App', 'orders', 'import', '{"criticality":"high","role":"not-returned"}'),
			('prod', 'dep', 'service', 'Dependency', 'platform', 'import', '{"lifecycle":"active"}'),
			('prod', 'caller', 'service', 'Caller', 'shop', 'import', '{}'),
			('prod', 'store', 'database', 'Store', 'platform', 'import', '{}'),
			('prod', 'cluster', 'k8s-cluster', 'Cluster', 'platform', 'import', '{}'),
			('prod', 'batch', 'service', 'Batch', 'orders', 'import', '{}'),
			('prod', 'queue', 'service', 'Queue', 'orders', 'import', '{}'),
			('prod', 'team-node', 'team', 'Orders team', 'orders', 'import', '{}'),
			('prod', 'front', 'service', 'Front', 'shop', 'import', '{}'),
			('prod', 'client', 'service', 'Client', 'shop', 'import', '{}'),
			('prod', 'origin', 'service', 'Origin', 'shop', 'import', '{}'),
			('dev', 'app', 'service', 'App', 'orders', 'import', '{}');
		INSERT INTO edges (environment, type, from_id, to_id, source, attributes) VALUES
			('prod', 'calls', 'app', 'dep', 'import', '{"port":443}'),
			('prod', 'calls', 'caller', 'dep', 'import', '{}'),
			('prod', 'stores_data_in', 'dep', 'store', 'import', '{}'),
			('prod', 'runs_on', 'app', 'cluster', 'import', '{}'),
			('prod', 'depends_on', 'cluster', 'batch', 'import', '{}'),
			('prod', 'calls', 'batch', 'app', 'import', '{}'),
			('prod', 'depends_on', 'batch', 'queue', 'import', '{}'),
			('prod', 'owned_by', 'app', 'team-node', 'import', '{}'),
			('prod', 'calls', 'front', 'app', 'import', '{}'),
			('prod', 'calls', 'client', 'front', 'import', '{}'),
			('prod', 'calls', 'front', 'client', 'import', '{}'),
			('prod', 'calls', 'origin', 'client', 'import', '{}')`)
	require.NoError(t, err)
}

func edgeKeys(edges []model.Edge) []string {
	out := []string{}
	for _, e := range edges {
		out = append(out, e.Type+":"+e.From+">"+e.To)
	}
	return out
}

// TestNeighbourhood runs the neighbourhood query over HTTP as arch_app against a real PostgreSQL
// 16. Needs podman or docker: go test -tags integration -run TestNeighbourhood ./cmd/arch-api/
func TestNeighbourhood(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}
	neighbourhoodGraph(ctx, t, owner)

	depth1 := []reachedNode{{"batch", 1}, {"cluster", 1}, {"dep", 1}, {"front", 1}, {"team-node", 1}}
	depth2 := append(append([]reachedNode{}, depth1...), reachedNode{"client", 2}, reachedNode{"store", 2})
	depth3 := append(append([]reachedNode{}, depth2...), reachedNode{"origin", 3}, reachedNode{"queue", 3})
	tests := []struct {
		name  string
		path  string
		nodes []reachedNode
		edges []string
	}{
		{"depth absent is 1", "/api/v1/nodes/prod/app/neighbourhood", depth1, []string{
			"calls:app>dep", "calls:batch>app", "calls:front>app", "depends_on:cluster>batch", "owned_by:app>team-node", "runs_on:app>cluster",
		}},
		{"depth 1", "/api/v1/nodes/prod/app/neighbourhood?depth=1", depth1, []string{
			"calls:app>dep", "calls:batch>app", "calls:front>app", "depends_on:cluster>batch", "owned_by:app>team-node", "runs_on:app>cluster",
		}},
		{"depth 2", "/api/v1/nodes/prod/app/neighbourhood?depth=2", depth2, []string{
			"calls:app>dep", "calls:batch>app", "calls:client>front", "calls:front>app", "calls:front>client",
			"depends_on:cluster>batch", "owned_by:app>team-node", "runs_on:app>cluster", "stores_data_in:dep>store",
		}},
		{"depth 3", "/api/v1/nodes/prod/app/neighbourhood?depth=3", depth3, []string{
			"calls:app>dep", "calls:batch>app", "calls:client>front", "calls:front>app", "calls:front>client", "calls:origin>client",
			"depends_on:batch>queue", "depends_on:cluster>batch", "owned_by:app>team-node", "runs_on:app>cluster", "stores_data_in:dep>store",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var nb model.Neighbourhood
			c.json(t, tt.path, &nb)
			assert.Equal(t, "app", nb.Node.ID)
			assert.Equal(t, map[string]any{"criticality": "high", "role": "not-returned"}, nb.Node.Attributes, "the node is the full Node")

			got := []reachedNode{}
			for _, n := range nb.Nodes {
				got = append(got, reachedNode{n.ID, n.Distance})
				assert.NotEqual(t, "caller", n.ID, "a caller of a dependency is not reached one way")
			}
			assert.Equal(t, tt.nodes, got, "each node once at its shortest distance, the root never, ordered by (distance, id)")
			assert.Equal(t, tt.edges, edgeKeys(nb.Edges), "every edge among the root and the nodes, ordered by (type, from, to)")
			for _, e := range nb.Edges {
				if e.From == "app" && e.To == "dep" {
					assert.Equal(t, map[string]any{"port": float64(443)}, e.Attributes, "edges carry their attributes")
				}
				assert.Equal(t, "prod", e.Environment)
			}
			assert.Empty(t, nb.Paths)
		})
	}

	t.Run("shape", func(t *testing.T) {
		rec := c.get(t, "/api/v1/nodes/prod/app/neighbourhood", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"paths":[]`)
		var nb model.Neighbourhood
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &nb))
		assert.Equal(t, model.NeighbourhoodNode{ID: "dep", Kind: "application", Type: "service", Name: "Dependency", Owner: "platform",
			Tags: []string{}, Distance: 1, Lifecycle: ptr("active")}, nb.Nodes[2])
		assert.Equal(t, model.NeighbourhoodNode{ID: "team-node", Kind: "team", Type: "team", Name: "Orders team", Owner: "orders",
			Tags: []string{}, Distance: 1}, nb.Nodes[4], "the owned_by neighbour is included")
	})

	t.Run("no links", func(t *testing.T) {
		rec := c.get(t, "/api/v1/nodes/dev/app/neighbourhood?depth=3", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, []any{}, body["nodes"])
		assert.Equal(t, []any{}, body["edges"])
		assert.Equal(t, []any{}, body["paths"])
	})

	t.Run("errors", func(t *testing.T) {
		rec := c.get(t, "/api/v1/nodes/prod/no-such-node/neighbourhood", nil)
		require.Equal(t, http.StatusNotFound, rec.Code)
		var p problemBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/not-found", p.Type)
		assert.Equal(t, "node not found", p.Detail)
		assert.NotContains(t, rec.Body.String(), "no-such")

		for path, location := range map[string]string{
			"/api/v1/nodes/no-such-env/app/neighbourhood":   "path.environment",
			"/api/v1/nodes/prod/app/neighbourhood?depth=4":  "query.depth",
			"/api/v1/nodes/prod/app/neighbourhood?depth=0":  "query.depth",
			"/api/v1/nodes/prod/app/neighbourhood?depth=x1": "query.depth",
		} {
			rec := c.get(t, path, nil)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, path)
			var p problemBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/validation", p.Type, path)
			assert.Equal(t, []string{location}, p.locations(), path)
			assert.NotContains(t, rec.Body.String(), "no-such", path)
			assert.NotContains(t, rec.Body.String(), "x1", path)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/nodes/prod/app/neighbourhood", nil)
		rec = httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	// Runs last: it adds network nodes and routes_via edges to the fixture.
	t.Run("network paths", func(t *testing.T) {
		_, err := owner.Exec(ctx, `
			INSERT INTO nodes (environment, id, type, name, owner, source, attributes) VALUES
				('prod', 'vpc-a', 'vpc', 'VPC A', 'platform', 'import', '{}'),
				('prod', 'tgw', 'transit-gateway', 'TGW', 'platform', 'import', '{}');
			INSERT INTO edges (environment, type, from_id, to_id, source, attributes) VALUES
				('prod', 'routes_via', 'app', 'vpc-a', 'import', '{}'),
				('prod', 'routes_via', 'vpc-a', 'tgw', 'import', '{}'),
				('prod', 'routes_via', 'dep', 'tgw', 'import', '{}')`)
		require.NoError(t, err)

		var nb model.Neighbourhood
		c.json(t, "/api/v1/nodes/prod/app/neighbourhood", &nb)
		var uid string
		for _, e := range nb.Edges {
			if e.Type == "calls" && e.From == "app" && e.To == "dep" {
				uid = e.UID
			}
		}
		assert.Equal(t, []model.NeighbourhoodPath{{EdgeUID: uid, Via: []string{"vpc-a", "tgw"}}}, nb.Paths,
			"the calls edge's chain ends at the target's own network element")

		c.json(t, "/api/v1/nodes/prod/dep/neighbourhood", &nb)
		assert.Equal(t, []model.NeighbourhoodPath{}, nb.Paths, "a node without outgoing calls has no paths")
	})
}

// TestNeighbourhoodSamplePaths checks the network path of the sample graph (seed --sample) over
// HTTP as arch_app ([SPEC-app-focus-view-02]).
func TestNeighbourhoodSamplePaths(t *testing.T) {
	ctx := context.Background()
	_, dsn := startPostgres(t)
	pool := newPool(t, dsn)
	require.NoError(t, model.SeedSample(ctx, pool))
	engine, realm, key := newEngine(t, pool)
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}

	var nb model.Neighbourhood
	c.json(t, "/api/v1/nodes/prod/payments-api/neighbourhood", &nb)
	var uid string
	for _, e := range nb.Edges {
		if e.Type == "calls" && e.From == "payments-api" && e.To == "core-banking" {
			uid = e.UID
		}
	}
	require.NotEmpty(t, uid)
	assert.Equal(t, []model.NeighbourhoodPath{{EdgeUID: uid, Via: []string{"vpc-prod", "landing-zone", "direct-connect"}}}, nb.Paths)

	c.json(t, "/api/v1/nodes/prod/core-banking/neighbourhood", &nb)
	assert.Equal(t, []model.NeighbourhoodPath{}, nb.Paths)
}

// TestNeighbourhoodPerformance runs a depth-3 neighbourhood over the generated graph of 2,000
// nodes and 10,000 edges with cycles, through the API as arch_app (spec 006: under 1 s).
func TestNeighbourhoodPerformance(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}

	performanceGraph(ctx, t, owner)

	path := "/api/v1/nodes/uat/node-0/neighbourhood?depth=3"
	c.get(t, path, nil) // warms the pool's connection
	start := time.Now()
	rec := c.get(t, path, nil)
	elapsed := time.Since(start)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Less(t, elapsed, time.Second, "[NFR-005], spec 006")

	var nb model.Neighbourhood
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &nb))
	t.Logf("GET %s (2,000 nodes, 10,000 edges): %s, %d nodes, %d edges, %d bytes",
		path, elapsed, len(nb.Nodes), len(nb.Edges), rec.Body.Len())
	assert.NotEmpty(t, nb.Nodes)
	for _, n := range nb.Nodes {
		assert.NotEqual(t, "node-0", n.ID, "the root is never listed")
	}
}
