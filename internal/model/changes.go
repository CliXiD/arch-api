package model

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// entityChangeRequest is the change_log entity of a change request; its key is the decimal id.
const entityChangeRequest = "change_request"

// NoIfMatch is the version of a change request write sent without If-Match: it fails with
// ErrPreconditionRequired once the CR is found and the actor may change it.
const NoIfMatch = -1

// crMoves are the status moves of [SPEC-change-management-02], by current status. closed and
// cancelled are terminal.
var crMoves = map[string][]string{
	CRDraft:       {CRSubmitted, CRCancelled},
	CRSubmitted:   {CRApproved, CRRejected, CRDraft, CRCancelled},
	CRApproved:    {CRImplemented, CRFailed, CRCancelled},
	CRRejected:    {CRDraft},
	CRImplemented: {CRClosed},
	CRFailed:      {CRClosed},
}

// CRTransitionTargets are the statuses POST /change-requests/{id}/transitions accepts: submit,
// withdraw, cancel, the outcomes (implemented, failed) and close. approved and rejected come only
// from decisions.
var CRTransitionTargets = []string{CRSubmitted, CRDraft, CRCancelled, CRImplemented, CRFailed, CRClosed}

// canMove reports whether a CR in status from may move to status to.
func canMove(from, to string) bool {
	return slices.Contains(crMoves[from], to)
}

// mayCreateChange reports whether the actor may create a CR whose existing targets have owners:
// an admin, or a member of one of those teams ([SPEC-change-management-03]).
func mayCreateChange(a Actor, owners []string) bool {
	return a.Admin || slices.ContainsFunc(owners, func(o string) bool { return slices.Contains(a.Teams, o) })
}

// mayChange reports whether the actor may edit or transition a CR: an actor with the editor role
// (admins too) who is an admin, the requester, or a member of the current owner of a target that
// still exists (owners). A deleted target grants nothing ([SPEC-change-management-03]).
func mayChange(a Actor, requester string, owners []string) bool {
	return a.Editor && (a.Subject == requester || mayCreateChange(a, owners))
}

// mayClose reports whether the actor may close a CR: whoever may change it, or a user with the
// cab role. The cab role never applies to a service account ([SPEC-change-management-03]).
func mayClose(a Actor, requester string, owners []string) bool {
	return mayChange(a, requester, owners) || (a.Cab && a.Kind == "user")
}

// CreateChangeRequest creates a draft CR requested by the actor. The fields are checked first
// (ownership needs existing targets), then the actor's rights, then the free text for secrets.
func (s *Service) CreateChangeRequest(ctx context.Context, a Actor, in ChangeRequestCreate) (ChangeRequestDetail, error) {
	start, end := crTime(in.PlannedStart), crTime(in.PlannedEnd)
	var out ChangeRequestDetail
	err := s.inTx(ctx, func(q *dbq.Queries) error {
		var errs ValidationErrors
		envOK, err := q.EnvironmentExists(ctx, in.Environment)
		if err != nil {
			return err
		}
		if !envOK {
			errs = append(errs, &ValidationError{Location: "body.environment", Message: "unknown environment"})
		}
		errs = append(errs, checkTargetList(in.Targets)...)
		errs = append(errs, checkPlanned(start, end)...)
		var owners []string
		if envOK {
			var missing ValidationErrors
			owners, missing, err = targetOwners(ctx, q, in.Environment, in.Targets)
			if err != nil {
				return err
			}
			errs = append(errs, missing...)
		}
		if len(errs) > 0 {
			return sortErrors(errs)
		}
		if !mayCreateChange(a, owners) {
			return &ChangeForbiddenError{Create: true}
		}
		if err := CheckTextSecrets(crTexts(&in.Description, &in.ImplementationPlan, &in.RollbackPlan, in.ExternalRef)); err != nil {
			return err
		}

		row, err := q.InsertChangeRequest(ctx, dbq.InsertChangeRequestParams{
			Provider: s.provider.Name(), ExternalRef: nullText(in.ExternalRef), Title: in.Title, Description: in.Description,
			Environment: in.Environment, PlannedStart: start, PlannedEnd: end, ImplementationPlan: in.ImplementationPlan,
			RollbackPlan: in.RollbackPlan, Requester: a.Subject, RequesterName: a.Username, RequesterTeams: a.Teams,
		})
		if err != nil {
			return err
		}
		targets := sortedTargets(in.Targets)
		if err := q.InsertChangeRequestTargets(ctx, dbq.InsertChangeRequestTargetsParams{
			CrID: row.ID, Environment: in.Environment, NodeIds: targets,
		}); err != nil {
			return err
		}
		cr := changeRequestFrom(row, targets)
		if err := record(ctx, q, a, a.source(), entityChangeRequest, crKey(cr.ID), actionCreate, nil, cr); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, cr)
		return err
	})
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	return out, nil
}

