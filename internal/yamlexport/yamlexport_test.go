package yamlexport_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/internal/yamlexport"
)

// fakeService records what it receives and returns docs or err.
type fakeService struct {
	environment, owner string
	docs               []model.ExportDocument
	err                error
}

func (f *fakeService) Export(_ context.Context, environment, owner string) ([]model.ExportDocument, error) {
	f.environment, f.owner = environment, owner
	return f.docs, f.err
}

func TestExport(t *testing.T) {
	tests := []struct {
		name  string
		docs  []model.ExportDocument
		check func(t *testing.T, got []archyaml.Document)
	}{
		{
			name: "no documents is an empty stream",
			docs: []model.ExportDocument{},
			check: func(t *testing.T, got []archyaml.Document) {
				assert.Empty(t, got)
			},
		},
		{
			name: "documents, nodes and edges keep their order; tags too",
			docs: []model.ExportDocument{
				{
					Environment: "dev", Owner: "core",
					Nodes: []model.ExportNode{
						{ID: "ledger-api", Type: "service", Name: "Ledger API", Tags: []string{}, Attributes: map[string]any{}},
						{
							ID: "payments-api", Type: "service", Name: "Payments API", Description: "Card payments",
							Tags: []string{"pci", "payments", "a"}, Attributes: map[string]any{"lifecycle": "active", "replicas": 3.0},
						},
					},
					Edges: []model.ExportEdge{{Type: "calls", From: "payments-api", To: "ledger-api", Attributes: map[string]any{"port": 443.0}}},
				},
				{Environment: "dev", Owner: "platform", Nodes: []model.ExportNode{}, Edges: []model.ExportEdge{}},
			},
			check: func(t *testing.T, got []archyaml.Document) {
				require.Len(t, got, 2)
				assert.Equal(t, [2]string{"dev", "core"}, [2]string{got[0].Environment, got[0].Owner})
				require.Len(t, got[0].Nodes, 2)
				assert.Equal(t, "ledger-api", got[0].Nodes[0].ID)
				n := got[0].Nodes[1]
				assert.Equal(t, archyaml.Node{
					ID: "payments-api", Type: "service", Name: "Payments API", Description: "Card payments",
					Tags: []string{"pci", "payments", "a"}, Attributes: map[string]any{"lifecycle": "active", "replicas": 3.0},
				}, n)
				require.Len(t, got[0].Edges, 1)
				assert.Equal(t, archyaml.Edge{Type: "calls", From: "payments-api", To: "ledger-api", Attributes: map[string]any{"port": 443.0}}, got[0].Edges[0])
				assert.Equal(t, [2]string{"dev", "platform"}, [2]string{got[1].Environment, got[1].Owner})
				assert.Empty(t, got[1].Nodes)
				assert.Empty(t, got[1].Edges)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &fakeService{docs: tt.docs}
			out, err := yamlexport.New(svc).Export(context.Background(), "dev", "core")
			require.NoError(t, err)
			assert.Equal(t, "dev", svc.environment)
			assert.Equal(t, "core", svc.owner)
			docs, errs := archyaml.Parse(out)
			require.Empty(t, errs)
			tt.check(t, docs)
		})
	}
}

func TestExportPassesErrorsThrough(t *testing.T) {
	verr := &model.ValidationError{Location: "query.owner", Message: "team does not exist"}
	other := errors.New("connection reset")
	for _, want := range []error{verr, other} {
		t.Run(want.Error(), func(t *testing.T) {
			out, err := yamlexport.New(&fakeService{err: want}).Export(context.Background(), "dev", "")
			assert.Same(t, want, err)
			assert.Nil(t, out)
		})
	}
}
