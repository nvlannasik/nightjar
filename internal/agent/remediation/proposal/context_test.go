package proposal

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/ctx_golden.json is what TS buildProposalContext (app/mention.ts) returned for nine inputs.
func TestMentionContextEqualsTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/ctx_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		User, Reply, Previous, Out string
		Offer                      *string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 9 {
		t.Fatalf("golden has %d cases, want 9", len(cases))
	}
	for i, c := range cases {
		offer := ""
		if c.Offer != nil {
			offer = *c.Offer
		}
		if got := MentionContext(c.User, c.Reply, offer, c.Previous); got != c.Out {
			t.Errorf("case %d: got %q, TS %q", i, got, c.Out)
		}
	}
}
