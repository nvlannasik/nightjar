package approval

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/gitops"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// A real Remediator and Store on Postgres, a fake tool client that can be held mid-call and a fake Slack: the
// dashboard's door is tested through the same claim a click takes.

type heldTools struct {
	mu      sync.Mutex
	calls   []string
	reply   string
	enter   chan struct{} // closed-over by the test: a call announces itself here ...
	release chan struct{} // ... and waits for this one, when set
}

func (h *heldTools) Connect(context.Context) error { return nil }
func (h *heldTools) Close() error                  { return nil }
func (h *heldTools) Ping(context.Context) error    { return nil }
func (h *heldTools) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return nil, nil
}
func (h *heldTools) CallTool(_ context.Context, name string, _ map[string]any) (string, error) {
	if name != "k8s_rollout_restart" && name != "k8s_delete_orphan" {
		return "[]", nil // the check's baseline reads
	}
	h.mu.Lock()
	h.calls = append(h.calls, name)
	h.mu.Unlock()
	if h.enter != nil {
		h.enter <- struct{}{}
		<-h.release
	}
	return h.reply, nil
}
func (h *heldTools) count() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.calls) }

type noLLM struct{}

func (noLLM) Chat(context.Context, []wire.Message, []wire.ToolDefinition, string) (llm.Response, error) {
	return llm.Response{}, errors.New("not called")
}

type nullMem struct{}

func (nullMem) Get(context.Context, string) ([]wire.Message, error) { return nil, nil }

type recChecks struct {
	mu    sync.Mutex
	sched []int64
}

func (c *recChecks) Enabled() bool { return true }
func (c *recChecks) Schedule(_ context.Context, id int64, _, _ string, _ remediation.Target, _ *gitops.PodHealth, _ time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sched = append(c.sched, id)
	return true
}
func (c *recChecks) ScheduleAwaiting(context.Context, int64, string, string, remediation.Target, remediation.ApplyExpectation, time.Duration, time.Duration) bool {
	return true
}
func (c *recChecks) ClaimDue(context.Context, int) []remediation.Check                    { return nil }
func (c *recChecks) MarkApplied(context.Context, int64, *gitops.PodHealth, time.Duration) {}
func (c *recChecks) WaitMore(context.Context, int64, time.Duration)                       {}
func (c *recChecks) Expire(context.Context, int64, string)                                {}
func (c *recChecks) Complete(context.Context, int64, remediation.Verdict, string)         {}
func (c *recChecks) Abandon(context.Context, int64, string)                               {}

type dRig struct {
	pool     *pgxpool.Pool
	store    *remediation.Store
	slack    *slackx.Fake
	tools    *heldTools
	checks   *recChecks
	notes    *recNotes
	flow     *Flow
	runs     sync.WaitGroup
	stopping atomic.Bool
}

func newDRig(t *testing.T) *dRig {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	r := &dRig{pool: pool, store: remediation.NewStore(pool), slack: &slackx.Fake{}, tools: &heldTools{reply: "restarted"}, checks: &recChecks{}, notes: &recNotes{}}
	rem := remediation.New(remediation.Deps{Tools: r.tools, LLM: noLLM{}, Store: r.store, Checks: r.checks, Memory: nullMem{},
		Timeline: func(context.Context, string) *changes.ChangeTimeline { return nil }})
	r.flow = &Flow{Remediation: rem, Poster: r.slack, Cards: r.store, Note: r.notes.note,
		Begin: func(ctx context.Context) (context.Context, func(), bool) {
			if r.stopping.Load() {
				return nil, nil, false
			}
			r.runs.Add(1)
			return ctx, r.runs.Done, true
		}}
	return r
}

// propose stores a card with a recorded Slack message and returns its id.
func (r *dRig) propose(t *testing.T, action string) int64 {
	t.Helper()
	id, res := r.store.Propose(context.Background(), nil, action,
		map[string]any{"namespace": "shop", "name": "orders-api", "target": action + ":shop/orders-api", "summary": "restart orders-api"}, "")
	if res != remediation.ProposeStored {
		t.Fatalf("propose = %v", res)
	}
	r.store.RecordCard(context.Background(), id, "C-ALERTS", "1700.2", "1700.1")
	return id
}

func (r *dRig) status(t *testing.T, id int64) string {
	t.Helper()
	var s string
	if err := r.pool.QueryRow(context.Background(), `SELECT status FROM remediations WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *dRig) texts(method string) []string {
	var out []string
	for _, c := range r.slack.Of(method) {
		out = append(out, c.Text)
	}
	return out
}
