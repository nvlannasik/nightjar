package guards

import (
	"regexp"
	"strings"
)

const (
	bt   = "`"
	nl4  = `[^\n\r\x{2028}\x{2029}]` // a JS `.`
	logG = `(?:container |pod |application |app |worker )?logs?(?:` + `\s+(?:lines?|entries|output|data))?`
	// the label, up to and including the optional `[` before the level word (JS /i, ASCII)
	confLabel = `confidence(?:` + `\s+level)?[^a-zA-Z\n]{0,10}[:` + bt + `]\s*(?:[` + bt + `*]\s*){0,2}\[?`
)

func jsRE(p string) string { return strings.ReplaceAll(p, `\s`, sp) }

var (
	// The optional `(?:📈\s*)?` prefix only moves the match start, so it is not spelled.
	confidenceRE = regexp.MustCompile(ci(jsRE(confLabel + `(high|medium|low)\]?\b`)))
	highLineRE   = regexp.MustCompile(ci(jsRE(`\A(` + nl4 + `*?` + confLabel + `)high(\]?[` + bt + `*]?)` + `[^\n]*`)))
	ratedLineRE  = regexp.MustCompile(ci(jsRE(`\A(` + nl4 + `*?` + confLabel + `)(?:high|medium)(\]?[` + bt + `*]?)` + `[^\n]*`)))

	evidenceGap = func() []*regexp.Regexp {
		l := jsRE(logG)
		var out []*regexp.Regexp
		for _, p := range []string{
			`\b(?:no|zero)\s+` + l + `\b`,
			`\b` + l + `\b[^.\n]{0,40}\b(?:unavailable|not available|inaccessible|empty|missing|absent|not retained)\b`,
			`\b` + l + `\b[^.\n]{0,40}\breturned\s+(?:no|nothing|zero)\b`,
			`\b(?:could not|couldn'?t|unable to|failed to)\s+(?:\w+\s+){0,2}(?:retrieve|fetch|read|obtain|access|collect)\b[^.\n]{0,30}\b` + l + `\b`,
			`\b(?:produced|emitted|wrote|generated)\s+(?:no|zero)\s+(?:` + l + `|output)\b`,
			`\btidak ada\s+(?:\w+\s+){0,2}log\b|\blog[^.\n]{0,30}\b(?:tidak tersedia|kosong|nihil)\b`,
		} {
			out = append(out, regexp.MustCompile(ci(jsRE(p))))
		}
		return out
	}()
)

// ParseConfidence is the RCA's confidence level: "high" | "medium" | "low" | "unknown".
func ParseConfidence(rca string) string {
	m := confidenceRE.FindStringSubmatch(units(rca))
	if m == nil {
		return "unknown"
	}
	return strings.ToLower(m[1])
}

const (
	cappedReason  = "the answer states the logs behind it were not available"
	unboundReason = "no cluster label — Kubernetes was not read"
)

// AdmitsLogGap: does the answer say the log source yielded nothing?
func AdmitsLogGap(answer string) bool {
	u := units(answer)
	for _, re := range evidenceGap {
		if re.MatchString(u) {
			return true
		}
	}
	return false
}

// CapConfidence settles "the logs were not available" against "Confidence: High": the level word
// becomes Medium and the rest of its line goes. Only when no log tool returned lines this run.
func CapConfidence(answer string, sawLogLines bool) (string, bool) {
	if sawLogLines || ParseConfidence(answer) != "high" || !AdmitsLogGap(answer) {
		return answer, false
	}
	return replaceRated(answer, highLineRE, "Medium", cappedReason), true
}

// CapForUnboundCluster: an alert with no usable cluster label ran with no Kubernetes, so its
// answer cannot be more than Low. As in TS the line rewrite may find nothing to swap while the cap
// is still reported.
func CapForUnboundCluster(answer string) (string, bool) {
	if l := ParseConfidence(answer); l != "high" && l != "medium" {
		return answer, false
	}
	return replaceRated(answer, ratedLineRE, "Low", unboundReason), true
}

// replaceRated is JS `answer.replace(LINE_RE, "$1<level>$2 — <reason>")` for an `im` regexp whose
// lines end at any JS line terminator: the first line, in order, that the anchored re matches.
func replaceRated(answer string, re *regexp.Regexp, level, reason string) string {
	u, at := unitsIdx(answer)
	for _, st := range lineStarts(u) {
		m := re.FindStringSubmatchIndex(u[st:])
		if m == nil {
			continue
		}
		g1 := answer[at(st+m[2]):at(st+m[3])]
		g2 := answer[at(st+m[4]):at(st+m[5])]
		return answer[:at(st)] + g1 + level + g2 + " — " + reason + answer[at(st+m[1]):]
	}
	return answer
}
