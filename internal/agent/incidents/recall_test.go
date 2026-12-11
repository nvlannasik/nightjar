package incidents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
)

// rowsFor is what the SQL would hand renderRecall for a case: the fixture, newest first, the
// cluster COALESCEd with the case's local, cut to `fetch` (the LIMIT).
func rowsFor(t *testing.T, f fixture, c fxCase) ([]hypoRow, []confRow, []similarRow) {
	t.Helper()
	fetch := 3
	if c.Cluster != nil {
		fetch = 6
	}
	cl := func(p *string) *string {
		if p == nil {
			return c.Local
		}
		return p
	}
	byID := map[int64]fxIncident{}
	var hypo []hypoRow
	var conf []confRow
	var sim []similarRow
	for _, i := range f.Incidents {
		byID[i.ID] = i
		hypo = append(hypo, hypoRow{ts(t, i.CreatedAt), i.Severity, i.AssessedSeverity, i.Confidence, i.RootCause, cl(i.Cluster)})
	}
	for _, r := range f.Feedback {
		conf = append(conf, confRow{ts(t, r.CreatedAt), r.Confirmed, r.Action, r.Outcome, cl(byID[r.IncidentID].Cluster)})
	}
	for _, s := range f.Similar {
		sim = append(sim, similarRow{ts(t, s.CreatedAt), s.Alertname, s.Namespace, s.RootCause, s.Overlap})
	}
	sort.SliceStable(hypo, func(a, b int) bool { return hypo[a].CreatedAt.After(hypo[b].CreatedAt) })
	sort.SliceStable(conf, func(a, b int) bool { return conf[a].CreatedAt.After(conf[b].CreatedAt) })
	return hypo[:min(fetch, len(hypo))], conf[:min(fetch, len(conf))], sim
}

// TestRenderRecallMatchesTS pins the text that goes into the investigation's input, byte for byte.
func TestRenderRecallMatchesTS(t *testing.T) {
	f := loadFixture(t)
	if len(f.Cases) != 5 {
		t.Fatalf("golden has %d cases, want 5: the set was changed or truncated", len(f.Cases))
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			hypo, conf, sim := rowsFor(t, f, c)
			if c.QueryText == "" {
				sim = nil
			}
			ns := nsParam(c.Labels)
			got := renderRecall(ns, 3, scopeOf(c), hypo, conf, sim)
			if want := golden(t, c.Name); got != want {
				t.Fatalf("recall text differs from TS\n--- got\n%s\n--- want\n%s", got, want)
			}
		})
	}
}

func scopeOf(c fxCase) *Scope {
	if c.Cluster == nil {
		return nil
	}
	return &Scope{Cluster: c.Cluster, Local: c.Local}
}

func TestQueryTerms(t *testing.T) {
	b, err := os.ReadFile("testdata/queryterms.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In  string   `json:"in"`
		Out []string `json:"out"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("golden has %d cases, want 6: the set was changed or truncated", len(cases))
	}
	for _, c := range cases {
		got := queryTerms(c.In)
		if !slices.Equal(got, c.Out) { // TS's [] and Go's nil are both no terms
			t.Errorf("queryTerms(%q) = %q, TS gave %q", c.In, got, c.Out)
		}
	}
	// the TS cap: a whole RCA must not become one huge tsquery
	var long []string
	for i := 0; i < 60; i++ {
		long = append(long, fmt.Sprintf("term%c%d", 'a'+i%26, i))
	}
	if n := len(queryTerms(strings.Join(long, " "))); n != 24 {
		t.Errorf("cap = %d, want 24", n)
	}
}

// TestRecallTiersAgainstDB runs the real SQL over the fixture rows (plus rows that must never show:
// another alert, a child, an unlinked child) and expects the TS text for the exact-match tiers.
func TestRecallTiersAgainstDB(t *testing.T) {
	pool := newDB(t)
	f := loadFixture(t)
	ctx := context.Background()
	for _, i := range f.Incidents {
		_, err := pool.Exec(ctx, `INSERT INTO incidents (id, created_at, alertname, namespace, severity, assessed_severity, confidence, root_cause, rca, cluster)
			VALUES ($1,$2,'KubePodCrashLooping','kube-system',$3,$4,$5,$6,'rca',$7)`,
			i.ID, ts(t, i.CreatedAt), i.Severity, i.AssessedSeverity, i.Confidence, i.RootCause, i.Cluster)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range f.Feedback {
		if _, err := pool.Exec(ctx, `INSERT INTO incident_feedback (incident_id, created_at, confirmed_root_cause, action_taken, outcome, trigger_key)
			VALUES ($1,$2,$3,$4,$5,$6)`, r.IncidentID, ts(t, r.CreatedAt), r.Confirmed, r.Action, r.Outcome, r.CreatedAt); err != nil {
			t.Fatal(err)
		}
	}
	// never recalled: another alert, a linked child, an unlinked child ("Merged into" prefix)
	for _, q := range []string{
		`INSERT INTO incidents (id, alertname, namespace, root_cause, rca) VALUES (90,'OtherAlert','kube-system','OTHER-NOISE','rca')`,
		`INSERT INTO incidents (id, alertname, namespace, root_cause, rca, parent_id) VALUES (91,'KubePodCrashLooping','kube-system','CHILD-NOISE','rca',1)`,
		`INSERT INTO incidents (id, alertname, namespace, root_cause, rca) VALUES (92,'KubePodCrashLooping','kube-system','UNLINKED-NOISE','Merged into #1')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	s := New(pool, multi)
	for _, c := range f.Cases {
		if c.QueryText != "" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			got, err := s.RecallForAlert(ctx, c.Labels, RecallOpts{Scope: scopeOf(c)})
			if err != nil {
				t.Fatal(err)
			}
			if want := golden(t, c.Name); got != want {
				t.Fatalf("recall text differs from TS\n--- got\n%s\n--- want\n%s", got, want)
			}
		})
	}
	if got, err := s.RecallForAlert(ctx, map[string]string{"namespace": "x"}, RecallOpts{}); err != nil || got != "" {
		t.Fatalf("no alertname: %q %v", got, err)
	}
}

