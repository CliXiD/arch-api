package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nn(id string, distance int) NeighbourhoodNode {
	return NeighbourhoodNode{ID: id, Kind: "application", Type: "service", Name: id, Owner: "core", Tags: []string{}, Distance: distance}
}

func TestBuildNeighbourhood(t *testing.T) {
	root := Node{Environment: "prod", ID: "x", Kind: "application", Type: "service", Name: "X", Owner: "core",
		Attributes: map[string]any{}, Tags: []string{}, Source: "yaml", Version: 1}
	calls := Edge{UID: "e1", Environment: "prod", Type: "calls", From: "x", To: "a", Attributes: map[string]any{"port": float64(443)}}
	tests := []struct {
		name     string
		up, down []impactNode
		edges    []Edge
		want     Neighbourhood
	}{
		{
			name: "nothing reached: empty arrays, not nil",
			want: Neighbourhood{Node: root, Nodes: []NeighbourhoodNode{}, Edges: []Edge{}, Paths: []NeighbourhoodPath{}},
		},
		{
			name:  "a node reached both ways keeps the smaller distance",
			up:    []impactNode{at("a", "core", 2)},
			down:  []impactNode{at("a", "core", 1)},
			edges: []Edge{calls},
			want: Neighbourhood{Node: root, Nodes: []NeighbourhoodNode{nn("a", 1)}, Edges: []Edge{calls},
				Paths: []NeighbourhoodPath{}},
		},
		{
			name: "the root reached on a cycle is not listed",
			up:   []impactNode{at("a", "core", 1), at("x", "core", 2)},
			down: []impactNode{at("x", "core", 2), at("a", "core", 1)},
			want: Neighbourhood{Node: root, Nodes: []NeighbourhoodNode{nn("a", 1)}, Edges: []Edge{}, Paths: []NeighbourhoodPath{}},
		},
		{
			name: "ordered by distance, then id",
			up:   []impactNode{at("b", "core", 1), at("z", "core", 1), at("c", "core", 3)},
			down: []impactNode{at("a", "core", 2), at("y", "core", 1)},
			want: Neighbourhood{Node: root, Nodes: []NeighbourhoodNode{nn("b", 1), nn("y", 1), nn("z", 1), nn("a", 2), nn("c", 3)},
				Edges: []Edge{}, Paths: []NeighbourhoodPath{}},
		},
		{
			name: "well-known attributes are kept",
			down: []impactNode{{node: ImpactNode{ID: "a", Kind: "infrastructure", Type: "database", Name: "A", Owner: "data", Tags: []string{"pci"},
				Lifecycle: ptr("active"), Criticality: ptr("high")}, distance: 1}},
			want: Neighbourhood{Node: root, Nodes: []NeighbourhoodNode{{ID: "a", Kind: "infrastructure", Type: "database", Name: "A", Owner: "data",
				Tags: []string{"pci"}, Distance: 1, Lifecycle: ptr("active"), Criticality: ptr("high")}}, Edges: []Edge{}, Paths: []NeighbourhoodPath{}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, buildNeighbourhood(root, tt.up, tt.down, tt.edges))
		})
	}
}

func TestBuildNeighbourhoodSerializesEmptyArrays(t *testing.T) {
	b, err := json.Marshal(buildNeighbourhood(Node{Tags: []string{}}, nil, nil, nil))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, []any{}, got["nodes"])
	assert.Equal(t, []any{}, got["edges"])
	assert.Equal(t, []any{}, got["paths"])
}

