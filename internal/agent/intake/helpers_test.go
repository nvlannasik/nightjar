package intake

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var ctx = context.Background()

// NOW is the clock of the TS correlation tests.
var NOW = time.Date(2026, 10, 13, 10, 10, 0, 0, time.UTC)

// vector is prometheus_query's real result: service=checkout-gateway calls peer=orders-api.
const vector = `{"resultType":"vector","result":[{"metric":{"namespace":"sample-apps","service":"checkout-gateway","peer":"orders-api"},"value":[1,"0.1"]}]}`

func miniCache(t *testing.T) (cache.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(ctx, cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, mr
}

type toolCall struct {
	Name    string
	Cluster string
	Args    map[string]any
}

// fakeTools is the MCP client: Alertmanager's alerts, the call graph, the pod listing.
type fakeTools struct {
	mu     sync.Mutex
	am     string
	amErr  error
	vector string
	pods   string
	calls  []toolCall
}

func (f *fakeTools) CallTool(c context.Context, name string, args map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cl, _, _ := cluster.Current(c)
	f.calls = append(f.calls, toolCall{name, cl, args})
	switch name {
	case "alertmanager_get_alerts":
		return f.am, f.amErr
	case "prometheus_query":
		return f.vector, nil
	case "k8s_list_pods":
		return f.pods, nil
	}
	return "", nil
}

func (f *fakeTools) named(n string) []toolCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []toolCall
	for _, c := range f.calls {
		if c.Name == n {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTools) Connect(context.Context) error                           { return nil }
func (f *fakeTools) Close() error                                            { return nil }
func (f *fakeTools) Ping(context.Context) error                              { return nil }
func (f *fakeTools) ListTools(context.Context) ([]llm.ToolDefinition, error) { return nil, nil }

// fakeInv records the jobs; it is the Investigator Task 12 will replace.
type fakeInv struct {
	mu   sync.Mutex
	jobs []Job
}

func (f *fakeInv) Investigate(_ context.Context, j Job) {
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	f.mu.Unlock()
}

func (f *fakeInv) all() []Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Job(nil), f.jobs...)
}

type fakeFollowup struct {
	mu        sync.Mutex
	questions []string
	threads   []string
	err       error
}

func (f *fakeFollowup) Answer(_ context.Context, _, threadTs, q string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.questions, f.threads = append(f.questions, q), append(f.threads, threadTs)
	return f.err
}

type fakeTracker struct {
	mu    sync.Mutex
	kinds []string
	open  int
	ctx   context.Context // nil = Background
}

func (f *fakeTracker) Ctx() context.Context {
	if f.ctx == nil {
		return context.Background()
	}
	return f.ctx
}

func (f *fakeTracker) Track(channel, threadTs, kind string) func() {
	f.mu.Lock()
	f.kinds, f.open = append(f.kinds, channel+"/"+threadTs+"/"+kind), f.open+1
	f.mu.Unlock()
	return func() { f.mu.Lock(); f.open--; f.mu.Unlock() }
}

// world is what several replicas share: Slack, Postgres, Valkey, the clusters' MCP.
type world struct {
	t      *testing.T
	poster *slackx.Fake
	store  *fakeStore
	tools  *fakeTools
	cache  cache.Client
	mr     *miniredis.Miniredis
	fu     *fakeFollowup
	track  *fakeTracker
	now    time.Time
	reg    cluster.Registry
	invs   []*fakeInv
}

type worldOpt func(*world)

func withReg(r cluster.Registry) worldOpt { return func(w *world) { w.reg = r } }
func withCache(c cache.Client) worldOpt   { return func(w *world) { w.cache = c } }

func newWorld(t *testing.T, opts ...worldOpt) *world {
	t.Helper()
	w := &world{t: t, poster: &slackx.Fake{}, store: &fakeStore{}, tools: &fakeTools{am: `{"groups":[]}`, vector: vector, pods: "[]"},
		fu: &fakeFollowup{}, track: &fakeTracker{}, now: NOW}
	for _, o := range opts {
		o(w)
	}
	if w.cache == nil {
		w.cache, w.mr = miniCache(t)
	}
	return w
}

// router is one replica: its own Dedup/InFlight/Unstored/queue over the shared world.
func (w *world) router() *Router {
	inv := &fakeInv{}
	w.invs = append(w.invs, inv)
	return w.routerFor(inv)
}

