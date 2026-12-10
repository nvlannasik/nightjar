package blocks

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The RCA sections that are really lists, as Block Kit tables: Evidence and Recommended Actions
// (port of utils/slack/rca-tables.ts). The cells are rich_text, not raw_text, so a backticked
// resource name stays in code style. Each builder answers ok=false whenever the section is not
// clearly a list of findings, and the caller keeps the bullet list.

const (
	emptyCellText = "—"
	maxRows       = 50   // Slack allows 100; fifty findings is a report, not a card
	maxCellChars  = 1500 // ours, in UTF-16 units
	ws            = jsstr.SpaceClass
)

var codeRE = regexp.MustCompile("`[^`]+`")

// ToSpans is toSpans: our mrkdwn subset as rich_text spans. `code` is consumed first (a backticked
// name may hold underscores); the italic close must not be followed by a word character and the
// open one not preceded by one, so `shop_api_v2` in prose stays plain. Never an empty span.
func ToSpans(text string) []Block {
	var out []Block
	for _, p := range splitKeeping(text, codeRE.FindAllStringIndex(text, -1)) {
		if p == "" {
			continue
		}
		if jsstr.Len16(p) > 2 && strings.HasPrefix(p, "`") && strings.HasSuffix(p, "`") {
			out = append(out, span(p[1:len(p)-1], "code"))
			continue
		}
		for _, bit := range splitKeeping(p, emphasisRuns(p)) {
			switch {
			case bit == "":
			case jsstr.Len16(bit) > 2 && strings.HasPrefix(bit, "*") && strings.HasSuffix(bit, "*"):
				out = append(out, span(bit[1:len(bit)-1], "bold"))
			case jsstr.Len16(bit) > 2 && strings.HasPrefix(bit, "_") && strings.HasSuffix(bit, "_"):
				out = append(out, span(bit[1:len(bit)-1], "italic"))
			default:
				out = append(out, span(bit, ""))
			}
		}
	}
	kept := out[:0]
	for _, sp := range out {
		if sp[1].Val != "" {
			kept = append(kept, sp)
		}
	}
	if len(kept) > 0 {
		return kept
	}
	if text == "" {
		text = emptyCellText
	}
	return []Block{span(text, "")}
}

func span(text, style string) Block {
	b := Block{{"type", "text"}, {"text", text}}
	if style != "" {
		b = append(b, Field{"style", Block{{style, true}}})
	}
	return b
}

// splitKeeping is JS split with a capture group: the text between matches and the matches, in order.
func splitKeeping(s string, matches [][]int) []string {
	var out []string
	at := 0
	for _, m := range matches {
		out = append(out, s[at:m[0]], s[m[0]:m[1]])
		at = m[1]
	}
	return append(out, s[at:])
}