// ChangeRequests returns one page of CRs ordered by planned_start, then id, descending. With
// f.Awaiting, only the submitted CRs it did not request whose CAB decision it may still make (with
// the cab role), or where one of its teams is a required team without a decision (as an editor);
// a service account decides nothing and gets an empty page.
func (s *Service) ChangeRequests(ctx context.Context, f ChangeRequestFilter) (ChangeRequestPage, error) {
	if err := checkEnvironment(ctx, s.q, f.Environment); err != nil {
		return ChangeRequestPage{}, err
	}
	p := dbq.ListChangeRequestsParams{
		Status:      text(f.Status),
		Environment: text(f.Environment),
		Team:        text(f.Team),
		RowLimit:    int32(f.Limit + 1), //nolint:gosec // the API bounds limit to 1..500
	}
	if a := f.Awaiting; a != nil {
		if a.Kind == "service" {
			return ChangeRequestPage{Items: []ChangeRequest{}}, nil
		}
		p.Awaiting, p.AwaitingSubject, p.AwaitingCab, p.AwaitingEditor = true, a.Subject, a.Cab, a.Editor
		p.AwaitingTeams = append([]string{}, a.Teams...)
	}
	if f.Cursor != "" {
		key, err := decodeCursor(f.Cursor, 2)
		if err != nil {
			return ChangeRequestPage{}, err
		}
		start, errStart := time.Parse(time.RFC3339Nano, key[0])
		id, errID := strconv.ParseInt(key[1], 10, 64)
		if errStart != nil || errID != nil {
			return ChangeRequestPage{}, &ValidationError{Location: "query.cursor", Message: "invalid cursor"}
		}
		p.After, p.AfterPlannedStart, p.AfterID = true, start, id
	}
	rows, err := s.q.ListChangeRequests(ctx, p)
	if err != nil {
		return ChangeRequestPage{}, err
	}
	more := len(rows) > f.Limit
	rows = rows[:min(len(rows), f.Limit)]
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	targets, err := crTargets(ctx, s.q, ids...)
	if err != nil {
		return ChangeRequestPage{}, err
	}
	out := ChangeRequestPage{Items: make([]ChangeRequest, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, changeRequestFrom(r, targets[r.ID]))
	}
	if more {
		last := out.Items[len(out.Items)-1]
		next := encodeCursor(last.PlannedStart.Format(time.RFC3339Nano), strconv.FormatInt(last.ID, 10))
		out.NextCursor = &next
	}
	return out, nil
}

// ChangeRequest returns one CR with its latest snapshot, or ErrNotFound.
func (s *Service) ChangeRequest(ctx context.Context, id int64) (ChangeRequestDetail, error) {
	row, err := s.q.GetChangeRequest(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChangeRequestDetail{}, ErrNotFound
	}
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	targets, err := crTargets(ctx, s.q, id)
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	return s.detail(ctx, s.q, changeRequestFrom(row, targets[id]))
}

