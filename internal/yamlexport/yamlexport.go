// Package yamlexport runs a YAML export ([SPEC-yaml-as-code-09]): it reads the documents from the
// model and encodes them with archyaml as a stream the import reads back unchanged. It lives apart
// from model so that model needs no dependency on archyaml, which imports model.
package yamlexport

import (
	"context"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
)

// Service reads the documents of an export; internal/model.Service implements it.
type Service interface {
	Export(ctx context.Context, environment, owner string) ([]model.ExportDocument, error)
}

// Exporter exports YAML streams.
type Exporter struct {
	svc Service
}

// New returns an Exporter over svc.
func New(svc Service) *Exporter {
	return &Exporter{svc: svc}
}

// Export returns the environment's documents, or only owner's when owner is set, as a YAML stream.
// Errors of the service pass through unchanged.
func (ex *Exporter) Export(ctx context.Context, environment, owner string) ([]byte, error) {
	docs, err := ex.svc.Export(ctx, environment, owner)
	if err != nil {
		return nil, err
	}
	out := make([]archyaml.Document, 0, len(docs))
	for _, d := range docs {
		out = append(out, document(d))
	}
	return archyaml.Encode(out)
}

// document converts a model document.
func document(d model.ExportDocument) archyaml.Document {
	out := archyaml.Document{
		Version: 1, Environment: d.Environment, Owner: d.Owner,
		Nodes: make([]archyaml.Node, 0, len(d.Nodes)), Edges: make([]archyaml.Edge, 0, len(d.Edges)),
	}
	for _, n := range d.Nodes {
		out.Nodes = append(out.Nodes, archyaml.Node{
			ID: n.ID, Type: n.Type, Name: n.Name, Description: n.Description, Tags: n.Tags, Attributes: n.Attributes,
		})
	}
	for _, e := range d.Edges {
		out.Edges = append(out.Edges, archyaml.Edge{Type: e.Type, From: e.From, To: e.To, Attributes: e.Attributes})
	}
	return out
}
