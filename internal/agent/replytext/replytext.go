// Package replytext holds the two reply checks the alert and mention paths share (TS
// agent/remediation/proposal.ts): the sentences a model promises or excuses an approval card with, and an
// answer that asks the human for the input it was already given.
package replytext

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var (
	cardWord     = regexp.MustCompile(jsstr.CaseFoldASCII(`\b(card|approval workflow|remediation workflow)\b`))
	cardPromise  = regexp.MustCompile(jsstr.CaseFoldASCII(`\b(will (?:be )?(?:posted|follow|appear|arrive|show)|should (?:appear|arrive|show)|shortly|momentarily|in a moment|(?:i'?ll|i will|let me) (?:open|post|create|raise|re-?initiate))\b`))
	delayExcuse  = regexp.MustCompile(jsstr.CaseFoldASCII(`\b(?:system|rendering|brief|slight|short) delay\b|\bdelay in rendering\b|\bmanual initiation\b`))
	sentence     = regexp.MustCompile(`[^.!?\n]+[.!?]*`)
	trailingWS   = regexp.MustCompile(`[ \t]+\n`)
	blankLines   = regexp.MustCompile(`\n{3,}`)
	asksForInput = regexp.MustCompile(jsstr.CaseFoldASCII(`\b(provide|supply|confirm|tell me|share|which)\b[^.?!\n]{0,80}\b(namespace|service|app|workload|placeholder)`))
)

// DropCardPromises is dropCardPromises. The prompt forbids promising an approval card and the light
// route did it anyway ("An action card ... will be posted for your approval shortly"): the model cannot
// know, the card is decided after its reply, so the sentence is dropped rather than trusted. Sentence
// level and conservative: a sentence goes only if it talks about a card AND predicts one or excuses its
// absence ("No approval card was posted" is a fact and stays). When everything would go, the reply is
// returned as it was.
func DropCardPromises(reply string) (text string, dropped int) {
	out := sentence.ReplaceAllStringFunc(reply, func(s string) string {
		if (cardWord.MatchString(s) && cardPromise.MatchString(s)) || delayExcuse.MatchString(s) {
			dropped++
			return ""
		}
		return s
	})
	tidy := jsstr.Trim(blankLines.ReplaceAllString(trailingWS.ReplaceAllString(out, "\n"), "\n\n"))
	if dropped > 0 && tidy != "" {
		return tidy, dropped
	}
	return reply, 0
}

// AnswerAsksForInput is answerAsksForInput: the question an answer asked the human for the
// namespace/service it was given, instead of concluding (incident 143, 2026-09-22: the question
// became a rolling restart of a workload nothing had examined). Deliberately narrow: it must ask a
// question and be about the missing identifiers. The window counts code points, not UTF-16 units.
func AnswerAsksForInput(reply string) (question string, ok bool) {
	if !strings.Contains(reply, "?") {
		return "", false
	}
	for _, s := range splitSentences(reply) {
		if strings.Contains(s, "?") && asksForInput.MatchString(s) {
			return jsstr.Cut16(jsstr.Trim(s), 160), true
		}
	}
	return "", false
}

// splitSentences is reply.split(/(?<=[.?!])\s+/): a run of whitespace right after . ? or ! is a cut.
func splitSentences(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if (r == '.' || r == '?' || r == '!') && i+w < len(s) {
			j := i + w
			for j < len(s) {
				c, cw := utf8.DecodeRuneInString(s[j:])
				if !jsstr.IsSpace(c) {
					break
				}
				j += cw
			}
			if j > i+w {
				out = append(out, s[start:i+w])
				start, i = j, j
				continue
			}
		}
		i += w
	}
	return append(out, s[start:])
}
