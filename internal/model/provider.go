package model

import (
	"context"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// ChangeProvider is where change requests are managed ([ADR-0017]). The CR core calls it at fixed
// points and keeps no approval rule of its own; internal, the in-app CAB, is the only provider.
type ChangeProvider interface {
	// Name is the provider recorded on every CR.
	Name() string
	// Submitted runs inside the submit transaction, after the impact snapshot is stored. An error
	// rolls the submit back.
	Submitted(ctx context.Context, q *dbq.Queries, cr ChangeRequest) error
}

// internalProvider is the in-app provider. Submitted does nothing yet: approvals come later.
type internalProvider struct{}

func (internalProvider) Name() string { return "internal" }

func (internalProvider) Submitted(context.Context, *dbq.Queries, ChangeRequest) error { return nil }
