package postmortem

import (
	"context"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// TS draft-usage.test.ts: the draft's one LLM call is recorded under the incident's Slack thread, and
// a draft with no thread still records its row, with thread_ts NULL. A response with no usage records
// nothing. Real llm_usage rows (CI runs it against Postgres).
func TestDraftRecordsItsUsageUnderTheThread(t *testing.T) {
	pool := newDB(t)
	resp := textResp("## Summary\nok")
	resp.Usage = &wire.TokenUsage{InputTokens: 10, OutputTokens: 5}
	d := NewDrafter(&fakeLLM{resp: resp}, trace.New(nil, "prod", ""), nil, usage.New(pool))
	for _, thread := range []string{"T123", ""} {
		if _, _, err := d.Draft(context.Background(), fixture(), thread); err != nil {
			t.Fatal(err)
		}
	}
	none := NewDrafter(&fakeLLM{resp: textResp("## Summary\nok")}, trace.New(nil, "prod", ""), nil, usage.New(pool))
	if _, _, err := none.Draft(context.Background(), fixture(), "T-NONE"); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(context.Background(), `SELECT thread_ts, input_tokens, output_tokens FROM llm_usage ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var th *string
		var in, out int
		if err := rows.Scan(&th, &in, &out); err != nil {
			t.Fatal(err)
		}
		s := "null"
		if th != nil {
			s = *th
		}
		if in != 10 || out != 5 {
			t.Errorf("%s: tokens %d/%d", s, in, out)
		}
		got = append(got, s)
	}
	if len(got) != 2 || got[0] != "T123" || got[1] != "null" {
		t.Fatalf("rows %v: the thread's, then NULL; nothing for a response without usage", got)
	}
}

// A nil usage store (no Postgres) drafts all the same.
func TestDraftWithNoUsageStoreStillDrafts(t *testing.T) {
	resp := textResp("## Summary\nok")
	resp.Usage = &wire.TokenUsage{InputTokens: 1}
	md, _, err := NewDrafter(&fakeLLM{resp: resp}, trace.New(nil, "prod", ""), nil, nil).Draft(context.Background(), fixture(), "T")
	if err != nil || md == "" {
		t.Fatal(md, err)
	}
}