func isWord(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// emphasisRuns finds what /(\*[^*\n]+\*|(?<!\w)_[^\n]+?_(?!\w))/g matches, left to right. RE2 has no
// lookaround, so the two alternatives are scanned by hand.
func emphasisRuns(s string) [][]int {
	var out [][]int
	for i := 0; i < len(s); {
		end := -1
		switch s[i] {
		case '*':
			end = boldEnd(s, i)
		case '_':
			if i == 0 || !isWord(s[i-1]) {
				end = italicEnd(s, i)
			}
		}
		if end < 0 {
			i++
			continue
		}
		out = append(out, []int{i, end})
		i = end
	}
	return out
}

// boldEnd: `*` + one or more of [^*\n] + `*`.
func boldEnd(s string, i int) int {
	j := strings.IndexAny(s[i+1:], "*\n")
	if j > 0 && s[i+1+j] == '*' {
		return i + 1 + j + 1
	}
	return -1
}

// italicEnd: `_` + the shortest [^\n]+ that ends on a `_` not followed by a word character.
func italicEnd(s string, i int) int {
	for e := i + 2; e < len(s); e++ {
		if s[e-1] == '\n' {
			return -1
		}
		if s[e] == '_' && (e+1 == len(s) || !isWord(s[e+1])) {
			return e + 1
		}
	}
	return -1
}

var (
	// SOURCE: ` — _tool_name_ …`; the discriminator is the snake_case tool right after the dash, not
	// what ends the line. `.` here is JS's: no line terminators.
	sourceRE = regexp.MustCompile(`[` + ws + `]+[—–][` + ws + `]+(_?[a-zA-Z][a-zA-Z0-9.]*(?:_[a-zA-Z0-9.]+)+_?\b[^\n\r\x{2028}\x{2029}]*)$`)
	bulletRE = regexp.MustCompile(`^[ \t]*(?:[•*\-–]|[0-9]+\.)[ \t]*`)
	rungRE   = regexp.MustCompile(jsstr.CaseFoldASCII(`^\*{0,2}[` + ws + `]*(Immediate|Short[-` + ws + `]?term|Long[-` + ws + `]?term)[` + ws + `]*:?[` + ws + `]*\*{0,2}[` + ws + `]*:?[` + ws + `]*`))
)

// items is one ITEM per row: INDENTATION decides, not the marker. A line starts a new item only when
// it is marked and sits no deeper than the item it would follow; the first line always opens one.
func items(text string) []string {
	var out []string
	openedAt := 0
	for _, raw := range strings.Split(text, "\n") {
		if jsstr.Trim(raw) == "" {
			continue
		}
		indent := jsstr.Len16(raw) - jsstr.Len16(strings.TrimLeftFunc(raw, jsstr.IsSpace))
		t := jsstr.Trim(bulletRE.ReplaceAllString(raw, ""))
		if len(out) == 0 || bulletRE.MatchString(raw) && indent <= openedAt {
			out = append(out, t)
			openedAt = indent
		} else {
			out[len(out)-1] += " " + t
		}
	}
	return out
}

// cellText fills a blank cell: Slack rejects a rich_text element with no text, and the rejection
// costs the whole message (live 2026-09-25, two RCAs posted as plain text).
func cellText(text string) string {
	if t := jsstr.Trim(text); t != "" {
		return t
	}
	return emptyCellText
}

func head(label string) Block { return Block{{"type", "raw_text"}, {"text", label}} }

func cell(text string) Block {
	return Block{{"type", "rich_text"}, {"elements", []Block{{{"type", "rich_text_section"}, {"elements", ToSpans(cellText(text))}}}}}
}

// hasEmptyCell is the last line of defence before a card is built: a fill and a check are not
// redundant when being wrong costs the whole answer.
func hasEmptyCell(rows [][2]string) bool {
	for _, r := range rows {
		if cellText(r[0]) == "" || cellText(r[1]) == "" {
			return true
		}
	}
	return false
}

// EvidenceRows is evidenceRows: (finding, source) pairs; a line with no recognisable source keeps an
// empty Source.
func EvidenceRows(evidence string) [][2]string {
	var rows [][2]string
	for _, line := range items(evidence) {
		if m := sourceRE.FindStringSubmatchIndex(line); m != nil {
			rows = append(rows, [2]string{jsstr.Trim(line[:m[0]]), jsstr.Trim(line[m[2]:m[3]])})
		} else {
			rows = append(rows, [2]string{line, ""})
		}
	}
	return rows
}

func tooBig(rows [][2]string) bool {
	if len(rows) < 2 || len(rows) > maxRows {
		return true
	}
	for _, r := range rows {
		if jsstr.Len16(r[0]) > maxCellChars || jsstr.Len16(r[1]) > maxCellChars {
			return true
		}
	}
	return false
}

func every(rows [][2]string, i int) bool {
	for _, r := range rows {
		if r[i] != "" {
			return false
		}
	}
	return true
}

func table(wrapped []bool, h [2]string, rows [][2]string) Block {
	cols := make([]Block, len(wrapped))
	for i, w := range wrapped {
		cols[i] = Block{{"is_wrapped", w}}
	}
	all := [][]Block{{head(h[0]), head(h[1])}}
	for _, r := range rows {
		all = append(all, []Block{cell(r[0]), cell(r[1])})
	}
	return Block{{"type", "table"}, {"column_settings", cols}, {"rows", all}}
}

// EvidenceTable is evidenceTable: Finding | Source, or ok=false when the section is not a list of
// findings (one row, over the ceilings, every Source missing, a blank cell left).
func EvidenceTable(evidence string) (Block, bool) {
	rows := EvidenceRows(evidence)
	// Every Source empty means the shape is not what this reads: the bullet list renders that honestly.
	if tooBig(rows) || every(rows, 1) || hasEmptyCell(rows) {
		return nil, false
	}
	return table([]bool{true, true}, [2]string{"Finding", "Source"}, rows), true
}

func rung(raw string) string {
	switch strings.NewReplacer("-", "").Replace(strings.Map(func(r rune) rune {
		if jsstr.IsSpace(r) {
			return -1
		}
		return r
	}, jsstr.LowerASCII(raw))) {
	case "immediate":
		return "Immediate"
	case "shortterm":
		return "Short-term"
	}
	return "Long-term"
}

// ActionRows is actionRows: (rung, action) pairs, the rung title-cased; a line with no recognisable
// rung keeps the whole text as the action.
func ActionRows(actions string) [][2]string {
	var rows [][2]string
	for _, line := range items(actions) {
		if m := rungRE.FindStringSubmatchIndex(line); m != nil {
			rows = append(rows, [2]string{rung(line[m[2]:m[3]]), jsstr.Trim(line[m[1]:])})
		} else {
			rows = append(rows, [2]string{"", line})
		}
	}
	return rows
}

// ActionsTable is actionsTable: When | Action. The rung column never wraps (it is never longer than
// "Short-term"); the action must.
func ActionsTable(actions string) (Block, bool) {
	rows := ActionRows(actions)
	// No rung anywhere: the model wrote prose, and a When column would be an empty stripe.
	if tooBig(rows) || every(rows, 0) || hasEmptyCell(rows) {
		return nil, false
	}
	return table([]bool{false, true}, [2]string{"When", "Action"}, rows), true
}

// WithoutTables is the retry seam (TS postRca): every table block dropped, the headings and the
// rest kept. dropped says whether there was anything to drop; when not, a second post would
// repeat the first.
func WithoutTables(bs []Block) (out []Block, dropped bool) {
	out = make([]Block, 0, len(bs))
	for _, b := range bs {
		if b.Type() != "table" {
			out = append(out, b)
		}
	}
	return out, len(out) < len(bs)
}

// HasTables reports whether a message carries a table block.
func HasTables(bs []Block) bool {
	_, d := WithoutTables(bs)
	return d
}
