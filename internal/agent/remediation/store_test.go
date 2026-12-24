package remediation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

func TestNilPoolStoresAreInert(t *testing.T) {
	ctx, s, c := context.Background(), NewStore(nil), NewCheckStore(nil)
	if id, res := s.Propose(ctx, nil, "a", map[string]any{}, ""); id != 0 || res != ProposeFailed {
		t.Error("propose")
	}
	if _, ok, err := s.PendingFor(ctx, "x"); ok || err != nil {
		t.Error("pendingFor")
	}
	if r, err := s.ClaimForExecution(ctx, 1, "U"); r.Kind != ClaimNone || err != nil {
		t.Error("claim")
	}
	if ok, err := s.Decline(ctx, 1, "U"); ok == ClaimWon || err != nil {
		t.Error("reject")
	}
	if _, _, ok, err := s.CardOf(ctx, 1); ok || err != nil {
		t.Error("cardOf")
	}
	if len(s.ExpireStale(ctx)) != 0 || len(s.RecallForAlert(ctx, "A", nil, 3, nil)) != 0 || Recall(ctx, s, map[string]string{"alertname": "A"}, nil) != "" {
		t.Error("reads are empty")
	}
	s.Finish(ctx, 1, true, "x")
	s.RecordCard(ctx, 1, "C", "1", "1")
	s.SaveBackup(ctx, 1, map[string]any{})
	if c.Enabled() || c.Schedule(ctx, 1, "C", "1.2", Target{Namespace: "ns", Name: "app"}, nil, 300*time.Second) || len(c.ClaimDue(ctx, 5)) != 0 {
		t.Error("checks are inert")
	}
	c.Complete(ctx, 1, Recovered, "x")
	c.Abandon(ctx, 1, "x")
}

func TestAStoreFailureNeverPropagates(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s, c := NewStore(pool), NewCheckStore(pool)
	pool.Close() // every query now fails
	if _, res := s.Propose(ctx, nil, "a", map[string]any{}, ""); res != ProposeFailed {
		t.Error("propose reads as failed")
	}
	if c.Schedule(ctx, 1, "C1", "1.2", Target{Namespace: "ns", Name: "app"}, nil, 300*time.Second) || len(c.ClaimDue(ctx, 5)) != 0 || len(s.ExpireStale(ctx)) != 0 {
		t.Error("a lost verdict must not break the poller")
	}
	c.Complete(ctx, 1, Recovered, "x")
	s.Finish(ctx, 1, true, "x")
}

func TestProposeMapsTheUniqueIndexToDuplicate(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	inc := seedIncident(t, pool, "A", nil, nil)
	first := seedRem(t, s, &inc, "", "k8s_rollout_restart:ns/web")
	if _, res := s.Propose(ctx, &inc, "k8s_rollout_restart", map[string]any{}, ""); res != ProposeDuplicate {
		t.Fatalf("a second active card for one incident = %v", res)
	}
	s.Finish(ctx, first, true, "done")
	if _, res := s.Propose(ctx, &inc, "k8s_rollout_restart", map[string]any{}, ""); res != ProposeStored {
		t.Fatalf("a finished card no longer blocks: %v", res)
	}
	// NULLs are distinct in the index: mention-driven cards are explicitly human-triggered
	seedRem(t, s, nil, "", "a")
	seedRem(t, s, nil, "", "a")
}

func TestProposeStoresClusterAndNullIsLocal(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	local, stg := seedRem(t, s, nil, "", "t1"), seedRem(t, s, nil, "stg", "t2")
	if scalar[*string](t, pool, `SELECT cluster FROM remediations WHERE id = $1`, local) != nil {
		t.Error("no cluster is NULL, which reads as local")
	}
	r, err := s.ClaimForExecution(ctx, stg, "U1")
	if err != nil || r.Kind != ClaimWon || r.Cluster != "stg" || r.Action != "k8s_rollout_restart" || r.Params["target"] != "t2" {
		t.Fatalf("claim = %+v, %v", r, err)
	}
	if r, _ := s.ClaimForExecution(ctx, local, "U1"); r.Kind != ClaimWon || r.Cluster != "" {
		t.Fatalf("a NULL cluster claims as the local one: %+v", r)
	}
}

