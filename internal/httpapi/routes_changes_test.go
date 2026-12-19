package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/httpapi"
	"github.com/CliXiD/arch-api/internal/model"
)

const (
	crPath = "/api/v1/change-requests"
	crBody = `{"title":"Upgrade orders-api","description":"Roll out 2.4","environment":"prod","targets":["orders-api"],` +
		`"planned_start":"2027-01-10T08:00:00Z","planned_end":"2027-01-10T09:00:00Z","implementation_plan":"helm upgrade",` +
		`"rollback_plan":"helm rollback"}`
)

// fakeChanges is a Changes at version 1 that records what it receives. Writes without If-Match
// fail with ErrPreconditionRequired and other versions are stale, as the service answers after
// its 404 and 403 checks. err, when set, is returned by every call.
type fakeChanges struct {
	err     error
	calls   int
	actor   model.Actor
	version int
	patch   model.ChangeRequestPatch
	to      string
	filter  model.ChangeRequestFilter
}

func (f *fakeChanges) cr(status string) model.ChangeRequestDetail {
	return model.ChangeRequestDetail{ChangeRequest: model.ChangeRequest{
		ID: 7, DisplayID: "CR-7", Provider: "internal", ChangeType: "normal", Status: status, Title: "Upgrade orders-api",
		Environment: "prod", Targets: []string{"orders-api"}, PlannedStart: created, PlannedEnd: created.Add(1),
		Requester: "8d0c6d4e-user", RequesterName: "editor", CreatedAt: created, UpdatedAt: created, Version: 1,
	}}
}

func (f *fakeChanges) write(a model.Actor, version int) error {
	f.calls++
	f.actor, f.version = a, version
	switch {
	case f.err != nil:
		return f.err
	case version == model.NoIfMatch:
		return model.ErrPreconditionRequired
	case version != 1:
		return model.ErrStale
	}
	return nil
}

func (f *fakeChanges) CreateChangeRequest(_ context.Context, a model.Actor, _ model.ChangeRequestCreate) (model.ChangeRequestDetail, error) {
	f.calls++
	f.actor = a
	if f.err != nil {
		return model.ChangeRequestDetail{}, f.err
	}
	return f.cr(model.CRDraft), nil
}

func (f *fakeChanges) ChangeRequests(_ context.Context, filter model.ChangeRequestFilter) (model.ChangeRequestPage, error) {
	f.calls++
	f.filter = filter
	if f.err != nil {
		return model.ChangeRequestPage{}, f.err
	}
	return model.ChangeRequestPage{Items: []model.ChangeRequest{f.cr(model.CRDraft).ChangeRequest}}, nil
}

func (f *fakeChanges) ChangeRequest(context.Context, int64) (model.ChangeRequestDetail, error) {
	f.calls++
	if f.err != nil {
		return model.ChangeRequestDetail{}, f.err
	}
	return f.cr(model.CRDraft), nil
}

func (f *fakeChanges) UpdateChangeRequest(_ context.Context, a model.Actor, _ int64, version int, p model.ChangeRequestPatch) (model.ChangeRequestDetail, error) {
	f.patch = p
	if err := f.write(a, version); err != nil {
		return model.ChangeRequestDetail{}, err
	}
	out := f.cr(model.CRDraft)
	out.Version = 2
	return out, nil
}

func (f *fakeChanges) TransitionChangeRequest(_ context.Context, a model.Actor, _ int64, version int, to string) (model.ChangeRequestDetail, error) {
	f.to = to
	if err := f.write(a, version); err != nil {
		return model.ChangeRequestDetail{}, err
	}
	out := f.cr(to)
	out.Version = 2
	return out, nil
}

func changesServer(t *testing.T, c *fakeChanges) *testServer {
	t.Helper()
	return newTestServer(t, func(d *httpapi.Deps) { d.Changes = c })
}

func TestChangeRequestRoles(t *testing.T) {
	c := &fakeChanges{}
	s := changesServer(t, c)
	viewer := bearer(s.token(t, nil, "viewer"))
	editor := editorToken(t, s)
	tests := []struct {
		name       string
		method     string
		path       string
		header     http.Header
		body       string
		wantStatus int
	}{
		{"viewer lists", http.MethodGet, crPath, viewer, "", http.StatusOK},
		{"viewer reads one", http.MethodGet, crPath + "/7", viewer, "", http.StatusOK},
		{"viewer creates", http.MethodPost, crPath, viewer, crBody, http.StatusForbidden},
		{"viewer updates", http.MethodPatch, crPath + "/7", withIfMatch(viewer, `"1"`), `{"title":"x"}`, http.StatusForbidden},
		{"viewer submits", http.MethodPost, crPath + "/7/transitions", withIfMatch(viewer, `"1"`), `{"to":"submitted"}`, http.StatusForbidden},
		{"editor creates", http.MethodPost, crPath, editor, crBody, http.StatusCreated},
		{"editor updates", http.MethodPatch, crPath + "/7", withIfMatch(editor, `"1"`), `{"title":"x"}`, http.StatusOK},
		{"editor submits", http.MethodPost, crPath + "/7/transitions", withIfMatch(editor, `"1"`), `{"to":"submitted"}`, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c.calls = 0
			rec := s.send(t, tt.method, tt.path, tt.header, tt.body)
			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			if tt.wantStatus == http.StatusForbidden {
				var p problem
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
				assert.Equal(t, "requires role editor", p.Detail)
				assert.Zero(t, c.calls, "the service is not called")
			}
		})
	}
}