// UpdateChangeRequest applies p to a draft CR when version is its current version. Rights are
// checked against the CR before the patch. A patch that changes nothing writes nothing and
// returns the stored CR.
func (s *Service) UpdateChangeRequest(ctx context.Context, a Actor, id int64, version int, p ChangeRequestPatch) (ChangeRequestDetail, error) {
	var out ChangeRequestDetail
	err := s.inTx(ctx, func(q *dbq.Queries) error {
		cur, err := lockChange(ctx, q, a, id, version, "")
		if err != nil {
			return err
		}
		if cur.Status != CRDraft {
			return ErrInvalidTransition
		}

		next := applyChangePatch(cur, p)
		var errs ValidationErrors
		envOK := true
		if p.Environment != nil {
			if envOK, err = q.EnvironmentExists(ctx, next.Environment); err != nil {
				return err
			}
			if !envOK {
				errs = append(errs, &ValidationError{Location: "body.environment", Message: "unknown environment"})
			}
		}
		if p.Targets != nil {
			errs = append(errs, checkTargetList(*p.Targets)...)
		}
		if p.PlannedStart != nil || p.PlannedEnd != nil {
			errs = append(errs, checkPlanned(next.PlannedStart, next.PlannedEnd)...)
		}
		if envOK && (p.Environment != nil || p.Targets != nil) {
			checked := next.Targets
			if p.Targets != nil {
				checked = *p.Targets // locations follow the request's order
			}
			_, missing, err := targetOwners(ctx, q, next.Environment, checked)
			if err != nil {
				return err
			}
			errs = append(errs, missing...)
		}
		if len(errs) > 0 {
			return sortErrors(errs)
		}
		var ref *string
		if p.ExternalRefSet {
			ref = p.ExternalRef
		}
		if err := CheckTextSecrets(crTexts(p.Description, p.ImplementationPlan, p.RollbackPlan, ref)); err != nil {
			return err
		}

		if sameChange(cur, next) {
			out, err = s.detail(ctx, q, cur)
			return err
		}
		row, err := q.UpdateChangeRequest(ctx, dbq.UpdateChangeRequestParams{
			ID: id, ExternalRef: nullText(next.ExternalRef), Title: next.Title, Description: next.Description,
			Environment: next.Environment, PlannedStart: next.PlannedStart, PlannedEnd: next.PlannedEnd,
			ImplementationPlan: next.ImplementationPlan, RollbackPlan: next.RollbackPlan,
		})
		if err != nil {
			return err
		}
		if next.Environment != cur.Environment || !slices.Equal(next.Targets, cur.Targets) {
			if err := q.DeleteChangeRequestTargets(ctx, id); err != nil {
				return err
			}
			if err := q.InsertChangeRequestTargets(ctx, dbq.InsertChangeRequestTargetsParams{
				CrID: id, Environment: next.Environment, NodeIds: next.Targets,
			}); err != nil {
				return err
			}
		}
		if a.Subject == cur.Requester {
			if err := q.SetRequesterTeams(ctx, dbq.SetRequesterTeamsParams{ID: id, RequesterTeams: a.Teams}); err != nil {
				return err
			}
		}
		next = changeRequestFrom(row, next.Targets)
		if err := record(ctx, q, a, a.source(), entityChangeRequest, crKey(id), actionUpdate, cur, next); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, next)
		return err
	})
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	return out, nil
}

// transitionLog is the after of a transition's change_log row: the CR, plus the trimmed note when
// one was given and the acknowledged condition ids when marked implemented with conditions.
type transitionLog struct {
	ChangeRequest
	Note                   *string  `json:"note,omitempty"`
	AcknowledgedConditions []string `json:"acknowledged_conditions,omitempty"`
}

