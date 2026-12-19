package model

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CliXiD/arch-api/internal/db/dbq"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFollowedEdgeTypes(t *testing.T) {
	known := []string{"calls", "depends_on", "owned_by", "routes_via", "runs_on", "stores_data_in"}
	tests := []struct {
		name      string
		requested []string
		want      []string
		wantErr   bool
	}{
		{"default is every type but owned_by", nil, []string{"calls", "depends_on", "routes_via", "runs_on", "stores_data_in"}, false},
		{"explicit list, sorted", []string{"runs_on", "calls"}, []string{"calls", "runs_on"}, false},
		{"owned_by is accepted and ignored", []string{"calls", "owned_by"}, []string{"calls"}, false},
		{"only owned_by follows nothing", []string{"owned_by"}, []string{}, false},
		{"duplicates once", []string{"calls", "calls"}, []string{"calls"}, false},
		{"unknown type", []string{"calls", "nope"}, nil, true},
		{"empty id", []string{"calls", ""}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := followedEdgeTypes(known, tt.requested)
			if tt.wantErr {
				var v *ValidationError
				require.ErrorAs(t, err, &v)
				assert.Equal(t, &ValidationError{Location: "query.edge_types", Message: "unknown edge type"}, v)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func gn(id, owner string) ImpactNode {
	return ImpactNode{ID: id, Kind: "application", Type: "service", Name: id, Owner: owner, Tags: []string{}}
}

func ptr(s string) *string { return &s }

func at(id, owner string, distance int) impactNode {
	return impactNode{node: gn(id, owner), distance: distance}
}

func edge(uid, typ, from, to string) ImpactEdge {
	return ImpactEdge{UID: uid, Type: typ, From: from, To: to}
}

func TestBuildImpact(t *testing.T) {
	root := ImpactRoot{Environment: "prod", ID: "x", Kind: "application", Type: "service", Name: "X", Owner: "core", Tags: []string{}}
	tests := []struct {
		name     string
		up, down []impactNode
		edges    []ImpactEdge
		want     Impact
	}{
		{
			name: "nothing reached",
			want: Impact{Root: root, Upstream: []ImpactEntry{}, Downstream: []ImpactEntry{}, Edges: []ImpactEdge{}, ByTeam: map[string]ImpactCount{}},
		},
		{
			// u2 -calls-> u1 -calls-> x -stores_data_in-> d1 -runs_on-> d2
			name: "chain: upstream via reads to the root, downstream via from the root",
			up:   []impactNode{at("u1", "shop", 1), at("u2", "shop", 2)},
			down: []impactNode{at("d1", "core", 1), at("d2", "infra", 2)},
			edges: []ImpactEdge{
				edge("e1", "calls", "u1", "x"), edge("e2", "calls", "u2", "u1"),
				edge("e4", "runs_on", "d1", "d2"), edge("e3", "stores_data_in", "x", "d1"),
			},
			want: Impact{
				Root: root,
				Upstream: []ImpactEntry{
					{Node: gn("u1", "shop"), Distance: 1, Via: []string{"e1"}},
					{Node: gn("u2", "shop"), Distance: 2, Via: []string{"e2", "e1"}},
				},
				Downstream: []ImpactEntry{
					{Node: gn("d1", "core"), Distance: 1, Via: []string{"e3"}},
					{Node: gn("d2", "infra"), Distance: 2, Via: []string{"e3", "e4"}},
				},
				Edges: []ImpactEdge{
					edge("e1", "calls", "u1", "x"), edge("e2", "calls", "u2", "u1"),
					edge("e4", "runs_on", "d1", "d2"), edge("e3", "stores_data_in", "x", "d1"),
				},
				ByTeam: map[string]ImpactCount{"shop": {Upstream: 2}, "core": {Downstream: 1}, "infra": {Downstream: 1}},
			},
		},
		{
			// u3 reaches x through a or b (both at distance 1), by calls or depends_on.
			name: "upstream ties: smallest neighbour id, then edge type",
			up:   []impactNode{at("a", "t", 1), at("b", "t", 1), at("u3", "t", 2)},
			edges: []ImpactEdge{
				edge("ax", "calls", "a", "x"), edge("bx", "calls", "b", "x"),
				edge("u3a-calls", "calls", "u3", "a"), edge("u3b", "calls", "u3", "b"), edge("u3a-dep", "depends_on", "u3", "a"),
			},
			want: Impact{
				Root: root,
				Upstream: []ImpactEntry{
					{Node: gn("a", "t"), Distance: 1, Via: []string{"ax"}},
					{Node: gn("b", "t"), Distance: 1, Via: []string{"bx"}},
					{Node: gn("u3", "t"), Distance: 2, Via: []string{"u3a-calls", "ax"}},
				},
				Downstream: []ImpactEntry{},
				Edges: []ImpactEdge{
					edge("ax", "calls", "a", "x"), edge("bx", "calls", "b", "x"),
					edge("u3a-calls", "calls", "u3", "a"), edge("u3b", "calls", "u3", "b"), edge("u3a-dep", "depends_on", "u3", "a"),
				},
				ByTeam: map[string]ImpactCount{"t": {Upstream: 3}},
			},
		},
		{
			// x reaches d3 through a or b (both at distance 1).
			name: "downstream ties: smallest neighbour id, then edge type",
			down: []impactNode{at("a", "t", 1), at("b", "t", 1), at("d3", "t", 2)},
			edges: []ImpactEdge{
				edge("bd3", "calls", "b", "d3"), edge("xa", "calls", "x", "a"), edge("xb", "calls", "x", "b"),
				edge("ad3-dep", "depends_on", "a", "d3"), edge("ad3-runs", "runs_on", "a", "d3"),
			},
			want: Impact{
				Root:     root,
				Upstream: []ImpactEntry{},
				Downstream: []ImpactEntry{
					{Node: gn("a", "t"), Distance: 1, Via: []string{"xa"}},
					{Node: gn("b", "t"), Distance: 1, Via: []string{"xb"}},
					{Node: gn("d3", "t"), Distance: 2, Via: []string{"xa", "ad3-dep"}},
				},
				Edges: []ImpactEdge{
					edge("bd3", "calls", "b", "d3"), edge("xa", "calls", "x", "a"), edge("xb", "calls", "x", "b"),
					edge("ad3-dep", "depends_on", "a", "d3"), edge("ad3-runs", "runs_on", "a", "d3"),
				},
				ByTeam: map[string]ImpactCount{"t": {Downstream: 3}},
			},
		},
		{
			// x -calls-> c -calls-> x: c is on both sides, each edge listed once.
			name: "cycle: a node on both sides",
			up:   []impactNode{at("c", "t", 1)},
			down: []impactNode{at("c", "t", 1)},
			edges: []ImpactEdge{
				edge("cx", "calls", "c", "x"), edge("xc", "calls", "x", "c"),
			},
			want: Impact{
				Root:       root,
				Upstream:   []ImpactEntry{{Node: gn("c", "t"), Distance: 1, Via: []string{"cx"}}},
				Downstream: []ImpactEntry{{Node: gn("c", "t"), Distance: 1, Via: []string{"xc"}}},
				Edges:      []ImpactEdge{edge("cx", "calls", "c", "x"), edge("xc", "calls", "x", "c")},
				ByTeam:     map[string]ImpactCount{"t": {Upstream: 1, Downstream: 1}},
			},
		},
		{
			// u -calls-> x -calls-> d, plus u -calls-> d which joins the two sides.
			name: "edges keep only those within one side",
			up:   []impactNode{at("u", "t", 1)},
			down: []impactNode{at("d", "t", 1)},
			edges: []ImpactEdge{
				edge("ud", "calls", "u", "d"), edge("ux", "calls", "u", "x"), edge("xd", "calls", "x", "d"),
			},
			want: Impact{
				Root:       root,
				Upstream:   []ImpactEntry{{Node: gn("u", "t"), Distance: 1, Via: []string{"ux"}}},
				Downstream: []ImpactEntry{{Node: gn("d", "t"), Distance: 1, Via: []string{"xd"}}},
				Edges:      []ImpactEdge{edge("ux", "calls", "u", "x"), edge("xd", "calls", "x", "d")},
				ByTeam:     map[string]ImpactCount{"t": {Upstream: 1, Downstream: 1}},
			},
		},
		{
			// The well-known attributes pass through on the root and on every entry.
			name: "lifecycle and criticality pass through",
			up: []impactNode{{node: func() ImpactNode {
				n := gn("u", "t")
				n.Lifecycle, n.Criticality = ptr("retired"), ptr("high")
				return n
			}(), distance: 1}},
			down: []impactNode{at("d", "t", 1)},
			edges: []ImpactEdge{
				edge("ux", "calls", "u", "x"), edge("xd", "calls", "x", "d"),
			},
			want: Impact{
				Root: root,
				Upstream: []ImpactEntry{{Node: func() ImpactNode {
					n := gn("u", "t")
					n.Lifecycle, n.Criticality = ptr("retired"), ptr("high")
					return n
				}(), Distance: 1, Via: []string{"ux"}}},
				Downstream: []ImpactEntry{{Node: gn("d", "t"), Distance: 1, Via: []string{"xd"}}},
				Edges:      []ImpactEdge{edge("ux", "calls", "u", "x"), edge("xd", "calls", "x", "d")},
				ByTeam:     map[string]ImpactCount{"t": {Upstream: 1, Downstream: 1}},
			},
		},
		{
			// A self-loop on the root is within no side when nothing else is reached.
			name: "edges are empty when no node is reached",
			edges: []ImpactEdge{
				edge("xx", "calls", "x", "x"),
			},
			want: Impact{Root: root, Upstream: []ImpactEntry{}, Downstream: []ImpactEntry{}, Edges: []ImpactEdge{}, ByTeam: map[string]ImpactCount{}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, buildImpact(root, tt.up, tt.down, tt.edges))
		})
	}
}

func TestWellKnownValue(t *testing.T) {
	tests := []struct {
		name string
		attr string
		raw  any
		want *string
	}{
		{"missing", "criticality", nil, nil},
		{"fixed criticality", "criticality", "high", ptr("high")},
		{"fixed lifecycle", "lifecycle", "retired", ptr("retired")},
		{"unknown string", "criticality", "urgent", nil},
		{"value of the other attribute", "lifecycle", "critical", nil},
		{"case variant", "criticality", "High", nil},
		// ->> renders non-string JSON values as their text.
		{"number as text", "criticality", "5", nil},
		{"boolean as text", "lifecycle", "true", nil},
		{"array as text", "criticality", `["high"]`, nil},
		{"string quoted as JSON", "criticality", `"high"`, nil},
		{"not a string", "criticality", int64(1), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, wellKnownValue(tt.attr, tt.raw))
		})
	}
}