// routerFor is a replica whose investigations go to inv.
func (w *world) routerFor(inv Investigator) *Router {
	r := New(Deps{
		Channel: "C-ALERTS", Reg: w.reg, Poster: w.poster, Dedup: alerts.NewDedup(w.cache), InFlight: alerts.NewInFlight(w.cache),
		Store: w.store, Tools: w.tools, Graphs: correlation.NewGraphs(w.tools, w.reg), Queue: slack.NewThreadQueue(nil),
		Sem: slack.NewSemaphore(2), Track: w.track, Investigator: inv, Followup: w.fu, AutoSeverities: []string{"critical"},
		Now: func() time.Time { return w.now },
	})
	return r
}

func (w *world) texts() []string {
	var out []string
	for _, c := range w.poster.Of(slackx.MethodPost) {
		out = append(out, c.Text)
	}
	return out
}

func firing(labels map[string]string, pods ...string) []correlation.AlertItem {
	if len(pods) == 0 {
		return []correlation.AlertItem{{Status: "firing", Labels: labels, StartsAt: NOW.Format(time.RFC3339)}}
	}
	var out []correlation.AlertItem
	for _, p := range pods {
		l := map[string]string{"pod": p}
		for k, v := range labels {
			l[k] = v
		}
		out = append(out, correlation.AlertItem{Status: "firing", Labels: l, StartsAt: NOW.Format(time.RFC3339)})
	}
	return out
}

func payload(labels map[string]string, status string) Payload {
	return Payload{CommonLabels: labels, Alerts: []correlation.AlertItem{{Status: status, Labels: labels, StartsAt: NOW.Format(time.RFC3339), EndsAt: NOW.Format(time.RFC3339)}}}
}

// incidents the fake store holds.
type fakeRow struct {
	ID                int64
	Labels            map[string]string
	Channel, ThreadTs string
	Resolved          bool
	HasCause          bool
	Severity          string
}

// fakeStore is the incident memory: rows ResolveIncident closes (alertname, namespace and cluster
// label as written), plus scripted answers for the lookups routing makes.
type fakeStore struct {
	mu         sync.Mutex
	rows       []*fakeRow
	open       *incidents.GroupIncident
	recent     *incidents.GroupIncident
	reopened   []int64
	reopenNone bool
	relatable  []incidents.OpenIncident
	withLabels []incidents.OpenLabels
	stored     []incidents.Incident
	afterFirst func() // runs once, after the first ResolveIncident found nothing: "the row lands"
	resolves   int
	askedOpen  []map[string]string
	resolveFor []map[string]string // the labels each ResolveIncident was asked for
}

func (s *fakeStore) addRow(labels map[string]string, ts string) *fakeRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &fakeRow{ID: int64(len(s.rows) + 1), Labels: labels, Channel: "C-ALERTS", ThreadTs: ts}
	s.rows = append(s.rows, r)
	return r
}

func (s *fakeStore) ResolveIncident(_ context.Context, l map[string]string) (*incidents.ResolvedThread, error) {
	s.mu.Lock()
	s.resolves++
	s.resolveFor = append(s.resolveFor, l)
	for _, r := range s.rows {
		if !r.Resolved && r.Labels["alertname"] == l["alertname"] && r.Labels["namespace"] == l["namespace"] && r.Labels["cluster"] == l["cluster"] {
			r.Resolved = true
			s.mu.Unlock()
			return &incidents.ResolvedThread{ID: r.ID, Channel: r.Channel, ThreadTs: r.ThreadTs, AssessedSeverity: r.Severity, HasRootCause: r.HasCause}, nil
		}
	}
	hook := s.afterFirst
	s.afterFirst = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil, nil
}

func (s *fakeStore) RecentlyResolved(context.Context, map[string]string, int) (*incidents.GroupIncident, error) {
	return s.recent, nil
}

func (s *fakeStore) ReopenByID(_ context.Context, id int64, _ string) (*incidents.ResolvedIncident, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reopenNone {
		return nil, nil
	}
	s.reopened = append(s.reopened, id)
	return &incidents.ResolvedIncident{}, nil
}

func (s *fakeStore) OpenForGroup(_ context.Context, l map[string]string, _ int) (*incidents.GroupIncident, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.askedOpen = append(s.askedOpen, l)
	return s.open, nil
}

func (s *fakeStore) OpenRelatable(context.Context, string, int, *incidents.Scope) ([]incidents.OpenIncident, error) {
	return s.relatable, nil
}

func (s *fakeStore) OpenWithLabels(context.Context, int, *incidents.Scope) ([]incidents.OpenLabels, error) {
	return s.withLabels, nil
}

func (s *fakeStore) Store(_ context.Context, in incidents.Incident) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = append(s.stored, in)
	return int64(100 + len(s.stored)), nil
}

func (s *fakeStore) storedRows() []incidents.Incident {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]incidents.Incident(nil), s.stored...)
}
