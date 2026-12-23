package trace

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sqlLog records every statement the pool runs.
type sqlLog struct {
	mu  sync.Mutex
	sql []string
}

func (l *sqlLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	l.sql = append(l.sql, d.SQL)
	l.mu.Unlock()
	return ctx
}

func (l *sqlLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *sqlLog) read() (n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, q := range l.sql {
		if strings.Contains(q, "payload,") && strings.Contains(q, "ORDER BY id") {
			n++
		}
	}
	return n
}

func logged(t *testing.T, pool *pgxpool.Pool) (*Store, *sqlLog) {
	t.Helper()
	cfg := pool.Config()
	l := &sqlLog{}
	cfg.ConnConfig.Tracer = l
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return NewStore(p), l
}

func TestExportIsTheStoredEventsInIdOrderDelegatesIncluded(t *testing.T) {
	pool := newDB(t)
	put(t, pool, "17.1", "start", "", "", `{"run":"a","n":1.0,"big":12345678901234567890,"nest":{"z":1,"a":2}}`, 3*time.Minute)
	put(t, pool, "17.1/sub-1", "tool", "k8s_get", "ok", `{"result":"x"}`, 2*time.Minute)
	put(t, pool, "17.10", "tool", "other", "ok", `{}`, time.Minute) // 17.1 is not a prefix of another thread
	put(t, pool, "17.1", "end", "", "", `{}`, time.Minute)
	got, err := NewStore(pool).Export(context.Background(), "17.1")
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	if got[0].Kind != "start" || got[1].ThreadTs != "17.1/sub-1" || got[2].Kind != "end" {
		t.Errorf("order: %+v", got)
	}
	if got[1].Name == nil || *got[1].Name != "k8s_get" || got[0].Name != nil || got[1].Outcome == nil || got[0].CreatedAt.IsZero() {
		t.Errorf("columns: %+v", got[:2])
	}
	// the payload leaves as stored: a number is never re-formatted, nested key order is kept
	if string(got[0].Payload["big"]) != "12345678901234567890" || string(got[0].Payload["nest"]) != `{"a": 2, "z": 1}` && string(got[0].Payload["nest"]) != `{"z": 1, "a": 2}` {
		t.Errorf("payload: %s %s", got[0].Payload["big"], got[0].Payload["nest"])
	}
	if none, err := NewStore(pool).Export(context.Background(), "nope"); err != nil || len(none) != 0 {
		t.Errorf("an unknown thread is no events, not an error: %v %v", none, err)
	}
}

func TestExportRefusesPastTheByteBoundBeforeReadingAPayload(t *testing.T) {
	pool := newDB(t)
	put(t, pool, "1.1", "tool", "a", "ok", `{"r":"é"}`, time.Minute)         // jsonb text {"r": "é"}: 11 bytes
	put(t, pool, "1.1/sub-1", "tool", "b", "ok", `{"r":"abc"}`, time.Minute) // 12 bytes
	s, l := logged(t, pool)
	old := exportBytes
	t.Cleanup(func() { exportBytes = old })
	exportBytes = 23
	if got, err := s.Export(context.Background(), "1.1"); err != nil || len(got) != 2 {
		t.Fatalf("exactly at the bound passes: %v %v", got, err)
	}
	reads := l.read()
	if reads == 0 {
		t.Fatal("the recorder does not see a payload read")
	}
	exportBytes = 22
	got, err := s.Export(context.Background(), "1.1")
	if !errors.Is(err, ErrTooLarge) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if l.read() != reads {
		t.Error("a payload was read for a trace that is refused")
	}
}

func TestExportRefusesMoreThanTwoThousandEventsNeverASilentlyShorterTrace(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	add := func(n int) {
		if _, err := pool.Exec(ctx, `INSERT INTO agent_events (thread_ts, seq, kind, payload)
			SELECT '5.5', g, 'tool', '{}' FROM generate_series(1, $1) g`, n); err != nil {
			t.Fatal(err)
		}
	}
	add(2000)
	s, l := logged(t, pool)
	if got, err := s.Export(ctx, "5.5"); err != nil || len(got) != 2000 {
		t.Fatalf("2000 events pass: %d %v", len(got), err)
	}
	reads := l.read()
	add(1)
	if got, err := s.Export(ctx, "5.5"); !errors.Is(err, ErrTooLarge) || got != nil {
		t.Fatalf("2001 events: %d %v", len(got), err)
	}
	if l.read() != reads {
		t.Error("a payload was read for a trace that is refused")
	}
}

func TestExportNilPoolIsNoEvents(t *testing.T) {
	if got, err := NewStore(nil).Export(context.Background(), "1.1"); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}
