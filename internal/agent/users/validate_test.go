package users

import (
	"errors"
	"strings"
	"testing"
)

func TestValidators(t *testing.T) {
	cases := []struct {
		name string
		got  error
		want error
	}{
		{"user ok", ValidUsername("a.b_c-9"), nil},
		{"user short", ValidUsername("ab"), ErrInvalidUsername},
		{"user upper", ValidUsername("Ann"), ErrInvalidUsername},
		{"user leading dot", ValidUsername(".ann"), ErrInvalidUsername},
		{"user 33", ValidUsername(strings.Repeat("a", 33)), ErrInvalidUsername},
		{"user 32", ValidUsername(strings.Repeat("a", 32)), nil},
		{"email ok", ValidEmail("a@example.com"), nil},
		{"email name", ValidEmail("Ann <a@example.com>"), ErrInvalidEmail},
		{"email angle", ValidEmail("<a@example.com>"), ErrInvalidEmail},
		{"email junk", ValidEmail("nope"), ErrInvalidEmail},
		{"role ok", ValidRole("read_only"), nil},
		{"role bad", ValidRole("root"), ErrInvalidRole},
		{"pw 11", ValidPassword(strings.Repeat("x", 11)), ErrWeakPassword},
		{"pw 12", ValidPassword(strings.Repeat("x", 12)), nil},
		{"pw 12 runes", ValidPassword(strings.Repeat("é", 12)), nil},
		{"pw 128", ValidPassword(strings.Repeat("x", 128)), nil},
		{"pw 129", ValidPassword(strings.Repeat("x", 129)), ErrWeakPassword},
		{"pw invalid utf8", ValidPassword(strings.Repeat("\xff", 12)), ErrWeakPassword},
	}
	for _, c := range cases {
		if !errors.Is(c.got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}
