package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
)

var errNoDecisions = errors.New("no decision source")

func rule(r people.Rule) gen.Rule {
	return gen.Rule{Open: r.Open, Count: r.Count, ViaOnCall: r.ViaOnCall, Setting: r.Setting}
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
	ids, listed, byUser := peopleIDs(s, approvers, decisions)
	admins, err := h.d.Users.ActiveAdmins(ctx)
	if err != nil {
		return nil, h.unavailable(ctx, "count admins", err)
	}
	dashboard, err := h.dashboardDeciders(ctx, ids)
	if err != nil {
		return nil, h.unavailable(ctx, "look up deciders", err)
	}
	var profiles map[string]people.Profile
	var code string
	if h.d.Profiles != nil { // an account of this dashboard has no Slack profile to ask for
		profiles, code = h.d.Profiles.Profiles(ctx, slices.DeleteFunc(slices.Clone(ids), func(id string) bool { _, ok := dashboard[id]; return ok }))
	}
	name := func(id string) string {
		if n, ok := dashboard[id]; ok {
			return n.name
		}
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
	out := gen.People{NamesError: nilIfEmpty(code), Members: make([]gen.Member, 0, len(ids)),
		Policy: gen.PeoplePolicy{Approve: rule(pol.Approve), Mention: rule(pol.Mention), Paged: rule(pol.Paged), DashboardAdmins: admins}}
	for _, id := range ids {
		p, d := profiles[id], byUser[id]
		dash, isDash := dashboard[id]
		if isDash {
			p.Name = dash.name
		}
		out.Members = append(out.Members, gen.Member{Id: id, Name: nilIfEmpty(p.Name), Handle: nilIfEmpty(p.Handle), Title: nilIfEmpty(p.Title), Deactivated: p.Deactivated,
			OnCall: slices.Contains(s.OncallUsers, id), Approver: slices.Contains(approvers, id) || dash.admin, Allowed: slices.Contains(s.AllowedUsers, id),
			Listed: slices.Contains(listed, id), Approved: d.Approved, Rejected: d.Rejected, LastApproval: d.LastApproval})
	}
	return gen.GetPeople200JSONResponse(out), nil
}

// peopleIDs is everybody the page lists: those on a list first, then the deciders on none, and each decider's row.
func peopleIDs(s config.Slack, approvers []string, decisions []remediation.Decisions) (ids, listed []string, byUser map[string]remediation.Decisions) {
	byUser = map[string]remediation.Decisions{}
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
	return ids, listed, byUser
}

// dashboardDecider is an account of this dashboard that decided: its username, and whether it is an active admin
// now, which is what lets it approve.
type dashboardDecider struct {
	name  string
	admin bool
}

// dashboardDeciders is the ids that are dashboard accounts (remediation.DashboardUser's), each with whether the
// account is an active admin today. An id of an account that is gone or no longer an admin is still named.
func (h *handlers) dashboardDeciders(ctx context.Context, ids []string) (map[string]dashboardDecider, error) {
	out := map[string]dashboardDecider{}
	for _, id := range ids {
		name, ok := remediation.DashboardName(id)
		if !ok {
			continue
		}
		u, found, err := h.d.Users.ByUsername(ctx, name)
		if err != nil {
			return nil, err
		}
		out[id] = dashboardDecider{name: name, admin: found && u.Role == string(RoleAdmin) && !u.Disabled}
	}
	return out, nil
}
