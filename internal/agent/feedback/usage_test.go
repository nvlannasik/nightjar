package feedback

import (
	"context"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// idLLM answers the extraction and remembers the correlation id the call ran under.
type idLLM struct{ id string }

func (f *idLLM) Chat(ctx context.Context, _ []wire.Message, _ []wire.ToolDefinition, _ string) (llm.Response, error) {
	f.id = logger.CorrelationID(ctx)
	return llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: `{"confirmed_root_cause":"the database was down","action_taken":null,"outcome":"resolved"}`}},
		Usage: &wire.TokenUsage{InputTokens: 3, OutputTokens: 2}}, Backend: "glm"}, nil
}

// The extraction is attributed to the incident's thread: the LLM call runs under its correlation id and
// its llm_usage row carries it (CI runs it against Postgres).
func TestLearnRecordsUsageUnderTheThread(t *testing.T) {
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	m := &idLLM{}
	st := &learnStore{id: 208, res: incidents.FeedbackStored}
	if _, err := NewLearner(st, m, nil, usage.New(pool)).Learn(context.Background(), "C1", "1.1", "U1", "2.2", "transcript", "the database was down"); err != nil {
		t.Fatal(err)
	}
	var thread, backend string
	if err := pool.QueryRow(context.Background(), `SELECT thread_ts, backend FROM llm_usage`).Scan(&thread, &backend); err != nil {
		t.Fatal(err)
	}
	if m.id != "1.1" || thread != "1.1" || backend != "glm" {
		t.Fatalf("correlation id %q, usage row thread %q backend %q", m.id, thread, backend)
	}
}