// TransitionChangeRequest moves a CR to status in.To when version is its current version: submit
// (draft → submitted, with a new impact snapshot), withdraw (submitted or rejected → draft),
// cancel (draft, submitted or approved → cancelled), mark implemented (every condition
// acknowledged) or failed (with a note) from approved, or close from implemented or failed. Any
// other move is ErrInvalidTransition. The fields are checked after the move, then the note for
// secrets.
func (s *Service) TransitionChangeRequest(ctx context.Context, a Actor, id int64, version int, in ChangeRequestTransition) (ChangeRequestDetail, error) {
	to := in.To
	var out ChangeRequestDetail
	err := s.inTx(ctx, func(q *dbq.Queries) error {
		cur, err := lockChange(ctx, q, a, id, version, to)
		if err != nil {
			return err
		}
		if !slices.Contains(CRTransitionTargets, to) || !canMove(cur.Status, to) {
			return ErrInvalidTransition
		}

		var errs ValidationErrors
		note := trimmedNote(in.Note)
		if to == CRFailed && note == nil {
			errs = append(errs, &ValidationError{Location: "body.note", Message: "a note is required"})
		}
		var acknowledged []string
		if to == CRImplemented {
			_, conditions, err := s.provider.Approvals(ctx, q, cur)
			if err != nil {
				return err
			}
			var ackErrs ValidationErrors
			acknowledged, ackErrs = checkAcknowledged(in.AcknowledgedConditions, conditions)
			errs = append(errs, ackErrs...)
		}
		if len(errs) > 0 {
			return sortErrors(errs)
		}
		if note != nil {
			if err := CheckTextSecrets([]TextField{{Location: "body.note", Value: *note}}); err != nil {
				return err
			}
		}

		var submittedAt pgtype.Timestamptz
		var submission Submission
		switch to {
		case CRSubmitted:
			owners, missing, err := targetOwners(ctx, q, cur.Environment, cur.Targets)
			if err != nil {
				return err
			}
			if len(missing) > 0 {
				return missing
			}
			payload, err := s.takeSnapshot(ctx, q, cur.Environment, cur.Targets)
			if err != nil {
				return err
			}
			teams := cur.requesterTeams
			if a.Subject == cur.Requester {
				teams = a.Teams
				if err := q.SetRequesterTeams(ctx, dbq.SetRequesterTeamsParams{ID: id, RequesterTeams: teams}); err != nil {
					return err
				}
			}
			submission = Submission{RequesterTeams: teams, TargetOwners: owners, Snapshot: payload}
			b, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			takenAt, err := q.InsertImpactSnapshot(ctx, dbq.InsertImpactSnapshotParams{CrID: id, Payload: b})
			if err != nil {
				return err
			}
			submittedAt = pgtype.Timestamptz{Time: takenAt, Valid: true}
		case CRDraft:
			if err := s.provider.Withdrawn(ctx, q, cur); err != nil {
				return err
			}
		case CRCancelled, CRImplemented, CRFailed, CRClosed:
			if cur.SubmittedAt != nil {
				submittedAt = pgtype.Timestamptz{Time: *cur.SubmittedAt, Valid: true}
			}
		}
		row, err := q.UpdateChangeRequestStatus(ctx, dbq.UpdateChangeRequestStatusParams{ID: id, Status: to, SubmittedAt: submittedAt})
		if err != nil {
			return err
		}
		next := changeRequestFrom(row, cur.Targets)
		if to == CRSubmitted {
			submission.CR = next
			if err := s.provider.Submitted(ctx, q, submission); err != nil {
				return err
			}
		}
		if err := record(ctx, q, a, a.source(), entityChangeRequest, crKey(id), actionUpdate, cur,
			transitionLog{next, note, acknowledged}); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, next)
		return err
	})
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	return out, nil
}

// trimmedNote is the note trimmed, or nil when absent or blank.
func trimmedNote(note *string) *string {
	if note == nil {
		return nil
	}
	n := strings.TrimSpace(*note)
	if n == "" {
		return nil
	}
	return &n
}

