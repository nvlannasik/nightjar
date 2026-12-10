package incidents

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const copiedTemplateRCA = "*🔴 Severity:* `Critical`\n\n*📍 Root Cause*\ncheckout-gateway times out at 50ms.\n\n*📈 Confidence:* `High`"

type stored struct {
	Severity, Assessed, Confidence, RootCause, Channel, ThreadTs, Cluster *string
	GroupLabels                                                           map[string]string
	ParentID                                                              *int64
	Subjects                                                              []string
	Changes                                                               map[string]any
	AlertStartedAt                                                        *time.Time
}

func readRow(t *testing.T, s *Store, id int64) stored {
	t.Helper()
	var r stored
	err := s.pool.QueryRow(context.Background(), `SELECT severity, assessed_severity, confidence, root_cause, channel, thread_ts, cluster,
		group_labels, parent_id, subjects, changes, alert_started_at FROM incidents WHERE id = $1`, id).
		Scan(&r.Severity, &r.Assessed, &r.Confidence, &r.RootCause, &r.Channel, &r.ThreadTs, &r.Cluster, &r.GroupLabels, &r.ParentID, &r.Subjects, &r.Changes, &r.AlertStartedAt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStoreSplitsLabelAndAssessedSeverity(t *testing.T) {
	s := New(newDB(t), multi)
	ctx := context.Background()
	id, err := s.Store(ctx, Incident{Labels: map[string]string{"alertname": "HighLatency", "namespace": "sample-apps", "severity": "warning", "cluster": "stg"}, RCA: copiedTemplateRCA,
		Channel: "C1", ThreadTs: "1.1"})
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}
	r := readRow(t, s, id)
	if *r.Severity != "warning" || *r.Assessed != "critical" || *r.Confidence != "high" || *r.RootCause != "checkout-gateway times out at 50ms." {
		t.Fatalf("%+v %v %v %v", r, *r.Severity, *r.Assessed, *r.RootCause)
	}
	if *r.Channel != "C1" || *r.ThreadTs != "1.1" || *r.Cluster != "stg" || r.GroupLabels["severity"] != "warning" || r.ParentID != nil {
		t.Fatalf("%+v", r)
	}
	// the caller's group-resolved severity wins over the label map, lower-cased
	id, _ = s.Store(ctx, Incident{Labels: map[string]string{"alertname": "X"}, RCA: copiedTemplateRCA, AlertSeverity: sp("Warning")})
	if r := readRow(t, s, id); *r.Severity != "warning" || r.Channel != nil || r.Cluster != nil {
		t.Fatalf("%+v", r)
	}
	// a conversational recurrence reply: no template, severity untouched, assessed NULL, the opening is the root cause
	id, _ = s.Store(ctx, Incident{Labels: map[string]string{"alertname": "X", "severity": "info"}, RCA: "Known recurrence — same\n connection   pool leak as last week."})
	if r := readRow(t, s, id); *r.Severity != "info" || r.Assessed != nil || *r.RootCause != "Known recurrence — same connection pool leak as last week." {
		t.Fatalf("%+v %v", r, *r.RootCause)
	}
	// the cluster is the alert's own through the registry: an unregistered label stores NULL, a
	// single-cluster registry never stores one
	for _, c := range []struct {
		reg  *Store
		lab  string
		want *string
	}{{s, "nope", nil}, {s, "", nil}, {New(s.pool, cluster0), "stg", nil}} {
		l := map[string]string{"alertname": "X"}
		if c.lab != "" {
			l["cluster"] = c.lab
		}
		id, _ = c.reg.Store(ctx, Incident{Labels: l, RCA: "r"})
		if r := readRow(t, s, id); r.Cluster != nil {
			t.Fatalf("label %q stored cluster %q", c.lab, *r.Cluster)
		}
	}
	// Channel and ThreadTs are both or neither
	id, _ = s.Store(ctx, Incident{Labels: map[string]string{"alertname": "X"}, RCA: "r", Channel: "C9"})
	if r := readRow(t, s, id); r.Channel != nil || r.ThreadTs != nil {
		t.Fatalf("half a thread link stored: %+v", r)
	}
	// no alertname: nothing to key on
	if id, err := s.Store(ctx, Incident{Labels: map[string]string{"namespace": "x"}, RCA: "r"}); id != 0 || err != nil {
		t.Fatal(id, err)
	}
}

func TestStoreJSONColumnsAndCleaning(t *testing.T) {
	s := New(newDB(t), multi)
	started := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.Store(context.Background(), Incident{
		Labels: map[string]string{"alertname": "X"}, RCA: "r", Subjects: []string{"sample-apps/orders-api"}, AlertStartedAt: &started,
		// a NUL and invalid UTF-8 would fail the whole jsonb INSERT; the row must still be written
		Changes: map[string]any{"commit": "bad \x00 byte \xff end"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := readRow(t, s, id)
	if len(r.Subjects) != 1 || r.Subjects[0] != "sample-apps/orders-api" || !r.AlertStartedAt.Equal(started) || r.Changes["commit"] != "bad  byte � end" {
		t.Fatalf("%+v", r)
	}
}

func TestStoreChildrenAndLinking(t *testing.T) {
	var fired []string
	s := New(newDB(t), multi, WithOnStored(func(_ context.Context, id int64, ts string) { fired = append(fired, ts) }))
	ctx := context.Background()
	lab := func(n string) map[string]string { return map[string]string{"alertname": n, "namespace": "ns"} }

	// a merge that lands while the parent is still in flight: no parent yet, "Merged into" prefix
	early, err := s.Store(ctx, Incident{Labels: lab("Early"), RCA: "Merged into #x", Channel: "C", ThreadTs: "9.9", Child: true})
	if err != nil {
		t.Fatal(err)
	}
	if readRow(t, s, early).ParentID != nil {
		t.Fatal("no parent exists yet")
	}
	parent, _ := s.Store(ctx, Incident{Labels: lab("Parent"), RCA: "*📍 Root Cause*\nboom", Channel: "C", ThreadTs: "9.9"})
	if p := readRow(t, s, early).ParentID; p == nil || *p != parent {
		t.Fatalf("storing the parent links the unlinked child: %v", p)
	}
	// a child stored after the parent takes it as parent_id (TOP_LEVEL subquery), and never fires onStored
	late, _ := s.Store(ctx, Incident{Labels: lab("Late"), RCA: "Merged into #p", Channel: "C", ThreadTs: "9.9", Child: true})
	if p := readRow(t, s, late).ParentID; p == nil || *p != parent {
		t.Fatalf("child parent_id: %v", p)
	}
	if len(fired) != 1 || fired[0] != "9.9" {
		t.Fatalf("onStored fires for the parent only: %v", fired)
	}
	// no Slack thread: nothing to link, no callback
	s.Store(ctx, Incident{Labels: lab("Bare"), RCA: "r"})
	if len(fired) != 1 {
		t.Fatalf("%v", fired)
	}
	// and the thread's anchor is the parent, never a child
	id, err := s.ThreadAlertIdentity(ctx, "C", "9.9")
	if err != nil || id == nil || id.Alertname != "Parent" || id.Namespace != "ns" {
		t.Fatalf("%+v %v", id, err)
	}
	if none, err := s.ThreadAlertIdentity(ctx, "C", "0.0"); none != nil || err != nil {
		t.Fatal(none, err)
	}
}

func TestNullClusterReadsAsLocal(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ctx := context.Background()
	// written before multi-cluster: cluster IS NULL
	seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, group_labels) VALUES ('KubePodCrashLooping','kube-system','rca','C','2.2','{"alertname":"KubePodCrashLooping"}') RETURNING id`)
	dev, stg := &Scope{sp("dev"), sp("dev")}, &Scope{sp("stg"), sp("dev")}

	open := func(sc *Scope) int {
		rows, err := s.OpenRelatable(ctx, "kube-system", 30, sc)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if open(dev) != 1 || open(stg) != 0 || open(nil) != 1 {
		t.Fatalf("OpenRelatable: dev=%d stg=%d unscoped=%d", open(dev), open(stg), open(nil))
	}
	if l, _ := s.OpenWithLabels(ctx, 30, stg); len(l) != 0 {
		t.Fatalf("stg sees dev's row: %v", l)
	}
	if l, _ := s.OpenWithLabels(ctx, 30, dev); len(l) != 1 {
		t.Fatalf("dev misses its NULL row: %v", l)
	}
	if got, err := s.MarkResolved(ctx, stg, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}); got != nil || err != nil {
		t.Fatalf("a stg resolve closed dev's incident: %+v %v", got, err)
	}
	// the thread's cluster: found, NULL, and read as the local cluster
	c, found, err := s.ClusterForThread(ctx, "2.2")
	if err != nil || !found || c != nil {
		t.Fatal(c, found, err)
	}
	if got, _ := s.ThreadCluster(ctx, "2.2"); got != "dev" {
		t.Fatalf("ThreadCluster = %q, want the local cluster", got)
	}
	if _, found, _ := s.ClusterForThread(ctx, "7.7"); found {
		t.Fatal("no incident on this thread")
	}
	if got, _ := s.ThreadCluster(ctx, "7.7"); got != "" {
		t.Fatal(got)
	}
	if got, _ := New(pool, cluster0).ThreadCluster(ctx, "2.2"); got != "" {
		t.Fatalf("single-cluster mode binds nothing: %q", got)
	}
	// and the recall tiers: a NULL row is dev's, so a dev alert keeps it in the first tier
	out, _ := s.RecallIncidents(ctx, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system", "cluster": "dev"}, "")
	if !strings.Contains(out, "## Prior similar incidents") {
		t.Fatalf("%s", out)
	}
}

func TestNilPoolIsInert(t *testing.T) {
	s := New(nil, multi)
	ctx := context.Background()
	if id, err := s.Store(ctx, Incident{Labels: map[string]string{"alertname": "X"}, RCA: "r"}); id != 0 || err != nil {
		t.Fatal(id, err)
	}
	if out, err := s.RecallIncidents(ctx, map[string]string{"alertname": "X"}, "q"); out != "" || err != nil {
		t.Fatal(out, err)
	}
	if r, err := s.MarkResolved(ctx, nil, map[string]string{"alertname": "X"}); r != nil || err != nil {
		t.Fatal(r, err)
	}
}

type timeline struct {
	Commit string `json:"commit"`
	Count  int64  `json:"count"`
}

// A typed `Changes` is cleaned like a map (a NUL would fail the whole INSERT), and a nil, typed-nil
// or JSON null stores SQL NULL, so a jsonb 'null' never wins ChangesForThread's IS NOT NULL.
func TestStoreTypedChangesAndNull(t *testing.T) {
	s := New(newDB(t), multi)
	ctx := context.Background()
	lab := map[string]string{"alertname": "X"}
	id, err := s.Store(ctx, Incident{Labels: lab, RCA: "r", Channel: "C", ThreadTs: "5.5", Changes: timeline{"bad \x00 byte", 9007199254740993}})
	if err != nil {
		t.Fatal(err)
	}
	var commit string
	var count int64
	if err := s.pool.QueryRow(ctx, `SELECT changes->>'commit', (changes->>'count')::bigint FROM incidents WHERE id=$1`, id).Scan(&commit, &count); err != nil || commit != "bad  byte" || count != 9007199254740993 {
		t.Fatalf("%q %d %v", commit, count, err)
	}
	var nilTimeline *timeline
	for i, c := range []any{nil, nilTimeline, json.RawMessage("null")} {
		id, err := s.Store(ctx, Incident{Labels: lab, RCA: "r", Channel: "C", ThreadTs: "6.6", Changes: c})
		if err != nil {
			t.Fatal(err)
		}
		if r := readRow(t, s, id); r.Changes != nil {
			t.Fatalf("case %d: stored %v, want NULL", i, r.Changes)
		}
	}
	if raw, err := s.ChangesForThread(ctx, "6.6"); err != nil || raw != nil {
		t.Fatalf("a null timeline must not win: %s %v", raw, err)
	}
}
