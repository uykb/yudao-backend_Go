package migrations

import "embed"

// FS embeds ordered SQLite migration scripts into the single binary.
//
//go:embed *.sql
var FS embed.FS
