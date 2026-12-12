package blocks

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// testdata/remediation_golden.json is what TS buildRemediationCard / remediationStatusBlocks wrote for
// every card shape (direct, rollback, flux reconcile, quarantine, orphan delete, node, VM, GitOps PR,
// revert), with and without approvers and a cluster, and at every slice boundary. Never edited by hand.

type cardGolden struct {
	Cards []struct {
		Name, Action, Summary, Reason, DryRun string
		ID                                    int64
		Approvers                             []string
		GitOps                                *struct {
			Path, ValuesKey string
			HelmRelease     struct{ Name, Namespace string }
		}
		Cluster *string
		Out     string
	}
	Status []struct{ Text, Out string }
}

func TestRemediationCardEqualsTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/remediation_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g cardGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	wantCases(t, "cards", len(g.Cards), 61)
	wantCases(t, "status", len(g.Status), 3)
	for _, c := range g.Cards {
		var gitOps *GitOpsCardContext
		if c.GitOps != nil {
			gitOps = &GitOpsCardContext{Path: c.GitOps.Path, ValuesKey: c.GitOps.ValuesKey, Namespace: c.GitOps.HelmRelease.Namespace, Name: c.GitOps.HelmRelease.Name}
		}
		cluster := ""
		if c.Cluster != nil {
			cluster = *c.Cluster
		}
		got, err := JSON(RemediationCard(c.ID, CardProposal{Action: c.Action, Summary: c.Summary, Reason: c.Reason}, c.DryRun, c.Approvers, gitOps, cluster))
		if err != nil {
			t.Fatal(err)
		}
		if got != c.Out {
			t.Errorf("%s: card differs from TS\n got  %.400s\n want %.400s", c.Name, got, c.Out)
		}
	}
	for _, s := range g.Status {
		got, err := JSON(RemediationStatus(s.Text))
		if err != nil || got != s.Out {
			t.Errorf("status %q differs: %s vs %s (%v)", s.Text, got, s.Out, err)
		}
	}
}

func TestRemediationCardShape(t *testing.T) {
	p := CardProposal{Action: "k8s_set_image", Summary: "set image → repo:2", Reason: "wrong tag"}
	j, _ := JSON(RemediationCard(1, p, "validated (nothing was changed)", []string{"U1"}, nil, ""))
	for _, want := range []string{"*Remediation needed* — set image", "<@U1>", `"action_id":"approve_remediation"`, `"value":"1"`} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %q in %s", want, j)
		}
	}
	if strings.Contains(j, "```diff") || strings.Contains(j, "Proposed remediation") {
		t.Error("a direct card has no diff block")
	}
	// the cluster line sits directly above the buttons, and only when given
	with := RemediationCard(7, p, "ok", nil, nil, "stg")
	if !strings.Contains(mustJSON(t, with[0]), `*Cluster: stg*`) || with[1].Type() != "actions" {
		t.Error("cluster line")
	}
	a, b := mustJSON(t, RemediationCard(7, p, "ok", nil, nil, "")), mustJSON(t, RemediationCard(7, p, "ok", []string{}, nil, ""))
	if a != b {
		t.Error("no approvers and no cluster is the same card")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	s, err := JSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
