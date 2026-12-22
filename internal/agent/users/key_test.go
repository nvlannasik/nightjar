package users

import (
	"testing"
	"time"
)

func TestAddressKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7",
		"2001:db8:1:2::1":    "2001:db8:1:2::/64",
		"2001:db8:1:2:f::9":  "2001:db8:1:2::/64",
		"::ffff:203.0.113.7": "203.0.113.7",
		"nonsense":           "",
		"":                   "",
	} {
		if got := AddressKey(in); got != want {
			t.Errorf("AddressKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBackoffCapsAt60s(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Second, 3: 4 * time.Second, 6: 32 * time.Second, 7: 60 * time.Second, 100: 60 * time.Second} {
		if got := backoff(n); got != want {
			t.Errorf("backoff(%d) = %v, want %v", n, got, want)
		}
	}
}

// The address part never holds a "|", so no username can pass for another address's row.
func TestBackoffKey(t *testing.T) {
	for _, c := range []struct{ name, ip, want string }{
		{"alice", "203.0.113.7", "u:203.0.113.7|alice"},
		{"alice", "2001:db8:1:2::/64", "u:2001:db8:1:2::/64|alice"},
		{"alice", "", "u:|alice"},
		{"203.0.113.7|alice", "", "u:|203.0.113.7|alice"},
	} {
		if got := BackoffKey(c.name, c.ip); got != c.want {
			t.Errorf("BackoffKey(%q, %q) = %q, want %q", c.name, c.ip, got, c.want)
		}
	}
}