// checkAcknowledged checks the acknowledged condition ids against the CR's conditions: each id
// must be one of them and appear once (errors at its index), and every condition must be listed.
// It returns the ids in the order of conditions, nil when there are none or on errors.
func checkAcknowledged(ids []string, conditions []CRCondition) ([]string, ValidationErrors) {
	known := make(map[string]bool, len(conditions))
	for _, c := range conditions {
		known[c.ID] = true
	}
	var errs ValidationErrors
	seen := make(map[string]bool, len(ids))
	for i, id := range ids {
		location := "body.acknowledged_conditions[" + strconv.Itoa(i) + "]"
		switch {
		case !known[id]:
			errs = append(errs, &ValidationError{Location: location, Message: "unknown condition"})
		case seen[id]:
			errs = append(errs, &ValidationError{Location: location, Message: "duplicate condition"})
		}
		seen[id] = true
	}
	var out []string
	for _, c := range conditions {
		if !seen[c.ID] {
			errs = append(errs, &ValidationError{Location: "body.acknowledged_conditions", Message: "every condition must be acknowledged"})
			break
		}
		out = append(out, c.ID)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// decisionLog is the before or after of a decision's change_log row: the CR plus the approver's
// required_approvals entry.
type decisionLog struct {
	ChangeRequest
	Approval RequiredApproval `json:"approval"`
}

// DecideChangeRequest records the actor's decision for one approver of a submitted CR
// ([SPEC-change-management-08], -09). The CR is locked, the provider checks and records the
// decision, a CAB decision moves the CR to approved or rejected, and one change_log row is
// written, all in one transaction. No If-Match: a team decision leaves the version unchanged.
func (s *Service) DecideChangeRequest(ctx context.Context, a Actor, id int64, in ChangeRequestDecision) (ChangeRequestDetail, error) {
	var out ChangeRequestDetail
	err := s.inTx(ctx, func(q *dbq.Queries) error {
		row, err := q.LockChangeRequest(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		targets, err := crTargets(ctx, q, id)
		if err != nil {
			return err
		}
		cur := changeRequestFrom(row, targets[id])
		decided, err := s.provider.Decide(ctx, q, a, cur, in)
		if err != nil {
			return err
		}
		next := cur
		if decided.Status != "" {
			submittedAt := pgtype.Timestamptz{}
			if cur.SubmittedAt != nil {
				submittedAt = pgtype.Timestamptz{Time: *cur.SubmittedAt, Valid: true}
			}
			row, err := q.UpdateChangeRequestStatus(ctx, dbq.UpdateChangeRequestStatusParams{ID: id, Status: decided.Status, SubmittedAt: submittedAt})
			if err != nil {
				return err
			}
			next = changeRequestFrom(row, cur.Targets)
		}
		if err := record(ctx, q, a, a.source(), entityChangeRequest, crKey(id), actionUpdate,
			decisionLog{cur, decided.Before}, decisionLog{next, decided.After}); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, next)
		return err
	})
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	return out, nil
}

// lockChange locks the CR and checks, in this order: it exists (ErrNotFound), the actor may change
// it, or close it when to is closed (a ChangeForbiddenError), If-Match was sent
// (ErrPreconditionRequired) and is its version (ErrStale).
func lockChange(ctx context.Context, q *dbq.Queries, a Actor, id int64, version int, to string) (ChangeRequest, error) {
	row, err := q.LockChangeRequest(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChangeRequest{}, ErrNotFound
	}
	if err != nil {
		return ChangeRequest{}, err
	}
	targets, err := crTargets(ctx, q, id)
	if err != nil {
		return ChangeRequest{}, err
	}
	cur := changeRequestFrom(row, targets[id])
	owners, _, err := targetOwners(ctx, q, cur.Environment, cur.Targets)
	if err != nil {
		return ChangeRequest{}, err
	}
	switch {
	case to == CRClosed && !mayClose(a, cur.Requester, owners):
		return ChangeRequest{}, &ChangeForbiddenError{Close: true}
	case to != CRClosed && !mayChange(a, cur.Requester, owners):
		return ChangeRequest{}, &ChangeForbiddenError{}
	}
	if version == NoIfMatch {
		return ChangeRequest{}, ErrPreconditionRequired
	}
	if version != cur.Version {
		return ChangeRequest{}, ErrStale
	}
	return cur, nil
}

// takeSnapshot computes the impact of every target with the defaults of
// [SPEC-impact-analysis-01] (both directions, no depth limit, every edge type but owned_by) and
// merges them.
func (s *Service) takeSnapshot(ctx context.Context, q *dbq.Queries, environment string, targets []string) (snapshotPayload, error) {
	impacts := make([]Impact, 0, len(targets))
	for _, id := range targets {
		imp, err := s.computeImpact(ctx, q, ImpactQuery{Environment: environment, ID: id, Direction: "both"})
		if err != nil {
			return snapshotPayload{}, err
		}
		impacts = append(impacts, imp)
	}
	return mergeImpacts(targets, impacts), nil
}

// mergeImpacts merges the impacts of a CR's targets: per side, each node once at its shortest
// distance over all targets, no target on either side, ordered by (distance, id); the per-team
// counts of both sides; and the criticality counts and highest criticality of the upstream side,
// retired nodes included.
func mergeImpacts(targets []string, impacts []Impact) snapshotPayload {
	upstream := make([][]ImpactEntry, 0, len(impacts))
	downstream := make([][]ImpactEntry, 0, len(impacts))
	for _, imp := range impacts {
		upstream = append(upstream, imp.Upstream)
		downstream = append(downstream, imp.Downstream)
	}
	out := snapshotPayload{
		Upstream:   mergeSide(targets, upstream),
		Downstream: mergeSide(targets, downstream),
		ByTeam:     map[string]ImpactCount{},
	}
	highest := len(Criticalities)
	for _, e := range out.Upstream {
		c := out.ByTeam[e.Node.Owner]
		c.Upstream++
		out.ByTeam[e.Node.Owner] = c

		rank := len(Criticalities)
		if e.Node.Criticality != nil {
			rank = slices.Index(Criticalities, *e.Node.Criticality)
		}
		switch rank {
		case 0:
			out.CriticalityCounts.Critical++
		case 1:
			out.CriticalityCounts.High++
		case 2:
			out.CriticalityCounts.Medium++
		case 3:
			out.CriticalityCounts.Low++
		default:
			out.CriticalityCounts.NotSet++
		}
		if rank >= 0 {
			highest = min(highest, rank)
		}
	}
	if highest < len(Criticalities) {
		out.HighestCriticality = &Criticalities[highest]
	}
	for _, e := range out.Downstream {
		c := out.ByTeam[e.Node.Owner]
		c.Downstream++
		out.ByTeam[e.Node.Owner] = c
	}
	return out
}

// mergeSide keeps each node of lists once at its shortest distance, drops the targets, and orders
// the result by (distance, id).
func mergeSide(targets []string, lists [][]ImpactEntry) []SnapshotEntry {
	best := map[string]SnapshotEntry{}
	for _, list := range lists {
		for _, e := range list {
			if slices.Contains(targets, e.Node.ID) {
				continue
			}
			if cur, ok := best[e.Node.ID]; !ok || e.Distance < cur.Distance {
				best[e.Node.ID] = SnapshotEntry{Node: e.Node, Distance: e.Distance}
			}
		}
	}
	out := make([]SnapshotEntry, 0, len(best))
	for _, e := range best {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b SnapshotEntry) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.Node.ID, b.Node.ID))
	})
	return out
}

