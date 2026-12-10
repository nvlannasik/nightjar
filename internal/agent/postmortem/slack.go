package postmortem

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
)

// The Slack card for a draft is laid out like the RCA: emoji section headers in Slack bold, built by
// code and not by the model. The Numbers line is NumbersOf, so Slack can no more carry an invented
// duration than the stored draft can; the prose comes from the assembled draft's own sections, and
// the full document lives on the dashboard, which is what the link is for.

var (
	ownerSuffix = regexp.MustCompile(sp + `*_\(draft — needs an owner\)_` + sp + `*$`)
	bullet      = regexp.MustCompile(`^` + sp + `*(?:[-*•]|\d+[.)])` + sp + `+`)
)

const groundingPrefix = "> ⚠️ Names not found in this incident's evidence: "

func ms(v *int64) string { return "`" + fmtMs(v) + "`" }

// numbered: `- a` / `* a` / `1. a` bullets become `1. a`, each without the per-item owner suffix.
func numbered(body string) string {
	lines := strings.Split(body, "\n")
	n := 0
	for i, l := range lines {
		if bullet.MatchString(l) {
			n++
			l = fmt.Sprintf("%d. %s", n, bullet.ReplaceAllString(l, ""))
		}
		lines[i] = ownerSuffix.ReplaceAllString(l, "")
	}
	return strings.Join(lines, "\n")
}

// groundingWarning is the line assemble writes under the title when the narrative names something no
// evidence holds, as JS `^> (…)$` over /m: a line is delimited by every JS line terminator.
func groundingWarning(md string) *string {
	for _, l := range regexp.MustCompile("[\n\r  ]").Split(md, -1) {
		if strings.HasPrefix(l, groundingPrefix) && len(l) > len(groundingPrefix) {
			w := l[2:]
			return &w
		}
	}
	return nil
}

type card struct {
	title   string
	parts   []string
	footer  string
	warning *string
}

func cardParts(f Facts, md string, link *string) card {
	i := f.Incident
	n := NumbersOf(f)
	sec := func(h string) string {
		if s := SectionOf(md, h); s != nil {
			return *s
		}
		return "_Not drafted._"
	}
	var footer string
	switch {
	case link == nil:
		footer = "_Draft not stored — the dashboard will not have it._"
	case strings.HasPrefix(*link, "http://") || strings.HasPrefix(*link, "https://"):
		footer = "🔗 <" + *link + "|Full draft on the dashboard> · _draft — review before sharing; action items need owners_"
	default:
		footer = "Full draft: `" + *link + "` · _draft — review before sharing; action items need owners_"
	}
	state := "🔥 Not marked resolved"
	if i.ResolvedAt != "" {
		state = "✅ Resolved"
	}
	raw := []string{
		fmt.Sprintf("`%s` · `%s` · %s", i.Alertname, orDash(i.Namespace, "cluster"), state),
		fmt.Sprintf("*⏱️ Numbers*\n• Time to RCA: %s · Time to mitigation: %s · Duration: %s\n• Related alerts: %d · Remediations: %d",
			ms(n.TimeToRcaMs), ms(n.TimeToMitigationMs), ms(n.DurationMs), n.RelatedAlerts, n.Remediations),
		"*⚡ Summary*\n" + sec("Summary"),
		"*📍 Root cause*\n" + sec("Root cause"),
		"*🔧 Action items*\n" + numbered(sec("Action items")),
	}
	parts := make([]string, len(raw))
	for k, p := range raw {
		parts[k] = blocks.ToMrkdwn(p)
	}
	return card{"📝 Postmortem draft — " + i.Alertname, parts, footer, groundingWarning(md)}
}

// SlackText is plain mrkdwn: the fallback when Slack refuses the blocks, and the notification text.
// link is the dashboard URL (absolute, from DASHBOARD_PUBLIC_URL), a bare path when no public URL is
// configured, or nil when the draft was not stored and there is nothing to link to.
func SlackText(f Facts, md string, link *string) string {
	c := cardParts(f, md, link)
	out := append([]string{"*📝 Postmortem draft* — " + c.parts[0]}, c.parts[1:]...)
	if c.warning != nil {
		out = append(out, *c.warning)
	}
	return strings.Join(append(out, c.footer), "\n\n")
}

// SlackBlocks is the RCA card's shape: a header, a divider after every section, the link in a
// context footer.
func SlackBlocks(f Facts, md string, link *string) []blocks.Block {
	c := cardParts(f, md, link)
	// A header's plain_text is capped at 150 characters by Slack, and an alertname is free text.
	title := []rune(c.title)
	if len(title) > 150 {
		title = title[:150]
	}
	out := []blocks.Block{blocks.Header(string(title)), blocks.Divider()}
	for _, p := range c.parts {
		out = append(out, blocks.Section(p)...)
		out = append(out, blocks.Divider())
	}
	if c.warning != nil {
		out = append(out, blocks.Context(*c.warning))
	}
	return append(out, blocks.Context(c.footer))
}
