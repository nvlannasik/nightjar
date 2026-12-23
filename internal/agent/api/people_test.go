package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

type fakeProfiles struct {
	profiles map[string]people.Profile
	code     string
	asked    []string
}

func (f *fakeProfiles) Profiles(_ context.Context, ids []string) (map[string]people.Profile, string) {
	f.asked = append(f.asked, ids...)
	if f.code != "" {
		return map[string]people.Profile{}, f.code
	}
	return f.profiles, ""
}

type fakeDecisions struct {
	rows []remediation.Decisions
	err  error
}

func (f fakeDecisions) DecisionsByUser(context.Context) ([]remediation.Decisions, error) {
	return f.rows, f.err
}

func peopleRig(t *testing.T, s config.Slack, p *fakeProfiles, d fakeDecisions) *rig {
	t.Helper()
	return newRig(t, func(deps *Deps) { deps.Config, deps.Profiles, deps.Decisions = config.Config{Slack: s}, p, d })
}

func TestPeopleMembersListedFirstByNameThenDecidersOnNoList(t *testing.T) {
	last := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	p := &fakeProfiles{profiles: map[string]people.Profile{
		"UONCALL": {Name: "Dina", Handle: "dina", Title: "SRE"},
		"UALLOW":  {Name: "adam"},
		"UGONE":   {Name: "Zed", Deactivated: true},
	}}
	r := peopleRig(t, config.Slack{OncallUsers: []string{"UONCALL", "UGONE"}, AllowedUsers: []string{"UALLOW"}}, p, fakeDecisions{rows: []remediation.Decisions{
		{User: "UONCALL", Approved: 3, Rejected: 1, LastApproval: &last},
		{User: "UGHOST", Approved: 1},
		{User: "legacy row 7", Rejected: 2},
	}})
	code, body := r.getAs("admin", "/people")
	if code != 200 {
		t.Fatal(code, body)
	}
	got := sameJSON[gen.People](t, body)
	var ids []string
	for _, m := range got.Members {
		ids = append(ids, m.Id)
	}
	if strings.Join(ids, ",") != "UALLOW,UONCALL,UGONE,legacy row 7,UGHOST" {
		t.Fatalf("order %v", ids)
	}
	d := got.Members[1]
	if d.Name == nil || *d.Name != "Dina" || *d.Handle != "dina" || *d.Title != "SRE" || !d.OnCall || !d.Approver || d.Allowed || !d.Listed || d.Approved != 3 || d.Rejected != 1 || d.LastApproval == nil || !d.LastApproval.Equal(last) {
		t.Errorf("%+v", d)
	}
	if m := got.Members[0]; !m.Allowed || m.OnCall || m.Approver || m.Approved != 0 {
		t.Errorf("%+v", m)
	}
	if m := got.Members[2]; !m.Deactivated || !m.Listed {
		t.Errorf("%+v", m)
	}
	odd, ghost := got.Members[3], got.Members[4]
	if ghost.Listed || ghost.Name != nil || ghost.Approved != 1 || odd.Listed || odd.Id != "legacy row 7" || odd.Rejected != 2 {
		t.Errorf("a decider on no list is not listed: %+v %+v", ghost, odd)
	}
	if got.NamesError != nil {
		t.Errorf("%v", *got.NamesError)
	}
}

