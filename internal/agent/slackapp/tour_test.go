package slackapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// The tour's tables are posted from the inventory the tool returned, before the model's prose. A Slack
// refusal of the blocks costs the tables, never the facts: the same message goes again as plain mrkdwn.
const tourInv = `{"scanned":{"namespaces":1,"complete":true},"namespaces":[{"name":"sample-apps","system":false,"workloads":["Deployment storefront — unmanaged"],"hosts":[]}]}`

const flowModelJSON = `{
 "snapshot":{"at":"2026-10-16T10:00:00.000Z","appliedRevision":"main@sha1:aca660bb","repoRevision":"aca660bb"},
 "nodes":[
  {"id":"wl/sample-apps/checkout-gateway","kind":"workload","namespace":"sample-apps","name":"checkout-gateway","workloadKind":"Deployment"},
  {"id":"wl/sample-apps/orders-api","kind":"workload","namespace":"sample-apps","name":"orders-api","workloadKind":"Deployment"},
  {"id":"svc/postgresql/postgresql","kind":"service","namespace":"postgresql","name":"postgresql"},
  {"id":"svc/monitoring/jaeger","kind":"service","namespace":"monitoring","name":"jaeger"}],
 "edges":[
  {"from":"wl/sample-apps/checkout-gateway","to":"wl/sample-apps/orders-api","kind":"calls","certainty":"observed","evidence":[{"type":"metric","query":"q"}]},
  {"from":"wl/sample-apps/orders-api","to":"svc/postgresql/postgresql","kind":"depends","certainty":"configured","role":"app","evidence":[{"type":"env","workload":"orders-api","via":"DB_HOST"}]},
  {"from":"wl/sample-apps/orders-api","to":"svc/monitoring/jaeger","kind":"depends","certainty":"configured","role":"telemetry","evidence":[{"type":"env","workload":"orders-api","via":"OTEL_EXPORTER_OTLP_ENDPOINT"}]}],
 "external":[],
 "unknowns":[]}`

func flowModel(t *testing.T) *onboarding.ClusterModel {
	t.Helper()
	var m onboarding.ClusterModel
	if err := json.Unmarshal([]byte(flowModelJSON), &m); err != nil {
		t.Fatal(err)
	}
	// ChangeAt marshals as an object but has no decoder: set where orders-api's replicas live by hand.
	m.ChangeAt = onboarding.ChangeAt{{ID: "wl/sample-apps/orders-api", Keys: onboarding.Keys{Replicas: &sqsgitops.GitKey{
		Path: "apps/dev/applications/orders-api/release.yaml", Line: 7, Key: "spec.values.replicaCount", GitValue: "2"}}}}
	return &m
}

func tourRig(t *testing.T, inv string, mut ...func(*Tours)) *rig {
	return newRig(t, func(d *Deps) {
		d.Tours = &Tours{LastInventory: func(context.Context, string) string { return inv }}
		for _, m := range mut {
			m(d.Tours)
		}
	})
}

func TestATourInventoryGoesOutAsTableBlocksWithTheSameFactsAsText(t *testing.T) {
	g := tourRig(t, tourInv)
	if got := g.app.postTourTables(ctx, "C1", "1.1"); got != tourInv {
		t.Fatalf("returned %q: the inventory the tables were built from, which the reply is stripped against", got)
	}
	posts := g.slack.Of(slackx.MethodPost)
	if len(posts) != 1 || !strings.Contains(posts[0].Blocks, `"type":"table"`) || !strings.Contains(posts[0].Text, "storefront") || posts[0].ThreadTS != "1.1" {
		t.Fatalf("posts %+v", posts)
	}
}