func TestReachedWellKnown(t *testing.T) {
	rows := []dbq.ImpactDownstreamRow{
		{ID: "a", Kind: "application", Type: "service", Name: "a", Owner: "t", Distance: 1, Lifecycle: "active", Criticality: "critical"},
		{ID: "b", Kind: "application", Type: "service", Name: "b", Owner: "t", Distance: 1},
		{ID: "c", Kind: "team", Type: "team", Name: "c", Owner: "t", Distance: 2, Lifecycle: "gone", Criticality: "urgent"},
	}
	got := reached(rows)
	require.Len(t, got, 3)
	assert.Equal(t, ImpactNode{ID: "a", Kind: "application", Type: "service", Name: "a", Owner: "t", Tags: []string{},
		Lifecycle: ptr("active"), Criticality: ptr("critical")}, got[0].node)
	assert.Nil(t, got[1].node.Lifecycle)
	assert.Nil(t, got[1].node.Criticality)
	assert.Nil(t, got[2].node.Lifecycle)
	assert.Nil(t, got[2].node.Criticality)
	assert.Equal(t, 2, got[2].distance)
}

// The documented enums of the response match the fixed values the service returns.
func TestImpactWellKnownEnums(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[ImpactRoot](), reflect.TypeFor[ImpactNode]()} {
		for field, values := range map[string][]string{"Lifecycle": Lifecycles, "Criticality": Criticalities} {
			f, ok := typ.FieldByName(field)
			require.True(t, ok, typ.Name()+"."+field)
			assert.Equal(t, strings.Join(values, ","), f.Tag.Get("enum"), typ.Name()+"."+field)
		}
	}
}