// draftDetail is the detail of a draft without its timeline: no snapshot and no approvals.
func draftDetail(cr ChangeRequest) ChangeRequestDetail {
	return ChangeRequestDetail{ChangeRequest: cr, RequiredApprovals: []RequiredApproval{}, Conditions: []CRCondition{},
		Timeline: []CRTimelineEntry{}}
}

// detail adds to a CR its timeline, read from its change_log rows, and, when it is not a draft,
// its approvals from the provider with their acknowledgements, and its latest snapshot with
// model_changed_since: whether a node or edge of the CR's environment changed after the snapshot
// was taken.
func (s *Service) detail(ctx context.Context, q *dbq.Queries, cr ChangeRequest) (ChangeRequestDetail, error) {
	out := draftDetail(cr)
	logged, err := q.ChangeRequestLog(ctx, crKey(cr.ID))
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	var acks map[string]acknowledgement
	if out.Timeline, acks, err = crHistory(logged); err != nil {
		return ChangeRequestDetail{}, err
	}
	if cr.Status == CRDraft {
		return out, nil
	}
	if out.RequiredApprovals, out.Conditions, err = s.provider.Approvals(ctx, q, cr); err != nil {
		return ChangeRequestDetail{}, err
	}
	for i, c := range out.Conditions {
		if ack, ok := acks[c.ID]; ok {
			out.Conditions[i].AcknowledgedBy, out.Conditions[i].AcknowledgedByName = &ack.by, &ack.byName
			out.Conditions[i].AcknowledgedAt = &ack.at
		}
	}
	row, err := q.LatestImpactSnapshot(ctx, cr.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil // cancelled before any submit
	}
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	var p snapshotPayload
	if err := json.Unmarshal(row.Payload, &p); err != nil {
		return ChangeRequestDetail{}, errInvalidJSON
	}
	changed, err := q.ModelChangedSince(ctx, dbq.ModelChangedSinceParams{Environment: cr.Environment, Since: row.TakenAt})
	if err != nil {
		return ChangeRequestDetail{}, err
	}
	out.Snapshot = &CRSnapshot{
		TakenAt: row.TakenAt.UTC(), Upstream: entriesOrEmpty(p.Upstream), Downstream: entriesOrEmpty(p.Downstream),
		ByTeam: p.ByTeam, CriticalityCounts: p.CriticalityCounts, HighestCriticality: p.HighestCriticality,
		ModelChangedSince: changed,
	}
	if out.Snapshot.ByTeam == nil {
		out.Snapshot.ByTeam = map[string]ImpactCount{}
	}
	return out, nil
}

