package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/users"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

const goodPW = "correct horse battery"

type rig struct {
	t              *testing.T
	h              http.Handler
	users          *fakeUsers
	sess           *fakeSessions
	thr            *fakeThrottle
	inc            *fakeIncidents
	now            time.Time
	logs           bytes.Buffer // the server's log, JSON lines
	verify         int          // calls to the verifier
	vErr           error
	hErr           error
	entered, block chan struct{} // when set, the verifier announces itself and waits
}

func newRig(t *testing.T, opts ...func(*Deps)) *rig {
	t.Helper()
	r := &rig{t: t, inc: &fakeIncidents{}, users: newFakeUsers(), thr: newFakeThrottle(), now: time.Unix(1_800_000_000, 0)}
	r.sess = newFakeSessions(r.users)
	d := Deps{
		Users: r.users, Sessions: r.sess, Throttle: r.thr, Incidents: r.inc, Now: func() time.Time { return r.now },
		Log: slog.New(slog.NewJSONHandler(&r.logs, nil)),
		Verify: func(p, e string) (bool, error) {
			r.verify++
			if r.entered != nil {
				r.entered <- struct{}{}
				<-r.block
			}
			if r.vErr != nil {
				return false, r.vErr
			}
			return passhash.Verify(p, e)
		},
		Hash: func(p string) (string, error) {
			if r.hErr != nil {
				return "", r.hErr
			}
			return passhash.Hash(p)
		},
	}
	for _, o := range opts {
		o(&d)
	}
	srv, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	r.h = srv.Handler()
	return r
}

func (r *rig) addUser(name, role string) users.User {
	r.t.Helper()
	h, err := passhash.Hash(goodPW)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.users.add(name, role, h)
}

type req struct {
	method, path, body string
	token, csrf        string
	hdr                map[string]string
}

func (r *rig) do(q req) *httptest.ResponseRecorder {
	r.t.Helper()
	hr := httptest.NewRequest(q.method, q.path, strings.NewReader(q.body))
	if q.token != "" {
		hr.AddCookie(&http.Cookie{Name: cookieName, Value: q.token})
	}
	if q.csrf != "" {
		hr.Header.Set("X-CSRF-Token", q.csrf)
	}
	for k, v := range q.hdr {
		hr.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, hr)
	return rec
}

func (r *rig) login(name, pw string, hdr map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"username": name, "password": pw})
	return r.do(req{method: "POST", path: "/api/v1/auth/login", body: string(b), hdr: hdr})
}

// signIn creates the user, signs in and returns the cookie token and csrf token.
func (r *rig) signIn(name, role string) (token, csrf string) {
	r.t.Helper()
	r.addUser(name, role)
	rec := r.login(name, goodPW, nil)
	if rec.Code != 200 {
		r.t.Fatalf("login %d %s", rec.Code, rec.Body)
	}
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			return c.Value, me.CSRF
		}
	}
	r.t.Fatal("no cookie")
	return "", ""
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return b.Error.Code
}

func TestLoginSetsSecureCookie(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	rec := r.login("ann", goodPW, nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	sc := rec.Header().Get("Set-Cookie")
	if !strings.HasPrefix(sc, "__Host-nj_session=") {
		t.Errorf("cookie name: %q", sc)
	}
	for _, want := range []string{cookieName + "=", "HttpOnly", "Secure", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("Set-Cookie %q lacks %q", sc, want)
		}
	}
	if strings.Contains(rec.Body.String(), "password") || strings.Contains(rec.Body.String(), "argon2") {
		t.Errorf("body leaks a hash: %s", rec.Body)
	}
	if u, _, _ := r.users.ByUsername(t.Context(), "ann"); u.LastLoginAt == nil {
		t.Error("TouchLogin not called")
	}
}

