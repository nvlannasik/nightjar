package cluster

import (
	"fmt"
	"regexp"
	"strings"
)

// Which cluster a Slack message is about. A registry name counts only as a whole word:
// `devops-ai-agent` and `dev.annasik.cloud` must not bind `dev`, so a name next to a letter, digit,
// dot or dash is part of something else.

func isNameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-'
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// namedAsWord is TS word(name).test(text): name, case-insensitively, not touching a name character.
func namedAsWord(lower, name string) bool {
	for from := 0; ; {
		i := strings.Index(lower[from:], name)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(name)
		if (i == 0 || !isNameChar(lower[i-1])) && (end == len(lower) || !isNameChar(lower[end])) {
			return true
		}
		from = i + 1
	}
}

func switchRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(?:pindah|ganti|beralih|switch|move)\b[^.\n]{0,20}?\b(?:ke|to)` + ws + `+(?:cluster` + ws + `+)?` + regexp.QuoteMeta(name) + `(?:[^a-z0-9.-]|$)`)
}

// ParseMention is the cluster a message names. Two different clusters named ("bandingkan dev dan
// stg") bind neither: guessing one would answer about the cluster the reader did not mean.
func ParseMention(text string, names []string) (cluster string, switched, ok bool) {
	lower := asciiLower(text)
	var named []string
	for _, n := range names {
		if namedAsWord(lower, n) {
			named = append(named, n)
		}
	}
	if len(named) != 1 {
		return "", false, false
	}
	return named[0], switchRe(named[0]).MatchString(text), true
}

// NoteState is what a run's opening note says: the bound cluster, or why there is none
// ("unbound" | "unlabelled").
type NoteState struct{ Cluster, Reason string }

// Note is the one line that opens the user message in strict mode — never the system prompt, which
// stays byte-identical for the prompt cache.
func Note(s NoteState, reg Registry) string {
	list := strings.Join(reg.Names, ", ")
	switch {
	case s.Cluster != "":
		return fmt.Sprintf("[Cluster: %[1]s] Kubernetes tools read cluster %[1]s. Every PromQL and LogQL selector must "+
			"include cluster=\"%[1]s\" — the central Prometheus and Loki hold every cluster (%[2]s), and node names repeat across them.", s.Cluster, list)
	case s.Reason == "unlabelled":
		return fmt.Sprintf("[Cluster: unknown] This alert has no `cluster` label that names a known cluster (%s), so there are no Kubernetes "+
			"tools in this investigation. Investigate from metrics and logs, and say in the RCA that the alert is missing its cluster label.", list)
	}
	return fmt.Sprintf("[Cluster: none] No cluster is bound to this thread, so there are no Kubernetes tools. Answer what metrics and logs "+
		"can show, then ask which cluster this is about: %s.", list)
}

// Common Indonesian function words: enough to answer a fixed line in the language the user wrote in.
var indonesian = regexp.MustCompile(`(?i)\b(?:yang|apa|apakah|mana|di|ke|dari|ini|itu|ada|aja|saja|ga|gak|nggak|tidak|bisa|sudah|udah|belum|kenapa|gimana|bagaimana|tolong|cek|dong|nya|lagi|juga|dan|atau|untuk|buat|pindah|ganti)\b`)

// SpeaksIndonesian is a word list, not a language detector: a message with none gets English.
func SpeaksIndonesian(text string) bool { return indonesian.MatchString(text) }

func quoted(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "`" + n + "`"
	}
	return strings.Join(q, ", ")
}

// ReplyWhich asks which cluster a question is about; the Reply* lines are wholly in the user's language.
func ReplyWhich(names []string, id bool) string {
	if id {
		return fmt.Sprintf("☸ Saya memantau lebih dari satu cluster: %s. Pertanyaan ini untuk cluster yang mana? Balas dengan namanya (misalnya \"di %s\"), nanti saya jawab di cluster itu.", quoted(names), names[0])
	}
	return fmt.Sprintf("☸ I watch more than one cluster: %s. Which one is this about? Reply with its name (e.g. \"on %s\") and I'll answer your question there.", quoted(names), names[0])
}

// ReplyOther tells a bound thread how to look at another cluster.
func ReplyOther(bound, other string, id bool) string {
	if id {
		return fmt.Sprintf("☸ Thread ini tentang `%s`. Untuk melihat `%s`, bilang \"pindah ke %s\" di sini (jawaban sebelumnya tetap tentang %s), atau tanya di thread baru.", bound, other, other, bound)
	}
	return fmt.Sprintf("☸ This thread is about `%s`. To look at `%s`, say \"switch to %s\" here (earlier answers stay about %s), or ask in a new thread.", bound, other, other, bound)
}

// ReplySwitched confirms a switch.
func ReplySwitched(from, to string, id bool) string {
	if id {
		return fmt.Sprintf("🔀 Thread ini sekarang memakai cluster %s. Jawaban sebelumnya tentang %s.", to, from)
	}
	return fmt.Sprintf("🔀 This thread now uses cluster %s. Earlier answers were about %s.", to, from)
}

// VMNote is the note a VM incident's run opens with.
func VMNote(host string, units []string, label string) string {
	list := "none listed"
	if len(units) > 0 {
		list = quoted(units)
	}
	return fmt.Sprintf("[Target: VM `%s`] Not a Kubernetes workload: there are no Kubernetes tools in this investigation. Its metrics, "+
		"logs and traces are in the central stack under `%s=\"%s\"`. The only action available is restarting one of "+
		"its units: %s.", host, label, host, list)
}

// AlertCluster is the cluster an alert is about: its `cluster` label when the registry knows it,
// "" when it has none or names an unknown cluster (no Kubernetes, capped to Low). applies is false
// in single-cluster mode, where there is nothing to bind (TS undefined).
func AlertCluster(labels map[string]string, reg Registry) (cluster string, applies bool) {
	if !reg.Strict {
		return "", false
	}
	l := labels["cluster"]
	for _, n := range reg.Names {
		if l != "" && n == l {
			return l, true
		}
	}
	return "", true
}