// targetOwners returns the current owner of each target that exists in the environment, and a
// body.targets[<i>] error for each one that doesn't. The message names no value.
func targetOwners(ctx context.Context, q *dbq.Queries, environment string, targets []string) ([]string, ValidationErrors, error) {
	rows, err := q.TargetOwners(ctx, dbq.TargetOwnersParams{Environment: environment, NodeIds: targets})
	if err != nil {
		return nil, nil, err
	}
	owner := make(map[string]string, len(rows))
	for _, r := range rows {
		owner[r.ID] = r.Owner
	}
	var owners []string
	var missing ValidationErrors
	for i, id := range targets {
		o, ok := owner[id]
		if !ok {
			missing = append(missing, &ValidationError{Location: "body.targets[" + strconv.Itoa(i) + "]", Message: "target not found"})
			continue
		}
		owners = append(owners, o)
	}
	return owners, missing, nil
}

// crTargets returns the targets of each CR, sorted.
func crTargets(ctx context.Context, q *dbq.Queries, ids ...int64) (map[int64][]string, error) {
	rows, err := q.ChangeRequestTargets(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]string, len(ids))
	for _, r := range rows {
		out[r.CrID] = append(out[r.CrID], r.NodeID)
	}
	return out, nil
}

// checkTargetList fails when a target appears twice. The API bounds the count to 1..50.
func checkTargetList(targets []string) ValidationErrors {
	seen := make(map[string]bool, len(targets))
	for _, id := range targets {
		if seen[id] {
			return ValidationErrors{{Location: "body.targets", Message: "duplicate target"}}
		}
		seen[id] = true
	}
	return nil
}