// A pending card is a lock on a target, within the approval window and per cluster.
func TestPendingForIsWindowedAndPerCluster(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	dev := seedRem(t, s, nil, "dev", "dev:k8s_rollout_restart:default/web")
	if id, ok, err := s.PendingFor(ctx, "dev:k8s_rollout_restart:default/web"); err != nil || !ok || id != dev {
		t.Fatalf("pending = %d %v %v", id, ok, err)
	}
	if _, ok, _ := s.PendingFor(ctx, "stg:k8s_rollout_restart:default/web"); ok {
		t.Error("a dev pending card does not block the same target on stg")
	}
	newer := seedRem(t, s, nil, "dev", "dev:k8s_rollout_restart:default/web")
	if id, _, _ := s.PendingFor(ctx, "dev:k8s_rollout_restart:default/web"); id != newer {
		t.Error("the newest card is the one named")
	}
	ago(t, pool, dev, "16 minutes")
	ago(t, pool, newer, "16 minutes")
	if _, ok, _ := s.PendingFor(ctx, "dev:k8s_rollout_restart:default/web"); ok {
		t.Error("a card past its window is not a decision anyone still has to make")
	}
}

func TestClaimForExecutionVariants(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id := seedRem(t, s, nil, "", "t")
	r, err := s.ClaimForExecution(ctx, id, "U1")
	if err != nil || r.Kind != ClaimWon || r.Action != "k8s_rollout_restart" || r.Params["target"] != "t" {
		t.Fatalf("won = %+v, %v", r, err)
	}
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id) != "executing" || scalar[string](t, pool, `SELECT approved_by FROM remediations WHERE id=$1`, id) != "U1" {
		t.Error("the claim flips the row and names the approver")
	}
	if r, _ := s.ClaimForExecution(ctx, id, "U2"); r.Kind != ClaimTaken {
		t.Errorf("second click = %v", r.Kind)
	}
	if r, _ := s.ClaimForExecution(ctx, 99999, "U2"); r.Kind != ClaimNone {
		t.Errorf("unknown id = %v", r.Kind)
	}
	late := seedRem(t, s, nil, "", "late")
	ago(t, pool, late, "16 minutes")
	if r, err := s.ClaimForExecution(ctx, late, "U1"); err != nil || r.Kind != ClaimExpired || r.Action != "" {
		t.Fatalf("a late click executes nothing: %+v, %v", r, err)
	}
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, late) != "rejected" ||
		scalar[string](t, pool, `SELECT result FROM remediations WHERE id=$1`, late) != "expired (approval window passed)" {
		t.Error("the expired card is closed out as rejected")
	}
	if r, _ := s.ClaimForExecution(ctx, late, "U1"); r.Kind != ClaimTaken {
		t.Errorf("click after the close-out = %v", r.Kind)
	}
}

