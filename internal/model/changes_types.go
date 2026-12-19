package model

import "time"

// The change request statuses of [SPEC-change-management-02].
const (
	CRDraft       = "draft"
	CRSubmitted   = "submitted"
	CRApproved    = "approved"
	CRRejected    = "rejected"
	CRImplemented = "implemented"
	CRFailed      = "failed"
	CRClosed      = "closed"
	CRCancelled   = "cancelled"
)

// ChangeRequest is a change request (CR) without its impact snapshot ([SPEC-change-management-01]).
// It is also the before and after of its change_log rows.
type ChangeRequest struct {
	ID                 int64      `json:"id"`
	DisplayID          string     `json:"display_id" doc:"CR-<id>, e.g. CR-12."`
	Provider           string     `json:"provider" enum:"internal" doc:"The change provider; only internal in this version."`
	ExternalRef        *string    `json:"external_ref" required:"true" nullable:"true" doc:"Free-text reference to an external ticket; null when unset."`
	ExternalURL        *string    `json:"external_url" required:"true" nullable:"true" doc:"Link to the external ticket; always null with the internal provider."`
	ChangeType         string     `json:"change_type" enum:"normal"`
	Status             string     `json:"status" enum:"draft,submitted,approved,rejected,implemented,failed,closed,cancelled"`
	Title              string     `json:"title"`
	Description        string     `json:"description"`
	Environment        string     `json:"environment"`
	Targets            []string   `json:"targets" nullable:"false" doc:"Target node ids in the environment, sorted. A target may since have been deleted."`
	PlannedStart       time.Time  `json:"planned_start"`
	PlannedEnd         time.Time  `json:"planned_end"`
	ImplementationPlan string     `json:"implementation_plan"`
	RollbackPlan       string     `json:"rollback_plan"`
	Requester          string     `json:"requester" doc:"Token subject of the requester; for a service account, its client id."`
	RequesterName      string     `json:"requester_name" doc:"Username of the requester; for a service account, its client id."`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	SubmittedAt        *time.Time `json:"submitted_at" required:"true" nullable:"true" doc:"Time of the latest submit; null while draft."`
	Version            int        `json:"version" minimum:"1" doc:"The ETag."`

	// requesterTeams are the requester's teams as last stored, nil when unknown: never returned or
	// recorded in the change_log.
	requesterTeams []string
}

// SnapshotEntry is a node of a CR's impact snapshot at its shortest distance from any target.
type SnapshotEntry struct {
	Node     ImpactNode `json:"node"`
	Distance int        `json:"distance" minimum:"1" doc:"Shortest distance from any target."`
}

// CriticalityCounts counts the upstream nodes of a snapshot per criticality.
type CriticalityCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	NotSet   int `json:"not_set"`
}

// snapshotPayload is what cr_impact_snapshots.payload stores: the merged impact, frozen. It holds
// no attribute other than the well-known ones, no description and no edge ([NFR-001]).
type snapshotPayload struct {
	Upstream           []SnapshotEntry        `json:"upstream"`
	Downstream         []SnapshotEntry        `json:"downstream"`
	ByTeam             map[string]ImpactCount `json:"by_team"`
	CriticalityCounts  CriticalityCounts      `json:"criticality_counts"`
	HighestCriticality *string                `json:"highest_criticality"`
}

// CRSnapshot is the impact of a CR's targets frozen at its latest submit ([SPEC-change-management-04]).
type CRSnapshot struct {
	TakenAt            time.Time              `json:"taken_at"`
	Upstream           []SnapshotEntry        `json:"upstream" nullable:"false" doc:"Nodes that reach a target, ordered by (distance, id); no target."`
	Downstream         []SnapshotEntry        `json:"downstream" nullable:"false" doc:"Nodes a target reaches, ordered by (distance, id); no target."`
	ByTeam             map[string]ImpactCount `json:"by_team" doc:"Per owner team of a listed node, its node counts in upstream and downstream."`
	CriticalityCounts  CriticalityCounts      `json:"criticality_counts" doc:"Upstream nodes per criticality."`
	HighestCriticality *string                `json:"highest_criticality" required:"true" nullable:"true" enum:"critical,high,medium,low" doc:"Highest criticality among the upstream nodes; null when none has one."`
	ModelChangedSince  bool                   `json:"model_changed_since" doc:"A node or edge of the CR's environment changed after taken_at; computed on read."`
}

