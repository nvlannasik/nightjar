package usage

import "context"

// Line is what one backend and model spent on an investigation.
type Line struct {
	Backend, Model                          string
	Calls                                   int
	Input, Output, CacheRead, CacheCreation int64
}

// ForIncident sums the calls by backend and model. By incident id OR thread: the calls before the incident row
// existed (the RCA is written with it) carry only the thread. NULLs read as "unknown".
func (s *Store) ForIncident(ctx context.Context, incidentID int64, threadTs string) ([]Line, error) {
	out := []Line{}
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT coalesce(backend, 'unknown'), coalesce(model, 'unknown'), count(*)::int,
		        coalesce(sum(input_tokens), 0)::bigint, coalesce(sum(output_tokens), 0)::bigint,
		        coalesce(sum(cache_read_tokens), 0)::bigint, coalesce(sum(cache_creation_tokens), 0)::bigint
		   FROM llm_usage WHERE incident_id = $1 OR thread_ts = nullif($2::text, '')
		  GROUP BY 1, 2 ORDER BY 1, 2 LIMIT 20`, incidentID, threadTs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l Line
		if err := rows.Scan(&l.Backend, &l.Model, &l.Calls, &l.Input, &l.Output, &l.CacheRead, &l.CacheCreation); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
