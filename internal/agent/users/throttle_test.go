package users

import (
	"context"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

// R20: the backoff belongs to one address and username together.
func TestBackoffIsPerAddressAndUsername(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	const a, b = "203.0.113.66", "198.51.100.7"
	wait := func(ip string) time.Duration {
		t.Helper()
		w, err := th.Wait(ctx, "alice", ip, t0)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	for range 3 {
		if err := th.Fail(ctx, "alice", a, t0); err != nil {
			t.Fatal(err)
		}
	}
	if got := wait(a); got != 4*time.Second {
		t.Errorf("a after 3 failures: %v", got)
	}
	if got := wait(b); got != 0 {
		t.Errorf("b waits %v for a's failures", got)
	}
	if err := th.Succeed(ctx, "alice", b); err != nil {
		t.Fatal(err)
	}
	if got := wait(a); got != 4*time.Second {
		t.Errorf("b's success changed a's backoff: %v", got)
	}
	if err := th.Succeed(ctx, "alice", a); err != nil {
		t.Fatal(err)
	}
	if got := wait(a); got != 0 {
		t.Errorf("a after its own success: %v", got)
	}
	// no known address: the username-only fallback still backs off
	_ = th.Fail(ctx, "alice", "", t0)
	if got := wait(""); got != time.Second {
		t.Errorf("no address: %v, want 1s", got)
	}
}

func TestClearUserRemovesExactlyThatUsername(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	fail := func(name, ip string) {
		t.Helper()
		if err := th.Fail(ctx, name, ip, t0); err != nil {
			t.Fatal(err)
		}
	}
	for _, ip := range []string{"1.1.1.1", "2001:db8:1:2::/64", ""} {
		fail("a_b", ip)
	}
	others := []string{"axb", "a_b.c", "za_b", "%", "x|a_b"} // the last is what a stranger may type
	for _, name := range others {
		fail(name, "")
	}
	if err := th.ClearUser(ctx, "a_b"); err != nil {
		t.Fatal(err)
	}
	rows, _ := th.pool.Query(ctx, `SELECT key FROM login_throttle ORDER BY key`)
	var left []string
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	want := []string{"ip:1.1.1.1", "ip:2001:db8:1:2::/64"} // the per-address counts stay
	for _, name := range others {
		want = append(want, "u:|"+name)
	}
	slices.Sort(left)
	slices.Sort(want)
	if !slices.Equal(left, want) {
		t.Errorf("left %q\nwant %q", left, want)
	}
}
