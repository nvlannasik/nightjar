package alerts

import "encoding/json"

// State is whether the alert that paged us is still held by Alertmanager (TS AlertState).
type State string

// The four answers of StateOf. Unknown and None are inert for every caller: no evidence is not
// evidence of recovery.
const (
	StateFiring  State = "firing"
	StateCleared State = "cleared"
	StateUnknown State = "unknown"
	StateNone    State = "none"
)

// StateOf reads an alertmanager_get_alerts response ({groups:[{alerts:[{name, labels}]}]}). Every
// status Alertmanager returns means STILL FIRING, silenced most of all (a human muted the
// notification, not the problem); absence is the recovery. A record is rejected only on a namespace
// or cluster it actually names and that differs: an alert without the label still counts. "" for
// alertname is None; "" for namespace or cluster is no filter.
func StateOf(raw, alertname, namespace, cluster string) State {
	if alertname == "" {
		return StateNone
	}
	var p struct {
		Groups []json.RawMessage `json:"groups"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil || p.Groups == nil {
		return StateUnknown
	}
	for _, g := range p.Groups {
		var gr struct {
			Alerts []json.RawMessage `json:"alerts"`
		}
		_ = json.Unmarshal(g, &gr) // a group that is not an object holds no alerts
		for _, a := range gr.Alerts {
			var rec struct {
				Name   any            `json:"name"`
				Labels map[string]any `json:"labels"`
			}
			if json.Unmarshal(a, &rec) != nil || rec.Name != alertname {
				continue
			}
			if ns, ok := rec.Labels["namespace"].(string); ok && namespace != "" && ns != namespace {
				continue
			}
			if rc, ok := rec.Labels["cluster"].(string); ok && cluster != "" && rc != cluster {
				continue
			}
			return StateFiring
		}
	}
	return StateCleared
}
