package loop

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// ImageGapRepo, ImageGapNotice and StripOffer are ported from agent/remediation/{evidence-refusals,
// proposal}.ts, which 3e owns whole. They are here because the answer gates call them; 3e may move
// them, not change them.

const notSpace = "[^" + jsstr.SpaceClass + "]"

var (
	pullFailureRE = regexp.MustCompile(`(?i:imagepullbackoff|errimagepull|invalidimagename|manifest unknown)|(?i:manifest for) ` + notSpace + `+ (?i:not found)`)
	// imageRefRE is IMAGE_REF /gi: a quoted "image" field, or `image: ref` / `image=ref` prose.
	imageRefRE = regexp.MustCompile(`(?i:"image")` + sp + `*:` + sp + `*"([^"` + jsstr.SpaceClass + `]+:[^"` + jsstr.SpaceClass + `]+)"` +
		`|\b(?i:image)[:=]?` + sp + `+([a-zA-Z0-9][^` + jsstr.SpaceClass + `"',)]*:[a-zA-Z0-9._-]+)`)
)

func repoOf(ref string) string {
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		return ref[:colon]
	}
	return ref
}

// ImageGapRepo is the repository whose only named tag is the broken one, or "" when the answer is
// fine. Driven by the EVIDENCE: the failing reference is read out of tool output that also carries a
// pull failure. A registry port is why the repo splits at the last colon after the last slash.
func ImageGapRepo(answer, observed string) string {
	if !pullFailureRE.MatchString(observed) {
		return ""
	}
	var failing []string
	seen := map[string]bool{}
	for _, m := range imageRefRE.FindAllStringSubmatch(observed, -1) {
		ref := m[1]
		if ref == "" {
			ref = m[2]
		}
		if ref != "" && !seen[ref] {
			seen[ref] = true
			failing = append(failing, ref)
		}
	}
	for _, ref := range failing {
		repo := repoOf(ref)
		if repo == ref {
			continue // no tag to compare
		}
		tagRE := regexp.MustCompile(regexp.QuoteMeta(repo) + `:([a-zA-Z0-9._-]+)`)
		tags := map[string]bool{}
		for _, t := range tagRE.FindAllStringSubmatch(answer, -1) {
			tags[t[1]] = true
		}
		// Names the broken tag and nothing else for that repo — including naming no tag at all.
		other := false
		for t := range tags {
			if repo+":"+t != ref {
				other = true
			}
		}
		if len(tags) <= 1 && !other {
			return repo
		}
	}
	return ""
}

// ImageGapNotice is what the model gets for the image-gap round.
const ImageGapNotice = "[EVIDENCE GAP — you named the image that is FAILING and no image that works, so there is nothing " +
	"for a remediation to set. The working tag is almost certainly still on this cluster: a rollout to a " +
	"bad tag does not delete the ReplicaSet it replaced. Call `k8s_list_replicasets` for this workload and " +
	"read the image off the one whose pods are still running, or `k8s_get_resource` on the HelmRelease if " +
	"it is Flux-managed. Then name that tag in the answer in full `registry/repo:tag` form. If you look and " +
	"the previous ReplicaSet is gone, say so — that is a finding, and it is why no rollback target exists.]"

var (
	offerLineRE   = regexp.MustCompile(`^[ \t]*[*_` + "`" + `]*\[(?i:offer)\][*_` + "`" + `]*[ \t]*(.*)$`)
	namesObjectRE = regexp.MustCompile("`[^`\n]*/[^`\n]*`")
	manyNewlines  = regexp.MustCompile(`\n{3,}`)
)

// offerLines splits at every JS line terminator, keeping each one: the /m anchors and the `.` of the
// OFFER_LINE regexp see lines the way JS does (\r,   and   end one too).
func offerLines(s string) (lines, terms []string) {
	start := 0
	for i, r := range s {
		if r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 {
			lines = append(lines, s[start:i])
			terms = append(terms, string(r))
			start = i + len(string(r))
		}
	}
	return append(lines, s[start:]), append(terms, "")
}

// ParseOffer is the "[OFFER] <action> `namespace/Kind/name`" line a reply ends with when it puts ONE change
// on the table, "" when there is none. Emphasis is tolerated; the target must be backticked and hold a slash.
func ParseOffer(reply string) string {
	lines, _ := offerLines(reply)
	for _, l := range lines {
		if m := offerLineRE.FindStringSubmatch(l); m != nil {
			if line := jsstr.Trim(m[1]); namesObjectRE.MatchString(line) {
				return line
			}
		}
	}
	return ""
}

// StripOffer is the reply as Slack should see it: the [OFFER] line is for the gate, never a reader.
// A reply that is nothing BUT the marker is restated in words, as Slack rejects empty text.
func StripOffer(reply string) string {
	lines, terms := offerLines(reply)
	var b strings.Builder
	for i, l := range lines {
		if !offerLineRE.MatchString(l) {
			b.WriteString(l)
		}
		b.WriteString(terms[i])
	}
	if text := jsstr.Trim(manyNewlines.ReplaceAllString(b.String(), "\n\n")); text != "" {
		return text
	}
	if offer := ParseOffer(reply); offer != "" {
		return "Proposed: " + offer + "."
	}
	return reply
}
