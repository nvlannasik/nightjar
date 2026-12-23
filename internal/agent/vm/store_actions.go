package vm

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Status is how the VM reports a claimed action.
type Status string

// The statuses a VM may report (TS VmStatus).
const (
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusRefused   Status = "refused"
)

// VMActionRow is one row of vm_actions as the dashboard lists it.
type VMActionRow struct {
	ID         int64      `json:"id"`
	Host       string     `json:"host"`
	Unit       string     `json:"unit"`
	Action     string     `json:"action"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	ExitCode   *int       `json:"exitCode"`
}

// ReadParams are a journal read's bounds.
type ReadParams struct {
	Lines        int
	SinceMinutes int // 0 = no time bound
}

// ClaimedAction is what a VM pulls: a restart, or a journal read with its params.
type ClaimedAction struct {
	ID     int64
	Unit   string
	Action string // "restart" | "journal"
	Params map[string]any
}

// RecentActions: the newest restarts, any host. A journal read is the agent reading, not something done to a host.
func (s *Store) RecentActions(ctx context.Context, limit int) ([]VMActionRow, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, host, unit, action, status, created_at, finished_at, result->>'exitCode'
         FROM vm_actions WHERE action = 'restart' ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VMActionRow
	for rows.Next() {
		var r VMActionRow
		var exit *string
		if err := rows.Scan(&r.ID, &r.Host, &r.Unit, &r.Action, &r.Status, &r.CreatedAt, &r.FinishedAt, &exit); err != nil {
			return nil, err
		}
		if exit != nil {
			if f, err := strconv.ParseFloat(*exit, 64); err == nil {
				n := int(f)
				r.ExitCode = &n
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EnqueueRead queues a journal READ the VM pulls like a restart (vm-agent 5). Lines are clamped to
// 1..500 and sinceMinutes to 1440, as the tool clamps them; there is no remediation behind it.
func (s *Store) EnqueueRead(ctx context.Context, host, unit string, p ReadParams) (int64, bool, error) {
	if s.pool == nil {
		return 0, false, nil
	}
	params := map[string]int{"lines": min(max(p.Lines, 1), 500)}
	if p.SinceMinutes > 0 {
		params["sinceMinutes"] = min(p.SinceMinutes, 1440)
	}
	b, _ := json.Marshal(params)
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO vm_actions (host, unit, action, params) VALUES ($1, $2, 'journal', $3::jsonb) RETURNING id`, host, unit, string(b)).Scan(&id)
	return id, err == nil, err
}

// ActionResult is an action's state and what the VM reported; ok=false for an unknown id.
func (s *Store) ActionResult(ctx context.Context, id int64) (status string, result map[string]any, ok bool, err error) {
	if s.pool == nil {
		return "", nil, false, nil
	}
	err = s.pool.QueryRow(ctx, `SELECT status, result FROM vm_actions WHERE id = $1`, id).Scan(&status, &result)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	return status, result, err == nil, err
}

// ExpireAction retires a read nobody waits for any more: never claimed later.
func (s *Store) ExpireAction(ctx context.Context, id int64) error {
	if s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE vm_actions SET status = 'expired', finished_at = now() WHERE id = $1 AND status = 'pending'`, id)
	return err
}

// Enqueue queues an approved restart; remediationID may be nil.
func (s *Store) Enqueue(ctx context.Context, host, unit string, remediationID *int64) (int64, bool, error) {
	if s.pool == nil {
		return 0, false, nil
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO vm_actions (host, unit, remediation_id) VALUES ($1, $2, $3) RETURNING id`, host, unit, remediationID).Scan(&id)
	return id, err == nil, err
}

// Claim hands host its next approved action exactly once. Stale ones (15 min) expire first and never
// run; the claim itself is ONE UPDATE … RETURNING over a FOR UPDATE SKIP LOCKED pick, so two pods
// never take the same row, and it re-checks the 15 min bound itself. Params is set only for a
// journal read, as TS does: a restart's action is always "restart" and carries none.
func (s *Store) Claim(ctx context.Context, host string) (*ClaimedAction, error) {
	if s.pool == nil {
		return nil, nil
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE vm_actions SET status = 'expired', finished_at = now()
        WHERE host = $1 AND status = 'pending' AND created_at <= now() - interval '15 minutes'`, host); err != nil {
		return nil, err
	}
	var a ClaimedAction
	var params map[string]any
	err := s.pool.QueryRow(ctx,
		`UPDATE vm_actions SET status = 'claimed', claimed_at = now()
        WHERE id = (SELECT id FROM vm_actions
                     WHERE host = $1 AND status = 'pending' AND created_at > now() - interval '15 minutes'
                     ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
        RETURNING id, unit, action, params`, host).Scan(&a.ID, &a.Unit, &a.Action, &params)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// params go out only for a journal read, as in TS.
	if a.Action != "journal" {
		a.Action = "restart"
	} else {
		a.Params = params
	}
	return &a, nil
}

// Finish records the VM's report on ITS claimed action. ok=false when the id is not that host's claim;
// remediationID is nil for an action with no remediation behind it.
func (s *Store) Finish(ctx context.Context, id int64, host string, status Status, result any) (remediationID *int64, ok bool, err error) {
	if s.pool == nil {
		return nil, false, nil
	}
	b, err := json.Marshal(result)
	if err != nil {
		return nil, false, err
	}
	err = s.pool.QueryRow(ctx,
		`UPDATE vm_actions SET status = $3, result = $4, finished_at = now()
        WHERE id = $1 AND host = $2 AND status = 'claimed' RETURNING remediation_id`,
		id, host, string(status), string(b)).Scan(&remediationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return remediationID, err == nil, err
}
