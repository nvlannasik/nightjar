package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/approval"
)

type decideCall struct {
	id      int64
	by      string
	approve bool
}

type fakeDecider struct {
	mu    sync.Mutex
	calls []decideCall
	d     approval.Decision
	err   error
}

func (f *fakeDecider) Decide(_ context.Context, id int64, by string, approve bool) (approval.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, decideCall{id, by, approve})
	return f.d, f.err
}

func decideRig(t *testing.T, f *fakeDecider) *rig {
	t.Helper()
	return newRig(t, func(d *Deps) {
		if f != nil {
			d.Decider = func() FixDecider { return f }
		}
	})
}

func (r *rig) decide(token, csrf, id, body string) (int, string) {
	r.t.Helper()
	rec := r.do(req{method: "POST", path: "/api/v1/remediations/" + id + "/decision", body: body, token: token, csrf: csrf})
	return rec.Code, rec.Body.String()
}

func TestDecideRemediationIsAnAdminOperation(t *testing.T) {
	if minRole["decideRemediation"] != RoleAdmin {
		t.Fatalf("minRole = %q: a write on a cluster needs the admin role", minRole["decideRemediation"])
	}
	f := &fakeDecider{d: approval.Executing}
	r := decideRig(t, f)
	for _, role := range []string{"developer", "read_only"} {
		tok, csrf := r.signIn("u-"+role, role)
		if code, _ := r.decide(tok, csrf, "7", `{"decision":"approve"}`); code != 403 {
			t.Errorf("%s: %d, want 403", role, code)
		}
	}
	if code, body := r.decide("", "", "7", `{"decision":"approve"}`); code != 401 {
		t.Errorf("no session: %d %s", code, body)
	}
	tok, csrf := r.signIn("alice", "admin")
	if code, body := r.decide(tok, "", "7", `{"decision":"approve"}`); code != 403 || !strings.Contains(body, `"csrf"`) {
		t.Errorf("no CSRF token: %d %s", code, body)
	}
	if code, _ := r.decide(tok, "not-the-token", "7", `{"decision":"approve"}`); code != 403 {
		t.Errorf("wrong CSRF token: %d", code)
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refused request reached the flow: %v", f.calls)
	}
	// a disabled admin's session is no session
	alice, _, _ := r.users.ByUsername(context.Background(), "alice")
	r.users.disable(alice.ID)
	if code, _ := r.decide(tok, csrf, "7", `{"decision":"approve"}`); code != 401 || len(f.calls) != 0 {
		t.Errorf("disabled admin: %d, calls %v", code, f.calls)
	}
}

func TestDecideRemediationAnswersAfterTheClaim(t *testing.T) {
	f := &fakeDecider{d: approval.Executing}
	r := decideRig(t, f)
	tok, csrf := r.signIn("alice", "admin")
	code, body := r.decide(tok, csrf, "7", `{"decision":"approve"}`)
	if code != 202 || sameJSON[gen.DecisionExecuting](t, body).Status != gen.Executing {
		t.Fatalf("approve: %d %s", code, body)
	}
	f.d = approval.Rejected
	code, body = r.decide(tok, csrf, "8", `{"decision":"reject"}`)
	if code != 200 || sameJSON[gen.DecisionRejected](t, body).Status != gen.Rejected {
		t.Fatalf("reject: %d %s", code, body)
	}
	want := []decideCall{{7, "dashboard:alice", true}, {8, "dashboard:alice", false}}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
	// one line per decision: the id, the decision and who, never what would run
	var n int
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if !strings.Contains(line, "remediation decision") {
			continue
		}
		n++
		for _, must := range []string{`"remediation":7`, `"decision":"approve"`, `"by":"dashboard:alice"`, `"outcome":"executing"`} {
			if n == 1 && !strings.Contains(line, must) {
				t.Errorf("log line %s lacks %s", line, must)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d log lines for 2 decisions:\n%s", n, r.logs.String())
	}
}

func TestDecideRemediationRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		d    approval.Decision
		err  error
		code int
		want string
	}{
		{"expired", approval.Expired, nil, 409, "expired"},
		{"decided", approval.AlreadyDecided, nil, 409, "already_decided"},
		{"unknown", approval.NotFound, nil, 404, "not_found"},
		{"stopping", 0, approval.ErrStopping, 503, "unavailable"},
		{"unwired", 0, approval.ErrNoDecisions, 503, "unavailable"},
		{"store down", 0, errors.New("connection refused"), 503, "unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := decideRig(t, &fakeDecider{d: c.d, err: c.err})
			tok, csrf := r.signIn("alice", "admin")
			code, body := r.decide(tok, csrf, "7", `{"decision":"approve"}`)
			if code != c.code || !strings.Contains(body, `"code":"`+c.want+`"`) {
				t.Fatalf("%d %s, want %d %s", code, body, c.code, c.want)
			}
			if strings.Contains(body, "connection refused") {
				t.Errorf("the store's error text reached the caller: %s", body)
			}
		})
	}
	r := decideRig(t, nil) // an agent with no remediation flow
	tok, csrf := r.signIn("alice", "admin")
	if code, body := r.decide(tok, csrf, "7", `{"decision":"approve"}`); code != 503 || !strings.Contains(body, "unavailable") {
		t.Errorf("no flow: %d %s", code, body)
	}
	r = newRig(t, func(d *Deps) { d.Decider = func() FixDecider { return nil } })
	tok, csrf = r.signIn("alice", "admin")
	if code, _ := r.decide(tok, csrf, "7", `{"decision":"approve"}`); code != 503 {
		t.Errorf("a flow not built yet: %d", code)
	}
}

