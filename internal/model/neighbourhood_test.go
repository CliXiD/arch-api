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
