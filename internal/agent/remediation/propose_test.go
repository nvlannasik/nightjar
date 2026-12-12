package remediation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/proposal"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

const (
	undoAnswer  = `{"action":"k8s_rollout_undo","namespace":"default","workload":"web","kind":"deployment","to_revision":1,"reason":"the user asked for it"}`
	scaleAnswer = `{"action":"k8s_scale","namespace":"default","workload":"web","kind":"deployment","replicas":3,"reason":"the user asked for it"}`
	restartAns  = `{"action":"k8s_rollout_restart","namespace":"default","workload":"web","kind":"deployment","reason":"the user asked for it"}`
	rollbackRCA = "User request: roll back web"
	scalePrev   = `{"gitOpsPrEligible":true,"helmRelease":{"name":"web","namespace":"flux-app"},"workload":"deployment/default/web","action":"scale","changes":[{"field":"replicas","from":1,"to":3}],"message":"managed by Flux"}`
	undoPrev    = `{"gitOpsPrEligible":true,"helmRelease":{"name":"web","namespace":"flux-app"},"workload":"deployment/default/web","action":"rollback","changes":[],"message":"managed by Flux","fromRevision":2,"toRevision":1}`
)

var webLabels = map[string]string{"namespace": "default", "deployment": "web"}

func tl(commits ...changes.Commit) *changes.ChangeTimeline {
	return &changes.ChangeTimeline{
		Namespace: "default",
		Changes: []changes.Change{{At: "2026-11-02T00:00:00Z", Source: "rollout", Kind: "spec-change", Workload: "Deployment/web", Revision: "2",
			Diff: []changes.Diff{{Field: "web.image", From: "nginx:1", To: "nginx:2"}}}},
		Commits: commits,
	}
}

func commitAt(sha, at string) changes.Commit {
	return changes.Commit{Commit: sqsgitops.Commit{SHA: sha, At: at, Author: "a", Message: "bump web", URL: "u", Paths: []string{"apps/x.yaml"}}, HelmRelease: "web"}
}

func rawJSON(s ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(s))
	for i, x := range s {
		out[i] = json.RawMessage(x)
	}
	return out
}

func strictReg(t *testing.T) *cluster.Registry {
	t.Helper()
	reg, err := cluster.NewRegistry(config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{{Name: "stg", RequestQueue: "q.fifo"}}})
	if err != nil {
		t.Fatal(err)
	}
	return &reg
}

var userOpts = ProposeOptions{UserRequested: true, Thread: "T"}

func listTools() map[string]string {
	return map[string]string{"k8s_list_deployments": `[{"name":"web","namespace":"default","containers":[{"name":"web","image":"nginx:1"}]}]`}
}

