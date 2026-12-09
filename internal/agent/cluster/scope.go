package cluster

import (
	"regexp"
	"strings"
	"unicode"
)

// In a run bound to a cluster, every PromQL/LogQL selector reads that cluster only. Not a parser: a
// scanner that knows where selectors can be (port of the TS scope.ts, same rules). Strings are copied
// verbatim; a `{…}` outside a string is a selector in both languages; PromQL also has bare metric
// names. A selector that already names `cluster` is left alone: that is a deliberate read.

const ws = `[\s\x0b\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]` // JS \s

var (
	keywords     = set("by", "without", "on", "ignoring", "group_left", "group_right", "bool", "offset", "and", "or", "unless", "atan2", "inf", "nan", "start", "end")
	listKeywords = set("by", "without", "on", "ignoring", "group_left", "group_right")
	hasCluster   = regexp.MustCompile(`(?:^|[{,])` + ws + `*cluster` + ws + `*(?:=~|!~|!=|=)`)
	number       = regexp.MustCompile(`^[0-9.]+(?:[eE][+-]?[0-9]+)?[A-Za-z0-9_]*`)
	ident        = regexp.MustCompile(`^[A-Za-z_:][A-Za-z0-9_:]*`)
	leadWS       = regexp.MustCompile(`^` + ws + `*`)
	aggModifier  = regexp.MustCompile(`(?i)^` + ws + `*(?:by|without)` + ws + `*\(`)
)

// isJSSpace is JS trim()'s whitespace: Go's unicode.IsSpace also takes U+0085 (NEL), JS does not.
func isJSSpace(r rune) bool { return r != 0x85 && (unicode.IsSpace(r) || r == 0xfeff) }

func set(w ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range w {
		m[s] = true
	}
	return m
}

// endOfString is the index just past the string literal opening at i; unterminated runs to the end.
func endOfString(q string, i int) int {
	quote := q[i]
	j := i + 1
	for j < len(q) && q[j] != quote {
		if quote != '`' && q[j] == '\\' {
			j += 2
		} else {
			j++
		}
	}
	return min(j+1, len(q))
}

// closeBrace is the index of the `}` closing the `{` at i, skipping strings; -1 if none.
func closeBrace(q string, i int) int {
	for j := i + 1; j < len(q); {
		switch c := q[j]; c {
		case '"', '\'', '`':
			j = endOfString(q, j)
		case '}':
			return j
		default:
			j++
		}
	}
	return -1
}

func withMatcher(inner, matcher string) string {
	if hasCluster.MatchString("{" + inner) {
		return inner
	}
	if strings.TrimFunc(inner, isJSSpace) != "" {
		return matcher + ", " + strings.TrimLeftFunc(inner, isJSSpace)
	}
	return matcher
}

// skipTo copies q[i:] up to and including the first `closer` at or after i (or to the end).
func skipTo(q string, i int, closer string) int {
	if j := strings.Index(q[i:], closer); j >= 0 {
		return i + j + 1
	}
	return len(q)
}

// ScopeQuery is query with `cluster="<cluster>"` in every selector; unchanged when every selector
// already names one, or when a brace is left open (the backend will say so, on the model's own text).
func ScopeQuery(query, cluster, lang string) string {
	matcher := `cluster="` + cluster + `"`
	var out strings.Builder
	for i := 0; i < len(query); {
		c := query[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			j := endOfString(query, i)
			out.WriteString(query[i:j])
			i = j
		case c == '{':
			j := closeBrace(query, i)
			if j < 0 {
				return query
			}
			out.WriteString("{" + withMatcher(query[i+1:j], matcher) + "}")
			i = j + 1
		case lang == "logql":
			out.WriteByte(c)
			i++
		case c == '[': // a range or subquery: durations and steps, no selectors
			end := skipTo(query, i, "]")
			out.WriteString(query[i:end])
			i = end
		case c >= '0' && c <= '9' || c == '.': // a number or duration, whole: the `m` of `5m` is no metric
			tok := number.FindString(query[i:])
			out.WriteString(tok)
			i += len(tok)
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c == ':':
			i = scanIdent(&out, query, i, matcher)
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// scanIdent copies the identifier at i (and a label list after by/on/…), appending the matcher to a
// bare metric name; it returns the next index.
func scanIdent(out *strings.Builder, q string, i int, matcher string) int {
	id := ident.FindString(q[i:])
	i += len(id)
	out.WriteString(id)
	rest := q[i:]
	var next byte
	if w := leadWS.FindString(rest); len(w) < len(rest) {
		next = rest[len(w)]
	}
	word := strings.ToLower(id)
	switch {
	case listKeywords[word] && next == '(': // a label list: names, not metrics
		end := skipTo(q, i, ")")
		out.WriteString(q[i:end])
		return end
	case !keywords[word] && next != '(' && next != '{' && !aggModifier.MatchString(rest):
		out.WriteString("{" + matcher + "}") // a bare metric name
	}
	return i
}

var (
	promTools = regexp.MustCompile(`^prometheus_query(_range)?$`)
	lokiTools = regexp.MustCompile(`^loki_(query|query_range|get_streams|get_stats)$`)
)

// QueryLanguage is the language of a tool's `query` argument, or "" when the tool takes none.
func QueryLanguage(tool string) string {
	switch {
	case promTools.MatchString(tool):
		return "promql"
	case lokiTools.MatchString(tool):
		return "logql"
	}
	return ""
}
