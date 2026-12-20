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
	out := buildNeighbourhood(node, up, down, edges)
	if !slices.ContainsFunc(edges, func(e Edge) bool { return isOutgoingCall(node.ID, e) }) {
		return out, nil
	}
	routeRows, err := db.NeighbourhoodRoutes(ctx, environment)
	if err != nil {
		return Neighbourhood{}, err
	}
	routes := make([]routeEdge, 0, len(routeRows))
	for _, r := range routeRows {
		routes = append(routes, routeEdge{from: r.FromID, to: r.ToID, toKind: r.ToKind})
	}
	out.Paths = networkPaths(node.ID, edges, routes)
	return out, nil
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

// routeEdge is a routes_via edge and the kind of the node it leads to.
type routeEdge struct {
	from, to, toKind string
}

// isOutgoingCall reports whether e is a calls edge from the focus node to another node.
func isOutgoingCall(focus string, e Edge) bool {
	return e.Type == "calls" && e.From == focus && e.To != focus
}

// networkPaths returns the network path of each outgoing calls edge of the focus node among edges,
// in their order ([SPEC-app-focus-view-02]). A path is a chain of routes_via edges from the focus
// node through network nodes only, ending at a network node that routes_via the target (a) or that
// the target itself routes_via (b). The shortest chain wins, ties going to the lexicographically
// smallest id sequence; calls edges without a chain get no entry.
func networkPaths(focus string, edges []Edge, routes []routeEdge) []NeighbourhoodPath {
	out := []NeighbourhoodPath{}
	next := map[string][]routeEdge{}
	into := map[string][]string{}
	for _, r := range routes {
		next[r.from] = append(next[r.from], r)
		into[r.to] = append(into[r.to], r.from)
	}
	for _, rs := range next {
		slices.SortFunc(rs, func(a, b routeEdge) int { return cmp.Compare(a.to, b.to) })
	}

	// Breadth-first over network nodes, each visited once. Each frontier stays sorted by path, as
	// it is built from the sorted previous one in sorted child order, so the first path that reaches
	// a node is its shortest and, among those, the lexicographically smallest.
	best := map[string][]string{}
	frontier := [][]string{{focus}}
	for len(frontier) > 0 {
		var level [][]string
		for _, p := range frontier {
			for _, r := range next[p[len(p)-1]] {
				if r.toKind != "network" || r.to == focus {
					continue
				}
				if _, ok := best[r.to]; ok {
					continue
				}
				via := append(slices.Clone(p[1:]), r.to)
				best[r.to] = via
				level = append(level, append([]string{focus}, via...))
			}
		}
		frontier = level
	}

	for _, e := range edges {
		if !isOutgoingCall(focus, e) {
			continue
		}
		var pick []string
		consider := func(n string) {
			via, ok := best[n]
			if ok && (pick == nil || cmp.Or(cmp.Compare(len(via), len(pick)), slices.Compare(via, pick)) < 0) {
				pick = via
			}
		}
		for _, n := range into[e.To] {
			consider(n)
		}
		for _, r := range next[e.To] {
			if r.toKind == "network" {
				consider(r.to)
			}
		}
		if pick != nil {
			out = append(out, NeighbourhoodPath{EdgeUID: e.UID, Via: slices.Clone(pick)})
		}
	}
	return out
}
