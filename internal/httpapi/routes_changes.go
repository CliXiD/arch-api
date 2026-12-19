package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/CliXiD/arch-api/internal/model"
)

// Changes reads and writes change requests ([SPEC-change-management-01] to -09). Writes check the
// actor's rights and record each change in the change_log, in one transaction per call.
// internal/model.Service implements it. version is the If-Match version: 0 never matches and
// model.NoIfMatch means If-Match was absent.
type Changes interface {
	CreateChangeRequest(ctx context.Context, a model.Actor, in model.ChangeRequestCreate) (model.ChangeRequestDetail, error)
	ChangeRequests(ctx context.Context, f model.ChangeRequestFilter) (model.ChangeRequestPage, error)
	ChangeRequest(ctx context.Context, id int64) (model.ChangeRequestDetail, error)
	UpdateChangeRequest(ctx context.Context, a model.Actor, id int64, version int, p model.ChangeRequestPatch) (model.ChangeRequestDetail, error)
	TransitionChangeRequest(ctx context.Context, a model.Actor, id int64, version int, in model.ChangeRequestTransition) (model.ChangeRequestDetail, error)
	DecideChangeRequest(ctx context.Context, a model.Actor, id int64, in model.ChangeRequestDecision) (model.ChangeRequestDetail, error)
}

// OptionalText is a request field that may be absent, null or a string.
type OptionalText struct {
	Sent  bool
	Value *string
}

