package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/schema"
)

func TestGetYAMLSchema(t *testing.T) {
	s := newTestServer(t, nil)

	t.Run("viewer gets the schema", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/schema/arch.json", bearer(s.token(t, nil, "viewer")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/schema+json", rec.Header().Get("Content-Type"))
		assert.Equal(t, schema.JSON, rec.Body.Bytes())
	})

	t.Run("no token is 401", func(t *testing.T) {
		rec := s.do(t, http.MethodGet, "/schema/arch.json", nil)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		var p problem
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		assert.Equal(t, "/problems/unauthenticated", p.Type)
	})
}
