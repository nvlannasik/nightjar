package remediation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/gitops"
)

// alerts is the alertmanager_get_alerts shape: groups of alerts, each labelled with its status.
func alerts(items ...map[string]string) string {
	groups := []any{}
	for _, a := range items {
		labels := map[string]string{}
		for _, k := range []string{"namespace", "cluster"} {
			if a[k] != "" {
				labels[k] = a[k]
			}
		}
		status := a["status"]
		if status == "" {
			status = "active"
		}
		groups = append(groups, map[string]any{"groupLabels": map[string]string{"alertname": a["name"]},
			"alerts": []any{map[string]any{"name": a["name"], "status": status, "labels": labels}}})
	}
	b, _ := json.Marshal(map[string]any{"summary": map[string]any{"groups": len(items)}, "groups": groups})
	return string(b)
}

const crash = "KubePodCrashLooping"

func TestAlertStateSilencedAndInhibitedAreStillFiring(t *testing.T) {
	for _, status := range []string{"silenced", "inhibited", "unprocessed", "suppressed"} {
		if got := AlertState(alerts(map[string]string{"name": crash, "status": status, "namespace": "payments"}), crash, "payments", ""); got != AlertFiring {
			t.Errorf("status %s read as %s: muting the notification must not read as recovery", status, got)
		}
	}
}

func TestAlertStateScoping(t *testing.T) {
	other := alerts(map[string]string{"name": crash, "namespace": "checkout"})
	if AlertState(other, crash, "payments", "") != AlertCleared {
		t.Error("the same alert in another namespace is not evidence")
	}
	if AlertState(alerts(map[string]string{"name": "NodeMemoryPressure"}), "NodeMemoryPressure", "payments", "") != AlertFiring {
		t.Error("a namespace-less alert counts for its incident's namespace")
	}
	dev := alerts(map[string]string{"name": crash, "namespace": "default", "cluster": "dev"})
	if AlertState(dev, crash, "default", "stg") != AlertCleared || AlertState(dev, crash, "default", "dev") != AlertFiring || AlertState(dev, crash, "default", "") != AlertFiring {
		t.Error("another cluster's alert is ignored, an unset cluster asks of all")
	}
	if AlertState(alerts(map[string]string{"name": crash, "namespace": "default"}), crash, "default", "stg") != AlertFiring {
		t.Error("a cluster-less alert counts for whichever cluster asks")
	}
}

func TestAlertStateUnreadableIsUnknownNotCleared(t *testing.T) {
	for _, raw := range []string{"Error: upstream timeout", "[]", `{"error":"forbidden"}`} {
		if got := AlertState(raw, crash, "payments", ""); got != AlertUnknown {
			t.Errorf("%q = %s: a broken Alertmanager call must not read as recovery", raw, got)
		}
	}
	if AlertState(alerts(), "", "", "") != AlertNone || AlertState(alerts(), crash, "payments", "") != AlertCleared {
		t.Error("none without an alertname, cleared when gone")
	}
}

func health(ready, total int, restarts float64) *gitops.PodHealth {
	return &gitops.PodHealth{Total: total, Ready: ready, NotReady: total - ready, Restarts: restarts}
}

