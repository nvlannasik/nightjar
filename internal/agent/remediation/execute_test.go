package remediation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// memStore models the remediations row's claim: one lock around read+write, as the single UPDATE ...
// WHERE status='proposed' is. racy splits it into read, rendezvous, write: the non-atomic claim.
type memStore struct {
	xStore
	cmu     sync.Mutex
	claimMu sync.Mutex // the atomic claim: one statement
	rows    map[int64]*memRow
	now     time.Time
	racy    bool
	barrier sync.WaitGroup
}

type memRow struct {
	status  string
	created time.Time
	params  map[string]any
}

func (m *memStore) ClaimForExecution(_ context.Context, id int64, _ string) (ClaimResult, error) {
	if !m.racy {
		m.claimMu.Lock()
		defer m.claimMu.Unlock()
	}
	m.cmu.Lock()
	row, ok := m.rows[id]
	var status string
	var age time.Duration
	if ok {
		status, age = row.status, m.now.Sub(row.created)
	}
	m.cmu.Unlock()
	switch {
	case !ok:
		return ClaimResult{}, nil
	case status != "proposed":
		return ClaimResult{Kind: ClaimTaken}, nil
	case age > 15*time.Minute:
		m.set(row, "rejected")
		return ClaimResult{Kind: ClaimExpired}, nil
	}
	if m.racy {
		m.barrier.Done()
		m.barrier.Wait() // both clickers have read "proposed" before either writes
	}
	m.set(row, "executing")
	return ClaimResult{Kind: ClaimWon, Action: "k8s_rollout_restart", Params: row.params}, nil
}

func (m *memStore) set(row *memRow, s string) {
	if !m.racy {
		row.status = s
		return
	}
	m.cmu.Lock()
	row.status = s
	m.cmu.Unlock()
}

func (m *memStore) SweepExecuting(context.Context, time.Duration) ([]Swept, error) { return nil, nil }

func (m *memStore) ExpireStale(context.Context) []ExpiredCard {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	var out []ExpiredCard
	for id, r := range m.rows {
		if r.status == "proposed" && m.now.Sub(r.created) > 15*time.Minute {
			r.status = "rejected"
			out = append(out, ExpiredCard{ID: id})
		}
	}
	return out
}

func restartRow(now time.Time) *memRow {
	return &memRow{status: "proposed", created: now, params: map[string]any{"namespace": "default", "name": "web", "summary": "restart web"}}
}

// approveTwice runs two replicas (two Remediators on one store and one cluster) clicking the same card.
func approveTwice(racy bool) (writes int, texts []string) {
	now := time.Now()
	st := &memStore{rows: map[int64]*memRow{1: restartRow(now)}, now: now, racy: racy}
	st.barrier.Add(2)
	tools := &xTools{replies: map[string]any{"k8s_rollout_restart": "restarted"}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for range 2 {
		r := newExec(tools, st, &xChecks{}, nil, nil, now)
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, _ := r.Execute(context.Background(), 1, "U1")
			mu.Lock()
			texts = append(texts, out.Text)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return len(tools.calls), texts
}

// TestApproveTwiceExecutesOnce is Review Focus 1: two replicas click the same card, and a card past its
// window is swept; the write runs once, the second click gets TS's reply, the expired card runs nothing.
func TestApproveTwiceExecutesOnce(t *testing.T) {
	writes, texts := approveTwice(false)
	if writes != 1 {
		t.Fatalf("%d write calls, want exactly 1", writes)
	}
	var won, taken int
	for _, x := range texts {
		switch {
		case strings.HasPrefix(x, "✅ *Remediation executed*"):
			won++
		case x == textTaken:
			taken++
		}
	}
	if won != 1 || taken != 1 {
		t.Fatalf("replies %q: want one execution and one %q", texts, textTaken)
	}

	now := time.Now()
	st := &memStore{rows: map[int64]*memRow{2: restartRow(now.Add(-16 * time.Minute)), 3: restartRow(now.Add(-16 * time.Minute))}, now: now}
	tools := &xTools{replies: map[string]any{"k8s_rollout_restart": "restarted"}}
	r := newExec(tools, st, &xChecks{}, nil, nil, now)
	if swept := st.ExpireStale(context.Background()); len(swept) != 2 {
		t.Fatalf("swept %d, want 2", len(swept))
	}
	st.rows[4] = restartRow(now.Add(-16 * time.Minute)) // never swept: the late click itself finds it
	for id, want := range map[int64]string{2: textTaken, 4: textExpired} {
		if out, _ := r.Execute(context.Background(), id, "U1"); out.Text != want {
			t.Fatalf("card %d: %q, want %q", id, out.Text, want)
		}
	}
	if len(tools.calls) != 0 {
		t.Fatalf("an expired card executed: %v", tools.calls)
	}
}

// The test above must be able to fail: a claim that reads then writes lets both replicas through.
func TestNonAtomicClaimDoubleExecutes(t *testing.T) {
	if writes, _ := approveTwice(true); writes != 2 {
		t.Fatalf("the racy claim should execute twice (that is what the atomic one prevents), got %d", writes)
	}
}

func TestOrphanBackupIsSavedBeforeTheResultAndNeverFailsTheDelete(t *testing.T) {
	run := func(result string) (ExecResult, []map[string]any) {
		st := &xStore{claim: ClaimResult{Kind: ClaimWon, Action: "k8s_delete_orphan", Params: map[string]any{"namespace": "d", "name": "cm", "summary": "delete cm"}}}
		r := newExec(&xTools{replies: map[string]any{"k8s_delete_orphan": result}}, st, &xChecks{}, nil, nil, time.Now())
		out, _ := r.Execute(context.Background(), 9, "U1")
		return out, st.events
	}
	out, ev := run(`{"backupManifest":{"z":1,"a":{"b":[]}}}`)
	if len(ev) != 2 || ev[0]["ev"] != "saveBackup" || ev[1]["ev"] != "finish" || ev[1]["ok"] != true {
		t.Fatalf("events %v: backup must precede the finish", ev)
	}
	if out.BackupJSON != "{\n  \"z\": 1,\n  \"a\": {\n    \"b\": []\n  }\n}" || out.Target != nil {
		t.Fatalf("%q target=%v", out.BackupJSON, out.Target)
	}
	out, ev = run("deleted, but this is no json")
	if len(ev) != 1 || ev[0]["ok"] != true || !strings.HasPrefix(out.Text, "✅") || out.BackupJSON != "" {
		t.Fatalf("an unparseable backup must not fail the delete: %v %q", ev, out.Text)
	}
}

func TestVMRestartPassesTheIdAndSchedulesNoPodCheck(t *testing.T) {
	st := &xStore{claim: ClaimResult{Kind: ClaimWon, Action: "vm_restart_service", Params: map[string]any{"host": "h", "unit": "etcd"}}}
	tools := &xTools{replies: map[string]any{"vm_restart_service": "queued"}}
	out, _ := newExec(tools, st, &xChecks{}, nil, nil, time.Now()).Execute(context.Background(), 12, "U1")
	if id, ok := tools.args["vm_restart_service"]["remediation_id"].(float64); !ok || id != 12 {
		t.Fatalf("args %v", tools.args)
	}
	if out.Target != nil || len(tools.calls) != 1 {
		t.Fatalf("a VM restart has no pods to check: %+v calls=%v", out.Target, tools.calls)
	}
}
