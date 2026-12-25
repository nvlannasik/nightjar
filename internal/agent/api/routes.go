package api

import (
	"strings"
	"time"
)

// route is one method + path of the spec with its operationId. The whole-handler gate needs the operation
// before the generated router runs, so it matches this table; TestRouteTableMatchesSpec pins it to openapi.yaml.
type route struct{ method, pattern, op string }

var routes = []route{
	{"POST", "/auth/login", "login"},
	{"POST", "/auth/logout", "logout"},
	{"GET", "/auth/me", "me"},
	{"POST", "/auth/password", "changeOwnPassword"},
	{"GET", "/users", "listUsers"},
	{"POST", "/users", "createUser"},
	{"GET", "/users/{id}", "getUser"},
	{"PATCH", "/users/{id}", "updateUser"},
	{"POST", "/users/{id}/password", "setUserPassword"},
	{"DELETE", "/users/{id}/sessions", "revokeUserSessions"},
	{"GET", "/overview", "getOverview"},
	{"GET", "/incidents", "listIncidents"},
	{"GET", "/incidents/open-count", "countOpenIncidents"}, // before {id}: resolve takes the first match
	{"GET", "/incidents/{id}", "getIncident"},
	{"GET", "/incidents/{id}/harness", "getIncidentHarness"},
	{"GET", "/incidents/{id}/postmortem", "getPostmortem"},
	{"GET", "/postmortems", "listPostmortems"},
	{"GET", "/digests", "listDigests"},
	{"GET", "/hosts", "listHosts"},
	{"GET", "/hosts/{id}", "getHost"},
	{"GET", "/clusters", "listClusters"},
	{"GET", "/clusters/{name}/hosts", "listClusterHosts"},
	{"GET", "/clusters/{name}/inventory", "getClusterInventory"},
	{"GET", "/clusters/{name}/model", "getClusterModel"},
	{"GET", "/topology", "getTopology"},
	{"GET", "/memory/alerts", "listMemoryKeys"},
	{"GET", "/memory/alerts/key", "getMemoryKey"},
	{"GET", "/memory/threads", "listThreads"},
	{"GET", "/memory/threads/{ts}", "getThread"},
	{"POST", "/threads/{ts}/messages", "askThread"},
	{"GET", "/agent/context", "getAgentContext"},
	{"GET", "/agent/prompt", "getAgentPrompt"},
	{"GET", "/agent/skills/{name}", "getAgentSkill"},
	{"GET", "/harness", "getHarness"},
	{"GET", "/harness/gates/{name}", "getHarnessGate"},
	{"GET", "/traces/{ts}", "getTrace"},
	{"GET", "/replay/candidates", "listReplayCandidates"},
	{"GET", "/bench/history", "getBenchHistory"},
	{"POST", "/remediations/{id}/decision", "decideRemediation"},
	{"GET", "/people", "getPeople"},
}

// routeBudgets are the operations that may take longer than requestBudget: the hosts reads keep TS's 25 s
// (12 s per cluster, one cluster at a time never blanks the rest) and the inventory its 10 s plus the hop.
// A var so a test can shorten one.
var routeBudgets = map[string]time.Duration{
	"listHosts": hostsBudget, "listClusterHosts": hostsBudget, "getHost": hostsBudget,
	"getClusterInventory": 11 * time.Second,
	"getTrace":            traceBudget,
}

// traceBudget is a trace export's: a 16 MB read, its decoding and its encoding, which 10 s does not promise on
// the Pi. Writing the response to a slow client is not bounded by it (the server sets no write deadline).
const traceBudget = 30 * time.Second

// budgetOf is the time one request of op may take, from the gate to the last byte.
func budgetOf(op string) time.Duration {
	if d, ok := routeBudgets[op]; ok {
		return d
	}
	return requestBudget
}

func matchPath(pattern, path string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i, p := range ps {
		if strings.HasPrefix(p, "{") {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if p != xs[i] {
			return false
		}
	}
	return true
}

// resolve returns the operationId of method+path (path relative to /api/v1). When the path exists under
// other methods, allow lists them for the 405.
func resolve(method, path string) (op string, allow []string) {
	for _, rt := range routes {
		if !matchPath(rt.pattern, path) {
			continue
		}
		if rt.method == method {
			return rt.op, nil
		}
		allow = append(allow, rt.method)
	}
	return "", allow
}
