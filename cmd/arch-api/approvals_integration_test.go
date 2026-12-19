//go:build integration

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
	"github.com/CliXiD/arch-api/migrations"
)

// approvalGraph is the graph of the approval criteria in prod: db-host (infra) is called by
// orders-api (orders), which shop-web (shop) calls; legacy-app (legacy, retired) calls db-host;
// db-host calls backup-svc (platform, downstream). cache-host (infra) is called by billing-api
// (billing).
func approvalGraph(ctx context.Context, t *testing.T, owner *pgxpool.Pool) {
	t.Helper()
	_, err := owner.Exec(ctx, `
		INSERT INTO teams (id, name) VALUES ('infra', 'Infra'), ('orders', 'Orders'), ('shop', 'Shop'), ('legacy', 'Legacy'),
			('platform', 'Platform'), ('billing', 'Billing');
		INSERT INTO nodes (environment, id, type, name, owner, source, attributes) VALUES
			('prod', 'db-host', 'service', 'DB host', 'infra', 'import', '{}'),
			('prod', 'orders-api', 'service', 'Orders API', 'orders', 'import', '{"lifecycle":"active"}'),
			('prod', 'shop-web', 'service', 'Shop web', 'shop', 'import', '{}'),
			('prod', 'legacy-app', 'service', 'Legacy app', 'legacy', 'import', '{"lifecycle":"retired"}'),
			('prod', 'backup-svc', 'service', 'Backup', 'platform', 'import', '{}'),
			('prod', 'cache-host', 'service', 'Cache host', 'infra', 'import', '{}'),
			('prod', 'billing-api', 'service', 'Billing API', 'billing', 'import', '{}');
		INSERT INTO edges (environment, type, from_id, to_id, source) VALUES
			('prod', 'calls', 'orders-api', 'db-host', 'import'),
			('prod', 'calls', 'shop-web', 'orders-api', 'import'),
			('prod', 'calls', 'legacy-app', 'db-host', 'import'),
			('prod', 'calls', 'db-host', 'backup-svc', 'import'),
			('prod', 'calls', 'billing-api', 'cache-host', 'import')`)
	require.NoError(t, err)
}

// approver is a required_approvals entry as the test compares it.
type approver struct {
	As     string
	Team   string
	Status string
}

func approvers(cr model.ChangeRequestDetail) []approver {
	out := []approver{}
	for _, a := range cr.RequiredApprovals {
		team := ""
		if a.Team != nil {
			team = *a.Team
		}
		out = append(out, approver{a.As, team, a.Status})
	}
	return out
}

func decision(as, team, decided string, conditions []string, reason string) string {
	body := map[string]any{"as": as, "decision": decided}
	if team != "" {
		body["team"] = team
	}
	if conditions != nil {
		body["conditions"] = conditions
	}
	if reason != "" {
		body["reason"] = reason
	}
	b, _ := json.Marshal(body)
	return string(b)
}

