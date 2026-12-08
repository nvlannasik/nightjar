// Package migrations embeds the SQL files shared byte for byte with the TypeScript agent.
package migrations

import "embed"

// FS holds migrations/*.sql; pass it to db.Migrate.
//
//go:embed *.sql
var FS embed.FS
