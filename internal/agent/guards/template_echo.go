package guards

import (
	"regexp"
	"strings"
)

// placeholderRE is PLACEHOLDER: a bracket's whole content must be one of OUR template slots.
var placeholderRE = regexp.MustCompile(ci(jsRE(`\A(?:` + strings.Join([]string{
	`symptom`, `why step \d+ happened`, `what the alert fired on[^\]]*`, `what you cannot see[^\]]*`,
	`fact(?:\s*\d+)?`, `hypothesis(?:\s*\d+)?`, `what the tool output shows[^\]]*`, `another one`, `what you considered`,
	`the tool result that excludes it`, `specific reason from tool result`,
	`level`, `emoji`, `one sentence:[^\]]*`, `safe to execute now[^\]]*`, `fix within hours/days`, `architectural or process change[^\]]*`,
}, "|") + `)\z`)))

var (
	bracketRE = regexp.MustCompile(`\[([^\]\n]{1,160})\]`)
	echoLead  = regexp.MustCompile(`\A([ \t]*(?:\d+\.|•|⛔)?[ \t]*)[—–-][ \t]*`)
	spaceRun  = regexp.MustCompile(`[ \t]{2,}`)
)

// StripTemplateEcho deletes the RCA template's own placeholders when the model printed them instead
// of filling them. Only a bracket whose whole content is a placeholder we ship goes.
func StripTemplateEcho(rca string) (string, int) {
	dropped := 0
	lines := strings.Split(rca, "\n")
	for i, line := range lines {
		u, at := unitsIdx(line)
		var b strings.Builder
		last, hit := 0, false
		for _, m := range bracketRE.FindAllStringSubmatchIndex(u, -1) {
			if !placeholderRE.MatchString(jsTrim(line[at(m[2]):at(m[3])])) {
				continue
			}
			dropped++
			hit = true
			b.WriteString(line[last:at(m[0])])
			last = at(m[1])
		}
		if !hit {
			continue
		}
		b.WriteString(line[last:])
		cleaned := b.String()
		if m := echoLead.FindStringSubmatchIndex(cleaned); m != nil {
			cleaned = cleaned[m[2]:m[3]] + cleaned[m[1]:]
		}
		lines[i] = trimEndJS(spaceRun.ReplaceAllString(cleaned, " "))
	}
	if dropped == 0 {
		return rca, 0
	}
	return strings.Join(lines, "\n"), dropped
}
