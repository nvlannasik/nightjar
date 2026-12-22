package users

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/passhash"
)

func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestBootstrapOnlyOnEmptyTable(t *testing.T) {
	ctx := context.Background()
	const pw = "correct horse battery"
	t.Run("empty table with env creates the admin", func(t *testing.T) {
		s := NewStore(newDB(t))
		logs := capture(t)
		created, err := Bootstrap(ctx, s, "root", pw)
		if err != nil || !created {
			t.Fatalf("created=%v err=%v", created, err)
		}
		u, ok, _ := s.ByUsername(ctx, "root")
		if !ok || u.Role != "admin" {
			t.Fatalf("user %+v", u)
		}
		if good, _ := passhash.Verify(pw, u.PasswordHash); !good {
			t.Error("the stored hash does not verify")
		}
		if !strings.Contains(logs.String(), "[users] first admin created: root") {
			t.Errorf("log: %s", logs)
		}
		if strings.Contains(logs.String(), pw) {
			t.Error("the password reached the log")
		}
	})
	t.Run("users present: nothing happens", func(t *testing.T) {
		s := NewStore(newDB(t))
		mkUser(t, s, "bob")
		logs := capture(t)
		created, err := Bootstrap(ctx, s, "root", pw)
		if err != nil || created {
			t.Fatalf("created=%v err=%v", created, err)
		}
		if _, ok, _ := s.ByUsername(ctx, "root"); ok {
			t.Error("root was created beside an existing user")
		}
		if !strings.Contains(logs.String(), "[users] admin bootstrap skipped: users exist") {
			t.Errorf("log: %s", logs)
		}
	})
	t.Run("no env, no users: a warning and boot continues", func(t *testing.T) {
		s := NewStore(newDB(t))
		logs := capture(t)
		created, err := Bootstrap(ctx, s, "", "")
		if err != nil || created {
			t.Fatalf("created=%v err=%v", created, err)
		}
		if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "[users] no users yet") ||
			!strings.Contains(logs.String(), "/app users create-admin <username>") {
			t.Errorf("log: %s", logs)
		}
	})
	t.Run("invalid env fails naming the variable", func(t *testing.T) {
		s := NewStore(newDB(t))
		for _, c := range []struct{ user, pass, want string }{
			{"Bad Name", pw, "NIGHTJAR_ADMIN_USERNAME"}, {"root", "short", "NIGHTJAR_ADMIN_PASSWORD"},
		} {
			_, err := Bootstrap(ctx, s, c.user, c.pass)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%q/%q: err %v, want it to name %s", c.user, c.pass, err, c.want)
			}
		}
		if n, _ := s.Count(ctx); n != 0 {
			t.Errorf("%d users after a refused bootstrap", n)
		}
	})
}
