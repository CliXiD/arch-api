package yamlimport_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/internal/yamlimport"
)

// fakeService records the documents it receives and returns sum and err.
type fakeService struct {
	docs  []model.ImportDocument
	dry   bool
	calls int
	sum   model.ImportSummary
	err   error
}

func (f *fakeService) Import(_ context.Context, _ model.Actor, docs []model.ImportDocument, dryRun bool) (model.ImportSummary, error) {
	f.calls++
	f.docs, f.dry = docs, dryRun
	return f.sum, f.err
}

type observation struct {
	outcome string
	dryRun  bool
}

type fakeObserver struct{ seen []observation }

func (f *fakeObserver) ObserveImport(outcome string, dryRun bool, _ time.Duration) {
	f.seen = append(f.seen, observation{outcome, dryRun})
}

const stream = "version: 1\nenvironment: prod\nowner: platform\n" + // lines 1-3
	"nodes:\n" + // line 4
	"  - id: orders-api\n    type: service\n    name: Orders API\n" + // lines 5-7
	"  - id: orders-db\n    type: database\n    name: Orders DB\n    attributes:\n      port: 5432\n" + // lines 8-12
	"edges:\n" + // line 13
	"  - {type: stores_data_in, from: orders-api, to: orders-db}\n" + // line 14
	"---\n" + // line 15
	"version: 2\nenvironment: prod\nowner: platform\n" + // lines 16-18
	"nodes:\n  - {id: billing-api, type: service, name: Billing API}\n" + // lines 19-20
	"---\n" + // line 21
	"version: 1\nenvironment: prod\nowner: core\n" + // lines 22-24
	"nodes:\n  - {id: ledger-api, type: service, name: Ledger API}\n" // lines 25-26

func TestImportConvertsDocuments(t *testing.T) {
	svc := &fakeService{sum: model.ImportSummary{Unchanged: 3}}
	obs := &fakeObserver{}
	im := yamlimport.New(svc, obs)
	src := "version: 1\nenvironment: prod\nowner: platform\n" +
		"nodes:\n  - {id: orders-api, type: service, name: Orders API, tags: [pci]}\n" +
		"edges:\n  - {type: calls, from: orders-api, to: ledger-api, attributes: {port: 443}}\n"

	out, err := im.Import(context.Background(), model.Actor{}, []byte(src), true)
	require.NoError(t, err)
	assert.Equal(t, model.ImportSummary{Unchanged: 3}, out)
	assert.True(t, svc.dry)
	assert.Equal(t, []model.ImportDocument{{
		Index: 0, Environment: "prod", Owner: "platform",
		Nodes: []model.ImportNode{{ID: "orders-api", Type: "service", Name: "Orders API", Tags: []string{"pci"}, Attributes: map[string]any{}}},
		Edges: []model.ImportEdge{{Type: "calls", From: "orders-api", To: "ledger-api", Attributes: map[string]any{"port": float64(443)}}},
	}}, svc.docs)
	assert.Equal(t, []observation{{"ok", true}}, obs.seen)
}

func TestImportMergesErrorsWithLines(t *testing.T) {
	svc := &fakeService{err: model.ImportErrors{
		{Document: 2, Path: "owner", Message: "not a member of this team"},
		{Document: 0, Path: "edges[0].to", Message: "edge type stores_data_in does not allow application → infrastructure"},
		{Document: 0, Path: "nodes[1].attributes.port", Message: "must be of type string"},
		{Document: 0, Path: "nodes[0]", Message: "node is owned by a team you are not a member of"},
		{Document: 0, Path: "nodes[0].id", Message: "duplicate node in the push"},
	}}
	obs := &fakeObserver{}
	im := yamlimport.New(svc, obs)

	_, err := im.Import(context.Background(), model.Actor{}, []byte(stream), false)
	var errs archyaml.Errors
	require.ErrorAs(t, err, &errs)
	assert.Equal(t, archyaml.Errors{
		{Document: 0, Path: "nodes[0]", Line: 5, Message: "node is owned by a team you are not a member of"},
		{Document: 0, Path: "nodes[0].id", Line: 5, Message: "duplicate node in the push"},
		{Document: 0, Path: "nodes[1].attributes.port", Line: 12, Message: "must be of type string"},
		{Document: 0, Path: "edges[0].to", Line: 14, Message: "edge type stores_data_in does not allow application → infrastructure"},
		{Document: 1, Path: "version", Line: 16, Message: "must be 1"},
		{Document: 2, Path: "owner", Line: 24, Message: "not a member of this team"},
	}, errs, "offline and database errors in one list, by document, line, then path")

	require.Len(t, svc.docs, 3)
	assert.False(t, svc.docs[0].Invalid)
	assert.True(t, svc.docs[1].Invalid, "a document with a Parse error takes no database checks")
	assert.False(t, svc.docs[2].Invalid)
	assert.Equal(t, []observation{{"invalid", false}}, obs.seen)
}

