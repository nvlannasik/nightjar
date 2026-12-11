package intake

import (
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var errorRate = map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}

func serviceAlert(extra map[string]string) []correlation.AlertItem {
	l := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps", "service": "checkout-gateway"}
	for k, v := range extra {
		l[k] = v
	}
	return firing(l)
}

func parent() alerts.InFlightEntry {
	return alerts.InFlightEntry{Key: "SampleAppHighLatency\x00sample-apps", Channel: "C1", Namespace: "sample-apps", Subjects: []string{"orders-api"},
		StartedAt: NOW.Add(-5 * time.Minute).UnixMilli(), Alertname: "SampleAppHighLatency"}
}

func ccx(labels map[string]string, f []correlation.AlertItem) channelCtx {
	sev := "warning"
	return channelCtx{"C2", labels, f, labels["alertname"], "issue text body", &sev}
}

func TestRelatedAlertMergesIntoTheOpenIncident(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", parent())
	ok, err := r.correlate(ctx, ccx(errorRate, serviceAlert(nil)))
	r.Wait()
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	posts := w.poster.Of(slackx.MethodPost)
	if len(posts) != 1 || posts[0].ThreadTS != "100.1" || !strings.Contains(posts[0].Text, "(checkout-gateway → orders-api) · grouped into this incident") {
		t.Fatalf("posts = %+v", posts)
	}
	st := w.store.storedRows()
	if len(st) != 1 || !st[0].Child || st[0].ThreadTs != "100.1" || !strings.HasPrefix(st[0].RCA, "Merged into the incident in this thread") ||
		st[0].AlertStartedAt == nil || !st[0].AlertStartedAt.Equal(NOW) || strings.Join(st[0].Subjects, ",") != "checkout-gateway" {
		t.Fatalf("child = %+v", st)
	}
	if len(w.fu.questions) != 1 || w.fu.threads[0] != "100.1" || !strings.Contains(w.fu.questions[0], "issue text body") {
		t.Fatalf("follow-up = %+v", w.fu)
	}
	if open := w.open(); len(open) != 0 { // what it is tracked as: TestDrainCutsTheFollowUpTurn
		t.Fatalf("still tracked: %+v", open)
	}
}

func TestCorrelationFailsOpen(t *testing.T) {
	cases := map[string]func(*world, *Router) (map[string]string, []correlation.AlertItem){
		"graph unavailable": func(w *world, _ *Router) (map[string]string, []correlation.AlertItem) {
			w.tools.vector = "not json"
			return errorRate, serviceAlert(nil)
		},
		"another namespace": func(*world, *Router) (map[string]string, []correlation.AlertItem) {
			return map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "other-ns"}, serviceAlert(map[string]string{"namespace": "other-ns"})
		},
		"its own open incident (a re-sent group)": func(_ *world, r *Router) (map[string]string, []correlation.AlertItem) {
			e := parent()
			e.Alertname, e.Subjects = "SampleAppHighErrorRate", []string{"checkout-gateway"}
			r.Unstored().Set("100.1", e)
			return errorRate, serviceAlert(nil)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			r := w.router()
			r.Unstored().Set("100.1", parent())
			labels, f := setup(w, r)
			if ok, err := r.correlate(ctx, ccx(labels, f)); ok || err != nil {
				t.Fatal(ok, err)
			}
			if len(w.poster.Calls()) != 0 || len(w.store.storedRows()) != 0 {
				t.Fatal("nothing posted, no child row")
			}
		})
	}
}

func TestNoServiceSubjectSkipsWithoutCallingMCP(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", parent())
	f := firing(map[string]string{"alertname": "SomeAlert", "namespace": "sample-apps", "pod": "foo-abc123"})
	if ok, _ := r.correlate(ctx, ccx(map[string]string{"alertname": "SomeAlert", "namespace": "sample-apps"}, f)); ok {
		t.Fatal("merged")
	}
	if len(w.tools.calls) != 0 {
		t.Fatalf("MCP called: %v", w.tools.calls)
	}
}

