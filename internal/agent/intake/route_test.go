package intake

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var crash = map[string]string{"alertname": "KubernetesPodCrashLooping", "namespace": "kube-system", "cluster": "dev"}

func TestNewGroupPostsThreadRegistersAndInvestigates(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	posts := w.poster.Of(slackx.MethodPost)
	if len(posts) != 2 || posts[0].ThreadTS != "" || posts[1].ThreadTS != posts[0].TS || posts[1].Text != ":pepe-hacker: Auto-investigating..." {
		t.Fatalf("posts = %+v", posts)
	}
	jobs := w.invs[0].all()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	j := jobs[0]
	if j.ThreadTs != posts[0].TS || j.NoticeTs != posts[1].TS || j.Channel != "C-ALERTS" || j.IssueText != posts[0].Text || j.CutAt != 0 {
		t.Fatalf("job = %+v", j)
	}
	if j.Running.Key != IncidentKey(crash) || j.Running.Cluster != "dev" || j.Running.Alertname != crash["alertname"] || j.Running.StartedAt != NOW.UnixMilli() {
		t.Fatalf("running = %+v", j.Running)
	}
	if j.ChangeScope.AlertAt != "2026-10-13T10:10:00.000Z" || j.ChangeScope.Subjects == nil || j.ChangeScope.ServiceSubjects == nil {
		t.Fatalf("change scope = %+v", j.ChangeScope)
	}
	if _, _, ok := r.Unstored().Find(IncidentKey(crash)); !ok {
		t.Fatal("not registered in Unstored")
	}
	if _, ok := mustGet(t, w, "inflight:"+j.ThreadTs); !ok {
		t.Fatal("not mirrored to inflight:")
	}
}