// The approvers of a CR ([SPEC-change-management-07]) and their decisions ([SPEC-change-management-08]).
const (
	ApproverCab  = "cab"
	ApproverTeam = "team"

	DecisionApprove               = "approve"
	DecisionApproveWithConditions = "approve_with_conditions"
	DecisionReject                = "reject"

	// ApprovalPending is the status of an approver that has not decided.
	ApprovalPending = "pending"
)

// ChangeRequestDetail is a CR with its latest impact snapshot and its approvals.
type ChangeRequestDetail struct {
	ChangeRequest
	// Snapshot is documented as nullable by the API: Huma can't mark a referenced schema nullable.
	Snapshot          *CRSnapshot        `json:"snapshot" required:"true" doc:"The latest impact snapshot; null while draft."`
	RequiredApprovals []RequiredApproval `json:"required_approvals" nullable:"false" doc:"The approvers recorded at the latest submit with their current decision: the CAB first, then teams by id. Empty while draft."`
	Conditions        []CRCondition      `json:"conditions" nullable:"false" doc:"Every condition of the current decisions: the CAB's first, then each team's by team id, each in its order."`
	Timeline          []CRTimelineEntry  `json:"timeline" nullable:"false" doc:"One entry per status change, oldest first, read from the CR's change_log rows."`
}

// CRTimelineEntry is one status change of a CR ([SPEC-change-management-10]).
type CRTimelineEntry struct {
	Status string    `json:"status" enum:"draft,submitted,approved,rejected,implemented,failed,closed,cancelled" doc:"The status the CR moved to; draft for its creation."`
	At     time.Time `json:"at"`
	By     string    `json:"by" doc:"Token subject of the actor; for a service account, its client id."`
	ByName string    `json:"by_name" doc:"Username of the actor; for a service account, its client id."`
	Note   *string   `json:"note" required:"true" nullable:"true" doc:"The transition's note, or the CAB's reason for approved and rejected; null otherwise."`
}

// RequiredApproval is one required approver of a CR and its current decision.
type RequiredApproval struct {
	As            string              `json:"as" enum:"cab,team"`
	Team          *string             `json:"team,omitempty" doc:"The team id; present only when as is team."`
	Status        string              `json:"status" enum:"pending,approve,approve_with_conditions,reject"`
	DecidedBy     *string             `json:"decided_by" required:"true" nullable:"true" doc:"Token subject of the decider; null while pending."`
	DecidedByName *string             `json:"decided_by_name" required:"true" nullable:"true" doc:"Username of the decider; null while pending."`
	DecidedAt     *time.Time          `json:"decided_at" required:"true" nullable:"true" doc:"Null while pending."`
	Conditions    []ApprovalCondition `json:"conditions" nullable:"false" doc:"Empty unless approve_with_conditions."`
	Reason        *string             `json:"reason" required:"true" nullable:"true"`
}

// ApprovalCondition is one condition of a decision.
type ApprovalCondition struct {
	ID   string `json:"id" doc:"cab-<n> or team-<team id>-<n>, n from 1 in the decision's order; stable while the decision stands."`
	Text string `json:"text"`
}

// CRCondition is a condition of one of a CR's current decisions, with who set it.
type CRCondition struct {
	ID    string  `json:"id" doc:"cab-<n> or team-<team id>-<n>, n from 1 in the decision's order; stable while the decision stands."`
	Text  string  `json:"text"`
	SetBy string  `json:"set_by" doc:"Username of the decider."`
	As    string  `json:"as" enum:"cab,team"`
	Team  *string `json:"team,omitempty" doc:"The team id; present only when as is team."`

	AcknowledgedBy     *string    `json:"acknowledged_by" required:"true" nullable:"true" doc:"Token subject of who marked the CR implemented; null until then."`
	AcknowledgedByName *string    `json:"acknowledged_by_name" required:"true" nullable:"true" doc:"Username of who marked the CR implemented; null until then."`
	AcknowledgedAt     *time.Time `json:"acknowledged_at" required:"true" nullable:"true" doc:"Null until the CR is marked implemented."`
}

