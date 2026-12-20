package users

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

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
	role, off := "read_only", true
	p, err := s.Update(ctx, u.ID, Patch{Role: &role, Disabled: &off})
	if err != nil || p.Role != "read_only" || !p.Disabled {
		t.Fatalf("Update: %+v %v", p, err)
	}
	if n, _ := s.ActiveAdmins(ctx); n != 0 {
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
	if l, err := s.List(ctx); err != nil || len(l) != 3 {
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
	if w, _ := th.Wait(ctx, "ann", "9.9.9.9", now); w != 4*time.Second {
		t.Fatalf("after 3 failures: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "9.9.9.9", now.Add(3*time.Second)); w != time.Second {
		t.Fatalf("3s later: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "9.9.9.9", now.Add(4*time.Second)); w != 0 {
		t.Fatalf("4s later: %v", w)
	}
	for i := 0; i < 21; i++ {
		_ = th.Fail(ctx, "u"+string(rune('a'+i)), "2.2.2.2", now)
	}
	if w, _ := th.Wait(ctx, "someone-else", "2.2.2.2", now); w <= 0 {
		t.Fatalf("ip window: %v", w)
	}
	if err := th.Succeed(ctx, "ann"); err != nil {
		t.Fatal(err)
	}
	if w, _ := th.Wait(ctx, "ann", "9.9.9.9", now); w != 0 {
		t.Fatalf("after Succeed: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "2.2.2.2", now); w <= 0 {
		t.Fatalf("Succeed cleared the ip: %v", w)
	}
	if w, _ := th.Wait(ctx, "ann", "2.2.2.2", now.Add(11*time.Minute)); w != 0 {
		t.Fatalf("ip window not expired: %v", w)
	}
}
