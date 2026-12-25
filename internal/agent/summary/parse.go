package summary

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxHeadline = 80
	maxLabel    = 60
)

// answer is the JSON the call is asked for. The cause is read by hand: a number, a label or null.
type answer struct {
	Headline *string `json:"headline"`
	Cause    *struct {
		ID    any     `json:"id"` // a number, or whatever else it was: that is read below
		Label *string `json:"label"`
	} `json:"cause"`
}

var errNoJSON = errors.New("the answer holds no JSON object")

// parse takes the first JSON object in the answer (fences and prose around it are common). What is over
// a limit, has a line break or is not what was asked for is left out, never cut: a cut headline reads
// like a mistake. An error only when there is no object at all.
func parse(text string) (Summary, error) {
	var a answer
	found := false
	for i := 0; i < len(text) && !found; i++ {
		if text[i] != '{' {
			continue
		}
		var try answer
		if err := json.NewDecoder(strings.NewReader(text[i:])).Decode(&try); err == nil {
			a, found = try, true
		}
	}
	if !found {
		return Summary{}, errNoJSON
	}
	var s Summary
	if a.Headline != nil {
		s.Headline = clean(*a.Headline, maxHeadline)
	}
	if c := a.Cause; c != nil && (c.ID == nil) != (c.Label == nil) { // one of the two, not both
		if c.ID != nil {
			if f, ok := c.ID.(float64); ok && f >= 1 && f == math.Trunc(f) && f < 1<<53 {
				n := int64(f)
				s.CauseID = &n
			}
		} else {
			s.CauseLabel = clean(*c.Label, maxLabel)
		}
	}
	return s, nil
}

// clean takes off mrkdwn marks and one final full stop; "" when what is left is empty, has a line break
// or a control character, or is longer than max runes.
func clean(s string, max int) string {
	s = strings.TrimSpace(s)
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) { // checked before Fields folds a line break into a space
		return ""
	}
	words := strings.Fields(strings.NewReplacer("*", "", "`", "").Replace(s))
	for i, w := range words {
		words[i] = strings.Trim(w, "_") // _down_ is a mark; settlement_worker is a name
	}
	s = strings.TrimSuffix(strings.Join(words, " "), ".")
	if utf8.RuneCountInString(s) > max {
		return ""
	}
	return s
}
