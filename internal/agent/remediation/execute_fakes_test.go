package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
)

// xTools: a fake MCP whose replies come from a map (string, or {throw}); it records every call as
// canonical JSON {name,input,cluster}.
type xTools struct {
	mu      sync.Mutex
	replies map[string]any
	calls   []string
	args    map[string]map[string]any
}

func (x *xTools) Connect(context.Context) error { return nil }
func (x *xTools) Close() error                  { return nil }
func (x *xTools) Ping(context.Context) error    { return nil }
func (x *xTools) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return nil, nil
}

var defaultReplies = map[string]string{
	"k8s_list_pods":            `[{"name":"web-abc-1","status":"Running","ready":true,"restarts":1},{"name":"web-abc-2","status":"Running","ready":false,"restarts":4}]`,
	"alertmanager_get_alerts":  `{"groups":[{"alerts":[{"name":"KubePodCrashLooping","labels":{"namespace":"default","pod":"web-abc-2"}}]}]}`,
	"k8s_get_custom_resources": `[]`,
}

func (x *xTools) CallTool(ctx context.Context, name string, in map[string]any) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	cl, bound, _ := cluster.Current(ctx)
	var c any
	if bound {
		c = cl
	}
	b, _ := json.Marshal(map[string]any{"name": name, "input": in, "cluster": c})
	x.calls = append(x.calls, string(b))
	if x.args == nil {
		x.args = map[string]map[string]any{}
	}
	x.args[name] = in
	r, ok := x.replies[name]
	if !ok {
		d, has := defaultReplies[name]
		if !has {
			return "[]", nil
		}
		return d, nil
	}
	if m, isMap := r.(map[string]any); isMap && m["throw"] != nil {
		return "", errors.New(m["throw"].(string))
	}
	return r.(string), nil
}

func (x *xTools) sortedCalls() []string {
	out := append([]string(nil), x.calls...)
	sort.Strings(out)
	return out
}

// xStore: a RemediationStore that hands out one scripted claim and records finish/saveBackup in order.
type xStore struct {
	mu      sync.Mutex
	claim   ClaimResult
	events  []map[string]any
	flipped bool
	expired []ExpiredCard
}

func (s *xStore) Propose(context.Context, *int64, string, map[string]any, string) (int64, ProposeResult) {
	return 0, ProposeFailed
}
func (s *xStore) PendingFor(context.Context, string) (int64, bool, error) { return 0, false, nil }
func (s *xStore) ClaimForExecution(context.Context, int64, string) (ClaimResult, error) {
	return s.claim, nil
}
func (s *xStore) Lapsed(context.Context, int64) (bool, error) { return false, nil }
func (s *xStore) Decline(context.Context, int64, string) (ClaimKind, error) {
	if s.flipped {
		return ClaimWon, nil
	}
	return ClaimTaken, nil
}
func (s *xStore) Finish(_ context.Context, id int64, ok bool, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, map[string]any{"ev": "finish", "id": float64(id), "ok": ok, "result": result})
}
func (s *xStore) SaveBackup(_ context.Context, id int64, m any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, map[string]any{"ev": "saveBackup", "id": float64(id), "backup": m})
}
func (s *xStore) ExpireStale(context.Context) []ExpiredCard                      { return s.expired }
func (s *xStore) SweepExecuting(context.Context, time.Duration) ([]Swept, error) { return nil, nil }

// xGitops: replies with the scripted payload (or error); records every non-history request as decoded JSON.
type xGitops struct {
	mu       sync.Mutex
	reply    sqsgitops.Payload
	err      error
	requests []any
}

func (g *xGitops) Do(_ context.Context, req sqsgitops.Request) (sqsgitops.Payload, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Op == sqsgitops.OpHistory {
		none := []sqsgitops.Commit{}
		return sqsgitops.Payload{OK: true, Op: sqsgitops.OpHistory, Commits: &none}, nil
	}
	b, _ := json.Marshal(req)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	delete(m, "requestId")
	g.requests = append(g.requests, m)
	return g.reply, g.err
}

var _ gitops.Client = (*xGitops)(nil)

// xChecks: a CheckScheduler that serves given rows and records what the poller does with them.
type xChecks struct {
	mu     sync.Mutex
	due    []Check
	events []map[string]any
}

func (c *xChecks) rec(m map[string]any) { c.mu.Lock(); c.events = append(c.events, m); c.mu.Unlock() }
func (c *xChecks) Enabled() bool        { return true }
func (c *xChecks) Schedule(context.Context, int64, string, string, Target, *gitops.PodHealth, time.Duration) bool {
	return true
}
func (c *xChecks) ScheduleAwaiting(context.Context, int64, string, string, Target, ApplyExpectation, time.Duration, time.Duration) bool {
	return true
}
func (c *xChecks) ClaimDue(context.Context, int) []Check { return c.due }
func (c *xChecks) MarkApplied(_ context.Context, id int64, b *gitops.PodHealth, d time.Duration) {
	c.rec(map[string]any{"ev": "markApplied", "id": float64(id), "before": asJSON(b), "delay": float64(secs(d))})
}
func (c *xChecks) WaitMore(_ context.Context, id int64, _ time.Duration) {
	c.rec(map[string]any{"ev": "waitMore", "id": float64(id)})
}
func (c *xChecks) Expire(_ context.Context, id int64, d string) {
	c.rec(map[string]any{"ev": "expire", "id": float64(id), "detail": d})
}
func (c *xChecks) Complete(_ context.Context, id int64, v Verdict, d string) {
	c.rec(map[string]any{"ev": "complete", "id": float64(id), "verdict": string(v), "detail": d})
}
func (c *xChecks) Abandon(_ context.Context, id int64, d string) {
	c.rec(map[string]any{"ev": "abandon", "id": float64(id), "detail": d})
}

func asJSON(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

type nullMem struct{}

func (nullMem) Get(context.Context, string) ([]wire.Message, error) { return nil, nil }

// newExec builds a Remediator for the execute/poller paths: the LLM is never called.
func newExec(tools mcpclient.Tools, st RemediationStore, ch CheckScheduler, gc gitops.Client, reg *cluster.Registry, now time.Time) *Remediator {
	return New(Deps{Tools: tools, LLM: noLLM{}, Store: st, Checks: ch, GitOps: gc, Memory: nullMem{}, Clusters: reg,
		Timeline: nilTimeline, Now: func() time.Time { return now }})
}

func nilTimeline(context.Context, string) *changes.ChangeTimeline { return nil }

// schedChecks records what Schedule is handed.
type schedChecks struct {
	xChecks
	delay  time.Duration
	before *gitops.PodHealth
}

func (c *schedChecks) Schedule(_ context.Context, _ int64, _, _ string, _ Target, b *gitops.PodHealth, d time.Duration) bool {
	c.delay, c.before = d, b
	return true
}
