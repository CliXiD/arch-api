// Package yamlimport runs a YAML import ([SPEC-yaml-as-code-03]): it parses the stream with
// archyaml, hands the documents to the model, which checks and writes them in one transaction, and
// merges both kinds of failure into one list with their lines. It lives apart from model so that
// model needs no dependency on archyaml, which imports model.
package yamlimport

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
)

// Service checks and writes the documents of an import; internal/model.Service implements it. It
// returns model.ImportErrors, and writes nothing, when the database checks fail or a document is
// Invalid.
type Service interface {
	Import(ctx context.Context, a model.Actor, docs []model.ImportDocument, dryRun bool) (model.ImportSummary, error)
}

// Observer records the outcome and duration of each import.
type Observer interface {
	ObserveImport(outcome string, dryRun bool, elapsed time.Duration)
}

// The outcomes an Observer records.
const (
	OutcomeOK      = "ok"
	OutcomeInvalid = "invalid"
	OutcomeError   = "error"
)

// aliasBudget is how many values aliases may add to a document beyond those it spells out: far
// more than any team file's anchors, far less than an alias bomb.
const aliasBudget = 1_000_000

// Importer imports YAML streams.
type Importer struct {
	svc      Service
	observer Observer
}

// New returns an Importer over svc. Imports are reported to observer; nil records nothing.
func New(svc Service, observer Observer) *Importer {
	return &Importer{svc: svc, observer: observer}
}

// Import parses src and imports its documents. When any check fails it returns archyaml.Errors,
// every failure of the offline and the database checks ordered by document, line, then path, and
// nothing is written. A document that fails the offline checks takes no database checks. A stream
// with a document whose aliases expand too far fails with only that error, before anything else.
func (im *Importer) Import(ctx context.Context, a model.Actor, src []byte, dryRun bool) (model.ImportSummary, error) {
	start := time.Now()
	out, err := im.run(ctx, a, src, dryRun)
	if im.observer != nil {
		im.observer.ObserveImport(outcome(err), dryRun, time.Since(start))
	}
	return out, err
}

func (im *Importer) run(ctx context.Context, a model.Actor, src []byte, dryRun bool) (model.ImportSummary, error) {
	// An alias bomb is rejected before Parse decodes and walks it.
	if errs := archyaml.CheckExpansion(src, aliasBudget); len(errs) > 0 {
		return model.ImportSummary{}, errs
	}
	docs, errs := archyaml.Parse(src)
	failed := map[int]bool{}
	for _, e := range errs {
		failed[e.Document] = true
	}
	byIndex := make(map[int]*archyaml.Document, len(docs))
	in := make([]model.ImportDocument, 0, len(docs))
	for i := range docs {
		d := &docs[i]
		byIndex[d.Index] = d
		in = append(in, document(d, failed[d.Index]))
	}

	out, err := im.svc.Import(ctx, a, in, dryRun)
	var ierrs model.ImportErrors
	if err != nil && !errors.As(err, &ierrs) {
		return model.ImportSummary{}, err
	}
	for _, e := range ierrs {
		line := 0
		if d, ok := byIndex[e.Document]; ok {
			line = d.Line(e.Path)
		}
		errs = append(errs, archyaml.Error{Document: e.Document, Path: e.Path, Line: line, Message: e.Message})
	}
	if err != nil || len(errs) > 0 {
		return model.ImportSummary{}, sortErrors(errs)
	}
	return out, nil
}

// document converts a parsed document; invalid marks one that failed the offline checks.
func document(d *archyaml.Document, invalid bool) model.ImportDocument {
	out := model.ImportDocument{
		Index: d.Index, Environment: d.Environment, Owner: d.Owner, Invalid: invalid,
		Nodes: make([]model.ImportNode, 0, len(d.Nodes)), Edges: make([]model.ImportEdge, 0, len(d.Edges)),
	}
	for _, n := range d.Nodes {
		out.Nodes = append(out.Nodes, model.ImportNode{
			ID: n.ID, Type: n.Type, Name: n.Name, Description: n.Description, Tags: n.Tags, Attributes: n.Attributes,
		})
	}
	for _, e := range d.Edges {
		out.Edges = append(out.Edges, model.ImportEdge{Type: e.Type, From: e.From, To: e.To, Attributes: e.Attributes})
	}
	return out
}

// sortErrors orders errors by document, line, then path, as archyaml does.
func sortErrors(errs archyaml.Errors) archyaml.Errors {
	slices.SortStableFunc(errs, func(a, b archyaml.Error) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Path, b.Path))
	})
	return errs
}

func outcome(err error) string {
	var errs archyaml.Errors
	switch {
	case err == nil:
		return OutcomeOK
	case errors.As(err, &errs):
		return OutcomeInvalid
	}
	return OutcomeError
}