// ChangeRequestTransition is a move of POST /change-requests/{id}/transitions
// ([SPEC-change-management-02], -12).
type ChangeRequestTransition struct {
	To string
	// AcknowledgedConditions are the condition ids confirmed met; read only when To is implemented.
	AcknowledgedConditions []string
	// Note is the free-text note as sent; nil when absent.
	Note *string
}

// ChangeRequestDecision is the body of POST /change-requests/{id}/decisions
// ([SPEC-change-management-08], [SPEC-change-management-09]).
type ChangeRequestDecision struct {
	As         string   `json:"as" enum:"cab,team" doc:"Decide for the CAB (needs the cab role) or for a team (needs an editor of it)."`
	Team       *string  `json:"team,omitempty" minLength:"1" doc:"Required when as is team; absent when as is cab."`
	Decision   string   `json:"decision" enum:"approve,approve_with_conditions,reject"`
	Conditions []string `json:"conditions,omitempty" maxItems:"20" minLength:"1" maxLength:"1000" nullable:"false" doc:"One line of text each, non-blank, stored trimmed. At least one with approve_with_conditions; none otherwise. Checked for secrets."`
	Reason     *string  `json:"reason,omitempty" maxLength:"2000" doc:"Required for reject, and for a CAB approval while a required team is pending or rejected. Checked for secrets."`
}

// ChangeRequestPage is one page of CRs, ordered by planned_start, then id, descending.
type ChangeRequestPage struct {
	Items      []ChangeRequest `json:"items" nullable:"false"`
	NextCursor *string         `json:"next_cursor" nullable:"true" doc:"Cursor of the next page; null on the last page."`
}

// ChangeRequestFilter selects a page of CRs. Empty fields do not filter.
type ChangeRequestFilter struct {
	Status      string
	Environment string
	// Team matches a CR when a target exists in its environment and is owned by the team.
	Team string
	// Awaiting, when set, keeps the submitted CRs waiting for this actor's decision.
	Awaiting *Actor
	Limit    int
	Cursor   string
}

// ChangeRequestCreate is the body of POST /change-requests.
type ChangeRequestCreate struct {
	Title              string    `json:"title" minLength:"1" maxLength:"200"`
	Description        string    `json:"description" minLength:"1" maxLength:"20000" doc:"Checked for secrets."`
	Environment        string    `json:"environment"`
	Targets            []string  `json:"targets" minItems:"1" maxItems:"50" nullable:"false" doc:"Node ids in the environment, each once."`
	PlannedStart       time.Time `json:"planned_start"`
	PlannedEnd         time.Time `json:"planned_end" doc:"Later than planned_start."`
	ImplementationPlan string    `json:"implementation_plan" minLength:"1" maxLength:"20000" doc:"Checked for secrets."`
	RollbackPlan       string    `json:"rollback_plan" minLength:"1" maxLength:"20000" doc:"Checked for secrets."`
	ExternalRef        *string   `json:"external_ref,omitempty" maxLength:"200" nullable:"true" doc:"Free-text reference to an external ticket. Checked for secrets."`
}

// ChangeRequestPatch changes a draft CR. Each non-nil field replaces the stored value; Targets
// replaces them whole.
type ChangeRequestPatch struct {
	Title              *string
	Description        *string
	Environment        *string
	Targets            *[]string
	PlannedStart       *time.Time
	PlannedEnd         *time.Time
	ImplementationPlan *string
	RollbackPlan       *string
	// ExternalRefSet is true when external_ref was sent; ExternalRef is then its value, nil for null.
	ExternalRefSet bool
	ExternalRef    *string
}