func TestLoginDoesNotRevealUsernames(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	unknown := r.login("nobody", "whatever-password", nil)
	before := r.verify
	wrong := r.login("ann", "wrong-password-here", nil)
	if r.verify != before+1 {
		t.Fatalf("known user: verifier ran %d times", r.verify-before)
	}
	before = r.verify
	r.now = r.now.Add(time.Hour)
	unknown2 := r.login("nobody2", "whatever-password", nil)
	if r.verify != before+1 {
		t.Fatalf("unknown user: dummy verify ran %d times", r.verify-before)
	}
	if r.thr.fails != 3 {
		t.Fatalf("Fail ran %d times, want 3", r.thr.fails)
	}
	for _, rec := range []*httptest.ResponseRecorder{unknown, wrong, unknown2} {
		if rec.Code != 401 || errCode(t, rec) != "invalid_credentials" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if !bytes.Equal(unknown.Body.Bytes(), wrong.Body.Bytes()) {
		t.Errorf("bodies differ: %s vs %s", unknown.Body, wrong.Body)
	}
}

func TestLoginThrottled(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	for i := 0; i < 3; i++ {
		r.now = r.now.Add(time.Minute) // past each backoff
		if rec := r.login("ann", "wrong-password-here", nil); rec.Code != 401 {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	failsBefore := r.thr.fails
	rec := r.login("ann", goodPW, nil)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "4" || errCode(t, rec) != "throttled" {
		t.Fatalf("%d retry-after=%q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if r.thr.fails != failsBefore {
		t.Error("a refused attempt was counted as a failure")
	}

	r2 := newRig(t)
	ip := map[string]string{"X-Real-IP": "203.0.113.7"}
	for i := 0; i < 20; i++ {
		r2.now = r2.now.Add(10 * time.Second)
		r2.login("u"+strconv.Itoa(i), "wrong-password-here", ip)
	}
	r2.addUser("other", "developer")
	if rec := r2.login("other", goodPW, ip); rec.Code != 429 {
		t.Fatalf("address limit: %d %s", rec.Code, rec.Body)
	}
	if rec := r2.login("other", goodPW, map[string]string{"X-Real-IP": "203.0.113.8"}); rec.Code != 200 {
		t.Fatalf("other address: %d", rec.Code)
	}
}

func TestPerAddressLimitCountsFailuresOnly(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	ip := map[string]string{"X-Real-IP": "203.0.113.9"}
	for i := 0; i < 25; i++ {
		if rec := r.login("ann", goodPW, ip); rec.Code != 200 {
			t.Fatalf("success %d: %d", i, rec.Code)
		}
	}
}

func TestLoginWithoutRealIPStillThrottlesUsername(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.login("ann", "wrong-password-here", nil)
	if rec := r.login("ann", goodPW, nil); rec.Code != 429 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestDisabledUserCannotSignIn(t *testing.T) {
	r := newRig(t)
	u := r.addUser("ann", "developer")
	r.users.disable(u.ID)
	before := r.verify
	rec := r.login("ann", goodPW, nil)
	if rec.Code != 401 || errCode(t, rec) != "invalid_credentials" || r.verify != before+1 {
		t.Fatalf("%d %s verify=%d", rec.Code, rec.Body, r.verify-before)
	}
}

func TestLoginRejectsMalformedBeforeThrottle(t *testing.T) {
	r := newRig(t)
	for _, c := range [][2]string{{"", "x"}, {"a\x00b", goodPW}, {strings.Repeat("a", 129), goodPW}, {"ann", strings.Repeat("p", 1025)}, {"ann", "a\x00b"}} {
		rec := r.login(c[0], c[1], nil)
		if rec.Code != 401 || errCode(t, rec) != "invalid_credentials" {
			t.Errorf("%q: %d %s", c[0], rec.Code, rec.Body)
		}
	}
	if r.thr.fails != 0 || r.verify != 0 || len(r.thr.userFails) != 0 {
		t.Errorf("reached the throttle or verifier: fails=%d verify=%d", r.thr.fails, r.verify)
	}
}

func TestStoreAndThrottleErrorsRefuse(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.thr.err = errBoom
	if rec := r.login("ann", goodPW, nil); rec.Code != 503 || errCode(t, rec) != "unavailable" {
		t.Fatalf("throttle err: %d %s", rec.Code, rec.Body)
	}
	r.thr.err = nil
	r.users.err = errBoom
	if rec := r.login("ann", goodPW, nil); rec.Code != 503 || errCode(t, rec) != "unavailable" {
		t.Fatalf("store err: %d %s", rec.Code, rec.Body)
	}
	r.users.err = nil
	r.sess.err = errBoom
	if rec := r.login("ann", goodPW, nil); rec.Code != 503 {
		t.Fatalf("session create err: %d", rec.Code)
	}
}

func TestBusyHashingIs503AndNotAFailure(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.vErr = passhash.ErrBusy
	rec := r.login("ann", goodPW, nil)
	if rec.Code != 503 || errCode(t, rec) != "busy" || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("%d %s %q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	if r.thr.fails != 0 {
		t.Error("busy counted as a failure")
	}
}

func TestLoginRehashesOldHash(t *testing.T) {
	r := newRig(t)
	old := passhash.Params.Memory
	passhash.Params.Memory = old * 2
	h, _ := passhash.Hash(goodPW)
	passhash.Params.Memory = old
	r.users.add("ann", "developer", h)
	if rec := r.login("ann", goodPW, nil); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	u, _, _ := r.users.ByUsername(t.Context(), "ann")
	if passhash.NeedsRehash(u.PasswordHash) {
		t.Error("hash not upgraded")
	}
}

func TestSessionRowIsBounded(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.login("ann", goodPW, map[string]string{"User-Agent": strings.Repeat("é", 400), "X-Real-IP": "2001:db8::1"})
	if len(r.sess.lastUA) > 256 || !strings.HasSuffix(r.sess.lastIP, "/64") {
		t.Errorf("ua len %d ip %q", len(r.sess.lastUA), r.sess.lastIP)
	}
}

func TestMeAndLogout(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("ann", "read_only")
	rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), csrf) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = r.do(req{method: "POST", path: "/api/v1/auth/logout", token: tok, csrf: csrf})
	if rec.Code != 204 || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") || r.sess.has(tok) {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 401 {
		t.Fatalf("after logout %d", rec.Code)
	}
}

func TestSessionExpiryAndDisabledUserAre401(t *testing.T) {
	r := newRig(t)
	tok, _ := r.signIn("ann", "developer")
	r.now = r.now.Add(13 * time.Hour)
	if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 401 {
		t.Fatalf("idle %d", rec.Code)
	}
	r.now = time.Unix(1_800_000_000, 0)
	r.users.disable(1)
	if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 401 {
		t.Fatalf("disabled %d", rec.Code)
	}
	r.sess.err = errBoom
	if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 503 {
		t.Fatalf("store down %d", rec.Code)
	}
}

func TestChangeOwnPasswordKeepsThisSessionOnly(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("ann", "developer")
	rec := r.login("ann", goodPW, nil)
	other := rec.Result().Cookies()[0].Value
	change := func(cur, next string) *httptest.ResponseRecorder {
		r.now = r.now.Add(time.Minute) // past any backoff
		b, _ := json.Marshal(map[string]string{"current_password": cur, "new_password": next})
		return r.do(req{method: "POST", path: "/api/v1/auth/password", body: string(b), token: tok, csrf: csrf})
	}
	if rec := change("not-the-password", "another long password"); rec.Code != 401 || errCode(t, rec) != "invalid_credentials" {
		t.Fatalf("wrong current: %d %s", rec.Code, rec.Body)
	}
	if rec := change(goodPW, "short"); rec.Code != 422 || errCode(t, rec) != "weak_password" {
		t.Fatalf("weak: %d %s", rec.Code, rec.Body)
	}
	if rec := change(goodPW, strings.Repeat("x", 129)); rec.Code != 422 {
		t.Fatalf("too long: %d", rec.Code)
	}
	if !r.sess.has(other) {
		t.Fatal("failed changes revoked a session")
	}
	if rec := change(goodPW, "another long password"); rec.Code != 204 {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	if !r.sess.has(tok) || r.sess.has(other) {
		t.Errorf("this=%v other=%v", r.sess.has(tok), r.sess.has(other))
	}
	r.now = r.now.Add(time.Hour)
	if rec := r.login("ann", "another long password", nil); rec.Code != 200 {
		t.Fatalf("new password: %d", rec.Code)
	}
	r.hErr = passhash.ErrBusy
	if rec := change("another long password", "a third long password"); rec.Code != 503 || errCode(t, rec) != "busy" {
		t.Fatalf("busy: %d %s", rec.Code, rec.Body)
	}
}

func TestLoginRefusesForeignOrigin(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	for origin, want := range map[string]int{
		"https://evil.example": 403, "null": 403, "https://example.com:8443": 403,
		"https://EXAMPLE.com": 200, "http://example.com": 200, "": 200,
	} {
		r.now = r.now.Add(time.Minute)
		hdr := map[string]string{}
		if origin != "" {
			hdr["Origin"] = origin
		}
		rec := r.login("ann", goodPW, hdr)
		if rec.Code != want || want == 403 && errCode(t, rec) != "csrf" {
			t.Errorf("origin %q: %d %s", origin, rec.Code, rec.Body)
		}
		if want == 403 && rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("origin %q: cookie set", origin)
		}
	}
}

func TestConcurrentAttemptsForOneUsernameAre429(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.entered, r.block = make(chan struct{}), make(chan struct{})
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- r.login("ann", goodPW, nil) }()
	<-r.entered // the first attempt sits in the verifier
	failsBefore := r.thr.fails
	rec := r.login("ann", goodPW, nil)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" || errCode(t, rec) != "throttled" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if r.thr.fails != failsBefore {
		t.Error("refused attempt counted as a failure")
	}
	r.block <- struct{}{}
	if first := <-done; first.Code != 200 {
		t.Fatalf("first attempt: %d", first.Code)
	}
	r.entered = nil // released: the next attempt runs
	r.now = r.now.Add(time.Minute)
	if rec := r.login("ann", goodPW, nil); rec.Code != 200 {
		t.Fatalf("after release: %d", rec.Code)
	}
}

