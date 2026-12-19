// Package pbpincidents embeds shared database schema and taxonomy assets so the
// Go CLI is self-contained when built as a single binary.
package pbpincidents

import _ "embed"

//go:embed schema.sql
var SchemaSQL string

//go:embed taxonomy.json
var TaxonomyJSON []byte

//go:embed schemas/breaking_event.schema.json
var BreakingEventSchemaJSON []byte
