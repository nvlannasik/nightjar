package trace

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nvlannasik/nightjar/pkg/db"
)

// Harness is what the gates around the model did over 30 days, and how long its calls took over 7.
type Harness struct {
	Runs7, Runs30 int
	Gates         []GateRow
	LLM           []LLMRow
}

// GateRow is how often one gate decided one outcome. A nudge's resolution (accepted, restored, kept-earlier) is
// an outcome of its own.
type GateRow struct {
	Name, Outcome string
	D7, D30       int
}

// LLMRow is one backend's call latency in milliseconds.
type LLMRow struct {
	Backend         string
	Calls, P50, P95 int
}

// GateDay is one UTC day of a gate's decisions; GateEvent is one of them.
type GateDay struct {
	Day   string
	Count int
}

type GateEvent struct {
	ThreadTs, Outcome, Detail string
	CreatedAt                 time.Time
	IncidentID                *int64 // the top-level incident of the thread, nil when it has none
}

// GateDrill is one gate: its 30 days and its newest events.
type GateDrill struct {
	Daily  []GateDay
	Events []GateEvent
}

// Every statement below reads source, phase, run and ms from the stored columns of migrations/027, never from
// the payload: a start payload is ~20 KB a row, and reading those out of it cost 1.4 s on 2026-11-30.
const (
	// runsSQL: agent_events_gate (kind, name, created_at) serves kind = 'start' and the created_at bound; the
	// rest filters the few hundred rows that come back. Investigations only: a delegate's run and the proposal
	// run belong to an investigation the parent already counted.
	runsSQL = `SELECT count(*) FILTER (WHERE created_at > now() - interval '7 days'), count(*)
	             FROM agent_events
	            WHERE kind = 'start' AND created_at > now() - interval '30 days'
	              AND source = 'prod' AND phase = 'investigate' AND thread_ts NOT LIKE '%/sub-%'
	            LIMIT 1`
	// gatesSQL: agent_events_gate serves kind = 'gate' and the created_at bound.
	gatesSQL = `SELECT name, outcome, count(*) FILTER (WHERE created_at > now() - interval '7 days'), count(*)
	              FROM agent_events
	             WHERE kind = 'gate' AND created_at > now() - interval '30 days' AND source = 'prod'
	             GROUP BY name, outcome ORDER BY count(*) DESC, name, outcome LIMIT 500`
	// llmSQL: an llm row has no source of its own; the run's start row says prod or bench. Each side is
	// MATERIALIZED and joined on two small text columns. agent_events_gate serves both kind filters (kind =
	// 'start' and kind = 'llm' with the created_at bound).
	llmSQL = `WITH runs AS MATERIALIZED (
	            SELECT run FROM agent_events
	             WHERE kind = 'start' AND source = 'prod' AND created_at > now() - interval '8 days'
	          ), llm AS MATERIALIZED (
	            SELECT name, run, ms FROM agent_events
	             WHERE kind = 'llm' AND created_at > now() - interval '7 days' AND ms IS NOT NULL
	          )
	          SELECT coalesce(l.name, '(unknown)'), count(*),
	                 floor(percentile_cont(0.5) WITHIN GROUP (ORDER BY l.ms) + 0.5)::int,
	                 floor(percentile_cont(0.95) WITHIN GROUP (ORDER BY l.ms) + 0.5)::int
	            FROM llm l JOIN runs r ON r.run = l.run
	           GROUP BY 1 ORDER BY 4 DESC, 1 LIMIT 50`
	// dailySQL: thirty UTC days whatever the session's time zone says. agent_events_gate serves kind = 'gate',
	// name and the created_at range of each day.
	dailySQL = `SELECT to_char(d, 'YYYY-MM-DD'), count(e.id)
	              FROM generate_series(date_trunc('day', now() AT TIME ZONE 'UTC') - interval '29 days',
	                                   date_trunc('day', now() AT TIME ZONE 'UTC'), interval '1 day') d
	              LEFT JOIN agent_events e
	                ON e.kind = 'gate' AND e.name = $1 AND e.source = 'prod'
	               AND e.created_at >= d AT TIME ZONE 'UTC' AND e.created_at < (d + interval '1 day') AT TIME ZONE 'UTC'
	             GROUP BY d ORDER BY d LIMIT 30`
	// gateEventsSQL: agent_events_gate serves kind = 'gate', name and the newest-first order; the incidents row is
	// one probe of idx_incidents_thread. Only a gate row's own detail is read from a payload (a sentence). A
	// child row shares its parent's thread_ts, so without topLevel an event could name a merged-in child.
	gateEventsSQL = `SELECT e.thread_ts, e.outcome, e.payload->>'detail', e.created_at, i.id
	                   FROM agent_events e
	                   LEFT JOIN LATERAL (
	                     SELECT id FROM incidents
	                      WHERE thread_ts = split_part(e.thread_ts, '/', 1) AND ` + topLevel + `
	                      ORDER BY id DESC LIMIT 1
	                   ) i ON true
	                  WHERE e.kind = 'gate' AND e.name = $1 AND e.source = 'prod'
	                  ORDER BY e.created_at DESC, e.id DESC LIMIT 100`
	// topLevel is incidents.TopLevel (that package imports this one, so it is written twice; a test there pins them).
	topLevel = "parent_id IS NULL AND rca NOT LIKE 'Merged into%'"
)