func TestRefusedTourBlocksArePostedAsTextAndNoInventoryPostsNothing(t *testing.T) {
	g := tourRig(t, tourInv)
	g.slack.FailNext(slackx.MethodPost, "invalid_blocks", 1)
	if got := g.app.postTourTables(ctx, "C1", "1.1"); got != tourInv {
		t.Errorf("returned %q", got)
	}
	posts := g.slack.Of(slackx.MethodPost)
	if len(posts) != 2 || posts[1].Blocks != "" || !strings.Contains(posts[1].Text, "storefront") {
		t.Fatalf("posts %+v", posts)
	}
	none := tourRig(t, "")
	if none.app.postTourTables(ctx, "C1", "1.1") != "" || len(none.slack.Calls()) != 0 {
		t.Error("no inventory in the thread posts nothing")
	}
	// Neither form reached Slack: the model's reply stays whole, it is the only copy of the facts.
	dead := tourRig(t, tourInv)
	dead.slack.FailNext(slackx.MethodPost, "channel_not_found", -1)
	if dead.app.postTourTables(ctx, "C1", "1.1") != "" {
		t.Error("claimed the tables were posted")
	}
}

func TestPostFlowTablesIsTwoMessagesAndARefusedOneRePostsAsText(t *testing.T) {
	g := newRig(t)
	g.slack.FailNext(slackx.MethodPost, "invalid_blocks", 1)
	g.app.postFlowTables(ctx, "C1", "1.1", flowModel(t), "sample-apps")
	posts := g.slack.Of(slackx.MethodPost) // flow (refused), flow as text, where to change
	if len(posts) != 3 || posts[1].Blocks != "" || !strings.Contains(posts[1].Text, "*Request flow*") ||
		!strings.Contains(posts[2].Blocks, `"type":"table"`) || !strings.Contains(posts[2].Text, "*Where to change it*") {
		t.Fatalf("posts %+v", posts)
	}
}

func TestATourPrefetchesTheModelAsFramedDataAndAnythingMissingIsTodaysTour(t *testing.T) {
	model := flowModel(t)
	ctxOf := func(ns string, m *onboarding.ClusterModel) *rig {
		return tourRig(t, "", func(tr *Tours) {
			tr.Namespace = func(context.Context, string) string { return ns }
			tr.Model = func(context.Context, string, string) *onboarding.ClusterModel { return m }
		})
	}
	ok := ctxOf("sample-apps", model).app.tourContext(ctx, "t1", "jelasin namespace sample-apps", "")
	if ok.ns != "sample-apps" || !strings.HasPrefix(ok.text, "[CLUSTER MODEL") {
		t.Fatalf("tour %+v", ok)
	}
	// Live 2026-10-17: with the namespace known the model still called the cluster-wide overview, so the
	// scope rides along, outside the data frame, whether or not the model was ready.
	if !strings.Contains(ok.text, "\n[TOUR SCOPE] The user asked about namespace `sample-apps`: call `k8s_cluster_inventory` with namespace `sample-apps`, not the cluster-wide overview.") {
		t.Errorf("no scope line in %q", ok.text)
	}
	if got := ctxOf("", model).app.tourContext(ctx, "t1", "jelasin cluster ini", ""); !got.isTour || got.text != "" {
		t.Errorf("an overview tour: %+v", got)
	}
	noModel := ctxOf("sample-apps", nil).app.tourContext(ctx, "t1", "jelasin namespace sample-apps", "")
	if strings.Contains(noModel.text, "CLUSTER MODEL") || !strings.HasPrefix(noModel.text, "[TOUR SCOPE] The user asked about namespace `sample-apps`") {
		t.Errorf("no model: %q", noModel.text)
	}
	asked := false
	g := tourRig(t, "", func(tr *Tours) { tr.Namespace = func(context.Context, string) string { asked = true; return "x" } })
	if got := g.app.tourContext(ctx, "t1", "why is the pod crashing?", ""); got.isTour || got.text != "" || asked {
		t.Errorf("a non-tour mention paid for the model: %+v, asked %v", got, asked)
	}
}

// The prefetch is bounded: a model build that hangs (a down worker) never holds the tour.
func TestATourModelThatNeverComesIsAbandonedAtTheBound(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	g := tourRig(t, "", func(tr *Tours) {
		tr.Namespace = func(context.Context, string) string { return "sample-apps" }
		tr.Model = func(context.Context, string, string) *onboarding.ClusterModel { <-hang; return nil }
		tr.ModelWait = 50 * time.Millisecond
	})
	start := time.Now()
	got := g.app.tourContext(ctx, "t1", "jelasin namespace sample-apps", "")
	if got.model != nil || strings.Contains(got.text, "CLUSTER MODEL") || !strings.HasPrefix(got.text, "[TOUR SCOPE]") || time.Since(start) > 5*time.Second {
		t.Errorf("tour %+v after %v", got, time.Since(start))
	}
}

