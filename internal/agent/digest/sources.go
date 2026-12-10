package digest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var wsRun = regexp.MustCompile(`[` + jsstr.SpaceClass + `]+`)

// FluxObject is a HelmRelease or Kustomization that is not Ready.
type FluxObject struct {
	Kind      string     `json:"kind"`
	Namespace string     `json:"namespace"`
	Name      string     `json:"name"`
	Ready     *string    `json:"ready"`
	Message   *string    `json:"message"`
	Since     *time.Time `json:"since"`
}

// FluxDigest is what is not Ready (suspended ones aside) and how many there are in all.
type FluxDigest struct {
	NotReady       []FluxObject `json:"notReady"`
	HelmReleases   int          `json:"helmReleases"`
	Kustomizations int          `json:"kustomizations"`
	Suspended      int          `json:"suspended"`
}

func rows(raw string) ([]map[string]any, bool) {
	var v []any
	if json.Unmarshal([]byte(raw), &v) != nil || v == nil {
		return nil, false
	}
	out := make([]map[string]any, len(v))
	for i, r := range v {
		out[i], _ = r.(map[string]any) // a row that is not an object reads as empty: every field absent
	}
	return out, true
}

// jsString is String(x ?? "") for the scalar shapes a row field takes.
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return jsstr.NumberString(x)
	case bool:
		return fmt.Sprint(x)
	}
	return "[object Object]"
}

func optString(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func parseSince(v any) *time.Time {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

// FluxFrom reads two k8s_get_custom_resources listings (HelmReleases, Kustomizations) into what is
// not Ready, oldest first. A suspended object is counted apart: someone paused it on purpose. False
// when either answer is not a listing.
func FluxFrom(rawHelmReleases, rawKustomizations string) (*FluxDigest, bool) {
	hr, ok1 := rows(rawHelmReleases)
	ks, ok2 := rows(rawKustomizations)
	if !ok1 || !ok2 {
		return nil, false
	}
	g := &FluxDigest{NotReady: []FluxObject{}, HelmReleases: len(hr), Kustomizations: len(ks)}
	for _, set := range []struct {
		kind string
		list []map[string]any
	}{{"HelmRelease", hr}, {"Kustomization", ks}} {
		for _, r := range set.list {
			if r["suspended"] == true {
				g.Suspended++
				continue
			}
			if r["ready"] == "True" {
				continue
			}
			g.NotReady = append(g.NotReady, FluxObject{
				Kind: set.kind, Namespace: jsString(r["namespace"]), Name: jsString(r["name"]),
				Ready: optString(r["ready"]), Message: optString(r["message"]), Since: parseSince(r["since"]),
			})
		}
	}
	at := func(o FluxObject) int64 {
		if o.Since == nil {
			return 0
		}
		return o.Since.UnixMilli()
	}
	sort.SliceStable(g.NotReady, func(i, j int) bool { return at(g.NotReady[i]) < at(g.NotReady[j]) })
	return g, true
}

var severityRank = []string{"critical", "high", "warning", "medium", "low", "info", "none"}

func rankOf(s string) int {
	for i, r := range severityRank {
		if r == s {
			return i
		}
	}
	return len(severityRank)
}

// FiringFrom reads alertmanager_get_alerts into firing alerts by name, most severe first, the
// always-firing heartbeat rules dropped. False when the answer is not that shape.
func FiringFrom(raw string) ([]FiringAlert, bool) {
	var v map[string]any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil, false
	}
	groups, ok := v["groups"].([]any)
	if !ok {
		return nil, false
	}
	var order []string
	by := map[string]*FiringAlert{}
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		list, _ := gm["alerts"].([]any)
		for _, x := range list {
			name, sev, ok := alertOf(x)
			if !ok {
				continue
			}
			cur := by[name]
			if cur == nil {
				cur = &FiringAlert{Name: name}
				by[name] = cur
				order = append(order, name)
			}
			cur.Count++
			if sev != "" && (cur.Severity == nil || rankOf(sev) < rankOf(*cur.Severity)) {
				cur.Severity = &sev
			}
		}
	}
	out := make([]FiringAlert, len(order))
	for i, n := range order {
		out[i] = *by[n]
	}
	sortFiring(out)
	return out, true
}

// sortFiring: most severe first, then the most alerts; stable, so ties keep first-seen order.
func sortFiring(out []FiringAlert) {
	sev := func(f FiringAlert) int {
		if f.Severity == nil {
			return rankOf("none")
		}
		return rankOf(*f.Severity)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := sev(out[i]), sev(out[j]); a != b {
			return a < b
		}
		return out[i].Count > out[j].Count
	})
}

// alertOf reads one alert: its name (`name`, else labels.alertname; the heartbeat rules say the
// pipeline works, not that something is wrong, so they and nameless alerts read as not ok) and its
// lowercased severity label.
func alertOf(x any) (name, severity string, ok bool) {
	a, _ := x.(map[string]any)
	labels, _ := a["labels"].(map[string]any)
	name, ok = a["name"].(string)
	if !ok {
		name, ok = labels["alertname"].(string)
	}
	if !ok || name == "" || name == "Watchdog" || name == "InfoInhibitor" {
		return "", "", false
	}
	s, _ := labels["severity"].(string)
	return name, strings.ToLower(s), true
}

// LocalClock is the local date and HH:MM in zone (an IANA name). False for an unknown zone.
func LocalClock(now time.Time, zone string) (day, hhmm string, ok bool) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", "", false
	}
	l := now.In(loc)
	return l.Format("2006-01-02"), l.Format("15:04"), true
}

// DigestDue is whether the digest is due: from `at` (HH:MM, local) until 3 h after it, in zone — a
// pod that was down at 08:00 still posts at 09:30, not at 23:00. day is the local date either way.
func DigestDue(now time.Time, at, zone string) (due bool, day string) {
	day, hhmm, ok := LocalClock(now, zone)
	if !ok {
		return false, ""
	}
	d := toMin(hhmm) - toMin(at)
	return d >= 0 && d < 180, day
}

func toMin(s string) int {
	var h, m int
	_, _ = fmt.Sscanf(s, "%2d:%2d", &h, &m)
	return h*60 + m
}
