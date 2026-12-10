package correlation

import (
	"reflect"
	"testing"
)

var (
	certA    = map[string]string{"alertname": "CertificateRenewalOverdue", "namespace": "headlamp", "name": "headlamp-tls", "issuer_kind": "ClusterIssuer", "issuer_name": "letsencrypt-cluster-issuer", "pod": "cert-manager-65dd558d9c-5xczw", "node": "worker2-raspi", "cluster": "dev"}
	certB    = map[string]string{"alertname": "CertificateExpiringSoon", "namespace": "devops-tools", "issuer_kind": "ClusterIssuer", "pod": "cert-manager-65dd558d9c-5xczw", "node": "worker2-raspi", "cluster": "dev"}
	pressure = map[string]string{"alertname": "KubernetesNodeMemoryPressure", "node": "master3-vm", "cluster": "dev", "severity": "critical"}
	evictedP = "monitoring-prometheus-prometheus-node-exporter-4hq4p"
	evicted  = map[string]string{"alertname": "KubernetesPodNotHealthy", "namespace": "monitoring", "pod": evictedP, "cluster": "dev"}
)

const t0 = int64(1763132400000) // 2026-11-14T15:00:00Z
const minute = int64(60_000)

func cand(labels map[string]string, startedAt int64) SubjectCandidate {
	ns := ""
	if v, ok := labels["namespace"]; ok {
		ns = v
	}
	return SubjectCandidate{ThreadTs: "1.1", Channel: "C1", Alertname: labels["alertname"], Namespace: ns, Keys: SubjectOf(labels).Keys, StartedAt: startedAt}
}

func TestSubjectOf(t *testing.T) {
	cases := []struct {
		labels map[string]string
		want   Subject
	}{
		{certA, Subject{Keys: []string{CertFamily}, Label: "headlamp/headlamp-tls"}},
		{certB, Subject{Keys: []string{CertFamily}, Label: "certificates in devops-tools"}},
		{map[string]string{"alertname": "CertificateX"}, Subject{Keys: []string{CertFamily}, Label: "certificates"}},
		{map[string]string{"alertname": "Other", "issuer_name": "i"}, Subject{Keys: []string{CertFamily}, Label: "certificates"}},
		{pressure, Subject{Keys: []string{"node:master3-vm"}, Label: "master3-vm"}},
		{evicted, Subject{Keys: []string{}, Pod: &PodRef{Namespace: "monitoring", Name: evictedP}, Label: "monitoring/" + evictedP}},
		{map[string]string{"alertname": "SampleAppHighLatency", "namespace": "sample-apps"}, Subject{Keys: []string{}, Label: "sample-apps"}},
		{map[string]string{"alertname": "Bare"}, Subject{Keys: []string{}, Label: "Bare"}},
		{map[string]string{"alertname": "certificateLower", "pod": "p"}, Subject{Keys: []string{}, Label: "certificateLower"}},
	}
	for _, c := range cases {
		if got := SubjectOf(c.labels); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %+v want %+v", c.labels, got, c.want)
		}
	}
}

func TestCertStormWindow(t *testing.T) {
	first := cand(certA, t0)
	b := SubjectAlert{Alertname: certB["alertname"], Namespace: certB["namespace"], Keys: SubjectOf(certB).Keys}
	b.StartsAt = t0 + 3*minute
	if r := SubjectMatch(b, []SubjectCandidate{first}); r == nil || r.Via != "the same cert-manager storm" {
		t.Fatalf("storm: %+v", r)
	}
	b.StartsAt = t0 + 31*minute
	if SubjectMatch(b, []SubjectCandidate{first}) != nil {
		t.Error("outside the window")
	}
	b.StartsAt = t0 - 11*minute
	if SubjectMatch(b, []SubjectCandidate{first}) != nil {
		t.Error("earlier than group_wait slack")
	}
	b.StartsAt = t0 - 10*minute
	if SubjectMatch(b, []SubjectCandidate{first}) == nil {
		t.Error("exactly 10 min early still joins")
	}
	own := SubjectAlert{Alertname: certA["alertname"], Namespace: certA["namespace"], Keys: []string{CertFamily}, StartsAt: t0 + minute}
	if SubjectMatch(own, []SubjectCandidate{first}) != nil {
		t.Error("its own group is never a relation")
	}
}

func TestNodeWindowAndEarliestWins(t *testing.T) {
	p := cand(pressure, t0)
	un := SubjectAlert{Alertname: "KubernetesNodeUnreachable", Keys: []string{"node:master3-vm"}, StartsAt: t0 + 5*3_600_000}
	if r := SubjectMatch(un, []SubjectCandidate{p}); r == nil || r.Via != "same node `master3-vm`" {
		t.Fatalf("node: %+v", r)
	}
	un.StartsAt = t0 + 7*3_600_000
	if SubjectMatch(un, []SubjectCandidate{p}) != nil {
		t.Error("6 h window")
	}
	un.StartsAt, un.Keys = t0+minute, []string{"node:master2-vm"}
	if SubjectMatch(un, []SubjectCandidate{p}) != nil {
		t.Error("another node")
	}
	late, early := cand(pressure, t0+minute), cand(pressure, t0)
	late.ThreadTs, early.ThreadTs = "late", "early"
	un.Keys = []string{"node:master3-vm"}
	if r := SubjectMatch(un, []SubjectCandidate{late, early}); r == nil || r.Candidate.ThreadTs != "early" {
		t.Errorf("the earliest candidate wins: %+v", r)
	}
}

func TestPodOnPressuredNode(t *testing.T) {
	p := cand(pressure, t0)
	if !HasNodeCandidate([]SubjectCandidate{p}, t0+3_600_000) {
		t.Error("node incident open")
	}
	if HasNodeCandidate([]SubjectCandidate{cand(certA, t0)}, t0) {
		t.Error("a cert incident is not a node candidate: no pod lookup")
	}
	if HasNodeCandidate([]SubjectCandidate{p}, t0+7*3_600_000) {
		t.Error("window")
	}
	a := SubjectAlert{Alertname: evicted["alertname"], Namespace: evicted["namespace"], StartsAt: t0 + 3_600_000}
	want := "its pod runs on `master3-vm`, which has this KubernetesNodeMemoryPressure incident open"
	if r := PodNodeMatch(a, "master3-vm", []SubjectCandidate{p}); r == nil || r.Via != want {
		t.Fatalf("pod on node: %+v", r)
	}
	a.StartsAt = t0
	if PodNodeMatch(a, "worker1-raspi", []SubjectCandidate{p}) != nil {
		t.Error("another node")
	}
}

func TestNodeOfPod(t *testing.T) {
	raw := `[{"name":"` + evictedP + `","namespace":"monitoring","status":"Failed","ready":false,"restarts":0,"node":"master3-vm"}]`
	for _, c := range []struct{ raw, pod, want string }{
		{raw, evictedP, "master3-vm"},
		{raw, "other", ""},
		{`{"pods":[{"name":"a","node":"n1"}]}`, "a", "n1"},
		{`{"pods":[],"noPodsMatched":true}`, evictedP, ""},
		{`[{"name":"a","node":""},{"name":"a","node":"n2"}]`, "a", ""},
		{`[null,3,{"name":"a","node":7}]`, "a", ""},
		{"Error: forbidden", evictedP, ""},
	} {
		if got := NodeOfPod(c.raw, c.pod); got != c.want {
			t.Errorf("%s/%s: %q want %q", c.raw, c.pod, got, c.want)
		}
	}
}
