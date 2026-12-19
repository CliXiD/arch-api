package model

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// ownedBy is the edge type an impact never follows ([SPEC-impact-analysis-01]).
const ownedBy = "owned_by"

// impactNode is a node a traversal reached, at its shortest distance from the root.
type impactNode struct {
	node     ImpactNode
	distance int
}

// Impact returns the upstream and downstream nodes of q's node from one consistent snapshot. An
// unknown environment or node is ErrNotFound, an unknown edge type a ValidationError.
func (s *Service) Impact(ctx context.Context, q ImpactQuery) (Impact, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Impact{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out, err := s.computeImpact(ctx, s.q.WithTx(tx), q)
	if err != nil {
		return Impact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Impact{}, err
	}
	return out, nil
}

// computeImpact runs impact and reports its duration and outcome to the observer, if any, with the
// direction as impact reads it: up, down, or both for any other value. Every impact computation goes
// through it, so each is observed exactly once.
func (s *Service) computeImpact(ctx context.Context, db *dbq.Queries, q ImpactQuery) (Impact, error) {
	start := time.Now()
	out, err := impact(ctx, db, q)
	if s.observer != nil {
		direction := q.Direction
		if direction != "up" && direction != "down" {
			direction = "both"
		}
		s.observer.ObserveImpact(direction, err != nil, time.Since(start))
	}
	return out, err
}

// impact computes q's impact with db, in the caller's transaction: Service.Impact and the impact
// snapshot of a submitted change request share it.
func impact(ctx context.Context, db *dbq.Queries, q ImpactQuery) (Impact, error) {
	known, err := db.ImpactEdgeTypeIDs(ctx)
	if err != nil {
		return Impact{}, err
	}
	followed, err := followedEdgeTypes(known, q.EdgeTypes)
	if err != nil {
		return Impact{}, err
	}
	r, err := db.ImpactRoot(ctx, dbq.ImpactRootParams{Environment: q.Environment, ID: q.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Impact{}, ErrNotFound
	}
	if err != nil {
		return Impact{}, err
	}
	root := ImpactRoot{
		Environment: q.Environment, ID: r.ID, Kind: r.Kind, Type: r.Type, Name: r.Name, Owner: r.Owner, Tags: tags(r.Tags),
		Lifecycle: wellKnownValue("lifecycle", r.Lifecycle), Criticality: wellKnownValue("criticality", r.Criticality),
	}

	maxDepth := pgtype.Int4{Int32: int32(q.MaxDepth), Valid: q.MaxDepth > 0} //nolint:gosec // the API bounds max_depth to 1..10
	var up, down []impactNode
	if q.Direction != "down" {
		rows, err := db.ImpactUpstream(ctx, dbq.ImpactUpstreamParams{
			Environment: q.Environment, RootID: root.ID, EdgeTypes: followed, MaxDepth: maxDepth,
		})
		if err != nil {
			return Impact{}, err
		}
		up = reached(rows)
	}
	if q.Direction != "up" {
		rows, err := db.ImpactDownstream(ctx, dbq.ImpactDownstreamParams{
			Environment: q.Environment, RootID: root.ID, EdgeTypes: followed, MaxDepth: maxDepth,
		})
		if err != nil {
			return Impact{}, err
		}
		down = reached(rows)
	}

	var edges []ImpactEdge
	if len(up) > 0 || len(down) > 0 {
		ids := []string{root.ID}
		seen := map[string]bool{root.ID: true}
		for _, n := range slices.Concat(up, down) {
			if !seen[n.node.ID] {
				seen[n.node.ID] = true
				ids = append(ids, n.node.ID)
			}
		}
		rows, err := db.ImpactEdges(ctx, dbq.ImpactEdgesParams{NodeIds: ids, Environment: q.Environment, EdgeTypes: followed})
		if err != nil {
			return Impact{}, err
		}
		edges = make([]ImpactEdge, 0, len(rows))
		for _, e := range rows {
			edges = append(edges, ImpactEdge{UID: e.Uid.String(), Type: e.Type, From: e.FromID, To: e.ToID})
		}
	}
	return buildImpact(root, up, down, edges), nil
}

// followedEdgeTypes is the effective edge-type set: requested (or every known type when nil),
// without owned_by, sorted and without duplicates. A requested id that isn't known is a
// ValidationError; owned_by is accepted and ignored.
func followedEdgeTypes(known, requested []string) ([]string, error) {
	if requested == nil {
		requested = known
	} else {
		for _, id := range requested {
			if !slices.Contains(known, id) {
				return nil, &ValidationError{Location: "query.edge_types", Message: "unknown edge type"}
			}
		}
	}
	out := make([]string, 0, len(requested))
	for _, id := range requested {
		if id != ownedBy {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// traversalRow is a row of either traversal query; both have the same columns.
type traversalRow interface {
	dbq.ImpactUpstreamRow | dbq.ImpactDownstreamRow
}

func reached[R traversalRow](rows []R) []impactNode {
	out := make([]impactNode, 0, len(rows))
	for _, r := range rows {
		n := dbq.ImpactUpstreamRow(r)
		out = append(out, impactNode{
			node: ImpactNode{
				ID: n.ID, Kind: n.Kind, Type: n.Type, Name: n.Name, Owner: n.Owner, Tags: tags(n.Tags),
				Lifecycle: wellKnownValue("lifecycle", n.Lifecycle), Criticality: wellKnownValue("criticality", n.Criticality),
			},
			distance: int(n.Distance),
		})
	}
	return out
}

// buildImpact assembles the response from the root, the nodes each traversal reached (ordered by
// distance, then id) and the followed edges among the root and those nodes, ordered by (type,
// from, to). It keeps the edges whose two ends lie on one returned side, picks each node's via
// and counts the nodes per owner team.
func buildImpact(root ImpactRoot, up, down []impactNode, edges []ImpactEdge) Impact {
	upSide := side(root.ID, up)
	downSide := side(root.ID, down)
	out := Impact{
		Root:       root,
		Upstream:   make([]ImpactEntry, 0, len(up)),
		Downstream: make([]ImpactEntry, 0, len(down)),
		Edges:      []ImpactEdge{},
		ByTeam:     map[string]ImpactCount{},
	}
	for _, e := range edges {
		_, upFrom := upSide[e.From]
		_, upTo := upSide[e.To]
		_, downFrom := downSide[e.From]
		_, downTo := downSide[e.To]
		if (len(up) > 0 && upFrom && upTo) || (len(down) > 0 && downFrom && downTo) {
			out.Edges = append(out.Edges, e)
		}
	}

	// Upstream paths read from the node to the root: the first edge leaves the node for a
	// neighbour one step closer to the root.
	upVia := vias(up, out.Edges, upSide, func(e ImpactEdge) (string, string) { return e.From, e.To })
	for _, n := range up {
		via := upVia[n.node.ID]
		out.Upstream = append(out.Upstream, ImpactEntry{Node: n.node, Distance: n.distance, Via: via})
		c := out.ByTeam[n.node.Owner]
		c.Upstream++
		out.ByTeam[n.node.Owner] = c
	}

	// Downstream paths read from the root to the node: the last edge enters the node from a
	// neighbour one step closer to the root.
	downVia := vias(down, out.Edges, downSide, func(e ImpactEdge) (string, string) { return e.To, e.From })
	for _, n := range down {
		via := slices.Clone(downVia[n.node.ID])
		slices.Reverse(via)
		out.Downstream = append(out.Downstream, ImpactEntry{Node: n.node, Distance: n.distance, Via: via})
		c := out.ByTeam[n.node.Owner]
		c.Downstream++
		out.ByTeam[n.node.Owner] = c
	}
	return out
}

// side maps the root (distance 0) and every node of one side to its distance.
func side(rootID string, nodes []impactNode) map[string]int {
	m := make(map[string]int, len(nodes)+1)
	m[rootID] = 0
	for _, n := range nodes {
		m[n.node.ID] = n.distance
	}
	return m
}

// vias returns one shortest path per node of a side, as edge uids from the node towards the root.
// ends gives an edge's end on the node's side and its end on the root's side. Among the edges from
// a node at distance d to a neighbour at distance d-1, the smallest (neighbour id, edge type) wins.
// nodes are ordered by distance, so the neighbour's path is known first.
func vias(nodes []impactNode, edges []ImpactEdge, dist map[string]int, ends func(ImpactEdge) (string, string)) map[string][]string {
	type step struct {
		next, typ, uid string
	}
	best := map[string]step{}
	for _, e := range edges {
		node, next := ends(e)
		d, ok := dist[node]
		if !ok || d == 0 {
			continue
		}
		if dn, ok := dist[next]; !ok || dn != d-1 {
			continue
		}
		cand := step{next: next, typ: e.Type, uid: e.UID}
		if cur, ok := best[node]; !ok || cmp.Or(cmp.Compare(cand.next, cur.next), cmp.Compare(cand.typ, cur.typ)) < 0 {
			best[node] = cand
		}
	}
	out := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		s := best[n.node.ID]
		out[n.node.ID] = append([]string{s.uid}, out[s.next]...)
	}
	return out
}
