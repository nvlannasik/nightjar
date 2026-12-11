package incidents

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
)

type fakeMem struct {
	cands            []UnresolvedIncident
	noted, reset     []int64
	resolve, reopen  map[int64]*ResolvedIncident
	byThread         int64
	listErr, markErr error
}

func (f *fakeMem) ListUnresolved(context.Context, int, int) ([]UnresolvedIncident, error) {
	return f.cands, f.listErr
}
func (f *fakeMem) NoteClearedSeen(_ context.Context, ids []int64) error {
	f.noted = append(f.noted, ids...)
	return nil
}
func (f *fakeMem) ResetClearedSeen(_ context.Context, ids []int64) error {
	f.reset = append(f.reset, ids...)
	return nil
}
func (f *fakeMem) MarkResolvedByID(_ context.Context, id int64, _ string) (*ResolvedIncident, error) {
	return f.resolve[id], f.markErr
}
func (f *fakeMem) ReopenByID(_ context.Context, id int64, _ string) (*ResolvedIncident, error) {
	return f.reopen[id], f.markErr
}
func (f *fakeMem) FindIncidentByThread(context.Context, string, string) (int64, error) {
	return f.byThread, nil
}

type fakeAM struct {
	raw  string
	err  error
	args map[string]any
}

func (f *fakeAM) CallTool(_ context.Context, name string, args map[string]any) (string, error) {
	f.args = args
	if name != "alertmanager_get_alerts" {
		panic(name)
	}
	return f.raw, f.err
}

var cfg = config.Reconcile{Enabled: true, MinAgeSeconds: 600, ConfirmSeconds: 120, BatchLimit: 50}

func lc(m *fakeMem, am *fakeAM, reg cluster.Registry) *IncidentLifecycle {
	return &IncidentLifecycle{Mem: m, MCP: am, Reg: reg, Cfg: cfg, LearnReaction: "white_check_mark",
		Now: func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }}
}

func inc(id int64, ns *string, cl *string, seen *time.Time) UnresolvedIncident {
	return UnresolvedIncident{ID: id, Alertname: "KubePodCrashLooping", Namespace: ns, Channel: "C", ThreadTs: "1.1", Cluster: cl, ClearedSeenAt: seen}
}

type lcGolden struct {
	Reconcile []struct {
		Channel, ThreadTs string
		GroupLabels       map[string]string
		Text              string
	}
	Resolved, Reopen, Unlinked, AlreadyResolved, AlreadyOpen struct {
		Text       string
		ClearDedup map[string]string
	}
}

func lcGold(t *testing.T) lcGolden {
	t.Helper()
	b, _ := os.ReadFile("testdata/lifecycle_ts.json")
	var g lcGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestReconcileMessageAndClaimsEqualTS(t *testing.T) {
	g := lcGold(t)
	seen1 := time.Date(2026, 8, 24, 10, 0, 0, 123_456_000, time.UTC) // µs from Postgres: the ISO form truncates to ms
	seen2 := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	node := "payments"
	m := &fakeMem{
		cands: []UnresolvedIncident{inc(1, &node, nil, &seen1), {ID: 2, Alertname: "NodeDown", Channel: "C2", ThreadTs: "2.2", ClearedSeenAt: &seen2}},
		resolve: map[int64]*ResolvedIncident{
			1: {Channel: "C1", ThreadTs: "1.1", Alertname: "KubePodCrashLooping", Namespace: &node},
			2: {Channel: "C2", ThreadTs: "2.2", Alertname: "NodeDown", GroupLabels: map[string]string{"alertname": "NodeDown"}},
		},
	}
	out, err := lc(m, &fakeAM{raw: `{"groups":[]}`}, cluster.Registry{}).RunReconcile(context.Background())
	if err != nil || len(out) != 2 || len(g.Reconcile) != 2 {
		t.Fatalf("out %d, TS golden %d, err %v", len(out), len(g.Reconcile), err)
	}
	for i, w := range g.Reconcile {
		got := out[i]
		if got.Text != w.Text || got.Channel != w.Channel || got.ThreadTs != w.ThreadTs || !reflect.DeepEqual(got.GroupLabels, w.GroupLabels) {
			t.Errorf("%d:\n%+v\nwant\n%+v", i, got, w)
		}
	}
}

func TestReconcileOnePassConfirmsFiringResetsDisabledAndUnreadable(t *testing.T) {
	ns := "p"
	seen := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	am := `{"groups":[{"alerts":[{"name":"KubePodCrashLooping","status":"suppressed","labels":{"namespace":"p"}}]}]}`
	m := &fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, &seen), inc(2, &ns, nil, nil)}}
	if out, err := lc(m, &fakeAM{raw: am}, cluster.Registry{}).RunReconcile(context.Background()); err != nil || len(out) != 0 {
		t.Fatal(out, err)
	}
	if !reflect.DeepEqual(m.reset, []int64{1}) || len(m.noted) != 0 {
		t.Fatalf("silenced is still firing: reset %v noted %v", m.reset, m.noted)
	}
	m = &fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, nil)}}
	if out, _ := lc(m, &fakeAM{raw: `{"groups":[]}`}, cluster.Registry{}).RunReconcile(context.Background()); len(out) != 0 || !reflect.DeepEqual(m.noted, []int64{1}) {
		t.Fatalf("first clear sighting only notes it: %v %v", out, m.noted)
	}
	for name, am := range map[string]*fakeAM{
		"truncated":  {raw: `{"groups":[],"omitted":4}`},
		"unparsable": {raw: `x`},
		"error":      {err: errors.New("down")},
	} {
		m = &fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, &seen)}}
		out, err := lc(m, am, cluster.Registry{}).RunReconcile(context.Background())
		if err != nil || len(out) != 0 || len(m.noted)+len(m.reset) != 0 {
			t.Errorf("%s: an unreadable read touches nothing: %v %v", name, out, err)
		}
	}
	l := lc(&fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, &seen)}}, &fakeAM{raw: `{"groups":[]}`}, cluster.Registry{})
	l.Cfg.Enabled = false
	if out, _ := l.RunReconcile(context.Background()); out != nil {
		t.Fatal("disabled")
	}
}

