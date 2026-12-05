package alertmanager

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// Alertmanager is the single source of truth for "what is firing"; this shapes its
// /api/v2/alerts/groups answer into the form the agent reasons in (handlers.ts shapeGroups).
// Detail is capped, counts are not, and a suppressed alert is labelled, never filtered.

// maxDetailAlerts is MAX_DETAIL_ALERTS.
const maxDetailAlerts = 60

type rawObj map[string]json.RawMessage

func objOf(raw []byte) rawObj {
	var m rawObj
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// str is the TS `str`: a non-empty JSON string, else "" (undefined).
func str(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func ids(raw json.RawMessage) []string {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil {
		return nil
	}
	var out []string
	for _, e := range arr {
		var s string
		if json.Unmarshal(e, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// alertStatus: silenced and inhibited are decided by the id arrays first; anything else is
// passed through verbatim rather than guessed at.
func alertStatus(status []byte) string {
	s := objOf(status)
	if len(ids(s["silencedBy"])) > 0 {
		return "silenced"
	}
	if len(ids(s["inhibitedBy"])) > 0 {
		return "inhibited"
	}
	if st := str(s["state"]); st != "" {
		return st
	}
	return "unknown"
}

type shapedAlert struct {
	Name        string          `json:"name,omitempty"`
	Status      string          `json:"status"`
	Severity    string          `json:"severity,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	StartsAt    string          `json:"startsAt,omitempty"`
	Labels      json.RawMessage `json:"labels"`
	Fingerprint string          `json:"fingerprint,omitempty"`
	SilencedBy  []string        `json:"silencedBy,omitempty"`
}

type shapedGroup struct {
	GroupLabels json.RawMessage `json:"groupLabels"`
	Receiver    string          `json:"receiver,omitempty"`
	Alerts      []shapedAlert   `json:"alerts"`
}

type summary struct {
	Groups     int    `json:"groups"`
	Alerts     int    `json:"alerts"`
	ByStatus   counts `json:"byStatus"`
	BySeverity counts `json:"bySeverity"`
}

type shapedAlerts struct {
	Summary summary       `json:"summary"`
	Groups  []shapedGroup `json:"groups"`
	Omitted int           `json:"omitted,omitempty"`
}

// counts is a JS Record<string, number>: keys in first-seen order.
type counts struct {
	keys []string
	n    map[string]int
}

func (c *counts) add(k string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.n[k]++
}

func (c counts) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range c.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(c.n[k]))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type alertIn struct {
	obj    rawObj
	labels json.RawMessage // `a.labels ?? {}`
}

func labelsOf(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("{}")
	}
	return raw
}

func alertsOf(g rawObj) []alertIn {
	var arr []json.RawMessage
	if json.Unmarshal(g["alerts"], &arr) != nil {
		return nil
	}
	var out []alertIn
	for _, e := range arr {
		if o := objOf(e); o != nil {
			out = append(out, alertIn{o, labelsOf(o["labels"])})
		}
	}
	return out
}

func shapeAlert(a alertIn) shapedAlert {
	labels, annotations := objOf(a.labels), objOf(a.obj["annotations"])
	status := alertStatus(a.obj["status"])
	sa := shapedAlert{
		Name:        str(labels["alertname"]),
		Status:      status,
		Severity:    str(labels["severity"]),
		Summary:     str(annotations["summary"]),
		StartsAt:    str(a.obj["startsAt"]),
		Labels:      a.labels,
		Fingerprint: str(a.obj["fingerprint"]),
	}
	if sa.Summary == "" {
		sa.Summary = str(annotations["description"])
	}
	if by := ids(objOf(a.obj["status"])["silencedBy"]); status == "silenced" && len(by) > 0 {
		sa.SilencedBy = by
	}
	return sa
}

// tally counts over every group before anything is capped, deduplicated by fingerprint (one alert
// routed to two receivers sits in two groups, and counting it twice would inflate the blast radius).
func tally(groups []rawObj) (sum summary, occurrences int) {
	seen := map[string]bool{}
	for _, g := range groups {
		for _, a := range alertsOf(g) {
			occurrences++
			id := str(a.obj["fingerprint"])
			if id == "" {
				id = string(a.labels)
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			sum.ByStatus.add(alertStatus(a.obj["status"]))
			sev := str(objOf(a.labels)["severity"])
			if sev == "" {
				sev = "none"
			}
			sum.BySeverity.add(sev)
		}
	}
	sum.Groups, sum.Alerts = len(groups), len(seen)
	return sum, occurrences
}

// shapeGroups keeps Alertmanager's own grouping. The detail is a budget across groups; the counts
// are never capped, and the detail says how many alerts it left out.
func shapeGroups(raw []byte, maxDetail int) (shapedAlerts, error) {
	var elems []json.RawMessage
	_ = json.Unmarshal(raw, &elems)
	var groups []rawObj
	for _, e := range elems {
		if o := objOf(e); o != nil {
			groups = append(groups, o)
		}
	}
	sum, occurrences := tally(groups)
	out := shapedAlerts{Summary: sum, Groups: []shapedGroup{}}
	budget, shown := maxDetail, 0
	for _, g := range groups {
		if budget <= 0 {
			break
		}
		take := alertsOf(g)
		if len(take) > budget {
			take = take[:budget]
		}
		budget -= len(take)
		shown += len(take)
		sg := shapedGroup{GroupLabels: labelsOf(g["labels"]), Receiver: str(objOf(g["receiver"])["name"]), Alerts: []shapedAlert{}}
		for _, a := range take {
			sg.Alerts = append(sg.Alerts, shapeAlert(a))
		}
		out.Groups = append(out.Groups, sg)
	}
	if occurrences > shown {
		out.Omitted = occurrences - shown
	}
	return out, nil
}
