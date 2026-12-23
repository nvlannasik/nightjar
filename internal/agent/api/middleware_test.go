package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func routeURL(rt route) string {
	u := "/api/v1" + strings.ReplaceAll(rt.pattern, "{id}", "1")
	if rt.op == "getMemoryKey" { // a required query parameter is bound before the role check runs
		u += "?name=x"
	}
	return u
}

func codeOf(rec *httptest.ResponseRecorder) string {
	var b struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return b.Error.Code
}

func TestUnauthenticatedIs401AndLowRoleIs403(t *testing.T) {
	r := newRig(t)
	n := 0
	for _, rt := range routes {
		need := minRole[rt.op]
		for _, role := range []Role{"", RoleReadOnly, RoleDeveloper, RoleAdmin} {
			q := req{method: rt.method, path: routeURL(rt), body: "{}"}
			if role != "" {
				n++ // a fresh session each time: logout ends its own
				q.token, q.csrf = r.signIn("u"+strconv.Itoa(n), string(role))
			}
			rec := r.do(q)
			got, code := rec.Code, codeOf(rec)
			denied := got == 401 && code == "unauthenticated" || got == 403
			switch {
			case need == public:
				if denied {
					t.Errorf("%s as %q: %d %s, public", rt.op, role, got, code)
				}
			case role == "":
				if got != 401 || code != "unauthenticated" {
					t.Errorf("%s anonymous: %d %s", rt.op, got, code)
				}
			case !role.AtLeast(need):
				if got != 403 || code != "forbidden" {
					t.Errorf("%s as %s: %d %s, want 403 forbidden", rt.op, role, got, code)
				}
			default:
				if denied {
					t.Errorf("%s as %s: %d %s, want allowed", rt.op, role, got, code)
				}
			}
		}
	}
}

func TestUnauthenticatedBadBodyIs401Not400(t *testing.T) {
	r := newRig(t)
	for _, q := range []req{
		{method: "POST", path: "/api/v1/users", body: "{not json"},
		{method: "GET", path: "/api/v1/users/notanumber"},
		{method: "POST", path: "/api/v1/auth/password", body: "[[["},
	} {
		if rec := r.do(q); rec.Code != 401 {
			t.Errorf("%s %s: %d", q.method, q.path, rec.Code)
		}
	}
}

func TestUnknownPathAndMethodAnswerErrorShape(t *testing.T) {
	r := newRig(t)
	rec := r.do(req{method: "GET", path: "/api/v1/nope"})
	if rec.Code != 404 || errCode(t, rec) != "not_found" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("404: %d %s", rec.Code, rec.Body)
	}
	rec = r.do(req{method: "DELETE", path: "/api/v1/auth/me"})
	if rec.Code != 405 || errCode(t, rec) != "method_not_allowed" || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("405: %d %s allow=%q", rec.Code, rec.Body, rec.Header().Get("Allow"))
	}
}

func TestCSRFRequiredOnWrites(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("ann", "developer")
	post := func(csrfTok string, hdr map[string]string) int {
		rec := r.do(req{method: "POST", path: "/api/v1/auth/logout", token: tok, csrf: csrfTok, hdr: hdr})
		if rec.Code == 403 && errCode(t, rec) != "csrf" {
			t.Errorf("403 code %s", rec.Body)
		}
		return rec.Code
	}
	if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 200 {
		t.Errorf("GET needs no token: %d", rec.Code)
	}
	if c := post("", nil); c != 403 {
		t.Errorf("no token: %d", c)
	}
	if c := post("wrong", nil); c != 403 {
		t.Errorf("wrong token: %d", c)
	}
	if c := post(csrf, map[string]string{"Origin": "https://evil.example"}); c != 403 {
		t.Errorf("foreign origin: %d", c)
	}
	if c := post(csrf, map[string]string{"Origin": "null"}); c != 403 {
		t.Errorf("null origin: %d", c)
	}
	// R3: the scheme is ignored (TLS ends at Cloudflare); httptest's Host is example.com
	if c := post(csrf, map[string]string{"Origin": "https://example.com"}); c != 204 {
		t.Errorf("same host over https: %d", c)
	}
	r2 := newRig(t)
	tok2, csrf2 := r2.signIn("bob", "developer")
	if rec := r2.do(req{method: "POST", path: "/api/v1/auth/logout", token: tok2, csrf: csrf2}); rec.Code != 204 {
		t.Errorf("no origin header: %d", rec.Code)
	}
	if rec := r.login("ann", goodPW, map[string]string{"Origin": "https://example.com"}); rec.Code != 200 {
		t.Errorf("login needs no token: %d", rec.Code)
	}
}

func TestRouteTableMatchesSpec(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for path, methods := range doc.Paths {
		for method, v := range methods {
			if op, ok := v.(map[string]any); ok {
				want[strings.ToUpper(method)+" "+path] = op["operationId"].(string)
			}
		}
	}
	got := map[string]string{}
	for _, rt := range routes {
		got[rt.method+" "+rt.pattern] = rt.op
	}
	if len(got) != len(routes) || len(got) != len(want) {
		t.Fatalf("table has %d routes (%d distinct), spec %d", len(routes), len(got), len(want))
	}
	for k, op := range want {
		if got[k] != op {
			t.Errorf("%s: table %q, spec %q", k, got[k], op)
		}
	}
}

// Every generated operation name must resolve in minRole: an unknown one is refused even for an admin.
func TestEveryGeneratedOperationResolvesInMinRole(t *testing.T) {
	r := newRig(t)
	for i, rt := range routes {
		tk, cs := r.signIn("root"+strconv.Itoa(i), "admin") // logout ends its own session
		if _, ok := minRole[rt.op]; !ok {
			t.Errorf("%s not in minRole", rt.op)
		}
		rec := r.do(req{method: rt.method, path: routeURL(rt), body: "{}", token: tk, csrf: cs})
		if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized && codeOf(rec) == "unauthenticated" {
			t.Errorf("%s refused for admin: %s", rt.op, rec.Body)
		}
	}
}

func TestClientIP(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.7": "203.0.113.7", "2001:db8::1": "2001:db8::1", "garbage": "", "": ""} {
		hr := httptest.NewRequest("GET", "/", nil)
		if in != "" {
			hr.Header.Set("X-Real-IP", in)
		}
		if got := clientIP(hr); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
