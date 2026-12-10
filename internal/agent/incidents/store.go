package incidents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Store is the incident memory (TS IncidentMemory). A nil pool makes every method an inert no-op,
// like TS's disabled memory. Errors are returned, never swallowed: where TS logged and failed open
// ([] / null), the caller does the same.
type Store struct {
	pool     *pgxpool.Pool
	reg      cluster.Registry
	onStored func(ctx context.Context, id int64, threadTs string)
}

// Option configures New.
type Option func(*Store)

// WithOnStored is called after a non-child row with a Slack thread is stored: it links the
// investigation's llm_usage rows to the incident. It runs synchronously, so keep it bounded.
func WithOnStored(f func(ctx context.Context, id int64, threadTs string)) Option {
	return func(s *Store) { s.onStored = f }
}

// New returns a Store on pool; reg supplies the local cluster name and strict mode.
func New(pool *pgxpool.Pool, reg cluster.Registry, opts ...Option) *Store {
	s := &Store{pool: pool, reg: reg}
	for _, o := range opts {
		o(s)
	}
	return s
}

// nsParam is `labels.namespace ?? null`: present-but-empty stays "" (TS), absent is NULL.
func nsParam(labels map[string]string) *string {
	if v, ok := labels["namespace"]; ok {
		return &v
	}
	return nil
}

var jsWS = regexp.MustCompile(`[` + jsstr.SpaceClass + `]+`)

// Store inserts a completed RCA and returns the new incidents.id (0 with a nil pool or no alertname
// to key on). Best-effort in TS; here the error comes back and the caller must not let it break the
// investigation.
func (s *Store) Store(ctx context.Context, in Incident) (int64, error) {
	alertname := in.Labels["alertname"]
	if s.pool == nil || alertname == "" {
		return 0, nil
	}
	// For a child, $8/$9 are the channel/thread_ts bound below: the subquery finds the thread's
	// current top-level row to parent onto. A non-child never arrives knowing its parent.
	parent := "NULL"
	if in.Child {
		parent = `(SELECT id FROM incidents WHERE channel = $8 AND thread_ts = $9 AND ` + topLevel + ` ORDER BY id LIMIT 1)`
	}
	labels, err := json.Marshal(in.Labels)
	if err != nil {
		return 0, err
	}
	changes, err := jsonOrNull(in.Changes)
	if err != nil {
		return 0, err
	}
	subjects, err := jsonOrNull(in.Subjects)
	if err != nil {
		return 0, err
	}
	// both or neither, as TS (`channel && threadTs ? {…} : undefined`)
	channel, thread := in.Channel, in.ThreadTs
	if channel == "" || thread == "" {
		channel, thread = "", ""
	}
	// the incident's cluster is its alert's, through the registry (unregistered or none: NULL)
	alertCluster, _ := cluster.AlertCluster(in.Labels, s.reg)
	var id int64
	err = s.pool.QueryRow(ctx,
		`INSERT INTO incidents (alertname, namespace, severity, assessed_severity, confidence, root_cause, rca, channel, thread_ts, group_labels, changes, subjects, parent_id, alert_started_at, cluster)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11::jsonb, $12::jsonb, `+parent+`, $13, $14)
         RETURNING id`,
		alertname, nsParam(in.Labels), severity(in), nilIfEmpty(rcatext.ParseSeverity(in.RCA)), guards.ParseConfidence(in.RCA),
		rootCause(in.RCA), in.RCA, nilIfEmpty(channel), nilIfEmpty(thread), string(labels),
		changes, subjects, in.AlertStartedAt, nilIfEmpty(alertCluster),
	).Scan(&id)
	if err != nil {
		return 0, err
	}
	// NEVER for a child: its row carries no LLM calls of its own, and matching on thread_ts alone
	// would steal the parent's still-in-flight usage rows.
	if thread != "" && !in.Child && s.onStored != nil {
		s.onStored(ctx, id, thread)
	}
	// A non-child INSERT may land on a thread that already carries unlinked children (merged while
	// this investigation was open). Best-effort: TOP_LEVEL already keeps a dangling child out of recall.
	if !in.Child && thread != "" {
		_, lerr := s.pool.Exec(ctx,
			`UPDATE incidents SET parent_id = $1 WHERE channel = $2 AND thread_ts = $3 AND id <> $1 AND parent_id IS NULL AND rca LIKE 'Merged into%'`,
			id, channel, thread)
		if lerr != nil {
			logger.FromContext(ctx).Warn("incidents: linking unlinked children failed", "thread", thread, "err", lerr)
		}
	}
	return id, nil
}