func mustGet(t *testing.T, w *world, key string) (string, bool) {
	t.Helper()
	v, ok, err := w.cache.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

func TestPostFailureReleasesTheClaim(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	w.poster.FailNext(slackx.MethodPost, "channel_not_found", 1)
	r.HandleAlert(ctx, payload(crash, "firing"))
	if len(w.invs[0].all()) != 0 {
		t.Fatal("investigated without a thread")
	}
	// Alertmanager's next repeat must not be suppressed for 12 h.
	r.HandleAlert(ctx, payload(crash, "firing"))
	if len(w.invs[0].all()) != 1 {
		t.Fatal("the repeat after a failed post must be investigated")
	}
}

func TestStillFiringIsOneLinePerClaim(t *testing.T) {
	w := newWorld(t)
	w.store.open = &incidents.GroupIncident{ID: 107, Channel: "C1", ThreadTs: "107.1", At: w.now.Add(-13 * time.Hour)}
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	r.HandleAlert(ctx, payload(crash, "firing")) // the repeat inside the claim
	r.HandleAlert(ctx, payload(crash, "firing"))
	got := w.poster.Of(slackx.MethodPost)
	if len(got) != 1 || got[0].ThreadTS != "107.1" || !strings.HasPrefix(got[0].Text, "⏳ *Still firing* — KubernetesPodCrashLooping, 13 h since") {
		t.Fatalf("posts = %+v", got)
	}
	if len(w.invs[0].all()) != 0 || len(w.store.askedOpen) != 1 || len(w.store.askedOpen[0]) != len(crash) {
		t.Fatalf("investigated=%d asked=%v: matched on the whole group, once", len(w.invs[0].all()), w.store.askedOpen)
	}
}

func TestFlapReopensInItsThread(t *testing.T) {
	w := newWorld(t)
	w.store.recent = &incidents.GroupIncident{ID: 42, Channel: "C1", ThreadTs: "111.1", At: w.now.Add(-7 * time.Minute)}
	w.router().HandleAlert(ctx, payload(crash, "firing"))
	got := w.poster.Of(slackx.MethodPost)
	if len(got) != 1 || got[0].ThreadTS != "111.1" || !strings.Contains(got[0].Text, "Fired again* — KubernetesPodCrashLooping, 7 min after it resolved") {
		t.Fatalf("posts = %+v", got)
	}
	if len(w.store.reopened) != 1 || w.store.reopened[0] != 42 || len(w.invs[0].all()) != 0 {
		t.Fatal("reopened once, not investigated")
	}
}

func TestReopenRaceTakesTheNormalPath(t *testing.T) {
	w := newWorld(t)
	w.store.recent = &incidents.GroupIncident{ID: 42, Channel: "C1", ThreadTs: "111.1", At: w.now}
	w.store.reopenNone = true // another replica reopened it first
	w.router().HandleAlert(ctx, payload(crash, "firing"))
	if len(w.invs[0].all()) != 1 {
		t.Fatal("never a lost alert")
	}
	for _, p := range w.poster.Of(slackx.MethodPost) {
		if p.ThreadTS == "111.1" {
			t.Fatal("no message into the flapped thread")
		}
	}
}

// The order is TS's: a running investigation beats the open incident, which beats a flap.
func TestRoutingOrder(t *testing.T) {
	w := newWorld(t)
	w.store.open = &incidents.GroupIncident{ID: 1, Channel: "C1", ThreadTs: "open.1", At: w.now}
	w.store.recent = &incidents.GroupIncident{ID: 2, Channel: "C1", ThreadTs: "flap.1", At: w.now}
	r := w.router()
	r.Unstored().Set("run.1", alerts.InFlightEntry{Key: IncidentKey(crash), Channel: "C9"})
	r.HandleAlert(ctx, payload(crash, "firing"))
	if got := w.poster.Of(slackx.MethodPost); len(got) != 1 || got[0].ThreadTS != "run.1" || got[0].Channel != "C9" {
		t.Fatalf("running first: %+v", got)
	}
	w.poster.Reset()
	r.Unstored().Delete("run.1")
	w.router().HandleAlert(ctx, payload(map[string]string{"alertname": "Other"}, "firing"))
	if got := w.poster.Of(slackx.MethodPost); len(got) != 1 || got[0].ThreadTS != "open.1" {
		t.Fatalf("open incident before the flap: %+v", got)
	}
}

func TestJoinRunningOnAnotherReplicaThroughValkey(t *testing.T) {
	w := newWorld(t)
	a, b := w.router(), w.router()
	a.HandleAlert(ctx, payload(crash, "firing"))
	w.poster.Reset()
	// Alertmanager's re-send of the group (a fresh claim: the first was released by a resolve).
	b.Dedup.Clear(ctx, crash)
	b.HandleAlert(ctx, payload(crash, "firing"))
	got := w.poster.Of(slackx.MethodPost)
	if len(got) != 1 || got[0].ThreadTS != w.invs[0].all()[0].ThreadTs || !strings.HasPrefix(got[0].Text, "🔁 *Fired again while this investigation is still running*") {
		t.Fatalf("posts = %+v", got)
	}
	if len(w.invs[1].all()) != 0 {
		t.Fatal("the second replica must not investigate")
	}
}

func TestNothingRunningOrOnlyAnotherClusterTakesTheNormalPath(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Unstored().Set("333.3", alerts.InFlightEntry{Key: IncidentKey(map[string]string{"alertname": crash["alertname"], "namespace": "kube-system", "cluster": "stg"}), Channel: "C1"})
	r.HandleAlert(ctx, payload(crash, "firing"))
	if len(w.invs[0].all()) != 1 {
		t.Fatal("a stg entry is not this group's")
	}
}

func TestNoChannelSkipsEverything(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Channel = ""
	r.HandleAlert(ctx, payload(crash, "firing"))
	if len(w.poster.Calls()) != 0 || len(w.invs[0].all()) != 0 {
		t.Fatal("no channel, nothing")
	}
}

// 3a wiring: the cluster the investigation binds is the alert's own label; an unlabelled alert
// carries none (Kubernetes is off for it and its confidence capped to Low, guards and cluster tests).
func TestJobCarriesTheAlertsCluster(t *testing.T) {
	reg := cluster.Registry{Local: "dev", Strict: true, Names: []string{"dev", "stg"}}
	for label, want := range map[string]string{"stg": "stg", "": "", "mars": "mars"} {
		w := newWorld(t, withReg(reg))
		labels := map[string]string{"alertname": "A", "namespace": "n"}
		if label != "" {
			labels["cluster"] = label
		}
		w.router().HandleAlert(ctx, payload(labels, "firing"))
		j := w.invs[0].all()[0]
		if j.Running.Cluster != want || j.Labels["cluster"] != want {
			t.Fatalf("label %q: job cluster = %q / %q", label, j.Running.Cluster, j.Labels["cluster"])
		}
		if c, applies := cluster.AlertCluster(j.Labels, reg); applies && (c == "") != (label == "" || label == "mars") {
			t.Fatalf("label %q resolves to cluster %q", label, c)
		}
	}
}

func TestDelegationHintAndSubjectsReachTheJob(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.DelegationHint = func(s *correlation.Subjects) string {
		if s == nil || len(s.Values) < 2 {
			return ""
		}
		return "\n[hint " + strings.Join(s.Values, ",") + "]"
	}
	l := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}
	p := Payload{CommonLabels: l, Alerts: append(firing(map[string]string{"alertname": l["alertname"], "namespace": "sample-apps", "service": "orders-api"}, "o-1"),
		firing(map[string]string{"alertname": l["alertname"], "namespace": "sample-apps", "service": "checkout-gateway"}, "c-1")...)}
	r.HandleAlert(ctx, p)
	j := w.invs[0].all()[0]
	if j.Delegation != "\n[hint checkout-gateway,orders-api]" {
		t.Fatalf("delegation = %q", j.Delegation)
	}
	if strings.Join(j.ChangeScope.ServiceSubjects, ",") != "checkout-gateway,orders-api" || strings.Join(j.ChangeScope.Subjects, ",") != "checkout-gateway,orders-api,o-1,c-1" {
		t.Fatalf("scope = %+v", j.ChangeScope)
	}
	b, _ := json.Marshal(j.Running)
	if !strings.Contains(string(b), `"subjects":["checkout-gateway","orders-api"]`) {
		t.Fatalf("running = %s", b)
	}
}
