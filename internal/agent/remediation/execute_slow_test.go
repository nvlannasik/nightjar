package remediation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// ctxStore records an outcome only while the ctx it is handed is alive, as a database write would.
type ctxStore struct {
	xStore
	lost []string
}

func (s *ctxStore) Finish(ctx context.Context, id int64, ok bool, result string) {
	if ctx.Err() != nil {
		s.lost = append(s.lost, "finish")
		return
	}
	s.xStore.Finish(ctx, id, ok, result)
}

func (s *ctxStore) SaveBackup(ctx context.Context, id int64, m any) {
	if ctx.Err() != nil {
		s.lost = append(s.lost, "backup")
		return
	}
	s.xStore.SaveBackup(ctx, id, m)
}

// slowTools: the call takes d, and reports whether its ctx was cancelled while it ran.
type slowTools struct {
	xTools
	d         time.Duration
	reply     string
	started   chan struct{}
	release   chan struct{}
	cancelled bool
}

func (s *slowTools) CallTool(ctx context.Context, _ string, _ map[string]any) (string, error) {
	if s.started != nil {
		close(s.started)
		<-s.release
	}
	time.Sleep(s.d)
	s.cancelled = ctx.Err() != nil
	return s.reply, nil
}

func orphanClaim() ClaimResult {
	return ClaimResult{Kind: ClaimWon, Action: "k8s_delete_orphan", Params: map[string]any{"namespace": "d", "name": "cm", "summary": "delete cm"}}
}

// A tool slower than the cleanup budget must still have its outcome and backup recorded: the budget
// starts when the call returns, not before it.
func TestSlowToolStillRecordsOutcomeAndBackup(t *testing.T) {
	old := cleanupTimeout
	cleanupTimeout = 60 * time.Millisecond
	defer func() { cleanupTimeout = old }()
	st := &ctxStore{xStore: xStore{claim: orphanClaim()}}
	tools := &slowTools{d: 150 * time.Millisecond, reply: `{"backupManifest":{"a":1}}`}
	out, _ := newExec(tools, st, &xChecks{}, nil, nil, time.Now()).Execute(context.Background(), 5, "U1")
	if len(st.lost) != 0 || len(st.events) != 2 || out.BackupJSON == "" {
		t.Fatalf("lost %v events %v out %+v: the outcome and the backup must land", st.lost, st.events, out)
	}
}

// Once the claim is won, the caller's drain does not cancel the write.
func TestApprovedWriteSurvivesTheCallersCancel(t *testing.T) {
	st := &ctxStore{xStore: xStore{claim: orphanClaim()}}
	tools := &slowTools{reply: `{"backupManifest":{"a":1}}`, started: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var out ExecResult
	wg.Add(1)
	go func() {
		defer wg.Done()
		out, _ = newExec(tools, st, &xChecks{}, nil, nil, time.Now()).Execute(ctx, 5, "U1")
	}()
	<-tools.started
	cancel()
	close(tools.release)
	wg.Wait()
	if tools.cancelled || len(st.lost) != 0 || len(st.events) != 2 || st.events[1]["ok"] != true || !strings.HasPrefix(out.Text, "✅") {
		t.Fatalf("cancelled=%v lost=%v events=%v text=%q", tools.cancelled, st.lost, st.events, out.Text)
	}
}

// ScheduleCheck reads the baseline on the card's cluster and delays by VerifyDelay.
func TestScheduleCheckReadsTheBaselineOnTheCardsCluster(t *testing.T) {
	tools := &xTools{}
	ck := &schedChecks{}
	r := newExec(tools, &xStore{}, ck, nil, strictRegistry(), time.Now())
	r.VerifyDelay = 90 * time.Second
	r.ScheduleCheck(context.Background(), 7, "C", "1.1", Target{Namespace: "default", Name: "web"}, "stg")
	if len(tools.calls) != 1 || !strings.Contains(tools.calls[0], `"cluster":"stg"`) || !strings.Contains(tools.calls[0], `k8s_list_pods`) {
		t.Fatalf("calls %v", tools.calls)
	}
	if ck.delay != 90*time.Second || ck.before == nil {
		t.Fatalf("delay %v before %v", ck.delay, ck.before)
	}
}
