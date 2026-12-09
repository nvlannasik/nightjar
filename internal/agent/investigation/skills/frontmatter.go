// Package skills loads the shipped playbooks and selects them per investigation. The rules are the
// TypeScript agent's, case for case: a malformed skill is a pod that refuses to start, never an
// agent that investigates correctly and answers in a shape nothing downstream can parse.
package skills

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
)

// Frontmatter is a flat `key: value` block plus the body after it.
type Frontmatter struct {
	Keys  map[string]string
	Order []string // key names in file order, so "unknown key" names the first offender
	Body  string
}

// jsTrim is String.prototype.trim: Unicode space plus BOM, but not U+0085.
func jsTrim(s string) string { return strings.TrimFunc(s, jsSpace) }

func jsSpace(r rune) bool { return r != 0x85 && (unicode.IsSpace(r) || r == 0xfeff) }

// len16 is JS `.length`: UTF-16 code units.
func len16(s string) int {
	n := 0
	for _, r := range s {
		n += len(utf16.Encode([]rune{r}))
	}
	return n
}

// cut16 is JS `s.slice(0, n)`, except that it never splits a surrogate pair: it cuts before it.
func cut16(s string, n int) string {
	used := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if used+w > n {
			return s[:i]
		}
		used += w
	}
	return s
}

// ParseFrontmatter hand-parses the block, deliberately unforgiving: every rejection is a file that
// would otherwise load as a silently different skill. file only names the offender.
func ParseFrontmatter(text, file string) (Frontmatter, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if jsTrim(lines[0]) != "---" {
		return Frontmatter{}, fmt.Errorf(`%s: expected "---" on the first line`, file)
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			end = i
			break
		}
	}
	if end == -1 {
		return Frontmatter{}, fmt.Errorf(`%s: frontmatter is not closed by a "---" line`, file)
	}
	fm := Frontmatter{Keys: map[string]string{}}
	for i := 1; i < end; i++ {
		line := lines[i]
		if jsTrim(line) == "" {
			continue
		}
		colon := strings.Index(line, ":") // first colon: a `when` pattern may contain one
		if colon == -1 {
			return Frontmatter{}, fmt.Errorf(`%s: line %d is not "key: value" — %s`, file, i+1, jsQuote(line))
		}
		key := jsTrim(line[:colon])
		if _, dup := fm.Keys[key]; dup {
			return Frontmatter{}, fmt.Errorf(`%s: duplicate key "%s"`, file, key)
		}
		fm.Keys[key] = jsTrim(line[colon+1:])
		fm.Order = append(fm.Order, key)
	}
	fm.Body = jsTrim(strings.Join(lines[end+1:], "\n")) // only the first closing delimiter counts
	return fm, nil
}

// jsQuote renders s the way JSON.stringify does for the characters a frontmatter line can hold.
func jsQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
