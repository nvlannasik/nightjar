package usage

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// newDB: a migrated throwaway database.
func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestNilPoolIsSilentNoOp(t *testing.T) {
	buf := captureLog(t)
	s := New(nil)
	s.Record(context.Background(), Row{ThreadTs: "1.1"})
	s.LinkToIncident(context.Background(), 1, "1.1")
	var none *Store // I6: a typed nil wired as remediation's or intake's UsageRecorder is off, not a panic
	none.Record(context.Background(), Row{ThreadTs: "1.1"})
	none.LinkToIncident(context.Background(), 1, "1.1")
	if buf.Len() != 0 {
		t.Fatalf("logged: %s", buf)
	}
}

func TestClosedPoolIsSwallowedWithWarn(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/x")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	buf := captureLog(t)
	s := New(pool)
	s.Record(context.Background(), Row{ThreadTs: "1.1"})
	s.LinkToIncident(context.Background(), 7, "1.1")
	out := buf.String()
	for _, want := range []string{"insert failed (cost data point lost, investigation unaffected)", "backfill failed for incident 7", `"level":"WARN"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q: %s", want, out)
		}
	}
}

type dbRow struct {
	thread, backend, route, model *string
	in, out, cr, cc               int
	incident                      *int64
}

func rows(t *testing.T, pool *pgxpool.Pool) []dbRow {
	t.Helper()
	r, err := pool.Query(context.Background(), `SELECT thread_ts, backend, route, model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, incident_id FROM llm_usage ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out []dbRow
	for r.Next() {
		var d dbRow
		if err := r.Scan(&d.thread, &d.backend, &d.route, &d.model, &d.in, &d.out, &d.cr, &d.cc, &d.incident); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestRecordStoresRowAndEmptyAsNull(t *testing.T) {
	pool := newDB(t)
	s := New(pool)
	ctx := context.Background()
	s.Record(ctx, Row{ThreadTs: "1.1", Backend: "glm", Route: "heavy", Model: "m", Usage: wire.TokenUsage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4}})
	s.Record(ctx, Row{Usage: wire.TokenUsage{InputTokens: 5}})
	got := rows(t, pool)
	if len(got) != 2 {
		t.Fatalf("rows %d", len(got))
	}
	a, b := got[0], got[1]
	if *a.thread != "1.1" || *a.backend != "glm" || *a.route != "heavy" || *a.model != "m" || a.in != 1 || a.out != 2 || a.cr != 3 || a.cc != 4 || a.incident != nil {
		t.Fatalf("row 0: %+v", a)
	}
	if b.thread != nil || b.backend != nil || b.route != nil || b.model != nil || b.in != 5 {
		t.Fatalf("row 1 should store NULLs: %+v", b)
	}
}

func TestLinkToIncident(t *testing.T) {
	pool := newDB(t)
	s := New(pool)
	ctx := context.Background()
	for _, th := range []string{"1.1", "1.1/sub-1", "1.1/sub-2", "1.10", "1.1x/sub-1", "2.2"} {
		s.Record(ctx, Row{ThreadTs: th})
	}
	for i := 1; i <= 2; i++ {
		if _, err := pool.Exec(ctx, `INSERT INTO incidents (id, alertname, rca) VALUES ($1, 'a', 'r')`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.LinkToIncident(ctx, 1, "1.1")
	s.Record(ctx, Row{ThreadTs: "1.1"}) // a later row, then a second incident in the same thread
	s.LinkToIncident(ctx, 2, "1.1")
	want := map[string]int64{"1.1": 1, "1.1/sub-1": 1, "1.1/sub-2": 1}
	var late int
	for i, d := range rows(t, pool) {
		th := *d.thread
		switch {
		case i == 6 && d.incident != nil && *d.incident == 2:
			late++
		case want[th] != 0 && i < 6:
			if d.incident == nil || *d.incident != want[th] {
				t.Fatalf("%s: incident %v, want %d", th, d.incident, want[th])
			}
		case i < 6 && d.incident != nil:
			t.Fatalf("%s must stay unlinked (LIKE is anchored to <ts>/sub-)", th)
		}
	}
	if late != 1 {
		t.Fatal("second incident did not claim only the unlinked row")
	}
}

func TestHungPoolReturnsWithinTimeoutAndWarns(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers: the pool's connect hangs
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@"+ln.Addr().String()+"/x?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	old := writeTimeout
	writeTimeout = 200 * time.Millisecond
	defer func() { writeTimeout = old }()
	buf := captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a cancelled investigation still gets its write attempted, and still returns
	start := time.Now()
	New(pool).Record(ctx, Row{ThreadTs: "1.1"})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Record blocked %s", d)
	}
	if out := buf.String(); !strings.Contains(out, "insert failed") || !strings.Contains(out, "deadline exceeded") {
		t.Fatalf("no warn: %s", buf)
	}
}
