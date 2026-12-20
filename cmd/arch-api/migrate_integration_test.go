//go:build integration

package main

import (
	"context"
	"database/sql"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/migrations"
)

// vocabulary returns every node_types and edge_types row as JSON, ordered by id.
func vocabulary(t *testing.T, sqlDB *sql.DB) []string {
	t.Helper()
	var out []string
	for _, q := range []string{
		"SELECT to_jsonb(t)::text FROM node_types t ORDER BY id",
		"SELECT to_jsonb(t)::text FROM edge_types t ORDER BY id",
	} {
		rows, err := sqlDB.QueryContext(context.Background(), q)
		require.NoError(t, err)
		for rows.Next() {
			var row string
			require.NoError(t, rows.Scan(&row))
			out = append(out, row)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
	}
	return out
}

// TestMigrationVocabularyRollback applies 00006_model_vocabulary.sql on a database at version 5,
// then rolls it back one step, and checks that the vocabulary is exactly as it was at version 5.
func TestMigrationVocabularyRollback(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("pgx", startEmptyPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 5)
	require.NoError(t, err)
	before := vocabulary(t, sqlDB)

	_, err = provider.UpTo(ctx, 6)
	require.NoError(t, err)
	assert.NotEqual(t, before, vocabulary(t, sqlDB), "version 6 changes the vocabulary")

	_, err = provider.Down(ctx)
	require.NoError(t, err)
	v, err := provider.GetDBVersion(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(5), v)
	after := vocabulary(t, sqlDB)
	require.Len(t, after, len(before))
	for i := range before {
		assert.JSONEq(t, before[i], after[i])
	}
}

// TestMigrationWellKnownAttributes applies 00008_well_known_attributes.sql on a database at
// version 7 that an admin has changed, rolls it back, and applies it again. Up adds lifecycle and
// criticality to the built-in application and infrastructure types and keeps every other property;
// Down restores the version-7 vocabulary exactly, also when an admin listed the two names under
// required in between. Node attributes are never touched.
func TestMigrationWellKnownAttributes(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("pgx", startEmptyPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)
	exec := func(q string) {
		t.Helper()
		_, err := sqlDB.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	schemaOf := func(id string) string {
		t.Helper()
		var s string
		require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT attributes_schema::text FROM node_types WHERE id = $1", id).Scan(&s))
		return s
	}
	nodeAttributes := func() string {
		t.Helper()
		var s string
		require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT attributes::text FROM nodes WHERE environment = 'dev' AND id = 'legacy'").Scan(&s))
		return s
	}
	assertVocabulary := func(want, got []string) {
		t.Helper()
		require.Len(t, got, len(want))
		for i := range want {
			assert.JSONEq(t, want[i], got[i])
		}
	}
	const (
		lifecycle   = `"lifecycle":{"type":"string","enum":["planned","active","deprecated","retired"]}`
		criticality = `"criticality":{"type":"string","enum":["critical","high","medium","low"]}`
	)

	_, err = provider.UpTo(ctx, 7)
	require.NoError(t, err)
	exec(`UPDATE node_types SET attributes_schema = '{"type":"object","properties":{"tier":{"type":"string"}},"required":["tier"]}' WHERE id = 'service'`)
	exec(`INSERT INTO teams (id, name) VALUES ('orders', 'Orders')`)
	exec(`INSERT INTO nodes (environment, id, type, name, owner, attributes, source)
		VALUES ('dev', 'legacy', 'service', 'Legacy', 'orders', '{"criticality":"urgent","tier":"gold"}', 'ui')`)
	before := vocabulary(t, sqlDB)
	attrs := nodeAttributes()

	_, err = provider.UpTo(ctx, 8)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"object","properties":{"tier":{"type":"string"},`+lifecycle+`,`+criticality+`},"required":["tier"]}`, schemaOf("service"))
	for _, id := range []string{"job", "k8s-cluster", "database", "queue", "bucket", "container-registry"} {
		assert.JSONEq(t, `{"type":"object","properties":{`+lifecycle+`,`+criticality+`}}`, schemaOf(id), id)
	}
	for _, id := range []string{"vpc", "client", "saas", "team"} {
		assert.JSONEq(t, `{"type":"object","properties":{}}`, schemaOf(id), id)
	}
	assert.JSONEq(t, attrs, nodeAttributes())
	up := vocabulary(t, sqlDB)

	// An admin lists the names under required: Down drops them, and required once it is empty.
	exec(`UPDATE node_types SET attributes_schema = jsonb_set(attributes_schema, '{required}', '["tier","lifecycle"]') WHERE id = 'service'`)
	exec(`UPDATE node_types SET attributes_schema = jsonb_set(attributes_schema, '{required}', '["criticality"]') WHERE id = 'database'`)
	_, err = provider.Down(ctx)
	require.NoError(t, err)
	v, err := provider.GetDBVersion(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(7), v)
	assertVocabulary(before, vocabulary(t, sqlDB))
	assert.JSONEq(t, attrs, nodeAttributes())

	_, err = provider.UpTo(ctx, 8)
	require.NoError(t, err)
	assertVocabulary(up, vocabulary(t, sqlDB))
	assert.JSONEq(t, attrs, nodeAttributes())
}

// changeLogAtIndex returns whether change_log_at_idx exists and whether it is valid.
func changeLogAtIndex(t *testing.T, sqlDB *sql.DB) (exists, valid bool) {
	t.Helper()
	err := sqlDB.QueryRowContext(context.Background(), `
		SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = 'change_log_at_idx'`).Scan(&valid)
	if err == sql.ErrNoRows {
		return false, false
	}
	require.NoError(t, err)
	return true, valid
}

// TestMigrationChangeLogAtIndex applies 00011_change_log_at_index.sql, which builds its index
// CONCURRENTLY outside a transaction, on a database at version 10 with change_log rows, rolls it
// back and applies it again.
func TestMigrationChangeLogAtIndex(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("pgx", startEmptyPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 10)
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, `
		INSERT INTO change_log (actor, actor_name, actor_kind, source, entity, entity_key, action, after)
		SELECT 'u', 'user', 'user', 'ui', 'team', 't' || g, 'create', '{}'::jsonb FROM generate_series(1, 1000) g`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 11)
	require.NoError(t, err)
	exists, valid := changeLogAtIndex(t, sqlDB)
	assert.True(t, exists)
	assert.True(t, valid, "a concurrent build that completes leaves a valid index")

	_, err = provider.Down(ctx)
	require.NoError(t, err)
	exists, _ = changeLogAtIndex(t, sqlDB)
	assert.False(t, exists)

	_, err = provider.UpTo(ctx, 11)
	require.NoError(t, err)
	exists, valid = changeLogAtIndex(t, sqlDB)
	assert.True(t, exists && valid)
}
