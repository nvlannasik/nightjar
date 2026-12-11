package digest

import (
	"fmt"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

func hostLines(d DigestData) []string {
	if d.Hosts == nil {
		return nil
	}
	lines := []string{"", "*🖥️ Hosts* _(lowest available in 24 h · biggest memory change in 24 h · root disk)_"}
	order := append([]HostDigest(nil), d.Hosts...)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if x, y := len(a.Attention), len(b.Attention); x != y {
			return x > y
		}
		if x, y := ratio(a), ratio(b); x != y {
			return x < y
		}
		return collate(a.Name, b.Name) < 0
	})
	for _, h := range order {
		if h.CoverHours == 0 && h.AvailableNow == nil {
			lines = append(lines, fmt.Sprintf("• `%s` — no history yet", h.Name))
			continue
		}
		warn := ""
		if len(h.Attention) > 0 {
			warn = "⚠️ "
		}
		lines = append(lines, fmt.Sprintf("• %s`%s` — %s", warn, h.Name, strings.Join(hostParts(h), " · ")))
		for _, a := range h.Attention {
			lines = append(lines, "    ↳ "+a)
		}
	}
	return lines
}

func hostParts(h HostDigest) []string {
	var parts []string
	if l := h.Lowest24h; l != nil {
		of := ""
		if h.Total != nil && *h.Total != 0 {
			of = " of " + vm.Mi(*h.Total)
		}
		parts = append(parts, "low "+vm.Mi(l.Available)+of)
	}
	if m := h.TopMover; m != nil {
		w := ""
		if m.Where != "" && m.Where != m.Name {
			w = " (" + m.Where + ")"
		}
		parts = append(parts, fmt.Sprintf("%s%s %s → %s", m.Name, w, m.Change, m.End))
	}
	if k := h.Disk; k != nil {
		when := ""
		if h.Kubernetes && k.DaysToPressure != nil {
			when = ", DiskPressure in ~" + vm.Num(*k.DaysToPressure) + " d"
		} else if !h.Kubernetes && k.DaysToFull != nil {
			when = ", full in ~" + vm.Num(*k.DaysToFull) + " d"
		}
		parts = append(parts, fmt.Sprintf("disk %s%%%s", vm.Num(k.UsedPercentNow), when))
	}
	if h.CoverHours < 24 {
		parts = append(parts, "_"+vm.Num(h.CoverHours)+" h of history_")
	}
	return parts
}

func firingLines(d DigestData) []string {
	if d.Firing == nil {
		return nil
	}
	lines := []string{"", "*🔥 Firing now*"}
	if len(d.Firing) == 0 {
		lines = append(lines, "• nothing")
	}
	for _, f := range head(d.Firing, 10) {
		sev := ""
		if f.Severity != nil && *f.Severity != "" {
			sev = " _(" + *f.Severity + ")_"
		}
		lines = append(lines, fmt.Sprintf("• `%s` × %d%s", f.Name, f.Count, sev))
	}
	if len(d.Firing) > 10 {
		lines = append(lines, fmt.Sprintf("• … and %d more", len(d.Firing)-10))
	}
	return lines
}

func controlPlaneLines(d DigestData) []string {
	cp := d.ControlPlane
	if cp == nil {
		return nil
	}
	lines := []string{"", "*🎛️ Control plane* _(leader roles · API watches · API server memory · lowest available in 24 h)_"}
	for _, r := range cp.Rows {
		role := "no leader role"
		if len(r.Roles) > 0 {
			role = strings.Join(r.Roles, ", ")
		}
		parts := []string{role}
		if r.Watches != nil {
			parts = append(parts, vm.Num(*r.Watches)+" watches")
		}
		if r.APIServerMem != "" {
			parts = append(parts, "apiserver "+r.APIServerMem)
		}
		if r.Lowest24h != "" {
			of := ""
			if r.Total != "" {
				of = " of " + r.Total
			}
			parts = append(parts, "low "+r.Lowest24h+of)
		} else if r.Available != "" {
			parts = append(parts, r.Available+" available")
		}
		lines = append(lines, fmt.Sprintf("• `%s` — %s", r.Node, strings.Join(parts, " · ")))
	}
	for _, f := range cp.Findings {
		lines = append(lines, "    ↳ "+f)
	}
	return lines
}

func gitopsLines(d DigestData) []string {
	g := d.Gitops
	if g == nil {
		return nil
	}
	lines := []string{"", "*🔄 GitOps (Flux)*"}
	if len(g.NotReady) == 0 {
		susp := ""
		if g.Suspended != 0 {
			susp = fmt.Sprintf(" (%d suspended)", g.Suspended)
		}
		return append(lines, fmt.Sprintf("• all %d HelmReleases and %d Kustomizations Ready%s", g.HelmReleases, g.Kustomizations, susp))
	}
	for _, o := range head(g.NotReady, 8) {
		since, msg, ready := "", "", "unknown"
		if o.Since != nil {
			since = fmt.Sprintf(" since %s (%s)", o.Since.UTC().Format("2006-01-02"), daysAgo(*o.Since, d.Now))
		}
		if o.Message != nil && *o.Message != "" {
			msg = ": " + jsstr.Cut16(wsRun.ReplaceAllString(*o.Message, " "), 140)
		}
		if o.Ready != nil {
			ready = *o.Ready
		}
		lines = append(lines, fmt.Sprintf("• ⚠️ %s `%s/%s` — Ready=%s%s%s", o.Kind, o.Namespace, o.Name, ready, since, msg))
	}
	if len(g.NotReady) > 8 {
		lines = append(lines, fmt.Sprintf("• … and %d more", len(g.NotReady)-8))
	}
	return append(lines, "    ↳ a Git change to these is not applied until they are Ready again")
}

// collate approximates ICU's localeCompare for host names: case-insensitive first, lowercase before
// uppercase on a tie, and punctuation (_ - .) before digits before letters.
func collate(a, b string) int {
	if c := strings.Compare(collKey(a), collKey(b)); c != 0 {
		return c
	}
	return -strings.Compare(a, b) // 'a' (97) after 'A' (65) in bytes; ICU puts lowercase first
}

func collKey(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '_':
			return 1
		case r == '-':
			return 2
		case r == '.':
			return 3
		case r >= 'A' && r <= 'Z':
			return r + 32
		}
		return r
	}, s)
}