func TestNetworkPaths(t *testing.T) {
	call := func(uid, from, to string) Edge { return Edge{UID: uid, Type: "calls", From: from, To: to} }
	net := func(from, to string) routeEdge { return routeEdge{from: from, to: to, toKind: "network"} }
	to := func(from, to, kind string) routeEdge { return routeEdge{from: from, to: to, toKind: kind} }
	tests := []struct {
		name   string
		edges  []Edge
		routes []routeEdge
		want   []NeighbourhoodPath
	}{
		{
			name:  "direct chain to an external target (the sample graph)",
			edges: []Edge{call("e1", "payments-api", "core-banking")},
			routes: []routeEdge{
				net("payments-api", "vpc-prod"), net("vpc-prod", "landing-zone"), net("landing-zone", "direct-connect"),
				to("direct-connect", "core-banking", "external"),
			},
			want: []NeighbourhoodPath{{EdgeUID: "e1", Via: []string{"vpc-prod", "landing-zone", "direct-connect"}}},
		},
		{
			name:   "chain ending at the target's own network element",
			edges:  []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{net("payments-api", "vpc-a"), net("vpc-a", "tgw"), net("ledger", "tgw")},
			want:   []NeighbourhoodPath{{EdgeUID: "e1", Via: []string{"vpc-a", "tgw"}}},
		},
		{
			name:  "the shorter of two chains wins",
			edges: []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{
				net("payments-api", "a"), net("a", "b"), net("b", "c"), to("c", "ledger", "application"),
				net("payments-api", "z"), to("z", "ledger", "application"),
			},
			want: []NeighbourhoodPath{{EdgeUID: "e1", Via: []string{"z"}}},
		},
		{
			name:  "equally short chains: the lexicographically smaller id sequence wins",
			edges: []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{
				net("payments-api", "b"), net("payments-api", "a"), net("b", "x"), net("a", "y"),
				to("y", "ledger", "application"), to("x", "ledger", "application"), net("ledger", "x"),
			},
			want: []NeighbourhoodPath{{EdgeUID: "e1", Via: []string{"a", "y"}}},
		},
		{
			name:   "no chain: no entry",
			edges:  []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{net("payments-api", "vpc-a"), net("ledger", "vpc-b")},
			want:   []NeighbourhoodPath{},
		},
		{
			name:   "a routes_via cycle without a route to the target terminates",
			edges:  []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{net("payments-api", "a"), net("a", "b"), net("b", "c"), net("c", "a")},
			want:   []NeighbourhoodPath{},
		},
		{
			name:  "a chain through a non-network node is not used",
			edges: []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{
				net("payments-api", "a"), to("a", "other-app", "application"), net("other-app", "b"),
				to("b", "ledger", "application"),
			},
			want: []NeighbourhoodPath{},
		},
		{
			name:  "a network the target reaches only through its infrastructure does not count",
			edges: []Edge{call("e1", "payments-api", "ledger")},
			routes: []routeEdge{
				net("payments-api", "vpc-a"), to("ledger", "ledger-db", "infrastructure"), net("ledger-db", "vpc-a"),
			},
			want: []NeighbourhoodPath{},
		},
		{
			name:   "no calls edges: empty, not nil",
			edges:  []Edge{{UID: "e1", Type: "depends_on", From: "payments-api", To: "ledger"}, call("e2", "ledger", "payments-api")},
			routes: []routeEdge{net("payments-api", "vpc-a"), to("vpc-a", "ledger", "application")},
			want:   []NeighbourhoodPath{},
		},
		{
			name:   "a self-call gets no entry",
			edges:  []Edge{call("e1", "payments-api", "payments-api")},
			routes: []routeEdge{net("payments-api", "vpc-a"), to("vpc-a", "payments-api", "application")},
			want:   []NeighbourhoodPath{},
		},
		{
			name:  "two calls edges: entries in edge order",
			edges: []Edge{call("e1", "payments-api", "core-banking"), call("e2", "payments-api", "ledger")},
			routes: []routeEdge{
				net("payments-api", "vpc-prod"), to("vpc-prod", "core-banking", "external"), net("ledger", "vpc-prod"),
			},
			want: []NeighbourhoodPath{
				{EdgeUID: "e1", Via: []string{"vpc-prod"}},
				{EdgeUID: "e2", Via: []string{"vpc-prod"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, networkPaths("payments-api", tt.edges, tt.routes))
		})
	}
}
