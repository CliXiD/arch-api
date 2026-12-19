package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/model"
)

func TestGetImpact(t *testing.T) {
	m := &fakeModel{}
	s, h := modelServer(t, m)

	rec := s.do(t, http.MethodGet, "/api/v1/impact/prod/payments-api", h)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"root":{"environment":"prod","id":"payments-api","kind":"application","type":"service","name":"Payments API","owner":"platform","tags":[],
			"lifecycle":null,"criticality":"high"},
		"upstream":[{"node":{"id":"web-shop","kind":"application","type":"service","name":"Web shop","owner":"shop","tags":[],
			"lifecycle":"retired","criticality":null},
			"distance":1,"via":["0b0f8c4e-5a0f-4a37-9d35-9b2f1f6f0c11"]}],
		"downstream":[],
		"edges":[{"uid":"0b0f8c4e-5a0f-4a37-9d35-9b2f1f6f0c11","type":"calls","from":"web-shop","to":"payments-api"}],
		"by_team":{"shop":{"upstream":1,"downstream":0}}}`, rec.Body.String())
}

func TestImpactParameters(t *testing.T) {
	tests := []struct {
		name string
		path string
		want model.ImpactQuery
	}{
		{"defaults when absent", "/api/v1/impact/prod/payments-api",
			model.ImpactQuery{Environment: "prod", ID: "payments-api", Direction: "both"}},
		{"comma-separated edge types", "/api/v1/impact/prod/payments-api?edge_types=calls,runs_on",
			model.ImpactQuery{Environment: "prod", ID: "payments-api", Direction: "both", EdgeTypes: []string{"calls", "runs_on"}}},
		{"direction and depth", "/api/v1/impact/dev/orders-api?direction=up&max_depth=10",
			model.ImpactQuery{Environment: "dev", ID: "orders-api", Direction: "up", MaxDepth: 10}},
		{"depth 1", "/api/v1/impact/dev/orders-api?direction=down&max_depth=1",
			model.ImpactQuery{Environment: "dev", ID: "orders-api", Direction: "down", MaxDepth: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeModel{}
			s, h := modelServer(t, m)
			rec := s.do(t, http.MethodGet, tt.path, h)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.NotNil(t, m.impact)
			assert.Equal(t, tt.want, *m.impact)
		})
	}
}

func TestImpactValidation(t *testing.T) {
	tests := []struct {
		name          string
		model         *fakeModel
		path          string
		wantLocations []string
		secret        string
	}{
		{"unknown direction", &fakeModel{}, "/api/v1/impact/prod/payments-api?direction=sideways", []string{"query.direction"}, "sideways"},
		{"depth 0", &fakeModel{}, "/api/v1/impact/prod/payments-api?max_depth=0", []string{"query.max_depth"}, ""},
		{"depth 11", &fakeModel{}, "/api/v1/impact/prod/payments-api?max_depth=11", []string{"query.max_depth"}, ""},
		{"depth not an integer", &fakeModel{}, "/api/v1/impact/prod/payments-api?max_depth=deep-secret", []string{"query.max_depth"}, "deep-secret"},
		{"one entry per bad parameter", &fakeModel{}, "/api/v1/impact/prod/payments-api?direction=sideways&max_depth=11",
			[]string{"query.direction", "query.max_depth"}, "sideways"},
		{"unknown edge type", &fakeModel{err: &model.ValidationError{Location: "query.edge_types", Message: "unknown edge type"}},
			"/api/v1/impact/prod/payments-api?edge_types=nope-secret", []string{"query.edge_types"}, "nope-secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, h := modelServer(t, tt.model)
			rec := s.do(t, http.MethodGet, tt.path, h)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))

			var p validationProblem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
			assert.Equal(t, "/problems/validation", p.Type)
			locations := make([]string, 0, len(p.Errors))
			for _, e := range p.Errors {
				assert.NotContains(t, e, "value", "received values are never echoed")
				locations = append(locations, e["location"].(string))
			}
			assert.ElementsMatch(t, tt.wantLocations, locations)
			if tt.secret != "" {
				assert.NotContains(t, rec.Body.String(), tt.secret)
			}
		})
	}
}

func TestImpactNotFound(t *testing.T) {
	s, h := modelServer(t, &fakeModel{err: model.ErrNotFound})
	rec := s.do(t, http.MethodGet, "/api/v1/impact/nowhere-env/missing-node", h)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var p problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, problem{Type: "/problems/not-found", Title: "Not Found", Status: http.StatusNotFound, Detail: "node not found"}, p)
	assert.NotContains(t, rec.Body.String(), "missing-node", "the id is never echoed")
	assert.NotContains(t, rec.Body.String(), "nowhere-env", "the environment is never echoed")
}

func TestImpactDatabaseError(t *testing.T) {
	m := &fakeModel{err: &pgconn.PgError{Code: "57P01", Message: "terminating connection", Detail: "Key (id)=(secret-host.internal)"}}
	s, h := modelServer(t, m)
	rec := s.do(t, http.MethodGet, "/api/v1/impact/prod/payments-api?edge_types=calls", h)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "secret-host")
	logs := s.logs.String()
	assert.Contains(t, logs, `"operation":"get-impact"`)
	assert.Contains(t, logs, `"error_class":"sqlstate 57P01"`)
	for _, leak := range []string{"secret-host", "payments-api", "calls"} {
		assert.NotContains(t, logs, leak)
	}
}

func TestImpactNeedsAToken(t *testing.T) {
	m := &fakeModel{}
	s, _ := modelServer(t, m)
	rec := s.do(t, http.MethodGet, "/api/v1/impact/prod/payments-api", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	var p problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "/problems/unauthenticated", p.Type)
	assert.Nil(t, m.impact, "the model is never asked")
}
