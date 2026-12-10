package correlation

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Subject families (TS agent/correlation/subject.ts): alert groups about the SAME THING merge into
// the open incident's thread, whatever their alertnames.

// CertFamily is every Certificate* alert, whatever certificate, issuer or namespace.
const CertFamily = "cert-manager"

const (
	certWindowMs = 30 * 60_000
	nodeWindowMs = 6 * 3_600_000
	earlyMs      = 10 * 60_000 // an alert that started a little before its incident (group_wait)
)

// PodRef is a pod-level alert's pod; its node is looked up only when a node incident is open.
type PodRef struct{ Namespace, Name string }

// Subject is what an alert is about.
type Subject struct {
	Keys  []string // `cert-manager`, `node:<name>`
	Pod   *PodRef
	Label string
}

func SubjectOf(l map[string]string) Subject {
	if strings.HasPrefix(l["alertname"], "Certificate") || l["issuer_kind"] != "" || l["issuer_name"] != "" {
		label := "certificates"
		switch {
		case l["name"] != "" && l["namespace"] != "":
			label = l["namespace"] + "/" + l["name"]
		case l["namespace"] != "":
			label = "certificates in " + l["namespace"]
		}
		return Subject{Keys: []string{CertFamily}, Label: label}
	}
	if l["pod"] != "" && l["namespace"] != "" {
		return Subject{Keys: []string{}, Pod: &PodRef{l["namespace"], l["pod"]}, Label: l["namespace"] + "/" + l["pod"]}
	}
	if l["node"] != "" {
		return Subject{Keys: []string{"node:" + l["node"]}, Label: l["node"]}
	}
	label := l["namespace"]
	if label == "" {
		label = l["alertname"]
	}
	return Subject{Keys: []string{}, Label: label}
}

// SubjectCandidate is an open incident (stored or in flight) an alert might join.
type SubjectCandidate struct {
	ThreadTs, Channel, Alertname, Namespace string // Namespace "" is TS null
	Keys                                    []string
	StartedAt                               int64 // ms
}

// SubjectAlert is the alert looking for a parent.
type SubjectAlert struct {
	Alertname, Namespace string
	Keys                 []string
	StartsAt             int64
}

type SubjectRelation struct {
	Candidate SubjectCandidate
	Via       string
}

// ownGroup: its own group re-sent with other labels (a new pod name) is not a relation.
func ownGroup(a SubjectAlert, c SubjectCandidate) bool {
	return c.Alertname == a.Alertname && c.Namespace == a.Namespace
}

func sortedByStart(cs []SubjectCandidate) []SubjectCandidate {
	out := append([]SubjectCandidate(nil), cs...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt < out[j].StartedAt })
	return out
}

func inWindow(age, window int64) bool { return age <= window && age >= -earlyMs }

func has(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

// SubjectMatch is the earliest open candidate sharing a key with the alert, inside that key's window.
func SubjectMatch(a SubjectAlert, cs []SubjectCandidate) *SubjectRelation {
	for _, c := range sortedByStart(cs) {
		if ownGroup(a, c) {
			continue
		}
		age := a.StartsAt - c.StartedAt
		for _, key := range a.Keys {
			if !has(c.Keys, key) {
				continue
			}
			if key == CertFamily && inWindow(age, certWindowMs) {
				return &SubjectRelation{c, "the same cert-manager storm"}
			}
			if node, ok := strings.CutPrefix(key, "node:"); ok && inWindow(age, nodeWindowMs) {
				return &SubjectRelation{c, fmt.Sprintf("same node `%s`", node)}
			}
		}
	}
	return nil
}

// HasNodeCandidate gates the pod lookup (one MCP call): is a node incident open for this alert?
func HasNodeCandidate(cs []SubjectCandidate, startsAt int64) bool {
	for _, c := range cs {
		for _, k := range c.Keys {
			if strings.HasPrefix(k, "node:") && inWindow(startsAt-c.StartedAt, nodeWindowMs) {
				return true
			}
		}
	}
	return false
}

// PodNodeMatch is a pod alert on `node` → the node's open incident, if one is inside the window.
func PodNodeMatch(a SubjectAlert, node string, cs []SubjectCandidate) *SubjectRelation {
	key := "node:" + node
	for _, c := range sortedByStart(cs) {
		if !ownGroup(a, c) && has(c.Keys, key) && inWindow(a.StartsAt-c.StartedAt, nodeWindowMs) {
			return &SubjectRelation{c, fmt.Sprintf("its pod runs on `%s`, which has this %s incident open", node, c.Alertname)}
		}
	}
	return nil
}

// NodeOfPod reads k8s_list_pods' answer (a bare array or {pods:[…]}) for the named pod's node, "" for none.
func NodeOfPod(raw, pod string) string {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return ""
	}
	list, _ := v.([]any)
	if m, ok := v.(map[string]any); ok {
		list, _ = m["pods"].([]any)
	}
	for _, r := range list {
		if row, ok := r.(map[string]any); ok && row["name"] == pod {
			n, _ := row["node"].(string)
			return n
		}
	}
	return ""
}
