package intake

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func resolvedItems() []correlation.AlertItem {
	return []correlation.AlertItem{{Status: "resolved", Labels: crash, EndsAt: "2026-11-30T03:00:00Z"}}
}

func TestOrdinaryResolvePostsAtOnceAndReleasesTheClaim(t *testing.T) {
	w := newWorld(t)
	row := w.store.addRow(crash, "111.1")
	row.HasCause = true
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing")) // takes the claim; the open row is the store's
	r.Unregister(ctx, w.invs[0].all()[0].ThreadTs)
	r.HandleAlert(ctx, payload(crash, "resolved"))
	posts := w.poster.Of(slackx.MethodPost)
	last := posts[len(posts)-1]
	if last.ThreadTS != "111.1" || !strings.HasPrefix(last.Text, "✅ *Alert resolved* — KubernetesPodCrashLooping in `kube-system` at `2026-10-13T10:10:00.000Z`. ") ||
		!strings.Contains(last.Text, "react :white_check_mark: on the message") {
		t.Fatalf("resolved post = %+v", last)
	}
	if !strings.Contains(last.Blocks, "rca_confirm") || !strings.Contains(last.Blocks, `"value":"1"`) {
		t.Fatalf("a resolve with a stored root cause carries the two buttons: %q", last.Blocks)
	}
	r.HandleAlert(ctx, payload(crash, "firing"))
	if len(w.invs[0].all()) != 2 {
		t.Fatal("the resolve released the claim: a re-fire is investigated")
	}
}

func TestResolveCardRefusedIsPostedAsText(t *testing.T) {
	w := newWorld(t)
	w.store.addRow(crash, "111.1").HasCause = true
	w.poster.FailNext(slackx.MethodPost, "invalid_blocks", 1)
	w.router().HandleResolved(ctx, crash, resolvedItems())
	posts := w.poster.Of(slackx.MethodPost)
	if len(posts) != 2 || posts[0].Err == nil || posts[1].Err != nil || posts[1].Blocks != "" || posts[1].Text != posts[0].Text {
		t.Fatalf("posts = %+v", posts)
	}
}

func TestResolveNamesTheConfiguredLearnReaction(t *testing.T) {
	w := newWorld(t)
	w.store.addRow(crash, "111.1")
	r := w.router()
	r.LearnReaction = "eyes"
	r.HandleResolved(ctx, crash, resolvedItems())
	if got := w.texts(); len(got) != 1 || !strings.Contains(got[0], "react :eyes: on") {
		t.Fatalf("texts = %q", got)
	}
}

// Task 8 carry: a resolved incident whose assessed severity is on POSTMORTEM_AUTO_SEVERITIES gets
// its draft; any other does not.
func TestResolveDraftsThePostmortemOfASevereIncident(t *testing.T) {
	for sev, want := range map[string]bool{"Critical": true, "warning": false, "": false} {
		w := newWorld(t)
		w.store.addRow(crash, "111.1").Severity = sev
		r := w.router()
		var mu sync.Mutex
		var got []string
		r.Postmortem = func(_ context.Context, channel, thread string, id int64, severity string) {
			mu.Lock()
			got = append(got, channel+"/"+thread+"/"+severity)
			mu.Unlock()
		}
		r.HandleResolved(ctx, crash, resolvedItems())
		r.Wait()
		if (len(got) == 1) != want || (want && got[0] != "C-ALERTS/111.1/critical") {
			t.Fatalf("severity %q: drafts = %v", sev, got)
		}
	}
}

func TestHeldResolveClosesOnStoreOnlyIfAlertmanagerAgreesTheGroupIsQuiet(t *testing.T) {
	amWith := func(labels map[string]string) string {
		b := `{"groups":[{"groupLabels":{},"alerts":[{"name":"` + labels["alertname"] + `","status":"active","labels":{"namespace":"` + labels["namespace"] + `","cluster":"` + labels["cluster"] + `"}}]}]}`
		return b
	}
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := w.invs[0].all()[0].ThreadTs
	r.HandleResolved(ctx, crash, resolvedItems())
	w.store.addRow(crash, ts)
	w.poster.Reset()

	w.tools.am = amWith(crash)
	r.CloseIfResolvedEarly(ctx, ts, crash)
	if len(w.poster.Calls()) != 0 {
		t.Fatal("firing again: left open")
	}
	other := map[string]string{"alertname": crash["alertname"], "namespace": "kube-system", "cluster": "stg"}
	w.tools.am = amWith(other)
	r.CloseIfResolvedEarly(ctx, ts, crash)
	if got := w.texts(); len(got) != 1 || !strings.HasPrefix(got[0], "✅ *Alert resolved*") {
		t.Fatalf("only another cluster's alert is active: closed; %q", got)
	}
}

func TestAlertmanagerUnreadableTheHeldResolveIsTheLastWord(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := w.invs[0].all()[0].ThreadTs
	r.HandleResolved(ctx, crash, resolvedItems())
	w.store.addRow(crash, ts)
	w.tools.amErr = errors.New("mcp down")
	w.poster.Reset()
	r.CloseIfResolvedEarly(ctx, ts, crash)
	if len(w.texts()) != 1 {
		t.Fatal("closed")
	}
}

