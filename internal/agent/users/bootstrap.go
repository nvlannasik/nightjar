package users

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nvlannasik/nightjar/pkg/passhash"
)

// Bootstrap creates the first admin from the environment, only while the users table is empty; with users
// present it never touches them (it only ever creates, never demotes). The password is never logged.
func Bootstrap(ctx context.Context, s *Store, username, password string) (created bool, err error) {
	n, err := s.Count(ctx)
	if err != nil {
		return false, fmt.Errorf("users: count: %w", err)
	}
	set := username != "" || password != ""
	switch {
	case n > 0:
		if set {
			slog.InfoContext(ctx, "[users] admin bootstrap skipped: users exist")
		}
		return false, nil
	case !set:
		slog.WarnContext(ctx, "[users] no users yet — set NIGHTJAR_ADMIN_USERNAME and NIGHTJAR_ADMIN_PASSWORD, or run: /app users create-admin <username>")
		return false, nil
	}
	if err := ValidUsername(username); err != nil {
		return false, fmt.Errorf("NIGHTJAR_ADMIN_USERNAME: %w", err)
	}
	if err := ValidPassword(password); err != nil {
		return false, fmt.Errorf("NIGHTJAR_ADMIN_PASSWORD: %w", err)
	}
	hash, err := passhash.Hash(password)
	if err != nil {
		return false, fmt.Errorf("users: hash first admin password: %w", err)
	}
	if _, err := s.Create(ctx, NewUser{Username: username, DisplayName: username, Role: "admin", PasswordHash: hash}); err != nil {
		return false, fmt.Errorf("users: create first admin: %w", err)
	}
	slog.InfoContext(ctx, "[users] first admin created: "+username)
	return true, nil
}
