package vm

import (
	"context"
	"time"
)

// RegisteredHost is a VM alive now with its allowlist.
type RegisteredHost struct {
	Host  string
	Units []string
}

// VMHostRow is a host that ever heartbeated, with its latest snapshot and ages (TS VmHostRow).
type VMHostRow struct {
	HostPlace
	Name               string
	Units              []string
	Version            *string
	LastSeenSeconds    int
	Snapshot           map[string]any
	SnapshotAgeSeconds *int
}

// SnapshotCandidates: every host whose node name (or, without one, its own name) is node. Several
// when two clusters share a node name; PickHost chooses.
func (s *Store) SnapshotCandidates(ctx context.Context, node string) ([]SnapshotCandidate, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT name, cluster, node, snapshot, version, extract(epoch FROM now() - snapshot_at)::int AS age
         FROM vm_hosts WHERE COALESCE(node, name) = $1 OR name = $1 ORDER BY name`, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SnapshotCandidate
	for rows.Next() {
		var c SnapshotCandidate
		if err := rows.Scan(&c.Name, &c.Cluster, &c.Node, &c.Snapshot, &c.Version, &c.AgeSeconds); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Registered is the VM's allowlist while it is alive (a heartbeat within 5 minutes), else nil.
func (s *Store) Registered(ctx context.Context, host string) ([]string, bool, error) {
	if s.pool == nil {
		return nil, false, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT units FROM vm_hosts WHERE name = $1 AND last_seen > now() - interval '5 minutes'`, host)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, false, rows.Err()
	}
	var units []string
	err = rows.Scan(&units)
	return units, err == nil, err
}

// RegisteredHosts: every VM alive now, by name.
func (s *Store) RegisteredHosts(ctx context.Context) ([]RegisteredHost, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT name, units FROM vm_hosts WHERE last_seen > now() - interval '5 minutes' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RegisteredHost
	for rows.Next() {
		var h RegisteredHost
		if err := rows.Scan(&h.Host, &h.Units); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Hosts: every host that ever heartbeated (the dashboard's /nodes).
func (s *Store) Hosts(ctx context.Context) ([]VMHostRow, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT name, units, version, snapshot, cluster, node,
              extract(epoch FROM now() - last_seen)::int AS seen_age,
              extract(epoch FROM now() - snapshot_at)::int AS snapshot_age
         FROM vm_hosts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VMHostRow
	for rows.Next() {
		var h VMHostRow
		if err := rows.Scan(&h.Name, &h.Units, &h.Version, &h.Snapshot, &h.Cluster, &h.Node, &h.LastSeenSeconds, &h.SnapshotAgeSeconds); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SilentHost is a host whose heartbeats stopped, claimed for one announcement.
type SilentHost struct {
	Name     string
	Node     *string
	Cluster  *string
	LastSeen time.Time
	Snapshot map[string]any
}

// RecoveredHost is an announced host that heartbeated since, with where it was announced.
type RecoveredHost struct {
	Name        string
	Node        *string
	Cluster     *string
	SilentSince time.Time
	Channel     *string
	TS          *string
}
