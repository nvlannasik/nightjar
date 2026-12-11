package vm

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the Postgres side of the VM agent (migrations 018-025, TS VmStore). With no pool every
// read is empty and every write a no-op: the agent without incident memory has no VM actions either.
type Store struct{ pool *pgxpool.Pool }

// NewStore wraps pool, which may be nil.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Heartbeat upserts the host. A nil snapshot (an agent before version 3) keeps the last one it sent;
// the place (version 4+) is overwritten each time. A snapshot also records a history point.
func (s *Store) Heartbeat(ctx context.Context, host string, units []string, version string, snapshot map[string]any, place HostPlace) error {
	if s.pool == nil {
		return nil
	}
	if units == nil {
		units = []string{}
	}
	var snap any
	if snapshot != nil {
		b, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		snap = string(b)
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO vm_hosts (name, units, version, last_seen, snapshot, snapshot_at, cluster, node)
       VALUES ($1, $2, $3, now(), $4::jsonb, CASE WHEN $4::jsonb IS NULL THEN NULL ELSE now() END, $5, $6)
       ON CONFLICT (name) DO UPDATE SET units = EXCLUDED.units, version = EXCLUDED.version, last_seen = now(),
         snapshot = COALESCE(EXCLUDED.snapshot, vm_hosts.snapshot),
         snapshot_at = COALESCE(EXCLUDED.snapshot_at, vm_hosts.snapshot_at),
         cluster = EXCLUDED.cluster, node = EXCLUDED.node`,
		host, units, version, snap, place.Cluster, place.Node)
	if err != nil {
		return err
	}
	if snapshot != nil {
		s.recordHistory(ctx, host, snapshot)
	}
	return nil
}

// recordHistory: one point per host per 5 minutes (290 s: heartbeats come every ~60 s), pruned past 7
// days in the same breath. A failure costs the point, never the heartbeat.
func (s *Store) recordHistory(ctx context.Context, host string, snapshot map[string]any) {
	point := HistoryPointOf(snapshot)
	if point == nil {
		return
	}
	b, err := json.Marshal(point)
	if err == nil {
		var tag interface{ RowsAffected() int64 }
		tag, err = s.pool.Exec(ctx,
			`INSERT INTO vm_host_history (host, point)
         SELECT $1, $2::jsonb WHERE NOT EXISTS (SELECT 1 FROM vm_host_history WHERE host = $1 AND at > now() - interval '290 seconds')`,
			host, string(b))
		if err == nil && tag.RowsAffected() > 0 {
			_, err = s.pool.Exec(ctx, `DELETE FROM vm_host_history WHERE host = $1 AND at < now() - interval '7 days'`, host)
		}
	}
	if err != nil {
		slog.Warn("[vm] history point not stored", "host", host, "error", err)
	}
}

// History is a host's history points in the last `hours`, oldest first.
func (s *Store) History(ctx context.Context, host string, hours int) ([]StoredPoint, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT at, point FROM vm_host_history WHERE host = $1 AND at > now() - make_interval(hours => $2) ORDER BY at`, host, hours)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredPoint
	for rows.Next() {
		var p StoredPoint
		if err := rows.Scan(&p.At, &p.Point); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
