package summary

import (
	"strings"
	"testing"
)

func i64(n int64) *int64 { return &n }

func TestParse(t *testing.T) {
	long80, long81 := strings.Repeat("a", 80), strings.Repeat("a", 81)
	label60, label61 := strings.Repeat("b", 60), strings.Repeat("b", 61)
	tests := []struct {
		name, in string
		want     Summary
		bad      bool
	}{
		{"plain with an offered cause", `{"headline":"orders-api runs out of memory","cause":{"id":7}}`, Summary{Headline: "orders-api runs out of memory", CauseID: i64(7)}, false},
		{"a new label", `{"headline":"h","cause":{"label":"orders-api memory limit"}}`, Summary{Headline: "h", CauseLabel: "orders-api memory limit"}, false},
		{"null cause", `{"headline":"shop is slow","cause":null}`, Summary{Headline: "shop is slow"}, false},
		{"no cause key", `{"headline":"shop is slow"}`, Summary{Headline: "shop is slow"}, false},
		{"fenced with prose", "Here you go:\n```json\n{\"headline\":\"shop is slow\",\"cause\":null}\n```\nDone.", Summary{Headline: "shop is slow"}, false},
		{"a brace in prose before the object", "use {braces} like so {\"headline\":\"shop is slow\"}", Summary{Headline: "shop is slow"}, false},
		{"the first object wins", `{"headline":"first"} {"headline":"second"}`, Summary{Headline: "first"}, false},
		{"marks and a final full stop come off", `{"headline":"*orders-api* is _down_ with ` + "`5xx`" + `."}`, Summary{Headline: "orders-api is down with 5xx"}, false},
		{"a mark inside an identifier stays", `{"headline":"settlement_worker lags"}`, Summary{Headline: "settlement_worker lags"}, false},
		{"80 runes fit", `{"headline":"` + long80 + `"}`, Summary{Headline: long80}, false},
		{"81 runes are refused, not cut", `{"headline":"` + long81 + `"}`, Summary{}, false},
		{"80 runes of two bytes fit", `{"headline":"` + strings.Repeat("é", 80) + `"}`, Summary{Headline: strings.Repeat("é", 80)}, false},
		{"a label of 60 fits", `{"cause":{"label":"` + label60 + `"}}`, Summary{CauseLabel: label60}, false},
		{"a label of 61 is refused", `{"headline":"h","cause":{"label":"` + label61 + `"}}`, Summary{Headline: "h"}, false},
		{"U+2028 refuses the headline", "{\"headline\":\"shop is\u2028slow\",\"cause\":{\"id\":3}}", Summary{CauseID: i64(3)}, false},
		{"U+2029 refuses the label", "{\"headline\":\"shop is slow\",\"cause\":{\"label\":\"a\u2029b\"}}", Summary{Headline: "shop is slow"}, false},
		{"a line break refuses the headline", `{"headline":"shop is\nslow","cause":{"id":3}}`, Summary{CauseID: i64(3)}, false},
		{"a control character refuses the headline", `{"headline":"shop is\u0007slow"}`, Summary{}, false},
		{"a tab refuses the label", `{"headline":"h","cause":{"label":"a\tb"}}`, Summary{Headline: "h"}, false},
		{"an id that is not a number", `{"headline":"h","cause":{"id":"7"}}`, Summary{Headline: "h"}, false},
		{"id and label together keep neither", `{"headline":"h","cause":{"id":7,"label":"x"}}`, Summary{Headline: "h"}, false},
		{"empty strings are left out", `{"headline":"  ","cause":{"label":""}}`, Summary{}, false},
		{"no JSON at all", `I could not decide.`, Summary{}, true},
		{"not an object", `["a"]`, Summary{}, true},
		{"empty", ``, Summary{}, true},
	}
	for _, tc := range tests {
		got, err := parse(tc.in)
		if (err != nil) != tc.bad {
			t.Errorf("%s: err %v", tc.name, err)
			continue
		}
		same := got.Headline == tc.want.Headline && got.CauseLabel == tc.want.CauseLabel &&
			(got.CauseID == nil) == (tc.want.CauseID == nil) && (got.CauseID == nil || *got.CauseID == *tc.want.CauseID)
		if !same {
			t.Errorf("%s: got %+v want %+v", tc.name, got, tc.want)
		}
	}
}
