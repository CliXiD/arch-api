package archyaml_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/CliXiD/arch-api/internal/archyaml"
	"github.com/CliXiD/arch-api/internal/model"
)

// wellKnown are the lifecycle and criticality properties every built-in application and
// infrastructure node type declares ([SPEC-model-11]).
var wellKnown = map[string]any{
	"lifecycle":   map[string]any{"type": "string", "enum": []any{"planned", "active", "deprecated", "retired"}},
	"criticality": map[string]any{"type": "string", "enum": []any{"critical", "high", "medium", "low"}},
}

// builtinTypes are the built-in types the tests use, as the migrations seed them.
var builtinTypes = model.Types{
	NodeTypes: []model.NodeType{
		{ID: "database", Kind: "infrastructure", AttributesSchema: map[string]any{"type": "object", "properties": wellKnown}},
		{ID: "job", Kind: "application", AttributesSchema: map[string]any{"type": "object", "properties": wellKnown}},
		{ID: "service", Kind: "application", AttributesSchema: map[string]any{"type": "object", "properties": wellKnown}},
		{ID: "vpc", Kind: "network", AttributesSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	},
	EdgeTypes: []model.EdgeType{
		{ID: "calls", AttributesSchema: map[string]any{"type": "object", "properties": map[string]any{
			"protocol": map[string]any{"type": "string", "enum": []any{"http", "https", "grpc", "tcp", "amqp", "kafka", "postgres", "otlp", "other"}},
			"port":     map[string]any{"type": "number", "minimum": 1, "maximum": 65535},
			"path":     map[string]any{"type": "string"},
		}}, Allowed: []model.KindPair{
			{From: "application", To: "application"}, {From: "application", To: "external"}, {From: "external", To: "application"},
		}},
		{ID: "stores_data_in", AttributesSchema: map[string]any{"type": "object", "properties": map[string]any{
			"port": map[string]any{"type": "number", "minimum": 1, "maximum": 65535},
			"role": map[string]any{"type": "string"},
		}}, Allowed: []model.KindPair{{From: "application", To: "infrastructure"}}},
	},
}

// header is a valid document start; lines 1 to 3.
const header = "version: 1\nenvironment: dev\nowner: platform\n"

func TestParseSampleTeamFile(t *testing.T) {
	src, err := os.ReadFile("../../schema/testdata/team.yaml")
	require.NoError(t, err)

	docs, errs := archyaml.Parse(src)
	require.Empty(t, errs)
	require.Len(t, docs, 2)
	assert.Empty(t, archyaml.Check(docs, builtinTypes))

	first := docs[0]
	assert.Equal(t, 0, first.Index)
	assert.Equal(t, 1, first.Version)
	assert.Equal(t, "dev", first.Environment)
	assert.Equal(t, "platform", first.Owner)
	require.Len(t, first.Nodes, 3)
	assert.Equal(t, archyaml.Node{
		ID: "payments-api", Type: "service", Name: "Payments API", Description: "Takes card payments",
		Tags: []string{"payments", "pci"}, Attributes: map[string]any{"lifecycle": "active", "criticality": "high"},
	}, first.Nodes[0])
	require.Len(t, first.Edges, 2)
	assert.Equal(t, archyaml.Edge{
		Type: "calls", From: "payments-api", To: "ledger-api",
		Attributes: map[string]any{"protocol": "https", "port": float64(443)},
	}, first.Edges[0])

	assert.Equal(t, 1, docs[1].Index)
	assert.Len(t, docs[1].Nodes, 1)
	assert.NotNil(t, docs[1].Edges)
	assert.Empty(t, docs[1].Edges)
}

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want archyaml.Errors
	}{
		{"valid without nodes", header + "edges:\n  - {type: calls, from: payments-api, to: ledger-api}\n", nil},
		{"valid without edges", header + "nodes:\n  - {id: payments-api, type: service, name: Payments API}\n", nil},
		{"valid with neither", header, nil},
		{"trailing separator", header + "---\n", nil},
		{"missing version", "environment: dev\nowner: platform\n",
			archyaml.Errors{{Path: "version", Line: 1, Message: "is required"}}},
		{"missing environment", "version: 1\nowner: platform\n",
			archyaml.Errors{{Path: "environment", Line: 1, Message: "is required"}}},
		{"missing owner", "version: 1\nenvironment: dev\n",
			archyaml.Errors{{Path: "owner", Line: 1, Message: "is required"}}},
		{"wrong version", "version: 2\nenvironment: dev\nowner: platform\n",
			archyaml.Errors{{Path: "version", Line: 1, Message: "must be 1"}}},
		{"unknown top-level key", header + "team: platform\n",
			archyaml.Errors{{Path: "team", Line: 4, Message: "is not allowed"}}},
		{"owner on a node", header + "nodes:\n  - id: payments-api\n    type: service\n    name: Payments API\n    owner: core\n",
			archyaml.Errors{{Path: "nodes[0].owner", Line: 8, Message: "is not allowed"}}},
		{"unknown key in a node", header + "nodes:\n  - id: payments-api\n    type: service\n    name: Payments API\n    desciption: typo\n",
			archyaml.Errors{{Path: "nodes[0].desciption", Line: 8, Message: "is not allowed"}}},
		{"unknown key in an edge", header + "edges:\n  - type: calls\n    from: payments-api\n    to: ledger-api\n    port: 443\n",
			archyaml.Errors{{Path: "edges[0].port", Line: 8, Message: "is not allowed"}}},
		{"missing node name", header + "nodes:\n  - id: payments-api\n    type: service\n",
			archyaml.Errors{{Path: "nodes[0].name", Line: 5, Message: "is required"}}},
		{"empty node type", header + "nodes:\n  - id: payments-api\n    type: ''\n    name: Payments API\n",
			archyaml.Errors{{Path: "nodes[0].type", Line: 6, Message: "must not be empty"}}},
		{"nodes not a list", header + "nodes: payments-api\n",
			archyaml.Errors{{Path: "nodes", Line: 4, Message: "must be of type array"}}},
		{"object attribute", header + "nodes:\n  - id: payments-api\n    type: service\n    name: Payments API\n    attributes:\n      settings: {a: 1}\n",
			archyaml.Errors{{Path: "nodes[0].attributes.settings", Line: 9, Message: "must be of type boolean, number, string or array"}}},
		{"number in a string array", header + "nodes:\n  - id: payments-api\n    type: service\n    name: Payments API\n    tags:\n      - pci\n      - 7\n",
			archyaml.Errors{{Path: "nodes[0].tags[1]", Line: 10, Message: "must be of type string"}}},
		{"bad slug in id", header + "nodes:\n  - id: Payments_API\n    type: service\n    name: Payments API\n",
			archyaml.Errors{{Path: "nodes[0].id", Line: 5, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"}}},
		{"bad slug in from", header + "edges:\n  - type: calls\n    from: Payments_API\n    to: ledger-api\n",
			archyaml.Errors{{Path: "edges[0].from", Line: 6, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"}}},
		{"bad slug in environment", "version: 1\nenvironment: Dev_1\nowner: platform\n",
			archyaml.Errors{{Path: "environment", Line: 2, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"}}},
		{"bad slug in owner", "version: 1\nenvironment: dev\nowner: Platform Team\n",
			archyaml.Errors{{Path: "owner", Line: 3, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"}}},
		{"document not a mapping", "- a\n- b\n",
			archyaml.Errors{{Path: "", Line: 1, Message: "must be of type object"}}},
		{"ordered by line, then path", "owner: platform\nextra: 1\nnodes:\n  - {id: a, type: service, name: A}\n",
			archyaml.Errors{
				{Path: "environment", Line: 1, Message: "is required"},
				{Path: "version", Line: 1, Message: "is required"},
				{Path: "extra", Line: 2, Message: "is not allowed"},
				{Path: "nodes[0].id", Line: 4, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"},
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := archyaml.Parse([]byte(tt.src))
			assert.Equal(t, tt.want, errs)
		})
	}
}

func TestParseNestedErrorInSecondDocument(t *testing.T) {
	src := header + "nodes:\n  - {id: payments-api, type: service, name: Payments API}\n" + // lines 1-5
		"---\n" + // line 6
		header + // lines 7-9
		"nodes:\n" + // line 10
		"  - id: ledger-api\n    type: service\n    name: Ledger API\n" + // lines 11-13
		"  - id: orders-db\n    type: database\n    name: Orders DB\n" + // lines 14-16
		"  - id: settlement-job\n    type: job\n    name: Settlement job\n" + // lines 17-19
		"    attributes:\n      port: 70000\n" // lines 20-21

	docs, errs := archyaml.Parse([]byte(src))
	assert.Empty(t, errs)
	require.Len(t, docs, 2)

	types := builtinTypes
	types.NodeTypes = append([]model.NodeType{}, builtinTypes.NodeTypes...)
	types.NodeTypes[1].AttributesSchema = map[string]any{"type": "object", "properties": map[string]any{
		"port": map[string]any{"type": "number", "minimum": 1, "maximum": 65535},
	}}
	assert.Equal(t, archyaml.Errors{{Document: 1, Path: "nodes[2].attributes.port", Line: 21, Message: "must be at most 65535"}},
		archyaml.Check(docs, types))
}

func TestCheck(t *testing.T) {
	nodes := "nodes:\n" + // line 4
		"  - {id: payments-api, type: service, name: Payments API}\n" + // line 5
		"  - {id: orders-db, type: database, name: Orders DB}\n" + // line 6
		"  - {id: vpc-dev, type: vpc, name: VPC dev}\n" // line 7
	tests := []struct {
		name string
		src  string
		want archyaml.Errors
	}{
		{"unknown node type", header + "nodes:\n  - id: payments-api\n    type: microservice\n    name: Payments API\n",
			archyaml.Errors{{Path: "nodes[0].type", Line: 6, Message: "unknown node type"}}},
		{"unknown edge type", header + nodes + "edges:\n  - type: talks_to\n    from: payments-api\n    to: orders-db\n",
			archyaml.Errors{{Path: "edges[0].type", Line: 9, Message: "unknown edge type"}}},
		{"attribute out of range", header + nodes + "edges:\n  - type: calls\n    from: payments-api\n    to: payments-api\n    attributes:\n      port: 70000\n",
			archyaml.Errors{{Path: "edges[0].attributes.port", Line: 13, Message: "must be at most 65535"}}},
		{"attribute not in enum", header + "nodes:\n  - id: payments-api\n    type: service\n    name: Payments API\n    attributes:\n      lifecycle: sunset\n",
			archyaml.Errors{{Path: "nodes[0].attributes.lifecycle", Line: 9, Message: "is not one of the allowed values"}}},
		{"attribute of the wrong type", header + nodes + "edges:\n  - type: calls\n    from: payments-api\n    to: payments-api\n    attributes: {protocol: https, port: '443'}\n",
			archyaml.Errors{{Path: "edges[0].attributes.port", Line: 12, Message: "must be of type number"}}},
		{"disallowed kind pair at to", header + nodes + "edges:\n  - type: stores_data_in\n    from: payments-api\n    to: vpc-dev\n",
			archyaml.Errors{{Path: "edges[0].to", Line: 11, Message: "edge type stores_data_in does not allow application → network"}}},
		{"disallowed kind pair at from", header + nodes + "edges:\n  - type: calls\n    from: orders-db\n    to: payments-api\n",
			archyaml.Errors{{Path: "edges[0].from", Line: 10, Message: "edge type calls does not allow infrastructure → application"}}},
		{"end outside the stream is not checked", header + nodes + "edges:\n  - {type: calls, from: payments-api, to: ledger-api}\n", nil},
		{"same id in another environment is not used", header + nodes + "---\nversion: 1\nenvironment: prod\nowner: platform\n" +
			"edges:\n  - {type: stores_data_in, from: payments-api, to: vpc-dev}\n", nil},
		{"ends in another document of the environment", header + nodes + "---\n" + header +
			"edges:\n  - {type: stores_data_in, from: payments-api, to: vpc-dev}\n",
			archyaml.Errors{{Document: 1, Path: "edges[0].to", Line: 13, Message: "edge type stores_data_in does not allow application → network"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			docs, errs := archyaml.Parse([]byte(tt.src))
			require.Empty(t, errs)
			assert.Equal(t, tt.want, archyaml.Check(docs, builtinTypes))
		})
	}
}

func TestParseSecrets(t *testing.T) {
	tests := []struct {
		name   string
		src    string
		want   archyaml.Errors
		secret string
	}{
		{"secret attribute name", header + "nodes:\n  - id: orders-db\n    type: database\n    name: Orders DB\n    attributes:\n      db_password: hunter2-orders\n",
			archyaml.Errors{{Path: "nodes[0].attributes.db_password", Line: 9, Message: "looks like a secret"}}, "hunter2-orders"},
		{"URL with a password", header + "nodes:\n  - id: orders-db\n    type: database\n    name: Orders DB\n    attributes:\n      dsn: postgres://u:p@host/db\n",
			archyaml.Errors{{Path: "nodes[0].attributes.dsn", Line: 9, Message: "looks like a secret"}}, "postgres://u:p@host/db"},
		{"AWS key in an array", header + "edges:\n  - type: calls\n    from: payments-api\n    to: ledger-api\n    attributes:\n      notes:\n        - fine\n        - AKIAIOSFODNN7EXAMPLE\n",
			archyaml.Errors{{Path: "edges[0].attributes.notes[1]", Line: 11, Message: "looks like a secret"}}, "AKIAIOSFODNN7EXAMPLE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := archyaml.Parse([]byte(tt.src))
			assert.Equal(t, tt.want, errs)
			assert.Contains(t, errs.Error(), tt.want[0].Path)
			assert.NotContains(t, errs.Error(), tt.secret)
		})
	}
}

func TestErrorsNeverHoldInput(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		input string
		want  archyaml.Errors
	}{
		{"pattern failure", header + "nodes:\n  - {id: Secret_Host_10_1_2_3, type: service, name: A}\n", "Secret_Host_10_1_2_3",
			archyaml.Errors{{Path: "nodes[0].id", Line: 5, Message: "must be a slug matching ^[a-z0-9][a-z0-9-]{1,62}$"}}},
		{"unknown key", header + "db-10-1-2-3.internal: 1\n", "",
			archyaml.Errors{{Path: "db-10-1-2-3.internal", Line: 4, Message: "is not allowed"}}},
		{"invalid YAML", header + "nodes:\n  - id: 'host-10-1-2-3\n", "host-10-1-2-3",
			archyaml.Errors{{Line: 5, Message: "invalid YAML"}}},
		{"invalid YAML in the second document", header + "---\n" + header + "nodes: [a,\n  b: 'pw-xyz\n", "pw-xyz",
			archyaml.Errors{{Document: 1, Line: 9, Message: "invalid YAML"}}},
		{"duplicate key", header + "owner: core-banking\n", "core-banking",
			archyaml.Errors{{Line: 4, Message: "invalid YAML"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := archyaml.Parse([]byte(tt.src))
			assert.Equal(t, tt.want, errs)
			for _, e := range errs {
				assert.NotContains(t, e.Message, "10-1-2-3")
				if tt.input != "" {
					assert.NotContains(t, e.Message, tt.input)
				}
			}
			if tt.input != "" {
				assert.False(t, strings.Contains(errs.Error(), tt.input))
			}
		})
	}
}

func TestDocumentLine(t *testing.T) {
	src := header + // lines 1-3
		"nodes:\n" + // line 4
		"  - id: payments-api\n    type: service\n    name: Payments API\n" + // lines 5-7
		"    attributes:\n      port: 443\n" + // lines 8-9
		"edges:\n" + // line 10
		"  - {type: calls, from: payments-api, to: ledger-api}\n" + // line 11
		"---\n" + // line 12
		header // lines 13-15
	docs, errs := archyaml.Parse([]byte(src))
	require.Empty(t, errs)
	require.Len(t, docs, 2)
	tests := []struct {
		doc  int
		path string
		want int
	}{
		{0, "", 1},
		{0, "owner", 3},
		{0, "nodes[0]", 5},
		{0, "nodes[0].type", 6},
		{0, "nodes[0].attributes.port", 9},
		{0, "nodes[0].description", 5},
		{0, "nodes[0].attributes.missing", 8},
		{0, "edges[0].to", 11},
		{1, "owner", 15},
		{1, "nodes[3].id", 13},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.doc)+" "+tt.path, func(t *testing.T) {
			assert.Equal(t, tt.want, docs[tt.doc].Line(tt.path))
		})
	}
}

// aliasBomb is a document whose attributes expand to 10^levels values through nested aliases.
func aliasBomb(levels int) string {
	var b strings.Builder
	b.WriteString(header + "x0: &a0 [lol, lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	for i := 1; i <= levels; i++ {
		p := "*a" + strconv.Itoa(i-1)
		b.WriteString("x" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" +
			strings.Repeat(p+", ", 9) + p + "]\n")
	}
	return b.String()
}

func TestCheckExpansion(t *testing.T) {
	anchors := header + // lines 1-3
		"nodes:\n" + // line 4
		"  - id: orders-api\n    type: service\n    name: Orders API\n" + // lines 5-7
		"    attributes: &common {lifecycle: active, criticality: high}\n" + // line 8
		"  - id: orders-db\n    type: database\n    name: Orders DB\n    attributes: *common\n" + // lines 9-12
		"  - <<: {type: service, name: Merged}\n    id: merged-api\n" // lines 13-14
	tests := []struct {
		name   string
		src    string
		budget int
		want   archyaml.Errors
	}{
		{"no aliases", header + "nodes:\n  - {id: a-api, type: service, name: A}\n", 0, nil},
		{"a few anchors", anchors, 1_000, nil},
		{"aliases within the budget", aliasBomb(3), 20_000, nil},
		{"alias bomb", aliasBomb(9), 1_000_000, archyaml.Errors{{Document: 0, Line: 1, Message: "too many aliases"}}},
		{"alias bomb in the second document", header + "---\n" + aliasBomb(30), 1_000_000,
			archyaml.Errors{{Document: 1, Line: 5, Message: "too many aliases"}}},
		{"invalid YAML is left to Parse", "nodes: [a,\n", 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			assert.Equal(t, tt.want, archyaml.CheckExpansion([]byte(tt.src), tt.budget))
			assert.Less(t, time.Since(start), time.Second)
		})
	}
}
