package archyaml_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
)

// encodeFixture is two documents with nodes, edges, tags in no particular order and attributes of
// every kind the schema allows.
func encodeFixture() []archyaml.Document {
	return []archyaml.Document{
		{
			Version: 1, Environment: "dev", Owner: "core",
			Nodes: []archyaml.Node{
				{ID: "ledger-api", Type: "service", Name: "Ledger API", Tags: []string{}, Attributes: map[string]any{}},
				{
					ID: "payments-api", Type: "service", Name: "Payments API",
					Description: "Takes card payments.\nSecond line.\n",
					Tags:        []string{"pci", "payments", "b-tier"},
					Attributes: map[string]any{
						"lifecycle": "active", "criticality": "high", "replicas": 3.0, "ratio": 0.25,
						"public": false, "zones": []any{"b", "a"},
					},
				},
			},
			Edges: []archyaml.Edge{
				{Type: "calls", From: "payments-api", To: "ledger-api", Attributes: map[string]any{"protocol": "https", "port": 443.0}},
				{Type: "depends_on", From: "payments-api", To: "ledger-api", Attributes: map[string]any{}},
			},
		},
		{
			Version: 1, Environment: "dev", Owner: "platform",
			Nodes: []archyaml.Node{{ID: "orders-db", Type: "database", Name: "Orders DB", Tags: []string{}, Attributes: map[string]any{}}},
			Edges: []archyaml.Edge{},
		},
	}
}

// jsonOf is v as the import compares attributes: json.Marshal, so map order and number types
// don't matter.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// requireSameDocuments requires the parsed documents to equal want as the import sees them.
func requireSameDocuments(t *testing.T, want, got []archyaml.Document) {
	t.Helper()
	require.Len(t, got, len(want))
	for i, w := range want {
		g := got[i]
		assert.Equal(t, i, g.Index)
		assert.Equal(t, 1, g.Version)
		assert.Equal(t, w.Environment, g.Environment)
		assert.Equal(t, w.Owner, g.Owner)
		require.Len(t, g.Nodes, len(w.Nodes))
		for j, wn := range w.Nodes {
			gn := g.Nodes[j]
			assert.Equal(t, wn.ID, gn.ID)
			assert.Equal(t, wn.Type, gn.Type)
			assert.Equal(t, wn.Name, gn.Name)
			assert.Equal(t, wn.Description, gn.Description)
			assert.Equal(t, wn.Tags, gn.Tags, "tags in order")
			assert.Equal(t, jsonOf(t, wn.Attributes), jsonOf(t, gn.Attributes))
		}
		require.Len(t, g.Edges, len(w.Edges))
		for j, we := range w.Edges {
			ge := g.Edges[j]
			assert.Equal(t, [3]string{we.Type, we.From, we.To}, [3]string{ge.Type, ge.From, ge.To})
			assert.Equal(t, jsonOf(t, we.Attributes), jsonOf(t, ge.Attributes))
		}
	}
}

func TestEncodeRoundTrips(t *testing.T) {
	docs := encodeFixture()
	out, err := archyaml.Encode(docs)
	require.NoError(t, err)

	parsed, errs := archyaml.Parse(out)
	require.Empty(t, errs)
	requireSameDocuments(t, docs, parsed)

	again, err := archyaml.Encode(encodeFixture())
	require.NoError(t, err)
	assert.Equal(t, out, again, "identical bytes on every call")
}

func TestEncodeLayout(t *testing.T) {
	out, err := archyaml.Encode(encodeFixture())
	require.NoError(t, err)
	assert.Equal(t, `version: 1
environment: dev
owner: core
nodes:
  - id: ledger-api
    type: service
    name: Ledger API
  - id: payments-api
    type: service
    name: Payments API
    description: |
      Takes card payments.
      Second line.
    tags:
      - pci
      - payments
      - b-tier
    attributes:
      criticality: high
      lifecycle: active
      public: false
      ratio: 0.25
      replicas: 3
      zones:
        - b
        - a
edges:
  - type: calls
    from: payments-api
    to: ledger-api
    attributes:
      port: 443
      protocol: https
  - type: depends_on
    from: payments-api
    to: ledger-api
---
version: 1
environment: dev
owner: platform
nodes:
  - id: orders-db
    type: database
    name: Orders DB
edges: []
`, string(out))
}

func TestEncodeEmpty(t *testing.T) {
	tests := []struct {
		name string
		docs []archyaml.Document
		want string
	}{
		{"no documents", nil, ""},
		{"empty slice", []archyaml.Document{}, ""},
		{
			"empty lists are written",
			[]archyaml.Document{{Environment: "dev", Owner: "core"}},
			"version: 1\nenvironment: dev\nowner: core\nnodes: []\nedges: []\n",
		},
		{
			"empty fields are left out",
			[]archyaml.Document{{
				Environment: "dev", Owner: "core",
				Nodes: []archyaml.Node{{ID: "a1", Type: "service", Name: "A", Tags: nil, Attributes: nil}},
				Edges: []archyaml.Edge{{Type: "calls", From: "a1", To: "a1", Attributes: map[string]any{}}},
			}},
			"version: 1\nenvironment: dev\nowner: core\nnodes:\n  - id: a1\n    type: service\n    name: A\n" +
				"edges:\n  - type: calls\n    from: a1\n    to: a1\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := archyaml.Encode(tt.docs)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(out))
			docs, errs := archyaml.Parse(out)
			require.Empty(t, errs)
			assert.Len(t, docs, len(tt.docs))
		})
	}
}

