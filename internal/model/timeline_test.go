package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

func TestCRHistory(t *testing.T) {
	t0 := time.Date(2030, 1, 10, 8, 0, 0, 0, time.FixedZone("CET", 3600))
	row := func(id int64, minutes int, actor, action, before, after string) dbq.ChangeRequestLogRow {
		r := dbq.ChangeRequestLogRow{ID: id, At: t0.Add(time.Duration(minutes) * time.Minute), Actor: actor + "-sub", ActorName: actor,
			Action: action, After: []byte(after)}
		if before != "" {
			r.Before = []byte(before)
		}
		return r
	}
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute).UTC() }
	entry := func(status string, minutes int, actor string, note *string) CRTimelineEntry {
		return CRTimelineEntry{Status: status, At: at(minutes), By: actor + "-sub", ByName: actor, Note: note}
	}
	const (
		draft     = `{"status":"draft","title":"t"}`
		submitted = `{"status":"submitted","title":"t"}`
	)
	tests := []struct {
		name     string
		rows     []dbq.ChangeRequestLogRow
		want     []CRTimelineEntry
		wantAcks map[string]acknowledgement
	}{
		{
			name:     "no rows",
			want:     []CRTimelineEntry{},
			wantAcks: map[string]acknowledgement{},
		},
		{
			name: "rows from before this job: create, PATCH, submit, withdraw, cancel",
			rows: []dbq.ChangeRequestLogRow{
				row(1, 0, "editor", "create", "", draft),
				row(2, 1, "editor", "update", draft, `{"status":"draft","title":"u"}`),
				row(3, 2, "editor", "update", draft, submitted),
				row(4, 3, "other", "update", submitted, draft),
				row(5, 4, "editor", "update", draft, `{"status":"cancelled"}`),
			},
			want: []CRTimelineEntry{
				entry(CRDraft, 0, "editor", nil), entry(CRSubmitted, 2, "editor", nil), entry(CRDraft, 3, "other", nil),
				entry(CRCancelled, 4, "editor", nil),
			},
			wantAcks: map[string]acknowledgement{},
		},
		{
			name: "decisions: a team decision adds none, the CAB's reason is the note",
			rows: []dbq.ChangeRequestLogRow{
				row(1, 0, "editor", "create", "", draft),
				row(2, 1, "editor", "update", draft, submitted),
				row(3, 2, "orders", "update", `{"status":"submitted","approval":{"as":"team","reason":null}}`,
					`{"status":"submitted","approval":{"as":"team","team":"orders","reason":"Peak season"}}`),
				row(4, 3, "cab", "update", `{"status":"submitted","approval":{"as":"cab","reason":null}}`,
					`{"status":"approved","approval":{"as":"cab","reason":"Accepted the risk"}}`),
			},
			want: []CRTimelineEntry{
				entry(CRDraft, 0, "editor", nil), entry(CRSubmitted, 1, "editor", nil), entry(CRApproved, 3, "cab", sp("Accepted the risk")),
			},
			wantAcks: map[string]acknowledgement{},
		},
		{
			name: "a CAB approval without a reason",
			rows: []dbq.ChangeRequestLogRow{
				row(4, 3, "cab", "update", `{"status":"submitted","approval":{"as":"cab","reason":null}}`,
					`{"status":"rejected","approval":{"as":"cab","reason":null}}`),
			},
			want:     []CRTimelineEntry{entry(CRRejected, 3, "cab", nil)},
			wantAcks: map[string]acknowledgement{},
		},
		{
			name: "implemented acknowledges its conditions, then closed",
			rows: []dbq.ChangeRequestLogRow{
				row(5, 5, "orders", "update", `{"status":"approved"}`,
					`{"status":"implemented","acknowledged_conditions":["cab-1","team-orders-1"]}`),
				row(6, 6, "cab", "update", `{"status":"implemented"}`, `{"status":"closed"}`),
			},
			want: []CRTimelineEntry{entry(CRImplemented, 5, "orders", nil), entry(CRClosed, 6, "cab", nil)},
			wantAcks: map[string]acknowledgement{
				"cab-1":         {by: "orders-sub", byName: "orders", at: at(5)},
				"team-orders-1": {by: "orders-sub", byName: "orders", at: at(5)},
			},
		},
		{
			name: "failed with its note",
			rows: []dbq.ChangeRequestLogRow{
				row(5, 5, "orders", "update", `{"status":"approved"}`, `{"status":"failed","note":"Rolled back at 18:20"}`),
				row(6, 6, "orders", "update", `{"status":"failed"}`, `{"status":"closed","note":"Retrying next week"}`),
			},
			want: []CRTimelineEntry{
				entry(CRFailed, 5, "orders", sp("Rolled back at 18:20")), entry(CRClosed, 6, "orders", sp("Retrying next week")),
			},
			wantAcks: map[string]acknowledgement{},
		},
		{
			name: "rows of other actions add none",
			rows: []dbq.ChangeRequestLogRow{
				row(1, 0, "editor", "create", "", draft),
				row(2, 1, "editor", "delete", draft, "null"),
			},
			want:     []CRTimelineEntry{entry(CRDraft, 0, "editor", nil)},
			wantAcks: map[string]acknowledgement{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, acks, err := crHistory(tt.rows)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantAcks, acks)
		})
	}
}

func TestCRHistoryMalformed(t *testing.T) {
	_, _, err := crHistory([]dbq.ChangeRequestLogRow{{Action: "update", Before: []byte("{"), After: []byte(`{}`)}})
	assert.ErrorIs(t, err, errInvalidJSON)
}
