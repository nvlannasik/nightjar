package mcpserver

import (
	"math"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func TestPassthroughKeepsOrderAndUnescapes(t *testing.T) {
	got, err := Passthrough([]byte(`{"z":1.0,"a":"x > 0 && y","m":[{"b":2,"a":1}]}`), struct {
		Note string `json:"note"`
		Z    string `json:"z"`
	}{"n", "over"})
	want := `{"z":"over","a":"x > 0 && y","m":[{"b":2,"a":1}],"note":"n"}`
	if err != nil || string(got) != want {
		t.Errorf("got %s %v\nwant %s", got, err, want)
	}
}

func TestJSTimeAndISO(t *testing.T) {
	if b, _ := response.Marshal(struct{ T JSTime }{}); string(b) != `{"T":null}` {
		t.Errorf("zero: %s", b)
	}
	if got := ISOFromMillis(1500); got != "1970-01-01T00:00:01.500Z" {
		t.Errorf("got %s", got)
	}
	if ISOFromMillis(math.NaN()) != "" {
		t.Error("NaN must be empty")
	}
	if !math.IsNaN(ParseJSDate("nope")) || ParseJSDate("2026-09-29T15:03:23Z") != 1790694203000 {
		t.Errorf("ParseJSDate: %v", ParseJSDate("2026-09-29T15:03:23Z"))
	}
}
