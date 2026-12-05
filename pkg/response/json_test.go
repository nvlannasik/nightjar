package response

import "testing"

func TestMarshalDoesNotEscapeHTML(t *testing.T) {
	b, err := Marshal(map[string]string{"q": "rate(x[5m]) > 0 && y < 1"})
	if err != nil || string(b) != `{"q":"rate(x[5m]) > 0 && y < 1"}` {
		t.Errorf("got %s, %v", b, err)
	}
}

func TestMarshalKeepsStructFieldOrder(t *testing.T) {
	v := struct {
		Rec  []int `json:"recommendations"`
		Idle []int `json:"idleWorkloads"`
	}{[]int{1}, []int{2}}
	b, _ := Marshal(v)
	if string(b) != `{"recommendations":[1],"idleWorkloads":[2]}` {
		t.Errorf("got %s", b)
	}
}

func TestMarshalNoTrailingNewline(t *testing.T) {
	b, _ := Marshal(1)
	if string(b) != "1" {
		t.Errorf("got %q", b)
	}
}
