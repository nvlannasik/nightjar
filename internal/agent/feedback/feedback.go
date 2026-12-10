package feedback

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Extracted is what the extraction call found. A nil string is a null.
type Extracted struct {
	ConfirmedRootCause, ActionTaken *string
	Outcome                         string
}

var outcomes = map[string]bool{"resolved": true, "mitigated": true, "unresolved": true, "unknown": true}

var jsonSpan = regexp.MustCompile(`(?s)\{.*\}`) // first { to last } — tolerates fences and prose around it

// ParseFeedbackJSON reads the model's reply defensively. nil when there is no object or nothing
// substantive (no cause and no action).
func ParseFeedbackJSON(text string) *Extracted {
	span := jsonSpan.FindString(text)
	if span == "" {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal([]byte(span), &raw) != nil {
		return nil
	}
	str := func(v any) *string {
		s, ok := v.(string)
		if !ok || jsstr.Trim(s) == "" {
			return nil
		}
		s = jsstr.Trim(s)
		return &s
	}
	cause, action := str(raw["confirmed_root_cause"]), str(raw["action_taken"])
	if cause == nil && action == nil {
		return nil
	}
	outcome := "unknown"
	if s, ok := raw["outcome"].(string); ok {
		if o := jsstr.Trim(strings.ToLower(s)); outcomes[o] {
			outcome = o
		}
	}
	return &Extracted{cause, action, outcome}
}

var (
	sp = "[" + jsstr.SpaceClass + "]"
	ci = func(p string) *regexp.Regexp { return regexp.MustCompile(jsstr.CaseFoldASCII(p)) }

	// "learn" followed by a decline or a deferral is not a request to learn.
	decline     = ci(`\b(abaikan|diabaikan|hiraukan|dihiraukan|jangan|nggak usah|ga usah|gak usah|tidak usah|batal|nanti|skip|ignore|cancel|later|not now)\b`)
	learnPrefix = ci(`^` + sp + `*(?:<@[A-Za-z0-9]+>` + sp + `*)*learn\b[` + jsstr.SpaceClass + `:—–-]*`)
	mention     = regexp.MustCompile(`<@[A-Z0-9]+>`)

	// NegatedDecline is "jangan lupa" / "don't forget" / "don't skip": phrases that read like a decline
	// word but negate one, so they are dropped before the decline test. `['’]?` takes the straight,
	// curly (Slack mobile) and missing apostrophe alike. The one copy; postmortem imports it.
	NegatedDecline = ci(`\b(jangan` + sp + `+lupa|don['’]?t` + sp + `+forget|don['’]?t` + sp + `+skip)\b`)
)

// minStatement: shorter than this (UTF-16 units) is an acknowledgement, not a statement of cause.
const minStatement = 12

// LearnIntent is "declined" when the learn mention defers or refuses, else "learn".
func LearnIntent(text string) string {
	rest := NegatedDecline.ReplaceAllString(learnPrefix.ReplaceAllString(text, ""), "")
	if decline.MatchString(rest) {
		return "declined"
	}
	return "learn"
}

// HumanStatements are the words humans wrote in the thread, the only thing the learn flow may store
// as confirmed. A bot message counts only when a human put the check on it (endorsedTs). The learn
// message counts for what follows `learn`, and not at all when it declines. triggerTs and endorsedTs
// are "" for none.
func HumanStatements(messages []slackx.Reply, triggerTs, endorsedTs string) []string {
	out := []string{}
	for _, m := range messages {
		text := jsstr.Trim(mention.ReplaceAllString(learnPrefix.ReplaceAllString(m.Text, ""), ""))
		switch {
		case jsstr.Len16(text) < minStatement:
		case endorsedTs != "" && m.TS == endorsedTs:
			out = append(out, text)
		case m.BotID != "":
		case triggerTs != "" && m.TS == triggerTs && decline.MatchString(text):
		default:
			out = append(out, text)
		}
	}
	return out
}

// TracesToHumans drops an extracted field whose names and error terms appear nowhere in what the
// humans wrote (it was lifted from the bot's messages). A field with no such terms cannot be
// checked and is kept. nil when nothing survives.
func TracesToHumans(f Extracted, humanText string) *Extracted {
	said := strings.ToLower(humanText)
	keep := func(v *string) *string {
		if v == nil || *v == "" {
			return v
		}
		terms := KeyTerms(*v)
		if len(terms) == 0 {
			return v
		}
		for _, t := range terms {
			if strings.Contains(said, strings.ToLower(t.Term)) {
				return v
			}
		}
		return nil
	}
	cause, action := keep(f.ConfirmedRootCause), keep(f.ActionTaken)
	if (cause == nil || *cause == "") && (action == nil || *action == "") {
		return nil
	}
	return &Extracted{cause, action, f.Outcome}
}

// DefaultTranscriptMax is buildTranscript's default cut.
const DefaultTranscriptMax = 6000

// BuildTranscript is one line per message, humans and agent labelled, tail-biased when cut (the
// conclusion of an incident discussion lives at the end). maxChars counts UTF-16 units.
func BuildTranscript(messages []slackx.Reply, maxChars int) string {
	var lines []string
	for _, m := range messages {
		t := jsstr.Trim(m.Text)
		if t == "" {
			continue
		}
		who := "agent"
		if m.BotID == "" {
			u := m.User
			if u == "" {
				u = "?"
			}
			who = "user " + u
		}
		lines = append(lines, who+": "+t)
	}
	out := strings.Join(lines, "\n")
	if maxChars != 0 && jsstr.Len16(out) > maxChars { // JS slice(-0) is the whole string
		return jsstr.Tail16(out, maxChars)
	}
	return out
}

// ExtractionSystem is deliberately minimal: the full agent prompt would prime RCA structure.
const ExtractionSystem = "You extract confirmed incident knowledge from Slack thread transcripts. Output ONLY a JSON object, no prose."

// BuildExtractionPrompt is the one user message of the extraction call.
func BuildExtractionPrompt(transcript string) string {
	return "From this incident thread transcript, extract what the on-call HUMANS confirmed. " +
		"Ignore unverified bot hypotheses unless a human explicitly confirmed them. " +
		`Output only JSON: {"confirmed_root_cause": string|null, "action_taken": string|null, ` +
		`"outcome": "resolved"|"mitigated"|"unresolved"|"unknown"}. ` +
		"If the humans did not state anything concrete, use nulls.\n\n---\n" + transcript
}
