package incidents

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The dashboard's incident list (TS dashboard/queries.ts list() and openIncidents()).
const (
	PageSize = 10
	CountCap = 5000 // the list's total stops here
	OpenCap  = 999  // the rail badge's
)

// Filter is the list's predicate; a nil field does not filter. Page is 1-based.
type Filter struct {
	From, To                                         *time.Time // created_at >= From AND < To
	Alertname, Namespace, Severity, Verdict, Cluster *string
	Resolved                                         *bool
	Page                                             int
}

// Row is one line of the list. Cluster reads a NULL as the registry's local cluster.
type Row struct {
	ID                                      int64
	Alertname                               string
	Namespace, Cluster, Severity, RootCause *string
	CreatedAt                               time.Time
	ResolvedAt                              *time.Time
}

// Page is one page of rows with the total behind it. Total is at most CountCap, and Capped says it was cut.
type Page struct {
	Rows            []Row
	Total           int
	Capped, HasMore bool
}

// listWhere is the one predicate of the page and its count (TS INCIDENT_WHERE). The verdict is an EXISTS, not a
// join: an incident with three remediations must appear once. $9 is the local cluster a NULL cluster reads as.
const listWhere = `WHERE ($1::timestamptz IS NULL OR created_at >= $1)
  AND ($2::timestamptz IS NULL OR created_at <  $2)
  AND ($3::text IS NULL OR alertname = $3)
  AND ($4::text IS NULL OR namespace = $4)
  AND ($5::text IS NULL OR COALESCE(severity, 'unknown') = $5)
  AND ($6::boolean IS NULL OR (resolved_at IS NOT NULL) = $6)
  AND ($7::text IS NULL OR EXISTS (
        SELECT 1 FROM remediations r JOIN remediation_checks rc ON rc.remediation_id = r.id
         WHERE r.incident_id = incidents.id AND rc.verdict = $7))
  AND ($8::text IS NULL OR COALESCE(cluster, $9::text) = $8::text)`

// List answers one page. The rows and the count run as one batch in one repeatable-read snapshot, so the total
// can never be smaller than the page it sits under (TS floored it; that reported 30 on page 4 of 23).
func (s *Store) List(ctx context.Context, f Filter) (Page, error) {
	if s.pool == nil {
		return Page{Rows: []Row{}}, nil
	}
	var local *string
	if s.reg.Local != "" {
		local = &s.reg.Local
	}
	args := []any{f.From, f.To, f.Alertname, f.Namespace, f.Severity, f.Resolved, f.Verdict, f.Cluster, local}
	offset := (max(f.Page, 1) - 1) * PageSize
	b := &pgx.Batch{}
	b.Queue(`SELECT id, alertname, namespace, COALESCE(cluster, $9::text), severity, root_cause, created_at, resolved_at
	           FROM incidents `+listWhere+` ORDER BY created_at DESC, id DESC LIMIT $10 OFFSET $11`,
		append(args, PageSize+1, offset)...)
	b.Queue(`SELECT count(*) FROM (SELECT 1 FROM incidents `+listWhere+` LIMIT $10) c`, append(args, CountCap+1)...)
	out := Page{Rows: []Row{}}
	err := s.readOnly(ctx, b, func(br pgx.BatchResults) error {
		rows, err := br.Query()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Row
			if err := rows.Scan(&r.ID, &r.Alertname, &r.Namespace, &r.Cluster, &r.Severity, &r.RootCause, &r.CreatedAt, &r.ResolvedAt); err != nil {
				return err
			}
			out.Rows = append(out.Rows, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return br.QueryRow().Scan(&out.Total)
	})
	if err != nil {
		return Page{}, err
	}
	if out.HasMore = len(out.Rows) > PageSize; out.HasMore {
		out.Rows = out.Rows[:PageSize]
	}
	if out.Capped = out.Total > CountCap; out.Capped {
		out.Total = CountCap
	}
	return out, nil
}

// CountOpen is every unresolved incident whenever it fired (not the Overview's windowed figure), bounded like
// the list's count: past OpenCap the badge says so instead of scanning on.
func (s *Store) CountOpen(ctx context.Context) (n int, capped bool, err error) {
	if s.pool == nil {
		return 0, false, nil
	}
	err = s.pool.QueryRow(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM incidents WHERE resolved_at IS NULL LIMIT $1) c`, OpenCap+1).Scan(&n)
	if capped = n > OpenCap; capped {
		n = OpenCap
	}
	return n, capped, err
}

// readOnly runs b in one REPEATABLE READ, READ ONLY transaction: reads that must agree share a snapshot and
// hold one pool connection instead of one per statement.
func (s *Store) readOnly(ctx context.Context, b *pgx.Batch, read func(pgx.BatchResults) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	br := tx.SendBatch(ctx, b)
	if err := read(br); err != nil {
		_ = br.Close()
		return err
	}
	return br.Close()
}
