package db

import (
	"reflect"
	"testing"
)

func TestPendingFiltersSortsAndSkipsApplied(t *testing.T) {
	got := Pending([]string{"002_add_col.sql", "001_init.sql", "README.md", "003_index.sql"}, map[string]bool{"001_init.sql": true})
	if want := []string{"002_add_col.sql", "003_index.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPendingEmptyWhenAllApplied(t *testing.T) {
	if got := Pending([]string{"001_init.sql", "002_x.sql"}, map[string]bool{"001_init.sql": true, "002_x.sql": true}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestPendingLexicalOrder(t *testing.T) {
	got := Pending([]string{"010_b.sql", "002_a.sql"}, nil)
	if want := []string{"002_a.sql", "010_b.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestTLSModes(t *testing.T) {
	if (Config{}).TLS() != nil || (Config{SSLMode: "disable"}).TLS() != nil {
		t.Fatal("disable must be plaintext")
	}
	if c := (Config{SSLMode: "require"}).TLS(); c == nil || !c.InsecureSkipVerify {
		t.Fatal("require encrypts without verifying")
	}
	if c := (Config{SSLMode: "verify-full", Host: "h"}).TLS(); c == nil || c.InsecureSkipVerify || c.ServerName != "h" {
		t.Fatal("verify-full must verify")
	}
}