func checkPlanned(start, end time.Time) ValidationErrors {
	if !end.After(start) {
		return ValidationErrors{{Location: "body.planned_end", Message: "must be after planned_start"}}
	}
	return nil
}

// crTexts are the free-text fields checked for secrets ([SPEC-change-management-12]); nil ones
// were not sent.
func crTexts(description, implementationPlan, rollbackPlan, externalRef *string) []TextField {
	var out []TextField
	for _, f := range []struct {
		location string
		value    *string
	}{
		{"body.description", description},
		{"body.implementation_plan", implementationPlan},
		{"body.rollback_plan", rollbackPlan},
		{"body.external_ref", externalRef},
	} {
		if f.value != nil {
			out = append(out, TextField{Location: f.location, Value: *f.value})
		}
	}
	return out
}

func applyChangePatch(cur ChangeRequest, p ChangeRequestPatch) ChangeRequest {
	next := cur
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&next.Title, p.Title)
	set(&next.Description, p.Description)
	set(&next.Environment, p.Environment)
	set(&next.ImplementationPlan, p.ImplementationPlan)
	set(&next.RollbackPlan, p.RollbackPlan)
	if p.Targets != nil {
		next.Targets = sortedTargets(*p.Targets)
	}
	if p.PlannedStart != nil {
		next.PlannedStart = crTime(*p.PlannedStart)
	}
	if p.PlannedEnd != nil {
		next.PlannedEnd = crTime(*p.PlannedEnd)
	}
	if p.ExternalRefSet {
		next.ExternalRef = p.ExternalRef
	}
	return next
}

// sameChange reports whether the patchable fields of two CRs are equal.
func sameChange(a, b ChangeRequest) bool {
	return a.Title == b.Title && a.Description == b.Description && a.Environment == b.Environment &&
		slices.Equal(a.Targets, b.Targets) && a.PlannedStart.Equal(b.PlannedStart) && a.PlannedEnd.Equal(b.PlannedEnd) &&
		a.ImplementationPlan == b.ImplementationPlan && a.RollbackPlan == b.RollbackPlan &&
		equalPtr(a.ExternalRef, b.ExternalRef)
}

func equalPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func changeRequestFrom(r dbq.ChangeRequest, targets []string) ChangeRequest {
	cr := ChangeRequest{
		ID: r.ID, DisplayID: "CR-" + strconv.FormatInt(r.ID, 10), Provider: r.Provider, ChangeType: r.ChangeType,
		Status: r.Status, Title: r.Title, Description: r.Description, Environment: r.Environment,
		Targets: sortedTargets(targets), PlannedStart: r.PlannedStart.UTC(), PlannedEnd: r.PlannedEnd.UTC(),
		ImplementationPlan: r.ImplementationPlan, RollbackPlan: r.RollbackPlan, Requester: r.Requester,
		RequesterName: r.RequesterName, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(), Version: int(r.Version),
		requesterTeams: r.RequesterTeams,
	}
	if r.ExternalRef.Valid {
		cr.ExternalRef = &r.ExternalRef.String
	}
	if r.ExternalUrl.Valid {
		cr.ExternalURL = &r.ExternalUrl.String
	}
	if r.SubmittedAt.Valid {
		t := r.SubmittedAt.Time.UTC()
		cr.SubmittedAt = &t
	}
	return cr
}

func sortedTargets(targets []string) []string {
	out := slices.Clone(targets)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func entriesOrEmpty(e []SnapshotEntry) []SnapshotEntry {
	if e == nil {
		return []SnapshotEntry{}
	}
	return e
}

// crTime is t as PostgreSQL stores it: UTC, microseconds.
func crTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Microsecond)
}

func crKey(id int64) string { return strconv.FormatInt(id, 10) }

func nullText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}
