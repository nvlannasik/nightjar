package topology

import (
	"io/fs"
	"regexp"
	"slices"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/cache"
)

// Store is one thing a dependency holds (a Postgres table, a Redis key namespace) or, for a queue, an end of
// it. ID is set only where two parents share one node: the SQS response queue, which the LLM path and the
// GitOps path both read, routed by requestId; drawing it twice would state the opposite.
type Store struct {
	ID     *string `json:"id"`
	Label  string  `json:"label"`
	Detail string  `json:"detail"`
}

// createTable is not a SQL parser: these are our own migrations. A malformed file yields no match.
var createTable = regexp.MustCompile(`(?i)create\s+table\s+(?:if\s+not\s+exists\s+)?(?:[a-z0-9_]+\.)?([a-z0-9_]+)`)

var tables = sync.OnceValue(func() []Store {
	files, _ := fs.Glob(migrations.FS, "*.sql") // sorted: the numbering is the order, as db.Migrate applies it
	out := []Store{}
	for _, f := range files {
		sql, err := fs.ReadFile(migrations.FS, f)
		if err != nil {
			continue
		}
		for _, m := range createTable.FindAllSubmatch(sql, -1) {
			// the first migration to create a table owns it: a later IF NOT EXISTS is not a second table
			if !slices.ContainsFunc(out, func(s Store) bool { return s.Label == string(m[1]) }) {
				out = append(out, Store{Label: string(m[1]), Detail: f})
			}
		}
	}
	return out
})

// PostgresTables are the tables the embedded migrations create, each with the migration that introduced it,
// in migration order. Derived, never listed by hand: a list of five tables is right until migration 008.
// Read once; the migrations cannot change while the process lives.
func PostgresTables() []Store { return tables() }

// RedisKeys are the key namespaces the writing packages declare, as prefix:*.
func RedisKeys() []Store {
	out := []Store{}
	for _, list := range [][]cache.KeySpace{memory.Keys, alerts.Keys, slack.Keys} {
		for _, k := range list {
			out = append(out, Store{Label: k.Prefix + ":*", Detail: k.Holds})
		}
	}
	return out
}
