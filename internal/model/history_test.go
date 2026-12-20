package model

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

func TestHistoryParams(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	to := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	cursorAt := time.Date(2026, 12, 2, 10, 4, 5, 123000000, time.UTC)
	cursor := encodeCursor(cursorAt.Format(time.RFC3339Nano), "812")
	tests := []struct {
		name string
		f    HistoryFilter
		want dbq.GlobalHistoryParams
	}{
		{"no filters", HistoryFilter{Limit: 50}, dbq.GlobalHistoryParams{RowLimit: 51}},
		{"per-node form", HistoryFilter{Entity: "node", Environment: "prod", ID: "payments-api", Limit: 50},
			dbq.GlobalHistoryParams{Entity: text("node"), RowLimit: 51}},
		{"entity", HistoryFilter{Entity: "change_request", Limit: 1},
			dbq.GlobalHistoryParams{Entity: text("change_request"), RowLimit: 2}},
		{"actor", HistoryFilter{Actor: "editor", Limit: 50}, dbq.GlobalHistoryParams{Actor: text("editor"), RowLimit: 51}},
		{"source", HistoryFilter{Source: "yaml", Limit: 50}, dbq.GlobalHistoryParams{Source: text("yaml"), RowLimit: 51}},
		{"from", HistoryFilter{From: from.Format(time.RFC3339), Limit: 50},
			dbq.GlobalHistoryParams{FromAt: pgtype.Timestamptz{Time: from, Valid: true}, RowLimit: 51}},
		{"to", HistoryFilter{To: to.Format(time.RFC3339), Limit: 50},
			dbq.GlobalHistoryParams{ToAt: pgtype.Timestamptz{Time: to, Valid: true}, RowLimit: 51}},
		{"from equal to to", HistoryFilter{From: to.Format(time.RFC3339), To: to.Format(time.RFC3339), Limit: 50},
			dbq.GlobalHistoryParams{FromAt: pgtype.Timestamptz{Time: to, Valid: true}, ToAt: pgtype.Timestamptz{Time: to, Valid: true}, RowLimit: 51}},
		{"every filter and a cursor", HistoryFilter{Entity: "team", Actor: "editor", Source: "api",
			From: from.Format(time.RFC3339), To: to.Format(time.RFC3339), Limit: 2, Cursor: cursor},
			dbq.GlobalHistoryParams{Entity: text("team"), Actor: text("editor"), Source: text("api"),
				FromAt: pgtype.Timestamptz{Time: from, Valid: true}, ToAt: pgtype.Timestamptz{Time: to, Valid: true},
				Paged: true, CursorAt: cursorAt, CursorID: 812, RowLimit: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := historyParams(tt.f)
			require.NoError(t, err)
			assert.True(t, tt.want.FromAt.Time.Equal(got.FromAt.Time))
			assert.True(t, tt.want.ToAt.Time.Equal(got.ToAt.Time))
			assert.True(t, tt.want.CursorAt.Equal(got.CursorAt))
			tt.want.FromAt.Time, tt.want.ToAt.Time, tt.want.CursorAt = got.FromAt.Time, got.ToAt.Time, got.CursorAt
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestHistoryParamsRejected(t *testing.T) {
	tests := []struct {
		name         string
		f            HistoryFilter
		wantLocation string
	}{
		{"environment without id", HistoryFilter{Entity: "node", Environment: "prod"}, "query.id"},
		{"id without environment", HistoryFilter{Entity: "node", ID: "payments-api"}, "query.environment"},
		{"node without entity", HistoryFilter{Environment: "prod", ID: "payments-api"}, "query.environment"},
		{"node of another entity", HistoryFilter{Entity: "edge", Environment: "prod", ID: "payments-api"}, "query.environment"},
		{"from not a date-time", HistoryFilter{From: "2026-12-01"}, "query.from"},
		{"to not a date-time", HistoryFilter{To: "tomorrow"}, "query.to"},
		{"from later than to", HistoryFilter{From: "2026-12-02T00:00:00Z", To: "2026-12-01T23:59:59Z"}, "query.from"},
		{"invalid cursor", HistoryFilter{Cursor: "garbage"}, "query.cursor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := historyParams(tt.f)
			var v *ValidationError
			require.ErrorAs(t, err, &v)
			assert.Equal(t, tt.wantLocation, v.Location)
			for _, s := range []string{"prod", "payments-api", "2026", "tomorrow", "garbage"} {
				assert.NotContains(t, v.Message, s, "the message never holds the value")
			}
		})
	}
}
