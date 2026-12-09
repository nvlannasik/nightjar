package guards

import (
	"regexp"
)

// sectionBoundary is where the next RCA section heading starts: `\n *<emoji>…*`. The TS class is
// written as emoji in a regex WITHOUT the u flag, so JS reads it as UTF-16 units: ⚡ ⚠ and U+FE0F,
// plus the high surrogates D83D and D83E, which stand for every character in U+1F400–U+1FBFF (D83F, U+1FC00 up, is not in the class). A heading
// led by any of those (🚀 as much as 📍) ends the section above it, so the class here is that range.
var sectionBoundary = regexp.MustCompile(`\n[ \t]*\*[\x{1F400}-\x{1FBFF}\x{26A1}\x{26A0}\x{FE0F}][^*]*\*`)

// TODO(3d): 3d exports one shared extractSection (and parseSeverity); this copy and the test-only one in
// internal/agent/investigation/skills/real_test.go are then deleted.
//
// extractSection is the body of the RCA section whose heading contains label (blocks.ts
// extractSection, which 3d owns the rest of): from the heading's line to the next heading, trimmed.
// `[ \t]*` before the newline is not cosmetic: two trailing spaces are markdown's hard break, and the
// model writes the heading that way. The JS lookahead becomes "cut at the first boundary".
func extractSection(text, label string) string {
	m := regexp.MustCompile(`\*[^*]*` + ci(regexp.QuoteMeta(label)) + `[^*]*\*[ \t]*\n`).FindStringIndex(text)
	if m == nil {
		return ""
	}
	rest := text[m[1]:]
	if b := sectionBoundary.FindStringIndex(rest); b != nil {
		rest = rest[:b[0]]
	}
	return jsTrim(rest)
}
