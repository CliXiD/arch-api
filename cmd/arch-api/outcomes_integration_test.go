//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
)

// move is a transitions body; acknowledged and note are left out when nil.
func move(to string, acknowledged []string, note *string) string {
	body := map[string]any{"to": to}
	if acknowledged != nil {
		body["acknowledged_conditions"] = acknowledged
	}
	if note != nil {
		body["note"] = *note
	}
	b, _ := json.Marshal(body)
	return string(b)
}

// ifMatch is the If-Match of the CR's current version.
func ifMatch(cr model.ChangeRequestDetail) string { return strconv.Quote(strconv.Itoa(cr.Version)) }

// TestOutcomes runs the outcome moves of a CR ([SPEC-change-management-02], -03, -10, -12): mark
// implemented or failed, and close, as the runtime role arch_app against a real PostgreSQL 16.
// Needs podman or docker: go test -tags integration -count=1 -run TestOutcomes ./cmd/arch-api/
func TestOutcomes(t *testing.T) {
	ctx := context.Background()
	ownerDSN, appDSN := startPostgres(t)
	owner := newPool(t, ownerDSN)
	logs := &bytes.Buffer{}
	engine, realm, key := newEngineLogging(t, newPool(t, appDSN), logs)
	approvalGraph(ctx, t, owner)

	token := func(sub string, teams []string, roles ...string) writer {
		c := realm.Claims(time.Now(), roles...)
		c["sub"], c["preferred_username"] = sub+"-sub", sub
		if teams != nil {
			c["teams"] = teams
		}
		return writer{engine: engine, token: authtest.Sign(t, key, c)}
	}
	service := func(clientID string, teams []string, roles ...string) writer {
		c := realm.Claims(time.Now(), roles...)
		c["client_id"], c["azp"], c["teams"] = clientID, clientID, teams
		return writer{engine: engine, token: authtest.Sign(t, key, c)}
	}
	requester := token("infra-editor", []string{"infra"}, "editor")
	infra := token("infra-other", []string{"infra"}, "editor") // an editor of the targets' owner team
	orders := token("orders-editor", []string{"orders"}, "editor")
	cab := token("cab", nil, "viewer", "cab")
	start := time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC)

	// approved creates a CR on db-host and has it approved by the CAB, with two conditions when
	// withConditions: cab-1 (the CAB's) and team-orders-1.
	approved := func(t *testing.T, title string, withConditions bool) model.ChangeRequestDetail {
		t.Helper()
		cr := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody(title, "prod", start, "db-host"))
		cr = crExpect(t, requester, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), transition("submitted"))
		if withConditions {
			crExpect(t, orders, http.StatusCreated, http.MethodPost, crURL(cr.ID, "/decisions"), "",
				decision("team", "orders", "approve_with_conditions", []string{"Deploy after 18:00"}, ""))
			cr = crExpect(t, cab, http.StatusCreated, http.MethodPost, crURL(cr.ID, "/decisions"), "",
				decision("cab", "", "approve_with_conditions", []string{"Run the smoke tests"}, "shop is pending"))
		} else {
			cr = crExpect(t, cab, http.StatusCreated, http.MethodPost, crURL(cr.ID, "/decisions"), "",
				decision("cab", "", "approve", nil, "Low risk"))
		}
		require.Equal(t, "approved", cr.Status)
		return cr
	}
	transit := func(t *testing.T, w writer, cr model.ChangeRequestDetail, body string) model.ChangeRequestDetail {
		t.Helper()
		return crExpect(t, w, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), body)
	}
	count := func(t *testing.T, cr model.ChangeRequestDetail) int {
		t.Helper()
		return len(crChanges(t, owner, cr.ID))
	}

	t.Run("conditions", func(t *testing.T) {
		cr := approved(t, "Conditions", true)
		require.Equal(t, []string{"cab-1", "team-orders-1"}, []string{cr.Conditions[0].ID, cr.Conditions[1].ID})
		for _, c := range cr.Conditions {
			assert.Nil(t, c.AcknowledgedBy)
			assert.Nil(t, c.AcknowledgedByName)
			assert.Nil(t, c.AcknowledgedAt)
		}
		for name, tt := range map[string]struct {
			ids      []string
			location string
			message  string
		}{
			"one missing": {[]string{"cab-1"}, "body.acknowledged_conditions", "every condition must be acknowledged"},
			"unknown":     {[]string{"cab-1", "team-orders-1", "cab-9"}, "body.acknowledged_conditions[2]", "unknown condition"},
			"repeated":    {[]string{"cab-1", "cab-1", "team-orders-1"}, "body.acknowledged_conditions[1]", "duplicate condition"},
		} {
			p := expectProblem(t, infra, http.StatusUnprocessableEntity, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr),
				move("implemented", tt.ids, nil), "/problems/validation")
			require.Len(t, p.Errors, 1, name)
			assert.Equal(t, tt.location, p.Errors[0].Location, name)
			assert.Equal(t, tt.message, p.Errors[0].Message, name)
		}

		got := transit(t, infra, cr, move("implemented", []string{"team-orders-1", "cab-1"}, nil))
		assert.Equal(t, "implemented", got.Status)
		assert.Equal(t, cr.Version+1, got.Version)
		require.NotNil(t, got.SubmittedAt)
		assert.True(t, got.SubmittedAt.Equal(*cr.SubmittedAt), "submitted_at is kept")
		require.Len(t, got.Conditions, 2)
		for _, c := range got.Conditions {
			require.NotNil(t, c.AcknowledgedBy, c.ID)
			assert.Equal(t, "infra-other-sub", *c.AcknowledgedBy, c.ID)
			require.NotNil(t, c.AcknowledgedByName, c.ID)
			assert.Equal(t, "infra-other", *c.AcknowledgedByName, c.ID)
			assert.NotNil(t, c.AcknowledgedAt, c.ID)
		}
		read := crExpect(t, cab, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, got.Conditions, read.Conditions)

		plain := approved(t, "No conditions", false)
		assert.Empty(t, plain.Conditions)
		got = transit(t, infra, plain, transition("implemented"))
		assert.Equal(t, "implemented", got.Status)
		other := approved(t, "No conditions, empty list", false)
		assert.Equal(t, "implemented", transit(t, infra, other, move("implemented", []string{}, nil)).Status)
	})

	t.Run("failed needs a note", func(t *testing.T) {
		cr := approved(t, "Failed", false)
		before := count(t, cr)
		for _, body := range []string{transition("failed"), move("failed", nil, ptr("   "))} {
			p := expectProblem(t, infra, http.StatusUnprocessableEntity, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), body,
				"/problems/validation")
			assert.Equal(t, []string{"body.note"}, p.locations(), body)
			assert.Equal(t, "a note is required", p.Errors[0].Message, body)
		}

		logs.Reset()
		rec := infra.send(t, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), move("failed", nil, ptr("https://u:p@host")))
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		var p problemBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/secret-detected", p.Type)
		assert.Equal(t, []string{"body.note"}, p.locations())
		assert.NotContains(t, rec.Body.String(), "u:p@host")
		assert.NotContains(t, logs.String(), "u:p@host")
		assert.Equal(t, before, count(t, cr), "no change_log row")

		got := transit(t, infra, cr, move("failed", nil, ptr("  Rolled back at 18:20  ")))
		assert.Equal(t, "failed", got.Status)
		require.NotEmpty(t, got.Timeline)
		last := got.Timeline[len(got.Timeline)-1]
		assert.Equal(t, "failed", last.Status)
		require.NotNil(t, last.Note)
		assert.Equal(t, "Rolled back at 18:20", *last.Note)
	})

	t.Run("who may act", func(t *testing.T) {
		viewer := token("viewer", []string{"infra"}, "viewer")
		forbidden := func(t *testing.T, w writer, cr model.ChangeRequestDetail, body, detail string) {
			t.Helper()
			p := expectProblem(t, w, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), body, "/problems/forbidden")
			assert.Equal(t, detail, p.Detail, body)
		}
		const changeDetail = "requires the requester, an editor of a target's owner team, or an admin"
		const closeDetail = "requires the requester, an editor of a target's owner team, an admin, or the cab role"

		cr := approved(t, "Who may act", false)
		forbidden(t, cab, cr, transition("implemented"), changeDetail)
		forbidden(t, cab, cr, move("failed", nil, ptr("x")), changeDetail)
		forbidden(t, viewer, cr, transition("implemented"), changeDetail)
		forbidden(t, viewer, cr, move("failed", nil, ptr("x")), changeDetail)

		cabEditor := token("infra-cab", []string{"infra"}, "editor", "cab")
		cr = transit(t, cabEditor, cr, transition("implemented"))
		forbidden(t, viewer, cr, transition("closed"), closeDetail)
		forbidden(t, service("arch-ci-orders", []string{"orders"}, "editor", "cab"), cr, transition("closed"), closeDetail)
		closed := transit(t, cab, cr, transition("closed"))
		assert.Equal(t, "closed", closed.Status)

		other := approved(t, "Closed by a service account", false)
		other = transit(t, infra, other, move("failed", nil, ptr("Timed out")))
		assert.Equal(t, "closed", transit(t, service("arch-ci-infra", []string{"infra"}, "editor"), other, transition("closed")).Status)

		draft := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Viewer requester", "prod", start, "db-host"))
		forbidden(t, token("infra-editor", []string{"infra"}, "viewer"), draft, transition("cancelled"), changeDetail)
	})

	t.Run("invalid transitions", func(t *testing.T) {
		conflict := func(t *testing.T, cr model.ChangeRequestDetail, body string) {
			t.Helper()
			expectProblem(t, infra, http.StatusConflict, http.MethodPost, crURL(cr.ID, "/transitions"), ifMatch(cr), body,
				"/problems/invalid-transition")
		}
		submitted := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Submitted", "prod", start, "db-host"))
		submitted = transit(t, requester, submitted, transition("submitted"))
		conflict(t, submitted, transition("implemented"))
		conflict(t, submitted, move("failed", nil, ptr("x")))

		cr := approved(t, "Closed", false)
		conflict(t, cr, transition("closed"))
		cr = transit(t, infra, cr, transition("implemented"))
		cr = transit(t, infra, cr, transition("closed"))
		for _, to := range []string{"submitted", "draft", "cancelled", "implemented", "failed", "closed"} {
			conflict(t, cr, move(to, nil, ptr("x")))
		}

		cancelled := transit(t, infra, approved(t, "Cancelled", false), transition("cancelled"))
		assert.Equal(t, "cancelled", cancelled.Status, "cancel from approved still works")
		conflict(t, cancelled, transition("implemented"))
	})

	t.Run("change_log", func(t *testing.T) {
		last := func(t *testing.T, cr model.ChangeRequestDetail) crChange {
			t.Helper()
			logged := crChanges(t, owner, cr.ID)
			return logged[len(logged)-1]
		}

		cr := approved(t, "Change log implemented", true)
		n := count(t, cr)
		for _, refused := range []struct {
			w       writer
			status  int
			ifMatch string
			body    string
		}{
			{cab, http.StatusForbidden, ifMatch(cr), transition("implemented")},
			{infra, http.StatusConflict, ifMatch(cr), transition("closed")},
			{infra, http.StatusPreconditionFailed, `"1"`, move("implemented", []string{"cab-1", "team-orders-1"}, nil)},
			{infra, http.StatusPreconditionRequired, "", move("implemented", []string{"cab-1", "team-orders-1"}, nil)},
			{infra, http.StatusUnprocessableEntity, ifMatch(cr), move("implemented", []string{"cab-1"}, nil)},
		} {
			refused.w.expect(t, refused.status, http.MethodPost, crURL(cr.ID, "/transitions"), refused.ifMatch, refused.body, nil)
			assert.Equal(t, n, count(t, cr), "%d adds no row", refused.status)
		}
		cr = transit(t, infra, cr, move("implemented", []string{"cab-1", "team-orders-1"}, nil))
		require.Equal(t, n+1, count(t, cr))
		row := last(t, cr)
		assert.Equal(t, "update", row.Action)
		assert.Equal(t, "approved", row.Before["status"])
		assert.Equal(t, "implemented", row.After["status"])
		assert.Equal(t, []any{"cab-1", "team-orders-1"}, row.After["acknowledged_conditions"])
		assert.NotContains(t, row.After, "note")
		assert.NotContains(t, row.Before, "acknowledged_conditions")

		cr = transit(t, cab, cr, transition("closed"))
		require.Equal(t, n+2, count(t, cr))
		row = last(t, cr)
		assert.Equal(t, "implemented", row.Before["status"])
		assert.Equal(t, "closed", row.After["status"])
		assert.NotContains(t, row.After, "note")
		assert.NotContains(t, row.After, "acknowledged_conditions")

		failed := approved(t, "Change log failed", false)
		n = count(t, failed)
		failed = transit(t, infra, failed, move("failed", []string{"ignored"}, ptr(" Rolled back ")))
		require.Equal(t, n+1, count(t, failed))
		row = last(t, failed)
		assert.Equal(t, "approved", row.Before["status"])
		assert.Equal(t, "failed", row.After["status"])
		assert.Equal(t, "Rolled back", row.After["note"])
		assert.NotContains(t, row.After, "acknowledged_conditions", "only read with implemented")

		failed = transit(t, infra, failed, move("closed", nil, ptr("Retry next week")))
		require.Equal(t, n+2, count(t, failed))
		row = last(t, failed)
		assert.Equal(t, "closed", row.After["status"])
		assert.Equal(t, "Retry next week", row.After["note"])

		plain := approved(t, "Change log without conditions", false)
		transit(t, infra, plain, transition("implemented"))
		assert.NotContains(t, last(t, plain).After, "acknowledged_conditions", "no conditions, no key")

		draft := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Change log submit", "prod", start, "db-host"))
		draft = transit(t, requester, draft, transition("submitted"))
		assert.NotContains(t, last(t, draft).After, "note", "submit without a note")
		transit(t, requester, draft, transition("cancelled"))
		row = last(t, draft)
		assert.Equal(t, "cancelled", row.After["status"])
		assert.NotContains(t, row.After, "note", "cancel without a note")
	})

	t.Run("timeline", func(t *testing.T) {
		created := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Timeline", "prod", start, "db-host"))
		require.Len(t, created.Timeline, 1)
		assert.Equal(t, model.CRTimelineEntry{Status: "draft", At: created.Timeline[0].At, By: "infra-editor-sub", ByName: "infra-editor"},
			created.Timeline[0])

		cr := crExpect(t, requester, http.StatusOK, http.MethodPatch, crURL(created.ID, ""), ifMatch(created), `{"title":"Timeline edited"}`)
		assert.Len(t, cr.Timeline, 1, "a PATCH adds no entry")
		cr = transit(t, requester, cr, transition("submitted"))
		crExpect(t, orders, http.StatusCreated, http.MethodPost, crURL(cr.ID, "/decisions"), "", decision("team", "orders", "approve", nil, ""))
		cr = crExpect(t, cab, http.StatusCreated, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("cab", "", "approve", nil, "Accepted the risk"))
		cr = transit(t, infra, cr, transition("implemented"))
		cr = transit(t, cab, cr, transition("closed"))

		read := crExpect(t, token("viewer", nil, "viewer"), http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, cr.Timeline, read.Timeline)
		type step struct {
			Status, ByName string
			Note           *string
		}
		var steps []step
		for i, e := range read.Timeline {
			steps = append(steps, step{e.Status, e.ByName, e.Note})
			assert.False(t, e.At.IsZero())
			if i > 0 {
				assert.False(t, e.At.Before(read.Timeline[i-1].At), "oldest first")
			}
		}
		assert.Equal(t, []step{
			{"draft", "infra-editor", nil},
			{"submitted", "infra-editor", nil},
			{"approved", "cab", ptr("Accepted the risk")},
			{"implemented", "infra-other", nil},
			{"closed", "cab", nil},
		}, steps)
		assert.Equal(t, "cab-sub", read.Timeline[4].By)

		rec := cab.expect(t, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "", nil)
		var raw struct {
			Timeline []map[string]any `json:"timeline"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		assert.Contains(t, raw.Timeline[0], "note")
		assert.Nil(t, raw.Timeline[0]["note"], "null, not absent")
	})
}
