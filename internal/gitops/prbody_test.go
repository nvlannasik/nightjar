package gitops

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

func scaleReq() sqsgitops.Request {
	return sqsgitops.Request{
		RequestID: "req-12345678-abcd", Op: "open_pr", Action: "scale",
		HelmRelease: &HelmRef{Name: "ingress-nginx", Namespace: "nginx-ingress"},
		Changes:     []sqsgitops.Change{{Field: "replicas", From: 1.0, To: 3.0}},
		Incident:    &sqsgitops.Incident{Summary: "scale ingress to 3", ThreadURL: "https://slack/thread"},
	}
}

func TestPRTitleIsShortAndActionSpecific(t *testing.T) {
	r := scaleReq()
	if got := prTitle(r); got != "Remediation: scale `ingress-nginx` to 3 replicas" {
		t.Fatal(got)
	}
	r.Action, r.Changes = "set_image", []sqsgitops.Change{{Field: "image", From: "repo/app:v1", To: "repo/app:v2"}}
	if got := prTitle(r); got != "Remediation: bump `ingress-nginx` image to v2" {
		t.Fatal(got)
	}
	r.Action = "set_resources"
	if got := prTitle(r); got != "Remediation: update `ingress-nginx` resources" {
		t.Fatal(got)
	}
	r.Action, r.Changes = "other", nil
	if got := prTitle(r); got != "Remediation: `ingress-nginx`" {
		t.Fatal(got)
	}
}

func TestPRBodyHasTableDiffAndIncidentLink(t *testing.T) {
	body := prBody(scaleReq(), EditResult{OK: true, Path: "apps/dev/x.yaml", ValuesKey: "replicaCount", Diff: "-  replicaCount: 1\n+  replicaCount: 3"})
	for _, w := range []string{"| `replicas` | `1` | `3` |", "<details><summary>Diff</summary>", "apps/dev/x.yaml", "https://slack/thread", "**Why:** scale ingress to 3"} {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q:\n%s", w, body)
		}
	}
}

func TestChecksSectionSanitises(t *testing.T) {
	checks := []sqsgitops.Check{
		{Name: "Workload now", Status: "info", Detail: "1/2 pods ready, 4 restarts"},
		{Name: "Git changes (24 h)", Status: "warn", Detail: "1 commit | by dev1\nsecond line"},
		{Name: "bad", Status: "bogus", Detail: "x"},
	}
	for i := range 12 {
		checks = append(checks, sqsgitops.Check{Name: fmt.Sprintf("row%d", i), Status: "ok", Detail: "d"})
	}
	got := checksSection(&sqsgitops.Incident{Checks: checks})
	for _, w := range []string{"#### Pre-merge checks", "| ℹ️ | Workload now | 1/2 pods ready, 4 restarts |", `| ⚠️ | Git changes (24 h) | 1 commit \| by dev1 second line |`} {
		if !strings.Contains(got, w) {
			t.Errorf("section lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "bogus") || strings.Contains(got, "| bad |") {
		t.Error("an unknown status must be dropped")
	}
	if rows := strings.Count(got, "\n| ") - 1; rows != 10 { // minus the header row
		t.Errorf("rows = %d, want 10:\n%s", rows, got)
	}
	if strings.Contains(got, "row8") {
		t.Error("the 11th valid row must be cut")
	}
	if checksSection(nil) != "" || checksSection(&sqsgitops.Incident{Summary: "x"}) != "" {
		t.Error("no checks, no section")
	}
}

func TestCellCutsByUTF16UnitsAndNeverSplitsAPair(t *testing.T) {
	if got := cutUTF16(strings.Repeat("a", 59)+"😀tail", 60); got != strings.Repeat("a", 59) {
		t.Errorf("a pair straddling the cut is dropped whole, got %q", got)
	}
	if got := cutUTF16(strings.Repeat("a", 58)+"😀tail", 60); got != strings.Repeat("a", 58)+"😀" {
		t.Errorf("got %q", got)
	}
	if got := cell("a\r\n\nb|c", 60); got != `a b\|c` {
		t.Errorf("got %q", got)
	}
}