// severity is the Alertmanager label as the card rendered it, lower-cased: the caller's resolved
// value first, else the label; NULL for an ad-hoc mention with no alert behind it.
func severity(in Incident) *string {
	v := in.AlertSeverity
	if v == nil {
		l, ok := in.Labels["severity"]
		if !ok {
			return nil
		}
		v = &l
	}
	lower := strings.ToLower(*v)
	return &lower
}

// rootCause is the RCA's Root Cause section, else the reply's opening (a recurrence reply has no
// template sections), else NULL.
func rootCause(rca string) *string {
	if rc := rcatext.ExtractRootCause(rca); rc != "" {
		return &rc
	}
	return nilIfEmpty(jsstr.Cut16(jsstr.Trim(jsWS.ReplaceAllString(rca, " ")), 300))
}

// jsonOrNull is the JSON text of v for a jsonb parameter. nil, a typed nil and a JSON null are SQL
// NULL (TS writes NULL for a falsy `changes`; a jsonb 'null' would also win changesForThread's
// IS NOT NULL). v goes through JSON first, so a struct is cleaned like a map: a NUL or invalid UTF-8
// in any string would otherwise fail the whole INSERT.
func jsonOrNull(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // integers keep their digits
	var plain any
	if err := dec.Decode(&plain); err != nil {
		return nil, err
	}
	if plain == nil {
		return nil, nil
	}
	out, err := json.Marshal(trace.CleanDeep(plain))
	return string(out), err
}

// ThreadAlertIdentity is the alert a thread is anchored to: the TOP_LEVEL row, so a thread that also
// holds merged-in children answers with the parent. nil when the thread was never an alert.
func (s *Store) ThreadAlertIdentity(ctx context.Context, channel, threadTs string) (*AlertIdentity, error) {
	if s.pool == nil {
		return nil, nil
	}
	var name string
	var ns *string
	err := s.pool.QueryRow(ctx,
		`SELECT alertname, namespace FROM incidents
         WHERE channel = $1 AND thread_ts = $2 AND `+topLevel+` ORDER BY created_at DESC LIMIT 1`,
		channel, threadTs).Scan(&name, &ns)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &AlertIdentity{Alertname: name, Namespace: str(ns)}, nil
}

// ClusterForThread is the cluster of a thread's top-level incident: found with a nil cluster is a row
// from before multi-cluster (the local one), not found is no incident on that thread.
func (s *Store) ClusterForThread(ctx context.Context, threadTs string) (cl *string, found bool, err error) {
	if s.pool == nil {
		return nil, false, nil
	}
	err = s.pool.QueryRow(ctx,
		`SELECT cluster FROM incidents WHERE thread_ts = $1 AND `+topLevel+` ORDER BY id DESC LIMIT 1`, threadTs).Scan(&cl)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return cl, err == nil, err
}

// ThreadCluster is the incident row's half of DevOpsAgent.threadCluster (the other half, the
// conversation memory's binding, is asked first by the caller): the row's cluster with NULL read as
// the local cluster, "" for no incident or single-cluster mode.
func (s *Store) ThreadCluster(ctx context.Context, threadTs string) (string, error) {
	if !s.reg.Strict {
		return "", nil
	}
	cl, found, err := s.ClusterForThread(ctx, threadTs)
	if err != nil || !found {
		return "", err
	}
	return cluster.StoredCluster(str(cl), s.reg), nil
}