// I4: the prefetch runs the build on a goroutine of its own: a build that panics is a tour without the
// model, never the pod's death.
func TestATourModelThatPanicsIsATourWithoutIt(t *testing.T) {
	g := tourRig(t, "", func(tr *Tours) {
		tr.Namespace = func(context.Context, string) string { return "sample-apps" }
		tr.Model = func(context.Context, string, string) *onboarding.ClusterModel { panic("model blew up") }
	})
	got := g.app.tourContext(ctx, "t1", "jelasin namespace sample-apps", "")
	if got.model != nil || !strings.HasPrefix(got.text, "[TOUR SCOPE]") {
		t.Errorf("tour %+v", got)
	}
}

// Live 2026-10-19: "how about the devops-tools namespace?" after a tour carried no tour vocabulary, so
// the follow-up posted no tables at all.
func TestInAThreadThatHadATourAFollowUpNamingANamespaceIsATourToo(t *testing.T) {
	ns := "devops-tools"
	g := tourRig(t, "", func(tr *Tours) {
		tr.Namespace = func(context.Context, string) string { return ns }
		tr.Model = func(context.Context, string, string) *onboarding.ClusterModel { return flowModel(t) }
	})
	g.app.markTourThread("t1")
	if got := g.app.tourContext(ctx, "t1", "how about the devops-tools namespace?", ""); !got.isTour || !strings.Contains(got.text, "[TOUR SCOPE]") || !strings.Contains(got.text, "`devops-tools`") {
		t.Errorf("follow-up %+v", got)
	}
	if got := g.app.tourContext(ctx, "t2", "how about the devops-tools namespace?", ""); got.isTour {
		t.Error("no tour before: an ordinary question")
	}
	ns = ""
	if got := g.app.tourContext(ctx, "t1", "ok thanks", ""); got.isTour {
		t.Error("a follow-up naming no namespace is a reply, not a tour")
	}
	ns = "devops-tools"
	if got := g.app.tourContext(ctx, "t1", "why is devops-tools crashing?", ""); got.isTour {
		t.Error("why is an investigation")
	}
	ns = ""
	g.app.tourContext(ctx, "t3", "jelasin cluster ini", "")
	if !g.app.tourThread("t3") {
		t.Error("a tour marks its thread, overview included")
	}
}

// The conversation post keeps its order: inventory tables, flow tables, then the reply parts with the
// footer on the last part only, and hands back the reply as posted.
func TestAConversationReplyIsTheTablesFirstThenTheReplyWithItsFooterLast(t *testing.T) {
	g := tourRig(t, tourInv, func(tr *Tours) { tr.LastInventory = func(context.Context, string) string { return tourInv } })
	out, err := g.app.postConversation(ctx, mention{channel: "C1", thread: "1.1"}, "the reply", "footer", tour{isTour: true, ns: "sample-apps", model: flowModel(t)})
	if err != nil || out != "the reply" {
		t.Fatalf("out %q err %v", out, err)
	}
	posts := g.slack.Of(slackx.MethodPost)
	if len(posts) != 4 || !strings.Contains(posts[0].Text, "storefront") || !strings.Contains(posts[1].Text, "*Request flow*") || !strings.Contains(posts[2].Text, "*Where to change it*") ||
		posts[3].Text != "the reply\n\n_footer_" {
		t.Fatalf("posts %+v", g.texts())
	}
	g.slack.Reset()
	if _, err := g.app.postConversation(ctx, mention{channel: "C1", thread: "1.1"}, "plain", "", tour{}); err != nil || len(g.slack.Calls()) != 1 || g.texts()[0] != "plain" {
		t.Errorf("no tour, no footer: %v", g.texts())
	}
}
