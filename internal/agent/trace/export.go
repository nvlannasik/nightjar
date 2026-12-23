package trace

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nvlannasik/nightjar/pkg/db"
)

// An export is the source of a replay: whole payloads, so it is bounded. One trace can hold hundreds of 512 KB
// tool results and the agent has 512 Mi. A var so a test can lower the byte bound.
var exportBytes int64 = 16 << 20

const exportEvents = 2000

// ErrTooLarge is a trace over 16 MB of payload text or 2,000 events; no payload was read.
var ErrTooLarge = errors.New("trace: too large to export")

// Stored is one agent_events row whole. The payload's values stay raw JSON as stored, so a number is never
// re-formatted and a tool schema keeps its key order.
type Stored struct {
	ThreadTs, Kind string
	Seq            int
	Name, Outcome  *string
	Payload        map[string]json.RawMessage
	CreatedAt      time.Time
}

const (
	// exportSizeSQL: agent_events_thread (thread_ts, seq) serves the equality arm; the delegates' arm is read
	// off the same rows (starts_with is not an index condition). The sum is in bytes of the stored text, and
	// the count is capped by LIMIT so a runaway thread is not counted to the end.
	exportSizeSQL = `SELECT count(*), coalesce(sum(octet_length(payload::text)), 0)::bigint FROM (
	                   SELECT payload FROM agent_events
	                    WHERE thread_ts = $1 OR starts_with(thread_ts, $1 || '/sub-') LIMIT $2) e`
	// exportReadSQL: the same rows, in write order.
	exportReadSQL = `SELECT thread_ts, seq, kind, name, outcome, payload, created_at FROM agent_events
	                  WHERE thread_ts = $1 OR starts_with(thread_ts, $1 || '/sub-')
	                  ORDER BY id LIMIT $2`
)

// Export is the thread's events and its delegates', whole, in write order. The size is summed by the database
// first, in the same snapshot: past exportBytes of payload text or exportEvents events nothing is read and the
// answer is ErrTooLarge. A thread with no events is an empty list.
func (s *Store) Export(ctx context.Context, threadTs string) ([]Stored, error) {
	if s.pool == nil {
		return nil, nil
	}
	var out []Stored
	err := db.ReadTx(ctx, s.pool, func(tx pgx.Tx) error {
		var n int
		var bytes int64
		if err := tx.QueryRow(ctx, exportSizeSQL, threadTs, exportEvents+1).Scan(&n, &bytes); err != nil {
			return err
		}
		if n > exportEvents || bytes > exportBytes {
			return ErrTooLarge
		}
		rows, err := tx.Query(ctx, exportReadSQL, threadTs, exportEvents)
		if err != nil {
			return err
		}
		defer rows.Close()
		out = make([]Stored, 0, n)
		for rows.Next() {
			var e Stored
			if err := rows.Scan(&e.ThreadTs, &e.Seq, &e.Kind, &e.Name, &e.Outcome, &e.Payload, &e.CreatedAt); err != nil {
				return err
			}
			if e.Payload == nil {
				e.Payload = map[string]json.RawMessage{}
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
