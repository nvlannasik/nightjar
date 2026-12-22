package postmortem

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// HasDraft is whether an incident has a draft, with the failure Exists swallows: a dashboard page that cannot
// tell must say so, not show "none".
func (s *Store) HasDraft(ctx context.Context, incidentID int64) (bool, error) {
	if s.pool == nil {
		return false, nil
	}
	var one int
	err := s.pool.QueryRow(ctx, `SELECT 1 FROM postmortems WHERE incident_id = $1 LIMIT 1`, incidentID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
