package main

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/users"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

func usersDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func runCmd(t *testing.T, pool *pgxpool.Pool, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := usersCommand(context.Background(), args, func(context.Context) (*pgxpool.Pool, error) { return pool, nil }, &out, &errb)
	return code, out.String(), errb.String()
}

var oneTime = regexp.MustCompile(`^one-time password for alice: ([A-Za-z0-9]{20})\n$`)

func TestResetPasswordCommand(t *testing.T) {
	ctx := context.Background()
	pool := usersDB(t)
	st, ss := users.NewStore(pool), users.NewSessions(pool)
	h, _ := passhash.Hash("old password 123")
	u, err := st.Create(ctx, users.NewUser{Username: "alice", Role: "developer", PasswordHash: h})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := ss.Create(ctx, u.ID, "ua", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	th := users.NewThrottle(pool)
	for _, ip := range []string{"203.0.113.66", "", "203.0.113.66", "", "203.0.113.66", ""} {
		if err := th.Fail(ctx, "alice", ip, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	code, out, errOut := runCmd(t, pool, "reset-password", "alice")
	m := oneTime.FindStringSubmatch(out)
	if code != 0 || m == nil || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, ip := range []string{"203.0.113.66", ""} {
		if w, err := th.Wait(ctx, "alice", ip, time.Now()); err != nil || w != 0 {
			t.Errorf("still throttled from %q: %v %v", ip, w, err)
		}
	}
	if _, _, ok, _ := ss.Lookup(ctx, tok, time.Now()); ok {
		t.Error("the old session survived")
	}
	got, _, _ := st.ByUsername(ctx, "alice")
	if ok, _ := passhash.Verify(m[1], got.PasswordHash); !ok {
		t.Error("the printed password does not verify")
	}
	if strings.Contains(logs.String(), m[1]) {
		t.Error("the one-time password reached the log")
	}
	if code, _, _ := runCmd(t, pool, "reset-password", "nobody"); code != 1 {
		t.Errorf("unknown user: exit %d, want 1", code)
	}
}

func TestResetPasswordOfADisabledUserSaysSo(t *testing.T) {
	ctx := context.Background()
	pool := usersDB(t)
	st := users.NewStore(pool)
	u, err := st.Create(ctx, users.NewUser{Username: "alice", Role: "developer", PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	off := true
	if _, err := st.Update(ctx, u.ID, users.Patch{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCmd(t, pool, "reset-password", "alice")
	if code != 0 || !oneTime.MatchString(out) || !strings.Contains(errOut, "alice is disabled") || !strings.Contains(errOut, "re-enable") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestCreateAdminRefusesWhenAdminExists(t *testing.T) {
	pool := usersDB(t)
	code, out, _ := runCmd(t, pool, "create-admin", "carol")
	if code != 0 || !strings.HasPrefix(out, "one-time password for carol: ") {
		t.Fatalf("first: %d %q", code, out)
	}
	code, out, _ = runCmd(t, pool, "create-admin", "dave")
	if code != 1 || out != "" {
		t.Errorf("second: %d %q, want exit 1 and no stdout", code, out)
	}
	if _, ok, _ := users.NewStore(pool).ByUsername(context.Background(), "dave"); ok {
		t.Error("dave was created")
	}
}

func TestUsersCommandUsageAndNoDatabase(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"reset-password"}, {"reset-password", "a", "b"}, {"create-admin", "Bad Name"}} {
		if code, _, _ := runCmd(t, nil, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	t.Setenv("DB_HOST", "")
	var out, errb bytes.Buffer
	if code := runUsers([]string{"reset-password", "alice"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "DB_HOST") || out.Len() != 0 {
		t.Errorf("no DB: exit %d stderr %q stdout %q", code, errb.String(), out.String())
	}
}

func TestNewPasswordShape(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		p, err := newPassword()
		if err != nil || !regexp.MustCompile(`^[A-Za-z0-9]{20}$`).MatchString(p) || seen[p] {
			t.Fatalf("%q %v", p, err)
		}
		seen[p] = true
	}
}
