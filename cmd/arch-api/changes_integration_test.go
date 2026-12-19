//go:build integration

package main

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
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

const crPath = "/api/v1/change-requests"

// crBody is a valid create body in environment for targets, planned to start at start.
func crBody(title, environment string, start time.Time, targets ...string) string {
	b, _ := json.Marshal(map[string]any{
		"title": title, "description": "Roll out " + title, "environment": environment, "targets": targets,
		"planned_start": start.Format(time.RFC3339), "planned_end": start.Add(time.Hour).Format(time.RFC3339),
		"implementation_plan": "helm upgrade", "rollback_plan": "helm rollback",
	})
	return string(b)
}

// crExpect sends a CR request, requires status and, on success, decodes the CR and checks what
// holds for every CR this version returns ([ADR-0017]): the internal provider, a normal change and
// no external URL.
func crExpect(t *testing.T, w writer, status int, method, path, ifMatch, body string) model.ChangeRequestDetail {
	t.Helper()
	rec := w.expect(t, status, method, path, ifMatch, body, nil)
	var out model.ChangeRequestDetail
	if status >= 300 {
		return out
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	checkCR(t, rec.Body.Bytes())
	assert.Equal(t, strconv.Quote(strconv.Itoa(out.Version)), rec.Header().Get("ETag"))
	return out
}

func checkCR(t *testing.T, raw []byte) {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	assert.Equal(t, "internal", m["provider"])
	assert.Equal(t, "normal", m["change_type"])
	assert.Contains(t, m, "external_url")
	assert.Nil(t, m["external_url"])
}

func crURL(id int64, suffix string) string {
	return crPath + "/" + strconv.FormatInt(id, 10) + suffix
}

func transition(to string) string { return `{"to":"` + to + `"}` }

func expectProblem(t *testing.T, w writer, status int, method, path, ifMatch, body, problemType string) problemBody {
	t.Helper()
	var p problemBody
	w.expect(t, status, method, path, ifMatch, body, &p)
	assert.Equal(t, problemType, p.Type)
	return p
}

// crChange is one change_log row of a CR, with its before and after.
type crChange struct {
	Action string
	Before map[string]any
	After  map[string]any
}

func crChanges(t *testing.T, pool *pgxpool.Pool, id int64) []crChange {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT action, before, after FROM change_log
		WHERE entity = 'change_request' AND entity_key = $1 ORDER BY id`, strconv.FormatInt(id, 10))
	require.NoError(t, err)
	defer rows.Close()
	var out []crChange
	for rows.Next() {
		var c crChange
		require.NoError(t, rows.Scan(&c.Action, &c.Before, &c.After))
		out = append(out, c)
	}
	require.NoError(t, rows.Err())
	return out
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), query, args...).Scan(&n))
	return n
}

// mergedImpact is the union per side, at minimum distance, of GET /impact for each target, without
// the targets, ordered by (distance, id).
func mergedImpact(t *testing.T, c client, environment string, targets ...string) (up, down []reachedNode) {
	t.Helper()
	merge := func(best map[string]int, entries []model.ImpactEntry) {
		for _, e := range entries {
			if slices.Contains(targets, e.Node.ID) {
				continue
			}
			if d, ok := best[e.Node.ID]; !ok || e.Distance < d {
				best[e.Node.ID] = e.Distance
			}
		}
	}
	ups, downs := map[string]int{}, map[string]int{}
	for _, id := range targets {
		imp := impactOf(t, c, "/api/v1/impact/"+environment+"/"+id, defaultFollowed)
		merge(ups, imp.Upstream)
		merge(downs, imp.Downstream)
	}
	sorted := func(m map[string]int) []reachedNode {
		out := []reachedNode{}
		for id, d := range m {
			out = append(out, reachedNode{id, d})
		}
		slices.SortFunc(out, func(a, b reachedNode) int {
			return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.ID, b.ID))
		})
		return out
	}
	return sorted(ups), sorted(downs)
}

func snapshotNodes(entries []model.SnapshotEntry) []reachedNode {
	out := []reachedNode{}
	for _, e := range entries {
		out = append(out, reachedNode{e.Node.ID, e.Distance})
	}
	return out
}

// TestChangeRequest runs the change request API as the runtime role arch_app against a real
// PostgreSQL 16, on the impact criterion graph. Needs podman or docker:
// go test -tags integration -count=1 -run 'TestChangeRequest' ./cmd/arch-api/
func TestChangeRequest(t *testing.T) {
	ctx := context.Background()
	ownerDSN, appDSN := startPostgres(t)
	owner := newPool(t, ownerDSN)
	app := newPool(t, appDSN)
	logs := &bytes.Buffer{}
	engine, realm, key, metrics := newEngineMetrics(t, app, logs)
	uid := impactGraph(ctx, t, owner)

	token := func(sub string, teams []string, roles ...string) writer {
		c := realm.Claims(time.Now(), roles...)
		c["sub"], c["preferred_username"] = sub+"-sub", sub
		if teams != nil {
			c["teams"] = teams
		}
		return writer{engine: engine, token: authtest.Sign(t, key, c)}
	}
	orders := token("orders-editor", []string{"orders"}, "editor")
	billing := token("billing-editor", []string{"billing"}, "editor")
	viewer := token("viewer", nil, "viewer")
	admin := token("admin", nil, "admin")
	reader := client{engine: engine, token: viewer.token}
	start := time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC)

	t.Run("create a draft", func(t *testing.T) {
		before := lastChangeID(t, owner)
		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Upgrade orders-api", "prod", start, "orders-api"))
		assert.Equal(t, "draft", cr.Status)
		assert.Equal(t, 1, cr.Version)
		assert.Equal(t, "CR-"+strconv.FormatInt(cr.ID, 10), cr.DisplayID)
		assert.Nil(t, cr.Snapshot)
		assert.Nil(t, cr.SubmittedAt)
		assert.Equal(t, []string{"orders-api"}, cr.Targets)
		assert.Equal(t, "orders-editor-sub", cr.Requester)
		assert.Equal(t, "orders-editor", cr.RequesterName)
		assert.True(t, cr.PlannedStart.Equal(start))

		rows := changesSince(t, owner, before)
		require.Len(t, rows, 1)
		assert.Equal(t, "change_request "+strconv.FormatInt(cr.ID, 10)+" create orders-editor",
			rows[0].Entity+" "+rows[0].EntityKey+" "+rows[0].Action+" "+rows[0].ActorName)
		logged := crChanges(t, owner, cr.ID)
		require.Len(t, logged, 1)
		assert.Nil(t, logged[0].Before)
		assert.Equal(t, "Upgrade orders-api", logged[0].After["title"])
		assert.NotContains(t, logged[0].After, "snapshot")

		rec := viewer.expect(t, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "", nil)
		checkCR(t, rec.Body.Bytes())
		assert.Contains(t, rec.Body.String(), `"snapshot":null`)
	})

	t.Run("who may create", func(t *testing.T) {
		before := lastChangeID(t, owner)
		body := crBody("Who may create", "prod", start, "orders-api")
		p := expectProblem(t, billing, http.StatusForbidden, http.MethodPost, crPath, "", body, "/problems/forbidden")
		assert.Equal(t, "requires an editor of a team that owns a target, or an admin", p.Detail)
		p = expectProblem(t, viewer, http.StatusForbidden, http.MethodPost, crPath, "", body, "/problems/forbidden")
		assert.Equal(t, "requires role editor", p.Detail)
		assert.Empty(t, changesSince(t, owner, before), "no row for a refused create")

		cr := crExpect(t, admin, http.StatusCreated, http.MethodPost, crPath, "", body)
		assert.Equal(t, "admin-sub", cr.Requester)
		assert.Len(t, changesSince(t, owner, before), 1)
	})

	t.Run("validation", func(t *testing.T) {
		before := lastChangeID(t, owner)
		for name, tt := range map[string]struct {
			body     string
			location string
		}{
			"no target":           {crBody("x", "prod", start), "body.targets"},
			"unknown environment": {crBody("x", "nope", start, "orders-api"), "body.environment"},
			"end before start": {strings.Replace(crBody("x", "prod", start, "orders-api"),
				start.Add(time.Hour).Format(time.RFC3339), start.Add(-time.Hour).Format(time.RFC3339), 1), "body.planned_end"},
			"target not in the environment": {crBody("x", "dev", start, "web-shop"), "body.targets[0]"},
		} {
			p := expectProblem(t, admin, http.StatusUnprocessableEntity, http.MethodPost, crPath, "", tt.body, "/problems/validation")
			assert.Equal(t, []string{tt.location}, p.locations(), name)
		}
		p := expectProblem(t, admin, http.StatusUnprocessableEntity, http.MethodPost, crPath, "",
			crBody("x", "prod", start, "orders-api", "orders-api"), "/problems/validation")
		assert.Equal(t, []string{"body.targets"}, p.locations())
		assert.Equal(t, "duplicate target", p.Errors[0].Message)
		p = expectProblem(t, admin, http.StatusUnprocessableEntity, http.MethodPost, crPath, "",
			crBody("x", "dev", start, "web-shop"), "/problems/validation")
		assert.Equal(t, "target not found", p.Errors[0].Message)
		assert.Empty(t, changesSince(t, owner, before))
	})

	t.Run("submit freezes the merged impact", func(t *testing.T) {
		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Two targets", "prod", start, "orders-api", "cycle-a"))
		assert.Equal(t, []string{"cycle-a", "orders-api"}, cr.Targets, "sorted")
		wantUp, wantDown := mergedImpact(t, reader, "prod", "orders-api", "cycle-a")
		assert.NotEmpty(t, wantUp)
		assert.NotEmpty(t, wantDown)

		observed := impactCount(t, metrics, "both", "ok")
		got := crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		assert.Equal(t, "submitted", got.Status)
		assert.Equal(t, observed+uint64(len(cr.Targets)), impactCount(t, metrics, "both", "ok"), "one observation per target")
		assert.Equal(t, 2, got.Version)
		require.NotNil(t, got.Snapshot)
		require.NotNil(t, got.SubmittedAt)
		assert.True(t, got.SubmittedAt.Equal(got.Snapshot.TakenAt))
		assert.Equal(t, wantUp, snapshotNodes(got.Snapshot.Upstream))
		assert.Equal(t, wantDown, snapshotNodes(got.Snapshot.Downstream))
		assert.False(t, got.Snapshot.ModelChangedSince)

		var counts model.CriticalityCounts
		byTeam := map[string]model.ImpactCount{}
		for _, e := range got.Snapshot.Upstream {
			switch {
			case e.Node.Criticality == nil:
				counts.NotSet++
			case *e.Node.Criticality == "critical":
				counts.Critical++
			case *e.Node.Criticality == "high":
				counts.High++
			case *e.Node.Criticality == "medium":
				counts.Medium++
			case *e.Node.Criticality == "low":
				counts.Low++
			}
			c := byTeam[e.Node.Owner]
			c.Upstream++
			byTeam[e.Node.Owner] = c
		}
		for _, e := range got.Snapshot.Downstream {
			c := byTeam[e.Node.Owner]
			c.Downstream++
			byTeam[e.Node.Owner] = c
		}
		assert.Equal(t, counts, got.Snapshot.CriticalityCounts)
		assert.Equal(t, byTeam, got.Snapshot.ByTeam)
		assert.Equal(t, model.CriticalityCounts{High: 1, Medium: 1}, got.Snapshot.CriticalityCounts, "cycle-b high, web-shop medium (retired)")
		assert.Equal(t, ptr("high"), got.Snapshot.HighestCriticality)

		var raw string
		require.NoError(t, owner.QueryRow(ctx, "SELECT payload::text FROM cr_impact_snapshots WHERE cr_id = $1", cr.ID).Scan(&raw))
		assert.NotContains(t, raw, "not-returned", "no other attribute is stored")
		assert.NotContains(t, raw, "model_changed_since")
		assert.NotContains(t, raw, "via")

		logged := crChanges(t, owner, cr.ID)
		require.Len(t, logged, 2)
		assert.Equal(t, "update", logged[1].Action)
		assert.Equal(t, "draft", logged[1].Before["status"])
		assert.Equal(t, "submitted", logged[1].After["status"])
		assert.NotContains(t, logged[1].After, "snapshot")

		expectProblem(t, orders, http.StatusConflict, http.MethodPatch, crURL(cr.ID, ""), `"2"`, `{"title":"Late edit"}`, "/problems/invalid-transition")
		read := crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, got.Snapshot.Upstream, read.Snapshot.Upstream)
	})

	t.Run("deleted target", func(t *testing.T) {
		_, err := owner.Exec(ctx, "INSERT INTO nodes (environment, id, type, name, owner, source) VALUES ('prod', 'temp-api', 'service', 'Temp', 'orders', 'import')")
		require.NoError(t, err)
		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Deleted target", "prod", start, "temp-api", "orders-api"))
		_, err = owner.Exec(ctx, "DELETE FROM nodes WHERE environment = 'prod' AND id = 'temp-api'")
		require.NoError(t, err)

		read := crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, []string{"orders-api", "temp-api"}, read.Targets)
		p := expectProblem(t, orders, http.StatusUnprocessableEntity, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`,
			transition("submitted"), "/problems/validation")
		require.Len(t, p.Errors, 1)
		assert.Equal(t, "body.targets[1]", p.Errors[0].Location)
		assert.Equal(t, "target not found", p.Errors[0].Message)
		read = crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "")
		assert.Equal(t, "draft", read.Status)
		assert.Equal(t, 1, read.Version)
		assert.Zero(t, countRows(t, owner, "SELECT count(*) FROM cr_impact_snapshots WHERE cr_id = $1", cr.ID))
	})

	t.Run("model changed since", func(t *testing.T) {
		_, err := owner.Exec(ctx, `
			INSERT INTO nodes (environment, id, type, name, owner, source) VALUES ('dev', 'orders-db', 'database', 'Orders DB', 'orders', 'import');
			INSERT INTO edges (environment, type, from_id, to_id, source) VALUES ('dev', 'stores_data_in', 'orders-api', 'orders-db', 'import')`)
		require.NoError(t, err)
		var devEdge string
		require.NoError(t, owner.QueryRow(ctx, "SELECT uid::text FROM edges WHERE environment = 'dev' AND type = 'stores_data_in'").Scan(&devEdge))

		first := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Drift prod", "prod", start, "orders-api"))
		first = crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(first.ID, "/transitions"), `"1"`, transition("submitted"))
		assert.False(t, first.Snapshot.ModelChangedSince)
		assert.False(t, crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(first.ID, ""), "", "").Snapshot.ModelChangedSince)

		admin.expect(t, http.StatusOK, http.MethodPatch, "/api/v1/edges/"+uid["calls:web-shop>orders-api"], `"1"`,
			`{"attributes":{"protocol":"https"}}`, nil)
		assert.True(t, crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(first.ID, ""), "", "").Snapshot.ModelChangedSince,
			"a prod edge changed after the snapshot")

		second := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Drift dev", "prod", start, "orders-api"))
		second = crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(second.ID, "/transitions"), `"1"`, transition("submitted"))
		admin.expect(t, http.StatusOK, http.MethodPatch, "/api/v1/edges/"+devEdge, `"1"`, `{"attributes":{"port":5432}}`, nil)
		assert.False(t, crExpect(t, viewer, http.StatusOK, http.MethodGet, crURL(second.ID, ""), "", "").Snapshot.ModelChangedSince,
			"a dev edge is another environment")
	})

	t.Run("withdraw and resubmit", func(t *testing.T) {
		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Withdraw", "prod", start, "orders-db"))
		submitted := crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		withdrawn := crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"2"`, transition("draft"))
		assert.Equal(t, "draft", withdrawn.Status)
		assert.Nil(t, withdrawn.Snapshot)
		assert.Nil(t, withdrawn.SubmittedAt)
		assert.Equal(t, 3, withdrawn.Version)

		edited := crExpect(t, orders, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), `"3"`, `{"title":"Withdraw, edited","external_ref":"CHG-7"}`)
		assert.Equal(t, 4, edited.Version)
		assert.Equal(t, ptr("CHG-7"), edited.ExternalRef)
		same := crExpect(t, orders, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), `"4"`, `{"title":"Withdraw, edited"}`)
		assert.Equal(t, 4, same.Version, "a patch that changes nothing")
		cleared := crExpect(t, orders, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), `"4"`, `{"external_ref":null}`)
		assert.Nil(t, cleared.ExternalRef)

		resubmitted := crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"5"`, transition("submitted"))
		require.NotNil(t, resubmitted.Snapshot)
		assert.True(t, resubmitted.Snapshot.TakenAt.After(submitted.Snapshot.TakenAt))
		assert.Equal(t, 2, countRows(t, owner, "SELECT count(*) FROM cr_impact_snapshots WHERE cr_id = $1", cr.ID))

		var actions []string
		for _, c := range crChanges(t, owner, cr.ID) {
			actions = append(actions, fmt.Sprintf("%s %v>%v", c.Action, c.Before["status"], c.After["status"]))
		}
		assert.Equal(t, []string{"create <nil>>draft", "update draft>submitted", "update submitted>draft", "update draft>draft",
			"update draft>draft", "update draft>submitted"}, actions, "one row per change, none for the no-op patch")
	})

	t.Run("cancel", func(t *testing.T) {
		draft := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Cancel draft", "prod", start, "orders-api"))
		cancelled := crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(draft.ID, "/transitions"), `"1"`, transition("cancelled"))
		assert.Equal(t, "cancelled", cancelled.Status)
		assert.Nil(t, cancelled.Snapshot)

		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Cancel submitted", "prod", start, "orders-api"))
		crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		cancelled = crExpect(t, orders, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"2"`, transition("cancelled"))
		assert.Equal(t, "cancelled", cancelled.Status)
		assert.NotNil(t, cancelled.Snapshot, "the frozen impact stays readable")

		for _, to := range []string{"draft", "submitted", "cancelled"} {
			expectProblem(t, orders, http.StatusConflict, http.MethodPost, crURL(cr.ID, "/transitions"), `"3"`, transition(to), "/problems/invalid-transition")
		}
		expectProblem(t, orders, http.StatusConflict, http.MethodPost, crURL(draft.ID, "/transitions"), `"2"`, transition("draft"), "/problems/invalid-transition")
	})

	t.Run("preconditions and order of errors", func(t *testing.T) {
		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Preconditions", "prod", start, "orders-api"))
		for _, w := range [][3]string{
			{http.MethodPatch, crURL(cr.ID, ""), `{"title":"x"}`},
			{http.MethodPost, crURL(cr.ID, "/transitions"), transition("submitted")},
		} {
			expectProblem(t, orders, http.StatusPreconditionRequired, w[0], w[1], "", w[2], "/problems/precondition-required")
			for _, stale := range []string{`"2"`, `*`, `W/"1"`, `1`} {
				expectProblem(t, orders, http.StatusPreconditionFailed, w[0], w[1], stale, w[2], "/problems/stale")
			}
			expectProblem(t, billing, http.StatusForbidden, w[0], w[1], "", w[2], "/problems/forbidden")
			p := expectProblem(t, orders, http.StatusNotFound, w[0], strings.Replace(w[1], strconv.FormatInt(cr.ID, 10), "999999", 1), "", w[2],
				"/problems/not-found")
			assert.Equal(t, "change request not found", p.Detail)
		}
		expectProblem(t, viewer, http.StatusNotFound, http.MethodGet, crPath+"/999999", "", "", "/problems/not-found")

		p := expectProblem(t, billing, http.StatusForbidden, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("cancelled"), "/problems/forbidden")
		assert.Equal(t, "requires the requester, an editor of a target's owner team, or an admin", p.Detail)
		otherOrders := token("other-orders-editor", []string{"orders"}, "editor")
		crExpect(t, otherOrders, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), `"1"`, `{"title":"By a target team editor"}`)
		requesterElsewhere := token("orders-editor", []string{"billing"}, "editor")
		crExpect(t, requesterElsewhere, http.StatusOK, http.MethodPatch, crURL(cr.ID, ""), `"2"`, `{"title":"By the requester"}`)
	})

	t.Run("secret in a free-text field", func(t *testing.T) {
		before := lastChangeID(t, owner)
		crs := countRows(t, owner, "SELECT count(*) FROM change_requests")
		logs.Reset()
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(crBody("Secret", "prod", start, "orders-api")), &body))
		body["rollback_plan"] = "restore from postgres://u:p@host/db"
		b, err := json.Marshal(body)
		require.NoError(t, err)

		rec := orders.send(t, http.MethodPost, crPath, "", string(b))
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		var p problemBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/secret-detected", p.Type)
		assert.Equal(t, []string{"body.rollback_plan"}, p.locations())
		assert.NotContains(t, rec.Body.String(), "u:p@host")
		assert.NotEmpty(t, logs.String(), "the request was logged")
		assert.NotContains(t, logs.String(), "u:p@host")
		assert.Empty(t, changesSince(t, owner, before))
		assert.Equal(t, crs, countRows(t, owner, "SELECT count(*) FROM change_requests"))

		cr := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Secret patch", "prod", start, "orders-api"))
		rec = orders.send(t, http.MethodPatch, crURL(cr.ID, ""), `"1"`, `{"external_ref":"AKIAABCDEFGHIJKLMNOP","description":"ok"}`)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, []string{"body.external_ref"}, p.locations())
		assert.NotContains(t, rec.Body.String(), "AKIA")
	})

	t.Run("list filters and paging", func(t *testing.T) {
		at := func(month time.Month) time.Time { return time.Date(2031, month, 1, 8, 0, 0, 0, time.UTC) }
		submit := func(w writer, body string) model.ChangeRequestDetail {
			cr := crExpect(t, w, http.StatusCreated, http.MethodPost, crPath, "", body)
			return crExpect(t, w, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
		}
		march := submit(orders, crBody("March", "prod", at(time.March), "orders-api"))
		april := submit(orders, crBody("April", "prod", at(time.April), "orders-db", "web-shop"))
		shopOnly := submit(admin, crBody("Shop only", "prod", at(time.May), "web-shop"))
		draft := crExpect(t, orders, http.StatusCreated, http.MethodPost, crPath, "", crBody("Draft", "prod", at(time.June), "orders-api"))
		dev := submit(orders, crBody("Dev", "dev", at(time.July), "orders-api"))

		var page model.ChangeRequestPage
		rec := viewer.expect(t, http.StatusOK, http.MethodGet, crPath+"?environment=prod&team=orders&status=submitted", "", "", &page)
		var raw struct {
			Items []json.RawMessage `json:"items"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		for _, item := range raw.Items {
			checkCR(t, item)
		}
		var ids []int64
		for _, cr := range page.Items {
			ids = append(ids, cr.ID)
			assert.Equal(t, "submitted", cr.Status)
			assert.Equal(t, "prod", cr.Environment)
		}
		assert.True(t, slices.IsSortedFunc(page.Items, func(a, b model.ChangeRequest) int {
			return cmp.Or(b.PlannedStart.Compare(a.PlannedStart), cmp.Compare(b.ID, a.ID))
		}), "planned_start desc, then id desc")
		assert.Less(t, slices.Index(ids, april.ID), slices.Index(ids, march.ID))
		assert.Contains(t, ids, march.ID)
		for _, excluded := range []int64{shopOnly.ID, draft.ID, dev.ID} {
			assert.NotContains(t, ids, excluded)
		}
		assert.Nil(t, page.NextCursor)

		var paged []int64
		cursor := ""
		for range 100 {
			path := crPath + "?environment=prod&team=orders&status=submitted&limit=1"
			if cursor != "" {
				path += "&cursor=" + url.QueryEscape(cursor)
			}
			var p model.ChangeRequestPage
			viewer.expect(t, http.StatusOK, http.MethodGet, path, "", "", &p)
			require.LessOrEqual(t, len(p.Items), 1)
			for _, cr := range p.Items {
				paged = append(paged, cr.ID)
			}
			if p.NextCursor == nil {
				break
			}
			cursor = *p.NextCursor
		}
		assert.Equal(t, ids, paged, "limit=1 pages through the same list")

		viewer.expect(t, http.StatusOK, http.MethodGet, crPath+"?team=nobody", "", "", &page)
		assert.Empty(t, page.Items)
		p := expectProblem(t, viewer, http.StatusUnprocessableEntity, http.MethodGet, crPath+"?environment=nope", "", "", "/problems/validation")
		assert.Equal(t, []string{"query.environment"}, p.locations())
		p = expectProblem(t, viewer, http.StatusUnprocessableEntity, http.MethodGet, crPath+"?cursor=zzz", "", "", "/problems/validation")
		assert.Equal(t, []string{"query.cursor"}, p.locations())
	})

	t.Run("change_log stays append-only after 00009", func(t *testing.T) {
		for _, stmt := range []string{"UPDATE change_log SET actor = 'x'", "DELETE FROM change_log"} {
			_, err := app.Exec(ctx, stmt)
			assert.Equal(t, "42501", sqlstate(err), "arch_app: %s", stmt)
		}
		_, err := app.Exec(ctx, `INSERT INTO change_log (actor, actor_name, actor_kind, source, entity, entity_key, action, after)
			VALUES ('s', 'n', 'user', 'ui', 'change_request', '1', 'update', '{}')`)
		require.NoError(t, err)
		for _, stmt := range []string{"UPDATE cr_impact_snapshots SET payload = '{}'", "DELETE FROM cr_impact_snapshots", "DELETE FROM change_requests"} {
			_, err := app.Exec(ctx, stmt)
			assert.Equal(t, "42501", sqlstate(err), "arch_app: %s", stmt)
		}
	})
}

