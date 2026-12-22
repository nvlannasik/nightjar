package api

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

var (
	attacker = map[string]string{"X-Real-IP": "203.0.113.66"}
	owner    = map[string]string{"X-Real-IP": "198.51.100.7"}
)

// R20: a stranger who knows a username and polls once a second must not keep its owner out.
func TestAnotherAddressCannotKeepTheOwnerOut(t *testing.T) {
	r := newRig(t)
	r.addUser("alice", "developer")
	for i := range 70 { // past the 60 s cap
		r.now = r.now.Add(time.Second)
		if c := r.login("alice", "wrong-password-here", attacker).Code; c != 401 && c != 429 {
			t.Fatalf("second %d: attacker got %d", i, c)
		}
		if rec := r.login("alice", goodPW, owner); rec.Code != 200 {
			t.Fatalf("second %d: the owner got %d %s", i, rec.Code, rec.Body)
		}
	}
	// the owner's sign-ins cleared only the owner's own pair: the attacker still waits, right password or not
	if rec := r.login("alice", goodPW, attacker); rec.Code != 429 {
		t.Errorf("attacker right after the owner's sign-in: %d, want 429", rec.Code)
	}
}

func TestPerAddressLimitStillStopsTheAttacker(t *testing.T) {
	r := newRig(t)
	r.addUser("alice", "developer")
	for i := range 20 {
		r.login("u"+strconv.Itoa(i), "wrong-password-here", attacker)
	}
	rec := r.login("alice", goodPW, attacker) // a fresh pair: only the address is over its limit
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "600" {
		t.Errorf("attacker: %d retry-after %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := r.login("alice", goodPW, owner); rec.Code != 200 {
		t.Errorf("owner: %d %s", rec.Code, rec.Body)
	}
}

func TestInFlightGuardIsPerAddress(t *testing.T) {
	r := newRig(t)
	r.addUser("alice", "developer")
	r.entered, r.block = make(chan struct{}), make(chan struct{})
	attack, own := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { attack <- r.login("alice", "wrong-password-here", attacker) }()
	<-r.entered // the attacker's attempt sits in the verifier
	go func() { own <- r.login("alice", goodPW, owner) }()
	select {
	case <-r.entered:
	case rec := <-own:
		t.Errorf("the owner was refused while the attacker's attempt ran: %d %s", rec.Code, rec.Body)
	}
	close(r.block)
	if rec := <-attack; rec.Code != 401 {
		t.Errorf("attacker: %d", rec.Code)
	}
	if !t.Failed() {
		if rec := <-own; rec.Code != 200 {
			t.Errorf("owner: %d %s", rec.Code, rec.Body)
		}
	}
}

// Changing one's own password runs through the same keys as sign-in.
func TestChangeOwnPasswordUsesThePairKey(t *testing.T) {
	r := newRig(t)
	tok, csrf := r.signIn("alice", "developer")
	change := func(cur string, from map[string]string) int {
		b, _ := json.Marshal(map[string]string{"current_password": cur, "new_password": goodPW})
		return r.do(req{method: "POST", path: "/api/v1/auth/password", body: string(b), token: tok, csrf: csrf, hdr: from}).Code
	}
	r.login("alice", "wrong-password-here", attacker)
	if c := change(goodPW, owner); c != 204 {
		t.Errorf("change while another address fails for alice: %d, want 204", c)
	}
	if c := change("wrong-password-here", owner); c != 401 {
		t.Fatalf("wrong current password: %d", c)
	}
	if c := r.login("alice", goodPW, owner).Code; c != 429 {
		t.Errorf("sign-in from the same address right after: %d, want 429", c)
	}
}