func TestImportParseErrorsOnly(t *testing.T) {
	// The model fails the import with no errors of its own when a document is Invalid.
	svc := &fakeService{err: model.ImportErrors{}}
	obs := &fakeObserver{}
	im := yamlimport.New(svc, obs)

	_, err := im.Import(context.Background(), model.Actor{}, []byte(stream), true)
	var errs archyaml.Errors
	require.ErrorAs(t, err, &errs)
	assert.Equal(t, archyaml.Errors{{Document: 1, Path: "version", Line: 16, Message: "must be 1"}}, errs)
	assert.Equal(t, []observation{{"invalid", true}}, obs.seen)
}

func TestImportInvalidYAML(t *testing.T) {
	svc := &fakeService{err: model.ImportErrors{}}
	im := yamlimport.New(svc, nil)

	_, err := im.Import(context.Background(), model.Actor{}, []byte("version: 1\nnodes: [a,\n"), false)
	var errs archyaml.Errors
	require.ErrorAs(t, err, &errs)
	require.Len(t, errs, 1)
	assert.Equal(t, "invalid YAML", errs[0].Message)
	assert.Empty(t, svc.docs)
}

func TestImportServiceError(t *testing.T) {
	boom := errors.New("connection refused")
	svc := &fakeService{err: boom}
	obs := &fakeObserver{}
	im := yamlimport.New(svc, obs)

	_, err := im.Import(context.Background(), model.Actor{}, []byte("version: 1\nenvironment: prod\nowner: platform\n"), false)
	require.ErrorIs(t, err, boom)
	var errs archyaml.Errors
	assert.NotErrorAs(t, err, &errs)
	assert.Equal(t, []observation{{"error", false}}, obs.seen)
}

func TestImportEmptyStream(t *testing.T) {
	svc := &fakeService{sum: model.ImportSummary{Created: []model.ImportItem{}, Updated: []model.ImportItem{}, Deleted: []model.ImportItem{}}}
	im := yamlimport.New(svc, nil)

	out, err := im.Import(context.Background(), model.Actor{}, []byte("---\n# nothing\n"), false)
	require.NoError(t, err)
	assert.Empty(t, svc.docs)
	assert.Equal(t, 1, svc.calls)
	assert.Equal(t, svc.sum, out)
}

func TestImportRejectsAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("version: 1\nenvironment: prod\nowner: platform\nnodes:\n  - id: bomb-api\n    type: service\n    name: Bomb\n" +
		"    attributes:\n      l0: &a0 [lol, lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	for i := 1; i <= 30; i++ {
		p := "*a" + strconv.Itoa(i-1)
		b.WriteString("      l" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" + strings.Repeat(p+", ", 9) + p + "]\n")
	}
	svc := &fakeService{}
	obs := &fakeObserver{}
	im := yamlimport.New(svc, obs)

	start := time.Now()
	_, err := im.Import(context.Background(), model.Actor{}, []byte(b.String()), false)
	assert.Less(t, time.Since(start), time.Second)
	var errs archyaml.Errors
	require.ErrorAs(t, err, &errs)
	assert.Equal(t, archyaml.Errors{{Document: 0, Line: 1, Message: "too many aliases"}}, errs)
	assert.Zero(t, svc.calls, "nothing is decoded or written")
	assert.Equal(t, []observation{{"invalid", false}}, obs.seen)
}
