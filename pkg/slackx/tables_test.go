package slackx_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func tableBlock(rows ...string) string {
	return `[{"type":"table","column_settings":[{"is_wrapped":true},{"is_wrapped":true}],"rows":[` + strings.Join(rows, ",") + `]}]`
}

const (
	rawRow  = `[{"type":"raw_text","text":"A"},{"type":"raw_text","text":"B"}]`
	goodRow = `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"x"}]}]},{"type":"raw_text","text":"y"}]`
)

func TestFakeRefusesTheTablesSlackRefuses(t *testing.T) {
	emptySpan := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":""}]}]},{"type":"raw_text","text":"y"}]`
	noSpans := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[]}]},{"type":"raw_text","text":"y"}]`
	emptyRaw := `[{"type":"raw_text","text":""},{"type":"raw_text","text":"y"}]`
	short := `[{"type":"raw_text","text":"y"}]`
	many := make([]string, 101)
	for i := range many {
		many[i] = goodRow
	}
	wide := "[" + strings.Repeat(`{"type":"raw_text","text":"c"},`, 20) + `{"type":"raw_text","text":"c"}]`
	cases := []struct {
		name, blocks string
		refused      bool
	}{
		{"a table of full cells", tableBlock(rawRow, goodRow), false},
		{"100 rows", tableBlock(many[:100]...), false},
		{"an empty span", tableBlock(rawRow, emptySpan), true},
		{"a rich_text section with no spans", tableBlock(rawRow, noSpans), true},
		{"an empty raw_text", tableBlock(rawRow, emptyRaw), true},
		{"a ragged row", tableBlock(rawRow, short), true},
		{"101 rows", tableBlock(many...), true},
		{"21 columns", tableBlock(wide), true},
		{"an empty table", tableBlock(), true},
	}
	for _, c := range cases {
		f := &slackx.Fake{}
		_, err := f.Post(t.Context(), slackx.Message{Channel: "C", Blocks: json.RawMessage(c.blocks)})
		var se *slackx.Error
		got := err != nil
		if got && (!errors.As(err, &se) || se.Code != "invalid_blocks") {
			t.Errorf("%s: error %v is not invalid_blocks", c.name, err)
		}
		if got != c.refused {
			t.Errorf("%s: refused=%v, want %v", c.name, got, c.refused)
		}
	}
}
