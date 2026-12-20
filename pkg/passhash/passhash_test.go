package passhash

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHashVerify(t *testing.T) {
	h, err := Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("prefix: %s", h)
	}
	ok, err := Verify("correct horse battery", h)
	if err != nil || !ok {
		t.Fatalf("round trip: %v %v", ok, err)
	}
	ok, err = Verify("wrong", h)
	if err != nil || ok {
		t.Fatalf("wrong password: %v %v", ok, err)
	}
	h2, _ := Hash("correct horse battery")
	if h == h2 {
		t.Fatal("two hashes of one password are equal: no salt")
	}
}

func TestVerifyRejectsMalformed(t *testing.T) {
	for _, enc := range []string{"", "$bcrypt$v=19$m=19456,t=2,p=1$YWJj$YWJj", "$argon2id$v=19$m=19456,t=2,p=1$YWJj"} {
		ok, err := Verify("x", enc)
		if ok || err == nil {
			t.Errorf("%q: ok=%v err=%v", enc, ok, err)
		}
	}
}

func BenchmarkHash(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_, _ = Hash("benchmark password")
	}
}

func TestVerifyOldParameters(t *testing.T) {
	old := Params
	Params.Memory, Params.Time, Params.Threads = 8*1024, 1, 1
	h, err := Hash("old password value")
	Params = old
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := Verify("old password value", h); err != nil || !ok {
		t.Fatalf("old hash: %v %v", ok, err)
	}
	if !NeedsRehash(h) {
		t.Fatal("NeedsRehash false for old parameters")
	}
	cur, _ := Hash("x")
	if NeedsRehash(cur) {
		t.Fatal("NeedsRehash true for current parameters")
	}
	if !NeedsRehash("garbage") {
		t.Fatal("NeedsRehash false for garbage")
	}
}

func TestVerifyRefusesHugeParameters(t *testing.T) {
	for _, enc := range []string{
		"$argon2id$v=19$m=262145,t=2,p=1$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		"$argon2id$v=19$m=19456,t=11,p=1$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		"$argon2id$v=19$m=19456,t=2,p=9$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
	} {
		if ok, err := Verify("x", enc); ok || err == nil {
			t.Errorf("%s: ok=%v err=%v", enc, ok, err)
		}
	}
}

func TestBusyWhenSemaphoreFull(t *testing.T) {
	old := busyWait
	busyWait = 50 * time.Millisecond
	defer func() { busyWait = old }()
	for range cap(sem) {
		sem <- struct{}{}
	}
	defer func() {
		for range cap(sem) {
			<-sem
		}
	}()
	start := time.Now()
	if _, err := Hash("x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("Hash: %v", err)
	}
	if _, err := Verify("x", "$argon2id$v=19$m=19456,t=2,p=1$YWJjZGVmZ2hpamtsbW5vcA$YWJj"); !errors.Is(err, ErrBusy) {
		t.Fatalf("Verify: %v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
}
