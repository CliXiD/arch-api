package model

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// ExportDocument is one document of a YAML export ([SPEC-yaml-as-code-09]): the nodes one team owns
// in one environment and the edges whose source node it owns. It mirrors archyaml.Document, which
// this package can't import.
type ExportDocument struct {
	Environment string
	Owner       string
	Nodes       []ExportNode
	Edges       []ExportEdge
}

// ExportNode is a node of an ExportDocument. Tags keep their stored order.
type ExportNode struct {
	ID          string
	Type        string
	Name        string
	Description string
	Tags        []string
	Attributes  map[string]any
}

// ExportEdge is an edge of an ExportDocument.
type ExportEdge struct {
	Type       string
	From       string
	To         string
	Attributes map[string]any
}

// Export returns the environment's nodes and edges as one document per owner, from one consistent
// snapshot. With owner, it is exactly that team's document, empty when the team owns no node in
// the environment; without, one document per team owning a node there. An edge belongs to the
// owner of its source node. Documents are ordered by owner, nodes by id and edges by (type, from,
// to), compared byte by byte, never by the database collation; tags keep their stored order, as
// the import compares them in order.
func (s *Service) Export(ctx context.Context, environment, owner string) ([]ExportDocument, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)

	if err := checkEnvironment(ctx, q, environment); err != nil {
		return nil, err
	}
	if owner != "" {
		ok, err := q.TeamExists(ctx, owner)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &ValidationError{Location: "query.owner", Message: "team does not exist"}
		}
	}
	nodes, err := q.ExportNodes(ctx, dbq.ExportNodesParams{Environment: environment, Owner: text(owner)})
	if err != nil {
		return nil, err
	}
	edges, err := q.ExportEdges(ctx, dbq.ExportEdgesParams{Environment: environment, Owner: text(owner)})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	byOwner := map[string]*ExportDocument{}
	doc := func(team string) *ExportDocument {
		d, ok := byOwner[team]
		if !ok {
			d = &ExportDocument{Environment: environment, Owner: team, Nodes: []ExportNode{}, Edges: []ExportEdge{}}
			byOwner[team] = d
		}
		return d
	}
	if owner != "" {
		doc(owner)
	}
	for _, n := range nodes {
		attrs, err := object(n.Attributes)
		if err != nil {
			return nil, err
		}
		d := doc(n.Owner)
		d.Nodes = append(d.Nodes, ExportNode{
			ID: n.ID, Type: n.Type, Name: n.Name, Description: n.Description, Tags: tags(n.Tags), Attributes: attrs,
		})
	}
	for _, e := range edges {
		attrs, err := object(e.Attributes)
		if err != nil {
			return nil, err
		}
		d := doc(e.Owner)
		d.Edges = append(d.Edges, ExportEdge{Type: e.Type, From: e.FromID, To: e.ToID, Attributes: attrs})
	}

	out := make([]ExportDocument, 0, len(byOwner))
	for _, d := range byOwner {
		slices.SortFunc(d.Nodes, func(a, b ExportNode) int { return strings.Compare(a.ID, b.ID) })
		slices.SortFunc(d.Edges, func(a, b ExportEdge) int {
			return cmp.Or(strings.Compare(a.Type, b.Type), strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
		})
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b ExportDocument) int { return strings.Compare(a.Owner, b.Owner) })
	return out, nil
}
