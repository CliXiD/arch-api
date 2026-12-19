// Package schema holds the JSON Schema of the team YAML format, embedded into the binary.
package schema

import _ "embed"

// JSON is arch.schema.json, served at GET /schema/arch.json and used to validate team files.
//
//go:embed arch.schema.json
var JSON []byte