func TestReconcileFiltersCombinedViewByEachIncidentsOwnCluster(t *testing.T) {
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	ns, stg := "kube-system", "stg"
	am := `{"groups":[{"alerts":[{"name":"KubePodCrashLooping","status":"active","labels":{"namespace":"kube-system","cluster":"dev"}}]}]}`
	m := &fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, nil), inc(2, &ns, &stg, nil)}}
	if _, err := lc(m, &fakeAM{raw: am}, reg).RunReconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.noted, []int64{2}) {
		t.Fatalf("NULL reads as dev (still firing there); only stg's reads cleared: %v", m.noted)
	}
}

func TestReconcileEmptyNamespaceFallsBackToAlertnameOnly(t *testing.T) {
	empty := ""
	seen := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	m := &fakeMem{cands: []UnresolvedIncident{inc(1, &empty, nil, &seen)},
		resolve: map[int64]*ResolvedIncident{1: {Alertname: "A", Namespace: &empty}}}
	out, err := lc(m, &fakeAM{raw: `{"groups":[]}`}, cluster.Registry{}).RunReconcile(context.Background())
	if err != nil || len(out) != 1 {
		t.Fatal(out, err)
	}
	if want := map[string]string{"alertname": "A"}; !reflect.DeepEqual(out[0].GroupLabels, want) {
		t.Fatalf("a stored '' namespace is dropped as TS drops it, or the claim fingerprint differs: %v", out[0].GroupLabels)
	}
	if want := "✅ *Alert resolved* — `A`. "; out[0].Text[:len(want)] != want {
		t.Fatal(out[0].Text)
	}
}

func TestReconcileLostRaceStaysSilent(t *testing.T) {
	ns := "p"
	seen := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	m := &fakeMem{cands: []UnresolvedIncident{inc(1, &ns, nil, &seen)}}
	if out, err := lc(m, &fakeAM{raw: `{"groups":[]}`}, cluster.Registry{}).RunReconcile(context.Background()); err != nil || len(out) != 0 {
		t.Fatal("another replica claimed it, it posts", out, err)
	}
}

func TestSetStatusTextsEqualTS(t *testing.T) {
	g := lcGold(t)
	ctx := context.Background()
	nodeDown := &ResolvedIncident{Alertname: "NodeDown", GroupLabels: map[string]string{"alertname": "NodeDown"}}
	crash := &ResolvedIncident{Alertname: "KubePodCrashLooping"}
	run := func(m *fakeMem, cmd StatusCommand) StatusReply {
		r, err := lc(m, nil, cluster.Registry{}).SetStatus(ctx, "C1", "1.1", "U9", cmd)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	same := func(name string, got StatusReply, want struct {
		Text       string
		ClearDedup map[string]string
	}) {
		if got.Text != want.Text || !reflect.DeepEqual(got.ClearDedup, want.ClearDedup) {
			t.Errorf("%s: %+v want %+v", name, got, want)
		}
	}
	same("resolved", run(&fakeMem{byThread: 7, resolve: map[int64]*ResolvedIncident{7: nodeDown}}, CmdResolved), g.Resolved)
	same("reopen", run(&fakeMem{byThread: 7, reopen: map[int64]*ResolvedIncident{7: crash}}, CmdReopen), g.Reopen)
	same("unlinked", run(&fakeMem{}, CmdResolved), g.Unlinked)
	same("alreadyResolved", run(&fakeMem{byThread: 7}, CmdResolved), g.AlreadyResolved)
	same("alreadyOpen", run(&fakeMem{byThread: 7}, CmdReopen), g.AlreadyOpen)
}

// An error carries no text: the Slack handler says "could not change the status" (TS handleStatusCommand's
// catch), and a stale "already resolved" beside the error would say two things.
func TestSetStatusReturnsNoTextOnError(t *testing.T) {
	boom := errors.New("db down")
	for _, cmd := range []StatusCommand{CmdResolved, CmdReopen} {
		m := &fakeMem{byThread: 7, markErr: boom}
		r, err := lc(m, nil, cluster.Registry{}).SetStatus(context.Background(), "C1", "1.1", "U9", cmd)
		if !errors.Is(err, boom) || r.Text != "" || r.ClearDedup != nil {
			t.Errorf("%s: %+v, %v", cmd, r, err)
		}
	}
}
