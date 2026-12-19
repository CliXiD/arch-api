package model

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// internalProvider is the in-app provider: the CAB and the impacted teams approve CRs
// ([SPEC-change-management-07] to -09).
type internalProvider struct{}

func (internalProvider) Name() string { return "internal" }

// Submitted records the CR's required approvers: the CAB and the teams of requiredTeams.
func (internalProvider) Submitted(ctx context.Context, q *dbq.Queries, s Submission) error {
	return q.InsertRequiredApprovals(ctx, dbq.InsertRequiredApprovalsParams{
		CrID: s.CR.ID, Teams: requiredTeams(s.RequesterTeams, s.TargetOwners, s.Snapshot.Upstream),
	})
}

// Withdrawn clears the CR's approvers and decisions; the next submit computes them again.
func (internalProvider) Withdrawn(ctx context.Context, q *dbq.Queries, cr ChangeRequest) error {
	if err := q.DeleteDecisions(ctx, cr.ID); err != nil {
		return err
	}
	return q.DeleteRequiredApprovals(ctx, cr.ID)
}

// Approvals reads the CR's approvers with their decisions, and lists the decisions' conditions.
func (internalProvider) Approvals(ctx context.Context, q *dbq.Queries, cr ChangeRequest) ([]RequiredApproval, []CRCondition, error) {
	rows, err := q.RequiredApprovals(ctx, cr.ID)
	if err != nil {
		return nil, nil, err
	}
	approvals := make([]RequiredApproval, 0, len(rows))
	for _, r := range rows {
		a := pendingApproval(r.ApproverKind, textPtr(r.TeamID))
		if r.Decision.Valid {
			var at *time.Time
			if r.DecidedAt.Valid {
				t := r.DecidedAt.Time.UTC()
				at = &t
			}
			if a, err = decidedApproval(a, r.Decision.String, r.Conditions, textPtr(r.Reason), textPtr(r.DecidedBy),
				textPtr(r.DecidedByName), at); err != nil {
				return nil, nil, err
			}
		}
		approvals = append(approvals, a)
	}
	return approvals, crConditions(approvals), nil
}

// Decide applies the rules of [SPEC-change-management-08] and -09 in the order of the API's
// errors: the team field, the actor's rights, the CR's status, the decision's fields, secrets.
// A team decision replaces that team's earlier one and leaves the CR submitted; the CAB's moves
// the CR to approved or rejected.
func (internalProvider) Decide(ctx context.Context, q *dbq.Queries, a Actor, cr ChangeRequest, in ChangeRequestDecision) (Decided, error) {
	if errs := checkDecisionTeam(in); len(errs) > 0 {
		return Decided{}, errs
	}
	if err := mayDecide(a, cr.Requester, in); err != nil {
		return Decided{}, err
	}
	if cr.Status != CRSubmitted {
		return Decided{}, ErrDecisionClosed
	}
	approvals, _, err := internalProvider{}.Approvals(ctx, q, cr)
	if err != nil {
		return Decided{}, err
	}
	before, conditions, reason, errs := checkDecision(in, approvals)
	if len(errs) > 0 {
		return Decided{}, sortErrors(errs)
	}
	texts := make([]TextField, 0, len(conditions)+1)
	for i, c := range conditions {
		texts = append(texts, TextField{Location: "body.conditions[" + strconv.Itoa(i) + "]", Value: c})
	}
	if reason != nil {
		texts = append(texts, TextField{Location: "body.reason", Value: *reason})
	}
	if err := CheckTextSecrets(texts); err != nil {
		return Decided{}, err
	}

	b, err := json.Marshal(conditions)
	if err != nil {
		return Decided{}, err
	}
	row, err := q.UpsertDecision(ctx, dbq.UpsertDecisionParams{
		CrID: cr.ID, ApproverKind: in.As, TeamID: nullText(in.Team), Decision: in.Decision, Conditions: b,
		Reason: nullText(reason), DecidedBy: a.Subject, DecidedByName: a.Username,
	})
	if err != nil {
		return Decided{}, err
	}
	at := row.DecidedAt.UTC()
	after, err := decidedApproval(pendingApproval(in.As, in.Team), row.Decision, row.Conditions, textPtr(row.Reason),
		&row.DecidedBy, &row.DecidedByName, &at)
	if err != nil {
		return Decided{}, err
	}
	return Decided{Before: before, After: after, Status: decisionStatus(in)}, nil
}

// requiredTeams are the teams a submitted CR needs a decision from ([SPEC-change-management-07]):
// each owner of an existing target and of an upstream node that is not retired, without the
// requester's teams, sorted. Downstream nodes add none.
func requiredTeams(requesterTeams, targetOwners []string, upstream []SnapshotEntry) []string {
	teams := slices.Clone(targetOwners)
	for _, e := range upstream {
		if e.Node.Lifecycle == nil || *e.Node.Lifecycle != "retired" {
			teams = append(teams, e.Node.Owner)
		}
	}
	teams = slices.DeleteFunc(teams, func(t string) bool { return slices.Contains(requesterTeams, t) })
	slices.Sort(teams)
	return append([]string{}, slices.Compact(teams)...)
}

// checkDecisionTeam checks that team is sent exactly when deciding for a team.
func checkDecisionTeam(in ChangeRequestDecision) ValidationErrors {
	switch {
	case in.As == ApproverTeam && in.Team == nil:
		return ValidationErrors{{Location: "body.team", Message: "required when as is team"}}
	case in.As == ApproverCab && in.Team != nil:
		return ValidationErrors{{Location: "body.team", Message: "must be absent when as is cab"}}
	}
	return nil
}

