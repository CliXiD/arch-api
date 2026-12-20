//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/auth/authtest"
	"github.com/CliXiD/arch-api/internal/model"
)

// historyRow is one change_log row the test inserts as the owner, with a fixed time.
type historyRow struct {
	name                                        string
	at                                          time.Time
	actor, actorName, actorKind, source, entity string
	entityKey, action, after                    string
}

// insertHistory inserts rows in order and returns their ids by name.
func insertHistory(t *testing.T, owner *pgxpool.Pool, rows []historyRow) map[string]int64 {
	t.Helper()
	ids := map[string]int64{}
	for _, r := range rows {
		var id int64
		require.NoError(t, owner.QueryRow(context.Background(), `
			INSERT INTO change_log (at, actor, actor_name, actor_kind, source, entity, entity_key, action, after)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb) RETURNING id`,
			r.at, r.actor, r.actorName, r.actorKind, r.source, r.entity, r.entityKey, r.action, r.after).Scan(&id))
		ids[r.name] = id
	}
	return ids
}

// historyPage reads path and returns the page and the names of its items, by the ids in ids.
func historyPage(t *testing.T, c client, path string, ids map[string]int64) (model.HistoryPage, []string) {
	t.Helper()
	var page model.HistoryPage
	c.json(t, path, &page)
	names := map[int64]string{}
	for n, id := range ids {
		names[id] = n
	}
	got := []string{}
	for _, ch := range page.Items {
		got = append(got, names[ch.ID])
	}
	return page, got
}