func TestCreateChangeRequest(t *testing.T) {
	c := &fakeChanges{}
	s := changesServer(t, c)
	rec := s.send(t, http.MethodPost, crPath, editorToken(t, s), crBody)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, `"1"`, rec.Header().Get("ETag"))
	assert.Equal(t, "editor", c.actor.Username)
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "CR-7", got["display_id"])
	assert.Equal(t, "internal", got["provider"])
	assert.Contains(t, got, "snapshot")
	assert.Nil(t, got["snapshot"], "null while draft")
	assert.Contains(t, got, "external_url")
	assert.Nil(t, got["external_url"])
	assert.Contains(t, got, "submitted_at")
}

func TestChangeRequestBodyValidation(t *testing.T) {
	s := changesServer(t, &fakeChanges{})
	tests := []struct {
		name     string
		method   string
		path     string
		body     string
		location string
	}{
		{"no target", http.MethodPost, crPath,
			`{"title":"t","description":"d","environment":"prod","targets":[],"planned_start":"2027-01-10T08:00:00Z",` +
				`"planned_end":"2027-01-10T09:00:00Z","implementation_plan":"i","rollback_plan":"r"}`, "body.targets"},
		{"empty title", http.MethodPost, crPath,
			`{"title":"","description":"d","environment":"prod","targets":["a"],"planned_start":"2027-01-10T08:00:00Z",` +
				`"planned_end":"2027-01-10T09:00:00Z","implementation_plan":"i","rollback_plan":"r"}`, "body.title"},
		{"approve is not a transition here", http.MethodPost, crPath + "/7/transitions", `{"to":"approved"}`, "body.to"},
		{"external_ref too long", http.MethodPatch, crPath + "/7", `{"external_ref":"` + strings.Repeat("x", 201) + `"}`, "body.external_ref"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := s.send(t, tt.method, tt.path, withIfMatch(editorToken(t, s), `"1"`), tt.body)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			var p validationProblem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/validation", p.Type)
			require.NotEmpty(t, p.Errors)
			assert.Equal(t, tt.location, p.Errors[0]["location"])
		})
	}
}