func TestDecideRemediationBodies(t *testing.T) {
	f := &fakeDecider{d: approval.Executing}
	r := decideRig(t, f)
	tok, csrf := r.signIn("alice", "admin")
	for _, c := range []struct {
		id, body string
		code     int
	}{
		{"7", `{}`, 422}, {"7", `{"decision":"maybe"}`, 422}, {"7", `{"decision":"APPROVE"}`, 422}, {"7", `{"decision":""}`, 422},
		{"7", `{"decision":null}`, 422}, {"7", ``, 400}, {"7", `not json`, 400}, {"seven", `{"decision":"approve"}`, 400},
	} {
		if code, body := r.decide(tok, csrf, c.id, c.body); code != c.code {
			t.Errorf("%s %q: %d %s, want %d", c.id, c.body, code, body, c.code)
		}
	}
	if code, body := r.decide(tok, csrf, "7", `{"decision":"maybe"}`); !strings.Contains(body, `"invalid_decision"`) {
		t.Errorf("%d %s", code, body)
	}
	if len(f.calls) != 0 {
		t.Fatalf("a bad body reached the flow: %v", f.calls)
	}
}

// A dashboard decider is a person with a name and no Slack lookup, on the incident's page.
func TestADashboardDeciderIsNamedWithoutSlack(t *testing.T) {
	fx := newIncRig(t)
	slack, dash := "U001", remediation.DashboardUser("alice")
	fx.rem.recs = []remediation.Record{{ID: 1, Action: "k8s_rollout_restart", Status: "succeeded", ApprovedBy: &dash}, {ID: 2, Action: "k8s_scale", Status: "rejected", ApprovedBy: &slack}}
	fx.names.names = map[string]string{"U001": "Ada"}
	d := fx.detail(t)
	if p := d.Remediations[0].ApprovedBy; p == nil || p.Id != "dashboard:alice" || p.Name == nil || *p.Name != "alice" {
		t.Fatalf("dashboard decider = %+v", p)
	}
	if p := d.Remediations[1].ApprovedBy; p.Id != "U001" || *p.Name != "Ada" {
		t.Fatalf("slack decider = %+v", p)
	}
	for _, id := range fx.names.asked {
		if strings.HasPrefix(id, "dashboard:") {
			t.Errorf("asked Slack about %q", id)
		}
	}
}

func TestPeopleCountsActiveAdminsAndNamesDashboardDeciders(t *testing.T) {
	last := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	p := &fakeProfiles{profiles: map[string]people.Profile{"UONCALL": {Name: "Dina"}}}
	r := peopleRig(t, config.Slack{OncallUsers: []string{"UONCALL"}}, p, fakeDecisions{rows: []remediation.Decisions{
		{User: "dashboard:alice", Approved: 2, LastApproval: &last},
		{User: "dashboard:gone", Rejected: 1},
		{User: "dashboard:nobody", Approved: 1},
		{User: "UONCALL", Approved: 1},
	}})
	r.addUser("alice", "admin")
	r.addUser("bob", "admin")
	r.users.disable(r.addUser("carol", "admin").ID)
	r.addUser("dave", "developer")
	r.addUser("gone", "developer") // was an admin when it decided; not any more
	code, body := r.getAs("admin", "/people")
	if code != 200 {
		t.Fatal(code, body)
	}
	got := sameJSON[gen.People](t, body)
	// the three admins of the rig: alice, bob, and the one getAs just signed in, but not disabled carol
	if got.Policy.DashboardAdmins != 3 {
		t.Errorf("dashboard_admins = %d, want the active admins (alice, bob, the caller)", got.Policy.DashboardAdmins)
	}
	by := map[string]gen.Member{}
	for _, m := range got.Members {
		by[m.Id] = m
	}
	a := by["dashboard:alice"]
	if a.Name == nil || *a.Name != "alice" || !a.Approver || a.Approved != 2 || a.Listed || a.OnCall || a.Deactivated || a.LastApproval == nil {
		t.Errorf("alice = %+v", a)
	}
	if g := by["dashboard:gone"]; g.Name == nil || *g.Name != "gone" || g.Approver || g.Rejected != 1 {
		t.Errorf("a decider who is no admin now is named and no approver: %+v", g)
	}
	if n := by["dashboard:nobody"]; n.Name == nil || *n.Name != "nobody" || n.Approver {
		t.Errorf("a decider with no account is named and no approver: %+v", n)
	}
	for _, id := range p.asked {
		if strings.HasPrefix(id, "dashboard:") {
			t.Errorf("asked Slack about %q", id)
		}
	}
	if by["UONCALL"].Name == nil || *by["UONCALL"].Name != "Dina" {
		t.Errorf("Slack members are as before: %+v", by["UONCALL"])
	}
}

func TestPeopleAnActiveAdminCountFailureIsUnavailable(t *testing.T) {
	r := peopleRig(t, config.Slack{}, &fakeProfiles{}, fakeDecisions{})
	tok, _ := r.signIn("root", "admin")
	r.users.adminsErr = errors.New("db down")
	if rec := r.do(req{method: "GET", path: "/api/v1/people", token: tok}); rec.Code != 503 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
