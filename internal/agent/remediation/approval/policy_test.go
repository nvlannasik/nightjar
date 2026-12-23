package approval

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/people"
)

// The People page says who may decide a card; the buttons' own check (mayDecide) must agree for every
// configuration, listed or not.
func TestMayDecideAgreesWithThePolicy(t *testing.T) {
	cases := []config.Slack{
		{},
		{OncallUsers: []string{"UA"}},
		{ApproverUsers: []string{"UB"}, OncallUsers: []string{"UA"}},
		{ApproverUsers: []string{"UB", "UB"}},
	}
	for _, s := range cases {
		f := &Flow{Approvers: ApproversOf(s.ApproverUsers, s.OncallUsers)}
		open := people.PolicyOf(s).Approve.Open
		if got := f.mayDecide("UX"); got != open {
			t.Errorf("%+v: a stranger may decide=%v, policy open=%v", s, got, open)
		}
		for _, u := range f.Approvers {
			if !f.mayDecide(u) {
				t.Errorf("%+v: %s is listed and may not decide", s, u)
			}
		}
	}
}
