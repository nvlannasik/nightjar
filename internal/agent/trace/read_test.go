package trace

import (
	"context"
	"strings"
	"testing"
)

func seedEvent(t *testing.T, s *Store, thread, kind string, payload string) {
	t.Helper()
	name := "n-" + kind
	if _, err := s.pool.Exec(context.Background(),
		`INSERT INTO agent_events (thread_ts, seq, kind, name, outcome, payload) VALUES ($1, 0, $2, $3, 'ok', $4::jsonb)`,
		thread, kind, name, payload); err != nil {
		t.Fatal(err)
	}
}

func TestTimeline(t *testing.T) {
	s := NewStore(newDB(t))
	long := strings.Repeat("é", 300)
	seedEvent(t, s, "17.1", "start", `{"otelTraceId":"x"}`)
	seedEvent(t, s, "17.1", "llm", `{"ms": 12.5, "detail": "d"}`)
	seedEvent(t, s, "17.1/sub-1", "tool", `{"result": "line one\nline two\nline three"}`)
	seedEvent(t, s, "17.1", "tool", `{"result": "`+long+`\nsecond"}`)
	seedEvent(t, s, "17.1", "tool", `{"detail": "boom"}`)
	seedEvent(t, s, "17.1", "end", `{}`)
	seedEvent(t, s, "17.10", "tool", `{"result": "other thread"}`)
	got, err := s.Timeline(context.Background(), "17.1")
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	if got[0].Kind != "llm" || got[0].Run != "main" || *got[0].Ms != 12.5 || *got[0].Detail != "d" || got[0].Size != nil || got[0].FirstLine != nil {
		t.Errorf("llm: %+v", got[0])
	}
	if got[1].Run != "sub-1" || *got[1].Size != 28 || *got[1].FirstLine != "line one" {
		t.Errorf("sub: %+v size=%v", got[1], got[1].Size)
	}
	if *got[2].Size != 307 || len([]rune(*got[2].FirstLine)) != 160 {
		t.Errorf("cut: %d %d", *got[2].Size, len([]rune(*got[2].FirstLine)))
	}
	if got[3].Size != nil || got[3].FirstLine != nil || *got[3].Detail != "boom" {
		t.Errorf("a result-less row: %+v", got[3])
	}
	if got[0].ID >= got[1].ID {
		t.Error("id order")
	}
	if none, err := s.Timeline(context.Background(), "nope"); err != nil || none == nil || len(none) != 0 {
		t.Errorf("%v %v", none, err)
	}
}

func TestOtelTraceID(t *testing.T) {
	s := NewStore(newDB(t))
	ctx := context.Background()
	if id, err := s.OtelTraceID(ctx, "17.1"); err != nil || id != "" {
		t.Fatal(id, err)
	}
	seedEvent(t, s, "17.1", "start", `{"otelTraceId":"old"}`)
	seedEvent(t, s, "17.1", "start", `{"otelTraceId":"new"}`)
	seedEvent(t, s, "17.1", "start", `{}`)
	seedEvent(t, s, "17.1/sub-1", "start", `{"otelTraceId":"delegate"}`)
	if id, err := s.OtelTraceID(ctx, "17.1"); err != nil || id != "new" {
		t.Fatal(id, err)
	}
}
