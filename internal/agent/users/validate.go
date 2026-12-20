package users

import (
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The validation failures; the API maps them to 422 invalid_username, invalid_email, invalid_role, weak_password.
var (
	ErrInvalidUsername = errors.New("users: invalid username")
	ErrInvalidEmail    = errors.New("users: invalid email")
	ErrInvalidRole     = errors.New("users: invalid role")
	ErrWeakPassword    = errors.New("users: password must be 12 to 128 characters")
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,31}$`)

// ValidUsername accepts 3 to 32 of a-z 0-9 . _ -, starting with a letter or digit.
func ValidUsername(s string) error {
	if !usernameRE.MatchString(s) {
		return ErrInvalidUsername
	}
	return nil
}

// ValidEmail accepts a bare address (no display name, no angle brackets).
func ValidEmail(s string) error {
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s || len(s) > 254 {
		return ErrInvalidEmail
	}
	return nil
}

// ValidRole accepts the three stored role names.
func ValidRole(s string) error {
	switch s {
	case "admin", "developer", "read_only":
		return nil
	}
	return ErrInvalidRole
}

// ValidPassword accepts 12 to 128 characters (runes) of clean UTF-8, with no composition rules.
func ValidPassword(s string) error {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) || n < 12 || n > 128 {
		return ErrWeakPassword
	}
	return nil
}