// TopLevel is the predicate the gate events join incidents by.
const TopLevel = topLevel

// Harness reads the three statements in one snapshot, so the run count and the gate counts agree.
func (s *Store) Harness(ctx context.Context) (Harness, error) {
	h := Harness{Gates: []GateRow{}, LLM: []LLMRow{}}
	if s.pool == nil {
		return h, nil
	}
	b := &pgx.Batch{}
	b.Queue(runsSQL)
	b.Queue(gatesSQL)
	b.Queue(llmSQL)
	err := db.ReadOnly(ctx, s.pool, b, func(br pgx.BatchResults) error {
		if err := br.QueryRow().Scan(&h.Runs7, &h.Runs30); err != nil {
			return err
		}
		rows, err := br.Query()
		if err != nil {
			return err
		}
		for rows.Next() {
			var g GateRow
			if err := rows.Scan(&g.Name, &g.Outcome, &g.D7, &g.D30); err != nil {
				return err
			}
			h.Gates = append(h.Gates, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = br.Query()
		if err != nil {
			return err
		}
		for rows.Next() {
			var l LLMRow
			if err := rows.Scan(&l.Backend, &l.Calls, &l.P50, &l.P95); err != nil {
				return err
			}
			h.LLM = append(h.LLM, l)
		}
		rows.Close()
		return rows.Err()
	})
	return h, err
}

// Gate reads one gate's 30 days and its newest 100 events in one snapshot. The name is not validated here: the
// API checks it against GateNames before it asks.
func (s *Store) Gate(ctx context.Context, name string) (GateDrill, error) {
	g := GateDrill{Daily: []GateDay{}, Events: []GateEvent{}}
	if s.pool == nil {
		return g, nil
	}
	b := &pgx.Batch{}
	b.Queue(dailySQL, name)
	b.Queue(gateEventsSQL, name)
	err := db.ReadOnly(ctx, s.pool, b, func(br pgx.BatchResults) error {
		rows, err := br.Query()
		if err != nil {
			return err
		}
		for rows.Next() {
			var d GateDay
			if err := rows.Scan(&d.Day, &d.Count); err != nil {
				return err
			}
			g.Daily = append(g.Daily, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = br.Query()
		if err != nil {
			return err
		}
		for rows.Next() {
			var e GateEvent
			var detail *string
			if err := rows.Scan(&e.ThreadTs, &e.Outcome, &detail, &e.CreatedAt, &e.IncidentID); err != nil {
				return err
			}
			if detail != nil {
				e.Detail = *detail
			}
			g.Events = append(g.Events, e)
		}
		rows.Close()
		return rows.Err()
	})
	return g, err
}