func TestEncodeAttributeKeysSorted(t *testing.T) {
	out, err := archyaml.Encode([]archyaml.Document{{
		Environment: "dev", Owner: "core",
		Nodes: []archyaml.Node{{ID: "a1", Type: "service", Name: "A", Attributes: map[string]any{
			"b": "1", "B": "2", "a-b": "3", "a_b": "4", "aa": "5", "Ä": "6", "1": "7",
		}}},
	}})
	require.NoError(t, err)
	var keys []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "      ") {
			keys = append(keys, strings.Trim(strings.SplitN(strings.TrimSpace(l), ":", 2)[0], `"`))
		}
	}
	assert.Equal(t, []string{"1", "B", "a-b", "a_b", "aa", "b", "Ä"}, keys, "byte order")
}

// TestEncodeTrickyStrings encodes each string as a name, a description, a tag, an attribute value,
// an item of an array attribute and an attribute key, and requires Parse to read every one back
// unchanged.
func TestEncodeTrickyStrings(t *testing.T) {
	tests := []struct {
		name string
		s    string
	}{
		{"true", "true"},
		{"yes", "yes"},
		{"null", "null"},
		{"tilde", "~"},
		{"integer", "8080"},
		{"float", "1.0"},
		{"hex", "0x1F"},
		{"date", "2024-01-01"},
		{"leading spaces", "  leading"},
		{"trailing spaces", "trailing  "},
		{"colon", "a: b"},
		{"comment", "# x"},
		{"multi-line", "first\nsecond"},
		{"multi-line with trailing newline", "first\nsecond\n"},
		{"multi-line with blank lines", "first\n\n  indented\n\n"},
		{"newline only", "\n"},
		{"leading newline", "\nfirst"},
		{"non-ASCII", "Zürich 東京 ✓"},
		{"tab", "a\tb"},
		{"carriage return", "a\r\nb"},
		{"infinity", ".inf"},
		{"not a number", ".nan"},
		{"exponent", "1e3"},
		{"merge key", "<<"},
		{"anchor", "&a"},
		{"alias", "*a"},
		{"tag", "!x"},
		{"sequence entry", "- x"},
		{"flow", "{a: [b]}"},
		{"quotes", `'single' "double"`},
		{"backslash", `C:\path\n`},
		{"document marker", "---"},
		{"line separator", "a\u2028b"},
		{"next line", "a\u0085b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			docs := []archyaml.Document{{
				Environment: "dev", Owner: "core",
				Nodes: []archyaml.Node{{
					ID: "a1", Type: "service", Name: tt.s, Description: tt.s, Tags: []string{tt.s, "x"},
					Attributes: map[string]any{"value": tt.s, "list": []any{tt.s, tt.s}, tt.s: "key"},
				}},
				Edges: []archyaml.Edge{{Type: "calls", From: "a1", To: "a1", Attributes: map[string]any{"path": tt.s}}},
			}}
			out, err := archyaml.Encode(docs)
			require.NoError(t, err)
			parsed, errs := archyaml.Parse(out)
			require.Empty(t, errs, string(out))
			requireSameDocuments(t, docs, parsed)
		})
	}

	t.Run("empty attribute value", func(t *testing.T) {
		docs := []archyaml.Document{{
			Environment: "dev", Owner: "core",
			Nodes: []archyaml.Node{{ID: "a1", Type: "service", Name: "A", Tags: []string{""}, Attributes: map[string]any{"path": "", "": "x"}}},
		}}
		out, err := archyaml.Encode(docs)
		require.NoError(t, err)
		parsed, errs := archyaml.Parse(out)
		require.Empty(t, errs, string(out))
		requireSameDocuments(t, docs, parsed)
	})
}

func TestEncodeNumbers(t *testing.T) {
	for _, n := range []float64{0, 1, -1, 443, 65535, 0.5, -2.75, 1e-7, 1e21, 1 << 53, 1 << 60, 123456789.125, 1.7976931348623157e308} {
		docs := []archyaml.Document{{
			Environment: "dev", Owner: "core",
			Nodes: []archyaml.Node{{ID: "a1", Type: "service", Name: "A", Attributes: map[string]any{"n": n}}},
		}}
		out, err := archyaml.Encode(docs)
		require.NoError(t, err)
		parsed, errs := archyaml.Parse(out)
		require.Empty(t, errs, string(out))
		require.Len(t, parsed, 1)
		assert.Equal(t, n, parsed[0].Nodes[0].Attributes["n"], string(out))
	}
}