func TestRecallIncidentsKeysOnTheAlertsCluster(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, namespace, root_cause, rca, cluster) VALUES ('X','ns',$1,'rca',$2)`
	for _, r := range [][2]any{{"DEV-OWN", nil}, {"STG-OWN", "stg"}} {
		if _, err := pool.Exec(ctx, ins, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	s := New(pool, multi)
	got, err := s.RecallIncidents(ctx, map[string]string{"alertname": "X", "namespace": "ns", "cluster": "stg"}, "")
	if err != nil {
		t.Fatal(err)
	}
	own := strings.SplitN(strings.SplitN(got, "## Prior similar incidents", 2)[1], "##", 2)[0]
	if !strings.Contains(own, "STG-OWN") || strings.Contains(own, "DEV-OWN") {
		t.Fatalf("own tier: %s", got)
	}
	if !strings.Contains(got, "seen on dev (the agent's own RCA, confidence ?): DEV-OWN") {
		t.Fatalf("a NULL-cluster row is dev's: %s", got)
	}
	// single-cluster mode: no scope, both rows in the one tier
	got, err = New(pool, cluster0).RecallIncidents(ctx, map[string]string{"alertname": "X", "namespace": "ns"}, "")
	if err != nil || !strings.Contains(got, "STG-OWN") || !strings.Contains(got, "DEV-OWN") || strings.Contains(got, "another cluster") {
		t.Fatalf("%q %v", got, err)
	}
}

// TestSimilarTier: the lexical tier ranks by shared stemmed terms, drops the exact-alert rows the
// other tiers cover, keeps the bar at two terms, and never shows a child.
func TestSimilarTier(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	ins := `INSERT INTO incidents (alertname, namespace, root_cause, rca, parent_id) VALUES ($1,$2,$3,$4,NULL)`
	for _, r := range [][4]string{
		{"NodeMemoryPressure", "payments", "node ran out of memory; pods killed after exceeding the limit", "rca"},
		{"KubePodCrashLooping", "payments", "same alert, covered by the exact tiers: memory limit exceeded", "rca"},
		{"PodEvictionStorm", "payments", "pods killed under memory pressure", "rca"},
		{"DiskFull", "payments", "the disk filled up with memory dumps", "rca"},
		{"ChildAlert", "payments", "memory limit exceeded killed", "Merged into #1"},
	} {
		if _, err := pool.Exec(ctx, ins, r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := New(pool, cluster0).RecallForAlert(ctx, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "payments"},
		RecallOpts{QueryText: "KubePodCrashLooping container OOMKilled memory limit exceeded"})
	if err != nil {
		t.Fatal(err)
	}
	sim := strings.SplitN(got, "## Possibly related — matched on wording", 2)
	if len(sim) != 2 {
		t.Fatalf("no similarity tier: %s", got)
	}
	// ranked by shared stems: node (memori, kill, exceed, limit), then the weaker hit (kill, memori)
	strong := strings.Index(sim[1], "NodeMemoryPressure in payments (4 shared terms)")
	weak := strings.Index(sim[1], "PodEvictionStorm in payments (2 shared terms)")
	if strong < 0 || weak < strong {
		t.Fatalf("ranking: %s", sim[1])
	}
	for _, no := range []string{"DiskFull", "ChildAlert", "same alert, covered"} {
		if strings.Contains(sim[1], no) {
			t.Fatalf("%s must not be in the lexical tier: %s", no, sim[1])
		}
	}
	// without queryText the tier is skipped entirely
	got, _ = New(pool, cluster0).RecallForAlert(ctx, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "payments"}, RecallOpts{})
	if strings.Contains(got, "matched on wording") {
		t.Fatalf("tier shown without queryText: %s", got)
	}
}

func TestQueryTermsOrderStable(t *testing.T) {
	if got := queryTerms("zebra apple zebra"); !slices.Equal(got, []string{"zebra", "apple"}) {
		t.Fatal(got)
	}
}

// A failing similarity query never breaks recall: the exact-match tiers stand on their own.
func TestSimilarityFailureNeverBreaksRecall(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO incidents (alertname, namespace, root_cause, rca) VALUES ('X','ns','OOM leak','rca')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE incidents DROP COLUMN root_cause_tsv`); err != nil { // the tier's query now errors
		t.Fatal(err)
	}
	got, err := New(pool, cluster0).RecallForAlert(ctx, map[string]string{"alertname": "X", "namespace": "ns"}, RecallOpts{QueryText: "memory limit exceeded"})
	if err != nil || !strings.Contains(got, "## Prior similar incidents") || !strings.Contains(got, "OOM leak") || strings.Contains(got, "matched on wording") {
		t.Fatalf("%q %v", got, err)
	}
}