func TestFailedPostIntoTheParentTakesTheNormalPathAndSkipsTheStore(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", parent())
	w.poster.FailNext(slackx.MethodPost, "channel_not_found", 1)
	if ok, err := r.correlate(ctx, ccx(errorRate, serviceAlert(nil))); ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(w.store.storedRows()) != 0 || len(w.fu.questions) != 0 {
		t.Fatal("no child row and no follow-up for a merge that did not happen")
	}
}

func TestStoredCandidateIsMergedIntoToo(t *testing.T) {
	w := newWorld(t)
	w.store.relatable = []incidents.OpenIncident{{ThreadTs: "200.1", Channel: "C9", Alertname: "SampleAppHighLatency", Namespace: "sample-apps",
		Subjects: []string{"orders-api"}, StartedAt: NOW.Add(-5 * time.Minute).UnixMilli()}}
	r := w.router()
	ok, _ := r.correlate(ctx, ccx(errorRate, serviceAlert(nil)))
	r.Wait()
	posts := w.poster.Of(slackx.MethodPost)
	if !ok || len(posts) != 1 || posts[0].ThreadTS != "200.1" || posts[0].Channel != "C9" {
		t.Fatalf("ok=%v posts=%+v", ok, posts)
	}
}

func TestInFlightOnAnotherReplicaIsACandidateOnlyInItsNamespace(t *testing.T) {
	w := newWorld(t)
	other := w.router()
	other.InFlight.Publish(ctx, "100.1", parent())
	r := w.router()
	if ok, _ := r.correlate(ctx, ccx(errorRate, serviceAlert(nil))); !ok {
		t.Fatal("a running investigation on another replica must be merged into")
	}
	r.Wait()
	w2 := newWorld(t)
	e := parent()
	e.Namespace = "other"
	w2.router().InFlight.Publish(ctx, "100.1", e)
	if ok, _ := w2.router().correlate(ctx, ccx(errorRate, serviceAlert(nil))); ok {
		t.Fatal("another namespace is not a candidate")
	}
}

// Task 5 carry: in-flight candidates are filtered to the alert's own cluster before RelatedIncident.
func TestInFlightOfAnotherClusterIsNeverACandidate(t *testing.T) {
	for _, tc := range []struct {
		entry, alert string
		merges       bool
	}{
		{"dev", "stg", false}, {"stg", "stg", true}, {"", "stg", false}, {"stg", "", false}, {"", "", true},
	} {
		w := newWorld(t)
		r := w.router()
		e := parent()
		e.Cluster = tc.entry
		r.Unstored().Set("100.1", e)
		labels := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}
		if tc.alert != "" {
			labels["cluster"] = tc.alert
		}
		ok, _ := r.correlate(ctx, ccx(labels, serviceAlert(map[string]string{"cluster": tc.alert})))
		r.Wait()
		if ok != tc.merges {
			t.Fatalf("entry %q alert %q: merged = %v", tc.entry, tc.alert, ok)
		}
	}
}

// 3a wiring: the call-graph query runs under the alert's own cluster, and an unlabelled alert in
// strict mode gets no graph and sends no query at all (the unscoped one is the combined graph).
func TestServiceGraphRunsUnderTheAlertsCluster(t *testing.T) {
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	w := newWorld(t, withReg(reg))
	r := w.router()
	e := parent()
	e.Cluster = "stg"
	r.Unstored().Set("100.1", e)
	labels := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps", "cluster": "stg"}
	if ok, _ := r.correlate(ctx, ccx(labels, serviceAlert(map[string]string{"cluster": "stg"}))); !ok {
		t.Fatal("stg alert, stg parent: merges")
	}
	r.Wait()
	q := w.tools.named("prometheus_query")
	if len(q) != 1 || q[0].Cluster != "stg" {
		t.Fatalf("graph queries = %+v", q)
	}
}