// TestHistoryIntegration reads the global audit query and the per-node form over fixed
// change_log rows ([SPEC-admin-06]).
func TestHistoryIntegration(t *testing.T) {
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}

	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	ids := insertHistory(t, owner, []historyRow{
		{"node-create", at(0), "u-editor", "editor", "user", "ui", "node", "prod/payments-api", "create",
			`{"environment":"prod","id":"payments-api","name":"Payments"}`},
		{"edge-create", at(1), "u-editor", "editor", "user", "ui", "edge", "e-1", "create",
			`{"uid":"e-1","environment":"prod","from":"payments-api","to":"ledger"}`},
		{"team-update", at(2), "u-admin", "admin", "user", "ui", "team", "platform", "update", `{"id":"platform"}`},
		{"node-update", at(3), "arch-ci-platform", "arch-ci-platform", "service", "api", "node", "prod/payments-api", "update",
			`{"environment":"prod","id":"payments-api","name":"Payments API"}`},
		{"cr-create", at(4), "u-editor", "editor", "user", "ui", "change_request", "1", "create", `{"id":1}`},
		{"node-import", at(5), "importer", "importer", "service", "yaml", "node", "prod/ledger", "create",
			`{"environment":"prod","id":"ledger"}`},
		{"env-create", at(5), "u-admin", "admin", "user", "ui", "environment", "dev", "create", `{"id":"dev"}`},
		{"dev-edge", at(6), "u-editor", "editor", "user", "ui", "edge", "e-2", "update",
			`{"uid":"e-2","environment":"dev","from":"payments-api","to":"ledger"}`},
	})
	q := func(t time.Time) string { return url.QueryEscape(t.Format(time.RFC3339)) }

	t.Run("filters", func(t *testing.T) {
		tests := []struct {
			name  string
			query string
			want  []string
		}{
			{"every change, newest first, id breaks a tie", "",
				[]string{"dev-edge", "env-create", "node-import", "cr-create", "node-update", "team-update", "edge-create", "node-create"}},
			{"all node changes", "entity=node", []string{"node-import", "node-update", "node-create"}},
			{"change requests", "entity=change_request", []string{"cr-create"}},
			{"environments", "entity=environment", []string{"env-create"}},
			{"actor by subject", "actor=u-editor", []string{"dev-edge", "cr-create", "edge-create", "node-create"}},
			{"actor by name", "actor=editor", []string{"dev-edge", "cr-create", "edge-create", "node-create"}},
			{"actor is case-sensitive", "actor=Editor", []string{}},
			{"service account", "actor=arch-ci-platform", []string{"node-update"}},
			{"source", "source=api", []string{"node-update"}},
			{"source yaml", "source=yaml", []string{"node-import"}},
			{"from is inclusive", "from=" + q(at(5)), []string{"dev-edge", "env-create", "node-import"}},
			{"to is exclusive", "to=" + q(at(5)), []string{"cr-create", "node-update", "team-update", "edge-create", "node-create"}},
			{"from and to", "from=" + q(at(1)) + "&to=" + q(at(3)), []string{"team-update", "edge-create"}},
			{"from equal to to", "from=" + q(at(1)) + "&to=" + q(at(1)), []string{}},
			{"other time zones", "from=" + url.QueryEscape("2026-12-01T08:00:00+07:00"), []string{
				"dev-edge", "env-create", "node-import", "cr-create", "node-update", "team-update", "edge-create"}},
			{"entity, source and actor", "entity=node&source=ui&actor=editor", []string{"node-create"}},
			{"actor and from", "actor=admin&from=" + q(at(3)), []string{"env-create"}},
			{"no match", "entity=type", []string{}},
			{"per-node form", "entity=node&environment=prod&id=payments-api",
				[]string{"node-update", "edge-create", "node-create"}},
			{"per-node form with source", "entity=node&environment=prod&id=payments-api&source=ui",
				[]string{"edge-create", "node-create"}},
			{"per-node form with actor", "entity=node&environment=prod&id=payments-api&actor=arch-ci-platform",
				[]string{"node-update"}},
			{"per-node form with from and to", "entity=node&environment=prod&id=payments-api&from=" + q(at(1)) + "&to=" + q(at(3)),
				[]string{"edge-create"}},
			{"per-node form of another environment", "entity=node&environment=dev&id=payments-api", []string{"dev-edge"}},
			{"per-node form of an unknown node", "entity=node&environment=prod&id=nope", []string{}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				page, got := historyPage(t, c, "/api/v1/history?"+tt.query, ids)
				assert.Equal(t, tt.want, got)
				assert.Nil(t, page.NextCursor)
			})
		}
	})

	t.Run("a change request row", func(t *testing.T) {
		page, _ := historyPage(t, c, "/api/v1/history?entity=change_request", ids)
		require.Len(t, page.Items, 1)
		assert.Equal(t, "change_request", page.Items[0].Entity)
		assert.Equal(t, "1", page.Items[0].EntityKey)
		assert.Equal(t, map[string]any{"id": float64(1)}, page.Items[0].After)
		assert.Nil(t, page.Items[0].Before)
	})

	t.Run("paging", func(t *testing.T) {
		tests := []struct {
			name  string
			query string
			want  [][]string
		}{
			{"every change", "limit=3", [][]string{
				{"dev-edge", "env-create", "node-import"}, {"cr-create", "node-update", "team-update"}, {"edge-create", "node-create"}}},
			{"a tie on at across pages", "limit=1&from=" + q(at(5)) + "&to=" + q(at(6)), [][]string{{"env-create"}, {"node-import"}}},
			{"filtered", "limit=2&actor=editor", [][]string{{"dev-edge", "cr-create"}, {"edge-create", "node-create"}}},
			{"per-node form", "limit=2&entity=node&environment=prod&id=payments-api", [][]string{{"node-update", "edge-create"}, {"node-create"}}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				path := "/api/v1/history?" + tt.query
				got := [][]string{}
				for range 10 {
					page, names := historyPage(t, c, path, ids)
					got = append(got, names)
					if page.NextCursor == nil {
						break
					}
					path = "/api/v1/history?" + tt.query + "&cursor=" + url.QueryEscape(*page.NextCursor)
				}
				assert.Equal(t, tt.want, got)
			})
		}
	})

	t.Run("rejected", func(t *testing.T) {
		tests := []struct{ name, query, wantLocation string }{
			{"environment without id", "environment=prod", "query.id"},
			{"id without environment", "entity=node&id=payments-api", "query.environment"},
			{"another entity", "entity=edge&environment=prod&id=payments-api", "query.environment"},
			{"unknown source", "source=email", "query.source"},
			{"from not a date-time", "from=2026-12-01", "query.from"},
			{"from later than to", "from=" + q(at(2)) + "&to=" + q(at(1)), "query.from"},
			{"invalid cursor", "cursor=garbage", "query.cursor"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				rec := c.get(t, "/api/v1/history?"+tt.query, nil)
				require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
				assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
				var p problemBody
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
				assert.Equal(t, "/problems/validation", p.Type)
				assert.Equal(t, []string{tt.wantLocation}, p.locations())
			})
		}
	})

	t.Run("needs a token", func(t *testing.T) {
		for _, path := range []string{"/api/v1/history", "/api/v1/history?source=ui&limit=2",
			"/api/v1/history?environment=prod", "/api/v1/history?entity=node&environment=prod&id=payments-api"} {
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			assert.Equal(t, http.StatusUnauthorized, rec.Code, path)
		}
	})
}