func TestRefireWhileRunningDropsTheHeldResolve(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, payload(crash, "firing"))
	ts := w.invs[0].all()[0].ThreadTs
	r.HandleResolved(ctx, crash, resolvedItems())
	r.HandleAlert(ctx, payload(crash, "firing"))
	if r.Unstored().Held(ts) != nil {
		t.Fatal("the group is firing again: the held resolve no longer applies")
	}
	w.store.addRow(crash, ts)
	w.poster.Reset()
	r.CloseIfResolvedEarly(ctx, ts, crash)
	if len(w.poster.Calls()) != 0 {
		t.Fatal("must not close")
	}
}

// A group with no namespace label and no end time says neither (pure text).
func TestPostResolvedTextForNoNamespace(t *testing.T) {
	got := resolvedText(map[string]string{"alertname": "NodeDown"}, nil, "white_check_mark")
	if strings.Contains(got, " in `") || strings.Contains(got, " at `") {
		t.Fatal(got)
	}
}

type reconMem struct{ incidents.Memory }

func (reconMem) ListUnresolved(context.Context, int, int) ([]incidents.UnresolvedIncident, error) {
	seen := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	return []incidents.UnresolvedIncident{{ID: 1, Alertname: "A", ClearedSeenAt: &seen}, {ID: 2, Alertname: "B", ClearedSeenAt: &seen}}, nil
}
func (reconMem) NoteClearedSeen(context.Context, []int64) error  { return nil }
func (reconMem) ResetClearedSeen(context.Context, []int64) error { return nil }
func (reconMem) MarkResolvedByID(_ context.Context, id int64, _ string) (*incidents.ResolvedIncident, error) {
	if id == 2 {
		return nil, errors.New("db gone")
	}
	return &incidents.ResolvedIncident{Channel: "C1", ThreadTs: "1.1", Alertname: "A", GroupLabels: map[string]string{"alertname": "A"}}, nil
}

// Task 4 carry: the sweep returns what it closed WITH its error, and the caller still posts and
// releases the claims; the learn reaction defaults to white_check_mark.
func TestReconcilePostsAndReleasesClaimsEvenWhenTheSweepErrs(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	if !r.Dedup.ShouldProcess(ctx, map[string]string{"alertname": "A"}) {
		t.Fatal("claim")
	}
	r.ReconcileOnce(ctx, incidents.IncidentLifecycle{
		Mem: reconMem{}, MCP: w.tools, Reg: cluster.Registry{}, Cfg: config.Reconcile{Enabled: true, ConfirmSeconds: 1, BatchLimit: 5},
		Now: func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) },
	})
	got := w.texts()
	if len(got) != 1 || !strings.Contains(got[0], "react :white_check_mark: on the message") {
		t.Fatalf("texts = %q", got)
	}
	if !r.Dedup.ShouldProcess(ctx, map[string]string{"alertname": "A"}) {
		t.Fatal("the claim of the incident closed before the error was not released")
	}
}

func TestReconcileReleasesAClaimWhenThePostIsRefused(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	w.poster.FailNext(slackx.MethodPost, "channel_not_found", 1)
	l := map[string]string{"alertname": "A"}
	r.Dedup.ShouldProcess(ctx, l)
	r.PostReconciled(ctx, []incidents.Reconciled{{Channel: "C", ThreadTs: "1.1", GroupLabels: l, Text: "x"}, {Channel: "", GroupLabels: map[string]string{"alertname": "B"}}})
	if !r.Dedup.ShouldProcess(ctx, l) {
		t.Fatal("claim first, message second")
	}
}

// resolved-early.test.ts: with no cluster label anywhere (single-cluster mode, or an unlabelled
// alert in strict mode) the key is what it was before the cluster suffix: a resolve still matches
// its own in-flight entry; a stg resolve does not match a dev one.
func TestNoClusterLabelAResolveStillMatchesItsOwnEntry(t *testing.T) {
	l := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}
	if IncidentKey(l) != "SampleAppHighErrorRate\x00sample-apps" {
		t.Fatalf("key = %q", IncidentKey(l))
	}
	w := newWorld(t)
	r := w.router()
	r.HandleAlert(ctx, Payload{CommonLabels: l, Alerts: firing(map[string]string{"alertname": l["alertname"], "namespace": l["namespace"], "pod": "x-abc12"})})
	ts := w.invs[0].all()[0].ThreadTs
	r.HandleResolved(ctx, l, resolvedItems())
	if r.Unstored().Held(ts) == nil {
		t.Fatal("same alertname+namespace, no cluster anywhere: the resolve is held for it")
	}
}

// correlation.test.ts, Review Focus 4: a resolve of the merged CHILD group resolves by its own
// labels; correlation does not touch the resolve path.
func TestResolveOfTheMergedChildGroupUsesItsOwnLabels(t *testing.T) {
	w := newWorld(t)
	w.store.addRow(errorRate, "100.1")
	w.router().HandleResolved(ctx, errorRate, resolvedItems())
	if len(w.store.resolveFor) != 1 || len(w.store.resolveFor[0]) != 2 || w.store.resolveFor[0]["alertname"] != "SampleAppHighErrorRate" {
		t.Fatalf("resolve asked for %v", w.store.resolveFor)
	}
	if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != "100.1" {
		t.Fatalf("closed = %+v", got)
	}
}
