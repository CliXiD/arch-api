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
	// Submitted runs inside the submit transaction, after the impact snapshot is stored and the CR
	// is submitted. An error rolls the submit back.
	Submitted(ctx context.Context, q *dbq.Queries, s Submission) error
	// Withdrawn runs inside the withdraw transaction (submitted or rejected → draft). An error
	// rolls the withdraw back.
	Withdrawn(ctx context.Context, q *dbq.Queries, cr ChangeRequest) error
	// Approvals returns the required approvals and the conditions of a CR that is not a draft.
	Approvals(ctx context.Context, q *dbq.Queries, cr ChangeRequest) ([]RequiredApproval, []CRCondition, error)
	// Decide checks and records the actor's decision on cr, which the core has locked. It returns
	// the approver's entry before and after, and the CR's new status when the decision moves it.
	// An error rolls the decision back.
	Decide(ctx context.Context, q *dbq.Queries, a Actor, cr ChangeRequest, in ChangeRequestDecision) (Decided, error)
}

// Submission is what a provider gets on submit.
type Submission struct {
	CR ChangeRequest
	// RequesterTeams are the requester's teams; nil when unknown (CRs created before approvals).
	RequesterTeams []string
	// TargetOwners are the current owners of the targets.
	TargetOwners []string
	// Snapshot is the impact stored by this submit.
	Snapshot snapshotPayload
}

// Decided is the outcome of a decision.
type Decided struct {
	// Before and After are the approver's required_approvals entry around the decision.
	Before, After RequiredApproval
	// Status is the CR's new status, or empty when it stays submitted.
	Status string
}