// Deterministic: a second connection holds the row lock while two claims queue behind it. A claim
// written as SELECT-then-UPDATE does not block on a FOR UPDATE lock, so both would see 'proposed'
// and both would win; the single guarded UPDATE re-checks its WHERE after the lock and one loses.
func TestClaimForExecutionIsOnce(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id := seedRem(t, s, nil, "", "t")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM remediations WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	results, errs := make([]ClaimResult, 2), make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = s.ClaimForExecution(ctx, id, "U")
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for scalar[int](t, pool, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'UPDATE remediations SET status = ''executing''%'`) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("both claims should be queued behind the row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	won, taken := 0, 0
	for _, r := range results {
		switch r.Kind {
		case ClaimWon:
			won++
		case ClaimTaken:
			taken++
		}
	}
	if won != 1 || taken != 1 {
		t.Fatalf("two concurrent approvals: won=%d taken=%d (%+v)", won, taken, results)
	}
}

func TestClaimForExecutionClaimedFirstIsFinal(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	id := seedRem(t, NewStore(pool), nil, "", "t")
	if r, _ := NewStore(pool).ClaimForExecution(ctx, id, "U1"); r.Kind != ClaimWon {
		t.Fatal("first claim wins")
	}
	if r, _ := NewStore(pool).ClaimForExecution(ctx, id, "U2"); r.Kind != ClaimTaken {
		t.Fatalf("a committed claim is final, even from another replica: %v", r.Kind)
	}
	if scalar[string](t, pool, `SELECT approved_by FROM remediations WHERE id=$1`, id) != "U1" {
		t.Error("the loser does not overwrite the approver")
	}
}

func TestRejectOnlyWhileProposed(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id := seedRem(t, s, nil, "", "t")
	if ok, err := s.Decline(ctx, id, "U1"); ok != ClaimWon || err != nil {
		t.Fatalf("reject = %v, %v", ok, err)
	}
	if ok, _ := s.Decline(ctx, id, "U2"); ok == ClaimWon {
		t.Error("a rejected card is not rejected twice")
	}
	if r, _ := s.ClaimForExecution(ctx, id, "U2"); r.Kind != ClaimTaken {
		t.Error("a rejected card cannot be approved")
	}
}

func TestFinishTruncatesTheResult(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id := seedRem(t, s, nil, "", "t")
	s.Finish(ctx, id, false, strings.Repeat("x", 2500))
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id) != "failed" || scalar[int](t, pool, `SELECT length(result) FROM remediations WHERE id=$1`, id) != 2000 {
		t.Error("failed, result cut to 2000")
	}
	s.Finish(ctx, id, true, "https://ghe/pr/1")
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id) != "succeeded" {
		t.Error("succeeded")
	}
}

// k8s_delete_orphan's manifest goes to params, untruncated: result is cut to 2000.
func TestSaveBackupWritesToParamsNotResult(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	id := seedRem(t, s, nil, "", "t")
	s.Finish(ctx, id, true, "deleted")
	big := strings.Repeat("y", 5000)
	s.SaveBackup(ctx, id, map[string]any{"kind": "ConfigMap", "data": big})
	if scalar[string](t, pool, `SELECT result FROM remediations WHERE id=$1`, id) != "deleted" {
		t.Error("result is untouched")
	}
	if scalar[int](t, pool, `SELECT length(params->'backupManifest'->>'data') FROM remediations WHERE id=$1`, id) != 5000 {
		t.Error("the manifest is whole in params")
	}
	if scalar[string](t, pool, `SELECT params->>'target' FROM remediations WHERE id=$1`, id) != "t" {
		t.Error("the tool input stays intact beside it")
	}
}

func TestCardOfAndExpireStale(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	old, fresh, bare := seedRem(t, s, nil, "", "old"), seedRem(t, s, nil, "", "fresh"), seedRem(t, s, nil, "", "bare")
	s.RecordCard(ctx, old, "C1", "170.1", "170.0")
	s.RecordCard(ctx, fresh, "C1", "171.1", "171.0")
	if ch, th, ok, err := s.CardOf(ctx, old); !ok || err != nil || ch != "C1" || th != "170.0" {
		t.Fatalf("cardOf = %q %q %v %v", ch, th, ok, err)
	}
	if _, _, ok, _ := s.CardOf(ctx, bare); ok {
		t.Error("no card recorded")
	}
	ago(t, pool, old, "16 minutes")
	ago(t, pool, bare, "16 minutes")
	exec(t, pool, `UPDATE remediations SET params = params - 'summary' WHERE id = $1`, bare)
	got := s.ExpireStale(ctx)
	if len(got) != 2 {
		t.Fatalf("expired = %+v", got)
	}
	by := map[int64]ExpiredCard{got[0].ID: got[0], got[1].ID: got[1]}
	if c := by[old]; c.Channel != "C1" || c.TS != "170.1" || c.ThreadTS != "170.0" || c.Summary != "restart old" {
		t.Errorf("old = %+v", c)
	}
	if c := by[bare]; c.Channel != "" || c.Summary != "k8s_rollout_restart" {
		t.Errorf("a card with no message and no summary says its action: %+v", c)
	}
	if again := s.ExpireStale(ctx); len(again) != 0 {
		t.Errorf("each card is reported once: %+v", again)
	}
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, fresh) != "proposed" {
		t.Error("a card inside its window is left alone")
	}
	if scalar[string](t, pool, `SELECT result FROM remediations WHERE id=$1`, old) != "expired (approval window passed)" {
		t.Error("expiry result")
	}
}

func TestRecallForAlertJoinsVerdictAndFiltersStatus(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s, c := NewStore(pool), NewCheckStore(pool)
	ns := sp("dev-auth")
	inc := seedIncident(t, pool, "KubernetesPodNotHealthy", ns, nil)
	verified := seedRem(t, s, &inc, "", "t1")
	s.Finish(ctx, verified, true, "https://ghe/pr/1")
	if !c.Schedule(ctx, verified, "C", "1.1", Target{Namespace: "dev-auth", Name: "api"}, nil, time.Minute) {
		t.Fatal("schedule")
	}
	c.Complete(ctx, scalar[int64](t, pool, `SELECT id FROM remediation_checks`), Unchanged, "`A` is still firing; 1/3 pods ready, 51 restart(s)")
	inc2 := seedIncident(t, pool, "KubernetesPodNotHealthy", ns, nil)
	unverified := seedRem(t, s, &inc2, "", "t2")
	exec(t, pool, `UPDATE remediations SET params = params - 'summary' WHERE id = $1`, unverified)
	s.Finish(ctx, unverified, false, "boom")
	exec(t, pool, `UPDATE remediations SET created_at = now() - interval '1 day' WHERE id = $1`, unverified)
	inc3 := seedIncident(t, pool, "KubernetesPodNotHealthy", ns, nil)
	seedRem(t, s, &inc3, "", "t3") // still proposed: never recalled
	seedIncident(t, pool, "KubernetesPodNotHealthy", sp("other"), nil)

	rows := s.RecallForAlert(ctx, "KubernetesPodNotHealthy", ns, 3, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if r := rows[0]; r.Summary != "restart t1" || r.Status != "succeeded" || r.Result != "https://ghe/pr/1" || r.Verdict != "unchanged" || !strings.Contains(r.Detail, "still firing") {
		t.Errorf("verified row = %+v", r)
	}
	if r := rows[1]; r.Summary != "(remediation)" || r.Status != "failed" || r.Verdict != "" || r.Detail != "" {
		t.Errorf("unverified row = %+v: no check row reads as never verified", r)
	}
	if got := s.RecallForAlert(ctx, "KubernetesPodNotHealthy", ns, 1, nil); len(got) != 1 {
		t.Errorf("limit: %d", len(got))
	}
	if got := s.RecallForAlert(ctx, "KubernetesPodNotHealthy", nil, 3, nil); len(got) != 0 {
		t.Errorf("a NULL namespace is its own key: %d", len(got))
	}
}

// recallFixture: the same alert on dev (NULL cluster, reads as local) and on stg.
func recallFixture(t *testing.T) (*Store, context.Context) {
	t.Helper()
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	for _, c := range []struct {
		cluster *string
		target  string
	}{{nil, "on-dev"}, {sp("stg"), "on-stg"}} {
		id := seedRem(t, s, ptr(seedIncident(t, pool, "KubePodCrashLooping", sp("kube-system"), c.cluster)), "", c.target)
		s.Finish(ctx, id, true, "ok")
	}
	return s, ctx
}

func ptr[T any](v T) *T { return &v }

// "recallRemediations, strict and single-cluster" (cluster/wiring.test.ts).
func TestRecallIsStrictPerCluster(t *testing.T) {
	s, ctx := recallFixture(t)
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	labels := func(cl string) map[string]string {
		l := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}
		if cl != "" {
			l["cluster"] = cl
		}
		return l
	}
	stg := Recall(ctx, s, labels("stg"), incidents.ResolveScope(labels("stg"), reg))
	if !strings.Contains(stg, "restart on-stg") || strings.Contains(stg, "on-dev") {
		t.Errorf("a stg-scoped recall never returns dev's rows:\n%s", stg)
	}
	dev := Recall(ctx, s, labels("dev"), incidents.ResolveScope(labels("dev"), reg))
	if !strings.Contains(dev, "restart on-dev") || strings.Contains(dev, "on-stg") {
		t.Errorf("dev recall:\n%s", dev)
	}
	unlabelled := Recall(ctx, s, labels(""), incidents.ResolveScope(labels(""), reg))
	if !strings.Contains(unlabelled, "restart on-dev") || strings.Contains(unlabelled, "on-stg") {
		t.Errorf("an unlabelled alert reads a NULL cluster as local:\n%s", unlabelled)
	}
	if !strings.HasPrefix(stg, "## Previously remediated — same alert in namespace kube-system\n- ") {
		t.Errorf("heading: %q", stg)
	}
}

func TestRecallSingleClusterHasNoClusterPredicate(t *testing.T) {
	s, ctx := recallFixture(t)
	l := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}
	if got := Recall(ctx, s, l, incidents.ResolveScope(l, cluster.Registry{})); !strings.Contains(got, "on-dev") || !strings.Contains(got, "on-stg") {
		t.Errorf("single-cluster mode reads every row:\n%s", got)
	}
	if got := Recall(ctx, s, map[string]string{"namespace": "x"}, nil); got != "" {
		t.Errorf("no alertname, no recall: %q", got)
	}
	// the store-level scopes
	if got := s.RecallForAlert(ctx, "KubePodCrashLooping", sp("kube-system"), 3, &incidents.Scope{Cluster: nil, Local: nil}); len(got) != 1 || !strings.Contains(got[0].Summary, "on-dev") {
		t.Errorf("an alert with no cluster and no local matches the rows that read as no cluster: %+v", got)
	}
}

// The dashboard shows what the agent reads, so it must tell "nothing recalled" from "could not read it";
// the investigation keeps its text-only Recall and reads the same answer.
func TestRecallCheckedSaysAFailureAndRecallStaysQuiet(t *testing.T) {
	s, ctx := recallFixture(t)
	labels := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}
	got, err := RecallChecked(ctx, s, labels, nil)
	if err != nil || got == "" || got != Recall(ctx, s, labels, nil) {
		t.Fatalf("same text as Recall: %q %v", got, err)
	}
	none, err := RecallChecked(ctx, s, map[string]string{"alertname": "Nothing"}, nil)
	if err != nil || none != "" {
		t.Errorf("no rows is empty, not an error: %q %v", none, err)
	}
	s.pool.Close()
	if text, err := RecallChecked(ctx, s, labels, nil); err == nil || text != "" {
		t.Errorf("a failed read must be an error: %q %v", text, err)
	}
	if Recall(ctx, s, labels, nil) != "" {
		t.Error("the investigation's Recall still reads a failure as no rows")
	}
}

// The dashboard's "what the agent will read" is the agent's own recall: for the same labels, the same text, under
// the same cluster scope (a stg alert reads stg's rows, a NULL cluster reads as local).
func TestAlertRecallIsWhatTheInvestigationReads(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	s, inc := NewStore(pool), incidents.New(pool, reg)
	for _, c := range []struct {
		cluster *string
		target  string
	}{{nil, "on-dev"}, {sp("stg"), "on-stg"}} {
		id := seedRem(t, s, ptr(seedIncident(t, pool, "KubePodCrashLooping", sp("kube-system"), c.cluster)), "", c.target)
		s.Finish(ctx, id, true, "ok")
	}
	recall := AlertRecall(inc, s, reg)
	for _, labels := range []map[string]string{
		{"alertname": "KubePodCrashLooping", "namespace": "kube-system", "cluster": "stg"},
		{"alertname": "KubePodCrashLooping", "namespace": "kube-system"},
		{"alertname": "KubePodCrashLooping"}, // the NULL-namespace key
	} {
		gotInc, gotRem, err := recall(ctx, labels)
		wantInc, werr := inc.RecallIncidents(ctx, labels, "")
		if err != nil || werr != nil || gotInc != wantInc || gotRem != Recall(ctx, s, labels, incidents.ResolveScope(labels, reg)) {
			t.Errorf("%v: %v %v\n%q\n%q", labels, err, werr, gotInc, gotRem)
		}
	}
	stg, rem, _ := recall(ctx, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system", "cluster": "stg"})
	if !strings.Contains(rem, "on-stg") || strings.Contains(rem, "on-dev") || stg == "" {
		t.Errorf("stg scope: %q %q", stg, rem)
	}
	pool.Close()
	if _, _, err := recall(ctx, map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}); err == nil {
		t.Error("a recall that could not read is an error, not an empty text")
	}
}