// UnmarshalJSON records that the field was sent; null leaves Value nil.
func (o *OptionalText) UnmarshalJSON(b []byte) error {
	o.Sent = true
	if bytes.Equal(b, []byte("null")) {
		o.Value = nil
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

// Schema is a string's.
func (o OptionalText) Schema(r huma.Registry) *huma.Schema {
	return r.Schema(reflect.TypeFor[string](), true, "")
}

// changeRequestPatch is the body of PATCH /change-requests/{id}.
type changeRequestPatch struct {
	Title              *string      `json:"title,omitempty" minLength:"1" maxLength:"200" nullable:"false"`
	Description        *string      `json:"description,omitempty" minLength:"1" maxLength:"20000" nullable:"false" doc:"Checked for secrets."`
	Environment        *string      `json:"environment,omitempty" nullable:"false"`
	Targets            *[]string    `json:"targets,omitempty" minItems:"1" maxItems:"50" nullable:"false" doc:"Replaces the targets whole."`
	PlannedStart       *time.Time   `json:"planned_start,omitempty" nullable:"false"`
	PlannedEnd         *time.Time   `json:"planned_end,omitempty" nullable:"false" doc:"Later than planned_start."`
	ImplementationPlan *string      `json:"implementation_plan,omitempty" minLength:"1" maxLength:"20000" nullable:"false" doc:"Checked for secrets."`
	RollbackPlan       *string      `json:"rollback_plan,omitempty" minLength:"1" maxLength:"20000" nullable:"false" doc:"Checked for secrets."`
	ExternalRef        OptionalText `json:"external_ref,omitempty" maxLength:"200" nullable:"true" doc:"null clears it. Checked for secrets."`
}

func (p changeRequestPatch) model() model.ChangeRequestPatch {
	return model.ChangeRequestPatch{
		Title: p.Title, Description: p.Description, Environment: p.Environment, Targets: p.Targets,
		PlannedStart: p.PlannedStart, PlannedEnd: p.PlannedEnd, ImplementationPlan: p.ImplementationPlan,
		RollbackPlan: p.RollbackPlan, ExternalRefSet: p.ExternalRef.Sent, ExternalRef: p.ExternalRef.Value,
	}
}

// changeRequestTransition is the body of POST /change-requests/{id}/transitions.
type changeRequestTransition struct {
	To                     string   `json:"to" enum:"submitted,draft,cancelled,implemented,failed,closed" doc:"submitted from draft (submit), draft from submitted or rejected (withdraw), cancelled from draft, submitted or approved (cancel), implemented or failed from approved, closed from implemented or failed."`
	AcknowledgedConditions []string `json:"acknowledged_conditions,omitempty" maxItems:"100" minLength:"1" nullable:"false" doc:"The ids of the CR's conditions, each confirmed met. With implemented, every condition once and nothing else; ignored otherwise."`
	Note                   *string  `json:"note,omitempty" maxLength:"2000" doc:"Stored trimmed; blank is absent. Required with failed (what happened, was it rolled back); optional otherwise. Checked for secrets."`
}

func (t changeRequestTransition) model() model.ChangeRequestTransition {
	return model.ChangeRequestTransition{To: t.To, AcknowledgedConditions: t.AcknowledgedConditions, Note: t.Note}
}

type createChangeRequestInput struct {
	Body model.ChangeRequestCreate
}

type listChangeRequestsInput struct {
	Status      string `query:"status" enum:"draft,submitted,approved,rejected,implemented,failed,closed,cancelled" doc:"Only CRs in this status."`
	Environment string `query:"environment" doc:"Only CRs of this environment; unknown gives 422."`
	Team        string `query:"team" doc:"Only CRs with a target that exists and is owned by this team."`
	Awaiting    string `query:"awaiting" enum:"me" doc:"me: only submitted CRs, not requested by the caller, waiting for the caller's decision as the CAB (cab role) or as one of its teams (editor). Empty for a service account."`
	Limit       int    `query:"limit" default:"100" minimum:"1" maximum:"500" doc:"Page size."`
	Cursor      string `query:"cursor" doc:"Opaque cursor from a previous page's next_cursor."`
}

type changeRequestIDInput struct {
	ID int64 `path:"id"`
}

type updateChangeRequestInput struct {
	ID      int64  `path:"id"`
	IfMatch string `header:"If-Match" doc:"The current version, quoted, as in the ETag. Required: 428 without it, 412 when it is not the current version."`
	Body    changeRequestPatch
}

type transitionChangeRequestInput struct {
	ID      int64  `path:"id"`
	IfMatch string `header:"If-Match" doc:"The current version, quoted, as in the ETag. Required: 428 without it, 412 when it is not the current version."`
	Body    changeRequestTransition
}

type decideChangeRequestInput struct {
	ID   int64 `path:"id"`
	Body model.ChangeRequestDecision
}

type changeRequestOutput struct {
	ETag string `header:"ETag" doc:"The change request's version, quoted."`
	Body model.ChangeRequestDetail
}

type changeRequestPageOutput struct {
	Body model.ChangeRequestPage
}

// registerChangeRoutes registers the change request operations ([SPEC-change-management-01] to
// -12). Creating and editing need the editor role. Transitions and decisions need a viewer: the
// service then checks the actor's rights on the CR (a transition needs an editor with rights on it,
// or the cab role to close; a team decision needs an editor of it, the CAB's the cab role).
func registerChangeRoutes(api huma.API, d Deps) {
	fail := entityFailure(d.Logger)
	tags := []string{"change-management"}
	const entity = "change request"
	nullableSnapshot(api)

	register(api, huma.Operation{
		OperationID:   "create-change-request",
		Method:        http.MethodPost,
		Path:          "/api/v1/change-requests",
		Summary:       "Create a draft change request (editor of a team that owns a target, or admin)",
		Tags:          tags,
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusUnprocessableEntity},
	}, Editor, func(ctx context.Context, in *createChangeRequestInput) (*changeRequestOutput, error) {
		out, err := d.Changes.CreateChangeRequest(ctx, actorFrom(ctx), in.Body)
		if err != nil {
			return nil, fail(ctx, "create-change-request", entity, err)
		}
		return &changeRequestOutput{ETag: etag(out.Version), Body: out}, nil
	})

	register(api, huma.Operation{
		OperationID: "list-change-requests",
		Method:      http.MethodGet,
		Path:        "/api/v1/change-requests",
		Summary:     "A page of change requests, newest planned start first",
		Tags:        tags,
		Errors:      []int{http.StatusUnprocessableEntity},
	}, Viewer, func(ctx context.Context, in *listChangeRequestsInput) (*changeRequestPageOutput, error) {
		f := model.ChangeRequestFilter{
			Status: in.Status, Environment: in.Environment, Team: in.Team, Limit: in.Limit, Cursor: in.Cursor,
		}
		if in.Awaiting == "me" {
			a := actorFrom(ctx)
			f.Awaiting = &a
		}
		out, err := d.Changes.ChangeRequests(ctx, f)
		if err != nil {
			return nil, fail(ctx, "list-change-requests", entity, err)
		}
		return &changeRequestPageOutput{Body: out}, nil
	})

	register(api, huma.Operation{
		OperationID: "get-change-request",
		Method:      http.MethodGet,
		Path:        "/api/v1/change-requests/{id}",
		Summary:     "One change request with its latest impact snapshot",
		Tags:        tags,
		Errors:      []int{http.StatusNotFound},
	}, Viewer, func(ctx context.Context, in *changeRequestIDInput) (*changeRequestOutput, error) {
		out, err := d.Changes.ChangeRequest(ctx, in.ID)
		if err != nil {
			return nil, fail(ctx, "get-change-request", entity, err)
		}
		return &changeRequestOutput{ETag: etag(out.Version), Body: out}, nil
	})

	register(api, huma.Operation{
		OperationID: "update-change-request",
		Method:      http.MethodPatch,
		Path:        "/api/v1/change-requests/{id}",
		Summary:     "Update a draft change request: each field present replaces the stored value",
		Tags:        tags,
		Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed,
			http.StatusUnprocessableEntity, http.StatusPreconditionRequired},
	}, Editor, func(ctx context.Context, in *updateChangeRequestInput) (*changeRequestOutput, error) {
		out, err := d.Changes.UpdateChangeRequest(ctx, actorFrom(ctx), in.ID, crVersion(in.IfMatch), in.Body.model())
		if err != nil {
			return nil, fail(ctx, "update-change-request", entity, err)
		}
		return &changeRequestOutput{ETag: etag(out.Version), Body: out}, nil
	})

	register(api, huma.Operation{
		OperationID: "transition-change-request",
		Method:      http.MethodPost,
		Path:        "/api/v1/change-requests/{id}/transitions",
		Summary:     "Submit, withdraw, cancel, mark implemented or failed, or close a change request",
		Tags:        tags,
		Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed,
			http.StatusUnprocessableEntity, http.StatusPreconditionRequired},
	}, Viewer, func(ctx context.Context, in *transitionChangeRequestInput) (*changeRequestOutput, error) {
		out, err := d.Changes.TransitionChangeRequest(ctx, actorFrom(ctx), in.ID, crVersion(in.IfMatch), in.Body.model())
		if err != nil {
			return nil, fail(ctx, "transition-change-request", entity, err)
		}
		return &changeRequestOutput{ETag: etag(out.Version), Body: out}, nil
	})

	register(api, huma.Operation{
		OperationID:   "decide-change-request",
		Method:        http.MethodPost,
		Path:          "/api/v1/change-requests/{id}/decisions",
		Summary:       "Approve, approve with conditions or reject a submitted change request as the CAB or as a required team",
		Tags:          tags,
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, Viewer, func(ctx context.Context, in *decideChangeRequestInput) (*changeRequestOutput, error) {
		out, err := d.Changes.DecideChangeRequest(ctx, actorFrom(ctx), in.ID, in.Body)
		if err != nil {
			return nil, fail(ctx, "decide-change-request", entity, err)
		}
		return &changeRequestOutput{ETag: etag(out.Version), Body: out}, nil
	})
}

// nullableSnapshot documents ChangeRequestDetail.snapshot as the CRSnapshot or null: Huma can't
// mark a referenced schema nullable itself.
func nullableSnapshot(api huma.API) {
	detail := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[model.ChangeRequestDetail](), true, "")
	schema := api.OpenAPI().Components.Schemas.SchemaFromRef(detail.Ref)
	snapshot := schema.Properties["snapshot"]
	schema.Properties["snapshot"] = &huma.Schema{
		Description: snapshot.Description,
		AnyOf:       []*huma.Schema{{Ref: snapshot.Ref}, {Type: "null"}},
	}
}

// crVersion is the If-Match version of a change request write: model.NoIfMatch when absent, so
// the service answers 404 and 403 before 428.
func crVersion(ifMatch string) int {
	if ifMatch == "" {
		return model.NoIfMatch
	}
	return ifMatchVersion(ifMatch)
}