// TestApprovals runs CR approvals ([SPEC-change-management-07] to -09) as the runtime role arch_app
// against a real PostgreSQL 16. Needs podman or docker:
// go test -tags integration -count=1 -run TestApprovals ./cmd/arch-api/
func TestApprovals(t *testing.T) {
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
	requester := token("infra-editor", []string{"infra"}, "editor")
	requesterWithRights := token("infra-editor", []string{"infra", "orders"}, "editor", "cab")
	orders := token("orders-editor", []string{"orders"}, "editor")
	shop := token("shop-editor", []string{"shop"}, "editor")
	billing := token("billing-editor", []string{"billing"}, "editor")
	cab := token("cab", nil, "viewer", "cab")
	viewer := token("viewer", []string{"orders"}, "viewer")
	svc := realm.Claims(time.Now(), "editor", "cab")
	svc["client_id"], svc["azp"], svc["teams"] = "arch-ci-orders", "arch-ci-orders", []string{"orders"}
	service := writer{engine: engine, token: authtest.Sign(t, key, svc)}
	start := time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC)

	submitted := func(t *testing.T, title string, targets ...string) model.ChangeRequestDetail {
		t.Helper()
		cr := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody(title, "prod", start, targets...))
		assert.Empty(t, cr.RequiredApprovals, "a draft has no approvals")
		assert.NotNil(t, cr.RequiredApprovals)
		return crExpect(t, requester, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
	}
	decide := func(t *testing.T, w writer, id int64, body string) model.ChangeRequestDetail {
		t.Helper()
		return crExpect(t, w, http.StatusCreated, http.MethodPost, crURL(id, "/decisions"), "", body)
	}
	pending := []approver{{"cab", "", "pending"}, {"team", "orders", "pending"}, {"team", "shop", "pending"}}

	t.Run("required approvers", func(t *testing.T) {
		cr := submitted(t, "Required approvers", "db-host")
		assert.Equal(t, pending, approvers(cr))
		read := crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, pending, approvers(read), "not infra (the requester's), platform (downstream) or legacy (retired)")
		for _, a := range read.RequiredApprovals {
			assert.Nil(t, a.DecidedBy)
			assert.Nil(t, a.DecidedByName)
			assert.Nil(t, a.DecidedAt)
			assert.Nil(t, a.Reason)
			assert.Empty(t, a.Conditions)
		}
		assert.Empty(t, read.Conditions)

		rec := viewer.expect(t, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "", nil)
		var raw struct {
			RequiredApprovals []map[string]any `json:"required_approvals"`
			Conditions        []any            `json:"conditions"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		assert.NotContains(t, raw.RequiredApprovals[0], "team", "the CAB has no team")
		assert.Equal(t, "orders", raw.RequiredApprovals[1]["team"])
		assert.NotNil(t, raw.Conditions)
		assert.NotContains(t, rec.Body.String(), "requester_teams")
	})

	t.Run("who may decide", func(t *testing.T) {
		cr := submitted(t, "Who may decide", "db-host")
		before := len(crChanges(t, owner, cr.ID))

		got := decide(t, orders, cr.ID, decision("team", "orders", "approve", nil, ""))
		assert.Equal(t, []approver{{"cab", "", "pending"}, {"team", "orders", "approve"}, {"team", "shop", "pending"}}, approvers(got))
		require.NotNil(t, got.RequiredApprovals[1].DecidedByName)
		assert.Equal(t, "orders-editor", *got.RequiredApprovals[1].DecidedByName)
		assert.Equal(t, "orders-editor-sub", *got.RequiredApprovals[1].DecidedBy)
		assert.NotNil(t, got.RequiredApprovals[1].DecidedAt)
		assert.Equal(t, "submitted", got.Status)
		assert.Equal(t, cr.Version, got.Version, "a team decision does not bump the version")

		p := expectProblem(t, shop, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("team", "orders", "approve", nil, ""), "/problems/forbidden")
		assert.Equal(t, "requires an editor of team orders", p.Detail)
		for _, body := range []string{decision("team", "orders", "approve", nil, ""), decision("cab", "", "approve", nil, "ok")} {
			p = expectProblem(t, service, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/decisions"), "", body, "/problems/forbidden")
			assert.Equal(t, "service accounts can't decide", p.Detail)
			p = expectProblem(t, requesterWithRights, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/decisions"), "", body,
				"/problems/forbidden")
			assert.Equal(t, "the requester can't decide on their own change request", p.Detail)
		}
		p = expectProblem(t, viewer, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("cab", "", "approve", nil, "ok"), "/problems/forbidden")
		assert.Equal(t, "requires the cab role", p.Detail)
		p = expectProblem(t, viewer, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("team", "orders", "approve", nil, ""), "/problems/forbidden")
		assert.Equal(t, "requires an editor of team orders", p.Detail, "a viewer of the team")
		expectProblem(t, orders, http.StatusNotFound, http.MethodPost, crURL(999999, "/decisions"), "",
			decision("team", "orders", "approve", nil, ""), "/problems/not-found")

		assert.Len(t, crChanges(t, owner, cr.ID), before+1, "only the successful decision is recorded")
	})

	t.Run("validation", func(t *testing.T) {
		cr := submitted(t, "Validation", "db-host")
		before := len(crChanges(t, owner, cr.ID))
		for name, tt := range map[string]struct {
			w        writer
			body     string
			location string
			message  string
		}{
			"conditions missing": {orders, decision("team", "orders", "approve_with_conditions", nil, ""), "body.conditions",
				"at least one condition is required"},
			"conditions with approve": {orders, decision("team", "orders", "approve", []string{"x"}, ""), "body.conditions",
				"only allowed with approve_with_conditions"},
			"blank condition": {orders, decision("team", "orders", "approve_with_conditions", []string{"ok", "  "}, ""), "body.conditions[1]",
				"must not be blank"},
			"reject without a reason": {orders, decision("team", "orders", "reject", nil, ""), "body.reason", "a reason is required"},
			"team not required":       {billing, decision("team", "billing", "approve", nil, ""), "body.team", "team is not a required approver"},
			"team missing":            {orders, decision("team", "", "approve", nil, ""), "body.team", "required when as is team"},
			"team with cab":           {cab, decision("cab", "orders", "approve", nil, "ok"), "body.team", "must be absent when as is cab"},
		} {
			p := expectProblem(t, tt.w, http.StatusUnprocessableEntity, http.MethodPost, crURL(cr.ID, "/decisions"), "", tt.body,
				"/problems/validation")
			require.Len(t, p.Errors, 1, name)
			assert.Equal(t, tt.location, p.Errors[0].Location, name)
			assert.Equal(t, tt.message, p.Errors[0].Message, name)
		}
		p := expectProblem(t, shop, http.StatusUnprocessableEntity, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("team", "", "approve", nil, ""), "/problems/validation")
		assert.Equal(t, []string{"body.team"}, p.locations(), "the team field is checked before the rights")
		assert.Len(t, crChanges(t, owner, cr.ID), before, "no row for a refused decision")
		assert.Zero(t, countRows(t, owner, "SELECT count(*) FROM cr_decisions WHERE cr_id = $1", cr.ID))
	})

	t.Run("outcomes", func(t *testing.T) {
		cr := submitted(t, "Team reject", "db-host")
		got := decide(t, shop, cr.ID, decision("team", "shop", "reject", nil, "Peak season"))
		assert.Equal(t, "submitted", got.Status, "a team reject is an objection")
		assert.Equal(t, "Peak season", *got.RequiredApprovals[2].Reason)
		got = decide(t, cab, cr.ID, decision("cab", "", "reject", nil, "Too risky"))
		assert.Equal(t, "rejected", got.Status)
		assert.Equal(t, cr.Version+1, got.Version)
		require.NotNil(t, got.SubmittedAt)
		assert.True(t, got.SubmittedAt.Equal(*cr.SubmittedAt), "submitted_at is kept")
		assert.Equal(t, "reject", got.RequiredApprovals[0].Status)

		fresh := submitted(t, "CAB approval while shop is pending", "db-host")
		decide(t, orders, fresh.ID, decision("team", "orders", "approve", nil, ""))
		p := expectProblem(t, cab, http.StatusUnprocessableEntity, http.MethodPost, crURL(fresh.ID, "/decisions"), "",
			decision("cab", "", "approve", nil, ""), "/problems/validation")
		assert.Equal(t, []string{"body.reason"}, p.locations())
		got = decide(t, cab, fresh.ID, decision("cab", "", "approve", nil, "Urgent security fix"))
		assert.Equal(t, "approved", got.Status)
		assert.Equal(t, fresh.Version+1, got.Version)
		assert.Equal(t, []approver{{"cab", "", "approve"}, {"team", "orders", "approve"}, {"team", "shop", "pending"}}, approvers(got))
		assert.Equal(t, strconv.Quote(strconv.Itoa(got.Version)),
			viewer.expect(t, http.StatusOK, http.MethodGet, crURL(fresh.ID, ""), "", "", nil).Header().Get("ETag"))
	})

	t.Run("changed and closed decisions", func(t *testing.T) {
		cr := submitted(t, "Changed decision", "db-host")
		decide(t, orders, cr.ID, decision("team", "orders", "approve", nil, ""))
		got := decide(t, orders, cr.ID, decision("team", "orders", "reject", nil, "Found a problem"))
		assert.Equal(t, "reject", got.RequiredApprovals[1].Status)
		assert.Equal(t, 1, countRows(t, owner, "SELECT count(*) FROM cr_decisions WHERE cr_id = $1 AND team_id = 'orders'", cr.ID))
		var stored string
		require.NoError(t, owner.QueryRow(ctx, "SELECT decision FROM cr_decisions WHERE cr_id = $1 AND team_id = 'orders'", cr.ID).Scan(&stored))
		assert.Equal(t, "reject", stored)

		decide(t, cab, cr.ID, decision("cab", "", "approve", nil, "Accepted the risk"))
		before := len(crChanges(t, owner, cr.ID))
		for _, d := range []struct {
			w    writer
			body string
		}{
			{orders, decision("team", "orders", "approve", nil, "")},
			{shop, decision("team", "shop", "approve", nil, "")},
			{cab, decision("cab", "", "reject", nil, "Changed my mind")},
		} {
			p := expectProblem(t, d.w, http.StatusConflict, http.MethodPost, crURL(cr.ID, "/decisions"), "", d.body, "/problems/decision-closed")
			assert.Equal(t, "the CAB has decided or the change request is not submitted", p.Detail)
		}

		draft := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Draft", "prod", start, "db-host"))
		expectProblem(t, orders, http.StatusConflict, http.MethodPost, crURL(draft.ID, "/decisions"), "",
			decision("team", "orders", "approve", nil, ""), "/problems/decision-closed")
		assert.Len(t, crChanges(t, owner, cr.ID), before)
		assert.Len(t, crChanges(t, owner, draft.ID), 1, "only the create")
	})

	t.Run("withdraw and resubmit", func(t *testing.T) {
		cr := submitted(t, "Withdraw", "db-host")
		decide(t, orders, cr.ID, decision("team", "orders", "approve", nil, ""))
		decide(t, shop, cr.ID, decision("team", "shop", "reject", nil, "No"))
		logged := len(crChanges(t, owner, cr.ID))
		withdrawn := crExpect(t, requester, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), strconv.Quote(strconv.Itoa(cr.Version)),
			transition("draft"))
		assert.Empty(t, withdrawn.RequiredApprovals)
		assert.Empty(t, withdrawn.Conditions)
		assert.Len(t, crChanges(t, owner, cr.ID), logged+1, "withdraw writes only its status row")
		assert.Zero(t, countRows(t, owner, "SELECT count(*) FROM cr_decisions WHERE cr_id = $1", cr.ID))
		assert.Zero(t, countRows(t, owner, "SELECT count(*) FROM cr_required_approvals WHERE cr_id = $1", cr.ID))

		edited := crExpect(t, requester, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), strconv.Quote(strconv.Itoa(withdrawn.Version)),
			`{"targets":["cache-host"]}`)
		resubmitted := crExpect(t, requester, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"),
			strconv.Quote(strconv.Itoa(edited.Version)), transition("submitted"))
		assert.Equal(t, []approver{{"cab", "", "pending"}, {"team", "billing", "pending"}}, approvers(resubmitted))
	})

	t.Run("requester teams", func(t *testing.T) {
		// Created by an infra editor, submitted by an orders editor: the stored requester teams
		// (infra) are excluded, not the submitter's.
		cr := crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Submitted by another", "prod", start, "db-host"))
		got := crExpect(t, token("other-orders-editor", []string{"orders", "infra"}, "editor"), http.StatusOK, http.MethodPost,
			crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		assert.Equal(t, pending, approvers(got))

		// The requester's teams are refreshed when they submit.
		cr = crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Requester moved", "prod", start, "db-host"))
		got = crExpect(t, token("infra-editor", []string{"infra", "shop"}, "editor"), http.StatusOK, http.MethodPost,
			crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		assert.Equal(t, []approver{{"cab", "", "pending"}, {"team", "orders", "pending"}}, approvers(got))

		// Before this job, CRs had no requester teams: none is excluded.
		cr = crExpect(t, requester, http.StatusCreated, http.MethodPost, crPath, "", crBody("Old CR", "prod", start, "db-host"))
		_, err := owner.Exec(ctx, "UPDATE change_requests SET requester_teams = NULL WHERE id = $1", cr.ID)
		require.NoError(t, err)
		got = crExpect(t, token("other-infra-editor", []string{"infra"}, "editor"), http.StatusOK, http.MethodPost,
			crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		assert.Equal(t, []approver{{"cab", "", "pending"}, {"team", "infra", "pending"}, {"team", "orders", "pending"}, {"team", "shop", "pending"}},
			approvers(got))
	})

	t.Run("change_log", func(t *testing.T) {
		cr := submitted(t, "Change log", "db-host")
		count := func() int {
			return countRows(t, owner, "SELECT count(*) FROM change_log WHERE entity = 'change_request' AND entity_key = $1",
				strconv.FormatInt(cr.ID, 10))
		}
		n := count()
		decide(t, orders, cr.ID, decision("team", "orders", "approve_with_conditions", []string{"Notify on-call"}, ""))
		require.Equal(t, n+1, count())
		logged := crChanges(t, owner, cr.ID)
		last := logged[len(logged)-1]
		assert.Equal(t, "update", last.Action)
		assert.Equal(t, map[string]any{"as": "team", "team": "orders", "status": "pending", "decided_by": nil, "decided_by_name": nil,
			"decided_at": nil, "conditions": []any{}, "reason": nil}, last.Before["approval"])
		approval := last.After["approval"].(map[string]any)
		assert.Equal(t, "approve_with_conditions", approval["status"])
		assert.Equal(t, "orders-editor", approval["decided_by_name"])
		assert.Equal(t, []any{map[string]any{"id": "team-orders-1", "text": "Notify on-call"}}, approval["conditions"])
		assert.Equal(t, "submitted", last.After["status"])
		assert.Equal(t, last.Before["version"], last.After["version"])
		assert.NotContains(t, last.After, "required_approvals")
		assert.NotContains(t, last.After, "requester_teams")

		decide(t, orders, cr.ID, decision("team", "orders", "reject", nil, "Changed"))
		require.Equal(t, n+2, count())
		logged = crChanges(t, owner, cr.ID)
		last = logged[len(logged)-1]
		assert.Equal(t, "approve_with_conditions", last.Before["approval"].(map[string]any)["status"])
		assert.Equal(t, "reject", last.After["approval"].(map[string]any)["status"])

		for _, refused := range []struct {
			w      writer
			status int
			body   string
		}{
			{shop, http.StatusForbidden, decision("team", "orders", "approve", nil, "")},
			{shop, http.StatusUnprocessableEntity, decision("team", "shop", "reject", nil, "")},
			{shop, http.StatusUnprocessableEntity, decision("team", "shop", "reject", nil, "AKIAABCDEFGHIJKLMNOP")},
		} {
			refused.w.expect(t, refused.status, http.MethodPost, crURL(cr.ID, "/decisions"), "", refused.body, nil)
			assert.Equal(t, n+2, count())
		}

		decide(t, cab, cr.ID, decision("cab", "", "approve", nil, "Accepted"))
		require.Equal(t, n+3, count())
		logged = crChanges(t, owner, cr.ID)
		last = logged[len(logged)-1]
		assert.Equal(t, "submitted", last.Before["status"])
		assert.Equal(t, "approved", last.After["status"])
		assert.Equal(t, last.Before["version"].(float64)+1, last.After["version"])
		assert.Equal(t, "approve", last.After["approval"].(map[string]any)["status"])
		assert.Equal(t, "cab", last.After["approval"].(map[string]any)["as"])
		assert.NotContains(t, last.After["approval"], "team")

		refused := orders.send(t, http.MethodPost, crURL(cr.ID, "/decisions"), "", decision("team", "orders", "approve", nil, ""))
		assert.Equal(t, http.StatusConflict, refused.Code)
		assert.Equal(t, n+3, count())
	})

	t.Run("secrets", func(t *testing.T) {
		cr := submitted(t, "Secrets", "db-host")
		logs.Reset()
		for _, tt := range []struct {
			body, location, value string
		}{
			{decision("team", "orders", "approve_with_conditions", []string{"https://u:p@host"}, ""), "body.conditions[0]", "u:p@host"},
			{decision("team", "orders", "reject", nil, "key AKIAABCDEFGHIJKLMNOP"), "body.reason", "AKIA"},
		} {
			rec := orders.send(t, http.MethodPost, crURL(cr.ID, "/decisions"), "", tt.body)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			var p problemBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/secret-detected", p.Type)
			assert.Equal(t, []string{tt.location}, p.locations())
			assert.NotContains(t, rec.Body.String(), tt.value)
			assert.NotContains(t, logs.String(), tt.value)
		}
		assert.Zero(t, countRows(t, owner, "SELECT count(*) FROM cr_decisions WHERE cr_id = $1", cr.ID))
		assert.Len(t, crChanges(t, owner, cr.ID), 2, "create and submit only")
	})

	t.Run("awaiting me", func(t *testing.T) {
		cr := submitted(t, "Awaiting", "db-host")
		listed := func(w writer) []int64 {
			t.Helper()
			var ids []int64
			cursor := ""
			for range 100 {
				path := crPath + "?awaiting=me&limit=2"
				if cursor != "" {
					path += "&cursor=" + url.QueryEscape(cursor)
				}
				var page model.ChangeRequestPage
				w.expect(t, http.StatusOK, http.MethodGet, path, "", "", &page)
				for _, item := range page.Items {
					assert.Equal(t, "submitted", item.Status)
					ids = append(ids, item.ID)
				}
				if page.NextCursor == nil {
					break
				}
				cursor = *page.NextCursor
			}
			return ids
		}
		assert.Contains(t, listed(shop), cr.ID)
		assert.Contains(t, listed(cab), cr.ID)
		assert.NotContains(t, listed(requester), cr.ID)
		assert.NotContains(t, listed(requesterWithRights), cr.ID, "never the requester's own CR")
		assert.NotContains(t, listed(viewer), cr.ID, "a viewer of orders decides nothing")
		var page model.ChangeRequestPage
		rec := service.expect(t, http.StatusOK, http.MethodGet, crPath+"?awaiting=me", "", "", &page)
		assert.Empty(t, page.Items)
		assert.Contains(t, rec.Body.String(), `"items":[]`)

		decide(t, shop, cr.ID, decision("team", "shop", "approve", nil, ""))
		assert.NotContains(t, listed(shop), cr.ID, "shop has decided")
		assert.Contains(t, listed(orders), cr.ID)
		assert.Contains(t, listed(cab), cr.ID)

		decide(t, cab, cr.ID, decision("cab", "", "approve", nil, "orders is pending"))
		assert.NotContains(t, listed(cab), cr.ID, "the CAB has decided")
		assert.NotContains(t, listed(orders), cr.ID, "no longer submitted")

		other := submitted(t, "Awaiting combined", "cache-host")
		var filtered model.ChangeRequestPage
		billing.expect(t, http.StatusOK, http.MethodGet, crPath+"?awaiting=me&status=submitted&environment=prod&team=infra", "", "", &filtered)
		var ids []int64
		for _, item := range filtered.Items {
			assert.Equal(t, []string{"cache-host"}, item.Targets, "billing is required only on cache-host")
			ids = append(ids, item.ID)
		}
		assert.Contains(t, ids, other.ID)
		billing.expect(t, http.StatusOK, http.MethodGet, crPath+"?awaiting=me&status=draft", "", "", &filtered)
		assert.Empty(t, filtered.Items)

		p := expectProblem(t, shop, http.StatusUnprocessableEntity, http.MethodGet, crPath+"?awaiting=you", "", "", "/problems/validation")
		assert.Equal(t, []string{"query.awaiting"}, p.locations())
	})

	t.Run("conditions", func(t *testing.T) {
		cr := submitted(t, "Conditions", "db-host")
		decide(t, orders, cr.ID, decision("team", "orders", "approve_with_conditions", []string{" Deploy after 18:00 ", "Notify the orders on-call"}, ""))
		got := decide(t, cab, cr.ID, decision("cab", "", "approve_with_conditions", []string{"Run the smoke tests"}, "shop is pending"))
		assert.Equal(t, "approved", got.Status)
		assert.Equal(t, []model.CRCondition{
			{ID: "cab-1", Text: "Run the smoke tests", SetBy: "cab", As: "cab"},
			{ID: "team-orders-1", Text: "Deploy after 18:00", SetBy: "orders-editor", As: "team", Team: ptr("orders")},
			{ID: "team-orders-2", Text: "Notify the orders on-call", SetBy: "orders-editor", As: "team", Team: ptr("orders")},
		}, got.Conditions)
		assert.Equal(t, []model.ApprovalCondition{{ID: "cab-1", Text: "Run the smoke tests"}}, got.RequiredApprovals[0].Conditions)
		read := crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, got.Conditions, read.Conditions)
	})

	t.Run("cancel keeps the approvals", func(t *testing.T) {
		cr := submitted(t, "Cancel", "db-host")
		decide(t, orders, cr.ID, decision("team", "orders", "approve", nil, ""))
		cancelled := crExpect(t, requester, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"),
			strconv.Quote(strconv.Itoa(cr.Version)), transition("cancelled"))
		assert.Equal(t, []approver{{"cab", "", "pending"}, {"team", "orders", "approve"}, {"team", "shop", "pending"}}, approvers(cancelled))
		expectProblem(t, cab, http.StatusConflict, http.MethodPost, crURL(cr.ID, "/decisions"), "",
			decision("cab", "", "approve", nil, "late"), "/problems/decision-closed")
	})
}

// TestApprovalsMigration applies 00010_cr_approvals.sql over a CR submitted before it, which gets
// a CAB approval, rolls it back and applies it again.
func TestApprovalsMigration(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("pgx", startEmptyPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 9)
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, `
		INSERT INTO change_requests (status, title, description, environment, planned_start, planned_end, implementation_plan,
			rollback_plan, requester, requester_name, submitted_at)
		VALUES ('submitted', 's', 'd', 'prod', now(), now() + interval '1 hour', 'i', 'r', 'sub', 'name', now()),
			('draft', 'd', 'd', 'prod', now(), now() + interval '1 hour', 'i', 'r', 'sub', 'name', NULL),
			('approved', 'a', 'd', 'prod', now(), now() + interval '1 hour', 'i', 'r', 'sub', 'name', now())`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 10)
	require.NoError(t, err)
	var rows []string
	r, err := sqlDB.QueryContext(ctx, `SELECT c.status || ':' || a.approver_kind FROM cr_required_approvals a
		JOIN change_requests c ON c.id = a.cr_id ORDER BY c.id`)
	require.NoError(t, err)
	for r.Next() {
		var s string
		require.NoError(t, r.Scan(&s))
		rows = append(rows, s)
	}
	require.NoError(t, r.Err())
	assert.Equal(t, []string{"submitted:cab"}, rows, "only submitted CRs get a CAB approval")
	var teams sql.NullString
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT requester_teams::text FROM change_requests WHERE status = 'submitted'").Scan(&teams))
	assert.False(t, teams.Valid, "existing CRs have no requester teams")

	_, err = sqlDB.ExecContext(ctx, "INSERT INTO cr_required_approvals (cr_id, approver_kind, team_id) SELECT id, 'cab', 'x' FROM change_requests LIMIT 1")
	require.Error(t, err, "the CAB has no team")
	_, err = sqlDB.ExecContext(ctx, "INSERT INTO cr_required_approvals (cr_id, approver_kind) SELECT id, 'cab' FROM change_requests WHERE status = 'submitted'")
	require.Error(t, err, "one row per approver")

	_, err = provider.Down(ctx)
	require.NoError(t, err)
	var n int
	require.NoError(t, sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_name IN ('cr_required_approvals', 'cr_decisions')`).Scan(&n))
	assert.Zero(t, n)
	_, err = provider.UpTo(ctx, 10)
	require.NoError(t, err)
}
