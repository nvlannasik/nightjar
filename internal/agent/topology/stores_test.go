package topology

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/migrations"
)

// Against the SHIPPED migrations, not a fixture: the page lists the tables that ship.
func TestTablesAreReadOutOfTheShippedMigrations(t *testing.T) {
	var names []string
	for _, s := range PostgresTables() {
		names = append(names, s.Label)
	}
	for _, want := range []string{"incidents", "remediations", "incident_feedback", "remediation_checks", "llm_usage", "users", "sessions"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is not listed in %v", want, names)
		}
	}
}

// Every table names the embedded migration that creates it, and the list is in migration order, each table once.
func TestEveryTableNamesTheMigrationThatCreatesIt(t *testing.T) {
	seen := map[string]bool{}
	last := ""
	for _, s := range PostgresTables() {
		sql, err := fs.ReadFile(migrations.FS, s.Detail)
		if err != nil {
			t.Fatalf("%s names a missing file %q: %v", s.Label, s.Detail, err)
		}
		if !regexp.MustCompile(`(?i)create\s+table\s+(if\s+not\s+exists\s+)?(\w+\.)?` + s.Label + `\b`).Match(sql) {
			t.Errorf("%s is not created by %s", s.Label, s.Detail)
		}
		if seen[s.Label] || s.Detail < last {
			t.Errorf("%s: listed twice or out of order (%s after %s)", s.Label, s.Detail, last)
		}
		seen[s.Label], last = true, s.Detail
	}
	if PostgresTables()[0].Label != "incidents" {
		t.Error("the first migration creates incidents")
	}
}

func TestTheRedisKeysCoverEveryWriter(t *testing.T) {
	var labels []string
	for _, s := range RedisKeys() {
		labels = append(labels, s.Label)
		if s.Detail == "" {
			t.Errorf("%s says nothing about what it holds", s.Label)
		}
	}
	if got := strings.Join(labels, " "); got != "conv:* rca:* skills:* cluster:* vm:* channel:* dedup:* inflight:* resume:* threadlock:*" {
		t.Fatalf("got %s", got)
	}
}

// A migration whose CREATE TABLE the parser does not see would be missing from the page with nothing failing:
// every CREATE TABLE statement in every shipped file must be one the parser read, however it is spelled.
func TestTheParserSeesEveryCreateTable(t *testing.T) {
	anyCreate := regexp.MustCompile(`(?i)create\s+(?:\w+\s+)*table\b`)
	files, _ := fs.Glob(migrations.FS, "*.sql")
	for _, f := range files {
		sql, _ := fs.ReadFile(migrations.FS, f)
		if n, m := len(anyCreate.FindAll(sql, -1)), len(createTable.FindAll(sql, -1)); n != m {
			t.Errorf("%s has %d CREATE TABLE statements and the parser read %d", f, n, m)
		}
	}
}
