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

func TestGetNeighbourhood(t *testing.T) {
	m := &fakeModel{}
	s, h := modelServer(t, m)

	rec := s.do(t, http.MethodGet, "/api/v1/nodes/prod/payments-api/neighbourhood", h)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"node":{"environment":"prod","id":"payments-api","kind":"application","type":"service","name":"Payments API",
			"description":"Sample: payments service","owner":"platform","attributes":{},"tags":[],"source":"import",
			"created_at":"2026-11-08T17:00:00Z","updated_at":"2026-11-08T17:00:00Z","version":1},
		"nodes":[{"id":"payments-db","kind":"infrastructure","type":"database","name":"Payments DB","owner":"platform","tags":[],
			"distance":1,"lifecycle":"active","criticality":null}],
		"edges":[{"uid":"0b0f8c4e-5a0f-4a37-9d35-9b2f1f6f0c11","environment":"prod","type":"stores_data_in","from":"payments-api",
			"to":"payments-db","attributes":{"port":5432},"source":"yaml",
			"created_at":"2026-11-08T17:00:00Z","updated_at":"2026-11-08T17:00:00Z","version":1}],
		"paths":[]}`, rec.Body.String())
}

func TestNeighbourhoodDepth(t *testing.T) {
	tests := []struct {
		name string
		path string
		want int
	}{
		{"absent is 1", "/api/v1/nodes/prod/payments-api/neighbourhood", 1},
		{"1", "/api/v1/nodes/prod/payments-api/neighbourhood?depth=1", 1},
		{"2", "/api/v1/nodes/prod/payments-api/neighbourhood?depth=2", 2},
		{"3", "/api/v1/nodes/prod/payments-api/neighbourhood?depth=3", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeModel{}
			s, h := modelServer(t, m)
			rec := s.do(t, http.MethodGet, tt.path, h)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.NotNil(t, m.neighbours)
			assert.Equal(t, neighbourhoodCall{environment: "prod", id: "payments-api", depth: tt.want}, *m.neighbours)
		})
	}
}

func TestNeighbourhoodValidation(t *testing.T) {
	tests := []struct {
		name         string
		model        *fakeModel
		path         string
		wantLocation string
		secret       string
		wantCalled   bool
	}{
		{"depth 0", &fakeModel{}, "/api/v1/nodes/prod/payments-api/neighbourhood?depth=0", "query.depth", "", false},
		{"depth 4", &fakeModel{}, "/api/v1/nodes/prod/payments-api/neighbourhood?depth=4", "query.depth", "", false},
		{"depth not an integer", &fakeModel{}, "/api/v1/nodes/prod/payments-api/neighbourhood?depth=deep-secret", "query.depth", "deep-secret", false},
		{"unknown environment", &fakeModel{err: &model.ValidationError{Location: "path.environment", Message: "unknown environment"}},
			"/api/v1/nodes/nowhere-secret/payments-api/neighbourhood", "path.environment", "nowhere-secret", true},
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
			require.Len(t, p.Errors, 1)
			assert.NotContains(t, p.Errors[0], "value", "received values are never echoed")
			assert.Equal(t, tt.wantLocation, p.Errors[0]["location"])
			if tt.secret != "" {
				assert.NotContains(t, rec.Body.String(), tt.secret)
			}
			assert.Equal(t, tt.wantCalled, tt.model.neighbours != nil)
		})
	}
}

func TestNeighbourhoodNotFound(t *testing.T) {
	s, h := modelServer(t, &fakeModel{err: model.ErrNotFound})
	rec := s.do(t, http.MethodGet, "/api/v1/nodes/prod/missing-node/neighbourhood", h)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var p problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, problem{Type: "/problems/not-found", Title: "Not Found", Status: http.StatusNotFound, Detail: "node not found"}, p)
	assert.NotContains(t, rec.Body.String(), "missing-node", "the id is never echoed")
}

func TestNeighbourhoodDatabaseError(t *testing.T) {
	m := &fakeModel{err: &pgconn.PgError{Code: "57P01", Message: "terminating connection", Detail: "Key (id)=(secret-host.internal)"}}
	s, h := modelServer(t, m)
	rec := s.do(t, http.MethodGet, "/api/v1/nodes/prod/payments-api/neighbourhood?depth=2", h)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "secret-host")
	logs := s.logs.String()
	assert.Contains(t, logs, `"operation":"get-node-neighbourhood"`)
	assert.Contains(t, logs, `"error_class":"sqlstate 57P01"`)
	for _, leak := range []string{"secret-host", "payments-api"} {
		assert.NotContains(t, logs, leak)
	}
}

func TestNeighbourhoodNeedsAToken(t *testing.T) {
	m := &fakeModel{}
	s, _ := modelServer(t, m)
	rec := s.do(t, http.MethodGet, "/api/v1/nodes/prod/payments-api/neighbourhood", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	var p problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "/problems/unauthenticated", p.Type)
	assert.Nil(t, m.neighbours, "the model is never asked")
}