// TestChangeRequestSubmitPerformance submits a CR with 5 targets on the 2,000-node / 10,000-edge
// graph of TestImpactPerformance, as arch_app ([NFR-005]: under 2 s).
func TestChangeRequestSubmitPerformance(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	admin := writer{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "admin"))}
	performanceGraph(ctx, t, owner)

	start := time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC)
	cr := crExpect(t, admin, http.StatusCreated, http.MethodPost, crPath, "",
		crBody("Five targets", "uat", start, "node-0", "node-1", "node-2", "node-3", "node-4"))
	admin.expect(t, http.StatusOK, http.MethodGet, crURL(cr.ID, ""), "", "", nil) // warms the pool's connection

	began := time.Now()
	got := crExpect(t, admin, http.StatusOK, http.MethodPost, crURL(cr.ID, "/transitions"), `"1"`, transition("submitted"))
	elapsed := time.Since(began)
	assert.Less(t, elapsed, 2*time.Second, "[NFR-005]")
	require.NotNil(t, got.Snapshot)
	t.Logf("submit of 5 targets (2,000 nodes, 10,000 edges): %s, %d upstream, %d downstream",
		elapsed, len(got.Snapshot.Upstream), len(got.Snapshot.Downstream))
	assert.Greater(t, len(got.Snapshot.Upstream), 1000)
	for _, e := range slices.Concat(got.Snapshot.Upstream, got.Snapshot.Downstream) {
		assert.NotContains(t, cr.Targets, e.Node.ID, "no target is listed")
	}
}

