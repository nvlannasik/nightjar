package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
)

var errNoDecisions = errors.New("no decision source")

func rule(r people.Rule) gen.Rule {
	return gen.Rule{Open: r.Open, Count: r.Count, ViaOnCall: r.ViaOnCall, Setting: r.Setting}
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// GetPeople answers who may approve, who may mention the agent and who is paged (the rules the Slack handlers
// enforce, from the same functions), and each person's decisions of the last 30 days. Listed people come first,
// by name; a decider on no list follows. A Slack failure leaves the ids, with the error code in names_error.
func (h *handlers) GetPeople(ctx context.Context, _ gen.GetPeopleRequestObject) (gen.GetPeopleResponseObject, error) {
	if h.d.Decisions == nil {
		return nil, h.unavailable(ctx, "read decisions", errNoDecisions)
	}
	decisions, err := h.d.Decisions.DecisionsByUser(ctx)
	if err != nil {
		return nil, h.unavailable(ctx, "read decisions", err)
	}
	s := h.d.Config.Slack
	approvers := people.ApproversOf(s.ApproverUsers, s.OncallUsers)
	byUser := map[string]remediation.Decisions{}
	var ids, listed []string
	for _, list := range [][]string{s.OncallUsers, approvers, s.AllowedUsers} {
		for _, id := range list {
			if !slices.Contains(listed, id) {
				listed = append(listed, id)
			}
		}
	}
	ids = append(ids, listed...)
	for _, d := range decisions {
		byUser[d.User] = d
		if !slices.Contains(ids, d.User) {
			ids = append(ids, d.User)
		}
	}
	var profiles map[string]people.Profile
	var code string
	if h.d.Profiles != nil {
		profiles, code = h.d.Profiles.Profiles(ctx, ids)
	}
	name := func(id string) string {
		if n := profiles[id].Name; n != "" {
			return n
		}
		return id
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		la, lb := slices.Contains(listed, a), slices.Contains(listed, b)
		if la != lb {
			if la {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(name(a)), strings.ToLower(name(b)))
	})
	pol := people.PolicyOf(s)
	out := gen.People{NamesError: orNil(code), Members: make([]gen.Member, 0, len(ids)),
		Policy: gen.PeoplePolicy{Approve: rule(pol.Approve), Mention: rule(pol.Mention), Paged: rule(pol.Paged)}}
	for _, id := range ids {
		p, d := profiles[id], byUser[id]
		out.Members = append(out.Members, gen.Member{Id: id, Name: orNil(p.Name), Handle: orNil(p.Handle), Title: orNil(p.Title), Deactivated: p.Deactivated,
			OnCall: slices.Contains(s.OncallUsers, id), Approver: slices.Contains(approvers, id), Allowed: slices.Contains(s.AllowedUsers, id),
			Listed: slices.Contains(listed, id), Approved: d.Approved, Rejected: d.Rejected, LastApproval: d.LastApproval})
	}
	return gen.GetPeople200JSONResponse(out), nil
}
