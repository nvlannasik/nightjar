package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func (r *rig) send(method, path, body, token, csrf string) int {
	r.t.Helper()
	return r.do(req{method: method, path: path, body: body, token: token, csrf: csrf}).Code
}

func TestLastAdminCannotBeRemoved(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("ann", "admin")
	self := "/api/v1/users/1"
	for _, body := range []string{`{"role":"developer"}`, `{"disabled":true}`} {
		rec := r.do(req{method: "PATCH", path: self, body: body, token: tok, csrf: csrf})
		if rec.Code != 409 || errCode(t, rec) != "last_admin" {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if n, _ := r.users.ActiveAdmins(context.Background()); n != 1 {
		t.Fatalf("admins %d", n)
	}
	r.addUser("bob", "admin")
	if c := r.send("PATCH", self, `{"role":"developer"}`, tok, csrf); c != 200 {
		t.Fatalf("with two admins: %d", c)
	}
	if n, _ := r.users.ActiveAdmins(context.Background()); n != 1 {
		t.Fatalf("admins %d, want 1", n)
	}
	// ann is now a developer: the admin endpoints refuse her, and bob is the last admin.
	if c := r.send("PATCH", self, `{"role":"admin"}`, tok, csrf); c != 403 {
		t.Fatalf("demoted caller: %d", c)
	}
}

func TestRoleChangeAppliesToLiveSession(t *testing.T) {
	r := newRig(t)
	admin, acsrf := r.signIn("root", "admin")
	utok, _ := r.signIn("ann", "developer")
	role := func() string {
		rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: utok})
		var me struct{ User struct{ Role string } }
		_ = json.Unmarshal(rec.Body.Bytes(), &me)
		return me.User.Role
	}
	if role() != "developer" {
		t.Fatal("start role")
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"role":"read_only"}`, admin, acsrf); c != 200 {
		t.Fatalf("patch %d", c)
	}
	if role() != "read_only" {
		t.Fatalf("role after change: %s", role())
	}
	if c := r.send("GET", "/api/v1/users", "", utok, ""); c != 403 {
		t.Fatalf("list as read_only: %d", c)
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"disabled":true}`, admin, acsrf); c != 200 {
		t.Fatalf("disable %d", c)
	}
	if c := r.send("GET", "/api/v1/auth/me", "", utok, ""); c != 401 {
		t.Fatalf("me after disable: %d", c)
	}
	if r.sess.has(utok) {
		t.Error("disable left the session row")
	}
}

