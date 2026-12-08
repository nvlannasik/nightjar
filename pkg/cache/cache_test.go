package cache

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func newTest(t *testing.T) (Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := New(context.Background(), Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, mr
}

func TestNoHostIsNilClient(t *testing.T) {
	c, err := New(context.Background(), Config{})
	if c != nil || err != nil {
		t.Fatalf("got %v, %v; want nil, nil", c, err)
	}
}

func TestUnreachableFailsFast(t *testing.T) {
	if _, err := New(context.Background(), Config{Host: "127.0.0.1", Port: 1}); err == nil {
		t.Fatal("want an error")
	}
}

func TestCommands(t *testing.T) {
	ctx := context.Background()
	c, mr := newTest(t)
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("missing key reported found")
	}
	if err := c.Set(ctx, "k", "v", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(ctx, "k"); !ok || v != "v" {
		t.Fatalf("get = %q %v", v, ok)
	}
	if ttl, _ := c.TTL(ctx, "k"); ttl != 90 {
		t.Fatalf("ttl = %d", ttl)
	}
	if ok, err := c.SetKeepTTL(ctx, "k", "v2"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if mr.TTL("k") != 90*time.Second {
		t.Fatalf("KEEPTTL lost the ttl: %v", mr.TTL("k"))
	}
	if ok, err := c.SetKeepTTL(ctx, "gone", "v"); err != nil || ok || mr.Exists("gone") {
		t.Fatalf("SetKeepTTL on a missing key: ok=%v err=%v exists=%v", ok, err, mr.Exists("gone"))
	}
	if ttl, _ := c.TTL(ctx, "nope"); ttl != -2 {
		t.Fatalf("ttl of a missing key = %d", ttl)
	}
	if ok, _ := c.Exists(ctx, "k"); !ok {
		t.Fatal("exists")
	}
	if n, _ := c.Del(ctx, "k", "nope"); n != 1 {
		t.Fatalf("del = %d", n)
	}
}

func TestSetNXAndEval(t *testing.T) {
	ctx := context.Background()
	c, mr := newTest(t)
	if ok, err := c.SetNX(ctx, "lock", "a", 60*time.Second); !ok || err != nil {
		t.Fatalf("first SetNX = %v %v", ok, err)
	}
	if ok, err := c.SetNX(ctx, "lock", "b", 60*time.Second); ok || err != nil {
		t.Fatalf("second SetNX = %v %v", ok, err)
	}
	if mr.TTL("lock") != 60*time.Second {
		t.Fatalf("PX lease = %v", mr.TTL("lock"))
	}
	const release = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`
	if n, _ := c.Eval(ctx, release, []string{"lock"}, "b"); n != 0 {
		t.Fatal("released another owner's lease")
	}
	if n, _ := c.Eval(ctx, release, []string{"lock"}, "a"); n != 1 {
		t.Fatal("owner could not release")
	}
}

func TestScan(t *testing.T) {
	ctx := context.Background()
	c, _ := newTest(t)
	for _, k := range []string{"conv:1", "conv:2", "rca:1"} {
		_ = c.Set(ctx, k, "x", 0)
	}
	var got []string
	var cur uint64
	for {
		next, keys, err := c.Scan(ctx, cur, "conv:*", 100)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, keys...)
		if cur = next; cur == 0 {
			break
		}
	}
	if len(got) != 2 {
		t.Fatalf("scan = %v", got)
	}
}

func TestMGetKeepsOrderAndMisses(t *testing.T) {
	ctx := context.Background()
	c, _ := newTest(t)
	_ = c.Set(ctx, "a", "1", 0)
	_ = c.Set(ctx, "c", "3", 0)
	vals, found, err := c.MGet(ctx, "a", "b", "c")
	if err != nil || vals[0] != "1" || found[1] || vals[2] != "3" || !found[0] || !found[2] {
		t.Fatalf("mget = %v %v %v", vals, found, err)
	}
}

func TestSubSecondTTL(t *testing.T) {
	ctx := context.Background()
	c, mr := newTest(t)
	if err := c.Set(ctx, "k", "v", 200*time.Millisecond); err != nil {
		t.Fatal(err) // would be "EX 0" without the round-up
	}
	if mr.TTL("k") != time.Second {
		t.Fatalf("ttl = %v", mr.TTL("k"))
	}
	if _, err := c.SetNX(ctx, "l", "v", 0); err == nil {
		t.Fatal("SetNX with no ttl must be rejected")
	}
}
