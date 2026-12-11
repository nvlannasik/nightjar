package vm

import "context"

// ClaimSilent (migrations 023) claims every host whose last heartbeat is older than minutes and whose
// silence is not announced yet. Setting silent_since IS the claim: one replica gets each row.
func (s *Store) ClaimSilent(ctx context.Context, minutes int) ([]SilentHost, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`UPDATE vm_hosts SET silent_since = last_seen
        WHERE silent_since IS NULL AND last_seen < now() - make_interval(mins => $1)
        RETURNING name, node, cluster, last_seen, snapshot`, minutes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SilentHost
	for rows.Next() {
		var h SilentHost
		if err := rows.Scan(&h.Name, &h.Node, &h.Cluster, &h.LastSeen, &h.Snapshot); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// UnclaimSilent gives claims back (the announcement could not be posted); the next tick retries.
func (s *Store) UnclaimSilent(ctx context.Context, names []string) error {
	if s.pool == nil || len(names) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE vm_hosts SET silent_since = NULL WHERE name = ANY($1) AND silent_ts IS NULL`, names)
	return err
}

// SilenceAnnounced records where these hosts' silence was announced; their recovery is posted there.
func (s *Store) SilenceAnnounced(ctx context.Context, names []string, channel, ts string) error {
	if s.pool == nil || len(names) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE vm_hosts SET silent_channel = $2, silent_ts = $3 WHERE name = ANY($1)`, names, channel, ts)
	return err
}

// ClaimRecovered claims every announced host that heartbeated since: clearing the mark is the claim.
func (s *Store) ClaimRecovered(ctx context.Context) ([]RecoveredHost, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`WITH r AS (SELECT name, silent_since, silent_channel, silent_ts FROM vm_hosts
                   WHERE silent_since IS NOT NULL AND last_seen > silent_since FOR UPDATE SKIP LOCKED)
       UPDATE vm_hosts v SET silent_since = NULL, silent_channel = NULL, silent_ts = NULL FROM r WHERE v.name = r.name
       RETURNING v.name, v.node, v.cluster, r.silent_since, r.silent_channel, r.silent_ts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecoveredHost
	for rows.Next() {
		var h RecoveredHost
		if err := rows.Scan(&h.Name, &h.Node, &h.Cluster, &h.SilentSince, &h.Channel, &h.TS); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