func TestDecideVerdictTable(t *testing.T) {
	for _, c := range []struct {
		name          string
		alert         AlertStatus
		before, after *gitops.PodHealth
		alertname     string
		want          Verdict
	}{
		{"cleared and all ready", AlertCleared, health(1, 3, 47), health(3, 3, 0), crash, Recovered},
		{"still firing whatever the pods", AlertFiring, health(1, 3, 0), health(3, 3, 0), crash, Unchanged},
		{"readiness falling outranks a cleared alert", AlertCleared, health(3, 3, 0), health(1, 3, 5), crash, Worse},
		{"a climbing restart counter is evidence, not a trigger", AlertFiring, health(2, 3, 47), health(2, 3, 51), crash, Unchanged},
		{"pre-existing damage is not a regression", AlertCleared, health(1, 3, 47), health(3, 3, 0), crash, Recovered},
		{"cleared but pods down", AlertCleared, health(1, 3, 0), health(1, 3, 0), crash, Inconclusive},
		{"unreadable alert state", AlertUnknown, health(1, 3, 0), health(3, 3, 0), crash, Inconclusive},
		{"nothing readable and no alert", AlertNone, nil, nil, "", Inconclusive},
		{"no alert, pods ready", AlertNone, nil, health(2, 2, 0), "", Recovered},
		{"no alert, pods down", AlertNone, nil, health(1, 2, 0), "", Unchanged},
		{"no alert, nothing to look at", AlertNone, nil, health(0, 0, 0), "", Inconclusive},
	} {
		if got, _ := DecideVerdict(c.alert, c.before, c.after, c.alertname); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	_, detail := DecideVerdict(AlertCleared, health(3, 3, 0), health(1, 3, 5), crash)
	if !strings.Contains(detail, "not-ready 0→2") {
		t.Errorf("detail = %q", detail)
	}
}

func TestVerdictMessageNamesWorkloadWaitAndConsequence(t *testing.T) {
	now := time.Now()
	c := Check{Target: Target{Namespace: "payments", Name: "payments-api"}, CreatedAt: now.Add(-5 * time.Minute)}
	msg := verdictMessageAt(c, Unchanged, "x is still firing", now)
	for _, want := range []string{"Verified — not fixed", "`payments/payments-api`, 5m after the remediation", "did not resolve the alert"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q missing from %q", want, msg)
		}
	}
	if m := verdictMessageAt(c, Recovered, "all clear", now); strings.Contains(m, "did not") || strings.Contains(m, "recommended") {
		t.Errorf("a recovered verdict says its piece and stops: %q", m)
	}
	if m := verdictMessageAt(Check{Target: c.Target}, Inconclusive, "nothing to read", now); !strings.Contains(m, "shortly after the remediation") {
		t.Errorf("an unusable timestamp degrades to shortly: %q", m)
	}
}

func TestPodHealthStoredShape(t *testing.T) {
	// before_state is read by the TS agent during a rollback: its keys are total/ready/notReady/restarts.
	b, _ := json.Marshal(health(1, 3, 47))
	if string(b) != `{"total":3,"ready":1,"notReady":2,"restarts":47}` {
		t.Errorf("before_state = %s", b)
	}
	h, ok := gitops.SummarizePods(`[{"name":"a-1","status":"Running","ready":false,"restarts":12},{"name":"a-2","status":"Running","ready":true}]`, "a")
	if !ok || h != *health(1, 2, 12) {
		t.Errorf("readiness comes from the container flag, not the phase: %+v", h)
	}
}

func TestMaxAttemptsReached(t *testing.T) {
	if MaxAttemptsReached(Check{Attempts: 3}) || !MaxAttemptsReached(Check{Attempts: 4}) {
		t.Error("abandoned after more than 3 claims")
	}
	if AwaitPoll != 60*time.Second || AwaitApply != 24*time.Hour {
		t.Error("await constants")
	}
}

// The gitops-verify.test.ts cases the golden grid does not name.
func TestApplyStateReadsLikeTheTimeline(t *testing.T) {
	dep := func(c string, replicas int) string {
		return `{"spec":{"replicas":` + string(rune('0'+replicas)) + `,"template":{"spec":{"containers":[{"name":"app","image":"repo:v1"` + c + `},{"name":"sidecar","image":"envoy:1"}]}}}}`
	}
	exp := func(f string, v any) ApplyExpectation { return ApplyExpectation{Fields: []ExpectField{{f, v}}} }
	for _, c := range []struct {
		e    ApplyExpectation
		raw  string
		want ApplyStatus
	}{
		{exp("app.image", "docker.io/library/repo:v1"), dep("", 1), Applied},
		{exp("sidecar.image", "repo:v2"), dep("", 1), NotYet},
		{exp("app.resources.limits.memory", "1024Mi"), dep(`,"resources":{"limits":{"memory":"1Gi"}}`, 1), Applied},
		{exp("app.resources.limits.cpu", "0.2"), dep(`,"resources":{"limits":{"cpu":"200m"}}`, 1), Applied},
		{exp("app.env.MODE", "secret:db/pass"), dep(`,"env":[{"name":"MODE","valueFrom":{"secretKeyRef":{"name":"db","key":"pass"}}}]`, 1), Applied},
		{exp("app.readinessProbe", `{"b":1,"a":2}`), dep(`,"readinessProbe":{"a":2,"b":1}`, 1), Applied},
		{exp("replicas", 3), dep("", 3), Applied},
		{exp("replicas", 3), "Error: not found", Unknown},
		{exp("app.ports", "x"), dep("", 1), Unknown},
	} {
		if got := ApplyState(c.e, c.raw); got != c.want {
			t.Errorf("%v on %s = %s, want %s", c.e, c.raw, got, c.want)
		}
	}
}