func TestPeoplePolicyAndMemberFlagsFollowPolicyOf(t *testing.T) {
	s := config.Slack{OncallUsers: []string{"U1", "U2"}, AllowedUsers: []string{"U9"}}
	_, body := peopleRig(t, s, &fakeProfiles{}, fakeDecisions{}).getAs("admin", "/people")
	got := sameJSON[gen.People](t, body)
	pol := people.PolicyOf(s)
	if got.Policy.Approve != (gen.Rule{Open: pol.Approve.Open, Count: 2, ViaOnCall: true, Setting: "SLACK_APPROVER_USERS"}) ||
		got.Policy.Mention != (gen.Rule{Count: 3, Setting: "SLACK_ALLOWED_USERS"}) || got.Policy.Paged != (gen.Rule{Count: 2, Setting: "SLACK_ONCALL_USERS"}) {
		t.Errorf("%+v", got.Policy)
	}
	// on-call alone is the approver list, so an on-call member is an approver without being on the approver list
	for _, m := range got.Members {
		if m.Id == "U1" && !m.Approver {
			t.Error("approver follows ApproversOf")
		}
	}
	_, body = peopleRig(t, config.Slack{}, &fakeProfiles{}, fakeDecisions{}).getAs("admin", "/people")
	open := sameJSON[gen.People](t, body)
	if !open.Policy.Approve.Open || !open.Policy.Mention.Open || !open.Policy.Paged.Open || len(open.Members) != 0 || open.Members == nil {
		t.Errorf("%+v", open)
	}
}

func TestPeopleASlackFailureGivesIdsAndTheCodeAndNoMissingMember(t *testing.T) {
	p := &fakeProfiles{code: "missing_scope"}
	r := peopleRig(t, config.Slack{OncallUsers: []string{"U1"}}, p, fakeDecisions{rows: []remediation.Decisions{{User: "U1", Approved: 1}, {User: "U2", Rejected: 1}}})
	code, body := r.getAs("admin", "/people")
	got := sameJSON[gen.People](t, body)
	if code != 200 || got.NamesError == nil || *got.NamesError != "missing_scope" || len(got.Members) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	for _, m := range got.Members {
		if m.Name != nil || m.Handle != nil || m.Title != nil {
			t.Errorf("no names without Slack: %+v", m)
		}
	}
}

func TestPeopleOnlyAskSlackForIdsAndRefuseAReader(t *testing.T) {
	p := &fakeProfiles{profiles: map[string]people.Profile{}}
	r := peopleRig(t, config.Slack{OncallUsers: []string{"U1"}}, p, fakeDecisions{rows: []remediation.Decisions{{User: "legacy row 7", Approved: 1}}})
	if code, _ := r.getAs("admin", "/people"); code != 200 {
		t.Fatal(code)
	}
	// the Directory drops what is no Slack id itself; the handler passes the decider as it is and adds nothing
	if strings.Join(p.asked, ",") != "U1,legacy row 7" {
		t.Errorf("asked %v", p.asked)
	}
	for _, role := range []string{"developer", "read_only"} {
		if code, _ := r.getAs(role, "/people"); code != 403 {
			t.Errorf("%s: %d", role, code)
		}
	}
}

func TestPeopleAFailedDecisionReadIs503AndNeverEmpty(t *testing.T) {
	r := peopleRig(t, config.Slack{OncallUsers: []string{"U1"}}, &fakeProfiles{}, fakeDecisions{err: errors.New("db down")})
	if code, _ := r.getAs("admin", "/people"); code != 503 {
		t.Errorf("%d", code)
	}
	if code, _ := newRig(t).getAs("admin", "/people"); code != 503 {
		t.Errorf("no decision source: %d", code)
	}
}

// blockedSlack never answers inside the Directory's wait: the page must say so, not show two live accounts.
type blockedSlack struct {
	slackx.Reader
	release chan struct{}
}

func (b blockedSlack) UserInfo(ctx context.Context, _ string) (slackx.User, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return slackx.User{Name: "x", Deleted: true}, nil
}

func TestPeopleASlowSlackIsATimeoutNotAllClear(t *testing.T) {
	b := blockedSlack{release: make(chan struct{})}
	t.Cleanup(func() { close(b.release) })
	r := newRig(t, func(d *Deps) {
		d.Config = config.Config{Slack: config.Slack{OncallUsers: []string{"U001", "U002"}}}
		d.Profiles, d.Decisions = people.New(b), fakeDecisions{}
	})
	code, body := r.getAs("admin", "/people")
	got := sameJSON[gen.People](t, body)
	if code != 200 || got.NamesError == nil || *got.NamesError != "timeout" || len(got.Members) != 2 {
		t.Fatalf("%d %s", code, body)
	}
}
