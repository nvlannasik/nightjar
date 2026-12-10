package rcatext

import "testing"

// Expectations from TS extractSection: the non-u class holds only the high surrogates D83D and
// D83E, so a heading led by U+1F400..U+1FBFF ends the section above it and U+1FC00 does not.
func TestSectionBoundaryEmojiRange(t *testing.T) {
	for _, c := range []struct {
		r    rune
		want string
	}{
		{0x1F3FF, "body\n*\U0001F3FF X*\nmore"},
		{0x1F400, "body"},
		{0x1FBFF, "body"},
		{0x1FC00, "body\n*\U0001FC00 X*\nmore"},
		{0x1FFFF, "body\n*\U0001FFFF X*\nmore"},
	} {
		if got, _ := ExtractSection("*📍 Root Cause*\nbody\n*"+string(c.r)+" X*\nmore", "Root Cause"); got != c.want {
			t.Errorf("U+%X: %q, want %q", c.r, got, c.want)
		}
	}
}
