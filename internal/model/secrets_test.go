package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckSecrets(t *testing.T) {
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----" //nolint:gosec // test fixture, not a key
	tests := []struct {
		name  string
		attrs map[string]any
		want  []string
	}{
		{"none", map[string]any{"protocol": "https", "port": float64(443), "url": "https://example.test/path"}, nil},
		{"password name", map[string]any{"password": "x"}, []string{"body.attributes.password"}},
		{"passwd in a name", map[string]any{"db_passwd": "x"}, []string{"body.attributes.db_passwd"}},
		{"API_KEY name", map[string]any{"API_KEY": "x"}, []string{"body.attributes.API_KEY"}},
		{"api-key name", map[string]any{"api-key": "x"}, []string{"body.attributes.api-key"}},
		{"privateKey name", map[string]any{"privateKey": "x"}, []string{"body.attributes.privateKey"}},
		{"private_key name", map[string]any{"private_key": "x"}, []string{"body.attributes.private_key"}},
		{"token name, any value type", map[string]any{"token": float64(1)}, []string{"body.attributes.token"}},
		{"secret and credential names", map[string]any{"client_secret": "x", "Credentials": "y"},
			[]string{"body.attributes.Credentials", "body.attributes.client_secret"}},
		{"URL with userinfo", map[string]any{"dsn": "postgres://u:p@h/db"}, []string{"body.attributes.dsn"}}, //nolint:gosec // test fixture
		{"URL with empty user", map[string]any{"cache": "redis://:hunter2@cache:6379"}, []string{"body.attributes.cache"}},
		{"URL with user only", map[string]any{"repo": "ssh://git@example.test/repo"}, nil},
		{"PEM block", map[string]any{"cert": pem}, []string{"body.attributes.cert"}},
		{"AWS access key id", map[string]any{"key_id": "AKIAIOSFODNN7EXAMPLE"}, []string{"body.attributes.key_id"}}, //nolint:gosec // AWS's documented example id
		{"AKIA too short", map[string]any{"key_id": "AKIAIOSFODNN7"}, nil},
		{"array element", map[string]any{"urls": []any{"https://a.test", "https://u:p@b.test"}},
			[]string{"body.attributes.urls[1]"}},
		{"URL password with a slash", map[string]any{"dsn": "postgres://u:p/w@h"}, []string{"body.attributes.dsn"}},  //nolint:gosec // test fixture
		{"URL password with an at sign", map[string]any{"dsn": "https://u:p@ss@h"}, []string{"body.attributes.dsn"}}, //nolint:gosec // test fixture
		{"URL password with a colon", map[string]any{"dsn": "mysql://u:a:b@h"}, []string{"body.attributes.dsn"}},     //nolint:gosec // test fixture
		{"URL with a port", map[string]any{"url": "https://example.test:8443/path"}, nil},
		// An accepted false positive: host:port with an @ later in the URL reads as a password;
		// [NFR-002] errs towards rejecting.
		{"URL with a port and a later at sign", map[string]any{"url": "https://example.test:8443/a@b"},
			[]string{"body.attributes.url"}},
		{"tokens_per_minute name", map[string]any{"tokens_per_minute": float64(1)}, nil},
		{"max_tokens name", map[string]any{"max_tokens": float64(1)}, nil},
		{"maxTokens name", map[string]any{"maxTokens": float64(1)}, nil},
		{"tokenizer name", map[string]any{"tokenizer": "x"}, nil},
		{"api_token name", map[string]any{"api_token": "x"}, []string{"body.attributes.api_token"}},
		{"access_token name", map[string]any{"access_token": "x"}, []string{"body.attributes.access_token"}},
		{"apiToken name", map[string]any{"apiToken": "x"}, []string{"body.attributes.apiToken"}},
		{"APIToken name", map[string]any{"APIToken": "x"}, []string{"body.attributes.APIToken"}},
		{"ACCESS_TOKEN name", map[string]any{"ACCESS_TOKEN": "x"}, []string{"body.attributes.ACCESS_TOKEN"}},
		{"accesstoken name", map[string]any{"accesstoken": "x"}, []string{"body.attributes.accesstoken"}},
		{"refreshToken2 name", map[string]any{"refreshToken2": "x"}, []string{"body.attributes.refreshToken2"}},
		{"client_secret name", map[string]any{"client_secret": "x"}, []string{"body.attributes.client_secret"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckSecrets(tt.attrs)
			if tt.want == nil {
				assert.NoError(t, err)
				return
			}
			var s *SecretError
			require.ErrorAs(t, err, &s)
			assert.Equal(t, tt.want, s.Locations)
			for _, v := range tt.attrs {
				if str, ok := v.(string); ok && len(str) > 1 {
					assert.NotContains(t, err.Error(), str, "the error never holds the value")
				}
			}
		})
	}
}

func TestCheckSchemaSecrets(t *testing.T) {
	tests := []struct {
		name  string
		props string
		want  []string
	}{
		{"none", `{"max_tokens":{"type":"number"},"region":{"type":"string"}}`, nil},
		{"api_key", `{"api_key":{"type":"string"}}`, []string{"body.attributes_schema.properties.api_key"}},
		{"db_password", `{"db_password":{"type":"string"}}`, []string{"body.attributes_schema.properties.db_password"}},
		{"accessToken", `{"accessToken":{"type":"string"}}`, []string{"body.attributes_schema.properties.accessToken"}},
		{"every secret name, ordered", `{"region":{"type":"string"},"db_password":{"type":"string"},"api_key":{"type":"string","enum":["Zq7xWv9Lm2Kp"]}}`,
			[]string{"body.attributes_schema.properties.api_key", "body.attributes_schema.properties.db_password"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkSchemaSecrets(map[string]any{"type": "object", "properties": decode(t, tt.props)})
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			var se *SecretError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, tt.want, se.Locations)
			assert.NotContains(t, err.Error(), "Zq7xWv9Lm2Kp", "only locations, never a value")
		})
	}
}

func TestCheckTextSecrets(t *testing.T) {
	tests := []struct {
		name   string
		fields []TextField
		want   []string
	}{
		{"none", []TextField{{"body.description", "Restart orders-api; see https://wiki.example.test/runbook"}}, nil},
		{"nothing sent", nil, nil},
		{"URL with userinfo", []TextField{{"body.rollback_plan", "restore from postgres://u:p@host/db"}}, []string{"body.rollback_plan"}},
		{"PEM header", []TextField{{"body.implementation_plan", "-----BEGIN PRIVATE KEY-----"}}, []string{"body.implementation_plan"}},
		{"AWS key id", []TextField{{"body.external_ref", "AKIAABCDEFGHIJKLMNOP"}}, []string{"body.external_ref"}},
		{"secret-looking words alone are fine", []TextField{{"body.description", "rotate the password and the api_key"}}, nil},
		{"several, ordered by location", []TextField{
			{"body.rollback_plan", "postgres://u:p@host/db"}, {"body.description", "ok"}, {"body.external_ref", "AKIAABCDEFGHIJKLMNOP"},
		}, []string{"body.external_ref", "body.rollback_plan"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTextSecrets(tt.fields)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			var se *SecretError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, tt.want, se.Locations)
			assert.NotContains(t, err.Error(), "u:p@host")
			assert.NotContains(t, err.Error(), "AKIA")
		})
	}
}