// TestChangeRequestMigrationRollback applies 00009_change_requests.sql, rolls it back, and applies
// it again: Down removes the tables and narrows the change_log entity check, and Up is repeatable.
func TestChangeRequestMigrationRollback(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("pgx", startEmptyPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	tables := func() int {
		var n int
		require.NoError(t, sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables
			WHERE table_name IN ('change_requests', 'cr_targets', 'cr_impact_snapshots')`).Scan(&n))
		return n
	}
	insert := `INSERT INTO change_log (actor, actor_name, actor_kind, source, entity, entity_key, action, after)
		VALUES ('s', 'n', 'user', 'ui', 'change_request', '1', 'create', '{}')`

	_, err = provider.UpTo(ctx, 9)
	require.NoError(t, err)
	assert.Equal(t, 3, tables())

	_, err = provider.Down(ctx)
	require.NoError(t, err)
	v, err := provider.GetDBVersion(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(8), v)
	assert.Zero(t, tables())
	_, err = sqlDB.ExecContext(ctx, insert)
	require.Error(t, err, "the entity check is narrowed again")

	_, err = provider.UpTo(ctx, 9)
	require.NoError(t, err)
	assert.Equal(t, 3, tables())
	_, err = sqlDB.ExecContext(ctx, insert)
	require.NoError(t, err)
}
