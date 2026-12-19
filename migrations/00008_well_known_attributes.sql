-- Well-known attributes (hub issue #25, [SPEC-model-11]): every built-in application and
-- infrastructure node type declares lifecycle and criticality with their fixed values. Node data
-- is not touched.
-- +goose Up
UPDATE node_types SET attributes_schema = jsonb_set(
        attributes_schema,
        '{properties}',
        COALESCE(attributes_schema->'properties', '{}'::jsonb)
            || '{"lifecycle":{"type":"string","enum":["planned","active","deprecated","retired"]},"criticality":{"type":"string","enum":["critical","high","medium","low"]}}'::jsonb)
    WHERE builtin AND kind IN ('application', 'infrastructure');

-- +goose Down
-- Drop both names from required (and required itself when that empties it), then the properties.
UPDATE node_types SET attributes_schema = CASE
        WHEN NOT EXISTS (
            SELECT FROM jsonb_array_elements_text(attributes_schema->'required') r
            WHERE r NOT IN ('lifecycle', 'criticality')
        ) THEN attributes_schema - 'required'
        ELSE jsonb_set(attributes_schema, '{required}', (
            SELECT jsonb_agg(r ORDER BY i)
            FROM jsonb_array_elements(attributes_schema->'required') WITH ORDINALITY AS e (r, i)
            WHERE r #>> '{}' NOT IN ('lifecycle', 'criticality')
        ))
    END
    WHERE builtin AND kind IN ('application', 'infrastructure')
      AND jsonb_typeof(attributes_schema->'required') = 'array'
      AND attributes_schema->'required' ?| ARRAY['lifecycle', 'criticality'];

UPDATE node_types SET attributes_schema = jsonb_set(
        attributes_schema,
        '{properties}',
        (attributes_schema->'properties') - 'lifecycle' - 'criticality')
    WHERE builtin AND kind IN ('application', 'infrastructure')
      AND attributes_schema ? 'properties';
