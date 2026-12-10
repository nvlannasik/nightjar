package correlation

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

const vector = `{"resultType":"vector","result":[
 {"metric":{"namespace":"sample-apps","service":"checkout-gateway","peer":"orders-api"},"value":[1,"0.1"]},
 {"metric":{"namespace":"sample-apps","service":"storefront","peer":"checkout-gateway"},"value":[1,"0.3"]}]}`

const envelope = `{"status":"success","data":` + vector + `}`

var wantEdges = []Edge{{From: "checkout-gateway", To: "orders-api"}, {From: "storefront", To: "checkout-gateway"}}

func TestParseCallGraph(t *testing.T) {
	for _, raw := range []string{vector, envelope} {
		g, ok := ParseCallGraph(raw)
		if !ok || !reflect.DeepEqual(g["sample-apps"], wantEdges) {
			t.Errorf("%s: %v %v", raw, g, ok)
		}
	}
	if g, ok := ParseCallGraph(`{"resultType":"vector","result":[],"note":"no metrics matched"}`); !ok || g == nil || len(g) != 0 {
		t.Error("an empty vector with a note is an empty graph, not a failure")
	}
	g, _ := ParseCallGraph(`{"resultType":"vector","result":[{"metric":{"namespace":"n","service":"a","peer":"a"}},{"metric":{"namespace":"n","service":"a"}},{"metric":{"service":"a","peer":"b"}},{}]}`)
	if len(g) != 0 {
		t.Errorf("self-calls and incomplete series are skipped: %v", g)
	}
	for _, bad := range []string{"Error: prometheus down", `{"status":"success","data":{"resultType":"matrix","result":[]}}`, `{"status":"error"}`, "null", "[]", ""} {
		if _, ok := ParseCallGraph(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

func TestCallGraphQueryNamesTheContract(t *testing.T) {
	for _, s := range []string{"http_client_requests_total", "by (namespace, service, peer)"} {
		if !strings.Contains(CallGraphQuery, s) {
			t.Errorf("query lacks %s", s)
		}
	}
	if CallGraphQuery != "sum by (namespace, service, peer) (rate(http_client_requests_total[1h])) > 0" {
		t.Error("query text drifted from TS")
	}
}

const t1 = int64(1791885600000)

func open(over func(*incidents.OpenIncident)) incidents.OpenIncident {
	o := incidents.OpenIncident{ThreadTs: "100.1", Channel: "C1", Alertname: "SampleAppHighLatency", Namespace: "sample-apps", Subjects: []string{"orders-api"}, StartedAt: t1}
	if over != nil {
		over(&o)
	}
	return o
}

func alertAt(subjects []string, at int64, ns string) AlertRef {
	return AlertRef{Namespace: ns, Subjects: subjects, StartsAt: at}
}

func TestRelatedIncident(t *testing.T) {
	g, _ := ParseCallGraph(vector)
	in := func(o ...incidents.OpenIncident) []incidents.OpenIncident { return o }
	if r := RelatedIncident(alertAt([]string{"orders-api"}, t1+5*minute, "sample-apps"), in(open(nil)), g); r == nil || !r.Via.SameService {
		t.Errorf("same service: %+v", r)
	}
	if r := RelatedIncident(alertAt([]string{"checkout-gateway"}, t1+5*minute, "sample-apps"), in(open(nil)), g); r == nil || r.Via.Edge != (Edge{"checkout-gateway", "orders-api"}) {
		t.Errorf("caller: %+v", r)
	}
	callee := open(func(o *incidents.OpenIncident) { o.Subjects = []string{"checkout-gateway"} })
	if r := RelatedIncident(alertAt([]string{"orders-api"}, t1+5*minute, "sample-apps"), in(callee), g); r == nil || r.Via.Edge != (Edge{"checkout-gateway", "orders-api"}) {
		t.Errorf("callee: %+v", r)
	}
	none := []struct {
		name string
		a    AlertRef
		o    incidents.OpenIncident
	}{
		{"two hops", alertAt([]string{"storefront"}, t1+5*minute, "sample-apps"), open(nil)},
		{"other namespace", alertAt([]string{"orders-api"}, t1+5*minute, "other"), open(nil)},
		{"over 30 min", alertAt([]string{"orders-api"}, t1+31*minute, "sample-apps"), open(nil)},
		{"parent started later", alertAt([]string{"orders-api"}, t1-minute, "sample-apps"), open(nil)},
		{"resolved", alertAt([]string{"orders-api"}, t1+5*minute, "sample-apps"), open(func(o *incidents.OpenIncident) { o.Resolved = true })},
		{"no subjects", alertAt(nil, t1+5*minute, "sample-apps"), open(nil)},
	}
	for _, c := range none {
		if r := RelatedIncident(c.a, in(c.o), g); r != nil {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	if r := RelatedIncident(alertAt([]string{"orders-api"}, t1+30*minute, "sample-apps"), in(open(nil)), g); r == nil {
		t.Error("exactly 30 min is inside")
	}
	old := open(func(o *incidents.OpenIncident) { o.ThreadTs, o.StartedAt = "old", t1-10*minute })
	nw := open(func(o *incidents.OpenIncident) { o.ThreadTs = "new" })
	if r := RelatedIncident(alertAt([]string{"orders-api"}, t1+5*minute, "sample-apps"), in(old, nw), g); r.Incident.ThreadTs != "new" {
		t.Errorf("the latest parent wins: %+v", r)
	}
	// equal start: the first listed wins (stable sort, as JS)
	a, b := open(func(o *incidents.OpenIncident) { o.ThreadTs = "a" }), open(func(o *incidents.OpenIncident) { o.ThreadTs = "b" })
	if r := RelatedIncident(alertAt([]string{"orders-api"}, t1+5*minute, "sample-apps"), in(a, b), g); r.Incident.ThreadTs != "a" {
		t.Errorf("stable: %+v", r)
	}
}

func TestDescribeVia(t *testing.T) {
	if DescribeVia(Via{SameService: true}) != "same service" || DescribeVia(Via{Edge: Edge{"a", "b"}}) != "a → b" {
		t.Error("describeVia")
	}
}

type fakeTools struct {
	calls atomic.Int32
	fail  bool
	block bool
	seen  []string
	out   string
}

func (f *fakeTools) Connect(context.Context) error { return nil }
func (f *fakeTools) Close() error                  { return nil }
func (f *fakeTools) Ping(context.Context) error    { return nil }
func (f *fakeTools) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	return nil, nil
}
func (f *fakeTools) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	f.calls.Add(1)
	f.seen = append(f.seen, name+" "+args["query"].(string))
	if f.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if f.fail {
		return "", errors.New("down")
	}
	if f.out != "" {
		return f.out, nil
	}
	return vector, nil
}

func TestServiceGraphCachesGoodAndNeverFailures(t *testing.T) {
	now := time.Unix(0, 0)
	f := &fakeTools{fail: true}
	g := NewGraphs(f, cluster.Registry{})
	g.Now = func() time.Time { return now }
	if _, ok := g.ServiceGraph(context.Background(), ""); ok {
		t.Fatal("a failure fails open")
	}
	f.fail = false
	if _, ok := g.ServiceGraph(context.Background(), ""); !ok {
		t.Fatal("recovered")
	}
	now = now.Add(4 * time.Minute)
	g.ServiceGraph(context.Background(), "")
	if f.calls.Load() != 2 {
		t.Errorf("cached inside 5 min: %d calls", f.calls.Load())
	}
	now = now.Add(2 * time.Minute)
	g.ServiceGraph(context.Background(), "")
	if f.calls.Load() != 3 {
		t.Errorf("expired after 5 min: %d calls", f.calls.Load())
	}
}

func TestServiceGraphCachesPerClusterAndScopesTheQuery(t *testing.T) {
	f := &fakeTools{}
	g := NewGraphs(f, cluster.Registry{Strict: true, Names: []string{"dev", "stg"}, Local: "dev"})
	g.ServiceGraph(context.Background(), "dev")
	g.ServiceGraph(context.Background(), "stg")
	g.ServiceGraph(context.Background(), "dev")
	if f.calls.Load() != 2 {
		t.Errorf("two clusters, two keys: %d", f.calls.Load())
	}
}

// bindProbe records the cluster the ctx carries when the call reaches the router.
type bindProbe struct {
	fakeTools
	bound []string
}

func (b *bindProbe) CallTool(ctx context.Context, n string, a map[string]any) (string, error) {
	c, _, _ := cluster.Current(ctx)
	b.bound = append(b.bound, c)
	return b.fakeTools.CallTool(ctx, n, a)
}

func TestForAlertBindsClusterAndSkipsUnlabelled(t *testing.T) {
	reg := cluster.Registry{Strict: true, Names: []string{"dev", "stg"}, Local: "dev"}
	p := &bindProbe{}
	g := NewGraphs(p, reg)
	if _, ok := g.ForAlert(context.Background(), map[string]string{"cluster": "stg"}); !ok || !reflect.DeepEqual(p.bound, []string{"stg"}) {
		t.Fatalf("labelled alert binds its own cluster: %v", p.bound)
	}
	for _, labels := range []map[string]string{{}, {"cluster": "nowhere"}} {
		if _, ok := g.ForAlert(context.Background(), labels); ok {
			t.Errorf("%v gets no graph", labels)
		}
	}
	if p.calls.Load() != 1 {
		t.Errorf("an unlabelled alert sends no query: %d calls", p.calls.Load())
	}
	// single-cluster mode: nothing to bind, plain call, key ""
	p2 := &bindProbe{}
	g2 := NewGraphs(p2, cluster.Registry{})
	if _, ok := g2.ForAlert(context.Background(), map[string]string{"cluster": "dev"}); !ok || p2.bound[0] != "" {
		t.Errorf("single-cluster mode: %v", p2.bound)
	}
}

func TestServiceGraphTimesOutAndFailsOpen(t *testing.T) {
	f := &fakeTools{block: true}
	g := NewGraphs(f, cluster.Registry{})
	g.Timeout = 20 * time.Millisecond
	if _, ok := g.ServiceGraph(context.Background(), ""); ok {
		t.Error("a hung query fails open")
	}
	f2 := &fakeTools{out: "Error: prometheus down"}
	if _, ok := NewGraphs(f2, cluster.Registry{}).ServiceGraph(context.Background(), ""); ok {
		t.Error("not a vector fails open")
	}
}
