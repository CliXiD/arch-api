package model

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// Neighbourhood returns the node and the nodes within depth hops of it, following every edge type
// (owned_by included) forwards and backwards, from one consistent snapshot. An unknown environment
// is a ValidationError at path.environment, checked first; an unknown node is ErrNotFound.
func (s *Service) Neighbourhood(ctx context.Context, environment, id string, depth int) (Neighbourhood, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Neighbourhood{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out, err := neighbourhood(ctx, s.q.WithTx(tx), environment, id, depth)
	if err != nil {
		return Neighbourhood{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Neighbourhood{}, err
	}
	return out, nil
}

func neighbourhood(ctx context.Context, db *dbq.Queries, environment, id string, depth int) (Neighbourhood, error) {
	ok, err := db.EnvironmentExists(ctx, environment)
	if err != nil {
		return Neighbourhood{}, err
	}
	if !ok {
		return Neighbourhood{}, &ValidationError{Location: "path.environment", Message: "unknown environment"}
	}
	r, err := db.GetNode(ctx, dbq.GetNodeParams{Environment: environment, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Neighbourhood{}, ErrNotFound
	}
	if err != nil {
		return Neighbourhood{}, err
	}
	node, err := nodeFrom(r)
	if err != nil {
		return Neighbourhood{}, err
	}

	types, err := db.ImpactEdgeTypeIDs(ctx)
	if err != nil {
		return Neighbourhood{}, err
	}
	maxDepth := pgtype.Int4{Int32: int32(depth), Valid: true} //nolint:gosec // the API bounds depth to 1..3
	upRows, err := db.ImpactUpstream(ctx, dbq.ImpactUpstreamParams{
		Environment: environment, RootID: node.ID, EdgeTypes: types, MaxDepth: maxDepth,
	})
	if err != nil {
		return Neighbourhood{}, err
	}
	downRows, err := db.ImpactDownstream(ctx, dbq.ImpactDownstreamParams{
		Environment: environment, RootID: node.ID, EdgeTypes: types, MaxDepth: maxDepth,
	})
	if err != nil {
		return Neighbourhood{}, err
	}
	up, down := reached(upRows), reached(downRows)

	var edges []Edge
	if len(up) > 0 || len(down) > 0 {
		ids := []string{node.ID}
		seen := map[string]bool{node.ID: true}
		for _, n := range slices.Concat(up, down) {
			if !seen[n.node.ID] {
				seen[n.node.ID] = true
				ids = append(ids, n.node.ID)
			}
		}
		rows, err := db.NeighbourhoodEdges(ctx, dbq.NeighbourhoodEdgesParams{NodeIds: ids, Environment: environment})
		if err != nil {
			return Neighbourhood{}, err
		}
		edges = make([]Edge, 0, len(rows))
		for _, row := range rows {
			e, err := edgeFrom(row)
			if err != nil {
				return Neighbourhood{}, err
			}
			edges = append(edges, e)
		}
	}
	return buildNeighbourhood(node, up, down, edges), nil
}

// buildNeighbourhood assembles the response from the node, the nodes each traversal reached and
// the edges among them and the node, already ordered by (type, from, to). Each reached node is kept
// once at its smaller distance and the node itself never; nodes are ordered by (distance, id).
func buildNeighbourhood(node Node, up, down []impactNode, edges []Edge) Neighbourhood {
	best := map[string]impactNode{}
	for _, n := range slices.Concat(up, down) {
		if n.node.ID == node.ID {
			continue
		}
		if cur, ok := best[n.node.ID]; !ok || n.distance < cur.distance {
			best[n.node.ID] = n
		}
	}
	nodes := make([]NeighbourhoodNode, 0, len(best))
	for _, n := range best {
		nodes = append(nodes, NeighbourhoodNode{
			ID: n.node.ID, Kind: n.node.Kind, Type: n.node.Type, Name: n.node.Name, Owner: n.node.Owner, Tags: n.node.Tags,
			Distance: n.distance, Lifecycle: n.node.Lifecycle, Criticality: n.node.Criticality,
		})
	}
	slices.SortFunc(nodes, func(a, b NeighbourhoodNode) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.ID, b.ID))
	})
	if edges == nil {
		edges = []Edge{}
	}
	return Neighbourhood{Node: node, Nodes: nodes, Edges: edges, Paths: []NeighbourhoodPath{}}
}
