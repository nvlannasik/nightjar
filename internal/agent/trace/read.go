package trace

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Event is one harness event of an investigation, as the dashboard shows it.
type Event struct {
	ID                               int64
	Run, Kind                        string // Run is "main" or "sub-N", the suffix of a delegate's thread
	Name, Outcome, Detail, FirstLine *string
	Size                             *int // a tool result's length in characters
	Ms                               *float64
	CreatedAt                        time.Time
}

const (
	timelineLimit = 2000
	firstLineMax  = 160
)

// Timeline is the thread's events and its delegates', in write order. Start and end events are left out (a
// start payload is ~20 KB), and a tool result comes as its size and first line only: one can be 512 KB.
func (s *Store) Timeline(ctx context.Context, threadTs string) ([]Event, error) {
	out := []Event{}
	if s.pool == nil {
		return out, nil
	}
	// starts_with, not LIKE: a thread id is never a pattern, and 17.1 must not match 17.10.
	rows, err := s.pool.Query(ctx,
		`SELECT id, thread_ts, kind, name, outcome, payload->>'detail', length(payload->>'result'),
		        left(split_part(payload->>'result', E'\n', 1), $2), ms::float8, created_at
		   FROM agent_events
		  WHERE (thread_ts = $1 OR starts_with(thread_ts, $1 || '/sub-')) AND kind NOT IN ('start', 'end')
		  ORDER BY id LIMIT $3`, threadTs, firstLineMax, timelineLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		var thread string
		if err := rows.Scan(&e.ID, &thread, &e.Kind, &e.Name, &e.Outcome, &e.Detail, &e.Size, &e.FirstLine, &e.Ms, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Run = "main"
		if thread != threadTs {
			e.Run = strings.TrimPrefix(thread, threadTs+"/")
		}
		if e.FirstLine != nil {
			l := strings.TrimRight(*e.FirstLine, "\r") // a CRLF result
			e.FirstLine = &l
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OtelTraceID is the newest top-level run on the thread that carried an OpenTelemetry trace, "" for none. A
// delegate's run shares its parent's trace, so its own row is not looked at.
func (s *Store) OtelTraceID(ctx context.Context, threadTs string) (string, error) {
	if s.pool == nil {
		return "", nil
	}
	var id string
	err := s.pool.QueryRow(ctx,
		`SELECT payload->>'otelTraceId' FROM agent_events
		  WHERE thread_ts = $1 AND kind = 'start' AND payload->>'otelTraceId' IS NOT NULL
		  ORDER BY created_at DESC, id DESC LIMIT 1`, threadTs).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}