func withResults(extra map[string]string) map[string]string {
	m := listTools()
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// TestRefusalReasksOnceThenPostsReason is Review Focus 3: a gate refuses the first proposal; the one
// re-ask carries the refusal verbatim; the revision is refused again, so the human is told why and no
// card is stored. Both answers parse, so there are exactly two LLM calls.
func TestRefusalReasksOnceThenPostsReason(t *testing.T) {
	rig := newProposeRig(rigOpts{
		answers: []string{undoAnswer, undoAnswer}, write: []string{"k8s_rollout_undo"}, tools: []string{"k8s_list_deployments"},
		results: withResults(map[string]string{"k8s_rollout_undo:dry": `{"fromRevision":2,"toRevision":1,"diff":[]}`}),
	})
	out, err := rig.r.Propose(context.Background(), nil, webLabels, rollbackRCA, userOpts)
	if err != nil {
		t.Fatal(err)
	}
	reason := gates.RollbackRefusal(gates.Proposal{Action: "k8s_rollout_undo", ToolParams: map[string]any{"namespace": "default", "name": "web", "to_revision": 1}}, nil)
	if got, ok := out.(Refused); !ok || got.Reason != reason || reason == "" {
		t.Fatalf("outcome = %#v, want Refused{%q}", out, reason)
	}
	if n := len(rig.llm.prompts); n != 2 {
		t.Fatalf("%d LLM calls, want exactly 2", n)
	}
	p := gates.Proposal{Summary: "roll back deployment `default/web` to revision 1"}
	notice := proposal.RefusalNotice(p, proposal.Refusal{Gate: "rollback gate", Reason: reason})
	if !strings.HasSuffix(rig.llm.prompts[1], "\n\n"+notice) {
		t.Fatalf("the second ask does not end with RefusalNotice verbatim:\n%s", rig.llm.prompts[1])
	}
	if len(rig.cards.stored) != 0 || len(rig.cards.pendingKeys) != 0 {
		t.Fatalf("the store was touched: %+v %v", rig.cards.stored, rig.cards.pendingKeys)
	}
	if len(rig.tools.calls) != 0 {
		t.Fatalf("no dry-run may run for a refused proposal: %v", rig.tools.calls)
	}
	tr := traceOf(t, rig.sink.rows)
	gs := tr["gates"].([]any)
	if len(gs) != 2 {
		t.Fatalf("trace holds %d refusals, want both: %v", len(gs), gs)
	}
	for _, g := range gs {
		if row := g.([]any); row[1] != "remediation-rollback" || row[2] != "refused" || row[3] != reason {
			t.Fatalf("gate row = %v", row)
		}
	}
	if end := tr["end"].(map[string]any)["answer"].(map[string]any); end["refused"] != reason {
		t.Fatalf("end = %v", end)
	}
}

// An off-local Flux target whose overlay does not resolve gets the refusal and no GitOps request
// at all: nothing without a pathPrefix reaches the worker's default prefix (Review Focus 2, PR side).
func TestOffLocalUnresolvedOverlayNeverSendsGitOps(t *testing.T) {
	for _, tc := range []struct {
		name, answer, preview, rca string
		write                      string
		tl                         *changes.ChangeTimeline
	}{
		{"set-scale PR", scaleAnswer, scalePrev, "User request: scale web to 3", "k8s_scale", nil},
		{"revert PR", undoAnswer, undoPrev, rollbackRCA, "k8s_rollout_undo", tl(commitAt("abcdef1234567", "2026-11-01T23:50:00Z"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newProposeRig(rigOpts{
				reg: strictReg(t), answers: []string{tc.answer}, write: []string{tc.write}, tools: []string{"k8s_list_deployments"}, tl: tc.tl,
				results: withResults(map[string]string{tc.write + ":dry": tc.preview}),
				gitops:  rawJSON(`{"ok":true,"op":"dry_run","path":"p","valuesKey":"k","diff":"d"}`),
			})
			ctx := cluster.WithCluster(context.Background(), ptr("stg"))
			out, err := rig.r.Propose(ctx, nil, webLabels, tc.rca, userOpts)
			if err != nil {
				t.Fatal(err)
			}
			want := gitopsOverlayRefusal("stg")
			if got, ok := out.(Refused); !ok || got.Reason != want {
				t.Fatalf("outcome = %#v, want Refused{%q}", out, want)
			}
			if len(rig.gitops.sent) != 0 {
				t.Fatalf("GitOps was asked: %v", rig.gitops.sent)
			}
			if len(rig.cards.stored) != 0 {
				t.Fatal("a card was stored")
			}
		})
	}
}

func gitopsOverlayRefusal(cl string) string {
	return "GitOps changes for " + cl + " need its overlay path, and flux-app/web's Flux Kustomization could not be read; a restart or a pod delete is still possible."
}

func rollbackRig(t *testing.T, dry string, timeline *changes.ChangeTimeline) (proposeRig, Outcome, error) {
	t.Helper()
	rig := newProposeRig(rigOpts{
		answers: []string{undoAnswer}, write: []string{"k8s_rollout_undo"}, tools: []string{"k8s_list_deployments"}, tl: timeline,
		results: withResults(map[string]string{"k8s_rollout_undo:dry": dry}),
	})
	out, err := rig.r.Propose(context.Background(), nil, webLabels, rollbackRCA, userOpts)
	return rig, out, err
}

func TestRollbackPinsFromRevisionAfterTheDryRun(t *testing.T) {
	rig, out, err := rollbackRig(t, `{"fromRevision":2,"toRevision":1,"diff":[]}`, tl())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.(Card); !ok {
		t.Fatalf("outcome = %#v", out)
	}
	params := rig.cards.stored[0].Params
	if v, ok := params["from_revision"].(float64); !ok || v != 2 {
		t.Fatalf("from_revision = %#v, want float64 2", params["from_revision"])
	}
	if params["to_revision"] != 1 && params["to_revision"] != float64(1) {
		t.Fatalf("to_revision = %#v", params["to_revision"])
	}
	// the dry-run happened before anything was stored, and nothing else was written
	if last := rig.tools.calls[len(rig.tools.calls)-1]; last != "undefined:k8s_rollout_undo:dry" {
		t.Fatalf("calls = %v", rig.tools.calls)
	}
}

func TestRollbackStaleCheckRunsAfterTheDryRunAndRecordsItsGate(t *testing.T) {
	rig, out, err := rollbackRig(t, `{"fromRevision":5,"toRevision":1,"diff":[]}`, tl())
	if err != nil {
		t.Fatal(err)
	}
	r, ok := out.(Refused)
	if !ok || !strings.Contains(r.Reason, "is now at revision 5") {
		t.Fatalf("outcome = %#v", out)
	}
	if len(rig.tools.calls) == 0 || !strings.HasSuffix(rig.tools.calls[len(rig.tools.calls)-1], "k8s_rollout_undo:dry") {
		t.Fatalf("the stale check needs the dry-run's live revision: %v", rig.tools.calls)
	}
	g := traceOf(t, rig.sink.rows)["gates"].([]any)
	if len(g) != 1 || g[0].([]any)[1] != "remediation-rollback" {
		t.Fatalf("gates = %v", g)
	}
}

func TestRollbackWithoutAnIntegerLiveRevisionIsRefused(t *testing.T) {
	const pin = "did not report the live revision"
	// An absent, unreadable or non-numeric revision cannot be pinned; JS Number(null) is 0, which the
	// stale check reads as a revision that is not the timeline's.
	for dry, want := range map[string]string{
		`{"toRevision":1,"diff":[]}`:      pin,
		`{"fromRevision":"x"}`:            pin,
		`not json`:                        pin,
		`{"fromRevision":null,"diff":[]}`: "is now at revision 0",
		`{"fromRevision":2.5,"diff":[]}`:  "is now at revision 2.5",
	} {
		t.Run(dry, func(t *testing.T) {
			rig, out, err := rollbackRig(t, dry, tl())
			if err != nil {
				t.Fatal(err)
			}
			if r, ok := out.(Refused); !ok || !strings.Contains(r.Reason, want) {
				t.Fatalf("outcome = %#v, want a refusal containing %q", out, want)
			}
			if len(rig.cards.stored) != 0 {
				t.Fatal("a card was stored")
			}
		})
	}
}

func TestRollbackFractionalRevisionRefusedAtThePin(t *testing.T) {
	// a recorded restart at revision 2.5 makes the stale check agree with the dry-run, and the spec
	// change at 2 keeps the rollback gate quiet; only the pin can refuse.
	timeline := tl()
	timeline.Changes = append(timeline.Changes, changes.Change{At: "2026-11-02T00:05:00Z", Source: "rollout", Kind: "restart", Workload: "Deployment/web", Revision: "2.5"})
	rig, out, err := rollbackRig(t, `{"fromRevision":2.5,"toRevision":1,"diff":[]}`, timeline)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := out.(Refused); !ok || r.Reason != "the rollback dry-run for `default/web` did not report the live revision, so the approval cannot be pinned to it — re-investigate" {
		t.Fatalf("outcome = %#v", out)
	}
	if len(rig.cards.stored) != 0 {
		t.Fatal("a card was stored")
	}
}

func revertRig(t *testing.T, answer string, timeline *changes.ChangeTimeline, gitops ...string) (proposeRig, Outcome) {
	t.Helper()
	rig := newProposeRig(rigOpts{
		answers: []string{answer}, write: []string{"k8s_rollout_undo"}, tools: []string{"k8s_list_deployments"}, tl: timeline,
		results: withResults(map[string]string{"k8s_rollout_undo:dry": undoPrev}), gitops: rawJSON(gitops...),
	})
	out, err := rig.r.Propose(context.Background(), nil, webLabels, rollbackRCA, userOpts)
	if err != nil {
		t.Fatal(err)
	}
	return rig, out
}

const revertDry = `{"ok":true,"op":"revert_pr","dryRun":true,"paths":["apps/dev/web.yaml"],"diff":"d"}`

// The revert's sha is the timeline's commit, never text from the model.
func TestRevertShaComesOnlyFromTheTimeline(t *testing.T) {
	answer := `{"action":"k8s_rollout_undo","namespace":"default","workload":"web","kind":"deployment","to_revision":1,"sha":"deadbeefdeadbeef","reason":"revert deadbeefdeadbeef"}`
	rig, out := revertRig(t, answer, tl(commitAt("abcdef1234567890", "2026-11-01T23:50:00Z")), revertDry)
	if _, ok := out.(Card); !ok {
		t.Fatalf("outcome = %#v", out)
	}
	if len(rig.gitops.sent) != 1 || rig.gitops.sent[0]["sha"] != "abcdef1234567890" || rig.gitops.sent[0]["dryRun"] != true {
		t.Fatalf("revert request = %v", rig.gitops.sent)
	}
	if p := rig.cards.stored[0].Params; p["sha"] != "abcdef1234567890" || p["revert"] != true {
		t.Fatalf("stored = %v", p)
	}
}

func TestRevertRefusesWhenTheRepoMovedPastTheSpecChange(t *testing.T) {
	rig, out := revertRig(t, undoAnswer, tl(commitAt("abcdef1234567890", "2026-11-01T23:50:00Z"), commitAt("fffffff1111", "2026-11-02T01:00:00Z")), revertDry)
	r, ok := out.(Refused)
	if !ok || !strings.Contains(r.Reason, "the GitOps repo moved past the rollout that broke `default/web` (commit fffffff at 2026-11-02T01:00:00Z is newer than revision 2)") {
		t.Fatalf("outcome = %#v", out)
	}
	if len(rig.gitops.sent) != 0 || len(rig.cards.stored) != 0 {
		t.Fatalf("sent %v stored %v", rig.gitops.sent, rig.cards.stored)
	}
}

func TestApplyExpectIsStoredWithTheRevertCardAndTheChangesWithThePR(t *testing.T) {
	rig, _ := revertRig(t, undoAnswer, tl(commitAt("abcdef1234567890", "2026-11-01T23:50:00Z")), revertDry)
	exp := anyJSON(t, rig.cards.stored[0].Params["applyExpect"])
	want := map[string]any{"fields": []any{map[string]any{"field": "web.image", "value": "nginx:1"}}}
	if !jsonEqual(exp, want) {
		t.Fatalf("applyExpect = %v", exp)
	}
	// a PR card stores `changes` (the apply path derives its expectation with ExpectFromChanges)
	pr := newProposeRig(rigOpts{
		answers: []string{scaleAnswer}, write: []string{"k8s_scale"}, tools: []string{"k8s_list_deployments"},
		results: withResults(map[string]string{"k8s_scale:dry": scalePrev}),
		gitops:  rawJSON(`{"ok":true,"op":"dry_run","path":"p.yaml","valuesKey":"replicas","diff":"d"}`),
	})
	if _, err := pr.r.Propose(context.Background(), nil, webLabels, "User request: scale web to 3", userOpts); err != nil {
		t.Fatal(err)
	}
	params := pr.cards.stored[0].Params
	if _, has := params["applyExpect"]; has {
		t.Fatal("TS computes a PR's expectation at approve time, from `changes`")
	}
	if !jsonEqual(anyJSON(t, params["changes"]), []any{map[string]any{"field": "replicas", "from": 1.0, "to": 3.0}}) {
		t.Fatalf("changes = %v", params["changes"])
	}
}

func jsonEqual(a, b any) bool { return mustJSON(a) == mustJSON(b) }

func TestNoThreadMeansNoTraceRun(t *testing.T) {
	rig := newProposeRig(rigOpts{answers: []string{restartAns}, write: []string{"k8s_rollout_restart"}, tools: []string{"k8s_list_deployments"},
		results: withResults(map[string]string{"k8s_rollout_restart:dry": `{"dryRun":true}`})})
	if _, err := rig.r.Propose(context.Background(), nil, webLabels, "User request: restart web", ProposeOptions{UserRequested: true}); err != nil {
		t.Fatal(err)
	}
	if len(rig.sink.rows) != 0 {
		t.Fatalf("rows = %v", rig.sink.rows)
	}
}
