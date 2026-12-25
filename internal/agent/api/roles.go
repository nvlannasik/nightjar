package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// Role is a user's role: admin includes developer includes read_only.
type Role string

// The roles, stored as these exact strings.
const (
	RoleAdmin     Role = "admin"
	RoleDeveloper Role = "developer"
	RoleReadOnly  Role = "read_only"

	public Role = "public" // no sign-in needed
)

var rank = map[Role]int{RoleReadOnly: 1, RoleDeveloper: 2, RoleAdmin: 3}

// AtLeast reports whether r grants min. An unknown role grants nothing.
func (r Role) AtLeast(min Role) bool { return rank[r] > 0 && rank[r] >= rank[min] }

// minRole is the least role each operation (by operationId) needs; a test pins it to the spec.
var minRole = map[string]Role{
	"login":              public,
	"logout":             RoleReadOnly,
	"me":                 RoleReadOnly,
	"changeOwnPassword":  RoleReadOnly,
	"listUsers":          RoleAdmin,
	"createUser":         RoleAdmin,
	"getUser":            RoleAdmin,
	"updateUser":         RoleAdmin,
	"setUserPassword":    RoleAdmin,
	"revokeUserSessions": RoleAdmin,

	"getOverview":        RoleReadOnly,
	"listIncidents":      RoleReadOnly,
	"countOpenIncidents": RoleReadOnly,
	"getIncident":        RoleReadOnly,
	"getIncidentHarness": RoleDeveloper, // tool arguments and results: more than a reader of the list needs
	"getPostmortem":      RoleReadOnly,
	"listPostmortems":    RoleReadOnly,
	"listDigests":        RoleReadOnly,

	"listHosts":           RoleReadOnly,
	"getHost":             RoleReadOnly,
	"listClusterHosts":    RoleReadOnly,
	"listClusters":        RoleReadOnly,
	"getClusterInventory": RoleReadOnly,
	"getClusterModel":     RoleReadOnly,
	"getTopology":         RoleReadOnly,

	// The pages about the agent itself: its memory, prompts and traces are for those who run it.
	"listMemoryKeys":       RoleDeveloper,
	"getMemoryKey":         RoleDeveloper,
	"listThreads":          RoleDeveloper,
	"getThread":            RoleDeveloper,
	"askThread":            RoleDeveloper, // it makes the agent run a turn, on the agent's own cost
	"getAgentContext":      RoleDeveloper,
	"getAgentPrompt":       RoleDeveloper,
	"getAgentSkill":        RoleDeveloper,
	"getHarness":           RoleDeveloper,
	"getHarnessGate":       RoleDeveloper,
	"getTrace":             RoleDeveloper,
	"listReplayCandidates": RoleDeveloper,
	"getBenchHistory":      RoleDeveloper,
	"getPeople":            RoleAdmin, // who may approve is a claim about access
	"decideRemediation":    RoleAdmin, // the access path to a write on a cluster
}

// roleMiddleware is the strict middleware: the generated code hands it each operation's operationId, so
// the role check is a lookup in minRole. An operation missing from the map is refused, never allowed.
func roleMiddleware(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
	// the generated code names the operation in Go style ("ListUsers"); the spec's operationId is "listUsers"
	need, known := minRole[strings.ToLower(operationID[:1])+operationID[1:]]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if known && need == public {
			return next(ctx, w, r, req)
		}
		u, ok := userFrom(ctx)
		if !ok {
			return nil, errUnauthenticated
		}
		if !known || !Role(u.Role).AtLeast(need) {
			return nil, errForbidden
		}
		return next(ctx, w, r, req)
	}
}
