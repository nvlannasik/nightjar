package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// R21: over 16 KiB is 413 before anything is read from a store (a touched store would answer 503 here).
func TestOversizedBodyIs413AndReachesNoStore(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("root", "admin")
	r.users.err, r.sess.err, r.thr.err = errBoom, errBoom, errBoom
	login := `{"username":"ann","password":"` + strings.Repeat("x", 16<<10) + `"}`
	junk := `{"username":"ann","password":"x"}` + strings.Repeat(" ", 16<<10) // valid JSON, then padding
	for name, body := range map[string]io.Reader{
		"declared length": strings.NewReader(login),
		"chunked":         struct{ io.Reader }{strings.NewReader(login)}, // httptest cannot see its length
		"padded":          struct{ io.Reader }{strings.NewReader(junk)},
	} {
		hr := httptest.NewRequest("POST", "/api/v1/auth/login", body)
		hr.AddCookie(&http.Cookie{Name: cookieName, Value: tok})
		hr.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		r.h.ServeHTTP(rec, hr)
		if rec.Code != 413 || codeOf(rec) != "too_large" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// R21: the 17th request at once is refused before its session lookup (which would answer 503 unavailable).
func TestSeventeenthRequestInFlightIsBusy(t *testing.T) {
	r := newRig(t)
	tok, _ := r.signIn("root", "admin")
	r.entered, r.block = make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	for i := range 16 {
		go func() { r.login("u"+strconv.Itoa(i), "wrong-password-here", nil); done <- struct{}{} }()
		<-r.entered
	}
	r.sess.err = errBoom
	rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok})
	if rec.Code != 503 || errCode(t, rec) != "busy" || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("17th: %d %s retry-after %q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	r.sess.err = nil
	close(r.block)
	for range 16 {
		<-done
	}
	for i := range 20 { // every slot came back
		if rec := r.do(req{method: "GET", path: "/api/v1/auth/me", token: tok}); rec.Code != 200 {
			t.Fatalf("after release, request %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

// A client that stops sending mid-body must not hold one of the 16 slots for ever.
func TestStalledBodyGivesItsSlotBack(t *testing.T) {
	old := requestBudget
	requestBudget = 100 * time.Millisecond
	defer func() { requestBudget = old }()
	r := newRig(t)
	srv := httptest.NewServer(r.h)
	defer srv.Close()
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, "POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled body: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 400 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// R22: hanging up while the password is being checked must not skip the failure count.
func TestHangingUpStillCountsTheFailure(t *testing.T) {
	r := newRig(t)
	r.addUser("ann", "developer")
	r.entered, r.block = make(chan struct{}), make(chan struct{})
	ctx, hangUp := context.WithCancel(context.Background())
	hr := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"ann","password":"wrong-password-here"}`))
	done := make(chan struct{})
	go func() { r.h.ServeHTTP(httptest.NewRecorder(), hr.WithContext(ctx)); close(done) }()
	<-r.entered
	hangUp()
	close(r.block)
	<-done
	if r.thr.fails != 1 {
		t.Errorf("failures recorded: %d, want 1", r.thr.fails)
	}
}

func TestAbandonedReadStops(t *testing.T) {
	r := newRig(t)
	tok, _ := r.signIn("ann", "developer")
	ctx, hangUp := context.WithCancel(context.Background())
	hangUp()
	hr := httptest.NewRequest("GET", "/api/v1/auth/me", nil).WithContext(ctx)
	hr.AddCookie(&http.Cookie{Name: cookieName, Value: tok})
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, hr)
	if rec.Code != 503 { // the store saw the cancelled context
		t.Errorf("GET after the client left: %d, want the store to be cancelled", rec.Code)
	}
}
