package guards

import "regexp"

var (
	rootCauseRE = regexp.MustCompile(ci(`\*[^*]*Root Cause[^*]*\*`))
	// rcaHeadingRE is RCA_HEADINGS (utils/slack/blocks.ts): any ONE of the template's other headings.
	rcaHeadingRE = regexp.MustCompile(ci(`\*[^*]*(?:Recommended Actions|Impact|Evidence|Ruled Out|Confidence|TL;DR)[^*]*\*`))
)

// IsRCAResponse is isRcaResponse: does this answer want the RCA card? Root Cause is required, and
// the severity line or any second template heading must stand beside it, so prose that merely
// mentions a root cause is not dragged into the template.
func IsRCAResponse(text string) bool {
	return rootCauseRE.MatchString(text) && (severityRE.MatchString(units(text)) || rcaHeadingRE.MatchString(text))
}