func TestCreateUserValidation(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("root", "admin")
	r.addUser("taken", "developer")
	ok := func(m map[string]any) string {
		base := map[string]any{"username": "newuser", "role": "developer", "password": "long enough pw!"}
		for k, v := range m {
			base[k] = v
		}
		b, _ := json.Marshal(base)
		return string(b)
	}
	cases := []struct {
		name string
		body string
		code int
		err  string
	}{
		{"bad username", ok(map[string]any{"username": "Bad Name"}), 422, "invalid_username"},
		{"short username", ok(map[string]any{"username": "ab"}), 422, "invalid_username"},
		{"bad email", ok(map[string]any{"email": "Ann <a@example.com>"}), 422, "invalid_email"},
		{"bad role", ok(map[string]any{"role": "owner"}), 422, "invalid_role"},
		{"weak password", ok(map[string]any{"password": "short"}), 422, "weak_password"},
		{"username taken", ok(map[string]any{"username": "taken"}), 409, "username_taken"},
		{"created", ok(map[string]any{"email": "N@Example.com"}), 201, ""},
		{"email taken", ok(map[string]any{"username": "other", "email": "n@example.com"}), 409, "email_taken"},
	}
	for _, c := range cases {
		rec := r.do(req{method: "POST", path: "/api/v1/users", body: c.body, token: tok, csrf: csrf})
		if rec.Code != c.code || (c.err != "" && errCode(t, rec) != c.err) {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	if r.users.createdBy == nil || *r.users.createdBy != 1 {
		t.Errorf("created_by: %v", r.users.createdBy)
	}
	if rec := r.login("newuser", "long enough pw!", nil); rec.Code != 200 {
		t.Errorf("new user cannot sign in: %d %s", rec.Code, rec.Body)
	}
}

func TestUserResponseHasNoHash(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("root", "admin")
	r.addUser("ann", "developer")
	paths := []struct{ method, path, body string }{
		{"GET", "/api/v1/users", ""},
		{"GET", "/api/v1/users/2", ""},
		{"PATCH", "/api/v1/users/2", `{"display_name":"Ann"}`},
		{"POST", "/api/v1/users", `{"username":"zed","role":"read_only","password":"long enough pw!"}`},
	}
	for _, p := range paths {
		rec := r.do(req{method: p.method, path: p.path, body: p.body, token: tok, csrf: csrf})
		b := strings.ToLower(rec.Body.String())
		if rec.Code >= 300 || strings.Contains(b, "argon2") || strings.Contains(b, "hash") || strings.Contains(b, "password") {
			t.Errorf("%s %s: %d %s", p.method, p.path, rec.Code, rec.Body)
		}
	}
}

func TestSetPasswordRevokesSessions(t *testing.T) {
	r := newRig(t)
	admin, csrf := r.signIn("root", "admin")
	utok, _ := r.signIn("ann", "developer")
	if c := r.send("POST", "/api/v1/users/2/password", `{"password":"short"}`, admin, csrf); c != 422 {
		t.Fatalf("weak: %d", c)
	}
	if !r.sess.has(utok) {
		t.Fatal("a refused change revoked the session")
	}
	if c := r.send("POST", "/api/v1/users/2/password", `{"password":"brand new password"}`, admin, csrf); c != 204 {
		t.Fatalf("set: %d", c)
	}
	if r.sess.has(utok) {
		t.Error("session survived the password change")
	}
	if c := r.login("ann", "brand new password", nil).Code; c != 200 {
		t.Errorf("new password: %d", c)
	}
	if c := r.login("ann", goodPW, nil).Code; c == 200 {
		t.Error("old password still works")
	}
}

func TestRevokeSessionsAndNotFound(t *testing.T) {
	r := newRig(t)
	admin, csrf := r.signIn("root", "admin")
	utok, _ := r.signIn("ann", "developer")
	if c := r.send("DELETE", "/api/v1/users/2/sessions", "", admin, csrf); c != 204 || r.sess.has(utok) {
		t.Fatalf("revoke: %d", c)
	}
	for _, p := range []struct{ m, path, body string }{
		{"GET", "/api/v1/users/99", ""},
		{"PATCH", "/api/v1/users/99", `{"role":"admin"}`},
		{"POST", "/api/v1/users/99/password", `{"password":"brand new password"}`},
		{"DELETE", "/api/v1/users/99/sessions", ""},
	} {
		if c := r.send(p.m, p.path, p.body, admin, csrf); c != 404 {
			t.Errorf("%s %s: %d", p.m, p.path, c)
		}
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"role":"owner"}`, admin, csrf); c != 422 {
		t.Errorf("bad role: %d", c)
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"email":"nope"}`, admin, csrf); c != 422 {
		t.Errorf("bad email: %d", c)
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"email":"a@example.com","display_name":"Ann"}`, admin, csrf); c != 200 {
		t.Errorf("edit: %d", c)
	}
	if c := r.send("PATCH", "/api/v1/users/2", `{"email":""}`, admin, csrf); c != 200 {
		t.Errorf("clear email: %d", c)
	}
}

func TestEnterReleasesOnPanic(t *testing.T) {
	s := &Server{d: Deps{Throttle: panicThrottle{}, Now: time.Now, Log: slog.Default()}}
	func() {
		defer func() { _ = recover() }()
		_, _ = s.enter(context.Background(), "ann", "")
	}()
	s.inflight.Range(func(k, _ any) bool { t.Fatalf("a panic left the in-flight slot %v held", k); return false })
}
