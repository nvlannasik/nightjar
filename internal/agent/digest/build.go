// Package digest is the daily health digest (TS agent/digest + app/digest): what on-call should look
// at before anything pages, built by code from host history, incident memory, Alertmanager and Flux
// with no LLM in it. A source that could not be read is said to be unread, never shown as fine.
package digest

import (
	"fmt"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"strings"
	"time"
)

// IncidentCount is one alert group's investigations. Resolved, Quick, MedianMinutes and Acted feed
// TuningHint: resolved ones, those cleared within 30 min, median minutes alert start to resolve
// (nil = none resolved), and how many ended in an applied fix.
type IncidentCount struct {
	Alertname     string  `json:"alertname"`
	Namespace     *string `json:"namespace"`
	Cluster       *string `json:"cluster"`
	Count         int     `json:"count"`
	Open          int     `json:"open"`
	Resolved      int     `json:"resolved,omitempty"`
	Quick         int     `json:"quick,omitempty"`
	MedianMinutes *int    `json:"medianMinutes,omitempty"`
	Acted         int     `json:"acted,omitempty"`
}

// FiringAlert is an Alertmanager alert name with its count and highest severity (nil = none seen).
type FiringAlert struct {
	Name     string  `json:"name"`
	Count    int     `json:"count"`
	Severity *string `json:"severity"`
}

// DigestData is everything the digest says. A nil slice or pointer is a source that was not read; an
// empty non-nil slice is a source that was read and had nothing (the AlertState unknown != none rule).
type DigestData struct {
	Day          string            `json:"day"`
	Now          time.Time         `json:"now"`
	Hosts        []HostDigest      `json:"hosts"`
	Incidents24h []IncidentCount   `json:"incidents24h"`
	Repeat7d     []IncidentCount   `json:"repeat7d"`
	OpenTotal    *int              `json:"openTotal"`
	Firing       []FiringAlert     `json:"firing"`
	Gitops       *FluxDigest       `json:"gitops"`
	ControlPlane *vm.BalanceReport `json:"controlPlane,omitempty"`
	Unread       []string          `json:"unread"`
}

func duration(min int) string {
	if min < 90 {
		return fmt.Sprintf("%d min", min)
	}
	return vm.Num(vm.JSRound(float64(min)/60*10)/10) + " h"
}

// TuningHint reads what a noisy alert's week says about its RULE: clearing by itself and never
// fixed pages for noise; staying open is a cause still there; fixed and back is a fix that does not
// hold. False when the week says nothing clear.
func TuningHint(c IncidentCount) (string, bool) {
	median := -1
	if c.MedianMinutes != nil {
		median = *c.MedianMinutes
	}
	if c.Resolved >= 3 && float64(c.Quick)/float64(c.Resolved) >= 0.7 && c.Acted == 0 && median >= 0 && median < 30 {
		return fmt.Sprintf("%d of %d cleared within 30 min on their own (median %s) and none led to a fix — lengthen the rule's `for:` (or raise its threshold) so it pages for what stays", c.Quick, c.Resolved, duration(median)), true
	}
	if median >= 120 || c.Open >= 2 {
		what := fmt.Sprintf("%d still open", c.Open)
		if median >= 0 {
			what = "median " + duration(median) + " from firing to resolved"
		}
		return what + " — a cause still there; fix the cause, the rule is doing its job", true
	}
	if c.Acted >= 2 {
		return fmt.Sprintf("%d of them ended in an applied fix and it came back — the fix does not hold", c.Acted), true
	}
	return "", false
}

func daysAgo(d, now time.Time) string {
	h := float64(now.Sub(d).Milliseconds()) / 3_600_000
	if h < 48 {
		return vm.Num(max(1, vm.JSRound(h))) + " h"
	}
	return vm.Num(vm.JSRound(h/24)) + " d"
}

func where(c IncidentCount) string {
	var parts []string
	for _, p := range []*string{c.Cluster, c.Namespace} {
		if p != nil && *p != "" {
			parts = append(parts, *p)
		}
	}
	if len(parts) == 0 {
		return "cluster-wide"
	}
	return strings.Join(parts, "/")
}

