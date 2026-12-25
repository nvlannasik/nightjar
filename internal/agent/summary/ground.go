package summary

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// haystack is what a name in a headline or a new label may be found in: the analysis, the alert's name,
// the namespace, the cluster and the labels, lower-cased.
type haystack string

func newHaystack(analysis, alertname, namespace, cluster string, labels map[string]string) haystack {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := []string{analysis, alertname, namespace, cluster}
	for _, k := range keys {
		parts = append(parts, labels[k])
	}
	return haystack(strings.ToLower(strings.Join(parts, "\n")))
}

var (
	wordRE     = regexp.MustCompile(`\d{1,2}:\d{2}(?::\d{2})?|[\p{L}\p{N}][\p{L}\p{N}'’._/-]*`)
	camelRE    = regexp.MustCompile(`\p{Ll}\p{Lu}`)
	statusRE   = regexp.MustCompile(`^[1-5][xX]{2}$`) // 5xx is a class of answers, not a name
	possessive = strings.NewReplacer("'s", "", "’s", "")
)

// isIdentifier: a word with a dash, a dot, a slash or a digit inside, or a capital after a small letter.
// OOM, CPU, 5xx and a word whose only mark is an apostrophe are not.
func isIdentifier(w string) bool {
	if statusRE.MatchString(w) {
		return false
	}
	return strings.ContainsAny(w, "-./0123456789") || camelRE.MatchString(w)
}

// missing is the first word of text that looks like an identifier and occurs nowhere in the haystack,
// compared without case; "" when every one is found. A dash may be a space or nothing in the source
// (crash-looping, CrashLooping).
func (h haystack) missing(text string) string {
	for _, w := range wordRE.FindAllString(possessive.Replace(text), -1) {
		w = strings.Trim(strings.NewReplacer("'", "", "’", "").Replace(w), "-._/")
		if w == "" || !isIdentifier(w) {
			continue
		}
		lw := strings.ToLower(w)
		if !h.has(lw) {
			return w
		}
	}
	return ""
}

func (h haystack) has(lw string) bool {
	s := string(h)
	if strings.Contains(s, lw) || strings.Contains(s, strings.ReplaceAll(lw, "-", " ")) ||
		strings.Contains(s, strings.ReplaceAll(lw, "-", "")) {
		return true
	}
	// A compound is found when each part of three letters or more occurs ("out-of-memory"); shorter parts
	// are not looked for. One long part is no compound (node-c), so the whole word stands for it.
	long := 0
	for _, p := range strings.Split(lw, "-") {
		if utf8.RuneCountInString(p) < 3 {
			continue
		}
		if long++; !strings.Contains(s, p) {
			return false
		}
	}
	return long >= 2
}