func TestServiceGraphForAnUnlabelledAlertSendsNoQuery(t *testing.T) {
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	w := newWorld(t, withReg(reg))
	r := w.router()
	r.Unstored().Set("100.1", parent())
	if ok, _ := r.correlate(ctx, ccx(errorRate, serviceAlert(nil))); ok {
		t.Fatal("an unlabelled alert gets no graph")
	}
	if n := len(w.tools.named("prometheus_query")); n != 0 {
		t.Fatalf("%d graph queries: not even the unscoped cross-cluster one", n)
	}
}

// A merged alert posts only into the parent's thread: nothing top-level, nothing investigated.
func TestHandleAlertReturnsBeforeTheTopLevelPostWhenMerged(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", parent())
	r.HandleAlert(ctx, Payload{CommonLabels: errorRate, Alerts: serviceAlert(nil)})
	r.Wait()
	for _, p := range w.poster.Of(slackx.MethodPost) {
		if p.ThreadTS == "" {
			t.Fatalf("a top-level post: %q", p.Text)
		}
	}
	if len(w.invs[0].all()) != 0 || len(w.store.storedRows()) != 1 {
		t.Fatal("not investigated; exactly the child row stored")
	}
}

func certAlert(name, ns string) map[string]string {
	return map[string]string{"alertname": name, "namespace": ns, "issuer_kind": "ClusterIssuer", "cluster": "dev"}
}

func TestCertManagerStormJoinsAndAsksOneFollowUp(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", alerts.InFlightEntry{Key: "k", Channel: "C-ALERTS", Namespace: "headlamp", Alertname: "CertificateRenewalOverdue",
		Cluster: "dev", StartedAt: NOW.Add(-2 * time.Minute).UnixMilli(), Keys: []string{"cert-manager"}})
	for _, l := range []map[string]string{certAlert("CertificateExpiringSoon", "devops-tools"), certAlert("CertificateNotReady", "sample-apps")} {
		if ok, _ := r.correlateSubject(ctx, ccx(l, firing(l))); !ok {
			t.Fatal("not merged")
		}
	}
	r.Wait()
	if len(w.fu.questions) != 1 {
		t.Fatalf("one follow-up per parent per 30 min, got %d", len(w.fu.questions))
	}
	posts := w.poster.Of(slackx.MethodPost)
	if strings.Contains(posts[1].Text, "\n\n") || len(w.store.storedRows()) != 2 {
		t.Fatalf("the second merge is one line; two child rows: %q", posts[1].Text)
	}
	w.now = w.now.Add(31 * time.Minute)
	l := certAlert("CertificateIssuing", "x")
	r.correlateSubject(ctx, ccx(l, firing(l)))
	r.Wait()
	if len(w.fu.questions) != 2 {
		t.Fatal("a new follow-up after 30 min")
	}
}

func nodeIncident() []incidents.OpenLabels {
	return []incidents.OpenLabels{{ThreadTs: "200.1", Channel: "C-ALERTS", Alertname: "KubernetesNodeMemoryPressure",
		GroupLabels: map[string]string{"alertname": "KubernetesNodeMemoryPressure", "node": "master3-vm", "cluster": "dev"}, StartedAt: NOW.Add(-time.Hour).UnixMilli()}}
}