// mayDecide reports whether the actor may decide as in.As ([SPEC-change-management-08]): never a
// service account or the requester; the CAB needs the cab role, a team an editor of it. Admin
// grants neither.
func mayDecide(a Actor, requester string, in ChangeRequestDecision) error {
	switch {
	case a.Kind == "service":
		return &ApprovalForbiddenError{Detail: "service accounts can't decide"}
	case a.Subject == requester:
		return &ApprovalForbiddenError{Detail: "the requester can't decide on their own change request"}
	case in.As == ApproverCab && !a.Cab:
		return &ApprovalForbiddenError{Detail: "requires the cab role"}
	case in.As == ApproverTeam && (!a.Editor || !slices.Contains(a.Teams, *in.Team)):
		return &ApprovalForbiddenError{Detail: "requires an editor of team " + *in.Team}
	}
	return nil
}

// checkDecision checks a decision against the CR's approvals: the team must be a required
// approver; conditions come only with approve_with_conditions, at least one, none blank; a reason
// is required for a reject and for a CAB approval while a team is pending or rejected. It returns
// the approver's current entry, the trimmed conditions and the trimmed reason (nil when blank).
func checkDecision(in ChangeRequestDecision, approvals []RequiredApproval) (RequiredApproval, []string, *string, ValidationErrors) {
	var errs ValidationErrors
	before := pendingApproval(in.As, in.Team)
	found := false
	teamsOpen := false
	for _, ap := range approvals {
		if ap.As == in.As && equalPtr(ap.Team, in.Team) {
			before, found = ap, true
		}
		if ap.As == ApproverTeam && (ap.Status == ApprovalPending || ap.Status == DecisionReject) {
			teamsOpen = true
		}
	}
	if !found && in.As == ApproverTeam {
		errs = append(errs, &ValidationError{Location: "body.team", Message: "team is not a required approver"})
	}

	conditions := make([]string, 0, len(in.Conditions))
	switch {
	case in.Decision == DecisionApproveWithConditions && len(in.Conditions) == 0:
		errs = append(errs, &ValidationError{Location: "body.conditions", Message: "at least one condition is required"})
	case in.Decision != DecisionApproveWithConditions && len(in.Conditions) > 0:
		errs = append(errs, &ValidationError{Location: "body.conditions", Message: "only allowed with approve_with_conditions"})
	default:
		for i, c := range in.Conditions {
			c = strings.TrimSpace(c)
			if c == "" {
				errs = append(errs, &ValidationError{Location: "body.conditions[" + strconv.Itoa(i) + "]", Message: "must not be blank"})
			}
			conditions = append(conditions, c)
		}
	}

	var reason *string
	if in.Reason != nil {
		if r := strings.TrimSpace(*in.Reason); r != "" {
			reason = &r
		}
	}
	needsReason := in.Decision == DecisionReject || (in.As == ApproverCab && teamsOpen)
	if needsReason && reason == nil {
		errs = append(errs, &ValidationError{Location: "body.reason", Message: "a reason is required"})
	}
	return before, conditions, reason, errs
}

// decisionStatus is the CR's status after the decision: the CAB's decides it, a team's doesn't.
func decisionStatus(in ChangeRequestDecision) string {
	switch {
	case in.As != ApproverCab:
		return ""
	case in.Decision == DecisionReject:
		return CRRejected
	default:
		return CRApproved
	}
}

// pendingApproval is the entry of an approver without a decision.
func pendingApproval(as string, team *string) RequiredApproval {
	return RequiredApproval{As: as, Team: team, Status: ApprovalPending, Conditions: []ApprovalCondition{}}
}

// decidedApproval is a with the decision: the stored conditions (a JSON array of texts) get
// their ids.
func decidedApproval(a RequiredApproval, decision string, conditions []byte, reason, by, byName *string, at *time.Time) (RequiredApproval, error) {
	var texts []string
	if len(conditions) > 0 {
		if err := json.Unmarshal(conditions, &texts); err != nil {
			return RequiredApproval{}, errInvalidJSON
		}
	}
	a.Status, a.Reason, a.DecidedBy, a.DecidedByName, a.DecidedAt = decision, reason, by, byName, at
	a.Conditions = make([]ApprovalCondition, 0, len(texts))
	for i, t := range texts {
		a.Conditions = append(a.Conditions, ApprovalCondition{ID: conditionID(a, i), Text: t})
	}
	return a, nil
}

// conditionID is cab-<n> or team-<team id>-<n>, n from 1.
func conditionID(a RequiredApproval, i int) string {
	n := strconv.Itoa(i + 1)
	if a.Team == nil {
		return "cab-" + n
	}
	return "team-" + *a.Team + "-" + n
}

// crConditions lists the conditions of approvals, in their order, with who set them.
func crConditions(approvals []RequiredApproval) []CRCondition {
	out := []CRCondition{}
	for _, a := range approvals {
		for _, c := range a.Conditions {
			setBy := ""
			if a.DecidedByName != nil {
				setBy = *a.DecidedByName
			}
			out = append(out, CRCondition{ID: c.ID, Text: c.Text, SetBy: setBy, As: a.As, Team: a.Team})
		}
	}
	return out
}

func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}
