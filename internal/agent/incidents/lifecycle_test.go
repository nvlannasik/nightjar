package incidents

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestThreadLookupsFeedbackAndChanges(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ctx := context.Background()
	parent := seed(t, pool, `INSERT INTO incidents (alertname, rca, root_cause, channel, thread_ts, changes) VALUES ('A','rca','cause A','C','1.1','{"v":1}') RETURNING id`)
	pool.Exec(ctx, `INSERT INTO incidents (alertname, rca, channel, thread_ts, parent_id, changes) VALUES ('Child','Merged into #1','C','1.1',$1,'{"v":"child"}')`, parent)
	newer := seed(t, pool, `INSERT INTO incidents (alertname, rca, channel, thread_ts, changes) VALUES ('A','rca','C','1.1','{"v":2}') RETURNING id`)

	if id, err := s.FindIncidentByThread(ctx, "C", "1.1"); err != nil || id != newer {
		t.Fatalf("newest top-level, never the child: %d %v", id, err)
	}
	if id, _ := s.FindIncidentByThread(ctx, "C", "9.9"); id != 0 {
		t.Fatal(id)
	}
	if raw, err := s.ChangesForThread(ctx, "1.1"); err != nil || strings.ReplaceAll(string(raw), " ", "") != `{"v":2}` {
		t.Fatalf("%s %v", raw, err)
	}
	name, rc, found, err := s.RootCauseOf(ctx, parent)
	if err != nil || !found || name != "A" || rc != "cause A" {
		t.Fatal(name, rc, found, err)
	}
	if _, rc, found, _ := s.RootCauseOf(ctx, newer); !found || rc != "" {
		t.Fatalf("NULL root cause reads as empty: %q %v", rc, found)
	}
	if _, _, found, _ := s.RootCauseOf(ctx, 9999); found {
		t.Fatal("no such incident")
	}

	fb := Feedback{SlackUser: "U1", TriggerKey: "r1", RawExcerpt: "x", Outcome: "resolved", ConfirmedRootCause: sp("cause A")}
	if r, err := s.StoreFeedback(ctx, parent, fb); r != FeedbackStored || err != nil {
		t.Fatal(r, err)
	}
	if r, err := s.StoreFeedback(ctx, parent, fb); r != FeedbackDuplicate || err != nil {
		t.Fatalf("same trigger: %q %v", r, err)
	}
	fb.TriggerKey = "r2"
	if r, _ := s.StoreFeedback(ctx, parent, fb); r != FeedbackStored {
		t.Fatalf("another trigger: %q", r)
	}
	if r, err := s.StoreFeedback(ctx, 424242, fb); r != FeedbackFailed || err == nil {
		t.Fatalf("a foreign-key failure is reported: %q %v", r, err)
	}
	if r, _ := New(nil, multi).StoreFeedback(ctx, parent, fb); r != FeedbackFailed {
		t.Fatal(r)
	}
}