func TestUpdateChangeRequestExternalRef(t *testing.T) {
	c := &fakeChanges{}
	s := changesServer(t, c)
	h := withIfMatch(editorToken(t, s), `"1"`)

	rec := s.send(t, http.MethodPatch, crPath+"/7", h, `{"title":"New"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, `"2"`, rec.Header().Get("ETag"))
	assert.False(t, c.patch.ExternalRefSet, "absent: kept")
	require.NotNil(t, c.patch.Title)
	assert.Equal(t, "New", *c.patch.Title)

	s.send(t, http.MethodPatch, crPath+"/7", h, `{"external_ref":null}`)
	assert.True(t, c.patch.ExternalRefSet, "null: cleared")
	assert.Nil(t, c.patch.ExternalRef)

	s.send(t, http.MethodPatch, crPath+"/7", h, `{"external_ref":"CHG-1"}`)
	assert.True(t, c.patch.ExternalRefSet)
	require.NotNil(t, c.patch.ExternalRef)
	assert.Equal(t, "CHG-1", *c.patch.ExternalRef)
}

func TestChangeRequestPreconditions(t *testing.T) {
	writes := []struct {
		name, method, path, body string
	}{
		{"update", http.MethodPatch, crPath + "/7", `{"title":"x"}`},
		{"transition", http.MethodPost, crPath + "/7/transitions", `{"to":"submitted"}`},
	}
	for _, w := range writes {
		t.Run(w.name, func(t *testing.T) {
			c := &fakeChanges{}
			s := changesServer(t, c)
			editor := editorToken(t, s)

			rec := s.send(t, w.method, w.path, editor, w.body)
			require.Equal(t, http.StatusPreconditionRequired, rec.Code, rec.Body.String())
			var p problem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, problem{Type: "/problems/precondition-required", Title: "Precondition Required", Status: 428,
				Detail: "If-Match is required"}, p)
			assert.Equal(t, model.NoIfMatch, c.version, "the service checks 404 and 403 first")

			for header, version := range map[string]int{`"2"`: 2, `*`: 0, `W/"1"`: 0, `1`: 0} {
				rec = s.send(t, w.method, w.path, withIfMatch(editor, header), w.body)
				require.Equal(t, http.StatusPreconditionFailed, rec.Code, header)
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
				assert.Equal(t, "/problems/stale", p.Type, header)
				assert.Equal(t, version, c.version, header)
			}

			rec = s.send(t, w.method, w.path, withIfMatch(editor, `"1"`), w.body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `"2"`, rec.Header().Get("ETag"))
		})
	}
}

func TestChangeRequestProblems(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		method     string
		path       string
		body       string
		wantStatus int
		wantType   string
		wantDetail string
	}{
		{"not found", model.ErrNotFound, http.MethodGet, crPath + "/99", "", http.StatusNotFound, "/problems/not-found", "change request not found"},
		{"not found on transition", model.ErrNotFound, http.MethodPost, crPath + "/99/transitions", `{"to":"cancelled"}`,
			http.StatusNotFound, "/problems/not-found", "change request not found"},
		{"create forbidden", &model.ChangeForbiddenError{Create: true}, http.MethodPost, crPath, crBody,
			http.StatusForbidden, "/problems/forbidden", "requires an editor of a team that owns a target, or an admin"},
		{"change forbidden", &model.ChangeForbiddenError{}, http.MethodPatch, crPath + "/7", `{"title":"x"}`,
			http.StatusForbidden, "/problems/forbidden", "requires the requester, an editor of a target's owner team, or an admin"},
		{"invalid transition", model.ErrInvalidTransition, http.MethodPost, crPath + "/7/transitions", `{"to":"draft"}`,
			http.StatusConflict, "/problems/invalid-transition", "not allowed in the change request's current status"},
		{"edit after submit", model.ErrInvalidTransition, http.MethodPatch, crPath + "/7", `{"title":"x"}`,
			http.StatusConflict, "/problems/invalid-transition", "not allowed in the change request's current status"},
		{"stale", model.ErrStale, http.MethodPost, crPath + "/7/transitions", `{"to":"submitted"}`,
			http.StatusPreconditionFailed, "/problems/stale", "If-Match is not the current version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := changesServer(t, &fakeChanges{err: tt.err})
			rec := s.send(t, tt.method, tt.path, withIfMatch(editorToken(t, s), `"1"`), tt.body)
			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			var p problem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, problem{Type: tt.wantType, Title: http.StatusText(tt.wantStatus), Status: tt.wantStatus, Detail: tt.wantDetail}, p)
		})
	}
}

func TestChangeRequestValidationProblem(t *testing.T) {
	s := changesServer(t, &fakeChanges{err: model.ValidationErrors{{Location: "body.targets[0]", Message: "target not found"}}})
	rec := s.send(t, http.MethodPost, crPath+"/7/transitions", withIfMatch(editorToken(t, s), `"1"`), `{"to":"submitted"}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var p validationProblem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "/problems/validation", p.Type)
	assert.Equal(t, []map[string]any{{"location": "body.targets[0]", "message": "target not found"}}, p.Errors)
}

func TestChangeRequestSecretProblem(t *testing.T) {
	s := changesServer(t, &fakeChanges{err: &model.SecretError{Locations: []string{"body.rollback_plan"}}})
	body := `{"title":"t","description":"d","environment":"prod","targets":["orders-api"],"planned_start":"2027-01-10T08:00:00Z",` +
		`"planned_end":"2027-01-10T09:00:00Z","implementation_plan":"i","rollback_plan":"restore postgres://u:p@host/db"}`
	rec := s.send(t, http.MethodPost, crPath, editorToken(t, s), body)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var p validationProblem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "/problems/secret-detected", p.Type)
	assert.Equal(t, "fields look like secrets", p.Detail)
	assert.Equal(t, []map[string]any{{"location": "body.rollback_plan", "message": "looks like a secret"}}, p.Errors)
	assert.NotContains(t, rec.Body.String(), "u:p@host")
	assert.NotContains(t, s.logs.String(), "u:p@host")
}

func TestListChangeRequests(t *testing.T) {
	c := &fakeChanges{}
	s := changesServer(t, c)
	viewer := bearer(s.token(t, nil, "viewer"))
	rec := s.send(t, http.MethodGet, crPath+"?status=submitted&environment=prod&team=orders&limit=1&cursor=abc", viewer, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, model.ChangeRequestFilter{Status: "submitted", Environment: "prod", Team: "orders", Limit: 1, Cursor: "abc"}, c.filter)

	s.send(t, http.MethodGet, crPath, viewer, "")
	assert.Equal(t, 100, c.filter.Limit, "default page size")

	for _, q := range []string{"?status=nope", "?limit=0", "?limit=501"} {
		assert.Equal(t, http.StatusUnprocessableEntity, s.send(t, http.MethodGet, crPath+q, viewer, "").Code, q)
	}
}
