package people

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
)

func ids(s ...string) []string { return s }

func TestApproversFallBackToOnCall(t *testing.T) {
	if got := ApproversOf(nil, ids("U1")); len(got) != 1 || got[0] != "U1" {
		t.Errorf("no approver list: %v", got)
	}
	if got := ApproversOf(ids("U2"), ids("U1")); len(got) != 1 || got[0] != "U2" {
		t.Errorf("an approver list wins: %v", got)
	}
	if got := ApproversOf(nil, nil); len(got) != 0 {
		t.Errorf("neither: %v", got)
	}
}

func TestMayUseNeedsNoListToBeOpen(t *testing.T) {
	cases := []struct {
		name                       string
		user                       string
		allowed, oncall, approvers []string
		want                       bool
	}{
		{"no allow list admits anyone", "UX", nil, ids("U1"), nil, true},
		{"no allow list admits an unnamed user", "", nil, nil, nil, true},
		{"allowed", "U1", ids("U1"), nil, nil, true},
		{"on-call is admitted by an allow list", "U2", ids("U1"), ids("U2"), nil, true},
		{"an approver is admitted by an allow list", "U3", ids("U1"), nil, ids("U3"), true},
		{"a stranger is not", "UX", ids("U1"), ids("U2"), ids("U3"), false},
		{"an unnamed user is not", "", ids("U1"), nil, nil, false},
	}
	for _, c := range cases {
		if got := MayUse(c.user, c.allowed, c.oncall, c.approvers); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestMentionersAreTheUnion(t *testing.T) {
	who, restricted := Mentioners(ids("U2", "U1"), ids("U1"), ids("U3"))
	if !restricted || len(who) != 3 {
		t.Errorf("%v %v", who, restricted)
	}
	if who, restricted := Mentioners(nil, ids("U1"), nil); restricted || who != nil {
		t.Errorf("an empty allow list is open: %v %v", who, restricted)
	}
}

func TestPolicyOfTheThreeRules(t *testing.T) {
	p := PolicyOf(config.Slack{})
	if !p.Approve.Open || !p.Mention.Open || !p.Paged.Open || p.Approve.Setting != "SLACK_APPROVER_USERS" || p.Mention.Setting != "SLACK_ALLOWED_USERS" || p.Paged.Setting != "SLACK_ONCALL_USERS" {
		t.Errorf("nothing set: %+v", p)
	}
	p = PolicyOf(config.Slack{OncallUsers: ids("U1", "U2"), AllowedUsers: ids("U9")})
	if p.Approve.Open || p.Approve.Count != 2 || !p.Approve.ViaOnCall {
		t.Errorf("approve falls back to on-call: %+v", p.Approve)
	}
	if p.Mention.Open || p.Mention.Count != 3 || p.Mention.ViaOnCall {
		t.Errorf("mention is allowed + on-call: %+v", p.Mention)
	}
	if p.Paged.Open || p.Paged.Count != 2 {
		t.Errorf("paged: %+v", p.Paged)
	}
	p = PolicyOf(config.Slack{OncallUsers: ids("U1"), ApproverUsers: ids("U3")})
	if p.Approve.Count != 1 || p.Approve.ViaOnCall || !p.Mention.Open {
		t.Errorf("%+v", p)
	}
}

func TestDecidersAndPagedAreOneRuleEach(t *testing.T) {
	if !MayDecide("UX", nil) || MayDecide("UX", ids("U1")) || !MayDecide("U1", ids("U1")) || MayDecide("", ids("U1")) {
		t.Error("an empty approver list means anyone; a list means its people")
	}
	if who, nobody := Paged(nil); !nobody || len(who) != 0 {
		t.Errorf("%v %v", who, nobody)
	}
	// the list is returned as it is: a duplicate is mentioned twice today and must stay so
	if who, nobody := Paged(ids("U1", "U1")); nobody || len(who) != 2 {
		t.Errorf("%v %v", who, nobody)
	}
}

func TestCountsArePeopleNotListEntries(t *testing.T) {
	p := PolicyOf(config.Slack{OncallUsers: ids("U1", "U1", "U2"), ApproverUsers: ids("U3", "U3")})
	if p.Approve.Count != 1 || p.Paged.Count != 2 || p.Mention.Count != 0 {
		t.Errorf("%+v", p)
	}
	p = PolicyOf(config.Slack{OncallUsers: ids("U1", "U1")})
	if p.Approve.Count != 1 || !p.Approve.ViaOnCall {
		t.Errorf("%+v", p)
	}
}