func TestResolvedRecentlyAndRepeat(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, rca, root_cause, group_labels, subjects, cluster, resolved_at, parent_id)
		VALUES ('NodeMem','rca',$1,$2::jsonb,$3::jsonb,$4, now() - $5::int * interval '1 hour', NULL) RETURNING id`
	dev := seed(t, pool, ins, "etcd", `{"node":"master3-vm"}`, nil, nil, 2)
	seed(t, pool, ins, "stg cause", `{"node":"w"}`, `["svc/a"]`, "stg", 1)
	seed(t, pool, ins, "too old", `{"node":"w"}`, nil, nil, 30)
	seed(t, pool, ins, nil, `{"node":"w"}`, nil, nil, 1) // no root cause: nothing concluded
	seed(t, pool, ins, "no labels", nil, nil, nil, 1)
	got, err := s.ResolvedRecently(ctx, "NodeMem", 24, &Scope{sp("dev"), sp("dev")})
	if err != nil || len(got) != 1 || got[0].ID != dev || got[0].RootCause != "etcd" || got[0].GroupLabels["node"] != "master3-vm" ||
		got[0].Subjects == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if got, _ := s.ResolvedRecently(ctx, "NodeMem", 24, &Scope{sp("stg"), sp("dev")}); len(got) != 1 || got[0].Subjects[0] != "svc/a" {
		t.Fatalf("%+v", got)
	}
	if got, _ := s.ResolvedRecently(ctx, "NodeMem", 24, nil); len(got) != 2 {
		t.Fatalf("unscoped: %+v", got)
	}
	if err := s.MarkRepeat(ctx, dev, dev); err != nil {
		t.Fatal(err)
	}
	var of int64
	if err := pool.QueryRow(ctx, `SELECT repeat_of FROM incidents WHERE id=$1`, dev).Scan(&of); err != nil || of != dev {
		t.Fatal(of, err)
	}
}

func TestReconcilerReadsAndClaims(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, namespace, rca, channel, thread_ts, group_labels, cluster, created_at)
		VALUES ('X',$1,'rca','C',$2,$3::jsonb,$4, now() - $5::int * interval '1 second') RETURNING id`
	old := seed(t, pool, ins, "ns", "old.1", `{"alertname":"X"}`, "stg", 900)
	fresh := seed(t, pool, ins, nil, "fresh.1", nil, nil, 10)
	older := seed(t, pool, ins, "ns", "older.1", nil, nil, 1200)
	rows, err := s.ListUnresolved(ctx, 600, 50)
	if err != nil || len(rows) != 2 || rows[0].ID != older || rows[1].ID != old {
		t.Fatalf("oldest first, freshly opened out of reach: %+v %v", rows, err)
	}
	if u := rows[1]; u.Cluster == nil || *u.Cluster != "stg" || u.Channel != "C" || u.ThreadTs != "old.1" || *u.Namespace != "ns" ||
		u.GroupLabels["alertname"] != "X" || u.ClearedSeenAt != nil || rows[0].Cluster != nil || rows[0].GroupLabels != nil {
		t.Fatalf("%+v", u)
	}
	if rows, _ := s.ListUnresolved(ctx, 600, 1); len(rows) != 1 {
		t.Fatal("limit")
	}

	// the first sighting only ever sets the timestamp; a reset drops it
	if err := s.NoteClearedSeen(ctx, []int64{old}); err != nil {
		t.Fatal(err)
	}
	first := seenAt(t, s, old)
	if err := s.NoteClearedSeen(ctx, []int64{old}); err != nil {
		t.Fatal(err)
	}
	if !seenAt(t, s, old).Equal(first) {
		t.Fatal("a second note must not restart the window")
	}
	if err := s.ResetClearedSeen(ctx, []int64{old}); err != nil || !seenAt(t, s, old).IsZero() {
		t.Fatal("reset", err)
	}
	if s.NoteClearedSeen(ctx, nil) != nil || s.ResetClearedSeen(ctx, nil) != nil {
		t.Fatal("empty ids are a no-op")
	}

	// each flip is claimed once
	if err := s.NoteClearedSeen(ctx, []int64{old}); err != nil {
		t.Fatal(err)
	}
	r, err := s.MarkResolvedByID(ctx, old, "reconciler")
	if err != nil || r == nil || r.Channel != "C" || r.ThreadTs != "old.1" || r.Alertname != "X" || *r.Namespace != "ns" || r.GroupLabels["alertname"] != "X" {
		t.Fatalf("%+v %v", r, err)
	}
	if !seenAt(t, s, old).IsZero() {
		t.Fatal("resolving clears the sighting")
	}
	if r, _ := s.MarkResolvedByID(ctx, old, "reconciler"); r != nil {
		t.Fatalf("second resolve claimed it again: %+v", r)
	}
	if r, _ := s.ReopenByID(ctx, fresh, "U1"); r != nil {
		t.Fatalf("reopening an open incident: %+v", r)
	}
	if r, err := s.ReopenByID(ctx, old, "U1"); err != nil || r == nil || r.ThreadTs != "old.1" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := s.ReopenByID(ctx, old, "U1"); r != nil {
		t.Fatalf("second reopen: %+v", r)
	}
	var by string
	if err := pool.QueryRow(ctx, `SELECT resolved_by FROM incidents WHERE id=$1`, old).Scan(&by); err != nil || by != "U1" {
		t.Fatal(by, err)
	}
}

func seenAt(t *testing.T, s *Store, id int64) (at time.Time) {
	t.Helper()
	var p *time.Time
	if err := s.pool.QueryRow(context.Background(), `SELECT cleared_seen_at FROM incidents WHERE id=$1`, id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if p != nil {
		at = *p
	}
	return at
}