// failingDB is a dbq.DBTX whose every query fails.
type failingDB struct{}

var errDB = errors.New("db down")

func (failingDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errDB
}
func (failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, errDB }
func (failingDB) QueryRow(context.Context, string, ...any) pgx.Row        { return failingRow{} }

type failingRow struct{}

func (failingRow) Scan(...any) error { return errDB }

type observation struct {
	direction string
	failed    bool
}

type fakeObserver struct{ got []observation }

func (f *fakeObserver) ObserveImpact(direction string, failed bool, _ time.Duration) {
	f.got = append(f.got, observation{direction, failed})
}

func TestComputeImpactObservesFailure(t *testing.T) {
	tests := []struct {
		direction string
		want      string
	}{
		{"up", "up"},
		{"down", "down"},
		{"both", "both"},
		{"", "both"},
	}
	for _, tt := range tests {
		t.Run("direction "+tt.want+" from "+tt.direction, func(t *testing.T) {
			obs := &fakeObserver{}
			s := &Service{observer: obs}
			_, err := s.computeImpact(context.Background(), dbq.New(failingDB{}), ImpactQuery{Environment: "prod", ID: "x", Direction: tt.direction})
			require.ErrorIs(t, err, errDB)
			assert.Equal(t, []observation{{tt.want, true}}, obs.got)
		})
	}

	t.Run("nil observer records nothing", func(t *testing.T) {
		s := &Service{}
		assert.NotPanics(t, func() {
			_, err := s.computeImpact(context.Background(), dbq.New(failingDB{}), ImpactQuery{Direction: "up"})
			require.ErrorIs(t, err, errDB)
		})
	})
}
