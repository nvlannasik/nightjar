package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

type auditLine struct {
	Msg      string
	ActorID  *int64 `json:"actor_id"`
	TargetID *int64 `json:"target_id"`
	Address  string
	Role     string
}

// audited returns the audit lines written since the last call.
func (r *rig) audited() (out []string) {
	r.t.Helper()
	for _, ln := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		var a auditLine
		if err := json.Unmarshal([]byte(ln), &a); err != nil || !strings.HasPrefix(a.Msg, "[audit] ") {
			continue
		}
		if a.ActorID == nil || a.TargetID == nil || a.Address != owner["X-Real-IP"] {
			r.t.Errorf("incomplete line: %s", ln)
			continue
		}
		b, _ := json.Marshal([]any{strings.TrimPrefix(a.Msg, "[audit] "), *a.ActorID, *a.TargetID, a.Role})
		out = append(out, string(b))
	}
	return out
}

func TestAuditLines(t *testing.T) {
	r := newRig(t)
	const typedInTheWrongBox, wrongPW, newPW = "my-real-passw0rd", "wrong-password-here", "another long password"
	r.addUser("root", "admin") // id 1
	r.login(typedInTheWrongBox, "x", owner)
	r.login("root", wrongPW, owner)
	r.now = r.now.Add(time.Minute)
	rec := r.login("root", goodPW, owner)
	tok := rec.Result().Cookies()[0].Value
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	send := func(want int, method, path, body string) {
		t.Helper()
		if rec := r.do(req{method: method, path: path, body: body, token: tok, csrf: me.CSRF, hdr: owner}); rec.Code != want {
			t.Fatalf("%s %s %s: %d %s", method, path, body, rec.Code, rec.Body)
		}
	}
	send(201, "POST", "/api/v1/users", `{"username":"ann","role":"read_only","password":"`+goodPW+`"}`)
	send(200, "PATCH", "/api/v1/users/2", `{"role":"developer"}`)
	send(200, "PATCH", "/api/v1/users/2", `{"disabled":true}`)
	send(200, "PATCH", "/api/v1/users/2", `{"disabled":false}`)
	send(200, "PATCH", "/api/v1/users/2", `{"display_name":"Ann"}`)
	send(204, "POST", "/api/v1/users/2/password", `{"password":"`+newPW+`"}`)
	send(204, "DELETE", "/api/v1/users/2/sessions", "")
	send(409, "PATCH", "/api/v1/users/1", `{"disabled":true}`) // refused: the last admin
	send(204, "POST", "/api/v1/auth/password", `{"current_password":"`+goodPW+`","new_password":"`+newPW+`"}`)
	send(204, "POST", "/api/v1/auth/logout", "")

	want := []string{
		`["sign-in failed",0,0,""]`,
		`["sign-in failed",0,1,""]`,
		`["sign-in succeeded",1,1,""]`,
		`["user created",1,2,"read_only"]`,
		`["user role changed",1,2,"developer"]`,
		`["user disabled",1,2,""]`,
		`["user enabled",1,2,""]`,
		`["user password set",1,2,""]`,
		`["user sessions revoked",1,2,""]`,
		`["own password changed",1,1,""]`,
		`["sign-out",1,1,""]`,
	}
	if got := r.audited(); !slices.Equal(got, want) {
		t.Errorf("audit lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, secret := range []string{typedInTheWrongBox, wrongPW, goodPW, newPW, tok, me.CSRF, "argon2"} {
		if strings.Contains(r.logs.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}
