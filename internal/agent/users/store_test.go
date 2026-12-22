package users

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func mkUser(t *testing.T, s *Store, name string) User {
	t.Helper()
	u, err := s.Create(context.Background(), NewUser{Username: name, Role: "developer", PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCreateAndLookupUser(t *testing.T) {
	ctx := context.Background()
	s := NewStore(newDB(t))
	if n, _ := s.Count(ctx); n != 0 {
		t.Fatalf("count %d", n)
	}
	u, err := s.Create(ctx, NewUser{Username: "ann", Email: "a@example.com", DisplayName: "Ann", Role: "admin", PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.ByUsername(ctx, "ann")
	if err != nil || !ok || got.ID != u.ID || got.Email != "a@example.com" || got.Role != "admin" {
		t.Fatalf("ByUsername: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := s.ByID(ctx, u.ID); !ok {
		t.Fatal("ByID")
	}
	if _, ok, _ := s.ByUsername(ctx, "nobody"); ok {
		t.Fatal("unknown found")
	}
	if _, err := s.Create(ctx, NewUser{Username: "ann", Role: "admin", PasswordHash: "h"}); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("dup username: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Username: "bob", Email: "a@example.com", Role: "admin", PasswordHash: "h"}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("dup email: %v", err)
	}
	// two users without an email never collide
	mkUser(t, s, "c1")
	mkUser(t, s, "c2")
	if n, _ := s.ActiveAdmins(ctx); n != 1 {
		t.Fatalf("admins %d", n)
	}
	mkRole(t, s, "spare", "admin") // the store refuses to remove the last admin
	role, off := "read_only", true
	p, err := s.Update(ctx, u.ID, Patch{Role: &role, Disabled: &off})
	if err != nil || p.Role != "read_only" || !p.Disabled {
		t.Fatalf("Update: %+v %v", p, err)
	}
	if n, _ := s.ActiveAdmins(ctx); n != 1 {
		t.Fatalf("admins %d", n)
	}
	if err := s.SetPassword(ctx, u.ID, "h2"); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchLogin(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.ByID(ctx, u.ID)
	if got.PasswordHash != "h2" || got.LastLoginAt == nil {
		t.Fatalf("after set/touch: %+v", got)
	}
	if l, err := s.List(ctx); err != nil || len(l) != 4 {
		t.Fatalf("List %d %v", len(l), err)
	}
}

func TestSessionLifetime(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	s, ss := NewStore(pool), NewSessions(pool)
	u := mkUser(t, s, "ann")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	tok, csrf, err := ss.Create(ctx, u.ID, "ua", "1.2.3.4", now)
	if err != nil || tok == "" || csrf == "" {
		t.Fatal(tok, csrf, err)
	}
	sess, usr, ok, err := ss.Lookup(ctx, tok, now.Add(time.Minute))
	if err != nil || !ok || usr.ID != u.ID || sess.CSRF != csrf {
		t.Fatalf("valid: %v %v", ok, err)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT id_hash FROM sessions`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(tok))
	if string(stored) != string(sum[:]) || string(stored) == tok {
		t.Fatal("stored value is not sha256(token)")
	}
	// active use keeps it alive up to 7 d, then it dies
	for h := 10; h < 7*24; h += 10 {
		if _, _, ok, _ := ss.Lookup(ctx, tok, now.Add(time.Duration(h)*time.Hour)); !ok {
			t.Fatalf("active session refused at %dh", h)
		}
	}
	if _, _, ok, _ := ss.Lookup(ctx, tok, now.Add(7*24*time.Hour)); ok {
		t.Fatal("valid at 7d")
	}
	// idle
	tok2, _, _ := ss.Create(ctx, u.ID, "", "", now)
	if _, _, ok, _ := ss.Lookup(ctx, tok2, now.Add(12*time.Hour+time.Second)); ok {
		t.Fatal("valid after 12h idle")
	}
	// disabled
	tok3, _, _ := ss.Create(ctx, u.ID, "", "", now)
	off := true
	if _, err := s.Update(ctx, u.ID, Patch{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ss.Lookup(ctx, tok3, now.Add(time.Minute)); ok {
		t.Fatal("valid for disabled user")
	}
	if _, _, ok, _ := ss.Lookup(ctx, "garbage", now); ok {
		t.Fatal("garbage token valid")
	}
}

func TestDeleteForUserRevokes(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	s, ss := NewStore(pool), NewSessions(pool)
	a, b := mkUser(t, s, "a"), mkUser(t, s, "b")
	now := time.Now()
	ta1, _, _ := ss.Create(ctx, a.ID, "", "", now)
	ta2, _, _ := ss.Create(ctx, a.ID, "", "", now)
	tb, _, _ := ss.Create(ctx, b.ID, "", "", now)
	if err := ss.Delete(ctx, ta1); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ss.Lookup(ctx, ta1, now); ok {
		t.Fatal("deleted token valid")
	}
	if err := ss.DeleteForUser(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ss.Lookup(ctx, ta2, now); ok {
		t.Fatal("revoked token valid")
	}
	if _, _, ok, _ := ss.Lookup(ctx, tb, now); !ok {
		t.Fatal("other user's session revoked")
	}
}

func TestSetPasswordAndRevoke(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	s, ss := NewStore(pool), NewSessions(pool)
	a, b := mkUser(t, s, "a"), mkUser(t, s, "b")
	now := time.Now()
	keep, _, _ := ss.Create(ctx, a.ID, "", "", now)
	other, _, _ := ss.Create(ctx, a.ID, "", "", now)
	bobs, _, _ := ss.Create(ctx, b.ID, "", "", now)
	live := func(tok string) bool { _, _, ok, _ := ss.Lookup(ctx, tok, now); return ok }
	hash := func() string { u, _, _ := s.ByID(ctx, a.ID); return u.PasswordHash }

	if err := s.SetPasswordAndRevoke(ctx, a.ID, "h2", keep); err != nil {
		t.Fatal(err)
	}
	if hash() != "h2" || !live(keep) || live(other) || !live(bobs) {
		t.Fatalf("own change: hash %q keep %v other %v bob %v", hash(), live(keep), live(other), live(bobs))
	}
	// the sessions cannot be deleted: the password must not change either
	if _, err := pool.Exec(ctx, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'dropped'; END $$;
		CREATE TRIGGER refuse BEFORE DELETE ON sessions EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPasswordAndRevoke(ctx, a.ID, "h3", ""); err == nil || hash() != "h2" {
		t.Fatalf("err %v, hash %q: the two writes are not one transaction", err, hash())
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER refuse ON sessions`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPasswordAndRevoke(ctx, a.ID, "h3", ""); err != nil || hash() != "h3" || live(keep) || !live(bobs) {
		t.Fatalf("reset: %v hash %q keep %v bob %v", err, hash(), live(keep), live(bobs))
	}
}

func TestThrottleBackoffAndWindow(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	if w, err := th.Wait(ctx, "ann", "9.9.9.9", now); err != nil || w != 0 {
		t.Fatalf("fresh: %v %v", w, err)
	}
	for i := 0; i < 3; i++ {
		if err := th.Fail(ctx, "ann", "1.1.1.1", now); err != nil {
			t.Fatal(err)
		}
	}
	if w, _ := th.Wait(ctx, "ann", "1.1.1.1", now); w != 4*time.Second {
		t.Fatalf("after 3 failures: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "1.1.1.1", now.Add(3*time.Second)); w != time.Second {
		t.Fatalf("3s later: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "1.1.1.1", now.Add(4*time.Second)); w != 0 {
		t.Fatalf("4s later: %v", w)
	}
	for i := 0; i < 21; i++ {
		_ = th.Fail(ctx, "u"+string(rune('a'+i)), "2.2.2.2", now)
	}
	if w, _ := th.Wait(ctx, "someone-else", "2.2.2.2", now); w <= 0 {
		t.Fatalf("ip window: %v", w)
	}
	if err := th.Succeed(ctx, "ann", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	if w, _ := th.Wait(ctx, "ann", "1.1.1.1", now); w != 0 {
		t.Fatalf("after Succeed: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "2.2.2.2", now); w <= 0 {
		t.Fatalf("Succeed cleared the ip: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "2.2.2.2", now.Add(11*time.Minute)); w != 0 {
		t.Fatalf("ip window not expired: %v", w)
	}
}

func TestEmailCaseInsensitiveUnique(t *testing.T) {
	ctx := context.Background()
	s := NewStore(newDB(t))
	u, err := s.Create(ctx, NewUser{Username: "a", Email: "Ann@Example.com", Role: "admin", PasswordHash: "h"})
	if err != nil || u.Email != "ann@example.com" {
		t.Fatalf("%+v %v", u, err)
	}
	if _, err := s.Create(ctx, NewUser{Username: "b", Email: "ANN@example.COM", Role: "admin", PasswordHash: "h"}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("dup: %v", err)
	}
	b := mkUser(t, s, "c")
	e := "ANN@EXAMPLE.COM"
	if _, err := s.Update(ctx, b.ID, Patch{Email: &e}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("update dup: %v", err)
	}
}

func TestLookupOmitsPasswordHash(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	u := mkUser(t, NewStore(pool), "ann")
	ss := NewSessions(pool)
	now := time.Now()
	tok, _, _ := ss.Create(ctx, u.ID, "", "", now)
	_, got, ok, err := ss.Lookup(ctx, tok, now)
	if err != nil || !ok || got.PasswordHash != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
}

func TestPruneThrottleAndSessions(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	ss, th := NewSessions(pool), NewThrottle(pool)
	u := mkUser(t, NewStore(pool), "ann")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	old, _, _ := ss.Create(ctx, u.ID, "", "", now.Add(-13*time.Hour)) // idle > 12h
	live, _, _ := ss.Create(ctx, u.ID, "", "", now.Add(-time.Hour))
	expired, _, _ := ss.Create(ctx, u.ID, "", "", now.Add(-8*24*time.Hour))
	if n, err := ss.Prune(ctx, now); err != nil || n != 2 {
		t.Fatalf("sessions pruned %d %v", n, err)
	}
	if _, _, ok, _ := ss.Lookup(ctx, live, now); !ok {
		t.Fatal("live session pruned")
	}
	_, _ = old, expired
	_ = th.Fail(ctx, "old", "1.1.1.1", now.Add(-2*time.Hour))
	_ = th.Fail(ctx, "new", "2.2.2.2", now)
	if n, err := th.Prune(ctx, now.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("throttle pruned %d %v", n, err)
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM login_throttle`).Scan(&left)
	if left != 2 {
		t.Fatalf("left %d", left)
	}
}

func TestThrottleFixedWindow(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 19; i++ {
		_ = th.Fail(ctx, "x", "1.1.1.1", t0.Add(time.Duration(i)*10*time.Second))
	}
	if w, _ := th.Wait(ctx, "y", "1.1.1.1", t0.Add(time.Minute)); w != 0 {
		t.Fatalf("19 failures block: %v", w)
	}
	_ = th.Fail(ctx, "x", "1.1.1.1", t0.Add(time.Minute))
	w, _ := th.Wait(ctx, "y", "1.1.1.1", t0.Add(time.Minute))
	if w != 9*time.Minute {
		t.Fatalf("20th: wait %v, want the 9m left in the window", w)
	}
	if w, _ := th.Wait(ctx, "y", "1.1.1.1", t0.Add(10*time.Minute+time.Second)); w != 0 {
		t.Fatalf("after window: %v", w)
	}
	// failures 9 minutes apart never accumulate
	for i := 0; i < 30; i++ {
		_ = th.Fail(ctx, "z", "3.3.3.3", t0.Add(time.Duration(i)*9*time.Minute))
	}
	var n int
	_ = th.pool.QueryRow(ctx, `SELECT failures FROM login_throttle WHERE key = 'ip:3.3.3.3'`).Scan(&n)
	if n > 2 {
		t.Fatalf("spaced failures accumulated: %d", n)
	}
}

func TestUsernameFailuresDecay(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		_ = th.Fail(ctx, "ann", "", t0)
	}
	_ = th.Fail(ctx, "ann", "", t0.Add(16*time.Minute))
	if w, _ := th.Wait(ctx, "ann", "", t0.Add(16*time.Minute)); w != time.Second {
		t.Fatalf("after decay: %v", w)
	}
}

func TestLongUsernameKey(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	_ = th.Fail(ctx, strings.Repeat("a", 500), "", now)
	if w, _ := th.Wait(ctx, strings.Repeat("a", 64)+"b", "", now); w != time.Second {
		t.Fatalf("keys not truncated to 64 bytes: %v", w)
	}
}

func TestUserKeyKeepsValidUTF8(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{strings.Repeat("a", 63) + "é", strings.Repeat("a", 62) + "😀"} {
		if k := BackoffKey(name, "5.5.5.5"); !utf8.ValidString(k) {
			t.Fatalf("invalid UTF-8 key for %q", name)
		}
		if err := th.Fail(ctx, name, "5.5.5.5", now); err != nil {
			t.Fatalf("Fail: %v", err)
		}
		if _, err := th.Wait(ctx, name, "5.5.5.5", now); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if err := th.Succeed(ctx, name, "5.5.5.5"); err != nil {
			t.Fatalf("Succeed: %v", err)
		}
	}
	var n int
	_ = th.pool.QueryRow(ctx, `SELECT failures FROM login_throttle WHERE key = 'ip:5.5.5.5'`).Scan(&n)
	if n != 2 {
		t.Fatalf("ip counter %d, want 2", n)
	}
}

func TestFailIsAtomic(t *testing.T) {
	ctx := context.Background()
	th := NewThrottle(newDB(t))
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	// Postgres accepts the first (u:) statement and refuses the second (ip:)
	if _, err := th.pool.Exec(ctx, `ALTER TABLE login_throttle ADD CHECK (left(key, 3) <> 'ip:')`); err != nil {
		t.Fatal(err)
	}
	if err := th.Fail(ctx, "ann", "1.1.1.1", now); err == nil {
		t.Fatal("Fail should error")
	}
	var n int
	_ = th.pool.QueryRow(ctx, `SELECT count(*) FROM login_throttle`).Scan(&n)
	if n != 0 {
		t.Fatalf("u: row survived a failed ip: write (%d rows)", n)
	}
}

func mkRole(t *testing.T, s *Store, name, role string) User {
	t.Helper()
	u, err := s.Create(context.Background(), NewUser{Username: name, Role: role, PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUpdateRefusesLastAdmin(t *testing.T) {
	ctx := context.Background()
	s := NewStore(newDB(t))
	a := mkRole(t, s, "ann", "admin")
	dev, off := "developer", true
	if _, err := s.Update(ctx, a.ID, Patch{Role: &dev}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote: %v", err)
	}
	if _, err := s.Update(ctx, a.ID, Patch{Disabled: &off}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disable: %v", err)
	}
	if _, err := s.Update(ctx, 9999, Patch{Role: &dev}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	name := "Ann"
	if _, err := s.Update(ctx, a.ID, Patch{DisplayName: &name}); err != nil {
		t.Fatalf("harmless edit: %v", err)
	}
	b := mkRole(t, s, "bob", "admin")
	if _, err := s.Update(ctx, a.ID, Patch{Role: &dev}); err != nil {
		t.Fatalf("with a second admin: %v", err)
	}
	if _, err := s.Update(ctx, b.ID, Patch{Disabled: &off}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("now bob is last: %v", err)
	}
}

// Two admins each demoting the other at once must leave exactly one.
func TestLastAdminRaceLeavesOne(t *testing.T) {
	ctx := context.Background()
	s := NewStore(newDB(t))
	dev := "developer"
	for i := range 20 {
		a := mkRole(t, s, "a"+strings.Repeat("x", i+2), "admin")
		b := mkRole(t, s, "b"+strings.Repeat("x", i+2), "admin")
		var errs [2]error
		var wg sync.WaitGroup
		for j, id := range []int64{a.ID, b.ID} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[j] = s.Update(ctx, id, Patch{Role: &dev})
			}()
		}
		wg.Wait()
		ok := 0
		for _, e := range errs {
			if e == nil {
				ok++
			} else if !errors.Is(e, ErrLastAdmin) {
				t.Fatal(e)
			}
		}
		if n, _ := s.ActiveAdmins(ctx); ok != 1 || n != 1 {
			t.Fatalf("round %d: %d succeeded, %d admins left", i, ok, n)
		}
		// reset: make the survivor a developer so the next round starts clean
		for _, u := range []User{a, b} {
			if got, _, _ := s.ByID(ctx, u.ID); got.Role == "admin" {
				if _, err := s.pool.Exec(ctx, `UPDATE users SET role='developer' WHERE id=$1`, u.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