func TestChangeOwnPasswordIsThrottled(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("ann", "developer")
	change := func(cur string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"current_password": cur, "new_password": "another long password"})
		return r.do(req{method: "POST", path: "/api/v1/auth/password", body: string(b), token: tok, csrf: csrf})
	}
	if rec := change("wrong-password-here"); rec.Code != 401 {
		t.Fatalf("%d", rec.Code)
	}
	failsBefore := r.thr.fails
	rec := change(goodPW) // right password, but inside the backoff
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" || errCode(t, rec) != "throttled" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if r.thr.fails != failsBefore {
		t.Error("refused attempt counted")
	}
	r.now = r.now.Add(time.Minute)
	r.thr.err = errBoom
	if rec := change(goodPW); rec.Code != 503 || errCode(t, rec) != "unavailable" {
		t.Fatalf("throttle error: %d %s", rec.Code, rec.Body)
	}
	r.thr.err = nil
	if rec := change(goodPW); rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestNewFailsWithoutDummyHash(t *testing.T) {
	_, err := New(Deps{Hash: func(string) (string, error) { return "", errBoom }})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err %v", err)
	}
}

func TestRequestBudgetReachesStores(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.login("ann", goodPW, nil)
	d := r.users.deadline
	if d.IsZero() || time.Until(d) < 8*time.Second || time.Until(d) > 11*time.Second {
		t.Fatalf("deadline %v", d)
	}
}