func ratio(h HostDigest) float64 {
	if h.Lowest24h != nil && h.Total != nil && *h.Total != 0 {
		return h.Lowest24h.Available / *h.Total
	}
	return 1
}

// RenderDigest is the digest as Slack mrkdwn: single-asterisk bold, bullets, no headings.
func RenderDigest(d DigestData) string {
	lines := []string{fmt.Sprintf("*🩺 Daily health — %s*", d.Day)}
	if s := summary(d); s != "" {
		lines = append(lines, s)
	}
	lines = append(lines, hostLines(d)...)
	lines = append(lines, firingLines(d)...)
	lines = append(lines, controlPlaneLines(d)...)
	lines = append(lines, gitopsLines(d)...)
	if d.Incidents24h != nil {
		lines = append(lines, "", "*📟 Last 24 h*")
		if len(d.Incidents24h) == 0 {
			lines = append(lines, "• no investigations")
		}
		for _, c := range head(d.Incidents24h, 8) {
			open := ""
			if c.Open != 0 {
				open = fmt.Sprintf(", %d still open", c.Open)
			}
			lines = append(lines, fmt.Sprintf("• `%s` in %s — %d×%s", c.Alertname, where(c), c.Count, open))
		}
	}
	if len(d.Repeat7d) > 0 {
		lines = append(lines, "", "*🔁 Noisy this week* _(investigated 3+ times in 7 days — a rule to tune, or a cause still there)_")
		for _, c := range head(d.Repeat7d, 5) {
			lines = append(lines, fmt.Sprintf("• `%s` in %s — %d×", c.Alertname, where(c), c.Count))
			if h, ok := TuningHint(c); ok {
				lines = append(lines, "    ↳ "+h)
			}
		}
	}
	if len(d.Unread) > 0 {
		lines = append(lines, "", fmt.Sprintf("❔ *Not read:* %s — those sections are missing, not empty.", strings.Join(d.Unread, "; ")))
	}
	return strings.Join(lines, "\n")
}

func head[T any](xs []T, n int) []T {
	if len(xs) > n {
		return xs[:n]
	}
	return xs
}

func summary(d DigestData) string {
	var s []string
	for _, part := range []string{hostsSummary(d), firingSummary(d), controlPlaneSummary(d), fluxSummary(d), incidentsSummary(d)} {
		if part != "" {
			s = append(s, part)
		}
	}
	if d.OpenTotal != nil {
		s = append(s, fmt.Sprintf("%d incidents open", *d.OpenTotal))
	}
	return strings.Join(s, " · ")
}

func hostsSummary(d DigestData) string {
	if d.Hosts == nil {
		return ""
	}
	need := 0
	for _, h := range d.Hosts {
		if len(h.Attention) > 0 {
			need++
		}
	}
	if need > 0 {
		return fmt.Sprintf("%d of %d hosts need a look", need, len(d.Hosts))
	}
	return fmt.Sprintf("%d hosts, none need a look", len(d.Hosts))
}

func firingSummary(d DigestData) string {
	if d.Firing == nil {
		return ""
	}
	n := 0
	for _, f := range d.Firing {
		n += f.Count
	}
	if len(d.Firing) == 0 {
		return "nothing firing"
	}
	return fmt.Sprintf("%d alerts firing", n)
}

func controlPlaneSummary(d DigestData) string {
	if d.ControlPlane != nil {
		for _, f := range d.ControlPlane.Findings {
			if strings.HasPrefix(f, "⚠️") {
				return "control plane unbalanced"
			}
		}
	}
	return ""
}

func fluxSummary(d DigestData) string {
	g := d.Gitops
	if g == nil || len(g.NotReady) == 0 {
		return ""
	}
	if len(g.NotReady) == 1 {
		return "1 Flux object not Ready"
	}
	return fmt.Sprintf("%d Flux objects not Ready", len(g.NotReady))
}

func incidentsSummary(d DigestData) string {
	if d.Incidents24h == nil {
		return ""
	}
	n := 0
	for _, c := range d.Incidents24h {
		n += c.Count
	}
	return fmt.Sprintf("%d investigations in 24 h", n)
}
