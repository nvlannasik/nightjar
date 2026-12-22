package api

import "strings"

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