// globalHistoryFirstPage is the GlobalHistory query's first page without filters, as the planner
// sees it with its parameters bound: every filter null and no cursor.
const globalHistoryFirstPage = `
SELECT id, at, actor, actor_name, actor_kind, source, entity, entity_key, action, before, after
FROM change_log
WHERE ($1::text IS NULL OR entity = $1)
  AND ($2::text IS NULL OR actor = $2 OR actor_name = $2)
  AND ($3::text IS NULL OR source = $3)
  AND ($4::timestamptz IS NULL OR at >= $4)
  AND ($5::timestamptz IS NULL OR at < $5)
  AND (NOT $6::boolean OR (at, id) < ($7::timestamptz, $8::bigint))
ORDER BY at DESC, id DESC
LIMIT $9`

// TestHistoryIntegrationScale checks that the global audit query walks change_log_at_idx and
// stays fast over 100,000 rows.
func TestHistoryIntegrationScale(t *testing.T) {
	ctx := context.Background()
	ownerDSN, dsn := startPostgres(t)
	owner := newPool(t, ownerDSN)
	engine, realm, key := newEngine(t, newPool(t, dsn))
	c := client{engine: engine, token: authtest.Sign(t, key, realm.Claims(time.Now(), "viewer"))}

	// The trigger blocks only UPDATE, DELETE and TRUNCATE, so the owner can insert.
	_, err := owner.Exec(ctx, `
		INSERT INTO change_log (at, actor, actor_name, actor_kind, source, entity, entity_key, action, after)
		SELECT timestamptz '2026-01-01' + g * interval '1 minute', 'u-' || (g % 50), 'user' || (g % 50), 'user',
		       (ARRAY['ui', 'api', 'yaml', 'discovery', 'import'])[1 + g % 5],
		       (ARRAY['node', 'edge', 'type', 'team', 'environment', 'change_request'])[1 + g % 6],
		       'prod/n' || g, 'update', jsonb_build_object('environment', 'prod', 'id', 'n' || g, 'name', 'Node ' || g)
		FROM generate_series(1, 100000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, "ANALYZE change_log")
	require.NoError(t, err)

	rows, err := owner.Query(ctx, "EXPLAIN "+globalHistoryFirstPage, nil, nil, nil, nil, nil, false, time.Time{}, int64(0), int32(51))
	require.NoError(t, err)
	var plan []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		plan = append(plan, line)
	}
	require.NoError(t, rows.Err())
	t.Log("\n" + strings.Join(plan, "\n"))
	assert.Contains(t, strings.Join(plan, "\n"), "change_log_at_idx")

	for _, path := range []string{"/api/v1/history?limit=50", "/api/v1/history?source=discovery"} {
		start := time.Now()
		var page model.HistoryPage
		c.json(t, path, &page)
		elapsed := time.Since(start)
		t.Logf("%s: %s", path, elapsed)
		require.Len(t, page.Items, 50, path)
		require.NotNil(t, page.NextCursor, path)
		assert.Less(t, elapsed, time.Second, path)
		for i := 1; i < len(page.Items); i++ {
			assert.True(t, page.Items[i-1].At.After(page.Items[i].At), "newest first")
		}

		start = time.Now()
		c.json(t, path+"&cursor="+url.QueryEscape(*page.NextCursor), &page)
		assert.Less(t, time.Since(start), time.Second, path+" next page")
		assert.Len(t, page.Items, 50, path)
	}
}