func TestEvictedPodJoinsItsNodesIncident(t *testing.T) {
	w := newWorld(t)
	w.store.withLabels = nodeIncident()
	w.tools.pods = `[{"name":"speaker-rpjrn","namespace":"metallb-system","status":"Failed","ready":false,"restarts":0,"node":"master3-vm"}]`
	l := map[string]string{"alertname": "KubernetesPodNotHealthy", "namespace": "metallb-system", "pod": "speaker-rpjrn", "cluster": "dev"}
	r := w.router()
	ok, _ := r.correlateSubject(ctx, ccx(l, firing(l)))
	r.Wait()
	posts := w.poster.Of(slackx.MethodPost)
	if !ok || len(posts) != 1 || posts[0].ThreadTS != "200.1" || !strings.Contains(posts[0].Text, "its pod runs on `master3-vm`, which has this KubernetesNodeMemoryPressure incident open") {
		t.Fatalf("ok=%v posts=%+v", ok, posts)
	}
	if c := w.tools.named("k8s_list_pods"); len(c) != 1 || c[0].Args["namespace"] != "metallb-system" {
		t.Fatalf("one pod listing: %+v", c)
	}
}

func TestPodOnAnotherNodeOrNoNodeIncidentTakesTheNormalPath(t *testing.T) {
	l := map[string]string{"alertname": "KubernetesPodNotHealthy", "namespace": "metallb-system", "pod": "speaker-x", "cluster": "dev"}
	w := newWorld(t)
	w.store.withLabels = nodeIncident()
	w.tools.pods = `[{"name":"speaker-x","namespace":"metallb-system","node":"worker1-raspi"}]`
	if ok, _ := w.router().correlateSubject(ctx, ccx(l, firing(l))); ok || len(w.poster.Calls()) != 0 {
		t.Fatal("another node")
	}
	w2 := newWorld(t)
	w2.store.withLabels = []incidents.OpenLabels{{ThreadTs: "300.1", Channel: "C", Alertname: "CertificateNotReady", Namespace: "headlamp",
		GroupLabels: map[string]string{"alertname": "CertificateNotReady", "namespace": "headlamp", "issuer_kind": "ClusterIssuer"}, StartedAt: NOW.Add(-time.Minute).UnixMilli()}}
	if ok, _ := w2.router().correlateSubject(ctx, ccx(l, firing(l))); ok || len(w2.tools.named("k8s_list_pods")) != 0 {
		t.Fatal("no node incident open: no pod listing")
	}
}

func TestOtherClustersStormIsNeverACandidate(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", alerts.InFlightEntry{Key: "k", Channel: "C-ALERTS", Namespace: "headlamp", Alertname: "CertificateRenewalOverdue",
		Cluster: "stg", StartedAt: NOW.Add(-time.Minute).UnixMilli(), Keys: []string{"cert-manager"}})
	l := certAlert("CertificateExpiringSoon", "devops-tools")
	if ok, _ := r.correlateSubject(ctx, ccx(l, firing(l))); ok {
		t.Fatal("merged across clusters")
	}
}

// TS records the 30-min follow-up slot only once the merge is posted: a refused post asked no question,
// so the next related alert still asks one.
func TestARefusedMergePostDoesNotBurnTheFollowUpSlot(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("100.1", alerts.InFlightEntry{Key: "k", Channel: "C-ALERTS", Namespace: "headlamp", Alertname: "CertificateRenewalOverdue",
		Cluster: "dev", StartedAt: NOW.Add(-2 * time.Minute).UnixMilli(), Keys: []string{"cert-manager"}})
	w.poster.FailNext(slackx.MethodPost, "channel_not_found", 1)
	l := certAlert("CertificateExpiringSoon", "devops-tools")
	if ok, _ := r.correlateSubject(ctx, ccx(l, firing(l))); ok {
		t.Fatal("a refused post is not a merge")
	}
	l = certAlert("CertificateNotReady", "sample-apps")
	if ok, _ := r.correlateSubject(ctx, ccx(l, firing(l))); !ok {
		t.Fatal("not merged")
	}
	r.Wait()
	posts := w.poster.Of(slackx.MethodPost)
	if len(w.fu.questions) != 1 || !strings.Contains(posts[len(posts)-1].Text, "\n\n") {
		t.Fatalf("follow-ups %d, last post %q: the slot the refused post never used is still free", len(w.fu.questions), posts[len(posts)-1].Text)
	}
}
